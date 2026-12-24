package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func (v *SettingsView) hasRunningMicActivityPlugin() bool {
	return v.session != nil && v.session.PluginManager() != nil && v.session.PluginManager().HasRunningMicActivitySubscribers()
}

func (v *SettingsView) refreshAudioSourceStrips() {
	if v == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	micName := strings.TrimSpace(cfg.Audio.MicDeviceName)
	if micName == "" {
		micName = "Default Microphone"
	}
	outName := strings.TrimSpace(cfg.Audio.DeviceName)
	if outName == "" {
		outName = "Default Audio Device"
	}

	if v.ttsOutputDeviceLbl != nil {
		v.ttsOutputDeviceLbl.SetText(outName)
	}
	if v.micGateSourceLbl != nil {
		v.micGateSourceLbl.SetText(micName + " (Shared Microphone Input)")
	}
	if v.sttMicSourceLbl != nil {
		v.sttMicSourceLbl.SetText(micName + " (Shared Microphone Input)")
	}

	initThresh := cfg.Audio.MicThresholdDB
	if initThresh == 0 {
		initThresh = config.DefaultMicThresholdDB
	}
	duckPct := int(math.Round(float64(cfg.Audio.MicDuckLevel) * 100))
	if duckPct <= 0 || duckPct > 100 {
		duckPct = 20
	}
	micGateSummary := "Off (Disabled)"
	switch config.NormalizeMicGateMode(cfg.Audio.MicGateMode) {
	case config.MicGateModeDuck:
		micGateSummary = fmt.Sprintf("Duck TTS to %d%% below %.0f dB", duckPct, initThresh)
	case config.MicGateModePause:
		micGateSummary = fmt.Sprintf("Pause speech above %.0f dB", initThresh)
	}
	if v.ttsMicGateSummaryLbl != nil {
		v.ttsMicGateSummaryLbl.SetText(micGateSummary)
	}

	describeSound := func(enabled bool, customPath, builtinName string) string {
		if !enabled {
			return "Off"
		}
		clean := strings.TrimSpace(customPath)
		if clean == "" {
			return "On — " + builtinName
		}
		return "On — " + filepath.Base(clean)
	}
	if v.ttsOfflineChimeLbl != nil {
		v.ttsOfflineChimeLbl.SetText(describeSound(cfg.TTS.PlayAlertWhenDisabled, cfg.TTS.AlertSoundPath, "Built-in harmonic chime"))
	}
	if v.wakeBeepSummaryLbl != nil {
		v.wakeBeepSummaryLbl.SetText(describeSound(cfg.VoiceDetection.EffectiveWakeSoundEnabled(), "", "Built-in activation beep"))
	}
	if v.translationChimeSummaryLbl != nil {
		v.translationChimeSummaryLbl.SetText(describeSound(cfg.Translation.PlayChimeBeforeSpeak, cfg.Translation.ChimeSoundPath, "Built-in 3-note chime"))
	}
	if v.rulesMentionSoundSummaryLbl != nil {
		if config.NormalizeIgnoreMentionsMode(cfg.GlobalChatRules.IgnoreMentionsMode) == config.IgnoreMentionsOff {
			v.rulesMentionSoundSummaryLbl.SetText("Inactive (select an ignore mode above)")
		} else {
			v.rulesMentionSoundSummaryLbl.SetText(describeSound(cfg.GlobalChatRules.PlayAlertOnIgnoredMention, "", "Built-in alert chime"))
		}
	}

	if v.audioConsumerPills[0] != nil {
		gateActive := config.NormalizeMicGateMode(cfg.Audio.MicGateMode) != config.MicGateModeOff
		gateTone := badgeSlate
		if gateActive {
			gateTone = badgeEmerald
		}
		sttTone := badgeSlate
		if cfg.EffectiveVoiceDetectionEnabled() {
			sttTone = badgeEmerald
		}
		subTone := badgeSlate
		if cfg.EffectiveVoiceSubtitlesEnabled() {
			subTone = badgeEmerald
		}
		pluginMicTone := badgeSlate
		if v.hasRunningMicActivityPlugin() {
			pluginMicTone = badgeEmerald
		}
		v.audioConsumerPills[0].SetTone(gateTone)
		v.audioConsumerPills[1].SetTone(pluginMicTone)
		v.audioConsumerPills[2].SetTone(sttTone)
		v.audioConsumerPills[3].SetTone(subTone)
		v.audioConsumerPills[4].SetTone(sttTone)
	}
}

