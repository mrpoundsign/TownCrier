package ui

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func TestFormatDiscoveredWorkerLabel(t *testing.T) {
	b := remote.DiscoveryBeacon{
		Name: "towncrier-gpu",
		URL:  "http://192.168.86.125:8770",
		GPU:  &remote.GPUInfo{Name: "NVIDIA GeForce RTX 2070 SUPER"},
		Capabilities: remote.Capabilities{
			TTS:       true,
			STT:       true,
			Translate: true,
		},
		RequiresAuth: true,
	}

	gotCurrent := formatDiscoveredWorkerLabel(b, "192.168.86.125:8770/")
	if !strings.Contains(gotCurrent, "towncrier-gpu — http://192.168.86.125:8770") {
		t.Fatalf("unexpected worker base label: %q", gotCurrent)
	}
	if !strings.Contains(gotCurrent, "NVIDIA GeForce RTX 2070 SUPER") {
		t.Fatalf("expected GPU name in label: %q", gotCurrent)
	}
	if !strings.Contains(gotCurrent, "TTS/STT/Translate") {
		t.Fatalf("expected capabilities in label: %q", gotCurrent)
	}
	if !strings.Contains(gotCurrent, "[Auth required]") {
		t.Fatalf("expected [Auth required] in label: %q", gotCurrent)
	}
	if !strings.Contains(gotCurrent, "(Current)") {
		t.Fatalf("expected (Current) suffix when endpoint matches: %q", gotCurrent)
	}

	noAuth := remote.DiscoveryBeacon{
		Name: "win-rig",
		URL:  "http://192.168.86.99:8770",
	}
	gotNoAuth := formatDiscoveredWorkerLabel(noAuth, "http://192.168.86.125:8770")
	if !strings.Contains(gotNoAuth, "[No auth]") {
		t.Fatalf("expected [No auth] in label: %q", gotNoAuth)
	}
	if strings.Contains(gotNoAuth, "(Current)") {
		t.Fatalf("did not expect (Current) for different host: %q", gotNoAuth)
	}
}

func TestPresentDiscoveredWorkersSingleBeaconRequiresConfirmation(t *testing.T) {
	appObj := test.NewTempApp(t)
	w := appObj.NewWindow("RemoteSettingsTest")

	cfg := config.DefaultConfig()
	cfg.Remote.Enabled = false
	cfg.Remote.EndpointURL = ""
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetSession(sess)
	sv.Build()
	sv.EnsureTabBuilt(sv.remoteTabItem)
	t.Cleanup(sv.Close)

	sv.presentDiscoveredWorkers([]remote.DiscoveryBeacon{{
		Name: "rogue-worker",
		URL:  "http://192.168.86.250:8770",
		Capabilities: remote.Capabilities{
			TTS: true,
		},
	}})

	if sv.remoteEndpointEntry.Text != "" {
		t.Fatalf("expected endpoint entry untouched before confirmation, got %q", sv.remoteEndpointEntry.Text)
	}
	if sv.remoteEnableCheck.Checked {
		t.Fatal("expected Remote Enable checkbox to remain unchecked before confirmation")
	}
	if got := sess.RemoteConfig().EndpointURL; got != "" {
		t.Fatalf("expected session Remote.EndpointURL untouched before confirmation, got %q", got)
	}
}

