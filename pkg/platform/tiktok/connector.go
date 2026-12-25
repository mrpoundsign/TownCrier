package tiktok

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mrpoundsign/gotiktoklive"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/syncx"
)

// ConnectionStatus represents the live TikTok connection state.
type ConnectionStatus string

const (
	StatusDisconnected     ConnectionStatus = "disconnected"
	StatusWaitingForStream ConnectionStatus = "waiting"
	StatusConnected        ConnectionStatus = "connected"
)

const (
	defaultStreamWaitPoll          = 15 * time.Second
	defaultStreamIdleTimeout       = 90 * time.Second
	defaultHeartbeatInterval       = 60 * time.Second
	defaultHeartMeBarrageDedupWindow = 15 * time.Second
	offlinePollLogEveryN           = 20
)

// ErrStreamNotLive indicates that the target TikTok user is not currently broadcasting live.
var ErrStreamNotLive = errors.New("livestream is not currently live")

// NormalizeUsername extracts the clean TikTok uniqueId from a @handle, username, or TikTok URL.
func NormalizeUsername(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		if u, err := url.Parse(trimmed); err == nil {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) > 0 && parts[0] != "" {
				return strings.TrimPrefix(parts[0], "@")
			}
		}
	}
	return strings.TrimPrefix(trimmed, "@")
}

type streamSessionStats struct {
	connectedAt    time.Time
	lastEventAt    time.Time
	totalEvents    int
	chatEvents     int
	giftEvents     int
	followEvents   int
	shareEvents    int
	viewerEvents   int
	likeEvents     int
	roomEvents     int
	controlEvents  int
	historySkipped int
	latestViewers  int
}

// LiveTracker is the minimal TikTok WebCast stream-tracking surface used by Connector.
type LiveTracker interface {
	TrackUser(username string) (<-chan gotiktoklive.Event, func(), error)
	CheckLiveUser(ctx context.Context, username string) (bool, error)
}

// Connector manages zero-config TikTok Live WebCast tracking and gift streak debouncing.
type Connector struct {
	mu                sync.Mutex
	clientMu          sync.Mutex
	ttClient          *gotiktoklive.TikTok
	waitInterval      time.Duration
	debounceWindow    time.Duration
	streamIdleTimeout time.Duration
	heartbeatInterval time.Duration
	username          string
	status            ConnectionStatus
	running           bool
	cancelFn           context.CancelFunc
	debouncer          *GiftDebouncer
	catalog            *GiftCatalog
	heartMeDedupWindow time.Duration
	recentHeartMe      map[string]time.Time
	trackUserFn        func(username string) (<-chan gotiktoklive.Event, func(), error)
	checkLiveFn       func(ctx context.Context, username string) (bool, error)
	onEvent           func(event *chat.Event)
	onStatusChange    func(status ConnectionStatus, detail string)
	onRoomLikes       func(channel string, totalLikes int)
	sendChatFn        func(ctx context.Context, text string) error
	statusFIFO        syncx.FIFO
}

// NewConnector creates a new TikTok Live connector.
func NewConnector(
	onEvent func(event *chat.Event),
	onStatusChange func(status ConnectionStatus, detail string),
) *Connector {
	c := &Connector{
		waitInterval:      defaultStreamWaitPoll,
		debounceWindow:    DefaultGiftDebounceWindow,
		streamIdleTimeout: defaultStreamIdleTimeout,
		heartbeatInterval: defaultHeartbeatInterval,
		status:             StatusDisconnected,
		catalog:            NewGiftCatalog(),
		heartMeDedupWindow: defaultHeartMeBarrageDedupWindow,
		recentHeartMe:      make(map[string]time.Time),
		onEvent:            onEvent,
		onStatusChange:    onStatusChange,
	}
	return c
}

// SetLiveTracker overrides the TikTok WebCast tracker used for live checks and event streams (used in tests).
func (c *Connector) SetLiveTracker(tracker LiveTracker) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tracker == nil {
		c.trackUserFn = nil
		c.checkLiveFn = nil
		return
	}
	c.trackUserFn = tracker.TrackUser
	c.checkLiveFn = tracker.CheckLiveUser
}

// Catalog returns the TikTok gift metadata and icon catalog.
func (c *Connector) Catalog() *GiftCatalog {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.catalog
}

// SetOnRoomLikes registers a callback invoked with the initial room like count upon WebCast handshake.
func (c *Connector) SetOnRoomLikes(fn func(channel string, totalLikes int)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onRoomLikes = fn
}

// SetOutboundChatSender registers the outbound chat bridge (e.g. TikFinity via Streamer.bot WS).
func (c *Connector) SetOutboundChatSender(fn func(ctx context.Context, text string) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sendChatFn = fn
}

// CanSendChat reports whether an outbound chat sender is currently configured.
func (c *Connector) CanSendChat() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sendChatFn != nil
}

// SendChatMessage dispatches an outbound chat message through the configured TikFinity/bridge sender.
func (c *Connector) SendChatMessage(ctx context.Context, text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return errors.New("chat message cannot be empty")
	}
	c.mu.Lock()
	fn := c.sendChatFn
	c.mu.Unlock()
	if fn == nil {
		return errors.New("tiktok outbound chat bridge is not configured")
	}
	return fn(ctx, trimmed)
}

