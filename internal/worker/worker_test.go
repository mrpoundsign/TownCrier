package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

func init() { testguard.Enable() }

type mockTTSBackend struct {
	closed atomic.Bool
}

func (m *mockTTSBackend) Synthesize(_, _ string, _ float32) ([]float32, int, error) {
	return []float32{0.1, 0.2}, 24000, nil
}
func (m *mockTTSBackend) SynthesizeStream(_ string, _ string, _ float32, onChunk func([]float32, int) bool) error {
	onChunk([]float32{0.1}, 24000)
	return nil
}
func (m *mockTTSBackend) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindTTS, ID: family, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (m *mockTTSBackend) InspectModels() []remote.ModelState {
	return []remote.ModelState{{Kind: remote.ModelKindTTS, ID: "supertonic", DisplayName: "Supertonic", Status: remote.ModelStatusReady, Loaded: true, Provider: "Mock"}}
}
func (m *mockTTSBackend) SyncBlends(_ []config.CustomVoiceBlend) error { return nil }
func (m *mockTTSBackend) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (m *mockTTSBackend) ApplyUpdates(_ context.Context, _ []string, _ remote.ProgressCallback) error {
	return nil
}
func (m *mockTTSBackend) Voices() []string         { return []string{"af_heart"} }
func (m *mockTTSBackend) NumSpeakers() int         { return 1 }
func (m *mockTTSBackend) LoadedFamilies() []string { return []string{"supertonic"} }
func (m *mockTTSBackend) Provider() string         { return "MockTTS" }
func (m *mockTTSBackend) Close() error             { m.closed.Store(true); return nil }

type mockSTTBackend struct{}

func (m *mockSTTBackend) Transcribe(_ context.Context, _ string, _ []float32, _ int, _ []string) (remote.STTTranscribeResponse, error) {
	return remote.STTTranscribeResponse{Text: "hello", Provider: "MockSTT"}, nil
}
func (m *mockSTTBackend) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindSTT, ID: family, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (m *mockSTTBackend) InspectModels() []remote.ModelState { return nil }
func (m *mockSTTBackend) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (m *mockSTTBackend) ApplyUpdates(_ context.Context, _ []string, _ remote.ProgressCallback) error {
	return nil
}
func (m *mockSTTBackend) Provider() string { return "MockSTT" }
func (m *mockSTTBackend) Close() error     { return nil }

type mockTranslateBackend struct{}

func (m *mockTranslateBackend) Translate(_ context.Context, req remote.TranslateRequest) (remote.TranslateResponse, error) {
	return remote.TranslateResponse{TranslatedText: req.Text, Provider: "MockTranslate"}, nil
}
func (m *mockTranslateBackend) EnsureModel(_ context.Context, model string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindTranslate, ID: model, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (m *mockTranslateBackend) InspectModels() []remote.ModelState { return nil }
func (m *mockTranslateBackend) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (m *mockTranslateBackend) ApplyUpdates(_ context.Context, _ []string, _ remote.ProgressCallback) error {
	return nil
}
func (m *mockTranslateBackend) Provider() string { return "MockTranslate" }
func (m *mockTranslateBackend) Close() error     { return nil }

func TestWorkerTranslateEnsureModelWaitsForOllamaAndWarmsVRAM(t *testing.T) {
	var tagsCalls atomic.Int32
	var warmSeen atomic.Bool
	var warmKeepAlive string
	var warmPrompt string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			if tagsCalls.Add(1) < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:3b"}]}`))
		case "/api/show":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"modelfile":"FROM qwen2.5:3b"}`))
		case "/api/generate":
			var body struct {
				Model     string `json:"model"`
				Prompt    string `json:"prompt"`
				Stream    bool   `json:"stream"`
				KeepAlive string `json:"keep_alive"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode /api/generate: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			warmPrompt = body.Prompt
			warmKeepAlive = body.KeepAlive
			warmSeen.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"done":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	back := NewTranslateBackend(srv.URL, t.Logf)
	back.waitPollInterval = 15 * time.Millisecond

	st, err := back.EnsureModel(t.Context(), "qwen2.5:3b", nil)
	if err != nil {
		t.Fatalf("EnsureModel failed: %v", err)
	}
	if st.ID != "qwen2.5:3b" || st.Status != "ready" {
		t.Fatalf("unexpected model state: %+v", st)
	}
	if tagsCalls.Load() < 3 {
		t.Fatalf("expected >= 3 /api/tags retries before readiness, got %d", tagsCalls.Load())
	}
	if !warmSeen.Load() {
		t.Fatal("expected EnsureModel to warm model via /api/generate")
	}
	if warmPrompt != "" || warmKeepAlive != "" {
		t.Fatalf("expected warm payload to omit keep_alive (honoring OLLAMA_KEEP_ALIVE), got prompt=%q keep_alive=%q", warmPrompt, warmKeepAlive)
	}
}

func TestConfigLoadSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "worker.json")

	// Missing file returns defaults without error.
	defLoaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig missing file error: %v", err)
	}
	if !defLoaded.AutoStartServer || !defLoaded.MinimizeToTrayOnClose || defLoaded.Threads <= 0 {
		t.Fatalf("unexpected defaults: %+v", defLoaded)
	}

	want := defLoaded
	want.Name = "studio-rig"
	want.Listen = ":9880"
	want.DiscoveryPort = 0
	want.UseGPU = false
	want.AutoStartOllama = true
	want.TranslateModel = "translategemma:4b"
	want.Token = "secret-token"
	want.ModelDir = filepath.Join(dir, "models")
	want.STTModelDir = filepath.Join(dir, "stt")

	if err := SaveConfig(cfgPath, want); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	got, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if got.Name != want.Name || got.Listen != want.Listen || got.UseGPU != want.UseGPU || !got.AutoStartOllama || got.TranslateModel != want.TranslateModel || got.Token != want.Token {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestRunnerStartStopAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:3b"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaSrv.Close()

	cfg := DefaultConfig()
	cfg.Listen = "127.0.0.1:0"
	cfg.DiscoveryPort = 0
	cfg.ModelDir = filepath.Join(dir, "tts")
	cfg.STTModelDir = filepath.Join(dir, "stt")
	cfg.OllamaURL = ollamaSrv.URL
	cfg.TranslateModel = "translategemma:4b"

	ring := NewLogRing(50)
	r := NewRunner(
		cfg,
		"0.5.0-test",
		WithBackends(&mockTTSBackend{}, &mockSTTBackend{}, &mockTranslateBackend{}),
		WithGPUProbe(func() *remote.GPUInfo {
			return &remote.GPUInfo{Name: "Mock RTX 4090", VRAMUsedMB: 1024, VRAMTotalMB: 24576}
		}),
		WithLogger(func(format string, args ...any) {
			ring.Append(format)
		}),
	)

	if err := r.Start(t.Context()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = r.Stop() }()

	if !r.Running() {
		t.Fatal("expected Runner to report Running=true after Start")
	}

	snap := r.Snapshot()
	if !snap.Running {
		t.Fatal("expected Snapshot.Running=true")
	}
	if snap.Info.GPU == nil || snap.Info.GPU.Name != "Mock RTX 4090" {
		t.Fatalf("unexpected GPU telemetry in snapshot: %+v", snap.Info.GPU)
	}
	if !snap.Ollama.Reachable || len(snap.Ollama.Models) != 1 || snap.Ollama.Models[0] != "qwen2.5:3b" {
		t.Fatalf("unexpected Ollama telemetry in snapshot: %+v", snap.Ollama)
	}
	if snap.Info.TranslateModel != "translategemma:4b" {
		t.Fatalf("expected Snapshot.Info.TranslateModel=translategemma:4b, got %q", snap.Info.TranslateModel)
	}

	// Verify live HTTP /v1/health endpoint responds.
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + r.ListenAddr() + "/v1/health")
	if err != nil {
		t.Fatalf("GET /v1/health failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on /v1/health, got %d", resp.StatusCode)
	}

	if err := r.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if r.Running() {
		t.Fatal("expected Runner to report Running=false after Stop")
	}
	if err := r.Stop(); err != nil {
		t.Fatalf("second Stop should be idempotent, got: %v", err)
	}
}

func TestRunnerPortInUseReturnsError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.DiscoveryPort = 0
	cfg.ModelDir = filepath.Join(dir, "tts")
	cfg.STTModelDir = filepath.Join(dir, "stt")

	r := NewRunner(
		cfg,
		"0.5.0-test",
		WithBackends(&mockTTSBackend{}, &mockSTTBackend{}, &mockTranslateBackend{}),
		WithGPUProbe(func() *remote.GPUInfo { return nil }),
	)
	if err := r.Start(t.Context()); err == nil {
		_ = r.Stop()
		t.Fatal("expected Start to fail when listen port is already bound")
	}
	if r.Running() {
		t.Fatal("expected Running=false after failed Start")
	}
	if r.LastError() == "" {
		t.Fatal("expected LastError to be populated after failed Start")
	}
}

func TestLogRingBoundsAndConcurrency(t *testing.T) {
	ring := NewLogRing(5)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				_, _ = ring.Write([]byte("worker line " + string(rune('A'+id)) + " " + string(rune('0'+(i%10))) + "\n"))
			}
		}(g)
	}
	wg.Wait()

	lines := ring.Lines()
	if len(lines) != 5 {
		t.Fatalf("expected LogRing capped at 5 lines, got %d", len(lines))
	}
	ring.Clear()
	if got := ring.Text(); got != "" {
		t.Fatalf("expected empty text after Clear, got %q", got)
	}
}

func TestCheckOllamaReachableAndUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"llama3.2:3b"},{"name":"aya-expanse:8b"}]}`))
	}))
	st := CheckOllama(t.Context(), srv.URL)
	if !st.Reachable || len(st.Models) != 2 || st.Models[0] != "aya-expanse:8b" {
		t.Fatalf("unexpected reachable OllamaStatus: %+v", st)
	}
	deadURL := srv.URL
	srv.Close()

	dead := CheckOllama(t.Context(), deadURL)
	if dead.Reachable || dead.Error == "" {
		t.Fatalf("expected unreachable OllamaStatus with Error, got %+v", dead)
	}
}

func TestBoundAddressClassificationAndSort(t *testing.T) {
	raw := []struct {
		iface string
		ip    string
	}{
		{"vEthernet (WSL (Hyper-V firewall))", "172.22.208.1"},
		{"Tailscale", "100.101.1.85"},
		{"Wi-Fi", "192.168.86.95"},
		{"Ethernet", "10.0.0.42"},
	}

	cands := make([]boundCandidate, 0, len(raw))
	for _, r := range raw {
		cand, ok := classifyBoundAddress(r.iface, net.ParseIP(r.ip), "8770")
		if !ok {
			t.Fatalf("expected valid candidate for %s (%s)", r.iface, r.ip)
		}
		cands = append(cands, cand)
	}

	sorted := sortBoundCandidates(cands)
	if len(sorted) != 4 {
		t.Fatalf("expected 4 sorted addresses, got %d", len(sorted))
	}
	if sorted[0].Interface != "Ethernet" || sorted[0].Virtual {
		t.Fatalf("expected physical Ethernet first, got %+v", sorted[0])
	}
	if sorted[1].Interface != "Wi-Fi" || sorted[1].Virtual {
		t.Fatalf("expected physical Wi-Fi second, got %+v", sorted[1])
	}
	if !sorted[2].Virtual || !sorted[3].Virtual {
		t.Fatalf("expected virtual/VPN adapters last, got %+v", sorted[2:])
	}
}

func TestSTTBackendInspectModelsOnDiskReportsReadyNotLoading(t *testing.T) {
	dir := t.TempDir()
	// Simulate an on-disk GGML Whisper Base file + Silero VAD without loading an engine.
	if err := os.WriteFile(stt.VadModelPath(dir), []byte("vad"), 0o600); err != nil {
		t.Fatal(err)
	}
	ggmlPath, err := stt.GGMLModelPath(dir, stt.ModelWhisperBase)
	if err != nil {
		t.Fatalf("GGMLModelPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(ggmlPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ggmlPath, []byte("ggml"), 0o600); err != nil {
		t.Fatal(err)
	}

	back := NewSTTBackend(dir, 2, false, "")
	models := back.InspectModels()
	if len(models) != 1 {
		t.Fatalf("expected 1 installed STT model, got %d (%+v)", len(models), models)
	}
	m := models[0]
	if m.Status != remote.ModelStatusReady || m.Loaded {
		t.Fatalf("expected idle on-disk STT model status=ready, loaded=false, got %+v", m)
	}
	if m.Provider != "On disk (loads on demand)" {
		t.Fatalf("unexpected idle STT provider label: %q", m.Provider)
	}
}

func TestTranslateBackendForwardsPromptConfig(t *testing.T) {
	var seenBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen3:8b"}]}`))
		case "/v1/chat/completions":
			_ = json.NewDecoder(r.Body).Decode(&seenBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OUT: Hello!"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tb := NewTranslateBackend(srv.URL, nil)
	tb.SetDefaultModel("qwen3:8b")
	temp := 0.15
	tb.SetPromptConfig(&translate.OllamaPromptConfig{
		SystemPrompt:    "Worker custom prompt for {{target_lang}}",
		Temperature:     &temp,
		ReasoningEffort: "low",
	})

	resp, err := tb.Translate(t.Context(), remote.TranslateRequest{
		Text:       "Hola amigos como estan",
		SourceLang: "es",
		TargetLang: "en",
	})
	if err != nil {
		t.Fatalf("Translate failed: %v", err)
	}
	if resp.TranslatedText != "Hello!" {
		t.Fatalf("unexpected TranslatedText: %+v", resp)
	}
	if seenBody["reasoning_effort"] != "low" || seenBody["temperature"] != 0.15 {
		t.Fatalf("expected custom prompt params forwarded, got %#v", seenBody)
	}
	msgs, _ := seenBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(msgs))
	}
	sysMsg, _ := msgs[0].(map[string]any)
	if sysMsg["content"] != "Worker custom prompt for en" {
		t.Fatalf("unexpected system prompt: %#v", sysMsg["content"])
	}
}

func TestRunnerStartFailsCleanlyOnMissingTranslatePromptFile(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.Listen = "127.0.0.1:0"
	cfg.DiscoveryPort = 0
	cfg.ModelDir = filepath.Join(dir, "tts")
	cfg.STTModelDir = filepath.Join(dir, "stt")
	cfg.UseGPU = false
	cfg.TranslatePromptFile = filepath.Join(dir, "missing-prompt.json")

	runner := NewRunner(cfg, "test")
	if err := runner.Start(t.Context()); err == nil {
		_ = runner.Stop()
		t.Fatal("expected Runner.Start to fail when TranslatePromptFile does not exist")
	}
}

