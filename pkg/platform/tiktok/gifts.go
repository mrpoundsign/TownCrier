package tiktok

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mrpoundsign/gotiktoklive"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

const (
	DefaultGiftDebounceWindow = 2 * time.Second
	defaultGiftRecentFlushTTL = 15 * time.Second
)

// Known fallback icon URLs for common TikTok gifts when room GiftInfo is unavailable.
const (
	DefaultHeartMeGiftID  int64 = 7934
	DefaultHeartMeIconURL       = "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/d56945782445b0b8c8658ed44f894c7b~tplv-obj.webp"
	DefaultRoseGiftID     int64 = 5655
	DefaultRoseIconURL          = "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/eba3a9bb85c33e017f3648eaf88d7189~tplv-obj.webp"
)

// GiftCatalogEntry holds metadata and icon URL for a TikTok gift.
type GiftCatalogEntry struct {
	ID       int64
	Name     string
	Diamonds int
	ImageURL string
}

// GiftCatalog caches TikTok gift definitions by ID and case-insensitive name.
type GiftCatalog struct {
	mu     sync.RWMutex
	byID   map[int64]GiftCatalogEntry
	byName map[string]GiftCatalogEntry
}

// NewGiftCatalog creates a GiftCatalog pre-populated with common fallback gifts (Heart Me, Rose).
func NewGiftCatalog() *GiftCatalog {
	c := &GiftCatalog{
		byID:   make(map[int64]GiftCatalogEntry),
		byName: make(map[string]GiftCatalogEntry),
	}
	c.Register(GiftCatalogEntry{
		ID:       DefaultHeartMeGiftID,
		Name:     "Heart Me",
		Diamonds: 1,
		ImageURL: DefaultHeartMeIconURL,
	})
	c.Register(GiftCatalogEntry{
		ID:       DefaultRoseGiftID,
		Name:     "Rose",
		Diamonds: 1,
		ImageURL: DefaultRoseIconURL,
	})
	return c
}

// Register adds or updates a gift entry in the catalog.
func (c *GiftCatalog) Register(entry GiftCatalogEntry) {
	if c == nil {
		return
	}
	entry.Name = strings.TrimSpace(entry.Name)
	entry.ImageURL = strings.TrimSpace(entry.ImageURL)
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry.ID > 0 {
		c.byID[entry.ID] = entry
	}
	if entry.Name != "" {
		c.byName[strings.ToLower(entry.Name)] = entry
	}
}

// PopulateFromGiftInfo loads all gifts from gotiktoklive's room GiftInfo response.
func (c *GiftCatalog) PopulateFromGiftInfo(info *gotiktoklive.GiftInfo) {
	if c == nil || info == nil {
		return
	}
	for _, g := range info.Gifts {
		imgURL := firstNonEmptyURL(g.Icon.URLList)
		if imgURL == "" {
			imgURL = firstNonEmptyURL(g.Image.URLList)
		}
		if g.ID <= 0 && g.Name == "" {
			continue
		}
		c.Register(GiftCatalogEntry{
			ID:       int64(g.ID),
			Name:     g.Name,
			Diamonds: g.DiamondCount,
			ImageURL: imgURL,
		})
	}
}

