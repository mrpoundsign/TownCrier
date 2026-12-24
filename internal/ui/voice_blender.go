package ui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

const (
	blendGenderAuto      = "Auto (from dominant voice)"
	blendGenderFeminine  = "Feminine"
	blendGenderMasculine = "Masculine"
	blendGenderNeutral   = "Neutral"
)

// VoiceBlenderView manages the Settings -> Text-to-Speech -> Voice Blender UI for creating,
// previewing, editing, and deleting custom blended Kokoro and Supertonic voices.
type VoiceBlenderView struct {
	window          fyne.Window
	session         *app.Session
	onStatus        func(msg string)
	onBlendsChanged func()
	onOpenPacks     func()

	bus    *UIBus
	ownBus bool
	tasks  *TaskRunner
	closed atomic.Bool

	root           *fyne.Container
	createCard     *SectionCard
	savedCard      *SectionCard
	unsupportedBox *fyne.Container
	formBox        *fyne.Container

	familySelect     *widget.Select
	familyOriginSlot *fyne.Container
	voiceASelect     *widget.Select
	voiceBSelect *widget.Select
	swapBtn      *widget.Button

	ratioSlider *widget.Slider
	ratioLabel  *widget.Label

	pitchSlider *widget.Slider
	pitchLabel  *widget.Label

	sampleEntry *ScrollPassEntry
	speedSlider *widget.Slider
	speedLabel  *widget.Label
	previewBtn  *widget.Button

	nameEntry     *ScrollPassEntry
	genderSelect  *widget.Select
	saveBtn       *widget.Button
	cancelEditBtn *widget.Button

	savedListBox     *fyne.Container
	savedList        *VirtualList
	savedSpacer      *canvas.Rectangle
	savedEmptyBox    fyne.CanvasObject
	savedBlends      []config.CustomVoiceBlend
	savedEnabledSet  map[string]bool
	savedDefaultSpd  float32

	editingID       string
	activeFamily    string
	familyLabelToID map[string]string
	familyIDToLabel map[string]string
	voiceLabelToID    map[string]string
	voiceIDToLabel    map[string]string
	previewingBlendID string
	syncing           bool
}

// NewVoiceBlenderView constructs the Voice Blender cards and binds them to session state.
func NewVoiceBlenderView(
	w fyne.Window,
	session *app.Session,
	onStatus func(msg string),
	onBlendsChanged func(),
	onOpenPacks func(),
) *VoiceBlenderView {
	vb := &VoiceBlenderView{
		window:          w,
		session:         session,
		onStatus:        onStatus,
		onBlendsChanged: onBlendsChanged,
		onOpenPacks:     onOpenPacks,
		familyLabelToID: make(map[string]string),
		familyIDToLabel: make(map[string]string),
		voiceLabelToID:  make(map[string]string),
		voiceIDToLabel:  make(map[string]string),
	}
	vb.build()
	vb.RefreshFromConfig()
	return vb
}

// Root returns the root canvas object for placement inside the Text-to-Speech sectioned panel.
func (vb *VoiceBlenderView) Root() fyne.CanvasObject {
	return vb.root
}

// SetBus attaches a shared UIBus to VoiceBlenderView.
func (vb *VoiceBlenderView) SetBus(bus *UIBus) {
	if vb == nil || bus == nil || vb.bus == bus {
		return
	}
	if vb.ownBus && vb.bus != nil {
		vb.bus.Close()
		vb.ownBus = false
	}
	vb.bus = bus
	if vb.tasks != nil {
		vb.tasks.Close()
		vb.tasks = nil
	}
}

func (vb *VoiceBlenderView) ensureBus() *UIBus {
	if vb.bus == nil {
		vb.bus = NewUIBus()
		vb.ownBus = true
	}
	return vb.bus
}

func (vb *VoiceBlenderView) ensureTasks() *TaskRunner {
	if vb.tasks == nil {
		vb.tasks = NewTaskRunner(context.Background(), vb.ensureBus())
	}
	return vb.tasks
}

// Close cancels in-flight preview/compile tasks and closes any owned bus.
func (vb *VoiceBlenderView) Close() {
	if vb == nil {
		return
	}
	vb.closed.Store(true)
	if vb.tasks != nil {
		vb.tasks.Close()
	}
	if vb.ownBus && vb.bus != nil {
		vb.bus.Close()
		vb.ownBus = false
		vb.bus = nil
	}
}

func (vb *VoiceBlenderView) setStatus(msg string) {
	if vb.onStatus != nil {
		vb.onStatus(msg)
	}
}

func (vb *VoiceBlenderView) currentConfig() *config.Config {
	if vb.session != nil {
		return vb.session.Config()
	}
	return config.DefaultConfig()
}

func (vb *VoiceBlenderView) readConfig() *config.Config {
	if vb.session != nil {
		return vb.session.ConfigSnapshot()
	}
	return config.DefaultConfig()
}