func TestApplyDiscoveredWorkerSelectionClearsTokenOnHostChange(t *testing.T) {
	appObj := test.NewTempApp(t)
	w := appObj.NewWindow("RemoteTokenTest")

	cfg := config.DefaultConfig()
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = "http://192.168.86.125:8770"

	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	if err := sess.SetRemoteAuthToken("home-server-secret"); err != nil {
		t.Fatalf("SetRemoteAuthToken failed: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetModelDir(t.TempDir())
	sv.SetSession(sess)
	sv.Build()
	sv.EnsureTabBuilt(sv.remoteTabItem)
	t.Cleanup(sv.Close)

	// Re-selecting the same host preserves the existing auth token.
	sv.applyDiscoveredWorkerSelection(remote.DiscoveryBeacon{
		Name: "towncrier-gpu",
		URL:  "http://192.168.86.125:8770",
	})
	sv.remoteReloadWG.Wait()
	if got := sv.remoteTokenEntry.Text; got != "home-server-secret" {
		t.Fatalf("expected token preserved on same-host re-selection, got %q", got)
	}
	if got := sess.RemoteAuthToken(); got != "home-server-secret" {
		t.Fatalf("expected session token preserved on same-host re-selection, got %q", got)
	}

	// Switching to a different host clears the auth token so it isn't leaked.
	sv.applyDiscoveredWorkerSelection(remote.DiscoveryBeacon{
		Name: "other-worker",
		URL:  "http://192.168.86.188:8770",
	})
	sv.remoteReloadWG.Wait()
	if sv.remoteTokenEntry.Text != "" {
		t.Fatalf("expected remoteTokenEntry cleared on host change, got %q", sv.remoteTokenEntry.Text)
	}
	if got := sess.RemoteAuthToken(); got != "" {
		t.Fatalf("expected session RemoteAuthToken cleared on host change, got %q", got)
	}
	if got := sess.RemoteConfig().EndpointURL; got != "http://192.168.86.188:8770" {
		t.Fatalf("expected updated EndpointURL, got %q", got)
	}
}

type stubUITranslateBackend struct{}

func (s *stubUITranslateBackend) Translate(_ context.Context, req remote.TranslateRequest) (remote.TranslateResponse, error) {
	return remote.TranslateResponse{TranslatedText: req.Text, Provider: "Ollama"}, nil
}
func (s *stubUITranslateBackend) EnsureModel(_ context.Context, model string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindTranslate, ID: model, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (s *stubUITranslateBackend) InspectModels() []remote.ModelState                       { return nil }
func (s *stubUITranslateBackend) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (s *stubUITranslateBackend) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (s *stubUITranslateBackend) Provider() string { return "Ollama" }
func (s *stubUITranslateBackend) Close() error     { return nil }

func TestRemoteTranslateModelManagedByServerLabel(t *testing.T) {
	srv := remote.NewServer(remote.ServerConfig{
		TranslateModel: "translategemma:4b",
		Translate:      &stubUITranslateBackend{},
	})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	appObj := test.NewTempApp(t)
	w := appObj.NewWindow("RemoteTranslateModelTest")

	cfg := config.DefaultConfig()
	cfg.Remote.Enabled = false
	cfg.Remote.EndpointURL = ts.URL

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetSession(sess)
	sv.Build()
	sv.EnsureTabBuilt(sv.remoteTabItem)
	t.Cleanup(sv.Close)

	if sv.remoteTranslateModelLbl == nil || !strings.Contains(sv.remoteTranslateModelLbl.Text, "disabled") {
		t.Fatalf("expected disabled label initially, got %v", sv.remoteTranslateModelLbl)
	}

	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Remote.Enabled = true
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	sess.SetRemoteClient(cli)
	sv.syncRemoteControlsFromConfig()

	if !strings.Contains(sv.remoteTranslateModelLbl.Text, "translategemma:4b (managed by server)") {
		t.Fatalf("expected server-managed translation model label, got %q", sv.remoteTranslateModelLbl.Text)
	}
}

type stubUITTSBackend struct{}

func (s *stubUITTSBackend) Synthesize(string, string, float32) ([]float32, int, error) {
	return []float32{0.1}, 24000, nil
}
func (s *stubUITTSBackend) SynthesizeStream(string, string, float32, func([]float32, int) bool) error {
	return nil
}
func (s *stubUITTSBackend) EnsureModel(_ context.Context, fam string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindTTS, ID: fam, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (s *stubUITTSBackend) InspectModels() []remote.ModelState {
	return []remote.ModelState{{Kind: remote.ModelKindTTS, ID: "kokoro", DisplayName: "Kokoro-82M", Status: remote.ModelStatusReady, Loaded: true, Provider: "cuda"}}
}
func (s *stubUITTSBackend) SyncBlends([]config.CustomVoiceBlend) error                 { return nil }
func (s *stubUITTSBackend) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) { return nil, nil }
func (s *stubUITTSBackend) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (s *stubUITTSBackend) Voices() []string         { return []string{"af_heart"} }
func (s *stubUITTSBackend) NumSpeakers() int         { return 1 }
func (s *stubUITTSBackend) LoadedFamilies() []string { return []string{"kokoro"} }
func (s *stubUITTSBackend) Provider() string         { return "Kokoro-82M:cuda" }
func (s *stubUITTSBackend) Close() error             { return nil }

type stubUISTTBackend struct{}

func (s *stubUISTTBackend) Transcribe(context.Context, string, []float32, int, []string) (remote.STTTranscribeResponse, error) {
	return remote.STTTranscribeResponse{Text: "ok"}, nil
}
func (s *stubUISTTBackend) EnsureModel(_ context.Context, fam string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindSTT, ID: fam, Status: remote.ModelStatusReady, Loaded: true}, nil
}
func (s *stubUISTTBackend) InspectModels() []remote.ModelState {
	return []remote.ModelState{{Kind: remote.ModelKindSTT, ID: "whisper_turbo", DisplayName: "Whisper Large-v3-Turbo (Q5_0)", Status: remote.ModelStatusReady, Loaded: true}}
}
func (s *stubUISTTBackend) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) {
	return nil, nil
}
func (s *stubUISTTBackend) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (s *stubUISTTBackend) Provider() string { return "vulkan" }
func (s *stubUISTTBackend) Close() error     { return nil }

func TestStrictRemoteLockingAcrossTTSSTTAndTranslation(t *testing.T) {
	srv := remote.NewServer(remote.ServerConfig{
		TTSModels:      []string{"kokoro"},
		STTModel:       "whisper_turbo",
		TranslateModel: "gemma4:12b",
		TTS:            &stubUITTSBackend{},
		STT:            &stubUISTTBackend{},
		Translate:      &stubUITranslateBackend{},
	})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	appObj := test.NewTempApp(t)
	w := appObj.NewWindow("StrictRemoteLockTest")

	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro}
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = ts.URL
	cfg.Remote.OffloadTTS = true
	cfg.Remote.TTSModels = []string{tts.ModelKokoro}
	cfg.Remote.OffloadSTT = true
	cfg.Remote.OffloadTranslate = true
	cfg.Remote.FallbackToLocal = true

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })
	sess.SetRemoteClient(cli)

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetSession(sess)
	sv.Build()
	sv.EnsureAllTabsBuilt()
	t.Cleanup(sv.Close)
	sv.syncRemoteControlsFromConfig()

	// 1. Strict server-owned TTS: local packs, presets, tuning, updates, and Kokoro mode controls are hidden;
	// remote-managed pack list displays only server-allowed packs (kokoro + kokoro_intl = 2 cards) and remoteTTSModelsLbl is populated.
	if sv.ttsLocalPacksBox == nil || sv.ttsLocalPacksBox.Visible() {
		t.Fatal("expected ttsLocalPacksBox to be hidden when Remote TTS offload is active")
	}
	if sv.ttsRemotePacksBox == nil || !sv.ttsRemotePacksBox.Visible() {
		t.Fatal("expected ttsRemotePacksBox to be visible when Remote TTS offload is active")
	}
	if sv.ttsRemotePacksListBox == nil || len(sv.ttsRemotePacksListBox.Objects) != 2 {
		t.Fatalf("expected 2 remote voice pack rows (kokoro + kokoro_intl), got %d", len(sv.ttsRemotePacksListBox.Objects))
	}
	if sv.remoteTTSModelsLbl == nil || !strings.Contains(sv.remoteTTSModelsLbl.Text, "Kokoro-82M (managed by server)") {
		t.Fatalf("expected remoteTTSModelsLbl to report server-managed Kokoro-82M, got %v", sv.remoteTTSModelsLbl)
	}
	if sv.presetSelect == nil || !sv.presetSelect.Disabled() {
		t.Fatal("expected presetSelect to be disabled when Remote TTS offload is active")
	}
	if sv.kokoroModeSelect == nil || !sv.kokoroModeSelect.Disabled() {
		t.Fatal("expected kokoroModeSelect to be disabled when Kokoro runs on Remote server")
	}
	if sv.kokoroLocalRuntimeBox == nil || sv.kokoroLocalRuntimeBox.Visible() {
		t.Fatal("expected kokoroLocalRuntimeBox to be hidden when Kokoro runs on Remote server")
	}
	if sv.kokoroRemoteHintLbl == nil || !sv.kokoroRemoteHintLbl.Visible() {
		t.Fatal("expected kokoroRemoteHintLbl to be visible when Kokoro runs on Remote server")
	}
	if sv.ttsLocalPresetBox == nil || sv.ttsLocalPresetBox.Visible() {
		t.Fatal("expected ttsLocalPresetBox to be hidden when Remote TTS offload is active")
	}
	if sv.ttsLocalTuningBox == nil || sv.ttsLocalTuningBox.Visible() {
		t.Fatal("expected ttsLocalTuningBox to be hidden when Remote TTS offload is active")
	}
	if sv.ttsLocalUpdatesBox == nil || sv.ttsLocalUpdatesBox.Visible() {
		t.Fatal("expected ttsLocalUpdatesBox to be hidden when Remote TTS offload is active")
	}
	if sv.ttsRemotePresetBox == nil || !sv.ttsRemotePresetBox.Visible() {
		t.Fatal("expected ttsRemotePresetBox to be visible when Remote TTS offload is active")
	}
	// filterEnabledModelsForRemote expands to all server-allowed families regardless of local cfg.TTS.EnabledModels.
	filtered := filterEnabledModelsForRemote(sess, []string{tts.ModelSupertonic})
	if !slices.Equal(filtered, []string{tts.ModelKokoro, tts.ModelKokoroIntl}) {
		t.Fatalf("expected strict remote filter to return server-allowed [kokoro kokoro_intl], got %v", filtered)
	}

	// 2. Strict STT locking even when FallbackToLocal=true: local Whisper controls hidden, Remote card shown.
	if sv.vsLocalWhisperBox == nil || sv.vsLocalWhisperBox.Visible() {
		t.Fatal("expected vsLocalWhisperBox to be hidden when Remote STT offload is active")
	}
	if sv.vsRemoteStatusBox == nil || !sv.vsRemoteStatusBox.Visible() {
		t.Fatal("expected vsRemoteStatusBox to be visible when Remote STT offload is active")
	}
	if sv.vsModelSelect == nil || !sv.vsModelSelect.Disabled() {
		t.Fatal("expected vsModelSelect to remain disabled when Remote STT offload is active with FallbackToLocal=true")
	}
	if sv.vsComputeDeviceSelect == nil || !sv.vsComputeDeviceSelect.Disabled() {
		t.Fatal("expected vsComputeDeviceSelect to remain disabled when Remote STT offload is active with FallbackToLocal=true")
	}
	if sv.vsDownloadModelBtn == nil || !sv.vsDownloadModelBtn.Disabled() {
		t.Fatal("expected vsDownloadModelBtn to remain disabled when Remote STT offload is active")
	}
	if !strings.Contains(sv.vsModelStatusLabel.Text, "Remote STT active") || !strings.Contains(sv.vsModelStatusLabel.Text, "Offline fallback") {
		t.Fatalf("expected Remote STT status + Offline fallback note, got %q", sv.vsModelStatusLabel.Text)
	}
	if sv.vsModelOriginSlot == nil || len(sv.vsModelOriginSlot.Objects) == 0 {
		t.Fatal("expected vsModelOriginSlot to hold Remote origin badge")
	}

	// With FallbackToLocal=true, translation shows Remote Primary + fallback provider rows.
	if sv.translationRoutingHeader == nil || !sv.translationRoutingHeader.Visible() {
		t.Fatal("expected translationRoutingHeader visible when FallbackToLocal=true")
	}
	if sv.translationNodesBox == nil || len(sv.translationNodesBox.Objects) != 1+len(config.AllTranslationProviders) {
		t.Fatalf("expected Remote + %d fallback provider rows when FallbackToLocal=true, got %d", len(config.AllTranslationProviders), len(sv.translationNodesBox.Objects))
	}

	// 3. Strict Translation locking when FallbackToLocal=false closes any open drawer and hides bypassed fallback rows.
	sv.translationSelectedNode = config.TranslationProviderOllama
	sv.syncTranslationProviderFields()
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Remote.FallbackToLocal = false
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	sv.syncRemoteControlsFromConfig()
	if sv.translationSelectedNode != "" || (sv.translationConfigDrawer != nil && sv.translationConfigDrawer.Visible()) {
		t.Fatalf("expected bypassed translation drawer to close when FallbackToLocal=false, selected=%q", sv.translationSelectedNode)
	}
	if sv.translationRoutingHeader == nil || sv.translationRoutingHeader.Visible() {
		t.Fatal("expected translationRoutingHeader hidden when FallbackToLocal=false")
	}
	if sv.translationNodesBox == nil || len(sv.translationNodesBox.Objects) != 2 {
		t.Fatalf("expected only Remote card + note (2 items) when FallbackToLocal=false, got %d", len(sv.translationNodesBox.Objects))
	}

	// 4. Turning off Remote offload restores local Whisper, Kokoro, TTS packs/presets/tuning, and Translation rows.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Remote.OffloadTTS = false
		c.Remote.OffloadSTT = false
		c.Remote.OffloadTranslate = false
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	sv.syncRemoteControlsFromConfig()
	if !sv.ttsLocalPacksBox.Visible() || sv.ttsRemotePacksBox.Visible() {
		t.Fatal("expected ttsLocalPacksBox restored and ttsRemotePacksBox hidden when OffloadTTS=false")
	}
	if !sv.kokoroLocalRuntimeBox.Visible() || sv.kokoroRemoteHintLbl.Visible() {
		t.Fatal("expected Kokoro local runtime box restored when OffloadTTS=false")
	}
	if !sv.ttsLocalPresetBox.Visible() || !sv.ttsLocalTuningBox.Visible() || sv.ttsRemotePresetBox.Visible() {
		t.Fatal("expected local TTS preset/tuning controls restored when OffloadTTS=false")
	}
	if !sv.vsLocalWhisperBox.Visible() || sv.vsRemoteStatusBox.Visible() {
		t.Fatal("expected local Whisper controls restored when OffloadSTT=false")
	}
	if !sv.translationRoutingHeader.Visible() || len(sv.translationNodesBox.Objects) != len(config.AllTranslationProviders) {
		t.Fatalf("expected translation fallback rows restored when OffloadTranslate=false, got %d", len(sv.translationNodesBox.Objects))
	}
}

