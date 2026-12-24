package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func (v *SettingsView) setTTSModeBadge(mode string, speakingActive, userIdle bool, timeoutSec int) {
	summary := FormatTTSModeStatusSummary(mode, speakingActive, userIdle, timeoutSec)
	if v.ttsModeStatusLabel != nil {
		setStatusIndicator(
			v.ttsModeStatusDot,
			v.ttsModeStatusLabel,
			TTSModeStatusDotResource(mode, speakingActive, userIdle),
			summary,
		)
	}
	if v.ttsModeBadgePill != nil {
		tone := badgeSlate
		if speakingActive {
			tone = badgeEmerald
		} else if config.NormalizeTTSOutputMode(mode) == config.TTSModeAutoIdle {
			tone = badgeAmber
		}
		v.ttsModeBadgePill.SetText(summary)
		v.ttsModeBadgePill.SetTone(tone)
	}
}


// IdleTimeoutOptions lists selectable keyboard/mouse inactivity thresholds for Auto-AFK mode.
var IdleTimeoutOptions = []string{
	"5 seconds",
	"10 seconds",
	"15 seconds",
	"30 seconds",
	"60 seconds",
	"120 seconds",
	"300 seconds",
}

// FormatIdleTimeoutLabel returns the UI dropdown label for a timeout in seconds.
func FormatIdleTimeoutLabel(sec int) string {
	switch sec {
	case 5:
		return "5 seconds"
	case 10:
		return "10 seconds"
	case 15:
		return "15 seconds"
	case 30:
		return "30 seconds"
	case 60:
		return "60 seconds"
	case 120:
		return "120 seconds"
	case 300:
		return "300 seconds"
	default:
		if sec <= 0 {
			return "15 seconds"
		}
		return fmt.Sprintf("%d seconds", sec)
	}
}

// ParseIdleTimeoutLabel parses a UI dropdown label into seconds.
func ParseIdleTimeoutLabel(label string) int {
	var sec int
	if _, err := fmt.Sscanf(label, "%d", &sec); err == nil && sec > 0 {
		return sec
	}
	return config.DefaultIdleTimeoutSeconds
}

func (v *SettingsView) buildTTSOutputModeCard() *SectionCard {
	cfg := v.currentConfig()
	initialMode := config.NormalizeTTSOutputMode(cfg.TTS.OutputMode)
	initialTimeout := cfg.TTS.IdleTimeoutSeconds
	if initialTimeout <= 0 {
		initialTimeout = config.DefaultIdleTimeoutSeconds
	}

	speakingActive := initialMode == config.TTSModeAlwaysOn
	userIdle := false
	if v.session != nil {
		speakingActive = v.session.IsTTSSpeakingActive()
		userIdle = v.session.IsUserIdle()
	}

	v.ttsModeStatusDot = newStatusDotIcon(TTSModeStatusDotResource(initialMode, speakingActive, userIdle))
	v.ttsModeStatusLabel = widget.NewLabelWithStyle(
		FormatTTSModeStatusSummary(initialMode, speakingActive, userIdle, initialTimeout),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)
	v.ttsModeBadgePill = NewStatusPill("", badgeSlate)
	v.ttsModeBadgeSlot = container.NewHBox(v.ttsModeBadgePill)
	v.setTTSModeBadge(initialMode, speakingActive, userIdle, initialTimeout)

	v.ttsOutputModeSelect = widget.NewSelect(TTSOutputModeOptions, func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseTTSOutputModeLabel(selected)
		if v.session != nil {
			_ = v.session.SetTTSOutputMode(mode)
			v.cfg = v.session.Config()
		} else {
			v.updateConfig(func(c *config.Config) {
				c.TTS.OutputMode = mode
			})
		}
		if v.onTTSOutputModeChanged != nil {
			v.onTTSOutputModeChanged(mode)
		}
		active := mode == config.TTSModeAlwaysOn
		idle := false
		if v.session != nil {
			active = v.session.IsTTSSpeakingActive()
			idle = v.session.IsUserIdle()
		}
		if v.idleTimeoutSelect != nil {
			if config.NormalizeTTSOutputMode(mode) == config.TTSModeAutoIdle {
				v.idleTimeoutSelect.Enable()
			} else {
				v.idleTimeoutSelect.Disable()
			}
		}
		v.setTTSModeBadge(mode, active, idle, v.currentConfig().TTS.IdleTimeoutSeconds)
		v.setStatus("TTS Output Mode set to " + FormatTTSOutputModeLabel(mode))
	})
	v.ttsOutputModeSelect.SetSelected(FormatTTSOutputModeLabel(initialMode))

	v.idleTimeoutSelect = widget.NewSelect(IdleTimeoutOptions, func(selected string) {
		if v.initializing {
			return
		}
		sec := ParseIdleTimeoutLabel(selected)
		v.updateConfig(func(c *config.Config) {
			c.TTS.IdleTimeoutSeconds = sec
		})
		if v.session != nil {
			v.session.EvaluateIdleState()
		}
		curMode := config.NormalizeTTSOutputMode(v.currentConfig().TTS.OutputMode)
		active := curMode == config.TTSModeAlwaysOn
		idle := false
		if v.session != nil {
			active = v.session.IsTTSSpeakingActive()
			idle = v.session.IsUserIdle()
		}
		v.setTTSModeBadge(curMode, active, idle, sec)
		v.setStatus(fmt.Sprintf("Auto-AFK inactivity timeout set to %d seconds.", sec))
	})
	v.idleTimeoutSelect.SetSelected(FormatIdleTimeoutLabel(initialTimeout))
	if initialMode == config.TTSModeAutoIdle {
		v.idleTimeoutSelect.Enable()
	} else {
		v.idleTimeoutSelect.Disable()
	}

	modeRow := container.NewGridWithColumns(
		2,
		NewFormRow(136, "Output Mode:", wrapSelectMinWidth(v.ttsOutputModeSelect, TTSOutputModeOptions...)),
		newPaddingBox(18, 0, 0, 0, NewFormRow(136, "Auto-AFK Timeout:", wrapSelectMinWidth(v.idleTimeoutSelect, IdleTimeoutOptions...))),
	)

	descLabel := widget.NewLabel(
		"Models stay warm in RAM for 0ms switching. Auto-AFK Timeout only applies when Output Mode is set to Auto-AFK.",
	)
	descLabel.Wrapping = fyne.TextWrapWord

	v.initOfflineChimeControls()

	v.ttsOutputDeviceLbl = widget.NewLabel("Default Audio Device")
	v.ttsOutputDeviceLbl.Truncation = fyne.TextTruncateEllipsis
	changeOutputBtn := widget.NewButton("Change in Audio & Devices →", func() {
		v.openAudioDevicesTab(1)
	})
	changeOutputBtn.Importance = widget.LowImportance

	v.ttsMicGateSummaryLbl = widget.NewLabel("Off (Disabled)")
	v.ttsMicGateSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	openMicGateBtn := widget.NewButton("Open Mic Gate →", func() {
		if v.ttsPanel != nil {
			v.ttsPanel.ScrollTo(1)
		}
	})
	openMicGateBtn.Importance = widget.LowImportance

	v.ttsOfflineChimeLbl = widget.NewLabel("Off")
	v.ttsOfflineChimeLbl.Truncation = fyne.TextTruncateEllipsis
	editOfflineChimeBtn := widget.NewButton("Edit in Sounds & Alerts →", func() {
		v.openAudioDevicesTab(2)
	})
	editOfflineChimeBtn.Importance = widget.LowImportance

	cardContent := container.NewVBox(
		NewSubsectionHeader("Output Behavior"),
		NewSubgroupBox(container.NewVBox(
			modeRow,
			container.NewThemeOverride(descLabel, sharedMutedTextTheme),
		)),
		NewSubsectionHeader("Audio Routing & Chime"),
		NewSubgroupBox(container.NewVBox(
			NewFormRow(136, "Output Device:", container.NewBorder(nil, nil, nil, changeOutputBtn, container.NewThemeOverride(v.ttsOutputDeviceLbl, sharedMutedTextTheme))),
			NewFormRow(136, "Mic Gate:", container.NewBorder(nil, nil, nil, openMicGateBtn, container.NewThemeOverride(v.ttsMicGateSummaryLbl, sharedMutedTextTheme))),
			NewFormRow(136, "Offline Chime:", container.NewBorder(nil, nil, nil, editOfflineChimeBtn, container.NewThemeOverride(v.ttsOfflineChimeLbl, sharedMutedTextTheme))),
		)),
	)

	card := NewSectionCard("TTS Output Mode & Auto-AFK", "Control when chat is spoken aloud vs. alerted with a chime while at your computer", cardContent)
	card.SetHeaderRight(v.ttsModeBadgeSlot)
	return card
}