func (vb *VoiceBlenderView) build() {
	noticeLbl := widget.NewLabel("Enable Kokoro-82M or Supertonic INT8 in Model Packs & Tuning to blend custom voices.")
	noticeLbl.Wrapping = fyne.TextWrapWord
	openPacksBtn := widget.NewButton("Open Model Packs & Tuning →", func() {
		if vb.onOpenPacks != nil {
			vb.onOpenPacks()
		}
	})
	openPacksBtn.Importance = widget.HighImportance
	vb.unsupportedBox = container.NewVBox(
		NewRowCard(container.NewVBox(noticeLbl, container.NewHBox(openPacksBtn))),
	)
	vb.unsupportedBox.Hide()

	vb.familyOriginSlot = container.NewHBox()
	vb.familySelect = widget.NewSelect(nil, func(selected string) {
		if vb.syncing {
			return
		}
		fam := vb.familyLabelToID[selected]
		if fam == "" || fam == vb.activeFamily {
			return
		}
		vb.activeFamily = fam
		vb.updateFamilyOriginBadge(fam)
		vb.populateVoicesForFamily(fam, "", "")
		vb.updateRatioLabel()
	})

	vb.voiceASelect = widget.NewSelect(nil, func(_ string) {
		if vb.syncing {
			return
		}
		vb.updateRatioLabel()
	})
	vb.voiceBSelect = widget.NewSelect(nil, func(_ string) {
		if vb.syncing {
			return
		}
		vb.updateRatioLabel()
	})
	vb.swapBtn = widget.NewButtonWithIcon("Swap A <-> B", theme.ViewRefreshIcon(), func() {
		a := vb.voiceASelect.Selected
		b := vb.voiceBSelect.Selected
		if a == "" || b == "" {
			return
		}
		vb.syncing = true
		vb.voiceASelect.SetSelected(b)
		vb.voiceBSelect.SetSelected(a)
		vb.ratioSlider.SetValue(math.Round((1.0-vb.ratioSlider.Value)*20) / 20)
		vb.syncing = false
		vb.updateRatioLabel()
	})

	vb.ratioLabel = widget.NewLabelWithStyle("50% Voice A  <->  50% Voice B", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	vb.ratioSlider = widget.NewSlider(0.0, 1.0)
	vb.ratioSlider.Step = 0.05
	vb.ratioSlider.SetValue(0.5)
	vb.ratioSlider.OnChanged = func(_ float64) {
		vb.updateRatioLabel()
	}

	vb.pitchLabel = widget.NewLabel("0 st")
	vb.pitchSlider = widget.NewSlider(float64(audio.MinPitchSemitones), float64(audio.MaxPitchSemitones))
	vb.pitchSlider.Step = 0.5
	vb.pitchSlider.SetValue(0)
	vb.pitchSlider.OnChanged = func(val float64) {
		vb.pitchLabel.SetText(FormatPitchSemitones(float32(val)))
	}
	pitchResetBtn := widget.NewButton("Reset", func() {
		vb.pitchSlider.SetValue(0)
		vb.pitchLabel.SetText("0 st")
	})
	pitchResetBtn.Importance = widget.LowImportance

	vb.sampleEntry = NewScrollPassEntry()
	vb.sampleEntry.SetText(defaultPreviewSampleText)

	vb.speedLabel = widget.NewLabel("1.00x")
	vb.speedSlider = widget.NewSlider(0.5, 2.0)
	vb.speedSlider.Step = 0.05
	vb.speedSlider.SetValue(1.0)
	vb.speedSlider.OnChanged = func(val float64) {
		vb.speedLabel.SetText(fmt.Sprintf("%.2fx", val))
	}

	vb.previewBtn = widget.NewButtonWithIcon("Preview Blend", theme.MediaPlayIcon(), vb.onPreviewTapped)
	vb.previewBtn.Importance = widget.HighImportance

	vb.nameEntry = NewScrollPassEntry()
	vb.nameEntry.SetPlaceHolder("Custom voice name (e.g. Warm Narrator)")

	vb.genderSelect = widget.NewSelect([]string{
		blendGenderAuto,
		blendGenderFeminine,
		blendGenderMasculine,
		blendGenderNeutral,
	}, nil)
	vb.genderSelect.SetSelected(blendGenderAuto)

	vb.saveBtn = widget.NewButtonWithIcon("Save Custom Voice", theme.DocumentSaveIcon(), vb.onSaveTapped)
	vb.saveBtn.Importance = widget.HighImportance

	vb.cancelEditBtn = widget.NewButton("Cancel Edit", func() {
		vb.clearEditState()
	})
	vb.cancelEditBtn.Hide()

	pairRow := container.NewGridWithColumns(
		2,
		NewFormRow(74, "Voice A:", vb.voiceASelect),
		NewFormRow(74, "Voice B:", vb.voiceBSelect),
	)

	ratioBox := NewSubgroupBox(container.NewVBox(
		container.NewBorder(nil, nil, vb.ratioLabel, vb.swapBtn),
		vb.ratioSlider,
		container.NewBorder(nil, nil, widget.NewLabel("Voice Pitch:"), container.NewHBox(vb.pitchLabel, pitchResetBtn), vb.pitchSlider),
	))

	previewBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(120, "Sample Text:", vb.sampleEntry),
		container.NewBorder(
			nil,
			nil,
			widget.NewLabel("Preview Speed:"),
			vb.speedLabel,
			vb.speedSlider,
		),
		container.NewHBox(vb.previewBtn),
	))

	saveBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(120, "Voice Name:", vb.nameEntry),
		NewFormRow(120, "Gender Tag:", wrapCompactSelect(vb.genderSelect, 260)),
		container.NewHBox(vb.saveBtn, vb.cancelEditBtn),
	))

	vb.formBox = container.NewVBox(
		NewFormRow(120, "Model Family:", container.NewHBox(wrapCompactSelect(vb.familySelect, 260), vb.familyOriginSlot)),
		pairRow,
		ratioBox,
		NewSubsectionHeader("Live Blend Preview"),
		previewBox,
		NewSubsectionHeader("Save Custom Blended Voice"),
		saveBox,
	)

	createContent := container.NewVBox(vb.unsupportedBox, vb.formBox)
	vb.createCard = NewSectionCard(
		"Voice Blender",
		"Interpolate style vectors between two Kokoro or Supertonic voices to create unique custom speakers",
		createContent,
	)

	emptyLbl := widget.NewLabel("No custom blended voices saved yet. Use the Voice Blender above to mix two voices and save your own.")
	emptyLbl.Wrapping = fyne.TextWrapWord
	vb.savedEmptyBox = container.NewThemeOverride(emptyLbl, sharedMutedTextTheme)

	vb.savedList = NewVirtualList(
		func() int { return len(vb.savedBlends) },
		func() fyne.CanvasObject { return newVoiceBlendRowWidget(vb) },
		func(id int, obj fyne.CanvasObject) {
			if id < 0 || id >= len(vb.savedBlends) {
				return
			}
			if row, ok := obj.(*voiceBlendRowWidget); ok {
				b := vb.savedBlends[id]
				fam := tts.CanonicalBlendFamily(b.Family)
				row.Bind(b, vb.savedEnabledSet[fam], vb.savedDefaultSpd)
			}
		},
	)
	vb.savedList.FallbackViewportH = 320
	vb.savedList.Overscan = 2
	vb.savedList.BottomPad = 4
	vb.savedList.ItemMetrics = func(_ int, _ float32) (float32, bool) {
		return 84, false
	}
	vb.savedList.Hide()

	vb.savedSpacer = canvas.NewRectangle(color.Transparent)
	vb.savedSpacer.SetMinSize(fyne.NewSize(10, 44))

	vb.savedListBox = container.NewStack(vb.savedSpacer, vb.savedList, vb.savedEmptyBox)
	vb.savedCard = NewSectionCard(
		"Saved Custom Voices",
		"Custom blended voices appear in all voice pickers, alerts, viewer overrides, and permitted voice pools",
		vb.savedListBox,
	)

	vb.root = container.NewVBox(vb.createCard, vb.savedCard)
}

