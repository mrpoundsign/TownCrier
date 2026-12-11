package ui

import (
	"maps"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	deckVisualCurrentActionLabel = "This Action (current)"
	deckVisualStateNormalLabel   = "Normal (0)"
	deckVisualStateActiveLabel   = "Active / Alert (1)"
)

func buildDeckAccentColorControls(presets []botOption, initial, placeholder string, win fyne.Window, botVars []TemplateVar, onStatus func(string)) (*widget.Select, *widget.Entry, fyne.CanvasObject) {
	colorEntry := widget.NewEntry()
	colorEntry.SetPlaceHolder(placeholder)
	colorEntry.SetText(strings.TrimSpace(initial))

	var updating bool
	matchPresetLabel := func(val string) string {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			if len(presets) > 0 && presets[0].Key == "" {
				return presets[0].Label
			}
			return botOptionLabel(presets, "#38BDF8")
		}
		for _, opt := range presets {
			if opt.Key != "" && opt.Key != "custom" && strings.EqualFold(opt.Key, trimmed) {
				return opt.Label
			}
		}
		return botOptionLabel(presets, "custom")
	}

	presetSel := widget.NewSelect(botOptionLabels(presets), func(sel string) {
		if updating {
			return
		}
		key := botOptionKey(presets, sel)
		updating = true
		defer func() { updating = false }()
		switch key {
		case "":
			colorEntry.SetText("")
		case "custom":
			if win != nil && win.Canvas() != nil {
				win.Canvas().Focus(colorEntry)
			}
		default:
			colorEntry.SetText(key)
		}
	})
	updating = true
	presetSel.SetSelected(matchPresetLabel(initial))
	updating = false

	colorEntry.OnChanged = func(val string) {
		if updating {
			return
		}
		updating = true
		presetSel.SetSelected(matchPresetLabel(val))
		updating = false
	}

	row := container.NewVBox(
		presetSel,
		withBotVarHelpVars(win, "Accent Color", colorEntry, botVars, onStatus),
	)
	return presetSel, colorEntry, row
}

// botDeckVisualEditor manages the "deck_visual" sub-action configuration form.
type botDeckVisualEditor struct {
	win      fyne.Window
	botVars  []TemplateVar
	onStatus func(string)

	targetMap     map[string]string
	targetSelect  *widget.Select
	resetChk      *widget.Check
	titleEntry    *widget.Entry
	subtitleEntry *widget.Entry
	iconOpts      []botOption
	iconSelect    *widget.Select
	colorEntry    *widget.Entry
	bgEntry       *widget.Entry
	stateSelect   *widget.Select

	fieldsBox *fyne.Container
	root      *fyne.Container
}