func (v *SettingsView) buildGlobalVoiceCard() *SectionCard {
	cfg := v.currentConfig()

	selectedVoice := cfg.GlobalChatRules.DefaultVoice
	if strings.TrimSpace(selectedVoice) == "" {
		if labels := tts.VoiceDisplayLabelsForModels(cfg.TTS.EffectiveEnabledModels()); len(labels) > 0 {
			selectedVoice = tts.VoiceIDFromLabel(labels[0])
		}
	}
	sp := cfg.GlobalChatRules.DefaultSpeed
	if sp <= 0 {
		sp = 1.0
	}

	v.globalVoiceField = NewVoiceSpeedPitchField(
		v.window,
		v.session,
		"Edit Global Default Voice, Speed & Pitch",
		selectedVoice,
		sp,
		cfg.GlobalChatRules.DefaultPitch,
		func(voiceID string, speed, pitch float32) {
			v.updateConfig(func(c *config.Config) {
				c.GlobalChatRules.DefaultVoice = voiceID
				c.GlobalChatRules.DefaultSpeed = speed
				c.GlobalChatRules.DefaultPitch = config.ClampPitchSemitones(pitch)
			})
			v.refreshPlatformOverrides()
		},
		v.setStatus,
	)

	v.globalVoiceField.EditBtn.Importance = widget.MediumImportance
	var previewVoiceBtn *widget.Button
	previewVoiceBtn = widget.NewButtonWithIcon("Preview", theme.MediaPlayIcon(), func() {
		SynthesizeAndPlayPreviewWithPitch(
			v.session,
			"Welcome to TownCrier! Your voice and audio output are working cleanly.",
			v.globalVoiceField.VoiceID(),
			v.globalVoiceField.Speed(),
			v.globalVoiceField.Pitch(),
			previewVoiceBtn,
			v.setStatus,
		)
	})
	previewVoiceBtn.Importance = widget.MediumImportance

	voiceActionRow := container.NewBorder(
		nil,
		nil,
		v.globalVoiceField.OriginSlot,
		container.NewHBox(previewVoiceBtn, v.globalVoiceField.EditBtn),
		v.globalVoiceField.Label,
	)
	cardContent := NewFormRow(136, "Active Narrator:", voiceActionRow)

	return NewSectionCard("Global Default Voice", "Fallback narrator voice, speed, and pitch for chatters without overrides", cardContent)
}