type voiceBlendRowWidget struct {
	widget.BaseWidget
	vb          *VoiceBlenderView
	root        fyne.CanvasObject
	badgeSlot   *fyne.Container
	titleLbl    *widget.Label
	subLbl      *widget.Label
	pillBg      *canvas.Rectangle
	pillTxt     *canvas.Text
	playBtn     *widget.Button
	editBtn     *widget.Button
	delBtn      *widget.Button
	blend       config.CustomVoiceBlend
	defaultSpd  float32
}

func newVoiceBlendRowWidget(vb *VoiceBlenderView) *voiceBlendRowWidget {
	r := &voiceBlendRowWidget{vb: vb}
	r.badgeSlot = container.NewHBox()
	r.titleLbl = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	r.subLbl = widget.NewLabel("")
	r.subLbl.Wrapping = fyne.TextWrapWord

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
	genderPill := container.NewCenter(container.NewStack(r.pillBg, newPaddingBox(10, 4, 10, 4, container.NewCenter(r.pillTxt))))

	r.playBtn = widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() {
		sp := r.defaultSpd
		if sp <= 0 {
			sp = 1.0
		}
		r.vb.playSavedBlendPreview(r.blend.ID, sp)
	})
	r.editBtn = widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		r.vb.startEditingBlend(r.blend)
	})
	r.delBtn = widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
		r.vb.confirmDeleteBlend(r.blend)
	})

	textCol := container.NewVBox(r.titleLbl, container.NewThemeOverride(r.subLbl, sharedSubtleTextTheme))
	actions := container.NewCenter(container.NewHBox(genderPill, r.playBtn, r.editBtn, r.delBtn))
	r.root = NewRowCard(container.NewBorder(nil, nil, container.NewCenter(r.badgeSlot), actions, textCol))
	r.ExtendBaseWidget(r)
	return r
}

func (r *voiceBlendRowWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(r.root)
}

