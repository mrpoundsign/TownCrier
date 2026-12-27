package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

const (
	avatarStoreMaxBytes   = 2 * 1024 * 1024 // 2 MiB
	avatarStoreMaxDim     = 1080
	avatarStoreMaxPixels  = avatarStoreMaxDim * avatarStoreMaxDim
	avatarThumbSize       = 96
	avatarFailCooldown    = 5 * time.Minute
	avatarMaxLiveURLs     = 4096
	avatarMaxFullMem      = 128
	avatarMaxThumbMem     = 256
	avatarWarmConcurrency     = 4
	avatarFetchQueueCap       = 64
	avatarQueueMaxAge         = 30 * time.Second
	avatarNotifyMaxPending    = 256
	avatarNotifyMaxBytes      = 4 * 1024 * 1024
	avatarReconcileRetryDelay = 15 * time.Second
	maxBudgetPrunePasses      = 4
	maxInlineChainedFlights   = 2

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

type failedAvatarAttempt struct {
	at      time.Time
	normURL string
}

type avatarUpdateNotice struct {
	stem            string
	gen             uint64
	thumbData       []byte
	etag            string
	changed         bool
	settledFollowup bool
}

type avatarFetchJob struct {
	stem          string
	flight        *avatarInFlight
	targetURL     string
	resolveFn     func(context.Context) string
	preferResolve bool
	deadline      time.Time
}

type avatarInFlight struct {
	done                 chan struct{}
	doneOnce             sync.Once
	full                 cachedAvatarBytes
	thmb                 cachedAvatarBytes
	ok                   bool
	normURL              string
	startGen             uint64
	pendingURL           string
	pendingResolve       func(context.Context) string
	pendingPreferResolve bool
	hasPending           bool
}

func (f *avatarInFlight) closeDone() {
	if f == nil {
		return
	}
	f.doneOnce.Do(func() { close(f.done) })
}

// AvatarStore caches viewer avatars locally in two variants — full-size validated image
// bytes and a reduced <=96x96 PNG thumbnail — shared across OBS overlays, plugins, and the UI.
// When cacheDir is empty it operates purely in memory (used in isolated tests).
//
// Disk layout under cacheDir:
//   - full/<stem>.<ext>  — validated original bytes; ModTime is strictly fetchedAt (refresh TTL).
//   - thumb/<stem>.png   — <=96x96 PNG thumbnail; ModTime is touched for lastSeen (pruning).
//   - meta/<stem>.url    — normalized source URL; ModTime may also be touched for lastSeen.
//
// Lock order: diskMu is always outer; mu is always inner. diskMu is held during
// local atomic file renames/removals, one-time cold-start reconciliation, and final prune commits —
// never during HTTP or image decoding.
type AvatarStore struct {
	diskMu          sync.Mutex
	mu              sync.Mutex
	cacheDir        string
	httpClient      *http.Client
	isDefaultClient bool
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	closeDone       chan struct{}
	jobs            chan avatarFetchJob
	workersStarted  bool
	workerWG        sync.WaitGroup
	pendingNotices     map[string]avatarUpdateNotice
	pendingOrder       []string
	pendingNoticeBytes int64
	notifyOverflowed   bool
	notifySignal       chan struct{}
	notifyStarted      bool
	notifyWG           sync.WaitGroup

	refreshTTL            time.Duration
	maxInactiveAge        time.Duration
	maxDiskBytes          int64
	pruneInterval         time.Duration
	maintStarted          bool
	pruneMu               sync.Mutex
	pruneWG               sync.WaitGroup
	pruneScheduled        bool
	prunePending          bool
	diskWriteSeq          uint64
	diskWriteEpoch        uint64
	diskBytes             int64
	diskBytesKnown        bool
	diskReconcileFailedAt time.Time

	nextGen       uint64
	clearGen      uint64
	stemGen       map[string]uint64
	liveURLs      map[string]rememberedAvatarURL
	cachedNormURL map[string]rememberedNormURL
	lastTouched   map[string]time.Time
	fullMem       map[string]cachedAvatarBytes
	thumbMem      map[string]cachedAvatarBytes
	failedAt      map[string]failedAvatarAttempt
	inFlight      map[string]*avatarInFlight
	nextSubID     uint64
	updateSubs    map[uint64]func(stem string, thumbData []byte, etag string, changed bool)
	accessSeq     uint64
	closed        bool
}

func newSafeAvatarHTTPClient() *http.Client {
	return netguard.NewSafeHTTPClient(netguard.SafeClientOptions{
		Timeout:               10 * time.Second,
		DialTimeout:           5 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		MaxRedirects:          5,
	})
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
		closeDone:       make(chan struct{}),
		jobs:            make(chan avatarFetchJob, avatarFetchQueueCap),
		pendingNotices:  make(map[string]avatarUpdateNotice),
		notifySignal:    make(chan struct{}, 1),
		refreshTTL:      avatarDefaultRefreshTTL,
		maxInactiveAge:  avatarDefaultMaxInactiveAge,
		maxDiskBytes:    avatarDefaultMaxDiskBytes,
		pruneInterval:   avatarDefaultPruneInterval,
		stemGen:         make(map[string]uint64),
		liveURLs:        make(map[string]rememberedAvatarURL),
		cachedNormURL:   make(map[string]rememberedNormURL),
		lastTouched:     make(map[string]time.Time),
		fullMem:         make(map[string]cachedAvatarBytes),
		thumbMem:        make(map[string]cachedAvatarBytes),
		failedAt:        make(map[string]failedAvatarAttempt),
		inFlight:        make(map[string]*avatarInFlight),
		updateSubs:      make(map[uint64]func(stem string, thumbData []byte, etag string, changed bool)),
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

// SubscribeUpdates registers a callback invoked asynchronously (outside locks) whenever a fetch
// flight settles. changed is true only when a new thumbnail variant with a different ETag was
// published; otherwise thumbData is nil, etag is "", and changed is false so listeners can release
// waiters. If the bounded notification queue overflows, subscribers receive an empty-stem reset
// sentinel (stem == "", thumbData == nil, etag == "", changed == false) so they can flush orphaned
// waiters. Callbacks must not call Close() synchronously because Close() waits for active
// subscriber callbacks to return.
func (s *AvatarStore) SubscribeUpdates(fn func(stem string, thumbData []byte, etag string, changed bool)) func() {
	if s == nil || fn == nil {
		return func() {}
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return func() {}
	}
	s.nextSubID++
	id := s.nextSubID
	if s.updateSubs == nil {
		s.updateSubs = make(map[uint64]func(stem string, thumbData []byte, etag string, changed bool))
	}
	s.updateSubs[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.updateSubs, id)
		s.mu.Unlock()
	}
}

// IsThumbETagCurrent reports whether etag is not known to be superseded by a newer in-memory
// thumbnail cached for stem. Used by subscribers to reject delayed notifications.
func (s *AvatarStore) IsThumbETagCurrent(stem, etag string) bool {
	if s == nil || stem == "" || etag == "" {
		return true
	}
	s.mu.Lock()
	cur := s.thumbMem[stem]
	s.mu.Unlock()
	return len(cur.data) == 0 || cur.etag == "" || cur.etag == etag
}

// HasActiveFlight reports whether a fetch/refresh flight is currently active for stem.
func (s *AvatarStore) HasActiveFlight(stem string) bool {
	if s == nil || stem == "" {
		return false
	}
	s.mu.Lock()
	active := s.inFlight[stem] != nil
	s.mu.Unlock()
	return active
}

// IsRefreshing reports whether a fetch/refresh flight is currently active for platform/user.
func (s *AvatarStore) IsRefreshing(platform, user string) bool {
	if s == nil {
		return false
	}
	_, _, stem, ok := normalizeAvatarPlatformUser(platform, user)
	if !ok {
		return false
	}
	s.mu.Lock()
	_, active := s.inFlight[stem]
	s.mu.Unlock()
	return active
}

// StartMaintenance launches a single background goroutine that prunes stale avatars on startup
// and periodically thereafter until Close is called. No-op when operating purely in memory.
func (s *AvatarStore) StartMaintenance() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.maintStarted || s.cacheDir == "" || s.pruneInterval <= 0 {
		return
	}
	s.maintStarted = true
	bgCtx := s.bgCtx
	interval := s.pruneInterval

	// Register on pruneWG while holding s.mu so Close() cannot return before maintenance registers.
	s.pruneWG.Go(func() {
		if bgCtx.Err() != nil {
			return
		}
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
	})
}

