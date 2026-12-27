package ui

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
)

const (
	pluginImageCacheMaxEntries = 128
	pluginImageCacheMaxBytes   = 32 * 1024 * 1024
	pluginImageMaxDownloadSize = 4 * 1024 * 1024
	pluginImageMaxSrcDim       = 2048
	pluginImageMaxSrcPixels    = 4_000_000
	pluginImageMaxConcurrency = 4
	pluginImageQueueCap       = 64
	pluginImageMaxOutstanding = pluginImageQueueCap + pluginImageMaxConcurrency
	pluginImageMaxWaiters     = 32
	pluginImageFetchTimeout    = 8 * time.Second
	pluginImageMaxDim          = 256
)

var (
	errPluginImageCacheClosed     = errors.New("image cache closed")
	errPluginImageQueueFull       = errors.New("image fetch queue saturated")
	errPluginImageWaitersFull     = errors.New("image fetch waiter limit reached")
	errPluginImageRedirectBlocked = errors.New("image redirect host blocked by plugin allowed_hosts")
)

type pluginImageFetchJob struct {
	cleanURL     string
	policyKey    string
	allowedHosts []string
	enforceHosts bool
}

type pluginImageDelivery struct {
	waiters []func(image.Image, error)
	img     image.Image
	err     error
}

type cachedPluginImage struct {
	key                 string
	img                 image.Image
	size                int
	redirectAuthorities []string
}

// PluginImageCache asynchronously fetches, validates, decodes, and LRU-caches remote HTTPS images
// for plugin declarative UI ImageNode elements.
type PluginImageCache struct {
	mu              sync.Mutex
	client          *http.Client
	isDefaultClient bool
	allowHTTP       bool // reserved for loopback httptest verification
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	closeDone       chan struct{}
	jobs            chan pluginImageFetchJob
	workersStarted  bool
	workerWG        sync.WaitGroup
	workersDone     bool
	deliverQueue    []pluginImageDelivery
	deliverSignal   chan struct{}
	deliverStarted  bool
	closed          bool
	items           map[string]*list.Element
	lru             *list.List
	totalBytes      int
	inflight        map[string][]func(image.Image, error)
}

