package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

// VoiceSubtitleSilenceOptions lists selectable Silero VAD pause thresholds in milliseconds.
var VoiceSubtitleSilenceOptions = []string{
	"300 ms (Fast)",
	"450 ms (Default)",
	"650 ms (Relaxed)",
	"900 ms (Long Pause)",
}

// VoiceSubtitleThreadOptions lists selectable Whisper helper/CPU thread limits.
var VoiceSubtitleThreadOptions = []string{
	"Auto (Smart Cap — Recommended)",
	"1 Thread (Lowest CPU Impact)",
	"2 Threads (4-Core Laptop Friendly)",
	"4 Threads",
	"8 Threads",
}

// VoiceSubtitleFadeOptions lists selectable OBS subtitle auto-fade durations.
var VoiceSubtitleFadeOptions = []string{
	"5 seconds",
	"8 seconds",
	"10 seconds (Default)",
	"15 seconds",
	"30 seconds",
	"Never Fade",
}

// VoiceSubtitleScaleOptions lists selectable OBS subtitle font scales.
var VoiceSubtitleScaleOptions = []string{
	"75%",
	"100% (Default)",
	"125%",
	"150%",
	"200%",
}

// VoiceSubtitleMaxLinesOptions lists selectable per-language visible line limits for the solo /overlay/subtitles card.
var VoiceSubtitleMaxLinesOptions = []string{
	"1 line",
	"2 lines (Default)",
	"3 lines",
	"4 lines",
	"5 lines",
	"6 lines",
	"8 lines",
	"Unlimited",
}

// VoiceSubtitlePartialModeOptions lists selectable provisional caption display modes.
var VoiceSubtitlePartialModeOptions = []string{
	"Live Text (Italics)",
	"Blocks (Animated)",
	"Garbled (Animated)",
	"Confirmed Only (Hide Tail)",
	"Off (Final Only)",
}

// SpokenLangSelectOptions returns all selectable spoken language options for the Add Spoken Language pulldown.
func SpokenLangSelectOptions() []string {
	opts := make([]string, len(stt.SupportedSpokenLanguages))
	for i, l := range stt.SupportedSpokenLanguages {
		opts[i] = fmt.Sprintf("%s (%s)", l.Name, l.Code)
	}
	return opts
}

// ParseSpokenLangOption extracts the ISO-639-1 code from a SpokenLangSelectOptions entry.
func ParseSpokenLangOption(label string) string {
	trimmed := strings.TrimSpace(label)
	if idx := strings.LastIndexByte(trimmed, '('); idx >= 0 && strings.HasSuffix(trimmed, ")") {
		return stt.NormalizeSpokenLang(trimmed[idx+1 : len(trimmed)-1])
	}
	return stt.NormalizeSpokenLang(trimmed)
}

func formatSilenceOption(ms int) string {
	switch {
	case ms <= 350:
		return "300 ms (Fast)"
	case ms <= 520:
		return "450 ms (Default)"
	case ms <= 750:
		return "650 ms (Relaxed)"
	default:
		return "900 ms (Long Pause)"
	}
}

func parseSilenceOption(label string) int {
	var ms int
	if _, err := fmt.Sscanf(label, "%d", &ms); err == nil && ms >= 150 {
		return ms
	}
	return config.DefaultVoiceSubtitleMinSilence
}

func formatSubtitleFadeOption(sec int) string {
	if sec < 0 {
		return "Never Fade"
	}
	switch sec {
	case 5:
		return "5 seconds"
	case 8:
		return "8 seconds"
	case 15:
		return "15 seconds"
	case 30:
		return "30 seconds"
	default:
		return "10 seconds (Default)"
	}
}

func parseSubtitleFadeOption(label string) int {
	if strings.EqualFold(strings.TrimSpace(label), "Never Fade") {
		return -1
	}
	var sec int
	if _, err := fmt.Sscanf(label, "%d", &sec); err == nil && sec > 0 {
		return sec
	}
	return config.DefaultVoiceSubtitleFadeSeconds
}

func formatSubtitleScaleOption(pct int) string {
	switch pct {
	case 75:
		return "75%"
	case 125:
		return "125%"
	case 150:
		return "150%"
	case 200:
		return "200%"
	default:
		return "100% (Default)"
	}
}

func parseSubtitleScaleOption(label string) int {
	clean := strings.TrimSpace(label)
	if prefix, _, ok := strings.Cut(clean, "%"); ok {
		if v, err := strconv.Atoi(strings.TrimSpace(prefix)); err == nil && v >= 50 && v <= 300 {
			return v
		}
	}
	return config.DefaultVoiceSubtitleScale
}

func formatSubtitleMaxLinesOption(lines int) string {
	if lines < 0 {
		return "Unlimited"
	}
	switch lines {
	case 1:
		return "1 line"
	case 3, 4, 5, 6, 8:
		return fmt.Sprintf("%d lines", lines)
	case 0, 2:
		return "2 lines (Default)"
	default:
		if lines > 0 && lines <= 12 {
			return fmt.Sprintf("%d lines", lines)
		}
		return "2 lines (Default)"
	}
}

func parseSubtitleMaxLinesOption(label string) int {
	clean := strings.TrimSpace(label)
	if strings.EqualFold(clean, "Unlimited") {
		return -1
	}
	var n int
	if _, err := fmt.Sscanf(clean, "%d", &n); err == nil && n >= 1 && n <= 12 {
		return n
	}
	return config.DefaultVoiceSubtitleMaxLines
}

func formatSubtitlePartialModeOption(mode string) string {
	switch config.NormalizeVoiceSubtitlePartialMode(mode) {
	case config.SubtitlePartialModeBlocks:
		return "Blocks (Animated)"
	case config.SubtitlePartialModeGarbled:
		return "Garbled (Animated)"
	case config.SubtitlePartialModeConfirmed:
		return "Confirmed Only (Hide Tail)"
	case config.SubtitlePartialModeOff:
		return "Off (Final Only)"
	default:
		return "Live Text (Italics)"
	}
}

func parseSubtitlePartialModeOption(label string) string {
	switch strings.TrimSpace(label) {
	case "Blocks (Animated)":
		return config.SubtitlePartialModeBlocks
	case "Garbled (Animated)":
		return config.SubtitlePartialModeGarbled
	case "Confirmed Only (Hide Tail)":
		return config.SubtitlePartialModeConfirmed
	case "Off (Final Only)":
		return config.SubtitlePartialModeOff
	default:
		return config.SubtitlePartialModeItalic
	}
}

func formatSTTThreadsOption(threads int) string {
	switch threads {
	case 1:
		return "1 Thread (Lowest CPU Impact)"
	case 2:
		return "2 Threads (4-Core Laptop Friendly)"
	case 4:
		return "4 Threads"
	case 8:
		return "8 Threads"
	default:
		return "Auto (Smart Cap — Recommended)"
	}
}

var voiceWakeWindowOptions = []string{
	"4 seconds",
	"6 seconds (Default)",
	"10 seconds",
	"15 seconds",
}

func formatWakeWindowOption(sec int) string {
	switch sec {
	case 4:
		return "4 seconds"
	case 10:
		return "10 seconds"
	case 15:
		return "15 seconds"
	default:
		return "6 seconds (Default)"
	}
}

func parseWakeWindowOption(label string) int {
	var sec int
	if _, err := fmt.Sscanf(strings.TrimSpace(label), "%d", &sec); err == nil && sec >= 2 && sec <= 30 {
		return sec
	}
	return config.DefaultVoiceWakeWindowSec
}

func parseSTTThreadsOption(label string) int {
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(label), "%d", &n); err == nil && n >= 1 && n <= 16 {
		return n
	}
	return 0
}

// SetSTTGPUDeviceEnumerator overrides Vulkan GPU enumeration on SettingsView (used in headless unit tests).
func (v *SettingsView) SetSTTGPUDeviceEnumerator(fn func() ([]stt.GPUDevice, error)) {
	v.sttGPUEnum = fn
}

func formatActiveSTTProviderBadge(prov string) string {
	trimmed := strings.TrimSpace(prov)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "vulkan:") {
		return strings.TrimSpace(trimmed[len("vulkan:"):])
	}
	return trimmed
}

func (v *SettingsView) refreshSTTComputeDeviceList(forceRefresh bool) {
	if v.vsComputeDeviceSelect == nil {
		return
	}

	var devs []stt.GPUDevice
	enumFn := v.sttGPUEnum

	if forceRefresh && enumFn == nil {
		devs, _ = stt.RefreshGPUDevices()
	} else if enumFn != nil {
		if forceRefresh {
			// If using default enumerator, trigger a fresh probe
			_, _ = stt.RefreshGPUDevices()
		}
		devs, _ = enumFn()
	}

	const (
		optAuto = "Auto (Best Vulkan GPU / iGPU)"
		optIGPU = "Integrated iGPU Only (Save Gaming GPU)"
		optDGPU = "Discrete GPU Only (Fastest)"
		optCPU  = "CPU Only"
	)

	opts := []string{optAuto, optIGPU, optDGPU}
	devMap := map[string]string{
		optAuto: stt.ComputeDeviceAuto,
		optIGPU: stt.ComputeDeviceIGPU,
		optDGPU: stt.ComputeDeviceDGPU,
		optCPU:  stt.ComputeDeviceCPU,
	}

	for _, d := range devs {
		lbl := d.UILabel()
		val := d.ConfigValue()
		if _, exists := devMap[lbl]; !exists {
			opts = append(opts, lbl)
			devMap[lbl] = val
		}
	}
	opts = append(opts, optCPU)

	cfg := v.currentConfig()
	wantVal := stt.ComputeDeviceAuto
	if cfg != nil {
		wantVal = config.NormalizeVoiceSubtitleComputeDevice(cfg.VoiceSubtitles.ComputeDevice)
	}

	selectedLabel := optAuto
	matched := false
	for _, lbl := range opts {
		if strings.EqualFold(devMap[lbl], wantVal) {
			selectedLabel = lbl
			matched = true
			break
		}
	}
	if !matched && strings.HasPrefix(strings.ToLower(wantVal), "vulkan:") {
		// Preserve saved specific GPU name even if temporarily disconnected
		customLbl := strings.TrimSpace(wantVal[len("vulkan:"):]) + " (Saved GPU)"
		opts = slices.Insert(opts, len(opts)-1, customLbl)
		devMap[customLbl] = wantVal
		selectedLabel = customLbl
	}

	v.vsComputeDeviceMap = devMap

	prevInit := v.initializing
	v.initializing = true
	v.vsComputeDeviceSelect.Options = opts
	v.vsComputeDeviceSelect.SetSelected(selectedLabel)
	v.vsComputeDeviceSelect.Refresh()
	v.initializing = prevInit
}

var sttModelUpdateCheckFn = stt.CheckSTTModelUpdate

func (v *SettingsView) effectiveSTTModelDir() string {
	dir := v.sttModelDir
	if strings.TrimSpace(dir) != "" {
		return dir
	}
	if v.session != nil {
		return v.session.STTModelDir()
	}
	if testguard.Active() {
		return ""
	}
	return stt.DefaultSTTModelDir()
}

