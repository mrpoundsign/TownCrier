package ui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

const defaultPreviewSampleText = "Hello! I am reading your livestream chat with natural neural speech."

// VoiceGroup represents a model family section and its selectable voices inside the Voice & Speed modal picker.
type VoiceGroup struct {
	FamilyID  string
	ShortName string
	Voices    []tts.VoiceOption
}

// BuildVoiceGroupsForModels returns voice options grouped by enabled model families.
// If currentVoiceID belongs to a model family not currently enabled, that voice is included
// so existing assignments remain visible and selectable.
func BuildVoiceGroupsForModels(enabledModels []string, currentVoiceID string) []VoiceGroup {
	if len(enabledModels) == 0 {
		enabledModels = []string{tts.ModelKokoro}
	}
	enabledSet := make(map[string]bool, len(enabledModels))
	for _, m := range enabledModels {
		clean := strings.ToLower(strings.TrimSpace(m))
		if clean != "" {
			enabledSet[clean] = true
		}
	}

	var groups []VoiceGroup
	foundCurrent := false
	canonCurrent := ""
	if strings.TrimSpace(currentVoiceID) != "" {
		canonCurrent = tts.VoiceIDFromLabel(currentVoiceID)
	}

	for _, spec := range tts.AllModelFamilies {
		if !enabledSet[spec.ID] {
			continue
		}
		voices := slices.Clone(spec.Voices)
		for _, vo := range voices {
			if vo.ID == canonCurrent {
				foundCurrent = true
			}
		}
		groups = append(groups, VoiceGroup{
			FamilyID:  spec.ID,
			ShortName: spec.ShortName,
			Voices:    voices,
		})
	}

	if len(groups) == 0 {
		if spec, ok := tts.ModelSpecByID(tts.ModelKokoro); ok {
			voices := slices.Clone(spec.Voices)
			for _, vo := range voices {
				if vo.ID == canonCurrent {
					foundCurrent = true
				}
			}
			groups = append(groups, VoiceGroup{
				FamilyID:  spec.ID,
				ShortName: spec.ShortName,
				Voices:    voices,
			})
		}
	}

	if customOpts := tts.CustomVoiceOptionsForModels(enabledModels); len(customOpts) > 0 {
		for _, vo := range customOpts {
			if vo.ID == canonCurrent {
				foundCurrent = true
			}
		}
		groups = append([]VoiceGroup{
			{
				FamilyID:  "custom_blend",
				ShortName: "Custom Blends",
				Voices:    customOpts,
			},
		}, groups...)
	}

	if canonCurrent != "" && !foundCurrent {
		fam := tts.VoiceFamily(canonCurrent)
		shortName := fam + " (Currently Assigned)"
		if spec, ok := tts.ModelSpecByID(fam); ok {
			shortName = spec.ShortName + " (Currently Assigned)"
		}
		groups = append([]VoiceGroup{
			{
				FamilyID:  fam,
				ShortName: shortName,
				Voices: []tts.VoiceOption{
					{
						ID:    canonCurrent,
						Label: tts.VoiceDisplayName(canonCurrent),
					},
				},
			},
		}, groups...)
	}

	return groups
}

// FormatVoiceSpeedSummary formats a voice ID and speed multiplier for inline display next to an Edit button.
func FormatVoiceSpeedSummary(voiceID string, speed float32) string {
	id := tts.VoiceIDFromLabel(voiceID)
	if speed <= 0 {
		speed = 1.0
	}
	return fmt.Sprintf("%s  •  %.2fx", cleanVoiceDisplayName(tts.VoiceDisplayName(id)), speed)
}

// FormatChatterVoiceSpeedSummary formats a chatter's voice ID, per-user speed multiplier, and resulting effective speed.
func FormatChatterVoiceSpeedSummary(voiceID string, multiplier float32, baseSpeed float32) string {
	id := tts.VoiceIDFromLabel(voiceID)
	if multiplier <= 0 {
		multiplier = 1.0
	}
	eff := chat.ResolveEffectiveSpeed(baseSpeed, multiplier)
	if math.Abs(float64(eff-multiplier)) >= 0.005 {
		return fmt.Sprintf("%s  •  %.2fx (%.2fx effective)", tts.VoiceDisplayName(id), multiplier, eff)
	}
	return fmt.Sprintf("%s  •  %.2fx", tts.VoiceDisplayName(id), multiplier)
}