func (s *AvatarStore) removePendingNoticeLocked(stem string) {
	if prev, ok := s.pendingNotices[stem]; ok {
		s.pendingNoticeBytes = max(0, s.pendingNoticeBytes-int64(len(prev.thumbData)))
		delete(s.pendingNotices, stem)
	}
	s.pendingOrder = slices.DeleteFunc(s.pendingOrder, func(k string) bool { return k == stem })
	if len(s.pendingNotices) == 0 {
		s.pendingOrder = nil
		s.pendingNoticeBytes = 0
	}
}

func (s *AvatarStore) clearPendingNoticesLocked() {
	clear(s.pendingNotices)
	s.pendingOrder = nil
	s.pendingNoticeBytes = 0
	s.notifyOverflowed = false
}

func (s *AvatarStore) ensureNotifyLoopLocked() {
	if s.notifyStarted || s.closed {
		return
	}
	if s.notifySignal == nil {
		s.notifySignal = make(chan struct{}, 1)
	}
	s.notifyStarted = true
	bgCtx := s.bgCtx
	sig := s.notifySignal
	// Register on notifyWG while holding s.mu so Close() cannot return before the loop registers.
	s.notifyWG.Go(func() {
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-sig:
				for {
					s.mu.Lock()
					if s.closed {
						s.mu.Unlock()
						return
					}
					if s.notifyOverflowed {
						s.notifyOverflowed = false
						if len(s.updateSubs) == 0 {
							s.mu.Unlock()
							continue
						}
						subs := make([]func(stem string, thumbData []byte, etag string, changed bool), 0, len(s.updateSubs))
						for _, fn := range s.updateSubs {
							subs = append(subs, fn)
						}
						s.mu.Unlock()
						for _, fn := range subs {
							fn("", nil, "", false)
						}
						continue
					}
					if len(s.pendingOrder) == 0 {
						s.mu.Unlock()
						break
					}
					stem := s.pendingOrder[0]
					s.pendingOrder[0] = ""
					s.pendingOrder = s.pendingOrder[1:]
					if len(s.pendingOrder) == 0 {
						s.pendingOrder = nil
					}
					msg, exists := s.pendingNotices[stem]
					if exists {
						s.pendingNoticeBytes = max(0, s.pendingNoticeBytes-int64(len(msg.thumbData)))
						delete(s.pendingNotices, stem)
					}
					if !exists || len(s.updateSubs) == 0 ||
						s.currentStemGenLocked(stem) != msg.gen ||
						(!msg.changed && s.inFlight[stem] != nil) {
						s.mu.Unlock()
						continue
					}
					subs := make([]func(stem string, thumbData []byte, etag string, changed bool), 0, len(s.updateSubs))
					for _, fn := range s.updateSubs {
						subs = append(subs, fn)
					}
					s.mu.Unlock()
					for _, fn := range subs {
						fn(msg.stem, msg.thumbData, msg.etag, msg.changed)
					}
					if msg.changed && msg.settledFollowup {
						s.mu.Lock()
						emitFollowup := !s.closed && s.inFlight[stem] == nil && s.currentStemGenLocked(stem) == msg.gen && len(s.updateSubs) > 0
						var followSubs []func(stem string, thumbData []byte, etag string, changed bool)
						if emitFollowup {
							followSubs = make([]func(stem string, thumbData []byte, etag string, changed bool), 0, len(s.updateSubs))
							for _, fn := range s.updateSubs {
								followSubs = append(followSubs, fn)
							}
						}
						s.mu.Unlock()
						for _, fn := range followSubs {
							fn(msg.stem, nil, "", false)
						}
					}
				}
			}
		}
	})
}

func (s *AvatarStore) emitUpdateLocked(msg avatarUpdateNotice) {
	if s.closed || len(s.updateSubs) == 0 {
		return
	}
	if s.pendingNotices == nil {
		s.pendingNotices = make(map[string]avatarUpdateNotice)
	}
	if existing, queued := s.pendingNotices[msg.stem]; queued {
		if existing.gen == msg.gen && existing.changed && !msg.changed {
			// Preserve an undelivered changed thumbnail notice while flagging the terminal completion.
			existing.settledFollowup = true
			s.pendingNotices[msg.stem] = existing
		} else {
			s.pendingNoticeBytes = max(0, s.pendingNoticeBytes-int64(len(existing.thumbData)))
			s.pendingNoticeBytes += int64(len(msg.thumbData))
			s.pendingNotices[msg.stem] = msg
		}
	} else {
		for len(s.pendingOrder) >= avatarNotifyMaxPending {
			oldest := s.pendingOrder[0]
			s.pendingOrder[0] = ""
			s.pendingOrder = s.pendingOrder[1:]
			if oldMsg, ok := s.pendingNotices[oldest]; ok {
				s.pendingNoticeBytes = max(0, s.pendingNoticeBytes-int64(len(oldMsg.thumbData)))
				delete(s.pendingNotices, oldest)
				s.notifyOverflowed = true
			}
		}
		s.pendingNotices[msg.stem] = msg
		s.pendingNoticeBytes += int64(len(msg.thumbData))
		s.pendingOrder = append(s.pendingOrder, msg.stem)
	}
	if s.pendingNoticeBytes > avatarNotifyMaxBytes {
		for _, k := range s.pendingOrder {
			if s.pendingNoticeBytes <= avatarNotifyMaxBytes {
				break
			}
			cur, ok := s.pendingNotices[k]
			if !ok || !cur.changed || len(cur.thumbData) == 0 {
				continue
			}
			s.pendingNoticeBytes = max(0, s.pendingNoticeBytes-int64(len(cur.thumbData)))
			cur.thumbData = nil
			cur.etag = ""
			cur.changed = false
			s.pendingNotices[k] = cur
			s.notifyOverflowed = true
		}
	}
	s.ensureNotifyLoopLocked()
	select {
	case s.notifySignal <- struct{}{}:
	default:
	}
}

func (s *AvatarStore) enqueueFlightLocked(stem, normTarget, targetURL string, resolveFn func(context.Context) string, preferResolve bool) (*avatarInFlight, bool) {
	flight := &avatarInFlight{
		done:     make(chan struct{}),
		normURL:  normTarget,
		startGen: s.currentStemGenLocked(stem),
	}
	s.ensureWorkersLocked()
	job := avatarFetchJob{
		stem:          stem,
		flight:        flight,
		targetURL:     targetURL,
		resolveFn:     resolveFn,
		preferResolve: preferResolve,
		deadline:      time.Now().Add(avatarQueueMaxAge),
	}
	select {
	case s.jobs <- job:
		s.inFlight[stem] = flight
		return flight, true
	default:
		flight.closeDone()
		return flight, false
	}
}

// Close cancels any in-flight background warm or maintenance operations, waits for fetch,
// prune, and subscriber notification workers to exit, settles all remaining queued/in-flight
// requests, and closes idle HTTP connections owned by this store.
func (s *AvatarStore) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	done := s.closeDone
	if s.closed {
		s.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	s.closed = true
	cancel := s.bgCancel
	client := s.httpClient
	isDefault := s.isDefaultClient
	jobs := s.jobs
	clear(s.updateSubs)
	s.clearPendingNoticesLocked()
	s.mu.Unlock()
	if done != nil {
		defer close(done)
	}
	if cancel != nil {
		cancel()
	}
	s.workerWG.Wait()
	s.pruneWG.Wait()
	s.notifyWG.Wait()
	for {
		select {
		case job := <-jobs:
			job.flight.closeDone()
		default:
			goto drained
		}
	}
drained:
	s.mu.Lock()
	for _, f := range s.inFlight {
		f.closeDone()
	}
	clear(s.inFlight)
	s.mu.Unlock()
	if isDefault && client != nil {
		client.CloseIdleConnections()
	}
}