// SyncSTTStatus updates the live VAD/Whisper status label on the Voice Subtitles tab.
func (v *SettingsView) SyncSTTStatus(speaking bool, transcribing bool, errText string) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Post(func() {
		if v.closed.Load() || v.vsSTTStatusLabel == nil {
			return
		}
		if strings.TrimSpace(errText) != "" {
			setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotRed, strings.TrimSpace(errText))
			return
		}
		paused := v.session != nil && v.session.IsVoiceSubtitlesPaused()
		obsMuted := v.session != nil && v.session.IsOBSSubtitlesMuted()
		switch {
		case transcribing:
			if paused {
				setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotAmber, "Transcribing • CC Paused")
				return
			}
			setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotAmber, "Transcribing & translating...")
		case speaking:
			if paused {
				setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotAmber, "Voice Cmd Listening • CC Paused")
				return
			}
			setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotGreen, "Speaking detected...")
		default:
			cfg := v.currentConfig()
			if cfg != nil && !cfg.EffectiveVoiceDetectionEnabled() {
				setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotSlate, "Voice Detection Disabled")
				return
			}
			if paused {
				if obsMuted {
					setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotAmber, "Subtitles Paused (OBS Muted)")
				} else {
					setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotAmber, "Subtitles Paused (Bot)")
				}
				return
			}
			fam := config.DefaultVoiceSubtitleModel
			if cfg != nil {
				fam = config.NormalizeVoiceSubtitleModel(cfg.VoiceSubtitles.ModelFamily)
			}
			if stt.IsModelInstalled(v.effectiveSTTModelDir(), fam) {
				status := "Ready"
				if v.session != nil {
					if prov := formatActiveSTTProviderBadge(v.session.ActiveSTTProvider()); prov != "" {
						status += " • " + prov
					}
					if ms := v.session.LastSTTDecodeMs(); ms > 0 {
						status += fmt.Sprintf(" • %d ms", ms)
					}
				}
				setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotGreen, status)
			} else {
				setStatusIndicator(v.vsSTTStatusDot, v.vsSTTStatusLabel, resStatusDotSlate, "Model Not Installed")
			}
		}
	})
}

// SyncVoiceSubtitlePreview renders the latest stacked multi-language subtitle event in the live preview panel.
func (v *SettingsView) SyncVoiceSubtitlePreview(ev ws.SubtitleEvent) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Post(func() {
		if v.closed.Load() || v.vsLivePreviewLabel == nil {
			return
		}
		if ev.Kind == "clear" {
			v.vsLivePreviewLabel.SetText("Cleared active subtitle card.")
			v.vsLivePreviewLabel.Show()
			if v.vsLivePreviewRows != nil {
				v.vsLivePreviewRows.Objects = nil
				v.vsLivePreviewRows.Hide()
				v.vsLivePreviewRows.Refresh()
			}
			return
		}
		if len(ev.Lines) == 0 {
			return
		}
		var b strings.Builder
		for i, ln := range ev.Lines {
			if i > 0 {
				b.WriteByte('\n')
			}
			tag := ""
			if ln.IsOriginal {
				tag = " (Spoken)"
			}
			if ev.IsPartial {
				tag += " (Live…)"
			}
			if ev.IsPartial && strings.TrimSpace(ln.ConfirmedText) != "" {
				if strings.TrimSpace(ln.ProvisionalText) != "" {
					fmt.Fprintf(&b, "[%s]%s  %s[Live: %s…]", ln.Label, tag, ln.ConfirmedText, strings.TrimSpace(ln.ProvisionalText))
				} else {
					fmt.Fprintf(&b, "[%s]%s  %s", ln.Label, tag, ln.ConfirmedText)
				}
			} else {
				fmt.Fprintf(&b, "[%s]%s  %s", ln.Label, tag, ln.Text)
			}
		}
		v.vsLivePreviewLabel.SetText(b.String())

		if v.vsLivePreviewRows != nil {
			align := "center"
			if cfg := v.currentConfig(); cfg != nil && strings.EqualFold(strings.TrimSpace(cfg.VoiceSubtitles.OverlayAlign), "left") {
				align = "left"
			}
			var rows []fyne.CanvasObject
			for _, ln := range ev.Lines {
				tone := badgeSlate
				txtColor := colorSlateMuted
				var txtStyle fyne.TextStyle
				if ln.IsOriginal {
					tone = badgeSky
					txtColor = colorChromeWhite
					txtStyle = fyne.TextStyle{Bold: true}
				}
				pill := NewBadgePill(ln.Label, tone)
				txt := canvas.NewText(ln.Text, txtColor)
				txt.TextSize = 13
				txt.TextStyle = txtStyle

				row := container.NewHBox(pill, container.NewCenter(txt))
				rows = append(rows, row)
			}
			col := container.NewVBox(rows...)
			var alignedCol fyne.CanvasObject = col
			if align == "center" {
				alignedCol = container.NewCenter(col)
			}
			v.vsLivePreviewRows.Objects = []fyne.CanvasObject{alignedCol}
			v.vsLivePreviewRows.Show()
			v.vsLivePreviewRows.Refresh()
			v.vsLivePreviewLabel.Hide()
		}
	})
}

// SyncVoiceTranscript updates the "Last Heard by Whisper" diagnostic label in Voice Detection settings.
func (v *SettingsView) SyncVoiceTranscript(ev bot.VoiceTranscriptEvent) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Post(func() {
		if v.closed.Load() || v.vdLastHeardLabel == nil {
			return
		}
		if strings.TrimSpace(ev.RawText) == "" {
			v.vdLastHeardLabel.SetText("—")
			return
		}
		summary := fmt.Sprintf("%q", ev.RawText)
		if strings.TrimSpace(ev.Note) != "" {
			summary += " — " + ev.Note
		}
		v.vdLastHeardLabel.SetText(summary)
	})
}

func (v *SettingsView) refreshVoiceSubtitleModelStatus() {
	if v.vsModelStatusLabel == nil || v.vsDownloadModelBtn == nil {
		return
	}
	cfg := v.currentConfig()
	fam := config.DefaultVoiceSubtitleModel
	if cfg != nil {
		fam = config.NormalizeVoiceSubtitleModel(cfg.VoiceSubtitles.ModelFamily)
	}

	conn, rc, info := v.connectedRemoteInfo()
	remoteSTT := rc.Enabled && rc.OffloadSTT && (strings.TrimSpace(rc.EndpointURL) != "" || conn)
	if remoteSTT {
		if v.vsModelOriginSlot != nil {
			v.vsModelOriginSlot.Objects = []fyne.CanvasObject{newOriginBadgePill(originRemote, "Remote")}
			v.vsModelOriginSlot.Refresh()
		}
		host := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rc.EndpointURL), "http://"), "https://")
		if host == "" {
			host = "remote server"
		}
		var statusTxt string
		var summaryTxt string
		switch {
		case !conn:
			summaryTxt = "Remote Whisper STT (Connecting...)"
			statusTxt = fmt.Sprintf("Remote STT active (%s) — waiting for server connection.", host)
			v.vsModelStatusLabel.TextStyle = fyne.TextStyle{}
		case !info.Capabilities.STT:
			summaryTxt = "Remote Whisper STT Unavailable"
			statusTxt = "Remote STT is unavailable on the connected worker."
			v.vsModelStatusLabel.TextStyle = fyne.TextStyle{Bold: true}
		default:
			sttID := firstNonEmpty(strings.TrimSpace(info.STTModel), remote.DefaultSTTModel)
			summaryTxt = stt.ModelLabelForID(sttID) + " — Managed by Remote Server"
			statusTxt = fmt.Sprintf("Remote STT active (%s): %s (managed by server).", host, stt.ModelLabelForID(sttID))
			v.vsModelStatusLabel.TextStyle = fyne.TextStyle{}
		}
		if rc.FallbackToLocal {
			spec, _ := stt.ModelSpecByID(fam)
			dir := v.effectiveSTTModelDir()
			if stt.IsGGMLModelInstalled(dir, fam) || stt.IsSherpaModelInstalled(dir, fam) {
				statusTxt += "\nOffline fallback: " + spec.DisplayName + " (installed locally)"
			} else {
				statusTxt += "\nOffline fallback: " + spec.DisplayName + " (not installed locally)"
			}
		}
		v.vsModelStatusLabel.SetText(statusTxt)
		v.vsModelStatusLabel.Refresh()
		if v.vsRemoteSummaryLbl != nil {
			v.vsRemoteSummaryLbl.SetText(summaryTxt)
		}
		if v.vsRemoteStatusLabel != nil {
			v.vsRemoteStatusLabel.SetText(statusTxt)
			v.vsRemoteStatusLabel.TextStyle = v.vsModelStatusLabel.TextStyle
			v.vsRemoteStatusLabel.Refresh()
		}
		if v.vsRemoteStatusBox != nil {
			v.vsRemoteStatusBox.Show()
			v.vsRemoteStatusBox.Refresh()
		}
		if v.vsLocalWhisperBox != nil {
			v.vsLocalWhisperBox.Hide()
			v.vsLocalWhisperBox.Refresh()
		}

		if v.vsModelSelect != nil {
			prevInit := v.initializing
			v.initializing = true
			var label string
			switch {
			case !conn:
				label = "Managed by Remote Server (connecting...)"
			case info.Capabilities.STT:
				sttID := firstNonEmpty(strings.TrimSpace(info.STTModel), remote.DefaultSTTModel)
				label = stt.ModelLabelForID(sttID) + " (Remote server)"
			default:
				label = "Remote STT unavailable on connected server"
			}
			v.vsModelSelect.Options = []string{label}
			v.vsModelSelect.SetSelected(label)
			v.vsModelSelect.Disable()
			v.vsModelSelect.Refresh()
			v.initializing = prevInit
		}
		v.vsDownloadModelBtn.SetText("Managed by Remote Server")
		v.vsDownloadModelBtn.Importance = widget.LowImportance
		v.vsDownloadModelBtn.Disable()
		v.vsDownloadModelBtn.Refresh()
		if v.vsComputeDeviceSelect != nil {
			prevInit := v.initializing
			v.initializing = true
			const lockTxt = "Managed by Remote Server"
			v.vsComputeDeviceSelect.Options = []string{lockTxt}
			v.vsComputeDeviceSelect.SetSelected(lockTxt)
			v.vsComputeDeviceSelect.Disable()
			v.vsComputeDeviceSelect.Refresh()
			v.initializing = prevInit
		}
		if v.vsComputeRefreshBtn != nil {
			v.vsComputeRefreshBtn.Disable()
		}
		v.refreshVoiceDetectionSummary()
		return
	}

	if v.vsModelOriginSlot != nil {
		v.vsModelOriginSlot.Objects = []fyne.CanvasObject{newOriginBadgePill(originLocal, "Local")}
		v.vsModelOriginSlot.Refresh()
	}
	if v.vsLocalOriginSlot != nil {
		v.vsLocalOriginSlot.Objects = []fyne.CanvasObject{newOriginBadgePill(originLocal, "Local")}
		v.vsLocalOriginSlot.Refresh()
	}
	if v.vsRemoteStatusBox != nil {
		v.vsRemoteStatusBox.Hide()
		v.vsRemoteStatusBox.Refresh()
	}
	if v.vsLocalWhisperBox != nil {
		v.vsLocalWhisperBox.Show()
		v.vsLocalWhisperBox.Refresh()
	}
	if v.vsModelSelect != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vsModelSelect.Options = stt.ModelDisplayLabels()
		v.vsModelSelect.SetSelected(stt.ModelLabelForID(fam))
		v.vsModelSelect.Enable()
		v.vsModelSelect.Refresh()
		v.initializing = prevInit
	}
	if v.vsComputeRefreshBtn != nil {
		v.vsComputeRefreshBtn.Enable()
	}

	spec, _ := stt.ModelSpecByID(fam)
	dir := v.effectiveSTTModelDir()
	ggmlInstalled := stt.IsGGMLModelInstalled(dir, fam)
	legacyInstalled := stt.IsSherpaModelInstalled(dir, fam)

	switch {
	case ggmlInstalled:
		v.vsModelStatusLabel.TextStyle = fyne.TextStyle{}
		v.vsModelStatusLabel.SetText(spec.DisplayName + " + Silero VAD installed (Vulkan GPU / iGPU / CPU ready, SHA-256 verified).")
		v.vsDownloadModelBtn.SetText("GPU Model Installed")
		v.vsDownloadModelBtn.Importance = widget.LowImportance
		v.vsDownloadModelBtn.Disable()
		if checkFn := sttModelUpdateCheckFn; checkFn != nil {
			checkDir, checkFam, checkSpec := dir, fam, spec
			v.ensureTasks().RunLatest("stt_model_update_check", func(parentCtx context.Context) UIEvent {
				ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
				defer cancel()
				updateAvail, _, _ := checkFn(ctx, checkDir, checkFam)
				if !updateAvail {
					return nil
				}
				return uiPostEvent{fn: func() {
					if v.closed.Load() {
						return
					}
					curCfg := v.currentConfig()
					if curCfg == nil || config.NormalizeVoiceSubtitleModel(curCfg.VoiceSubtitles.ModelFamily) != checkFam {
						return
					}
					if curCfg.Remote.Enabled && curCfg.Remote.OffloadSTT {
						return
					}
					if v.vsModelStatusLabel == nil || v.vsDownloadModelBtn == nil {
						return
					}
					v.vsModelStatusLabel.TextStyle = fyne.TextStyle{Bold: true}
					v.vsModelStatusLabel.SetText(fmt.Sprintf("MODEL UPDATE AVAILABLE: A newer SHA-256 verified version of %s is available.\nClick 'Update GPU / iGPU Model (~%d MB)' on the right to update.", checkSpec.DisplayName, checkSpec.ApproxSizeMB))
					v.vsDownloadModelBtn.SetText(fmt.Sprintf("Update GPU / iGPU Model (~%d MB)", checkSpec.ApproxSizeMB))
					v.vsDownloadModelBtn.Importance = widget.HighImportance
					v.vsDownloadModelBtn.Enable()
					v.vsModelStatusLabel.Refresh()
					v.vsDownloadModelBtn.Refresh()
				}}
			})
		}
	case legacyInstalled:
		v.vsModelStatusLabel.TextStyle = fyne.TextStyle{Bold: true}
		v.vsModelStatusLabel.SetText(fmt.Sprintf("Warning: GPU / iGPU LOCKED: Only legacy CPU-only weights are installed for %s.\nClick '↓ Upgrade to GPU / iGPU Model (~%d MB)' on the right to unlock GPU & iGPU selection!", spec.DisplayName, spec.ApproxSizeMB))
		v.vsDownloadModelBtn.SetText(fmt.Sprintf("↓ Upgrade to GPU / iGPU Model (~%d MB)", spec.ApproxSizeMB))
		v.vsDownloadModelBtn.Importance = widget.HighImportance
		v.vsDownloadModelBtn.Enable()
	default:
		v.vsModelStatusLabel.TextStyle = fyne.TextStyle{Bold: true}
		v.vsModelStatusLabel.SetText(fmt.Sprintf("Warning: MODEL NOT INSTALLED: GPU / iGPU selection is locked until %s is downloaded.\nClick '↓ Download GPU / iGPU Model (~%d MB)' on the right to install!", spec.DisplayName, spec.ApproxSizeMB))
		v.vsDownloadModelBtn.SetText(fmt.Sprintf("↓ Download GPU / iGPU Model (~%d MB)", spec.ApproxSizeMB))
		v.vsDownloadModelBtn.Importance = widget.HighImportance
		v.vsDownloadModelBtn.Enable()
	}
	v.vsModelStatusLabel.Refresh()
	v.vsDownloadModelBtn.Refresh()
	v.syncComputeDeviceLockState(ggmlInstalled, legacyInstalled, spec)
	v.refreshVoiceDetectionSummary()
}