func (c *Connector) ensureClient() (*gotiktoklive.TikTok, error) {
	c.clientMu.Lock()
	defer c.clientMu.Unlock()

	if c.ttClient != nil {
		return c.ttClient, nil
	}

	// DisableSigningLimitsValidation prevents gotiktoklive from querying EulerStream's
	// /webcast/rate_limits endpoint on initialization, and DisableInterruptHandler lets
	// TownCrier manage shutdown gracefully via tt.Close() without os.Exit(0).
	tt, err := gotiktoklive.NewTikTok(
		gotiktoklive.DisableSigningLimitsValidation,
		gotiktoklive.DisableInterruptHandler,
	)
	if err != nil {
		return nil, fmt.Errorf("init gotiktoklive client: %w", err)
	}
	tt.SetInfoHandler(func(args ...any) {
		log.Printf("[TikTok] WebCast info: %v", args)
	})
	tt.SetErrorHandler(func(args ...any) {
		log.Printf("[TikTok] WebCast warning/error: %v", args)
	})
	tt.SetWarnHandler(func(args ...any) {
		log.Printf("[TikTok] WebCast warn: %v", args)
	})

	c.ttClient = tt
	log.Printf("[TikTok] Initialized persistent WebCast client (signingLimitsValidation=disabled, interruptHandler=disabled)")
	return tt, nil
}

func (c *Connector) closeClient() {
	c.clientMu.Lock()
	tt := c.ttClient
	c.ttClient = nil
	c.clientMu.Unlock()
	if tt != nil {
		tt.Close()
	}
}

// CheckLiveUser checks whether the given TikTok username is currently live without consuming
// any EulerStream signing quota.
func (c *Connector) CheckLiveUser(ctx context.Context, username string) (bool, error) {
	cleanUser := NormalizeUsername(username)
	if cleanUser == "" {
		return false, errors.New("empty TikTok username")
	}
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	c.mu.Lock()
	fn := c.checkLiveFn
	c.mu.Unlock()
	if fn == nil {
		fn = c.defaultCheckLiveUser
	}
	return fn(ctx, cleanUser)
}

func (c *Connector) defaultCheckLiveUser(ctx context.Context, username string) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	tt, err := c.ensureClient()
	if err != nil {
		return false, err
	}
	info, roomID, userStatus, roomStatus, err := fetchLiveRoomPreCheck(tt, username)
	if err != nil {
		if isOfflineError(err) {
			return false, nil
		}
		return false, err
	}
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	alive, aliveErr := tt.IsLive(info)
	if aliveErr != nil {
		log.Printf("[TikTok] CheckLiveUser room/check_alive warning for @%s (roomID=%s, userStatus=%d, roomStatus=%d): %v", username, roomID, userStatus, roomStatus, aliveErr)
		return userStatus == 2 || roomStatus == 2, nil
	}
	log.Printf("[TikTok] CheckLiveUser for @%s: roomID=%s, userStatus=%d, roomStatus=%d, alive=%v", username, roomID, userStatus, roomStatus, alive)
	return alive, nil
}

func fetchLiveRoomPreCheck(tt *gotiktoklive.TikTok, username string) (gotiktoklive.LiveRoomUserInfo, string, int, int, error) {
	info, err := tt.GetLiveRoomUserInfo(username)
	if err != nil {
		if errors.Is(err, gotiktoklive.ErrUserNotFound) {
			return info, "", 0, 0, fmt.Errorf("%w: no active liveRoom in page state for @%s", ErrStreamNotLive, username)
		}
		return info, "", 0, 0, fmt.Errorf("fetch live page for @%s: %w", username, err)
	}

	var roomID string
	var userStatus int
	var roomStatus int
	if info.LiveRoomUser != nil {
		roomID = strings.TrimSpace(info.LiveRoomUser.RoomID)
		userStatus = info.LiveRoomUser.Status
	}
	if info.LiveRoom != nil {
		roomStatus = info.LiveRoom.Status
	}

	if roomID == "" {
		return info, "", userStatus, roomStatus, fmt.Errorf("%w: empty roomID for @%s (userStatus=%d, roomStatus=%d)", ErrStreamNotLive, username, userStatus, roomStatus)
	}
	if userStatus != 2 && roomStatus != 2 {
		return info, roomID, userStatus, roomStatus, fmt.Errorf("%w: @%s is offline (roomID=%s, userStatus=%d, roomStatus=%d)", ErrStreamNotLive, username, roomID, userStatus, roomStatus)
	}
	return info, roomID, userStatus, roomStatus, nil
}

func (c *Connector) defaultTrackUser(username string) (<-chan gotiktoklive.Event, func(), error) {
	tt, err := c.ensureClient()
	if err != nil {
		return nil, nil, err
	}

	// Step 1: Pre-check HTML page state directly against TikTok (0 EulerStream signing calls).
	// Even when a user is offline, SIGI_STATE often retains their old RoomID with Status=4,
	// and aged-out rooms return Status=0 from /webcast/room/info/, which previously tricked
	// gotiktoklive.TrackUser into burning EulerStream signing quota on every 15s offline poll.
	info, roomID, userStatus, roomStatus, err := fetchLiveRoomPreCheck(tt, username)
	if err != nil {
		return nil, nil, err
	}

	log.Printf("[TikTok] HTML page reports @%s is LIVE (roomID=%s, userStatus=%d, roomStatus=%d); verifying with room/check_alive...", username, roomID, userStatus, roomStatus)

	// Step 2: Confirm with TikTok's un-signed /webcast/room/check_alive/ endpoint (0 EulerStream calls).
	alive, aliveErr := tt.IsLive(info)
	if aliveErr != nil {
		log.Printf("[TikTok] Warning: room/check_alive failed for @%s (roomID=%s): %v; proceeding with TrackRoom", username, roomID, aliveErr)
	} else if !alive {
		log.Printf("[TikTok] room/check_alive reported alive=false for @%s (roomID=%s); skipping EulerStream TrackRoom", username, roomID)
		return nil, nil, fmt.Errorf("%w: room/check_alive returned alive=false for @%s (roomID=%s)", ErrStreamNotLive, username, roomID)
	}

	// Step 3: Stream is confirmed live — now connect to the room (uses 1 EulerStream signing request).
	log.Printf("[TikTok] Connecting to live WebCast room %s for @%s (requesting EulerStream signature & WebSocket upgrade)...", roomID, username)
	live, err := tt.TrackRoom(roomID)
	if err != nil {
		return nil, nil, fmt.Errorf("track live room %s for @%s: %w", roomID, username, err)
	}
	if live.Info != nil && live.Info.Status != 2 {
		st := live.Info.Status
		live.Close()
		log.Printf("[TikTok] Room %s for @%s returned non-live RoomInfo.Status=%.0f; closing connection", roomID, username, st)
		return nil, nil, fmt.Errorf("%w: room %s RoomInfo.Status=%.0f", ErrStreamNotLive, roomID, st)
	}
	if live.GiftInfo != nil && c.catalog != nil {
		c.catalog.PopulateFromGiftInfo(live.GiftInfo)
	}
	if live.Info != nil {
		log.Printf("[TikTok] WebCast room %s handshake complete for @%s (status=%.0f, viewers=%d, likes=%.0f, title=%q)", roomID, username, live.Info.Status, live.Info.UserCount, live.Info.LikeCount, live.Info.Title)
		c.mu.Lock()
		onRoomLikes := c.onRoomLikes
		c.mu.Unlock()
		if onRoomLikes != nil {
			onRoomLikes(username, max(0, int(live.Info.LikeCount)))
		}
	}
	return live.Events, live.Close, nil
}

