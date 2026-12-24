package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
)

func TestSharedTranslationTabAndVoiceSubtitlesLanguageLists(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	w := fyneApp.NewWindow("TestVoiceSubtitles")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetSTTModelDir(t.TempDir())

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetSTTModelDir(t.TempDir())
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Shure MV7", IsDefault: true}}, nil
	})
	view.SetSTTGPUDeviceEnumerator(func() ([]stt.GPUDevice, error) {
		return []stt.GPUDevice{
			{GPUIndex: 0, VKIndex: 0, Name: "Vulkan0", Description: "Intel(R) HD Graphics 630", Type: "igpu", MemoryTotalMB: 4096},
			{GPUIndex: 1, VKIndex: 1, Name: "Vulkan1", Description: "NVIDIA GeForce GTX 1060", Type: "dgpu", MemoryTotalMB: 6144},
		}, nil
	})

	obj := view.Build()
	view.EnsureAllTabsBuilt()

	// 1. Neither Chat Translation, Speech Recognition, nor Subtitles enabled -> tabs hidden
	if slices.Contains(view.subTabs.Items, view.translationTabItem) {
		t.Fatal("expected Translation sub-tab to be hidden by default")
	}
	if slices.Contains(view.subTabs.Items, view.speechRecTabItem) {
		t.Fatal("expected Speech Recognition sub-tab to be hidden by default")
	}
	if slices.Contains(view.subTabs.Items, view.voiceSubtitlesTabItem) {
		t.Fatal("expected Subtitles sub-tab to be hidden by default")
	}

	// 2. Enable ONLY Voice Subtitles -> Speech Recognition, Subtitles, AND shared Translation tabs appear,
	// while Chat-specific cards inside Translation remain hidden!
	view.enableVoiceSubtitlesCheck.SetChecked(true)
	if !sess.Config().VoiceSubtitles.Enabled {
		t.Fatal("expected VoiceSubtitles.Enabled=true in Session config")
	}
	if !sess.Config().WebSocket.SubtitlesOverlayEnabled {
		t.Fatal("expected SubtitlesOverlayEnabled to auto-enable when Voice Subtitles is turned on")
	}
	if !slices.Contains(view.subTabs.Items, view.speechRecTabItem) {
		t.Fatal("expected Speech Recognition tab to appear")
	}
	if !slices.Contains(view.subTabs.Items, view.voiceSubtitlesTabItem) {
		t.Fatal("expected Subtitles tab to appear")
	}
	if !slices.Contains(view.subTabs.Items, view.translationTabItem) {
		t.Fatal("expected shared Translation sub-tab to appear when Voice Subtitles is enabled")
	}
	if !view.chatTranslationLangCard.Hidden {
		t.Fatal("expected Chat-specific translation card to remain hidden when Chat Translation is off")
	}
	if minW := obj.MinSize().Width; minW > 550 {
		t.Errorf("expected SettingsView MinSize().Width <= 550 DIPs with Voice Subtitles enabled, got %v", minW)
	}

	// 3. Also enable Chat Translation -> Chat-specific translation card inside Translation becomes visible
	view.enableTranslationCheck.SetChecked(true)
	if view.chatTranslationLangCard.Hidden {
		t.Fatal("expected Chat-specific translation card to show when Chat Translation is enabled")
	}

	// 4. Add a Spoken Language via pulldown + Add button ("Japanese (ja)")
	view.vsSpokenAddSelect.SetSelected("Japanese (ja)")
	test.Tap(view.vsAddSpokenBtn)
	if got := sess.Config().VoiceSubtitles.SpokenLanguages; !slices.Equal(got, []string{"en", "tl", "ja"}) {
		t.Fatalf("expected SpokenLanguages [en tl ja], got %v", got)
	}

	// 5. Add a Target Display Language via pulldown + Add button ("Spanish — es")
	view.vsTargetAddSelect.SetSelected(FormatTranslationTargetLangOption("es"))
	test.Tap(view.vsAddTargetBtn)
	if got := sess.Config().VoiceSubtitles.TargetLanguages; !slices.Equal(got, []string{"en", "tl", "ja", "es"}) {
		t.Fatalf("expected TargetLanguages [en tl ja es], got %v", got)
	}

	// 6. Move row #2 ("tl") up to #1 -> ["tl", "en", "ja", "es"]
	row1Border := view.vsTargetListBox.Objects[1].(*fyne.Container)
	// First child in NewBorder(..., left, right, center) Objects: center is [0], left is [1]
	var moveUpBtn *widget.Button
	for _, child := range row1Border.Objects {
		if hbox, ok := child.(*fyne.Container); ok && len(hbox.Objects) >= 2 {
			if btn, okBtn := hbox.Objects[0].(*widget.Button); okBtn {
				moveUpBtn = btn
				break
			}
		}
	}
	if moveUpBtn == nil {
		t.Fatal("failed to locate MoveUp button on target language row #2")
	}
	test.Tap(moveUpBtn)
	if got := sess.Config().VoiceSubtitles.TargetLanguages; !slices.Equal(got, []string{"tl", "en", "ja", "es"}) {
		t.Fatalf("expected reordered TargetLanguages [tl en ja es], got %v", got)
	}

	// 7. Initially no GGML model is installed in temp dir -> Compute Device selector is locked/disabled with loud prompt
	if !view.vsComputeDeviceSelect.Disabled() {
		t.Fatal("expected vsComputeDeviceSelect to be disabled before GPU-ready GGML model is installed")
	}

	// Simulate GGML model + Silero VAD installed on disk -> Compute Device selector unlocks and lists Intel HD 630 iGPU
	sttDir := view.effectiveSTTModelDir()
	_ = os.MkdirAll(filepath.Join(sttDir, stt.ModelWhisperTurbo), 0755)
	_ = os.WriteFile(stt.VadModelPath(sttDir), []byte("vad"), 0644)
	ggmlPath, _ := stt.GGMLModelPath(sttDir, stt.ModelWhisperTurbo)
	_ = os.WriteFile(ggmlPath, []byte("ggml"), 0644)
	view.refreshVoiceSubtitleModelStatus()

	if view.vsComputeDeviceSelect.Disabled() {
		t.Fatal("expected vsComputeDeviceSelect to unlock once GGML model is installed")
	}

	igpuDev := stt.GPUDevice{GPUIndex: 0, VKIndex: 0, Name: "Vulkan0", Description: "Intel(R) HD Graphics 630", Type: "igpu", MemoryTotalMB: 4096}
	view.vsComputeDeviceSelect.SetSelected(igpuDev.UILabel())
	if got := sess.Config().VoiceSubtitles.ComputeDevice; got != "vulkan:Intel(R) HD Graphics 630" {
		t.Fatalf("expected ComputeDevice 'vulkan:Intel(R) HD Graphics 630', got %q", got)
	}
	view.vsThreadsSelect.SetSelected("2 Threads (4-Core Laptop Friendly)")
	if got := sess.Config().VoiceSubtitles.NumThreads; got != 2 {
		t.Fatalf("expected NumThreads=2, got %d", got)
	}

	// 8. Clicking "Configure Shared Translation Providers" switches subTabs to Translation
	test.Tap(view.vsOpenTranslationTabBtn)
	if view.subTabs.Selected() != view.translationTabItem {
		t.Fatal("expected clicking Configure Shared Translation Providers to select Translation tab")
	}

	// 9. Voice Detection card lives in Speech Recognition and auto-enabled when Voice Subtitles turned on
	if !sess.Config().EffectiveVoiceDetectionEnabled() || !view.enableVoiceDetectionCheck.Checked {
		t.Fatal("expected Voice Detection to auto-enable when Voice Subtitles is turned on")
	}
	if !view.voiceDetectionCard.Visible() {
		t.Fatal("expected voiceDetectionCard in Speech Recognition to be visible when Voice Detection is enabled")
	}

	// Clicking "Speech Recognition (Whisper STT) →" switches to Speech Recognition -> Whisper Engine
	test.Tap(view.vsOpenVoiceDetectionBtn)
	if view.subTabs.Selected() != view.speechRecTabItem {
		t.Fatal("expected Speech Recognition button to select Speech Recognition tab")
	}
	if view.speechRecPanel.ActiveSectionLabel() != "Whisper Engine" {
		t.Fatalf("expected active section 'Whisper Engine', got %q", view.speechRecPanel.ActiveSectionLabel())
	}

	// 10. Master disable of Voice Detection hides voiceDetectionCard, Speech Recognition tab, Subtitles tab, and OBS Subtitles overlay
	// while preserving VoiceSubtitles.Enabled so re-enabling restores them cleanly.
	view.enableVoiceDetectionCheck.SetChecked(false)
	if sess.Config().EffectiveVoiceDetectionEnabled() {
		t.Fatal("expected EffectiveVoiceDetectionEnabled()=false after unchecking master toggle")
	}
	if sess.Config().EffectiveSubtitlesOverlayEnabled() {
		t.Fatal("expected EffectiveSubtitlesOverlayEnabled()=false when Voice Detection is disabled")
	}
	if view.voiceDetectionCard.Visible() {
		t.Fatal("expected voiceDetectionCard to hide when Voice Detection is disabled")
	}
	if slices.Contains(view.subTabs.Items, view.speechRecTabItem) {
		t.Fatal("expected Speech Recognition tab to hide when Voice Detection is disabled")
	}
	if slices.Contains(view.subTabs.Items, view.voiceSubtitlesTabItem) {
		t.Fatal("expected Subtitles tab to hide when Voice Detection is disabled")
	}
	if view.wsSubtitlesOverlayGroup.Visible() {
		t.Fatal("expected OBS Subtitles overlay settings group to hide when Voice Detection is disabled")
	}
	if !sess.Config().VoiceSubtitles.Enabled {
		t.Fatal("expected VoiceSubtitles.Enabled to remain preserved in config while Voice Detection is off")
	}

	// Re-enabling Voice Detection restores Speech Recognition and Subtitles tabs
	view.enableVoiceDetectionCheck.SetChecked(true)
	if !sess.Config().EffectiveVoiceSubtitlesEnabled() || !slices.Contains(view.subTabs.Items, view.voiceSubtitlesTabItem) || !slices.Contains(view.subTabs.Items, view.speechRecTabItem) {
		t.Fatal("expected re-enabling Voice Detection to restore Speech Recognition and Subtitles tabs")
	}

	// 11. Wake word controls update Session config while preserving SettingsView MinSize().Width <= 550
	if view.vdWakeWordEntry == nil || view.vdWakeWindowSelect == nil || view.vdLastHeardLabel == nil {
		t.Fatal("expected wake word and last heard controls to be constructed")
	}
	view.vdWakeWordEntry.OnSubmitted("octo")
	if got := sess.Config().VoiceDetection.WakeWord; got != "octo" {
		t.Fatalf("expected WakeWord 'octo', got %q", got)
	}
	view.vdWakeWindowSelect.SetSelected("10 seconds")
	if got := sess.Config().VoiceDetection.EffectiveWakeWindowSec(); got != 10 {
		t.Fatalf("expected EffectiveWakeWindowSec()=10, got %d", got)
	}
	if view.vdWakeSoundCheck == nil || !view.vdWakeSoundCheck.Checked {
		t.Fatal("expected vdWakeSoundCheck to default to checked")
	}
	if view.vsPartialModeSelect == nil || view.vsPartialModeSelect.Selected != "Live Text (Italics)" {
		t.Fatalf("expected vsPartialModeSelect to default to 'Live Text (Italics)', got %v", view.vsPartialModeSelect)
	}
	if view.vsOverlayMaxLinesSelect == nil || view.vsOverlayMaxLinesSelect.Selected != "2 lines (Default)" {
		t.Fatalf("expected vsOverlayMaxLinesSelect to default to '2 lines (Default)', got %v", view.vsOverlayMaxLinesSelect)
	}
	view.vsOverlayMaxLinesSelect.SetSelected("4 lines")
	if got := sess.Config().VoiceSubtitles.OverlayMaxLines; got != 4 {
		t.Fatalf("expected OverlayMaxLines=4, got %d", got)
	}
	if view.overlaySubtitlesEd != nil && view.overlaySubtitlesEd.maxLinesSel.Selected != "4 lines" {
		t.Fatalf("expected overlaySubtitlesEd.maxLinesSel synced to '4 lines', got %q", view.overlaySubtitlesEd.maxLinesSel.Selected)
	}
	view.vsOverlayMaxLinesSelect.SetSelected("Unlimited")
	if got := sess.Config().VoiceSubtitles.OverlayMaxLines; got != -1 {
		t.Fatalf("expected OverlayMaxLines=-1 for Unlimited, got %d", got)
	}
	if view.overlaySubtitlesEd != nil && view.overlaySubtitlesEd.maxLinesSel.Selected != "Unlimited" {
		t.Fatalf("expected overlaySubtitlesEd.maxLinesSel synced to 'Unlimited', got %q", view.overlaySubtitlesEd.maxLinesSel.Selected)
	}
	view.vsPartialModeSelect.SetSelected("Garbled (Animated)")
	if got := sess.Config().VoiceSubtitles.EffectivePartialMode(); got != config.SubtitlePartialModeGarbled {
		t.Fatalf("expected EffectivePartialMode()=%q, got %q", config.SubtitlePartialModeGarbled, got)
	}
	if !sess.Config().VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected EffectiveLivePartials()=true for garbled mode")
	}
	view.vsPartialModeSelect.SetSelected("Blocks (Animated)")
	if got := sess.Config().VoiceSubtitles.EffectivePartialMode(); got != config.SubtitlePartialModeBlocks {
		t.Fatalf("expected EffectivePartialMode()=%q, got %q", config.SubtitlePartialModeBlocks, got)
	}
	if !sess.Config().VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected EffectiveLivePartials()=true for blocks mode")
	}
	view.vsPartialModeSelect.SetSelected("Confirmed Only (Hide Tail)")
	if got := sess.Config().VoiceSubtitles.EffectivePartialMode(); got != config.SubtitlePartialModeConfirmed {
		t.Fatalf("expected EffectivePartialMode()=%q, got %q", config.SubtitlePartialModeConfirmed, got)
	}
	if !sess.Config().VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected EffectiveLivePartials()=true for confirmed mode")
	}
	view.vsPartialModeSelect.SetSelected("Off (Final Only)")
	if got := sess.Config().VoiceSubtitles.EffectivePartialMode(); got != config.SubtitlePartialModeOff {
		t.Fatalf("expected EffectivePartialMode()=%q, got %q", config.SubtitlePartialModeOff, got)
	}
	if sess.Config().VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected EffectiveLivePartials()=false after selecting 'Off (Final Only)'")
	}
	view.vdWakeSoundCheck.SetChecked(false)
	if sess.Config().VoiceDetection.EffectiveWakeSoundEnabled() {
		t.Fatal("expected EffectiveWakeSoundEnabled()=false after unchecking vdWakeSoundCheck")
	}
	if view.vdResponseVoiceLabel == nil || view.vdResponseVoiceLabel.Text != "Global Default TTS Voice" {
		t.Fatalf("expected default vdResponseVoiceLabel 'Global Default TTS Voice', got %v", view.vdResponseVoiceLabel)
	}
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.VoiceDetection.ResponseVoiceID = "bm_lewis"
		c.VoiceDetection.ResponseSpeed = 1.15
		c.Audio.Outputs = []config.AudioOutputDef{
			{ID: "hp", Name: "Headphones (Private)", DeviceID: "dev-hp", DeviceName: "GoXLR Phones", Volume: 0.8},
		}
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	view.SyncFromConfig()
	if view.vdResponseVoiceLabel.Text != FormatVoiceSpeedSummary("bm_lewis", 1.15) {
		t.Fatalf("expected updated vdResponseVoiceLabel summary, got %q", view.vdResponseVoiceLabel.Text)
	}
	if view.vdResponseOutputSelect == nil {
		t.Fatal("expected vdResponseOutputSelect to be constructed")
	}
	view.vdResponseOutputSelect.SetSelected("Headphones (Private)")
	if got := sess.Config().VoiceDetection.ResponseOutputID; got != "hp" {
		t.Fatalf("expected ResponseOutputID='hp', got %q", got)
	}
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Audio.Outputs = append(c.Audio.Outputs, config.AudioOutputDef{
			ID: "obs", Name: "OBS Stream Mix", DeviceID: "dev-obs", DeviceName: "Virtual Cable", Volume: 1.0,
		})
	}); err != nil {
		t.Fatalf("UpdateConfig append output failed: %v", err)
	}
	view.refreshExtraOutputs()
	if len(view.vdResponseOutputSelect.Options) != 3 || view.vdResponseOutputSelect.Selected != "Headphones (Private)" {
		t.Fatalf("expected vdResponseOutputSelect to refresh options and preserve selection, got options=%v selected=%q", view.vdResponseOutputSelect.Options, view.vdResponseOutputSelect.Selected)
	}
	if minW := obj.MinSize().Width; minW > 550 {
		t.Errorf("expected SettingsView MinSize().Width <= 550 DIPs with wake controls, got %v", minW)
	}

	// 12. App-wide OBS Mic Mute Sync & manual mic mute controls in Audio & Devices persist source & toggle and preserve width <= 550.
	if view.vsOBSMuteSyncCheck == nil || view.vsOBSMuteSourceEntry == nil || view.vsOBSMuteStatusLabel == nil || view.micMuteBtn == nil {
		t.Fatal("expected OBS Mic Mute Sync and micMuteBtn controls to be constructed")
	}
	view.vsOBSMuteSourceEntry.SetText("  Mic/Aux  ")
	view.vsOBSMuteSourceEntry.OnSubmitted("  Mic/Aux  ")
	if got := sess.Config().Audio.OBSMicMuteSyncInput; got != "Mic/Aux" {
		t.Fatalf("expected trimmed Audio.OBSMicMuteSyncInput 'Mic/Aux', got %q", got)
	}
	view.vsOBSMuteSyncCheck.SetChecked(true)
	if !sess.Config().Audio.OBSMicMuteSyncEnabled {
		t.Fatal("expected Audio.OBSMicMuteSyncEnabled=true after checking vsOBSMuteSyncCheck")
	}
	if !strings.Contains(view.vsOBSMuteStatusLabel.Text, "disconnected") {
		t.Fatalf("expected disconnected open-mic status label, got %q", view.vsOBSMuteStatusLabel.Text)
	}
	test.Tap(view.micMuteBtn)
	if !sess.IsMicMuted() {
		t.Fatal("expected manual micMuteBtn tap to mute TownCrier microphone")
	}
	test.Tap(view.micMuteBtn)
	if sess.IsMicMuted() {
		t.Fatal("expected second micMuteBtn tap to unmute TownCrier microphone")
	}
	if err := sess.ControlVoiceSubtitles("pause"); err != nil {
		t.Fatalf("ControlVoiceSubtitles pause: %v", err)
	}
	view.SyncSTTStatus(false, false, "")
	if !strings.Contains(view.vsSTTStatusLabel.Text, "Paused") {
		t.Fatalf("expected vsSTTStatusLabel to reflect paused CC, got %q", view.vsSTTStatusLabel.Text)
	}
	if minW := obj.MinSize().Width; minW > 550 {
		t.Errorf("expected SettingsView MinSize().Width <= 550 DIPs with OBS Mute Sync controls, got %v", minW)
	}
}