func (v *SettingsView) refreshVoiceDetectionSummary() {
	if v.vdConsumersLabel == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	vdOn := cfg.EffectiveVoiceDetectionEnabled()
	subStatus := "Off"
	if cfg.EffectiveVoiceSubtitlesEnabled() {
		subStatus = "On"
	} else if cfg.VoiceSubtitles.Enabled && !vdOn {
		subStatus = "Paused (Voice Detection Off)"
	}

	activeCmds := 0
	for _, vc := range cfg.Bot.VoiceCommands {
		if vc.Enabled && strings.TrimSpace(vc.Phrase) != "" && strings.TrimSpace(vc.ActionID) != "" {
			activeCmds++
		}
	}
	botSummary := fmt.Sprintf("%d configured", activeCmds)
	switch {
	case activeCmds > 0 && !cfg.Bot.Enabled:
		botSummary = fmt.Sprintf("%d configured (Bot Engine Off)", activeCmds)
	case activeCmds > 0 && !vdOn:
		botSummary = fmt.Sprintf("%d paused (Voice Detection Off)", activeCmds)
	case activeCmds > 0:
		botSummary = fmt.Sprintf("%d active", activeCmds)
	}

	v.vdConsumersLabel.SetText(fmt.Sprintf("Active Voice Consumers: Voice Subtitles (%s) • Bot Voice Commands (%s)", subStatus, botSummary))
}

func (v *SettingsView) syncComputeDeviceLockState(ggmlInstalled, legacyInstalled bool, spec stt.ModelSpec) {
	if v.vsComputeDeviceSelect == nil {
		return
	}
	if ggmlInstalled {
		v.vsComputeDeviceSelect.Enable()
		v.refreshSTTComputeDeviceList(false)
		return
	}

	lockedMsg := fmt.Sprintf("CPU Only — Click '↓ Download GPU / iGPU Model (~%d MB)' Above to Unlock GPU / iGPU", spec.ApproxSizeMB)
	if legacyInstalled {
		lockedMsg = fmt.Sprintf("CPU Only — Click '↓ Upgrade to GPU / iGPU Model (~%d MB)' Above to Unlock GPU / iGPU", spec.ApproxSizeMB)
	}

	prevInit := v.initializing
	v.initializing = true
	v.vsComputeDeviceSelect.Options = []string{lockedMsg}
	v.vsComputeDeviceSelect.SetSelected(lockedMsg)
	v.vsComputeDeviceSelect.Disable()
	v.vsComputeDeviceSelect.Refresh()
	v.initializing = prevInit
}

func (v *SettingsView) syncVoiceSubtitlesControlsFromConfig() {
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	v.refreshVoiceSubtitleModelStatus()
	if v.vsThreadsSelect != nil {
		v.vsThreadsSelect.SetSelected(formatSTTThreadsOption(vs.NumThreads))
	}
	if v.vsSilenceSelect != nil {
		v.vsSilenceSelect.SetSelected(formatSilenceOption(vs.MinSilenceMs))
	}
	if v.vdWakeWordEntry != nil && v.vdWakeWordEntry.Text != cfg.VoiceDetection.WakeWord {
		prevInit := v.initializing
		v.initializing = true
		v.vdWakeWordEntry.SetText(cfg.VoiceDetection.WakeWord)
		v.initializing = prevInit
	}
	if v.vsVocabTermsEntry != nil {
		wantTerms := strings.Join(vs.VocabularyTerms, ", ")
		if v.vsVocabTermsEntry.Text != wantTerms {
			prevInit := v.initializing
			v.initializing = true
			v.vsVocabTermsEntry.SetText(wantTerms)
			v.initializing = prevInit
		}
	}
	if v.vsAutoSeedChattersCheck != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vsAutoSeedChattersCheck.SetChecked(vs.EffectiveAutoSeedChatters())
		v.initializing = prevInit
	}
	if v.vsAutoSeedVoiceCmdsCheck != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vsAutoSeedVoiceCmdsCheck.SetChecked(vs.EffectiveAutoSeedVoiceCommands())
		v.initializing = prevInit
	}
	if v.vsRollingContextCheck != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vsRollingContextCheck.SetChecked(vs.RollingPromptContext)
		v.initializing = prevInit
	}
	if v.vsRefreshAliasList != nil {
		v.vsRefreshAliasList()
	}
	if v.vsRefreshPromptPreview != nil {
		v.vsRefreshPromptPreview()
	}
	if v.vdWakeWindowSelect != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vdWakeWindowSelect.SetSelected(formatWakeWindowOption(cfg.VoiceDetection.EffectiveWakeWindowSec()))
		v.initializing = prevInit
	}
	if v.vdWakeSoundCheck != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vdWakeSoundCheck.SetChecked(cfg.VoiceDetection.EffectiveWakeSoundEnabled())
		v.initializing = prevInit
	}
	if v.vdResponseVoiceLabel != nil {
		v.vdResponseVoiceLabel.SetText(formatVoiceResponseSummary(cfg.VoiceDetection.ResponseVoiceID, cfg.VoiceDetection.ResponseSpeed, cfg.VoiceDetection.ResponsePitch))
	}
	v.syncVoiceResponseOutputSelect()
	if v.vsOverlayPosSelect != nil {
		if vs.OverlayPosition == "top" {
			v.vsOverlayPosSelect.SetSelected("Top")
		} else {
			v.vsOverlayPosSelect.SetSelected("Bottom")
		}
	}
	if v.vsOverlayAlignSelect != nil {
		if vs.OverlayAlign == "left" {
			v.vsOverlayAlignSelect.SetSelected("Left")
		} else {
			v.vsOverlayAlignSelect.SetSelected("Center")
		}
	}
	if v.vsOverlayFadeSelect != nil {
		v.vsOverlayFadeSelect.SetSelected(formatSubtitleFadeOption(vs.OverlayFadeSeconds))
	}
	if v.vsOverlayScaleSelect != nil {
		v.vsOverlayScaleSelect.SetSelected(formatSubtitleScaleOption(vs.OverlayScale))
	}
	if v.vsOverlayMaxLinesSelect != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vsOverlayMaxLinesSelect.SetSelected(formatSubtitleMaxLinesOption(vs.OverlayMaxLines))
		v.initializing = prevInit
	}
	if v.vsPartialModeSelect != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vsPartialModeSelect.SetSelected(formatSubtitlePartialModeOption(vs.EffectivePartialMode()))
		v.initializing = prevInit
	}
	if v.vsOBSMuteSyncCheck != nil {
		prevInit := v.initializing
		v.initializing = true
		v.vsOBSMuteSyncCheck.SetChecked(cfg.EffectiveOBSMicMuteSyncEnabled())
		v.initializing = prevInit
	}
	obsInput := cfg.EffectiveOBSMicMuteSyncInput()
	if v.vsOBSMuteSourceEntry != nil && v.vsOBSMuteSourceEntry.Text != obsInput {
		prevInit := v.initializing
		v.initializing = true
		v.vsOBSMuteSourceEntry.SetText(obsInput)
		v.initializing = prevInit
	}
	v.refreshMicMuteControls()
	v.refreshOBSMuteSourceOptions(false)
	v.refreshOBSMuteSyncStatus()
	if v.vsRefreshSpokenList != nil {
		v.vsRefreshSpokenList()
	}
	if v.vsRefreshTargetList != nil {
		v.vsRefreshTargetList()
	}
	v.refreshVoiceSubtitleModelStatus()
}