func newBotDeckVisualEditor(win fyne.Window, cur config.BotSubActionDef, targetActLabels []string, targetMap, targetRevMap map[string]string, botVars []TemplateVar, onStatus func(string)) *botDeckVisualEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}

	opts := make([]string, 0, len(targetActLabels)+1)
	opts = append(opts, deckVisualCurrentActionLabel)
	opts = append(opts, targetActLabels...)

	localTargetMap := make(map[string]string, len(targetMap)+2)
	maps.Copy(localTargetMap, targetMap)
	localTargetMap[deckVisualCurrentActionLabel] = ""

	selectedTarget := deckVisualCurrentActionLabel
	if cleanID := strings.TrimSpace(cur.TargetActionID); cleanID != "" {
		if lbl, ok := targetRevMap[cleanID]; ok {
			selectedTarget = lbl
		} else {
			unknownLbl := "Unknown Action (" + cleanID + ")"
			opts = append(opts, unknownLbl)
			localTargetMap[unknownLbl] = cleanID
			selectedTarget = unknownLbl
		}
	}

	targetSelect := widget.NewSelect(opts, nil)
	targetSelect.SetSelected(selectedTarget)

	var dv config.BotDeckVisualDef
	if cur.DeckVisual != nil {
		dv = *cur.DeckVisual
	}

	titleEntry := widget.NewEntry()
	titleEntry.SetPlaceHolder("Blank = keep Action title (supports %variables%)")
	titleEntry.SetText(dv.Title)

	subtitleEntry := widget.NewEntry()
	subtitleEntry.SetPlaceHolder("Optional status text, e.g. LIVE / MUTED (supports %vars%)")
	subtitleEntry.SetText(dv.Subtitle)

	iconOpts := make([]botOption, 0, len(botDeckIconOptions)+1)
	iconOpts = append(iconOpts, botOption{Key: "", Label: "Keep Action Default"})
	iconOpts = append(iconOpts, botDeckIconOptions...)

	iconSelect := widget.NewSelect(botOptionLabels(iconOpts), nil)
	if cleanIcon := strings.TrimSpace(dv.Icon); cleanIcon == "" {
		iconSelect.SetSelected(botOptionLabel(iconOpts, ""))
	} else {
		iconSelect.SetSelected(botOptionLabel(iconOpts, bot.NormalizeDeckIcon(cleanIcon)))
	}

	subColorPresets := make([]botOption, 0, len(botDeckColorPresets)+1)
	subColorPresets = append(subColorPresets, botOption{Key: "", Label: "Keep Action Default"})
	subColorPresets = append(subColorPresets, botDeckColorPresets...)
	_, colorEntry, colorRow := buildDeckAccentColorControls(subColorPresets, dv.Color, "Blank = keep Action default, or #RRGGBB / %var%", win, botVars, onStatus)

	bgEntry := widget.NewEntry()
	bgEntry.SetPlaceHolder("Blank = keep default (#0F172A), or #RRGGBB / %var%")
	bgEntry.SetText(strings.TrimSpace(dv.BackgroundColor))

	stateSelect := widget.NewSelect([]string{deckVisualStateNormalLabel, deckVisualStateActiveLabel}, nil)
	if dv.State == 1 {
		stateSelect.SetSelected(deckVisualStateActiveLabel)
	} else {
		stateSelect.SetSelected(deckVisualStateNormalLabel)
	}

	fieldsForm := widget.NewForm(
		widget.NewFormItem("Title", withBotVarHelpVars(win, "Deck Tile Title", titleEntry, botVars, onStatus)),
		widget.NewFormItem("Subtitle", withBotVarHelpVars(win, "Deck Tile Subtitle", subtitleEntry, botVars, onStatus)),
		widget.NewFormItem("Icon", iconSelect),
		widget.NewFormItem("Accent Color", colorRow),
		widget.NewFormItem("Background Hex", withBotVarHelpVars(win, "Deck Background Color", bgEntry, botVars, onStatus)),
		widget.NewFormItem("State", stateSelect),
	)
	fieldsBox := container.NewVBox(fieldsForm)

	resetChk := widget.NewCheck("Reset tile back to Action default", nil)
	resetChk.SetChecked(dv.Reset)

	hintLbl := widget.NewLabel("Updates the live tile on connected decks (e.g. PoundControl). Leave fields blank to keep the Action's default.")
	hintLbl.Wrapping = fyne.TextWrapWord

	targetPickerRow := newSearchableSelectTrigger(targetSelect, "Select target action...", func() {
		items := make([]botPickerItem, 0, len(targetActLabels)+1)
		items = append(items, botPickerItem{
			Key:    deckVisualCurrentActionLabel,
			Label:  deckVisualCurrentActionLabel,
			Group:  "General",
			Pinned: true,
		})
		items = append(items, botActionLabelsToPickerItems(targetActLabels, targetMap)...)
		selectedKey := strings.TrimSpace(localTargetMap[targetSelect.Selected])
		if targetSelect.Selected == deckVisualCurrentActionLabel {
			selectedKey = deckVisualCurrentActionLabel
		}
		openSearchablePickerDialog(
			win,
			"Pick Target Deck Action",
			"Search Bot actions...",
			items,
			selectedKey,
			func(it botPickerItem) {
				targetSelect.SetSelected(it.Label)
			},
		)
	})

	root := container.NewVBox(
		hintLbl,
		widget.NewForm(widget.NewFormItem("Target Action", targetPickerRow)),
		resetChk,
		fieldsBox,
	)

	syncReset := func(reset bool) {
		if reset {
			fieldsBox.Hide()
		} else {
			fieldsBox.Show()
		}
		root.Refresh()
	}
	syncReset(dv.Reset)
	resetChk.OnChanged = syncReset

	return &botDeckVisualEditor{
		win:           win,
		botVars:       botVars,
		onStatus:      onStatus,
		targetMap:     localTargetMap,
		targetSelect:  targetSelect,
		resetChk:      resetChk,
		titleEntry:    titleEntry,
		subtitleEntry: subtitleEntry,
		iconOpts:      iconOpts,
		iconSelect:    iconSelect,
		colorEntry:    colorEntry,
		bgEntry:       bgEntry,
		stateSelect:   stateSelect,
		fieldsBox:     fieldsBox,
		root:          root,
	}
}