func (s *AvatarStore) ensureWorkersLocked() {
	if s.workersStarted || s.closed {
		return
	}
	s.workersStarted = true
	bgCtx := s.bgCtx
	jobs := s.jobs
	for range avatarWarmConcurrency {
		s.workerWG.Go(func() {
			for {
				select {
				case <-bgCtx.Done():
					return
				case job := <-jobs:
					if bgCtx.Err() != nil {
						s.abortDroppedFlight(job.stem, job.flight)
						return
					}
					s.runFlight(bgCtx, job.stem, job.flight, job.targetURL, job.resolveFn, job.preferResolve, job.deadline)
				}
			}
		})
	}
}

func (s *AvatarStore) abortDroppedFlight(stem string, flight *avatarInFlight) {
	if flight == nil {
		return
	}
	s.mu.Lock()
	if cur, exists := s.inFlight[stem]; exists && cur == flight {
		delete(s.inFlight, stem)
	}
	flight.ok = false
	flight.full = cachedAvatarBytes{}
	flight.thmb = cachedAvatarBytes{}
	s.emitUpdateLocked(avatarUpdateNotice{stem: stem, gen: s.currentStemGenLocked(stem)})
	s.mu.Unlock()
	flight.closeDone()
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

func (s *AvatarStore) currentStemGenLocked(stem string) uint64 {
	return max(s.clearGen, s.stemGen[stem])
}

func (s *AvatarStore) isStaleLocked(fetchedAt time.Time) bool {
	return s.refreshTTL > 0 && !fetchedAt.IsZero() && time.Since(fetchedAt) >= s.refreshTTL
}

func (s *AvatarStore) isInCooldownLocked(stem, normURL string, now time.Time) bool {
	attempt, failed := s.failedAt[stem]
	if !failed {
		return false
	}
	if now.Sub(attempt.at) >= avatarFailCooldown {
		delete(s.failedAt, stem)
		return false
	}
	if normURL != "" && attempt.normURL != "" && attempt.normURL != normURL {
		// Different attempted source URL: allow immediate retry instead of waiting out the old URL's cooldown.
		return false
	}
	return true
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
	for k, attempt := range s.failedAt {
		if now.Sub(attempt.at) >= avatarFailCooldown {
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

	chtimesInSub := func(sub, name string) bool {
		root, err := os.OpenRoot(cacheDir)
		if err != nil {
			return false
		}
		defer func() { _ = root.Close() }()
		sr, err := subdirRoot(root, sub, false)
		if err != nil {
			return false
		}
		defer func() { _ = sr.Close() }()
		info, err := sr.Lstat(name)
		if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		return sr.Chtimes(name, now, now) == nil
	}
	if chtimesInSub("thumb", stem+".png") {
		return
	}
	_ = chtimesInSub("meta", stem+".url")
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

func (s *AvatarStore) scheduleAsyncFetch(stem, targetURL string, resolveFn func(context.Context) string, preferResolve bool) {
	if s == nil {
		return
	}
	normTarget := normalizeAvatarSourceURL(targetURL)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.isDefaultClient && testguard.Active() {
		s.mu.Unlock()
		return
	}
	if !preferResolve && s.isInCooldownLocked(stem, normTarget, time.Now()) {
		s.mu.Unlock()
		return
	}
	if existing, pending := s.inFlight[stem]; pending {
		// Preserve a source change or resolve-refresh request arriving mid-flight so it runs after settle.
		if (normTarget != "" && normTarget != existing.normURL) || (preferResolve && resolveFn != nil) {
			existing.pendingURL = targetURL
			existing.pendingResolve = resolveFn
			existing.pendingPreferResolve = preferResolve
			existing.hasPending = true
		}
		s.mu.Unlock()
		return
	}
	if !isHTTPURL(targetURL) && resolveFn == nil {
		s.mu.Unlock()
		return
	}
	_, _ = s.enqueueFlightLocked(stem, normTarget, targetURL, resolveFn, preferResolve)
	s.mu.Unlock()
}

func (s *AvatarStore) runFlight(bgCtx context.Context, stem string, flight *avatarInFlight, targetURL string, resolveFn func(context.Context) string, preferResolve bool, deadline time.Time) {
	for inlineDepth := 0; ; inlineDepth++ {
		var (
			full          cachedAvatarBytes
			thumb         cachedAvatarBytes
			normFetch     string
			ok            bool
			recordFailure bool
		)
		expired := !deadline.IsZero() && !time.Now().Before(deadline)
		if bgCtx.Err() != nil || expired {
			normFetch = normalizeAvatarSourceURL(targetURL)
		} else {
			var ctx context.Context
			var cancel context.CancelFunc
			if deadline.IsZero() {
				ctx, cancel = context.WithTimeout(bgCtx, 10*time.Second)
			} else {
				rem := min(time.Until(deadline), 10*time.Second)
				ctx, cancel = context.WithTimeout(bgCtx, max(rem, 0))
			}
			fetchURL := strings.TrimSpace(targetURL)
			if (preferResolve || !isHTTPURL(fetchURL)) && resolveFn != nil {
				if resolved := strings.TrimSpace(resolveFn(ctx)); isHTTPURL(resolved) {
					fetchURL = resolved
				}
			}
			if !isHTTPURL(fetchURL) {
				recordFailure = true
			} else {
				normFetch = normalizeAvatarSourceURL(fetchURL)
				s.mu.Lock()
				flight.normURL = normFetch
				skip := s.isInCooldownLocked(stem, normFetch, time.Now()) || s.currentStemGenLocked(stem) != flight.startGen
				s.mu.Unlock()
				if !skip {
					full, thumb, ok = s.downloadAndCache(ctx, stem, fetchURL, flight.startGen)
					recordFailure = !ok
				}
			}
			cancel()
		}

		nextFlight, nextURL, nextResolve, nextPrefer, needPrune := s.finishFlight(stem, flight, full, thumb, normFetch, ok, recordFailure, inlineDepth)
		if needPrune {
			s.triggerBudgetPrune()
		}
		if nextFlight == nil {
			return
		}
		flight, targetURL, resolveFn, preferResolve = nextFlight, nextURL, nextResolve, nextPrefer
		deadline = time.Now().Add(avatarQueueMaxAge)
	}
}

// RememberIfMissing seeds an upstream avatar URL only when the store has no known live URL,
// in-memory entry, or disk file for the viewer (atomic under s.mu for seeding). If the avatar
// already exists on disk after a restart with the same normalized URL, the raw URL is retained
// in liveURLs so stale-while-revalidate can refresh it without overwriting a newer avatar.
func (s *AvatarStore) RememberIfMissing(platform, user, liveURL string) {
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

	// Fast lock check before any disk I/O.
	s.mu.Lock()
	if s.closed || s.liveURLs[stem].url != "" {
		s.mu.Unlock()
		return
	}
	_, hasMemFull := s.fullMem[stem]
	_, hasMemThumb := s.thumbMem[stem]
	memNorm := s.cachedNormURL[stem].url
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if hasMemFull || hasMemThumb {
		if memNorm != "" && memNorm == normNew {
			s.mu.Lock()
			if !s.closed && s.liveURLs[stem].url == "" {
				s.storeLiveURLLocked(stem, cleanURL)
			}
			s.mu.Unlock()
		}
		return
	}

	var hasDisk bool
	var diskNorm string
	if cacheDir != "" {
		_, hasDisk = diskFullModTime(cacheDir, stem)
		if !hasDisk {
			_, hasDisk = statRegularInSubdir(cacheDir, "thumb", stem+".png")
		}
		if hasDisk {
			diskNorm = readMetaURLFromDisk(cacheDir, stem)
		}
	}

	// Atomically re-check and either retain matching refresh URL or seed missing entry.
	shouldFetch := false
	s.mu.Lock()
	if s.closed || s.liveURLs[stem].url != "" {
		s.mu.Unlock()
		return
	}
	if _, found := s.fullMem[stem]; found {
		s.mu.Unlock()
		return
	}
	if _, found := s.thumbMem[stem]; found {
		s.mu.Unlock()
		return
	}
	if hasDisk {
		if diskNorm != "" && s.cachedNormURL[stem].url == "" {
			s.storeCachedNormURLLocked(stem, diskNorm)
		}
		if diskNorm != "" && diskNorm == normNew {
			s.storeLiveURLLocked(stem, cleanURL)
		}
		s.mu.Unlock()
		return
	}
	s.storeLiveURLLocked(stem, cleanURL)
	shouldFetch = true
	s.mu.Unlock()

	if shouldFetch {
		s.scheduleAsyncFetch(stem, cleanURL, nil, false)
	}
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
		s.scheduleAsyncFetch(stem, cleanURL, nil, false)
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
			s.scheduleAsyncFetch(stem, cleanURL, nil, false)
			return
		}
	}

	s.scheduleAsyncFetch(stem, cleanURL, nil, false)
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
	_, okThumb := statRegularInSubdir(cacheDir, "thumb", stem+".png")
	return okThumb
}

// PeekCached returns locally cached avatar bytes ("full" or "thumb") without performing any
// upstream HTTP request. If the cached copy is stale and a live URL is remembered, a background
// stale-while-revalidate refresh is scheduled.
func (s *AvatarStore) PeekCached(platform, user, size string) (data []byte, etag string, ok bool) {
	data, etag, ok, _ = s.PeekCachedState(platform, user, size)
	return data, etag, ok
}

// PeekCachedState behaves like PeekCached and also reports whether a background refresh flight
// is currently active for platform/user right after evaluating stale-while-revalidate.
func (s *AvatarStore) PeekCachedState(platform, user, size string) (data []byte, etag string, ok bool, refreshing bool) {
	if s == nil {
		return nil, "", false, false
	}
	_, _, stem, valid := normalizeAvatarPlatformUser(platform, user)
	if !valid {
		return nil, "", false, false
	}
	wantThumb := strings.EqualFold(strings.TrimSpace(size), "thumb")

	entry, hit := s.lookupLocalVariant(stem, wantThumb)
	if !hit {
		return nil, "", false, false
	}
	s.touchLastSeen(stem)

	s.mu.Lock()
	stale := s.isStaleLocked(entry.fetchedAt)
	remembered := s.liveURLs[stem].url
	s.mu.Unlock()
	if stale && isHTTPURL(remembered) {
		s.scheduleAsyncFetch(stem, remembered, nil, false)
	}
	s.mu.Lock()
	if wantThumb {
		if fresh, found := s.thumbMem[stem]; found && len(fresh.data) > 0 && fresh.etag != entry.etag {
			entry = fresh
		}
	} else {
		if fresh, found := s.fullMem[stem]; found && len(fresh.data) > 0 && fresh.etag != entry.etag {
			entry = fresh
		}
	}
	refreshing = s.inFlight[stem] != nil
	s.mu.Unlock()
	return entry.data, entry.etag, true, refreshing
}

func (s *AvatarStore) lookupLocalVariant(stem string, wantThumb bool) (cachedAvatarBytes, bool) {
	// 1. In-memory LRU hit.
	s.mu.Lock()
	startGen := s.currentStemGenLocked(stem)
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
			if s.currentStemGenLocked(stem) != startGen {
				s.mu.Unlock()
				return cachedAvatarBytes{}, false
			}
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
					s.diskMu.Lock()
					s.mu.Lock()
					stillValid := s.currentStemGenLocked(stem) == startGen
					s.mu.Unlock()
					var needPrune bool
					if stillValid {
						if root, rErr := os.OpenRoot(cacheDir); rErr == nil {
							if thumbRoot, tErr := subdirRoot(root, "thumb", true); tErr == nil {
								var prevThumbBytes int64
								prevKnown := true
								if prevInfo, statErr := thumbRoot.Lstat(stem + ".png"); statErr == nil && !prevInfo.IsDir() && prevInfo.Mode()&os.ModeSymlink == 0 {
									prevThumbBytes = prevInfo.Size()
								} else if statErr != nil && !os.IsNotExist(statErr) {
									prevKnown = false
								}
								if written, wOK := writeAtomicInRoot(thumbRoot, stem+".png", tb); wOK {
									s.mu.Lock()
									s.diskWriteSeq++
									s.diskWriteEpoch++
									if !prevKnown {
										s.diskBytesKnown = false
									} else if s.diskBytesKnown {
										s.diskBytes = max(0, s.diskBytes+written-prevThumbBytes)
										needPrune = s.maxDiskBytes > 0 && s.diskBytes > s.maxDiskBytes
									}
									s.mu.Unlock()
								}
								_ = thumbRoot.Close()
							}
							_ = root.Close()
						}
					}
					s.diskMu.Unlock()
					if needPrune {
						s.triggerBudgetPrune()
					}
				}
			}
		}
		s.mu.Lock()
		if s.currentStemGenLocked(stem) != startGen {
			s.mu.Unlock()
			return cachedAvatarBytes{}, false
		}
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
// Shared downloads use a store-owned bounded context so cancelling one caller does not fail
// other waiters or poison the failure cooldown.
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
			preferResolve := stale && resolveFn != nil && !isHTTPURL(strings.TrimSpace(fallbackLiveURL))
			s.scheduleAsyncFetch(stem, candidateURL, resolveFn, preferResolve)
		}
		return entry.data, entry.contentType, entry.etag, true
	}

	// 3. Determine initial target URL & whether to prefer resolveFn (e.g., stale/failed remembered URL).
	s.mu.Lock()
	remembered := s.liveURLs[stem].url
	rememberedFailed := remembered != "" && s.isInCooldownLocked(stem, normalizeAvatarSourceURL(remembered), time.Now())
	if s.isDefaultClient && testguard.Active() {
		s.mu.Unlock()
		return nil, "", "", false
	}
	s.mu.Unlock()

	targetURL := strings.TrimSpace(fallbackLiveURL)
	preferResolve := false
	if !isHTTPURL(targetURL) {
		targetURL = remembered
		if resolveFn != nil && (!isHTTPURL(targetURL) || rememberedFailed) {
			preferResolve = true
		}
	}

	// 4. Launch or join store-owned single-flight fetch (decoupled from individual caller cancellation).
	normTarget := normalizeAvatarSourceURL(targetURL)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, "", "", false
	}
	if existing, pending := s.inFlight[stem]; pending {
		if (normTarget != "" && normTarget != existing.normURL) || (preferResolve && resolveFn != nil) || (resolveFn != nil && !isHTTPURL(existing.normURL) && existing.pendingResolve == nil) {
			existing.pendingURL = targetURL
			existing.pendingResolve = resolveFn
			existing.pendingPreferResolve = preferResolve
			existing.hasPending = true
		}
		bgCtx := s.bgCtx
		s.mu.Unlock()
		select {
		case <-existing.done:
			return pickAvatarVariant(existing.full, existing.thmb, wantThumb, existing.ok)
		case <-bgCtx.Done():
			return nil, "", "", false
		case <-ctx.Done():
			return nil, "", "", false
		}
	}
	if !preferResolve && !isHTTPURL(targetURL) && resolveFn == nil {
		s.mu.Unlock()
		return nil, "", "", false
	}
	if !preferResolve && s.isInCooldownLocked(stem, normTarget, time.Now()) {
		s.mu.Unlock()
		return nil, "", "", false
	}
	bgCtx := s.bgCtx
	flight, admitted := s.enqueueFlightLocked(stem, normTarget, targetURL, resolveFn, preferResolve)
	s.mu.Unlock()
	if !admitted {
		return nil, "", "", false
	}

	select {
	case <-flight.done:
		return pickAvatarVariant(flight.full, flight.thmb, wantThumb, flight.ok)
	case <-bgCtx.Done():
		return nil, "", "", false
	case <-ctx.Done():
		return nil, "", "", false
	}
}