func (v *SettingsView) buildTTSCards() (*SectionCard, *SectionCard) {
	v.modelStatus = widget.NewLabel(v.formatModelStatusText())
	v.modelStatus.Wrapping = fyne.TextWrapWord

	var syncingControls bool

	// --- Hardware Impact Stacked Graphs & Tradeoff Notice ---
	ramDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	ramDetail.Wrapping = fyne.TextWrapWord
	ramBreak := widget.NewLabel("")
	ramBreak.Wrapping = fyne.TextWrapWord
	ramBar := NewStackedImpactBar()

	cpuDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	cpuDetail.Wrapping = fyne.TextWrapWord
	cpuBreak := widget.NewLabel("")
	cpuBreak.Wrapping = fyne.TextWrapWord
	cpuBar := NewStackedImpactBar()

	gpuDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	gpuDetail.Wrapping = fyne.TextWrapWord
	gpuBreak := widget.NewLabel("")
	gpuBreak.Wrapping = fyne.TextWrapWord
	gpuBar := NewStackedImpactBar()

	latencyDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	latencyDetail.Wrapping = fyne.TextWrapWord
	latencyBreak := widget.NewLabel("")
	latencyBreak.Wrapping = fyne.TextWrapWord
	latencyBar := NewStackedImpactBar()

	tradeoffLabel := widget.NewLabel("")
	tradeoffLabel.Wrapping = fyne.TextWrapWord
	tradeoffBgFill, tradeoffBorder, tradeoffAccent := badgeToneColors(badgeSky)
	tradeoffRect := canvas.NewRectangle(tradeoffBgFill)
	tradeoffRect.CornerRadius = 8
	tradeoffRect.StrokeColor = tradeoffBorder
	tradeoffRect.StrokeWidth = 1
	tradeoffBar := canvas.NewRectangle(tradeoffAccent)
	tradeoffBar.SetMinSize(fyne.NewSize(3, 16))
	tradeoffBar.CornerRadius = 2
	tradeoffBanner := container.NewStack(
		tradeoffRect,
		newPaddingBox(10, 8, 12, 8, container.NewBorder(
			nil,
			nil,
			container.NewHBox(tradeoffBar, container.NewCenter(widget.NewIcon(theme.InfoIcon()))),
			nil,
			container.NewThemeOverride(tradeoffLabel, sharedSubtleTextTheme),
		)),
	)

	ramScale := canvas.NewText("", colorSlateMuted)
	ramScale.TextStyle = fyne.TextStyle{Bold: true}
	ramScale.TextSize = 12
	ramHighPill := NewStatusPill("High Load", badgeAmber)
	ramHighPill.Hide()
	ramHighBadgeSlot := container.NewHBox(ramHighPill)
	cpuScale := canvas.NewText("", colorSlateMuted)
	cpuScale.TextStyle = fyne.TextStyle{Bold: true}
	cpuScale.TextSize = 12
	gpuScale := canvas.NewText("", colorSlateMuted)
	gpuScale.TextStyle = fyne.TextStyle{Bold: true}
	gpuScale.TextSize = 12
	latencyScale := canvas.NewText("", colorSlateMuted)
	latencyScale.TextStyle = fyne.TextStyle{Bold: true}
	latencyScale.TextSize = 12

	legendRow := container.NewHBox()
	legendKeyed := NewKeyedContainer[string, string](
		legendRow,
		func(id string, name string) fyne.CanvasObject {
			return NewModelColorBadge(id, name, false)
		},
		nil,
	)

	var syncKokoroRuntimeUI func()

	updateImpactUI := func() {
		cfg := v.currentConfig()
		enabled := cfg.TTS.EffectiveEnabledModels()
		threads := cfg.TTS.NumThreads
		if threads <= 0 {
			threads = 4
		}
		hw := tts.DetectLocalHardware()
		impact := tts.EstimateHardwareImpactForMode(enabled, cfg.TTS.EffectiveKokoroComputeMode(), threads, hw)

		legendItems := []KeyedItem[string, string]{{Key: "base", Data: "Base App"}}
		for _, id := range enabled {
			if spec, ok := tts.ModelSpecByID(id); ok {
				legendItems = append(legendItems, KeyedItem[string, string]{Key: id, Data: spec.ShortName})
			}
		}
		legendKeyed.Reconcile(legendItems)

		ramBreakText := impact.RAMBarText
		if _, after, ok := strings.Cut(ramBreakText, "Total ("); ok {
			ramBreakText = strings.TrimSuffix(after, ")")
		}
		ramDetail.SetText(impact.RAMText)
		ramBreak.SetText(ramBreakText)
		ramBar.SetData(impact.RAMSegments, ramBreakText)
		if hw.TotalRAMMB > 0 {
			ramScale.Text = fmt.Sprintf("~%.1f / %.0f GB RAM", float64(impact.ActiveRAMMB)/1024.0, float64(hw.TotalRAMMB)/1024.0)
		} else {
			ramScale.Text = fmt.Sprintf("%d / 1600 MB", impact.ActiveRAMMB)
		}
		ramScale.Refresh()
		if strings.Contains(impact.RAMText, "High)") {
			ramHighPill.Show()
		} else {
			ramHighPill.Hide()
		}

		cpuDetail.SetText(impact.CPUText)
		cpuBreak.SetText(impact.CPUBarText)
		cpuBar.SetData(impact.CPUSegments, impact.CPUBarText)
		if hw.CPUThreads > 0 {
			cpuScale.Text = fmt.Sprintf("%.0f%% (%d threads)", impact.CPUMeter*100, hw.CPUThreads)
		} else {
			cpuScale.Text = fmt.Sprintf("%.0f%% CPU", impact.CPUMeter*100)
		}
		cpuScale.Refresh()

		gpuDetail.SetText(impact.GPUText)
		gpuBreak.SetText(impact.GPUBarText)
		gpuBar.SetData(impact.GPUSegments, impact.GPUBarText)
		switch {
		case impact.VRAMMB > 0 && hw.VRAMTotalMB > 0:
			gpuScale.Text = fmt.Sprintf("~%.1f / %.0f GB VRAM", float64(impact.VRAMMB)/1024.0, float64(hw.VRAMTotalMB)/1024.0)
		case impact.VRAMMB > 0:
			gpuScale.Text = fmt.Sprintf("~%.1f GB VRAM", float64(impact.VRAMMB)/1024.0)
		case hw.VRAMTotalMB > 0:
			gpuScale.Text = fmt.Sprintf("0 / %.0f GB VRAM", float64(hw.VRAMTotalMB)/1024.0)
		default:
			gpuScale.Text = "0 MB VRAM"
		}
		gpuScale.Refresh()

		maxLeadSec := 0.2
		var slowestSeg tts.ImpactSegment
		for _, seg := range impact.LatencySegments {
			if seg.Value > maxLeadSec {
				maxLeadSec = seg.Value
				slowestSeg = seg
			}
		}
		var peakSegs []tts.ImpactSegment
		if slowestSeg.FamilyID != "" {
			slowestSeg.Fraction = min(maxLeadSec/3.5, 1.0)
			peakSegs = []tts.ImpactSegment{slowestSeg}
		}
		latencyDetail.SetText(impact.LatencyText)
		latencyBreak.SetText(impact.LatencyBarText)
		latencyBar.SetData(peakSegs, impact.LatencyBarText)
		latencyScale.Text = fmt.Sprintf("%.1fs typical · 3.5s cold max", maxLeadSec)
		latencyScale.Refresh()

		tradeoffLabel.SetText(strings.TrimSpace(impact.TradeoffNotice))
		if syncKokoroRuntimeUI != nil {
			syncKokoroRuntimeUI()
		}
	}

	makeMeterRow := func(title string, rightHeader fyne.CanvasObject, detail, breakdown *widget.Label, bar *StackedImpactBar) fyne.CanvasObject {
		titleLbl := canvas.NewText(strings.ToUpper(strings.TrimSpace(title)), colorSkySoft)
		titleLbl.TextStyle = fyne.TextStyle{Bold: true}
		titleLbl.TextSize = 12
		detail.TextStyle = fyne.TextStyle{Bold: true}
		return NewCompactRowCard(container.NewVBox(
			container.NewBorder(nil, nil, titleLbl, rightHeader),
			detail,
			container.NewThemeOverride(breakdown, sharedSubtleTextTheme),
			bar,
		))
	}

	// --- Hardware & Memory Controls ---
	presetLabels := make([]string, 0, len(tts.HardwarePresets))
	for _, p := range tts.HardwarePresets {
		presetLabels = append(presetLabels, p.Label)
	}
	presetSelect := widget.NewSelect(presetLabels, nil)
	v.presetSelect = presetSelect
	presetDescLabel := widget.NewLabel("")
	presetDescLabel.Wrapping = fyne.TextWrapWord

	const (
		kokoroModeLabelGPU       = "Graphics Card (GPU) — Instant (~0.3s), ~1.3 GB VRAM + ~1.3 GB RAM"
		kokoroModeLabelGPUCUDA   = "Graphics Card (GPU) — Instant (~0.3s), ~1.3 GB VRAM + ~1.6 GB RAM"
		kokoroModeLabelCPUFast   = "CPU (Faster) — 0 VRAM, ~1.3 GB RAM"
		kokoroModeLabelCPULowRAM = "CPU (Low RAM) — 0 VRAM, ~710 MB RAM, slower"
	)
	kokoroModeFromLabel := func(lbl string) string {
		switch {
		case strings.HasPrefix(lbl, "Graphics Card (GPU)"):
			return tts.ComputeModeGPU
		case lbl == kokoroModeLabelCPUFast:
			return tts.ComputeModeCPUFast
		default:
			return tts.ComputeModeCPULowRAM
		}
	}
	kokoroModeLabel := func(mode string, gpuProv string) string {
		hasGPUProv := gpuProv == "directml" || gpuProv == "cuda" || gpuProv == "coreml"
		switch tts.NormalizeComputeMode(mode, false) {
		case tts.ComputeModeGPU:
			if gpuProv == "cuda" {
				return kokoroModeLabelGPUCUDA
			}
			if hasGPUProv {
				return kokoroModeLabelGPU
			}
			return kokoroModeLabelCPUFast
		case tts.ComputeModeCPUFast:
			return kokoroModeLabelCPUFast
		default:
			return kokoroModeLabelCPULowRAM
		}
	}

	kokoroModeSelect := widget.NewSelect([]string{kokoroModeLabelGPU, kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}, nil)
	v.kokoroModeSelect = kokoroModeSelect
	gpuHintLbl := widget.NewLabel("")
	gpuHintLbl.Wrapping = fyne.TextWrapWord
	kokoroRemoteHintLbl := widget.NewLabel("")
	kokoroRemoteHintLbl.Wrapping = fyne.TextWrapWord
	kokoroRemoteHintLbl.Hide()
	v.kokoroRemoteHintLbl = kokoroRemoteHintLbl
	kokoroModePill := NewStatusPill("", badgeSlate)
	kokoroModeBadgeSlot := container.NewHBox(kokoroModePill)

	syncKokoroRuntimeUI = func() {
		cfg := v.currentConfig()
		hw := tts.DetectLocalHardware()
		hasGPUProv := hw.GPUProvider == "directml" || hw.GPUProvider == "cuda" || hw.GPUProvider == "coreml"
		effMode := cfg.TTS.EffectiveKokoroComputeMode()

		opts := []string{kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}
		if hw.GPUProvider == "cuda" {
			opts = []string{kokoroModeLabelGPUCUDA, kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}
		} else if hasGPUProv {
			opts = []string{kokoroModeLabelGPU, kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}
		}
		conn, rc, info := v.connectedRemoteInfo()
		isRemoteKokoro := isTTSFamilyRemote(cfg, conn, info, tts.ModelKokoro)
		wasSyncing := syncingControls
		syncingControls = true
		kokoroModeSelect.SetOptions(opts)
		kokoroModeSelect.SetSelected(kokoroModeLabel(effMode, hw.GPUProvider))
		syncingControls = wasSyncing
		if isRemoteKokoro {
			kokoroModeSelect.Disable()
		} else if enabled := cfg.TTS.EffectiveEnabledModels(); slices.Contains(enabled, tts.ModelKokoro) || slices.Contains(enabled, tts.ModelKokoroIntl) {
			kokoroModeSelect.Enable()
		} else {
			kokoroModeSelect.Disable()
		}

		remoteHint := "Managed by remote server (" + firstNonEmpty(strings.TrimSpace(rc.EndpointURL), "LAN GPU") + ") — local Kokoro GPU/CPU compute mode is not used."
		kokoroRemoteHintLbl.SetText(remoteHint)

		switch {
		case isRemoteKokoro:
			gpuHintLbl.SetText(remoteHint)
		case hasGPUProv:
			gpuHintLbl.SetText("GPU mode uses both GPU VRAM and system RAM. Choose CPU (Faster) or CPU (Low RAM) to keep 0 MB VRAM used (restart TownCrier after switching off GPU to fully release driver memory).")
		default:
			gpuHintLbl.SetText("This build runs Kokoro on your CPU (0 GPU memory used). Choose CPU (Faster) if your PC has 16+ GB RAM, CPU (Low RAM) to save ~600 MB RAM, or use Supertonic for instant CPU voices.")
		}

		if v.kokoroLocalRuntimeBox != nil {
			if isRemoteKokoro {
				v.kokoroLocalRuntimeBox.Hide()
				kokoroRemoteHintLbl.Show()
			} else {
				v.kokoroLocalRuntimeBox.Show()
				kokoroRemoteHintLbl.Hide()
			}
		}

		if isRemoteKokoro {
			kokoroModePill.Hide()
			return
		}
		var modeText string
		var modeTone badgeTone
		switch {
		case cfg != nil && cfg.IsTTSModelOffloaded(tts.ModelKokoro):
			modeText = "Offloaded to LAN"
			modeTone = badgeSky
		case hasGPUProv && effMode == tts.ComputeModeGPU:
			modeText = "Running on GPU"
			modeTone = badgeEmerald
		case effMode == tts.ComputeModeCPUFast || (effMode == tts.ComputeModeGPU && !hasGPUProv):
			modeText = "Running on CPU (Faster)"
			modeTone = badgeSky
		default:
			modeText = "Running on CPU (Low RAM)"
			modeTone = badgeSlate
		}
		kokoroModePill.SetText(modeText)
		kokoroModePill.SetTone(modeTone)
		kokoroModePill.Show()
	}

	initThreads := v.cfg.TTS.NumThreads
	if initThreads <= 0 {
		initThreads = 4
	}
	threadsValLabel := widget.NewLabel(fmt.Sprintf("%d threads", initThreads))
	threadsSlider := widget.NewSlider(1, 12)
	threadsSlider.Step = 1
	threadsSlider.SetValue(float64(initThreads))
	v.threadsSlider = threadsSlider

	idleOptions := []string{
		"Never (Keep Models Warm in RAM)",
		"After 5 minutes idle",
		"After 10 minutes idle",
		"After 15 minutes idle",
		"After 30 minutes idle",
	}
	idleMinutesFromLabel := func(lbl string) int {
		switch lbl {
		case "After 5 minutes idle":
			return 5
		case "After 10 minutes idle":
			return 10
		case "After 15 minutes idle":
			return 15
		case "After 30 minutes idle":
			return 30
		default:
			return 0
		}
	}
	idleLabelFromMinutes := func(m int) string {
		switch m {
		case 5:
			return "After 5 minutes idle"
		case 10:
			return "After 10 minutes idle"
		case 15:
			return "After 15 minutes idle"
		case 30:
			return "After 30 minutes idle"
		default:
			return "Never (Keep Models Warm in RAM)"
		}
	}
	idleSelect := widget.NewSelect(idleOptions, nil)
	v.idleSelect = idleSelect

	// --- Voice Model Pack Checkboxes ---
	modelChecks := make(map[string]*widget.Check, len(tts.AllModelFamilies))
	modelBadgePills := make(map[string]*StatusPill, len(tts.AllModelFamilies))
	modelOriginSlots := make(map[string]*fyne.Container, len(tts.AllModelFamilies))
	v.modelChecks = modelChecks
	v.modelOriginSlots = modelOriginSlots
	modelPackRows := container.NewVBox()

	presetDisplayDesc := func(p tts.PresetSpec) string {
		if p.ID == tts.PresetCustom {
			return "Customize GPU acceleration, CPU threads, and voice packs in the Model Packs & Tuning tab."
		}
		return p.Description
	}

	v.modelUpdateStatuses = tts.InspectAllLocalModelStatuses(v.modelDir, v.currentConfig().TTS.NeedsKokoroFP32())
	v.modelUpdatesStatusLbl = widget.NewLabel("")
	v.modelUpdatesStatusLbl.Wrapping = fyne.TextWrapWord

	formatPackBadge := func(spec tts.ModelFamilySpec) (string, badgeTone, bool) {
		cfg := v.currentConfig()
		needsFP32 := cfg.TTS.NeedsKokoroFP32()
		st, hasSt := v.modelUpdateStatuses[spec.ID]
		if !hasSt {
			st = tts.InspectLocalModelStatus(v.modelDir, spec.ID, needsFP32)
		}

		switch {
		case st.UpdateAvailable && spec.ID == tts.ModelKokoroIntl:
			return "Update Available (Shares Kokoro)", badgeAmber, true
		case st.UpdateAvailable:
			return fmt.Sprintf("Update Available (~%d MB)", spec.DownloadSizeMB), badgeAmber, true
		case spec.ID == tts.ModelKokoroIntl && tts.IsModelFamilyInstalled(v.modelDir, tts.ModelKokoro, needsFP32):
			return "Installed (Shares Kokoro)", badgeEmerald, false
		case tts.IsModelFamilyInstalled(v.modelDir, spec.ID, needsFP32):
			return "Installed", badgeEmerald, false
		default:
			return fmt.Sprintf("~%d MB On Demand", spec.DownloadSizeMB), badgeSlate, false
		}
	}

	formatPackCheckLabel := func(spec tts.ModelFamilySpec) string {
		_, _, hasUpd := formatPackBadge(spec)
		if hasUpd {
			return spec.Name + " (Update Available)"
		}
		return spec.Name
	}

	syncModelUpdateControls := func() {
		outdated := tts.OutdatedModelFamilies(v.modelUpdateStatuses)
		if v.updateModelsBtn != nil {
			if len(outdated) > 0 {
				v.updateModelsBtn.SetText(fmt.Sprintf("Update Voice Models (%d)", len(outdated)))
				v.updateModelsBtn.Enable()
			} else {
				v.updateModelsBtn.SetText("Update Voice Models")
				v.updateModelsBtn.Disable()
			}
		}
		if v.modelUpdatesStatusLbl != nil && v.modelUpdatesStatusLbl.Text == "" && len(outdated) > 0 {
			names := make([]string, 0, len(outdated))
			for _, id := range outdated {
				if spec, ok := tts.ModelSpecByID(id); ok {
					names = append(names, spec.ShortName)
				} else {
					names = append(names, id)
				}
			}
			v.modelUpdatesStatusLbl.SetText(fmt.Sprintf("↑ %d voice model update(s) available: %s", len(outdated), strings.Join(names, ", ")))
		}
	}

	refreshPackLabels := func() {
		cfg := v.currentConfig()
		localSt := tts.InspectAllLocalModelStatuses(v.modelDir, cfg.TTS.NeedsKokoroFP32())
		if v.modelUpdateStatuses == nil {
			v.modelUpdateStatuses = localSt
		} else {
			for k, lst := range localSt {
				if prev, ok := v.modelUpdateStatuses[k]; ok && prev.UpdateAvailable && lst.Installed {
					// Preserve remote-detected update flag until updated
					v.modelUpdateStatuses[k] = prev
				} else {
					v.modelUpdateStatuses[k] = lst
				}
			}
		}

		conn, rc, info := v.connectedRemoteInfo()
		strict, allowedSet := effectiveRemoteAllowedTTSSet(cfg, conn, info)

		for _, spec := range tts.AllModelFamilies {
			if chk, ok := modelChecks[spec.ID]; ok {
				chk.SetText(formatPackCheckLabel(spec))
				chk.Enable()
			}
			if pill, ok := modelBadgePills[spec.ID]; ok {
				bText, bTone, _ := formatPackBadge(spec)
				pill.SetText(bText)
				pill.SetTone(bTone)
			}
		}
		if v.ttsRemotePacksListBox != nil {
			if v.ttsRemotePacksEmptyLbl != nil {
				if strict && conn && len(allowedSet) == 0 {
					v.ttsRemotePacksEmptyLbl.Show()
				} else {
					v.ttsRemotePacksEmptyLbl.Hide()
				}
			}
			if v.ttsRemotePacksKeyed != nil {
				var items []KeyedItem[string, remotePackItemData]
				if strict && (!conn || len(allowedSet) > 0) {
					for _, spec := range tts.AllModelFamilies {
						canon := canonicalRemoteTTSFamily(spec.ID)
						if !allowedSet[canon] {
							continue
						}
						var mState remote.ModelState
						hasState := false
						if conn && len(info.Models) > 0 {
							mState, hasState = info.Models[remote.ModelKey(remote.ModelKindTTS, canon)]
						}
						items = append(items, KeyedItem[string, remotePackItemData]{
							Key: spec.ID,
							Data: remotePackItemData{
								spec:     spec,
								conn:     conn,
								hasState: hasState,
								state:    mState,
							},
						})
					}
				}
				v.ttsRemotePacksKeyed.Reconcile(items)
			}
		}
		if presetSelect != nil {
			if strict {
				presetSelect.Disable()
				presetDescLabel.SetText("Locked while Remote TTS offload is active — voice models are managed by your remote server.")
			} else {
				presetSelect.Enable()
				activePreset := tts.PresetByID(cfg.TTS.Preset)
				if cfg.TTS.Preset == tts.PresetCustom {
					for _, p := range tts.HardwarePresets {
						if p.ID == tts.PresetCustom {
							activePreset = p
							break
						}
					}
				}
				presetDescLabel.SetText(presetDisplayDesc(activePreset))
			}
		}
		if v.ttsRemotePresetDescLbl != nil {
			host := firstNonEmpty(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rc.EndpointURL), "http://"), "https://"), "remote server")
			v.ttsRemotePresetDescLbl.SetText(fmt.Sprintf("Voice models run on your remote server (%s) and stay loaded automatically — local presets, downloads, and RAM/VRAM estimates do not apply.", host))
		}
		if v.ttsLocalPresetBox != nil {
			if strict {
				v.ttsLocalPresetBox.Hide()
			} else {
				v.ttsLocalPresetBox.Show()
			}
		}
		if v.ttsRemotePresetBox != nil {
			if strict {
				v.ttsRemotePresetBox.Show()
			} else {
				v.ttsRemotePresetBox.Hide()
			}
		}
		if v.ttsLocalPacksBox != nil {
			if strict {
				v.ttsLocalPacksBox.Hide()
			} else {
				v.ttsLocalPacksBox.Show()
			}
		}
		if v.ttsRemotePacksBox != nil {
			if strict {
				v.ttsRemotePacksBox.Show()
			} else {
				v.ttsRemotePacksBox.Hide()
			}
		}
		if v.ttsLocalUpdatesBox != nil {
			if strict {
				v.ttsLocalUpdatesBox.Hide()
			} else {
				v.ttsLocalUpdatesBox.Show()
			}
		}
		if v.ttsLocalTuningBox != nil {
			if strict {
				v.ttsLocalTuningBox.Hide()
			} else {
				v.ttsLocalTuningBox.Show()
			}
		}
		if v.modelStatus != nil {
			v.modelStatus.SetText(v.formatModelStatusText())
		}
		syncModelUpdateControls()
		if syncKokoroRuntimeUI != nil {
			syncKokoroRuntimeUI()
		}
	}
	v.refreshPackLabels = refreshPackLabels

	v.checkModelUpdatesBtn = widget.NewButtonWithIcon("Check for Voice Updates", theme.ViewRefreshIcon(), func() {
		cfg := v.currentConfig()
		modelDir := v.modelDir
		needsFP32 := cfg.TTS.NeedsKokoroFP32()
		v.checkModelUpdatesBtn.Disable()
		v.modelUpdatesStatusLbl.SetText("Checking GitHub Releases for voice model updates...")
		v.setStatus("Checking for updated neural TTS voice models...")

		runCheck := func(parentCtx context.Context) UIEvent {
			ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
			defer cancel()
			statuses, err := tts.CheckModelUpdates(ctx, modelDir, needsFP32)
			applyResult := func() {
				if v.closed.Load() {
					return
				}
				v.checkModelUpdatesBtn.Enable()
				v.modelUpdateStatuses = statuses
				outdated := tts.OutdatedModelFamilies(statuses)
				if err != nil && len(outdated) == 0 {
					msg := fmt.Sprintf("Warning: Could not check remote voice updates: %v", err)
					v.modelUpdatesStatusLbl.SetText(msg)
					v.setStatus(msg)
					refreshPackLabels()
					return
				}
				if len(outdated) > 0 {
					names := make([]string, 0, len(outdated))
					for _, id := range outdated {
						if spec, ok := tts.ModelSpecByID(id); ok {
							names = append(names, spec.ShortName)
						} else {
							names = append(names, id)
						}
					}
					msg := fmt.Sprintf("↑ %d voice model update(s) available: %s", len(outdated), strings.Join(names, ", "))
					v.modelUpdatesStatusLbl.SetText(msg)
					v.setStatus(msg)
				} else {
					msg := "All installed voice model packs are up to date."
					v.modelUpdatesStatusLbl.SetText(msg)
					v.setStatus(msg)
				}
				refreshPackLabels()
			}
			if testing.Testing() {
				applyResult()
				return nil
			}
			return uiPostEvent{fn: applyResult}
		}
		if testing.Testing() {
			_ = runCheck(context.Background())
		} else {
			v.ensureTasks().RunLatest("check_model_updates", runCheck)
		}
	})

	v.updateModelsBtn = widget.NewButtonWithIcon("Update Voice Models", theme.DownloadIcon(), func() {
		outdated := tts.OutdatedModelFamilies(v.modelUpdateStatuses)
		if len(outdated) == 0 {
			return
		}
		v.updateOutdatedModels(outdated, refreshPackLabels)
	})
	v.updateModelsBtn.Importance = widget.HighImportance
	syncModelUpdateControls()

	syncWidgetsFromConfig := func() {
		cfg := v.currentConfig()
		syncingControls = true
		defer func() { syncingControls = false }()

		activePreset := tts.PresetByID(cfg.TTS.Preset)
		if cfg.TTS.Preset == tts.PresetCustom {
			for _, p := range tts.HardwarePresets {
				if p.ID == tts.PresetCustom {
					activePreset = p
					break
				}
			}
		}
		presetSelect.SetSelected(activePreset.Label)
		presetDescLabel.SetText(presetDisplayDesc(activePreset))

		enabledSet := make(map[string]bool)
		for _, m := range cfg.TTS.EffectiveEnabledModels() {
			enabledSet[m] = true
		}
		for _, spec := range tts.AllModelFamilies {
			if chk, ok := modelChecks[spec.ID]; ok {
				chk.SetChecked(enabledSet[spec.ID])
			}
		}

		if enabledSet[tts.ModelKokoro] || enabledSet[tts.ModelKokoroIntl] {
			kokoroModeSelect.Enable()
		} else {
			kokoroModeSelect.Disable()
		}
		if syncKokoroRuntimeUI != nil {
			syncKokoroRuntimeUI()
		}

		th := cfg.TTS.NumThreads
		if th <= 0 {
			th = 4
		}
		threadsSlider.SetValue(float64(th))
		threadsValLabel.SetText(fmt.Sprintf("%d threads", th))

		idleSelect.SetSelected(idleLabelFromMinutes(cfg.TTS.IdleUnloadMinutes))
		refreshPackLabels()
		updateImpactUI()
		if v.voiceBlender != nil {
			v.voiceBlender.RefreshFromConfig()
		}

		if len(v.prevModels) == 0 {
			v.prevModels = slices.Clone(cfg.TTS.EffectiveEnabledModels())
			v.prevPreset = cfg.TTS.Preset
			v.prevUseGPU = cfg.TTS.UseGPU
			v.prevComputeMode = cfg.TTS.EffectiveKokoroComputeMode()
		}
	}
	v.syncTTSControls = syncWidgetsFromConfig

	markCustomPreset := func() {
		syncingControls = true
		for _, p := range tts.HardwarePresets {
			if p.ID == tts.PresetCustom {
				presetSelect.SetSelected(p.Label)
				presetDescLabel.SetText(presetDisplayDesc(p))
				break
			}
		}
		syncingControls = false
	}

	for _, spec := range tts.AllModelFamilies {
		famSpec := spec
		chk := widget.NewCheck(formatPackCheckLabel(famSpec), nil)
		modelChecks[famSpec.ID] = chk

		summaryLbl := widget.NewLabel(famSpec.Summary)
		summaryLbl.Wrapping = fyne.TextWrapWord
		bText, bTone, _ := formatPackBadge(famSpec)
		badgePill := NewStatusPill(bText, bTone)
		modelBadgePills[famSpec.ID] = badgePill
		badgeSlot := container.NewHBox(badgePill)
		originSlot := container.NewHBox(newOriginBadgePill(originLocal, "Local"))
		modelOriginSlots[famSpec.ID] = originSlot

		chk.OnChanged = func(checked bool) {
			if v.initializing || syncingControls {
				return
			}
			cfg := v.currentConfig()
			conn, _, info := v.connectedRemoteInfo()
			if strict, allowedSet := effectiveRemoteAllowedTTSSet(cfg, conn, info); strict && checked && !allowedSet[canonicalRemoteTTSFamily(famSpec.ID)] {
				syncingControls = true
				chk.SetChecked(false)
				chk.Disable()
				syncingControls = false
				v.setStatus("Warning: Locked while Remote TTS is active — only server-supported models can be enabled.")
				return
			}

			var selectedModels []string
			for _, s := range tts.AllModelFamilies {
				if c, ok := modelChecks[s.ID]; ok && c.Checked {
					selectedModels = append(selectedModels, s.ID)
				}
			}
			if len(selectedModels) == 0 {
				syncingControls = true
				chk.SetChecked(true)
				syncingControls = false
				v.setStatus("Warning: At least one voice model pack must remain enabled.")
				return
			}

			if !checked {
				if usages := tts.FindVoiceUsages(cfg, []string{famSpec.ID}); len(usages) > 0 {
					syncingControls = true
					chk.SetChecked(true)
					syncingControls = false
					v.setStatus(fmt.Sprintf("Warning: %s has %d assigned voice(s) — choose replacement voices to disable.", famSpec.ShortName, len(usages)))
					v.activeReplacementWizard = ShowVoiceReplacementWizard(
						v.window,
						v.session,
						cfg,
						usages,
						selectedModels,
						func(replacements []tts.VoiceReplacement) {
							v.activeReplacementWizard = nil
							syncingControls = true
							chk.SetChecked(false)
							syncingControls = false

							if slices.Contains(selectedModels, tts.ModelKokoro) || slices.Contains(selectedModels, tts.ModelKokoroIntl) {
								kokoroModeSelect.Enable()
							} else {
								kokoroModeSelect.Disable()
							}

							v.updateConfig(func(c *config.Config) {
								tts.ApplyVoiceUsageReplacements(c, usages, replacements)
								c.TTS.Preset = tts.PresetCustom
								c.TTS.EnabledModels = selectedModels
							})
							markCustomPreset()
							updateImpactUI()
							v.RefreshVoices()
							if v.onModelsChanged != nil {
								v.onModelsChanged()
							}
							v.reloadTTSEngine(refreshPackLabels)
						},
						func() {
							v.activeReplacementWizard = nil
							v.setStatus("Model pack removal cancelled.")
						},
						v.onStatus,
					)
					return
				}
			}

			if slices.Contains(selectedModels, tts.ModelKokoro) || slices.Contains(selectedModels, tts.ModelKokoroIntl) {
				kokoroModeSelect.Enable()
			} else {
				kokoroModeSelect.Disable()
			}

			v.updateConfig(func(c *config.Config) {
				c.TTS.Preset = tts.PresetCustom
				c.TTS.EnabledModels = selectedModels
			})
			markCustomPreset()
			updateImpactUI()
			if v.onModelsChanged != nil {
				v.onModelsChanged()
			}
			v.reloadTTSEngine(refreshPackLabels)
		}

		colorDot := NewModelColorBadge(famSpec.ID, "", false)
		rightBadges := container.NewHBox(originSlot, badgeSlot)
		if famSpec.ID == tts.ModelKokoro {
			rightBadges = container.NewHBox(originSlot, kokoroModeBadgeSlot, badgeSlot)
		}
		checkHeader := container.NewBorder(nil, nil, colorDot, rightBadges, chk)
		bodyItems := []fyne.CanvasObject{
			checkHeader,
			indentLeft(22, container.NewThemeOverride(summaryLbl, sharedMutedTextTheme)),
		}
		if famSpec.ID == tts.ModelKokoro {
			modeLbl := widget.NewLabel("Kokoro Speed & Memory:")
			modeRow := container.NewBorder(nil, nil, modeLbl, nil, kokoroModeSelect)
			localRuntimeBox := container.NewVBox(
				indentLeft(22, modeRow),
				indentLeft(22, container.NewThemeOverride(gpuHintLbl, sharedSubtleTextTheme)),
			)
			v.kokoroLocalRuntimeBox = localRuntimeBox
			bodyItems = append(bodyItems,
				localRuntimeBox,
				indentLeft(22, container.NewThemeOverride(kokoroRemoteHintLbl, sharedSubtleTextTheme)),
			)
		}
		modelPackRows.Add(NewRowCard(container.NewVBox(bodyItems...)))
	}

	presetSelect.OnChanged = func(selected string) {
		if v.initializing || syncingControls {
			return
		}
		cfg := v.currentConfig()
		conn, _, info := v.connectedRemoteInfo()
		if strict, _ := effectiveRemoteAllowedTTSSet(cfg, conn, info); strict {
			syncWidgetsFromConfig()
			v.setStatus("Performance presets are locked while Remote TTS offload is active.")
			return
		}
		pSpec, ok := tts.PresetByLabel(selected)
		if !ok {
			return
		}
		if pSpec.ID == tts.PresetCustom {
			presetDescLabel.SetText(presetDisplayDesc(pSpec))
			v.updateConfig(func(c *config.Config) {
				c.TTS.Preset = tts.PresetCustom
			})
			return
		}

		disabledFamilies := tts.DisabledModelFamilies(cfg.TTS.EffectiveEnabledModels(), pSpec.EnabledModels)
		if usages := tts.FindVoiceUsages(cfg, disabledFamilies); len(usages) > 0 {
			syncWidgetsFromConfig()
			v.setStatus(fmt.Sprintf("Warning: Switching to %s disables a pack with %d assigned voice(s) — choose replacements to continue.", pSpec.Label, len(usages)))
			v.activeReplacementWizard = ShowVoiceReplacementWizard(
				v.window,
				v.session,
				cfg,
				usages,
				pSpec.EnabledModels,
				func(replacements []tts.VoiceReplacement) {
					v.activeReplacementWizard = nil
					presetDescLabel.SetText(presetDisplayDesc(pSpec))
					v.updateConfig(func(c *config.Config) {
						tts.ApplyVoiceUsageReplacements(c, usages, replacements)
						c.TTS.Preset = pSpec.ID
						c.TTS.EnabledModels = slices.Clone(pSpec.EnabledModels)
						c.TTS.UseGPU = pSpec.UseGPU
						c.TTS.KokoroComputeMode = tts.NormalizeComputeMode("", pSpec.UseGPU)
						c.TTS.NumThreads = pSpec.NumThreads
						c.TTS.MaxClauseWords = pSpec.MaxClauseWords
						c.TTS.IdleUnloadMinutes = pSpec.IdleUnloadMinutes
					})

					syncWidgetsFromConfig()
					v.RefreshVoices()
					if v.onModelsChanged != nil {
						v.onModelsChanged()
					}
					v.reloadTTSEngine(refreshPackLabels)
				},
				func() {
					v.activeReplacementWizard = nil
					v.setStatus("Preset change cancelled.")
				},
				v.onStatus,
			)
			return
		}

		presetDescLabel.SetText(presetDisplayDesc(pSpec))
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = pSpec.ID
			c.TTS.EnabledModels = slices.Clone(pSpec.EnabledModels)
			c.TTS.UseGPU = pSpec.UseGPU
			c.TTS.KokoroComputeMode = tts.NormalizeComputeMode("", pSpec.UseGPU)
			c.TTS.NumThreads = pSpec.NumThreads
			c.TTS.MaxClauseWords = pSpec.MaxClauseWords
			c.TTS.IdleUnloadMinutes = pSpec.IdleUnloadMinutes
		})

		syncWidgetsFromConfig()
		if v.onModelsChanged != nil {
			v.onModelsChanged()
		}
		v.reloadTTSEngine(refreshPackLabels)
	}

	kokoroModeSelect.OnChanged = func(selected string) {
		cfg := v.currentConfig()
		prevMode := cfg.TTS.EffectiveKokoroComputeMode()
		mode := kokoroModeFromLabel(selected)
		if v.initializing || syncingControls || prevMode == mode {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = tts.PresetCustom
			c.TTS.KokoroComputeMode = mode
			c.TTS.UseGPU = mode == tts.ComputeModeGPU
		})
		markCustomPreset()
		updateImpactUI()
		v.reloadTTSEngine(func() {
			refreshPackLabels()
			if prevMode == tts.ComputeModeGPU && mode != tts.ComputeModeGPU {
				v.setStatus("Switched Kokoro to CPU mode (restart TownCrier to fully release GPU driver memory).")
			}
		})
	}

	threadsSlider.OnChanged = func(val float64) {
		cfg := v.currentConfig()
		th := max(int(val), 1)
		threadsValLabel.SetText(fmt.Sprintf("%d threads", th))
		if v.initializing || syncingControls || cfg.TTS.NumThreads == th {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = tts.PresetCustom
			c.TTS.NumThreads = th
		})
		markCustomPreset()
		updateImpactUI()
		v.reloadTTSEngine(refreshPackLabels)
	}

	idleSelect.OnChanged = func(selected string) {
		cfg := v.currentConfig()
		mins := idleMinutesFromLabel(selected)
		if v.initializing || syncingControls || cfg.TTS.IdleUnloadMinutes == mins {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = tts.PresetCustom
			c.TTS.IdleUnloadMinutes = mins
		})
		markCustomPreset()
		v.reloadTTSEngine(refreshPackLabels)
	}

	syncWidgetsFromConfig()

	presetRow := NewFormRow(145, "Performance Preset:", wrapCompactSelect(presetSelect, 360))

	metersBox := container.NewVBox(
		NewSubsectionHeader("Estimated Hardware & Latency Impact"),
		NewSubgroupBox(container.NewVBox(
			legendRow,
			widget.NewSeparator(),
			container.NewGridWithColumns(
				2,
				makeMeterRow("Memory Footprint (RAM)", container.NewHBox(ramHighBadgeSlot, container.NewCenter(ramScale)), ramDetail, ramBreak, ramBar),
				makeMeterRow("CPU Compute Load", cpuScale, cpuDetail, cpuBreak, cpuBar),
				makeMeterRow("GPU / DirectML Load", gpuScale, gpuDetail, gpuBreak, gpuBar),
				makeMeterRow("Speech Startup Delay", latencyScale, latencyDetail, latencyBreak, latencyBar),
			),
			tradeoffBanner,
		)),
	)

	threadsRow := container.NewBorder(
		nil,
		nil,
		widget.NewLabel("CPU Inference Threads (4 recommended):"),
		threadsValLabel,
		threadsSlider,
	)
	idleRow := NewFormRow(210, "Idle Model Auto-Unload:", wrapSelectMinWidth(idleSelect, idleOptions...))

	modelUpdatesActionRow := container.NewHBox(
		v.checkModelUpdatesBtn,
		v.updateModelsBtn,
	)

	openPacksBtn := widget.NewButton("Model Packs & Tuning →", func() {
		if v.ttsPanel != nil {
			v.ttsPanel.ScrollTo(3)
		}
	})
	openPacksBtn.Importance = widget.LowImportance

	localPresetBox := container.NewVBox(
		NewSubsectionHeader("Performance Preset"),
		NewRowCard(container.NewVBox(
			presetRow,
			container.NewBorder(nil, nil, nil, container.NewCenter(openPacksBtn), container.NewThemeOverride(presetDescLabel, sharedMutedTextTheme)),
		)),
		metersBox,
	)
	v.ttsLocalPresetBox = localPresetBox

	remotePresetDescLbl := widget.NewLabel("All enabled voice packs run on your remote server — local performance presets, downloads, and RAM/VRAM estimates do not apply.")
	remotePresetDescLbl.Wrapping = fyne.TextWrapWord
	v.ttsRemotePresetDescLbl = remotePresetDescLbl
	remoteSettingsBtn := widget.NewButtonWithIcon("Remote Settings", theme.SettingsIcon(), func() {
		v.OpenRemoteProcessingTab()
	})
	remoteSettingsBtn.Importance = widget.LowImportance
	remotePresetBox := NewRowCard(container.NewBorder(
		nil,
		nil,
		newOriginBadgePill(originRemote, "Remote"),
		remoteSettingsBtn,
		remotePresetDescLbl,
	))
	remotePresetWrap := container.NewVBox(remotePresetBox)
	remotePresetWrap.Hide()
	v.ttsRemotePresetBox = remotePresetWrap

	localUpdatesBox := container.NewVBox(
		modelUpdatesActionRow,
		v.modelUpdatesStatusLbl,
	)
	v.ttsLocalUpdatesBox = localUpdatesBox

	localTuningBox := container.NewVBox(
		NewSubsectionHeader("CPU & Memory Tuning"),
		NewSubgroupBox(container.NewVBox(threadsRow, idleRow)),
	)
	v.ttsLocalTuningBox = localTuningBox

	remotePacksSettingsBtn := widget.NewButtonWithIcon("Remote Settings", theme.SettingsIcon(), func() {
		v.OpenRemoteProcessingTab()
	})
	remotePacksSettingsBtn.Importance = widget.LowImportance
	remotePacksNote := widget.NewLabel("Available server models stay loaded automatically — choose any voice in these packs without local downloads.")
	remotePacksNote.Wrapping = fyne.TextWrapWord
	v.ttsRemotePacksEmptyLbl = widget.NewLabel("Text-to-Speech is not enabled on the connected remote server.")
	v.ttsRemotePacksEmptyLbl.Wrapping = fyne.TextWrapWord
	v.ttsRemotePacksEmptyLbl.Hide()
	v.ttsRemotePacksListBox = container.NewVBox()
	remotePackPills := make(map[string]*StatusPill)
	v.ttsRemotePacksKeyed = NewKeyedContainer[string, remotePackItemData](
		v.ttsRemotePacksListBox,
		func(key string, item remotePackItemData) fyne.CanvasObject {
			summaryLbl := widget.NewLabel(item.spec.Summary)
			summaryLbl.Wrapping = fyne.TextWrapWord
			titleLbl := widget.NewLabelWithStyle(item.spec.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			titleLbl.Truncation = fyne.TextTruncateEllipsis
			pillText, pillTone := formatRemotePackStatusTextTone(item.conn, item.hasState, item.state)
			statusPill := NewStatusPill(pillText, pillTone)
			remotePackPills[key] = statusPill
			rowHead := container.NewBorder(
				nil, nil,
				NewModelColorBadge(item.spec.ID, "", false),
				container.NewHBox(
					newOriginBadgePill(originRemote, "Remote"),
					statusPill,
				),
				titleLbl,
			)
			return NewRowCard(container.NewVBox(
				rowHead,
				indentLeft(22, container.NewThemeOverride(summaryLbl, sharedMutedTextTheme)),
			))
		},
		func(_ fyne.CanvasObject, key string, item remotePackItemData) {
			if pill := remotePackPills[key]; pill != nil {
				pillText, pillTone := formatRemotePackStatusTextTone(item.conn, item.hasState, item.state)
				pill.SetText(pillText)
				pill.SetTone(pillTone)
			}
		},
	)
	remotePacksBox := container.NewVBox(
		container.NewBorder(nil, nil, NewSubsectionHeader("Remote Voice Models (Managed by Server)"), remotePacksSettingsBtn, widget.NewLabel("")),
		container.NewThemeOverride(remotePacksNote, sharedSubtleTextTheme),
		container.NewThemeOverride(v.ttsRemotePacksEmptyLbl, sharedMutedTextTheme),
		v.ttsRemotePacksListBox,
	)
	remotePacksBox.Hide()
	v.ttsRemotePacksBox = remotePacksBox

	localPacksBox := container.NewVBox(
		NewSubsectionHeader("Enabled Voice Model Packs"),
		modelPackRows,
		localUpdatesBox,
		localTuningBox,
	)
	v.ttsLocalPacksBox = localPacksBox

	hwContent := container.NewVBox(
		container.NewThemeOverride(v.modelStatus, sharedSubtleTextTheme),
		localPresetBox,
		remotePresetWrap,
	)

	packsContent := container.NewVBox(
		remotePacksBox,
		localPacksBox,
	)

	refreshPackLabels()

	hwCard := NewSectionCard("TTS Hardware Presets & Impact", "Configure performance presets, CPU/GPU tradeoffs, and RAM footprint", hwContent)
	packsCard := NewSectionCard("Voice Model Packs & Downloads", "Enable neural voice model packs and check for model updates", packsContent)
	return hwCard, packsCard
}