func (v *SettingsView) buildVoiceDetectionCard() *SectionCard {
	v.updateConfig(func(c *config.Config) {
		config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
	})
	cfg := v.currentConfig()
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	makeRow := func(label string, ctrl fyne.CanvasObject) *fyne.Container {
		return container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(185, 36), widget.NewLabel(label)), nil, ctrl)
	}

	// --- Shared Offline Speech Recognition (Microphone, Silero VAD & Whisper) ---
	v.vsMicDeviceSelect = nil
	v.vsMicRefreshBtn = nil

	v.sttMicSourceLbl = widget.NewLabel("Default Microphone (Shared Microphone Input)")
	v.sttMicSourceLbl.Truncation = fyne.TextTruncateEllipsis
	sttChangeMicBtn := widget.NewButton("Change in Audio & Devices →", func() {
		v.openAudioDevicesTab(0)
	})
	sttChangeMicBtn.Importance = widget.LowImportance

	v.vsMicLevelBar = NewLevelMeter()

	v.vsSTTStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.vsSTTStatusLabel = widget.NewLabel("Idle")

	v.vsModelOriginSlot = container.NewHBox(newOriginBadgePill(originLocal, "Local"))
	v.vsLocalOriginSlot = container.NewHBox(newOriginBadgePill(originLocal, "Local"))
	v.vsRemoteSummaryLbl = widget.NewLabelWithStyle("Remote Whisper STT", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.vsRemoteSummaryLbl.Wrapping = fyne.TextWrapWord
	v.vsRemoteStatusLabel = widget.NewLabel("")
	v.vsRemoteStatusLabel.Wrapping = fyne.TextWrapWord
	v.vsModelSelect = widget.NewSelect(stt.ModelDisplayLabels(), func(selected string) {
		if v.initializing {
			return
		}
		if conn, rc, _ := v.connectedRemoteInfo(); conn && rc.Enabled && rc.OffloadSTT {
			return
		}
		fam := stt.ModelIDFromLabel(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.ModelFamily = fam
		})
		v.refreshVoiceSubtitleModelStatus()
		v.setStatus("Offline STT model set to " + stt.ModelLabelForID(fam))
	})
	v.vsModelSelect.SetSelected(stt.ModelLabelForID(vs.ModelFamily))

	v.vsModelStatusLabel = widget.NewLabel("")
	v.vsModelStatusLabel.Wrapping = fyne.TextWrapWord

	v.vsDownloadModelBtn = widget.NewButtonWithIcon("Download Model", theme.DownloadIcon(), func() {
		curCfg := v.currentConfig()
		fam := config.NormalizeVoiceSubtitleModel(curCfg.VoiceSubtitles.ModelFamily)
		spec, ok := stt.ModelSpecByID(fam)
		if !ok {
			return
		}
		targetDir := v.effectiveSTTModelDir()

		dlCtx, cancel := context.WithCancel(v.ensureTasks().Context())
		modal := NewModelDownloadModal(v.window, spec.DisplayName, spec.ApproxSizeMB, cancel)

		v.ensureTasks().RunLatest("stt_model_download", func(taskCtx context.Context) UIEvent {
			stopLink := context.AfterFunc(taskCtx, cancel)
			defer stopLink()
			defer cancel()
			err := stt.ForceDownloadModelWithContext(dlCtx, targetDir, spec.ID, func(cur, tot int64) {
				modal.UpdateProgress(cur, tot)
			})
			cancelled := modal.IsCancelling()
			modal.Dismiss()

			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				v.refreshVoiceSubtitleModelStatus()
				if cancelled {
					v.setStatus("Model download cancelled.")
					return
				}
				if err != nil {
					v.setStatus("Warning: STT model download failed: " + err.Error())
					if v.window != nil {
						dialog.ShowError(err, v.window)
					}
					return
				}
				if v.session != nil {
					v.session.ReloadSTTEngine()
				}
				v.SyncSTTStatus(false, false, "")
				v.setStatus("Downloaded and initialized " + spec.DisplayName + ".")
			}}
		})
	})

	v.vsComputeDeviceSelect = widget.NewSelect([]string{"Auto (Best Vulkan GPU / iGPU)"}, func(selected string) {
		if v.initializing {
			return
		}
		devVal, ok := v.vsComputeDeviceMap[selected]
		if !ok || devVal == "" {
			devVal = stt.ComputeDeviceAuto
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.ComputeDevice = devVal
			c.VoiceSubtitles.UseGPU = devVal != stt.ComputeDeviceCPU
		})
		v.SyncSTTStatus(false, false, "")
		v.setStatus("Whisper compute device set to " + selected)
	})

	v.vsComputeRefreshBtn = widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		cfg := v.currentConfig()
		fam := config.DefaultVoiceSubtitleModel
		if cfg != nil {
			fam = config.NormalizeVoiceSubtitleModel(cfg.VoiceSubtitles.ModelFamily)
		}
		if !stt.IsGGMLModelInstalled(v.effectiveSTTModelDir(), fam) {
			v.refreshVoiceSubtitleModelStatus()
			v.setStatus("Warning: Click '↓ Upgrade / Download GPU Model' right above Compute Device first to unlock GPU & iGPU selection.")
			return
		}
		v.refreshSTTComputeDeviceList(true)
		v.setStatus("Refreshed Vulkan GPU / iGPU adapter list.")
	})
	v.refreshSTTComputeDeviceList(false)

	v.vsThreadsSelect = widget.NewSelect(VoiceSubtitleThreadOptions, func(selected string) {
		if v.initializing {
			return
		}
		th := parseSTTThreadsOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.NumThreads = th
		})
		v.SyncSTTStatus(false, false, "")
		v.setStatus("Whisper CPU helper threads set to " + selected)
	})
	v.vsThreadsSelect.SetSelected(formatSTTThreadsOption(vs.NumThreads))

	v.vsSilenceSelect = widget.NewSelect(VoiceSubtitleSilenceOptions, func(selected string) {
		if v.initializing {
			return
		}
		ms := parseSilenceOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.MinSilenceMs = ms
		})
		v.setStatus(fmt.Sprintf("VAD phrase pause set to %d ms.", ms))
	})
	v.vsSilenceSelect.SetSelected(formatSilenceOption(vs.MinSilenceMs))

	v.vdWakeWordEntry = NewScrollPassEntry()
	v.vdWakeWordEntry.SetPlaceHolder("Optional (comma-separated, e.g. octothorpe, hey octo, (hey, ok) buddy)")
	v.vdWakeWordEntry.SetText(cfg.VoiceDetection.WakeWord)
	applyWakeWord := func(word string) {
		clean := strings.TrimSpace(word)
		v.updateConfig(func(c *config.Config) {
			c.VoiceDetection.WakeWord = clean
			config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
		})
		if v.vdWakeWordEntry != nil && v.vdWakeWordEntry.Text != clean {
			prevInit := v.initializing
			v.initializing = true
			v.vdWakeWordEntry.SetText(clean)
			v.initializing = prevInit
		}
		if clean == "" {
			v.setStatus("Voice command wake phrase cleared (listening directly).")
		} else {
			v.setStatus(fmt.Sprintf("Voice command wake phrase set to %q.", clean))
		}
		if v.vsRefreshPromptPreview != nil {
			v.vsRefreshPromptPreview()
		}
	}
	v.vdWakeWordEntry.OnSubmitted = applyWakeWord
	vdWakeApplyBtn := widget.NewButton("Apply", func() {
		applyWakeWord(v.vdWakeWordEntry.Text)
	})
	vdWakeClearBtn := widget.NewButton("Clear", func() {
		applyWakeWord("")
	})
	v.vdWakeInfoIcon = newHoverIconWithShower(theme.InfoIcon(), fyne.NewSize(16, 16), wakePhraseHoverTip(cfg.VoiceDetection.WakeWord), v.showTooltip, nil)
	v.vdWakeWordEntry.OnChanged = func(text string) {
		if v.vdWakeInfoIcon != nil {
			v.vdWakeInfoIcon.tooltip = wakePhraseHoverTip(text)
		}
	}

	v.vdWakeWindowSelect = widget.NewSelect(voiceWakeWindowOptions, func(selected string) {
		if v.initializing {
			return
		}
		sec := parseWakeWindowOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceDetection.WakeWindowSec = sec
			config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
		})
		v.setStatus(fmt.Sprintf("Wake phrase armed window set to %ds.", sec))
	})
	prevInit := v.initializing
	v.initializing = true
	v.vdWakeWindowSelect.SetSelected(formatWakeWindowOption(cfg.VoiceDetection.EffectiveWakeWindowSec()))
	v.initializing = prevInit

	v.initWakeBeepControls()

	v.vdResponseVoiceLabel = widget.NewLabel(formatVoiceResponseSummary(cfg.VoiceDetection.ResponseVoiceID, cfg.VoiceDetection.ResponseSpeed, cfg.VoiceDetection.ResponsePitch))
	v.vdResponseVoiceLabel.Truncation = fyne.TextTruncateEllipsis
	vdRespChooseBtn := widget.NewButton("Choose…", func() {
		curVD := v.currentConfig().VoiceDetection
		initVoice := strings.TrimSpace(curVD.ResponseVoiceID)
		initSpeed := curVD.ResponseSpeed
		if initSpeed <= 0 {
			initSpeed = 1.0
		}
		ShowVoiceSpeedPitchDialogOnOutput(v.window, v.session, curVD.ResponseOutputID, "Select Bot / Response Voice", initVoice, initSpeed, curVD.ResponsePitch, func(newVoiceID string, newSpeed, newPitch float32) {
			v.updateConfig(func(c *config.Config) {
				c.VoiceDetection.ResponseVoiceID = newVoiceID
				c.VoiceDetection.ResponseSpeed = newSpeed
				c.VoiceDetection.ResponsePitch = config.ClampPitchSemitones(newPitch)
				config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
			})
			if v.vdResponseVoiceLabel != nil {
				cur := v.currentConfig().VoiceDetection
				v.vdResponseVoiceLabel.SetText(formatVoiceResponseSummary(cur.ResponseVoiceID, cur.ResponseSpeed, cur.ResponsePitch))
			}
			v.setStatus("Bot / response voice set to " + formatVoiceResponseSummary(newVoiceID, newSpeed, newPitch))
		}, v.setStatus)
	})
	vdRespClearBtn := widget.NewButton("Default", func() {
		v.updateConfig(func(c *config.Config) {
			c.VoiceDetection.ResponseVoiceID = ""
			c.VoiceDetection.ResponseSpeed = 0
			c.VoiceDetection.ResponsePitch = 0
		})
		if v.vdResponseVoiceLabel != nil {
			v.vdResponseVoiceLabel.SetText(formatVoiceResponseSummary("", 0, 0))
		}
		v.setStatus("Bot / response voice reset to Global Default.")
	})

	var respOutLabels []string
	respOutLabels, v.vdRespOutLabelToID, v.vdRespOutIDToLabel = buildAudioOutputDisplayMap(*cfg, cfg.VoiceDetection.ResponseOutputID)
	v.vdResponseOutputSelect = widget.NewSelect(respOutLabels, func(selected string) {
		if v.initializing {
			return
		}
		outID := v.vdRespOutLabelToID[selected]
		v.updateConfig(func(c *config.Config) {
			c.VoiceDetection.ResponseOutputID = outID
			config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
		})
		v.setStatus("Bot / response output set to " + selected)
	})
	v.syncVoiceResponseOutputSelect()

	v.vdLastHeardLabel = widget.NewLabel("Waiting for speech...")
	v.vdLastHeardLabel.Wrapping = fyne.TextWrapWord
	if v.session != nil {
		if recent := v.session.RecentVoiceTranscripts(); len(recent) > 0 {
			last := recent[len(recent)-1]
			summary := fmt.Sprintf("%q", last.RawText)
			if strings.TrimSpace(last.Note) != "" {
				summary += " — " + last.Note
			}
			v.vdLastHeardLabel.SetText(summary)
		}
	}

	// Spoken Languages pulldown + Add button + configured list
	spokenOpts := SpokenLangSelectOptions()
	v.vsSpokenAddSelect = widget.NewSelect(spokenOpts, nil)
	if len(spokenOpts) > 0 {
		v.vsSpokenAddSelect.SetSelected(spokenOpts[0])
	}

	v.vsSpokenListBox = container.NewVBox()
	v.vsRefreshSpokenList = func() {
		if v.vsSpokenListBox == nil {
			return
		}
		cur := v.currentConfig().VoiceSubtitles
		config.NormalizeVoiceSubtitlesConfig(&cur)
		v.vsSpokenListBox.Objects = nil

		for _, code := range cur.SpokenLanguages {
			langCode := code
			badge := widget.NewLabelWithStyle("["+translate.LanguageBadge(langCode)+"]", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			nameLbl := widget.NewLabel(stt.SpokenLanguageName(langCode))
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				v.updateConfig(func(c *config.Config) {
					config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
					if len(c.VoiceSubtitles.SpokenLanguages) <= 1 {
						return
					}
					c.VoiceSubtitles.SpokenLanguages = slices.DeleteFunc(c.VoiceSubtitles.SpokenLanguages, func(s string) bool {
						return s == langCode
					})
				})
				if v.vsRefreshSpokenList != nil {
					v.vsRefreshSpokenList()
				}
				v.setStatus("Removed spoken language: " + stt.SpokenLanguageName(langCode))
			})
			if len(cur.SpokenLanguages) <= 1 {
				rmBtn.Disable()
			}
			row := container.NewBorder(nil, nil, badge, rmBtn, nameLbl)
			v.vsSpokenListBox.Add(row)
		}
		v.vsSpokenListBox.Refresh()
	}

	v.vsAddSpokenBtn = widget.NewButtonWithIcon("Add", theme.ContentAddIcon(), func() {
		code := ParseSpokenLangOption(v.vsSpokenAddSelect.Selected)
		if code == "" {
			return
		}
		already := false
		v.updateConfig(func(c *config.Config) {
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
			if slices.Contains(c.VoiceSubtitles.SpokenLanguages, code) {
				already = true
				return
			}
			c.VoiceSubtitles.SpokenLanguages = append(c.VoiceSubtitles.SpokenLanguages, code)
		})
		if already {
			v.setStatus(stt.SpokenLanguageName(code) + " is already in your Spoken Languages list.")
			return
		}
		if v.vsRefreshSpokenList != nil {
			v.vsRefreshSpokenList()
		}
		v.setStatus("Added spoken language: " + stt.SpokenLanguageName(code))
	})
	v.vsAddSpokenBtn.Importance = widget.HighImportance
	v.vsRefreshSpokenList()

	spokenDesc := widget.NewLabel("Languages you may speak on stream: 1 language locks Whisper to it; 2+ enables per-phrase auto-detection.")
	spokenDesc.Wrapping = fyne.TextWrapWord

	v.vdConsumersLabel = widget.NewLabel("")
	v.vdConsumersLabel.Wrapping = fyne.TextWrapWord

	remoteSettingsBtn := widget.NewButtonWithIcon("Remote Settings", theme.SettingsIcon(), func() {
		v.OpenRemoteProcessingTab()
	})
	remoteSettingsBtn.Importance = widget.LowImportance
	v.vsRemoteStatusBox = container.NewVBox(NewRowCard(container.NewVBox(
		container.NewBorder(nil, nil, v.vsModelOriginSlot, remoteSettingsBtn, v.vsRemoteSummaryLbl),
		container.NewThemeOverride(v.vsRemoteStatusLabel, sharedSubtleTextTheme),
	)))
	v.vsRemoteStatusBox.Hide()

	v.vsLocalWhisperBox = container.NewVBox(
		makeRow("Whisper Model:", container.NewBorder(nil, nil, v.vsLocalOriginSlot, nil, v.vsModelSelect)),
		container.NewBorder(nil, nil, nil, v.vsDownloadModelBtn, v.vsModelStatusLabel),
		makeRow("Compute Device:", container.NewBorder(nil, nil, nil, v.vsComputeRefreshBtn, v.vsComputeDeviceSelect)),
		makeRow("CPU Helper Threads:", v.vsThreadsSelect),
	)

	sttCard := NewSectionCard(
		"Whisper Speech Recognition Engine",
		"100% local speech-to-text shared by Subtitles and Bot Voice Commands (Vulkan GPU / iGPU / CPU)",
		container.NewVBox(
			NewSubsectionHeader("Microphone Signal & Engine"),
			makeRow("Shared Microphone:", container.NewBorder(nil, nil, nil, sttChangeMicBtn, container.NewThemeOverride(v.sttMicSourceLbl, sharedMutedTextTheme))),
			makeRow("Live Signal & Engine:", container.NewBorder(nil, nil, nil, newStatusIndicatorRow(v.vsSTTStatusDot, v.vsSTTStatusLabel), v.vsMicLevelBar)),
			NewSubsectionHeader("Whisper Model & Performance"),
			v.vsRemoteStatusBox,
			v.vsLocalWhisperBox,
			makeRow("Phrase End Pause:", v.vsSilenceSelect),
			widget.NewSeparator(),
			v.vdConsumersLabel,
		),
	)
	v.refreshVoiceSubtitleModelStatus()

	v.wakeBeepSummaryLbl = widget.NewLabel("On")
	v.wakeBeepSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	editWakeBeepBtn := widget.NewButton("Edit in Sounds & Alerts →", func() {
		v.openAudioDevicesTab(2)
	})
	editWakeBeepBtn.Importance = widget.LowImportance

	v.speechWakeCard = NewSectionCard(
		"Wake Phrase & Bot Voice Commands",
		"Hands-free activation phrase, response voice, and confirmation beep (active even when Subtitles overlay is off)",
		container.NewVBox(
			makeRow("Wake Phrase (Optional):", container.NewBorder(nil, nil, nil, container.NewHBox(v.vdWakeInfoIcon, vdWakeApplyBtn, vdWakeClearBtn), v.vdWakeWordEntry)),
			makeRow("Wake Armed Window:", v.vdWakeWindowSelect),
			makeRow("Bot / Response Voice:", container.NewBorder(nil, nil, nil, container.NewHBox(vdRespChooseBtn, vdRespClearBtn), v.vdResponseVoiceLabel)),
			makeRow("Bot / Response Output:", v.vdResponseOutputSelect),
			makeRow("Wake Beep:", container.NewBorder(nil, nil, nil, editWakeBeepBtn, container.NewThemeOverride(v.wakeBeepSummaryLbl, sharedMutedTextTheme))),
		),
	)

	v.speechLangCard = NewSectionCard(
		"Spoken Languages & Recent Transcript",
		"Languages Whisper listens for on your microphone plus latest live recognition preview",
		container.NewVBox(
			spokenDesc,
			makeRow("Add Spoken Language:", container.NewBorder(nil, nil, nil, v.vsAddSpokenBtn, v.vsSpokenAddSelect)),
			v.vsSpokenListBox,
			NewSubsectionHeader("Diagnostics"),
			makeRow("Last Heard by Whisper:", v.vdLastHeardLabel),
		),
	)

	v.refreshVoiceSubtitleModelStatus()
	v.refreshVoiceDetectionSummary()
	v.SyncSTTStatus(false, false, "")
	v.speechVocabCard = v.buildSpeechVocabularyCard()
	return sttCard
}

