package ui

import (
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

type mockSettingsExtraPlayer struct {
	mu        sync.Mutex
	playCalls int
	vol       float32
}

func (m *mockSettingsExtraPlayer) Play(samples []float32, rate int) error {
	return m.PlayWithOptions(samples, rate, audio.PlayOptions{Gain: 1.0})
}
func (m *mockSettingsExtraPlayer) PlayWithOptions([]float32, int, audio.PlayOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.playCalls++
	return nil
}
func (m *mockSettingsExtraPlayer) Pause()                                  {}
func (m *mockSettingsExtraPlayer) Resume()                                 {}
func (m *mockSettingsExtraPlayer) ResumeFromSentenceStart()                {}
func (m *mockSettingsExtraPlayer) RewindSentence()                         {}
func (m *mockSettingsExtraPlayer) IsPaused() bool                          { return false }
func (m *mockSettingsExtraPlayer) MarkSentenceBoundary()                   {}
func (m *mockSettingsExtraPlayer) Stop()                                   {}
func (m *mockSettingsExtraPlayer) PanicStop()                              {}
func (m *mockSettingsExtraPlayer) ResetPanic()                             {}
func (m *mockSettingsExtraPlayer) SwitchDevice(string) error               { return nil }
func (m *mockSettingsExtraPlayer) SetVolume(v float32) {
	m.mu.Lock()
	m.vol = v
	m.mu.Unlock()
}
func (m *mockSettingsExtraPlayer) Volume() float32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vol
}
func (m *mockSettingsExtraPlayer) IsPlaying() bool                         { return false }
func (m *mockSettingsExtraPlayer) Close() error                            { return nil }
func (m *mockSettingsExtraPlayer) SetFallbackListener(func(reason string)) {}

func TestSettingsExtraAudioOutputsAndTestButton(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "hp", Name: "Headphones (Private)", DeviceID: "dev-hp", DeviceName: "GoXLR Headphones", Volume: 0.75},
	}

	memStore := config.NewMemoryStore(cfg)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = sess.Close() }()

	hpPlayer := &mockSettingsExtraPlayer{}
	sess.SetExtraPlayerFactory(func(deviceID string) (audio.Player, error) {
		require.Equal(t, "dev-hp", deviceID)
		return hpPlayer, nil
	})

	win := fyneApp.NewWindow("Audio Outputs Test")
	win.Resize(fyne.NewSize(1000, 750))
	defer win.Close()

	sv := NewSettingsView(win, cfg, nil, nil)
	sv.SetSession(sess)
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{
			{ID: "dev-main", Name: "Stream Mix"},
			{ID: "dev-hp", Name: "GoXLR Headphones"},
		}, nil
	})
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return nil, nil
	})
	_ = sv.Build()
	sv.EnsureTabBuilt(sv.audioDevicesTabItem)

	require.NotNil(t, sv.extraOutputsBox)
	var labels []string
	collectLabelsFromObject(sv.extraOutputsBox, &labels)
	require.Contains(t, labels, "Headphones (Private)")

	// Trigger Test button (MediaPlayIcon) on the Headphones row.
	var playBtn *widget.Button
	walkCanvasSubtree(sv.extraOutputsBox, func(o fyne.CanvasObject) bool {
		if btn, ok := o.(*widget.Button); ok && btn.Text == "" && btn.Importance == widget.LowImportance {
			playBtn = btn
			return true
		}
		return false
	})
	require.NotNil(t, playBtn, "expected Test button on extra audio output row")
	test.Tap(playBtn)

	require.Eventually(t, func() bool {
		hpPlayer.mu.Lock()
		defer hpPlayer.mu.Unlock()
		return hpPlayer.playCalls == 1
	}, 2*time.Second, 15*time.Millisecond)
}