// NewPluginImageCache creates a bounded image cache for declarative plugin UI thumbnails.
// When client is nil, an HTTPS-only netguard SSRF-safe client is used. A non-nil caller-supplied
// client uses its own Transport (intended strictly as a test seam outside the SSRF dial boundary).
func NewPluginImageCache(client *http.Client) *PluginImageCache {
	isDefault := client == nil
	if client == nil {
		// CheckRedirect is intentionally nil here because downloadAndDecodeCtx installs
		// netguard.NewSafeCheckRedirect once per request.
		client = &http.Client{
			Timeout: pluginImageFetchTimeout,
			Transport: netguard.NewSafeTransport(netguard.SafeClientOptions{
				DialTimeout:           5 * time.Second,
				TLSHandshakeTimeout:   5 * time.Second,
				ResponseHeaderTimeout: 6 * time.Second,
			}),
		}
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &PluginImageCache{
		client:          client,
		isDefaultClient: isDefault,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		closeDone:       make(chan struct{}),
		jobs:            make(chan pluginImageFetchJob, pluginImageQueueCap),
		deliverSignal:   make(chan struct{}, 1),
		items:           make(map[string]*list.Element),
		lru:             list.New(),
		inflight:        make(map[string][]func(image.Image, error)),
	}
}

// Close cancels queued and in-flight image fetches, waits for workers to exit, queues any
// remaining waiters with errPluginImageCacheClosed on the decoupled async dispatcher, and releases
// idle HTTP connections owned by the default client. Pending callback delivery runs asynchronously
// so callbacks calling Close synchronously cannot deadlock.
func (c *PluginImageCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	done := c.closeDone
	if c.closed {
		c.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	c.closed = true
	cancel := c.bgCancel
	client := c.client
	isDefault := c.isDefaultClient
	jobs := c.jobs
	c.mu.Unlock()
	if done != nil {
		defer close(done)
	}

	if cancel != nil {
		cancel()
	}
	c.workerWG.Wait()
	for {
		select {
		case <-jobs:
		default:
			goto drained
		}
	}
drained:
	c.mu.Lock()
	c.workersDone = true
	var waiters []func(image.Image, error)
	for _, list := range c.inflight {
		waiters = append(waiters, list...)
	}
	clear(c.inflight)
	if len(waiters) > 0 {
		c.enqueueDeliveryLocked(waiters, nil, errPluginImageCacheClosed)
	} else if c.deliverSignal != nil {
		select {
		case c.deliverSignal <- struct{}{}:
		default:
		}
	}
	c.mu.Unlock()

	if isDefault && client != nil {
		client.CloseIdleConnections()
	}
}

func (c *PluginImageCache) enqueueDeliveryLocked(waiters []func(image.Image, error), img image.Image, err error) {
	if len(waiters) == 0 {
		return
	}
	c.deliverQueue = append(c.deliverQueue, pluginImageDelivery{
		waiters: waiters,
		img:     img,
		err:     err,
	})
	c.ensureDispatcherLocked()
	select {
	case c.deliverSignal <- struct{}{}:
	default:
	}
}

func (c *PluginImageCache) ensureDispatcherLocked() {
	if c.deliverStarted {
		return
	}
	if c.deliverSignal == nil {
		c.deliverSignal = make(chan struct{}, 1)
	}
	c.deliverStarted = true
	sig := c.deliverSignal
	go func() {
		for {
			c.mu.Lock()
			if len(c.deliverQueue) > 0 {
				item := c.deliverQueue[0]
				c.deliverQueue[0] = pluginImageDelivery{}
				c.deliverQueue = c.deliverQueue[1:]
				if len(c.deliverQueue) == 0 {
					c.deliverQueue = nil
				}
				img, err := item.img, item.err
				if c.closed {
					img, err = nil, errPluginImageCacheClosed
				}
				c.mu.Unlock()
				for _, w := range item.waiters {
					if w != nil {
						w(img, err)
					}
				}
				continue
			}
			if c.closed && c.workersDone {
				c.deliverStarted = false
				c.mu.Unlock()
				return
			}
			c.mu.Unlock()
			<-sig
		}
	}()
}

func (c *PluginImageCache) ensureWorkersLocked() {
	if c.workersStarted || c.closed {
		return
	}
	c.workersStarted = true
	bgCtx := c.bgCtx
	jobs := c.jobs
	for range pluginImageMaxConcurrency {
		c.workerWG.Go(func() {
			for {
				select {
				case <-bgCtx.Done():
					return
				case job := <-jobs:
					if bgCtx.Err() != nil {
						c.finishJob(job, nil, 0, nil, errPluginImageCacheClosed)
						return
					}
					img, byteSize, hops, fetchErr := c.downloadAndDecodeCtx(bgCtx, job.cleanURL, job.allowedHosts, job.enforceHosts)
					c.finishJob(job, img, byteSize, hops, fetchErr)
				}
			}
		})
	}
}

func (c *PluginImageCache) finishJob(job pluginImageFetchJob, img image.Image, byteSize int, hops []string, fetchErr error) {
	c.mu.Lock()
	waiters := c.inflight[job.policyKey]
	delete(c.inflight, job.policyKey)
	if c.closed {
		img, fetchErr = nil, errPluginImageCacheClosed
	} else if fetchErr == nil && img != nil {
		c.insertLocked(job.cleanURL, img, byteSize, hops)
	}
	c.enqueueDeliveryLocked(waiters, img, fetchErr)
	c.mu.Unlock()
}

func sanitizePluginImageError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, errPluginImageRedirectBlocked):
		return errPluginImageRedirectBlocked
	case errors.Is(err, netguard.ErrBlockedOutboundIP):
		return netguard.ErrBlockedOutboundIP
	case errors.Is(err, netguard.ErrBlockedRedirect):
		return netguard.ErrBlockedRedirect
	case errors.Is(err, netguard.ErrInvalidOutboundURL):
		return netguard.ErrInvalidOutboundURL
	case errors.Is(err, errPluginImageCacheClosed):
		return errPluginImageCacheClosed
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return errors.New("image fetch timed out")
	case errors.Is(err, context.Canceled):
		return errors.New("image fetch canceled")
	default:
		return errors.New("image fetch failed")
	}
}

