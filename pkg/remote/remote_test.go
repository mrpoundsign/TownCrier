package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type mockTTSBackend struct {
	mu           sync.Mutex
	models       map[string]ModelState
	blends       []config.CustomVoiceBlend
	updates      map[string]ModelUpdateInfo
	ensureDelay  time.Duration
	ensureCount  map[string]int
	applyCount   atomic.Int32
	lastVoiceID  string
	synthSamples []float32
}

func newMockTTSBackend() *mockTTSBackend {
	return &mockTTSBackend{
		models:       make(map[string]ModelState),
		updates:      make(map[string]ModelUpdateInfo),
		ensureCount:  make(map[string]int),
		synthSamples: []float32{0.1, -0.2, 0.3, -0.4},
	}
}

func (m *mockTTSBackend) Synthesize(text, voiceID string, _ float32) ([]float32, int, error) {
	m.mu.Lock()
	m.lastVoiceID = voiceID
	samples := append([]float32(nil), m.synthSamples...)
	m.mu.Unlock()
	if text == "" {
		return nil, 0, errors.New("empty")
	}
	return samples, 24000, nil
}

func (m *mockTTSBackend) SynthesizeStream(text, voiceID string, speed float32, onChunk func([]float32, int) bool) error {
	samples, sr, err := m.Synthesize(text, voiceID, speed)
	if err != nil {
		return err
	}
	onChunk(samples, sr)
	return nil
}

func (m *mockTTSBackend) EnsureModel(ctx context.Context, family string, onProgress ProgressCallback) (ModelState, error) {
	if onProgress != nil {
		onProgress(50, "downloading "+family)
	}
	if m.ensureDelay > 0 {
		select {
		case <-ctx.Done():
			return ModelState{}, ctx.Err()
		case <-time.After(m.ensureDelay):
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureCount[family]++
	st := ModelState{
		Kind:        ModelKindTTS,
		ID:          family,
		DisplayName: family,
		Status:      ModelStatusReady,
		ProgressPct: 100,
		Loaded:      true,
		Provider:    "CUDA",
	}
	m.models[family] = st
	return st, nil
}

func (m *mockTTSBackend) InspectModels() []ModelState {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ModelState, 0, len(m.models))
	for _, st := range m.models {
		out = append(out, st)
	}
	return out
}

func (m *mockTTSBackend) SyncBlends(blends []config.CustomVoiceBlend) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blends = append([]config.CustomVoiceBlend(nil), blends...)
	return nil
}

func (m *mockTTSBackend) CheckUpdates(_ context.Context) ([]ModelUpdateInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ModelUpdateInfo, 0, len(m.updates))
	for _, u := range m.updates {
		out = append(out, u)
	}
	return out, nil
}

func (m *mockTTSBackend) ApplyUpdates(_ context.Context, families []string, onProgress ProgressCallback) error {
	m.applyCount.Add(1)
	if onProgress != nil {
		onProgress(100, "reloaded")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range families {
		st := m.models[f]
		st.Status = ModelStatusReady
		st.UpdateAvailable = false
		st.UpdateReason = ""
		m.models[f] = st
		delete(m.updates, f)
	}
	return nil
}

func (m *mockTTSBackend) Voices() []string { return []string{"af_bella"} }
func (m *mockTTSBackend) NumSpeakers() int { return 54 }
func (m *mockTTSBackend) LoadedFamilies() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.models))
	for k := range m.models {
		out = append(out, k)
	}
	return out
}
func (m *mockTTSBackend) Provider() string { return "CUDA" }
func (m *mockTTSBackend) Close() error     { return nil }

type mockSTTBackend struct {
	mu          sync.Mutex
	models      map[string]ModelState
	lastLen     int
	ensured     []string
	transcribed []string
}

func newMockSTTBackend() *mockSTTBackend {
	return &mockSTTBackend{models: map[string]ModelState{
		"whisper_turbo": {Kind: ModelKindSTT, ID: "whisper_turbo", Status: ModelStatusReady, Loaded: true, Provider: "CUDA"},
	}}
}

func (m *mockSTTBackend) Transcribe(_ context.Context, family string, samples []float32, _ int, _ []string) (STTTranscribeResponse, error) {
	m.mu.Lock()
	m.lastLen = len(samples)
	m.transcribed = append(m.transcribed, family)
	m.mu.Unlock()
	return STTTranscribeResponse{Text: "hello world", DetectedLang: "en", Provider: "CUDA"}, nil
}
func (m *mockSTTBackend) EnsureModel(_ context.Context, family string, _ ProgressCallback) (ModelState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensured = append(m.ensured, family)
	st := ModelState{Kind: ModelKindSTT, ID: family, Status: ModelStatusReady, Loaded: true, Provider: "CUDA"}
	m.models[family] = st
	return st, nil
}
func (m *mockSTTBackend) InspectModels() []ModelState {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ModelState, 0, len(m.models))
	for _, s := range m.models {
		out = append(out, s)
	}
	return out
}
func (m *mockSTTBackend) CheckUpdates(_ context.Context) ([]ModelUpdateInfo, error) { return nil, nil }
func (m *mockSTTBackend) ApplyUpdates(_ context.Context, _ []string, _ ProgressCallback) error {
	return nil
}
func (m *mockSTTBackend) Provider() string { return "CUDA" }
func (m *mockSTTBackend) Close() error     { return nil }

