package worker

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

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
		Model:        "untrusted-client-model:70b",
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