func (r *voiceBlendRowWidget) Bind(blend config.CustomVoiceBlend, famEnabled bool, defaultSpd float32) {
	r.blend = blend
	r.defaultSpd = defaultSpd
	fam := tts.CanonicalBlendFamily(blend.Family)
	famShort := fam
	if spec, ok := tts.ModelSpecByID(fam); ok {
		famShort = spec.ShortName
	}
	pctB := int(math.Round(float64(blend.WeightB) * 100))
	pctA := 100 - pctB

	subText := fmt.Sprintf("%d%% %s + %d%% %s  •  %s",
		pctA, shortBlendBaseName(blend.VoiceA),
		pctB, shortBlendBaseName(blend.VoiceB),
		famShort)
	if p := config.ClampPitchSemitones(blend.Pitch); p != 0 {
		subText += "  •  Pitch: " + FormatPitchSemitones(p)
	}
	if !famEnabled {
		subText += "  (Enable " + famShort + " pack to synthesize)"
	}

	if r.titleLbl.Text != blend.Name {
		r.titleLbl.SetText(blend.Name)
	}
	if r.subLbl.Text != subText {
		r.subLbl.SetText(subText)
	}
	if famEnabled && r.vb.previewingBlendID != blend.ID {
		r.playBtn.Enable()
	} else {
		r.playBtn.Disable()
	}

	r.badgeSlot.Objects = []fyne.CanvasObject{
		NewModelColorBadge(fam, "", false),
		familyOriginBadge(r.vb.session, fam),
	}
	r.badgeSlot.Refresh()

	gender := resolveCustomBlendGender(blend)
	fill, border, fg := voiceGenderPillColors(gender)
	r.pillBg.FillColor = fill
	r.pillBg.StrokeColor = border
	r.pillBg.Refresh()
	r.pillTxt.Text = voiceGenderLabel(gender)
	r.pillTxt.Color = fg
	r.pillTxt.Refresh()
	r.root.Refresh()
}

func (vb *VoiceBlenderView) updateFamilyOriginBadge(fam string) {
	if vb.familyOriginSlot == nil {
		return
	}
	if strings.TrimSpace(fam) == "" {
		vb.familyOriginSlot.Objects = nil
		vb.familyOriginSlot.Refresh()
		return
	}
	vb.familyOriginSlot.Objects = []fyne.CanvasObject{familyOriginBadge(vb.session, fam)}
	vb.familyOriginSlot.Refresh()
}

// RefreshFromConfig synchronizes the available model families, base voices, and saved custom blends from config.
func (vb *VoiceBlenderView) RefreshFromConfig() {
	cfg := vb.currentConfig()
	enabled := filterEnabledModelsForRemote(vb.session, cfg.TTS.EffectiveEnabledModels())

	blendFamilies := enabledBlendFamilies(enabled)

	vb.syncing = true
	vb.familyLabelToID = make(map[string]string, len(blendFamilies))
	vb.familyIDToLabel = make(map[string]string, len(blendFamilies))
	famLabels := make([]string, 0, len(blendFamilies))
	for _, fam := range blendFamilies {
		lbl := fam
		if spec, ok := tts.ModelSpecByID(fam); ok {
			lbl = spec.ShortName
		}
		famLabels = append(famLabels, lbl)
		vb.familyLabelToID[lbl] = fam
		vb.familyIDToLabel[fam] = lbl
	}

	if len(famLabels) == 0 {
		vb.unsupportedBox.Show()
		vb.formBox.Hide()
		vb.familySelect.Options = nil
		vb.familySelect.SetSelected("")
		vb.activeFamily = ""
		vb.updateFamilyOriginBadge("")
		vb.syncing = false
	} else {
		vb.unsupportedBox.Hide()
		vb.formBox.Show()
		vb.familySelect.Options = famLabels
		targetFam := vb.activeFamily
		if targetFam == "" || !slices.Contains(blendFamilies, targetFam) {
			targetFam = blendFamilies[0]
		}
		vb.activeFamily = targetFam
		vb.familySelect.SetSelected(vb.familyIDToLabel[targetFam])
		vb.updateFamilyOriginBadge(targetFam)

		curA := vb.voiceLabelToID[vb.voiceASelect.Selected]
		curB := vb.voiceLabelToID[vb.voiceBSelect.Selected]
		vb.syncing = false
		vb.populateVoicesForFamily(targetFam, curA, curB)
		vb.updateRatioLabel()
	}

	vb.rebuildSavedList(cfg)
}

func enabledBlendFamilies(enabledModels []string) []string {
	var out []string
	seen := make(map[string]bool, 2)
	for _, m := range enabledModels {
		fam := tts.CanonicalBlendFamily(m)
		if fam != "" && !seen[fam] {
			seen[fam] = true
			out = append(out, fam)
		}
	}
	return out
}

func baseVoicesForBlendFamily(family string, enabledModels []string) []tts.VoiceOption {
	switch tts.CanonicalBlendFamily(family) {
	case tts.ModelKokoro:
		var out []tts.VoiceOption
		for _, v := range tts.KokoroVoiceCatalog {
			if v.ID == "af" {
				continue
			}
			out = append(out, v)
		}
		for _, m := range enabledModels {
			if strings.EqualFold(strings.TrimSpace(m), tts.ModelKokoroIntl) {
				out = append(out, tts.KokoroIntlVoiceCatalog...)
				break
			}
		}
		return out
	case tts.ModelSupertonic:
		return slices.Clone(tts.SupertonicVoiceCatalog)
	default:
		return nil
	}
}