func isOfflineError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrStreamNotLive) ||
		errors.Is(err, gotiktoklive.ErrUserOffline) ||
		errors.Is(err, gotiktoklive.ErrLiveHasEnded) ||
		errors.Is(err, gotiktoklive.ErrUserNotFound)
}

func summarizePollError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, gotiktoklive.ErrRateLimitExceeded) {
		return "Rate limit exceeded, retrying..."
	}
	if _, ok := errors.AsType[*gotiktoklive.ErrIPBlockedOrBanned](err); ok {
		return "Blocked or CAPTCHA by TikTok/Signer, retrying..."
	}
	if _, ok := errors.AsType[gotiktoklive.UserNotFound](err); ok {
		return "TikTok user not found"
	}
	return "Connection error, retrying..."
}

// Start begins watching the given TikTok @username or live URL.
func (c *Connector) Start(target string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	cleanUser := NormalizeUsername(target)
	if cleanUser == "" {
		return errors.New("empty TikTok username")
	}

	if c.running && c.username == cleanUser {
		return nil
	}

	log.Printf("[TikTok] Starting connector for @%s (rawInput=%q, pollInterval=%v, debounceWindow=%v, idleTimeout=%v)", cleanUser, target, c.waitInterval, c.debounceWindow, c.streamIdleTimeout)
	c.stopLoopLocked()
	c.username = cleanUser
	c.running = true
	c.debouncer = NewGiftDebouncer(c.debounceWindow, func(ev *chat.Event) {
		if ev != nil && ev.Channel == "" {
			ev.Channel = cleanUser
		}
		if ev != nil {
			log.Printf("[TikTok] Emitting debounced gift event on @%s: user=@%s gift=%q count=%d diamonds=%.0f (id=%s)", cleanUser, ev.UserName, ev.ItemName, ev.Count, ev.Amount, ev.ID)
		}
		if c.onEvent != nil {
			c.onEvent(ev)
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	c.cancelFn = cancel

	go c.runLoop(ctx, cleanUser)
	return nil
}

// Stop halts the TikTok Live connector and cancels pending gift timers.
func (c *Connector) Stop() error {
	c.mu.Lock()
	wasRunning := c.running
	prevStatus := c.status
	if wasRunning || c.username != "" {
		log.Printf("[TikTok] Stopping connector for @%s", c.username)
	}
	c.running = false
	c.stopLoopLocked()
	if wasRunning || prevStatus != StatusDisconnected {
		c.updateStatusLocked(StatusDisconnected, "Stopped")
	}
	c.mu.Unlock()

	c.closeClient()
	return nil
}

// Status returns the current connection status.
func (c *Connector) Status() ConnectionStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Username returns the active TikTok username.
func (c *Connector) Username() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.username
}

func (c *Connector) stopLoopLocked() {
	if c.cancelFn != nil {
		c.cancelFn()
		c.cancelFn = nil
	}
	if c.debouncer != nil {
		c.debouncer.Close()
		c.debouncer = nil
	}
	clear(c.recentHeartMe)
}

func (c *Connector) updateStatus(status ConnectionStatus, detail string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.running && status != StatusDisconnected {
		return
	}
	c.updateStatusLocked(status, detail)
}

func (c *Connector) updateStatusLocked(status ConnectionStatus, detail string) {
	c.status = status
	if fn := c.onStatusChange; fn != nil {
		c.statusFIFO.Enqueue(func() { fn(status, detail) })
	}
}

func (c *Connector) runLoop(ctx context.Context, username string) {
	display := "@" + username
	var (
		pollCount         int
		consecutiveErrors int
		lastOfflineReason string
	)
	for {
		if ctx.Err() != nil {
			log.Printf("[TikTok] Poll loop exiting for %s (context canceled)", display)
			return
		}

		pollCount++
		c.updateStatus(StatusWaitingForStream, display)
		c.mu.Lock()
		trackFn := c.trackUserFn
		c.mu.Unlock()
		if trackFn == nil {
			trackFn = c.defaultTrackUser
		}
		eventsCh, closeFn, err := trackFn(username)
		if err != nil || eventsCh == nil {
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				err = ErrStreamNotLive
			}
			if isOfflineError(err) {
				consecutiveErrors = 0
				reason := err.Error()
				if pollCount == 1 || reason != lastOfflineReason || pollCount%offlinePollLogEveryN == 0 {
					log.Printf("[TikTok] Poll #%d for %s: %v (next check in %v)", pollCount, display, err, c.waitInterval)
					lastOfflineReason = reason
				}
			} else {
				consecutiveErrors++
				lastOfflineReason = ""
				log.Printf("[TikTok] ERROR polling/connecting %s on poll #%d (consecutiveErrors=%d): %v (retrying in %v)", display, pollCount, consecutiveErrors, err, c.waitInterval)
				c.updateStatus(StatusWaitingForStream, fmt.Sprintf("%s — %s", display, summarizePollError(err)))
			}

			select {
			case <-ctx.Done():
				return
			case <-time.After(c.waitInterval):
				continue
			}
		}

		consecutiveErrors = 0
		lastOfflineReason = ""
		log.Printf("[TikTok] Connected to live WebCast for %s (after %d poll(s))", display, pollCount)
		c.updateStatus(StatusConnected, display)

		c.consumeStreamEvents(ctx, username, eventsCh, closeFn)
	}
}

func (c *Connector) consumeStreamEvents(ctx context.Context, username string, eventsCh <-chan gotiktoklive.Event, closeFn func()) {
	stats := &streamSessionStats{
		connectedAt: time.Now(),
		lastEventAt: time.Now(),
	}

	idleTimeout := c.streamIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultStreamIdleTimeout
	}
	idleTimer := time.NewTimer(idleTimeout)
	defer idleTimer.Stop()

	hbInterval := c.heartbeatInterval
	if hbInterval <= 0 {
		hbInterval = defaultHeartbeatInterval
	}
	hbTicker := time.NewTicker(hbInterval)
	defer hbTicker.Stop()

	defer func() {
		if closeFn != nil {
			closeFn()
		}
		log.Printf("[TikTok] Disconnected WebCast session for @%s: duration=%v, totalEvents=%d (chat=%d, gifts=%d, follows=%d, shares=%d, viewers=%d, likes=%d, room=%d, control=%d, historySkipped=%d)",
			username,
			time.Since(stats.connectedAt).Round(time.Millisecond),
			stats.totalEvents,
			stats.chatEvents,
			stats.giftEvents,
			stats.followEvents,
			stats.shareEvents,
			stats.viewerEvents,
			stats.likeEvents,
			stats.roomEvents,
			stats.controlEvents,
			stats.historySkipped,
		)
	}()

	for {
		select {
		case <-ctx.Done():
			log.Printf("[TikTok] Context canceled for @%s WebCast stream; closing connection", username)
			return
		case <-idleTimer.C:
			log.Printf("[TikTok] WARNING: WebCast idle watchdog triggered for @%s — no events received for %v (uptime=%v, totalEvents=%d); forcing reconnect",
				username, idleTimeout, time.Since(stats.connectedAt).Round(time.Second), stats.totalEvents)
			return
		case <-hbTicker.C:
			log.Printf("[TikTok] WebCast heartbeat for @%s: uptime=%v, viewers=%d, totalEvents=%d (chat=%d, gifts=%d, follows=%d, shares=%d, historySkipped=%d), lastEventAgo=%v",
				username,
				time.Since(stats.connectedAt).Round(time.Second),
				stats.latestViewers,
				stats.totalEvents,
				stats.chatEvents,
				stats.giftEvents,
				stats.followEvents,
				stats.shareEvents,
				stats.historySkipped,
				time.Since(stats.lastEventAt).Round(time.Millisecond),
			)
		case rawEv, ok := <-eventsCh:
			if !ok {
				log.Printf("[TikTok] WebCast events channel closed for @%s", username)
				return
			}
			stats.lastEventAt = time.Now()
			stats.totalEvents++
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(idleTimeout)

			if shouldDisconnect := c.handleRawEventWithStats(rawEv, stats); shouldDisconnect {
				return
			}
		}
	}
}

