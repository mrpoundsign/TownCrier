package app

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	defaultTikTokLikeDebounce       = 4 * time.Second
	defaultTikTokLikeMaxHold        = 8 * time.Second
	defaultTikTokLikeTickerThrottle = 500 * time.Millisecond
	defaultTikTokLikeTickerSession  = 5 * time.Second
)

type pendingLikeBurst struct {
	channel     string
	userID      string
	userName    string
	displayName string
	avatarURL   string
	userColor   string
	roles       []string
	count       int
	totalLikes  int
	firstAt     time.Time
	timer       *time.Timer
}

// tiktokLikeTracker maintains the live TikTok stream total like count and emits either
// debounced ephemeral chat feed entries or throttled single-slot bottom ticker updates
// without writing to SQLite or triggering TTS.
type tiktokLikeTracker struct {
	mu                   sync.Mutex
	debounceWindow       time.Duration
	maxHoldWindow        time.Duration
	tickerThrottleWindow time.Duration
	tickerSessionWindow  time.Duration
	channel              string
	totalLikes           int
	closed               bool
	pending              map[string]*pendingLikeBurst
	tickerLastEmit        time.Time
	tickerPending         *pendingLikeBurst
	tickerTimer           *time.Timer
	tickerTimerGen        uint64
	tickerActiveUserKey   string
	tickerActiveCount     int
	tickerActiveAvatarURL string
	tickerActiveUserColor string
	tickerActiveRoles     []string
	tickerActiveAt        time.Time
	seq                  atomic.Uint64
	onTotalChanged       func(channel string, total int)
	onFeedEntry          func(entry *eventlog.Entry)
	onTickerEntry        func(entry *eventlog.Entry)
}

func newTikTokLikeTracker(
	debounceWindow time.Duration,
	maxHoldWindow time.Duration,
	onTotalChanged func(channel string, total int),
	onFeedEntry func(entry *eventlog.Entry),
	onTickerEntry func(entry *eventlog.Entry),
) *tiktokLikeTracker {
	if debounceWindow <= 0 {
		debounceWindow = defaultTikTokLikeDebounce
	}
	if maxHoldWindow < debounceWindow {
		maxHoldWindow = max(defaultTikTokLikeMaxHold, debounceWindow)
	}
	return &tiktokLikeTracker{
		debounceWindow:       debounceWindow,
		maxHoldWindow:        maxHoldWindow,
		tickerThrottleWindow: defaultTikTokLikeTickerThrottle,
		tickerSessionWindow:  defaultTikTokLikeTickerSession,
		pending:              make(map[string]*pendingLikeBurst),
		onTotalChanged:       onTotalChanged,
		onFeedEntry:          onFeedEntry,
		onTickerEntry:        onTickerEntry,
	}
}

func formatTikTokLikeText(count int) string {
	if count <= 1 {
		return "Liked the stream"
	}
	return fmt.Sprintf("Liked the stream (×%d)", count)
}

func formatTikTokLikeTickerText(count int) string {
	if count <= 1 {
		return "liked the stream"
	}
	return fmt.Sprintf("liked the stream (×%d)", count)
}

func (t *tiktokLikeTracker) stopPendingLocked() {
	for k, b := range t.pending {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(t.pending, k)
	}
	t.tickerTimerGen++
	if t.tickerTimer != nil {
		t.tickerTimer.Stop()
		t.tickerTimer = nil
	}
	t.tickerPending = nil
	t.tickerActiveUserKey = ""
	t.tickerActiveCount = 0
	t.tickerActiveAvatarURL = ""
	t.tickerActiveUserColor = ""
	t.tickerActiveRoles = nil
	t.tickerActiveAt = time.Time{}
	t.tickerLastEmit = time.Time{}
}

// SeedRoomLikes initializes or refreshes the live room total like count on TikTok WebCast handshake.
func (t *tiktokLikeTracker) SeedRoomLikes(channel string, totalLikes int) {
	if t == nil {
		return
	}
	cleanChan := strings.TrimPrefix(strings.TrimSpace(channel), "@")
	cleanTotal := max(0, totalLikes)

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	if !strings.EqualFold(t.channel, cleanChan) || cleanTotal < t.totalLikes {
		t.stopPendingLocked()
		t.channel = cleanChan
		t.totalLikes = cleanTotal
	} else if cleanTotal > t.totalLikes {
		t.totalLikes = cleanTotal
	}
	outChan := t.channel
	outTotal := t.totalLikes
	cb := t.onTotalChanged
	t.mu.Unlock()

	if cb != nil {
		cb(outChan, outTotal)
	}
}

// Reset clears the live TikTok likes state when the stream disconnects or goes offline.
func (t *tiktokLikeTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	hadState := t.channel != "" || t.totalLikes != 0 || len(t.pending) > 0
	t.stopPendingLocked()
	t.channel = ""
	t.totalLikes = 0
	cb := t.onTotalChanged
	t.mu.Unlock()

	if hadState && cb != nil {
		cb("", 0)
	}
}