func TestBotTabAudioOutputDisplayMapAndSummarizeSubAction(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "hp", Name: "Headphones (Private)", DeviceID: "dev-hp", DeviceName: "GoXLR Phones", Volume: 0.8},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Audio Routing UI Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	labels, l2id, id2l := view.audioOutputDisplayMap(*cfg, "deleted-out")
	require.Equal(t, []string{"Default (Primary Output)", "Headphones (Private)", "Missing Output (deleted-out)"}, labels)
	require.Equal(t, "", l2id["Default (Primary Output)"])
	require.Equal(t, "hp", l2id["Headphones (Private)"])
	require.Equal(t, "Headphones (Private)", id2l["hp"])
	require.Equal(t, "Missing Output (deleted-out)", id2l["deleted-out"])

	sumBeep := view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:          "play_sound",
		SoundPreset:   "double_beep",
		SoundVolume:   0.6,
		AudioOutputID: "hp",
	})
	require.Equal(t, "Play Sound: Double Beep (Reminder) (60%) -> Headphones (Private)", sumBeep)

	sumTTS := view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:          "speak_tts",
		Text:          "Mic is muted",
		AudioOutputID: "hp",
	})
	require.Equal(t, `Speak TTS: "Mic is muted" -> Headphones (Private)`, sumTTS)

	// ttsAudioOutputDisplayMap includes Bot / Response Output option and handles @bot sentinel.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.VoiceDetection.ResponseOutputID = "hp"
	}))
	ttsLabels, ttsL2ID, ttsID2L := ttsAudioOutputDisplayMap(*sess.Config(), config.BotVoiceAudioOutputSentinel)
	require.Equal(t, []string{
		"Default (Primary Output)",
		"Bot / Response Output (Headphones (Private))",
		"Headphones (Private)",
	}, ttsLabels)
	require.Equal(t, config.BotVoiceAudioOutputSentinel, ttsL2ID["Bot / Response Output (Headphones (Private))"])
	require.Equal(t, "Bot / Response Output (Headphones (Private))", ttsID2L[config.BotVoiceAudioOutputSentinel])

	require.Equal(t, `Speak TTS (Bot Voice): "Hi" -> Bot Output (Headphones (Private))`, view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:          "speak_tts",
		Text:          "Hi",
		VoiceMode:     config.TTSVoiceModeBot,
		AudioOutputID: config.BotVoiceAudioOutputSentinel,
	}))
	require.Equal(t, `Speak TTS: "Hi" -> Headphones (Private)`, view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:          "speak_tts",
		Text:          "Hi",
		VoiceMode:     config.TTSVoiceModeDefault,
		AudioOutputID: "hp",
	}))
	require.Equal(t, "Speak TTS ("+cleanVoiceDisplayName("af_bella")+`): "Hi"`, view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:      "speak_tts",
		Text:      "Hi",
		VoiceMode: config.TTSVoiceModeCustom,
		VoiceID:   "af_bella",
	}))

	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.VoiceDetection.ResponseOutputID = ""
	}))
	require.Equal(t, `Speak TTS (Bot Voice): "Hi" -> Bot Output (Primary)`, view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:          "speak_tts",
		Text:          "Hi",
		VoiceMode:     config.TTSVoiceModeBot,
		AudioOutputID: config.BotVoiceAudioOutputSentinel,
	}))
}