// Lookup resolves a gift by ID first, then by case-insensitive name.
func (c *GiftCatalog) Lookup(id int64, name string) (GiftCatalogEntry, bool) {
	if c == nil {
		return GiftCatalogEntry{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if id > 0 {
		if e, ok := c.byID[id]; ok {
			return e, true
		}
	}
	cleanName := strings.ToLower(strings.TrimSpace(name))
	if cleanName != "" {
		if e, ok := c.byName[cleanName]; ok {
			return e, true
		}
	}
	return GiftCatalogEntry{}, false
}

// List returns a deduplicated snapshot of all cataloged TikTok gifts sorted alphabetically by name.
func (c *GiftCatalog) List() []GiftCatalogEntry {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	out := make([]GiftCatalogEntry, 0, max(len(c.byID), len(c.byName)))
	seenName := make(map[string]struct{}, len(c.byName))
	for _, entry := range c.byID {
		out = append(out, entry)
		if entry.Name != "" {
			seenName[strings.ToLower(entry.Name)] = struct{}{}
		}
	}
	for lowerName, entry := range c.byName {
		if _, exists := seenName[lowerName]; exists {
			continue
		}
		out = append(out, entry)
	}
	c.mu.RUnlock()

	slices.SortFunc(out, func(a, b GiftCatalogEntry) int {
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Diamonds, b.Diamonds); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func firstNonEmptyURL(urls []string) string {
	for _, u := range urls {
		trimmed := strings.TrimSpace(u)
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// GiftInput represents a raw TikTok gift event fed into the streak debouncer.
type GiftInput struct {
	MessageID    string
	UserID       string
	UserName     string
	DisplayName  string
	AvatarURL    string
	Roles        []string
	FanClubLevel int
	GiftID       int64
	GroupID      int64
	GiftName     string
	UnitDiamonds int
	RepeatCount  int
	RepeatEnd    bool
	IsStreakable bool
	ImageURL     string
	Timestamp    time.Time
}

type pendingStreak struct {
	input        GiftInput
	emittedCount int
	timer        *time.Timer
}

type recentStreak struct {
	emittedCount int
	repeatEnd    bool
	hasGroupID   bool
	expiresAt    time.Time
}

// GiftDebouncer coalesces rapid TikTok gift combo streaks into a single announcement (D33).
// Streakable gifts are flushed immediately when RepeatEnd is true, or after the sliding
// debounce window (default 2s) expires without further increments. Recently flushed
// streaks are retained for a short TTL so delayed RepeatEnd frames do not emit duplicates.
type GiftDebouncer struct {
	mu        sync.Mutex
	window    time.Duration
	recentTTL time.Duration
	nowFn     func() time.Time
	onEmit    func(ev *chat.Event)
	pending   map[string]*pendingStreak
	recent    map[string]recentStreak
	closed    bool
}

// NewGiftDebouncer creates a new GiftDebouncer with the given debounce window and callback.
func NewGiftDebouncer(window time.Duration, onEmit func(ev *chat.Event)) *GiftDebouncer {
	if window <= 0 {
		window = DefaultGiftDebounceWindow
	}
	return &GiftDebouncer{
		window:    window,
		recentTTL: max(defaultGiftRecentFlushTTL, window*4),
		nowFn:     time.Now,
		onEmit:    onEmit,
		pending:   make(map[string]*pendingStreak),
		recent:    make(map[string]recentStreak),
	}
}

func (d *GiftDebouncer) pruneRecentLocked(now time.Time) {
	for k, rec := range d.recent {
		if !now.Before(rec.expiresAt) {
			delete(d.recent, k)
		}
	}
}

// Submit processes an incoming TikTok gift event, either emitting immediately or debouncing a streak.
func (d *GiftDebouncer) Submit(in GiftInput) {
	if in.RepeatCount <= 0 {
		in.RepeatCount = 1
	}
	if in.GiftName == "" {
		in.GiftName = "Gift"
	}
	if in.Timestamp.IsZero() {
		in.Timestamp = time.Now()
	}

	if !in.IsStreakable {
		ev := buildGiftChatEvent(in)
		if d.onEmit != nil {
			d.onEmit(ev)
		}
		return
	}

	userKey := in.UserID
	if userKey == "" {
		userKey = in.UserName
	}
	streakKey := userKey + ":" + strconv.FormatInt(in.GiftID, 10)
	if in.GroupID != 0 {
		streakKey += ":" + strconv.FormatInt(in.GroupID, 10)
	}

	var immediateEmit *chat.Event

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	now := d.nowFn()
	d.pruneRecentLocked(now)

	existing, exists := d.pending[streakKey]
	if exists {
		prevImageURL := existing.input.ImageURL
		if in.RepeatCount >= existing.input.RepeatCount {
			existing.input = in
			if existing.input.ImageURL == "" {
				existing.input.ImageURL = prevImageURL
			}
		} else {
			existing.input.RepeatEnd = in.RepeatEnd
			if existing.input.ImageURL == "" {
				existing.input.ImageURL = in.ImageURL
			}
		}
		if in.RepeatEnd {
			existing.timer.Stop()
			finalInput := existing.input
			alreadyEmitted := existing.emittedCount
			delete(d.pending, streakKey)
			d.recent[streakKey] = recentStreak{
				emittedCount: max(alreadyEmitted, finalInput.RepeatCount),
				repeatEnd:    true,
				hasGroupID:   finalInput.GroupID != 0,
				expiresAt:    now.Add(d.recentTTL),
			}
			if delta := finalInput.RepeatCount - alreadyEmitted; delta > 0 {
				emitInput := finalInput
				emitInput.RepeatCount = delta
				immediateEmit = buildGiftChatEvent(emitInput)
			}
		} else {
			existing.timer.Reset(d.window)
		}
	} else {
		rec, hasRecent := d.recent[streakKey]
		switch {
		case hasRecent && rec.hasGroupID:
			switch {
			case in.RepeatCount <= rec.emittedCount:
				rec.repeatEnd = rec.repeatEnd || in.RepeatEnd
				rec.expiresAt = now.Add(d.recentTTL)
				d.recent[streakKey] = rec
			case in.RepeatEnd:
				delta := in.RepeatCount - rec.emittedCount
				d.recent[streakKey] = recentStreak{
					emittedCount: in.RepeatCount,
					repeatEnd:    true,
					hasGroupID:   true,
					expiresAt:    now.Add(d.recentTTL),
				}
				emitInput := in
				emitInput.RepeatCount = delta
				immediateEmit = buildGiftChatEvent(emitInput)
			default:
				delete(d.recent, streakKey)
				ps := &pendingStreak{
					input:        in,
					emittedCount: rec.emittedCount,
				}
				ps.timer = time.AfterFunc(d.window, func() {
					d.flushKey(streakKey, ps)
				})
				d.pending[streakKey] = ps
			}
		case hasRecent && !rec.repeatEnd:
			switch {
			case in.RepeatEnd:
				if in.RepeatCount <= rec.emittedCount {
					rec.repeatEnd = true
					rec.expiresAt = now.Add(d.recentTTL)
					d.recent[streakKey] = rec
				} else {
					delta := in.RepeatCount - rec.emittedCount
					d.recent[streakKey] = recentStreak{
						emittedCount: in.RepeatCount,
						repeatEnd:    true,
						hasGroupID:   false,
						expiresAt:    now.Add(d.recentTTL),
					}
					emitInput := in
					emitInput.RepeatCount = delta
					immediateEmit = buildGiftChatEvent(emitInput)
				}
			case in.RepeatCount > rec.emittedCount:
				delete(d.recent, streakKey)
				ps := &pendingStreak{
					input:        in,
					emittedCount: rec.emittedCount,
				}
				ps.timer = time.AfterFunc(d.window, func() {
					d.flushKey(streakKey, ps)
				})
				d.pending[streakKey] = ps
			default:
				delete(d.recent, streakKey)
				ps := &pendingStreak{
					input:        in,
					emittedCount: 0,
				}
				ps.timer = time.AfterFunc(d.window, func() {
					d.flushKey(streakKey, ps)
				})
				d.pending[streakKey] = ps
			}
		default:
			if in.RepeatEnd {
				d.recent[streakKey] = recentStreak{
					emittedCount: in.RepeatCount,
					repeatEnd:    true,
					hasGroupID:   in.GroupID != 0,
					expiresAt:    now.Add(d.recentTTL),
				}
				immediateEmit = buildGiftChatEvent(in)
			} else {
				ps := &pendingStreak{
					input:        in,
					emittedCount: 0,
				}
				ps.timer = time.AfterFunc(d.window, func() {
					d.flushKey(streakKey, ps)
				})
				d.pending[streakKey] = ps
			}
		}
	}
	d.mu.Unlock()

	if immediateEmit != nil && d.onEmit != nil {
		d.onEmit(immediateEmit)
	}
}

func (d *GiftDebouncer) flushKey(streakKey string, expected *pendingStreak) {
	d.mu.Lock()
	ps, ok := d.pending[streakKey]
	if !ok || ps != expected || d.closed {
		d.mu.Unlock()
		return
	}
	finalInput := ps.input
	alreadyEmitted := ps.emittedCount
	delete(d.pending, streakKey)
	now := d.nowFn()
	d.pruneRecentLocked(now)
	d.recent[streakKey] = recentStreak{
		emittedCount: max(alreadyEmitted, finalInput.RepeatCount),
		repeatEnd:    false,
		hasGroupID:   finalInput.GroupID != 0,
		expiresAt:    now.Add(d.recentTTL),
	}
	d.mu.Unlock()

	if delta := finalInput.RepeatCount - alreadyEmitted; delta > 0 && d.onEmit != nil {
		finalInput.RepeatCount = delta
		d.onEmit(buildGiftChatEvent(finalInput))
	}
}

// Close cancels all active debounce timers without emitting further events.
func (d *GiftDebouncer) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	for k, ps := range d.pending {
		ps.timer.Stop()
		delete(d.pending, k)
	}
	clear(d.recent)
}

func buildGiftChatEvent(in GiftInput) *chat.Event {
	count := in.RepeatCount
	if count <= 0 {
		count = 1
	}
	totalDiamonds := float64(in.UnitDiamonds * count)
	msgID := in.MessageID
	if msgID == "" {
		msgID = fmt.Sprintf("tt-gift-%s-%d-%d", in.UserID, in.GiftID, in.Timestamp.UnixNano())
	}
	var spans []chat.EmoteSpan
	if imgURL := strings.TrimSpace(in.ImageURL); imgURL != "" {
		spans = []chat.EmoteSpan{
			{
				Start: 0,
				End:   utf8.RuneCountInString(in.GiftName),
				ID:    strconv.FormatInt(in.GiftID, 10),
				Name:  in.GiftName,
				URL:   imgURL,
			},
		}
	}
	return &chat.Event{
		ID:           msgID,
		Platform:     "tiktok",
		Kind:         chat.EventKindGift,
		Timestamp:    in.Timestamp,
		UserID:       in.UserID,
		UserName:     in.UserName,
		DisplayName:  in.DisplayName,
		AvatarURL:    in.AvatarURL,
		Roles:        in.Roles,
		FanClubLevel: in.FanClubLevel,
		Text:         in.GiftName,
		ItemName:     in.GiftName,
		RewardTitle:  in.GiftName,
		EmoteSpans:   spans,
		Count:        count,
		UnitAmount:   float64(in.UnitDiamonds),
		Amount:       totalDiamonds,
		Currency:     "Diamonds",
	}
}