func (c *Connector) handleRawEventWithStats(rawEv gotiktoklive.Event, stats *streamSessionStats) bool {
	if rawEv == nil {
		return false
	}

	switch e := rawEv.(type) {
	case gotiktoklive.ChatEvent:
		if e.IsHistory() {
			if stats != nil {
				stats.historySkipped++
			}
			return false
		}
		if stats != nil {
			stats.chatEvents++
		}
		ev := mapChatEvent(e)
		if ev != nil {
			if ev.Channel == "" {
				ev.Channel = c.Username()
			}
			log.Printf("[TikTok] Inbound chat on @%s from @%s (%s): %q (id=%s, roles=%v, fanClubLv=%d)",
				ev.Channel, ev.UserName, ev.DisplayName, ev.Text, ev.ID, ev.Roles, ev.FanClubLevel)
			if c.onEvent != nil {
				c.onEvent(ev)
			}
		}

	case gotiktoklive.GiftEvent:
		if e.IsHistory() {
			if stats != nil {
				stats.historySkipped++
			}
			return false
		}
		if stats != nil {
			stats.giftEvents++
		}
		in := c.mapGiftEvent(e)
		log.Printf("[TikTok] Inbound gift frame on @%s from @%s: gift=%q (id=%d groupID=%d) repeat=%d repeatEnd=%v streakable=%v unitDiamonds=%d",
			c.Username(), in.UserName, in.GiftName, in.GiftID, in.GroupID, in.RepeatCount, in.RepeatEnd, in.IsStreakable, in.UnitDiamonds)
		if in.GiftID == DefaultHeartMeGiftID || strings.EqualFold(in.GiftName, "Heart Me") {
			c.recordHeartMeGift(in.UserID, in.UserName, in.Timestamp)
		}
		c.mu.Lock()
		deb := c.debouncer
		c.mu.Unlock()
		if deb != nil {
			deb.Submit(in)
		}

	case gotiktoklive.UserEvent:
		if e.IsHistory() {
			if stats != nil {
				stats.historySkipped++
			}
			return false
		}
		ev := mapUserEvent(e)
		if ev != nil {
			if stats != nil {
				switch ev.Kind {
				case chat.EventKindFollow:
					stats.followEvents++
				case chat.EventKindShare:
					stats.shareEvents++
				}
			}
			if ev.Channel == "" {
				ev.Channel = c.Username()
			}
			log.Printf("[TikTok] Inbound user event (%s) on @%s from @%s (%s) (id=%s)",
				ev.Kind, ev.Channel, ev.UserName, ev.DisplayName, ev.ID)
			if c.onEvent != nil {
				c.onEvent(ev)
			}
		}

	case gotiktoklive.ViewersEvent:
		if stats != nil {
			stats.viewerEvents++
			stats.latestViewers = e.Viewers
		}

	case gotiktoklive.LikeEvent:
		if e.IsHistory() {
			if stats != nil {
				stats.historySkipped++
			}
			return false
		}
		if stats != nil {
			stats.likeEvents++
		}
		if ev := mapLikeEvent(e); ev != nil {
			if ev.Channel == "" {
				ev.Channel = c.Username()
			}
			if c.onEvent != nil {
				c.onEvent(ev)
			}
		}

	case gotiktoklive.RoomEvent:
		if stats != nil {
			stats.roomEvents++
		}
		if !e.IsHistory() {
			log.Printf("[TikTok] RoomEvent on @%s: type=%s msg=%q", c.Username(), e.Type, e.Message)
		}

	case gotiktoklive.ControlEvent:
		if stats != nil {
			stats.controlEvents++
		}
		log.Printf("[TikTok] ControlEvent on @%s: action=%d description=%q", c.Username(), e.Action, e.Description)
		// Action == 3 indicates the livestream has ended
		if e.Action == 3 {
			log.Printf("[TikTok] Stream ended (ControlEvent Action=3) for @%s; disconnecting WebCast", c.Username())
			return true
		}

	case gotiktoklive.EmoteChatEvent:
		if e.IsHistory() {
			if stats != nil {
				stats.historySkipped++
			}
			return false
		}
		if stats != nil {
			stats.chatEvents++
		}
		if ev := mapEmoteChatEvent(e); ev != nil {
			c.emitEvent(ev)
		}

	case gotiktoklive.SubNotifyEvent:
		if e.IsHistory() {
			if stats != nil {
				stats.historySkipped++
			}
			return false
		}
		if ev := mapSubNotifyEvent(e); ev != nil {
			c.emitEvent(ev)
		}

	case gotiktoklive.BarrageEvent:
		if e.IsHistory() {
			if stats != nil {
				stats.historySkipped++
			}
			return false
		}
		c.handleBarrageEvent(e)

	case gotiktoklive.DisconnectEvent:
		log.Printf("[TikTok] WebSocket DisconnectEvent received for @%s; reconnecting...", c.Username())
		return true

	case *gotiktoklive.DisconnectEvent:
		log.Printf("[TikTok] WebSocket *DisconnectEvent received for @%s; reconnecting...", c.Username())
		return true
	}

	return false
}