func pluginImagePolicyKey(cleanURL string, allowedHosts []string, enforceHosts bool) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(len(cleanURL)))
	b.WriteByte(':')
	b.WriteString(cleanURL)
	if !enforceHosts {
		b.WriteString("|any")
		return b.String()
	}
	norm := make([]string, 0, len(allowedHosts))
	for _, h := range allowedHosts {
		if t := strings.ToLower(strings.TrimSpace(h)); t != "" {
			norm = append(norm, t)
		}
	}
	slices.Sort(norm)
	norm = slices.Compact(norm)
	b.WriteString("|allow")
	for _, h := range norm {
		b.WriteByte('|')
		b.WriteString(strconv.Itoa(len(h)))
		b.WriteByte(':')
		b.WriteString(h)
	}
	return b.String()
}

func redirectChainAllowed(hops, allowedHosts []string) bool {
	for _, hop := range hops {
		if !pluginhost.IsHostAllowed(hop, allowedHosts) {
			return false
		}
	}
	return true
}

func (c *PluginImageCache) checkLockedHit(cleanURL string, allowedHosts []string, enforceHosts bool) (img image.Image, handled bool, err error) {
	if c.closed {
		return nil, true, errPluginImageCacheClosed
	}
	if el, ok := c.items[cleanURL]; ok {
		entry := el.Value.(*cachedPluginImage)
		if enforceHosts && !redirectChainAllowed(entry.redirectAuthorities, allowedHosts) {
			return nil, true, errPluginImageRedirectBlocked
		}
		c.lru.MoveToFront(el)
		return entry.img, true, nil
	}
	return nil, false, nil
}

// Fetch resolves rawURL (synchronously from LRU if cached, otherwise off-thread) and invokes cb.
func (c *PluginImageCache) Fetch(rawURL string, allowedHosts []string, enforceHosts bool, cb func(image.Image, error)) {
	cleanURL := strings.TrimSpace(rawURL)
	if cleanURL == "" {
		if cb != nil {
			cb(nil, errors.New("empty image URL"))
		}
		return
	}
	u, err := netguard.ValidateOutboundURL(cleanURL, !c.allowHTTP)
	if err != nil {
		if cb != nil {
			cb(nil, err)
		}
		return
	}
	cleanURL = u.String()
	scheme := strings.ToLower(u.Scheme)
	if scheme == "http" && (!c.allowHTTP || (u.Hostname() != "127.0.0.1" && !strings.EqualFold(u.Hostname(), "localhost"))) {
		if cb != nil {
			cb(nil, errors.New("plugin image URLs must use https://"))
		}
		return
	}
	if enforceHosts && !pluginhost.IsHostAllowed(cleanURL, allowedHosts) {
		if cb != nil {
			cb(nil, errors.New("image host blocked by plugin allowed_hosts"))
		}
		return
	}

	c.mu.Lock()
	if img, handled, hitErr := c.checkLockedHit(cleanURL, allowedHosts, enforceHosts); handled {
		c.mu.Unlock()
		if cb != nil {
			cb(img, hitErr)
		}
		return
	}
	c.mu.Unlock()

	policyKey := pluginImagePolicyKey(cleanURL, allowedHosts, enforceHosts)

	c.mu.Lock()
	if img, handled, hitErr := c.checkLockedHit(cleanURL, allowedHosts, enforceHosts); handled {
		c.mu.Unlock()
		if cb != nil {
			cb(img, hitErr)
		}
		return
	}
	if waiters, pending := c.inflight[policyKey]; pending {
		if cb != nil {
			if len(waiters) >= pluginImageMaxWaiters {
				c.mu.Unlock()
				cb(nil, errPluginImageWaitersFull)
				return
			}
			c.inflight[policyKey] = append(waiters, cb)
		}
		c.mu.Unlock()
		return
	}
	if len(c.deliverQueue)+len(c.inflight) >= pluginImageMaxOutstanding {
		c.mu.Unlock()
		if cb != nil {
			cb(nil, errPluginImageQueueFull)
		}
		return
	}
	var allowedCopy []string
	if enforceHosts {
		allowedCopy = slices.Clone(allowedHosts)
	}
	c.ensureWorkersLocked()
	job := pluginImageFetchJob{
		cleanURL:     cleanURL,
		policyKey:    policyKey,
		allowedHosts: allowedCopy,
		enforceHosts: enforceHosts,
	}
	select {
	case c.jobs <- job:
		var cbs []func(image.Image, error)
		if cb != nil {
			cbs = []func(image.Image, error){cb}
		}
		c.inflight[policyKey] = cbs
		c.mu.Unlock()
	default:
		c.mu.Unlock()
		if cb != nil {
			cb(nil, errPluginImageQueueFull)
		}
	}
}