func (v *SettingsView) buildAudioInputOutputCards() *SectionCard {
	v.deviceSelect = widget.NewSelect([]string{"Default Audio Device"}, func(selected string) {
		if v.initializing {
			return
		}
		devHex := v.deviceMap[selected]

		v.updateConfig(func(c *config.Config) {
			c.Audio.DeviceName = selected
			c.Audio.DeviceID = devHex
		})
		v.refreshAudioSourceStrips()

		if v.player != nil {
			player := v.player
			selName := selected
			v.ensureTasks().RunLatest("switch_audio_device", func(ctx context.Context) UIEvent {
				if ctx.Err() != nil {
					return nil
				}
				err := player.SwitchDevice(devHex)
				if ctx.Err() != nil {
					return nil
				}
				if err != nil {
					return settingsStatusEvent{target: v, msg: fmt.Sprintf("Failed to switch audio device: %v", err)}
				}
				return settingsStatusEvent{target: v, msg: "Active audio device: " + selName}
			})
		}
	})

	v.refreshDeviceList()

	refreshBtn := widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		v.refreshDeviceList()
		v.setStatus("Audio device list refreshed.")
	})
	v.deviceRefreshBtn = refreshBtn

	testOutputBtn := widget.NewButtonWithIcon("Test Output", theme.MediaPlayIcon(), func() {
		sess := v.session
		player := v.player
		v.ensureTasks().RunLatest("audio_test_chime", func(ctx context.Context) UIEvent {
			if ctx.Err() != nil {
				return nil
			}
			var err error
			if sess != nil {
				err = sess.PlayAlertSound(true)
			} else if player != nil {
				cache := audio.NewAlertSoundCache()
				samples, rate, loadErr := cache.Resolve("")
				if loadErr != nil {
					err = loadErr
				} else {
					err = player.Play(samples, rate)
				}
			}
			if err != nil {
				return settingsStatusEvent{target: v, msg: "Warning: Audio output test failed: " + err.Error()}
			}
			return settingsStatusEvent{target: v, msg: "Played test chime on active audio output."}
		})
	})

	deviceRow := NewFormRow(136, "Output Device:", container.NewBorder(nil, nil, nil, container.NewHBox(refreshBtn, testOutputBtn), v.deviceSelect))

	v.micDeviceSelect = widget.NewSelect([]string{"Default Microphone"}, func(selected string) {
		if v.initializing {
			return
		}
		devHex := v.micDeviceMap[selected]

		v.updateConfig(func(c *config.Config) {
			c.Audio.MicDeviceName = selected
			c.Audio.MicDeviceID = devHex
		})
		v.refreshAudioSourceStrips()
		v.setStatus("Active shared microphone input: " + selected)
	})
	v.refreshCaptureDeviceList()

	micRefreshBtn := widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		v.refreshCaptureDeviceList()
		v.setStatus("Microphone input list refreshed.")
	})
	v.micDeviceRefreshBtn = micRefreshBtn

	initThresh := v.cfg.Audio.MicThresholdDB
	if initThresh == 0 {
		initThresh = config.DefaultMicThresholdDB
	}
	v.micThresholdLabel = widget.NewLabel(fmt.Sprintf("%.0f dB", initThresh))
	v.micThresholdSlider = widget.NewSlider(-55, -10)
	v.micThresholdSlider.Step = 1
	v.micThresholdSlider.SetValue(float64(initThresh))
	v.micThresholdSlider.OnChanged = func(val float64) {
		v.micThresholdLabel.SetText(fmt.Sprintf("%.0f dB", val))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicThresholdDB = float32(val)
		})
		v.refreshAudioSourceStrips()
	}

	initRelMs := v.cfg.Audio.MicReleaseMs
	if initRelMs <= 0 {
		initRelMs = config.DefaultMicReleaseMs
	}
	v.micReleaseLabel = widget.NewLabel(fmt.Sprintf("%d ms", initRelMs))
	v.micReleaseSlider = widget.NewSlider(100, 2000)
	v.micReleaseSlider.Step = 50
	v.micReleaseSlider.SetValue(float64(initRelMs))
	v.micReleaseSlider.OnChanged = func(val float64) {
		ms := int(math.Round(val))
		v.micReleaseLabel.SetText(fmt.Sprintf("%d ms", ms))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicReleaseMs = ms
		})
	}

	v.audioInputMicBar = NewLevelMeter()
	v.audioInputMicStatus = widget.NewLabel("Listening")
	v.audioConsumerPills = [5]*StatusPill{
		NewStatusPill("Mic Ducking Gate", badgeSlate),
		NewStatusPill("Plugins (Mic Ducking)", badgeSlate),
		NewStatusPill("Speech Recognition (Whisper)", badgeSlate),
		NewStatusPill("Live Subtitles", badgeSlate),
		NewStatusPill("Bot Voice Commands", badgeSlate),
	}
	v.audioInputConsumersBox = container.NewHBox(
		v.audioConsumerPills[0],
		v.audioConsumerPills[1],
		v.audioConsumerPills[2],
		v.audioConsumerPills[3],
		v.audioConsumerPills[4],
	)
	v.micMuteStateLbl = widget.NewLabel("Active")
	v.micMuteBtn = widget.NewButtonWithIcon("Mute Mic", theme.VolumeUpIcon(), func() {
		if v.session == nil {
			return
		}
		muted := v.session.ToggleMicMuted()
		v.refreshMicMuteControls()
		v.refreshOBSMuteSyncStatus()
		switch {
		case muted:
			v.setStatus("Microphone muted across TownCrier.")
		case v.session.IsMicManualOverride():
			v.setStatus("Microphone unmuted in TownCrier (manual override while OBS source is muted).")
		default:
			v.setStatus("Microphone unmuted across TownCrier.")
		}
	})
	v.micMuteBtn.Importance = widget.LowImportance
	v.refreshMicMuteControls()

	v.micGateStatusLabel = widget.NewLabel("")
	v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
	v.syncMicGateEnablement(v.cfg.Audio.MicGateMode)

	v.audioInputCard = NewSectionCard(
		"Microphone Input",
		"Single shared WASAPI microphone and voice activity gate used by TTS Mic Gate, Plugins, Speech Recognition, Live Subtitles, and Bot Voice Commands",
		container.NewVBox(
			NewSubgroupBox(container.NewVBox(
				NewFormRow(136, "Microphone Input:", container.NewBorder(nil, nil, nil, micRefreshBtn, v.micDeviceSelect)),
				NewFormRow(136, "Microphone Mute:", container.NewBorder(nil, nil, nil, v.micMuteBtn, v.micMuteStateLbl)),
				NewFormRow(136, "Live Mic Level:", container.NewBorder(nil, nil, nil, v.audioInputMicStatus, v.audioInputMicBar)),
				NewFormRow(136, "Active Consumers:", v.audioInputConsumersBox),
			)),
			NewSubsectionHeader("Voice Activity Gate (Shared by TTS & Plugins)"),
			NewSubgroupBox(container.NewVBox(
				NewFormRow(146, "Voice Threshold:", container.NewBorder(nil, nil, nil, v.micThresholdLabel, v.micThresholdSlider)),
				NewFormRow(146, "Release Hold Delay:", container.NewBorder(nil, nil, nil, v.micReleaseLabel, v.micReleaseSlider)),
				NewFormRow(146, "Gate Status:", container.NewThemeOverride(v.micGateStatusLabel, sharedMutedTextTheme)),
			)),
		),
	)

	outputConsumers := container.NewHBox(
		NewStatusPill("TTS Speech", badgeEmerald),
		NewStatusPill("Alert Chimes", badgeSky),
		NewStatusPill("Wake Beep", badgeSky),
		NewStatusPill("Translation Chime", badgeSky),
	)
	masterVolLbl := widget.NewLabel("Controlled by the Vol slider in the top header bar.")
	masterVolLbl.Wrapping = fyne.TextWrapWord

	emptyOutLbl := widget.NewLabel("No extra outputs configured. Add one to route reminders or sounds privately (e.g. headphones only).")
	emptyOutLbl.Wrapping = fyne.TextWrapWord
	v.extraOutputsEmptyLbl = container.NewThemeOverride(emptyOutLbl, sharedMutedTextTheme)
	v.extraOutputsBox = container.NewVBox()
	v.extraOutputsKeyed = nil
	v.refreshExtraOutputs()

	addOutputBtn := widget.NewButtonWithIcon("Add Output", theme.ContentAddIcon(), func() {
		v.openAudioOutputDialog(-1)
	})
	addOutputBtn.Importance = widget.HighImportance
	extraHeader := container.NewBorder(nil, nil, NewSubsectionHeader("Additional Audio Outputs"), addOutputBtn)
	extraNote := widget.NewLabel("Define extra WASAPI outputs (e.g. private headphones) for Bot alerts, sound effects, and private TTS cues.")
	extraNote.Wrapping = fyne.TextWrapWord

	playbackCard := NewSectionCard(
		"Audio Output Device",
		"Primary WASAPI playback target and optional named secondary audio outputs",
		container.NewVBox(
			NewSubgroupBox(container.NewVBox(
				deviceRow,
				NewFormRow(136, "Active Consumers:", outputConsumers),
				NewFormRow(136, "Master Volume:", container.NewThemeOverride(masterVolLbl, sharedMutedTextTheme)),
			)),
			extraHeader,
			NewSubgroupBox(container.NewVBox(
				container.NewThemeOverride(extraNote, sharedMutedTextTheme),
				v.extraOutputsEmptyLbl,
				v.extraOutputsBox,
			)),
		),
	)

	return playbackCard
}

