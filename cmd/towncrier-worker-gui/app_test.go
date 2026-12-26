package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/worker"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

func init() { testguard.Enable() }

type guiMockTTS struct{}

func (m *guiMockTTS) Synthesize(_, _ string, _ float32) ([]float32, int, error) {
	return []float32{0.1}, 24000, nil
}
func (m *guiMockTTS) SynthesizeStream(_ string, _ string, _ float32, onChunk func([]float32, int) bool) error {
	onChunk([]float32{0.1}, 24000)
	return nil
}
func (m *guiMockTTS) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindTTS, ID: family, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (m *guiMockTTS) InspectModels() []remote.ModelState {
	return []remote.ModelState{{
		Kind:        remote.ModelKindTTS,
		ID:          "supertonic",
		DisplayName: "Supertonic",
		Status:      remote.ModelStatusReady,
		Loaded:      true,
		Provider:    "DirectML",
	}}
}
func (m *guiMockTTS) SyncBlends(_ []config.CustomVoiceBlend) error { return nil }
func (m *guiMockTTS) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (m *guiMockTTS) ApplyUpdates(_ context.Context, _ []string, _ remote.ProgressCallback) error {
	return nil
}
func (m *guiMockTTS) Voices() []string         { return []string{"af_heart"} }
func (m *guiMockTTS) NumSpeakers() int         { return 1 }
func (m *guiMockTTS) LoadedFamilies() []string { return []string{"supertonic"} }
func (m *guiMockTTS) Provider() string         { return "DirectML" }
func (m *guiMockTTS) Close() error             { return nil }

type guiMockSTT struct{}

func (m *guiMockSTT) Transcribe(_ context.Context, _ string, _ []float32, _ int, _ []string) (remote.STTTranscribeResponse, error) {
	return remote.STTTranscribeResponse{Text: "ok", Provider: "Vulkan"}, nil
}
func (m *guiMockSTT) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindSTT, ID: family, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (m *guiMockSTT) InspectModels() []remote.ModelState { return nil }
func (m *guiMockSTT) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (m *guiMockSTT) ApplyUpdates(_ context.Context, _ []string, _ remote.ProgressCallback) error {
	return nil
}
func (m *guiMockSTT) Provider() string { return "Vulkan" }
func (m *guiMockSTT) Close() error     { return nil }

type guiMockTranslate struct{}

func (m *guiMockTranslate) Translate(_ context.Context, req remote.TranslateRequest) (remote.TranslateResponse, error) {
	return remote.TranslateResponse{TranslatedText: req.Text, Provider: "Ollama"}, nil
}
func (m *guiMockTranslate) EnsureModel(_ context.Context, model string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindTranslate, ID: model, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (m *guiMockTranslate) InspectModels() []remote.ModelState { return nil }
func (m *guiMockTranslate) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (m *guiMockTranslate) ApplyUpdates(_ context.Context, _ []string, _ remote.ProgressCallback) error {
	return nil
}
func (m *guiMockTranslate) Provider() string { return "Ollama" }
func (m *guiMockTranslate) Close() error     { return nil }

func newTestWorkerApp(t *testing.T, ollamaURL string) (*WorkerApp, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "worker.json")

	cfg := worker.DefaultConfig()
	cfg.Listen = "127.0.0.1:0"
	cfg.DiscoveryPort = 0
	cfg.ModelDir = filepath.Join(dir, "tts")
	cfg.STTModelDir = filepath.Join(dir, "stt")
	cfg.OllamaURL = ollamaURL

	ring := worker.NewLogRing(50)
	runner := worker.NewRunner(
		cfg,
		"0.5.0-test",
		worker.WithBackends(&guiMockTTS{}, &guiMockSTT{}, &guiMockTranslate{}),
		worker.WithGPUProbe(func() *remote.GPUInfo {
			return &remote.GPUInfo{Name: "Test GPU", VRAMUsedMB: 2048, VRAMTotalMB: 8192}
		}),
		worker.WithLogger(func(format string, args ...any) {
			ring.Append(format)
		}),
	)

	fyneApp := test.NewTempApp(t)
	fyneApp.Settings().SetTheme(newObsidianTheme())
	wa := NewWorkerApp(WorkerAppOptions{
		App:                  fyneApp,
		ConfigPath:           cfgPath,
		Config:               cfg,
		Runner:               runner,
		LogRing:              ring,
		Version:              "0.5.0-test",
		AutostartSupportedFn: func() bool { return true },
		AutostartEnabledFn:   func() (bool, error) { return false, nil },
		SetAutostartFn:       func(_ bool, _ string, _ bool) error { return nil },
		OpenFolderFn:         func(_ string) {},
	})
	t.Cleanup(func() {
		wa.Shutdown()
	})
	return wa, cfgPath
}

func TestWorkerAppBuildsAndDisplaysSnapshot(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:3b"}]}`))
	}))
	defer ollamaSrv.Close()

	wa, _ := newTestWorkerApp(t, ollamaSrv.URL)
	if err := wa.Runner().Start(t.Context()); err != nil {
		t.Fatalf("Runner.Start failed: %v", err)
	}
	wa.RefreshNow()

	if !strings.HasPrefix(wa.statusLbl.Text, "Running (") {
		t.Fatalf("expected Running status label, got %q", wa.statusLbl.Text)
	}
	if wa.gpuNameLbl.Text != "Test GPU" {
		t.Fatalf("expected GPU label Test GPU, got %q", wa.gpuNameLbl.Text)
	}
	if !strings.Contains(wa.ollamaStatusLbl.Text, "Connected (1 model(s))") {
		t.Fatalf("expected connected Ollama label, got %q", wa.ollamaStatusLbl.Text)
	}
	if len(wa.boundAddrsBox.Objects) == 0 {
		t.Fatal("expected populated bound address rows in boundAddrsBox")
	}
	if len(wa.modelsBox.Objects) == 0 {
		t.Fatal("expected populated model rows in modelsBox")
	}
}

