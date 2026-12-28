package ui

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/logging"
	"github.com/mrpoundsign/TownCrier/internal/streamdeck"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func TestSettingsViewBuild(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	w := app.NewWindow("Test")

	cfg := config.DefaultConfig()
	view := NewSettingsView(w, cfg, nil, nil)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{
			{ID: "mock1", Name: "Mock Speakers", IsDefault: true},
		}, nil
	})

	obj := view.Build()
	if obj == nil {
		t.Fatal("expected non-nil CanvasObject from Build()")
	}
	view.EnsureTabBuilt(view.audioDevicesTabItem)

	if view.statusLabel == nil {
		t.Error("expected statusLabel to be initialized")
	}

	if view.deviceSelect == nil {
		t.Error("expected deviceSelect to be initialized")
	}

	if len(view.deviceSelect.Options) == 0 {
		t.Error("expected at least Default Audio Device option")
	}

	if view.subTabs == nil {
		t.Fatal("expected subTabs to be initialized")
	}
	if len(view.subTabs.Items) != 8 {
		t.Errorf("expected 8 default settings sub-tabs (General, Audio & Devices, Text-to-Speech, Remote Processing, Rules & Safety, OBS & Overlays, Logs & Backups, Plugins), got %d", len(view.subTabs.Items))
	}
	if view.logsView == nil {
		t.Error("expected logsView to be initialized")
	}
	if view.uiScaleSelect == nil {
		t.Fatal("expected uiScaleSelect to be initialized")
	}
	if view.uiScaleSelect.Selected != FormatUIScaleLabel("1.0") {
		t.Errorf("expected default UI scale %q, got %q", FormatUIScaleLabel("1.0"), view.uiScaleSelect.Selected)
	}
	if minW := obj.MinSize().Width; minW > 550 {
		t.Errorf("expected SettingsView MinSize().Width <= 550 DIPs so it never forces wide OS windows, got %v", minW)
	}
}

func TestUIScaleSettingAndEnv(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestUIScale")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	_ = view.Build()

	view.uiScaleSelect.SetSelected("85%")
	if sess.Config().UIScale != "0.85" {
		t.Errorf("expected UIScale '0.85', got %q", sess.Config().UIScale)
	}
	if got := os.Getenv("FYNE_SCALE"); got != "0.85" {
		t.Errorf("expected FYNE_SCALE='0.85', got %q", got)
	}

	view.uiScaleSelect.SetSelected("125%")
	if sess.Config().UIScale != "1.25" {
		t.Errorf("expected UIScale '1.25', got %q", sess.Config().UIScale)
	}
	if got := os.Getenv("FYNE_DISABLE_DPI_DETECTION"); got != "true" {
		t.Errorf("expected FYNE_DISABLE_DPI_DETECTION='true', got %q", got)
	}
	if got := os.Getenv("FYNE_SCALE"); got != "1.25" {
		t.Errorf("expected FYNE_SCALE='1.25', got %q", got)
	}

	view.uiScaleSelect.SetSelected(FormatUIScaleLabel("auto"))
	if sess.Config().UIScale != "auto" {
		t.Errorf("expected UIScale 'auto', got %q", sess.Config().UIScale)
	}
	if got := os.Getenv("FYNE_DISABLE_DPI_DETECTION"); got != "false" {
		t.Errorf("expected FYNE_DISABLE_DPI_DETECTION='false', got %q", got)
	}
	if got := os.Getenv("FYNE_SCALE"); got != "auto" {
		t.Errorf("expected FYNE_SCALE='auto', got %q", got)
	}

	// Restore default 1.0 after test
	ApplyUIScale(appObj, "1.0")
}

func TestSettingsViewAutoSave(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestAutoSave")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	var lastStatus string
	view.SetStatusHandler(func(msg string) {
		lastStatus = msg
	})

	_ = view.Build()

	view.updateConfig(func(c *config.Config) {
		c.GlobalChatRules.SpeakNames = false
	})

	if sess.Config().GlobalChatRules.SpeakNames {
		t.Error("expected SpeakNames to be updated to false in session")
	}
	if lastStatus != "Settings saved." {
		t.Errorf("expected 'Settings saved.', got %q", lastStatus)
	}
}

func TestLaunchWindowProgressAndError(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	tracker, win := NewLaunchWindow(appObj)
	if tracker == nil || win == nil {
		t.Fatal("expected non-nil LaunchStateTracker and Window")
	}

	tracker.SetDownloadProgress(50*1024*1024, 100*1024*1024)
	if !tracker.downloadProg.Visible() {
		t.Error("expected downloadProg to be visible during download")
	}
	if tracker.downloadProg.Value != 0.5 {
		t.Errorf("expected downloadProg value 0.5, got %v", tracker.downloadProg.Value)
	}

	quitCalled := false
	tracker.ShowFatalError("Network error", "Connection refused", nil, nil, func() {
		quitCalled = true
	})
	if !tracker.actionBox.Visible() {
		t.Error("expected actionBox with Retry/Quit buttons to be visible on fatal error")
	}
	test.Tap(tracker.quitBtn)
	if !quitCalled {
		t.Error("expected onQuit callback to be invoked when Quit button is tapped")
	}
}

func waitForCondition(fn func() bool, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fn()
}

func TestModelDownloadModal_ProgressAndStep(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestModal")

	var cancelled atomic.Bool
	modal := NewModelDownloadModal(w, "Piper", 65, func() {
		cancelled.Store(true)
	})

	if modal == nil {
		t.Fatal("expected non-nil ModelDownloadModal")
	}
	if !strings.Contains(modal.stepLbl.Text, "Piper") {
		t.Errorf("expected step label to mention Piper, got %q", modal.stepLbl.Text)
	}

	modal.SetStep(2, 3, "Matcha", 40)
	if !waitForCondition(func() bool {
		return strings.Contains(modal.stepLbl.Text, "Model 2 of 3") && strings.Contains(modal.stepLbl.Text, "Matcha")
	}, time.Second) {
		t.Errorf("step text did not update, got %q", modal.stepLbl.Text)
	}

	modal.UpdateProgress(20*1024*1024, 40*1024*1024)
	if !waitForCondition(func() bool {
		return modal.progress.Value == 0.5 && strings.Contains(modal.progressLbl.Text, "50%")
	}, time.Second) {
		t.Errorf("progress did not update, got val=%v text=%q", modal.progress.Value, modal.progressLbl.Text)
	}

	test.Tap(modal.cancelBtn)
	if !waitForCondition(func() bool {
		return cancelled.Load() && modal.IsCancelling()
	}, time.Second) {
		t.Error("expected cancel callback and cancelling state after tap")
	}

	modal.Dismiss()
	if !modal.IsDismissed() {
		t.Error("expected modal to report dismissed after Dismiss()")
	}
}

func TestSettingsView_MissingModels(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestMissingModels")

	cfg := config.DefaultConfig()
	view := NewSettingsView(w, cfg, nil, nil)
	tmpDir := t.TempDir()
	view.modelDir = tmpDir

	missing := view.missingModelFamilies([]string{tts.ModelKokoro, tts.ModelPiper}, false)
	if len(missing) != 2 {
		t.Fatalf("expected 2 missing models, got %v", missing)
	}
}

func TestSettingsView_RollbackTTSConfig(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestRollback")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })
	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.modelDir = t.TempDir()
	_ = view.Build()

	// Mutate to an invalid setting
	view.updateConfig(func(c *config.Config) {
		c.TTS.EnabledModels = []string{tts.ModelPiper}
		c.TTS.Preset = tts.PresetCustom
	})

	// Rollback to kokoro
	view.rollbackTTSConfig([]string{tts.ModelKokoro}, tts.PresetFastLean, false, tts.ComputeModeCPULowRAM, 4, 12, 0)

	curCfg := sess.Config()
	if len(curCfg.TTS.EnabledModels) != 1 || curCfg.TTS.EnabledModels[0] != tts.ModelKokoro {
		t.Errorf("expected rolled back models to be [%s], got %v", tts.ModelKokoro, curCfg.TTS.EnabledModels)
	}
	if curCfg.TTS.Preset != tts.PresetFastLean {
		t.Errorf("expected rolled back preset to be %s, got %s", tts.PresetFastLean, curCfg.TTS.Preset)
	}
}

func TestSettingsView_TTSAndLoggingToggles(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestTTSLoggingToggles")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })
	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})

	var ttsToggled atomic.Bool
	view.SetTTSChangedHandler(func(enabled bool) {
		ttsToggled.Store(true)
	})

	_ = view.Build()
	view.EnsureAllTabsBuilt()

	if view.enableTTSCheck == nil {
		t.Fatal("expected enableTTSCheck to be initialized")
	}
	if !view.enableTTSCheck.Checked {
		t.Fatal("expected enableTTSCheck to be checked by default")
	}
	if len(view.subTabs.Items) != 8 {
		t.Fatalf("expected 8 subtabs initially, got %d", len(view.subTabs.Items))
	}

	// 1. SyncTTSState(false) removes Text-to-Speech and Rules & Safety subtabs, hides TTS cards,
	// while keeping shared Audio & Devices -> Output (audioCard) visible.
	view.SyncTTSState(false)
	if view.globalVoiceCard.Visible() {
		t.Error("expected globalVoiceCard to be hidden when TTS is disabled")
	}
	if !view.audioCard.Visible() {
		t.Error("expected shared audioCard (Audio & Devices -> Output) to stay visible when TTS is disabled")
	}
	if len(view.subTabs.Items) != 6 {
		t.Fatalf("expected 6 subtabs when TTS is disabled (General, Audio & Devices, Remote Processing, OBS & Overlays, Logs & Backups, Plugins), got %d", len(view.subTabs.Items))
	}

	// 2. SyncLoggingState(false) keeps Logs & Backups visible (for Backups & Recovery) while hiding Event Logs
	view.SyncLoggingState(false)
	if len(view.subTabs.Items) != 6 {
		t.Fatalf("expected 6 subtabs when TTS is disabled and Logging is disabled (General, Audio & Devices, Remote Processing, OBS & Overlays, Logs & Backups, Plugins), got %d", len(view.subTabs.Items))
	}
	if view.logsEventPage.Visible() {
		t.Error("expected logsEventPage to be hidden when Logging is disabled")
	}

	// 3. Re-enable both
	view.SyncTTSState(true)
	view.SyncLoggingState(true)
	if !view.globalVoiceCard.Visible() {
		t.Error("expected globalVoiceCard to be visible when TTS is enabled")
	}
	if !view.audioCard.Visible() {
		t.Error("expected audioCard to be visible when TTS is enabled")
	}
	if !view.logsEventPage.Visible() {
		t.Error("expected logsEventPage to be visible when Logging is re-enabled")
	}
	if len(view.subTabs.Items) != 8 {
		t.Fatalf("expected 8 subtabs when both are re-enabled, got %d", len(view.subTabs.Items))
	}

	// 4. User unchecks enableTTSCheck directly from the Application Features card
	view.enableTTSCheck.SetChecked(false)
	if !ttsToggled.Load() {
		t.Error("expected onTTSChanged callback to be called")
	}
	if sess.Config().TTS.Enabled {
		t.Error("expected session config TTS.Enabled to be false")
	}
	if view.globalVoiceCard.Visible() {
		t.Error("expected globalVoiceCard to be hidden when user unchecks enableTTSCheck")
	}
	if !view.audioCard.Visible() {
		t.Error("expected shared audioCard to remain visible when user unchecks enableTTSCheck")
	}
}