// VoiceSpeedField provides an inline summary label and an Edit button that opens ShowVoiceSpeedDialog.
type VoiceSpeedField struct {
	Container *fyne.Container
	Label     *widget.Label
	EditBtn   *widget.Button

	window      fyne.Window
	session     *app.Session
	dialogTitle string
	voiceID     string
	speed       float32
	baseSpeedFn func() float32
	onChanged   func(voiceID string, speed float32)
	onStatus    func(msg string)
}

func resolveInitialVoiceID(session *app.Session, voiceID string) string {
	if strings.TrimSpace(voiceID) == "" && session != nil {
		cfg := session.Config()
		if strings.TrimSpace(cfg.GlobalChatRules.DefaultVoice) != "" {
			return tts.VoiceIDFromLabel(cfg.GlobalChatRules.DefaultVoice)
		}
		if labels := tts.VoiceDisplayLabelsForModels(cfg.TTS.EffectiveEnabledModels()); len(labels) > 0 {
			return tts.VoiceIDFromLabel(labels[0])
		}
	}
	return tts.VoiceIDFromLabel(voiceID)
}

func (f *VoiceSpeedField) effectiveBaseSpeed() (float32, bool) {
	if f.baseSpeedFn == nil {
		return 1.0, false
	}
	sp := f.baseSpeedFn()
	if sp <= 0 {
		sp = 1.0
	}
	return sp, true
}

func (f *VoiceSpeedField) summaryText() string {
	if baseSpd, isMult := f.effectiveBaseSpeed(); isMult {
		return FormatChatterVoiceSpeedSummary(f.voiceID, f.speed, baseSpd)
	}
	return FormatVoiceSpeedSummary(f.voiceID, f.speed)
}

// SetBaseSpeedProvider configures the field to treat Speed() as a per-user multiplier on top of the returned base speed.
func (f *VoiceSpeedField) SetBaseSpeedProvider(fn func() float32) {
	f.baseSpeedFn = fn
	if f.Label != nil {
		f.Label.SetText(f.summaryText())
		f.Label.Refresh()
	}
}

// NewVoiceSpeedField creates an inline voice and speed display paired with an Edit button.
func NewVoiceSpeedField(
	w fyne.Window,
	session *app.Session,
	dialogTitle string,
	initialVoice string,
	initialSpeed float32,
	onChanged func(voiceID string, speed float32),
	onStatus func(msg string),
) *VoiceSpeedField {
	if initialSpeed <= 0 {
		initialSpeed = 1.0
	}
	canonVoice := resolveInitialVoiceID(session, initialVoice)

	f := &VoiceSpeedField{
		window:      w,
		session:     session,
		dialogTitle: dialogTitle,
		voiceID:     canonVoice,
		speed:       initialSpeed,
		onChanged:   onChanged,
		onStatus:    onStatus,
	}

	f.Label = widget.NewLabel(f.summaryText())
	f.Label.TextStyle = fyne.TextStyle{Bold: true}
	f.Label.Truncation = fyne.TextTruncateEllipsis

	f.EditBtn = widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		var enabledModels []string
		if f.session != nil {
			enabledModels = f.session.Config().TTS.EffectiveEnabledModels()
		}
		baseSpd, isMult := f.effectiveBaseSpeed()
		showVoiceSpeedDialogInternal(
			f.window,
			f.session,
			enabledModels,
			true,
			isMult,
			baseSpd,
			f.dialogTitle,
			f.voiceID,
			f.speed,
			func(newVoiceID string, newSpeed float32) {
				f.SetVoiceAndSpeed(newVoiceID, newSpeed)
				if f.onChanged != nil {
					f.onChanged(f.voiceID, f.speed)
				}
			},
			f.onStatus,
		)
	})

	f.Container = container.NewBorder(nil, nil, nil, f.EditBtn, f.Label)
	return f
}