func TestTranslateBackendChatAndThinkFallback(t *testing.T) {
	var seenThink []bool
	var seenModels []string
	var seenKeepAlive bool
	var seenNumCtx bool
	var seenFormatType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"gemma4:12b"}]}`))
		case "/api/chat":
			var raw map[string]any
			if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
				t.Fatalf("decode /api/chat: %v", err)
			}
			if _, ok := raw["keep_alive"]; ok {
				seenKeepAlive = true
			}
			if m, ok := raw["model"].(string); ok {
				seenModels = append(seenModels, m)
			}
			thinkVal, _ := raw["think"].(bool)
			seenThink = append(seenThink, thinkVal)
			if opts, ok := raw["options"].(map[string]any); ok {
				if _, hasCtx := opts["num_ctx"]; hasCtx {
					seenNumCtx = true
				}
			}
			if fmtMap, ok := raw["format"].(map[string]any); ok {
				if tp, ok := fmtMap["type"].(string); ok {
					seenFormatType = tp
				}
			}
			if thinkVal {
				_, _ = w.Write([]byte(`{"message":{"content":"","thinking":"loop"},"done_reason":"length","prompt_eval_count":50,"eval_count":100}`))
				return
			}
			_, _ = w.Write([]byte(`{"message":{"content":"{\"ok\":true}"},"done_reason":"stop","prompt_eval_count":50,"eval_count":8}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tb := NewTranslateBackend(srv.URL, t.Logf)
	tb.SetDefaultModel("gemma4:12b")

	res, err := tb.Chat(context.Background(), remote.LLMChatRequest{
		Messages:     []remote.LLMChatMessage{{Role: "user", Content: "summarize"}},
		NumCtx:       16384,
		Think:        true,
		FormatSchema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`),
	})
	if err != nil {
		t.Fatalf("TranslateBackend.Chat: %v", err)
	}
	if res.Content != `{"ok":true}` || res.Model != "gemma4:12b" {
		t.Fatalf("unexpected Chat response: %+v", res)
	}
	if len(seenThink) != 2 || !seenThink[0] || seenThink[1] {
		t.Fatalf("expected [true, false] think fallback sequence, got %v", seenThink)
	}
	if len(seenModels) != 2 || seenModels[0] != "gemma4:12b" || seenModels[1] != "gemma4:12b" {
		t.Fatalf("expected Ollama calls pinned to gemma4:12b, got %v", seenModels)
	}
	if seenKeepAlive {
		t.Fatal("expected /api/chat payload to omit keep_alive so OLLAMA_KEEP_ALIVE is honored")
	}
	if seenNumCtx {
		t.Fatal("expected /api/chat payload to omit options.num_ctx so OLLAMA_CONTEXT_LENGTH is honored")
	}
	if seenFormatType != "object" {
		t.Fatalf("expected JSON schema format object, got %q", seenFormatType)
	}
}

func TestConfigEffectiveTTSUseGPUAndSTTModelEnv(t *testing.T) {
	t.Setenv("TOWNCRIER_TTS_GPU", "")
	t.Setenv("TOWNCRIER_STT_MODEL", "small")
	cfg := DefaultConfig()
	if cfg.STTModel != "whisper_small" {
		t.Fatalf("expected TOWNCRIER_STT_MODEL=small normalized to whisper_small, got %q", cfg.STTModel)
	}
	if !cfg.UseGPU || !cfg.EffectiveTTSUseGPU() {
		t.Fatalf("expected EffectiveTTSUseGPU to inherit UseGPU=true when TTSUseGPU is nil")
	}

	ttsCPU := false
	cfg.TTSUseGPU = &ttsCPU
	if cfg.EffectiveTTSUseGPU() {
		t.Fatal("expected EffectiveTTSUseGPU=false when explicitly disabled")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "worker.json")
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.STTModel != "whisper_small" {
		t.Fatalf("expected persisted STTModel=whisper_small, got %q", loaded.STTModel)
	}
	if loaded.TTSUseGPU == nil || *loaded.TTSUseGPU {
		t.Fatalf("expected persisted TTSUseGPU=false, got %v", loaded.TTSUseGPU)
	}

	bFalse := &TTSBackend{useGPU: false}
	if bFalse.effectiveUseGPU() {
		t.Fatal("expected TTSBackend.effectiveUseGPU()=false when useGPU=false")
	}
	bTrue := &TTSBackend{useGPU: true}
	if !bTrue.effectiveUseGPU() {
		t.Fatal("expected TTSBackend.effectiveUseGPU()=true when useGPU=true")
	}

	t.Setenv("TOWNCRIER_TRANSLATE_MODEL", "gemma4:12b")
	t.Setenv("TOWNCRIER_TTS_GPU", "false")
	envCfg := DefaultConfig()
	if envCfg.TranslateModel != "gemma4:12b" {
		t.Fatalf("expected TOWNCRIER_TRANSLATE_MODEL=gemma4:12b, got %q", envCfg.TranslateModel)
	}
	if !envCfg.UseGPU || envCfg.EffectiveTTSUseGPU() {
		t.Fatalf("expected UseGPU=true and EffectiveTTSUseGPU=false from TOWNCRIER_TTS_GPU=false, got UseGPU=%v EffectiveTTSUseGPU=%v", envCfg.UseGPU, envCfg.EffectiveTTSUseGPU())
	}
}

func TestConfigMultiOllamaPoolAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "worker.json")

	cfg := DefaultConfig()
	cfg.ModelDir = filepath.Join(dir, "tts")
	cfg.STTModelDir = filepath.Join(dir, "stt")
	cfg.OllamaURL = "http://192.168.86.125:11434"
	cfg.OllamaURLs = []string{"http://192.168.86.125:11434/", "http://192.168.86.15:11434"}
	cfg.LLMOllamaURLs = []string{"http://192.168.86.20:11434"}

	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	got, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !slices.Equal(got.EffectiveOllamaURLs(), []string{"http://192.168.86.125:11434", "http://192.168.86.15:11434"}) {
		t.Fatalf("unexpected EffectiveOllamaURLs: %v", got.EffectiveOllamaURLs())
	}
	if !slices.Equal(got.EffectiveLLMOllamaURLs(), []string{"http://192.168.86.20:11434"}) {
		t.Fatalf("unexpected EffectiveLLMOllamaURLs: %v", got.EffectiveLLMOllamaURLs())
	}
}

func TestTranslateBackendPoolModelAffinityAndLoadBalance(t *testing.T) {
	var hits1, hits2 atomic.Int32
	var fail1 atomic.Bool
	entered1 := make(chan struct{}, 4)
	release1 := make(chan struct{})

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"gemma4:12b"},{"name":"shared:latest"}]}`))
		case "/v1/chat/completions":
			hits1.Add(1)
			if fail1.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("boom"))
				return
			}
			select {
			case entered1 <- struct{}{}:
			default:
			}
			<-release1
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"LANG: es\nOUT: from-1"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen3:8b"},{"name":"shared:latest"}]}`))
		case "/v1/chat/completions":
			hits2.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"LANG: es\nOUT: from-2"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv2.Close()

	tb := NewTranslateBackendPool([]string{srv1.URL, srv2.URL}, t.Logf)

	// 1. Model affinity: qwen3:8b only lives on srv2, so it routes to srv2 directly.
	res, err := tb.Translate(t.Context(), remote.TranslateRequest{
		Text:           "hola",
		TargetLang:     "en",
		Model:          "qwen3:8b",
		ForceTranslate: true,
	})
	if err != nil {
		t.Fatalf("Translate model-affinity failed: %v", err)
	}
	if !strings.Contains(res.TranslatedText, "from-2") || hits2.Load() != 1 {
		t.Fatalf("expected routing to srv2 for qwen3:8b, got %+v (hits1=%d hits2=%d)", res, hits1.Load(), hits2.Load())
	}

	// 2. Least-in-flight: while srv1 is busy with "shared", a second concurrent "shared" call goes to srv2.
	done1 := make(chan error, 1)
	go func() {
		_, tErr := tb.Translate(t.Context(), remote.TranslateRequest{
			Text:           "uno",
			TargetLang:     "en",
			Model:          "shared",
			ForceTranslate: true,
		})
		done1 <- tErr
	}()
	select {
	case <-entered1:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for srv1 to start in-flight request")
	}

	res2, err := tb.Translate(t.Context(), remote.TranslateRequest{
		Text:           "dos",
		TargetLang:     "en",
		Model:          "shared",
		ForceTranslate: true,
	})
	if err != nil {
		t.Fatalf("concurrent Translate failed: %v", err)
	}
	if !strings.Contains(res2.TranslatedText, "from-2") || hits2.Load() != 2 {
		t.Fatalf("expected least-in-flight call to route to srv2, got %+v (hits2=%d)", res2, hits2.Load())
	}
	close(release1)
	if err := <-done1; err != nil {
		t.Fatalf("first Translate failed: %v", err)
	}

	// 3. Direct error (no automatic model failover): if srv1 returns HTTP 500, call fails without routing to srv2.
	fail1.Store(true)
	hits2Before := hits2.Load()
	_, err = tb.Translate(t.Context(), remote.TranslateRequest{
		Text:           "tres",
		TargetLang:     "en",
		Model:          "shared",
		ForceTranslate: true,
	})
	if err == nil {
		t.Fatal("expected Translate error when selected srv1 fails without failover")
	}
	if hits2.Load() != hits2Before {
		t.Fatalf("expected no failover hit to srv2 (hits2 before=%d, after=%d)", hits2Before, hits2.Load())
	}
}