func TestReloadTTSEngineNoRecursionWhenRemoteTTSDisabled(t *testing.T) {
	// Connected worker with Capabilities.TTS=false must fall back cleanly to reloadLocalTTSEngine without recursing.
	srv := remote.NewServer(remote.ServerConfig{
		TranslateModel: "gemma4:12b",
		Translate:      &stubUITranslateBackend{},
	})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = cli.Close() }()

	appObj := test.NewTempApp(t)
	w := appObj.NewWindow("RemoteNoRecursionTest")

	cfg := config.DefaultConfig()
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = ts.URL
	cfg.Remote.OffloadTTS = true
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetRemoteClient(cli)
	t.Cleanup(func() { _ = sess.Close() })

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetModelDir(t.TempDir())
	sv.SetSession(sess)
	sv.Build()
	t.Cleanup(sv.Close)

	sv.reloadTTSEngine(nil)
	sv.reloadRemoteTTSEngine(cfg, nil)
}

func TestApplyRemoteConfigReloadsTTSEngineOnTokenChange(t *testing.T) {
	srv := remote.NewServer(remote.ServerConfig{
		AuthToken: "secret-2",
		TTSModels: []string{tts.ModelKokoro},
		TTS:       &stubUITTSBackend{},
	})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	oldCli, err := remote.NewClient(ts.URL, "secret-1")
	if err != nil {
		t.Fatalf("NewClient old: %v", err)
	}
	oldRemoteEng, err := tts.NewRemoteEngine(oldCli, []string{tts.ModelKokoro})
	if err != nil {
		_ = oldCli.Close()
		t.Fatalf("NewRemoteEngine: %v", err)
	}
	oldFailover, err := tts.NewFailoverEngine(tts.FailoverConfig{Remote: oldRemoteEng})
	if err != nil {
		_ = oldRemoteEng.Close()
		t.Fatalf("NewFailoverEngine: %v", err)
	}

	appObj := test.NewTempApp(t)
	w := appObj.NewWindow("RemoteTokenReloadTest")

	cfg := config.DefaultConfig()
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = ts.URL
	cfg.Remote.OffloadTTS = true
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	_ = sess.SetRemoteAuthToken("secret-1")
	sess.SetRemoteClient(oldCli)
	sess.SetEngine(oldFailover)
	t.Cleanup(func() { _ = sess.Close() })

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetModelDir(t.TempDir())
	sv.SetSession(sess)
	sv.Build()
	sv.EnsureTabBuilt(sv.remoteTabItem)
	t.Cleanup(sv.Close)

	sv.remoteTokenEntry.Text = "secret-2"
	sv.applyRemoteConfig()
	sv.remoteReloadWG.Wait()

	newCli := sess.RemoteClient()
	if newCli == nil || newCli == oldCli {
		t.Fatalf("expected new *remote.Client attached after token change, got %v", newCli)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fe, ok := sess.Engine().(*tts.FailoverEngine); ok && fe != oldFailover && fe.RemoteEngine().Client() == newCli {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected active TTS FailoverEngine to reload onto new *remote.Client after auth token change (engine=%T)", sess.Engine())
}
