package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

var (
	nativeGreeterOnce  sync.Once
	nativeGreeterBytes []byte
	nativeGreeterErr   error
)

func compiledNativeGreeterBytes(t *testing.T) []byte {
	t.Helper()
	nativeGreeterOnce.Do(func() {
		wd, err := os.Getwd()
		if err != nil {
			nativeGreeterErr = err
			return
		}
		repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
		tmpDir, err := os.MkdirTemp("", "tc-native-greeter-*")
		if err != nil {
			nativeGreeterErr = err
			return
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()

		binName := "wasm-greeter"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		outPath := filepath.Join(tmpDir, binName)
		cmd := exec.Command("go", "build", "-o", outPath, "./examples/plugins/wasm-greeter")
		cmd.Dir = repoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			nativeGreeterErr = fmt.Errorf("build native greeter failed: %w: %s", err, string(out))
			return
		}
		nativeGreeterBytes, nativeGreeterErr = os.ReadFile(outPath)
	})
	require.NoError(t, nativeGreeterErr)
	require.NotEmpty(t, nativeGreeterBytes)
	return nativeGreeterBytes
}

func TestSessionPluginManagerIsolationAndLifecycle(t *testing.T) {
	memStore := config.NewMemoryStore(config.DefaultConfig())
	sess := NewSession(config.DefaultConfig(), secrets.NewMemoryStore(), memStore)
	defer func() { _ = sess.Close() }()

	mgr := sess.PluginManager()
	require.NotNil(t, mgr)
	require.Empty(t, mgr.BaseDir())

	require.NoError(t, sess.Start())
	require.Empty(t, mgr.Plugins())
	require.Equal(t, int64(0), sess.EffectiveStreamSessionID())

	// Going live without EventLogger still assigns an ephemeral EffectiveStreamSessionID until offline.
	sess.UpdatePlatformStreamState("twitch", "testchan", true)
	require.True(t, sess.IsStreamLive())
	require.Greater(t, sess.EffectiveStreamSessionID(), int64(0))

	sess.UpdatePlatformStreamState("twitch", "testchan", false)
	require.False(t, sess.IsStreamLive())
	require.Equal(t, int64(0), sess.EffectiveStreamSessionID())

	require.NoError(t, sess.Stop())

	// Explicit TestLocations uses isolated temp dir, never production %APPDATA%
	loc := config.TestLocations(t.TempDir())
	fileStore, err := config.NewFileStore(loc)
	require.NoError(t, err)
	sess2 := NewSession(config.DefaultConfig(), secrets.NewMemoryStore(), fileStore)
	defer func() { _ = sess2.Close() }()
	require.NotEmpty(t, sess2.PluginManager().BaseDir())
}

func TestSessionPluginOverlayStylePersistence(t *testing.T) {
	cfg := config.DefaultConfig()
	memStore := config.NewMemoryStore(cfg)
	sess := NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = sess.Close() }()

	require.Empty(t, sess.ListPluginOverlayWidgets())

	err := sess.SavePluginOverlayStyle("com.example.dj", "now_playing", config.PluginOverlayStyle{
		Values:       map[string]any{"accent_color": "#38BDF8", "bg_opacity": 85.0},
		CustomCSS:    ".card { opacity: 0.9; }",
		UseHostTheme: true,
	})
	require.NoError(t, err)

	got := sess.GetPluginOverlayStyle("com.example.dj", "now_playing")
	require.True(t, got.UseHostTheme)
	require.Equal(t, ".card { opacity: 0.9; }", got.CustomCSS)
	require.Equal(t, "#38BDF8", got.Values["accent_color"])
	require.Equal(t, 85.0, got.Values["bg_opacity"])
}

func TestSessionShouldIgnoreForBotsOrViewers(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bots.IgnoreKnownBots = true
	cfg.Bots.CustomBots = []string{"octothorpebot"}
	cfg.Viewers = map[string]config.ViewerConfig{
		"twitch:mutedhuman": {
			Platform: "twitch",
			UserID:   "mutedhuman",
			Ignored:  true,
		},
		"twitch:nightbot": {
			Platform: "twitch",
			UserID:   "nightbot",
			Allowed:  true,
		},
		"twitch:mychannelbot": {
			Platform: "twitch",
			UserID:   "mychannelbot",
			Allowed:  true,
		},
	}

	secStore := secrets.NewMemoryStore()
	require.NoError(t, secStore.Set("twitch_bot_access_token", "tok-bot"))
	require.NoError(t, secStore.Set("twitch_bot_user_id", "9001"))
	require.NoError(t, secStore.Set("twitch_bot_user_login", "channelbot_aux"))

	sess := NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	require.True(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "streamelements"}, cfg))
	require.True(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "sery_bot"}, cfg))
	require.True(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "octothorpebot"}, cfg))
	require.True(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "mutedhuman"}, cfg))
	require.True(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "badgedbot", IsBotSignal: true}, cfg))
	require.True(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserID: "9001", UserName: "channelbot_aux"}, cfg))

	// Explicitly allowed overrides both known bots and secondary bot account
	require.False(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "nightbot", IsBotSignal: true}, cfg))
	require.False(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "mychannelbot"}, cfg))

	// Regular chatter is not ignored
	require.False(t, sess.shouldIgnoreForBotsOrViewers(&chat.Event{Platform: "twitch", UserName: "alice"}, cfg))
}

