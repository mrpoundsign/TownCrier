package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestTikTokLikeTrackerCoalescingMaxHoldAndReset(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var totalUpdates []int
	var feedEntries []*eventlog.Entry

	tracker := newTikTokLikeTracker(
		40*time.Millisecond,
		90*time.Millisecond,
		func(_ string, total int) {
			mu.Lock()
			totalUpdates = append(totalUpdates, total)
			mu.Unlock()
		},
		func(entry *eventlog.Entry) {
			mu.Lock()
			feedEntries = append(feedEntries, entry)
			mu.Unlock()
		},
	)
	defer tracker.Close()

	tracker.SeedRoomLikes("@creator", 1000)
	ch, tot := tracker.Snapshot()
	require.Equal(t, "creator", ch)
	require.Equal(t, 1000, tot)

	// Rapid bursts from same viewer should coalesce into one debounced entry
	tracker.RecordLike(&chat.Event{
		Platform:    "tiktok",
		Channel:     "creator",
		Kind:        chat.EventKindLike,
		UserID:      "u-1",
		UserName:    "tapper",
		DisplayName: "Tapper",
		AvatarURL:   "https://cdn.test/tapper.png",
		Count:       5,
		UnitAmount:  1005,
	}, true)
	time.Sleep(15 * time.Millisecond)
	tracker.RecordLike(&chat.Event{
		Platform:    "tiktok",
		Channel:     "creator",
		Kind:        chat.EventKindLike,
		UserID:      "u-1",
		UserName:    "tapper",
		DisplayName: "Tapper",
		Count:       10,
		UnitAmount:  1015,
	}, true)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(feedEntries) == 1
	}, 500*time.Millisecond, 10*time.Millisecond)

	mu.Lock()
	entry := feedEntries[0]
	require.GreaterOrEqual(t, len(totalUpdates), 3)
	require.Equal(t, 1015, totalUpdates[len(totalUpdates)-1])
	mu.Unlock()

	require.Equal(t, "like", entry.Kind)
	require.Equal(t, "tiktok", entry.Platform)
	require.Equal(t, 15, entry.Count)
	require.Equal(t, "Liked the stream (×15)", entry.RawText)
	require.Equal(t, "https://cdn.test/tapper.png", entry.AvatarURL)
	require.False(t, entry.IsPaidOrEvent)

	// Continuous tapping past maxHoldWindow still flushes periodically
	for i := range 5 {
		tracker.RecordLike(&chat.Event{
			Platform:   "tiktok",
			Channel:    "creator",
			Kind:       chat.EventKindLike,
			UserID:     "u-2",
			UserName:   "rapid",
			Count:      3,
			UnitAmount: float64(1018 + i*3),
		}, true)
		time.Sleep(25 * time.Millisecond)
	}
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(feedEntries) >= 2
	}, 500*time.Millisecond, 10*time.Millisecond)

	tracker.Reset()
	ch, tot = tracker.Snapshot()
	require.Equal(t, "", ch)
	require.Equal(t, 0, tot)
}

func TestSessionTikTokLikesOverlayOnlyAndFiltering(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.ChatOverlayShowTikTokLikesCounter = true
	cfg.WebSocket.ChatOverlayShowTikTokLikesFeed = true
	cfg.Logging.LiveLogs = append(config.DefaultLiveLogPresets(), config.LiveLogPreset{
		ID:          "twitch-only",
		Name:        "Twitch Only",
		SessionMode: "latest",
		Platform:    "Twitch",
		EventType:   "All Events",
		Outcome:     "All Statuses",
	})

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()

	// Swap tracker window for fast deterministic test execution
	s.tiktokLikes.Close()
	s.tiktokLikes = newTikTokLikeTracker(
		30*time.Millisecond,
		60*time.Millisecond,
		func(channel string, total int) {
			if s.wsServer != nil {
				s.wsServer.BroadcastOverlayTikTokLikes(channel, total)
			}
		},
		func(entry *eventlog.Entry) {
			s.broadcastEphemeralOverlayEntry(entry)
		},
	)

	sqlBackend, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	memLog := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlBackend)
	defer func() { _ = memLog.Close() }()
	s.SetEventLogger(memLog)

	var allMu sync.Mutex
	var allOverlayEvents []ws.OverlayStreamEvent
	unsubAll := s.SubscribeOverlayChat("default-latest-session", func(ev ws.OverlayStreamEvent) {
		allMu.Lock()
		allOverlayEvents = append(allOverlayEvents, ev)
		allMu.Unlock()
	})
	defer unsubAll()

	var twMu sync.Mutex
	var twitchOverlayEvents []ws.OverlayStreamEvent
	unsubTw := s.SubscribeOverlayChat("twitch-only", func(ev ws.OverlayStreamEvent) {
		twMu.Lock()
		twitchOverlayEvents = append(twitchOverlayEvents, ev)
		twMu.Unlock()
	})
	defer unsubTw()

	s.tiktokLikes.SeedRoomLikes("creator", 500)

	// Dispatch two like bursts from the same user
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID:          "tt-like-a",
		Platform:    "tiktok",
		Channel:     "creator",
		Kind:        chat.EventKindLike,
		UserID:      "u10",
		UserName:    "heartfan",
		DisplayName: "HeartFan",
		Count:       7,
		Amount:      7,
		UnitAmount:  507,
		Currency:    "likes",
	}))
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID:          "tt-like-b",
		Platform:    "tiktok",
		Channel:     "creator",
		Kind:        chat.EventKindLike,
		UserID:      "u10",
		UserName:    "heartfan",
		DisplayName: "HeartFan",
		Count:       8,
		Amount:      8,
		UnitAmount:  515,
		Currency:    "likes",
	}))

	// Snapshot reflects live total and config flags
	snap, err := s.QueryOverlayChat(context.Background(), "", 25)
	require.NoError(t, err)
	require.True(t, snap.ShowTikTokLikesCounter)
	require.True(t, snap.ShowTikTokLikesFeed)
	require.Equal(t, 515, snap.TikTokLikesTotal)
	require.Equal(t, "creator", snap.TikTokLikesChannel)

	// Debounced ephemeral feed row arrives on default overlay subscription, NOT on Twitch-only preset
	require.Eventually(t, func() bool {
		allMu.Lock()
		defer allMu.Unlock()
		return len(allOverlayEvents) == 1
	}, 500*time.Millisecond, 10*time.Millisecond)

	allMu.Lock()
	ev := allOverlayEvents[0]
	allMu.Unlock()
	require.Equal(t, "append", ev.Kind)
	require.NotNil(t, ev.Entry)
	require.Equal(t, "like", ev.Entry.Kind)
	require.Equal(t, 15, ev.Entry.Count)
	require.Equal(t, "Liked the stream (×15)", ev.Entry.RawText)

	twMu.Lock()
	require.Empty(t, twitchOverlayEvents, "TikTok like must not leak into Twitch-only preset")
	twMu.Unlock()

	// Verify SQLite event_logs remained completely empty (overlay-only)
	res, err := memLog.Query(context.Background(), eventlog.QueryFilter{Limit: 10})
	require.NoError(t, err)
	require.Empty(t, res.Entries, "EventKindLike must not write to SQLite event_logs")
}
