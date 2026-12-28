package app

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

var (
	nativeGreeterOnce  sync.Once
	nativeGreeterBytes []byte
	nativeGreeterErr   error

	clampWasmOnce  sync.Once
	clampWasmBytes []byte
	clampWasmErr   error

	micPluginOnce  sync.Once
	micPluginBytes []byte
	micPluginErr   error

	streamOnlineWasmOnce  sync.Once
	streamOnlineWasmBytes []byte
	streamOnlineWasmErr   error
)

func buildTempGoPluginBytes(moduleName, mainSrc, outName string, buildArgs []string, extraEnv ...string) ([]byte, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("getwd: %w", err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	buildDir, err := os.MkdirTemp("", "tc-test-plugin-*")
	if err != nil {
		return nil, fmt.Errorf("mkdirtemp: %w", err)
	}
	defer func() { _ = os.RemoveAll(buildDir) }()

	goSumSrc, err := os.ReadFile(filepath.Join(repoRoot, "go.sum"))
	if err != nil {
		return nil, fmt.Errorf("read go.sum: %w", err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "go.sum"), goSumSrc, 0o644); err != nil {
		return nil, fmt.Errorf("write go.sum: %w", err)
	}

	modText := fmt.Sprintf("module %s\n\ngo 1.27\n\nrequire github.com/mrpoundsign/TownCrier v0.0.0\n\nreplace github.com/mrpoundsign/TownCrier => %s\n", moduleName, filepath.ToSlash(repoRoot))
	if err := os.WriteFile(filepath.Join(buildDir, "go.mod"), []byte(modText), 0o644); err != nil {
		return nil, fmt.Errorf("write go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "main.go"), []byte(mainSrc), 0o644); err != nil {
		return nil, fmt.Errorf("write main.go: %w", err)
	}

	outPath := filepath.Join(buildDir, outName)
	args := append(slices.Clone(buildArgs), "-o", outPath, ".")
	cmd := exec.Command("go", args...)
	cmd.Dir = buildDir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("go build failed: %w: %s", err, string(out))
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("read built plugin: %w", err)
	}
	return data, nil
}

func compiledClampWasmBytes(t *testing.T) []byte {
	t.Helper()
	clampWasmOnce.Do(func() {
		const clampSrc = `package main

import (
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type clampPlugin struct{ pluginsdk.BasePlugin }

func (clampPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid:                 "com.example.clamp",
		Name:                 "ClampWidget",
		Version:              "1.0.0",
		Author:               "Test",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 4, Patch: 0, MinHostMinor: 4},
		RequiredCapabilities: []string{"core.v1", "overlay.v1", "overlay.routes.v1", "overlay.widgets.v1"},
		Permissions:          &pluginv1.Permissions{OverlayBroadcast: true},
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{Id: "tiny", Name: "Tiny", EntryAsset: "index.html", DefaultW: 0.4, DefaultH: 0.4, MinW: 12, MinH: 14},
			{Id: "huge", Name: "Huge", EntryAsset: "index.html", DefaultW: 120, DefaultH: 120, MinW: 120, MinH: 120},
		},
	}
}

func init() {
	pluginsdk.Register(clampPlugin{})
}

func main() {}
`
		clampWasmBytes, clampWasmErr = buildTempGoPluginBytes(
			"example.com/testclamp",
			clampSrc,
			"clamp.wasm",
			[]string{"build", "-mod=mod", "-buildmode=c-shared"},
			"GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0",
		)
	})
	require.NoError(t, clampWasmErr)
	require.NotEmpty(t, clampWasmBytes)
	return clampWasmBytes
}

func compiledMicActivityPluginBytes(t *testing.T) []byte {
	t.Helper()
	micPluginOnce.Do(func() {
		const pluginSrc = `package main

import (
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type micTestPlugin struct {
	pluginsdk.BasePlugin
	mu   sync.Mutex
	host *pluginsdk.Host
}

func (p *micTestPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid:                 "com.example.testmic",
		Name:                 "TestMic",
		Version:              "1.0.0",
		Author:               "Test",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 1, Patch: 0, MinHostMinor: 1},
		RequiredCapabilities: []string{"core.v1", "events.v1"},
		SubscribedEvents:     []string{"mic_activity"},
		Permissions:          &pluginv1.Permissions{ReadEvents: true},
	}
}

func (p *micTestPlugin) Init(h *pluginsdk.Host) error {
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()
	return nil
}

func (p *micTestPlugin) OnMicActivity(ev *pluginv1.MicActivityEvent) error {
	p.mu.Lock()
	h := p.host
	p.mu.Unlock()
	if h != nil && ev != nil {
		h.Logf("mic_active=%v", ev.GetActive())
	}
	return nil
}

func main() {
	pluginsdk.Register(&micTestPlugin{})
	pluginsdk.Run()
}
`
		binName := "testmic"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		micPluginBytes, micPluginErr = buildTempGoPluginBytes(
			"example.com/testmicplugin",
			pluginSrc,
			binName,
			[]string{"build", "-mod=mod"},
		)
	})
	require.NoError(t, micPluginErr)
	require.NotEmpty(t, micPluginBytes)
	return micPluginBytes
}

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

	// Memory-backed sessions stay strictly in-memory for WASM compilation cache too.
	require.Empty(t, sess.PluginManager().WasmCacheDir())

	// Explicit TestLocations uses isolated temp dir, never production %APPDATA% or %LOCALAPPDATA%
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	require.NoError(t, err)
	sess2 := NewSession(config.DefaultConfig(), secrets.NewMemoryStore(), fileStore)
	defer func() { _ = sess2.Close() }()
	require.NotEmpty(t, sess2.PluginManager().BaseDir())
	require.Equal(t, filepath.Join(tmpDir, "cache", "wasm"), sess2.PluginManager().WasmCacheDir())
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

func TestHandlePluginQueryEventLogs_ShowSTTAndOverlayWidgetClamp(t *testing.T) {
	ctx := context.Background()
	cfg := config.DefaultConfig()
	memLog, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memLog)
	defer func() { _ = logMgr.Close() }()

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	defer func() { _ = sess.Close() }()

	now := time.Now().UTC()
	require.NoError(t, logMgr.Append(ctx, &eventlog.Entry{
		ID:        "chat-1",
		CreatedAt: now,
		UpdatedAt: now,
		Platform:  "twitch",
		Channel:   "mrpoundsign",
		Kind:      "message",
		UserName:  "viewer1",
		RawText:   "hello chat",
		Outcome:   eventlog.OutcomeSpoken,
	}))
	require.NoError(t, logMgr.Append(ctx, &eventlog.Entry{
		ID:        "stt-1",
		CreatedAt: now.Add(time.Second),
		UpdatedAt: now.Add(time.Second),
		Platform:  "stt",
		Kind:      "stt",
		RawText:   "hello microphone",
		Outcome:   eventlog.OutcomeSTT,
	}))

	// Without ShowStt, querying KindFilter="message" excludes STT entries.
	resNoSTT, err := sess.handlePluginQueryEventLogs(ctx, &pluginv1.QueryEventLogsRequest{
		KindFilter: "message",
		ShowStt:    false,
		Limit:      50,
	})
	require.NoError(t, err)
	require.Equal(t, int32(1), resNoSTT.GetTotalCount())
	require.Len(t, resNoSTT.GetEntries(), 1)
	require.Equal(t, "chat-1", resNoSTT.GetEntries()[0].GetId())

	// With ShowStt=true, querying KindFilter="message" returns both chat and STT entries.
	resWithSTT, err := sess.handlePluginQueryEventLogs(ctx, &pluginv1.QueryEventLogsRequest{
		KindFilter: "message",
		ShowStt:    true,
		Limit:      50,
	})
	require.NoError(t, err)
	require.Equal(t, int32(2), resWithSTT.GetTotalCount())
	require.Len(t, resWithSTT.GetEntries(), 2)

	// Verify ListPluginOverlayWidgets clamps sub-minimum DefaultW/DefaultH up to MinW/MinH.
	t.Run("OverlayWidgetClamp", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping Go compiler/WASM e2e plugin test in -short mode")
		}
		tmpDir := t.TempDir()
		loc := config.TestLocations(tmpDir)
		pluginDir := filepath.Join(tmpDir, "plugins", "wasm")
		require.NoError(t, os.MkdirAll(pluginDir, 0o755))

		// Write cached WASM plugin declaring DefaultW=0.4, DefaultH=0.4 to test clamping.
		wasmOut := filepath.Join(pluginDir, "clamp.wasm")
		require.NoError(t, os.WriteFile(wasmOut, compiledClampWasmBytes(t), 0o644))

		fileStore, err := config.NewFileStore(loc)
		require.NoError(t, err)
		require.NoError(t, fileStore.Save(cfg))
		sess2 := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
		defer func() { _ = sess2.Close() }()
		require.NoError(t, sess2.PluginManager().Start())

		widgets := sess2.ListPluginOverlayWidgets()
		require.Len(t, widgets, 2)
		byID := make(map[string]float64)
		for _, w := range widgets {
			switch w.WidgetID {
			case "tiny":
				require.Equal(t, 12.0, w.DefaultW)
				require.Equal(t, 14.0, w.DefaultH)
			case "huge":
				require.Equal(t, 100.0, w.MinW)
				require.Equal(t, 100.0, w.MinH)
				require.Equal(t, 100.0, w.DefaultW)
				require.Equal(t, 100.0, w.DefaultH)
			}
			byID[w.WidgetID] = w.DefaultW
		}
		require.Contains(t, byID, "tiny")
		require.Contains(t, byID, "huge")
	})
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
	}, 15*time.Second, 25*time.Millisecond)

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
	}, 15*time.Second, 25*time.Millisecond)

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