// Invalidate removes a single viewer's cached avatar from memory and disk, bumps its
// generation counter so in-flight work cannot restore it, and clears failure cooldowns.
func (s *AvatarStore) Invalidate(platform, user string) {
	if s == nil {
		return
	}
	_, _, stem, ok := normalizeAvatarPlatformUser(platform, user)
	if !ok {
		return
	}
	s.diskMu.Lock()
	s.mu.Lock()
	s.nextGen++
	s.stemGen[stem] = s.nextGen
	delete(s.inFlight, stem)
	delete(s.fullMem, stem)
	delete(s.thumbMem, stem)
	delete(s.liveURLs, stem)
	delete(s.cachedNormURL, stem)
	delete(s.failedAt, stem)
	delete(s.lastTouched, stem)
	s.removePendingNoticeLocked(stem)
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if cacheDir != "" {
		freed, allRemoved := s.removeStemFiles(cacheDir, stem)
		s.mu.Lock()
		s.diskWriteSeq++
		if !allRemoved {
			s.diskBytesKnown = false
		} else if s.diskBytesKnown {
			s.diskBytes = max(0, s.diskBytes-freed)
		}
		s.mu.Unlock()
	}
	s.diskMu.Unlock()
}

// Clear removes all cached viewer avatars from memory and disk (including legacy 32-hex flat PNGs),
// bumping clearGen so pending flights cannot restore cleared entries.
// Returns the number of files deleted from disk.
func (s *AvatarStore) Clear() int {
	if s == nil {
		return 0
	}
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	s.mu.Lock()
	s.nextGen++
	s.clearGen = s.nextGen
	clear(s.inFlight)
	clear(s.stemGen)
	clear(s.fullMem)
	clear(s.thumbMem)
	clear(s.liveURLs)
	clear(s.cachedNormURL)
	clear(s.failedAt)
	clear(s.lastTouched)
	s.clearPendingNoticesLocked()
	s.diskWriteSeq++
	startWriteSeq := s.diskWriteSeq
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if cacheDir == "" {
		return 0
	}
	root, rootErr := os.OpenRoot(cacheDir)
	if rootErr != nil {
		s.mu.Lock()
		s.diskBytesKnown = false
		s.mu.Unlock()
		return 0
	}
	defer func() { _ = root.Close() }()

	removed := 0
	anyErr := false
	for _, sub := range []string{"full", "thumb", "meta"} {
		ok := walkContainedSubdir(root, sub, func(subRoot *os.Root, ent os.DirEntry, _ string, _ bool) bool {
			if err := subRoot.Remove(ent.Name()); err == nil {
				removed++
			} else if !os.IsNotExist(err) {
				anyErr = true
			}
			return true
		})
		if !ok {
			anyErr = true
		}
	}
	// Also clean up any orphaned legacy flat <32-hex>.png / <32-hex>.png*.tmp files directly inside cacheDir.
	if rootFile, openErr := root.Open("."); openErr == nil {
		entries, readErr := rootFile.ReadDir(-1)
		_ = rootFile.Close()
		if readErr != nil {
			anyErr = true
		} else {
			for _, ent := range entries {
				if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
					continue
				}
				name := ent.Name()
				if !isValidLegacyRootAvatarFile(name) {
					continue
				}
				if err := root.Remove(name); err == nil {
					removed++
				} else if !os.IsNotExist(err) {
					anyErr = true
				}
			}
		}
	} else {
		anyErr = true
	}
	s.mu.Lock()
	if !anyErr && s.diskWriteSeq == startWriteSeq {
		s.diskBytes = 0
		s.diskBytesKnown = true
		s.diskReconcileFailedAt = time.Time{}
	} else {
		s.diskBytesKnown = false
	}
	s.mu.Unlock()
	return removed
}

