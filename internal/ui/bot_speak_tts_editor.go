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
	botTTSSourceBotLabel     = "Bot / Response Voice"
	botTTSSourceDefaultLabel = "Default Voice (Global)"
	botTTSSourceCustomLabel  = "Custom Voice"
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

	outLabels         []string
	outLabelToID      map[string]string
	outIDToLabel      map[string]string
	selectedVoiceID   string
	selectedSpeed     float32
	updatingOutput    bool
	userTouchedOutput bool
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
		win:             win,
		session:         session,
		fullCfg:         fullCfg,
		botVars:         botVars,
		onStatus:        onStatus,
		selectedVoiceID: strings.TrimSpace(cur.VoiceID),
		selectedSpeed:   cur.Speed,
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
			initSpeed = 1.0
		}
		ShowVoiceSpeedDialogOnOutput(
			e.win,
			e.session,
			e.resolvedPreviewOutputID(),
			"Select Sub-Action Voice",
			initVoice,
			initSpeed,
			func(newVoiceID string, newSpeed float32) {
				e.selectedVoiceID = newVoiceID
				e.selectedSpeed = newSpeed
				e.refreshVoiceDetails()
			},
			e.onStatus,
		)
	})

	e.voiceDetailBox = container.NewVBox()

	initialMode := config.NormalizeTTSVoiceMode(cur.VoiceMode)
	switch {
	case initialMode != "":
	case strings.TrimSpace(cur.VoiceID) != "":
		initialMode = config.TTSVoiceModeCustom
	case defaultToBotVoice:
		initialMode = config.TTSVoiceModeBot
	default:
		initialMode = config.TTSVoiceModeDefault
	}

	selectBotOutputIfUnset := func() {
		if !e.userTouchedOutput &&
			strings.TrimSpace(e.fullCfg.VoiceDetection.ResponseOutputID) != "" &&
			e.outLabelToID[e.outputSelect.Selected] == "" {
			if botLbl, ok := e.outIDToLabel[config.BotVoiceAudioOutputSentinel]; ok {
				e.updatingOutput = true
				e.outputSelect.SetSelected(botLbl)
				e.updatingOutput = false
			}
		}
	}

	e.voiceModeSelect = widget.NewSelect(
		[]string{botTTSSourceBotLabel, botTTSSourceDefaultLabel, botTTSSourceCustomLabel},
		nil,
	)
	e.voiceModeSelect.SetSelected(voiceModeLabelFromKey(initialMode))
	if defaultToBotVoice &&
		config.NormalizeTTSVoiceMode(cur.VoiceMode) == "" &&
		strings.TrimSpace(cur.VoiceID) == "" &&
		strings.TrimSpace(cur.AudioOutputID) == "" {
		selectBotOutputIfUnset()
	}
	e.voiceModeSelect.OnChanged = func(selected string) {
		mode := voiceModeKeyFromLabel(selected)
		if mode == config.TTSVoiceModeCustom && strings.TrimSpace(e.selectedVoiceID) == "" {
			e.selectedVoiceID = e.fallbackGlobalDefaultVoice()
			if e.selectedSpeed <= 0 {
				e.selectedSpeed = 1.0
			}
		}
		if mode == config.TTSVoiceModeBot {
			selectBotOutputIfUnset()
		}
		e.refreshVoiceDetails()
	}
	e.refreshVoiceDetails()

	e.testBtn = widget.NewButtonWithIcon("Test TTS", theme.MediaPlayIcon(), func() {
		sampleText := strings.TrimSpace(e.textEntry.Text)
		if sampleText == "" {
			sampleText = "This is a TownCrier voice test."
		}
		voiceID, speed := e.resolvedPreviewVoiceAndSpeed()
		SynthesizeAndPlayPreviewOnOutput(
			e.session,
			sampleText,
			voiceID,
			speed,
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
	switch e.currentMode() {
	case config.TTSVoiceModeBot:
		respVoice := strings.TrimSpace(e.fullCfg.VoiceDetection.ResponseVoiceID)
		respSpeed := e.fullCfg.VoiceDetection.ResponseSpeed
		if respVoice == "" {
			respVoice = e.fallbackGlobalDefaultVoice()
		}
		if respSpeed <= 0 {
			respSpeed = e.fallbackGlobalDefaultSpeed()
		}
		return respVoice, respSpeed
	case config.TTSVoiceModeCustom:
		v := strings.TrimSpace(e.selectedVoiceID)
		if v == "" {
			v = e.fallbackGlobalDefaultVoice()
		}
		sp := e.selectedSpeed
		if sp <= 0 {
			sp = 1.0
		}
		return v, sp
	default:
		return e.fallbackGlobalDefaultVoice(), e.fallbackGlobalDefaultSpeed()
	}
}

func (e *botSpeakTTSEditor) refreshVoiceDetails() {
	if e.voiceDetailBox == nil || e.voiceSummaryLbl == nil {
		return
	}
	switch e.currentMode() {
	case config.TTSVoiceModeBot:
		respVoice := strings.TrimSpace(e.fullCfg.VoiceDetection.ResponseVoiceID)
		if respVoice != "" {
			respSpeed := e.fullCfg.VoiceDetection.ResponseSpeed
			if respSpeed <= 0 {
				respSpeed = e.fallbackGlobalDefaultSpeed()
			}
			e.voiceSummaryLbl.SetText("Uses: " + FormatVoiceSpeedSummary(respVoice, respSpeed))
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
		e.voiceSummaryLbl.SetText("Uses: " + FormatVoiceSpeedSummary(defVoice, defSpeed))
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
			sp = 1.0
		}
		e.voiceSummaryLbl.SetText(FormatVoiceSpeedSummary(v, sp))
		e.voiceSummaryLbl.Refresh()
		e.voiceDetailBox.Objects = []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, e.chooseVoiceBtn, e.voiceSummaryLbl),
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
	dst.VoiceMode = mode
	if e.outputSelect != nil {
		dst.AudioOutputID = e.outLabelToID[e.outputSelect.Selected]
	}
	if mode == config.TTSVoiceModeCustom {
		dst.VoiceID = strings.TrimSpace(e.selectedVoiceID)
		dst.Speed = e.selectedSpeed
	} else {
		dst.VoiceID = ""
		dst.Speed = 0
	}
}

func voiceModeKeyFromLabel(label string) string {
	switch label {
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
	botOutLabel := fmt.Sprintf("Bot / Response Output (%s)", botOutTarget)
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