func TestSettingsView_StreamDeckOneClickInstall(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestStreamDeckInstall")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })
	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.streamDeckPluginsDir = t.TempDir()
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})

	_ = view.Build()
	view.EnsureTabBuilt(view.obsTabItem)

	if view.streamDeckInstallBtn == nil {
		t.Fatal("expected streamDeckInstallBtn to be initialized")
	}
	if streamdeck.IsPluginInstalled(view.streamDeckPluginsDir) {
		t.Fatal("expected Stream Deck plugin not installed prior to button tap")
	}
	if !strings.Contains(view.streamDeckStatusLabel.Text, "Not installed") {
		t.Errorf("expected initial status to say Not installed, got %q", view.streamDeckStatusLabel.Text)
	}

	test.Tap(view.streamDeckInstallBtn)

	if !streamdeck.IsPluginInstalled(view.streamDeckPluginsDir) {
		t.Fatal("expected Stream Deck plugin to be installed after tapping streamDeckInstallBtn")
	}
	if !strings.Contains(view.streamDeckStatusLabel.Text, "Installed Stream Deck plugin v"+streamdeck.BundledPluginVersion()) {
		t.Errorf("unexpected streamDeckStatusLabel text: %q", view.streamDeckStatusLabel.Text)
	}
	if !strings.Contains(view.streamDeckInstallBtn.Text, "Reinstall Elgato Stream Deck Plugin") {
		t.Errorf("expected button text to say Reinstall after install, got %q", view.streamDeckInstallBtn.Text)
	}

	// Simulate an outdated installed plugin version (0.9.0.0) and rebuild view to verify update prompt
	manifestPath := filepath.Join(view.streamDeckPluginsDir, streamdeck.PluginDirName, "manifest.json")
	if err := os.WriteFile(manifestPath, []byte(`{"Version":"0.9.0.0"}`), 0o600); err != nil {
		t.Fatalf("write older manifest.json: %v", err)
	}
	_ = view.Build()
	view.EnsureTabBuilt(view.obsTabItem)
	if !strings.Contains(view.streamDeckStatusLabel.Text, "update available: v0.9.0.0 -> v"+streamdeck.BundledPluginVersion()) {
		t.Errorf("expected update available status label, got %q", view.streamDeckStatusLabel.Text)
	}
	if !strings.Contains(view.streamDeckInstallBtn.Text, "Update Elgato Stream Deck Plugin to v"+streamdeck.BundledPluginVersion()) {
		t.Errorf("expected Update button label, got %q", view.streamDeckInstallBtn.Text)
	}
}

func TestSettingsAndPlatformTab_IgnoreMentionsControls(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestIgnoreMentionsControls")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	_ = view.Build()
	view.EnsureTabBuilt(view.rulesTabItem)
	view.EnsureTabBuilt(view.audioDevicesTabItem)

	if view.rulesMentionsModeSelect == nil || view.rulesAllowBroadcasterCheck == nil || view.rulesPlayAlertIgnoredMentionCheck == nil {
		t.Fatal("expected mention rule controls on SettingsView to be initialized")
	}

	// Initially "off" -> sub-checkboxes disabled
	if !view.rulesAllowBroadcasterCheck.Disabled() || !view.rulesPlayAlertIgnoredMentionCheck.Disabled() {
		t.Error("expected sub-checkboxes to be disabled when IgnoreMentionsMode is 'off'")
	}

	// Change to Ignore Replies & Starting @ Mentions
	view.rulesMentionsModeSelect.SetSelected(IgnoreMentionsOptionRepliesAndLeading)
	if sess.Config().GlobalChatRules.IgnoreMentionsMode != config.IgnoreMentionsRepliesAndLeading {
		t.Errorf("expected IgnoreMentionsMode=%q, got %q", config.IgnoreMentionsRepliesAndLeading, sess.Config().GlobalChatRules.IgnoreMentionsMode)
	}
	if view.rulesAllowBroadcasterCheck.Disabled() || view.rulesPlayAlertIgnoredMentionCheck.Disabled() {
		t.Error("expected sub-checkboxes to be enabled when IgnoreMentionsMode != 'off'")
	}

	view.rulesPlayAlertIgnoredMentionCheck.SetChecked(true)
	if !sess.Config().GlobalChatRules.PlayAlertOnIgnoredMention {
		t.Error("expected GlobalChatRules.PlayAlertOnIgnoredMention to be true")
	}

	// Also verify platform tab override controls (TwitchTabView) and dynamic Global (...) label updates
	twitchTab := NewTwitchTabView(w, sess)
	view.SetPlatformTabs(twitchTab, nil, nil, nil)
	_ = twitchTab.Build()

	if twitchTab.overrides.MentionsModeSelect.Selected != "Global (Ignore Replies & Starting @ Mentions)" {
		t.Errorf("expected Global (Ignore Replies & Starting @ Mentions), got %q", twitchTab.overrides.MentionsModeSelect.Selected)
	}
	if twitchTab.overrides.PlayAlertIgnoredMentionSelect.Selected != "Global ("+boolOnAlertMention+")" {
		t.Errorf("expected Global (%s), got %q", boolOnAlertMention, twitchTab.overrides.PlayAlertIgnoredMentionSelect.Selected)
	}

	// Changing a global rule dynamically refreshes the Global (...) label on platform tabs
	view.rulesNamesCheck.SetChecked(false)
	if twitchTab.overrides.NamesSelect.Selected != "Global ("+boolOffSpeakNames+")" {
		t.Errorf("expected NamesSelect to refresh to 'Global (%s)', got %q", boolOffSpeakNames, twitchTab.overrides.NamesSelect.Selected)
	}

	twitchTab.overrides.MentionsModeSelect.SetSelected(IgnoreMentionsOptionAll)
	twitchTab.overrides.AllowBroadcasterSelect.SetSelected(boolOffAllowBcaster)
	twitchTab.overrides.PlayAlertIgnoredMentionSelect.SetSelected(boolOnAlertMention)

	mode, allowBroadcaster, playAlert := sess.Config().EffectiveMentionRules("twitch")
	if mode != config.IgnoreMentionsAll || allowBroadcaster || !playAlert {
		t.Errorf("expected twitch override (all, false, true), got (%q, %v, %v)", mode, allowBroadcaster, playAlert)
	}
}

func TestSettingsView_TranslationTabAndOverrides(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestTranslationTab")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	twitchTab := NewTwitchTabView(w, sess)
	view.SetPlatformTabs(twitchTab, nil, nil, nil)
	_ = view.Build()
	view.EnsureTabBuilt(view.translationTabItem)
	view.EnsureTabBuilt(view.audioDevicesTabItem)
	view.EnsureTabBuilt(view.twitchSettingsItem)

	// Initially Translation is disabled -> 5 sub-tabs (General, TTS, Twitch, Rules, Event Logs)
	if view.enableTranslationCheck == nil || view.enableTranslationCheck.Checked {
		t.Fatal("expected enableTranslationCheck to be unchecked by default")
	}

	// Enable Chat Translation -> adds Translation sub-tab and updates Twitch override Global label
	view.enableTranslationCheck.SetChecked(true)
	if !sess.Config().Translation.Enabled {
		t.Error("expected Translation.Enabled to be true")
	}
	hasTranslationTab := slices.Contains(view.subTabs.Items, view.translationTabItem)
	if !hasTranslationTab {
		t.Error("expected Translation sub-tab to be visible when Translation is enabled")
	}
	if twitchTab.overrides.TranslateSelect.Selected != "Global ("+boolOnTranslateChat+")" {
		t.Errorf("expected Twitch TranslateSelect 'Global (%s)', got %q", boolOnTranslateChat, twitchTab.overrides.TranslateSelect.Selected)
	}

	// Default provider is MyMemory Translated API
	if !strings.Contains(view.translationLimitLabel.Text, "MyMemory") {
		t.Errorf("expected default translationLimitLabel to describe MyMemory limits, got %q", view.translationLimitLabel.Text)
	}
	if view.translationKeyLink == nil || !strings.Contains(view.translationKeyLink.Text, "MyMemory") {
		t.Errorf("expected default translationKeyLink to reference MyMemory")
	}
	if view.translationTOSLink == nil || !strings.Contains(view.translationTOSLink.Text, "MyMemory") {
		t.Errorf("expected default translationTOSLink to reference MyMemory")
	}
	view.translationEmailEntry.SetText("streamer@example.com")
	if sess.Config().Translation.ContactEmail != "streamer@example.com" {
		t.Errorf("expected ContactEmail 'streamer@example.com', got %q", sess.Config().Translation.ContactEmail)
	}
	if !strings.Contains(view.translationLimitLabel.Text, "10x Email Quota Active") {
		t.Errorf("expected translationLimitLabel to reflect 10x email quota, got %q", view.translationLimitLabel.Text)
	}

	// Change Target Language to Tagalog (Filipino) (tl) and Routing Mode to Round-Robin
	view.translationTargetSelect.SetSelected("Tagalog (Filipino) (tl)")
	if sess.Config().Translation.TargetLang != "tl" {
		t.Errorf("expected TargetLang 'tl', got %q", sess.Config().Translation.TargetLang)
	}

	view.translationRoutingSelect.SetSelected(TranslationRoutingOptionRoundRobin)
	if sess.Config().Translation.RoutingMode != config.TranslationRoutingRoundRobin {
		t.Errorf("expected RoutingMode %q, got %q", config.TranslationRoutingRoundRobin, sess.Config().Translation.RoutingMode)
	}

	if view.translationChimeCheck == nil || !view.translationChimeCheck.Checked {
		t.Error("expected translationChimeCheck to be checked by default")
	}
	view.translationChimeCheck.SetChecked(false)
	if sess.Config().Translation.PlayChimeBeforeSpeak {
		t.Error("expected PlayChimeBeforeSpeak=false after unchecking")
	}

	if view.translationNodesBox == nil || len(view.translationNodesBox.Objects) != len(config.AllTranslationProviders) {
		t.Errorf("expected %d provider node rows, got %d", len(config.AllTranslationProviders), len(view.translationNodesBox.Objects))
	}

	// By default, no provider drawer is open and test button says "Test Translation Chain"
	if view.translationConfigDrawer == nil || view.translationConfigDrawer.Visible() {
		t.Error("expected translationConfigDrawer to be hidden by default until Configure is clicked")
	}
	if view.translationTestBtn == nil || view.translationTestBtn.Text != "Test Translation Chain" {
		t.Errorf("expected default test button text 'Test Translation Chain', got %q", view.translationTestBtn.Text)
	}

	view.translationProviderSelect.SetSelected("Local LLM (Ollama / OpenAI API)")
	if view.selectedTranslationProvider() != config.TranslationProviderOllama {
		t.Errorf("expected selectedTranslationProvider %q, got %q", config.TranslationProviderOllama, view.selectedTranslationProvider())
	}
	if !view.translationConfigDrawer.Visible() {
		t.Error("expected translationConfigDrawer to be visible when configuring a provider")
	}
	if !strings.Contains(view.translationTestBtn.Text, "Local LLM") {
		t.Errorf("expected test button to target Local LLM while configuring, got %q", view.translationTestBtn.Text)
	}
	if !strings.Contains(view.translationLimitLabel.Text, "Local LLM") {
		t.Errorf("expected translationLimitLabel to describe Local LLM limits, got %q", view.translationLimitLabel.Text)
	}

	// Clicking "Done Configuring" closes the drawer and resets the test button to "Test Translation Chain"
	view.translationDoneConfigBtn.OnTapped()
	if view.translationConfigDrawer.Visible() {
		t.Error("expected translationConfigDrawer to hide after clicking Done Configuring")
	}
	if view.translationTestBtn.Text != "Test Translation Chain" {
		t.Errorf("expected test button text 'Test Translation Chain' after Done, got %q", view.translationTestBtn.Text)
	}

	// Override Twitch translation to Off
	twitchTab.overrides.TranslateSelect.SetSelected(boolOffTranslateChat)
	if sess.Config().EffectiveTranslationEnabled("twitch") {
		t.Error("expected EffectiveTranslationEnabled('twitch') to be false after override")
	}
	if !sess.Config().EffectiveTranslationEnabled("youtube") {
		t.Error("expected EffectiveTranslationEnabled('youtube') to inherit global true")
	}
}