type diskStemFile struct {
	sub  string
	name string
}

type diskStemInfo struct {
	stem     string
	bytes    int64
	lastSeen time.Time
	files    []diskStemFile
}

func (s *AvatarStore) evictStemIfUnchanged(root *os.Root, rec *diskStemInfo, scanStart time.Time) (evicted bool, removedBytes int64, hadErr bool) {
	s.diskMu.Lock()
	defer s.diskMu.Unlock()

	s.mu.Lock()
	if _, busy := s.inFlight[rec.stem]; busy {
		s.mu.Unlock()
		return false, 0, false
	}
	if last, touched := s.lastTouched[rec.stem]; touched && !last.Before(scanStart) {
		s.mu.Unlock()
		return false, 0, false
	}
	startGen := s.currentStemGenLocked(rec.stem)
	s.mu.Unlock()

	subRoots := make(map[string]*os.Root, 3)
	defer func() {
		for _, sr := range subRoots {
			_ = sr.Close()
		}
	}()
	getSub := func(sub string) *os.Root {
		if sr, ok := subRoots[sub]; ok {
			return sr
		}
		sr, err := subdirRoot(root, sub, false)
		if err != nil {
			return nil
		}
		subRoots[sub] = sr
		return sr
	}
	// Re-stat disk files under diskMu (without holding s.mu) using Lstat to ensure no concurrent
	// write or touch updated ModTime after scan and without following symlinks.
	if fullRoot := getSub("full"); fullRoot != nil {
		for _, spec := range avatarDiskExts {
			if info, err := fullRoot.Lstat(rec.stem + spec.ext); err == nil && info.ModTime().After(rec.lastSeen) {
				return false, 0, false
			}
		}
	}
	if thumbRoot := getSub("thumb"); thumbRoot != nil {
		if info, err := thumbRoot.Lstat(rec.stem + ".png"); err == nil && info.ModTime().After(rec.lastSeen) {
			return false, 0, false
		}
	}
	if metaRoot := getSub("meta"); metaRoot != nil {
		if info, err := metaRoot.Lstat(rec.stem + ".url"); err == nil && info.ModTime().After(rec.lastSeen) {
			return false, 0, false
		}
	}

	s.mu.Lock()
	if _, busy := s.inFlight[rec.stem]; busy {
		s.mu.Unlock()
		return false, 0, false
	}
	if last, touched := s.lastTouched[rec.stem]; touched && !last.Before(scanStart) {
		s.mu.Unlock()
		return false, 0, false
	}
	if s.currentStemGenLocked(rec.stem) != startGen {
		s.mu.Unlock()
		return false, 0, false
	}
	s.nextGen++
	s.stemGen[rec.stem] = s.nextGen
	delete(s.fullMem, rec.stem)
	delete(s.thumbMem, rec.stem)
	delete(s.liveURLs, rec.stem)
	delete(s.cachedNormURL, rec.stem)
	delete(s.lastTouched, rec.stem)
	delete(s.failedAt, rec.stem)
	s.removePendingNoticeLocked(rec.stem)
	s.mu.Unlock()

	removedAny := false
	for _, f := range rec.files {
		sr := getSub(f.sub)
		if sr == nil {
			hadErr = true
			continue
		}
		info, statErr := sr.Lstat(f.name)
		if os.IsNotExist(statErr) {
			continue
		}
		if statErr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			hadErr = true
			continue
		}
		if err := sr.Remove(f.name); err == nil {
			removedAny = true
			removedBytes += info.Size()
		} else if !os.IsNotExist(err) {
			hadErr = true
		}
	}

	s.mu.Lock()
	if removedBytes > 0 {
		s.diskWriteSeq++
	}
	if hadErr {
		s.diskBytesKnown = false
	} else if s.diskBytesKnown {
		s.diskBytes = max(0, s.diskBytes-removedBytes)
	}
	s.mu.Unlock()
	return removedAny && !hadErr, removedBytes, hadErr
}

// Prune cleans up orphaned legacy 32-hex flat PNGs, stale temp files, inactive viewer avatars older
// than maxInactiveAge, and oldest-last-seen entries whenever total disk usage exceeds maxDiskBytes
// (pruning down to 85% watermark). Each candidate stem is revalidated under lock right before eviction.
func (s *AvatarStore) Prune() (removedStems int, freedBytes int64) {
	removed, freed, _ := s.pruneInternal()
	return removed, freed
}

