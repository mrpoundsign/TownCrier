package ui

import (
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestTwitchTabViewBuild(t *testing.T) {
	appObj := test.NewApp()
	win := appObj.NewWindow("Test")
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = session.Close() })

	tab := NewTwitchTabView(win, session)
	content := tab.Build()
	if content == nil {
		t.Fatal("expected non-nil content from TwitchTabView.Build")
	}

	tab.channelEntry.SetText("streamer_test")
	if session.Config().Platforms["twitch"].AccountName != "streamer_test" {
		t.Errorf("expected channel 'streamer_test', got %q", session.Config().Platforms["twitch"].AccountName)
	}

	tab.enableCheck.SetChecked(true)
	if !session.Config().Platforms["twitch"].Enabled {
		t.Error("expected twitch enabled to be true")
	}

	tab.ignorePrefixCheck.SetChecked(true)
	tab.ignorePrefixEntry.SetText("!, ?, $")
	ignRules := session.Config().Platforms["twitch"].ReadRules
	if !ignRules.IgnorePrefixes {
		t.Error("expected IgnorePrefixes to be true")
	}
	if len(ignRules.IgnoredPrefixes) != 3 || ignRules.IgnoredPrefixes[1] != "?" {
		t.Errorf("expected 3 prefixes with ?, got %v", ignRules.IgnoredPrefixes)
	}

	folChk, ok := tab.roleChecks["follower"]
	if !ok || folChk == nil {
		t.Fatal("expected 'follower' role checkbox in TwitchTabView")
	}
	tab.roleGatedCheck.SetChecked(true)
	folChk.SetChecked(true)
}

func TestTwitchTabViewBuildPreEnabled(t *testing.T) {
	appObj := test.NewApp()
	win := appObj.NewWindow("TestPreEnabled")
	cfg := config.DefaultConfig()
	p := cfg.Platforms["twitch"]
	p.Enabled = true
	p.AccountName = "mrpoundsign"
	p.ReadRules.RoleGated = true
	p.ReadRules.Roles = []string{"mod", "broadcaster"}
	cfg.Platforms["twitch"] = p
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = session.Close() })

	tab := NewTwitchTabView(win, session)
	content := tab.Build()
	if content == nil {
		t.Fatal("expected non-nil content from TwitchTabView.Build")
	}

	if tab.statusBadge == nil || tab.statusBadge.Text != "Waiting for Stream (mrpoundsign)..." {
		t.Errorf("expected waiting badge, got %v", tab.statusBadge)
	}
}

func TestTwitchTabStatusHandler(t *testing.T) {
	appObj := test.NewApp()
	win := appObj.NewWindow("TestStatus")
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = session.Close() })

	tab := NewTwitchTabView(win, session)
	var lastStatus string
	tab.SetStatusHandler(func(msg string) {
		lastStatus = msg
	})

	_ = tab.Build()

	if tab.overrides == nil || tab.overrides.NamesSelect == nil {
		t.Fatal("expected overrides control to be initialized")
	}
	if tab.overrides.NamesSelect.Selected != "Global ("+boolOnSpeakNames+")" {
		t.Errorf("NamesSelect.Selected = %q, want %q", tab.overrides.NamesSelect.Selected, "Global ("+boolOnSpeakNames+")")
	}

	tab.overrides.NamesSelect.SetSelected(boolOffSpeakNames)
	if lastStatus != "Settings saved." {
		t.Errorf("expected 'Settings saved.', got %q", lastStatus)
	}
	if session.Config().Platforms["twitch"].Overrides.SpeakNamesMode != config.OverrideModeOff {
		t.Errorf("expected SpeakNamesMode to be 'off', got %q", session.Config().Platforms["twitch"].Overrides.SpeakNamesMode)
	}
	if speakNames, _, _, _, _, _, _ := session.Config().EffectiveChatRules("twitch"); speakNames {
		t.Error("expected EffectiveChatRules('twitch') speakNames to be false when overridden to Off")
	}
}

func TestTwitchTabOAuthGating(t *testing.T) {
	appObj := test.NewApp()
	win := appObj.NewWindow("TestOAuthGating")
	cfg := config.DefaultConfig()
	store := secrets.NewMemoryStore()
	session := app.NewSession(cfg, store, config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = session.Close() })

	tab := NewTwitchTabView(win, session)
	_ = tab.Build()

	// Initially unauthenticated: OAuth-required controls should be disabled
	if !tab.rewardEntry.Disabled() {
		t.Error("expected rewardEntry to be disabled when OAuth is not connected")
	}
	if !tab.followCheck.Disabled() {
		t.Error("expected followCheck to be disabled when OAuth is not connected")
	}
	if !tab.followTmplEntry.Disabled() {
		t.Error("expected followTmplEntry to be disabled when OAuth is not connected")
	}
	if !tab.rewardOAuthHint.Visible() {
		t.Error("expected rewardOAuthHint to be visible when OAuth is not connected")
	}
	if !tab.channelRow.Visible() || !tab.hintLabel.Visible() {
		t.Error("expected channelRow and Zero-Config hintLabel to be visible when OAuth is not connected")
	}

	// Simulate OAuth token stored with user login
	_ = store.Set("twitch_access_token", "valid_token_123")
	_ = store.Set("twitch_user_login", "mrpoundsign")
	tab.syncOAuthState()

	if tab.channelRow.Visible() || tab.hintLabel.Visible() {
		t.Error("expected channelRow and Zero-Config hintLabel to be hidden when OAuth is connected")
	}
	if tab.channelEntry.Text != "mrpoundsign" {
		t.Errorf("expected empty channelEntry to auto-fill 'mrpoundsign', got %q", tab.channelEntry.Text)
	}
	if tab.rewardEntry.Disabled() {
		t.Error("expected rewardEntry to be enabled when OAuth is connected")
	}
	if tab.followCheck.Disabled() {
		t.Error("expected followCheck to be enabled when OAuth is connected")
	}
	if tab.followTmplEntry.Disabled() {
		t.Error("expected followTmplEntry to be enabled when OAuth is connected")
	}
	if tab.rewardOAuthHint.Visible() {
		t.Error("expected rewardOAuthHint to be hidden when OAuth is connected")
	}
}