func TestSettingsView_VoiceReplacementWizard(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestVoiceReplacementWizard")

	cfg := config.DefaultConfig()
	cfg.TTS.Preset = tts.PresetCustom
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro, tts.ModelSupertonic}
	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.GlobalChatRules.DefaultSpeed = 1.0
	cfg.Viewers["twitch:alice"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "alice",
		Voice:    "supertonic:m2",
		Speed:    1.15,
	}
	twitchCfg := cfg.Platforms["twitch"]
	twitchCfg.Overrides.VoiceOverrideMode = config.OverrideModeCustom
	twitchCfg.Overrides.DefaultVoice = "supertonic:f2"
	cfg.Platforms["twitch"] = twitchCfg

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })
	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.modelDir = t.TempDir()
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	twitchTab := NewTwitchTabView(w, sess)
	view.SetPlatformTabs(twitchTab, nil, nil, nil)

	var modelsChangedCount int
	view.SetModelsChangedHandler(func() {
		modelsChangedCount++
	})

	_ = view.Build()
	view.EnsureTabBuilt(view.ttsTabItem)

	superChk := view.modelChecks[tts.ModelSupertonic]
	if superChk == nil || !superChk.Checked {
		t.Fatal("expected supertonic checkbox to be checked initially")
	}

	// 1. Unchecking in-use Supertonic pack opens the VoiceReplacementWizard and keeps checkbox checked while open
	superChk.SetChecked(false)
	wiz := view.activeReplacementWizard
	if wiz == nil {
		t.Fatal("expected activeReplacementWizard to be opened when unchecking in-use model pack")
	}
	if !superChk.Checked {
		t.Error("expected supertonic checkbox to stay checked until wizard is confirmed")
	}
	if len(wiz.usages) != 3 {
		t.Fatalf("expected 3 affected voice usages (global, viewer alice, twitch override), got %d", len(wiz.usages))
	}

	// 2. Cancelling the wizard leaves config and enabled model packs untouched
	test.Tap(wiz.cancelBtn)
	if view.activeReplacementWizard != nil {
		t.Error("expected activeReplacementWizard to be nil after cancel")
	}
	if !slices.Contains(sess.Config().TTS.EnabledModels, tts.ModelSupertonic) {
		t.Error("expected supertonic to remain enabled after cancelling wizard")
	}
	if sess.Config().GlobalChatRules.DefaultVoice != "supertonic:f1" {
		t.Errorf("expected Global Default Voice to remain supertonic:f1, got %q", sess.Config().GlobalChatRules.DefaultVoice)
	}

	// 3. Uncheck again, use SetBulkVoice("af_bella", 1.1) + Clear Overrides, then Confirm
	superChk.SetChecked(false)
	wiz = view.activeReplacementWizard
	if wiz == nil {
		t.Fatal("expected activeReplacementWizard on second uncheck")
	}
	wiz.SetBulkVoice("af_bella", 1.1)
	if wiz.clearOverridesBtn == nil {
		t.Fatal("expected clearOverridesBtn to be present when viewer/platform overrides exist")
	}
	test.Tap(wiz.clearOverridesBtn)
	test.Tap(wiz.confirmBtn)

	if superChk.Checked {
		t.Error("expected supertonic checkbox to be unchecked after confirming wizard")
	}
	updatedCfg := sess.Config()
	if slices.Equal(updatedCfg.TTS.EnabledModels, []string{tts.ModelKokoro}) == false {
		t.Errorf("expected EnabledModels=[kokoro], got %v", updatedCfg.TTS.EnabledModels)
	}
	if updatedCfg.GlobalChatRules.DefaultVoice != "af_bella" {
		t.Errorf("expected Global Default Voice reassigned to af_bella, got %q", updatedCfg.GlobalChatRules.DefaultVoice)
	}
	if _, exists := updatedCfg.Viewers["twitch:alice"]; exists {
		t.Error("expected alice viewer override to be cleared and removed")
	}
	if updatedCfg.Platforms["twitch"].Overrides.VoiceOverrideMode != config.OverrideModeGlobal {
		t.Errorf("expected Twitch voice override to reset to global, got %q", updatedCfg.Platforms["twitch"].Overrides.VoiceOverrideMode)
	}
	if view.globalVoiceField.VoiceID() != "af_bella" {
		t.Errorf("expected SettingsView globalVoiceField to refresh to af_bella, got %q", view.globalVoiceField.VoiceID())
	}
	if modelsChangedCount == 0 {
		t.Error("expected onModelsChanged callback to fire after wizard confirmation")
	}

	// 4. Attempting to uncheck the last remaining model pack (Kokoro) blocks immediately without opening the wizard
	kokoroChk := view.modelChecks[tts.ModelKokoro]
	kokoroChk.SetChecked(false)
	if !kokoroChk.Checked {
		t.Error("expected last remaining model pack checkbox to remain checked")
	}
	if view.activeReplacementWizard != nil {
		t.Error("expected wizard NOT to open when no other model packs remain enabled")
	}

	// 5. Switching to Fast & Lean preset (which enables only Supertonic and disables Kokoro) opens the wizard for af_bella
	fastPreset := tts.PresetByID(tts.PresetFastLean)
	view.presetSelect.SetSelected(fastPreset.Label)
	wiz = view.activeReplacementWizard
	if wiz == nil {
		t.Fatal("expected activeReplacementWizard to open when switching to preset that disables in-use Kokoro pack")
	}
	// Default replacement voice for Fast & Lean (Supertonic) should be supertonic:f1
	test.Tap(wiz.confirmBtn)

	finalCfg := sess.Config()
	if finalCfg.TTS.Preset != tts.PresetFastLean {
		t.Errorf("expected Preset=%q after confirming preset wizard, got %q", tts.PresetFastLean, finalCfg.TTS.Preset)
	}
	if finalCfg.GlobalChatRules.DefaultVoice != "supertonic:f1" {
		t.Errorf("expected Global Default Voice reassigned to supertonic:f1, got %q", finalCfg.GlobalChatRules.DefaultVoice)
	}
}

func TestBackupImportDialogFlow(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	win := fyneApp.NewWindow("Test Backup Import")

	baseCfg := config.DefaultConfig()
	baseCfg.Audio.DeviceName = "Local OBS Cable"
	baseCfg.Viewers["twitch:local_viewer"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "local_viewer",
		Voice:    "supertonic:m1",
		Speed:    1.0,
	}

	cStore := config.NewMemoryStore(baseCfg)
	sess := app.NewSession(baseCfg, secrets.NewMemoryStore(), cStore)
	defer func() { _ = sess.Close() }()

	incoming := config.DefaultConfig()
	incoming.Audio.DeviceName = "Other PC Device"
	incoming.Viewers["youtube:remote_viewer"] = config.ViewerConfig{
		Platform: "youtube",
		UserID:   "remote_viewer",
		Voice:    "kokoro:af_bella",
		Speed:    1.2,
	}
	incoming.Safety.BlockedWords = []string{"imported_badword"}
	incoming.Bots.CustomBots = []string{"imported_bot"}

	rawBytes, err := config.ExportBackup(incoming, "0.0.9")
	if err != nil {
		t.Fatalf("ExportBackup failed: %v", err)
	}
	bundle, err := config.ParseBackup(rawBytes)
	if err != nil {
		t.Fatalf("ParseBackup failed: %v", err)
	}

	var appliedCfg *config.Config
	var modelsChangedFlag bool
	var statusMsg string

	dlg := NewBackupArchiveImportDialog(win, sess, &BackupArchive{Bundle: bundle}, "test-backup.json", func(newCfg *config.Config, modelsChanged bool) {
		appliedCfg = newCfg
		modelsChangedFlag = modelsChanged
	}, func(msg string) {
		statusMsg = msg
	})

	// Uncheck BlockedAndBotsCheck so only Viewers/Rules/LiveLogs/Translation merge
	dlg.BlockedAndBotsCheck.SetChecked(false)
	test.Tap(dlg.ImportBtn)

	if appliedCfg == nil {
		t.Fatal("expected onApply callback to receive merged config")
	}
	if !modelsChangedFlag {
		t.Error("expected modelsChangedFlag=true because kokoro model was auto-enabled for imported viewer")
	}
	if appliedCfg.Audio.DeviceName != "Local OBS Cable" {
		t.Errorf("expected local audio device preserved, got %q", appliedCfg.Audio.DeviceName)
	}
	if _, ok := appliedCfg.Viewers["twitch:local_viewer"]; !ok {
		t.Error("expected local_viewer preserved in selective merge")
	}
	if _, ok := appliedCfg.Viewers["youtube:remote_viewer"]; !ok {
		t.Error("expected remote_viewer added in selective merge")
	}
	if len(appliedCfg.Safety.BlockedWords) != 0 {
		t.Errorf("expected BlockedWords not merged when checkbox unchecked, got %v", appliedCfg.Safety.BlockedWords)
	}
	if !strings.Contains(statusMsg, "Configuration backup imported") {
		t.Errorf("unexpected status message: %q", statusMsg)
	}
}