func TestBotSpeakTTSEditorModesAndOutputRouting(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.GlobalChatRules.DefaultSpeed = 1.0
	cfg.VoiceDetection.ResponseVoiceID = "bm_lewis"
	cfg.VoiceDetection.ResponseSpeed = 1.25
	cfg.VoiceDetection.ResponseOutputID = "hp"
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "hp", Name: "Headphones (Private)", DeviceID: "dev-hp", DeviceName: "GoXLR Phones", Volume: 0.8},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Speak TTS Editor Test")
	defer win.Close()

	// 1. Legacy unset -> Auto label initially; switching to Bot Voice auto-selects @bot when ResponseOutputID is configured and user hasn't touched output.
	ed := newBotSpeakTTSEditor(win, sess, *cfg, config.BotSubActionDef{
		ID:      "s1",
		Kind:    "speak_tts",
		Enabled: true,
		Text:    "Hello %user%",
	}, false, nil, nil)
	require.Equal(t, botTTSSourceAutoLegacyLabel, ed.voiceModeSelect.Selected)
	require.Equal(t, "Default (Primary Output)", ed.outputSelect.Selected)

	ed.voiceModeSelect.SetSelected(botTTSSourceBotLabel)
	require.Equal(t, "Bot / Response Output (Headphones (Private))", ed.outputSelect.Selected)

	var applied config.BotSubActionDef
	ed.ApplyTo(&applied)
	require.Equal(t, config.TTSVoiceModeBot, applied.VoiceMode)
	require.Equal(t, "", applied.VoiceID)
	require.Zero(t, applied.Speed)
	require.Equal(t, config.BotVoiceAudioOutputSentinel, applied.AudioOutputID)

	// 2. Switching to Custom Voice populates VoiceID/Speed and retains them; switching back to Default clears them.
	ed.voiceModeSelect.SetSelected(botTTSSourceCustomLabel)
	ed.selectedVoiceID = "af_bella"
	ed.selectedSpeed = 0.90
	ed.outputSelect.SetSelected("Headphones (Private)")
	ed.ApplyTo(&applied)
	require.Equal(t, config.TTSVoiceModeCustom, applied.VoiceMode)
	require.Equal(t, "af_bella", applied.VoiceID)
	require.InDelta(t, 0.90, float64(applied.Speed), 0.001)
	require.Equal(t, "hp", applied.AudioOutputID)

	// User-touched output is never overwritten when switching to Bot Voice.
	ed.voiceModeSelect.SetSelected(botTTSSourceDefaultLabel)
	ed.voiceModeSelect.SetSelected(botTTSSourceBotLabel)
	require.Equal(t, "Headphones (Private)", ed.outputSelect.Selected)

	ed.voiceModeSelect.SetSelected(botTTSSourceDefaultLabel)
	ed.ApplyTo(&applied)
	require.Equal(t, config.TTSVoiceModeDefault, applied.VoiceMode)
	require.Equal(t, "", applied.VoiceID)
	require.Zero(t, applied.Speed)

	// 3. Opening an existing action intentionally saved as VoiceMode="bot" + AudioOutputID="" preserves Primary Output.
	edSavedPrimary := newBotSpeakTTSEditor(win, sess, *cfg, config.BotSubActionDef{
		ID:            "s2",
		Kind:          "speak_tts",
		Enabled:       true,
		Text:          "Public bot alert",
		VoiceMode:     config.TTSVoiceModeBot,
		AudioOutputID: "",
	}, false, nil, nil)
	require.Equal(t, botTTSSourceBotLabel, edSavedPrimary.voiceModeSelect.Selected)
	require.Equal(t, "Default (Primary Output)", edSavedPrimary.outputSelect.Selected)

	// 4. Opening a legacy unset step exclusively linked to a voice command displays Bot Voice + @bot,
	// uses origSpeed for preview/summary when set, preserves legacy unset on text-only edits,
	// and restores Primary Output if switching away from Bot Voice without touching output.
	edLegacyVoice := newBotSpeakTTSEditor(win, sess, *cfg, config.BotSubActionDef{
		ID:      "s3",
		Kind:    "speak_tts",
		Enabled: true,
		Text:    "Voice reply",
		Speed:   0.9,
	}, true, nil, nil)
	require.Equal(t, botTTSSourceBotLabel, edLegacyVoice.voiceModeSelect.Selected)
	require.Equal(t, "Bot / Response Output (Headphones (Private))", edLegacyVoice.outputSelect.Selected)
	_, legVoicePreviewSpeed := edLegacyVoice.resolvedPreviewVoiceAndSpeed()
	require.InDelta(t, 0.9, float64(legVoicePreviewSpeed), 0.001)
	require.Contains(t, edLegacyVoice.voiceSummaryLbl.Text, "0.90x")
	edLegacyVoice.textEntry.SetText("Updated voice reply")
	edLegacyVoice.ApplyTo(&applied)
	require.Equal(t, "Updated voice reply", applied.Text)
	require.Equal(t, "", applied.VoiceMode)
	require.InDelta(t, 0.9, float64(applied.Speed), 0.001)
	require.Equal(t, "", applied.AudioOutputID)
	edLegacyVoice.voiceModeSelect.SetSelected(botTTSSourceCustomLabel)
	require.Equal(t, "Default (Primary Output)", edLegacyVoice.outputSelect.Selected)
	edLegacyVoice.ApplyTo(&applied)
	require.Equal(t, config.TTSVoiceModeCustom, applied.VoiceMode)
	require.Equal(t, "", applied.AudioOutputID)

	// 5. Legacy unset step on a shared action preserves VoiceMode="", Speed, and AudioOutputID on text-only edits,
	// and explicitly selecting Default saves VoiceMode="default".
	edLegacyShared := newBotSpeakTTSEditor(win, sess, *cfg, config.BotSubActionDef{
		ID:      "s4",
		Kind:    "speak_tts",
		Enabled: true,
		Text:    "Shared reply",
		Speed:   0.9,
	}, false, nil, nil)
	require.Equal(t, botTTSSourceAutoLegacyLabel, edLegacyShared.voiceModeSelect.Selected)
	edLegacyShared.textEntry.SetText("Edited shared reply")
	edLegacyShared.ApplyTo(&applied)
	require.Equal(t, "", applied.VoiceMode)
	require.InDelta(t, 0.9, float64(applied.Speed), 0.001)
	require.Equal(t, "", applied.AudioOutputID)

	edLegacyShared.voiceModeSelect.SetSelected(botTTSSourceDefaultLabel)
	edLegacyShared.ApplyTo(&applied)
	require.Equal(t, config.TTSVoiceModeDefault, applied.VoiceMode)
	require.Zero(t, applied.Speed)

	// 6. Custom preview and summary fall back to GlobalChatRules.DefaultSpeed when step Speed is 0.
	customSpeedCfg := *cfg
	customSpeedCfg.GlobalChatRules.DefaultSpeed = 1.3
	edCustomFallback := newBotSpeakTTSEditor(win, sess, customSpeedCfg, config.BotSubActionDef{
		ID:        "s5",
		Kind:      "speak_tts",
		Enabled:   true,
		Text:      "Custom default speed",
		VoiceMode: config.TTSVoiceModeCustom,
		VoiceID:   "af_bella",
		Speed:     0,
	}, false, nil, nil)
	_, previewSpeed := edCustomFallback.resolvedPreviewVoiceAndSpeed()
	require.InDelta(t, 1.3, float64(previewSpeed), 0.001)
	require.Contains(t, edCustomFallback.voiceSummaryLbl.Text, "1.30x")

	// 7. Configured output sharing the generated Bot label retains its own distinct output ID.
	collidingCfg := config.DefaultConfig()
	collidingCfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "real-bot-name", Name: "Bot / Response Output (Primary Output)", DeviceID: "dev-1", DeviceName: "Speakers", Volume: 1.0},
	}
	colLabels, colL2ID, colID2L := ttsAudioOutputDisplayMap(*collidingCfg, "real-bot-name")
	require.Equal(t, "real-bot-name", colL2ID["Bot / Response Output (Primary Output)"])
	botLabel := colID2L[config.BotVoiceAudioOutputSentinel]
	require.NotEqual(t, "Bot / Response Output (Primary Output)", botLabel)
	require.Equal(t, config.BotVoiceAudioOutputSentinel, colL2ID[botLabel])
	require.Contains(t, colLabels, botLabel)
	require.Contains(t, colLabels, "Bot / Response Output (Primary Output)")
}
