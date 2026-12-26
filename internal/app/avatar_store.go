package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	avatarStoreMaxBytes   = 2 * 1024 * 1024 // 2 MiB
	avatarStoreMaxDim     = 4096
	avatarThumbSize       = 96
	avatarFailCooldown    = 5 * time.Minute
	avatarMaxLiveURLs     = 4096
	avatarMaxFullMem      = 128
	avatarMaxThumbMem     = 256
	avatarWarmConcurrency = 4
)

type cachedAvatarBytes struct {
	data        []byte
	contentType string
	etag        string
	seq         uint64
}

type rememberedAvatarURL struct {
	url string
	seq uint64
}

type avatarInFlight struct {
	done chan struct{}
	full cachedAvatarBytes
	thmb cachedAvatarBytes
	ok   bool
}

// AvatarStore caches viewer avatars locally in two variants — full-size validated image
// bytes and a reduced <=96x96 PNG thumbnail — shared across OBS overlays, plugins, and the UI.
// When cacheDir is empty it operates purely in memory (used in isolated tests).
type AvatarStore struct {
	mu              sync.Mutex
	cacheDir        string
	httpClient      *http.Client
	isDefaultClient bool
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	sem             chan struct{}

	liveURLs  map[string]rememberedAvatarURL
	cachedURL map[string]string
	fullMem   map[string]cachedAvatarBytes
	thumbMem  map[string]cachedAvatarBytes
	failedAt  map[string]time.Time
	inFlight  map[string]*avatarInFlight
	accessSeq uint64
	closed    bool
}

