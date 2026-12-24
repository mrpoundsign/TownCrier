package ui

import (
	"context"
	"fmt"
	"image/color"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

const defaultPreviewSampleText = "Hello! I am reading your livestream chat with natural neural speech."

const (
	voiceGenderFilterAll      = "All Genders"
	voiceGenderLabelFeminine  = "Feminine"
	voiceGenderLabelMasculine = "Masculine"
	voiceGenderLabelNeutral   = "Neutral"
)

var voiceGenderFilterOptions = []string{
	voiceGenderFilterAll,
	voiceGenderLabelFeminine,
	voiceGenderLabelMasculine,
	voiceGenderLabelNeutral,
}

func voiceGenderLabel(g chat.VoiceGender) string {
	switch g {
	case chat.GenderFeminine:
		return voiceGenderLabelFeminine
	case chat.GenderMasculine:
		return voiceGenderLabelMasculine
	default:
		return voiceGenderLabelNeutral
	}
}

func voiceGenderPillColors(g chat.VoiceGender) (fill, border, fg color.NRGBA) {
	switch g {
	case chat.GenderFeminine:
		return color.NRGBA{R: 0x3B, G: 0x28, B: 0x66, A: 0xFF},
			color.NRGBA{R: 0x8B, G: 0x5C, B: 0xF6, A: 0xAA},
			color.NRGBA{R: 0xE9, G: 0xD5, B: 0xFF, A: 0xFF}
	case chat.GenderMasculine:
		return color.NRGBA{R: 0x1E, G: 0x3A, B: 0x5F, A: 0xFF},
			color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xAA},
			color.NRGBA{R: 0xBF, G: 0xDB, B: 0xFE, A: 0xFF}
	default:
		return color.NRGBA{R: 0x33, G: 0x41, B: 0x55, A: 0xFF},
			color.NRGBA{R: 0x64, G: 0x74, B: 0x8B, A: 0xCC},
			color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF}
	}
}

func newVoiceGenderPill(g chat.VoiceGender) fyne.CanvasObject {
	fill, border, fg := voiceGenderPillColors(g)
	bg := canvas.NewRectangle(fill)
	bg.CornerRadius = 10
	bg.StrokeColor = border
	bg.StrokeWidth = 1
	bg.SetMinSize(fyne.NewSize(88, 24))

	lbl := canvas.NewText(voiceGenderLabel(g), fg)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 12.5
	lbl.Alignment = fyne.TextAlignCenter

	return container.NewCenter(container.NewStack(bg, newPaddingBox(10, 4, 10, 4, container.NewCenter(lbl))))
}

type voiceSearchIndex struct {
	tags      map[string]bool
	nameWords []string
	fullText  string
}

var exactVoiceLocaleCodes = map[string]bool{
	"us": true, "uk": true, "gb": true, "en": true,
	"ja": true, "jp": true, "es": true, "fr": true,
	"hi": true, "it": true, "pt": true, "br": true,
	"zh": true, "cn": true,
}

func splitAlphaNumWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func voiceLocaleKeywords(voiceID, label string) []string {
	id := strings.ToLower(strings.TrimSpace(voiceID))
	var kw []string

	if blend, ok := tts.CustomVoiceBlendByID(id); ok {
		kw = append(kw, "custom", "blend")
		if fam := strings.ToLower(strings.TrimSpace(blend.Family)); fam != "" {
			kw = append(kw, splitAlphaNumWords(fam)...)
		}
		if strings.TrimSpace(blend.VoiceA) != "" && !tts.IsCustomBlendVoiceID(blend.VoiceA) {
			kw = append(kw, voiceLocaleKeywords(blend.VoiceA, tts.VoiceDisplayName(blend.VoiceA))...)
		}
		if strings.TrimSpace(blend.VoiceB) != "" && !tts.IsCustomBlendVoiceID(blend.VoiceB) {
			kw = append(kw, voiceLocaleKeywords(blend.VoiceB, tts.VoiceDisplayName(blend.VoiceB))...)
		}
		return kw
	}

	switch {
	case id == "af" || strings.HasPrefix(id, "af_") || strings.HasPrefix(id, "am_"):
		kw = append(kw, "us", "en", "en-us", "english", "american")
	case strings.HasPrefix(id, "bf_") || strings.HasPrefix(id, "bm_"):
		kw = append(kw, "uk", "gb", "en", "en-gb", "british", "english")
	case strings.HasPrefix(id, "kokoro_intl:"):
		code := strings.TrimPrefix(id, "kokoro_intl:")
		switch {
		case strings.HasPrefix(code, "ef_") || strings.HasPrefix(code, "em_"):
			kw = append(kw, "es", "spanish", "espanol")
		case strings.HasPrefix(code, "ff_") || strings.HasPrefix(code, "fm_"):
			kw = append(kw, "fr", "french", "francais")
		case strings.HasPrefix(code, "hf_") || strings.HasPrefix(code, "hm_"):
			kw = append(kw, "hi", "hindi", "indian")
		case strings.HasPrefix(code, "if_") || strings.HasPrefix(code, "im_"):
			kw = append(kw, "it", "italian", "italiano")
		case strings.HasPrefix(code, "jf_") || strings.HasPrefix(code, "jm_"):
			kw = append(kw, "ja", "jp", "japanese")
		case strings.HasPrefix(code, "pf_") || strings.HasPrefix(code, "pm_"):
			kw = append(kw, "pt", "br", "portuguese")
		case strings.HasPrefix(code, "zf_") || strings.HasPrefix(code, "zm_"):
			kw = append(kw, "zh", "cn", "mandarin", "chinese")
		}
	case strings.HasPrefix(id, "supertonic:") ||
		strings.HasPrefix(id, "kitten_mini:") ||
		strings.HasPrefix(id, "kitten_nano:") ||
		strings.HasPrefix(id, "piper:"):
		kw = append(kw, "en", "english")
	}

	labelWords := splitAlphaNumWords(label)
	for _, w := range labelWords {
		switch w {
		case "us":
			kw = append(kw, "us", "en", "american")
		case "uk":
			kw = append(kw, "uk", "gb", "en", "british")
		}
	}
	return kw
}

func buildVoiceSearchIndex(voiceID, label, familyShortName string, gender chat.VoiceGender) voiceSearchIndex {
	tagsList := voiceLocaleKeywords(voiceID, label)
	tags := make(map[string]bool, len(tagsList)+6)
	for _, t := range tagsList {
		if t != "" {
			tags[t] = true
		}
	}
	switch gender {
	case chat.GenderFeminine:
		tags["feminine"] = true
		tags["female"] = true
	case chat.GenderMasculine:
		tags["masculine"] = true
		tags["male"] = true
	default:
		tags["neutral"] = true
	}
	for _, fw := range splitAlphaNumWords(familyShortName) {
		tags[fw] = true
	}

	namePart := label
	if before, _, ok := strings.Cut(label, "—"); ok {
		namePart = before
	}
	nameWords := append(splitAlphaNumWords(namePart), splitAlphaNumWords(voiceID)...)

	allTags := make([]string, 0, len(tags))
	for t := range tags {
		allTags = append(allTags, t)
	}
	slices.Sort(allTags)

	fullText := strings.ToLower(label + " " + voiceID + " " + familyShortName + " " + strings.Join(allTags, " "))
	return voiceSearchIndex{
		tags:      tags,
		nameWords: nameWords,
		fullText:  fullText,
	}
}