// SetVoiceAndSpeed updates the field's current voice ID and speed and refreshes its summary label.
func (f *VoiceSpeedField) SetVoiceAndSpeed(voiceID string, speed float32) {
	if speed <= 0 {
		speed = 1.0
	}
	f.voiceID = resolveInitialVoiceID(f.session, voiceID)
	f.speed = speed
	if f.Label != nil {
		f.Label.SetText(f.summaryText())
		f.Label.Refresh()
	}
}

// VoiceID returns the currently selected canonical voice ID.
func (f *VoiceSpeedField) VoiceID() string {
	return f.voiceID
}

// Speed returns the currently selected speech speed multiplier.
func (f *VoiceSpeedField) Speed() float32 {
	if f.speed <= 0 {
		return 1.0
	}
	return f.speed
}

// ShowVoiceSpeedDialog opens a modal dialog to select a voice (grouped by enabled model packs with no dropdowns),
// adjust speech speed, and preview the voice with sample text before saving.
func ShowVoiceSpeedDialog(
	w fyne.Window,
	session *app.Session,
	title string,
	initialVoice string,
	initialSpeed float32,
	onSave func(voiceID string, speed float32),
	onStatus func(msg string),
) {
	var enabledModels []string
	if session != nil {
		enabledModels = session.Config().TTS.EffectiveEnabledModels()
	}
	showVoiceSpeedDialogInternal(w, session, enabledModels, true, false, 1.0, title, initialVoice, initialSpeed, onSave, onStatus)
}

// ShowVoiceSpeedDialogForModels opens the voice & speed selection and preview dialog restricted strictly
// to the specified allowedModels (excluding disabled model packs even if initialVoice belonged to one).
func ShowVoiceSpeedDialogForModels(
	w fyne.Window,
	session *app.Session,
	allowedModels []string,
	title string,
	initialVoice string,
	initialSpeed float32,
	onSave func(voiceID string, speed float32),
	onStatus func(msg string),
) {
	showVoiceSpeedDialogInternal(w, session, allowedModels, false, false, 1.0, title, initialVoice, initialSpeed, onSave, onStatus)
}