func TestCheckOllamaPoolAndRunnerDedicatedLLM(t *testing.T) {
	var trHits, llmHits atomic.Int32
	var llmSeenModel atomic.Value
	trSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"gemma4:12b"}]}`))
		case "/v1/chat/completions":
			trHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"LANG: es\nOUT: Hello"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer trSrv.Close()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen3:8b"}]}`))
		case "/api/chat":
			llmHits.Add(1)
			var reqBody struct {
				Model string `json:"model"`
			}
			if decErr := json.NewDecoder(r.Body).Decode(&reqBody); decErr == nil {
				llmSeenModel.Store(reqBody.Model)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"message":{"content":"llm ok"},"done_reason":"stop","prompt_eval_count":10,"eval_count":2}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	st := CheckOllamaPool(t.Context(), []string{trSrv.URL, llmSrv.URL})
	if !st.Reachable || len(st.Instances) != 2 || !slices.Equal(st.Models, []string{"gemma4:12b", "qwen3:8b"}) {
		t.Fatalf("unexpected CheckOllamaPool status: %+v", st)
	}

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.Listen = "127.0.0.1:0"
	cfg.DiscoveryPort = 0
	cfg.UseGPU = false
	cfg.ModelDir = filepath.Join(dir, "tts")
	cfg.STTModelDir = filepath.Join(dir, "stt")
	cfg.OllamaURLs = []string{trSrv.URL}
	cfg.LLMOllamaURLs = []string{llmSrv.URL}
	cfg.TranslateModel = "gemma4:12b"

	r := NewRunner(cfg, "test", WithGPUProbe(func() *remote.GPUInfo { return nil }))
	if err := r.Start(t.Context()); err != nil {
		t.Fatalf("Runner.Start: %v", err)
	}
	defer func() { _ = r.Stop() }()

	cli, err := remote.NewClient("http://"+r.ListenAddr(), "")
	if err != nil {
		t.Fatalf("remote.NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	resp, err := cli.DoStreamRequest(
		t.Context(),
		http.MethodPost,
		"/v1/translate",
		strings.NewReader(`{"text":"hola","target_lang":"en","force_translate":true}`),
		"application/json",
		nil,
	)
	if err != nil {
		t.Fatalf("Translate request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 from /v1/translate, got %d", resp.StatusCode)
	}
	// Send a legacy JSON payload with client "model" override; server must ignore it and use cfg.TranslateModel (gemma4:12b).
	llmResp, err := cli.DoStreamRequest(
		t.Context(),
		http.MethodPost,
		"/v1/llm/chat",
		strings.NewReader(`{"model":"qwen3:8b","messages":[{"role":"user","content":"hi"}]}`),
		"application/json",
		nil,
	)
	if err != nil {
		t.Fatalf("LLMChat request: %v", err)
	}
	var res remote.LLMChatResponse
	decErr := json.NewDecoder(llmResp.Body).Decode(&res)
	_ = llmResp.Body.Close()
	if llmResp.StatusCode != http.StatusOK || decErr != nil {
		t.Fatalf("LLMChat HTTP=%d decErr=%v", llmResp.StatusCode, decErr)
	}
	if res.Content != "llm ok" || trHits.Load() != 1 || llmHits.Load() != 1 {
		t.Fatalf("expected split routing (trHits=%d llmHits=%d), got %+v", trHits.Load(), llmHits.Load(), res)
	}
	if gotModel, _ := llmSeenModel.Load().(string); gotModel != "gemma4:12b" {
		t.Fatalf("expected dedicated LLM pool to pin server TranslateModel gemma4:12b regardless of client model, got %q", gotModel)
	}
}

