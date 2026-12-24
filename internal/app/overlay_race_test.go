package app

import (
	"context"
	"fmt"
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

func TestSessionOverlayLikesConfigAndCloseRace(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayShowTikTokLikesCounter = true
	cfg.WebSocket.ChatOverlayShowTikTokLikesFeed = true
	cfg.WebSocket.ChatOverlayTikTokLikesMode = config.TikTokLikesModeTicker

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	sqlBackend, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlBackend)
	sess.SetEventLogger(logMgr)
	require.NoError(t, sess.Start())

	// Tune tracker windows short so debounce, maxHold & ticker throttle flush paths fire during the test.
	if sess.tiktokLikes != nil {
		sess.tiktokLikes.mu.Lock()
		sess.tiktokLikes.debounceWindow = 10 * time.Millisecond
		sess.tiktokLikes.maxHoldWindow = 25 * time.Millisecond
		sess.tiktokLikes.tickerThrottleWindow = 10 * time.Millisecond
		sess.tiktokLikes.tickerSessionWindow = 50 * time.Millisecond
		sess.tiktokLikes.mu.Unlock()
	}

	var wg sync.WaitGroup
	wg.Add(6)

	go func() {
		defer wg.Done()
		for i := range 30 {
			if i%2 == 0 {
				_ = sess.UpdateConfig(func(c *config.Config) {
					c.WebSocket.ChatOverlayTikTokLikesMode = config.TikTokLikesModeTicker
				})
			} else {
				_ = sess.UpdateConfig(func(c *config.Config) {
					c.WebSocket.ChatOverlayTikTokLikesMode = config.TikTokLikesModeFeed
				})
			}
			sess.tiktokLikes.SeedRoomLikes("@creator", 500+i*10)
			_ = sess.DispatchEvent(&chat.Event{
				ID:          fmt.Sprintf("tt-like-%d", i),
				Platform:    "tiktok",
				Channel:     "creator",
				Kind:        chat.EventKindLike,
				UserID:      fmt.Sprintf("u-%d", i%4),
				UserName:    fmt.Sprintf("user%d", i%4),
				DisplayName: fmt.Sprintf("User %d", i%4),
				AvatarURL:   "https://cdn.test/avatar.png",
				Count:       5,
				UnitAmount:  float64(510 + i*10),
				Timestamp:   time.Now(),
			})
			if i%10 == 0 {
				sess.tiktokLikes.Reset()
			}
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 25 {
			_ = sess.DispatchEvent(&chat.Event{
				ID:          fmt.Sprintf("tw-msg-%d", i),
				Platform:    "twitch",
				Channel:     "streamer",
				Kind:        chat.EventKindMessage,
				UserID:      fmt.Sprintf("tw-%d", i%3),
				UserName:    fmt.Sprintf("chatter%d", i%3),
				DisplayName: fmt.Sprintf("Chatter %d", i%3),
				UserColor:   "#38BDF8",
				Text:        fmt.Sprintf("hello %d", i),
				Timestamp:   time.Now(),
			})
		}
	}()

	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = sess.QueryOverlayChat(context.Background(), "", 25)
		}
	}()

	go func() {
		defer wg.Done()
		for range 15 {
			unsub := sess.SubscribeOverlayChat("", func(ws.OverlayStreamEvent) {})
			time.Sleep(2 * time.Millisecond)
			unsub()
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 15 {
			_ = sess.SaveOverlayStyle(
				fmt.Sprintf(".msg { border-radius: %dpx; }", 8+i%6),
				fmt.Sprintf(`{"fontScale":%d}`, 100+i),
			)
		}
	}()

	go func() {
		defer wg.Done()
		for range 15 {
			_ = sess.ResolveUserAvatarURL(context.Background(), "twitch", "streamer", "")
			_ = sess.ResolveUserAvatarURL(context.Background(), "kick", "", "")
		}
	}()

	wg.Wait()
	require.NoError(t, sess.Close())
}