func TestWorkerAppStartStopToggle(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	wa, _ := newTestWorkerApp(t, ollamaSrv.URL)
	if wa.Runner().Running() {
		t.Fatal("expected Runner stopped initially")
	}

	test.Tap(wa.startBtn)
	wa.bgWG.Wait()
	if !wa.Runner().Running() {
		t.Fatal("expected Runner running after tapping Start")
	}
	if wa.startBtn.Text != "Stop" {
		t.Fatalf("expected button text Stop, got %q", wa.startBtn.Text)
	}

	test.Tap(wa.startBtn)
	wa.bgWG.Wait()
	if wa.Runner().Running() {
		t.Fatal("expected Runner stopped after tapping Stop")
	}
	if wa.startBtn.Text != "Start" {
		t.Fatalf("expected button text Start, got %q", wa.startBtn.Text)
	}
}

func TestWorkerAppSaveConfigPersistsToTempPath(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	wa, cfgPath := newTestWorkerApp(t, ollamaSrv.URL)

	var autostartCalled atomic.Bool
	var autostartWant atomic.Bool
	wa.setAutostart = func(enabled bool, _ string, _ bool) error {
		autostartCalled.Store(true)
		autostartWant.Store(enabled)
		return nil
	}

	wa.nameEntry.SetText("lan-rig-01")
	wa.httpPortEntry.SetText("9770")
	wa.discPortEntry.SetText("0")
	wa.tokenEntry.SetText("tok-12345")
	wa.translateModelEntry.SetText("translategemma:4b")
	wa.loginChk.SetChecked(true)
	wa.autoOllamaChk.SetChecked(true)

	test.Tap(wa.saveBtn)
	wa.bgWG.Wait()

	loaded, err := worker.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if loaded.Name != "lan-rig-01" || loaded.Listen != ":9770" || loaded.Token != "tok-12345" || loaded.TranslateModel != "translategemma:4b" || !loaded.AutoStartOllama {
		t.Fatalf("saved config mismatch: %+v", loaded)
	}
	if !autostartCalled.Load() || !autostartWant.Load() {
		t.Fatalf("expected setAutostart(true) to be invoked (called=%v, want=%v)", autostartCalled.Load(), autostartWant.Load())
	}
}

func TestWorkerAppCloseInterceptHidesWhenMinimizeToTrayEnabled(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	wa, _ := newTestWorkerApp(t, ollamaSrv.URL)
	if err := wa.Runner().Start(t.Context()); err != nil {
		t.Fatalf("Runner.Start failed: %v", err)
	}
	wa.Window().Show()

	// Closing with MinimizeToTrayOnClose checked must keep worker running instead of shutting down.
	wa.minToTrayChk.SetChecked(true)
	wa.handleCloseIntercept()
	if !wa.Runner().Running() {
		t.Fatal("expected Runner to stay running when minimized to tray on close")
	}

	// Unchecking MinimizeToTrayOnClose causes close intercept to perform full Shutdown.
	wa.minToTrayChk.SetChecked(false)
	wa.handleCloseIntercept()
	if wa.Runner().Running() {
		t.Fatal("expected Runner to stop when closing without minimize-to-tray")
	}
}

func TestWorkerAppWarmOllamaDoesNotStickLabel(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"nomic-embed-text:latest"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	wa, _ := newTestWorkerApp(t, ollamaSrv.URL)
	wa.RefreshNow()
	if !strings.Contains(wa.ollamaStatusLbl.Text, "Connected (1 model(s))") {
		t.Fatalf("expected initial Connected label, got %q", wa.ollamaStatusLbl.Text)
	}

	test.Tap(wa.warmOllamaBtn)
	wa.bgWG.Wait()

	if wa.ollamaStatusLbl.Text == "Checking / warming Ollama..." {
		t.Fatal("expected ollamaStatusLbl not to stick on Checking / warming Ollama...")
	}
	if !strings.Contains(wa.ollamaStatusLbl.Text, "Connected (1 model(s))") {
		t.Fatalf("expected Connected label after warm check, got %q", wa.ollamaStatusLbl.Text)
	}
}

func TestWorkerAppMultiOllamaSaveAndStatus(t *testing.T) {
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"gemma4:12b"}]}`))
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"qwen3:8b"}]}`))
	}))
	defer srv2.Close()

	wa, cfgPath := newTestWorkerApp(t, srv1.URL)
	wa.ollamaURLEntry.SetText(srv1.URL + ", " + srv2.URL)
	wa.llmOllamaURLEntry.SetText(srv2.URL)

	test.Tap(wa.saveBtn)
	wa.bgWG.Wait()

	loaded, err := worker.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(loaded.OllamaURLs) != 2 || loaded.OllamaURL != srv1.URL {
		t.Fatalf("unexpected saved OllamaURLs=%v OllamaURL=%q", loaded.OllamaURLs, loaded.OllamaURL)
	}
	if len(loaded.LLMOllamaURLs) != 1 || loaded.LLMOllamaURLs[0] != srv2.URL {
		t.Fatalf("unexpected saved LLMOllamaURLs=%v", loaded.LLMOllamaURLs)
	}
	if !strings.Contains(wa.ollamaStatusLbl.Text, "Connected (2/2 instances, 2 model(s))") {
		t.Fatalf("unexpected multi-instance status label: %q", wa.ollamaStatusLbl.Text)
	}
}