func TestTranslateBackendCheckUpdatesReturnsConfiguredModelOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_, _ = w.Write([]byte(`{"models":[{"name":"gemma4:12b"},{"name":"qwen3:8b"},{"name":"gemma3:4b"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tb := NewTranslateBackend(srv.URL, nil)
	tb.SetDefaultModel("gemma4:12b")
	tb.InspectModels()

	updates, err := tb.CheckUpdates(t.Context())
	if err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	if len(updates) != 1 || updates[0].ID != "gemma4:12b" {
		t.Fatalf("expected only configured gemma4:12b update entry, got %+v", updates)
	}
}

type splitFamilyMockTTS struct {
	family      string
	displayName string
	provider    string
	voices      []string
	samples     []float32
	updates     []remote.ModelUpdateInfo
	synthCalls  atomic.Int32
	streamCalls atomic.Int32
}

func (m *splitFamilyMockTTS) Synthesize(_, _ string, _ float32) ([]float32, int, error) {
	m.synthCalls.Add(1)
	return slices.Clone(m.samples), 24000, nil
}

func (m *splitFamilyMockTTS) SynthesizeStream(_ string, _ string, _ float32, onChunk func([]float32, int) bool) error {
	m.streamCalls.Add(1)
	onChunk(slices.Clone(m.samples), 24000)
	return nil
}

func (m *splitFamilyMockTTS) EnsureModel(_ context.Context, family string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{
		Kind:        remote.ModelKindTTS,
		ID:          family,
		DisplayName: m.displayName,
		Status:      remote.ModelStatusReady,
		ProgressPct: 100,
		Loaded:      true,
		Provider:    m.provider,
	}, nil
}

func (m *splitFamilyMockTTS) InspectModels() []remote.ModelState {
	return []remote.ModelState{{
		Kind:        remote.ModelKindTTS,
		ID:          m.family,
		DisplayName: m.displayName,
		Status:      remote.ModelStatusReady,
		ProgressPct: 100,
		Loaded:      true,
		Provider:    m.provider,
	}}
}

func (m *splitFamilyMockTTS) SyncBlends(_ []config.CustomVoiceBlend) error { return nil }

func (m *splitFamilyMockTTS) CheckUpdates(_ context.Context) ([]remote.ModelUpdateInfo, error) {
	return slices.Clone(m.updates), nil
}

func (m *splitFamilyMockTTS) ApplyUpdates(_ context.Context, _ []string, _ remote.ProgressCallback) error {
	return nil
}

func (m *splitFamilyMockTTS) Voices() []string         { return slices.Clone(m.voices) }
func (m *splitFamilyMockTTS) NumSpeakers() int         { return len(m.voices) }
func (m *splitFamilyMockTTS) LoadedFamilies() []string { return []string{m.family} }
func (m *splitFamilyMockTTS) Provider() string         { return m.provider }
func (m *splitFamilyMockTTS) Close() error             { return nil }

func TestCompositeTTSBackendRoutingAndPeerOnlyRunner(t *testing.T) {
	peerTTS := &splitFamilyMockTTS{
		family:      "supertonic",
		displayName: "Supertonic INT8",
		provider:    "Supertonic INT8:cpu",
		voices:      []string{"supertonic:f1", "supertonic:m1"},
		samples:     []float32{0.75, -0.75},
		updates: []remote.ModelUpdateInfo{
			{ID: "supertonic", DisplayName: "Supertonic INT8", UpdateAvailable: true, Reason: "peer digest"},
			{ID: "piper", DisplayName: "Piper VITS", UpdateAvailable: true, Reason: "filtered"},
		},
	}
	peerDir := t.TempDir()
	peerCfg := DefaultConfig()
	peerCfg.Listen = "127.0.0.1:0"
	peerCfg.DiscoveryPort = 0
	peerCfg.PeerOnly = true
	peerCfg.Name = "dev-tts-cpu"
	peerCfg.ModelDir = filepath.Join(peerDir, "tts")
	peerCfg.STTModelDir = filepath.Join(peerDir, "stt")
	peerCfg.TTSModels = []string{"supertonic"}
	peerCfg.DisableSTT = true
	peerCfg.DisableTranslate = true

	peerRunner := NewRunner(
		peerCfg,
		"test",
		WithBackends(peerTTS, &mockSTTBackend{}, &mockTranslateBackend{}),
		WithGPUProbe(func() *remote.GPUInfo { return nil }),
	)
	if err := peerRunner.Start(t.Context()); err != nil {
		t.Fatalf("peerRunner.Start: %v", err)
	}
	defer func() { _ = peerRunner.Stop() }()

	peerURL := "http://" + peerRunner.ListenAddr()
	peerCli, err := remote.NewClient(peerURL, "")
	if err != nil {
		t.Fatalf("peer NewClient: %v", err)
	}
	defer func() { _ = peerCli.Close() }()

	peerInfo := peerCli.Info()
	if !peerInfo.Capabilities.TTS || peerInfo.Capabilities.STT || peerInfo.Capabilities.Translate || peerInfo.Capabilities.LLM {
		t.Fatalf("expected peer capabilities TTS-only, got %+v", peerInfo.Capabilities)
	}
	if !slices.Equal(peerInfo.AllowedTTSModels, []string{"supertonic"}) {
		t.Fatalf("expected peer AllowedTTSModels=[supertonic], got %v", peerInfo.AllowedTTSModels)
	}

	primaryTTS := &splitFamilyMockTTS{
		family:      "kokoro",
		displayName: "Kokoro-82M",
		provider:    "Kokoro-82M:cuda",
		voices:      []string{"af_heart"},
		samples:     []float32{0.25, -0.25},
		updates: []remote.ModelUpdateInfo{
			{ID: "kokoro", DisplayName: "Kokoro-82M", UpdateAvailable: false},
			{ID: "piper", DisplayName: "Piper VITS", UpdateAvailable: true, Reason: "filtered"},
		},
	}
	primaryDir := t.TempDir()
	primaryCfg := DefaultConfig()
	primaryCfg.Listen = "127.0.0.1:0"
	primaryCfg.DiscoveryPort = 0
	primaryCfg.Name = "pamphlet-voice"
	primaryCfg.ModelDir = filepath.Join(primaryDir, "tts")
	primaryCfg.STTModelDir = filepath.Join(primaryDir, "stt")
	primaryCfg.TTSModels = []string{"kokoro"}
	primaryCfg.TTSPeerURLs = []string{peerURL}
	primaryCfg.STTModel = "whisper_turbo"
	primaryCfg.TranslateModel = "gemma4:12b"

	primaryRunner := NewRunner(
		primaryCfg,
		"test",
		WithBackends(primaryTTS, &mockSTTBackend{}, &mockTranslateBackend{}),
		WithGPUProbe(func() *remote.GPUInfo { return nil }),
	)
	if err := primaryRunner.Start(t.Context()); err != nil {
		t.Fatalf("primaryRunner.Start: %v", err)
	}
	defer func() { _ = primaryRunner.Stop() }()

	primaryURL := "http://" + primaryRunner.ListenAddr()
	primaryCli, err := remote.NewClient(primaryURL, "")
	if err != nil {
		t.Fatalf("primary NewClient: %v", err)
	}
	defer func() { _ = primaryCli.Close() }()

	info := primaryCli.Info()
	if !slices.Equal(info.AllowedTTSModels, []string{"kokoro", "supertonic"}) {
		t.Fatalf("expected combined AllowedTTSModels=[kokoro supertonic], got %v", info.AllowedTTSModels)
	}
	if _, ok := info.Models["tts:kokoro"]; !ok {
		t.Fatalf("expected tts:kokoro in primary Info.Models, got %+v", info.Models)
	}
	if supSt, ok := info.Models["tts:supertonic"]; !ok || !strings.Contains(supSt.Provider, "peer:") {
		t.Fatalf("expected tts:supertonic peer entry in primary Info.Models, got %+v", info.Models["tts:supertonic"])
	}
	if !slices.Contains(info.Voices, "af_heart") || !slices.Contains(info.Voices, "supertonic:f1") {
		t.Fatalf("expected combined voices from primary + peer, got %v", info.Voices)
	}

	// Non-streaming synthesis: af_heart -> local primary, supertonic:f1 -> peer.
	synthOnce := func(voiceID string, stream bool) (int, []float32) {
		body := `{"text":"hello","voice_id":"` + voiceID + `","speed":1.0,"stream":`
		if stream {
			body += "true}"
		} else {
			body += "false}"
		}
		resp, reqErr := primaryCli.DoStreamRequest(t.Context(), http.MethodPost, "/v1/tts/synthesize", strings.NewReader(body), "application/json", nil)
		if reqErr != nil {
			t.Fatalf("DoStreamRequest(%s): %v", voiceID, reqErr)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			if stream || voiceID != "piper:default" {
				t.Logf("non-200 for %s: %s", voiceID, string(raw))
			}
			return resp.StatusCode, nil
		}
		samples, _, fErr := remote.ReadPCMFrame(resp.Body)
		if fErr != nil && !errors.Is(fErr, io.EOF) {
			t.Fatalf("ReadPCMFrame(%s): %v", voiceID, fErr)
		}
		return resp.StatusCode, samples
	}

	code, samples := synthOnce("af_heart", false)
	if code != http.StatusOK || len(samples) != 2 || samples[0] != 0.25 {
		t.Fatalf("expected local kokoro synthesis, got code=%d samples=%v", code, samples)
	}
	if primaryTTS.synthCalls.Load() != 1 || peerTTS.synthCalls.Load() != 0 {
		t.Fatalf("expected af_heart routed locally only: primary=%d peer=%d", primaryTTS.synthCalls.Load(), peerTTS.synthCalls.Load())
	}

	code, samples = synthOnce("supertonic:f1", false)
	if code != http.StatusOK || len(samples) != 2 || samples[0] != 0.75 {
		t.Fatalf("expected peer supertonic synthesis, got code=%d samples=%v", code, samples)
	}
	if primaryTTS.synthCalls.Load() != 1 || peerTTS.synthCalls.Load() != 1 {
		t.Fatalf("expected supertonic:f1 routed to peer: primary=%d peer=%d", primaryTTS.synthCalls.Load(), peerTTS.synthCalls.Load())
	}

	code, samples = synthOnce("supertonic:f1", true)
	if code != http.StatusOK || len(samples) != 2 || samples[0] != 0.75 || peerTTS.streamCalls.Load() != 1 {
		t.Fatalf("expected streamed peer synthesis, got code=%d samples=%v streamCalls=%d", code, samples, peerTTS.streamCalls.Load())
	}

	// Disallowed family (piper) returns HTTP 400.
	if disCode, _ := synthOnce("piper:default", false); disCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for disallowed piper:default, got %d", disCode)
	}

	// CheckUpdates aggregates local + peer updates and still filters out disallowed piper.
	updInfo, err := primaryCli.CheckUpdates(t.Context())
	if err != nil {
		t.Fatalf("primaryCli.CheckUpdates: %v", err)
	}
	if _, forbidden := updInfo.Models["tts:piper"]; forbidden {
		t.Fatalf("expected disallowed tts:piper filtered out after CheckUpdates, got %+v", updInfo.Models)
	}
	if supSt, ok := updInfo.Models["tts:supertonic"]; !ok || !supSt.UpdateAvailable {
		t.Fatalf("expected peer tts:supertonic UpdateAvailable propagated, got %+v", supSt)
	}
}

func TestSTTBackendTranscribeWithPromptForwardsSidecarPrompt(t *testing.T) {
	var seenPrompt atomic.Value
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		seenPrompt.Store(r.FormValue("prompt"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"Hello TownCrier!","language":"en"}`))
	}))
	defer sidecar.Close()

	back := NewSTTBackend(t.TempDir(), 2, false, sidecar.URL)
	defer func() { _ = back.Close() }()

	res, err := back.TranscribeWithPrompt(t.Context(), stt.ModelWhisperTurbo, []float32{0.1, -0.1, 0.2, -0.2}, 16000, []string{"en"}, "MrPoundsign, TownCrier.")
	if err != nil {
		t.Fatalf("TranscribeWithPrompt: %v", err)
	}
	if res.Text != "Hello TownCrier!" {
		t.Fatalf("unexpected STT text: %+v", res)
	}
	if got, _ := seenPrompt.Load().(string); got != "MrPoundsign, TownCrier." {
		t.Fatalf("expected sidecar to receive prompt %q, got %q", "MrPoundsign, TownCrier.", got)
	}
}