func matchesVoiceFilter(idx voiceSearchIndex, genderLabel, query, genderFilter string) bool {
	if genderFilter != "" && genderFilter != voiceGenderFilterAll && genderLabel != genderFilter {
		return false
	}
	fields := strings.FieldsSeq(strings.ToLower(strings.TrimSpace(query)))
	for tok := range fields {
		if exactVoiceLocaleCodes[tok] {
			if !idx.tags[tok] && !voiceWordsHavePrefix(idx.nameWords, tok) {
				return false
			}
			continue
		}
		if len(tok) <= 2 {
			if idx.tags[tok] || voiceWordsHavePrefix(idx.nameWords, tok) || hasMapKeyPrefix(idx.tags, tok) {
				continue
			}
			return false
		}
		if !strings.Contains(idx.fullText, tok) {
			return false
		}
	}
	return true
}

func voiceWordsHavePrefix(words []string, prefix string) bool {
	for _, w := range words {
		if strings.HasPrefix(w, prefix) {
			return true
		}
	}
	return false
}

func hasMapKeyPrefix(tags map[string]bool, prefix string) bool {
	for k := range tags {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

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

// FormatPitchSemitones formats a pitch shift in semitones concisely (e.g. "0 st", "+3 st", "-2.5 st").
func FormatPitchSemitones(st float32) string {
	clamped := audio.ClampPitchSemitones(st)
	if clamped == 0 {
		return "0 st"
	}
	rounded := math.Round(float64(clamped)*10) / 10
	if math.Abs(rounded-math.Round(rounded)) < 0.05 {
		return fmt.Sprintf("%+.0f st", rounded)
	}
	return fmt.Sprintf("%+.1f st", rounded)
}

// FormatVoiceSpeedSummary formats a voice ID and speed multiplier for inline display next to an Edit button.
func FormatVoiceSpeedSummary(voiceID string, speed float32) string {
	return FormatVoiceSpeedPitchSummary(voiceID, speed, 0)
}

// FormatVoiceSpeedPitchSummary formats a voice ID, speed multiplier, and optional pitch offset in semitones.
func FormatVoiceSpeedPitchSummary(voiceID string, speed float32, pitch float32) string {
	id := tts.VoiceIDFromLabel(voiceID)
	if speed <= 0 {
		speed = 1.0
	}
	base := fmt.Sprintf("%s  •  %.2fx", cleanVoiceDisplayName(tts.VoiceDisplayName(id)), speed)
	if p := audio.ClampPitchSemitones(pitch); p != 0 {
		return base + "  •  " + FormatPitchSemitones(p)
	}
	return base
}

// FormatChatterVoiceSpeedSummary formats a chatter's voice ID, per-user speed multiplier, and resulting effective speed.
func FormatChatterVoiceSpeedSummary(voiceID string, multiplier float32, baseSpeed float32) string {
	return FormatChatterVoiceSpeedPitchSummary(voiceID, multiplier, baseSpeed, 0, 0)
}

// FormatChatterVoiceSpeedPitchSummary formats a chatter's voice ID, speed multiplier, and optional pitch offset.
func FormatChatterVoiceSpeedPitchSummary(voiceID string, multiplier float32, baseSpeed float32, pitchOffset float32, basePitch float32) string {
	id := tts.VoiceIDFromLabel(voiceID)
	if multiplier <= 0 {
		multiplier = 1.0
	}
	eff := chat.ResolveEffectiveSpeed(baseSpeed, multiplier)
	var out string
	if math.Abs(float64(eff-multiplier)) >= 0.005 {
		out = fmt.Sprintf("%s  •  %.2fx (%.2fx effective)", tts.VoiceDisplayName(id), multiplier, eff)
	} else {
		out = fmt.Sprintf("%s  •  %.2fx", tts.VoiceDisplayName(id), multiplier)
	}
	off := audio.ClampPitchSemitones(pitchOffset)
	effPitch := chat.ResolveEffectivePitch(basePitch, off)
	if off != 0 {
		if math.Abs(float64(effPitch-off)) >= 0.05 {
			out += fmt.Sprintf("  •  %s (%s effective)", FormatPitchSemitones(off), FormatPitchSemitones(effPitch))
		} else {
			out += "  •  " + FormatPitchSemitones(off)
		}
	}
	return out
}

// VoiceSpeedField provides an inline summary label and an Edit button that opens the Voice/Speed/Pitch dialog.
type VoiceSpeedField struct {
	Container  *fyne.Container
	OriginSlot *fyne.Container
	Label      *widget.Label
	EditBtn    *widget.Button

	window             fyne.Window
	session            *app.Session
	dialogTitle        string
	voiceID            string
	speed              float32
	pitch              float32
	showPitch          bool
	baseSpeedFn        func() float32
	basePitchFn        func() float32
	onChanged          func(voiceID string, speed float32)
	onChangedWithPitch func(voiceID string, speed, pitch float32)
	onStatus           func(msg string)
}

func resolveInitialVoiceID(session *app.Session, voiceID string) string {
	if strings.TrimSpace(voiceID) == "" && session != nil {
		cfg := session.ConfigSnapshot()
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

func (f *VoiceSpeedField) effectiveBasePitch() float32 {
	if f.basePitchFn == nil {
		return 0
	}
	return audio.ClampPitchSemitones(f.basePitchFn())
}

func (f *VoiceSpeedField) summaryText() string {
	if baseSpd, isMult := f.effectiveBaseSpeed(); isMult {
		return FormatChatterVoiceSpeedPitchSummary(f.voiceID, f.speed, baseSpd, f.pitch, f.effectiveBasePitch())
	}
	return FormatVoiceSpeedPitchSummary(f.voiceID, f.speed, f.pitch)
}

// SetBaseSpeedProvider configures the field to treat Speed() as a per-user multiplier on top of the returned base speed.
func (f *VoiceSpeedField) SetBaseSpeedProvider(fn func() float32) {
	f.baseSpeedFn = fn
	if f.Label != nil {
		f.Label.SetText(f.summaryText())
		f.Label.Refresh()
	}
}

// SetBasePitchProvider configures the field to treat Pitch() as an additive per-user offset on top of the returned base pitch.
func (f *VoiceSpeedField) SetBasePitchProvider(fn func() float32) {
	f.basePitchFn = fn
	if f.Label != nil {
		f.Label.SetText(f.summaryText())
		f.Label.Refresh()
	}
}

func familyOriginBadge(session *app.Session, familyID string) fyne.CanvasObject {
	cfg, conn, info := sessionRemoteStatus(session)
	if isTTSFamilyRemote(cfg, conn, info, familyID) {
		return newOriginBadgePill(originRemote, "Remote")
	}
	return newOriginBadgePill(originLocal, "Local")
}

func filterEnabledModelsForRemote(session *app.Session, models []string) []string {
	cfg, conn, info := sessionRemoteStatus(session)
	strict, allowed := effectiveRemoteAllowedTTSSet(cfg, conn, info)
	if !strict {
		return models
	}
	filtered := make([]string, 0, len(tts.AllModelFamilies))
	for _, spec := range tts.AllModelFamilies {
		if allowed[canonicalRemoteTTSFamily(spec.ID)] {
			filtered = append(filtered, spec.ID)
		}
	}
	return filtered
}

func (f *VoiceSpeedField) refreshOriginBadge() {
	if f == nil || f.OriginSlot == nil {
		return
	}
	fam := tts.VoiceFamily(f.voiceID)
	f.OriginSlot.Objects = []fyne.CanvasObject{familyOriginBadge(f.session, fam)}
	f.OriginSlot.Refresh()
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
	f := NewVoiceSpeedPitchField(w, session, dialogTitle, initialVoice, initialSpeed, 0, nil, onStatus)
	f.showPitch = false
	f.onChanged = onChanged
	return f
}

// NewVoiceSpeedPitchField creates an inline voice, speed, and pitch display paired with an Edit button.
func NewVoiceSpeedPitchField(
	w fyne.Window,
	session *app.Session,
	dialogTitle string,
	initialVoice string,
	initialSpeed float32,
	initialPitch float32,
	onChanged func(voiceID string, speed, pitch float32),
	onStatus func(msg string),
) *VoiceSpeedField {
	if initialSpeed <= 0 {
		initialSpeed = 1.0
	}
	canonVoice := resolveInitialVoiceID(session, initialVoice)

	f := &VoiceSpeedField{
		window:             w,
		session:            session,
		dialogTitle:        dialogTitle,
		voiceID:            canonVoice,
		speed:              initialSpeed,
		pitch:              audio.ClampPitchSemitones(initialPitch),
		showPitch:          true,
		onChangedWithPitch: onChanged,
		onStatus:           onStatus,
	}

	f.OriginSlot = container.NewHBox()
	f.Label = widget.NewLabel(f.summaryText())
	f.Label.TextStyle = fyne.TextStyle{Bold: true}
	f.Label.Truncation = fyne.TextTruncateEllipsis
	f.refreshOriginBadge()

	f.EditBtn = widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		var enabledModels []string
		if f.session != nil {
			enabledModels = f.session.ConfigSnapshot().TTS.EffectiveEnabledModels()
		}
		baseSpd, isMult := f.effectiveBaseSpeed()
		basePitch := f.effectiveBasePitch()
		showVoiceSpeedDialogInternal(
			f.window,
			f.session,
			enabledModels,
			true,
			isMult,
			f.showPitch,
			baseSpd,
			basePitch,
			"",
			f.dialogTitle,
			f.voiceID,
			f.speed,
			f.pitch,
			func(newVoiceID string, newSpeed, newPitch float32) {
				f.SetVoiceSpeedPitch(newVoiceID, newSpeed, newPitch)
				if f.onChangedWithPitch != nil {
					f.onChangedWithPitch(f.voiceID, f.speed, f.pitch)
				}
				if f.onChanged != nil {
					f.onChanged(f.voiceID, f.speed)
				}
			},
			f.onStatus,
		)
	})

	f.Container = container.NewBorder(nil, nil, f.OriginSlot, f.EditBtn, f.Label)
	return f
}

// SetVoiceAndSpeed updates the field's current voice ID and speed and refreshes its summary label.
func (f *VoiceSpeedField) SetVoiceAndSpeed(voiceID string, speed float32) {
	f.SetVoiceSpeedPitch(voiceID, speed, f.pitch)
}

// SetVoiceSpeedPitch updates the field's current voice ID, speed, and pitch and refreshes its summary label.
func (f *VoiceSpeedField) SetVoiceSpeedPitch(voiceID string, speed, pitch float32) {
	if speed <= 0 {
		speed = 1.0
	}
	f.voiceID = resolveInitialVoiceID(f.session, voiceID)
	f.speed = speed
	f.pitch = audio.ClampPitchSemitones(pitch)
	if f.Label != nil {
		f.Label.SetText(f.summaryText())
		f.Label.Refresh()
	}
	f.refreshOriginBadge()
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

// Pitch returns the currently selected pitch offset in semitones [-12, +12].
func (f *VoiceSpeedField) Pitch() float32 {
	return audio.ClampPitchSemitones(f.pitch)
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
	ShowVoiceSpeedDialogOnOutput(w, session, "", title, initialVoice, initialSpeed, onSave, onStatus)
}

// ShowVoiceSpeedPitchDialog opens the voice, speed, and pitch modal dialog on the primary audio output.
func ShowVoiceSpeedPitchDialog(
	w fyne.Window,
	session *app.Session,
	title string,
	initialVoice string,
	initialSpeed float32,
	initialPitch float32,
	onSave func(voiceID string, speed, pitch float32),
	onStatus func(msg string),
) {
	ShowVoiceSpeedPitchDialogOnOutput(w, session, "", title, initialVoice, initialSpeed, initialPitch, onSave, onStatus)
}

// ShowVoiceSpeedDialogOnOutput opens the voice & speed dialog and routes voice previews
// through outputID (empty = primary Audio Output).
func ShowVoiceSpeedDialogOnOutput(
	w fyne.Window,
	session *app.Session,
	outputID string,
	title string,
	initialVoice string,
	initialSpeed float32,
	onSave func(voiceID string, speed float32),
	onStatus func(msg string),
) {
	var enabledModels []string
	if session != nil {
		enabledModels = session.ConfigSnapshot().TTS.EffectiveEnabledModels()
	}
	showVoiceSpeedDialogInternal(w, session, enabledModels, true, false, false, 1.0, 0, outputID, title, initialVoice, initialSpeed, 0, func(voiceID string, speed, _ float32) {
		if onSave != nil {
			onSave(voiceID, speed)
		}
	}, onStatus)
}

// ShowVoiceSpeedPitchDialogOnOutput opens the voice, speed, and pitch dialog and routes voice previews
// through outputID (empty = primary Audio Output).
func ShowVoiceSpeedPitchDialogOnOutput(
	w fyne.Window,
	session *app.Session,
	outputID string,
	title string,
	initialVoice string,
	initialSpeed float32,
	initialPitch float32,
	onSave func(voiceID string, speed, pitch float32),
	onStatus func(msg string),
) {
	var enabledModels []string
	if session != nil {
		enabledModels = session.ConfigSnapshot().TTS.EffectiveEnabledModels()
	}
	showVoiceSpeedDialogInternal(w, session, enabledModels, true, false, true, 1.0, 0, outputID, title, initialVoice, initialSpeed, initialPitch, onSave, onStatus)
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
	showVoiceSpeedDialogInternal(w, session, allowedModels, false, false, false, 1.0, 0, "", title, initialVoice, initialSpeed, 0, func(voiceID string, speed, _ float32) {
		if onSave != nil {
			onSave(voiceID, speed)
		}
	}, onStatus)
}

type voicePickerFlatItem struct {
	isHeader  bool
	showSep   bool
	familyID  string
	shortName string

	id          string
	label       string
	gender      chat.VoiceGender
	genderLabel string
	searchIdx   voiceSearchIndex
}

type voicePickerRowWidget struct {
	widget.BaseWidget
	session    *app.Session
	root       *fyne.Container
	headerWrap *fyne.Container
	sep        *widget.Separator
	hdrSlot    *fyne.Container
	itemWrap   *fyne.Container
	btn        *widget.Button
	pillBg     *canvas.Rectangle
	pillTxt    *canvas.Text
	onTap      func()
}

func newVoicePickerRowWidget(session *app.Session) *voicePickerRowWidget {
	r := &voicePickerRowWidget{session: session}
	r.sep = widget.NewSeparator()
	r.hdrSlot = container.NewHBox()
	r.headerWrap = container.NewVBox(r.sep, newPaddingBox(0, 4, 0, 2, r.hdrSlot))

	r.btn = widget.NewButtonWithIcon("", theme.RadioButtonIcon(), func() {
		if r.onTap != nil {
			r.onTap()
		}
	})
	r.btn.Alignment = widget.ButtonAlignLeading

	fill, border, fg := voiceGenderPillColors(chat.GenderNeutral)
	r.pillBg = canvas.NewRectangle(fill)
	r.pillBg.CornerRadius = 10
	r.pillBg.StrokeColor = border
	r.pillBg.StrokeWidth = 1
	r.pillBg.SetMinSize(fyne.NewSize(88, 24))
	r.pillTxt = canvas.NewText(voiceGenderLabelNeutral, fg)
	r.pillTxt.TextStyle = fyne.TextStyle{Bold: true}
	r.pillTxt.TextSize = 12.5
	r.pillTxt.Alignment = fyne.TextAlignCenter
	pill := container.NewCenter(container.NewStack(r.pillBg, newPaddingBox(10, 4, 10, 4, container.NewCenter(r.pillTxt))))
	r.itemWrap = container.NewVBox(newPaddingBox(0, 2, 10, 2, container.NewBorder(nil, nil, nil, container.NewCenter(pill), r.btn)))

	r.root = container.NewStack(r.headerWrap, r.itemWrap)
	r.ExtendBaseWidget(r)
	return r
}

func (r *voicePickerRowWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(r.root)
}

func (r *voicePickerRowWidget) Bind(it voicePickerFlatItem, selected bool, onTap func()) {
	if it.isHeader {
		r.onTap = nil
		r.itemWrap.Hide()
		if it.showSep {
			r.sep.Show()
		} else {
			r.sep.Hide()
		}
		r.hdrSlot.Objects = []fyne.CanvasObject{
			NewModelColorBadge(it.familyID, it.shortName, true),
			familyOriginBadge(r.session, it.familyID),
		}
		r.hdrSlot.Refresh()
		r.headerWrap.Show()
		r.root.Refresh()
		return
	}
	r.headerWrap.Hide()
	r.onTap = onTap
	r.btn.Text = it.label
	if selected {
		r.btn.Icon = theme.RadioButtonCheckedIcon()
		r.btn.Importance = widget.HighImportance
	} else {
		r.btn.Icon = theme.RadioButtonIcon()
		r.btn.Importance = widget.LowImportance
	}
	r.btn.Refresh()

	fill, border, fg := voiceGenderPillColors(it.gender)
	r.pillBg.FillColor = fill
	r.pillBg.StrokeColor = border
	r.pillBg.Refresh()
	r.pillTxt.Text = it.genderLabel
	r.pillTxt.Color = fg
	r.pillTxt.Refresh()
	r.itemWrap.Show()
	r.root.Refresh()
}

func showVoiceSpeedDialogInternal(
	w fyne.Window,
	session *app.Session,
	enabledModels []string,
	includeCurrentIfDisabled bool,
	isMultiplier bool,
	showPitch bool,
	baseSpeed float32,
	basePitch float32,
	outputID string,
	title string,
	initialVoice string,
	initialSpeed float32,
	initialPitch float32,
	onSave func(voiceID string, speed, pitch float32),
	onStatus func(msg string),
) {
	if w == nil {
		return
	}
	if title == "" {
		if showPitch {
			title = "Edit Voice, Speed & Pitch"
		} else {
			title = "Edit Voice & Speed"
		}
	}
	if initialSpeed <= 0 {
		initialSpeed = 1.0
	}
	if baseSpeed <= 0 {
		baseSpeed = 1.0
	}

	enabledModels = filterEnabledModelsForRemote(session, enabledModels)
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
	selectedHeader.Truncation = fyne.TextTruncateEllipsis
	selectedGenderSlot := container.NewStack()
	headerRow := container.NewBorder(nil, nil, nil, selectedGenderSlot, selectedHeader)

	type voiceIndexedGroup struct {
		familyID  string
		shortName string
		items     []voicePickerFlatItem
	}
	indexedGroups := make([]voiceIndexedGroup, 0, len(groups))
	for _, grp := range groups {
		ig := voiceIndexedGroup{
			familyID:  grp.FamilyID,
			shortName: grp.ShortName,
			items:     make([]voicePickerFlatItem, 0, len(grp.Voices)),
		}
		for _, vo := range grp.Voices {
			gender := chat.ClassifyVoiceGender(vo.ID)
			genderLbl := voiceGenderLabel(gender)
			ig.items = append(ig.items, voicePickerFlatItem{
				id:          vo.ID,
				label:       vo.Label,
				gender:      gender,
				genderLabel: genderLbl,
				searchIdx:   buildVoiceSearchIndex(vo.ID, vo.Label, grp.ShortName, gender),
			})
		}
		indexedGroups = append(indexedGroups, ig)
	}

	var visibleRows []voicePickerFlatItem
	var voiceList *VirtualList

	refreshSelectionHeader := func() {
		selectedHeader.SetText("Selected Voice: " + tts.VoiceDisplayName(selectedVoice))
		selectedGenderSlot.Objects = []fyne.CanvasObject{
			newVoiceGenderPill(chat.ClassifyVoiceGender(selectedVoice)),
		}
		selectedGenderSlot.Refresh()
	}

	voiceList = NewVirtualList(
		func() int { return len(visibleRows) },
		func() fyne.CanvasObject { return newVoicePickerRowWidget(session) },
		func(id int, obj fyne.CanvasObject) {
			if id < 0 || id >= len(visibleRows) {
				return
			}
			row, ok := obj.(*voicePickerRowWidget)
			if !ok {
				return
			}
			it := visibleRows[id]
			row.Bind(it, !it.isHeader && it.id == selectedVoice, func() {
				selectedVoice = it.id
				refreshSelectionHeader()
				voiceList.RefreshData()
			})
		},
	)
	voiceList.FallbackViewportH = 340
	voiceList.Overscan = 4
	voiceList.BottomPad = 8
	voiceList.RowGap = 1
	voiceList.ItemMetrics = func(id int, _ float32) (float32, bool) {
		if id >= 0 && id < len(visibleRows) && visibleRows[id].isHeader {
			if visibleRows[id].showSep {
				return 42, true
			}
			return 32, true
		}
		return 38, true
	}

	emptyFilterLbl := widget.NewLabelWithStyle("No voices match the current filter.", fyne.TextAlignCenter, fyne.TextStyle{})
	emptyFilterRow := newPaddingBox(0, 12, 0, 12, container.NewThemeOverride(emptyFilterLbl, sharedMutedTextTheme))
	emptyFilterRow.Hide()

	searchEntry := widget.NewEntry()
	searchEntry.SetPlaceHolder("Filter voices by name, language, or code (e.g. uk, us, ja, bella)...")
	genderSel := widget.NewSelect(voiceGenderFilterOptions, nil)
	genderSel.SetSelected(voiceGenderFilterAll)

	applyFilters := func() {
		q := searchEntry.Text
		gFilter := genderSel.Selected
		rows := visibleRows[:0]
		groupVisibleCount := 0
		for _, grp := range indexedGroups {
			var matched []voicePickerFlatItem
			for _, it := range grp.items {
				if matchesVoiceFilter(it.searchIdx, it.genderLabel, q, gFilter) {
					matched = append(matched, it)
				}
			}
			if len(matched) == 0 {
				continue
			}
			rows = append(rows, voicePickerFlatItem{
				isHeader:  true,
				showSep:   groupVisibleCount > 0,
				familyID:  grp.familyID,
				shortName: grp.shortName,
			})
			rows = append(rows, matched...)
			groupVisibleCount++
		}
		visibleRows = rows
		if len(visibleRows) == 0 {
			voiceList.RecycleAll()
			voiceList.Hide()
			emptyFilterRow.Show()
		} else {
			emptyFilterRow.Hide()
			voiceList.Show()
			voiceList.ScrollToTop()
			voiceList.RefreshData()
		}
	}
	refreshSelectionHeader()
	applyFilters()

	searchEntry.OnChanged = func(_ string) { applyFilters() }
	genderSel.OnChanged = func(_ string) { applyFilters() }

	filterBar := container.NewBorder(nil, nil, nil, genderSel, searchEntry)

	minSpacer := canvas.NewRectangle(color.Transparent)
	minSpacer.SetMinSize(fyne.NewSize(660, 340))
	voiceScroll := container.NewStack(minSpacer, newPaddingBox(2, 2, 6, 4, container.NewStack(voiceList, emptyFilterRow)))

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

	clampedInitPitch := audio.ClampPitchSemitones(initialPitch)
	formatPitchText := func(val float32) string {
		clamped := audio.ClampPitchSemitones(val)
		if isMultiplier && audio.ClampPitchSemitones(basePitch) != 0 {
			eff := chat.ResolveEffectivePitch(basePitch, clamped)
			return fmt.Sprintf("%s (Effective: %s)", FormatPitchSemitones(clamped), FormatPitchSemitones(eff))
		}
		return FormatPitchSemitones(clamped)
	}
	pitchTitle := "Pitch:"
	if isMultiplier {
		pitchTitle = "Pitch Offset:"
	}
	pitchLabel := widget.NewLabel(formatPitchText(clampedInitPitch))
	pitchSlider := widget.NewSlider(float64(audio.MinPitchSemitones), float64(audio.MaxPitchSemitones))
	pitchSlider.Step = 0.5
	pitchSlider.SetValue(float64(clampedInitPitch))
	pitchSlider.OnChanged = func(val float64) {
		pitchLabel.SetText(formatPitchText(float32(val)))
	}
	pitchResetBtn := widget.NewButton("Reset", func() {
		pitchSlider.SetValue(0)
		pitchLabel.SetText(formatPitchText(0))
	})
	pitchResetBtn.Importance = widget.LowImportance

	sampleEntry := NewScrollPassEntry()
	sampleEntry.SetText(defaultPreviewSampleText)

	var previewBtn *widget.Button
	previewBtn = widget.NewButtonWithIcon("Preview Voice", theme.MediaPlayIcon(), func() {
		previewSpeed := float32(speedSlider.Value)
		if isMultiplier {
			previewSpeed = chat.ResolveEffectiveSpeed(baseSpeed, previewSpeed)
		}
		var previewPitch float32
		if showPitch {
			previewPitch = audio.ClampPitchSemitones(float32(pitchSlider.Value))
			if isMultiplier {
				previewPitch = chat.ResolveEffectivePitch(basePitch, previewPitch)
			}
		}
		SynthesizeAndPlayPreviewWithPitchOnOutput(
			session,
			sampleEntry.Text,
			selectedVoice,
			previewSpeed,
			previewPitch,
			outputID,
			previewBtn,
			onStatus,
		)
	})
	previewBtn.Importance = widget.HighImportance

	bottomItems := []fyne.CanvasObject{
		widget.NewSeparator(),
		container.NewBorder(nil, nil, widget.NewLabelWithStyle(speedTitle, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), speedLabel, speedSlider),
	}
	if showPitch {
		bottomItems = append(bottomItems, container.NewBorder(nil, nil, widget.NewLabelWithStyle(pitchTitle, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), container.NewHBox(pitchLabel, pitchResetBtn), pitchSlider))
	}
	bottomItems = append(bottomItems,
		widget.NewLabelWithStyle("Preview Sample Text:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		sampleEntry,
		previewBtn,
	)
	bottomControls := container.NewVBox(bottomItems...)

	content := container.NewBorder(
		container.NewVBox(headerRow, filterBar, widget.NewSeparator()),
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
			var savedPitch float32
			if showPitch {
				savedPitch = audio.ClampPitchSemitones(float32(pitchSlider.Value))
			}
			onSave(selectedVoice, float32(speedSlider.Value), savedPitch)
		}
	}, w)
	dlg.Resize(fyne.NewSize(740, 700))
	dlg.Show()
}

// SynthesizeAndPlayPreview synthesizes sample text with the given voice and speed and plays it through the primary session audio player.
func SynthesizeAndPlayPreview(
	session *app.Session,
	text string,
	voice string,
	speed float32,
	previewBtn *widget.Button,
	onStatus func(msg string),
) {
	SynthesizeAndPlayPreviewWithPitchOnOutput(session, text, voice, speed, 0, "", previewBtn, onStatus)
}

// SynthesizeAndPlayPreviewWithPitch synthesizes sample text with the given voice, speed, and pitch on the primary session audio player.
func SynthesizeAndPlayPreviewWithPitch(
	session *app.Session,
	text string,
	voice string,
	speed float32,
	pitch float32,
	previewBtn *widget.Button,
	onStatus func(msg string),
) {
	SynthesizeAndPlayPreviewWithPitchOnOutput(session, text, voice, speed, pitch, "", previewBtn, onStatus)
}

// SynthesizeAndPlayPreviewOnOutput synthesizes sample text with the given voice and speed and plays it through outputID
// (empty = primary Audio Output). When a non-empty outputID fails to resolve, it fails closed without falling back to primary.
func SynthesizeAndPlayPreviewOnOutput(
	session *app.Session,
	text string,
	voice string,
	speed float32,
	outputID string,
	previewBtn *widget.Button,
	onStatus func(msg string),
) {
	SynthesizeAndPlayPreviewWithPitchOnOutput(session, text, voice, speed, 0, outputID, previewBtn, onStatus)
}

// SynthesizeAndPlayPreviewWithPitchOnOutput synthesizes sample text with the given voice, speed, and pitch offset
// in semitones and plays it through outputID (empty = primary Audio Output).
func SynthesizeAndPlayPreviewWithPitchOnOutput(
	session *app.Session,
	text string,
	voice string,
	speed float32,
	pitch float32,
	outputID string,
	previewBtn *widget.Button,
	onStatus func(msg string),
) {
	if session == nil {
		if onStatus != nil {
			onStatus("TTS session not initialized.")
		}
		return
	}
	eng := session.Engine()
	if eng == nil {
		if onStatus != nil {
			onStatus("TTS engine not loaded.")
		}
		return
	}
	bus := NewUIBus()
	reportStatus := func(msg string) {
		if onStatus != nil {
			bus.Post(func() {
				onStatus(msg)
			})
		}
	}

	cleanOut := strings.TrimSpace(outputID)
	if previewBtn != nil {
		previewBtn.Disable()
	}
	if onStatus != nil {
		onStatus(fmt.Sprintf("Synthesizing preview with '%s'...", voice))
	}

	tasks := NewTaskRunner(context.Background(), bus)
	finish := func() {
		tasks.Close()
		bus.Close()
	}
	tasks.Run(func(context.Context) UIEvent {
		var player audio.Player
		if cleanOut != "" {
			resolved, pErr := session.ResolveOutputPlayer(cleanOut)
			if pErr != nil || resolved == nil {
				return uiPostEvent{fn: func() {
					defer finish()
					if previewBtn != nil {
						previewBtn.Enable()
					}
					if onStatus != nil {
						if pErr != nil {
							onStatus(fmt.Sprintf("Audio output unavailable: %v", pErr))
						} else {
							onStatus(fmt.Sprintf("Audio output %q unavailable.", cleanOut))
						}
					}
				}}
			}
			player = resolved
		} else {
			player = session.Player()
		}

		t0 := time.Now()
		effectivePitch := audio.ClampPitchSemitones(pitch + tts.CustomBlendPitch(voice))
		if player != nil {
			player.ResetPanic()
			if q := session.Queue(); q != nil {
				if cleanOut != "" {
					q.SyncPreviewPlayerPause(player)
				} else if q.IsPaused() || q.IsMicPaused() {
					player.Pause()
				}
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
				if effectivePitch != 0 {
					sr := sampleRate
					if sr <= 0 {
						sr = preBufferSR
					}
					samples = audio.ShiftPitchSemitones(samples, sr, effectivePitch)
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
			return uiPostEvent{fn: func() {
				defer finish()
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
			}}
		}

		samples, sampleRate, err := eng.Synthesize(text, voice, speed)
		if err == nil && len(samples) > 0 && effectivePitch != 0 {
			sr := sampleRate
			if sr <= 0 {
				sr = 24000
			}
			samples = audio.ShiftPitchSemitones(samples, sr, effectivePitch)
		}
		dur := time.Since(t0)
		if err == nil && player != nil {
			player.MarkSentenceBoundary()
			_ = player.Play(samples, sampleRate)
		}

		return uiPostEvent{fn: func() {
			defer finish()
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
		}}
	})
}

// FormatPermittedVoicesSummary returns a human-readable summary of how many voices in the active model families are permitted for auto-assignment.
func FormatPermittedVoicesSummary(enabledModels []string, disabledVoices []string) string {
	all := tts.VoiceIDsForModels(enabledModels)
	if len(all) == 0 {
		all = tts.VoiceIDsForModels([]string{tts.ModelSupertonic})
	}
	permitted := chat.FilterPermittedVoices(all, disabledVoices)
	fem, masc, allPool := chat.SplitVoicePoolByGender(permitted)
	neutCount := max(0, len(allPool)-len(fem)-len(masc))
	breakdown := fmt.Sprintf("%dF / %dM", len(fem), len(masc))
	if neutCount > 0 {
		breakdown = fmt.Sprintf("%dF / %dM / %dN", len(fem), len(masc), neutCount)
	}
	if len(permitted) == len(all) {
		return fmt.Sprintf("All %d voices permitted (%s)", len(all), breakdown)
	}
	return fmt.Sprintf("%d of %d voices permitted (%s)", len(permitted), len(all), breakdown)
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
	if w == nil {
		return
	}
	enabledModels = filterEnabledModelsForRemote(session, enabledModels)
	groups := BuildVoiceGroupsForModels(enabledModels, "")
	disabledSet := make(map[string]bool, len(initialDisabled))
	for _, d := range initialDisabled {
		if k := chat.CanonicalVoicePoolKey(d); k != "" {
			disabledSet[k] = true
		}
	}

	type checkItem struct {
		voiceID     string
		genderLabel string
		searchIdx   voiceSearchIndex
		check       *widget.Check
		row         fyne.CanvasObject
	}
	type checkGroup struct {
		sep   fyne.CanvasObject
		hdr   fyne.CanvasObject
		items []*checkItem
	}
	var items []*checkItem
	var checkGroups []*checkGroup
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
		fem, masc, allPool := chat.SplitVoicePoolByGender(permitted)
		neutCount := max(0, len(allPool)-len(fem)-len(masc))
		if neutCount > 0 {
			summaryLbl.SetText(fmt.Sprintf("Permitted: %d of %d voices (%d Feminine, %d Masculine, %d Neutral)", len(permitted), len(allIDs), len(fem), len(masc), neutCount))
			return
		}
		summaryLbl.SetText(fmt.Sprintf("Permitted: %d of %d voices (%d Feminine, %d Masculine)", len(permitted), len(allIDs), len(fem), len(masc)))
	}

	listBox := container.NewVBox()
	for _, grp := range groups {
		var sep fyne.CanvasObject
		if len(checkGroups) > 0 {
			sep = widget.NewSeparator()
			listBox.Add(sep)
		}
		hdr := newPaddingBox(0, 4, 0, 2, container.NewHBox(NewModelColorBadge(grp.FamilyID, grp.ShortName, true), familyOriginBadge(session, grp.FamilyID)))
		listBox.Add(hdr)
		grpRec := &checkGroup{sep: sep, hdr: hdr}

		for _, vo := range grp.Voices {
			vid := vo.ID
			key := chat.CanonicalVoicePoolKey(vid)
			gender := chat.ClassifyVoiceGender(vid)
			genderLbl := voiceGenderLabel(gender)

			ck := widget.NewCheck(vo.Label, func(_ bool) {
				if syncingChecks {
					return
				}
				updateSummary()
			})
			ck.SetChecked(!disabledSet[key])

			genderPill := newVoiceGenderPill(gender)
			var prevBtn *widget.Button
			prevBtn = widget.NewButtonWithIcon("Preview", theme.MediaPlayIcon(), func() {
				previewSpeed := float32(1.0)
				if session != nil {
					if cfg := session.ConfigSnapshot(); cfg != nil && cfg.GlobalChatRules.DefaultSpeed > 0 {
						previewSpeed = cfg.GlobalChatRules.DefaultSpeed
					}
				}
				SynthesizeAndPlayPreview(session, defaultPreviewSampleText, vid, previewSpeed, prevBtn, onStatus)
			})
			prevBtn.Importance = widget.LowImportance
			rightControls := container.NewHBox(container.NewCenter(genderPill), prevBtn)
			row := newPaddingBox(0, 2, 10, 2, container.NewBorder(nil, nil, nil, rightControls, ck))
			listBox.Add(row)

			it := &checkItem{
				voiceID:     vid,
				genderLabel: genderLbl,
				searchIdx:   buildVoiceSearchIndex(vid, vo.Label, grp.ShortName, gender),
				check:       ck,
				row:         row,
			}
			items = append(items, it)
			grpRec.items = append(grpRec.items, it)
		}
		checkGroups = append(checkGroups, grpRec)
	}
	emptyFilterLbl := widget.NewLabelWithStyle("No voices match the current filter.", fyne.TextAlignCenter, fyne.TextStyle{})
	emptyFilterRow := newPaddingBox(0, 12, 0, 12, container.NewThemeOverride(emptyFilterLbl, sharedMutedTextTheme))
	emptyFilterRow.Hide()
	listBox.Add(emptyFilterRow)

	updateSummary()

	searchEntry := widget.NewEntry()
	searchEntry.SetPlaceHolder("Filter voices by name, language, or code (e.g. uk, us, ja, bella)...")
	genderSel := widget.NewSelect(voiceGenderFilterOptions, nil)
	genderSel.SetSelected(voiceGenderFilterAll)

	applyFilters := func() {
		q := searchEntry.Text
		gFilter := genderSel.Selected
		visibleCount := 0
		prevGroupVisible := false
		for _, grp := range checkGroups {
			anyVisible := false
			for _, it := range grp.items {
				if matchesVoiceFilter(it.searchIdx, it.genderLabel, q, gFilter) {
					it.row.Show()
					anyVisible = true
					visibleCount++
				} else {
					it.row.Hide()
				}
			}
			if anyVisible {
				grp.hdr.Show()
				if grp.sep != nil {
					if prevGroupVisible {
						grp.sep.Show()
					} else {
						grp.sep.Hide()
					}
				}
				prevGroupVisible = true
			} else {
				grp.hdr.Hide()
				if grp.sep != nil {
					grp.sep.Hide()
				}
			}
		}
		if visibleCount == 0 {
			emptyFilterRow.Show()
		} else {
			emptyFilterRow.Hide()
		}
		listBox.Refresh()
	}
	searchEntry.OnChanged = func(_ string) { applyFilters() }
	genderSel.OnChanged = func(_ string) { applyFilters() }

	selectAllBtn := widget.NewButton("Select All", func() {
		syncingChecks = true
		for _, it := range items {
			if it.row.Visible() {
				it.check.SetChecked(true)
			}
		}
		syncingChecks = false
		updateSummary()
	})
	deselectAllBtn := widget.NewButton("Deselect All", func() {
		syncingChecks = true
		for _, it := range items {
			if it.row.Visible() {
				it.check.SetChecked(false)
			}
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
	filterBar := container.NewBorder(nil, nil, nil, genderSel, searchEntry)

	scroll := newPanelVScroll(newPaddingBox(2, 2, 6, 4, listBox))
	scroll.SetMinSize(fyne.NewSize(660, 380))

	desc := widget.NewLabel("Uncheck any voices you want to reserve (e.g. for your own alerts or VIPs) so they are never picked automatically for random chatters:")
	desc.Wrapping = fyne.TextWrapWord

	content := container.NewBorder(
		container.NewVBox(desc, topBar, filterBar, widget.NewSeparator()),
		widget.NewSeparator(),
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
	dlg.Resize(fyne.NewSize(740, 620))
	dlg.Show()
}

// ShowAutoBlendsDialog opens a modal dialog listing all generated pre-compiled auto-blended voices
// for the active models and exclusion rules, with search, gender filtering, and audio preview.
func ShowAutoBlendsDialog(
	w fyne.Window,
	session *app.Session,
	enabledModels []string,
	disabledVoices []string,
	count int,
	onStatus func(msg string),
) {
	if w == nil {
		return
	}

	blends := tts.GenerateAutoBlends(enabledModels, disabledVoices, count)
	actualCount, ramMB, diskMB := tts.EstimateAutoBlendFootprint(enabledModels, disabledVoices, count)

	type blendItem struct {
		genderLabel string
		searchIdx   voiceSearchIndex
		row         fyne.CanvasObject
	}
	type blendGroup struct {
		sep   fyne.CanvasObject
		hdr   fyne.CanvasObject
		items []*blendItem
	}

	var femCount, mascCount, neutCount int
	var kokoroBlends, supertonicBlends []int
	for idx, b := range blends {
		switch strings.ToLower(strings.TrimSpace(b.Gender)) {
		case "m":
			mascCount++
		case "n":
			neutCount++
		default:
			femCount++
		}
		switch tts.CanonicalBlendFamily(b.Family) {
		case tts.ModelSupertonic:
			supertonicBlends = append(supertonicBlends, idx)
		default:
			kokoroBlends = append(kokoroBlends, idx)
		}
	}

	summaryText := "No pre-compiled blended voices active."
	if actualCount > 0 {
		if neutCount > 0 {
			summaryText = fmt.Sprintf(
				"%d Pre-Compiled Blended Voices (%d Feminine, %d Masculine, %d Neutral) · ~%.1f MB RAM, ~%.1f MB disk",
				actualCount, femCount, mascCount, neutCount, ramMB, diskMB,
			)
		} else {
			summaryText = fmt.Sprintf(
				"%d Pre-Compiled Blended Voices (%d Feminine, %d Masculine) · ~%.1f MB RAM, ~%.1f MB disk",
				actualCount, femCount, mascCount, ramMB, diskMB,
			)
		}
	}
	summaryLbl := widget.NewLabelWithStyle(summaryText, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	listBox := container.NewVBox()
	var groups []*blendGroup

	addGroup := func(familyID, shortName string, indices []int) {
		if len(indices) == 0 {
			return
		}
		var sep fyne.CanvasObject
		if len(groups) > 0 {
			sep = widget.NewSeparator()
			listBox.Add(sep)
		}
		hdr := newPaddingBox(0, 4, 0, 2, container.NewHBox(NewModelColorBadge(familyID, shortName, true), familyOriginBadge(session, familyID)))
		listBox.Add(hdr)
		grpRec := &blendGroup{sep: sep, hdr: hdr}

		for _, idx := range indices {
			b := blends[idx]
			vid := b.ID
			gender := chat.ClassifyVoiceGender(vid)
			if gender == chat.GenderUnknown {
				switch strings.ToLower(strings.TrimSpace(b.Gender)) {
				case "m":
					gender = chat.GenderMasculine
				case "n":
					gender = chat.GenderNeutral
				default:
					gender = chat.GenderFeminine
				}
			}
			genderLbl := voiceGenderLabel(gender)

			weightBPct := int(math.Round(float64(b.WeightB) * 100))
			weightAPct := 100 - weightBPct
			title := strings.TrimPrefix(b.Name, "Auto Blend — ")
			rowText := fmt.Sprintf("%s  (%d%% / %d%%)  [%s]", title, weightAPct, weightBPct, vid)
			lbl := widget.NewLabel(rowText)
			lbl.Truncation = fyne.TextTruncateEllipsis

			genderPill := newVoiceGenderPill(gender)
			var prevBtn *widget.Button
			prevBtn = widget.NewButtonWithIcon("Preview", theme.MediaPlayIcon(), func() {
				previewSpeed := float32(1.0)
				if session != nil {
					if cfg := session.ConfigSnapshot(); cfg != nil && cfg.GlobalChatRules.DefaultSpeed > 0 {
						previewSpeed = cfg.GlobalChatRules.DefaultSpeed
					}
				}
				SynthesizeAndPlayPreview(session, defaultPreviewSampleText, vid, previewSpeed, prevBtn, onStatus)
			})
			prevBtn.Importance = widget.LowImportance
			rightControls := container.NewHBox(container.NewCenter(genderPill), prevBtn)
			row := newPaddingBox(0, 2, 10, 2, container.NewBorder(nil, nil, nil, rightControls, lbl))
			listBox.Add(row)

			searchText := fmt.Sprintf("%s %s %s %s", title, b.VoiceA, b.VoiceB, vid)
			grpRec.items = append(grpRec.items, &blendItem{
				genderLabel: genderLbl,
				searchIdx:   buildVoiceSearchIndex(vid, searchText, shortName, gender),
				row:         row,
			})
		}
		groups = append(groups, grpRec)
	}

	addGroup(tts.ModelKokoro, "Kokoro-82M", kokoroBlends)
	addGroup(tts.ModelSupertonic, "Supertonic INT8", supertonicBlends)

	emptyStateLbl := widget.NewLabelWithStyle("No pre-compiled blended voices match the current filter.", fyne.TextAlignCenter, fyne.TextStyle{})
	emptyStateRow := newPaddingBox(0, 12, 0, 12, container.NewThemeOverride(emptyStateLbl, sharedMutedTextTheme))
	if actualCount > 0 {
		emptyStateRow.Hide()
	} else {
		emptyStateLbl.SetText("Move the Pre-Compiled Blended Pool slider above 0 to generate blended chatter voices.")
	}
	listBox.Add(emptyStateRow)

	searchEntry := widget.NewEntry()
	searchEntry.SetPlaceHolder("Filter blends by voice name, model, or ID...")
	genderSel := widget.NewSelect(voiceGenderFilterOptions, nil)
	genderSel.SetSelected(voiceGenderFilterAll)

	applyFilters := func() {
		if actualCount == 0 {
			return
		}
		q := searchEntry.Text
		gFilter := genderSel.Selected
		visibleCount := 0
		prevGroupVisible := false
		for _, grp := range groups {
			anyVisible := false
			for _, it := range grp.items {
				if matchesVoiceFilter(it.searchIdx, it.genderLabel, q, gFilter) {
					it.row.Show()
					anyVisible = true
					visibleCount++
				} else {
					it.row.Hide()
				}
			}
			if anyVisible {
				grp.hdr.Show()
				if grp.sep != nil {
					if prevGroupVisible {
						grp.sep.Show()
					} else {
						grp.sep.Hide()
					}
				}
				prevGroupVisible = true
			} else {
				grp.hdr.Hide()
				if grp.sep != nil {
					grp.sep.Hide()
				}
			}
		}
		if visibleCount == 0 {
			emptyStateRow.Show()
		} else {
			emptyStateRow.Hide()
		}
		listBox.Refresh()
	}
	searchEntry.OnChanged = func(_ string) { applyFilters() }
	genderSel.OnChanged = func(_ string) { applyFilters() }

	filterBar := container.NewBorder(nil, nil, nil, genderSel, searchEntry)
	scroll := newPanelVScroll(newPaddingBox(2, 2, 6, 4, listBox))
	scroll.SetMinSize(fyne.NewSize(660, 380))

	desc := widget.NewLabel("These deterministic same-gender voice blends expand the automatic chatter voice pool without cluttering manual voice pickers:")
	desc.Wrapping = fyne.TextWrapWord

	content := container.NewBorder(
		container.NewVBox(desc, summaryLbl, filterBar, widget.NewSeparator()),
		widget.NewSeparator(),
		nil,
		nil,
		scroll,
	)

	dlg := dialog.NewCustom("Pre-Compiled Blended Voices", "Close", content, w)
	dlg.Resize(fyne.NewSize(740, 600))
	dlg.Show()
}