type mockTranslateBackend struct{}

func (m *mockTranslateBackend) Translate(_ context.Context, req TranslateRequest) (TranslateResponse, error) {
	return TranslateResponse{
		TranslatedText: "translated:" + req.Text,
		SourceLang:     "es",
		Provider:       "ollama",
	}, nil
}
func (m *mockTranslateBackend) EnsureModel(_ context.Context, model string, _ ProgressCallback) (ModelState, error) {
	return ModelState{Kind: ModelKindTranslate, ID: model, Status: ModelStatusReady, Loaded: true, Provider: "ollama"}, nil
}
func (m *mockTranslateBackend) InspectModels() []ModelState {
	return []ModelState{{Kind: ModelKindTranslate, ID: config.DefaultOllamaModel, Status: ModelStatusReady, Loaded: true, Provider: "ollama"}}
}
func (m *mockTranslateBackend) CheckUpdates(_ context.Context) ([]ModelUpdateInfo, error) {
	return nil, nil
}
func (m *mockTranslateBackend) ApplyUpdates(_ context.Context, _ []string, _ ProgressCallback) error {
	return nil
}
func (m *mockTranslateBackend) Provider() string { return "ollama" }
func (m *mockTranslateBackend) Close() error     { return nil }

func TestPCMFramesAndPCM16RoundTrip(t *testing.T) {
	in := []float32{-1.0, -0.5, 0, 0.25, 0.99}
	var buf bytes.Buffer
	if err := WritePCMFrame(&buf, 24000, in); err != nil {
		t.Fatalf("WritePCMFrame: %v", err)
	}
	out, sr, err := ReadPCMFrame(&buf)
	if err != nil {
		t.Fatalf("ReadPCMFrame: %v", err)
	}
	if sr != 24000 || len(out) != len(in) {
		t.Fatalf("unexpected frame: sr=%d len=%d", sr, len(out))
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("sample[%d]=%v want %v", i, out[i], in[i])
		}
	}

	b := EncodePCM16LE(in)
	dec, err := DecodePCM16LE(b)
	if err != nil {
		t.Fatalf("DecodePCM16LE: %v", err)
	}
	if len(dec) != len(in) {
		t.Fatalf("pcm16 len=%d want %d", len(dec), len(in))
	}
	for i := range in {
		diff := dec[i] - in[i]
		if diff < -0.001 || diff > 0.001 {
			t.Fatalf("pcm16[%d]=%v want ~%v", i, dec[i], in[i])
		}
	}
}

func TestBlendContentIDIsolation(t *testing.T) {
	a := config.CustomVoiceBlend{ID: "kokoro_blend:host", Family: "kokoro", VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.4}
	b := config.CustomVoiceBlend{ID: "kokoro_blend:host", Family: "kokoro", VoiceA: "af_heart", VoiceB: "bf_emma", WeightB: 0.4}
	a2 := config.CustomVoiceBlend{ID: "kokoro_blend:different_name", Family: "kokoro", VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.4}

	if BlendContentID(a) == BlendContentID(b) {
		t.Fatalf("expected distinct content IDs for different weights/voices")
	}
	if BlendContentID(a) != BlendContentID(a2) {
		t.Fatalf("expected identical content IDs for identical blend definitions")
	}
}