func (v *SettingsView) buildMicGateCard() *SectionCard {
	v.micGateModeSelect = widget.NewSelect(MicGateModeOptions, func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseMicGateModeLabel(selected)
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicGateMode = mode
		})
		v.syncMicGateEnablement(mode)
		v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
		v.refreshAudioSourceStrips()
		v.setStatus("Microphone VAD Gate mode set to: " + selected)
	})
	v.micGateModeSelect.SetSelected(FormatMicGateModeLabel(v.cfg.Audio.MicGateMode))

	initDuckPct := int(math.Round(float64(v.cfg.Audio.MicDuckLevel) * 100))
	if initDuckPct <= 0 || initDuckPct > 100 {
		initDuckPct = 20
	}
	v.micDuckLabel = widget.NewLabel(fmt.Sprintf("%d%%", initDuckPct))
	v.micDuckSlider = widget.NewSlider(5, 80)
	v.micDuckSlider.Step = 5
	v.micDuckSlider.SetValue(float64(initDuckPct))
	v.micDuckSlider.OnChanged = func(val float64) {
		pct := int(math.Round(val))
		v.micDuckLabel.SetText(fmt.Sprintf("%d%%", pct))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicDuckLevel = float32(pct) / 100.0
		})
		v.refreshAudioSourceStrips()
	}

	v.micLevelBar = NewLevelMeter()
	v.syncMicGateEnablement(v.cfg.Audio.MicGateMode)

	v.micGateSourceLbl = widget.NewLabel("Default Microphone (Shared Microphone Input)")
	v.micGateSourceLbl.Truncation = fyne.TextTruncateEllipsis
	changeMicBtn := widget.NewButton("Configure in Audio & Devices →", func() {
		v.openAudioDevicesTab(0)
	})
	changeMicBtn.Importance = widget.LowImportance

	micGateNote := widget.NewLabel("Voice Threshold and Release Hold Delay are configured under Audio & Devices → Input and shared with plugins.")
	micGateNote.Wrapping = fyne.TextWrapWord

	micSourceRow := NewFormRow(146, "Shared Microphone:", container.NewBorder(nil, nil, nil, changeMicBtn, container.NewThemeOverride(v.micGateSourceLbl, sharedMutedTextTheme)))
	micModeRow := NewFormRow(146, "Mic VAD Gate Mode:", v.micGateModeSelect)
	micDuckRow := NewFormRow(146, "Ducked TTS Volume:", container.NewBorder(nil, nil, nil, v.micDuckLabel, v.micDuckSlider))
	micMeterRow := NewFormRow(146, "Live Level:", v.micLevelBar)

	return NewSectionCard(
		"Microphone Voice Activity Gate & Ducking",
		"Automatically duck or pause TTS speech while you speak into your microphone",
		NewSubgroupBox(container.NewVBox(
			micSourceRow,
			micModeRow,
			micDuckRow,
			micMeterRow,
			container.NewThemeOverride(micGateNote, sharedMutedTextTheme),
		)),
	)
}

func formatSpatialWidthLabel(deg float64) string {
	d := int(math.Round(deg))
	tag := "Standard"
	switch {
	case d <= 45:
		tag = "Narrow"
	case d > 75:
		tag = "Wide"
	}
	return fmt.Sprintf("±%d° (%s)", d, tag)
}

func formatSpatialDistanceLabel(m float64) string {
	var tag string
	switch {
	case m <= 1.5:
		tag = "Close"
	case m <= 3.0:
		tag = "Medium"
	case m <= 4.5:
		tag = "Far"
	default:
		tag = "Very Far"
	}
	return fmt.Sprintf("%.1f m (%s)", m, tag)
}

func formatSpatialAmbienceLabel(pct float64) string {
	p := int(math.Round(pct))
	var tag string
	switch {
	case p <= 0:
		tag = "Dry"
	case p <= 35:
		tag = "Subtle"
	case p <= 70:
		tag = "Studio"
	default:
		tag = "Lively Room"
	}
	return fmt.Sprintf("%d%% (%s)", p, tag)
}

func (v *SettingsView) buildSpatialAudioCard() *SectionCard {
	spatialCfg := config.NormalizeSpatialAudioConfig(v.readConfig().Audio.SpatialAudio)

	v.spatialEnabledCheck = widget.NewCheck("Enable 3D Audience Spatial Audio", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.Enabled = checked
		})
		v.syncSpatialAudioEnablement(checked)
		if checked {
			v.setStatus("3D Audience Spatial Audio enabled.")
		} else {
			v.setStatus("3D Audience Spatial Audio disabled.")
		}
	})
	v.spatialEnabledCheck.SetChecked(spatialCfg.Enabled)

	v.spatialWidthLabel = widget.NewLabel(formatSpatialWidthLabel(float64(spatialCfg.StageWidthDeg)))
	v.spatialWidthSlider = widget.NewSlider(float64(config.MinSpatialStageWidthDeg), float64(config.MaxSpatialStageWidthDeg))
	v.spatialWidthSlider.Step = 5
	v.spatialWidthSlider.SetValue(float64(spatialCfg.StageWidthDeg))
	v.spatialWidthSlider.OnChanged = func(val float64) {
		v.spatialWidthLabel.SetText(formatSpatialWidthLabel(val))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.StageWidthDeg = float32(math.Round(val))
		})
	}

	v.spatialDistanceLabel = widget.NewLabel(formatSpatialDistanceLabel(float64(spatialCfg.DistanceM)))
	v.spatialDistanceSlider = widget.NewSlider(float64(config.MinSpatialDistanceM), float64(config.MaxSpatialDistanceM))
	v.spatialDistanceSlider.Step = 0.5
	v.spatialDistanceSlider.SetValue(float64(spatialCfg.DistanceM))
	v.spatialDistanceSlider.OnChanged = func(val float64) {
		rounded := math.Round(val*2.0) / 2.0
		v.spatialDistanceLabel.SetText(formatSpatialDistanceLabel(rounded))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.DistanceM = float32(rounded)
		})
	}

	initAmbPct := math.Round(float64(spatialCfg.RoomAmbience) * 100.0)
	v.spatialAmbienceLabel = widget.NewLabel(formatSpatialAmbienceLabel(initAmbPct))
	v.spatialAmbienceSlider = widget.NewSlider(0, 100)
	v.spatialAmbienceSlider.Step = 5
	v.spatialAmbienceSlider.SetValue(initAmbPct)
	v.spatialAmbienceSlider.OnChanged = func(val float64) {
		v.spatialAmbienceLabel.SetText(formatSpatialAmbienceLabel(val))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.RoomAmbience = float32(math.Round(val)) / 100.0
		})
	}

	v.spatialAlertsCheck = widget.NewCheck("Spatialize alerts & events (otherwise front-and-center)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.SpatializeAlerts = checked
		})
	})
	v.spatialAlertsCheck.SetChecked(spatialCfg.SpatializeAlerts)

	v.spatialTestBtn = widget.NewButtonWithIcon("Test 3D Sweep", theme.MediaPlayIcon(), func() {
		if v.session == nil {
			v.setStatus("3D audio sweep requires an active session.")
			return
		}
		if !v.spatialTesting.CompareAndSwap(false, true) {
			return
		}
		v.setStatus("Playing 3D spatial sweep (Front Left → Center → Back Row Right → Front Right)...")
		sess := v.session
		v.ensureTasks().RunLatest("spatial_sweep", func(ctx context.Context) UIEvent {
			defer v.spatialTesting.Store(false)
			err := sess.TestSpatialAudioSweep(ctx)
			switch {
			case errors.Is(err, app.ErrSpatialSweepInterrupted):
				v.setStatus("3D spatial sweep interrupted (Emergency Panic Mute active).")
			case errors.Is(err, app.ErrSpatialSweepPaused):
				v.setStatus("Resume speech before running the 3D spatial sweep.")
			case err != nil:
				v.setStatus("Warning: 3D spatial sweep failed: " + err.Error())
			default:
				v.setStatus("Completed 3D spatial sweep.")
			}
			return nil
		})
	})

	note := widget.NewLabel("Designed for headphones: each chatter is pinned to a consistent seat in front of you via MIT KEMAR HRTF on the active output device (so OBS captures the exact same mix).")
	note.Wrapping = fyne.TextWrapWord

	v.syncSpatialAudioEnablement(spatialCfg.Enabled)

	return NewSectionCard(
		"3D Audience Spatial Audio (Headphones)",
		"Place each chatter at a unique, consistent seat in front of you using MIT KEMAR binaural HRTF",
		NewSubgroupBox(container.NewVBox(
			container.NewBorder(nil, nil, nil, v.spatialTestBtn, v.spatialEnabledCheck),
			NewFormRow(136, "Stage Width:", container.NewBorder(nil, nil, nil, v.spatialWidthLabel, v.spatialWidthSlider)),
			NewFormRow(136, "Audience Distance:", container.NewBorder(nil, nil, nil, v.spatialDistanceLabel, v.spatialDistanceSlider)),
			NewFormRow(136, "Room Ambience:", container.NewBorder(nil, nil, nil, v.spatialAmbienceLabel, v.spatialAmbienceSlider)),
			v.spatialAlertsCheck,
			container.NewThemeOverride(note, sharedMutedTextTheme),
		)),
	)
}