func showVoiceSpeedDialogInternal(
	w fyne.Window,
	session *app.Session,
	enabledModels []string,
	includeCurrentIfDisabled bool,
	isMultiplier bool,
	baseSpeed float32,
	title string,
	initialVoice string,
	initialSpeed float32,
	onSave func(voiceID string, speed float32),
	onStatus func(msg string),
) {
	if w == nil {
		return
	}
	if title == "" {
		title = "Edit Voice & Speed"
	}
	if initialSpeed <= 0 {
		initialSpeed = 1.0
	}
	if baseSpeed <= 0 {
		baseSpeed = 1.0
	}

	fallbackCurrent := ""
	if includeCurrentIfDisabled {
		fallbackCurrent = initialVoice
	}
	groups := BuildVoiceGroupsForModels(enabledModels, fallbackCurrent)
	selectedVoice := tts.VoiceIDFromLabel(initialVoice)
	foundInitial := false
	for _, grp := range groups {
		for _, vo := range grp.Voices {
			if vo.ID == selectedVoice {
				foundInitial = true
				break
			}
		}
		if foundInitial {
			break
		}
	}
	if (!foundInitial || strings.TrimSpace(initialVoice) == "") && len(groups) > 0 && len(groups[0].Voices) > 0 {
		selectedVoice = groups[0].Voices[0].ID
	}

	selectedHeader := widget.NewLabelWithStyle(
		"Selected Voice: "+tts.VoiceDisplayName(selectedVoice),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)

	type voiceBtnEntry struct {
		id  string
		btn *widget.Button
	}
	var allVoiceBtns []voiceBtnEntry

	refreshSelectionUI := func() {
		selectedHeader.SetText("Selected Voice: " + tts.VoiceDisplayName(selectedVoice))
		for _, entry := range allVoiceBtns {
			if entry.id == selectedVoice {
				entry.btn.SetIcon(theme.RadioButtonCheckedIcon())
				entry.btn.Importance = widget.HighImportance
			} else {
				entry.btn.SetIcon(theme.RadioButtonIcon())
				entry.btn.Importance = widget.LowImportance
			}
			entry.btn.Refresh()
		}
	}

	voiceListBox := container.NewVBox()
	for gi, grp := range groups {
		if gi > 0 {
			voiceListBox.Add(widget.NewSeparator())
		}
		voiceListBox.Add(NewModelColorBadge(grp.FamilyID, grp.ShortName, true))
		for _, vo := range grp.Voices {
			opt := vo
			btn := widget.NewButtonWithIcon(opt.Label, theme.RadioButtonIcon(), nil)
			btn.Alignment = widget.ButtonAlignLeading
			btn.OnTapped = func() {
				selectedVoice = opt.ID
				refreshSelectionUI()
			}
			allVoiceBtns = append(allVoiceBtns, voiceBtnEntry{id: opt.ID, btn: btn})
			voiceListBox.Add(btn)
		}
	}
	refreshSelectionUI()

	voiceScroll := newPanelVScroll(voiceListBox)
	voiceScroll.SetMinSize(fyne.NewSize(500, 230))

	formatSpeedText := func(val float32) string {
		if isMultiplier {
			eff := chat.ResolveEffectiveSpeed(baseSpeed, val)
			return fmt.Sprintf("%.2fx (Effective: %.2fx)", val, eff)
		}
		return fmt.Sprintf("%.2fx", val)
	}

	speedTitle := "Speed:"
	if isMultiplier {
		speedTitle = "Speed Multiplier:"
	}

	speedLabel := widget.NewLabel(formatSpeedText(initialSpeed))
	speedSlider := widget.NewSlider(0.5, 2.0)
	speedSlider.Step = 0.05
	speedSlider.SetValue(float64(initialSpeed))
	speedSlider.OnChanged = func(val float64) {
		speedLabel.SetText(formatSpeedText(float32(val)))
	}

	sampleEntry := NewScrollPassEntry()
	sampleEntry.SetText(defaultPreviewSampleText)

	var previewBtn *widget.Button
	previewBtn = widget.NewButtonWithIcon("Preview Voice", theme.MediaPlayIcon(), func() {
		previewSpeed := float32(speedSlider.Value)
		if isMultiplier {
			previewSpeed = chat.ResolveEffectiveSpeed(baseSpeed, previewSpeed)
		}
		SynthesizeAndPlayPreview(
			session,
			sampleEntry.Text,
			selectedVoice,
			previewSpeed,
			previewBtn,
			onStatus,
		)
	})
	previewBtn.Importance = widget.HighImportance

	bottomControls := container.NewVBox(
		widget.NewSeparator(),
		container.NewBorder(nil, nil, widget.NewLabelWithStyle(speedTitle, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), speedLabel, speedSlider),
		widget.NewLabelWithStyle("Preview Sample Text:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		sampleEntry,
		previewBtn,
	)

	content := container.NewBorder(
		container.NewVBox(selectedHeader, widget.NewSeparator()),
		bottomControls,
		nil,
		nil,
		voiceScroll,
	)

	dlg := dialog.NewCustomConfirm(title, "Save", "Cancel", content, func(confirmed bool) {
		if !confirmed {
			return
		}
		if onSave != nil {
			onSave(selectedVoice, float32(speedSlider.Value))
		}
	}, w)
	dlg.Resize(fyne.NewSize(580, 540))
	dlg.Show()
}

// SynthesizeAndPlayPreview synthesizes sample text with the given voice and speed and plays it through the session audio player.
func SynthesizeAndPlayPreview(
	session *app.Session,
	text string,
	voice string,
	speed float32,
	previewBtn *widget.Button,
	onStatus func(msg string),
) {
	reportStatus := func(msg string) {
		if onStatus != nil {
			fyne.Do(func() {
				onStatus(msg)
			})
		}
	}

	if session == nil {
		reportStatus("TTS session not initialized.")
		return
	}
	eng := session.Engine()
	if eng == nil {
		reportStatus("TTS engine not loaded.")
		return
	}

	player := session.Player()
	if previewBtn != nil {
		previewBtn.Disable()
	}
	reportStatus(fmt.Sprintf("Synthesizing preview with '%s'...", voice))

	go func() {
		t0 := time.Now()
		if player != nil {
			player.ResetPanic()
			if q := session.Queue(); q != nil && (q.IsPaused() || q.IsMicPaused()) {
				player.Pause()
			}
		}

		if streamEng, ok := eng.(tts.StreamingEngine); ok {
			startedPlaying := false
			type previewChunk struct {
				samples []float32
				rate    int
			}
			var preBufferChunks []previewChunk
			preBufferSamples := 0
			preBufferSR := 24000
			var ttfa time.Duration

			err := streamEng.SynthesizeStream(text, voice, speed, func(samples []float32, sampleRate int) bool {
				if len(samples) == 0 {
					return true
				}
				if sampleRate > 0 {
					preBufferSR = sampleRate
				}
				minPreBufferSamples := preBufferSR * 9 / 10
				if !startedPlaying {
					preBufferChunks = append(preBufferChunks, previewChunk{samples: samples, rate: sampleRate})
					preBufferSamples += len(samples)
					if preBufferSamples >= minPreBufferSamples {
						startedPlaying = true
						ttfa = time.Since(t0)
						reportStatus(fmt.Sprintf("First audio in %v — playing preview...", ttfa.Round(time.Millisecond)))
						if player != nil {
							for _, ch := range preBufferChunks {
								player.MarkSentenceBoundary()
								_ = player.Play(ch.samples, ch.rate)
							}
						}
						preBufferChunks = nil
					}
					return true
				}
				if player != nil {
					player.MarkSentenceBoundary()
					_ = player.Play(samples, sampleRate)
				}
				return true
			})
			totalDur := time.Since(t0)
			if !startedPlaying && len(preBufferChunks) > 0 {
				ttfa = totalDur
				if player != nil && err == nil {
					for _, ch := range preBufferChunks {
						player.MarkSentenceBoundary()
						_ = player.Play(ch.samples, ch.rate)
					}
				}
			}
			fyne.Do(func() {
				if previewBtn != nil {
					previewBtn.Enable()
				}
				if err != nil {
					if onStatus != nil {
						onStatus(fmt.Sprintf("Synthesis failed: %v", err))
					}
					return
				}
				if onStatus != nil {
					onStatus(fmt.Sprintf("Synthesized in %v (first audio %v). Playing preview...", totalDur.Round(time.Millisecond), ttfa.Round(time.Millisecond)))
				}
			})
			return
		}

		samples, sampleRate, err := eng.Synthesize(text, voice, speed)
		dur := time.Since(t0)

		fyne.Do(func() {
			if previewBtn != nil {
				previewBtn.Enable()
			}
			if err != nil {
				if onStatus != nil {
					onStatus(fmt.Sprintf("Synthesis failed: %v", err))
				}
				return
			}

			if onStatus != nil {
				onStatus(fmt.Sprintf("Synthesized in %v. Playing preview...", dur.Round(time.Millisecond)))
			}
			if player != nil {
				player.MarkSentenceBoundary()
				_ = player.Play(samples, sampleRate)
			}
		})
	}()
}

// FormatPermittedVoicesSummary returns a human-readable summary of how many voices in the active model families are permitted for auto-assignment.
func FormatPermittedVoicesSummary(enabledModels []string, disabledVoices []string) string {
	all := tts.VoiceIDsForModels(enabledModels)
	if len(all) == 0 {
		all = tts.VoiceIDsForModels([]string{tts.ModelSupertonic})
	}
	permitted := chat.FilterPermittedVoices(all, disabledVoices)
	fem, masc, _ := chat.SplitVoicePoolByGender(permitted)
	if len(permitted) == len(all) {
		return fmt.Sprintf("All %d voices permitted (%dF / %dM)", len(all), len(fem), len(masc))
	}
	return fmt.Sprintf("%d of %d voices permitted (%dF / %dM)", len(permitted), len(all), len(fem), len(masc))
}

// ShowPermittedVoicesDialog opens a modal dialog allowing the user to check/uncheck which voices are permitted for automatic chatter voice assignment.
func ShowPermittedVoicesDialog(
	w fyne.Window,
	session *app.Session,
	enabledModels []string,
	initialDisabled []string,
	onSave func(disabledVoices []string),
	onStatus func(msg string),
) {
	groups := BuildVoiceGroupsForModels(enabledModels, "")
	disabledSet := make(map[string]bool, len(initialDisabled))
	for _, d := range initialDisabled {
		if k := chat.CanonicalVoicePoolKey(d); k != "" {
			disabledSet[k] = true
		}
	}

	type checkItem struct {
		voiceID string
		check   *widget.Check
	}
	var items []checkItem
	var syncingChecks bool

	summaryLbl := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	updateSummary := func() {
		var curDisabled []string
		allIDs := make([]string, 0, len(items))
		for _, it := range items {
			allIDs = append(allIDs, it.voiceID)
			if !it.check.Checked {
				curDisabled = append(curDisabled, it.voiceID)
			}
		}
		permitted := chat.FilterPermittedVoices(allIDs, curDisabled)
		fem, masc, _ := chat.SplitVoicePoolByGender(permitted)
		summaryLbl.SetText(fmt.Sprintf("Permitted: %d of %d voices (%d Feminine, %d Masculine)", len(permitted), len(allIDs), len(fem), len(masc)))
	}

	listBox := container.NewVBox()
	for _, grp := range groups {
		hdr := widget.NewLabelWithStyle(grp.ShortName, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		listBox.Add(hdr)

		for _, vo := range grp.Voices {
			vid := vo.ID
			key := chat.CanonicalVoicePoolKey(vid)
			genderTag := "Neutral"
			switch chat.ClassifyVoiceGender(vid) {
			case chat.GenderFeminine:
				genderTag = "Feminine"
			case chat.GenderMasculine:
				genderTag = "Masculine"
			}

			ck := widget.NewCheck(fmt.Sprintf("%s  [%s]", vo.Label, genderTag), func(_ bool) {
				if syncingChecks {
					return
				}
				updateSummary()
			})
			ck.SetChecked(!disabledSet[key])
			items = append(items, checkItem{voiceID: vid, check: ck})

			var prevBtn *widget.Button
			prevBtn = widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() {
				previewSpeed := float32(1.0)
				if session != nil && session.Config() != nil && session.Config().GlobalChatRules.DefaultSpeed > 0 {
					previewSpeed = session.Config().GlobalChatRules.DefaultSpeed
				}
				SynthesizeAndPlayPreview(session, defaultPreviewSampleText, vid, previewSpeed, prevBtn, onStatus)
			})
			row := container.NewBorder(nil, nil, nil, prevBtn, ck)
			listBox.Add(row)
		}
		listBox.Add(widget.NewSeparator())
	}

	updateSummary()

	selectAllBtn := widget.NewButton("Select All", func() {
		syncingChecks = true
		for _, it := range items {
			it.check.SetChecked(true)
		}
		syncingChecks = false
		updateSummary()
	})
	deselectAllBtn := widget.NewButton("Deselect All", func() {
		syncingChecks = true
		for _, it := range items {
			it.check.SetChecked(false)
		}
		syncingChecks = false
		updateSummary()
	})

	topBar := container.NewBorder(
		nil,
		nil,
		nil,
		container.NewHBox(selectAllBtn, deselectAllBtn),
		summaryLbl,
	)

	scroll := container.NewVScroll(listBox)
	scroll.SetMinSize(fyne.NewSize(520, 360))

	desc := widget.NewLabel("Uncheck any voices you want to reserve (e.g. for your own alerts or VIPs) so they are never picked automatically for random chatters:")
	desc.Wrapping = fyne.TextWrapWord

	content := container.NewBorder(
		container.NewVBox(desc, topBar, widget.NewSeparator()),
		nil,
		nil,
		nil,
		scroll,
	)

	dlg := dialog.NewCustomConfirm("Permitted Chatter Voices", "Save", "Cancel", content, func(confirmed bool) {
		if !confirmed {
			return
		}
		var disabled []string
		for _, it := range items {
			if !it.check.Checked {
				disabled = append(disabled, it.voiceID)
			}
		}
		if onSave != nil {
			onSave(disabled)
		}
	}, w)
	dlg.Resize(fyne.NewSize(580, 500))
	dlg.Show()
}
