package ui

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestLogsViewChatInputOptionalVisibility(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	w := fyneApp.NewWindow("Test Optional Chat Input")
	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = false
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	// 1. Hidden by default in zero-chrome live log window.
	lv := NewLogsView(w, sess)
	defer lv.Close()
	preset := config.LiveLogPreset{
		ID:       "p-default",
		Name:     "Default",
		Platform: platformOptionAll,
	}
	require.NotNil(t, lv.buildZeroChrome(preset))
	require.NotNil(t, lv.chatInputBar)
	require.False(t, lv.chatInputBar.Visible())

	// 2. Enabling global ShowChatInput updates visibility via ApplyLogLayout.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Logging.ShowChatInput = true
	}))
	lv.ApplyLogLayout()
	require.True(t, lv.chatInputBar.Visible())

	// 3. Disabling global ShowChatInput hides it again, while per-preset ShowChatInput keeps it shown.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Logging.ShowChatInput = false
	}))
	lv.ApplyLogLayout()
	require.False(t, lv.chatInputBar.Visible())

	preset.ShowChatInput = true
	lv.applyLivePreset(preset)
	require.True(t, lv.chatInputBar.Visible())
}

func TestChatTargetPickerOptionsAndIcons(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	w := fyneApp.NewWindow("Test Target Picker")
	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = false
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	require.NotNil(t, lv.buildZeroChrome(config.LiveLogPreset{
		ID:            "p-none",
		Name:          "None Enabled",
		Platform:      platformOptionAll,
		ShowChatInput: true,
	}))
	require.NotNil(t, lv.chatTargetPicker)
	require.Len(t, lv.chatTargetPicker.Options(), 1)
	require.Equal(t, "all", lv.chatTargetPicker.Selected())

	// Enable only Twitch -> picker shows only Twitch (no redundant All).
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		tw := c.Platforms["twitch"]
		tw.Enabled = true
		c.Platforms["twitch"] = tw
	}))
	lv.syncChatTargetPicker()
	opts := lv.chatTargetPicker.Options()
	require.Len(t, opts, 1)
	require.Equal(t, "twitch", opts[0].Key)
	require.Equal(t, "twitch", lv.chatTargetPicker.Selected())

	// Enable TikTok via TikFinityOutboundEnabled -> picker shows All, Twitch, TikTok (not YouTube/Kick).
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		tt := c.Platforms["tiktok"]
		tt.TikFinityOutboundEnabled = true
		c.Platforms["tiktok"] = tt
	}))
	lv.syncChatTargetPicker()
	opts = lv.chatTargetPicker.Options()
	require.Len(t, opts, 3)
	require.Equal(t, []string{"all", "twitch", "tiktok"}, []string{opts[0].Key, opts[1].Key, opts[2].Key})

	menu := lv.chatTargetPicker.BuildMenu()
	require.Len(t, menu.Items, 3)
	for _, item := range menu.Items {
		require.NotNil(t, item.Icon, "expected platform icon on menu item %q", item.Label)
	}

	// Preset for an enabled platform selects it; preset for a disabled platform falls back to "all".
	lv.applyLivePreset(config.LiveLogPreset{
		ID:            "p-twitch",
		Name:          "Twitch Only",
		Platform:      "Twitch",
		ShowChatInput: true,
	})
	require.Equal(t, "twitch", lv.chatTargetPicker.Selected())

	lv.applyLivePreset(config.LiveLogPreset{
		ID:            "p-kick",
		Name:          "Kick Disabled",
		Platform:      "Kick",
		ShowChatInput: true,
	})
	require.Equal(t, "all", lv.chatTargetPicker.Selected())

	// Disabling Twitch while selected falls back to the remaining enabled platform (TikTok).
	lv.chatTargetPicker.SetSelected("twitch")
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		tw := c.Platforms["twitch"]
		tw.Enabled = false
		c.Platforms["twitch"] = tw
	}))
	lv.syncChatTargetPicker()
	require.Equal(t, "tiktok", lv.chatTargetPicker.Selected())
}