func (s *AvatarStore) pruneInternal() (removedStems int, freedBytes int64, hadErr bool) {
	if s == nil {
		return 0, 0, false
	}
	s.pruneMu.Lock()
	defer s.pruneMu.Unlock()

	scanStart := time.Now()
	s.mu.Lock()
	cacheDir := s.cacheDir
	maxInactive := s.maxInactiveAge
	maxBytes := s.maxDiskBytes
	startWriteSeq := s.diskWriteSeq
	s.sweepExpiredFailedLocked(scanStart)
	s.mu.Unlock()
	if cacheDir == "" {
		return 0, 0, false
	}
	root, rootErr := os.OpenRoot(cacheDir)
	if rootErr != nil {
		s.mu.Lock()
		s.diskBytesKnown = false
		s.mu.Unlock()
		return 0, 0, true
	}
	defer func() { _ = root.Close() }()
	anyRemoveErr := false

	// 1. Remove orphaned legacy flat <32-hex>.png files and stale <32-hex>.png*.tmp files directly in cacheDir.
	if rootFile, openErr := root.Open("."); openErr == nil {
		entries, readErr := rootFile.ReadDir(-1)
		_ = rootFile.Close()
		if readErr != nil {
			anyRemoveErr = true
		} else {
			for _, ent := range entries {
				if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
					continue
				}
				name := ent.Name()
				if !isValidLegacyRootAvatarFile(name) {
					continue
				}
				ext := strings.ToLower(filepath.Ext(name))
				info, statErr := ent.Info()
				if ext == ".png" {
					if err := root.Remove(name); err == nil && statErr == nil {
						freedBytes += info.Size()
					} else if err != nil && !os.IsNotExist(err) {
						anyRemoveErr = true
					}
				} else if ext == ".tmp" && statErr == nil && scanStart.Sub(info.ModTime()) > avatarTempFileMaxAge {
					if err := root.Remove(name); err == nil {
						freedBytes += info.Size()
					} else if !os.IsNotExist(err) {
						anyRemoveErr = true
					}
				}
			}
		}
	} else {
		anyRemoveErr = true
	}

	// 2. Scan full/, thumb/, meta/ (via os.Root, rejecting symlinked subdirectories) and group valid files by stem.
	byStem := make(map[string]*diskStemInfo)
	for _, sub := range []string{"full", "thumb", "meta"} {
		ok := walkContainedSubdir(root, sub, func(subRoot *os.Root, ent os.DirEntry, stem string, isTmp bool) bool {
			name := ent.Name()
			info, statErr := ent.Info()
			if statErr != nil {
				anyRemoveErr = true
				return true
			}
			if isTmp {
				if scanStart.Sub(info.ModTime()) > avatarTempFileMaxAge {
					if err := subRoot.Remove(name); err == nil {
						freedBytes += info.Size()
					} else if !os.IsNotExist(err) {
						anyRemoveErr = true
					}
				}
				return true
			}
			rec := byStem[stem]
			if rec == nil {
				rec = &diskStemInfo{stem: stem}
				byStem[stem] = rec
			}
			rec.bytes += info.Size()
			rec.files = append(rec.files, diskStemFile{sub: sub, name: name})
			if info.ModTime().After(rec.lastSeen) {
				rec.lastSeen = info.ModTime()
			}
			return true
		})
		if !ok {
			anyRemoveErr = true
		}
	}

	var active []*diskStemInfo
	var totalBytes int64
	expectedWriteSeq := startWriteSeq

	// 3. Phase 1: remove stems inactive longer than maxInactiveAge.
	for _, rec := range byStem {
		if maxInactive > 0 && scanStart.Sub(rec.lastSeen) > maxInactive {
			evicted, removed, hadErr := s.evictStemIfUnchanged(root, rec, scanStart)
			if removed > 0 {
				expectedWriteSeq++
			}
			if hadErr {
				anyRemoveErr = true
			}
			if evicted {
				removedStems++
				freedBytes += removed
				totalBytes += max(0, rec.bytes-removed)
				continue
			}
			if removed > 0 {
				freedBytes += removed
				rec.bytes = max(0, rec.bytes-removed)
			}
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
			evicted, removed, hadErr := s.evictStemIfUnchanged(root, rec, scanStart)
			if removed > 0 {
				expectedWriteSeq++
			}
			if hadErr {
				anyRemoveErr = true
			}
			if evicted {
				totalBytes -= removed
				removedStems++
				freedBytes += removed
			} else if removed > 0 {
				totalBytes = max(0, totalBytes-removed)
				freedBytes += removed
			}
		}
	}

	// Serialize final accounting commit with diskMu -> s.mu so pruneInternal never publishes a
	// scanned total that already contains an unrecorded write between rename and recordStemDiskWrite.
	s.diskMu.Lock()
	s.mu.Lock()
	if s.diskWriteSeq == expectedWriteSeq && !anyRemoveErr {
		s.diskBytes = max(0, totalBytes)
		s.diskBytesKnown = true
		s.diskReconcileFailedAt = time.Time{}
	} else if anyRemoveErr {
		s.diskBytesKnown = false
	}
	s.mu.Unlock()
	s.diskMu.Unlock()

	return removedStems, freedBytes, anyRemoveErr
}

func (s *AvatarStore) removeStemFiles(cacheDir, stem string) (freed int64, allRemoved bool) {
	allRemoved = true
	root, rootErr := os.OpenRoot(cacheDir)
	if rootErr != nil {
		return 0, os.IsNotExist(rootErr)
	}
	defer func() { _ = root.Close() }()

	removeIn := func(r *os.Root, name string) {
		info, statErr := r.Lstat(name)
		if err := r.Remove(name); err == nil {
			if statErr == nil && !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				freed += info.Size()
			}
		} else if !os.IsNotExist(err) {
			allRemoved = false
		}
	}

	if fullRoot, err := subdirRoot(root, "full", false); err == nil {
		for _, spec := range avatarDiskExts {
			removeIn(fullRoot, stem+spec.ext)
		}
		_ = fullRoot.Close()
	} else if !os.IsNotExist(err) {
		allRemoved = false
	}
	if thumbRoot, err := subdirRoot(root, "thumb", false); err == nil {
		removeIn(thumbRoot, stem+".png")
		_ = thumbRoot.Close()
	} else if !os.IsNotExist(err) {
		allRemoved = false
	}
	if metaRoot, err := subdirRoot(root, "meta", false); err == nil {
		removeIn(metaRoot, stem+".url")
		_ = metaRoot.Close()
	} else if !os.IsNotExist(err) {
		allRemoved = false
	}
	// Legacy flat root files are excluded from accounted diskBytes, so do not subtract their size from freed.
	if err := root.Remove(stem + ".png"); err != nil && !os.IsNotExist(err) {
		allRemoved = false
	}
	return freed, allRemoved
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

func (s *AvatarStore) finishFlight(stem string, flight *avatarInFlight, full, thumb cachedAvatarBytes, normSourceURL string, ok, recordFailure bool, inlineDepth int) (nextFlight *avatarInFlight, nextURL string, nextResolve func(context.Context) string, nextPreferResolve bool, needPrune bool) {
	flight.full = full
	flight.thmb = thumb
	flight.ok = ok

	s.mu.Lock()
	genValid := s.currentStemGenLocked(stem) == flight.startGen
	cacheDir := s.cacheDir
	thumbChanged := false
	if genValid {
		if ok {
			prevThumbETag := s.thumbMem[stem].etag
			s.storeVariantsLocked(stem, full, thumb, normSourceURL)
			if cacheDir != "" {
				s.storeLastTouchedLocked(stem, time.Now())
			}
			thumbChanged = len(thumb.data) > 0 && thumb.etag != prevThumbETag
		} else if recordFailure {
			// Preserve any existing cached avatar on upstream failure; record cooldown per attempted URL.
			now := time.Now()
			s.sweepExpiredFailedLocked(now)
			s.failedAt[stem] = failedAvatarAttempt{at: now, normURL: normSourceURL}
		}
	} else {
		flight.ok = false
		flight.full = cachedAvatarBytes{}
		flight.thmb = cachedAvatarBytes{}
	}

	handedOff := false
	if cur, exists := s.inFlight[stem]; exists && cur == flight {
		if genValid && !s.closed && flight.hasPending &&
			(!s.isDefaultClient || !testguard.Active()) &&
			(isHTTPURL(flight.pendingURL) || flight.pendingResolve != nil) {
			normNext := normalizeAvatarSourceURL(flight.pendingURL)
			if flight.pendingPreferResolve || !s.isInCooldownLocked(stem, normNext, time.Now()) {
				_, handedOff = s.enqueueFlightLocked(stem, normNext, flight.pendingURL, flight.pendingResolve, flight.pendingPreferResolve)
				if !handedOff && inlineDepth < maxInlineChainedFlights {
					// Queue is saturated: run the already-accepted pending refresh inline on this worker.
					nextFlight = &avatarInFlight{
						done:     make(chan struct{}),
						normURL:  normNext,
						startGen: s.currentStemGenLocked(stem),
					}
					nextURL = flight.pendingURL
					nextResolve = flight.pendingResolve
					nextPreferResolve = flight.pendingPreferResolve
					s.inFlight[stem] = nextFlight
					handedOff = true
				}
			}
		}
		if !handedOff {
			delete(s.inFlight, stem)
			if !s.closed && s.diskBytesKnown && s.maxDiskBytes > 0 && s.diskBytes > s.maxDiskBytes {
				if s.pruneScheduled {
					s.prunePending = true
				} else {
					needPrune = true
				}
			}
		}
	}

	if genValid {
		if thumbChanged {
			s.emitUpdateLocked(avatarUpdateNotice{
				stem:      stem,
				gen:       flight.startGen,
				thumbData: thumb.data,
				etag:      thumb.etag,
				changed:   true,
			})
		} else if !handedOff {
			s.emitUpdateLocked(avatarUpdateNotice{stem: stem, gen: flight.startGen})
		}
	} else if !handedOff && s.inFlight[stem] == nil {
		s.emitUpdateLocked(avatarUpdateNotice{stem: stem, gen: s.currentStemGenLocked(stem)})
	}
	s.mu.Unlock()
	flight.closeDone()
	return nextFlight, nextURL, nextResolve, nextPreferResolve, needPrune
}

