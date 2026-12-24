package pluginhost

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestManagerConcurrentAccessSubscriptionsKVAndCloseRace(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Plugins.Enabled = true

	mgr := NewManager(Options{
		BaseDir:  t.TempDir(),
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	require.NoError(t, mgr.Start())
	defer func() { _ = mgr.Close() }()

	var wg sync.WaitGroup
	wg.Add(5)

	go func() {
		defer wg.Done()
		for range 25 {
			_ = mgr.Plugins()
			_ = mgr.HasRunningOverlayWidgets()
			_ = mgr.PluginLogs("com.example.missing")
			_, _, _, _ = mgr.GetOverlayAsset(context.Background(), "com.example.missing", "index.html")
		}
	}()

	go func() {
		defer wg.Done()
		for range 20 {
			unsubStatus := mgr.SubscribeStatusChange(func() {})
			unsubUI := mgr.SubscribeUIUpdate(func(PluginUIUpdate) {})
			mgr.notifyStatusChange()
			mgr.notifyUIUpdate(PluginUIUpdate{PluginUUID: "com.example.missing", ViewID: "main"})
			unsubUI()
			unsubStatus()
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 25 {
			mgr.DispatchStreamEvent(&chat.Event{
				ID:       fmt.Sprintf("ev-%d", i),
				Platform: "twitch",
				UserName: "alice",
				Text:     "hi",
			})
			mgr.DispatchTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{
				Id:       fmt.Sprintf("tts-%d", i),
				Text:     "hi",
				Platform: "twitch",
				Finished: i%2 == 1,
			})
		}
	}()

	go func() {
		defer wg.Done()
		ctx := context.Background()
		for i := range 25 {
			key := fmt.Sprintf("k-%d", i%5)
			_ = mgr.kvStore.Set(ctx, "com.example.race", key, fmt.Appendf(nil, "v-%d", i))
			_, _, _ = mgr.kvStore.Get(ctx, "com.example.race", key)
			_, _ = mgr.kvStore.List(ctx, "com.example.race", "k-", 10)
		}
	}()

	go func() {
		defer wg.Done()
		for range 10 {
			_ = mgr.NotifyOverlayStyleChanged(context.Background(), "com.example.missing", "w1", map[string]any{"k": "v"}, "", false)
			_ = mgr.Reload()
		}
	}()

	wg.Wait()
	require.NoError(t, mgr.Close())
}

func TestRestartPlugin_ConcurrentDispatchAndOverlayIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler WASM build in -short mode")
	}

	root := repoRootFromPluginHost(t)
	baseDir := t.TempDir()
	wasmDir := filepath.Join(baseDir, "wasm")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))
	wasmOut := filepath.Join(wasmDir, "wasm-greeter.wasm")

	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", wasmOut, "./examples/plugins/wasm-greeter")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "build wasm-greeter failed: %s", string(out))

	cfg := config.DefaultConfig()
	mgr := NewManager(Options{
		BaseDir:      baseDir,
		KVDBPath:     ":memory:",
		WasmCacheDir: filepath.Join(t.TempDir(), "wasm-cache"),
		Secrets:      secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			AppVersion: "v1.0.0-test",
			GetConfig:  func() *config.Config { return cfg.Clone() },
		},
	})
	require.NoError(t, mgr.Start())
	defer func() { _ = mgr.Close() }()

	const greeterUUID = "com.github.mrpoundsign.towncrier.examples.wasm-greeter"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	stopReaders := make(chan struct{})
	for r := range 3 {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			i := 0
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				mgr.DispatchStreamEvent(&chat.Event{
					ID:       fmt.Sprintf("ev-%d-%d", workerID, i),
					Platform: "twitch",
					UserName: "viewer1",
					Text:     "hello",
				})
				_, _, _, _ = mgr.GetOverlayAsset(ctx, greeterUUID, "index.html")
				_, _ = mgr.RenderView(ctx, greeterUUID, "main")
				i++
			}
		}(r)
	}

	for range 3 {
		require.NoError(t, mgr.RestartPlugin(greeterUUID))
	}
	close(stopReaders)
	wg.Wait()

	var found *PluginStatus
	for _, st := range mgr.Plugins() {
		if st.UUID == greeterUUID {
			cp := st
			found = &cp
			break
		}
	}
	require.NotNil(t, found)
	require.Equal(t, StatusRunning, found.State, "expected running after concurrent restarts, err=%s", found.Error)
}