func TestServerEnsureModelsWaitAndBlendIsolation(t *testing.T) {
	ttsBack := newMockTTSBackend()
	ttsBack.ensureDelay = 40 * time.Millisecond
	reqPath := filepath.Join(t.TempDir(), "requested_models.json")

	srv := NewServer(ServerConfig{
		Version:             "test",
		AuthToken:           "secret-tok",
		RequestedModelsPath: reqPath,
		TTS:                 ttsBack,
		STT:                 newMockSTTBackend(),
		Translate:           &mockTranslateBackend{},
	})
	ctx := t.Context()
	srv.Start(ctx)
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Unauthenticated client fails
	if _, _, err := TestConnection(ctx, ts.URL, "wrong"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}

	cli, err := NewClient(ts.URL, "secret-tok")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	blendA := config.CustomVoiceBlend{ID: "kokoro_blend:shared_name", Name: "Shared", Family: "kokoro", VoiceA: "af_bella", VoiceB: "am_adam", WeightB: 0.35}
	blendB := config.CustomVoiceBlend{ID: "kokoro_blend:shared_name", Name: "Shared", Family: "kokoro", VoiceA: "af_heart", VoiceB: "bf_emma", WeightB: 0.65}

	_, err = cli.EnsureModels(ctx, EnsureModelsRequest{
		TTSModels:    []string{"supertonic", "supertonic"}, // deduplicated
		CustomBlends: []config.CustomVoiceBlend{blendA, blendB},
	})
	if err != nil {
		t.Fatalf("EnsureModels: %v", err)
	}

	if waitErr := cli.WaitForModel(ctx, ModelKindTTS, "supertonic"); waitErr != nil {
		t.Fatalf("WaitForModel supertonic: %v", waitErr)
	}
	if waitErr := cli.WaitForModel(ctx, ModelKindTTS, "kokoro"); waitErr != nil {
		t.Fatalf("WaitForModel kokoro: %v", waitErr)
	}

	ttsBack.mu.Lock()
	superCount := ttsBack.ensureCount["supertonic"]
	blendCount := len(ttsBack.blends)
	ttsBack.mu.Unlock()
	if superCount != 1 {
		t.Fatalf("expected deduplicated EnsureModel count 1, got %d", superCount)
	}
	if blendCount != 2 {
		t.Fatalf("expected 2 distinct content-hashed blends on server despite same name, got %d", blendCount)
	}

	// Verify persistence file reloads cleanly into a new Server instance
	srv2 := NewServer(ServerConfig{
		Version:             "test",
		RequestedModelsPath: reqPath,
		TTS:                 newMockTTSBackend(),
	})
	if len(srv2.requested.TTSModels) < 2 || len(srv2.requested.CustomBlends) != 2 {
		t.Fatalf("expected persisted requested models and 2 blends reloaded, got %+v", srv2.requested)
	}
}

func TestOneHourIdleAutoUpdateGating(t *testing.T) {
	var nowMu sync.Mutex
	curTime := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		curTime = curTime.Add(d)
		nowMu.Unlock()
	}

	ttsBack := newMockTTSBackend()
	ttsBack.models["kokoro"] = ModelState{Kind: ModelKindTTS, ID: "kokoro", Status: ModelStatusReady, Loaded: true}
	ttsBack.updates["kokoro"] = ModelUpdateInfo{ID: "kokoro", DisplayName: "Kokoro-82M", UpdateAvailable: true, Reason: "new weights"}

	srv := NewServer(ServerConfig{
		UpdateCheckInterval: 5 * time.Minute,
		UpdateIdleDuration:  time.Hour,
		NowFunc:             nowFn,
		TTS:                 ttsBack,
	})

	ctx := t.Context()

	// 1. Check updates marks UpdateAvailable=true, but idle is 0m -> must NOT apply.
	srv.RunScheduledUpdateTick(ctx)
	if !srv.Info().UpdatesPending {
		t.Fatal("expected UpdatesPending=true after check")
	}
	if ttsBack.applyCount.Load() != 0 {
		t.Fatalf("expected 0 updates applied at 0m idle, got %d", ttsBack.applyCount.Load())
	}

	// 2. Client connects -> even after 30m or lease active, must NOT apply.
	srv.touchClient("client-1")
	advance(10 * time.Second)
	srv.RunScheduledUpdateTick(ctx)
	if ttsBack.applyCount.Load() != 0 {
		t.Fatalf("expected 0 updates applied with active client")
	}

	// 3. Client disconnects, advance 45 minutes (< 1h) -> must NOT apply yet.
	srv.removeClient("client-1")
	advance(45 * time.Minute)
	srv.RunScheduledUpdateTick(ctx)
	if ttsBack.applyCount.Load() != 0 {
		t.Fatalf("expected 0 updates applied at 45m idle (<1h), got %d", ttsBack.applyCount.Load())
	}

	// 4. Advance another 16 minutes (total 61m >= 1h, 0 active clients) -> MUST apply!
	advance(16 * time.Minute)
	srv.RunScheduledUpdateTick(ctx)
	if ttsBack.applyCount.Load() != 1 {
		t.Fatalf("expected 1 update applied after 61m idle, got %d", ttsBack.applyCount.Load())
	}
	if srv.Info().UpdatesPending {
		t.Fatal("expected UpdatesPending=false after idle update completed")
	}
}

func TestClientAutoResyncsAfterServerRestart(t *testing.T) {
	ctx := t.Context()
	ttsBack := newMockTTSBackend()
	srv := NewServer(ServerConfig{TTS: ttsBack})
	srv.Start(ctx)
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	if _, err := cli.EnsureModels(ctx, EnsureModelsRequest{TTSModels: []string{"piper"}}); err != nil {
		t.Fatalf("EnsureModels: %v", err)
	}
	if err := cli.WaitForModel(ctx, ModelKindTTS, "piper"); err != nil {
		t.Fatalf("WaitForModel: %v", err)
	}

	// Simulate transient offline then server coming back online without piper loaded
	cli.MarkOffline(errors.New("connection reset"))
	ttsBack.mu.Lock()
	delete(ttsBack.models, "piper")
	prevCount := ttsBack.ensureCount["piper"]
	ttsBack.mu.Unlock()
	srv.mu.Lock()
	delete(srv.models, ModelKey(ModelKindTTS, "piper"))
	srv.mu.Unlock()

	if err := cli.RefreshInfo(ctx); err != nil {
		t.Fatalf("RefreshInfo: %v", err)
	}
	if err := cli.WaitForModel(ctx, ModelKindTTS, "piper"); err != nil {
		t.Fatalf("WaitForModel after reconnect resync: %v", err)
	}
	ttsBack.mu.Lock()
	newCount := ttsBack.ensureCount["piper"]
	ttsBack.mu.Unlock()
	if newCount <= prevCount {
		t.Fatalf("expected piper re-ensured after reconnect, count=%d prev=%d", newCount, prevCount)
	}
}