func TestSessionMicActivityPluginDispatch(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e plugin build in -short mode")
	}

	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	pluginDir := filepath.Join(tmpDir, "plugins", "native", "testmic")
	require.NoError(t, os.MkdirAll(pluginDir, 0o755))

	binName := "testmic"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binOut := filepath.Join(pluginDir, binName)
	require.NoError(t, os.WriteFile(binOut, compiledMicActivityPluginBytes(t), 0o755))

	pluginManifest := `{
  "uuid": "com.example.testmic",
  "name": "TestMic",
  "version": "1.0.0",
  "author": "Test",
  "description": "Test mic_activity subscriber.",
  "binaries": {
    "windows/amd64": "testmic.exe",
    "linux/amd64": "testmic",
    "darwin/amd64": "testmic",
    "darwin/arm64": "testmic"
  }
}`
	require.NoError(t, os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(pluginManifest), 0o644))

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Audio.MicGateMode = config.MicGateModeOff
	cfg.Audio.MicThresholdDB = -30
	cfg.Audio.MicReleaseMs = 200
	cfg.VoiceDetection.Enabled = new(false)

	fileStore, err := config.NewFileStore(loc)
	require.NoError(t, err)
	require.NoError(t, fileStore.Save(cfg))

	sess := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	defer func() { _ = sess.Close() }()

	require.NoError(t, sess.Start())
	require.False(t, sess.MicMonitor().IsRunning())

	require.NoError(t, sess.PluginManager().TrustNativePlugin("com.example.testmic"))
	require.Eventually(t, func() bool {
		return sess.PluginManager().HasRunningMicActivitySubscribers() && sess.MicMonitor().IsRunning()
	}, 5*time.Second, 25*time.Millisecond)

	t0 := time.Now()
	loud := []float32{0.5, -0.5, 0.5, -0.5}
	quiet := []float32{0.0, 0.0, 0.0, 0.0}

	sess.MicMonitor().ProcessSamples(loud, t0)
	require.Eventually(t, func() bool {
		return strings.Contains(strings.Join(sess.PluginManager().PluginLogs("com.example.testmic"), "\n"), "mic_active=true")
	}, 5*time.Second, 25*time.Millisecond)

	// Releasing below threshold after MicReleaseMs emits mic_active=false.
	sess.MicMonitor().ProcessSamples(quiet, t0.Add(300*time.Millisecond))
	require.Eventually(t, func() bool {
		return strings.Contains(strings.Join(sess.PluginManager().PluginLogs("com.example.testmic"), "\n"), "mic_active=false")
	}, 5*time.Second, 25*time.Millisecond)

	// Re-trigger active, then Stop() must reset and emit mic_active=false.
	sess.MicMonitor().ProcessSamples(loud, t0.Add(400*time.Millisecond))
	require.Eventually(t, func() bool {
		logs := strings.Join(sess.PluginManager().PluginLogs("com.example.testmic"), "\n")
		return strings.Count(logs, "mic_active=true") >= 2
	}, 5*time.Second, 25*time.Millisecond)

	require.NoError(t, sess.Stop())
	require.False(t, sess.MicMonitor().IsRunning())
	require.Eventually(t, func() bool {
		logs := strings.Join(sess.PluginManager().PluginLogs("com.example.testmic"), "\n")
		return strings.Count(logs, "mic_active=false") >= 2
	}, 5*time.Second, 25*time.Millisecond)
}