func (vb *VoiceBlenderView) populateVoicesForFamily(family string, wantVoiceA string, wantVoiceB string) {
	cfg := vb.currentConfig()
	opts := baseVoicesForBlendFamily(family, filterEnabledModelsForRemote(vb.session, cfg.TTS.EffectiveEnabledModels()))

	vb.syncing = true
	defer func() { vb.syncing = false }()

	vb.voiceLabelToID = make(map[string]string, len(opts))
	vb.voiceIDToLabel = make(map[string]string, len(opts))
	labels := make([]string, len(opts))
	for i, o := range opts {
		labels[i] = o.Label
		vb.voiceLabelToID[o.Label] = o.ID
		vb.voiceIDToLabel[o.ID] = o.Label
	}

	vb.voiceASelect.Options = labels
	vb.voiceBSelect.Options = labels
	if len(labels) == 0 {
		vb.voiceASelect.SetSelected("")
		vb.voiceBSelect.SetSelected("")
		return
	}

	selA := vb.voiceIDToLabel[wantVoiceA]
	if selA == "" {
		selA = labels[0]
	}
	selB := vb.voiceIDToLabel[wantVoiceB]
	if selB == "" {
		// Pick a contrasting default voice for Voice B when initializing fresh
		for _, o := range opts {
			if o.ID != vb.voiceLabelToID[selA] && (strings.Contains(o.ID, "am_") || strings.Contains(o.ID, ":m")) {
				selB = o.Label
				break
			}
		}
		if selB == "" {
			if len(labels) > 1 {
				selB = labels[1]
			} else {
				selB = labels[0]
			}
		}
	}
	vb.voiceASelect.SetSelected(selA)
	vb.voiceBSelect.SetSelected(selB)
}

func shortBlendBaseName(voiceID string) string {
	disp := tts.VoiceDisplayName(voiceID)
	if idx := strings.Index(disp, " — "); idx > 0 {
		return strings.TrimSpace(disp[:idx])
	}
	return cleanVoiceDisplayName(disp)
}

func (vb *VoiceBlenderView) updateRatioLabel() {
	if vb.ratioLabel == nil || vb.ratioSlider == nil {
		return
	}
	voiceA := vb.voiceLabelToID[vb.voiceASelect.Selected]
	voiceB := vb.voiceLabelToID[vb.voiceBSelect.Selected]
	nameA := shortBlendBaseName(voiceA)
	nameB := shortBlendBaseName(voiceB)
	if nameA == "" {
		nameA = "Voice A"
	}
	if nameB == "" {
		nameB = "Voice B"
	}
	pctA := int(math.Round(vb.ratioSlider.Value * 100))
	pctB := 100 - pctA
	vb.ratioLabel.SetText(fmt.Sprintf("%d%% %s  <->  %d%% %s", pctA, nameA, pctB, nameB))
}

func (vb *VoiceBlenderView) currentDraftBlend() (config.CustomVoiceBlend, error) {
	fam := vb.activeFamily
	if fam == "" {
		return config.CustomVoiceBlend{}, errors.New("no blend-capable model pack enabled")
	}
	voiceA := vb.voiceLabelToID[vb.voiceASelect.Selected]
	voiceB := vb.voiceLabelToID[vb.voiceBSelect.Selected]
	if voiceA == "" || voiceB == "" {
		return config.CustomVoiceBlend{}, errors.New("select both Voice A and Voice B")
	}
	weightB := float32(math.Round((1.0-vb.ratioSlider.Value)*100) / 100)
	if weightB < 0 {
		weightB = 0
	} else if weightB > 1 {
		weightB = 1
	}
	return config.CustomVoiceBlend{
		Name:    strings.TrimSpace(vb.nameEntry.Text),
		Family:  fam,
		VoiceA:  voiceA,
		VoiceB:  voiceB,
		WeightB: weightB,
		Gender:  genderCodeFromSelection(vb.genderSelect.Selected),
		Pitch:   config.ClampPitchSemitones(float32(vb.pitchSlider.Value)),
	}, nil
}

func genderCodeFromSelection(sel string) string {
	switch sel {
	case blendGenderFeminine:
		return "f"
	case blendGenderMasculine:
		return "m"
	case blendGenderNeutral:
		return "n"
	default:
		return ""
	}
}

func genderSelectionFromCode(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "f":
		return blendGenderFeminine
	case "m":
		return blendGenderMasculine
	case "n":
		return blendGenderNeutral
	default:
		return blendGenderAuto
	}
}