func makeTestBlend(idx int, w float32) config.CustomVoiceBlend {
	return config.CustomVoiceBlend{
		ID:      fmt.Sprintf("kokoro_blend:b_%03d", idx),
		Name:    fmt.Sprintf("Blend %03d", idx),
		Family:  "kokoro",
		VoiceA:  "af_bella",
		VoiceB:  "am_adam",
		WeightB: w,
	}
}

func TestBlendIdleEvictionOnRegenerationAndPreview(t *testing.T) {
	var nowMu sync.Mutex
	curTime := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		curTime = curTime.Add(d)
		nowMu.Unlock()
	}

	reqPath := filepath.Join(t.TempDir(), "requested_models.json")
	ttsBack := newMockTTSBackend()
	ttsBack.models["kokoro"] = ModelState{Kind: ModelKindTTS, ID: "kokoro", Status: ModelStatusReady, Loaded: true}
	srv := NewServer(ServerConfig{
		RequestedModelsPath: reqPath,
		BlendIdleDuration:   30 * time.Minute,
		NowFunc:             nowFn,
		TTS:                 ttsBack,
	})
	ctx := t.Context()
	srv.Start(ctx)
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	blendOld := makeTestBlend(1, 0.25)
	blendKeep := makeTestBlend(2, 0.50)
	blendPreview := makeTestBlend(99, 0.75)

	if _, err := cli.EnsureModels(ctx, EnsureModelsRequest{
		TTSModels:    []string{"kokoro"},
		CustomBlends: []config.CustomVoiceBlend{blendOld, blendKeep},
	}); err != nil {
		t.Fatalf("EnsureModels initial: %v", err)
	}

	// Send an inline transient preview synthesis (not part of EnsureModels -> 0 client refs).
	previewReqBytes, _ := json.Marshal(SynthesizeRequest{
		Text:    "preview",
		VoiceID: BlendContentID(blendPreview),
		Speed:   1.0,
		Blend:   &blendPreview,
	})
	resp, err := http.Post(ts.URL+"/v1/tts/synthesize", "application/json", bytes.NewReader(previewReqBytes))
	if err != nil {
		t.Fatalf("preview POST: %v", err)
	}
	_ = resp.Body.Close()

	if got := srv.Info().ActiveBlends; got != 3 {
		t.Fatalf("expected 3 active blends, got %d", got)
	}

	// Advance 45m while heartbeats keep referenced blends alive; preview (0 refs) MUST evict, kept/old stay alive.
	advance(45 * time.Minute)
	if err := cli.RefreshInfo(ctx); err != nil {
		t.Fatalf("RefreshInfo: %v", err)
	}
	if evicted := srv.EvictIdleBlends(); evicted != 1 {
		t.Fatalf("expected 1 evicted preview blend, got %d", evicted)
	}

	// Client regenerates its blends: drops blendOld and adds blendNew.
	blendNew := makeTestBlend(3, 0.40)
	if _, err := cli.EnsureModels(ctx, EnsureModelsRequest{
		TTSModels:    []string{"kokoro"},
		CustomBlends: []config.CustomVoiceBlend{blendKeep, blendNew},
	}); err != nil {
		t.Fatalf("EnsureModels regenerate: %v", err)
	}

	// Before idle timeout (20m < 30m), dropped blendOld still exists.
	advance(20 * time.Minute)
	_ = cli.RefreshInfo(ctx)
	if evicted := srv.EvictIdleBlends(); evicted != 0 {
		t.Fatalf("expected 0 evicted blends before idle window, got %d", evicted)
	}

	// Past idle timeout (another 15m -> 35m >= 30m), dropped blendOld (0 refs) is evicted while blendKeep & blendNew stay!
	advance(15 * time.Minute)
	_ = cli.RefreshInfo(ctx)
	if evicted := srv.EvictIdleBlends(); evicted != 1 {
		t.Fatalf("expected 1 evicted unreferenced old blend, got %d", evicted)
	}

	ttsBack.mu.Lock()
	synced := len(ttsBack.blends)
	ttsBack.mu.Unlock()
	if synced != 2 {
		t.Fatalf("expected SyncBlends to have 2 remaining blends, got %d", synced)
	}
}