func (v *SettingsView) syncSpatialAudioEnablement(enabled bool) {
	if v.spatialWidthSlider != nil {
		if enabled {
			v.spatialWidthSlider.Enable()
		} else {
			v.spatialWidthSlider.Disable()
		}
	}
	if v.spatialDistanceSlider != nil {
		if enabled {
			v.spatialDistanceSlider.Enable()
		} else {
			v.spatialDistanceSlider.Disable()
		}
	}
	if v.spatialAmbienceSlider != nil {
		if enabled {
			v.spatialAmbienceSlider.Enable()
		} else {
			v.spatialAmbienceSlider.Disable()
		}
	}
	if v.spatialAlertsCheck != nil {
		if enabled {
			v.spatialAlertsCheck.Enable()
		} else {
			v.spatialAlertsCheck.Disable()
		}
	}
}

func (v *SettingsView) syncSpatialAudioControlsFromConfig() {
	spatialCfg := config.NormalizeSpatialAudioConfig(v.readConfig().Audio.SpatialAudio)
	if v.spatialEnabledCheck != nil {
		v.spatialEnabledCheck.SetChecked(spatialCfg.Enabled)
	}
	if v.spatialWidthSlider != nil {
		v.spatialWidthSlider.SetValue(float64(spatialCfg.StageWidthDeg))
	}
	if v.spatialWidthLabel != nil {
		v.spatialWidthLabel.SetText(formatSpatialWidthLabel(float64(spatialCfg.StageWidthDeg)))
	}
	if v.spatialDistanceSlider != nil {
		v.spatialDistanceSlider.SetValue(float64(spatialCfg.DistanceM))
	}
	if v.spatialDistanceLabel != nil {
		v.spatialDistanceLabel.SetText(formatSpatialDistanceLabel(float64(spatialCfg.DistanceM)))
	}
	ambPct := math.Round(float64(spatialCfg.RoomAmbience) * 100.0)
	if v.spatialAmbienceSlider != nil {
		v.spatialAmbienceSlider.SetValue(ambPct)
	}
	if v.spatialAmbienceLabel != nil {
		v.spatialAmbienceLabel.SetText(formatSpatialAmbienceLabel(ambPct))
	}
	if v.spatialAlertsCheck != nil {
		v.spatialAlertsCheck.SetChecked(spatialCfg.SpatializeAlerts)
	}
	v.syncSpatialAudioEnablement(spatialCfg.Enabled)
}

func (v *SettingsView) initOfflineChimeControls() {
	if v.playAlertCheck != nil && v.alertSoundEntry != nil {
		return
	}
	cfg := v.currentConfig()
	v.playAlertCheck = widget.NewCheck("Play alert sound for incoming messages when TTS output is inactive (At Computer / Always Off)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.PlayAlertWhenDisabled = checked
		})
		v.refreshAudioSourceStrips()
	})
	v.playAlertCheck.SetChecked(cfg.TTS.PlayAlertWhenDisabled)

	alertEntry := NewScrollPassEntry()
	alertEntry.SetPlaceHolder("Built-in harmonic chime")
	alertEntry.SetText(cfg.TTS.AlertSoundPath)
	v.alertSoundEntry = alertEntry

	browseBtn := widget.NewButtonWithIcon("Browse", theme.FolderOpenIcon(), func() {
		fd := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if err != nil {
				v.setStatus("Warning: Failed to open file: " + err.Error())
				return
			}
			if reader == nil {
				return
			}
			_ = reader.Close()
			chosen := reader.URI().Path()
			alertEntry.SetText(chosen)
			v.setStatus("Custom alert sound set to " + chosen)
		}, v.window)
		fd.SetFilter(storage.NewExtensionFileFilter([]string{".wav", ".wave", ".mp3"}))
		fd.Show()
	})
	v.alertBrowseBtn = browseBtn

	clearBtn := widget.NewButtonWithIcon("Reset", theme.ContentClearIcon(), func() {
		alertEntry.SetText("")
		v.setStatus("Reset alert sound to built-in harmonic chime.")
	})
	v.alertClearBtn = clearBtn
	syncAlertClearBtn := func(pathText string) {
		if strings.TrimSpace(pathText) == "" {
			clearBtn.Disable()
		} else {
			clearBtn.Enable()
		}
	}
	syncAlertClearBtn(cfg.TTS.AlertSoundPath)
	alertEntry.OnChanged = func(text string) {
		syncAlertClearBtn(text)
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateConfig(func(c *config.Config) {
			c.TTS.AlertSoundPath = trimmed
		})
		v.refreshAudioSourceStrips()
	}

	testBtn := widget.NewButtonWithIcon("Test", theme.MediaPlayIcon(), func() {
		sess := v.session
		player := v.player
		customPath := strings.TrimSpace(alertEntry.Text)
		v.ensureTasks().Run(func(context.Context) UIEvent {
			var err error
			if sess != nil {
				err = sess.PlayAlertSound(true)
			} else if player != nil {
				cache := audio.NewAlertSoundCache()
				samples, rate, loadErr := cache.Resolve(customPath)
				if loadErr != nil {
					err = loadErr
				} else {
					err = player.Play(samples, rate)
				}
			}
			if err != nil {
				v.setStatus("Warning: Alert sound error: " + err.Error())
			} else {
				v.setStatus("Played alert sound preview.")
			}
			return nil
		})
	})
	v.alertTestBtn = testBtn
}