func (vb *VoiceBlenderView) onPreviewTapped() {
	draft, err := vb.currentDraftBlend()
	if err != nil {
		vb.setStatus("Warning: " + err.Error())
		return
	}
	if draft.VoiceA == draft.VoiceB {
		vb.setStatus("Warning: Choose two different voices to preview a blend.")
		return
	}
	if vb.session == nil {
		vb.setStatus("TTS session not initialized.")
		return
	}
	eng := vb.session.Engine()
	if eng == nil {
		vb.setStatus("TTS engine not loaded.")
		return
	}
	sampleText := strings.TrimSpace(vb.sampleEntry.Text)
	if sampleText == "" {
		sampleText = defaultPreviewSampleText
	}
	speed := float32(vb.speedSlider.Value)
	if speed <= 0 {
		speed = 1.0
	}

	vb.previewBtn.Disable()
	vb.setStatus("Preparing blend preview...")
	player := vb.session.Player()

	vb.ensureTasks().RunLatest("blend_preview", func(context.Context) UIEvent {
		t0 := time.Now()
		if player != nil {
			player.ResetPanic()
			if q := vb.session.Queue(); q != nil && (q.IsPaused() || q.IsMicPaused()) {
				player.Pause()
			}
		}

		var (
			samples    []float32
			sampleRate int
			synthErr   error
		)
		if previewer, ok := eng.(interface {
			SynthesizeBlendPreview(config.CustomVoiceBlend, string, float32) ([]float32, int, error)
		}); ok {
			samples, sampleRate, synthErr = previewer.SynthesizeBlendPreview(draft, sampleText, speed)
		} else {
			samples, sampleRate, synthErr = eng.Synthesize(sampleText, draft.VoiceA, speed)
		}
		if synthErr == nil && len(samples) > 0 && draft.Pitch != 0 {
			sr := sampleRate
			if sr <= 0 {
				sr = 24000
			}
			samples = audio.ShiftPitchSemitones(samples, sr, draft.Pitch)
		}
		dur := time.Since(t0)
		if synthErr == nil && player != nil {
			player.MarkSentenceBoundary()
			_ = player.Play(samples, sampleRate)
		}

		return uiPostEvent{fn: func() {
			if vb.closed.Load() {
				return
			}
			vb.previewBtn.Enable()
			if synthErr != nil {
				vb.setStatus(fmt.Sprintf("Warning: Blend preview failed: %v", synthErr))
				return
			}
			vb.setStatus(fmt.Sprintf("Synthesized blend preview in %v. Playing...", dur.Round(time.Millisecond)))
		}}
	})
}

func (vb *VoiceBlenderView) playSavedBlendPreview(blendID string, speed float32) {
	if vb == nil || vb.closed.Load() || blendID == "" {
		return
	}
	if vb.session == nil {
		vb.setStatus("TTS session not initialized.")
		return
	}
	eng := vb.session.Engine()
	if eng == nil {
		vb.setStatus("TTS engine not loaded.")
		return
	}
	vb.previewingBlendID = blendID
	if vb.savedList != nil {
		vb.savedList.RefreshData()
	}
	vb.setStatus(fmt.Sprintf("Synthesizing preview with '%s'...", blendID))
	sess := vb.session
	vb.ensureTasks().RunLatest("saved_blend_preview", func(ctx context.Context) UIEvent {
		if ctx.Err() != nil {
			return nil
		}
		player := sess.Player()
		if player != nil {
			player.ResetPanic()
			if q := sess.Queue(); q != nil && (q.IsPaused() || q.IsMicPaused()) {
				player.Pause()
			}
		}
		t0 := time.Now()
		samples, sampleRate, err := eng.Synthesize(defaultPreviewSampleText, blendID, speed)
		if err == nil && len(samples) > 0 {
			if blendPitch := audio.ClampPitchSemitones(tts.CustomBlendPitch(blendID)); blendPitch != 0 {
				sr := sampleRate
				if sr <= 0 {
					sr = 24000
				}
				samples = audio.ShiftPitchSemitones(samples, sr, blendPitch)
			}
		}
		dur := time.Since(t0)
		if err == nil && ctx.Err() == nil && player != nil {
			player.MarkSentenceBoundary()
			_ = player.Play(samples, sampleRate)
		}
		return uiPostEvent{fn: func() {
			if vb.closed.Load() {
				return
			}
			if vb.previewingBlendID == blendID {
				vb.previewingBlendID = ""
				if vb.savedList != nil {
					vb.savedList.RefreshData()
				}
			}
			if err != nil {
				vb.setStatus(fmt.Sprintf("Synthesis failed: %v", err))
				return
			}
			vb.setStatus(fmt.Sprintf("Synthesized in %v. Playing preview...", dur.Round(time.Millisecond)))
		}}
	})
}

func (vb *VoiceBlenderView) onSaveTapped() {
	draft, err := vb.currentDraftBlend()
	if err != nil {
		vb.setStatus("Warning: " + err.Error())
		return
	}
	if draft.Name == "" {
		vb.setStatus("Warning: Enter a name for your custom blended voice.")
		return
	}
	if draft.VoiceA == draft.VoiceB {
		vb.setStatus("Warning: Voice A and Voice B must be different voices.")
		return
	}
	if vb.session == nil {
		return
	}

	var savedBlend config.CustomVoiceBlend
	var allBlends []config.CustomVoiceBlend
	editingID := vb.editingID
	if editingID == "" && len(config.NormalizeCustomVoiceBlends(vb.readConfig().TTS.CustomBlends)) >= config.MaxCustomVoiceBlends {
		vb.setStatus(fmt.Sprintf("Warning: Maximum of %d custom voices reached. Delete or edit an existing custom voice first.", config.MaxCustomVoiceBlends))
		return
	}

	err = vb.session.UpdateConfig(func(c *config.Config) {
		if editingID != "" {
			draft.ID = editingID
			replaced := false
			for i, existing := range c.TTS.CustomBlends {
				if strings.EqualFold(existing.ID, editingID) {
					if tts.CanonicalBlendFamily(existing.Family) != draft.Family {
						draft.ID = tts.MakeCustomBlendID(draft.Family, draft.Name, c.TTS.CustomBlends)
					}
					c.TTS.CustomBlends[i] = draft
					replaced = true
					break
				}
			}
			if !replaced {
				draft.ID = tts.MakeCustomBlendID(draft.Family, draft.Name, c.TTS.CustomBlends)
				c.TTS.CustomBlends = append(c.TTS.CustomBlends, draft)
			}
		} else {
			draft.ID = tts.MakeCustomBlendID(draft.Family, draft.Name, c.TTS.CustomBlends)
			c.TTS.CustomBlends = append(c.TTS.CustomBlends, draft)
		}
		c.TTS.CustomBlends = config.NormalizeCustomVoiceBlends(c.TTS.CustomBlends)
		allBlends = slices.Clone(c.TTS.CustomBlends)
		for _, b := range allBlends {
			if b.ID == draft.ID {
				savedBlend = b
				break
			}
		}
		if savedBlend.ID == "" && len(allBlends) > 0 {
			savedBlend = allBlends[len(allBlends)-1]
		}
	})
	if err != nil {
		vb.setStatus(fmt.Sprintf("Warning: Failed to save custom voice: %v", err))
		return
	}

	tts.SetCustomVoiceBlends(allBlends)
	vb.clearEditState()
	vb.RefreshFromConfig()
	if vb.onBlendsChanged != nil {
		vb.onBlendsChanged()
	}

	vb.syncEngineBlendsAsync(allBlends, fmt.Sprintf("Saved custom voice %q", savedBlend.Name))
}

