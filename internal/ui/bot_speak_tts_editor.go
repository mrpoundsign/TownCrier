package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

const (
	botTTSSourceAutoLegacyLabel = "Auto (Bot on Voice, else Global)"
	botTTSSourceBotLabel        = "Bot / Response Voice"
	botTTSSourceDefaultLabel    = "Default Voice (Global)"
	botTTSSourceCustomLabel     = "Custom Voice"
)

// botSpeakTTSEditor builds and manages the Speak Text-to-Speech (TTS) sub-action form
// with explicit voice source selection (Bot / Response, Global Default, Custom) and audio output routing.
type botSpeakTTSEditor struct {
	win      fyne.Window
	session  *app.Session
	fullCfg  config.Config
	botVars  []TemplateVar
	onStatus func(string)

	textEntry       *widget.Entry
	voiceModeSelect *widget.Select
	voiceDetailBox  *fyne.Container
	voiceSummaryLbl *widget.Label
	chooseVoiceBtn  *widget.Button
	outputSelect    *widget.Select
	testBtn         *widget.Button
	root            *fyne.Container

	outLabels           []string
	outLabelToID        map[string]string
	outIDToLabel        map[string]string
	selectedVoiceID     string
	selectedSpeed       float32
	selectedPitch       float32
	origSpeed           float32
	origPitch           float32
	origAudioOutputID   string
	defaultToBotVoice     bool
	preserveLegacyUnset   bool
	userTouchedVoice      bool
	updatingOutput        bool
	userTouchedOutput     bool
	autoSelectedBotOutput bool
}

func newBotSpeakTTSEditor(
	win fyne.Window,
	session *app.Session,
	fullCfg config.Config,
	cur config.BotSubActionDef,
	defaultToBotVoice bool,
	botVars []TemplateVar,
	onStatus func(string),
) *botSpeakTTSEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	ed := &botSpeakTTSEditor{
		win:                 win,
		session:             session,
		fullCfg:             fullCfg,
		botVars:             botVars,
		onStatus:            onStatus,
		selectedVoiceID:     strings.TrimSpace(cur.VoiceID),
		selectedSpeed:       cur.Speed,
		selectedPitch:       config.ClampPitchSemitones(cur.Pitch),
		origSpeed:           cur.Speed,
		origPitch:           config.ClampPitchSemitones(cur.Pitch),
		origAudioOutputID:   strings.TrimSpace(cur.AudioOutputID),
		defaultToBotVoice:   defaultToBotVoice,
		preserveLegacyUnset: config.NormalizeTTSVoiceMode(cur.VoiceMode) == "" && strings.TrimSpace(cur.VoiceID) == "",
	}
	ed.initWidgets(cur, defaultToBotVoice)
	return ed
}