func formatRemotePackStatusTextTone(conn bool, hasState bool, st remote.ModelState) (string, badgeTone) {
	if !conn {
		return "Connecting...", badgeSlate
	}
	if !hasState {
		return "Available on Server", badgeSlate
	}
	switch st.Status {
	case remote.ModelStatusReady:
		prov := strings.TrimSpace(st.Provider)
		switch {
		case prov == "":
			return "Ready", badgeEmerald
		case strings.EqualFold(prov, "cuda"):
			return "Ready (CUDA)", badgeEmerald
		default:
			clean := strings.ReplaceAll(prov, " (peer: ", " · ")
			clean = strings.TrimSuffix(clean, ")")
			clean = strings.Replace(clean, "cpu ", "CPU ", 1)
			return "Ready (" + clean + ")", badgeEmerald
		}
	case remote.ModelStatusDownloading:
		return fmt.Sprintf("Downloading (%d%%)", st.ProgressPct), badgeSky
	case remote.ModelStatusLoading, remote.ModelStatusQueued:
		return "Loading...", badgeSky
	case remote.ModelStatusUpdating:
		return "Updating...", badgeAmber
	case remote.ModelStatusError:
		return "Error", badgeAmber
	default:
		return "Available on Server", badgeSlate
	}
}

func (v *SettingsView) formatModelStatusText() string {
	cfg := v.currentConfig()
	conn, rc, info := v.connectedRemoteInfo()
	strict, allowedSet := effectiveRemoteAllowedTTSSet(cfg, conn, info)
	if strict {
		var remNames []string
		for _, spec := range tts.AllModelFamilies {
			if spec.ID == tts.ModelKokoroIntl {
				continue
			}
			if allowedSet[canonicalRemoteTTSFamily(spec.ID)] {
				remNames = append(remNames, spec.ShortName)
			}
		}
		host := firstNonEmpty(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rc.EndpointURL), "http://"), "https://"), "remote server")
		if len(remNames) == 0 {
			return "Active Remote Packs: None  •  Server: " + host
		}
		return fmt.Sprintf("Active Remote Packs: %s  •  Server: %s", strings.Join(remNames, ", "), host)
	}

	enabled := cfg.TTS.EffectiveEnabledModels()
	names := make([]string, 0, len(enabled))
	for _, id := range enabled {
		if spec, ok := tts.ModelSpecByID(id); ok {
			names = append(names, spec.ShortName)
		} else {
			names = append(names, id)
		}
	}
	mode := "CPU INT8"
	if cfg.TTS.UseGPU && slices.Contains(enabled, tts.ModelKokoro) {
		mode = "DirectML GPU (Kokoro) + CPU"
	}
	return fmt.Sprintf("Active Packs: %s  •  Mode: %s", strings.Join(names, ", "), mode)
}