func TestBlendCap100EnforcedAndDisplacementOnRegeneration(t *testing.T) {
	ctx := t.Context()
	ttsBack := newMockTTSBackend()
	srv := NewServer(ServerConfig{
		MaxCustomBlends: 100,
		TTS:             ttsBack,
	})
	srv.Start(ctx)
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Sending 101 unique blends in one request returns HTTP 400 Bad Request.
	overLimit := make([]config.CustomVoiceBlend, 101)
	for i := range overLimit {
		overLimit[i] = makeTestBlend(i, float32(i)/200.0)
	}
	overBytes, _ := json.Marshal(EnsureModelsRequest{CustomBlends: overLimit})
	resp, err := http.Post(ts.URL+"/v1/models/ensure", "application/json", bytes.NewReader(overBytes))
	if err != nil {
		t.Fatalf("POST over limit: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for 101 blends, got %d", resp.StatusCode)
	}

	// 2. Client A registers 60 blends and Client B registers 40 distinct blends = 100 active blends.
	cliA, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient A: %v", err)
	}
	defer func() { _ = cliA.Close() }()
	cliB, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient B: %v", err)
	}
	defer func() { _ = cliB.Close() }()

	batchA := make([]config.CustomVoiceBlend, 60)
	for i := range 60 {
		batchA[i] = makeTestBlend(i, float32(i)/500.0)
	}
	batchB := make([]config.CustomVoiceBlend, 40)
	for i := range 40 {
		batchB[i] = makeTestBlend(60+i, float32(60+i)/500.0)
	}
	if _, err := cliA.EnsureModels(ctx, EnsureModelsRequest{CustomBlends: batchA}); err != nil {
		t.Fatalf("EnsureModels cliA 60: %v", err)
	}
	if _, err := cliB.EnsureModels(ctx, EnsureModelsRequest{CustomBlends: batchB}); err != nil {
		t.Fatalf("EnsureModels cliB 40: %v", err)
	}
	if info := srv.Info(); info.ActiveBlends != 100 || info.MaxBlends != 100 {
		t.Fatalf("expected 100/100 active blends, got %d/%d", info.ActiveBlends, info.MaxBlends)
	}

	// 3. Client C tries to add a 101st distinct blend while all 100 are actively held -> HTTP 400 / ErrBlendLimitReached.
	cliC, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient C: %v", err)
	}
	defer func() { _ = cliC.Close() }()
	if _, err := cliC.EnsureModels(ctx, EnsureModelsRequest{
		CustomBlends: []config.CustomVoiceBlend{makeTestBlend(200, 0.991)},
	}); err == nil || !strings.Contains(err.Error(), ErrBlendLimitReached.Error()) {
		t.Fatalf("expected ErrBlendLimitReached when all 100 slots actively held, got %v", err)
	}

	// 4. Client A regenerates its first blend (dropping old index 0, adding index 200) -> old 0 is displaced seamlessly!
	regenA := make([]config.CustomVoiceBlend, 60)
	copy(regenA, batchA)
	regenA[0] = makeTestBlend(200, 0.991)
	info, err := cliA.EnsureModels(ctx, EnsureModelsRequest{CustomBlends: regenA})
	if err != nil {
		t.Fatalf("expected regeneration replacing Client A's own blend to succeed, got %v", err)
	}
	if info.ActiveBlends != 100 {
		t.Fatalf("expected ActiveBlends to stay capped at 100 after displacement, got %d", info.ActiveBlends)
	}
}

type trackingTranslateBackend struct {
	mu         sync.Mutex
	models     map[string]ModelState
	ensured    []string
	translated []string
}

func (m *trackingTranslateBackend) Translate(_ context.Context, req TranslateRequest) (TranslateResponse, error) {
	m.mu.Lock()
	m.translated = append(m.translated, req.Model)
	m.mu.Unlock()
	return TranslateResponse{
		TranslatedText: "translated:" + req.Text,
		SourceLang:     "es",
		Provider:       "Ollama (" + req.Model + ")",
	}, nil
}

func (m *trackingTranslateBackend) EnsureModel(_ context.Context, model string, _ ProgressCallback) (ModelState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensured = append(m.ensured, model)
	st := ModelState{Kind: ModelKindTranslate, ID: model, DisplayName: model, Status: ModelStatusReady, Loaded: true, Provider: "Ollama"}
	m.models[model] = st
	return st, nil
}

func (m *trackingTranslateBackend) InspectModels() []ModelState {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ModelState, 0, len(m.models))
	for _, st := range m.models {
		out = append(out, st)
	}
	return out
}

func (m *trackingTranslateBackend) CheckUpdates(_ context.Context) ([]ModelUpdateInfo, error) {
	return nil, nil
}

func (m *trackingTranslateBackend) ApplyUpdates(_ context.Context, _ []string, _ ProgressCallback) error {
	return nil
}

func (m *trackingTranslateBackend) Provider() string { return "Ollama" }
func (m *trackingTranslateBackend) Close() error     { return nil }

