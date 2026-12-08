package ui

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

type uiStubTTSBack struct{}

func (u *uiStubTTSBack) Synthesize(string, string, float32) ([]float32, int, error) {
	return []float32{0.1}, 24000, nil
}
func (u *uiStubTTSBack) SynthesizeStream(string, string, float32, func([]float32, int) bool) error {
	return nil
}
func (u *uiStubTTSBack) EnsureModel(_ context.Context, fam string, _ remote.ProgressCallback) (remote.ModelState, error) {
	return remote.ModelState{Kind: remote.ModelKindTTS, ID: fam, DisplayName: "Kokoro-82M", Status: remote.ModelStatusReady, ProgressPct: 100, Loaded: true, Provider: "CUDA"}, nil
}
func (u *uiStubTTSBack) InspectModels() []remote.ModelState {
	return []remote.ModelState{{Kind: remote.ModelKindTTS, ID: "kokoro", DisplayName: "Kokoro-82M", Status: remote.ModelStatusReady, ProgressPct: 100, Loaded: true, Provider: "CUDA"}}
}
func (u *uiStubTTSBack) SyncBlends([]config.CustomVoiceBlend) error                 { return nil }
func (u *uiStubTTSBack) CheckUpdates(context.Context) ([]remote.ModelUpdateInfo, error) { return nil, nil }
func (u *uiStubTTSBack) ApplyUpdates(context.Context, []string, remote.ProgressCallback) error {
	return nil
}
func (u *uiStubTTSBack) Voices() []string         { return []string{"af_bella"} }
func (u *uiStubTTSBack) NumSpeakers() int         { return 54 }
func (u *uiStubTTSBack) LoadedFamilies() []string { return []string{"kokoro"} }
func (u *uiStubTTSBack) Provider() string         { return "CUDA" }
func (u *uiStubTTSBack) Close() error             { return nil }