func TestCompositeTTSBackendInspectModelsPrefersReadyPeer(t *testing.T) {
	notReadySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" && r.URL.Path != "/v1/info" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(remote.InfoResponse{
			State:            remote.StateReady,
			Capabilities:     remote.Capabilities{TTS: true},
			AllowedTTSModels: []string{"supertonic"},
			Models: map[string]remote.ModelState{
				"tts:supertonic": {
					Kind:   remote.ModelKindTTS,
					ID:     "supertonic",
					Status: remote.ModelStatusNotInstalled,
				},
			},
		})
	}))
	defer notReadySrv.Close()

	readySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" && r.URL.Path != "/v1/info" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(remote.InfoResponse{
			State:            remote.StateReady,
			Capabilities:     remote.Capabilities{TTS: true},
			AllowedTTSModels: []string{"supertonic"},
			Models: map[string]remote.ModelState{
				"tts:supertonic": {
					Kind:        remote.ModelKindTTS,
					ID:          "supertonic",
					DisplayName: "Supertonic From Ready Peer",
					Status:      remote.ModelStatusReady,
					Loaded:      true,
					Provider:    "CPU",
				},
			},
		})
	}))
	defer readySrv.Close()

	localKokoro := &splitFamilyMockTTS{
		family:      "kokoro",
		displayName: "Kokoro-82M",
		provider:    "CUDA",
		voices:      []string{"af_heart"},
	}
	comp := NewCompositeTTSBackend(localKokoro, []string{"kokoro"}, []string{notReadySrv.URL, readySrv.URL}, "", false, 0, 0, t.Logf)
	defer func() { _ = comp.Close() }()

	var sup *remote.ModelState
	for _, m := range comp.InspectModels() {
		if m.ID == "supertonic" {
			cp := m
			sup = &cp
			break
		}
	}
	if sup == nil {
		t.Fatal("expected supertonic in InspectModels")
	}
	if sup.Status != remote.ModelStatusReady || !sup.Loaded || sup.DisplayName != "Supertonic From Ready Peer" {
		t.Fatalf("expected ready peer preferred over not_installed peer, got %+v", *sup)
	}
}