func (s *AvatarStore) downloadAndCache(ctx context.Context, stem, targetURL string, startGen uint64) (full, thumb cachedAvatarBytes, ok bool) {
	if _, err := netguard.ValidateOutboundURL(targetURL, false); err != nil {
		return cachedAvatarBytes{}, cachedAvatarBytes{}, false
	}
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
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > avatarStoreMaxDim || cfg.Height > avatarStoreMaxDim || int64(cfg.Width)*int64(cfg.Height) > avatarStoreMaxPixels {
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
		s.diskMu.Lock()
		s.mu.Lock()
		stillValid := s.currentStemGenLocked(stem) == startGen
		needReconcile := !s.diskBytesKnown && (s.diskReconcileFailedAt.IsZero() || time.Since(s.diskReconcileFailedAt) >= avatarReconcileRetryDelay)
		s.mu.Unlock()
		if !stillValid {
			s.diskMu.Unlock()
			return cachedAvatarBytes{}, cachedAvatarBytes{}, false
		}
		if root, rErr := os.OpenRoot(cacheDir); rErr == nil {
			if needReconcile {
				if total, okRec := reconcileDiskBytesInRoot(root); okRec {
					s.mu.Lock()
					if !s.diskBytesKnown {
						s.diskBytes = total
						s.diskBytesKnown = true
						s.diskReconcileFailedAt = time.Time{}
					}
					s.mu.Unlock()
				} else {
					s.mu.Lock()
					s.diskReconcileFailedAt = time.Now()
					s.mu.Unlock()
				}
			}
			if fullRoot, fErr := subdirRoot(root, "full", true); fErr == nil {
				oldBytes, oldBytesOK := stemDiskBytesInRoot(root, stem)
				writeClean := oldBytesOK
				var writtenBytes int64
				if wFull, wOK := writeAtomicInRoot(fullRoot, stem+ext, full.data); wOK {
					writtenBytes += wFull
					// Only retire prior full-image formats and publish metadata once the new full write succeeds.
					for _, spec := range avatarDiskExts {
						if spec.ext != ext {
							if rmErr := fullRoot.Remove(stem + spec.ext); rmErr != nil && !os.IsNotExist(rmErr) {
								writeClean = false
							}
						}
					}
					if thumbRoot, tErr := subdirRoot(root, "thumb", len(thumb.data) > 0); tErr == nil {
						if len(thumb.data) > 0 {
							if wThumb, tOK := writeAtomicInRoot(thumbRoot, stem+".png", thumb.data); tOK {
								writtenBytes += wThumb
							} else {
								writeClean = false
								_ = thumbRoot.Remove(stem + ".png")
							}
						} else if rmErr := thumbRoot.Remove(stem + ".png"); rmErr != nil && !os.IsNotExist(rmErr) {
							writeClean = false
						}
						_ = thumbRoot.Close()
					} else if len(thumb.data) > 0 || !os.IsNotExist(tErr) {
						writeClean = false
					}
					norm := normalizeAvatarSourceURL(targetURL)
					if metaRoot, mErr := subdirRoot(root, "meta", norm != ""); mErr == nil {
						if norm != "" {
							if wMeta, mOK := writeAtomicInRoot(metaRoot, stem+".url", []byte(norm)); mOK {
								writtenBytes += wMeta
							} else {
								writeClean = false
							}
						} else if rmErr := metaRoot.Remove(stem + ".url"); rmErr != nil && !os.IsNotExist(rmErr) {
							writeClean = false
						}
						_ = metaRoot.Close()
					} else if norm != "" || !os.IsNotExist(mErr) {
						writeClean = false
					}
					s.recordStemDiskWrite(writtenBytes, oldBytes, writeClean)
				}
				_ = fullRoot.Close()
			}
			_ = root.Close()
		} else {
			s.mu.Lock()
			s.diskBytesKnown = false
			s.diskReconcileFailedAt = time.Now()
			s.mu.Unlock()
		}
		s.diskMu.Unlock()
	}
	return full, thumb, true
}

func isAllowedAvatarSubdirExt(sub, ext string) bool {
	switch sub {
	case "full":
		switch ext {
		case ".png", ".jpg", ".webp", ".gif":
			return true
		}
	case "thumb":
		return ext == ".png"
	case "meta":
		return ext == ".url"
	}
	return false
}

func subdirRoot(root *os.Root, sub string, create bool) (*os.Root, error) {
	openContained := func() (*os.Root, error) {
		info, err := root.Lstat(sub)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, os.ErrPermission
		}
		return root.OpenRoot(sub)
	}
	sr, err := openContained()
	if err == nil || !create || !os.IsNotExist(err) {
		return sr, err
	}
	if mkErr := root.Mkdir(sub, 0o755); mkErr != nil && !os.IsExist(mkErr) {
		return nil, mkErr
	}
	return openContained()
}

func statRegularInSubdir(cacheDir, sub, name string) (os.FileInfo, bool) {
	if cacheDir == "" || name == "" {
		return nil, false
	}
	root, err := os.OpenRoot(cacheDir)
	if err != nil {
		return nil, false
	}
	defer func() { _ = root.Close() }()
	sr, err := subdirRoot(root, sub, false)
	if err != nil {
		return nil, false
	}
	defer func() { _ = sr.Close() }()
	info, err := sr.Lstat(name)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	return info, true
}

func readRegularInSubdir(cacheDir, sub, name string, maxBytes int64) ([]byte, time.Time, bool) {
	if cacheDir == "" || name == "" {
		return nil, time.Time{}, false
	}
	root, err := os.OpenRoot(cacheDir)
	if err != nil {
		return nil, time.Time{}, false
	}
	defer func() { _ = root.Close() }()
	sr, err := subdirRoot(root, sub, false)
	if err != nil {
		return nil, time.Time{}, false
	}
	defer func() { _ = sr.Close() }()
	info, err := sr.Lstat(name)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, time.Time{}, false
	}
	if maxBytes > 0 && (info.Size() <= 0 || info.Size() > maxBytes) {
		return nil, time.Time{}, false
	}
	data, err := sr.ReadFile(name)
	if err != nil || len(data) == 0 || (maxBytes > 0 && int64(len(data)) > maxBytes) {
		return nil, time.Time{}, false
	}
	return data, info.ModTime(), true
}

func writeAtomicInRoot(subRoot *os.Root, name string, data []byte) (int64, bool) {
	if subRoot == nil || name == "" || len(data) == 0 {
		return 0, false
	}
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return 0, false
	}
	tmpName := name + "." + hex.EncodeToString(rnd[:]) + ".tmp"
	f, err := subRoot.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, false
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = subRoot.Remove(tmpName)
		return 0, false
	}
	if err := f.Close(); err != nil {
		_ = subRoot.Remove(tmpName)
		return 0, false
	}
	if err := subRoot.Rename(tmpName, name); err != nil {
		_ = subRoot.Remove(tmpName)
		return 0, false
	}
	return int64(len(data)), true
}