func TestHostCallPanicRecovery(t *testing.T) {
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnSpeak: func(_ SpeakRequest) error {
				panic("boom in host callback")
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	ent := &pluginEntry{
		mgr:   mgr,
		uuid:  "com.example.panic",
		state: StatusRunning,
		logs:  &logBuffer{},
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.panic",
			Permissions: &pluginv1.Permissions{SpeakTts: true},
		},
	}

	resp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_Speak{
			Speak: &pluginv1.SpeakRequest{Text: "hello"},
		},
	})
	require.NotNil(t, resp)
	require.False(t, resp.GetOk())
	require.NotNil(t, resp.GetError())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INTERNAL, resp.GetError().GetCode())
	require.Contains(t, resp.GetError().GetMessage(), "recovered panic in handleHostCall")
	require.NotEmpty(t, ent.logs.Snapshot())
}

func TestNotifyStatusChangePanicIsolation(t *testing.T) {
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnStatusChange: func() {
				panic("boom in OnStatusChange")
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	var healthyCalls atomic.Int32
	unsubPanic := mgr.SubscribeStatusChange(func() {
		panic("boom in listener")
	})
	defer unsubPanic()
	unsubHealthy := mgr.SubscribeStatusChange(func() {
		healthyCalls.Add(1)
	})
	defer unsubHealthy()

	require.NotPanics(t, func() {
		mgr.notifyStatusChange()
	})
	require.Equal(t, int32(1), healthyCalls.Load())
}

type stubClosableBackend struct {
	closed atomic.Bool
}

func (s *stubClosableBackend) Dispatch(context.Context, *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
	return &pluginv1.PluginEnvelope{}, nil
}

func (s *stubClosableBackend) SetTimer(string, string, uint32) *pluginv1.APIError { return nil }

func (s *stubClosableBackend) Close() error {
	s.closed.Store(true)
	return nil
}

func TestStopEntryMarksStoppedBeforeClosingBackend(t *testing.T) {
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	be := &stubClosableBackend{}
	ent := &pluginEntry{
		mgr:     mgr,
		uuid:    "com.example.stub",
		state:   StatusRunning,
		backend: be,
		logs:    &logBuffer{},
		ws:      newWSHub(),
	}
	ent.startEventWorker()

	mgr.mu.Lock()
	mgr.entries[ent.uuid] = ent
	mgr.mu.Unlock()

	stopEntry(ent)
	require.True(t, be.closed.Load())

	ent.mu.RLock()
	st := ent.state
	gotBe := ent.backend
	ent.mu.RUnlock()
	require.Equal(t, StatusStopped, st)
	require.Nil(t, gotBe)

	_, _, _, err := mgr.runningBackend(ent.uuid)
	require.Error(t, err)
}

func TestCleanupPartialPluginStartupClosesBackendAndWS(t *testing.T) {
	t.Parallel()

	be := &stubClosableBackend{}
	ent := &pluginEntry{
		uuid:    "com.example.partial",
		state:   StatusError,
		backend: be,
		logs:    &logBuffer{},
		ws:      newWSHub(),
	}
	ent.ws.Start(ent)

	var fallback pluginBackend
	cleanupPartialPluginStartup(ent, &fallback)

	require.True(t, be.closed.Load())
	ent.mu.RLock()
	require.Nil(t, ent.backend)
	ent.mu.RUnlock()

	// Fallback backend before ent.backend assignment is also closed cleanly.
	be2 := &stubClosableBackend{}
	ent2 := &pluginEntry{
		uuid: "com.example.partial2",
		logs: &logBuffer{},
		ws:   newWSHub(),
	}
	var fallback2 pluginBackend = be2
	cleanupPartialPluginStartup(ent2, &fallback2)
	require.True(t, be2.closed.Load())
	require.Nil(t, fallback2)
}