func TestWriteSupportBackupZipAndDialog(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	win := fyneApp.NewWindow("Test Support Backup")
	tmpDir := t.TempDir()

	baseCfg := config.DefaultConfig()
	baseCfg.WebSocket.AuthToken = "secret-ws-token-must-not-appear"
	baseCfg.Translation.APIKey = "secret-api-key-must-not-appear"

	cStore := config.NewMemoryStore(baseCfg)
	sess := app.NewSession(baseCfg, secrets.NewMemoryStore(), cStore)
	defer func() { _ = sess.Close() }()

	// Attach a temporary SQLite event log database with an entry
	dbPath := filepath.Join(tmpDir, "events.db")
	sqlBackend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlBackend)
	sess.SetEventLogger(logMgr)
	if err := logMgr.Append(context.Background(), &eventlog.Entry{
		ID:       "ev-support-1",
		Platform: "twitch",
		Channel:  "streamer",
		Kind:     "message",
		UserID:   "u1",
		UserName: "alice",
		RawText:  "support test message",
		Outcome:  eventlog.OutcomeSpoken,
	}); err != nil {
		t.Fatalf("logMgr.Append: %v", err)
	}

	// Create a temporary log file
	logFile := filepath.Join(tmpDir, "towncrier.log")
	if err := os.WriteFile(logFile, []byte("2026/11/08 18:00:00 test log line\n"), 0o600); err != nil {
		t.Fatalf("write test log file: %v", err)
	}

	dlg := NewSupportBackupDialog(win, sess, nil)
	if dlg.IncludeLogsCheck.Checked {
		t.Error("expected IncludeLogsCheck to be unchecked by default")
	}
	if !dlg.IncludeConfigCheck.Checked || !dlg.IncludeDBCheck.Checked {
		t.Error("expected IncludeConfigCheck and IncludeDBCheck to be checked by default")
	}
	dlg.IncludeLogsCheck.SetChecked(true)
	dlg.NotesEntry.SetText("Steps to reproduce: clicked test button")
	opts := dlg.Options()
	opts.LogFilePath = logFile

	var buf bytes.Buffer
	files, err := WriteSupportBackupZip(&buf, sess, opts)
	if err != nil {
		t.Fatalf("WriteSupportBackupZip failed: %v", err)
	}

	expectedFiles := []string{
		"support-notes.txt",
		"config-backup.json",
		"towncrier.log",
		"events.db",
		"support-manifest.json",
	}
	if !slices.Equal(files, expectedFiles) {
		t.Fatalf("expected archived files %v, got %v", expectedFiles, files)
	}

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}

	foundEntries := make(map[string]string)
	for _, zf := range zr.File {
		rc, openErr := zf.Open()
		if openErr != nil {
			t.Fatalf("open zip entry %s: %v", zf.Name, openErr)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		foundEntries[zf.Name] = string(b)
	}

	if strings.Contains(foundEntries["config-backup.json"], "secret-ws-token-must-not-appear") ||
		strings.Contains(foundEntries["config-backup.json"], "secret-api-key-must-not-appear") {
		t.Error("expected secrets to be scrubbed from config-backup.json in support zip")
	}
	if !strings.Contains(foundEntries["support-notes.txt"], "Steps to reproduce: clicked test button") {
		t.Errorf("unexpected support-notes.txt content: %q", foundEntries["support-notes.txt"])
	}
	if !strings.Contains(foundEntries["towncrier.log"], "test log line") {
		t.Errorf("unexpected towncrier.log content: %q", foundEntries["towncrier.log"])
	}
	if len(foundEntries["events.db"]) == 0 {
		t.Error("expected non-empty events.db snapshot in support zip")
	}

	// Verify round-trip parsing of the .zip archive via ParseBackupArchiveBytes & NewBackupArchiveImportDialog
	arch, err := ParseBackupArchiveBytes(buf.Bytes())
	if err != nil {
		t.Fatalf("ParseBackupArchiveBytes failed: %v", err)
	}
	if arch.Bundle == nil || len(arch.DatabaseBytes) == 0 {
		t.Fatalf("expected parsed archive to contain both Config bundle and DatabaseBytes")
	}
	impDlg := NewBackupArchiveImportDialog(win, sess, arch, "towncrier-backup-2026-11-08-190000-v0.0.9.zip", nil, nil)
	if impDlg.RestoreDBCheck == nil || !impDlg.RestoreDBCheck.Checked {
		t.Error("expected RestoreDBCheck to be present and checked by default for .zip containing events.db")
	}
	if _, err := impDlg.TriggerImport(); err != nil {
		t.Fatalf("impDlg.TriggerImport on .zip archive failed: %v", err)
	}
}

func TestSupportBackupIncludesRotatedLogs(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("TestSupportBackupRotatedLogs")
	defer win.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "towncrier.log")
	if err := os.WriteFile(logFile, []byte("2026/12/04 06:00:00 active log\n"), 0o600); err != nil {
		t.Fatalf("write active log: %v", err)
	}
	rotatedName := "towncrier-2026-12-03T12-00-00.000.zip"
	rotatedPath := filepath.Join(tmpDir, rotatedName)
	var rotatedBuf bytes.Buffer
	rzw := zip.NewWriter(&rotatedBuf)
	rfw, err := rzw.Create("towncrier-2026-12-03T12-00-00.000.log")
	if err != nil {
		t.Fatalf("create inner zip entry: %v", err)
	}
	if _, err := rfw.Write([]byte("2026/12/03 12:00:00 older rotated log\n")); err != nil {
		t.Fatalf("write inner zip entry: %v", err)
	}
	if err := rzw.Close(); err != nil {
		t.Fatalf("close inner zip: %v", err)
	}
	if err := os.WriteFile(rotatedPath, rotatedBuf.Bytes(), 0o600); err != nil {
		t.Fatalf("write rotated zip: %v", err)
	}

	if _, err := logging.Init(logFile); err != nil {
		t.Fatalf("logging.Init: %v", err)
	}
	defer logging.Close()

	dlg := NewSupportBackupDialog(win, sess, nil)
	if !strings.Contains(dlg.IncludeLogsCheck.Text, "towncrier.log + 1 archived") {
		t.Errorf("expected checkbox label to mention 1 archived log, got %q", dlg.IncludeLogsCheck.Text)
	}

	var buf bytes.Buffer
	files, err := WriteSupportBackupZip(&buf, sess, SupportBackupOptions{
		IncludeConfig: true,
		IncludeLogs:   true,
		LogFilePath:   logFile,
	})
	if err != nil {
		t.Fatalf("WriteSupportBackupZip failed: %v", err)
	}

	expectedRotatedEntry := "logs/" + rotatedName
	if !slices.Contains(files, "towncrier.log") || !slices.Contains(files, expectedRotatedEntry) {
		t.Fatalf("expected active and rotated logs in %v", files)
	}

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	var foundRotatedMethod uint16
	var foundRotatedBytes []byte
	for _, zf := range zr.File {
		if zf.Name == expectedRotatedEntry {
			foundRotatedMethod = zf.Method
			rc, openErr := zf.Open()
			if openErr != nil {
				t.Fatalf("open rotated entry: %v", openErr)
			}
			foundRotatedBytes, _ = io.ReadAll(rc)
			_ = rc.Close()
		}
	}
	if foundRotatedMethod != zip.Store {
		t.Errorf("expected zip.Store for nested .zip archive, got method %d", foundRotatedMethod)
	}
	if !bytes.Equal(foundRotatedBytes, rotatedBuf.Bytes()) {
		t.Errorf("archived rotated zip bytes mismatch")
	}

	arch, err := ParseBackupArchiveBytes(buf.Bytes())
	if err != nil {
		t.Fatalf("ParseBackupArchiveBytes: %v", err)
	}
	if !arch.HasLogFile {
		t.Error("expected arch.HasLogFile=true")
	}
}

func TestParseBackupArchiveBytes_RejectsOversizedZipEntry(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("config-backup.json")
	if err != nil {
		t.Fatalf("zip.Create failed: %v", err)
	}
	// Write slightly over maxBackupConfigBytes of zeros (compresses to ~17 KB in memory).
	oversized := make([]byte, maxBackupConfigBytes+1024)
	if _, err := w.Write(oversized); err != nil {
		t.Fatalf("zip entry write failed: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close failed: %v", err)
	}

	if _, err := ParseBackupArchiveBytes(buf.Bytes()); err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("expected oversized zip entry error, got %v", err)
	}
}

func TestSettingsView_CoalesceConsecutiveSpeakerControls(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestCoalesceControls")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.modelDir = t.TempDir()
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	twitchTab := NewTwitchTabView(w, sess)
	view.SetPlatformTabs(twitchTab, nil, nil, nil)

	_ = view.Build()
	view.EnsureTabBuilt(view.rulesTabItem)
	view.EnsureTabBuilt(view.twitchSettingsItem)

	if view.rulesCoalesceSelect == nil {
		t.Fatal("expected rulesCoalesceSelect to be initialized")
	}
	if view.rulesCoalesceSelect.Selected != "20 seconds (Default)" {
		t.Fatalf("expected default rulesCoalesceSelect=%q, got %q", "20 seconds (Default)", view.rulesCoalesceSelect.Selected)
	}

	// Selecting "30 seconds" updates config
	view.rulesCoalesceSelect.SetSelected("30 seconds")
	if sess.Config().GlobalChatRules.CoalesceConsecutiveSeconds != 30 {
		t.Fatalf("expected CoalesceConsecutiveSeconds=30, got %d", sess.Config().GlobalChatRules.CoalesceConsecutiveSeconds)
	}

	// Selecting "Off (Always Speak Name)" sets -1 in config and 0 effective
	view.rulesCoalesceSelect.SetSelected("Off (Always Speak Name)")
	if sess.Config().GlobalChatRules.CoalesceConsecutiveSeconds != -1 {
		t.Fatalf("expected CoalesceConsecutiveSeconds=-1 when Off selected, got %d", sess.Config().GlobalChatRules.CoalesceConsecutiveSeconds)
	}
	if sess.Config().EffectiveCoalesceSeconds("twitch") != 0 {
		t.Fatalf("expected EffectiveCoalesceSeconds('twitch')=0 when Off selected")
	}

	// Unchecking SpeakNames disables rulesCoalesceSelect and platform CoalesceSelect (when inheriting global)
	view.rulesNamesCheck.SetChecked(false)
	if !view.rulesCoalesceSelect.Disabled() {
		t.Fatal("expected rulesCoalesceSelect to be disabled when rulesNamesCheck is unchecked")
	}
	if !twitchTab.overrides.CoalesceSelect.Disabled() {
		t.Fatal("expected twitch CoalesceSelect to be disabled when global SpeakNames is off and inherited")
	}

	// Re-check SpeakNames and set platform override on Twitch to 15s
	view.rulesNamesCheck.SetChecked(true)
	view.rulesCoalesceSelect.SetSelected("20 seconds (Default)")
	if view.rulesCoalesceSelect.Disabled() {
		t.Fatal("expected rulesCoalesceSelect to be enabled when rulesNamesCheck is checked")
	}

	twitchTab.overrides.CoalesceSelect.SetSelected("15 seconds")
	if sess.Config().EffectiveCoalesceSeconds("twitch") != 15 {
		t.Fatalf("expected EffectiveCoalesceSeconds('twitch')=15 after override, got %d", sess.Config().EffectiveCoalesceSeconds("twitch"))
	}
	if sess.Config().EffectiveCoalesceSeconds("youtube") != 20 {
		t.Fatalf("expected EffectiveCoalesceSeconds('youtube')=20 inheriting global, got %d", sess.Config().EffectiveCoalesceSeconds("youtube"))
	}
}