// CanvasObject returns the Speak TTS editor UI container.
func (e *botSpeakTTSEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botSpeakTTSEditor) initWidgets(cur config.BotSubActionDef, defaultToBotVoice bool) {
	e.textEntry = widget.NewMultiLineEntry()
	e.textEntry.SetMinRowsVisible(2)
	e.textEntry.SetText(cur.Text)

	e.outLabels, e.outLabelToID, e.outIDToLabel = ttsAudioOutputDisplayMap(e.fullCfg, cur.AudioOutputID)
	selectedOutLabel := e.outIDToLabel[""]
	if lbl, ok := e.outIDToLabel[strings.TrimSpace(cur.AudioOutputID)]; ok {
		selectedOutLabel = lbl
	}

	e.outputSelect = widget.NewSelect(e.outLabels, func(_ string) {
		if e.updatingOutput {
			return
		}
		e.userTouchedOutput = true
		e.autoSelectedBotOutput = false
	})
	e.updatingOutput = true
	e.outputSelect.SetSelected(selectedOutLabel)
	e.updatingOutput = false

	e.voiceSummaryLbl = widget.NewLabel("")
	e.voiceSummaryLbl.Truncation = fyne.TextTruncateEllipsis

	e.chooseVoiceBtn = widget.NewButtonWithIcon("Choose Voice…", theme.VolumeUpIcon(), func() {
		initVoice := e.selectedVoiceID
		if initVoice == "" {
			initVoice = e.fallbackGlobalDefaultVoice()
		}
		initSpeed := e.selectedSpeed
		if initSpeed <= 0 {
			initSpeed = e.fallbackGlobalDefaultSpeed()
		}
		ShowVoiceSpeedPitchDialogOnOutput(
			e.win,
			e.session,
			e.resolvedPreviewOutputID(),
			"Select Sub-Action Voice",
			initVoice,
			initSpeed,
			e.selectedPitch,
			func(newVoiceID string, newSpeed, newPitch float32) {
				e.selectedVoiceID = newVoiceID
				e.selectedSpeed = newSpeed
				e.selectedPitch = config.ClampPitchSemitones(newPitch)
				e.refreshVoiceDetails()
			},
			e.onStatus,
		)
	})

	e.voiceDetailBox = container.NewVBox()

	initialMode := config.NormalizeTTSVoiceMode(cur.VoiceMode)
	voiceOptions := []string{botTTSSourceBotLabel, botTTSSourceDefaultLabel, botTTSSourceCustomLabel}
	var initialVoiceLabel string
	switch {
	case initialMode != "":
		initialVoiceLabel = voiceModeLabelFromKey(initialMode)
	case strings.TrimSpace(cur.VoiceID) != "":
		initialVoiceLabel = botTTSSourceCustomLabel
	case defaultToBotVoice:
		initialVoiceLabel = botTTSSourceBotLabel
	default:
		voiceOptions = append([]string{botTTSSourceAutoLegacyLabel}, voiceOptions...)
		initialVoiceLabel = botTTSSourceAutoLegacyLabel
	}

	selectBotOutputIfUnset := func() {
		if !e.userTouchedOutput &&
			strings.TrimSpace(e.fullCfg.VoiceDetection.ResponseOutputID) != "" &&
			e.outLabelToID[e.outputSelect.Selected] == "" {
			if botLbl, ok := e.outIDToLabel[config.BotVoiceAudioOutputSentinel]; ok {
				e.updatingOutput = true
				e.outputSelect.SetSelected(botLbl)
				e.updatingOutput = false
				e.autoSelectedBotOutput = true
			}
		}
	}
	restoreOrigOutputIfAuto := func() {
		if e.autoSelectedBotOutput && !e.userTouchedOutput {
			if origLbl, ok := e.outIDToLabel[e.origAudioOutputID]; ok {
				e.updatingOutput = true
				e.outputSelect.SetSelected(origLbl)
				e.updatingOutput = false
			}
			e.autoSelectedBotOutput = false
		}
	}

	e.voiceModeSelect = widget.NewSelect(voiceOptions, nil)
	e.voiceModeSelect.SetSelected(initialVoiceLabel)
	if defaultToBotVoice &&
		e.preserveLegacyUnset &&
		strings.TrimSpace(cur.AudioOutputID) == "" {
		selectBotOutputIfUnset()
	}
	e.voiceModeSelect.OnChanged = func(selected string) {
		e.userTouchedVoice = true
		mode := voiceModeKeyFromLabel(selected)
		if mode == config.TTSVoiceModeCustom && strings.TrimSpace(e.selectedVoiceID) == "" {
			e.selectedVoiceID = e.fallbackGlobalDefaultVoice()
			if e.selectedSpeed <= 0 {
				e.selectedSpeed = e.fallbackGlobalDefaultSpeed()
			}
		}
		if mode == config.TTSVoiceModeBot {
			selectBotOutputIfUnset()
		} else {
			restoreOrigOutputIfAuto()
		}
		e.refreshVoiceDetails()
	}
	e.refreshVoiceDetails()

	e.testBtn = widget.NewButtonWithIcon("Test TTS", theme.MediaPlayIcon(), func() {
		sampleText := strings.TrimSpace(e.textEntry.Text)
		if sampleText == "" {
			sampleText = "This is a TownCrier voice test."
		}
		voiceID, speed, pitch := e.resolvedPreviewVoiceSpeedPitch()
		SynthesizeAndPlayPreviewWithPitchOnOutput(
			e.session,
			sampleText,
			voiceID,
			speed,
			pitch,
			e.resolvedPreviewOutputID(),
			e.testBtn,
			e.onStatus,
		)
	})

	form := widget.NewForm(
		widget.NewFormItem("Speech Text", withBotVarHelpVars(e.win, "TTS Speech", e.textEntry, e.botVars, e.onStatus)),
		widget.NewFormItem("Voice", e.voiceModeSelect),
		widget.NewFormItem("Voice Details", e.voiceDetailBox),
		widget.NewFormItem("Audio Output", e.outputSelect),
	)

	e.root = container.NewVBox(
		form,
		container.NewHBox(e.testBtn, layout.NewSpacer()),
	)
}