func TestSettingsViewBuildPreservesInitializingGuard(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	w := fyneApp.NewWindow("TestInitGuard")

	cfg := config.DefaultConfig()
	cfg.VoiceDetection.WakeWord = "octo"
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetSTTModelDir(t.TempDir())

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetSTTModelDir(t.TempDir())
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Shure MV7", IsDefault: true}}, nil
	})
	view.SetSTTGPUDeviceEnumerator(func() ([]stt.GPUDevice, error) {
		return nil, nil
	})

	view.initializing = true
	_ = view.buildVoiceDetectionCard()
	if !view.initializing {
		t.Fatal("expected buildVoiceDetectionCard to preserve outer initializing=true guard")
	}
	view.syncVoiceSubtitlesControlsFromConfig()
	if !view.initializing {
		t.Fatal("expected syncVoiceSubtitlesControlsFromConfig to preserve outer initializing=true guard")
	}
}

func TestSpeechVocabularyUIControlsAndPreview(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	w := fyneApp.NewWindow("TestVocabUI")

	cfg := config.DefaultConfig()
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceDetection.WakeWord = "octo"

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetSTTModelDir(t.TempDir())

	view := NewSettingsView(w, cfg, nil, nil)
	view.SetSession(sess)
	view.SetSTTModelDir(t.TempDir())
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Shure MV7", IsDefault: true}}, nil
	})
	view.SetSTTGPUDeviceEnumerator(func() ([]stt.GPUDevice, error) {
		return nil, nil
	})

	_ = view.Build()
	view.EnsureTabBuilt(view.speechRecTabItem)
	if view.speechVocabCard == nil || view.speechRecPanel == nil {
		t.Fatal("expected speechVocabCard and speechRecPanel to be initialized")
	}

	view.vsVocabTermsEntry.SetText("MrPoundsign, Proxmox\nCrowdDJ, mrpoundsign")
	view.vsRollingContextCheck.SetChecked(true)
	view.vsAliasSpokenEntry.SetText("town cryer")
	view.vsAliasCanonicalEntry.SetText("TownCrier")
	view.vsAliasCanonicalEntry.OnSubmitted("TownCrier")

	// Save vocabulary terms via the Apply button inside speechVocabCard by invoking OnSubmitted/Apply flow:
	var applyBtn *widget.Button
	var walk func(obj fyne.CanvasObject)
	walk = func(obj fyne.CanvasObject) {
		if btn, ok := obj.(*widget.Button); ok && btn.Text == "Apply" {
			applyBtn = btn
			return
		}
		if sc, ok := obj.(*SectionCard); ok && sc.Content != nil {
			walk(sc.Content)
			return
		}
		if c, ok := obj.(*fyne.Container); ok {
			for _, child := range c.Objects {
				walk(child)
			}
		}
	}
	walk(view.speechVocabCard)
	if applyBtn == nil {
		t.Fatal("expected Apply button inside speechVocabCard")
	}
	test.Tap(applyBtn)

	gotCfg := sess.Config().VoiceSubtitles
	if !slices.Equal(gotCfg.VocabularyTerms, []string{"MrPoundsign", "Proxmox", "CrowdDJ"}) {
		t.Fatalf("expected deduplicated VocabularyTerms [MrPoundsign Proxmox CrowdDJ], got %v", gotCfg.VocabularyTerms)
	}
	if len(gotCfg.VocabularyAliases) != 1 || gotCfg.VocabularyAliases[0].Canonical != "TownCrier" {
		t.Fatalf("expected VocabularyAliases [{town cryer TownCrier}], got %+v", gotCfg.VocabularyAliases)
	}
	if !gotCfg.RollingPromptContext {
		t.Fatal("expected RollingPromptContext=true")
	}
	if !strings.Contains(view.vsPromptPreviewLabel.Text, "MrPoundsign") || !strings.Contains(view.vsPromptPreviewLabel.Text, "TownCrier") {
		t.Fatalf("expected vsPromptPreviewLabel to include saved terms and aliases, got %q", view.vsPromptPreviewLabel.Text)
	}
}