// Snapshot returns the current active TikTok channel and live total like count.
func (t *tiktokLikeTracker) Snapshot() (channel string, total int) {
	if t == nil {
		return "", 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.channel, t.totalLikes
}

// RecordLike updates the live total like count and, depending on mode, emits either
// debounced chat feed rows ("feed") or throttled single-slot bottom ticker updates ("ticker").
func (t *tiktokLikeTracker) RecordLike(ev *chat.Event, mode string) {
	if t == nil || ev == nil {
		return
	}
	normMode := config.NormalizeChatOverlayTikTokLikesMode(mode)

	var (
		totalIncreased bool
		outChan        string
		outTotal       int
		totalCB        func(string, int)
		flushedBurst   *pendingLikeBurst
		feedCB         func(*eventlog.Entry)
		tickerFlush    *pendingLikeBurst
		tickerCB       func(*eventlog.Entry)
	)

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}

	prevChan := t.channel
	prevTotal := t.totalLikes
	if ch := strings.TrimPrefix(strings.TrimSpace(ev.Channel), "@"); ch != "" && t.channel == "" {
		t.channel = ch
	}

	if int(ev.UnitAmount) > t.totalLikes {
		t.totalLikes = int(ev.UnitAmount)
	} else if ev.Count > 0 {
		t.totalLikes += ev.Count
	}

	if t.totalLikes > prevTotal || (t.channel != prevChan && t.totalLikes > 0) {
		totalIncreased = true
		outChan = t.channel
		outTotal = t.totalLikes
		totalCB = t.onTotalChanged
	}

	if ev.Count > 0 && (normMode == config.TikTokLikesModeFeed || normMode == config.TikTokLikesModeTicker) {
		userKey := strings.ToLower(strings.TrimSpace(ev.UserID))
		if userKey == "" {
			userKey = strings.ToLower(strings.TrimSpace(ev.UserName))
		}
		if userKey == "" {
			userKey = strings.ToLower(strings.TrimSpace(ev.DisplayName))
		}
		if userKey == "" {
			userKey = "viewer"
		}

		displayName := strings.TrimSpace(ev.DisplayName)
		if displayName == "" {
			displayName = strings.TrimSpace(ev.UserName)
		}
		if displayName == "" {
			displayName = "Viewer"
		}
		userName := strings.TrimSpace(ev.UserName)
		if userName == "" {
			userName = displayName
		}

		now := time.Now()
		switch normMode {
		case config.TikTokLikesModeFeed:
			if existing, ok := t.pending[userKey]; ok {
				existing.count += ev.Count
				existing.totalLikes = t.totalLikes
				if ev.Channel != "" {
					existing.channel = strings.TrimPrefix(strings.TrimSpace(ev.Channel), "@")
				}
				if userName != "" {
					existing.userName = userName
				}
				if displayName != "" {
					existing.displayName = displayName
				}
				if ev.AvatarURL != "" {
					existing.avatarURL = ev.AvatarURL
				}
				if ev.UserColor != "" {
					existing.userColor = ev.UserColor
				}
				if len(ev.Roles) > 0 {
					existing.roles = slices.Clone(ev.Roles)
				}
				remainingHold := t.maxHoldWindow - now.Sub(existing.firstAt)
				if remainingHold <= 0 {
					if existing.timer != nil {
						existing.timer.Stop()
					}
					flushedBurst = existing
					delete(t.pending, userKey)
					feedCB = t.onFeedEntry
				} else {
					delay := min(t.debounceWindow, remainingHold)
					if existing.timer != nil {
						existing.timer.Reset(delay)
					}
				}
			} else {
				delay := min(t.debounceWindow, t.maxHoldWindow)
				burst := &pendingLikeBurst{
					channel:     strings.TrimPrefix(strings.TrimSpace(ev.Channel), "@"),
					userID:      strings.TrimSpace(ev.UserID),
					userName:    userName,
					displayName: displayName,
					avatarURL:   strings.TrimSpace(ev.AvatarURL),
					userColor:   chat.NormalizeHexColor(ev.UserColor),
					roles:       slices.Clone(ev.Roles),
					count:       ev.Count,
					totalLikes:  t.totalLikes,
					firstAt:     now,
				}
				if burst.channel == "" {
					burst.channel = t.channel
				}
				burst.timer = time.AfterFunc(delay, func() {
					t.flushKey(userKey)
				})
				t.pending[userKey] = burst
			}

		case config.TikTokLikesModeTicker:
			sameActiveUser := t.tickerActiveUserKey == userKey && now.Sub(t.tickerActiveAt) <= t.tickerSessionWindow
			if sameActiveUser {
				t.tickerActiveCount += ev.Count
			} else {
				t.tickerActiveUserKey = userKey
				t.tickerActiveCount = ev.Count
				t.tickerActiveAvatarURL = ""
				t.tickerActiveUserColor = ""
				t.tickerActiveRoles = nil
			}
			t.tickerActiveAt = now
			if av := strings.TrimSpace(ev.AvatarURL); av != "" {
				t.tickerActiveAvatarURL = av
			}
			if col := chat.NormalizeHexColor(ev.UserColor); col != "" {
				t.tickerActiveUserColor = col
			}
			if len(ev.Roles) > 0 {
				t.tickerActiveRoles = slices.Clone(ev.Roles)
			}

			burst := &pendingLikeBurst{
				channel:     strings.TrimPrefix(strings.TrimSpace(ev.Channel), "@"),
				userID:      strings.TrimSpace(ev.UserID),
				userName:    userName,
				displayName: displayName,
				avatarURL:   t.tickerActiveAvatarURL,
				userColor:   t.tickerActiveUserColor,
				roles:       slices.Clone(t.tickerActiveRoles),
				count:       t.tickerActiveCount,
				totalLikes:  t.totalLikes,
				firstAt:     now,
			}
			if burst.channel == "" {
				burst.channel = t.channel
			}

			if t.tickerLastEmit.IsZero() || now.Sub(t.tickerLastEmit) >= t.tickerThrottleWindow {
				t.tickerTimerGen++
				if t.tickerTimer != nil {
					t.tickerTimer.Stop()
					t.tickerTimer = nil
				}
				t.tickerPending = nil
				t.tickerLastEmit = now
				tickerFlush = burst
				tickerCB = t.onTickerEntry
			} else {
				t.tickerPending = burst
				if t.tickerTimer == nil {
					remaining := t.tickerThrottleWindow - now.Sub(t.tickerLastEmit)
					if remaining <= 0 {
						remaining = time.Millisecond
					}
					t.tickerTimerGen++
					gen := t.tickerTimerGen
					t.tickerTimer = time.AfterFunc(remaining, func() {
						t.flushTicker(gen)
					})
				}
			}
		}
	}
	t.mu.Unlock()

	if totalIncreased && totalCB != nil {
		totalCB(outChan, outTotal)
	}
	if flushedBurst != nil && feedCB != nil {
		feedCB(t.buildEntry(flushedBurst))
	}
	if tickerFlush != nil && tickerCB != nil {
		tickerCB(t.buildTickerEntry(tickerFlush))
	}
}