func compiledStreamOnlineWasmBytes(t *testing.T) []byte {
	t.Helper()
	streamOnlineWasmOnce.Do(func() {
		const pluginSrc = `package main

import (
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type streamOnlinePlugin struct {
	pluginsdk.BasePlugin
	mu   sync.Mutex
	host *pluginsdk.Host
}

func (p *streamOnlinePlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid:                 "com.example.streamonline",
		Name:                 "StreamOnlineTest",
		Version:              "1.0.0",
		Author:               "Test",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 6, Patch: 0, MinHostMinor: 6},
		RequiredCapabilities: []string{"core.v1", "events.v1"},
		SubscribedEvents:     []string{"stream_online", "stream_offline"},
		Permissions:          &pluginv1.Permissions{ReadEvents: true},
	}
}

func (p *streamOnlinePlugin) Init(h *pluginsdk.Host) error {
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()
	return nil
}

func (p *streamOnlinePlugin) OnEvent(ev *pluginv1.StreamEvent) error {
	p.mu.Lock()
	h := p.host
	p.mu.Unlock()
	if h != nil && ev != nil {
		h.Logf("%s session=%d live=%v", ev.GetKind(), ev.GetStreamSessionId(), ev.GetStreamIsLive())
	}
	return nil
}

func init() {
	pluginsdk.Register(&streamOnlinePlugin{})
}

func main() {}
`
		streamOnlineWasmBytes, streamOnlineWasmErr = buildTempGoPluginBytes(
			"example.com/teststreamonline",
			pluginSrc,
			"streamonline.wasm",
			[]string{"build", "-mod=mod", "-buildmode=c-shared"},
			"GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0",
		)
	})
	require.NoError(t, streamOnlineWasmErr)
	require.NotEmpty(t, streamOnlineWasmBytes)
	return streamOnlineWasmBytes
}