func (v *SettingsView) initWakeBeepControls() {
	if v.vdWakeSoundCheck != nil {
		return
	}
	cfg := v.currentConfig()
	v.vdWakeSoundCheck = widget.NewCheck("Play beep on wake", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceDetection.SetWakeSoundEnabled(checked)
		})
		v.refreshAudioSourceStrips()
		if checked {
			v.setStatus("Wake-phrase activation beep enabled.")
		} else {
			v.setStatus("Wake-phrase activation beep disabled.")
		}
	})
	prevInit := v.initializing
	v.initializing = true
	v.vdWakeSoundCheck.SetChecked(cfg.VoiceDetection.EffectiveWakeSoundEnabled())
	v.initializing = prevInit

	v.vdWakeTestBtn = widget.NewButtonWithIcon("Test", theme.MediaPlayIcon(), func() {
		if v.session == nil {
			return
		}
		sess := v.session
		v.ensureTasks().Run(func(context.Context) UIEvent {
			_ = sess.PlayWakeWordChime()
			return nil
		})
	})
}

func (v *SettingsView) initTranslationChimeControls() {
	if v.translationChimeCheck != nil && v.translationChimeEntry != nil {
		return
	}
	cfg := v.currentConfig()
	v.translationChimeCheck = widget.NewCheck("Play 3-note notification chime before speaking translated messages", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Translation.PlayChimeBeforeSpeak = checked
		})
		v.refreshAudioSourceStrips()
	})
	v.translationChimeCheck.SetChecked(cfg.Translation.PlayChimeBeforeSpeak)

	chimeEntry := NewScrollPassEntry()
	chimeEntry.SetPlaceHolder("Built-in 3-note ascending chime")
	chimeEntry.SetText(cfg.Translation.ChimeSoundPath)
	chimeEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateConfig(func(c *config.Config) {
			c.Translation.ChimeSoundPath = trimmed
		})
		v.refreshAudioSourceStrips()
	}
	v.translationChimeEntry = chimeEntry

	v.translationChimeBrowseBtn = widget.NewButtonWithIcon("Browse...", theme.FolderOpenIcon(), func() {
		fd := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if err != nil {
				v.setStatus("Warning: Failed to open file: " + err.Error())
				return
			}
			if reader == nil {
				return
			}
			_ = reader.Close()
			chosen := reader.URI().Path()
			chimeEntry.SetText(chosen)
			v.setStatus("Custom translation chime set to " + chosen)
		}, v.window)
		fd.SetFilter(storage.NewExtensionFileFilter([]string{".wav", ".wave", ".mp3"}))
		fd.Show()
	})

	v.translationChimeClearBtn = widget.NewButtonWithIcon("Use Built-in 3-Note Chime", theme.ContentClearIcon(), func() {
		chimeEntry.SetText("")
		v.setStatus("Reset translation sound to built-in 3-note harmonic chime.")
	})

	v.translationChimeTestBtn = widget.NewButtonWithIcon("Test Sound", theme.MediaPlayIcon(), func() {
		sess := v.session
		player := v.player
		customPath := strings.TrimSpace(chimeEntry.Text)
		v.ensureTasks().Run(func(context.Context) UIEvent {
			var err error
			if sess != nil {
				err = sess.PlayTranslationChime()
			} else if player != nil {
				cache := audio.NewAlertSoundCache()
				samples, rate, loadErr := cache.ResolveTranslationChime(customPath)
				if loadErr != nil {
					err = loadErr
				} else {
					err = player.Play(samples, rate)
				}
			}
			if err != nil {
				v.setStatus("Warning: Translation chime error: " + err.Error())
			} else {
				v.setStatus("Played 3-note translation notification chime preview.")
			}
			return nil
		})
	})
}

func (v *SettingsView) initIgnoredMentionAlertControl() {
	if v.rulesPlayAlertIgnoredMentionCheck != nil {
		return
	}
	cfg := v.currentConfig()
	playAlertIgnoredCheck := widget.NewCheck("Play alert sound on ignored mention", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.PlayAlertOnIgnoredMention = b
		})
		v.refreshPlatformOverrides()
		v.refreshAudioSourceStrips()
	})
	playAlertIgnoredCheck.SetChecked(cfg.GlobalChatRules.PlayAlertOnIgnoredMention)
	if config.NormalizeIgnoreMentionsMode(cfg.GlobalChatRules.IgnoreMentionsMode) != config.IgnoreMentionsOff {
		playAlertIgnoredCheck.Enable()
	} else {
		playAlertIgnoredCheck.Disable()
	}
	v.rulesPlayAlertIgnoredMentionCheck = playAlertIgnoredCheck
}