func TestLogsViewChatInputSendSuccessAndErrorToaster(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	w := fyneApp.NewWindow("Test Chat Input Send & Toast")
	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = false
	tw := cfg.Platforms["twitch"]
	tw.Enabled = true
	cfg.Platforms["twitch"] = tw
	tt := cfg.Platforms["tiktok"]
	tt.TikFinityOutboundEnabled = true
	cfg.Platforms["tiktok"] = tt
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	lv.toastDuration = 40 * time.Millisecond

	type sentMsg struct {
		platform string
		text     string
	}
	var mu sync.Mutex
	var sent []sentMsg
	var sendErrs map[string]error
	var connected []string

	lv.sendChatFn = func(_ context.Context, platform, _, text, _ string, _ bool, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		if err := sendErrs[platform]; err != nil {
			return err
		}
		sent = append(sent, sentMsg{platform: platform, text: text})
		return nil
	}
	lv.connectedChatPlatformsFn = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), connected...)
	}

	require.NotNil(t, lv.buildZeroChrome(config.LiveLogPreset{
		ID:            "p-send",
		Name:          "Send Test",
		Platform:      platformOptionAll,
		ShowChatInput: true,
	}))

	isToastVisible := func() bool {
		var vis bool
		lv.bus.RunUI(func() { vis = lv.toastBox.Visible() })
		return vis
	}
	toastReason := func() string {
		var txt string
		lv.bus.RunUI(func() { txt = lv.toastReasonLbl.Text })
		return txt
	}
	entryText := func() string {
		var txt string
		lv.bus.RunUI(func() { txt = lv.chatInputEntry.Text })
		return txt
	}
	isInputIdle := func() bool {
		var idle bool
		lv.bus.RunUI(func() { idle = !lv.chatSendBtn.Disabled() })
		return idle
	}

	// 1. "All" with no targets shows error toaster and preserves text.
	lv.chatInputEntry.SetText("hello nobody")
	lv.sendChatMessage()
	require.True(t, isToastVisible())
	require.Contains(t, toastReason(), "No platforms are enabled")
	require.Equal(t, "hello nobody", entryText())

	// Wait for auto-dismiss timer.
	require.Eventually(t, func() bool {
		return !isToastVisible()
	}, time.Second, 10*time.Millisecond)

	// Use a generous toast duration for the remaining assertions so auto-dismiss doesn't race.
	lv.toastDuration = 2 * time.Second

	// 2. Specific platform error shows toaster with failure reason and preserves text.
	mu.Lock()
	sendErrs = map[string]error{"tiktok": errors.New("no Streamer.bot WebSocket clients connected")}
	mu.Unlock()
	lv.chatTargetPicker.SetSelected("tiktok")
	lv.chatInputEntry.SetText("hello tiktok")
	lv.sendChatMessage()

	require.Eventually(t, func() bool {
		return isInputIdle() && isToastVisible()
	}, time.Second, 10*time.Millisecond)
	require.Contains(t, toastReason(), "TikTok")
	require.Contains(t, toastReason(), "no Streamer.bot WebSocket clients connected")
	require.Equal(t, "hello tiktok", entryText())

	// 3. Specific platform success clears input and hides toaster.
	mu.Lock()
	sendErrs = map[string]error{}
	mu.Unlock()
	lv.chatTargetPicker.SetSelected("twitch")
	lv.chatInputEntry.SetText("hello twitch")
	lv.sendChatMessage()

	require.Eventually(t, func() bool {
		return isInputIdle() && entryText() == "" && !isToastVisible()
	}, time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, []sentMsg{{platform: "twitch", text: "hello twitch"}}, sent)
	sent = nil
	mu.Unlock()

	// 4. "All" is best-effort: sends to platforms that succeed and ignores those that can't.
	mu.Lock()
	connected = []string{"twitch", "tiktok"}
	sendErrs = map[string]error{"tiktok": errors.New("tikfinity offline")}
	mu.Unlock()
	lv.chatTargetPicker.SetSelected("all")
	lv.chatInputEntry.SetText("broadcast msg")
	lv.sendChatMessage()

	require.Eventually(t, func() bool {
		return isInputIdle() && entryText() == "" && !isToastVisible()
	}, time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, []sentMsg{{platform: "twitch", text: "broadcast msg"}}, sent)
	sent = nil
	mu.Unlock()

	// 5. "All" shows toaster and preserves input when every connected platform fails.
	mu.Lock()
	connected = []string{"twitch", "tiktok"}
	sendErrs = map[string]error{
		"twitch": errors.New("oauth missing"),
		"tiktok": errors.New("tikfinity offline"),
	}
	mu.Unlock()
	lv.chatTargetPicker.SetSelected("all")
	lv.chatInputEntry.SetText("all fail msg")
	lv.sendChatMessage()

	require.Eventually(t, func() bool {
		return isInputIdle() && isToastVisible()
	}, time.Second, 10*time.Millisecond)
	require.Contains(t, toastReason(), "Twitch: oauth missing")
	require.Contains(t, toastReason(), "TikTok: tikfinity offline")
	require.Equal(t, "all fail msg", entryText())
}