func parseVocabTermsInput(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	var out []string
	for _, p := range parts {
		if trimmed := strings.Join(strings.Fields(strings.TrimSpace(p)), " "); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (v *SettingsView) computePromptPreview() string {
	if v.session != nil {
		return v.session.PreviewSTTPrompt()
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return ""
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)
	var canon []string
	for _, a := range vs.VocabularyAliases {
		if c := strings.TrimSpace(a.Canonical); c != "" {
			canon = append(canon, c)
		}
	}
	var voice []string
	if vs.EffectiveAutoSeedVoiceCommands() {
		if wake := strings.TrimSpace(cfg.VoiceDetection.WakeWord); wake != "" {
			voice = append(voice, wake)
		}
		for _, vc := range cfg.Bot.VoiceCommands {
			if vc.Enabled && strings.TrimSpace(vc.Phrase) != "" {
				voice = append(voice, strings.TrimSpace(vc.Phrase))
			}
		}
	}
	p, _ := stt.BuildPrompt(stt.PromptBuildInput{
		CustomTerms:          vs.VocabularyTerms,
		CanonicalAliases:     canon,
		AutoSeedVoicePhrases: voice,
	})
	return p
}

func (v *SettingsView) buildSpeechVocabularyCard() *SectionCard {
	cfg := v.currentConfig()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	makeRow := func(label string, ctrl fyne.CanvasObject) *fyne.Container {
		return container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(185, 36), widget.NewLabel(label)), nil, ctrl)
	}

	v.vsPromptPreviewLabel = widget.NewLabel("")
	v.vsPromptPreviewLabel.Wrapping = fyne.TextWrapWord
	v.vsRefreshPromptPreview = func() {
		if v.vsPromptPreviewLabel == nil {
			return
		}
		prompt := v.computePromptPreview()
		if prompt == "" {
			v.vsPromptPreviewLabel.SetText(fmt.Sprintf("Active prompt (0/%d bytes): None — add vocabulary terms or enable auto-seeding above.", stt.MaxPromptBytes))
		} else {
			v.vsPromptPreviewLabel.SetText(fmt.Sprintf("Active prompt (%d/%d bytes): %s", len(prompt), stt.MaxPromptBytes, prompt))
		}
		v.vsPromptPreviewLabel.Refresh()
	}

	vocabDesc := widget.NewLabel("Hint Whisper toward channel names, usernames, acronyms, or game jargon (comma- or newline-separated). CamelCase terms (e.g. TownCrier, CrowdDJ) also automatically normalize spaced/hyphenated speech forms.")
	vocabDesc.Wrapping = fyne.TextWrapWord

	v.vsVocabTermsEntry = widget.NewMultiLineEntry()
	v.vsVocabTermsEntry.Wrapping = fyne.TextWrapWord
	v.vsVocabTermsEntry.SetMinRowsVisible(3)
	v.vsVocabTermsEntry.SetPlaceHolder("e.g. MrPoundsign, TownCrier, CrowdDJ, Proxmox, Bambuddy")
	v.vsVocabTermsEntry.SetText(strings.Join(vs.VocabularyTerms, ", "))

	applyVocabTerms := func(raw string) {
		terms := parseVocabTermsInput(raw)
		var normalized string
		var count int
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.VocabularyTerms = terms
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
			normalized = strings.Join(c.VoiceSubtitles.VocabularyTerms, ", ")
			count = len(c.VoiceSubtitles.VocabularyTerms)
		})
		if v.vsVocabTermsEntry != nil && v.vsVocabTermsEntry.Text != normalized {
			prevInit := v.initializing
			v.initializing = true
			v.vsVocabTermsEntry.SetText(normalized)
			v.initializing = prevInit
		}
		if v.vsRefreshPromptPreview != nil {
			v.vsRefreshPromptPreview()
		}
		if count == 0 {
			v.setStatus("Whisper custom vocabulary cleared.")
		} else {
			v.setStatus(fmt.Sprintf("Saved %d Whisper vocabulary term(s).", count))
		}
	}

	vocabApplyBtn := widget.NewButton("Apply", func() {
		applyVocabTerms(v.vsVocabTermsEntry.Text)
	})
	vocabApplyBtn.Importance = widget.HighImportance
	vocabClearBtn := widget.NewButton("Clear", func() {
		applyVocabTerms("")
	})

	v.vsAutoSeedChattersCheck = widget.NewCheck("Auto-include recent active chat usernames", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.SetAutoSeedChatters(checked)
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
		})
		if v.vsRefreshPromptPreview != nil {
			v.vsRefreshPromptPreview()
		}
		if checked {
			v.setStatus("Enabled auto-seeding active chatters into Whisper prompt.")
		} else {
			v.setStatus("Disabled auto-seeding active chatters into Whisper prompt.")
		}
	})
	v.vsAutoSeedVoiceCmdsCheck = widget.NewCheck("Auto-include wake phrases & bot voice commands", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.SetAutoSeedVoiceCommands(checked)
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
		})
		if v.vsRefreshPromptPreview != nil {
			v.vsRefreshPromptPreview()
		}
		if checked {
			v.setStatus("Enabled auto-seeding wake phrases & voice commands into Whisper prompt.")
		} else {
			v.setStatus("Disabled auto-seeding wake phrases & voice commands into Whisper prompt.")
		}
	})
	v.vsRollingContextCheck = widget.NewCheck("Carry rolling speech context across short pauses (opt-in)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.RollingPromptContext = checked
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
		})
		if v.vsRefreshPromptPreview != nil {
			v.vsRefreshPromptPreview()
		}
		if checked {
			v.setStatus("Enabled opt-in rolling speech context across short pauses.")
		} else {
			v.setStatus("Disabled rolling speech context (vocabulary prompt only).")
		}
	})

	prevInit := v.initializing
	v.initializing = true
	v.vsAutoSeedChattersCheck.SetChecked(vs.EffectiveAutoSeedChatters())
	v.vsAutoSeedVoiceCmdsCheck.SetChecked(vs.EffectiveAutoSeedVoiceCommands())
	v.vsRollingContextCheck.SetChecked(vs.RollingPromptContext)
	v.initializing = prevInit

	aliasDesc := widget.NewLabel("Explicit rules for phonetic mishearings that CamelCase splitting doesn't cover (e.g. town cryer → TownCrier), applied before subtitles, translation, and voice commands run.")
	aliasDesc.Wrapping = fyne.TextWrapWord

	v.vsAliasSpokenEntry = NewScrollPassEntry()
	v.vsAliasSpokenEntry.SetPlaceHolder("Heard as (e.g. town cryer)")
	v.vsAliasCanonicalEntry = NewScrollPassEntry()
	v.vsAliasCanonicalEntry.SetPlaceHolder("Correct to (e.g. TownCrier)")

	v.vsAliasListBox = container.NewVBox()
	v.vsRefreshAliasList = func() {
		if v.vsAliasListBox == nil {
			return
		}
		cur := v.currentConfig().VoiceSubtitles
		config.NormalizeVoiceSubtitlesConfig(&cur)
		v.vsAliasListBox.Objects = nil

		for _, entry := range cur.VocabularyAliases {
			spoken := entry.Spoken
			canon := entry.Canonical
			spokenLbl := widget.NewLabel(spoken)
			arrowLbl := widget.NewLabelWithStyle("→", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
			canonLbl := widget.NewLabelWithStyle(canon, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				v.updateConfig(func(c *config.Config) {
					config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
					c.VoiceSubtitles.VocabularyAliases = slices.DeleteFunc(c.VoiceSubtitles.VocabularyAliases, func(a config.STTVocabularyAlias) bool {
						return strings.EqualFold(a.Spoken, spoken)
					})
				})
				if v.vsRefreshAliasList != nil {
					v.vsRefreshAliasList()
				}
				if v.vsRefreshPromptPreview != nil {
					v.vsRefreshPromptPreview()
				}
				v.setStatus(fmt.Sprintf("Removed spelling correction %q.", spoken))
			})
			rmBtn.Importance = widget.LowImportance
			row := NewBorderRowCard(container.NewHBox(spokenLbl, arrowLbl), rmBtn, canonLbl)
			v.vsAliasListBox.Add(row)
		}
		v.vsAliasListBox.Refresh()
	}

	addAlias := func() {
		spoken := strings.Join(strings.Fields(strings.TrimSpace(v.vsAliasSpokenEntry.Text)), " ")
		canon := strings.Join(strings.Fields(strings.TrimSpace(v.vsAliasCanonicalEntry.Text)), " ")
		if spoken == "" || canon == "" {
			v.setStatus("Enter both a heard phrase and its canonical spelling correction.")
			return
		}
		v.updateConfig(func(c *config.Config) {
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
			updated := false
			for i := range c.VoiceSubtitles.VocabularyAliases {
				if strings.EqualFold(c.VoiceSubtitles.VocabularyAliases[i].Spoken, spoken) {
					c.VoiceSubtitles.VocabularyAliases[i].Canonical = canon
					updated = true
					break
				}
			}
			if !updated {
				c.VoiceSubtitles.VocabularyAliases = append(c.VoiceSubtitles.VocabularyAliases, config.STTVocabularyAlias{
					Spoken:    spoken,
					Canonical: canon,
				})
			}
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
		})
		v.vsAliasSpokenEntry.SetText("")
		v.vsAliasCanonicalEntry.SetText("")
		if v.vsRefreshAliasList != nil {
			v.vsRefreshAliasList()
		}
		if v.vsRefreshPromptPreview != nil {
			v.vsRefreshPromptPreview()
		}
		v.setStatus(fmt.Sprintf("Added spelling correction %q → %q.", spoken, canon))
	}
	v.vsAliasCanonicalEntry.OnSubmitted = func(string) { addAlias() }
	addAliasBtn := widget.NewButtonWithIcon("Add", theme.ContentAddIcon(), addAlias)
	addAliasBtn.Importance = widget.HighImportance

	v.vsRefreshAliasList()
	v.vsRefreshPromptPreview()

	return NewSectionCard(
		"Vocabulary & Spelling Accuracy",
		"Bias local and remote Whisper toward your channel's proper nouns, jargon, and deterministic spelling corrections",
		container.NewVBox(
			NewSubsectionHeader("Whisper Vocabulary Bias (initial_prompt)"),
			vocabDesc,
			makeRow("Custom Terms:", container.NewBorder(nil, nil, nil, container.NewVBox(vocabApplyBtn, vocabClearBtn), v.vsVocabTermsEntry)),
			v.vsAutoSeedChattersCheck,
			v.vsAutoSeedVoiceCmdsCheck,
			v.vsRollingContextCheck,
			NewRowCard(container.NewThemeOverride(v.vsPromptPreviewLabel, sharedSubtleTextTheme)),
			NewSubsectionHeader("Post-STT Spelling Corrections (Aliases)"),
			aliasDesc,
			container.NewBorder(nil, nil, nil, addAliasBtn, container.NewGridWithColumns(2, v.vsAliasSpokenEntry, v.vsAliasCanonicalEntry)),
			v.vsAliasListBox,
		),
	)
}