// isTempRandToken matches only exact 12-char lowercase hex tokens (writeAtomicInRoot)
// or all-digit decimal tokens (legacy os.CreateTemp) so words like "backup" or "archive"
// are never deleted as temp files.
func isTempRandToken(s string) bool {
	if s == "" {
		return false
	}
	allDigits := true
	allLowerHex := len(s) == 12
	for i := range len(s) {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isHexAlpha := c >= 'a' && c <= 'f'
		if !isDigit {
			allDigits = false
		}
		if !isDigit && !isHexAlpha {
			allLowerHex = false
		}
	}
	return allDigits || allLowerHex
}

func isValidAvatarSubdirFile(sub, name string) (stem string, isTmp bool, ok bool) {
	if name == "" || filepath.Base(name) != name {
		return "", false, false
	}
	parts := strings.Split(name, ".")
	if len(parts) < 2 || !isHexAvatarStem(parts[0]) {
		return "", false, false
	}
	ext := "." + strings.ToLower(parts[1])
	if !isAllowedAvatarSubdirExt(sub, ext) {
		return "", false, false
	}
	if len(parts) == 2 {
		return parts[0], false, true
	}
	if len(parts) == 4 && isTempRandToken(parts[2]) && strings.EqualFold(parts[3], "tmp") {
		return parts[0], true, true
	}
	return "", false, false
}

func isValidLegacyRootAvatarFile(name string) bool {
	if name == "" || filepath.Base(name) != name {
		return false
	}
	parts := strings.Split(name, ".")
	if len(parts) < 2 || !isHexAvatarStem(parts[0]) {
		return false
	}
	switch len(parts) {
	case 2:
		return strings.EqualFold(parts[1], "png")
	case 3:
		return strings.EqualFold(parts[1], "png") && strings.EqualFold(parts[2], "tmp")
	case 4:
		return strings.EqualFold(parts[1], "png") && isTempRandToken(parts[2]) && strings.EqualFold(parts[3], "tmp")
	default:
		return false
	}
}

func walkContainedSubdir(root *os.Root, sub string, fn func(subRoot *os.Root, ent os.DirEntry, stem string, isTmp bool) bool) bool {
	subRoot, subErr := subdirRoot(root, sub, false)
	if subErr != nil {
		return os.IsNotExist(subErr)
	}
	defer func() { _ = subRoot.Close() }()
	dirFile, openErr := subRoot.Open(".")
	if openErr != nil {
		return false
	}
	entries, readErr := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if readErr != nil {
		return false
	}
	okAll := true
	for _, ent := range entries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		stem, isTmp, ok := isValidAvatarSubdirFile(sub, ent.Name())
		if !ok {
			continue
		}
		if !fn(subRoot, ent, stem, isTmp) {
			okAll = false
		}
	}
	return okAll
}

func stemDiskBytesInRoot(root *os.Root, stem string) (int64, bool) {
	var total int64
	ok := true
	addSize := func(subRoot *os.Root, name string) {
		info, statErr := subRoot.Lstat(name)
		if statErr == nil {
			if !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				total += info.Size()
			}
			return
		}
		if !os.IsNotExist(statErr) {
			ok = false
		}
	}
	if fullRoot, err := subdirRoot(root, "full", false); err == nil {
		for _, spec := range avatarDiskExts {
			addSize(fullRoot, stem+spec.ext)
		}
		_ = fullRoot.Close()
	} else if !os.IsNotExist(err) {
		ok = false
	}
	if thumbRoot, err := subdirRoot(root, "thumb", false); err == nil {
		addSize(thumbRoot, stem+".png")
		_ = thumbRoot.Close()
	} else if !os.IsNotExist(err) {
		ok = false
	}
	if metaRoot, err := subdirRoot(root, "meta", false); err == nil {
		addSize(metaRoot, stem+".url")
		_ = metaRoot.Close()
	} else if !os.IsNotExist(err) {
		ok = false
	}
	return total, ok
}

func reconcileDiskBytesInRoot(root *os.Root) (int64, bool) {
	var total int64
	complete := true
	for _, sub := range []string{"full", "thumb", "meta"} {
		ok := walkContainedSubdir(root, sub, func(_ *os.Root, ent os.DirEntry, _ string, isTmp bool) bool {
			if isTmp {
				return true
			}
			info, statErr := ent.Info()
			if statErr != nil {
				return false
			}
			total += info.Size()
			return true
		})
		if !ok {
			complete = false
		}
	}
	return total, complete
}

func (s *AvatarStore) recordStemDiskWrite(writtenBytes, oldBytes int64, clean bool) {
	s.mu.Lock()
	s.diskWriteSeq++
	s.diskWriteEpoch++
	if !clean {
		s.diskBytesKnown = false
		s.diskReconcileFailedAt = time.Now()
		s.mu.Unlock()
		return
	}
	if s.diskBytesKnown {
		s.diskBytes = max(0, s.diskBytes+writtenBytes-oldBytes)
	}
	s.mu.Unlock()
}

func (s *AvatarStore) triggerBudgetPrune() {
	s.mu.Lock()
	if s.closed || !s.diskBytesKnown || s.maxDiskBytes <= 0 || s.diskBytes <= s.maxDiskBytes {
		s.mu.Unlock()
		return
	}
	if s.pruneScheduled {
		s.prunePending = true
		s.mu.Unlock()
		return
	}
	s.pruneScheduled = true
	s.prunePending = false
	s.pruneWG.Go(func() {
		for pass := 0; pass <= maxBudgetPrunePasses; pass++ {
			s.mu.Lock()
			if s.closed || !s.diskBytesKnown || s.maxDiskBytes <= 0 || s.diskBytes <= s.maxDiskBytes {
				s.pruneScheduled = false
				s.prunePending = false
				s.mu.Unlock()
				return
			}
			s.prunePending = false
			epochBefore := s.diskWriteEpoch
			bytesBefore := s.diskBytes
			s.mu.Unlock()

			_, freed, hadErr := s.pruneInternal()

			s.mu.Lock()
			pending := s.prunePending
			s.prunePending = false
			if hadErr || s.closed || !s.diskBytesKnown || s.maxDiskBytes <= 0 || s.diskBytes <= s.maxDiskBytes {
				s.pruneScheduled = false
				s.mu.Unlock()
				return
			}
			progressed := pending || s.diskWriteEpoch != epochBefore || (freed > 0 && s.diskBytes < bytesBefore)
			if !progressed || pass == maxBudgetPrunePasses {
				s.pruneScheduled = false
				s.mu.Unlock()
				return
			}
			s.mu.Unlock()
		}
	})
	s.mu.Unlock()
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
		if info, ok := statRegularInSubdir(cacheDir, "full", stem+spec.ext); ok {
			return info.ModTime(), true
		}
	}
	return time.Time{}, false
}

func readMetaURLFromDisk(cacheDir, stem string) string {
	if cacheDir == "" {
		return ""
	}
	data, _, ok := readRegularInSubdir(cacheDir, "meta", stem+".url", 8*1024)
	if !ok {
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
		data, modTime, ok := readRegularInSubdir(s.cacheDir, "full", stem+spec.ext, avatarStoreMaxBytes)
		if !ok {
			continue
		}
		if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data)); decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > avatarStoreMaxDim || cfg.Height > avatarStoreMaxDim || int64(cfg.Width)*int64(cfg.Height) > avatarStoreMaxPixels {
			continue
		}
		return cachedAvatarBytes{
			data:        data,
			contentType: spec.contentType,
			etag:        computeETag(data),
			fetchedAt:   modTime,
		}, true
	}
	return cachedAvatarBytes{}, false
}

func (s *AvatarStore) readThumbFromDisk(stem string) (cachedAvatarBytes, bool) {
	if s.cacheDir == "" {
		return cachedAvatarBytes{}, false
	}
	data, modTime, ok := readRegularInSubdir(s.cacheDir, "thumb", stem+".png", avatarStoreMaxBytes)
	if !ok {
		return cachedAvatarBytes{}, false
	}
	if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data)); decErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > avatarStoreMaxDim || cfg.Height > avatarStoreMaxDim || int64(cfg.Width)*int64(cfg.Height) > avatarStoreMaxPixels {
		return cachedAvatarBytes{}, false
	}
	return cachedAvatarBytes{
		data:        data,
		contentType: "image/png",
		etag:        computeETag(data),
		fetchedAt:   modTime,
	}, true
}