func mapChatEvent(e gotiktoklive.ChatEvent) *chat.Event {
	text := strings.TrimSpace(e.Comment)
	if text == "" {
		return nil
	}
	userID, userName, displayName := extractUserFields(e.User)
	roles, fanClubLevel := extractRoles(e.User, e.UserIdentity)

	ts := time.Now()
	if e.Timestamp > 0 {
		ts = parseTikTokTimestamp(e.Timestamp)
	}

	msgID := "tt-msg-" + strconv.FormatInt(e.MessageID, 10)
	if e.MessageID == 0 {
		msgID = "tt-msg-" + strconv.FormatInt(ts.UnixNano(), 10)
	}

	return &chat.Event{
		ID:           msgID,
		Platform:     "tiktok",
		Kind:         chat.EventKindMessage,
		Timestamp:    ts,
		UserID:       userID,
		UserName:     userName,
		DisplayName:  displayName,
		AvatarURL:    extractAvatarURL(e.User),
		Roles:        roles,
		FanClubLevel: fanClubLevel,
		Mentions:     chat.ExtractMentions(text),
		Text:         text,
	}
}

func (c *Connector) mapGiftEvent(e gotiktoklive.GiftEvent) GiftInput {
	userID, userName, displayName := extractUserFields(e.User)
	roles, fanClubLevel := extractRoles(e.User, e.UserIdentity)

	ts := time.Now()
	if e.Timestamp > 0 {
		ts = parseTikTokTimestamp(e.Timestamp)
	}

	msgID := ""
	if e.MessageID != 0 {
		msgID = "tt-gift-" + strconv.FormatInt(e.MessageID, 10)
	}

	giftName := strings.TrimSpace(e.Name)
	unitDiamonds := e.Diamonds
	imageURL := firstNonEmptyURL(e.IconURLs)
	if imageURL == "" {
		imageURL = firstNonEmptyURL(e.ImageURLs)
	}
	if c != nil && c.catalog != nil {
		entry, ok := c.catalog.Lookup(e.ID, giftName)
		if ok {
			if giftName == "" && entry.Name != "" {
				giftName = entry.Name
			}
			if unitDiamonds <= 0 && entry.Diamonds > 0 {
				unitDiamonds = entry.Diamonds
			}
			if imageURL == "" {
				imageURL = entry.ImageURL
			}
		}
		if (e.ID > 0 || giftName != "") && (giftName != "" || imageURL != "") {
			regID := e.ID
			if regID <= 0 && ok {
				regID = entry.ID
			}
			needsRegister := !ok ||
				(regID > 0 && entry.ID != regID) ||
				(entry.Name == "" && giftName != "") ||
				(entry.Diamonds <= 0 && unitDiamonds > 0) ||
				(entry.ImageURL == "" && imageURL != "")
			if needsRegister {
				regImage := imageURL
				if regImage == "" {
					regImage = entry.ImageURL
				}
				c.catalog.Register(GiftCatalogEntry{
					ID:       regID,
					Name:     giftName,
					Diamonds: unitDiamonds,
					ImageURL: regImage,
				})
			}
		}
	}

	return GiftInput{
		MessageID:    msgID,
		UserID:       userID,
		UserName:     userName,
		DisplayName:  displayName,
		AvatarURL:    extractAvatarURL(e.User),
		Roles:        roles,
		FanClubLevel: fanClubLevel,
		GiftID:       e.ID,
		GroupID:      e.GroupID,
		GiftName:     giftName,
		UnitDiamonds: unitDiamonds,
		RepeatCount:  e.RepeatCount,
		RepeatEnd:    e.RepeatEnd,
		IsStreakable: e.Type == 1 || e.IsComboGift,
		ImageURL:     imageURL,
		Timestamp:    ts,
	}
}