func TestSettingsView_MicGateControls(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestMicGateControls")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.modelDir = t.TempDir()
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Shure MV7", IsDefault: true}}, nil
	})

	_ = view.Build()
	view.EnsureTabBuilt(view.audioDevicesTabItem)
	view.EnsureTabBuilt(view.ttsTabItem)

	if view.micGateModeSelect == nil || view.micDeviceSelect == nil {
		t.Fatal("expected micGateModeSelect and micDeviceSelect to be initialized")
	}
	// Shared Microphone Input stays enabled when MicGateMode is Off (it also serves Whisper STT),
	// while gate threshold & duck sliders remain disabled.
	if view.micDeviceSelect.Disabled() {
		t.Fatal("expected shared micDeviceSelect to remain enabled when MicGateMode is Off")
	}
	if !view.micThresholdSlider.Disabled() || !view.micDuckSlider.Disabled() {
		t.Fatal("expected mic threshold & duck sliders to be disabled when MicGateMode is Off")
	}

	// Switch to Duck mode
	view.micGateModeSelect.SetSelected(FormatMicGateModeLabel(config.MicGateModeDuck))
	if sess.Config().Audio.MicGateMode != config.MicGateModeDuck {
		t.Fatalf("expected MicGateMode=%q, got %q", config.MicGateModeDuck, sess.Config().Audio.MicGateMode)
	}
	if view.micThresholdSlider.Disabled() || view.micDuckSlider.Disabled() {
		t.Fatal("expected mic threshold & duck sliders to be enabled in Duck mode")
	}

	// Select capture device and adjust sliders
	view.micDeviceSelect.SetSelected("Shure MV7")
	if sess.Config().Audio.MicDeviceID != "mic1" || sess.Config().Audio.MicDeviceName != "Shure MV7" {
		t.Fatalf("unexpected MicDevice config: id=%q name=%q", sess.Config().Audio.MicDeviceID, sess.Config().Audio.MicDeviceName)
	}

	view.micDuckSlider.SetValue(35)
	if sess.Config().Audio.MicDuckLevel != 0.35 {
		t.Fatalf("expected MicDuckLevel=0.35, got %v", sess.Config().Audio.MicDuckLevel)
	}

	// Switch to Pause mode -> duck slider disabled, device & threshold enabled
	if FormatMicGateModeLabel(config.MicGateModePause) != MicGateLabelPause {
		t.Fatalf("unexpected pause mode label: %q", FormatMicGateModeLabel(config.MicGateModePause))
	}
	if ParseMicGateModeLabel("Pause Speech Between Clauses While Speaking") != config.MicGateModePause {
		t.Fatal("expected legacy pause label to parse to MicGateModePause")
	}
	view.micGateModeSelect.SetSelected(FormatMicGateModeLabel(config.MicGateModePause))
	if sess.Config().Audio.MicGateMode != config.MicGateModePause {
		t.Fatalf("expected MicGateMode=%q, got %q", config.MicGateModePause, sess.Config().Audio.MicGateMode)
	}
	if !view.micDuckSlider.Disabled() {
		t.Fatal("expected micDuckSlider to be disabled in Pause mode")
	}
}

func TestSettingsView_VoiceModelUpdateDetection(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("Test Voice Model Updates")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	baseTmp := t.TempDir()
	kokoroDir := baseTmp + "/kokoro-en"
	// Create a legacy Kokoro v0.19 voices.bin (~5.75MB without lexicon) so local update detection triggers
	_ = os.MkdirAll(kokoroDir, 0755)
	_ = os.WriteFile(kokoroDir+"/voices.bin", make([]byte, 5750784), 0600)

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetModelDir(kokoroDir)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })

	_ = view.Build()
	view.EnsureTabBuilt(view.ttsTabItem)

	if view.checkModelUpdatesBtn == nil || view.updateModelsBtn == nil {
		t.Fatal("expected checkModelUpdatesBtn and updateModelsBtn to be initialized")
	}
	if view.updateModelsBtn.Disabled() {
		t.Fatal("expected updateModelsBtn to be enabled when legacy Kokoro v0.19 model is detected")
	}
	if !strings.Contains(view.modelChecks[tts.ModelKokoro].Text, "Update Available") {
		t.Fatalf("expected Kokoro check label to indicate Update Available, got %q", view.modelChecks[tts.ModelKokoro].Text)
	}
}

func TestSettingsView_GranularWebServerAndOverlayToggles(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("Test Granular Web Server Toggles")

	cfg := config.DefaultConfig()
	if !cfg.WebSocket.Enabled {
		t.Fatal("expected DefaultConfig().WebSocket.Enabled to be true (localhost-only by default)")
	}
	cfg.WebSocket.Enabled = false
	cfg.WebSocket.Port = 0
	// Ensure no connectors start when sess.Start() is called
	for k, p := range cfg.Platforms {
		p.Enabled = false
		cfg.Platforms[k] = p
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	if err := sess.Start(); err != nil {
		t.Fatalf("sess.Start failed: %v", err)
	}

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	_ = view.Build()
	view.EnsureTabBuilt(view.obsTabItem)

	// 1. All 3 toggles are off by default -> server is stopped, all sections hidden
	if sess.WSServer().IsRunning() {
		t.Fatal("expected WSServer not to be running when all 3 toggles are off")
	}
	if view.wsTTSOverlaySection.Visible() || view.wsChatOverlaySection.Visible() || view.wsControlSection.Visible() || view.wsNetSection.Visible() || view.wsPluginOverlaysSection.Visible() {
		t.Fatal("expected all overlay/control/network/plugin sections to be hidden when all 3 toggles are off")
	}

	// 2. Enable TTS Overlay -> server starts, only wsTTSOverlaySection and wsNetSection are visible
	view.wsTTSOverlayCheck.SetChecked(true)
	if !sess.WSServer().IsRunning() {
		t.Fatal("expected WSServer to start when wsTTSOverlayCheck is checked")
	}
	if !view.wsTTSOverlaySection.Visible() || !view.wsNetSection.Visible() {
		t.Fatal("expected wsTTSOverlaySection and wsNetSection to be visible when TTS Overlay is enabled")
	}
	if view.wsChatOverlaySection.Visible() || view.wsControlSection.Visible() {
		t.Fatal("expected wsChatOverlaySection and wsControlSection to remain hidden")
	}

	// 3. Enable Chat Overlay -> wsChatOverlaySection becomes visible too
	view.wsChatOverlayCheck.SetChecked(true)
	if !view.wsChatOverlaySection.Visible() {
		t.Fatal("expected wsChatOverlaySection to be visible when Chat Overlay is enabled")
	}
	if view.wsChatOverlaySummaryCheck == nil || view.wsChatOverlaySummaryCheck.Checked {
		t.Fatal("expected wsChatOverlaySummaryCheck to default to unchecked (false)")
	}
	if view.wsChatOverlayPresetSelect == nil || len(view.wsChatOverlayPresetSelect.Options) < 2 {
		t.Fatalf("expected wsChatOverlayPresetSelect to contain saved presets, got %v", view.wsChatOverlayPresetSelect)
	}
	if view.wsChatOverlayFadeSelect == nil || view.wsChatOverlayFadeSelect.Selected != "Never Fade (Default)" {
		t.Fatalf("expected wsChatOverlayFadeSelect to default to 'Never Fade (Default)', got %v", view.wsChatOverlayFadeSelect)
	}
	view.wsChatOverlayFadeSelect.SetSelected("30 seconds")
	if sess.Config().WebSocket.ChatOverlayFadeSeconds != 30 {
		t.Fatalf("expected ChatOverlayFadeSeconds=30, got %d", sess.Config().WebSocket.ChatOverlayFadeSeconds)
	}
	view.wsChatOverlayFadeSelect.SetSelected("Never Fade (Default)")
	if sess.Config().WebSocket.ChatOverlayFadeSeconds != 0 {
		t.Fatalf("expected ChatOverlayFadeSeconds=0, got %d", sess.Config().WebSocket.ChatOverlayFadeSeconds)
	}
	view.wsChatOverlayPresetSelect.SetSelected("All Events")
	if sess.Config().WebSocket.ChatOverlayPresetID != "default-all-events" {
		t.Fatalf("expected ChatOverlayPresetID='default-all-events', got %q", sess.Config().WebSocket.ChatOverlayPresetID)
	}
	view.wsChatOverlaySummaryCheck.SetChecked(true)
	if !sess.Config().WebSocket.ChatOverlayShowSummary {
		t.Fatal("expected ChatOverlayShowSummary to be true after checking wsChatOverlaySummaryCheck")
	}
	if view.wsChatOverlaySummaryPosSelect == nil || view.wsChatOverlaySummaryPosSelect.Selected != "Bottom (Default)" {
		t.Fatalf("expected wsChatOverlaySummaryPosSelect to default to 'Bottom (Default)', got %v", view.wsChatOverlaySummaryPosSelect)
	}
	view.wsChatOverlaySummaryPosSelect.SetSelected("Top")
	if sess.Config().WebSocket.ChatOverlaySummaryPosition != config.SummaryPositionTop {
		t.Fatalf("expected ChatOverlaySummaryPosition=%q, got %q", config.SummaryPositionTop, sess.Config().WebSocket.ChatOverlaySummaryPosition)
	}
	view.wsChatOverlaySummaryPosSelect.SetSelected("Bottom (Default)")
	if sess.Config().WebSocket.ChatOverlaySummaryPosition != config.SummaryPositionBottom {
		t.Fatalf("expected ChatOverlaySummaryPosition=%q, got %q", config.SummaryPositionBottom, sess.Config().WebSocket.ChatOverlaySummaryPosition)
	}
	if view.wsChatOverlayScrollDirSelect == nil || view.wsChatOverlayScrollDirSelect.Selected != "Scroll Up (Newest at Bottom)" {
		t.Fatalf("expected wsChatOverlayScrollDirSelect to default to 'Scroll Up (Newest at Bottom)', got %v", view.wsChatOverlayScrollDirSelect)
	}
	view.wsChatOverlayScrollDirSelect.SetSelected("Scroll Down (Newest at Top)")
	if sess.Config().WebSocket.ChatOverlayScrollDirection != config.ScrollDirectionDown {
		t.Fatalf("expected ChatOverlayScrollDirection=%q, got %q", config.ScrollDirectionDown, sess.Config().WebSocket.ChatOverlayScrollDirection)
	}
	view.wsChatOverlayScrollDirSelect.SetSelected("Scroll Up (Newest at Bottom)")
	if sess.Config().WebSocket.ChatOverlayScrollDirection != config.ScrollDirectionUp {
		t.Fatalf("expected ChatOverlayScrollDirection=%q, got %q", config.ScrollDirectionUp, sess.Config().WebSocket.ChatOverlayScrollDirection)
	}
	if view.wsChatOverlayTikTokLikesCounterCheck == nil || view.wsChatOverlayTikTokLikesCounterCheck.Checked {
		t.Fatal("expected wsChatOverlayTikTokLikesCounterCheck to default to unchecked (false)")
	}
	if view.wsChatOverlayTikTokLikesModeSelect == nil || view.wsChatOverlayTikTokLikesModeSelect.Selected != "Off" {
		t.Fatalf("expected wsChatOverlayTikTokLikesModeSelect to default to 'Off', got %v", view.wsChatOverlayTikTokLikesModeSelect)
	}
	view.wsChatOverlayTikTokLikesCounterCheck.SetChecked(true)
	if !sess.Config().WebSocket.ChatOverlayShowTikTokLikesCounter {
		t.Fatal("expected ChatOverlayShowTikTokLikesCounter to be true after checking wsChatOverlayTikTokLikesCounterCheck")
	}
	view.wsChatOverlayTikTokLikesModeSelect.SetSelected("Bottom Popup (Compact)")
	if sess.Config().WebSocket.ChatOverlayTikTokLikesMode != config.TikTokLikesModeTicker || !sess.Config().WebSocket.ChatOverlayShowTikTokLikesFeed {
		t.Fatalf("expected ticker mode and legacy flag true, got mode=%q feed=%v", sess.Config().WebSocket.ChatOverlayTikTokLikesMode, sess.Config().WebSocket.ChatOverlayShowTikTokLikesFeed)
	}
	view.wsChatOverlayTikTokLikesModeSelect.SetSelected("Chat Feed Rows (Debounced)")
	if sess.Config().WebSocket.ChatOverlayTikTokLikesMode != config.TikTokLikesModeFeed || !sess.Config().WebSocket.ChatOverlayShowTikTokLikesFeed {
		t.Fatalf("expected feed mode and legacy flag true, got mode=%q feed=%v", sess.Config().WebSocket.ChatOverlayTikTokLikesMode, sess.Config().WebSocket.ChatOverlayShowTikTokLikesFeed)
	}
	view.wsChatOverlayTikTokLikesModeSelect.SetSelected("Off")
	if sess.Config().WebSocket.ChatOverlayTikTokLikesMode != config.TikTokLikesModeOff || sess.Config().WebSocket.ChatOverlayShowTikTokLikesFeed {
		t.Fatalf("expected off mode and legacy flag false, got mode=%q feed=%v", sess.Config().WebSocket.ChatOverlayTikTokLikesMode, sess.Config().WebSocket.ChatOverlayShowTikTokLikesFeed)
	}
	if view.wsChatOverlayGroupCheck == nil || view.wsChatOverlayGroupCheck.Checked {
		t.Fatal("expected wsChatOverlayGroupCheck to default to unchecked (false)")
	}
	view.wsChatOverlayGroupCheck.SetChecked(true)
	if !sess.Config().WebSocket.ChatOverlayGroupMessages {
		t.Fatal("expected ChatOverlayGroupMessages to be true after checking wsChatOverlayGroupCheck")
	}
	if sess.Config().Logging.GroupConsecutiveMessages {
		t.Fatal("expected Logging.GroupConsecutiveMessages to remain independent (false) when toggling overlay grouping")
	}

	// 4. Enable Control API -> wsControlSection becomes visible too
	view.wsEnabledCheck.SetChecked(true)
	if !view.wsControlSection.Visible() {
		t.Fatal("expected wsControlSection to be visible when Control API is enabled")
	}

	// 5. Turn all 3 off -> server stops and all sections hide
	view.wsTTSOverlayCheck.SetChecked(false)
	view.wsChatOverlayCheck.SetChecked(false)
	view.wsEnabledCheck.SetChecked(false)
	if sess.WSServer().IsRunning() {
		t.Fatal("expected WSServer to stop when all 3 toggles are unchecked")
	}
	if view.wsTTSOverlaySection.Visible() || view.wsChatOverlaySection.Visible() || view.wsControlSection.Visible() || view.wsNetSection.Visible() {
		t.Fatal("expected all sections to be hidden when all 3 toggles are unchecked")
	}
}

func TestSettingsView_SystemOverviewLiveUpdates(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("SystemOverviewTest")

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.Bot.Enabled = true
	cfg.Translation.Enabled = true
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceSubtitles.Enabled = true

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })
	view := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	_ = view.Build()

	if view.generalSummarySubVal == nil || view.generalSummaryPlatVal == nil {
		t.Fatal("expected generalSummarySubVal and generalSummaryPlatVal to be initialized")
	}
	if view.generalSummarySubVal.Text != "6 / 6 Active" {
		t.Fatalf("expected initial subsystems summary '6 / 6 Active', got %q", view.generalSummarySubVal.Text)
	}
	if view.generalSummaryPlatVal.Text != "4 / 4 Enabled" {
		t.Fatalf("expected initial platforms summary '4 / 4 Enabled', got %q", view.generalSummaryPlatVal.Text)
	}

	view.enableBotCheck.SetChecked(false)
	if view.generalSummarySubVal.Text != "5 / 6 Active" {
		t.Fatalf("expected '5 / 6 Active' after disabling bot, got %q", view.generalSummarySubVal.Text)
	}
	view.enableTranslationCheck.SetChecked(false)
	if view.generalSummarySubVal.Text != "4 / 6 Active" {
		t.Fatalf("expected '4 / 6 Active' after disabling translation, got %q", view.generalSummarySubVal.Text)
	}
	view.enableLogCheck.SetChecked(false)
	if view.generalSummarySubVal.Text != "3 / 6 Active" {
		t.Fatalf("expected '3 / 6 Active' after disabling logging, got %q", view.generalSummarySubVal.Text)
	}
	view.enableBotCheck.SetChecked(true)
	if view.generalSummarySubVal.Text != "4 / 6 Active" {
		t.Fatalf("expected '4 / 6 Active' after re-enabling bot, got %q", view.generalSummarySubVal.Text)
	}

	view.twitchCheck.SetChecked(false)
	if view.generalSummaryPlatVal.Text != "3 / 4 Enabled" {
		t.Fatalf("expected '3 / 4 Enabled' after disabling twitch, got %q", view.generalSummaryPlatVal.Text)
	}
	view.kickCheck.SetChecked(false)
	if view.generalSummaryPlatVal.Text != "2 / 4 Enabled" {
		t.Fatalf("expected '2 / 4 Enabled' after disabling kick, got %q", view.generalSummaryPlatVal.Text)
	}
	view.twitchCheck.SetChecked(true)
	if view.generalSummaryPlatVal.Text != "3 / 4 Enabled" {
		t.Fatalf("expected '3 / 4 Enabled' after re-enabling twitch, got %q", view.generalSummaryPlatVal.Text)
	}
}