func TestSessionDispatchEventFiltersBotsForWasmGreeter(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e plugin build in -short mode")
	}

	greeterBytes := compiledNativeGreeterBytes(t)
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	pluginDir := filepath.Join(tmpDir, "plugins", "native", "wasm-greeter")
	require.NoError(t, os.MkdirAll(pluginDir, 0o755))
	binName := "wasm-greeter"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	require.NoError(t, os.WriteFile(filepath.Join(pluginDir, binName), greeterBytes, 0o755))
	pluginManifest := `{
  "uuid": "com.github.mrpoundsign.towncrier.examples.wasm-greeter",
  "name": "WASM Greeter",
  "version": "1.0.0",
  "author": "TownCrier",
  "description": "Greeter plugin test manifest.",
  "binaries": {
    "windows/amd64": "wasm-greeter.exe",
    "linux/amd64": "wasm-greeter",
    "darwin/amd64": "wasm-greeter",
    "darwin/arm64": "wasm-greeter"
  }
}`
	require.NoError(t, os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(pluginManifest), 0o644))

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Bots.IgnoreKnownBots = true
	cfg.Bots.CustomBots = []string{"octothorpebot"}
	cfg.Viewers = map[string]config.ViewerConfig{
		"twitch:mutedhuman": {
			Platform: "twitch",
			UserID:   "mutedhuman",
			Ignored:  true,
		},
	}

	fileStore, err := config.NewFileStore(loc)
	require.NoError(t, err)
	require.NoError(t, fileStore.Save(cfg))

	sess := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	defer func() { _ = sess.Close() }()

	var spokenMu sync.Mutex
	var spokenTexts []string
	sess.Queue().AddOnItemStarted(func(item *queue.Item) {
		if item == nil {
			return
		}
		spokenMu.Lock()
		spokenTexts = append(spokenTexts, item.Text)
		spokenMu.Unlock()
	})

	require.NoError(t, sess.Start())
	require.NoError(t, sess.PluginManager().TrustNativePlugin("com.github.mrpoundsign.towncrier.examples.wasm-greeter"))
	sess.UpdatePlatformStreamState("twitch", "testchan", true)
	require.Eventually(t, func() bool {
		for _, st := range sess.PluginManager().Plugins() {
			if st.UUID == "com.github.mrpoundsign.towncrier.examples.wasm-greeter" && st.State == pluginhost.StatusRunning {
				return true
			}
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)

	// Dispatch bots, ignored viewer, and badged bot; none should be greeted or spoken.
	for _, ev := range []*chat.Event{
		{ID: "ev-se", Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u-se", UserName: "streamelements", DisplayName: "StreamElements", Text: "Welcome!"},
		{ID: "ev-sery", Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u-sery", UserName: "sery_bot", DisplayName: "Sery_Bot", Text: "Shield active"},
		{ID: "ev-octo", Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u-octo", UserName: "octothorpebot", DisplayName: "OctothorpeBot", Text: "!lurk"},
		{ID: "ev-muted", Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u-muted", UserName: "mutedhuman", DisplayName: "MutedHuman", Text: "please ignore me"},
		{ID: "ev-badge", Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u-badge", UserName: "badgedbot", DisplayName: "BadgedBot", IsBotSignal: true, Text: "bot message"},
		{ID: "ev-follow-se", Platform: "twitch", Kind: chat.EventKindFollow, UserID: "u-se", UserName: "streamelements", DisplayName: "StreamElements"},
		{ID: "ev-alice", Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u-alice", UserName: "alice", DisplayName: "Alice", Text: "hello everyone"},
	} {
		require.NoError(t, sess.DispatchEvent(ev))
	}

	require.Eventually(t, func() bool {
		spokenMu.Lock()
		defer spokenMu.Unlock()
		return slices.Contains(spokenTexts, "Hey Alice, welcome in!")
	}, 5*time.Second, 25*time.Millisecond)

	spokenMu.Lock()
	defer spokenMu.Unlock()
	for _, txt := range spokenTexts {
		require.NotContains(t, txt, "StreamElements")
		require.NotContains(t, txt, "Sery_Bot")
		require.NotContains(t, txt, "OctothorpeBot")
		require.NotContains(t, txt, "MutedHuman")
		require.NotContains(t, txt, "BadgedBot")
	}
}