func (c *PluginImageCache) downloadAndDecode(rawURL string, allowedHosts []string, enforceHosts bool) (image.Image, int, []string, error) {
	parent := context.Background()
	if c.bgCtx != nil {
		parent = c.bgCtx
	}
	return c.downloadAndDecodeCtx(parent, rawURL, allowedHosts, enforceHosts)
}

func (c *PluginImageCache) downloadAndDecodeCtx(parentCtx context.Context, rawURL string, allowedHosts []string, enforceHosts bool) (image.Image, int, []string, error) {
	ctx, cancel := context.WithTimeout(parentCtx, pluginImageFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, nil, sanitizePluginImageError(err)
	}
	execClient := *c.client
	var origCheckRedirect func(req *http.Request, via []*http.Request) error
	if !c.isDefaultClient {
		origCheckRedirect = execClient.CheckRedirect
	}
	var hops []string
	execClient.CheckRedirect = netguard.NewSafeCheckRedirect(netguard.SafeClientOptions{
		MaxRedirects: 5,
		RequireHTTPS: !c.allowHTTP,
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if origCheckRedirect != nil {
				if err := origCheckRedirect(nextReq, via); err != nil {
					return err
				}
			}
			hopURL := nextReq.URL.String()
			if enforceHosts && !pluginhost.IsHostAllowed(hopURL, allowedHosts) {
				return errPluginImageRedirectBlocked
			}
			canonHost, cErr := netguard.CanonicalHost(nextReq.URL.Hostname())
			if cErr != nil {
				return fmt.Errorf("%w: invalid redirect host", netguard.ErrBlockedRedirect)
			}
			authHost := canonHost
			if port := nextReq.URL.Port(); port != "" {
				authHost = net.JoinHostPort(canonHost, port)
			} else if strings.Contains(canonHost, ":") {
				authHost = "[" + canonHost + "]"
			}
			auth := strings.ToLower(nextReq.URL.Scheme) + "://" + authHost
			if !slices.Contains(hops, auth) {
				hops = append(hops, auth)
			}
			return nil
		},
	})
	resp, err := execClient.Do(req)
	if err != nil {
		return nil, 0, nil, sanitizePluginImageError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, nil, fmt.Errorf("image HTTP error: %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, pluginImageMaxDownloadSize+1))
	if err != nil {
		return nil, 0, nil, sanitizePluginImageError(err)
	}
	if len(data) > pluginImageMaxDownloadSize {
		return nil, 0, nil, errors.New("image exceeds 4 MiB limit")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > pluginImageMaxSrcDim || cfg.Height > pluginImageMaxSrcDim ||
		int64(cfg.Width)*int64(cfg.Height) > pluginImageMaxSrcPixels {
		return nil, 0, nil, errors.New("image dimensions exceed allowed bounds")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, nil, errors.New("image decode failed")
	}
	img = downscalePluginImage(img, pluginImageMaxDim)
	bounds := img.Bounds()
	approxBytes := max(bounds.Dx()*bounds.Dy()*4, 1)
	return img, approxBytes, hops, nil
}

// downscalePluginImage scales src down proportionally using bilinear filtering whenever either
// dimension exceeds maxDim and normalizes the result to *image.RGBA so Fyne's GL uploader takes
// the zero-copy TexImage2D fast path.
func downscalePluginImage(src image.Image, maxDim int) image.Image {
	if src == nil || maxDim <= 0 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return src
	}
	if w <= maxDim && h <= maxDim {
		return imageToRGBA(src)
	}
	var dstW, dstH int
	if w >= h {
		dstW = maxDim
		dstH = max(1, h*maxDim/w)
	} else {
		dstH = maxDim
		dstW = max(1, w*maxDim/h)
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xdraw.BiLinear.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	return dst
}

func (c *PluginImageCache) insertLocked(key string, img image.Image, size int, redirectAuthorities []string) {
	if existing, ok := c.items[key]; ok {
		c.lru.Remove(existing)
		c.totalBytes -= existing.Value.(*cachedPluginImage).size
		delete(c.items, key)
	}
	el := c.lru.PushFront(&cachedPluginImage{
		key:                 key,
		img:                 img,
		size:                size,
		redirectAuthorities: slices.Clone(redirectAuthorities),
	})
	c.items[key] = el
	c.totalBytes += size

	for len(c.items) > pluginImageCacheMaxEntries || c.totalBytes > pluginImageCacheMaxBytes {
		back := c.lru.Back()
		if back == nil {
			break
		}
		evicted := c.lru.Remove(back).(*cachedPluginImage)
		delete(c.items, evicted.key)
		c.totalBytes -= evicted.size
	}
}

func resolvePluginIcon(name string) fyne.Resource {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "none":
		return nil
	case "play", "media_play":
		return theme.MediaPlayIcon()
	case "pause", "media_pause":
		return theme.MediaPauseIcon()
	case "stop", "media_stop":
		return theme.MediaStopIcon()
	case "skip", "next", "fast_forward", "media_fast_forward":
		return theme.MediaFastForwardIcon()
	case "prev", "rewind", "media_rewind", "media_fast_rewind":
		return theme.MediaFastRewindIcon()
	case "music", "audio", "song":
		return theme.MediaMusicIcon()
	case "video":
		return theme.MediaVideoIcon()
	case "record":
		return theme.MediaRecordIcon()
	case "volume", "volume_up":
		return theme.VolumeUpIcon()
	case "volume_down":
		return theme.VolumeDownIcon()
	case "mute", "volume_mute":
		return theme.VolumeMuteIcon()
	case "search":
		return theme.SearchIcon()
	case "add", "plus", "content_add":
		return theme.ContentAddIcon()
	case "remove", "minus":
		return theme.ContentRemoveIcon()
	case "delete", "trash":
		return theme.DeleteIcon()
	case "refresh", "reload":
		return theme.ViewRefreshIcon()
	case "settings", "gear":
		return theme.SettingsIcon()
	case "info":
		return theme.InfoIcon()
	case "warning":
		return theme.WarningIcon()
	case "error":
		return theme.ErrorIcon()
	case "check", "confirm", "approve":
		return theme.ConfirmIcon()
	case "close", "cancel":
		return theme.CancelIcon()
	case "folder", "folder_open":
		return theme.FolderOpenIcon()
	case "save", "document_save":
		return theme.DocumentSaveIcon()
	case "document", "logs":
		return theme.DocumentIcon()
	case "history":
		return theme.HistoryIcon()
	case "list", "queue":
		return theme.ListIcon()
	case "visibility", "overlay", "eye":
		return theme.VisibilityIcon()
	case "account", "user":
		return theme.AccountIcon()
	case "computer", "monitor":
		return theme.ComputerIcon()
	case "home":
		return theme.HomeIcon()
	case "help":
		return theme.HelpIcon()
	case "download":
		return theme.DownloadIcon()
	case "upload":
		return theme.UploadIcon()
	case "up", "arrow_up", "bump":
		return theme.MoveUpIcon()
	case "down", "arrow_down":
		return theme.MoveDownIcon()
	case "clear", "content_clear":
		return theme.ContentClearIcon()
	case "storage":
		return theme.StorageIcon()
	default:
		return theme.GridIcon()
	}
}