// NewAvatarStore constructs an AvatarStore writing under cacheDir/{full,thumb} when cacheDir != "".
func NewAvatarStore(cacheDir string, client *http.Client) *AvatarStore {
	isDefault := client == nil
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	cleanDir := strings.TrimSpace(cacheDir)
	if cleanDir != "" {
		_ = os.MkdirAll(filepath.Join(cleanDir, "full"), 0o755)
		_ = os.MkdirAll(filepath.Join(cleanDir, "thumb"), 0o755)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &AvatarStore{
		cacheDir:        cleanDir,
		httpClient:      client,
		isDefaultClient: isDefault,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		sem:             make(chan struct{}, avatarWarmConcurrency),
		liveURLs:        make(map[string]rememberedAvatarURL),
		cachedURL:       make(map[string]string),
		fullMem:         make(map[string]cachedAvatarBytes),
		thumbMem:        make(map[string]cachedAvatarBytes),
		failedAt:        make(map[string]time.Time),
		inFlight:        make(map[string]*avatarInFlight),
	}
}

// SetHTTPClient overrides the HTTP client used for upstream avatar fetches (used in tests).
func (s *AvatarStore) SetHTTPClient(client *http.Client) {
	if s == nil || client == nil {
		return
	}
	s.mu.Lock()
	s.httpClient = client
	s.isDefaultClient = false
	s.mu.Unlock()
}

// Close cancels any in-flight background warm operations.
func (s *AvatarStore) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cancel := s.bgCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// BuildLocalAvatarURL returns the same-origin TownCrier avatar endpoint for supported platforms.
func BuildLocalAvatarURL(platform, channel, username string) string {
	plat := strings.ToLower(strings.TrimSpace(platform))
	switch plat {
	case "twitch", "youtube", "tiktok", "kick":
	default:
		return ""
	}
	user := strings.TrimPrefix(strings.TrimSpace(username), "@")
	if user == "" {
		return ""
	}
	q := url.Values{}
	q.Set("platform", plat)
	q.Set("user", user)
	if ch := strings.TrimSpace(channel); ch != "" {
		q.Set("channel", ch)
	}
	return "/api/overlay/avatar?" + q.Encode()
}

func normalizeAvatarPlatformUser(platform, username string) (plat, user, stem string, ok bool) {
	plat = strings.ToLower(strings.TrimSpace(platform))
	switch plat {
	case "twitch", "youtube", "tiktok", "kick":
	default:
		return "", "", "", false
	}
	user = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if user == "" {
		return "", "", "", false
	}
	key := plat + ":" + strings.ToLower(user)
	sum := sha256.Sum256([]byte(key))
	return plat, user, hex.EncodeToString(sum[:16]), true
}

func isHTTPURL(raw string) bool {
	u := strings.TrimSpace(raw)
	return strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
}

func (s *AvatarStore) storeLiveURLLocked(stem, liveURL string) {
	s.accessSeq++
	s.liveURLs[stem] = rememberedAvatarURL{url: liveURL, seq: s.accessSeq}
	for len(s.liveURLs) > avatarMaxLiveURLs {
		var oldestKey string
		var oldestSeq uint64
		for k, v := range s.liveURLs {
			if k == stem {
				continue
			}
			if oldestKey == "" || v.seq < oldestSeq {
				oldestKey = k
				oldestSeq = v.seq
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.liveURLs, oldestKey)
	}
}

func storeAvatarBytesLRU(m map[string]cachedAvatarBytes, limit int, stem string, entry cachedAvatarBytes) {
	m[stem] = entry
	for len(m) > limit {
		var oldestKey string
		var oldestSeq uint64
		for k, v := range m {
			if k == stem {
				continue
			}
			if oldestKey == "" || v.seq < oldestSeq {
				oldestKey = k
				oldestSeq = v.seq
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m, oldestKey)
	}
}

func (s *AvatarStore) storeVariantsLocked(stem string, full, thumb cachedAvatarBytes, sourceURL string) {
	if len(full.data) > 0 {
		s.accessSeq++
		full.seq = s.accessSeq
		storeAvatarBytesLRU(s.fullMem, avatarMaxFullMem, stem, full)
	}
	if len(thumb.data) > 0 {
		s.accessSeq++
		thumb.seq = s.accessSeq
		storeAvatarBytesLRU(s.thumbMem, avatarMaxThumbMem, stem, thumb)
	}
	if sourceURL != "" {
		s.cachedURL[stem] = sourceURL
	}
	delete(s.failedAt, stem)
}

// Remember records an upstream avatar URL and schedules a non-blocking local cache warm if needed.
func (s *AvatarStore) Remember(platform, user, liveURL string) {
	if s == nil {
		return
	}
	_, _, stem, ok := normalizeAvatarPlatformUser(platform, user)
	if !ok {
		return
	}
	cleanURL := strings.TrimSpace(liveURL)
	if !isHTTPURL(cleanURL) {
		return
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	prevURL := s.liveURLs[stem].url
	s.storeLiveURLLocked(stem, cleanURL)
	if prevURL != cleanURL {
		delete(s.failedAt, stem)
	}
	if s.isDefaultClient && testing.Testing() {
		s.mu.Unlock()
		return
	}
	if s.cachedURL[stem] == cleanURL {
		s.mu.Unlock()
		return
	}
	if _, alreadyFull := s.fullMem[stem]; alreadyFull && prevURL == cleanURL {
		s.mu.Unlock()
		return
	}
	if failAt, failed := s.failedAt[stem]; failed && time.Since(failAt) < avatarFailCooldown {
		s.mu.Unlock()
		return
	}
	if _, pending := s.inFlight[stem]; pending {
		s.mu.Unlock()
		return
	}
	// If disk already has this avatar and the URL didn't change, don't re-download.
	if s.cacheDir != "" && prevURL == "" && s.diskHasFull(stem) {
		s.mu.Unlock()
		return
	}
	flight := &avatarInFlight{done: make(chan struct{})}
	s.inFlight[stem] = flight
	bgCtx := s.bgCtx
	s.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(bgCtx, 10*time.Second)
		defer cancel()
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		case <-ctx.Done():
			s.finishFlight(stem, flight, cachedAvatarBytes{}, cachedAvatarBytes{}, "", false)
			return
		}
		full, thumb, fetched := s.downloadAndCache(ctx, stem, cleanURL)
		s.finishFlight(stem, flight, full, thumb, cleanURL, fetched)
	}()
}

// Has reports whether an avatar URL or cached file is known for the given platform/user.
func (s *AvatarStore) Has(platform, user string) bool {
	if s == nil {
		return false
	}
	_, _, stem, ok := normalizeAvatarPlatformUser(platform, user)
	if !ok {
		return false
	}
	s.mu.Lock()
	if _, found := s.liveURLs[stem]; found {
		s.mu.Unlock()
		return true
	}
	if _, found := s.fullMem[stem]; found {
		s.mu.Unlock()
		return true
	}
	if _, found := s.thumbMem[stem]; found {
		s.mu.Unlock()
		return true
	}
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if cacheDir == "" {
		return false
	}
	if s.diskHasFull(stem) {
		return true
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "thumb", stem+".png")); err == nil {
		return true
	}
	return false
}

// GetOrFetch returns the requested avatar variant ("full" or "thumb"), fetching and caching it
// from the remembered live URL, fallbackLiveURL, or resolveFn on a local miss.
func (s *AvatarStore) GetOrFetch(ctx context.Context, platform, user, size, fallbackLiveURL string, resolveFn func(context.Context) string) (data []byte, contentType, etag string, ok bool) {
	if s == nil {
		return nil, "", "", false
	}
	_, _, stem, valid := normalizeAvatarPlatformUser(platform, user)
	if !valid {
		return nil, "", "", false
	}
	wantThumb := strings.EqualFold(strings.TrimSpace(size), "thumb")

	// 1. In-memory LRU hit.
	s.mu.Lock()
	if wantThumb {
		if entry, found := s.thumbMem[stem]; found && len(entry.data) > 0 {
			s.accessSeq++
			entry.seq = s.accessSeq
			s.thumbMem[stem] = entry
			s.mu.Unlock()
			return entry.data, entry.contentType, entry.etag, true
		}
	} else {
		if entry, found := s.fullMem[stem]; found && len(entry.data) > 0 {
			s.accessSeq++
			entry.seq = s.accessSeq
			s.fullMem[stem] = entry
			s.mu.Unlock()
			return entry.data, entry.contentType, entry.etag, true
		}
	}
	cacheDir := s.cacheDir
	remembered := s.liveURLs[stem].url
	s.mu.Unlock()

	// 2. Disk hit (or local thumb generation from cached full image).
	if cacheDir != "" {
		if wantThumb {
			if entry, found := s.readThumbFromDisk(stem); found {
				s.mu.Lock()
				s.accessSeq++
				entry.seq = s.accessSeq
				storeAvatarBytesLRU(s.thumbMem, avatarMaxThumbMem, stem, entry)
				s.mu.Unlock()
				return entry.data, entry.contentType, entry.etag, true
			}
		}
		if fullEntry, found := s.readFullFromDisk(stem); found {
			var thumbEntry cachedAvatarBytes
			if wantThumb {
				if srcImg, _, decErr := image.Decode(bytes.NewReader(fullEntry.data)); decErr == nil && srcImg != nil {
					if tb := encodeThumbPNG(srcImg); len(tb) > 0 {
						thumbEntry = cachedAvatarBytes{
							data:        tb,
							contentType: "image/png",
							etag:        computeETag(tb),
						}
						writeAtomicFile(filepath.Join(cacheDir, "thumb", stem+".png"), tb)
					}
				}
			}
			s.mu.Lock()
			s.storeVariantsLocked(stem, fullEntry, thumbEntry, "")
			s.mu.Unlock()
			if wantThumb {
				if len(thumbEntry.data) > 0 {
					return thumbEntry.data, thumbEntry.contentType, thumbEntry.etag, true
				}
				return fullEntry.data, fullEntry.contentType, fullEntry.etag, true
			}
			return fullEntry.data, fullEntry.contentType, fullEntry.etag, true
		}
	}

	// 3. Resolve upstream URL.
	targetURL := remembered
	if !isHTTPURL(targetURL) {
		targetURL = strings.TrimSpace(fallbackLiveURL)
	}
	if !isHTTPURL(targetURL) && resolveFn != nil {
		targetURL = strings.TrimSpace(resolveFn(ctx))
	}
	if !isHTTPURL(targetURL) {
		return nil, "", "", false
	}

	// 4. Single-flight fetch.
	s.mu.Lock()
	if s.isDefaultClient && testing.Testing() {
		s.mu.Unlock()
		return nil, "", "", false
	}
	if s.liveURLs[stem].url != targetURL {
		s.storeLiveURLLocked(stem, targetURL)
		delete(s.failedAt, stem)
	}
	if failAt, failed := s.failedAt[stem]; failed && time.Since(failAt) < avatarFailCooldown {
		s.mu.Unlock()
		return nil, "", "", false
	}
	if existing, pending := s.inFlight[stem]; pending {
		s.mu.Unlock()
		select {
		case <-existing.done:
			return pickAvatarVariant(existing.full, existing.thmb, wantThumb, existing.ok)
		case <-ctx.Done():
			return nil, "", "", false
		}
	}
	flight := &avatarInFlight{done: make(chan struct{})}
	s.inFlight[stem] = flight
	s.mu.Unlock()

	full, thumb, fetched := s.downloadAndCache(ctx, stem, targetURL)
	s.finishFlight(stem, flight, full, thumb, targetURL, fetched)
	return pickAvatarVariant(full, thumb, wantThumb, fetched)
}

func pickAvatarVariant(full, thumb cachedAvatarBytes, wantThumb, ok bool) ([]byte, string, string, bool) {
	if !ok {
		return nil, "", "", false
	}
	if wantThumb && len(thumb.data) > 0 {
		return thumb.data, thumb.contentType, thumb.etag, true
	}
	if len(full.data) > 0 {
		return full.data, full.contentType, full.etag, true
	}
	return nil, "", "", false
}

func (s *AvatarStore) finishFlight(stem string, flight *avatarInFlight, full, thumb cachedAvatarBytes, sourceURL string, ok bool) {
	flight.full = full
	flight.thmb = thumb
	flight.ok = ok

	s.mu.Lock()
	if ok {
		s.storeVariantsLocked(stem, full, thumb, sourceURL)
	} else {
		s.failedAt[stem] = time.Now()
	}
	if cur, exists := s.inFlight[stem]; exists && cur == flight {
		delete(s.inFlight, stem)
	}
	s.mu.Unlock()
	close(flight.done)
}

func (s *AvatarStore) downloadAndCache(ctx context.Context, stem, targetURL string) (full, thumb cachedAvatarBytes, ok bool) {
	s.mu.Lock()
	client := s.httpClient
	cacheDir := s.cacheDir
	s.mu.Unlock()
	if client == nil {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}
	req.Header.Set("User-Agent", "TownCrier/1.0")
	req.Header.Set("Accept", "image/png,image/webp,image/jpeg,image/gif,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}

	limited, err := io.ReadAll(io.LimitReader(resp.Body, avatarStoreMaxBytes+1))
	if err != nil || len(limited) == 0 || len(limited) > avatarStoreMaxBytes {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(limited))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > avatarStoreMaxDim || cfg.Height > avatarStoreMaxDim {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}
	contentType, ext := avatarFormatMeta(format)
	if contentType == "" {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}

	srcImg, _, err := image.Decode(bytes.NewReader(limited))
	if err != nil || srcImg == nil {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}

	full = cachedAvatarBytes{
		data:        limited,
		contentType: contentType,
		etag:        computeETag(limited),
	}
	if tb := encodeThumbPNG(srcImg); len(tb) > 0 {
		thumb = cachedAvatarBytes{
			data:        tb,
			contentType: "image/png",
			etag:        computeETag(tb),
		}
	}

	if cacheDir != "" {
		writeAtomicFile(filepath.Join(cacheDir, "full", stem+ext), full.data)
		if len(thumb.data) > 0 {
			writeAtomicFile(filepath.Join(cacheDir, "thumb", stem+".png"), thumb.data)
		}
	}
	return full, thumb, true
}

func avatarFormatMeta(format string) (contentType, ext string) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "png":
		return "image/png", ".png"
	case "jpeg", "jpg":
		return "image/jpeg", ".jpg"
	case "gif":
		return "image/gif", ".gif"
	case "webp":
		return "image/webp", ".webp"
	default:
		return "", ""
	}
}

func computeETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func encodeThumbPNG(src image.Image) []byte {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	dstW, dstH := w, h
	if w > avatarThumbSize || h > avatarThumbSize {
		if w >= h {
			dstW = avatarThumbSize
			dstH = max(1, (h*avatarThumbSize+w/2)/w)
		} else {
			dstH = avatarThumbSize
			dstW = max(1, (w*avatarThumbSize+h/2)/h)
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil
	}
	return buf.Bytes()
}

func writeAtomicFile(path string, data []byte) {
	if path == "" || len(data) == 0 {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

var avatarDiskExts = []struct {
	ext         string
	contentType string
}{
	{".png", "image/png"},
	{".jpg", "image/jpeg"},
	{".webp", "image/webp"},
	{".gif", "image/gif"},
}

func (s *AvatarStore) diskHasFull(stem string) bool {
	if s.cacheDir == "" {
		return false
	}
	for _, spec := range avatarDiskExts {
		if _, err := os.Stat(filepath.Join(s.cacheDir, "full", stem+spec.ext)); err == nil {
			return true
		}
	}
	return false
}

func (s *AvatarStore) readFullFromDisk(stem string) (cachedAvatarBytes, bool) {
	if s.cacheDir == "" {
		return cachedAvatarBytes{}, false
	}
	for _, spec := range avatarDiskExts {
		p := filepath.Join(s.cacheDir, "full", stem+spec.ext)
		data, err := os.ReadFile(p)
		if err != nil || len(data) == 0 || len(data) > avatarStoreMaxBytes {
			continue
		}
		if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data)); decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			continue
		}
		return cachedAvatarBytes{
			data:        data,
			contentType: spec.contentType,
			etag:        computeETag(data),
		}, true
	}
	return cachedAvatarBytes{}, false
}

func (s *AvatarStore) readThumbFromDisk(stem string) (cachedAvatarBytes, bool) {
	if s.cacheDir == "" {
		return cachedAvatarBytes{}, false
	}
	p := filepath.Join(s.cacheDir, "thumb", stem+".png")
	data, err := os.ReadFile(p)
	if err != nil || len(data) == 0 || len(data) > avatarStoreMaxBytes {
		return cachedAvatarBytes{}, false
	}
	if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data)); decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return cachedAvatarBytes{}, false
	}
	return cachedAvatarBytes{
		data:        data,
		contentType: "image/png",
		etag:        computeETag(data),
	}, true
}