func (c *Connector) emitEvent(ev *chat.Event) {
	if ev == nil {
		return
	}
	if ev.Channel == "" {
		ev.Channel = c.Username()
	}
	log.Printf("[TikTok] Emitting typed event (%s) on @%s: user=@%s (%s) text=%q count=%d months=%d (id=%s)",
		ev.Kind, ev.Channel, ev.UserName, ev.DisplayName, ev.Text, ev.Count, ev.Months, ev.ID)
	if c.onEvent != nil {
		c.onEvent(ev)
	}
}

func (c *Connector) handleBarrageEvent(e gotiktoklive.BarrageEvent) {
	ts := time.Now()
	if e.Timestamp > 0 {
		ts = parseTikTokTimestamp(e.Timestamp)
	}
	msgID := e.MessageID

	switch e.Type {
	case "FANSLEVELUPGRADE":
		userID, userName, displayName := extractUserFields(e.User)
		if c.hasRecentHeartMeGift(userID, userName, ts) {
			log.Printf("[TikTok] Skipping synthetic Heart Me barrage on @%s for @%s (id=%d): real Heart Me gift received recently", c.Username(), userName, msgID)
			return
		}
		roles, fanLvl := extractRoles(e.User, nil)
		if e.CurrentGrade > fanLvl {
			fanLvl = e.CurrentGrade
		}
		iconURL := firstHeartMeBarrageIconURL(e.IconURLs)
		if iconURL == "" && c.catalog != nil {
			if entry, ok := c.catalog.Lookup(DefaultHeartMeGiftID, "Heart Me"); ok {
				iconURL = entry.ImageURL
			}
		}
		if iconURL == "" {
			iconURL = DefaultHeartMeIconURL
		}

		idStr := ""
		if msgID != 0 {
			idStr = "tt-barrage-gift-" + strconv.FormatInt(msgID, 10)
		}
		in := GiftInput{
			MessageID:    idStr,
			UserID:       userID,
			UserName:     userName,
			DisplayName:  displayName,
			AvatarURL:    extractAvatarURL(e.User),
			Roles:        roles,
			FanClubLevel: fanLvl,
			GiftID:       DefaultHeartMeGiftID,
			GiftName:     "Heart Me",
			UnitDiamonds: 1,
			RepeatCount:  1,
			RepeatEnd:    true,
			IsStreakable: false,
			ImageURL:     iconURL,
			Timestamp:    ts,
		}
		c.mu.Lock()
		deb := c.debouncer
		c.mu.Unlock()
		if deb != nil {
			deb.Submit(in)
		} else {
			c.emitEvent(buildGiftChatEvent(in))
		}

	case "SUBSCRIBE":
		userID, userName, displayName := extractUserFields(e.User)
		roles, fanLvl := extractRoles(e.User, nil)
		idStr := fmt.Sprintf("tt-sub-%s-%d", userID, ts.UnixNano())
		if msgID != 0 {
			idStr = "tt-sub-" + strconv.FormatInt(msgID, 10)
		}
		c.emitEvent(&chat.Event{
			ID:           idStr,
			Platform:     "tiktok",
			Kind:         chat.EventKindSub,
			Timestamp:    ts,
			UserID:       userID,
			UserName:     userName,
			DisplayName:  displayName,
			AvatarURL:    extractAvatarURL(e.User),
			Roles:        roles,
			FanClubLevel: fanLvl,
			Months:       1,
		})

	case "SUBSCRIBEGIFT":
		userID, userName, displayName := extractUserFields(e.User)
		roles, fanLvl := extractRoles(e.User, nil)
		count := 1
		if e.GiftSubCount > 0 {
			count = int(e.GiftSubCount)
		}
		idStr := fmt.Sprintf("tt-giftsub-%s-%d", userID, ts.UnixNano())
		if msgID != 0 {
			idStr = "tt-giftsub-" + strconv.FormatInt(msgID, 10)
		}
		c.emitEvent(&chat.Event{
			ID:           idStr,
			Platform:     "tiktok",
			Kind:         chat.EventKindGiftSub,
			Timestamp:    ts,
			UserID:       userID,
			UserName:     userName,
			DisplayName:  displayName,
			AvatarURL:    extractAvatarURL(e.User),
			Roles:        roles,
			FanClubLevel: fanLvl,
			Count:        count,
		})
	}
}