func TestRemoteSettingsViewRendersModelStateAndConfig(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	srv := remote.NewServer(remote.ServerConfig{
		Version: "test",
		TTS:     &uiStubTTSBack{},
		GPUProbe: func() *remote.GPUInfo {
			return &remote.GPUInfo{Name: "NVIDIA GeForce RTX 2080", VRAMUsedMB: 1850, VRAMTotalMB: 8192}
		},
	})
	srv.Start(t.Context())
	defer srv.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cli, err := remote.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = ts.URL
	cfg.Remote.FallbackToLocal = true
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro, tts.ModelSupertonic}
	cfg.GlobalChatRules.DefaultVoice = "af_bella"

	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	session.SetRemoteClient(cli)

	win := appObj.NewWindow("Test Remote Settings")
	sv := NewSettingsView(win, cfg, nil, nil)
	sv.SetSession(session)
	sv.SetModelDir(t.TempDir())
	sv.SetSTTModelDir(t.TempDir())
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock", Name: "Mock Device"}}, nil
	})
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock-mic", Name: "Mock Mic"}}, nil
	})
	sv.Build()
	defer sv.Close()

	if sv.remoteTabItem == nil || sv.remoteEnableCheck == nil {
		t.Fatal("expected Remote Processing tab and controls built")
	}
	if !strings.Contains(sv.remoteServerStatusLbl.Text, "RTX 2080") {
		t.Fatalf("expected GPU telemetry in status label, got %q", sv.remoteServerStatusLbl.Text)
	}
	if len(sv.remoteModelsListBox.Objects) == 0 {
		t.Fatal("expected per-model state rows rendered")
	}
	firstRow := sv.remoteModelsListBox.Objects[0]
	sv.refreshRemoteStatusUI()
	if len(sv.remoteModelsListBox.Objects) == 0 || sv.remoteModelsListBox.Objects[0] != firstRow {
		t.Fatal("expected unchanged refreshRemoteStatusUI heartbeat to preserve existing model row widgets")
	}

	// Simulate downloading model row rendering
	info := cli.Info()
	info.Models["stt:whisper_turbo"] = remote.ModelState{
		Kind:        remote.ModelKindSTT,
		ID:          "whisper_turbo",
		DisplayName: "Whisper Large-v3-Turbo",
		Status:      remote.ModelStatusDownloading,
		ProgressPct: 45,
	}
	cli.UpdateInfoFromResponse(info)
	sv.refreshRemoteStatusUI()
	if len(sv.remoteModelsListBox.Objects) < 2 {
		t.Fatalf("expected 2 model rows after STT model update, got %d", len(sv.remoteModelsListBox.Objects))
	}
	prevWhisperRow := sv.remoteModelsListBox.Objects[0]
	info.Models["stt:whisper_turbo"] = remote.ModelState{
		Kind:        remote.ModelKindSTT,
		ID:          "whisper_turbo",
		DisplayName: "Whisper Large-v3-Turbo",
		Status:      remote.ModelStatusDownloading,
		ProgressPct: 80,
	}
	cli.UpdateInfoFromResponse(info)
	sv.refreshRemoteStatusUI()
	if len(sv.remoteModelsListBox.Objects) < 2 || sv.remoteModelsListBox.Objects[0] == prevWhisperRow {
		t.Fatal("expected model progress update to rebuild model row widgets")
	}

	// Verify per-model LAN checkboxes default to Kokoro=true (GPU) and Supertonic=false (CPU local),
	// producing a Hybrid Mode banner when both are enabled.
	if kChk := sv.remoteTTSModelChecks[tts.ModelKokoro]; kChk == nil || !kChk.Checked {
		t.Fatal("expected Kokoro remote offload checkbox checked by default")
	}
	if sChk := sv.remoteTTSModelChecks[tts.ModelSupertonic]; sChk == nil || sChk.Checked {
		t.Fatal("expected Supertonic remote offload checkbox unchecked (local CPU) by default")
	}
	if banner := sv.remoteModeBanners["tts"]; banner == nil || !strings.Contains(banner.label.Text, "Hybrid Mode") {
		t.Fatalf("expected Hybrid Mode banner when Kokoro is remote and Supertonic is local, got %v", banner)
	}
	if trBanner := sv.remoteModeBanners["translate"]; trBanner == nil ||
		!strings.Contains(trBanner.label.Text, "Primary Translation via LAN Ollama") ||
		!strings.Contains(trBanner.label.Text, config.DefaultOllamaModel) {
		t.Fatalf("expected translate banner to highlight LAN Ollama (%s), got %v", config.DefaultOllamaModel, trBanner)
	}
	if gotNodes := len(sv.translationNodesBox.Objects); gotNodes != len(config.AllTranslationProviders)+1 {
		t.Fatalf("expected %d translation chain rows (pinned Primary LAN + %d fallbacks), got %d",
			len(config.AllTranslationProviders)+1, len(config.AllTranslationProviders), gotNodes)
	}
	if sv.translationChainDesc == nil || !strings.Contains(sv.translationChainDesc.Text, "Remote LAN worker") {
		t.Fatalf("expected translation chain description to explain Remote LAN worker primary routing, got %v", sv.translationChainDesc)
	}

	// Simulate server going offline -> banner updates to local fallback notice
	cli.MarkOffline(remote.ErrServerOffline)
	sv.refreshRemoteModeBanners()
	if banner := sv.remoteModeBanners["tts"]; banner == nil || !strings.Contains(banner.label.Text, "offline") {
		t.Fatalf("expected offline fallback banner text, got %v", banner)
	}
	if trBanner := sv.remoteModeBanners["translate"]; trBanner == nil || !strings.Contains(trBanner.label.Text, "offline") {
		t.Fatalf("expected offline translate banner text, got %v", trBanner)
	}
	if sv.translationRemoteBadgeLbl == nil || sv.translationRemoteBadgeLbl.Text != "Offline" {
		t.Fatalf("expected pinned Primary LAN badge text 'Offline', got %v", sv.translationRemoteBadgeLbl)
	}

	// Toggling Supertonic remote checkbox updates Remote.TTSModels to include both kokoro and supertonic.
	sv.remoteTTSModelChecks[tts.ModelSupertonic].SetChecked(true)
	if !slices.Equal(session.Config().Remote.TTSModels, []string{tts.ModelKokoro, tts.ModelSupertonic}) {
		t.Fatalf("expected Remote.TTSModels=[kokoro supertonic], got %v", session.Config().Remote.TTSModels)
	}
}