func TestLoadConfigLegacyOllamaURLOverridesEnvURLs(t *testing.T) {
	t.Setenv("TOWNCRIER_OLLAMA_URLS", "http://env1:11434,http://env2:11434")

	cfgPath := filepath.Join(t.TempDir(), "worker.json")
	if err := os.WriteFile(cfgPath, []byte(`{"ollama_url":"http://legacy-json:11434"}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.EffectiveOllamaURLs(); !slices.Equal(got, []string{"http://legacy-json:11434"}) {
		t.Fatalf("expected legacy JSON ollama_url to override TOWNCRIER_OLLAMA_URLS, got %v", got)
	}
}

func TestTranslateBackendPullModelOnRequiresSuccess(t *testing.T) {
	var sendSuccess atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[]}`))
		case "/api/pull":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte("{\"status\":\"pulling manifest\"}\n"))
			_, _ = w.Write([]byte("{\"status\":\"downloading\",\"total\":100,\"completed\":50}\n"))
			if sendSuccess.Load() {
				_, _ = w.Write([]byte("{\"status\":\"success\"}\n"))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tb := NewTranslateBackend(srv.URL, t.Logf)

	if err := tb.pullModelOn(t.Context(), srv.URL, "gemma4:12b", nil); err == nil {
		t.Fatal("expected error when HTTP 200 /api/pull stream ends before status=success")
	}

	sendSuccess.Store(true)
	if err := tb.pullModelOn(t.Context(), srv.URL, "gemma4:12b", nil); err != nil {
		t.Fatalf("expected pullModelOn to succeed when status=success is emitted, got %v", err)
	}
}

func TestAppendMultilingualKokoroVoices(t *testing.T) {
	base := []string{"af", "am_adam", "kokoro_intl:ef_dora"}

	// Multilingual Kokoro (>= 53 speakers) appends missing kokoro_intl IDs without duplicates.
	got54 := appendMultilingualKokoroVoices(base, 54)
	if !slices.Contains(got54, "kokoro_intl:pm_alex") {
		t.Fatalf("expected kokoro_intl:pm_alex to be appended for 54-speaker Kokoro")
	}
	if count := func() int {
		n := 0
		for _, v := range got54 {
			if v == "kokoro_intl:ef_dora" {
				n++
			}
		}
		return n
	}(); count != 1 {
		t.Fatalf("expected kokoro_intl:ef_dora once without duplicates, got %d", count)
	}

	// Legacy v0.19 (11 speakers) leaves the voice list unchanged.
	got11 := appendMultilingualKokoroVoices([]string{"af", "am_adam"}, 11)
	if slices.Contains(got11, "kokoro_intl:pm_alex") {
		t.Fatalf("did not expect kokoro_intl:pm_alex for 11-speaker Kokoro, got %v", got11)
	}
}