func mapEmoteChatEvent(e gotiktoklive.EmoteChatEvent) *chat.Event {
	if len(e.Emotes) == 0 {
		return nil
	}
	userID, userName, displayName := extractUserFields(e.User)
	roles, fanLvl := extractRoles(e.User, e.UserIdentity)

	ts := time.Now()
	if e.Timestamp > 0 {
		ts = parseTikTokTimestamp(e.Timestamp)
	}

	var sb strings.Builder
	var spans []chat.EmoteSpan
	runeOffset := 0

	for _, em := range e.Emotes {
		emID := strings.TrimSpace(em.ID)
		if emID == "" {
			emID = "emote"
		}
		token := ":emote_" + emID + ":"
		imgURL := firstNonEmptyURL(em.ImageURLs)

		if sb.Len() > 0 {
			sb.WriteByte(' ')
			runeOffset++
		}
		tokenRunes := utf8.RuneCountInString(token)
		sb.WriteString(token)
		spans = append(spans, chat.EmoteSpan{
			Start: runeOffset,
			End:   runeOffset + tokenRunes,
			ID:    emID,
			Name:  token,
			URL:   imgURL,
		})
		runeOffset += tokenRunes
	}

	if sb.Len() == 0 {
		return nil
	}

	idStr := fmt.Sprintf("tt-emote-%s-%d", userID, ts.UnixNano())
	if e.MessageID != 0 {
		idStr = "tt-emote-" + strconv.FormatInt(e.MessageID, 10)
	}

	return &chat.Event{
		ID:           idStr,
		Platform:     "tiktok",
		Kind:         chat.EventKindMessage,
		Timestamp:    ts,
		UserID:       userID,
		UserName:     userName,
		DisplayName:  displayName,
		AvatarURL:    extractAvatarURL(e.User),
		Roles:        roles,
		FanClubLevel: fanLvl,
		Text:         sb.String(),
		EmoteSpans:   spans,
	}
}

func mapSubNotifyEvent(e gotiktoklive.SubNotifyEvent) *chat.Event {
	userID, userName, displayName := extractUserFields(e.User)
	roles, fanLvl := extractRoles(e.User, nil)

	ts := time.Now()
	if e.Timestamp > 0 {
		ts = parseTikTokTimestamp(e.Timestamp)
	}

	months := int(e.SubMonth)
	if months <= 0 {
		months = 1
	}
	kind := chat.EventKindSub
	if months > 1 {
		kind = chat.EventKindResub
	}

	idStr := fmt.Sprintf("tt-subnotify-%s-%d", userID, ts.UnixNano())
	if e.MessageID != 0 {
		idStr = "tt-subnotify-" + strconv.FormatInt(e.MessageID, 10)
	}

	return &chat.Event{
		ID:           idStr,
		Platform:     "tiktok",
		Kind:         kind,
		Timestamp:    ts,
		UserID:       userID,
		UserName:     userName,
		DisplayName:  displayName,
		AvatarURL:    extractAvatarURL(e.User),
		Roles:        roles,
		FanClubLevel: fanLvl,
		Months:       months,
	}
}

func mapUserEvent(e gotiktoklive.UserEvent) *chat.Event {
	var kind chat.EventKind
	var idPrefix string
	switch e.Event {
	case gotiktoklive.USER_FOLLOW:
		kind = chat.EventKindFollow
		idPrefix = "tt-follow-"
	case gotiktoklive.USER_SHARE:
		kind = chat.EventKindShare
		idPrefix = "tt-share-"
	default:
		return nil
	}
	userID, userName, displayName := extractUserFields(e.User)
	roles, fanClubLevel := extractRoles(e.User, nil)

	ts := time.Now()
	if e.Timestamp > 0 {
		ts = parseTikTokTimestamp(e.Timestamp)
	}

	msgID := idPrefix + strconv.FormatInt(e.MessageID, 10)
	if e.MessageID == 0 {
		msgID = idPrefix + userID + "-" + strconv.FormatInt(ts.UnixNano(), 10)
	}

	return &chat.Event{
		ID:           msgID,
		Platform:     "tiktok",
		Kind:         kind,
		Timestamp:    ts,
		UserID:       userID,
		UserName:     userName,
		DisplayName:  displayName,
		AvatarURL:    extractAvatarURL(e.User),
		Roles:        roles,
		FanClubLevel: fanClubLevel,
	}
}

func mapLikeEvent(e gotiktoklive.LikeEvent) *chat.Event {
	if e.Likes <= 0 {
		return nil
	}
	userID, userName, displayName := extractUserFields(e.User)
	roles, fanClubLevel := extractRoles(e.User, nil)

	ts := time.Now()
	if e.Timestamp > 0 {
		ts = parseTikTokTimestamp(e.Timestamp)
	}

	msgID := "tt-like-" + strconv.FormatInt(e.MessageID, 10)
	if e.MessageID == 0 {
		msgID = "tt-like-" + userID + "-" + strconv.FormatInt(ts.UnixNano(), 10)
	}

	return &chat.Event{
		ID:           msgID,
		Platform:     "tiktok",
		Kind:         chat.EventKindLike,
		Timestamp:    ts,
		UserID:       userID,
		UserName:     userName,
		DisplayName:  displayName,
		AvatarURL:    extractAvatarURL(e.User),
		Roles:        roles,
		FanClubLevel: fanClubLevel,
		Count:        e.Likes,
		Amount:       float64(e.Likes),
		UnitAmount:   float64(e.TotalLikes),
		Currency:     "likes",
	}
}

func heartMeUserKey(userID, userName string) string {
	if id := strings.TrimSpace(userID); id != "" {
		return id
	}
	return strings.ToLower(strings.TrimSpace(userName))
}