func (v *SettingsView) missingModelFamilies(enabledModels []string, useGPU bool) []string {
	var missing []string
	for _, fam := range enabledModels {
		if fam == tts.ModelKokoro || fam == tts.ModelKokoroIntl {
			if !tts.IsKokoroInstalledForMode(v.modelDir, useGPU) {
				if !slices.Contains(missing, tts.ModelKokoro) {
					missing = append(missing, tts.ModelKokoro)
				}
			}
			continue
		}
		if !tts.IsModelFamilyInstalled(v.modelDir, fam, useGPU) {
			if !slices.Contains(missing, fam) {
				missing = append(missing, fam)
			}
		}
	}
	return missing
}

func (v *SettingsView) rollbackTTSConfig(prevModels []string, prevPreset string, prevUseGPU bool, prevComputeMode string, threads, maxClause, idleMin int) {
	v.rollbackTTSConfigWithDir(v.reloadSeq.Load(), v.modelDir, prevModels, prevPreset, prevUseGPU, prevComputeMode, threads, maxClause, idleMin)
}

func (v *SettingsView) rollbackTTSConfigWithDir(mySeq uint64, modelDir string, prevModels []string, prevPreset string, prevUseGPU bool, prevComputeMode string, threads, maxClause, idleMin int) {
	if v.closed.Load() || v.reloadSeq.Load() != mySeq {
		return
	}
	if len(prevModels) == 0 {
		prevModels = []string{tts.ModelKokoro}
	}
	normPrevMode := tts.NormalizeComputeMode(prevComputeMode, prevUseGPU)
	v.ensureBus().Post(func() {
		if v.closed.Load() || v.reloadSeq.Load() != mySeq {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.EnabledModels = slices.Clone(prevModels)
			if prevPreset != "" {
				c.TTS.Preset = prevPreset
			}
			c.TTS.UseGPU = prevUseGPU
			c.TTS.KokoroComputeMode = normPrevMode
		})
		if v.syncTTSControls != nil {
			v.syncTTSControls()
		}
		if v.onModelsChanged != nil {
			v.onModelsChanged()
		}
	})

	if v.closed.Load() || v.reloadSeq.Load() != mySeq {
		return
	}
	eng, err := tts.NewMultiEngineWithComputeMode(modelDir, prevModels, threads, normPrevMode, maxClause, idleMin)
	var closeEngOnce sync.Once
	closeEng := func() {
		closeEngOnce.Do(func() {
			if eng != nil {
				_ = eng.Close()
			}
		})
	}
	v.ensureBus().PostOrDrop(func() {
		if v.closed.Load() || v.reloadSeq.Load() != mySeq {
			closeEng()
			return
		}
		if err == nil && eng != nil {
			v.engine = eng
			v.prevModels = slices.Clone(prevModels)
			v.prevPreset = prevPreset
			v.prevUseGPU = prevUseGPU
			v.prevComputeMode = normPrevMode
			if v.session != nil {
				v.session.SetEngine(eng)
			}
		}
	}, closeEng)
}