func TestServerTranslateModelOwnedByServer(t *testing.T) {
	tr := &trackingTranslateBackend{
		models: make(map[string]ModelState),
	}

	srv := NewServer(ServerConfig{
		TranslateModel: "translategemma:4b",
		Translate:      tr,
	})
	srv.Start(t.Context())
	defer srv.Stop()

	if got := srv.Info().TranslateModel; got != "translategemma:4b" {
		t.Fatalf("expected Info.TranslateModel=translategemma:4b, got %q", got)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// EnsureModels with untrusted TranslateModels and EnsureTranslate=true only ensures server's model.
	ensureBody, _ := json.Marshal(EnsureModelsRequest{
		EnsureTranslate: true,
		TranslateModels: []string{"untrusted-client-model:99b"},
	})
	resp, err := http.Post(ts.URL+"/v1/models/ensure", "application/json", bytes.NewReader(ensureBody))
	if err != nil {
		t.Fatalf("POST /v1/models/ensure: %v", err)
	}
	var ensureInfo InfoResponse
	_ = json.NewDecoder(resp.Body).Decode(&ensureInfo)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on ensure, got %d", resp.StatusCode)
	}
	if ensureInfo.TranslateModel != "translategemma:4b" {
		t.Fatalf("expected ensure Info.TranslateModel=translategemma:4b, got %q", ensureInfo.TranslateModel)
	}

	// Wait briefly for async ensure job, then verify untrusted model was never queued/ensured.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.isModelReady(ModelKindTranslate, "translategemma:4b") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tr.mu.Lock()
	ensuredCopy := append([]string(nil), tr.ensured...)
	tr.mu.Unlock()
	if len(ensuredCopy) != 1 || ensuredCopy[0] != "translategemma:4b" {
		t.Fatalf("expected only server model translategemma:4b ensured, got %v", ensuredCopy)
	}

	// Translate with a client-supplied Model override must be ignored in favor of server's configured model.
	trBody, _ := json.Marshal(TranslateRequest{
		Text:       "Hola",
		TargetLang: "en",
		Model:      "untrusted-client-model:99b",
	})
	tResp, err := http.Post(ts.URL+"/v1/translate", "application/json", bytes.NewReader(trBody))
	if err != nil {
		t.Fatalf("POST /v1/translate: %v", err)
	}
	_ = tResp.Body.Close()
	if tResp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on translate, got %d", tResp.StatusCode)
	}

	tr.mu.Lock()
	translatedCopy := append([]string(nil), tr.translated...)
	tr.mu.Unlock()
	if len(translatedCopy) != 1 || translatedCopy[0] != "translategemma:4b" {
		t.Fatalf("expected backend Translate invoked with translategemma:4b, got %v", translatedCopy)
	}

	// Default TranslateModel when ServerConfig.TranslateModel is omitted falls back to config.DefaultOllamaModel.
	defSrv := NewServer(ServerConfig{Translate: tr})
	if got := defSrv.Info().TranslateModel; got != config.DefaultOllamaModel {
		t.Fatalf("expected default Info.TranslateModel=%q, got %q", config.DefaultOllamaModel, got)
	}
}

func TestServerManagedSTTModelIgnoresClientOverride(t *testing.T) {
	ctx := t.Context()
	sttBack := &mockSTTBackend{models: make(map[string]ModelState)}
	srv := NewServer(ServerConfig{
		STTModel: "small",
		STT:      sttBack,
	})
	srv.Start(ctx)
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Info endpoint must advertise the normalized server-configured Whisper model.
	if got := srv.Info().STTModel; got != "whisper_small" {
		t.Fatalf("expected Info.STTModel=whisper_small, got %q", got)
	}

	// Legacy EnsureModels payloads requesting whisper_turbo must enqueue only whisper_small.
	ensureBody, _ := json.Marshal(EnsureModelsRequest{
		STTModels: []string{"whisper_turbo"},
	})
	resp, err := http.Post(ts.URL+"/v1/models/ensure", "application/json", bytes.NewReader(ensureBody))
	if err != nil {
		t.Fatalf("POST /v1/models/ensure: %v", err)
	}
	var ensureInfo InfoResponse
	_ = json.NewDecoder(resp.Body).Decode(&ensureInfo)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on ensure, got %d", resp.StatusCode)
	}
	if ensureInfo.STTModel != "whisper_small" {
		t.Fatalf("expected ensure Info.STTModel=whisper_small, got %q", ensureInfo.STTModel)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.isModelReady(ModelKindSTT, "whisper_small") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	sttBack.mu.Lock()
	ensuredCopy := append([]string(nil), sttBack.ensured...)
	sttBack.mu.Unlock()
	if len(ensuredCopy) != 1 || ensuredCopy[0] != "whisper_small" {
		t.Fatalf("expected only server model whisper_small ensured, got %v", ensuredCopy)
	}

	// EnsureSTT: true must also queue the configured server STT model cleanly.
	ensureBody2, _ := json.Marshal(EnsureModelsRequest{EnsureSTT: true})
	resp2, err := http.Post(ts.URL+"/v1/models/ensure", "application/json", bytes.NewReader(ensureBody2))
	if err != nil {
		t.Fatalf("POST /v1/models/ensure (EnsureSTT): %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on EnsureSTT, got %d", resp2.StatusCode)
	}

	// Transcribe with a client-supplied X-TownCrier-STT-Model header must still use whisper_small.
	pcm := EncodePCM16LE([]float32{0.1, -0.1, 0.2, -0.2})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/stt/transcribe", bytes.NewReader(pcm))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-TownCrier-STT-Model", "whisper_turbo")
	tResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/stt/transcribe: %v", err)
	}
	_ = tResp.Body.Close()
	if tResp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on transcribe, got %d", tResp.StatusCode)
	}

	sttBack.mu.Lock()
	transcribedCopy := append([]string(nil), sttBack.transcribed...)
	sttBack.mu.Unlock()
	if len(transcribedCopy) != 1 || transcribedCopy[0] != "whisper_small" {
		t.Fatalf("expected backend Transcribe invoked with whisper_small, got %v", transcribedCopy)
	}

	// Default STTModel when omitted falls back to DefaultSTTModel (whisper_turbo).
	defSrv := NewServer(ServerConfig{STT: sttBack})
	if got := defSrv.Info().STTModel; got != DefaultSTTModel {
		t.Fatalf("expected default Info.STTModel=%q, got %q", DefaultSTTModel, got)
	}
}