func TestTwitchTabSyncTTSState(t *testing.T) {
	appObj := test.NewApp()
	win := appObj.NewWindow("TestTTSState")
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = session.Close() })

	tab := NewTwitchTabView(win, session)
	_ = tab.Build()

	// 1. SyncTTSState(false) hides TTS speech cards completely
	tab.SyncTTSState(false)
	if tab.rulesCard.Visible() {
		t.Error("expected rulesCard to be hidden when TTS is disabled")
	}
	if tab.settingsCard.Visible() {
		t.Error("expected settingsCard to be hidden when TTS is disabled")
	}
	if tab.notifsCard.Visible() {
		t.Error("expected notifsCard to be hidden when TTS is disabled")
	}
	if tab.overridesCard.Visible() {
		t.Error("expected overridesCard to be hidden when TTS is disabled")
	}

	// 2. SyncTTSState(true) restores them
	tab.SyncTTSState(true)
	if !tab.rulesCard.Visible() {
		t.Error("expected rulesCard to be visible when TTS is enabled")
	}
	if !tab.settingsCard.Visible() {
		t.Error("expected settingsCard to be visible when TTS is enabled")
	}
	if !tab.notifsCard.Visible() {
		t.Error("expected notifsCard to be visible when TTS is enabled")
	}
	if !tab.overridesCard.Visible() {
		t.Error("expected overridesCard to be visible when TTS is enabled")
	}
}

func TestTwitchEmotePrefixStrippingControls(t *testing.T) {
	appObj := test.NewApp()
	win := appObj.NewWindow("TestEmotePrefixControls")
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = session.Close() })

	// 1. SettingsView sub-checkbox enable/disable and toggle
	sv := NewSettingsView(win, cfg, nil, nil)
	sv.SetSession(session)
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return nil, nil
	})
	_ = sv.Build()
	sv.EnsureTabBuilt(sv.rulesTabItem)
	t.Cleanup(sv.Close)

	if sv.rulesStripEmotePrefixesCheck == nil {
		t.Fatal("expected rulesStripEmotePrefixesCheck to be initialized")
	}
	if !sv.rulesStripEmotePrefixesCheck.Disabled() {
		t.Error("expected rulesStripEmotePrefixesCheck to be disabled when SpeakEmotes is false")
	}
	if !sv.rulesStripEmotePrefixesCheck.Checked {
		t.Error("expected rulesStripEmotePrefixesCheck to default to checked")
	}

	sv.rulesEmotesCheck.SetChecked(true)
	if sv.rulesStripEmotePrefixesCheck.Disabled() {
		t.Error("expected rulesStripEmotePrefixesCheck to be enabled when SpeakEmotes is true")
	}
	sv.rulesStripEmotePrefixesCheck.SetChecked(false)
	if session.Config().GlobalChatRules.StripEmotePrefixes {
		t.Error("expected GlobalChatRules.StripEmotePrefixes to be false after unchecking")
	}

	// 2. TwitchTabView PlatformOverridesControl exposes StripEmotePrefixesSelect
	tab := NewTwitchTabView(win, session)
	_ = tab.Build()
	if tab.overrides == nil || tab.overrides.StripEmotePrefixesSelect == nil {
		t.Fatal("expected StripEmotePrefixesSelect on Twitch tab overrides")
	}
	if tab.overrides.StripEmotePrefixesSelect.Disabled() {
		t.Error("expected StripEmotePrefixesSelect to be enabled when effective SpeakEmotes is true")
	}

	tab.overrides.StripEmotePrefixesSelect.SetSelected(boolOnStripEmotePrefixes)
	if session.Config().Platforms["twitch"].Overrides.StripEmotePrefixesMode != config.OverrideModeOn {
		t.Errorf("expected StripEmotePrefixesMode='on', got %q", session.Config().Platforms["twitch"].Overrides.StripEmotePrefixesMode)
	}
	if !session.Config().EffectiveStripEmotePrefixes("twitch") {
		t.Error("expected EffectiveStripEmotePrefixes('twitch') to be true")
	}

	tab.overrides.EmotesSelect.SetSelected(boolOffSpeakEmotes)
	if !tab.overrides.StripEmotePrefixesSelect.Disabled() {
		t.Error("expected StripEmotePrefixesSelect to be disabled when SpeakEmotes is overridden Off")
	}
}
