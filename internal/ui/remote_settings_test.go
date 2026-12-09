package ui

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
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
	sv.SetSession(sess)
	sv.Build()
	t.Cleanup(sv.Close)

	// Re-selecting the same host preserves the existing auth token.
	sv.applyDiscoveredWorkerSelection(remote.DiscoveryBeacon{
		Name: "towncrier-gpu",
		URL:  "http://192.168.86.125:8770",
	})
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