func (t *tiktokLikeTracker) flushTicker(gen uint64) {
	t.mu.Lock()
	if t.closed || t.tickerTimerGen != gen || t.tickerPending == nil {
		t.mu.Unlock()
		return
	}
	burst := t.tickerPending
	t.tickerPending = nil
	t.tickerTimer = nil
	t.tickerLastEmit = time.Now()
	tickerCB := t.onTickerEntry
	t.mu.Unlock()

	if tickerCB != nil {
		tickerCB(t.buildTickerEntry(burst))
	}
}

func (t *tiktokLikeTracker) flushKey(userKey string) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	burst, ok := t.pending[userKey]
	if !ok {
		t.mu.Unlock()
		return
	}
	delete(t.pending, userKey)
	feedCB := t.onFeedEntry
	t.mu.Unlock()

	if feedCB != nil {
		feedCB(t.buildEntry(burst))
	}
}

func (t *tiktokLikeTracker) buildEntry(b *pendingLikeBurst) *eventlog.Entry {
	now := time.Now().UTC()
	return &eventlog.Entry{
		ID:            fmt.Sprintf("tt-like-feed-%d-%d", now.UnixNano(), t.seq.Add(1)),
		CreatedAt:     now,
		UpdatedAt:     now,
		Platform:      "tiktok",
		Channel:       b.channel,
		Kind:          string(chat.EventKindLike),
		IsPaidOrEvent: false,
		UserID:        b.userID,
		UserName:      b.userName,
		DisplayName:   b.displayName,
		AvatarURL:     b.avatarURL,
		UserColor:     b.userColor,
		Roles:         slices.Clone(b.roles),
		RawText:       formatTikTokLikeText(b.count),
		Amount:        float64(b.count),
		UnitAmount:    float64(b.totalLikes),
		Currency:      "likes",
		Count:         b.count,
	}
}

func (t *tiktokLikeTracker) buildTickerEntry(b *pendingLikeBurst) *eventlog.Entry {
	now := time.Now().UTC()
	return &eventlog.Entry{
		ID:            fmt.Sprintf("tt-like-ticker-%d-%d", now.UnixNano(), t.seq.Add(1)),
		CreatedAt:     now,
		UpdatedAt:     now,
		Platform:      "tiktok",
		Channel:       b.channel,
		Kind:          string(chat.EventKindLike),
		IsPaidOrEvent: false,
		UserID:        b.userID,
		UserName:      b.userName,
		DisplayName:   b.displayName,
		AvatarURL:     b.avatarURL,
		UserColor:     b.userColor,
		Roles:         slices.Clone(b.roles),
		RawText:       formatTikTokLikeTickerText(b.count),
		Amount:        float64(b.count),
		UnitAmount:    float64(b.totalLikes),
		Currency:      "likes",
		Count:         b.count,
	}
}

// Close cancels all pending debounce timers without emitting further entries.
func (t *tiktokLikeTracker) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	t.stopPendingLocked()
}
