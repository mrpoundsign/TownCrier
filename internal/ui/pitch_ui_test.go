package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func TestPitchFormattingAndVoiceSpeedPitchField(t *testing.T) {
	if got := FormatPitchSemitones(0); got != "0 st" {
		t.Errorf("FormatPitchSemitones(0) = %q, want '0 st'", got)
	}
	if got := FormatPitchSemitones(3.0); got != "+3 st" {
		t.Errorf("FormatPitchSemitones(3.0) = %q, want '+3 st'", got)
	}
	if got := FormatPitchSemitones(-2.5); got != "-2.5 st" {
		t.Errorf("FormatPitchSemitones(-2.5) = %q, want '-2.5 st'", got)
	}

	if got := FormatVoiceSpeedPitchSummary("af_bella", 1.1, 0); strings.Contains(got, "st") {
		t.Errorf("zero pitch should stay omitted in summary, got %q", got)
	}
	if got := FormatVoiceSpeedPitchSummary("af_bella", 1.1, 4.5); !strings.Contains(got, "+4.5 st") {
		t.Errorf("non-zero pitch should appear in summary, got %q", got)
	}

	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test VoiceSpeedPitchField")
	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	field := NewVoiceSpeedPitchField(win, session, "Edit Voice", "af_bella", 1.0, 3.0, nil, nil)
	if field.Pitch() != 3.0 {
		t.Fatalf("Pitch() = %v, want 3.0", field.Pitch())
	}
	if !strings.Contains(field.Label.Text, "+3 st") {
		t.Errorf("expected summary to include '+3 st', got %q", field.Label.Text)
	}

	field.SetBaseSpeedProvider(func() float32 { return 1.0 })
	field.SetBasePitchProvider(func() float32 { return 2.0 })
	if !strings.Contains(field.Label.Text, "+5 st effective") {
		t.Errorf("expected effective pitch '+5 st effective' in summary, got %q", field.Label.Text)
	}

	field.SetVoiceSpeedPitch("am_adam", 1.25, -4.0)
	if field.VoiceID() != "am_adam" || field.Speed() != 1.25 || field.Pitch() != -4.0 {
		t.Errorf("unexpected field state after SetVoiceSpeedPitch: voice=%q speed=%v pitch=%v", field.VoiceID(), field.Speed(), field.Pitch())
	}
}

func TestBotSpeakTTSEditorPitchPersistenceAndPreview(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test BotSpeakTTSEditor Pitch")

	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "af_bella"
	cfg.GlobalChatRules.DefaultSpeed = 1.0
	cfg.GlobalChatRules.DefaultPitch = 1.5
	cfg.VoiceDetection.ResponseVoiceID = "bm_lewis"
	cfg.VoiceDetection.ResponseSpeed = 1.2
	cfg.VoiceDetection.ResponsePitch = -3.0

	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	// 1. Custom mode preserves explicit pitch and displays it in details
	curCustom := config.BotSubActionDef{
		Kind:      "speak_tts",
		Text:      "Chipmunk time!",
		VoiceMode: config.TTSVoiceModeCustom,
		VoiceID:   "af_bella",
		Speed:     1.0,
		Pitch:     6.0,
	}
	edCustom := newBotSpeakTTSEditor(win, session, *cfg, curCustom, false, nil, nil)
	if !strings.Contains(edCustom.voiceSummaryLbl.Text, "+6 st") {
		t.Errorf("expected custom summary to show '+6 st', got %q", edCustom.voiceSummaryLbl.Text)
	}
	_, _, pvPitch := edCustom.resolvedPreviewVoiceSpeedPitch()
	if pvPitch != 6.0 {
		t.Errorf("custom preview pitch = %v, want 6.0", pvPitch)
	}
	var outCustom config.BotSubActionDef
	edCustom.ApplyTo(&outCustom)
	if outCustom.Pitch != 6.0 {
		t.Errorf("ApplyTo custom pitch = %v, want 6.0", outCustom.Pitch)
	}

	// 2. Bot mode resolves ResponsePitch and clears sub-action Pitch on ApplyTo
	edBot := newBotSpeakTTSEditor(win, session, *cfg, config.BotSubActionDef{
		Kind:      "speak_tts",
		Text:      "Bot response",
		VoiceMode: config.TTSVoiceModeBot,
	}, true, nil, nil)
	_, _, botPitch := edBot.resolvedPreviewVoiceSpeedPitch()
	if botPitch != -3.0 {
		t.Errorf("bot preview pitch = %v, want -3.0", botPitch)
	}
	if !strings.Contains(edBot.voiceSummaryLbl.Text, "-3 st") {
		t.Errorf("expected bot summary to show '-3 st', got %q", edBot.voiceSummaryLbl.Text)
	}
	outBot := config.BotSubActionDef{Pitch: 5.0}
	edBot.ApplyTo(&outBot)
	if outBot.Pitch != 0 {
		t.Errorf("ApplyTo bot mode should clear sub-action Pitch, got %v", outBot.Pitch)
	}
}