func (v *SettingsView) buildSpeechRecognitionTab() fyne.CanvasObject {
	if v.voiceDetectionCard == nil {
		v.voiceDetectionCard = v.buildVoiceDetectionCard()
	}
	if v.speechVocabCard == nil {
		v.speechVocabCard = v.buildSpeechVocabularyCard()
	}
	v.speechRecPanel = newPagedSectionPanel([]panelSection{
		{Label: "Whisper Engine", Target: container.NewVBox(v.buildRemoteModeBanner("stt"), v.voiceDetectionCard)},
		{Label: "Wake Phrase & Commands", Target: v.speechWakeCard},
		{Label: "Languages & Last Heard", Target: v.speechLangCard},
		{Label: "Vocabulary & Accuracy", Target: v.speechVocabCard},
	})
	v.syncVoiceSubtitlesPageVisibility()
	return v.speechRecPanel.Root()
}

func (v *SettingsView) buildVoiceSubtitlesTab() fyne.CanvasObject {
	cfg := v.currentConfig()
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	makeRow := func(label string, ctrl fyne.CanvasObject) *fyne.Container {
		return container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(185, 36), widget.NewLabel(label)), nil, ctrl)
	}

	// --- Card 2: Configured OBS Target Display Languages ---
	targetOpts := TranslationTargetLangOptions()
	v.vsTargetAddSelect = widget.NewSelect(targetOpts, nil)
	if len(targetOpts) > 0 {
		v.vsTargetAddSelect.SetSelected(targetOpts[0])
	}

	moveTargetLang := func(fromIdx, delta int) {
		v.updateConfig(func(c *config.Config) {
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
			list := c.VoiceSubtitles.TargetLanguages
			toIdx := fromIdx + delta
			if fromIdx < 0 || fromIdx >= len(list) || toIdx < 0 || toIdx >= len(list) {
				return
			}
			list[fromIdx], list[toIdx] = list[toIdx], list[fromIdx]
		})
		if v.vsRefreshTargetList != nil {
			v.vsRefreshTargetList()
		}
	}

	v.vsTargetListBox = container.NewVBox()
	v.vsRefreshTargetList = func() {
		if v.vsTargetListBox == nil {
			return
		}
		cur := v.currentConfig().VoiceSubtitles
		config.NormalizeVoiceSubtitlesConfig(&cur)
		v.vsTargetListBox.Objects = nil

		for i, code := range cur.TargetLanguages {
			rowIdx := i
			langCode := code

			upBtn := widget.NewButtonWithIcon("", theme.MoveUpIcon(), func() {
				moveTargetLang(rowIdx, -1)
			})
			upBtn.Importance = widget.LowImportance
			if rowIdx == 0 {
				upBtn.Disable()
			}
			downBtn := widget.NewButtonWithIcon("", theme.MoveDownIcon(), func() {
				moveTargetLang(rowIdx, 1)
			})
			downBtn.Importance = widget.LowImportance
			if rowIdx == len(cur.TargetLanguages)-1 {
				downBtn.Disable()
			}
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				v.updateConfig(func(c *config.Config) {
					config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
					if len(c.VoiceSubtitles.TargetLanguages) <= 1 {
						return
					}
					c.VoiceSubtitles.TargetLanguages = slices.DeleteFunc(c.VoiceSubtitles.TargetLanguages, func(s string) bool {
						return s == langCode
					})
				})
				if v.vsRefreshTargetList != nil {
					v.vsRefreshTargetList()
				}
				v.setStatus("Removed display language: " + translate.LanguageName(langCode))
			})
			rmBtn.Importance = widget.LowImportance
			if len(cur.TargetLanguages) <= 1 {
				rmBtn.Disable()
			}

			rankTxt := canvas.NewText(fmt.Sprintf("#%d", rowIdx+1), colorSlateMuted)
			rankTxt.TextSize = 12
			rankTxt.TextStyle = fyne.TextStyle{Bold: true}
			langBadge := NewBadgePill(translate.LanguageBadge(langCode), badgeSky)
			nameLbl := widget.NewLabelWithStyle(translate.LanguageName(langCode), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

			left := container.NewHBox(
				upBtn,
				downBtn,
				newPaddingBox(4, 0, 2, 0, container.NewCenter(rankTxt)),
				langBadge,
			)
			row := NewBorderRowCard(left, rmBtn, nameLbl)
			v.vsTargetListBox.Add(row)
		}
		v.vsTargetListBox.Refresh()

		if v.vsTargetAddSelect != nil {
			selCode := ParseTranslationTargetLangOption(v.vsTargetAddSelect.Selected)
			if selCode == "" || slices.Contains(cur.TargetLanguages, selCode) {
				for _, opt := range v.vsTargetAddSelect.Options {
					if optCode := ParseTranslationTargetLangOption(opt); optCode != "" && !slices.Contains(cur.TargetLanguages, optCode) {
						v.vsTargetAddSelect.SetSelected(opt)
						break
					}
				}
			}
		}
	}

	v.vsAddTargetBtn = widget.NewButtonWithIcon("Add Language", theme.ContentAddIcon(), func() {
		code := ParseTranslationTargetLangOption(v.vsTargetAddSelect.Selected)
		if code == "" {
			return
		}
		already := false
		v.updateConfig(func(c *config.Config) {
			config.NormalizeVoiceSubtitlesConfig(&c.VoiceSubtitles)
			if slices.Contains(c.VoiceSubtitles.TargetLanguages, code) {
				already = true
				return
			}
			c.VoiceSubtitles.TargetLanguages = append(c.VoiceSubtitles.TargetLanguages, code)
		})
		if already {
			v.setStatus(translate.LanguageName(code) + " is already in your OBS Display Languages list.")
			return
		}
		if v.vsRefreshTargetList != nil {
			v.vsRefreshTargetList()
		}
		v.setStatus("Added OBS display language: " + translate.LanguageName(code))
	})
	v.vsAddTargetBtn.Importance = widget.HighImportance
	v.vsRefreshTargetList()

	v.vsOpenTranslationTabBtn = widget.NewButtonWithIcon("Shared Translation Providers →", theme.SettingsIcon(), func() {
		if v.subTabs != nil && v.translationTabItem != nil {
			v.SyncPlatformTabVisibility()
			v.subTabs.Select(v.translationTabItem)
		}
	})
	v.vsOpenTranslationTabBtn.Importance = widget.LowImportance

	v.vsOpenVoiceDetectionBtn = widget.NewButtonWithIcon("Speech Recognition (Whisper STT) →", theme.SettingsIcon(), func() {
		v.openSpeechRecognitionTab(0)
	})
	v.vsOpenVoiceDetectionBtn.Importance = widget.LowImportance

	openMicSyncBtn := widget.NewButtonWithIcon("Mic Mute & OBS Sync →", theme.SettingsIcon(), func() {
		v.openAudioDevicesTab(0)
	})
	openMicSyncBtn.Importance = widget.LowImportance

	targetsCard := NewSectionCard(
		"OBS Display Languages (Configured Target List)",
		"Add, remove, and reorder the languages displayed simultaneously on stream",
		container.NewVBox(
			makeRow("Select Language:", container.NewBorder(nil, nil, nil, v.vsAddTargetBtn, v.vsTargetAddSelect)),
			v.vsTargetListBox,
			container.NewHBox(v.vsOpenTranslationTabBtn, v.vsOpenVoiceDetectionBtn),
			makeRow("Mic Mute & OBS Sync:", openMicSyncBtn),
		),
	)

	// --- Card 3: OBS Subtitle Overlay Layout & Live Preview ---
	broadcastSubtitleReload := func() {
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
	}

	v.vsOverlayPosSelect = widget.NewSelect([]string{"Bottom", "Top"}, func(selected string) {
		if v.initializing {
			return
		}
		pos := "bottom"
		if strings.EqualFold(strings.TrimSpace(selected), "Top") {
			pos = "top"
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.OverlayPosition = pos
		})
		broadcastSubtitleReload()
	})
	if vs.OverlayPosition == "top" {
		v.vsOverlayPosSelect.SetSelected("Top")
	} else {
		v.vsOverlayPosSelect.SetSelected("Bottom")
	}

	v.vsOverlayAlignSelect = widget.NewSelect([]string{"Center", "Left"}, func(selected string) {
		if v.initializing {
			return
		}
		align := "center"
		if strings.EqualFold(strings.TrimSpace(selected), "Left") {
			align = "left"
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.OverlayAlign = align
		})
		broadcastSubtitleReload()
	})
	if vs.OverlayAlign == "left" {
		v.vsOverlayAlignSelect.SetSelected("Left")
	} else {
		v.vsOverlayAlignSelect.SetSelected("Center")
	}

	v.vsOverlayFadeSelect = widget.NewSelect(VoiceSubtitleFadeOptions, func(selected string) {
		if v.initializing {
			return
		}
		sec := parseSubtitleFadeOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.OverlayFadeSeconds = sec
		})
		broadcastSubtitleReload()
	})
	v.vsOverlayFadeSelect.SetSelected(formatSubtitleFadeOption(vs.OverlayFadeSeconds))

	v.vsOverlayScaleSelect = widget.NewSelect(VoiceSubtitleScaleOptions, func(selected string) {
		if v.initializing {
			return
		}
		pct := parseSubtitleScaleOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.OverlayScale = pct
		})
		broadcastSubtitleReload()
	})
	v.vsOverlayScaleSelect.SetSelected(formatSubtitleScaleOption(vs.OverlayScale))

	v.vsOverlayMaxLinesSelect = widget.NewSelect(VoiceSubtitleMaxLinesOptions, func(selected string) {
		if v.initializing {
			return
		}
		lines := parseSubtitleMaxLinesOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.OverlayMaxLines = lines
		})
		if v.overlaySubtitlesEd != nil {
			v.overlaySubtitlesEd.RefreshFromConfig()
		}
		broadcastSubtitleReload()
		if lines < 0 {
			v.setStatus("Solo CC overlay line limit set to Unlimited.")
		} else {
			v.setStatus(fmt.Sprintf("Solo CC overlay max lines set to %d.", lines))
		}
	})
	prevInitMaxLines := v.initializing
	v.initializing = true
	v.vsOverlayMaxLinesSelect.SetSelected(formatSubtitleMaxLinesOption(vs.OverlayMaxLines))
	v.initializing = prevInitMaxLines

	v.vsPartialModeSelect = widget.NewSelect(VoiceSubtitlePartialModeOptions, func(selected string) {
		if v.initializing {
			return
		}
		mode := parseSubtitlePartialModeOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.SetPartialMode(mode)
		})
		if v.overlaySubtitlesEd != nil {
			v.overlaySubtitlesEd.RefreshFromConfig()
		}
		broadcastSubtitleReload()
		if mode == config.SubtitlePartialModeOff {
			v.setStatus("Provisional captions off (wait for full phrase).")
		} else {
			v.setStatus("Provisional captions: " + selected + ".")
		}
	})
	prevInitPartial := v.initializing
	v.initializing = true
	v.vsPartialModeSelect.SetSelected(formatSubtitlePartialModeOption(vs.EffectivePartialMode()))
	v.initializing = prevInitPartial

	openOBSOverlaysBtn := widget.NewButton("OBS Overlay URLs & Style →", func() {
		if v.subTabs != nil && v.obsTabItem != nil {
			v.SyncPlatformTabVisibility()
			v.selectOBSSection("Core Overlays")
		}
	})
	openOBSOverlaysBtn.Importance = widget.LowImportance

	v.vsClearSubtitleBtn = widget.NewButtonWithIcon("Clear Active Subtitle", theme.ContentClearIcon(), func() {
		if v.session != nil {
			v.session.ClearVoiceSubtitles()
		}
		v.setStatus("Cleared active OBS voice subtitle.")
	})
	v.vsClearSubtitleBtn.Importance = widget.LowImportance

	v.vsTestPhraseEntry = NewScrollPassEntry()
	v.vsTestPhraseEntry.SetPlaceHolder("Enter a spoken or mixed-language phrase to test multi-language OBS subtitles...")
	v.vsTestPhraseEntry.SetText("Hello everyone, welcome back to the stream!")

	v.vsLivePreviewLabel = widget.NewLabel("Speak into your microphone or click 'Test' to preview stacked multi-language subtitles.")
	v.vsLivePreviewLabel.Wrapping = fyne.TextWrapWord
	v.vsLivePreviewRows = container.NewVBox()
	v.vsLivePreviewRows.Hide()

	v.vsTestSubtitleBtn = widget.NewButtonWithIcon("Test", theme.MediaPlayIcon(), func() {
		phrase := strings.TrimSpace(v.vsTestPhraseEntry.GetText())
		if phrase == "" {
			phrase = "Hello everyone, welcome back to the stream!"
		}
		v.vsTestSubtitleBtn.Disable()
		v.vsLivePreviewRows.Hide()
		v.vsLivePreviewLabel.SetText("Translating across configured target languages...")
		v.vsLivePreviewLabel.Show()

		input := phrase
		sess := v.session
		cur := v.currentConfig().VoiceSubtitles
		cur.SpokenLanguages = slices.Clone(cur.SpokenLanguages)
		cur.TargetLanguages = slices.Clone(cur.TargetLanguages)
		config.NormalizeVoiceSubtitlesConfig(&cur)

		v.ensureTasks().RunLatest("subtitle_test_preview", func(parentCtx context.Context) UIEvent {
			ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
			defer cancel()

			detLang := stt.ResolveSpokenLang("", input, cur.SpokenLanguages)

			var (
				ev  ws.SubtitleEvent
				err error
			)
			if sess != nil {
				ev, err = sess.ProcessVoiceSubtitleText(ctx, input, detLang)
			} else {
				svc := translate.NewService()
				items, trErr := svc.TranslateMulti(ctx, input, detLang, cur.TargetLanguages, config.TranslationRoutingPriority, []translate.Options{
					{Provider: config.TranslationProviderMyMemory},
				})
				err = trErr
				ev = ws.SubtitleEvent{Kind: "subtitle", SourceLang: detLang, OriginalText: input}
				for _, it := range items {
					ev.Lines = append(ev.Lines, ws.SubtitleLine{
						Lang:       it.Lang,
						Label:      it.LanguageBadge,
						Text:       it.Text,
						IsOriginal: it.IsOriginal,
					})
				}
			}

			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				v.vsTestSubtitleBtn.Enable()
				if len(ev.Lines) > 0 {
					v.SyncVoiceSubtitlePreview(ev)
					v.setStatus("Sent multi-language test subtitle to preview & OBS overlay.")
					return
				}
				if err != nil {
					v.vsLivePreviewRows.Hide()
					v.vsLivePreviewLabel.SetText("Warning: Subtitle test error: " + err.Error())
					v.vsLivePreviewLabel.Show()
					v.setStatus("Warning: Subtitle test failed: " + err.Error())
				}
			}}
		})
	})

	v.vsTestSubtitleBtn.Importance = widget.HighImportance

	layoutGrid := container.NewGridWithColumns(2,
		NewFormRow(84, "Position:", v.vsOverlayPosSelect),
		newPaddingBox(20, 0, 0, 0, NewFormRow(54, "Align:", v.vsOverlayAlignSelect)),
		NewFormRow(84, "Auto-Fade:", v.vsOverlayFadeSelect),
		newPaddingBox(20, 0, 0, 0, NewFormRow(54, "Scale:", v.vsOverlayScaleSelect)),
		NewFormRow(84, "Provisional:", v.vsPartialModeSelect),
		newPaddingBox(20, 0, 0, 0, NewFormRow(54, "Lines:", v.vsOverlayMaxLinesSelect)),
	)

	stageBg := canvas.NewRectangle(colorInputWell)
	stageBg.CornerRadius = 6
	stageBg.StrokeColor = colorCardBorder
	stageBg.StrokeWidth = 1
	previewStage := container.NewStack(
		stageBg,
		newPaddingBox(12, 5, 12, 5, container.NewVBox(v.vsLivePreviewRows, v.vsLivePreviewLabel)),
	)

	overlayCard := NewSectionCard(
		"Subtitle Display & Live Preview",
		"Configure caption position, timing, and preview output (manage OBS URLs in OBS & Overlays)",
		container.NewVBox(
			NewSubsectionHeader("Caption Layout & Behavior"),
			layoutGrid,
			NewSubsectionHeader("Live Subtitle Test & Preview (Spoken Highlighted)"),
			NewFormRow(84, "Test Phrase:", container.NewBorder(nil, nil, nil, container.NewHBox(v.vsTestSubtitleBtn, v.vsClearSubtitleBtn), v.vsTestPhraseEntry)),
			previewStage,
		),
	)
	overlayCard.SetHeaderRight(openOBSOverlaysBtn)

	v.vsDisplayPage = container.NewVBox(targetsCard, overlayCard)
	if v.voiceDetectionCard == nil {
		v.voiceDetectionCard = v.buildVoiceDetectionCard()
	}
	v.syncVoiceSubtitlesPageVisibility()

	v.voiceSubtitlesPanel = newPagedSectionPanel([]panelSection{
		{Label: "Display & Preview", Target: v.vsDisplayPage},
	})
	return v.voiceSubtitlesPanel.Root()
}