func TestSessionStreamOnlinePluginDispatchWithoutEventLogger(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e plugin build in -short mode")
	}

	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	wasmDir := filepath.Join(tmpDir, "plugins", "wasm", "streamonline")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wasmDir, "streamonline.wasm"), compiledStreamOnlineWasmBytes(t), 0o644))

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Audio.MicGateMode = config.MicGateModeOff
	cfg.VoiceDetection.Enabled = new(false)

	fileStore, err := config.NewFileStore(loc)
	require.NoError(t, err)
	require.NoError(t, fileStore.Save(cfg))

	sess := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	require.Eventually(t, func() bool {
		for _, st := range sess.PluginManager().Plugins() {
			if st.UUID == "com.example.streamonline" && st.State == pluginhost.StatusRunning {
				return true
			}
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)

	sess.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	effID := sess.EffectiveStreamSessionID()
	require.Greater(t, effID, int64(0))

	wantLine := fmt.Sprintf("stream_online session=%d live=true", effID)
	require.Eventually(t, func() bool {
		logs := strings.Join(sess.PluginManager().PluginLogs("com.example.streamonline"), "\n")
		return strings.Contains(logs, wantLine)
	}, 5*time.Second, 25*time.Millisecond)
}

func TestHandlePluginGetChatFilterConfig_ViewerNicknames(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Viewers = map[string]config.ViewerConfig{
		"twitch:karenchaudesigns": {
			Platform: "twitch",
			UserID:   "karenchaudesigns",
			Nickname: "Karen",
			Accounts: []config.ViewerAccount{
				{Platform: "twitch", UserID: "karenchaudesigns"},
				{Platform: "youtube", UserID: "@KarenYT"},
			},
		},
		"twitch:agentcolahq": {
			Platform: "twitch",
			UserID:   "agentcolahq",
			Nickname: "@Agent",
		},
		"twitch:dark_3rd_dimension": {
			Platform: "twitch",
			UserID:   "dark_3rd_dimension",
			Nickname: "   ",
		},
	}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	resp, err := sess.handlePluginGetChatFilterConfig()
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"twitch:karenchaudesigns": "Karen",
		"youtube:karenyt":         "Karen",
		"karenchaudesigns":        "Karen",
		"karenyt":                 "Karen",
		"twitch:agentcolahq":      "Agent",
		"agentcolahq":             "Agent",
	}, resp.GetViewerNicknames())
}

