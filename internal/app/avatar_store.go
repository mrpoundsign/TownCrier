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
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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

	avatarDefaultRefreshTTL     = 24 * time.Hour
	avatarDefaultMaxInactiveAge = 30 * 24 * time.Hour
	avatarDefaultMaxDiskBytes   = int64(200 * 1024 * 1024) // 200 MiB
	avatarPruneTargetPct        = 85
	avatarDefaultPruneInterval  = 6 * time.Hour
	avatarTouchThrottle         = 1 * time.Hour
	avatarTempFileMaxAge        = 1 * time.Hour
)

type cachedAvatarBytes struct {
	data        []byte
	contentType string
	etag        string
	fetchedAt   time.Time
	seq         uint64
}

type rememberedAvatarURL struct {
	url string
	seq uint64
}

type rememberedNormURL struct {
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
//
// Disk layout under cacheDir:
//   - full/<stem>.<ext>  — validated original bytes; ModTime is strictly fetchedAt (refresh TTL).
//   - thumb/<stem>.png   — <=96x96 PNG thumbnail; ModTime is touched for lastSeen (pruning).
//   - meta/<stem>.url    — normalized source URL; ModTime may also be touched for lastSeen.
type AvatarStore struct {
	mu              sync.Mutex
	cacheDir        string
	httpClient      *http.Client
	isDefaultClient bool
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	sem             chan struct{}

	refreshTTL     time.Duration
	maxInactiveAge time.Duration
	maxDiskBytes   int64
	pruneInterval  time.Duration
	maintStarted   bool

	liveURLs      map[string]rememberedAvatarURL
	cachedNormURL map[string]rememberedNormURL
	lastTouched   map[string]time.Time
	fullMem       map[string]cachedAvatarBytes
	thumbMem      map[string]cachedAvatarBytes
	failedAt      map[string]time.Time
	inFlight      map[string]*avatarInFlight
	accessSeq     uint64
	closed        bool
}

// isDisallowedAvatarIP reports whether ip targets loopback, private, link-local,
// CGNAT, multicast, or unspecified address space that must not be dialed when fetching
// untrusted viewer avatar URLs from chat/gift events.
func isDisallowedAvatarIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// RFC 6598 Carrier-Grade NAT (100.64.0.0/10)
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
	}
	return false
}

func newSafeAvatarHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, err
			}
			for _, ipAddr := range ips {
				if isDisallowedAvatarIP(ipAddr.IP) {
					return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrPermission}
				}
			}
			// Dial the verified literal IP directly to avoid DNS-rebinding TOCTOU.
			var lastErr error
			for _, ipAddr := range ips {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return http.ErrUseLastResponse
			}
			if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
				return os.ErrPermission
			}
			return nil
		},
	}
}