type updateFilterMockTTS struct {
	mockTTSBackend
}

func (m *updateFilterMockTTS) CheckUpdates(context.Context) ([]ModelUpdateInfo, error) {
	return []ModelUpdateInfo{
		{ID: "kokoro", DisplayName: "Kokoro-82M", UpdateAvailable: true, Reason: "kokoro update"},
		{ID: "supertonic", DisplayName: "Supertonic INT8", UpdateAvailable: true, Reason: "supertonic update"},
	}, nil
}

type updateFilterMockSTT struct {
	mockSTTBackend
}

func (m *updateFilterMockSTT) CheckUpdates(context.Context) ([]ModelUpdateInfo, error) {
	return []ModelUpdateInfo{
		{ID: "whisper_turbo", DisplayName: "Whisper Large-v3-Turbo (Q5_0)", UpdateAvailable: false},
		{ID: "whisper_small", DisplayName: "Whisper Small (Q5_1)", UpdateAvailable: true},
	}, nil
}

type updateFilterMockTranslate struct {
	mockTranslateBackend
}

func (m *updateFilterMockTranslate) CheckUpdates(context.Context) ([]ModelUpdateInfo, error) {
	return []ModelUpdateInfo{
		{ID: "gemma4:12b", DisplayName: "gemma4:12b", UpdateAvailable: false},
		{ID: "qwen3:8b", DisplayName: "qwen3:8b", UpdateAvailable: false},
		{ID: "gemma3:4b", DisplayName: "gemma3:4b", UpdateAvailable: false},
	}, nil
}

func TestServerCheckUpdatesFiltersToConfiguredModelsOnly(t *testing.T) {
	ttsBack := &updateFilterMockTTS{}
	ttsBack.models = map[string]ModelState{
		"kokoro":     {Kind: ModelKindTTS, ID: "kokoro", DisplayName: "Kokoro-82M", Status: ModelStatusReady, Loaded: true},
		"supertonic": {Kind: ModelKindTTS, ID: "supertonic", DisplayName: "Supertonic INT8", Status: ModelStatusReady, Loaded: true},
	}
	sttBack := &updateFilterMockSTT{}
	trBack := &updateFilterMockTranslate{}

	srv := NewServer(ServerConfig{
		TTSModels:      []string{"kokoro"},
		STTModel:       "whisper_turbo",
		TranslateModel: "gemma4:12b",
		TTS:            ttsBack,
		STT:            sttBack,
		Translate:      trBack,
	})
	if err := srv.CheckUpdatesNow(t.Context()); err != nil {
		t.Fatalf("CheckUpdatesNow: %v", err)
	}

	info := srv.Info()
	for _, forbidden := range []string{"tts:supertonic", "stt:whisper_small", "translate:qwen3:8b", "translate:gemma3:4b"} {
		if _, exists := info.Models[forbidden]; exists {
			t.Fatalf("expected %q to be filtered out of Info.Models, got %+v", forbidden, info.Models)
		}
	}
	kok, ok := info.Models["tts:kokoro"]
	if !ok || !kok.UpdateAvailable {
		t.Fatalf("expected tts:kokoro update flag preserved after CheckUpdatesNow, got %+v", kok)
	}
	if _, ok := info.Models["stt:whisper_turbo"]; !ok {
		t.Fatalf("expected configured stt:whisper_turbo in Info.Models, got %+v", info.Models)
	}
	if _, ok := info.Models["translate:gemma4:12b"]; !ok {
		t.Fatalf("expected configured translate:gemma4:12b in Info.Models, got %+v", info.Models)
	}
}