func (v *SettingsView) buildOBSMicMuteCard() *SectionCard {
	cfg := v.currentConfig()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	applyOBSMuteSource := func(raw string) {
		clean := strings.TrimSpace(raw)
		v.updateConfig(func(c *config.Config) {
			c.Audio.OBSMicMuteSyncInput = clean
			c.VoiceSubtitles.OBSMuteSyncInput = ""
		})
		if v.vsOBSMuteSourceEntry != nil && v.vsOBSMuteSourceEntry.Text != clean {
			prevInit := v.initializing
			v.initializing = true
			v.vsOBSMuteSourceEntry.SetText(clean)
			v.initializing = prevInit
		}
		v.refreshOBSMuteSyncStatus()
		if clean == "" {
			v.setStatus("OBS mute sync source cleared.")
		} else {
			v.setStatus(fmt.Sprintf("OBS mute sync source set to %q.", clean))
		}
	}

	v.vsOBSMuteSyncCheck = widget.NewCheck("Mute TownCrier microphone when OBS audio source is muted", func(checked bool) {
		if v.initializing {
			return
		}
		srcText := ""
		if v.vsOBSMuteSourceEntry != nil {
			srcText = strings.TrimSpace(v.vsOBSMuteSourceEntry.Text)
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.OBSMicMuteSyncEnabled = checked
			if srcText != "" {
				c.Audio.OBSMicMuteSyncInput = srcText
			}
			c.VoiceSubtitles.OBSMuteSyncEnabled = false
			c.VoiceSubtitles.OBSMuteSyncInput = ""
		})
		v.refreshMicMuteControls()
		v.refreshOBSMuteSyncStatus()
		v.SyncSTTStatus(false, false, "")
		if checked {
			v.setStatus("OBS Mic Mute Sync enabled (TownCrier mic mutes while OBS source is muted).")
		} else {
			v.setStatus("OBS Mic Mute Sync disabled.")
		}
	})
	prevInitOBSSync := v.initializing
	v.initializing = true
	v.vsOBSMuteSyncCheck.SetChecked(cfg.EffectiveOBSMicMuteSyncEnabled())
	v.initializing = prevInitOBSSync

	v.vsOBSMuteSourceEntry = widget.NewSelectEntry(nil)
	v.vsOBSMuteSourceEntry.SetPlaceHolder("e.g. Mic/Aux (OBS Audio Input name)")
	prevInitSrc := v.initializing
	v.initializing = true
	v.vsOBSMuteSourceEntry.SetText(cfg.EffectiveOBSMicMuteSyncInput())
	v.initializing = prevInitSrc
	v.vsOBSMuteSourceEntry.OnSubmitted = applyOBSMuteSource
	v.vsOBSMuteSourceEntry.OnChanged = func(val string) {
		if v.initializing {
			return
		}
		isKnown := slices.Contains(v.vsOBSMuteSourceOpts, val)
		if isKnown {
			applyOBSMuteSource(val)
		}
	}

	v.vsOBSMuteApplyBtn = widget.NewButton("Apply", func() {
		applyOBSMuteSource(v.vsOBSMuteSourceEntry.Text)
	})
	v.vsOBSMuteRefreshBtn = widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		v.refreshOBSMuteSourceOptions(true)
	})
	v.vsOBSMuteRefreshBtn.Importance = widget.LowImportance

	v.vsOBSMuteStatusLabel = widget.NewLabel("")
	v.vsOBSMuteStatusLabel.Wrapping = fyne.TextWrapWord

	v.vsOBSConfigBtn = widget.NewButtonWithIcon("OBS Settings…", theme.SettingsIcon(), func() {
		v.showOBSConnectionDialog()
	})

	obsSyncDesc := widget.NewLabel("Automatically suppresses Mic Gate, Plugin Ducking (e.g. CrowdDJ), and Live Subtitles when the selected OBS source is muted, while still allowing Bot Voice Commands (keyword interaction). You can still manually unmute/mute TownCrier above for testing while keeping OBS muted.")
	obsSyncDesc.Wrapping = fyne.TextWrapWord

	obsMuteCard := NewSectionCard(
		"OBS Mic Mute Sync",
		"Mirror an OBS Studio audio input's mute state to suppress ducking and Live Subtitles while keeping keyword commands active",
		container.NewVBox(
			container.NewThemeOverride(obsSyncDesc, sharedMutedTextTheme),
			v.vsOBSMuteSyncCheck,
			NewFormRow(130, "OBS Audio Source:", container.NewBorder(nil, nil, nil, container.NewHBox(v.vsOBSMuteApplyBtn, v.vsOBSMuteRefreshBtn), v.vsOBSMuteSourceEntry)),
			NewFormRow(130, "OBS Sync Status:", container.NewBorder(nil, nil, nil, v.vsOBSConfigBtn, v.vsOBSMuteStatusLabel)),
		),
	)

	v.refreshOBSMuteSourceOptions(false)
	v.refreshOBSMuteSyncStatus()
	return obsMuteCard
}