func TestVoiceBlenderSavesAndEditsPitch(t *testing.T) {
	t.Cleanup(func() { tts.SetCustomVoiceBlends(nil) })

	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test VoiceBlender Pitch")

	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{tts.ModelSupertonic}
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	vb := NewVoiceBlenderView(win, session, nil, nil, nil)
	vb.voiceASelect.SetSelected(vb.voiceIDToLabel["supertonic:f1"])
	vb.voiceBSelect.SetSelected(vb.voiceIDToLabel["supertonic:m2"])
	vb.pitchSlider.SetValue(5.5)
	vb.nameEntry.SetText("Squeaky Host")
	vb.onSaveTapped()

	saved := session.Config().TTS.CustomBlends
	if len(saved) != 1 {
		t.Fatalf("expected 1 saved blend, got %d", len(saved))
	}
	if saved[0].Pitch != 5.5 {
		t.Errorf("saved blend Pitch = %v, want 5.5", saved[0].Pitch)
	}
	if got := tts.CustomBlendPitch(saved[0].ID); got != 5.5 {
		t.Errorf("tts.CustomBlendPitch(%q) = %v, want 5.5", saved[0].ID, got)
	}

	// Editing the saved blend restores pitchSlider; cancelling resets to 0.
	vb.startEditingBlend(saved[0])
	if vb.pitchSlider.Value != 5.5 || vb.pitchLabel.Text != "+5.5 st" {
		t.Errorf("startEditingBlend did not restore pitch: slider=%v label=%q", vb.pitchSlider.Value, vb.pitchLabel.Text)
	}
	vb.clearEditState()
	if vb.pitchSlider.Value != 0 || vb.pitchLabel.Text != "0 st" {
		t.Errorf("clearEditState did not reset pitch: slider=%v label=%q", vb.pitchSlider.Value, vb.pitchLabel.Text)
	}
}

func TestPlatformOverridesVoiceSelectCopiesGlobalPitchToCustom(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test PlatformOverrides Pitch")

	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.GlobalChatRules.DefaultSpeed = 1.0
	cfg.GlobalChatRules.DefaultPitch = 4.5
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	ctrl := NewPlatformOverridesControl(win, session, "twitch", "Twitch", func(fn func(c *config.Config)) {
		_ = session.UpdateConfig(fn)
	}, nil)
	if len(ctrl.VoiceSelect.Options) < 2 {
		t.Fatalf("expected 2 voice options, got %v", ctrl.VoiceSelect.Options)
	}
	if !strings.Contains(ctrl.VoiceSelect.Options[1], "+4.5 st") {
		t.Fatalf("expected custom option preview to include '+4.5 st', got %q", ctrl.VoiceSelect.Options[1])
	}

	// Switch from Global to Custom via dropdown; DefaultPitch must inherit GlobalChatRules.DefaultPitch
	// even though DefaultSpeed is already initialized to 1.0.
	ctrl.VoiceSelect.SetSelected(ctrl.VoiceSelect.Options[1])
	ov := session.Config().Platforms["twitch"].Overrides
	if ov.VoiceOverrideMode != config.OverrideModeCustom {
		t.Fatalf("VoiceOverrideMode = %q, want %q", ov.VoiceOverrideMode, config.OverrideModeCustom)
	}
	if ov.DefaultPitch != 4.5 {
		t.Errorf("DefaultPitch = %v, want 4.5", ov.DefaultPitch)
	}
}

func TestBotResponsePitchOnlySummaryAndEditorDetails(t *testing.T) {
	if got := formatVoiceResponseSummary("", 0, 0); got != "Global Default TTS Voice" {
		t.Errorf("formatVoiceResponseSummary empty = %q, want 'Global Default TTS Voice'", got)
	}
	if got := formatVoiceResponseSummary("", 0, -4.0); got != "Global Default TTS Voice (-4 st)" {
		t.Errorf("formatVoiceResponseSummary pitch-only = %q, want 'Global Default TTS Voice (-4 st)'", got)
	}

	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test Bot Pitch Only")

	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.GlobalChatRules.DefaultSpeed = 1.0
	cfg.VoiceDetection.ResponseVoiceID = ""
	cfg.VoiceDetection.ResponsePitch = -4.0
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	ed := newBotSpeakTTSEditor(win, session, *cfg, config.BotSubActionDef{
		Kind:      "speak_tts",
		Text:      "Pitch-only bot voice",
		VoiceMode: config.TTSVoiceModeBot,
	}, true, nil, nil)
	if !strings.Contains(ed.voiceSummaryLbl.Text, "-4 st") {
		t.Errorf("expected pitch-only bot summary to include '-4 st', got %q", ed.voiceSummaryLbl.Text)
	}
}