func (v *SettingsView) reloadTTSEngine(onDoneUI func()) {
	curCfg := v.currentConfig()
	if curCfg.EffectiveRemoteTTSEnabled() && v.session != nil && v.session.RemoteClient() != nil &&
		len(v.session.ResolveRemoteTTSModels(curCfg)) > 0 {
		v.reloadRemoteTTSEngine(curCfg, onDoneUI)
		return
	}

	v.reloadLocalTTSEngine(onDoneUI)
}

func (v *SettingsView) reloadLocalTTSEngine(onDoneUI func()) {
	modelDir := v.modelDir
	// Skip background model downloads/reloads in headless unit tests where base modelDir is not populated
	if !tts.IsAnyModelFamilyInstalled(modelDir) {
		return
	}

	mySeq := v.reloadSeq.Add(1)
	curCfg := v.currentConfig()
	enabledModels := curCfg.TTS.EffectiveEnabledModels()
	useGPU := curCfg.TTS.UseGPU
	computeMode := curCfg.TTS.EffectiveKokoroComputeMode()
	needsFP32 := curCfg.TTS.NeedsKokoroFP32()
	threads := curCfg.TTS.NumThreads
	if threads <= 0 {
		threads = 4
	}
	maxClause := curCfg.TTS.MaxClauseWords
	if maxClause <= 0 {
		maxClause = tts.DefaultMaxClauseWords
	}
	idleMin := curCfg.TTS.IdleUnloadMinutes

	prevModels := slices.Clone(v.prevModels)
	prevPreset := v.prevPreset
	prevUseGPU := v.prevUseGPU
	prevComputeMode := v.prevComputeMode
	disabledVoices := slices.Clone(curCfg.GlobalChatRules.DisabledChatterVoices)
	hashVoices := curCfg.GlobalChatRules.HashChatterVoices
	autoBlendCount := curCfg.GlobalChatRules.AutoBlendCount

	// Detach existing engine on UI thread before background close so old & new models are never in RAM together.
	oldEng := v.engine
	v.engine = nil
	if v.session != nil {
		v.session.SetEngine(nil)
	}

	missing := v.missingModelFamilies(enabledModels, needsFP32)

	cancelCtx, cancelFn := context.WithCancel(context.Background())

	var modal *ModelDownloadModal
	if len(missing) > 0 && v.window != nil {
		firstSpec, _ := tts.ModelSpecByID(missing[0])
		modal = NewModelDownloadModal(v.window, firstSpec.ShortName, firstSpec.DownloadSizeMB, func() {
			cancelFn()
		})
	}

	v.ensureTasks().RunLatest("reload_local_tts", func(taskCtx context.Context) UIEvent {
		defer cancelFn()
		stopLink := context.AfterFunc(taskCtx, cancelFn)
		defer stopLink()

		if oldEng != nil {
			_ = oldEng.Close()
		}
		tts.ReclaimOSMemory()

		if v.reloadSeq.Load() != mySeq || v.closed.Load() {
			if modal != nil {
				modal.Dismiss()
			}
			return nil
		}

		// Download any missing enabled model families
		if len(missing) > 0 {
			for idx, fam := range missing {
				if v.reloadSeq.Load() != mySeq || v.closed.Load() || cancelCtx.Err() != nil {
					if modal != nil {
						modal.Dismiss()
					}
					if !v.closed.Load() && v.reloadSeq.Load() == mySeq {
						v.rollbackTTSConfigWithDir(mySeq, modelDir, prevModels, prevPreset, prevUseGPU, prevComputeMode, threads, maxClause, idleMin)
					}
					return nil
				}

				spec, _ := tts.ModelSpecByID(fam)
				if modal != nil {
					modal.SetStep(idx+1, len(missing), spec.ShortName, spec.DownloadSizeMB)
				}

				onProg := func(cur, tot int64) {
					if modal != nil {
						modal.UpdateProgress(cur, tot)
					} else if tot > 0 {
						v.setStatus(fmt.Sprintf("Downloading %s (%d%%)...", spec.ShortName, cur*100/tot))
					}
				}

				var dlErr error
				if fam == tts.ModelKokoro || fam == tts.ModelKokoroIntl {
					v.setStatus("Downloading Kokoro-82M model files...")
					dlErr = tts.DownloadKokoroModelForModeWithContext(cancelCtx, modelDir, needsFP32, onProg)
				} else {
					v.setStatus(fmt.Sprintf("Downloading %s (~%d MB)...", spec.ShortName, spec.DownloadSizeMB))
					dlErr = tts.DownloadModelFamilyWithContext(cancelCtx, modelDir, fam, needsFP32, onProg)
				}

				if dlErr != nil {
					if modal != nil {
						modal.Dismiss()
					}
					if v.closed.Load() || v.reloadSeq.Load() != mySeq {
						return nil
					}
					if errors.Is(dlErr, context.Canceled) || cancelCtx.Err() != nil {
						v.setStatus("Voice model download cancelled.")
					} else {
						v.setStatus(fmt.Sprintf("Warning: Failed to download %s: %v", spec.ShortName, dlErr))
						errCopy := dlErr
						v.ensureBus().Post(func() {
							if v.window != nil && !v.closed.Load() {
								dialog.ShowError(fmt.Errorf("failed to download %s: %w", spec.ShortName, errCopy), v.window)
							}
						})
					}
					v.rollbackTTSConfigWithDir(mySeq, modelDir, prevModels, prevPreset, prevUseGPU, prevComputeMode, threads, maxClause, idleMin)
					return nil
				}
			}
		}

		if modal != nil {
			modal.Dismiss()
		}

		if v.reloadSeq.Load() != mySeq || v.closed.Load() {
			return nil
		}

		v.setStatus("Reloading neural TTS engine(s)...")
		tts.SetAutoVoiceBlends(tts.EffectiveAutoBlends(
			enabledModels,
			disabledVoices,
			hashVoices,
			autoBlendCount,
		))
		eng, err := tts.NewMultiEngineWithComputeMode(modelDir, enabledModels, threads, computeMode, maxClause, idleMin)
		var closeEngOnce sync.Once
		closeEng := func() {
			closeEngOnce.Do(func() {
				if eng != nil {
					_ = eng.Close()
				}
			})
		}

		v.ensureBus().PostOrDrop(func() {
			if v.reloadSeq.Load() != mySeq || v.closed.Load() {
				closeEng()
				return
			}
			if err == nil && eng != nil {
				v.engine = eng
				v.prevModels = slices.Clone(enabledModels)
				v.prevPreset = v.currentConfig().TTS.Preset
				v.prevUseGPU = useGPU
				v.prevComputeMode = computeMode
			}

			if onDoneUI != nil {
				onDoneUI()
			}
			if v.voiceBlender != nil {
				v.voiceBlender.RefreshFromConfig()
			}
			if v.onModelsChanged != nil {
				v.onModelsChanged()
			}

			if err != nil {
				v.setStatus(fmt.Sprintf("Failed to reload TTS engine: %v", err))
			} else {
				if v.session != nil {
					v.session.SetEngine(eng)
				}
				v.setStatus("TTS engine reloaded: " + eng.Provider())
			}
		}, closeEng)
		return nil
	})
}