func (v *SettingsView) syncVoiceSubtitlesPageVisibility() {
	if v.vsDisplayPage != nil {
		if v.voiceSubtitlesEnabled {
			v.vsDisplayPage.Show()
		} else {
			v.vsDisplayPage.Hide()
		}
	}
	for _, card := range []*SectionCard{v.voiceDetectionCard, v.speechWakeCard, v.speechLangCard, v.speechVocabCard} {
		if card == nil {
			continue
		}
		if v.voiceDetectionEnabled {
			card.Show()
		} else {
			card.Hide()
		}
	}
	if v.speechRecPanel != nil {
		v.speechRecPanel.SyncVisibility()
	}
	if v.voiceSubtitlesPanel != nil {
		v.voiceSubtitlesPanel.SyncVisibility()
	}
}

func isOBSAudioInputKind(kind string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	return strings.Contains(k, "wasapi") ||
		strings.Contains(k, "audio") ||
		strings.Contains(k, "pulse") ||
		strings.Contains(k, "coreaudio") ||
		strings.Contains(k, "alsa") ||
		strings.Contains(k, "jack")
}

func sortedOBSInputNames(inputs []obs.InputInfo, audioFirst bool) []string {
	if !audioFirst {
		out := make([]string, 0, len(inputs))
		for _, in := range inputs {
			out = append(out, in.Name)
		}
		sortStringsNaturalFold(out)
		return out
	}
	var audio, other []string
	for _, in := range inputs {
		if isOBSAudioInputKind(in.Kind) {
			audio = append(audio, in.Name)
		} else {
			other = append(other, in.Name)
		}
	}
	sortStringsNaturalFold(audio)
	sortStringsNaturalFold(other)
	return append(audio, other...)
}

func (v *SettingsView) refreshOBSMuteSourceOptions(forceRefresh bool) {
	if v.vsOBSMuteSourceEntry == nil || v.session == nil {
		return
	}
	client := v.session.OBSClient()
	if client == nil || !client.IsConnected() {
		return
	}
	if !forceRefresh {
		snap := client.DiscoverySnapshot()
		if len(snap.Inputs) > 0 {
			opts := sortedOBSInputNames(snap.Inputs, true)
			v.vsOBSMuteSourceOpts = opts
			v.vsOBSMuteSourceEntry.SetOptions(opts)
		}
		return
	}
	v.ensureTasks().RunLatest("vs_obs_inputs", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 4*time.Second)
		defer cancel()
		inputs, err := client.ListInputs(ctx, true)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.setStatus("Warning: Failed to list OBS inputs: " + err.Error())
				return
			}
			if v.vsOBSMuteSourceEntry != nil {
				opts := sortedOBSInputNames(inputs, true)
				v.vsOBSMuteSourceOpts = opts
				v.vsOBSMuteSourceEntry.SetOptions(opts)
			}
			v.setStatus(fmt.Sprintf("Loaded %d OBS input(s).", len(inputs)))
		}}
	})
}

func (v *SettingsView) refreshOBSMuteSyncStatus() {
	if v.vsOBSMuteStatusLabel == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	enabled := cfg.EffectiveOBSMicMuteSyncEnabled()
	input := cfg.EffectiveOBSMicMuteSyncInput()

	switch {
	case !enabled:
		v.vsOBSMuteStatusLabel.SetText("Disabled — TownCrier microphone follows manual mute only.")
	case input == "":
		v.vsOBSMuteStatusLabel.SetText("Warning: Enabled — enter or select an OBS Audio Source above.")
	case v.session == nil || v.session.OBSClient() == nil || !v.session.OBSClient().IsConnected():
		v.vsOBSMuteStatusLabel.SetText("OBS disconnected — defaulting to open mic (unless manually muted).")
	case v.session.IsMicMuted() && v.session.IsOBSMicMuted():
		v.vsOBSMuteStatusLabel.SetText(fmt.Sprintf("TownCrier mic muted — following OBS %q", input))
	case !v.session.IsMicMuted() && v.session.IsOBSMicMuted():
		v.vsOBSMuteStatusLabel.SetText(fmt.Sprintf("Manual unmute override active (OBS %q is muted)", input))
	case v.session.IsMicMuted() && !v.session.IsOBSMicMuted():
		v.vsOBSMuteStatusLabel.SetText(fmt.Sprintf("Manual mute active (OBS %q is unmuted)", input))
	default:
		v.vsOBSMuteStatusLabel.SetText(fmt.Sprintf("Following OBS %q (unmuted)", input))
	}
}

func (v *SettingsView) showOBSConnectionDialog() {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	enabledChk := widget.NewCheck("Enable OBS Studio WebSocket v5 Integration", nil)
	enabledChk.SetChecked(cfg.Bot.OBS.Enabled)

	autoReconnChk := widget.NewCheck("Auto-Connect & Reconnect Automatically", nil)
	autoReconnChk.SetChecked(cfg.Bot.OBS.AutoReconnect)

	hostEntry := NewScrollPassEntry()
	hostEntry.SetPlaceHolder(config.DefaultOBSHost)
	host := strings.TrimSpace(cfg.Bot.OBS.Host)
	if host == "" {
		host = config.DefaultOBSHost
	}
	hostEntry.SetText(host)

	portEntry := NewScrollPassEntry()
	portEntry.SetPlaceHolder(strconv.Itoa(config.DefaultOBSPort))
	port := cfg.Bot.OBS.Port
	if port <= 0 {
		port = config.DefaultOBSPort
	}
	portEntry.SetText(strconv.Itoa(port))

	pwEntry := widget.NewPasswordEntry()
	pwEntry.SetPlaceHolder("Stored encrypted in OS Keyring (never config.json)")
	if v.session != nil && v.session.Secrets() != nil {
		if pw, err := v.session.Secrets().Get(config.SecretOBSPassword); err == nil {
			pwEntry.SetText(pw)
		}
	}

	statusLbl := widget.NewLabel("OBS Disconnected")
	statusLbl.Wrapping = fyne.TextWrapWord
	if v.session != nil && v.session.OBSClient() != nil {
		st := v.session.OBSClient().Status()
		switch st.State {
		case obs.StateConnected:
			statusLbl.SetText(fmt.Sprintf("OBS Connected (%s)", st.Address))
		case obs.StateConnecting:
			statusLbl.SetText(fmt.Sprintf("OBS Connecting (%s)...", st.Address))
		case obs.StateError:
			statusLbl.SetText("OBS Error: " + st.LastError)
		}
	}

	body := container.NewVBox(
		statusLbl,
		enabledChk,
		autoReconnChk,
		widget.NewForm(
			widget.NewFormItem("OBS Host", hostEntry),
			widget.NewFormItem("OBS Port", portEntry),
			widget.NewFormItem("WebSocket Password", pwEntry),
		),
	)

	dialog.ShowCustomConfirm("OBS Studio WebSocket v5 Settings", "Save", "Cancel", body, func(ok bool) {
		if !ok {
			return
		}
		nextHost := strings.TrimSpace(hostEntry.Text)
		if nextHost == "" {
			nextHost = config.DefaultOBSHost
		}
		nextPort, _ := strconv.Atoi(strings.TrimSpace(portEntry.Text))
		if nextPort <= 0 || nextPort > 65535 {
			nextPort = config.DefaultOBSPort
		}
		pw := pwEntry.Text
		if v.session != nil && v.session.Secrets() != nil {
			if pw == "" {
				_ = v.session.Secrets().Delete(config.SecretOBSPassword)
			} else {
				_ = v.session.Secrets().Set(config.SecretOBSPassword, pw)
			}
		}
		obsEnabled := enabledChk.Checked
		autoReconn := autoReconnChk.Checked
		v.updateConfig(func(c *config.Config) {
			c.Bot.OBS.Enabled = obsEnabled
			c.Bot.OBS.AutoReconnect = autoReconn
			c.Bot.OBS.Host = nextHost
			c.Bot.OBS.Port = nextPort
		})
		if v.session != nil && v.session.OBSClient() != nil {
			client := v.session.OBSClient()
			switch {
			case !obsEnabled:
				client.Disconnect()
				v.setStatus("OBS Studio WebSocket integration disabled.")
			case autoReconn:
				client.StartAutoReconnect(nextHost, nextPort, pw)
				v.setStatus(fmt.Sprintf("Connecting to OBS WebSocket at %s:%d...", nextHost, nextPort))
			default:
				v.ensureTasks().RunLatest("vs_obs_connect", func(parentCtx context.Context) UIEvent {
					ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
					defer cancel()
					err := client.Connect(ctx, nextHost, nextPort, pw)
					return uiPostEvent{fn: func() {
						if v.closed.Load() {
							return
						}
						if err != nil {
							v.setStatus("OBS connection failed: " + err.Error())
						} else {
							v.setStatus("Connected to OBS WebSocket.")
						}
						v.refreshOBSMuteSourceOptions(false)
						v.refreshOBSMuteSyncStatus()
					}}
				})
			}
		}
		v.refreshOBSMuteSyncStatus()
	}, v.window)
}

func (v *SettingsView) syncVoiceResponseOutputSelect() {
	if v.vdResponseOutputSelect == nil {
		return
	}
	cfg := v.currentConfig()
	var cfgVal config.Config
	if cfg != nil {
		cfgVal = *cfg
	}
	labels, l2id, id2l := buildAudioOutputDisplayMap(cfgVal, cfgVal.VoiceDetection.ResponseOutputID)
	v.vdRespOutLabelToID = l2id
	v.vdRespOutIDToLabel = id2l
	selected := id2l[""]
	if lbl, ok := id2l[strings.TrimSpace(cfgVal.VoiceDetection.ResponseOutputID)]; ok {
		selected = lbl
	}
	prevInit := v.initializing
	v.initializing = true
	v.vdResponseOutputSelect.Options = labels
	v.vdResponseOutputSelect.SetSelected(selected)
	v.vdResponseOutputSelect.Refresh()
	v.initializing = prevInit
}