func TestPeerDiscoveryResponderInvisibleToClientDiscovery(t *testing.T) {
	probeSock, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	port := probeSock.LocalAddr().(*net.UDPAddr).Port
	_ = probeSock.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	if err := StartPeerDiscoveryResponder(ctx, port, func() DiscoveryBeacon {
		return DiscoveryBeacon{
			Name:             "dev-tts-cpu",
			Port:             8770,
			State:            StateReady,
			Capabilities:     Capabilities{TTS: true},
			AllowedTTSModels: []string{"supertonic", "piper"},
		}
	}); err != nil {
		t.Fatalf("StartPeerDiscoveryResponder: %v", err)
	}

	cli, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket client: %v", err)
	}
	defer func() { _ = cli.Close() }()
	dst := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port}

	// Standard desktop client probes must be ignored silently.
	for _, magic := range []string{DiscoveryMagic, LegacyDiscoveryMagic} {
		if _, err := cli.WriteTo([]byte(magic), dst); err != nil {
			t.Fatalf("WriteTo(%s): %v", magic, err)
		}
		_ = cli.SetReadDeadline(time.Now().Add(120 * time.Millisecond))
		buf := make([]byte, 2048)
		if n, _, rErr := cli.ReadFrom(buf); rErr == nil {
			t.Fatalf("expected peer responder to ignore %q, but received %d bytes: %s", magic, n, string(buf[:n]))
		}
	}

	// Primary worker peer probe receives the beacon with Role="peer".
	if _, err := cli.WriteTo([]byte(PeerDiscoveryMagic), dst); err != nil {
		t.Fatalf("WriteTo(%s): %v", PeerDiscoveryMagic, err)
	}
	_ = cli.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 4096)
	n, _, err := cli.ReadFrom(buf)
	if err != nil {
		t.Fatalf("expected reply to %s: %v", PeerDiscoveryMagic, err)
	}
	var beacon DiscoveryBeacon
	if err := json.Unmarshal(buf[:n], &beacon); err != nil {
		t.Fatalf("unmarshal beacon: %v", err)
	}
	if beacon.Role != "peer" || beacon.Name != "dev-tts-cpu" {
		t.Fatalf("unexpected peer beacon: %+v", beacon)
	}
	if !slices.Equal(beacon.AllowedTTSModels, []string{"supertonic", "piper"}) {
		t.Fatalf("unexpected AllowedTTSModels in beacon: %v", beacon.AllowedTTSModels)
	}
}

func TestServerPreloadsConfiguredAllowedTTSModelsOnStart(t *testing.T) {
	ttsBack := newMockTTSBackend()
	srv := NewServer(ServerConfig{
		TTSModels:         []string{"supertonic", "kitten_mini", "piper"},
		PreloadAllowedTTS: true,
		TTS:               ttsBack,
	})
	srv.Start(t.Context())
	defer srv.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		info := srv.Info()
		if info.Models["tts:supertonic"].Status == ModelStatusReady &&
			info.Models["tts:kitten_mini"].Status == ModelStatusReady &&
			info.Models["tts:piper"].Status == ModelStatusReady {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected server Start with PreloadAllowedTTS=true to preload all configured models, got %+v", srv.Info().Models)
}

func TestServerRejectsDisallowedInlineBlendBeforeEnqueue(t *testing.T) {
	ttsBack := newMockTTSBackend()
	autoInstall := true
	srv := NewServer(ServerConfig{
		TTSModels:          []string{"kokoro"},
		AutoInstallMissing: &autoInstall,
		TTS:                ttsBack,
	})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, err := json.Marshal(SynthesizeRequest{
		Text:    "hello disallowed blend",
		VoiceID: "supertonic_blend:custom",
		Speed:   1.0,
		Blend: &config.CustomVoiceBlend{
			Name:    "CPU Mix",
			Family:  "supertonic",
			VoiceA:  "supertonic:f1",
			VoiceB:  "supertonic:m1",
			WeightB: 0.5,
		},
	})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/tts/synthesize", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /v1/tts/synthesize: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for disallowed inline supertonic blend, got %d", resp.StatusCode)
	}

	info := srv.Info()
	if info.ActiveBlends != 0 {
		t.Fatalf("expected disallowed inline blend not to be registered, got ActiveBlends=%d", info.ActiveBlends)
	}
	if _, exists := info.Models["tts:supertonic"]; exists {
		t.Fatalf("expected disallowed tts:supertonic not to be enqueued, got %+v", info.Models)
	}
	ttsBack.mu.Lock()
	ensureCalls := ttsBack.ensureCount["supertonic"]
	ttsBack.mu.Unlock()
	if ensureCalls != 0 {
		t.Fatalf("expected EnsureModel never called for disallowed supertonic blend, got %d", ensureCalls)
	}
}