func (v *SettingsView) updateOutdatedModels(outdated []string, onDoneUI func()) {
	if len(outdated) == 0 {
		return
	}

	mySeq := v.reloadSeq.Add(1)
	modelDir := v.modelDir
	curCfg := v.currentConfig()
	enabledModels := curCfg.TTS.EffectiveEnabledModels()
	computeMode := curCfg.TTS.EffectiveKokoroComputeMode()
	needsFP32 := curCfg.TTS.NeedsKokoroFP32()
	threads := curCfg.TTS.NumThreads
	if threads <= 0 {
		threads = 4
	}
	maxClause := curCfg.TTS.MaxClauseWords
	if maxClause <= 0 {
		maxClause = tts.DefaultMaxClauseWords
	}
	idleMin := curCfg.TTS.IdleUnloadMinutes
	disabledVoices := slices.Clone(curCfg.GlobalChatRules.DisabledChatterVoices)
	hashVoices := curCfg.GlobalChatRules.HashChatterVoices
	autoBlendCount := curCfg.GlobalChatRules.AutoBlendCount

	oldEng := v.engine
	v.engine = nil
	if v.session != nil {
		v.session.SetEngine(nil)
	}

	cancelCtx, cancelFn := context.WithCancel(context.Background())

	var modal *ModelDownloadModal
	if !testing.Testing() && v.window != nil {
		firstSpec, _ := tts.ModelSpecByID(outdated[0])
		modal = NewModelDownloadModal(v.window, firstSpec.ShortName, firstSpec.DownloadSizeMB, func() {
			cancelFn()
		})
	}

	runUpdate := func(taskCtx context.Context) UIEvent {
		defer cancelFn()
		if !testing.Testing() {
			stopLink := context.AfterFunc(taskCtx, cancelFn)
			defer stopLink()
		}

		if oldEng != nil {
			_ = oldEng.Close()
		}
		tts.ReclaimOSMemory()

		if v.reloadSeq.Load() != mySeq || v.closed.Load() {
			if modal != nil {
				modal.Dismiss()
			}
			return nil
		}

		restoreExistingEngine := func() {
			if testing.Testing() || v.closed.Load() || v.reloadSeq.Load() != mySeq {
				return
			}
			eng, err := tts.NewMultiEngineWithComputeMode(modelDir, enabledModels, threads, computeMode, maxClause, idleMin)
			var closeEngOnce sync.Once
			closeEng := func() {
				closeEngOnce.Do(func() {
					if eng != nil {
						_ = eng.Close()
					}
				})
			}
			v.ensureBus().PostOrDrop(func() {
				if v.closed.Load() || v.reloadSeq.Load() != mySeq {
					closeEng()
					return
				}
				if err == nil && eng != nil {
					v.engine = eng
					if v.session != nil {
						v.session.SetEngine(eng)
					}
				}
			}, closeEng)
		}

		// Force-download and replace each outdated model pack
		for idx, fam := range outdated {
			if v.reloadSeq.Load() != mySeq || v.closed.Load() || cancelCtx.Err() != nil {
				if modal != nil {
					modal.Dismiss()
				}
				restoreExistingEngine()
				return nil
			}

			spec, _ := tts.ModelSpecByID(fam)
			if modal != nil {
				modal.SetStep(idx+1, len(outdated), spec.ShortName, spec.DownloadSizeMB)
			}

			onProg := func(cur, tot int64) {
				if modal != nil {
					modal.UpdateProgress(cur, tot)
				} else if tot > 0 {
					v.setStatus(fmt.Sprintf("Updating %s (%d%%)...", spec.ShortName, cur*100/tot))
				}
			}

			v.setStatus(fmt.Sprintf("Updating %s (~%d MB)...", spec.ShortName, spec.DownloadSizeMB))
			if dlErr := tts.ForceUpdateModelFamilyWithContext(cancelCtx, modelDir, fam, needsFP32, onProg); dlErr != nil {
				if modal != nil {
					modal.Dismiss()
				}
				if v.closed.Load() || v.reloadSeq.Load() != mySeq {
					return nil
				}
				restoreExistingEngine()
				msg := fmt.Sprintf("Warning: Failed to update %s: %v", spec.ShortName, dlErr)
				v.setStatus(msg)
				finishErrUI := func() {
					if v.closed.Load() {
						return
					}
					if v.modelUpdatesStatusLbl != nil {
						v.modelUpdatesStatusLbl.SetText(msg)
					}
					if onDoneUI != nil {
						onDoneUI()
					}
				}
				if testing.Testing() {
					finishErrUI()
				} else {
					v.ensureBus().Post(finishErrUI)
				}
				return nil
			}
		}

		if modal != nil {
			modal.Dismiss()
		}

		updatedStatuses := tts.InspectAllLocalModelStatuses(modelDir, needsFP32)

		var eng tts.Engine
		var engErr error
		if !testing.Testing() {
			v.setStatus("Reloading neural TTS engine(s)...")
			tts.SetAutoVoiceBlends(tts.EffectiveAutoBlends(
				enabledModels,
				disabledVoices,
				hashVoices,
				autoBlendCount,
			))
			eng, engErr = tts.NewMultiEngineWithComputeMode(modelDir, enabledModels, threads, computeMode, maxClause, idleMin)
		}

		var closeEngOnce sync.Once
		closeEng := func() {
			closeEngOnce.Do(func() {
				if eng != nil {
					_ = eng.Close()
				}
			})
		}
		finishUI := func() {
			if v.closed.Load() || v.reloadSeq.Load() != mySeq {
				closeEng()
				return
			}
			v.modelUpdateStatuses = updatedStatuses
			if engErr == nil && eng != nil {
				v.engine = eng
			}

			if v.session != nil && eng != nil {
				v.session.SetEngine(eng)
			}
			if v.modelUpdatesStatusLbl != nil {
				v.modelUpdatesStatusLbl.SetText("Voice model packs updated to latest release!")
			}
			if onDoneUI != nil {
				onDoneUI()
			}
			v.RefreshVoices()
			if v.onModelsChanged != nil {
				v.onModelsChanged()
			}
			v.setStatus("Voice model packs updated!")
		}
		if testing.Testing() {
			finishUI()
		} else {
			v.ensureBus().PostOrDrop(finishUI, closeEng)
		}
		return nil
	}

	if testing.Testing() {
		_ = runUpdate(context.Background())
	} else {
		v.ensureTasks().RunLatest("reload_local_tts", runUpdate)
	}
}