func (v *SettingsView) buildSoundsAlertsCard() *SectionCard {
	v.initOfflineChimeControls()
	v.initWakeBeepControls()
	v.initTranslationChimeControls()
	v.initIgnoredMentionAlertControl()

	var sections []fyne.CanvasObject

	// 1. Offline / Auto-AFK Fallback Chime
	if v.playAlertCheck != nil && v.alertSoundEntry != nil {
		alertHintLbl := widget.NewLabel("Leave blank for the built-in harmonic chime, or browse for a custom .wav / .mp3 file.")
		alertHintLbl.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Offline / Auto-AFK Fallback Chime"),
			NewSubgroupBox(container.NewVBox(
				v.playAlertCheck,
				NewFormRow(136, "Sound File:", container.NewBorder(nil, nil, nil, container.NewHBox(v.alertBrowseBtn, v.alertClearBtn, v.alertTestBtn), v.alertSoundEntry)),
				container.NewThemeOverride(alertHintLbl, sharedMutedTextTheme),
			)),
		)
	}

	// 2. Wake Word Activation Beep
	if v.vdWakeSoundCheck != nil {
		wakeDesc := widget.NewLabel("Short confirmation chirp played through your active Audio Output when the Wake Phrase arms voice commands.")
		wakeDesc.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Wake Phrase Activation Beep"),
			NewSubgroupBox(container.NewVBox(
				container.NewBorder(nil, nil, nil, v.vdWakeTestBtn, v.vdWakeSoundCheck),
				container.NewThemeOverride(wakeDesc, sharedMutedTextTheme),
			)),
		)
	}

	// 3. Chat Translation Notification Chime
	if v.translationChimeCheck != nil && v.translationChimeEntry != nil {
		chimeBtns := container.NewHBox(v.translationChimeBrowseBtn, v.translationChimeClearBtn, v.translationChimeTestBtn)
		transDesc := widget.NewLabel("Audio cue played immediately before a translated foreign chat message is spoken aloud.")
		transDesc.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Chat Translation Notification Chime"),
			NewSubgroupBox(container.NewVBox(
				v.translationChimeCheck,
				NewFormRow(136, "Sound File:", container.NewBorder(nil, nil, nil, chimeBtns, v.translationChimeEntry)),
				container.NewThemeOverride(transDesc, sharedMutedTextTheme),
			)),
		)
	}

	// 4. Ignored-Mention Alert Sound
	if v.rulesPlayAlertIgnoredMentionCheck != nil {
		mentionDesc := widget.NewLabel("Plays a soft alert cue instead of speaking when Rules & Safety → Chat Rules filters out an @mention.")
		mentionDesc.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Ignored-Mention Alert Sound"),
			NewSubgroupBox(container.NewVBox(
				v.rulesPlayAlertIgnoredMentionCheck,
				container.NewThemeOverride(mentionDesc, sharedMutedTextTheme),
			)),
		)
	}

	return NewSectionCard(
		"Sounds & Alert Chimes",
		"Canonical home for every non-speech audio cue routed through your Audio Output Device",
		container.NewVBox(sections...),
	)
}

// Display labels for Microphone VAD Gate modes in the Settings UI.
const (
	MicGateLabelOff   = "Off (Disabled)"
	MicGateLabelDuck  = "Duck TTS Volume While Speaking"
	MicGateLabelPause = "Pause Speech While Speaking (Resume Sentence)"
)

// MicGateModeOptions lists the display labels for Microphone VAD Gate modes.
var MicGateModeOptions = []string{
	MicGateLabelOff,
	MicGateLabelDuck,
	MicGateLabelPause,
}

// FormatMicGateModeLabel converts a canonical MicGateMode string into its UI dropdown label.
func FormatMicGateModeLabel(mode string) string {
	switch config.NormalizeMicGateMode(mode) {
	case config.MicGateModeDuck:
		return MicGateLabelDuck
	case config.MicGateModePause:
		return MicGateLabelPause
	default:
		return MicGateLabelOff
	}
}

// ParseMicGateModeLabel converts a UI dropdown label into a canonical MicGateMode string.
func ParseMicGateModeLabel(label string) string {
	switch label {
	case MicGateLabelDuck:
		return config.MicGateModeDuck
	case MicGateLabelPause, "Pause Speech Between Clauses While Speaking":
		return config.MicGateModePause
	default:
		return config.MicGateModeOff
	}
}

func (v *SettingsView) syncMicGateEnablement(mode string) {
	norm := config.NormalizeMicGateMode(mode)
	activeMode := norm == config.MicGateModeDuck || norm == config.MicGateModePause
	micNeeded := activeMode || v.hasRunningMicActivityPlugin()
	if v.micThresholdSlider != nil {
		if micNeeded {
			v.micThresholdSlider.Enable()
		} else {
			v.micThresholdSlider.Disable()
		}
	}
	if v.micDuckSlider != nil {
		if norm == config.MicGateModeDuck {
			v.micDuckSlider.Enable()
		} else {
			v.micDuckSlider.Disable()
		}
	}
	if v.micReleaseSlider != nil {
		if micNeeded {
			v.micReleaseSlider.Enable()
		} else {
			v.micReleaseSlider.Disable()
		}
	}
}

func (v *SettingsView) syncMicGateControlsFromConfig() {
	if v.micGateModeSelect != nil {
		v.micGateModeSelect.SetSelected(FormatMicGateModeLabel(v.cfg.Audio.MicGateMode))
	}
	if v.micThresholdSlider != nil {
		th := v.cfg.Audio.MicThresholdDB
		if th == 0 {
			th = config.DefaultMicThresholdDB
		}
		v.micThresholdSlider.SetValue(float64(th))
		if v.micThresholdLabel != nil {
			v.micThresholdLabel.SetText(fmt.Sprintf("%.0f dB", th))
		}
	}
	if v.micDuckSlider != nil {
		pct := int(math.Round(float64(v.cfg.Audio.MicDuckLevel) * 100))
		if pct <= 0 || pct > 100 {
			pct = 20
		}
		v.micDuckSlider.SetValue(float64(pct))
		if v.micDuckLabel != nil {
			v.micDuckLabel.SetText(fmt.Sprintf("%d%%", pct))
		}
	}
	if v.micReleaseSlider != nil {
		ms := v.cfg.Audio.MicReleaseMs
		if ms <= 0 {
			ms = config.DefaultMicReleaseMs
		}
		v.micReleaseSlider.SetValue(float64(ms))
		if v.micReleaseLabel != nil {
			v.micReleaseLabel.SetText(fmt.Sprintf("%d ms", ms))
		}
	}
	v.syncMicGateEnablement(v.cfg.Audio.MicGateMode)
	v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
}

func (v *SettingsView) refreshMicMuteControls() {
	if v.micMuteBtn == nil && v.micMuteStateLbl == nil {
		return
	}
	muted := v.session != nil && v.session.IsMicMuted()
	obsMuted := v.session != nil && v.session.IsOBSMicMuted()
	override := v.session != nil && v.session.IsMicManualOverride()

	if v.micMuteBtn != nil {
		if muted {
			v.micMuteBtn.SetText("Unmute Mic")
			v.micMuteBtn.SetIcon(theme.VolumeMuteIcon())
			v.micMuteBtn.Importance = widget.WarningImportance
		} else {
			v.micMuteBtn.SetText("Mute Mic")
			v.micMuteBtn.SetIcon(theme.VolumeUpIcon())
			if override {
				v.micMuteBtn.Importance = widget.HighImportance
			} else {
				v.micMuteBtn.Importance = widget.LowImportance
			}
		}
		v.micMuteBtn.Refresh()
	}
	if v.micMuteStateLbl != nil {
		switch {
		case muted && obsMuted:
			v.micMuteStateLbl.SetText("Muted (synced with OBS)")
		case muted:
			v.micMuteStateLbl.SetText("Muted (manual)")
		case override && obsMuted:
			v.micMuteStateLbl.SetText("Unmuted (manual override — OBS muted)")
		default:
			v.micMuteStateLbl.SetText("Active")
		}
	}
}