func (e *botSpeakTTSEditor) currentMode() string {
	if e.voiceModeSelect == nil {
		return config.TTSVoiceModeDefault
	}
	return voiceModeKeyFromLabel(e.voiceModeSelect.Selected)
}

func (e *botSpeakTTSEditor) fallbackGlobalDefaultVoice() string {
	if v := strings.TrimSpace(e.fullCfg.GlobalChatRules.DefaultVoice); v != "" {
		return v
	}
	return tts.DefaultVoiceID
}

func (e *botSpeakTTSEditor) fallbackGlobalDefaultSpeed() float32 {
	if e.fullCfg.GlobalChatRules.DefaultSpeed > 0 {
		return e.fullCfg.GlobalChatRules.DefaultSpeed
	}
	return 1.0
}

func (e *botSpeakTTSEditor) fallbackGlobalDefaultPitch() float32 {
	return config.ClampPitchSemitones(e.fullCfg.GlobalChatRules.DefaultPitch)
}

func (e *botSpeakTTSEditor) resolvedPreviewOutputID() string {
	if e.outputSelect == nil {
		return ""
	}
	raw := strings.TrimSpace(e.outLabelToID[e.outputSelect.Selected])
	if raw == config.BotVoiceAudioOutputSentinel {
		return strings.TrimSpace(e.fullCfg.VoiceDetection.ResponseOutputID)
	}
	return raw
}

func (e *botSpeakTTSEditor) resolvedPreviewVoiceAndSpeed() (string, float32) {
	v, sp, _ := e.resolvedPreviewVoiceSpeedPitch()
	return v, sp
}

func (e *botSpeakTTSEditor) resolvedPreviewVoiceSpeedPitch() (string, float32, float32) {
	switch e.currentMode() {
	case config.TTSVoiceModeBot:
		respVoice := strings.TrimSpace(e.fullCfg.VoiceDetection.ResponseVoiceID)
		respSpeed := e.fullCfg.VoiceDetection.ResponseSpeed
		respPitch := config.ClampPitchSemitones(e.fullCfg.VoiceDetection.ResponsePitch)
		if e.preserveLegacyUnset && !e.userTouchedVoice {
			if e.origSpeed > 0 {
				respSpeed = e.origSpeed
			}
			if e.origPitch != 0 {
				respPitch = e.origPitch
			}
		}
		hasRespOverride := respVoice != "" || e.fullCfg.VoiceDetection.ResponseSpeed > 0 || config.ClampPitchSemitones(e.fullCfg.VoiceDetection.ResponsePitch) != 0
		if respVoice == "" {
			respVoice = e.fallbackGlobalDefaultVoice()
		}
		if respSpeed <= 0 {
			respSpeed = e.fallbackGlobalDefaultSpeed()
		}
		if !hasRespOverride && respPitch == 0 {
			respPitch = e.fallbackGlobalDefaultPitch()
		}
		return respVoice, respSpeed, respPitch
	case config.TTSVoiceModeCustom:
		v := strings.TrimSpace(e.selectedVoiceID)
		if v == "" {
			v = e.fallbackGlobalDefaultVoice()
		}
		sp := e.selectedSpeed
		if sp <= 0 {
			sp = e.fallbackGlobalDefaultSpeed()
		}
		return v, sp, config.ClampPitchSemitones(e.selectedPitch)
	case "":
		sp := e.origSpeed
		if sp <= 0 {
			sp = e.fallbackGlobalDefaultSpeed()
		}
		p := e.origPitch
		if p == 0 {
			p = e.fallbackGlobalDefaultPitch()
		}
		return e.fallbackGlobalDefaultVoice(), sp, p
	default:
		return e.fallbackGlobalDefaultVoice(), e.fallbackGlobalDefaultSpeed(), e.fallbackGlobalDefaultPitch()
	}
}