func TestHandlePluginGetChatFilterConfig_ViewerNicknamesPlatformConflict(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Viewers = map[string]config.ViewerConfig{
		"twitch:alex": {
			Platform: "twitch",
			UserID:   "alex",
			Nickname: "Alice",
		},
		"youtube:alex": {
			Platform: "youtube",
			UserID:   "alex",
			Nickname: "Bob",
		},
		"kick:alpha": {
			Platform: "kick",
			UserID:   "alpha",
			Nickname: "AlphaNick",
			Accounts: []config.ViewerAccount{
				{Platform: "kick", UserID: "alpha"},
				{Platform: "twitch", UserID: "alex"}, // linked alias for an account that also has a direct profile
			},
		},
	}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	resp, err := sess.handlePluginGetChatFilterConfig()
	require.NoError(t, err)
	got := resp.GetViewerNicknames()
	require.Equal(t, map[string]string{
		"twitch:alex":  "Alice",
		"youtube:alex": "Bob",
		"kick:alpha":   "AlphaNick",
		"alpha":        "AlphaNick",
	}, got)
	_, hasBare := got["alex"]
	require.False(t, hasBare, "conflicting cross-platform handle must not produce an ambiguous bare alias")
}

func TestSessionPluginOverlayMediaValidationSanitizationAndStorage(t *testing.T) {
	t.Parallel()

	dirtySVG := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>evil()</script><foreignObject><div>x</div></foreignObject><a href="javascript:alert(2)"><circle cx="10" cy="10" r="5"/></a></svg>`)

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) *Session
	}{
		{
			name: "memory store",
			setup: func(t *testing.T) *Session {
				t.Helper()
				cfg := config.DefaultConfig()
				return NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
			},
		},
		{
			name: "disk store",
			setup: func(t *testing.T) *Session {
				t.Helper()
				cfg := config.DefaultConfig()
				fs, err := config.NewFileStore(config.TestLocations(t.TempDir()))
				require.NoError(t, err)
				require.NoError(t, fs.Save(cfg))
				return NewSession(cfg, secrets.NewMemoryStore(), fs)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := tc.setup(t)
			defer func() { _ = sess.Close() }()

			// Rejects invalid/traversal IDs, empty data, disallowed extensions, non-SVG .svg, and >1 MiB SVG.
			_, err := sess.SavePluginOverlayMedia("../bad", "jar", "cup", "cup.svg", dirtySVG)
			require.Error(t, err)
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "cup", "cup.svg", nil)
			require.Error(t, err)
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "cup", "evil.exe", []byte("MZ"))
			require.Error(t, err)
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "cup", "not.svg", []byte("<html>nope</html>"))
			require.Error(t, err)
			oversized := append([]byte(`<svg xmlns="http://www.w3.org/2000/svg">`), make([]byte, maxPluginOverlaySVGBytes)...)
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "cup", "big.svg", oversized)
			require.Error(t, err)

			// Saves and sanitizes valid SVG.
			mediaURL, err := sess.SavePluginOverlayMedia("com.example.jar", "jar", "cup", "cup.svg", dirtySVG)
			require.NoError(t, err)
			require.Contains(t, mediaURL, "/plugins/com.example.jar/media/jar/cup?v=")

			ct, got, found, err := sess.GetPluginOverlayMedia("com.example.jar", "jar", "cup")
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, "image/svg+xml; charset=utf-8", ct)
			gotStr := string(got)
			require.Contains(t, gotStr, "<svg")
			require.Contains(t, gotStr, "<circle")
			require.NotContains(t, gotStr, "<script")
			require.NotContains(t, gotStr, "<foreignObject")
			require.NotContains(t, gotStr, "onload=")
			require.NotContains(t, gotStr, "javascript:")

			// Rejects spoofed non-SVG bytes whose content type does not match extension.
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "cup", "cup.png", []byte("not a real png"))
			require.Error(t, err)

			// Deletes cleanly.
			require.NoError(t, sess.DeletePluginOverlayMedia("com.example.jar", "jar", "cup"))
			_, _, found, err = sess.GetPluginOverlayMedia("com.example.jar", "jar", "cup")
			require.NoError(t, err)
			require.False(t, found)

			// Distinct field keys sharing a dotted prefix (logo vs logo.v2) must not collide.
			pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "logo.v2", "v2.png", pngBytes)
			require.NoError(t, err)
			_, _, found, err = sess.GetPluginOverlayMedia("com.example.jar", "jar", "logo")
			require.NoError(t, err)
			require.False(t, found, "reading logo must not match logo.v2.png")
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "logo", "logo.svg", dirtySVG)
			require.NoError(t, err)
			ctV2, gotV2, foundV2, err := sess.GetPluginOverlayMedia("com.example.jar", "jar", "logo.v2")
			require.NoError(t, err)
			require.True(t, foundV2)
			require.Equal(t, "image/png", ctV2)
			require.Equal(t, pngBytes, gotV2)
			require.NoError(t, sess.DeletePluginOverlayMedia("com.example.jar", "jar", "logo"))
			_, _, foundV2, err = sess.GetPluginOverlayMedia("com.example.jar", "jar", "logo.v2")
			require.NoError(t, err)
			require.True(t, foundV2, "deleting logo must not remove logo.v2.png")

			// Spoofed PNG upload must not overwrite existing valid PNG.
			_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "logo.v2", "bad.png", []byte("plain text"))
			require.Error(t, err)
			_, gotV2, foundV2, err = sess.GetPluginOverlayMedia("com.example.jar", "jar", "logo.v2")
			require.NoError(t, err)
			require.True(t, foundV2)
			require.Equal(t, pngBytes, gotV2)

			// On disk store, failing rename (directory blocking targetPath) preserves previous variant.
			if sess.pluginMediaDir != "" {
				blocker := filepath.Join(sess.pluginMediaDir, "com.example.jar", "jar", "logo.v2.svg")
				require.NoError(t, os.MkdirAll(blocker, 0o755))
				_, err = sess.SavePluginOverlayMedia("com.example.jar", "jar", "logo.v2", "replace.svg", dirtySVG)
				require.Error(t, err)
				_, gotV2, foundV2, err = sess.GetPluginOverlayMedia("com.example.jar", "jar", "logo.v2")
				require.NoError(t, err)
				require.True(t, foundV2, "failed replacement must preserve existing logo.v2.png")
				require.Equal(t, pngBytes, gotV2)
			}
		})
	}
}

func TestHandlePluginQueryEventLogs_AvatarURL(t *testing.T) {
	ctx := context.Background()
	cfg := config.DefaultConfig()
	dbPath := filepath.Join(t.TempDir(), "events.db")
	sqlLog, err := eventlog.NewSQLiteBackend(dbPath)
	require.NoError(t, err)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlLog)
	defer func() { _ = logMgr.Close() }()

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	defer func() { _ = sess.Close() }()

	now := time.Now().UTC()
	require.NoError(t, logMgr.Append(ctx, &eventlog.Entry{
		ID:        "gift-avatar-1",
		CreatedAt: now,
		UpdatedAt: now,
		Platform:  "tiktok",
		Channel:   "mrpoundsign",
		Kind:      "gift",
		UserName:  "alice",
		AvatarURL: "  https://p16-common-sign.tiktokcdn-us.com/alice.webp  ",
		RawText:   "Rose",
		Outcome:   eventlog.OutcomeSpoken,
	}))
	require.NoError(t, logMgr.Append(ctx, &eventlog.Entry{
		ID:        "msg-no-avatar-1",
		CreatedAt: now.Add(time.Second),
		UpdatedAt: now.Add(time.Second),
		Platform:  "youtube",
		Channel:   "mrpoundsign",
		Kind:      "message",
		UserName:  "bob",
		RawText:   "hello",
		Outcome:   eventlog.OutcomeSpoken,
	}))

	res, err := sess.handlePluginQueryEventLogs(ctx, &pluginv1.QueryEventLogsRequest{Limit: 10})
	require.NoError(t, err)
	require.Len(t, res.GetEntries(), 2)

	byID := make(map[string]*pluginv1.EventLogEntry, len(res.GetEntries()))
	for _, entry := range res.GetEntries() {
		byID[entry.GetId()] = entry
	}
	require.Equal(t, "/api/overlay/avatar?channel=mrpoundsign&platform=tiktok&user=alice", byID["gift-avatar-1"].GetAvatarUrl())
	require.Equal(t, "https://p16-common-sign.tiktokcdn-us.com/alice.webp", byID["gift-avatar-1"].GetLiveAvatarUrl())
	require.Empty(t, byID["msg-no-avatar-1"].GetAvatarUrl())
	require.Empty(t, byID["msg-no-avatar-1"].GetLiveAvatarUrl())
}

func TestSanitizeOverlaySVGAllowlistBlocksBypassVectors(t *testing.T) {
	t.Parallel()

	t.Run("strips dangerous tags, animations, use, image, style, and entity-encoded URIs", func(t *testing.T) {
		raw := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" xmlns:svg="http://www.w3.org/2000/svg" onload="alert(1)" viewBox="0 0 100 100">
			<defs>
				<linearGradient id="grad1"><stop offset="0%" stop-color="#38BDF8"/><stop offset="100%" stop-color="#0F172A"/></linearGradient>
			</defs>
			<style>@import url(https://evil.example/x.css);</style>
			<svg:script>alert(1)</svg:script>
			<animate attributeName="href" values="javascript:alert(1)"/>
			<set attributeName="onmouseover" to="alert(1)"/>
			<use xlink:href="https://evil.example/x.svg#payload"/>
			<image href="data:image/svg+xml,&lt;svg onload=alert(1)&gt;&lt;/svg&gt;"/>
			<a href="&#106;avascript:alert(1)"><circle cx="50" cy="50" r="20" fill="url(#grad1)" stroke="url(javascript:alert(1))"/></a>
			<path d="M0 0 L10 10" style="fill: #fff; background: url(https://evil.example/bg.png); opacity: 0.5"/>
			<line x1="0" y1="0" x2="10" y2="10" style="fill: \75rl(https://evil.example/css-escape)"/>
			<rect x="1" y="1" width="10" height="10" fill="url(https://evil.example/p)" style="fill: #fff; opacity: 0.5"/>
		</svg>`)

		clean, err := sanitizeOverlaySVG(raw)
		require.NoError(t, err)
		s := string(clean)

		// Safe static structure, local gradient reference, and clean style attribute preserved.
		require.Contains(t, s, `<svg xmlns="http://www.w3.org/2000/svg"`)
		require.Contains(t, s, `<linearGradient id="grad1">`)
		require.Contains(t, s, `<circle cx="50" cy="50" r="20" fill="url(#grad1)">`)
		// Tainted style attributes (including CSS backslash escapes) are dropped completely (fail-closed); clean style attribute is kept.
		require.Contains(t, s, `<path d="M0 0 L10 10"></path>`)
		require.Contains(t, s, `<line x1="0" y1="0" x2="10" y2="10"></line>`)
		require.Contains(t, s, `<rect x="1" y="1" width="10" height="10" style="fill: #fff; opacity: 0.5"></rect>`)

		// Dangerous elements, namespaces, external/non-local URLs, and scripts removed.
		for _, forbidden := range []string{
			"script", "foreignObject", "<style", "<animate", "<set", "<use", "<image",
			"<a ", "href=", "xlink:", "onload", "onmouseover", "javascript:", "data:",
			"evil.example", "@import", "background:",
		} {
			require.NotContains(t, s, forbidden)
		}
	})

	t.Run("rejects DOCTYPE and ENTITY directives", func(t *testing.T) {
		for _, raw := range [][]byte{
			[]byte(`<!DOCTYPE svg [<!ENTITY xxe "evil">]><svg xmlns="http://www.w3.org/2000/svg"><text>&xxe;</text></svg>`),
			[]byte(`<?xml version="1.0"?><!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg xmlns="http://www.w3.org/2000/svg"/>`),
		} {
			_, err := sanitizeOverlaySVG(raw)
			require.Error(t, err)
		}
	})

	t.Run("blocks unicode expansion, css bypasses, duplicate attrs, multiple roots, and depth/decl limits", func(t *testing.T) {
		// Unicode case-folding expansion (U+023A expands in UTF-8 when lowercased) must not panic and must preserve url(#grad1).
		unicodeStyle := strings.Repeat("\u023a", 64) + "; fill: url(#grad1)"
		rawUnicode := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><defs><linearGradient id="grad1"><stop offset="0%" stop-color="#000"/></linearGradient></defs><rect width="10" height="10" style="` + unicodeStyle + `"/></svg>`)
		cleanUnicode, err := sanitizeOverlaySVG(rawUnicode)
		require.NoError(t, err)
		require.Contains(t, string(cleanUnicode), "url(#grad1)")

		// Presentation attributes with CSS escapes/comments/functions must be dropped.
		rawPres := []byte(`<svg xmlns="http://www.w3.org/2000/svg">` +
			`<rect width="10" height="10" fill="\75rl(https://evil.example/a)" filter="url/*c*/(https://evil.example/b)" mask="image-set(url(x) 1x)" stroke="cross-fade(a, b)"/>` +
			`<circle cx="5" cy="5" r="2" fill="src('https://evil.example/c')"/>` +
			`</svg>`)
		cleanPres, err := sanitizeOverlaySVG(rawPres)
		require.NoError(t, err)
		ps := string(cleanPres)
		require.Contains(t, ps, `<rect width="10" height="10"></rect>`)
		require.Contains(t, ps, `<circle cx="5" cy="5" r="2"></circle>`)
		for _, bad := range []string{"evil.example", "image-set", "cross-fade", "src(", "url/*c*/", `\75rl`} {
			require.NotContains(t, ps, bad)
		}

		// Differently-cased duplicate attributes must be deduplicated so strict XML parsing succeeds.
		rawDup := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10" viewbox="0 0 99 99"><rect fill="#fff" FILL="#000" width="5" height="5"/></svg>`)
		cleanDup, err := sanitizeOverlaySVG(rawDup)
		require.NoError(t, err)
		dec := xml.NewDecoder(strings.NewReader(string(cleanDup)))
		for {
			_, tokErr := dec.Token()
			if tokErr == io.EOF {
				break
			}
			require.NoError(t, tokErr, "sanitized SVG must be well-formed XML: %s", string(cleanDup))
		}
		require.Equal(t, 1, strings.Count(strings.ToLower(string(cleanDup)), "viewbox="))
		require.Equal(t, 1, strings.Count(strings.ToLower(string(cleanDup)), "fill="))

		// Leading disallowed elements, multiple roots, and trailing non-whitespace text must be rejected.
		for _, badRoot := range [][]byte{
			[]byte(`<style/><svg xmlns="http://www.w3.org/2000/svg"></svg>`),
			[]byte(`<script>x()</script><svg xmlns="http://www.w3.org/2000/svg"></svg>`),
			[]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg><rect/>`),
			[]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg><svg xmlns="http://www.w3.org/2000/svg"></svg>`),
			[]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>extra`),
		} {
			_, err := sanitizeOverlaySVG(badRoot)
			require.Error(t, err, "expected error for %s", string(badRoot))
		}

		// Exceeding maxSVGStyleDecls (>64) drops the style attribute fail-closed.
		manyDecls := strings.Repeat("opacity: 1; ", 70)
		rawManyDecls := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10" style="` + manyDecls + `"/></svg>`)
		cleanDecls, err := sanitizeOverlaySVG(rawManyDecls)
		require.NoError(t, err)
		require.NotContains(t, string(cleanDecls), "style=")

		// Exceeding maxSVGDepth (>64) returns an error.
		deep := `<svg xmlns="http://www.w3.org/2000/svg">` + strings.Repeat("<g>", 70) + strings.Repeat("</g>", 70) + `</svg>`
		_, err = sanitizeOverlaySVG([]byte(deep))
		require.Error(t, err)

		// Exceeding maxSVGAttrsPerElem (>64) returns an error.
		var manyAttrs strings.Builder
		manyAttrs.WriteString(`<svg xmlns="http://www.w3.org/2000/svg"><rect`)
		for i := range 70 {
			fmt.Fprintf(&manyAttrs, ` data-a%d="x"`, i)
		}
		manyAttrs.WriteString(`/></svg>`)
		_, err = sanitizeOverlaySVG([]byte(manyAttrs.String()))
		require.Error(t, err)
	})
}