func TestSettingsView_LANBindingAndStreamSafeMasking(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("LANBindingTest")

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.AuthToken = "secret123"

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	if err := sess.Start(); err != nil {
		t.Fatalf("sess.Start failed: %v", err)
	}

	var lastStatus string
	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetStatusHandler(func(msg string) { lastStatus = msg })
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	view.SetNetworkInterfaceEnumerator(func() []ws.NetworkInterface {
		return []ws.NetworkInterface{
			{Name: "Ethernet", IP: "192.168.1.42", IsPrimary: true},
			{Name: "Wi-Fi", IP: "192.168.1.88"},
		}
	})
	_ = view.Build()
	view.EnsureTabBuilt(view.obsTabItem)

	// 1. Default 127.0.0.1 mode: reveal defaults off, OverlayHostBar hidden, link uses 127.0.0.1 with token redacted.
	if view.wsRevealLANIPs {
		t.Fatal("expected wsRevealLANIPs to default to false")
	}
	if view.wsOverlayHostBar.Visible() {
		t.Fatal("expected wsOverlayHostBar to be hidden in localhost-only mode")
	}
	if strings.Contains(view.wsUnifiedLink.Text, "secret123") || !strings.Contains(view.wsUnifiedLink.Text, "127.0.0.1") {
		t.Fatalf("expected masked token on localhost link, got %q", view.wsUnifiedLink.Text)
	}
	if !strings.Contains(view.wsUnifiedLink.Text, "token=••••") {
		t.Fatalf("expected redacted token marker on localhost link, got %q", view.wsUnifiedLink.Text)
	}

	// 2. Switch to All interfaces (0.0.0.0) and Apply.
	view.wsListenSelect.SetSelected("All interfaces (0.0.0.0)")
	view.wsApplyNetBtn.Tapped(nil)

	if !view.wsOverlayHostBar.Visible() {
		t.Fatal("expected wsOverlayHostBar to become visible when bound to 0.0.0.0")
	}

	// Check dropdown options & displayed URLs never leak raw LAN IPs or wildcard addresses while masked.
	for _, opt := range view.wsOverlayHostSelect.Options {
		if strings.Contains(opt, "192.168.1.42") || strings.Contains(opt, "192.168.1.88") || strings.Contains(opt, "0.0.0.0") || strings.Contains(opt, "[::]") {
			t.Fatalf("overlay host option %q leaked raw IP or wildcard while masked", opt)
		}
	}
	for _, opt := range view.wsListenSelect.Options {
		if strings.Contains(opt, "192.168.1.42") || strings.Contains(opt, "192.168.1.88") {
			t.Fatalf("listen option %q leaked raw LAN IP while masked", opt)
		}
	}
	for _, linkText := range []string{view.wsUnifiedLink.Text, view.wsTTSOverlayLink.Text, view.wsStatusLabel.Text} {
		if strings.Contains(linkText, "192.168.1.42") || strings.Contains(linkText, "192.168.1.88") || strings.Contains(linkText, "0.0.0.0") || strings.Contains(linkText, "[::]") || strings.Contains(linkText, "secret123") {
			t.Fatalf("displayed UI text %q leaked LAN IP, wildcard, or token while masked", linkText)
		}
	}

	// 3. Copy Unified Overlay URL puts real IP + derived read-only overlay token (NOT master token) on clipboard, while status toast stays masked.
	view.wsCopyUnifiedBtn.Tapped(nil)
	copied := appObj.Clipboard().Content()
	wantOverlayTok := ws.DeriveOverlayToken("secret123")
	if !strings.Contains(copied, "192.168.1.42") || !strings.Contains(copied, "token="+wantOverlayTok) || strings.Contains(copied, "token=secret123") {
		t.Fatalf("expected real LAN IP and derived overlay token (not master token) on clipboard, got %q", copied)
	}
	if strings.Contains(lastStatus, "192.168.1.42") || strings.Contains(lastStatus, "secret123") || strings.Contains(lastStatus, wantOverlayTok) {
		t.Fatalf("expected status toast to remain masked, got %q", lastStatus)
	}

	// 4. Selecting Localhost in Overlay URL Host switches copied URLs to 127.0.0.1; selecting Ethernet (LAN) restores 192.168.1.42.
	view.wsOverlayHostSelect.SetSelected("Localhost (127.0.0.1)")
	view.wsCopyUnifiedBtn.Tapped(nil)
	if !strings.Contains(appObj.Clipboard().Content(), "127.0.0.1") {
		t.Fatalf("expected localhost clipboard URL after selecting Localhost, got %q", appObj.Clipboard().Content())
	}
	view.wsOverlayHostSelect.SetSelected("Ethernet (LAN)")
	view.wsCopyUnifiedBtn.Tapped(nil)
	if !strings.Contains(appObj.Clipboard().Content(), "192.168.1.42") {
		t.Fatalf("expected LAN clipboard URL after selecting Ethernet (LAN), got %q", appObj.Clipboard().Content())
	}

	// 5. localOverlayURL stays on 127.0.0.1 even while OverlayHost is 192.168.1.42.
	designerURL := view.localOverlayURL("/overlay/designer", nil)
	if !strings.Contains(designerURL, "127.0.0.1") {
		t.Fatalf("expected localOverlayURL to stay on 127.0.0.1, got %q", designerURL)
	}

	// 6. Toggle Reveal LAN IPs shows 192.168.1.42 in dropdowns, links, and status, while still redacting token.
	view.wsRevealOverlayBtn.Tapped(nil)
	if !view.wsRevealLANIPs {
		t.Fatal("expected wsRevealLANIPs to become true after tapping wsRevealOverlayBtn")
	}
	if !strings.Contains(view.wsUnifiedLink.Text, "192.168.1.42") {
		t.Fatalf("expected revealed link text to contain 192.168.1.42, got %q", view.wsUnifiedLink.Text)
	}
	if strings.Contains(view.wsUnifiedLink.Text, "secret123") || !strings.Contains(view.wsUnifiedLink.Text, "token=••••") {
		t.Fatalf("expected token to stay redacted even when LAN IPs revealed, got %q", view.wsUnifiedLink.Text)
	}
	if !strings.Contains(view.wsStatusLabel.Text, "192.168.1.42") {
		t.Fatalf("expected status label to show 192.168.1.42 when revealed, got %q", view.wsStatusLabel.Text)
	}
	if !slices.Contains(view.wsOverlayHostSelect.Options, "Ethernet (192.168.1.42)") {
		t.Fatalf("expected revealed overlay host dropdown option 'Ethernet (192.168.1.42)', got %v", view.wsOverlayHostSelect.Options)
	}

	// Toggle off again hides IPs.
	view.wsRevealOverlayBtn.Tapped(nil)
	if view.wsRevealLANIPs {
		t.Fatal("expected wsRevealLANIPs to return to false")
	}
	if strings.Contains(view.wsUnifiedLink.Text, "192.168.1.42") || strings.Contains(view.wsStatusLabel.Text, "192.168.1.42") {
		t.Fatalf("expected LAN IPs to be hidden again, link=%q status=%q", view.wsUnifiedLink.Text, view.wsStatusLabel.Text)
	}
}