// NewAvatarStore constructs an AvatarStore writing under cacheDir/{full,thumb,meta} when cacheDir != "".
func NewAvatarStore(cacheDir string, client *http.Client) *AvatarStore {
	isDefault := client == nil
	if client == nil {
		client = newSafeAvatarHTTPClient()
	}
	cleanDir := strings.TrimSpace(cacheDir)
	if cleanDir != "" {
		_ = os.MkdirAll(filepath.Join(cleanDir, "full"), 0o755)
		_ = os.MkdirAll(filepath.Join(cleanDir, "thumb"), 0o755)
		_ = os.MkdirAll(filepath.Join(cleanDir, "meta"), 0o755)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &AvatarStore{
		cacheDir:        cleanDir,
		httpClient:      client,
		isDefaultClient: isDefault,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		sem:             make(chan struct{}, avatarWarmConcurrency),
		refreshTTL:      avatarDefaultRefreshTTL,
		maxInactiveAge:  avatarDefaultMaxInactiveAge,
		maxDiskBytes:    avatarDefaultMaxDiskBytes,
		pruneInterval:   avatarDefaultPruneInterval,
		liveURLs:        make(map[string]rememberedAvatarURL),
		cachedNormURL:   make(map[string]rememberedNormURL),
		lastTouched:     make(map[string]time.Time),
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

// SetRetentionPolicy overrides stale-while-revalidate refresh TTL, inactivity age, and total disk budget.
// Zero or negative values disable the corresponding threshold.
func (s *AvatarStore) SetRetentionPolicy(refreshTTL, maxInactiveAge time.Duration, maxDiskBytes int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.refreshTTL = refreshTTL
	s.maxInactiveAge = maxInactiveAge
	s.maxDiskBytes = maxDiskBytes
	s.mu.Unlock()
}

// StartMaintenance launches a single background goroutine that prunes stale avatars on startup
// and periodically thereafter until Close is called. No-op when operating purely in memory.
func (s *AvatarStore) StartMaintenance() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed || s.maintStarted || s.cacheDir == "" || s.pruneInterval <= 0 {
		s.mu.Unlock()
		return
	}
	s.maintStarted = true
	bgCtx := s.bgCtx
	interval := s.pruneInterval
	s.mu.Unlock()

	go func() {
		if removed, freed := s.Prune(); removed > 0 {
			log.Printf("[AvatarStore] Startup prune removed %d inactive/excess avatar entries (%.2f MiB)", removed, float64(freed)/(1024*1024))
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-ticker.C:
				if removed, freed := s.Prune(); removed > 0 {
					log.Printf("[AvatarStore] Periodic prune removed %d inactive/excess avatar entries (%.2f MiB)", removed, float64(freed)/(1024*1024))
				}
			}
		}
	}()
}

// Close cancels any in-flight background warm or maintenance operations.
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

// normalizeAvatarSourceURL strips volatile signing/cache-bust query parameters (such as TikTok
// x-expires / x-signature / lk3s / nonce) so signed-URL rotation does not trigger redundant
// re-downloads while actual avatar asset path changes invalidate immediately across restarts.
func normalizeAvatarSourceURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""

	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			kl := strings.ToLower(k)
			if isVolatileAvatarQueryParam(kl) {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func isVolatileAvatarQueryParam(lowerKey string) bool {
	switch lowerKey {
	case "x-expires", "x-signature", "expires", "signature", "sig",
		"token", "policy", "key-pair-id", "lk3s", "nonce", "t", "v":
		return true
	}
	return strings.HasPrefix(lowerKey, "x-amz-") || strings.HasPrefix(lowerKey, "x-goog-")
}

func (s *AvatarStore) isStaleLocked(fetchedAt time.Time) bool {
	return s.refreshTTL > 0 && !fetchedAt.IsZero() && time.Since(fetchedAt) >= s.refreshTTL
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

func (s *AvatarStore) storeLastTouchedLocked(stem string, now time.Time) {
	s.lastTouched[stem] = now
	for len(s.lastTouched) > avatarMaxLiveURLs {
		var oldestKey string
		var oldestTime time.Time
		for k, ts := range s.lastTouched {
			if k == stem {
				continue
			}
			if oldestKey == "" || ts.Before(oldestTime) {
				oldestKey = k
				oldestTime = ts
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.lastTouched, oldestKey)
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

func (s *AvatarStore) storeCachedNormURLLocked(stem, norm string) {
	if norm == "" {
		return
	}
	s.accessSeq++
	s.cachedNormURL[stem] = rememberedNormURL{url: norm, seq: s.accessSeq}
	for len(s.cachedNormURL) > avatarMaxLiveURLs {
		var oldestKey string
		var oldestSeq uint64
		for k, v := range s.cachedNormURL {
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
		delete(s.cachedNormURL, oldestKey)
	}
}

func (s *AvatarStore) sweepExpiredFailedLocked(now time.Time) {
	for k, ts := range s.failedAt {
		if now.Sub(ts) >= avatarFailCooldown {
			delete(s.failedAt, k)
		}
	}
}

func isHexAvatarStem(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return false
		}
	}
	return true
}

func (s *AvatarStore) storeVariantsLocked(stem string, full, thumb cachedAvatarBytes, normSourceURL string) {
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
	if normSourceURL != "" {
		s.storeCachedNormURLLocked(stem, normSourceURL)
	}
	delete(s.failedAt, stem)
}

// touchLastSeen updates the last-seen timestamp for stem at most once per avatarTouchThrottle.
// Only thumb/<stem>.png (or meta/<stem>.url if thumb is absent) is touched so full/<stem>.* ModTime
// continues to strictly represent fetchedAt for stale-while-revalidate refresh TTL.
func (s *AvatarStore) touchLastSeen(stem string) {
	if s == nil || stem == "" {
		return
	}
	now := time.Now()
	s.mu.Lock()
	cacheDir := s.cacheDir
	if cacheDir == "" || s.closed {
		s.mu.Unlock()
		return
	}
	if last, ok := s.lastTouched[stem]; ok && now.Sub(last) < avatarTouchThrottle {
		s.mu.Unlock()
		return
	}
	s.storeLastTouchedLocked(stem, now)
	s.mu.Unlock()

	thumbPath := filepath.Join(cacheDir, "thumb", stem+".png")
	if err := os.Chtimes(thumbPath, now, now); err == nil {
		return
	}
	metaPath := filepath.Join(cacheDir, "meta", stem+".url")
	_ = os.Chtimes(metaPath, now, now)
}

func (s *AvatarStore) cachedNormURLOrDisk(stem string) string {
	s.mu.Lock()
	norm := s.cachedNormURL[stem].url
	cacheDir := s.cacheDir
	s.mu.Unlock()
	if norm != "" || cacheDir == "" {
		return norm
	}
	diskNorm := readMetaURLFromDisk(cacheDir, stem)
	if diskNorm != "" {
		s.mu.Lock()
		if s.cachedNormURL[stem].url == "" {
			s.storeCachedNormURLLocked(stem, diskNorm)
		}
		norm = s.cachedNormURL[stem].url
		s.mu.Unlock()
	}
	return norm
}

func (s *AvatarStore) scheduleAsyncFetch(stem, targetURL string, resolveFn func(context.Context) string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.isDefaultClient && testing.Testing() {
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
	if !isHTTPURL(targetURL) && resolveFn == nil {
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
		fetchURL := targetURL
		if !isHTTPURL(fetchURL) && resolveFn != nil {
			fetchURL = strings.TrimSpace(resolveFn(ctx))
		}
		if !isHTTPURL(fetchURL) {
			s.finishFlight(stem, flight, cachedAvatarBytes{}, cachedAvatarBytes{}, "", false)
			return
		}
		full, thumb, fetched := s.downloadAndCache(ctx, stem, fetchURL)
		s.finishFlight(stem, flight, full, thumb, normalizeAvatarSourceURL(fetchURL), fetched)
	}()
}

// RememberIfMissing seeds an upstream avatar URL only when the store has no known live URL,
// in-memory entry, or disk file for the viewer. Used for historical event-log backfills so
// older DESC-ordered rows never overwrite a newer live/cached avatar.
func (s *AvatarStore) RememberIfMissing(platform, user, liveURL string) {
	if s == nil || s.Has(platform, user) {
		return
	}
	s.Remember(platform, user, liveURL)
}

// Remember records an upstream avatar URL and schedules a non-blocking local cache warm/refresh
// when the avatar is missing, its normalized source URL changed, or the cached copy is stale.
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
	normNew := normalizeAvatarSourceURL(cleanURL)

	cachedNorm := s.cachedNormURLOrDisk(stem)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	prevURL := s.liveURLs[stem].url
	s.storeLiveURLLocked(stem, cleanURL)

	urlChanged := (cachedNorm != "" && normNew != "" && cachedNorm != normNew) ||
		(prevURL != "" && normalizeAvatarSourceURL(prevURL) != normNew)
	if urlChanged {
		delete(s.failedAt, stem)
	}

	var memFetchedAt time.Time
	hasMemFull := false
	if entry, found := s.fullMem[stem]; found && len(entry.data) > 0 {
		hasMemFull = true
		memFetchedAt = entry.fetchedAt
	}
	cacheDir := s.cacheDir
	stale := hasMemFull && s.isStaleLocked(memFetchedAt)
	s.mu.Unlock()

	if hasMemFull {
		s.touchLastSeen(stem)
		if !urlChanged && !stale {
			return
		}
		s.scheduleAsyncFetch(stem, cleanURL, nil)
		return
	}

	if cacheDir != "" {
		if diskFetchedAt, found := diskFullModTime(cacheDir, stem); found {
			s.touchLastSeen(stem)
			s.mu.Lock()
			diskStale := s.isStaleLocked(diskFetchedAt)
			s.mu.Unlock()
			if !urlChanged && !diskStale {
				return
			}
			s.scheduleAsyncFetch(stem, cleanURL, nil)
			return
		}
	}

	s.scheduleAsyncFetch(stem, cleanURL, nil)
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

// PeekCached returns locally cached avatar bytes ("full" or "thumb") without performing any
// upstream HTTP request. If the cached copy is stale and a live URL is remembered, a background
// stale-while-revalidate refresh is scheduled.
func (s *AvatarStore) PeekCached(platform, user, size string) (data []byte, etag string, ok bool) {
	if s == nil {
		return nil, "", false
	}
	_, _, stem, valid := normalizeAvatarPlatformUser(platform, user)
	if !valid {
		return nil, "", false
	}
	wantThumb := strings.EqualFold(strings.TrimSpace(size), "thumb")

	entry, hit := s.lookupLocalVariant(stem, wantThumb)
	if !hit {
		return nil, "", false
	}
	s.touchLastSeen(stem)

	s.mu.Lock()
	stale := s.isStaleLocked(entry.fetchedAt)
	remembered := s.liveURLs[stem].url
	s.mu.Unlock()
	if stale && isHTTPURL(remembered) {
		s.scheduleAsyncFetch(stem, remembered, nil)
	}
	return entry.data, entry.etag, true
}

func (s *AvatarStore) lookupLocalVariant(stem string, wantThumb bool) (cachedAvatarBytes, bool) {
	// 1. In-memory LRU hit.
	s.mu.Lock()
	if wantThumb {
		if entry, found := s.thumbMem[stem]; found && len(entry.data) > 0 {
			s.accessSeq++
			entry.seq = s.accessSeq
			s.thumbMem[stem] = entry
			s.mu.Unlock()
			return entry, true
		}
	} else {
		if entry, found := s.fullMem[stem]; found && len(entry.data) > 0 {
			s.accessSeq++
			entry.seq = s.accessSeq
			s.fullMem[stem] = entry
			s.mu.Unlock()
			return entry, true
		}
	}
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if cacheDir == "" {
		return cachedAvatarBytes{}, false
	}

	// 2. Disk hit (using full/<stem>.* ModTime strictly as fetchedAt).
	fullModTime, hasFullDisk := diskFullModTime(cacheDir, stem)
	if wantThumb {
		if entry, found := s.readThumbFromDisk(stem); found {
			if hasFullDisk {
				entry.fetchedAt = fullModTime
			}
			s.mu.Lock()
			s.accessSeq++
			entry.seq = s.accessSeq
			storeAvatarBytesLRU(s.thumbMem, avatarMaxThumbMem, stem, entry)
			s.mu.Unlock()
			return entry, true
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
						fetchedAt:   fullEntry.fetchedAt,
					}
					writeAtomicFile(filepath.Join(cacheDir, "thumb", stem+".png"), tb)
				}
			}
		}
		s.mu.Lock()
		s.storeVariantsLocked(stem, fullEntry, thumbEntry, "")
		s.mu.Unlock()
		if wantThumb && len(thumbEntry.data) > 0 {
			return thumbEntry, true
		}
		return fullEntry, true
	}
	return cachedAvatarBytes{}, false
}

// GetOrFetch returns the requested avatar variant ("full" or "thumb"), fetching and caching it
// from the remembered live URL, fallbackLiveURL, or resolveFn on a local miss.
// On a local hit, cached bytes are returned immediately; if stale or the normalized source URL
// changed, a non-blocking background refresh is scheduled (stale-while-revalidate).
func (s *AvatarStore) GetOrFetch(ctx context.Context, platform, user, size, fallbackLiveURL string, resolveFn func(context.Context) string) (data []byte, contentType, etag string, ok bool) {
	if s == nil {
		return nil, "", "", false
	}
	_, _, stem, valid := normalizeAvatarPlatformUser(platform, user)
	if !valid {
		return nil, "", "", false
	}
	wantThumb := strings.EqualFold(strings.TrimSpace(size), "thumb")

	if entry, hit := s.lookupLocalVariant(stem, wantThumb); hit {
		s.touchLastSeen(stem)
		cachedNorm := s.cachedNormURLOrDisk(stem)

		s.mu.Lock()
		stale := s.isStaleLocked(entry.fetchedAt)
		remembered := s.liveURLs[stem].url
		s.mu.Unlock()

		candidateURL := strings.TrimSpace(fallbackLiveURL)
		if !isHTTPURL(candidateURL) {
			candidateURL = remembered
		}
		urlChanged := cachedNorm != "" && isHTTPURL(candidateURL) && normalizeAvatarSourceURL(candidateURL) != cachedNorm
		if urlChanged || stale {
			if urlChanged {
				s.mu.Lock()
				delete(s.failedAt, stem)
				s.mu.Unlock()
			}
			s.scheduleAsyncFetch(stem, candidateURL, resolveFn)
		}
		return entry.data, entry.contentType, entry.etag, true
	}

	// 3. Resolve upstream URL.
	s.mu.Lock()
	remembered := s.liveURLs[stem].url
	s.mu.Unlock()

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
	normTarget := normalizeAvatarSourceURL(targetURL)
	s.mu.Lock()
	if s.isDefaultClient && testing.Testing() {
		s.mu.Unlock()
		return nil, "", "", false
	}
	prevURL := s.liveURLs[stem].url
	if prevURL != targetURL {
		s.storeLiveURLLocked(stem, targetURL)
		if normalizeAvatarSourceURL(prevURL) != normTarget {
			delete(s.failedAt, stem)
		}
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
	s.finishFlight(stem, flight, full, thumb, normTarget, fetched)
	return pickAvatarVariant(full, thumb, wantThumb, fetched)
}

// Invalidate removes a single viewer's cached avatar from memory and disk and clears failure cooldowns.
func (s *AvatarStore) Invalidate(platform, user string) {
	if s == nil {
		return
	}
	_, _, stem, ok := normalizeAvatarPlatformUser(platform, user)
	if !ok {
		return
	}
	s.mu.Lock()
	delete(s.fullMem, stem)
	delete(s.thumbMem, stem)
	delete(s.liveURLs, stem)
	delete(s.cachedNormURL, stem)
	delete(s.failedAt, stem)
	delete(s.lastTouched, stem)
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if cacheDir != "" {
		s.removeStemFiles(cacheDir, stem)
	}
}

// Clear removes all cached viewer avatars from memory and disk (including any legacy flat PNGs).
// Returns the number of files deleted from disk.
func (s *AvatarStore) Clear() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	clear(s.fullMem)
	clear(s.thumbMem)
	clear(s.liveURLs)
	clear(s.cachedNormURL)
	clear(s.failedAt)
	clear(s.lastTouched)
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if cacheDir == "" {
		return 0
	}
	removed := 0
	for _, sub := range []string{"full", "thumb", "meta"} {
		dir := filepath.Join(cacheDir, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			if os.Remove(filepath.Join(dir, ent.Name())) == nil {
				removed++
			}
		}
	}
	// Also clean up any orphaned legacy flat <32-hex>.png / *.tmp files directly inside cacheDir.
	if entries, err := os.ReadDir(cacheDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			ext := strings.ToLower(filepath.Ext(name))
			base := strings.TrimSuffix(name, filepath.Ext(name))
			if (ext == ".png" && isHexAvatarStem(base)) || ext == ".tmp" {
				if os.Remove(filepath.Join(cacheDir, name)) == nil {
					removed++
				}
			}
		}
	}
	return removed
}

type diskStemInfo struct {
	stem     string
	bytes    int64
	lastSeen time.Time
	files    []string
}

// Prune cleans up orphaned legacy flat PNGs, stale temp files, inactive viewer avatars older
// than maxInactiveAge, and oldest-last-seen entries whenever total disk usage exceeds maxDiskBytes
// (pruning down to 85% watermark).
func (s *AvatarStore) Prune() (removedStems int, freedBytes int64) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	cacheDir := s.cacheDir
	maxInactive := s.maxInactiveAge
	maxBytes := s.maxDiskBytes
	activeFlights := make(map[string]struct{}, len(s.inFlight))
	for stem := range s.inFlight {
		activeFlights[stem] = struct{}{}
	}
	s.sweepExpiredFailedLocked(time.Now())
	s.mu.Unlock()
	if cacheDir == "" {
		return 0, 0
	}

	now := time.Now()

	// 1. Remove orphaned legacy flat <32-hex>.png files and stale *.tmp files directly in cacheDir.
	if entries, err := os.ReadDir(cacheDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			ext := strings.ToLower(filepath.Ext(name))
			base := strings.TrimSuffix(name, filepath.Ext(name))
			fullPath := filepath.Join(cacheDir, name)
			info, statErr := ent.Info()
			if ext == ".png" && isHexAvatarStem(base) {
				if os.Remove(fullPath) == nil && statErr == nil {
					freedBytes += info.Size()
				}
			} else if ext == ".tmp" && statErr == nil && now.Sub(info.ModTime()) > avatarTempFileMaxAge {
				if os.Remove(fullPath) == nil {
					freedBytes += info.Size()
				}
			}
		}
	}

	// 2. Scan full/, thumb/, meta/ and group files by stem.
	byStem := make(map[string]*diskStemInfo)
	for _, sub := range []string{"full", "thumb", "meta"} {
		dir := filepath.Join(cacheDir, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			fullPath := filepath.Join(dir, name)
			info, statErr := ent.Info()
			if statErr != nil {
				continue
			}
			if strings.EqualFold(filepath.Ext(name), ".tmp") {
				if now.Sub(info.ModTime()) > avatarTempFileMaxAge {
					if os.Remove(fullPath) == nil {
						freedBytes += info.Size()
					}
				}
				continue
			}
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			if stem == "" {
				continue
			}
			rec := byStem[stem]
			if rec == nil {
				rec = &diskStemInfo{stem: stem}
				byStem[stem] = rec
			}
			rec.bytes += info.Size()
			rec.files = append(rec.files, fullPath)
			if info.ModTime().After(rec.lastSeen) {
				rec.lastSeen = info.ModTime()
			}
		}
	}

	var evicted []string
	var active []*diskStemInfo
	var totalBytes int64

	// 3. Phase 1: remove stems inactive longer than maxInactiveAge (skipping active flights).
	for _, rec := range byStem {
		if _, busy := activeFlights[rec.stem]; busy {
			active = append(active, rec)
			totalBytes += rec.bytes
			continue
		}
		if maxInactive > 0 && now.Sub(rec.lastSeen) > maxInactive {
			for _, f := range rec.files {
				_ = os.Remove(f)
			}
			freedBytes += rec.bytes
			evicted = append(evicted, rec.stem)
			continue
		}
		active = append(active, rec)
		totalBytes += rec.bytes
	}

	// 4. Phase 2: enforce total disk cap by evicting oldest-last-seen down to target watermark.
	if maxBytes > 0 && totalBytes > maxBytes {
		target := (maxBytes * avatarPruneTargetPct) / 100
		slices.SortFunc(active, func(a, b *diskStemInfo) int {
			return a.lastSeen.Compare(b.lastSeen)
		})
		for _, rec := range active {
			if totalBytes <= target {
				break
			}
			if _, busy := activeFlights[rec.stem]; busy {
				continue
			}
			for _, f := range rec.files {
				_ = os.Remove(f)
			}
			totalBytes -= rec.bytes
			freedBytes += rec.bytes
			evicted = append(evicted, rec.stem)
		}
	}

	if len(evicted) > 0 {
		s.mu.Lock()
		for _, stem := range evicted {
			delete(s.fullMem, stem)
			delete(s.thumbMem, stem)
			delete(s.liveURLs, stem)
			delete(s.cachedNormURL, stem)
			delete(s.lastTouched, stem)
			delete(s.failedAt, stem)
		}
		s.mu.Unlock()
	}

	return len(evicted), freedBytes
}