func (c *Connector) recordHeartMeGift(userID, userName string, ts time.Time) {
	if c == nil {
		return
	}
	key := heartMeUserKey(userID, userName)
	if key == "" {
		return
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	window := c.heartMeDedupWindow
	if window <= 0 {
		window = defaultHeartMeBarrageDedupWindow
	}
	if c.recentHeartMe == nil {
		c.recentHeartMe = make(map[string]time.Time)
	}
	for k, prev := range c.recentHeartMe {
		if ts.Sub(prev) > window {
			delete(c.recentHeartMe, k)
		}
	}
	c.recentHeartMe[key] = ts
}

func (c *Connector) hasRecentHeartMeGift(userID, userName string, ts time.Time) bool {
	if c == nil {
		return false
	}
	key := heartMeUserKey(userID, userName)
	if key == "" {
		return false
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	window := c.heartMeDedupWindow
	if window <= 0 {
		window = defaultHeartMeBarrageDedupWindow
	}
	for k, prev := range c.recentHeartMe {
		if ts.Sub(prev) > window {
			delete(c.recentHeartMe, k)
		}
	}
	lastTS, ok := c.recentHeartMe[key]
	if !ok {
		return false
	}
	diff := ts.Sub(lastTS)
	return diff >= -2*time.Second && diff <= window
}

func isBarrageUpgradeIconURL(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.Contains(lower, "fans_upgrade") || strings.Contains(lower, "upgrade_arrow")
}

func firstHeartMeBarrageIconURL(urls []string) string {
	for _, u := range urls {
		trimmed := strings.TrimSpace(u)
		if trimmed == "" || isBarrageUpgradeIconURL(trimmed) {
			continue
		}
		return trimmed
	}
	return ""
}

func extractAvatarURL(u *gotiktoklive.User) string {
	if u == nil || u.ProfilePicture == nil {
		return ""
	}
	return firstNonEmptyURL(u.ProfilePicture.Urls)
}

func extractUserFields(u *gotiktoklive.User) (userID, userName, displayName string) {
	if u == nil {
		return "unknown", "Viewer", "Viewer"
	}
	if u.ID != 0 {
		userID = strconv.FormatInt(u.ID, 10)
	}
	userName = strings.TrimLeft(strings.TrimSpace(u.Username), "@")
	if !chat.HasVisibleText(userName) {
		userName = ""
	}
	displayName = strings.TrimLeft(strings.TrimSpace(u.Nickname), "@")
	if !chat.HasVisibleText(displayName) {
		displayName = ""
	}
	if displayName == "" {
		displayName = userName
	}
	if userName == "" {
		userName = displayName
	}
	if userID == "" {
		userID = userName
	}
	return userID, userName, displayName
}

var (
	reBadgeStrLevel = regexp.MustCompile(`(?i)\bstr:\s*"(?:lv\.?\s*)?(\d+)"`)
	reBadgeNumLevel = regexp.MustCompile(`(?i)\b(?:number|level):\s*"?(\d+)"?`)
)

func extractRoles(u *gotiktoklive.User, ident *gotiktoklive.UserIdentity) ([]string, int) {
	var roles []string
	var fanClubLevel int
	seen := make(map[string]struct{})
	add := func(r string) {
		if _, ok := seen[r]; !ok {
			seen[r] = struct{}{}
			roles = append(roles, r)
		}
	}

	if ident != nil {
		if ident.IsAnchor {
			add("broadcaster")
		}
		if ident.IsModerator {
			add("mod")
		}
		if ident.IsSubscriber {
			add("subscriber")
		}
		if ident.IsGiftGiver {
			add("vip")
		}
	}

	if u != nil && u.Badge != nil {
		for _, b := range u.Badge.Badges {
			if b == nil {
				continue
			}
			lower := strings.ToLower(b.Name + " " + b.Type)
			if strings.Contains(lower, "moderator") || strings.Contains(lower, "admin") {
				add("mod")
			}
			if isSubscriberOrSuperFanBadge(lower) {
				add("subscriber")
			}
			if isFanClubBadge(lower) {
				add("fan_club")
				if lvl := parseBadgeLevel(b.Name); lvl > fanClubLevel {
					fanClubLevel = lvl
				} else if fanClubLevel == 0 {
					fanClubLevel = 1
				}
			}
			if strings.Contains(lower, "top_gifter") || strings.Contains(lower, "gifter") {
				add("vip")
			}
		}
	}

	return roles, fanClubLevel
}

func isSubscriberOrSuperFanBadge(lower string) bool {
	return strings.Contains(lower, "subscriber") ||
		strings.Contains(lower, "subs_badge") ||
		strings.Contains(lower, "superfan") ||
		strings.Contains(lower, "super_fan")
}

func isFanClubBadge(lower string) bool {
	return strings.Contains(lower, "fans_badge") ||
		strings.Contains(lower, "fansclub") ||
		strings.Contains(lower, "fan_club") ||
		strings.Contains(lower, "fans_club") ||
		strings.Contains(lower, "fans_level") ||
		strings.Contains(lower, "team_member")
}

func parseBadgeLevel(raw string) int {
	if m := reBadgeStrLevel.FindStringSubmatch(raw); len(m) == 2 {
		if lvl, err := strconv.Atoi(m[1]); err == nil && lvl > 0 {
			return lvl
		}
	}
	if m := reBadgeNumLevel.FindStringSubmatch(raw); len(m) == 2 {
		if lvl, err := strconv.Atoi(m[1]); err == nil && lvl > 0 {
			return lvl
		}
	}
	return 0
}

func parseTikTokTimestamp(ts int64) time.Time {
	// TikTok WebCast timestamps may be in milliseconds or seconds
	if ts > 1_000_000_000_000 {
		return time.UnixMilli(ts)
	}
	return time.Unix(ts, 0)
}