func (vb *VoiceBlenderView) clearEditState() {
	vb.editingID = ""
	vb.syncing = true
	vb.nameEntry.SetText("")
	vb.genderSelect.SetSelected(blendGenderAuto)
	if vb.pitchSlider != nil {
		vb.pitchSlider.SetValue(0)
	}
	if vb.pitchLabel != nil {
		vb.pitchLabel.SetText("0 st")
	}
	vb.saveBtn.SetText("Save Custom Voice")
	vb.cancelEditBtn.Hide()
	vb.syncing = false
}

func (vb *VoiceBlenderView) startEditingBlend(b config.CustomVoiceBlend) {
	fam := tts.CanonicalBlendFamily(b.Family)
	if fam == "" {
		return
	}
	lbl, ok := vb.familyIDToLabel[fam]
	if !ok {
		famShort := fam
		if spec, found := tts.ModelSpecByID(fam); found {
			famShort = spec.ShortName
		}
		vb.setStatus("Enable the " + famShort + " model pack to edit this custom blend.")
		return
	}
	vb.syncing = true
	vb.activeFamily = fam
	vb.familySelect.SetSelected(lbl)
	vb.syncing = false
	vb.updateFamilyOriginBadge(fam)
	vb.populateVoicesForFamily(fam, b.VoiceA, b.VoiceB)
	vb.editingID = b.ID
	vb.syncing = true
	vb.ratioSlider.SetValue(min(max(1.0-float64(b.WeightB), 0), 1))
	clampedPitch := config.ClampPitchSemitones(b.Pitch)
	if vb.pitchSlider != nil {
		vb.pitchSlider.SetValue(float64(clampedPitch))
	}
	if vb.pitchLabel != nil {
		vb.pitchLabel.SetText(FormatPitchSemitones(clampedPitch))
	}
	vb.nameEntry.SetText(b.Name)
	vb.genderSelect.SetSelected(genderSelectionFromCode(b.Gender))
	vb.saveBtn.SetText("Update Custom Voice")
	vb.cancelEditBtn.Show()
	vb.syncing = false
	vb.updateRatioLabel()
}

func (vb *VoiceBlenderView) rebuildSavedList(cfg *config.Config) {
	if vb.savedList == nil {
		return
	}

	blends := config.NormalizeCustomVoiceBlends(cfg.TTS.CustomBlends)
	vb.savedBlends = blends
	vb.savedDefaultSpd = cfg.GlobalChatRules.DefaultSpeed
	if vb.savedDefaultSpd <= 0 {
		vb.savedDefaultSpd = 1.0
	}

	if len(blends) == 0 {
		vb.savedList.RecycleAll()
		vb.savedList.Hide()
		if vb.savedSpacer != nil {
			vb.savedSpacer.SetMinSize(fyne.NewSize(10, 44))
		}
		if vb.savedEmptyBox != nil {
			vb.savedEmptyBox.Show()
		}
		if vb.savedListBox != nil {
			vb.savedListBox.Refresh()
		}
		return
	}

	enabledSet := make(map[string]bool)
	for _, m := range filterEnabledModelsForRemote(vb.session, cfg.TTS.EffectiveEnabledModels()) {
		if fam := tts.CanonicalBlendFamily(m); fam != "" {
			enabledSet[fam] = true
		}
	}
	vb.savedEnabledSet = enabledSet

	if vb.savedEmptyBox != nil {
		vb.savedEmptyBox.Hide()
	}
	targetH := min(float32(len(blends))*92+12, float32(360))
	if vb.savedSpacer != nil {
		vb.savedSpacer.SetMinSize(fyne.NewSize(10, targetH))
	}
	vb.savedList.Show()
	vb.savedList.RefreshData()
	if vb.savedListBox != nil {
		vb.savedListBox.Refresh()
	}
}