func (v *SettingsView) updateMicGateStatusText(levelDB float32, active bool) {
	micMuted := v.session != nil && v.session.IsMicMuted()
	obsMuted := v.session != nil && v.session.IsOBSMicMuted()
	if micMuted {
		mutedText := "Muted (Manual)"
		if obsMuted {
			mutedText = "Muted (OBS)"
		}
		if v.audioInputMicStatus != nil {
			v.audioInputMicStatus.SetText(mutedText)
		}
		if v.micGateStatusLabel != nil {
			v.micGateStatusLabel.SetText(mutedText)
		}
		return
	}
	if v.audioInputMicStatus != nil {
		if active || levelDB > audio.MinCaptureDBFS+3 {
			v.audioInputMicStatus.SetText(fmt.Sprintf("%.0f dB • Active", levelDB))
		} else {
			v.audioInputMicStatus.SetText(fmt.Sprintf("%.0f dB • Listening", levelDB))
		}
	}
	if v.micGateStatusLabel == nil {
		return
	}
	mode := config.NormalizeMicGateMode(v.cfg.Audio.MicGateMode)
	if mode == config.MicGateModeOff {
		if v.hasRunningMicActivityPlugin() {
			if active {
				v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Plugins Ducking", levelDB))
			} else {
				v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Listening (Plugins)", levelDB))
			}
		} else {
			v.micGateStatusLabel.SetText("Gate Off")
		}
		return
	}
	if active {
		if mode == config.MicGateModeDuck {
			v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Ducking", levelDB))
		} else {
			v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Speech Paused", levelDB))
		}
		return
	}
	v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Open", levelDB))
}

// SyncMicLevel updates the live microphone input level bar and gate status label on the Fyne UI thread.
// Coalesces high-frequency (~100 Hz) WASAPI audio callbacks and drops updates while Settings is hidden or in tray.
func (v *SettingsView) SyncMicLevel(levelDB float32, active bool) {
	if v == nil || v.closed.Load() {
		return
	}
	prevActive := v.micGateActive.Swap(active)
	prevDB := math.Float32frombits(v.micLevelBits.Swap(math.Float32bits(levelDB)))
	if v.hiddenByLifecycle.Load() {
		return
	}

	nowNano := time.Now().UnixNano()
	lastNano := v.lastMicUINano.Load()
	if active == prevActive && math.Abs(float64(levelDB-prevDB)) < 0.75 && nowNano-lastNano < int64(250*time.Millisecond) {
		return
	}
	if active == prevActive && nowNano-lastNano < int64(50*time.Millisecond) {
		return
	}
	if !v.micUIPending.CompareAndSwap(false, true) {
		return
	}
	v.lastMicUINano.Store(nowNano)
	v.ensureBus().Emit(settingsMicLevelEvent{target: v})
}

func (v *SettingsView) applyMicLevelUI() {
	v.micUIPending.Store(false)
	if v.hiddenByLifecycle.Load() {
		return
	}
	curDB := math.Float32frombits(v.micLevelBits.Load())
	curActive := v.micGateActive.Load()

	norm := (float64(curDB) - float64(audio.MinCaptureDBFS)) / (0.0 - float64(audio.MinCaptureDBFS))
	if norm < 0.0 {
		norm = 0.0
	} else if norm > 1.0 {
		norm = 1.0
	}
	if v.session != nil && v.session.IsMicMuted() {
		norm = 0.0
	}
	if v.micLevelBar != nil {
		v.micLevelBar.SetValue(norm)
	}
	if v.audioInputMicBar != nil {
		v.audioInputMicBar.SetValue(norm)
	}
	if v.vsMicLevelBar != nil {
		v.vsMicLevelBar.SetValue(norm)
	}
	v.updateMicGateStatusText(curDB, curActive)
}

func (v *SettingsView) refreshCaptureDeviceList() {
	enumFn := v.captureDeviceEnum
	if enumFn == nil {
		enumFn = audio.EnumerateCaptureDevices
	}

	devices, err := enumFn()

	options := []string{"Default Microphone"}
	newMap := make(map[string]string)
	newMap["Default Microphone"] = ""

	if err == nil {
		for _, dev := range devices {
			options = append(options, dev.Name)
			newMap[dev.Name] = dev.ID
		}
	}

	v.micDeviceMap = newMap
	targetName := v.cfg.Audio.MicDeviceName
	targetID := v.cfg.Audio.MicDeviceID

	selected := "Default Microphone"
	if targetName != "" && slices.Contains(options, targetName) {
		selected = targetName
	}
	if selected == "Default Microphone" && targetID != "" && err == nil {
		for _, dev := range devices {
			if audio.MatchHexDeviceIDStrings(dev.ID, targetID) {
				selected = dev.Name
				break
			}
		}
	}

	prevInit := v.initializing
	v.initializing = true
	if v.micDeviceSelect != nil {
		v.micDeviceSelect.Options = options
		v.micDeviceSelect.SetSelected(selected)
	}
	if v.vsMicDeviceSelect != nil {
		v.vsMicDeviceSelect.Options = options
		v.vsMicDeviceSelect.SetSelected(selected)
	}
	v.initializing = prevInit
	v.refreshAudioSourceStrips()
}

func (v *SettingsView) refreshDeviceList() {
	enumFn := v.deviceEnum
	if enumFn == nil {
		enumFn = audio.EnumeratePlaybackDevices
	}

	devices, err := enumFn()

	options := []string{"Default Audio Device"}
	newMap := make(map[string]string)
	newMap["Default Audio Device"] = ""

	if err == nil {
		for _, dev := range devices {
			options = append(options, dev.Name)
			newMap[dev.Name] = dev.ID
		}
	}

	v.deviceOptions = slices.Clone(options)
	v.deviceMap = newMap
	targetName := v.cfg.Audio.DeviceName
	targetID := v.cfg.Audio.DeviceID

	if v.deviceSelect != nil {
		v.deviceSelect.Options = options
		selected := "Default Audio Device"
		if targetName != "" {
			for _, opt := range options {
				if opt == targetName {
					selected = opt
					break
				}
			}
		}
		if selected == "Default Audio Device" && targetID != "" && err == nil {
			for _, dev := range devices {
				if audio.MatchHexDeviceIDStrings(dev.ID, targetID) {
					selected = dev.Name
					break
				}
			}
		}
		v.deviceSelect.SetSelected(selected)
	}
	v.refreshAudioSourceStrips()
	v.refreshExtraOutputs()
}

type extraOutputRowWidgets struct {
	root     fyne.CanvasObject
	titleLbl *widget.Label
	subLbl   *widget.Label
	data     config.AudioOutputDef
}

func formatExtraOutputSubtitle(out config.AudioOutputDef) string {
	devName := strings.TrimSpace(out.DeviceName)
	if devName == "" {
		devName = "Default Audio Device"
	}
	volPct := int(out.Volume*100 + 0.5)
	return fmt.Sprintf("%s • Volume: %d%%", devName, volPct)
}