func (e *botSpeakTTSEditor) refreshVoiceDetails() {
	if e.voiceDetailBox == nil || e.voiceSummaryLbl == nil {
		return
	}
	switch e.currentMode() {
	case config.TTSVoiceModeBot:
		respVoice := strings.TrimSpace(e.fullCfg.VoiceDetection.ResponseVoiceID)
		respSpeed := e.fullCfg.VoiceDetection.ResponseSpeed
		respPitch := config.ClampPitchSemitones(e.fullCfg.VoiceDetection.ResponsePitch)
		hasLegacyOverride := e.preserveLegacyUnset && !e.userTouchedVoice && (e.origSpeed > 0 || e.origPitch != 0)
		hasRespOverride := respVoice != "" || respSpeed > 0 || respPitch != 0 || hasLegacyOverride
		if hasRespOverride {
			if e.preserveLegacyUnset && !e.userTouchedVoice {
				if e.origSpeed > 0 {
					respSpeed = e.origSpeed
				}
				if e.origPitch != 0 {
					respPitch = e.origPitch
				}
			}
			effVoice := respVoice
			if effVoice == "" {
				effVoice = e.fallbackGlobalDefaultVoice()
			}
			if respSpeed <= 0 {
				respSpeed = e.fallbackGlobalDefaultSpeed()
			}
			e.voiceSummaryLbl.SetText("Uses: " + FormatVoiceSpeedPitchSummary(effVoice, respSpeed, respPitch))
		} else {
			defVoice := e.fallbackGlobalDefaultVoice()
			e.voiceSummaryLbl.SetText(fmt.Sprintf("Uses: Global Default (%s) — configure Bot / Response Voice in Commands & Voice", cleanVoiceDisplayName(tts.VoiceDisplayName(defVoice))))
		}
		e.voiceSummaryLbl.Refresh()
		e.voiceDetailBox.Objects = []fyne.CanvasObject{
			container.NewThemeOverride(e.voiceSummaryLbl, sharedMutedTextTheme),
		}
	case config.TTSVoiceModeDefault:
		defVoice := e.fallbackGlobalDefaultVoice()
		defSpeed := e.fallbackGlobalDefaultSpeed()
		defPitch := e.fallbackGlobalDefaultPitch()
		e.voiceSummaryLbl.SetText("Uses: " + FormatVoiceSpeedPitchSummary(defVoice, defSpeed, defPitch))
		e.voiceSummaryLbl.Refresh()
		e.voiceDetailBox.Objects = []fyne.CanvasObject{
			container.NewThemeOverride(e.voiceSummaryLbl, sharedMutedTextTheme),
		}
	case config.TTSVoiceModeCustom:
		v := strings.TrimSpace(e.selectedVoiceID)
		if v == "" {
			v = e.fallbackGlobalDefaultVoice()
		}
		sp := e.selectedSpeed
		if sp <= 0 {
			sp = e.fallbackGlobalDefaultSpeed()
		}
		e.voiceSummaryLbl.SetText(FormatVoiceSpeedPitchSummary(v, sp, e.selectedPitch))
		e.voiceSummaryLbl.Refresh()
		e.voiceDetailBox.Objects = []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, e.chooseVoiceBtn, e.voiceSummaryLbl),
		}
	case "":
		defVoice := e.fallbackGlobalDefaultVoice()
		defSpeed := e.origSpeed
		if defSpeed <= 0 {
			defSpeed = e.fallbackGlobalDefaultSpeed()
		}
		defPitch := e.origPitch
		if defPitch == 0 {
			defPitch = e.fallbackGlobalDefaultPitch()
		}
		e.voiceSummaryLbl.SetText("Uses Bot / Response Voice on voice commands, else " + FormatVoiceSpeedPitchSummary(defVoice, defSpeed, defPitch))
		e.voiceSummaryLbl.Refresh()
		e.voiceDetailBox.Objects = []fyne.CanvasObject{
			container.NewThemeOverride(e.voiceSummaryLbl, sharedMutedTextTheme),
		}
	}
	e.voiceDetailBox.Refresh()
}