func resolveCustomBlendGender(blend config.CustomVoiceBlend) chat.VoiceGender {
	switch strings.ToLower(strings.TrimSpace(blend.Gender)) {
	case "f":
		return chat.GenderFeminine
	case "m":
		return chat.GenderMasculine
	case "n":
		return chat.GenderNeutral
	}
	dominant := blend.VoiceA
	if blend.WeightB >= 0.5 && strings.TrimSpace(blend.VoiceB) != "" {
		dominant = blend.VoiceB
	}
	if strings.TrimSpace(dominant) != "" && !tts.IsCustomBlendVoiceID(dominant) {
		return chat.ClassifyVoiceGender(dominant)
	}
	return chat.GenderNeutral
}

func (vb *VoiceBlenderView) confirmDeleteBlend(b config.CustomVoiceBlend) {
	cfg := vb.currentConfig()
	usages := tts.FindSpecificVoiceUsages(cfg, b.ID)
	msg := fmt.Sprintf("Delete custom blended voice %q?", b.Name)
	if len(usages) > 0 {
		var lines []string
		maxShown := min(5, len(usages))
		for i := range maxShown {
			lines = append(lines, "• "+usages[i].Location)
		}
		if len(usages) > maxShown {
			lines = append(lines, fmt.Sprintf("• ...and %d more", len(usages)-maxShown))
		}
		msg = fmt.Sprintf(
			"Custom voice %q is currently assigned in %d place(s):\n\n%s\n\nDeleting it will revert those assignments to default/inherited voices. Continue?",
			b.Name, len(usages), strings.Join(lines, "\n"),
		)
	}

	if vb.window == nil {
		vb.deleteBlendByID(b.ID)
		return
	}
	dialog.ShowConfirm("Delete Custom Voice", msg, func(confirmed bool) {
		if confirmed {
			vb.deleteBlendByID(b.ID)
		}
	}, vb.window)
}

func (vb *VoiceBlenderView) deleteBlendByID(blendID string) {
	if vb.session == nil {
		return
	}
	var allBlends []config.CustomVoiceBlend
	err := vb.session.UpdateConfig(func(c *config.Config) {
		usages := tts.FindSpecificVoiceUsages(c, blendID)
		if len(usages) > 0 {
			fallback := ""
			for _, lbl := range tts.VoiceDisplayLabelsForModels(c.TTS.EffectiveEnabledModels()) {
				cand := tts.VoiceIDFromLabel(lbl)
				if cand != "" && !strings.EqualFold(cand, blendID) {
					fallback = cand
					break
				}
			}
			if fallback == "" {
				fallback = tts.DefaultVoiceID
			}
			reps := make([]tts.VoiceReplacement, len(usages))
			for i, u := range usages {
				if u.Kind == tts.UsageKindGlobal {
					reps[i] = tts.VoiceReplacement{VoiceID: fallback, Speed: u.Speed}
				} else {
					reps[i] = tts.VoiceReplacement{VoiceID: ""}
				}
			}
			tts.ApplyVoiceUsageReplacements(c, usages, reps)
		}

		filteredDisabled := make([]string, 0, len(c.GlobalChatRules.DisabledChatterVoices))
		for _, d := range c.GlobalChatRules.DisabledChatterVoices {
			if !strings.EqualFold(strings.TrimSpace(d), blendID) {
				filteredDisabled = append(filteredDisabled, d)
			}
		}
		c.GlobalChatRules.DisabledChatterVoices = filteredDisabled

		kept := make([]config.CustomVoiceBlend, 0, len(c.TTS.CustomBlends))
		for _, existing := range c.TTS.CustomBlends {
			if !strings.EqualFold(existing.ID, blendID) {
				kept = append(kept, existing)
			}
		}
		c.TTS.CustomBlends = config.NormalizeCustomVoiceBlends(kept)
		allBlends = slices.Clone(c.TTS.CustomBlends)
	})
	if err != nil {
		vb.setStatus(fmt.Sprintf("Warning: Failed to delete custom voice: %v", err))
		return
	}

	tts.SetCustomVoiceBlends(allBlends)
	if strings.EqualFold(vb.editingID, blendID) {
		vb.clearEditState()
	}
	vb.RefreshFromConfig()
	if vb.onBlendsChanged != nil {
		vb.onBlendsChanged()
	}

	vb.syncEngineBlendsAsync(allBlends, "Deleted custom voice.")
}

func (vb *VoiceBlenderView) syncEngineBlendsAsync(blends []config.CustomVoiceBlend, doneStatus string) {
	if vb.session == nil {
		vb.setStatus(doneStatus)
		return
	}
	eng := vb.session.Engine()
	syncer, ok := eng.(interface {
		SyncCustomBlends([]config.CustomVoiceBlend) error
	})
	if !ok || syncer == nil {
		vb.setStatus(doneStatus)
		return
	}

	vb.setStatus("Compiling custom blended voice bank...")
	vb.ensureTasks().RunLatest("sync_blends", func(context.Context) UIEvent {
		syncErr := syncer.SyncCustomBlends(blends)
		return uiPostEvent{fn: func() {
			if vb.closed.Load() {
				return
			}
			if syncErr != nil {
				vb.setStatus(fmt.Sprintf("Warning: Custom voice saved, but engine reload failed: %v", syncErr))
				return
			}
			vb.setStatus(doneStatus)
		}}
	})
}