func (s *AvatarStore) removeStemFiles(cacheDir, stem string) {
	for _, spec := range avatarDiskExts {
		_ = os.Remove(filepath.Join(cacheDir, "full", stem+spec.ext))
	}
	_ = os.Remove(filepath.Join(cacheDir, "thumb", stem+".png"))
	_ = os.Remove(filepath.Join(cacheDir, "meta", stem+".url"))
	_ = os.Remove(filepath.Join(cacheDir, stem+".png"))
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

func (s *AvatarStore) finishFlight(stem string, flight *avatarInFlight, full, thumb cachedAvatarBytes, normSourceURL string, ok bool) {
	flight.full = full
	flight.thmb = thumb
	flight.ok = ok

	s.mu.Lock()
	if ok {
		s.storeVariantsLocked(stem, full, thumb, normSourceURL)
		if s.cacheDir != "" {
			s.storeLastTouchedLocked(stem, time.Now())
		}
	} else {
		// Preserve any existing cached avatar on upstream failure; apply retry cooldown.
		now := time.Now()
		s.sweepExpiredFailedLocked(now)
		s.failedAt[stem] = now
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

	now := time.Now()
	full = cachedAvatarBytes{
		data:        limited,
		contentType: contentType,
		etag:        computeETag(limited),
		fetchedAt:   now,
	}
	if tb := encodeThumbPNG(srcImg); len(tb) > 0 {
		thumb = cachedAvatarBytes{
			data:        tb,
			contentType: "image/png",
			etag:        computeETag(tb),
			fetchedAt:   now,
		}
	}

	if cacheDir != "" {
		writeAtomicFile(filepath.Join(cacheDir, "full", stem+ext), full.data)
		// Remove stale files from prior image formats (e.g., .png -> .jpg).
		for _, spec := range avatarDiskExts {
			if spec.ext != ext {
				_ = os.Remove(filepath.Join(cacheDir, "full", stem+spec.ext))
			}
		}
		if len(thumb.data) > 0 {
			writeAtomicFile(filepath.Join(cacheDir, "thumb", stem+".png"), thumb.data)
		}
		if norm := normalizeAvatarSourceURL(targetURL); norm != "" {
			writeAtomicFile(filepath.Join(cacheDir, "meta", stem+".url"), []byte(norm))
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
	tmpFile, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return
	}
	tmpName := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmpFile.Chmod(0o644); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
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

func diskFullModTime(cacheDir, stem string) (time.Time, bool) {
	if cacheDir == "" {
		return time.Time{}, false
	}
	for _, spec := range avatarDiskExts {
		if info, err := os.Stat(filepath.Join(cacheDir, "full", stem+spec.ext)); err == nil {
			return info.ModTime(), true
		}
	}
	return time.Time{}, false
}

func readMetaURLFromDisk(cacheDir, stem string) string {
	if cacheDir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(cacheDir, "meta", stem+".url"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (s *AvatarStore) diskHasFull(stem string) bool {
	_, ok := diskFullModTime(s.cacheDir, stem)
	return ok
}

func (s *AvatarStore) readFullFromDisk(stem string) (cachedAvatarBytes, bool) {
	if s.cacheDir == "" {
		return cachedAvatarBytes{}, false
	}
	for _, spec := range avatarDiskExts {
		p := filepath.Join(s.cacheDir, "full", stem+spec.ext)
		info, statErr := os.Stat(p)
		if statErr != nil || info.Size() <= 0 || info.Size() > avatarStoreMaxBytes {
			continue
		}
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
			fetchedAt:   info.ModTime(),
		}, true
	}
	return cachedAvatarBytes{}, false
}

func (s *AvatarStore) readThumbFromDisk(stem string) (cachedAvatarBytes, bool) {
	if s.cacheDir == "" {
		return cachedAvatarBytes{}, false
	}
	p := filepath.Join(s.cacheDir, "thumb", stem+".png")
	info, statErr := os.Stat(p)
	if statErr != nil || info.Size() <= 0 || info.Size() > avatarStoreMaxBytes {
		return cachedAvatarBytes{}, false
	}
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
		fetchedAt:   info.ModTime(),
	}, true
}