func TestLogsViewChatInputAllEnabledPlatformsOfflineBestEffort(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	w := fyneApp.NewWindow("Test Offline Best-Effort All")
	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = false
	for _, k := range []string{"twitch", "youtube", "tiktok"} {
		p := cfg.Platforms[k]
		p.Enabled = true
		cfg.Platforms[k] = p
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	// Stream connectors are offline (StatusDisconnected / Waiting), and connectedChatPlatformsFn is nil.
	lv := NewLogsView(w, sess)
	defer lv.Close()
	lv.toastDuration = 2 * time.Second

	var mu sync.Mutex
	var attempted []string
	var succeeded []string
	var failTwitch bool

	lv.sendChatFn = func(_ context.Context, platform, _, text, _ string, _ bool, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		attempted = append(attempted, platform)
		switch platform {
		case "twitch":
			if failTwitch {
				return errors.New("twitch oauth missing")
			}
			succeeded = append(succeeded, platform+":"+text)
			return nil
		case "youtube":
			return errors.New("youtube stream offline")
		case "tiktok":
			return errors.New("tikfinity disabled")
		default:
			return errors.New("unknown")
		}
	}

	require.NotNil(t, lv.buildZeroChrome(config.LiveLogPreset{
		ID:            "p-offline-all",
		Name:          "Offline All",
		Platform:      platformOptionAll,
		ShowChatInput: true,
	}))
	require.Equal(t, "all", lv.chatTargetPicker.Selected())

	isInputIdle := func() bool {
		var idle bool
		lv.bus.RunUI(func() { idle = !lv.chatSendBtn.Disabled() })
		return idle
	}
	isToastVisible := func() bool {
		var vis bool
		lv.bus.RunUI(func() { vis = lv.toastBox.Visible() })
		return vis
	}
	toastReason := func() string {
		var txt string
		lv.bus.RunUI(func() { txt = lv.toastReasonLbl.Text })
		return txt
	}
	entryText := func() string {
		var txt string
		lv.bus.RunUI(func() { txt = lv.chatInputEntry.Text })
		return txt
	}

	// 1. Even with streams offline, "All" tries all 3 enabled platforms; Twitch succeeds so no toaster is shown.
	lv.chatInputEntry.SetText("hi offline chat")
	lv.sendChatMessage()

	require.Eventually(t, func() bool {
		return isInputIdle() && entryText() == "" && !isToastVisible()
	}, time.Second, 10*time.Millisecond)
	mu.Lock()
	require.ElementsMatch(t, []string{"twitch", "youtube", "tiktok"}, attempted)
	require.Equal(t, []string{"twitch:hi offline chat"}, succeeded)
	attempted = nil
	succeeded = nil
	failTwitch = true
	mu.Unlock()

	// 2. When ALL enabled platforms fail, toaster shows every platform's error reason and preserves input text.
	lv.chatInputEntry.SetText("still fails")
	lv.sendChatMessage()

	require.Eventually(t, func() bool {
		return isInputIdle() && isToastVisible()
	}, time.Second, 10*time.Millisecond)
	require.Contains(t, toastReason(), "Twitch: twitch oauth missing")
	require.Contains(t, toastReason(), "YouTube: youtube stream offline")
	require.Contains(t, toastReason(), "TikTok: tikfinity disabled")
	require.Equal(t, "still fails", entryText())
}