func TestSettingsView_AuthTokenGenerateCopyAndKeyring(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("AuthTokenKeyringTest")

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.Host = "0.0.0.0"

	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	if err := sess.Start(); err != nil {
		t.Fatalf("sess.Start failed: %v", err)
	}

	var lastStatus string
	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetStatusHandler(func(msg string) { lastStatus = msg })
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	view.SetNetworkInterfaceEnumerator(func() []ws.NetworkInterface {
		return []ws.NetworkInterface{{Name: "Ethernet", IP: "192.168.1.42", IsPrimary: true}}
	})
	_ = view.Build()
	view.EnsureTabBuilt(view.obsTabItem)

	// Initially no token -> LAN no-auth warning is visible.
	if !view.wsLANAuthWarnRow.Visible() {
		t.Fatal("expected wsLANAuthWarnRow to be visible when listening on LAN with empty token")
	}

	// First Generate creates a 32-char pure alphanumeric token immediately, stores it in keyring,
	// copies it to clipboard, keeps config.json AuthToken empty, clears warning, and never prints raw token.
	view.wsGenerateTokenBtn.Tapped(nil)
	tok := view.wsTokenEntry.Text
	if len(tok) != ws.DefaultAuthTokenLength {
		t.Fatalf("expected generated token length %d, got %d (%q)", ws.DefaultAuthTokenLength, len(tok), tok)
	}
	for i := range len(tok) {
		c := tok[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum {
			t.Fatalf("expected pure alphanumeric token, got %q", tok)
		}
	}
	stored, err := secStore.Get(config.SecretWebSocketAuthToken)
	if err != nil || stored != tok {
		t.Fatalf("expected token %q in keyring, got %q (err=%v)", tok, stored, err)
	}
	if sess.Config().WebSocket.AuthToken != "" {
		t.Fatalf("expected config.WebSocket.AuthToken to remain empty, got %q", sess.Config().WebSocket.AuthToken)
	}
	if appObj.Clipboard().Content() != tok {
		t.Fatalf("expected clipboard %q, got %q", tok, appObj.Clipboard().Content())
	}
	if strings.Contains(lastStatus, tok) {
		t.Fatalf("expected status toast not to leak raw token, got %q", lastStatus)
	}
	if view.wsLANAuthWarnRow.Visible() {
		t.Fatal("expected wsLANAuthWarnRow to hide after generating token")
	}
	if !strings.Contains(view.wsUnifiedLink.Text, "token=••••") || strings.Contains(view.wsUnifiedLink.Text, tok) {
		t.Fatalf("expected masked token in overlay link, got %q", view.wsUnifiedLink.Text)
	}

	// Copy button copies existing token without leaking it in status.
	appObj.Clipboard().SetContent("")
	lastStatus = ""
	view.wsCopyTokenBtn.Tapped(nil)
	if appObj.Clipboard().Content() != tok {
		t.Fatalf("expected Copy button to restore clipboard %q, got %q", tok, appObj.Clipboard().Content())
	}
	if strings.Contains(lastStatus, tok) {
		t.Fatalf("expected Copy status toast not to leak raw token, got %q", lastStatus)
	}

	// Second Generate while a token already exists opens a confirmation dialog instead of rotating immediately.
	view.wsGenerateTokenBtn.Tapped(nil)
	if len(w.Canvas().Overlays().List()) == 0 {
		t.Fatal("expected confirmation dialog overlay when rotating an existing Auth Token")
	}
	if view.wsTokenEntry.Text != tok {
		t.Fatalf("expected token not to rotate before confirmation, got %q", view.wsTokenEntry.Text)
	}
}

func TestSettingsTranslationIgnorePhrasesUI(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("Test")

	cfg := config.DefaultConfig()
	cfg.Translation.Enabled = true
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	_ = view.Build()
	view.EnsureTabBuilt(view.translationTabItem)

	// Preview label expands "(hi, hello) nana" while typing
	view.translationIgnoreEntry.SetText("(hi, hello) nana")
	if !view.translationIgnorePreviewLbl.Visible() || !strings.Contains(view.translationIgnorePreviewLbl.Text, "Expands to 2 phrases") {
		t.Fatalf("expected live preview label for expansion, visible=%v text=%q", view.translationIgnorePreviewLbl.Visible(), view.translationIgnorePreviewLbl.Text)
	}

	// Add phrase via button -> saved to config, entry cleared, list updated
	view.translationIgnoreAddBtn.Tapped(nil)
	if !slices.Equal(sess.Config().Translation.IgnorePhrases, []string{"(hi, hello) nana"}) {
		t.Fatalf("expected saved IgnorePhrases ['(hi, hello) nana'], got %#v", sess.Config().Translation.IgnorePhrases)
	}
	if view.translationIgnoreEntry.Text != "" || view.translationIgnorePreviewLbl.Visible() {
		t.Fatalf("expected entry cleared and preview hidden after add")
	}
	if len(view.translationIgnoreListBox.Objects) != 1 {
		t.Fatalf("expected 1 row in ignore list, got %d", len(view.translationIgnoreListBox.Objects))
	}

	// Duplicate (case-insensitive) is rejected
	view.translationIgnoreEntry.SetText("(HI, HELLO) NANA")
	view.translationIgnoreAddBtn.Tapped(nil)
	if len(sess.Config().Translation.IgnorePhrases) != 1 {
		t.Fatalf("expected case-insensitive duplicate to be rejected, got %#v", sess.Config().Translation.IgnorePhrases)
	}

	// FormatTestTranslationOutput handles SkippedIgnored cleanly
	ignoredOut := FormatTestTranslationOutput("hiii nanaaa", "English", "en", "English", "en", "0ms", translate.Result{
		SourceLang: "en",
		Sentences: []translate.SentenceTrace{
			{Index: 1, Original: "hiii nanaaa", SkippedTarget: true, SkippedIgnored: true},
		},
	})
	if !strings.Contains(ignoredOut, "Ignored by translation phrase list") {
		t.Fatalf("unexpected ignored FormatTestTranslationOutput: %q", ignoredOut)
	}

	mixedOut := FormatTestTranslationOutput("Hi nana! Hola!", "Spanish", "es", "English", "en", "12ms", translate.Result{
		TranslatedText: "Hi nana! Hello!",
		SourceLang:     "es",
		Provider:       translate.ProviderMyMemory,
		Sentences: []translate.SentenceTrace{
			{Index: 1, Original: "Hi nana!", SkippedTarget: true, SkippedIgnored: true},
			{Index: 2, Original: "Hola!", Translated: "Hello!", Provider: translate.ProviderMyMemory},
		},
	})
	if !strings.Contains(mixedOut, "Skipped — Ignored phrase") {
		t.Fatalf("expected mixed FormatTestTranslationOutput to mark ignored sentence, got %q", mixedOut)
	}

	if got := TranslationProviderShortName(config.TranslationProviderRemote); got != "Remote Processing (LAN / Cloud)" {
		t.Fatalf("expected Remote short name %q, got %q", "Remote Processing (LAN / Cloud)", got)
	}
	if got := FormatTranslationProviderOption(config.TranslationProviderRemote); got != "Remote Processing (LAN / Cloud)" {
		t.Fatalf("expected Remote option label %q, got %q", "Remote Processing (LAN / Cloud)", got)
	}
	remoteOut := FormatTestTranslationOutput("Hola!", "Spanish", "es", "English", "en", "111ms", translate.Result{
		TranslatedText: "Hello!",
		SourceLang:     "es",
		Provider:       translate.ProviderRemote,
		Sentences: []translate.SentenceTrace{
			{Index: 1, Original: "Hola!", Translated: "Hello!", Provider: translate.ProviderRemote},
		},
	})
	if !strings.Contains(remoteOut, "Remote Processing (LAN / Cloud)") {
		t.Fatalf("expected FormatTestTranslationOutput to show Remote Processing (LAN / Cloud), got %q", remoteOut)
	}
	if strings.Contains(remoteOut, "MyMemory") {
		t.Fatalf("expected FormatTestTranslationOutput not to mislabel remote provider as MyMemory, got %q", remoteOut)
	}
}

func TestPluginOverlayStyleEditorNoStartupSave(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("OverlayStyleNoSave")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetSession(sess)

	ed := newPluginOverlayStyleEditor(sv)
	defer ed.Close()

	pw := ws.PluginOverlayWidget{
		Key:        "plug-1:wid-1",
		PluginUUID: "plug-1",
		PluginName: "TestPlugin",
		WidgetID:   "wid-1",
		Name:       "Widget",
		StyleSchema: []ws.PluginOverlayWidgetField{
			{Key: "theme", Label: "Theme", Type: "select", Default: "dark", Options: []ws.PluginOverlaySelectOption{{Label: "Dark", Value: "dark"}, {Label: "Light", Value: "light"}}},
			{Key: "compact", Label: "Compact", Type: "checkbox", Default: false},
		},
	}
	_ = ed.BuildWidgetContent(pw)

	if ed.hasPendingSave() {
		t.Fatal("expected BuildWidgetContent not to schedule any initial save timer")
	}
}

func TestSpatialAudioSettingsControlsAndRefresh(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("SpatialAudioSettings")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	sv := NewSettingsView(w, cfg, nil, nil)
	t.Cleanup(sv.Close)
	sv.SetSession(sess)
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	_ = sv.Build()
	sv.EnsureTabBuilt(sv.audioDevicesTabItem)

	if sv.spatialAudioCard == nil || sv.spatialEnabledCheck == nil || sv.spatialWidthSlider == nil || sv.spatialDistanceSlider == nil || sv.spatialAmbienceSlider == nil || sv.spatialAlertsCheck == nil || sv.spatialTestBtn == nil {
		t.Fatal("expected all spatial audio UI controls to be initialized")
	}
	if sv.spatialEnabledCheck.Checked {
		t.Fatal("expected spatial audio disabled by default")
	}
	if !sv.spatialWidthSlider.Disabled() || !sv.spatialDistanceSlider.Disabled() || !sv.spatialAmbienceSlider.Disabled() || !sv.spatialAlertsCheck.Disabled() {
		t.Fatal("expected spatial sub-controls disabled when spatial audio is off")
	}

	// Enable spatial audio and adjust sliders (including 0% dry ambience).
	sv.spatialEnabledCheck.SetChecked(true)
	if !sess.Config().Audio.SpatialAudio.Enabled {
		t.Fatal("expected config SpatialAudio.Enabled=true after checking")
	}
	if sv.spatialWidthSlider.Disabled() || sv.spatialDistanceSlider.Disabled() || sv.spatialAmbienceSlider.Disabled() || sv.spatialAlertsCheck.Disabled() {
		t.Fatal("expected spatial sub-controls enabled when spatial audio is on")
	}

	sv.spatialWidthSlider.SetValue(85)
	if sess.Config().Audio.SpatialAudio.StageWidthDeg != 85 {
		t.Fatalf("expected StageWidthDeg=85, got %v", sess.Config().Audio.SpatialAudio.StageWidthDeg)
	}
	sv.spatialDistanceSlider.SetValue(5.0)
	if sess.Config().Audio.SpatialAudio.DistanceM != 5.0 {
		t.Fatalf("expected DistanceM=5.0, got %v", sess.Config().Audio.SpatialAudio.DistanceM)
	}
	sv.spatialAmbienceSlider.SetValue(0)
	if sess.Config().Audio.SpatialAudio.RoomAmbience != 0.0 {
		t.Fatalf("expected RoomAmbience=0.0, got %v", sess.Config().Audio.SpatialAudio.RoomAmbience)
	}
	sv.spatialAlertsCheck.SetChecked(true)
	if !sess.Config().Audio.SpatialAudio.SpatializeAlerts {
		t.Fatal("expected SpatializeAlerts=true")
	}

	// SyncFromConfig updates UI controls cleanly when config changes underneath.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Audio.SpatialAudio = config.SpatialAudioConfig{
			Enabled:          false,
			StageWidthDeg:    50,
			DistanceM:        4.0,
			RoomAmbience:     0.75,
			SpatializeAlerts: false,
		}
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	sv.SyncFromConfig()
	if sv.spatialEnabledCheck.Checked {
		t.Fatal("expected spatialEnabledCheck unchecked after SyncFromConfig")
	}
	if sv.spatialWidthSlider.Value != 50 {
		t.Fatalf("expected width slider 50 after SyncFromConfig, got %v", sv.spatialWidthSlider.Value)
	}
	if sv.spatialDistanceSlider.Value != 4.0 {
		t.Fatalf("expected distance slider 4.0 after SyncFromConfig, got %v", sv.spatialDistanceSlider.Value)
	}
	if sv.spatialAmbienceSlider.Value != 75 {
		t.Fatalf("expected ambience slider 75 after SyncFromConfig, got %v", sv.spatialAmbienceSlider.Value)
	}
	if sv.spatialAlertsCheck.Checked {
		t.Fatal("expected spatialAlertsCheck unchecked after SyncFromConfig")
	}
}