// ApplyTo writes the Speak TTS editor state onto dst.
func (e *botSpeakTTSEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.Text = e.textEntry.Text
	mode := e.currentMode()
	if (e.preserveLegacyUnset && !e.userTouchedVoice) || mode == "" {
		dst.VoiceMode = ""
		dst.VoiceID = ""
		dst.Speed = e.origSpeed
		dst.Pitch = e.origPitch
		if e.userTouchedOutput && e.outputSelect != nil {
			dst.AudioOutputID = e.outLabelToID[e.outputSelect.Selected]
		} else {
			dst.AudioOutputID = e.origAudioOutputID
		}
		return
	}
	dst.VoiceMode = mode
	if e.outputSelect != nil {
		dst.AudioOutputID = e.outLabelToID[e.outputSelect.Selected]
	}
	if mode == config.TTSVoiceModeCustom {
		dst.VoiceID = strings.TrimSpace(e.selectedVoiceID)
		dst.Speed = e.selectedSpeed
		dst.Pitch = config.ClampPitchSemitones(e.selectedPitch)
	} else {
		dst.VoiceID = ""
		dst.Speed = 0
		dst.Pitch = 0
	}
}

func voiceModeKeyFromLabel(label string) string {
	switch label {
	case botTTSSourceAutoLegacyLabel:
		return ""
	case botTTSSourceBotLabel:
		return config.TTSVoiceModeBot
	case botTTSSourceCustomLabel:
		return config.TTSVoiceModeCustom
	default:
		return config.TTSVoiceModeDefault
	}
}

func voiceModeLabelFromKey(mode string) string {
	switch config.NormalizeTTSVoiceMode(mode) {
	case config.TTSVoiceModeBot:
		return botTTSSourceBotLabel
	case config.TTSVoiceModeCustom:
		return botTTSSourceCustomLabel
	default:
		return botTTSSourceDefaultLabel
	}
}

func ttsAudioOutputDisplayMap(fullCfg config.Config, savedID string) (labels []string, labelToID map[string]string, idToLabel map[string]string) {
	cleanSaved := strings.TrimSpace(savedID)
	baseSaved := cleanSaved
	if baseSaved == config.BotVoiceAudioOutputSentinel {
		baseSaved = ""
	}
	baseLabels, labelToID, idToLabel := buildAudioOutputDisplayMap(fullCfg, baseSaved)

	botOutTarget := "Primary Output"
	if respID := strings.TrimSpace(fullCfg.VoiceDetection.ResponseOutputID); respID != "" {
		if out, ok := fullCfg.Audio.FindAudioOutput(respID); ok && strings.TrimSpace(out.Name) != "" {
			botOutTarget = out.Name
		} else {
			botOutTarget = respID
		}
	}
	baseBotOutLabel := fmt.Sprintf("Bot / Response Output (%s)", botOutTarget)
	botOutLabel := baseBotOutLabel
	if _, exists := labelToID[botOutLabel]; exists {
		botOutLabel = baseBotOutLabel + " [Bot Setting]"
		for n := 2; ; n++ {
			if _, dup := labelToID[botOutLabel]; !dup {
				break
			}
			botOutLabel = fmt.Sprintf("%s [Bot Setting #%d]", baseBotOutLabel, n)
		}
	}
	labelToID[botOutLabel] = config.BotVoiceAudioOutputSentinel
	idToLabel[config.BotVoiceAudioOutputSentinel] = botOutLabel

	labels = make([]string, 0, len(baseLabels)+1)
	if len(baseLabels) > 0 {
		labels = append(labels, baseLabels[0])
		labels = append(labels, botOutLabel)
		labels = append(labels, baseLabels[1:]...)
	} else {
		labels = append(labels, botOutLabel)
	}
	return labels, labelToID, idToLabel
}