func (v *SettingsView) refreshExtraOutputs() {
	if v.extraOutputsBox == nil {
		return
	}
	defer v.syncVoiceResponseOutputSelect()
	cfg := v.currentConfig()
	outputs := cfg.Audio.Outputs
	if v.extraOutputsEmptyLbl != nil {
		if len(outputs) == 0 {
			v.extraOutputsEmptyLbl.Show()
		} else {
			v.extraOutputsEmptyLbl.Hide()
		}
	}
	if v.extraOutputsKeyed == nil {
		rowMap := make(map[string]*extraOutputRowWidgets)
		v.extraOutputsKeyed = NewKeyedContainer[string, config.AudioOutputDef](
			v.extraOutputsBox,
			func(key string, out config.AudioOutputDef) fyne.CanvasObject {
				w := &extraOutputRowWidgets{
					titleLbl: widget.NewLabelWithStyle(out.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
					subLbl:   widget.NewLabel(formatExtraOutputSubtitle(out)),
					data:     out,
				}
				w.subLbl.Wrapping = fyne.TextWrapWord

				testBtn := widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() {
					curOut := w.data
					sess := v.session
					v.ensureTasks().Run(func(context.Context) UIEvent {
						var err error
						if sess != nil {
							err = sess.TestAudioOutput(curOut.ID)
						} else {
							err = errors.New("audio session unavailable")
						}
						if err != nil {
							v.setStatus(fmt.Sprintf("Warning: Test failed for %q: %v", curOut.Name, err))
						} else {
							v.setStatus("Played test chime on output: " + curOut.Name)
						}
						return nil
					})
				})
				testBtn.Importance = widget.LowImportance

				editBtn := widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), func() {
					curOut := w.data
					for i, item := range v.currentConfig().Audio.Outputs {
						if item.ID == curOut.ID {
							v.openAudioOutputDialog(i)
							return
						}
					}
				})
				delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
					curOut := w.data
					v.updateConfig(func(c *config.Config) {
						filtered := make([]config.AudioOutputDef, 0, len(c.Audio.Outputs))
						for _, item := range c.Audio.Outputs {
							if item.ID != curOut.ID {
								filtered = append(filtered, item)
							}
						}
						c.Audio.Outputs = filtered
					})
					v.refreshExtraOutputs()
					v.setStatus("Removed audio output: " + curOut.Name)
				})

				btns := container.NewHBox(testBtn, editBtn, container.NewThemeOverride(delBtn, sharedDangerButtonTheme))
				w.root = NewRowCard(container.NewBorder(
					nil, nil, nil,
					container.NewCenter(btns),
					container.NewVBox(w.titleLbl, container.NewThemeOverride(w.subLbl, sharedMutedTextTheme)),
				))
				rowMap[key] = w
				return w.root
			},
			func(_ fyne.CanvasObject, key string, out config.AudioOutputDef) {
				w := rowMap[key]
				if w == nil {
					return
				}
				w.data = out
				if w.titleLbl.Text != out.Name {
					w.titleLbl.SetText(out.Name)
				}
				subTxt := formatExtraOutputSubtitle(out)
				if w.subLbl.Text != subTxt {
					w.subLbl.SetText(subTxt)
				}
			},
		)
		v.extraOutputsKeyed.SetDisposeFunc(func(_ fyne.CanvasObject, key string) {
			delete(rowMap, key)
		})
	}

	items := make([]KeyedItem[string, config.AudioOutputDef], 0, len(outputs))
	for _, out := range outputs {
		items = append(items, KeyedItem[string, config.AudioOutputDef]{Key: out.ID, Data: out})
	}
	v.extraOutputsKeyed.Reconcile(items)
}

func (v *SettingsView) openAudioOutputDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig()
	editing := idx >= 0 && idx < len(cfg.Audio.Outputs)
	var cur config.AudioOutputDef
	if editing {
		cur = cfg.Audio.Outputs[idx]
	} else {
		cur = config.AudioOutputDef{ID: newBotItemID("out"), Volume: 1.0}
	}

	devOpts := slices.Clone(v.deviceOptions)
	devMap := maps.Clone(v.deviceMap)
	if len(devOpts) == 0 {
		devOpts = []string{"Default Audio Device"}
	}
	if devMap == nil {
		devMap = map[string]string{"Default Audio Device": ""}
	}

	selectedDev := "Default Audio Device"
	if strings.TrimSpace(cur.DeviceName) != "" {
		if slices.Contains(devOpts, cur.DeviceName) {
			selectedDev = cur.DeviceName
		} else {
			offlineLbl := cur.DeviceName + " (Offline)"
			devOpts = append(devOpts, offlineLbl)
			devMap[offlineLbl] = cur.DeviceID
			selectedDev = offlineLbl
		}
	} else if strings.TrimSpace(cur.DeviceID) != "" {
		for _, opt := range devOpts {
			if audio.MatchHexDeviceIDStrings(devMap[opt], cur.DeviceID) {
				selectedDev = opt
				break
			}
		}
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetPlaceHolder("e.g. Headphones (Private)")
	nameEntry.SetText(cur.Name)

	devSelect := widget.NewSelect(devOpts, nil)
	devSelect.SetSelected(selectedDev)

	initPct := int(cur.Volume*100 + 0.5)
	volLbl := widget.NewLabel(fmt.Sprintf("%d%%", initPct))
	volSlider := widget.NewSlider(0, 100)
	volSlider.Step = 5
	volSlider.SetValue(float64(initPct))
	volSlider.OnChanged = func(val float64) {
		volLbl.SetText(fmt.Sprintf("%d%%", int(val+0.5)))
	}
	volRow := container.NewBorder(nil, nil, nil, volLbl, volSlider)

	form := widget.NewForm(
		widget.NewFormItem("Output Name", nameEntry),
		widget.NewFormItem("Playback Device", devSelect),
		widget.NewFormItem("Volume", volRow),
	)
	title := "Add Audio Output"
	if editing {
		title = "Edit Audio Output"
	}
	showCompactBotConfirm(title, "Save", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		devLabel := devSelect.Selected
		devID := devMap[devLabel]
		cleanDevName := strings.TrimSuffix(devLabel, " (Offline)")
		name := strings.TrimSpace(nameEntry.Text)
		if name == "" {
			name = cleanDevName
		}
		cur.Name = name
		cur.DeviceID = devID
		cur.DeviceName = cleanDevName
		cur.Volume = float32(volSlider.Value) / 100.0

		v.updateConfig(func(c *config.Config) {
			if editing && idx < len(c.Audio.Outputs) {
				c.Audio.Outputs[idx] = cur
			} else {
				c.Audio.Outputs = append(c.Audio.Outputs, cur)
			}
			c.Audio.Outputs = config.NormalizeAudioOutputs(c.Audio.Outputs)
		})
		v.refreshExtraOutputs()
		v.setStatus("Saved audio output: " + cur.Name)
	}, v.window, 500, 320)
}