func TestSettingsView_LazySubTabMountingAndMicPause(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("LazySettingsTest")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	bus := NewUIBus()
	t.Cleanup(bus.Close)

	sv := NewSettingsViewWithBus(w, cfg, nil, nil, bus)
	t.Cleanup(sv.Close)
	sv.SetSession(sess)
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Mock Mic", IsDefault: true}}, nil
	})
	twitchTab := NewTwitchTabView(w, sess)
	sv.SetPlatformTabs(twitchTab, nil, nil, nil)

	_ = sv.Build()

	// Only General is eagerly built; all other tabs stay unmounted until selected.
	if !sv.isTabBuilt(sv.generalTabItem) || sv.generalTabItem.Content == nil {
		t.Fatal("expected General tab to be eagerly mounted")
	}
	for _, tc := range []struct {
		name       string
		built      bool
		hasContent bool
	}{
		{"Audio & Devices", sv.isTabBuilt(sv.audioDevicesTabItem), sv.audioDevicesTabItem.Content != nil},
		{"Text-to-Speech", sv.isTabBuilt(sv.ttsTabItem), sv.ttsTabItem.Content != nil},
		{"Rules & Safety", sv.isTabBuilt(sv.rulesTabItem), sv.rulesTabItem.Content != nil},
		{"OBS & Overlays", sv.isTabBuilt(sv.obsTabItem), sv.obsTabItem.Content != nil},
		{"Logs & Backups", sv.isTabBuilt(sv.logsTabItem), sv.logsTabItem.Content != nil},
		{"Remote Processing", sv.isTabBuilt(sv.remoteTabItem), sv.remoteTabItem.Content != nil},
		{"Plugins", sv.isTabBuilt(sv.pluginsTabItem), sv.pluginsTabItem.Content != nil},
		{"Twitch", sv.isTabBuilt(sv.twitchSettingsItem), sv.twitchSettingsItem.Content != nil},
	} {
		if tc.built || tc.hasContent {
			t.Fatalf("expected %s tab to remain unmounted before first visit", tc.name)
		}
	}

	// Selecting Audio & Devices lazily builds only Audio & Devices.
	sv.subTabs.Select(sv.audioDevicesTabItem)
	if !sv.isTabBuilt(sv.audioDevicesTabItem) || sv.audioDevicesTabItem.Content == nil || sv.audioInputMicBar == nil {
		t.Fatal("expected Audio & Devices tab to mount lazily on selection")
	}
	if sv.isTabBuilt(sv.ttsTabItem) || sv.isTabBuilt(sv.obsTabItem) {
		t.Fatal("expected unvisited tabs to stay unmounted when selecting Audio & Devices")
	}

	// OnHide pauses SyncMicLevel updates; OnShow resumes them.
	sv.audioInputMicBar.SetValue(0)
	sv.OnHide()
	sv.SyncMicLevel(-6.0, true)
	if sv.audioInputMicBar.Value() != 0 {
		t.Fatalf("expected SyncMicLevel to be ignored while hidden, got meter value %v", sv.audioInputMicBar.Value())
	}

	sv.OnShow()
	sv.lastMicUINano.Store(0)
	sv.SyncMicLevel(-6.0, true)
	if sv.audioInputMicBar.Value() <= 0.5 {
		t.Fatalf("expected SyncMicLevel to update meter after OnShow, got %v", sv.audioInputMicBar.Value())
	}

	// SetTrayHidden pauses SyncMicLevel even when tab is active.
	sv.audioInputMicBar.SetValue(0)
	sv.SetTrayHidden(true)
	sv.lastMicUINano.Store(0)
	sv.SyncMicLevel(-3.0, true)
	if sv.audioInputMicBar.Value() != 0 {
		t.Fatalf("expected SyncMicLevel to be ignored while minimized to tray, got %v", sv.audioInputMicBar.Value())
	}
}

func TestSettingsView_PluginOverlayURLsRefreshOnAuthTokenChange(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("PluginURLRefreshTest")
	defer w.Close()

	cfg := config.DefaultConfig()
	cfg.WebSocket.Enabled = true
	cfg.WebSocket.OverlayMode = "individual"
	cfg.WebSocket.Host = "127.0.0.1"
	cfg.WebSocket.Port = 8765

	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	_ = view.Build()
	view.EnsureTabBuilt(view.obsTabItem)

	route := "/plugins/com.example.jar/overlay/index.html"
	widgetID := "jar"
	initialURL := view.overlayURL(route, map[string]string{"widget": widgetID})
	if strings.Contains(initialURL, "token=") {
		t.Fatalf("expected no token in initial URL, got %q", initialURL)
	}
	link := widget.NewHyperlink(view.displayOverlayURL(initialURL), nil)
	view.wsPluginOverlayLinks = []pluginOverlayLinkRef{{pathRoute: route, widgetID: widgetID, link: link}}

	// Generate token -> plugin overlay link updates in-place with masked /t/••••/ path capability and per-plugin token.
	view.wsGenerateTokenBtn.Tapped(nil)
	tok := view.wsTokenEntry.Text
	if tok == "" {
		t.Fatal("expected generated token")
	}
	overlayTok := ws.DeriveOverlayToken(tok)
	pluginTok := ws.DerivePluginOverlayToken(tok, "com.example.jar")
	wantPath := "/plugins/com.example.jar/t/" + pluginTok + "/overlay/index.html"
	if !strings.Contains(link.Text, "/t/••••/overlay/index.html") || strings.Contains(link.Text, tok) || strings.Contains(link.Text, overlayTok) || strings.Contains(link.Text, pluginTok) {
		t.Fatalf("plugin link text should mask path capability token, got %q", link.Text)
	}
	if link.URL == nil || !strings.Contains(link.URL.String(), wantPath) || strings.Contains(link.URL.String(), tok) || strings.Contains(link.URL.String(), overlayTok) {
		t.Fatalf("plugin link URL should include per-plugin /t/<tok>/overlay path (not master or global overlay token), got %v", link.URL)
	}

	// Applying a custom token via Apply Network Settings updates the link immediately.
	view.wsTokenEntry.SetText("custom-live-token")
	view.wsApplyNetBtn.Tapped(nil)
	customOverlayTok := ws.DeriveOverlayToken("custom-live-token")
	customPluginTok := ws.DerivePluginOverlayToken("custom-live-token", "com.example.jar")
	wantCustomPath := "/plugins/com.example.jar/t/" + customPluginTok + "/overlay/index.html"
	if !strings.Contains(link.Text, "/t/••••/overlay/index.html") || strings.Contains(link.Text, "custom-live-token") || strings.Contains(link.Text, customOverlayTok) || strings.Contains(link.Text, customPluginTok) {
		t.Fatalf("plugin link text should mask custom path capability token, got %q", link.Text)
	}
	if link.URL == nil || !strings.Contains(link.URL.String(), wantCustomPath) || strings.Contains(link.URL.String(), "custom-live-token") || strings.Contains(link.URL.String(), customOverlayTok) {
		t.Fatalf("plugin link URL should include custom per-plugin /t/<tok>/overlay path (not master or global overlay token), got %v", link.URL)
	}

	// Clearing token via Apply Network Settings strips /t/ capability from the link immediately.
	view.wsTokenEntry.SetText("")
	view.wsApplyNetBtn.Tapped(nil)
	if strings.Contains(link.Text, "/t/") || strings.Contains(link.Text, "token=") {
		t.Fatalf("plugin link text should omit token after clear, got %q", link.Text)
	}
	if link.URL == nil || strings.Contains(link.URL.String(), "/t/") || strings.Contains(link.URL.String(), "token=") {
		t.Fatalf("plugin link URL should omit token after clear, got %v", link.URL)
	}
}
