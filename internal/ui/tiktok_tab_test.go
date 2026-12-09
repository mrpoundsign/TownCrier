package ui

import (
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestTikTokTabViewBuild(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	w := fyneApp.NewWindow("Test TikTok Tab")
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	ttView := NewTikTokTabView(w, session)
	content := ttView.Build()
	if content == nil {
		t.Fatal("expected non-nil TikTok tab content")
	}

	subChk, ok := ttView.roleChecks["subscriber"]
	if !ok || subChk.Text != "Super Fan / Subscriber" {
		t.Fatalf("expected subscriber check label 'Super Fan / Subscriber', got %+v", subChk)
	}

	fcChk, ok := ttView.roleChecks["fan_club"]
	if !ok || fcChk.Text != "Fan Club" {
		t.Fatalf("expected fan_club check label 'Fan Club', got %+v", fcChk)
	}

	if !ttView.fanClubLevelEntry.Disabled() {
		t.Error("expected fanClubLevelEntry to be disabled when RoleGated is unchecked")
	}

	// Enable RoleGated and Fan Club checkbox
	ttView.roleGatedCheck.SetChecked(true)
	fcChk.SetChecked(true)
	if ttView.fanClubLevelEntry.Disabled() {
		t.Error("expected fanClubLevelEntry to be enabled when RoleGated and Fan Club are checked")
	}

	ttView.fanClubLevelEntry.SetText("15")
	gotCfg := session.Config().Platforms["tiktok"].ReadRules
	if gotCfg.MinFanClubLevel != 15 {
		t.Errorf("MinFanClubLevel = %d, want 15", gotCfg.MinFanClubLevel)
	}

	if ttView.overrides == nil || ttView.overrides.EmotesSelect == nil {
		t.Fatal("expected overrides control to be initialized")
	}
	if ttView.overrides.EmotesSelect.Selected != "Global ("+boolOffSpeakEmotes+")" {
		t.Errorf("EmotesSelect.Selected = %q, want %q", ttView.overrides.EmotesSelect.Selected, "Global ("+boolOffSpeakEmotes+")")
	}
	ttView.overrides.EmotesSelect.SetSelected(boolOnSpeakEmotes)
	if session.Config().Platforms["tiktok"].Overrides.SpeakEmotesMode != config.OverrideModeOn {
		t.Errorf("expected SpeakEmotesMode = 'on', got %q", session.Config().Platforms["tiktok"].Overrides.SpeakEmotesMode)
	}
}

func TestTikTokTabViewTikFinityOutboundCard(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	w := fyneApp.NewWindow("Test TikFinity Outbound")
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	ttView := NewTikTokTabView(w, session)
	if ttView.Build() == nil {
		t.Fatal("expected non-nil TikTok tab content")
	}

	if ttView.tikfinityEnableCheck == nil || ttView.tikfinityStartSBBtn == nil || ttView.tikfinityTestBtn == nil {
		t.Fatal("expected TikFinity outbound controls to be initialized")
	}
	if ttView.tikfinityEnableCheck.Checked {
		t.Fatal("expected TikFinity outbound chat to be disabled by default")
	}
	if !ttView.tikfinityTestBtn.Disabled() {
		t.Fatal("expected Send Test button to be disabled when TikFinity outbound is off")
	}

	ttView.tikfinityEnableCheck.SetChecked(true)
	if !session.Config().Platforms["tiktok"].TikFinityOutboundEnabled {
		t.Fatal("expected TikFinityOutboundEnabled to be persisted in config")
	}

	ttView.tikfinityStartSBBtn.OnTapped()
	gotSB := session.Config().Bot.StreamerBot
	if !gotSB.DedicatedListener || !gotSB.ServerEnabled {
		t.Fatalf("expected Start SB WebSocket to enable DedicatedListener and ServerEnabled, got %+v", gotSB)
	}
}