// CanvasObject returns the Deck Visual sub-action editor UI container.
func (e *botDeckVisualEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

// ApplyTo persists the Deck Visual sub-action settings onto dst.
func (e *botDeckVisualEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.TargetActionID = strings.TrimSpace(e.targetMap[e.targetSelect.Selected])
	if e.resetChk.Checked {
		dst.DeckVisual = &config.BotDeckVisualDef{Reset: true}
		return
	}
	state := 0
	if e.stateSelect.Selected == deckVisualStateActiveLabel {
		state = 1
	}
	dst.DeckVisual = &config.BotDeckVisualDef{
		Title:           strings.TrimSpace(e.titleEntry.Text),
		Subtitle:        strings.TrimSpace(e.subtitleEntry.Text),
		Color:           strings.TrimSpace(e.colorEntry.Text),
		BackgroundColor: strings.TrimSpace(e.bgEntry.Text),
		Icon:            botOptionKey(e.iconOpts, e.iconSelect.Selected),
		State:           state,
	}
}

// botActionDefaultDeckEditor edits optional resting deck tile appearance fields on a BotActionDef.
type botActionDefaultDeckEditor struct {
	titleEntry    *widget.Entry
	subtitleEntry *widget.Entry
	iconSelect    *widget.Select
	colorEntry    *widget.Entry
	bgEntry       *widget.Entry
	hasCustom     bool
	root          *fyne.Container
}

func newBotActionDefaultDeckEditor(win fyne.Window, cur *config.BotDeckVisualDef, botVars []TemplateVar, onStatus func(string)) *botActionDefaultDeckEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}

	var dv config.BotDeckVisualDef
	if cur != nil {
		dv = *cur
	}

	titleEntry := widget.NewEntry()
	titleEntry.SetPlaceHolder("Default = Action Name")
	titleEntry.SetText(dv.Title)

	subtitleEntry := widget.NewEntry()
	subtitleEntry.SetPlaceHolder("Optional resting subtitle (e.g. READY)")
	subtitleEntry.SetText(dv.Subtitle)

	iconSelect := widget.NewSelect(botOptionLabels(botDeckIconOptions), nil)
	if cleanIcon := strings.TrimSpace(dv.Icon); cleanIcon == "" {
		iconSelect.SetSelected(botOptionLabel(botDeckIconOptions, bot.DefaultBotDeckIcon))
	} else {
		iconSelect.SetSelected(botOptionLabel(botDeckIconOptions, bot.NormalizeDeckIcon(cleanIcon)))
	}

	defaultColorPresets := append(
		[]botOption{{Key: "", Label: "Default Sky (#38BDF8)"}},
		slices.Clone(botDeckColorPresets)...,
	)
	_, colorEntry, colorRow := buildDeckAccentColorControls(defaultColorPresets, dv.Color, "Default #38BDF8", win, botVars, onStatus)

	bgEntry := widget.NewEntry()
	bgEntry.SetPlaceHolder("Default #0F172A")
	bgEntry.SetText(strings.TrimSpace(dv.BackgroundColor))

	hint := widget.NewLabel("Optional resting appearance on PoundControl / Stream Deck buttons before a Set Deck Button Visual step runs.")
	hint.Wrapping = fyne.TextWrapWord

	form := widget.NewForm(
		widget.NewFormItem("Default Title", titleEntry),
		widget.NewFormItem("Default Subtitle", subtitleEntry),
		widget.NewFormItem("Default Icon", iconSelect),
		widget.NewFormItem("Default Accent Color", colorRow),
		widget.NewFormItem("Default Background Hex", bgEntry),
	)

	normIcon := bot.NormalizeDeckIcon(dv.Icon)
	hasCustom := strings.TrimSpace(dv.Title) != "" ||
		strings.TrimSpace(dv.Subtitle) != "" ||
		strings.TrimSpace(dv.Color) != "" ||
		strings.TrimSpace(dv.BackgroundColor) != "" ||
		(strings.TrimSpace(dv.Icon) != "" && normIcon != bot.DefaultBotDeckIcon)

	return &botActionDefaultDeckEditor{
		titleEntry:    titleEntry,
		subtitleEntry: subtitleEntry,
		iconSelect:    iconSelect,
		colorEntry:    colorEntry,
		bgEntry:       bgEntry,
		hasCustom:     hasCustom,
		root:          container.NewVBox(hint, form),
	}
}

// CanvasObject returns the optional default deck tile appearance editor container.
func (e *botActionDefaultDeckEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

// HasCustom returns true if any resting deck tile override was already configured.
func (e *botActionDefaultDeckEditor) HasCustom() bool {
	return e.hasCustom
}

// ApplyTo writes the resting deck visual overrides onto act, or clears DeckVisual if all fields are at default.
func (e *botActionDefaultDeckEditor) ApplyTo(act *config.BotActionDef) {
	if act == nil {
		return
	}
	title := strings.TrimSpace(e.titleEntry.Text)
	subtitle := strings.TrimSpace(e.subtitleEntry.Text)
	color := strings.TrimSpace(e.colorEntry.Text)
	bg := strings.TrimSpace(e.bgEntry.Text)
	icon := botOptionKey(botDeckIconOptions, e.iconSelect.Selected)
	if icon == "" {
		icon = bot.DefaultBotDeckIcon
	}

	if title == "" && subtitle == "" && color == "" && bg == "" && icon == bot.DefaultBotDeckIcon {
		act.DeckVisual = nil
		return
	}
	act.DeckVisual = &config.BotDeckVisualDef{
		Title:           title,
		Subtitle:        subtitle,
		Color:           color,
		BackgroundColor: bg,
		Icon:            icon,
	}
}
