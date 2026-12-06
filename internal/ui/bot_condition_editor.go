package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const keepCustomBranchPrefix = "Keep Custom Steps"

type conditionBranchUI struct {
	modeSelect  *widget.Select
	actSelect   *widget.Select
	actionRow   *fyne.Container
	customLabel string
	customSteps []config.BotSubActionDef
}

// botConditionEditor builds the If / Else Condition form with %values% help,
// live OBS scene dropdown suggestions, and Then/Else branch controls.
type botConditionEditor struct {
	win        fyne.Window
	obsClient  *obs.Client
	botVars    []TemplateVar
	lhsPresets []botOption
	allBotVars []TemplateVar
	listBotVars    []TemplateVar
	numericBotVars []TemplateVar
	allLHSPresets     []botOption
	listLHSPresets    []botOption
	numericLHSPresets []botOption
	onStatus   func(string)
	ctx        context.Context
	cancel     context.CancelFunc

	mu         sync.RWMutex
	obsScenes  []string
	allRHSOpts []string
	syncing    bool
	scenesGen  atomic.Uint64
	actToID    map[string]string
	idToAct    map[string]string
	actLabels  []string

	lhsEntry           *widget.Entry
	lhsHelp            *templateHelpMarker
	opSelect           *widget.Select
	rhsEntry           *widget.SelectEntry
	caseInsensitiveChk *widget.Check
	rhsRefreshBtn      *widget.Button
	rhsHintLbl         *widget.Label

	thenBranch *conditionBranchUI
	elseBranch *conditionBranchUI
	root       *fyne.Container
}

func newBotConditionEditor(
	win fyne.Window,
	obsClient *obs.Client,
	cur config.BotSubActionDef,
	actLabels []string,
	actLabelToID, actIDToLabel map[string]string,
	botVars []TemplateVar,
	extraLHSPresets []botOption,
	onStatus func(string),
) *botConditionEditor {
	ctx, cancel := context.WithCancel(context.Background())
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	lhsPresets := make([]botOption, 0, len(botConditionLHSPresetOptions)+len(extraLHSPresets))
	lhsPresets = append(lhsPresets, botConditionLHSPresetOptions...)
	lhsPresets = append(lhsPresets, extraLHSPresets...)
	ed := &botConditionEditor{
		win:               win,
		obsClient:         obsClient,
		botVars:           botVars,
		allBotVars:        append([]TemplateVar(nil), botVars...),
		listBotVars:       deriveListTemplateVars(botVars),
		numericBotVars:    deriveNumericTemplateVars(botVars),
		lhsPresets:        lhsPresets,
		allLHSPresets:     append([]botOption(nil), lhsPresets...),
		listLHSPresets:    defaultListConditionPresets(),
		numericLHSPresets: defaultNumericConditionPresets(),
		onStatus:          onStatus,
		ctx:               ctx,
		cancel:            cancel,
		actLabels:         actLabels,
		actToID:           actLabelToID,
		idToAct:           actIDToLabel,
	}
	ed.initWidgets(cur)
	ed.syncRightValueOptions(false)
	return ed
}

// SetTypedChoices sets declared-variable-aware list and numeric preset lists for Left Value and its ? helper.
func (e *botConditionEditor) SetTypedChoices(listPresets, numericPresets []botOption, listVars, numericVars []TemplateVar) {
	if len(listPresets) > 0 {
		e.listLHSPresets = append([]botOption(nil), listPresets...)
	}
	if len(numericPresets) > 0 {
		e.numericLHSPresets = append([]botOption(nil), numericPresets...)
	}
	if len(listVars) > 0 {
		e.listBotVars = append([]TemplateVar(nil), listVars...)
	}
	if len(numericVars) > 0 {
		e.numericBotVars = append([]TemplateVar(nil), numericVars...)
	}
	if e.opSelect != nil {
		e.syncOperatorControls(e.opSelect.Selected)
	}
}

// Close cancels any in-flight OBS scene discovery call.
func (e *botConditionEditor) Close() {
	if e.cancel != nil {
		e.cancel()
	}
	uiRenderMu.Lock()
	uiRenderMu.Unlock() //nolint:staticcheck // barrier ensuring any in-flight fyne.Do batch completes before Close returns
}

// CanvasObject returns the condition editor UI container.
func (e *botConditionEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botConditionEditor) initWidgets(cur config.BotSubActionDef) {
	e.lhsEntry = widget.NewEntry()
	e.lhsEntry.SetPlaceHolder("e.g. %obs.scene%, %session.count%, %action.tmp%")
	e.lhsEntry.SetText(cur.LHS)
	lhsDropBtn := widget.NewButtonWithIcon("", theme.MenuDropDownIcon(), func() {
		openSearchablePickerDialog(
			e.win,
			"Pick Condition Left Value",
			"Search variables & presets (e.g. obs stream, goxlr mic)...",
			botConditionLHSPickerItems(e.lhsPresets),
			e.normalizedLHS(),
			func(it botPickerItem) {
				e.lhsEntry.SetText(it.Key)
			},
		)
	})
	lhsDropBtn.Importance = widget.LowImportance
	e.lhsEntry.ActionItem = lhsDropBtn

	e.opSelect = widget.NewSelect(botOptionLabels(botConditionOperatorOptions), nil)
	e.opSelect.SetSelected(botOptionLabel(botConditionOperatorOptions, cur.Operator))

	e.rhsEntry = widget.NewSelectEntry(nil)
	e.rhsEntry.SetPlaceHolder("Comparison value, OBS scene, or %value%")
	e.rhsEntry.SetText(cur.RHS)

	e.rhsRefreshBtn = widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		e.syncRightValueOptions(true)
	})
	e.rhsRefreshBtn.Importance = widget.LowImportance

	e.rhsHintLbl = widget.NewLabel("")
	e.rhsHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	e.rhsHintLbl.Wrapping = fyne.TextWrapWord

	e.caseInsensitiveChk = widget.NewCheck("Case Insensitive (ignore uppercase/lowercase)", nil)
	e.caseInsensitiveChk.SetChecked(cur.IsCaseInsensitive())

	e.lhsEntry.OnChanged = func(val string) {
		if e.syncing {
			return
		}
		if mapped, ok := matchLHSPresetLabel(e.lhsPresets, val); ok {
			e.syncing = true
			e.lhsEntry.SetText(mapped)
			e.syncing = false
		}
		e.syncRightValueOptions(false)
	}
	e.rhsEntry.OnChanged = func(val string) {
		if e.syncing {
			return
		}
		e.syncing = true
		e.rhsEntry.SetOptions(filterSelectOptions(e.allRHSOpts, val))
		e.syncing = false
	}

	e.lhsHelp = newTemplateHelpMarker(e.win, "bot_vars", "Left Value", e.botVars, e.onStatus, e.lhsEntry)
	lhsRow := container.NewBorder(nil, nil, nil, container.NewCenter(e.lhsHelp), e.lhsEntry)

	e.opSelect.OnChanged = e.syncOperatorControls
	e.syncOperatorControls(e.opSelect.Selected)

	e.thenBranch = e.buildBranchUI(cur.ThenSubActions)
	e.elseBranch = e.buildBranchUI(cur.ElseSubActions)

	rhsHelp := newTemplateHelpMarker(e.win, "bot_vars", "Right Value", e.allBotVars, e.onStatus, &e.rhsEntry.Entry)
	rhsRow := container.NewBorder(nil, nil, nil, container.NewHBox(e.rhsRefreshBtn, container.NewCenter(rhsHelp)), e.rhsEntry)

	form := widget.NewForm(
		widget.NewFormItem("Left Value", lhsRow),
		widget.NewFormItem("Operator", e.opSelect),
		widget.NewFormItem("Right Value", rhsRow),
		widget.NewFormItem("", e.rhsHintLbl),
		widget.NewFormItem("Matching", e.caseInsensitiveChk),
		widget.NewFormItem("If True (Then)", e.thenBranch.modeSelect),
		widget.NewFormItem("Then Action", e.thenBranch.actionRow),
		widget.NewFormItem("If False (Else)", e.elseBranch.modeSelect),
		widget.NewFormItem("Else Action", e.elseBranch.actionRow),
	)
	e.root = container.NewVBox(form)
}

func (e *botConditionEditor) syncOperatorControls(sel string) {
	opKey := botOptionKey(botConditionOperatorOptions, sel)
	if opKey == "empty" || opKey == "not_empty" {
		e.rhsEntry.Disable()
	} else {
		e.rhsEntry.Enable()
	}
	if isTextConditionOp(opKey) {
		e.caseInsensitiveChk.Enable()
	} else {
		e.caseInsensitiveChk.Disable()
	}

	var nextPresets []botOption
	var nextVars []TemplateVar
	var placeholder string
	switch strings.ToLower(strings.TrimSpace(opKey)) {
	case "list_contains", "in_list", "list_not_contains", "not_in_list":
		nextPresets = e.listLHSPresets
		nextVars = e.listBotVars
		placeholder = "e.g. %session.shouted_out%"
	case "gt", ">", "gte", ">=", "lt", "<", "lte", "<=":
		nextPresets = e.numericLHSPresets
		nextVars = e.numericBotVars
		placeholder = "e.g. %session.deaths%, %amount%"
	default:
		nextPresets = e.allLHSPresets
		nextVars = e.allBotVars
		placeholder = "e.g. %obs.scene%, %session.count%, %action.tmp%"
	}

	e.lhsPresets = nextPresets
	e.botVars = nextVars
	if e.lhsEntry != nil {
		e.lhsEntry.SetPlaceHolder(placeholder)
	}
	if e.lhsHelp != nil {
		e.lhsHelp.SetVars(nextVars)
	}
}

func (e *botConditionEditor) buildBranchUI(steps []config.BotSubActionDef) *conditionBranchUI {
	mode, targetID, customSteps := decodeConditionBranch(steps)
	b := &conditionBranchUI{
		customSteps: customSteps,
	}

	opts := botOptionLabels(botConditionBranchModeOptions)
	if mode == "custom" {
		b.customLabel = fmt.Sprintf("%s (%d)", keepCustomBranchPrefix, len(customSteps))
		opts = append([]string{b.customLabel}, opts...)
	}

	b.actSelect = widget.NewSelect(e.actLabels, nil)
	if lbl, ok := e.idToAct[targetID]; ok {
		b.actSelect.SetSelected(lbl)
	} else if len(e.actLabels) > 0 {
		b.actSelect.SetSelected(e.actLabels[0])
	}
	if len(e.actLabels) == 0 {
		b.actSelect.PlaceHolder = "No actions created yet"
		b.actSelect.Disable()
	}
	b.actionRow = container.NewVBox(newSearchableSelectTrigger(b.actSelect, "Select branch action...", func() {
		openSearchablePickerDialog(
			e.win,
			"Pick Branch Action",
			"Search Bot actions...",
			botActionLabelsToPickerItems(e.actLabels, e.actToID),
			e.actToID[b.actSelect.Selected],
			func(it botPickerItem) {
				b.actSelect.SetSelected(it.Label)
			},
		)
	}))

	b.modeSelect = widget.NewSelect(opts, func(sel string) {
		key := e.branchModeKey(b, sel)
		if key == "run_action" || key == "run_action_break" {
			b.actionRow.Show()
		} else {
			b.actionRow.Hide()
		}
	})

	if mode == "custom" {
		b.modeSelect.SetSelected(b.customLabel)
	} else {
		b.modeSelect.SetSelected(botOptionLabel(botConditionBranchModeOptions, mode))
	}
	if mode == "run_action" || mode == "run_action_break" {
		b.actionRow.Show()
	} else {
		b.actionRow.Hide()
	}
	return b
}

func (e *botConditionEditor) branchModeKey(b *conditionBranchUI, selected string) string {
	if b.customLabel != "" && selected == b.customLabel {
		return "custom"
	}
	return botOptionKey(botConditionBranchModeOptions, selected)
}

func (e *botConditionEditor) normalizedLHS() string {
	raw := strings.TrimSpace(e.lhsEntry.Text)
	if mapped, ok := matchLHSPresetLabel(e.lhsPresets, raw); ok {
		return mapped
	}
	return raw
}

func (e *botConditionEditor) setRHSOptions(opts []string) {
	e.allRHSOpts = slices.Clone(opts)
	if e.rhsEntry == nil {
		return
	}
	prevSync := e.syncing
	e.syncing = true
	e.rhsEntry.SetOptions(filterSelectOptions(e.allRHSOpts, e.rhsEntry.Text))
	e.syncing = prevSync
}

func (e *botConditionEditor) syncRightValueOptions(forceRefresh bool) {
	lhs := e.normalizedLHS()
	switch {
	case isOBSSceneToken(lhs):
		e.rhsRefreshBtn.Show()
		if e.obsClient == nil {
			e.rhsRefreshBtn.Disable()
			e.setRHSOptions(nil)
			e.rhsHintLbl.SetText("⚪ Connect OBS in Bot → OBS Studio to populate scene dropdowns (or type a scene name / %value%).")
			return
		}
		snap := e.obsClient.DiscoverySnapshot()
		if len(snap.Scenes) > 0 {
			e.mu.Lock()
			e.obsScenes = slices.Clone(snap.Scenes)
			e.mu.Unlock()
			e.setRHSOptions(snap.Scenes)
		}
		if !e.obsClient.IsConnected() {
			e.rhsRefreshBtn.Disable()
			if len(snap.Scenes) == 0 {
				e.setRHSOptions(nil)
			}
			e.rhsHintLbl.SetText("⚪ OBS disconnected — connect in Bot → OBS Studio to list scenes, or type a scene name.")
			return
		}
		e.rhsRefreshBtn.Enable()
		if len(snap.Scenes) > 0 {
			e.rhsHintLbl.SetText(fmt.Sprintf("🟢 Pick from %d OBS scenes or type a scene name / %%value%%.", len(snap.Scenes)))
		} else {
			e.rhsHintLbl.SetText("🟡 Loading OBS scenes...")
		}
		gen := e.scenesGen.Add(1)
		go func() {
			reqCtx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
			defer cancel()
			scenes, err := e.obsClient.ListScenes(reqCtx, forceRefresh)
			if err != nil || e.ctx.Err() != nil || e.scenesGen.Load() != gen {
				return
			}
			e.mu.Lock()
			e.obsScenes = slices.Clone(scenes)
			e.mu.Unlock()
			fyne.Do(func() {
				uiRenderMu.Lock()
				defer uiRenderMu.Unlock()
				if e.ctx.Err() != nil || e.scenesGen.Load() != gen {
					return
				}
				e.setRHSOptions(scenes)
				e.rhsHintLbl.SetText(fmt.Sprintf("🟢 Pick from %d OBS scenes or type a scene name / %%value%%.", len(scenes)))
			})
		}()

	case e.isBooleanLHS(lhs):
		e.rhsRefreshBtn.Hide()
		e.setRHSOptions([]string{"true", "false"})
		e.rhsHintLbl.SetText("Choose true/false or enter a %value%.")

	default:
		e.rhsRefreshBtn.Hide()
		e.setRHSOptions(nil)
		e.rhsHintLbl.SetText("Enter a comparison value or click ? to insert %values%.")
	}
}

// ApplyTo writes the condition comparison and Then/Else branch sub-actions onto dst.
func (e *botConditionEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.LHS = e.normalizedLHS()
	dst.Operator = botOptionKey(botConditionOperatorOptions, e.opSelect.Selected)
	if dst.Operator == "empty" || dst.Operator == "not_empty" {
		dst.RHS = ""
	} else {
		dst.RHS = e.rhsEntry.Text
	}
	ci := e.caseInsensitiveChk.Checked
	dst.CaseInsensitive = &ci
	dst.ThenSubActions = e.encodeBranch(e.thenBranch)
	dst.ElseSubActions = e.encodeBranch(e.elseBranch)
}

func isTextConditionOp(opKey string) bool {
	switch strings.ToLower(strings.TrimSpace(opKey)) {
	case "", "eq", "==", "neq", "!=", "contains", "regex", "not_regex", "list_contains", "in_list", "list_not_contains", "not_in_list":
		return true
	default:
		return false
	}
}

func (e *botConditionEditor) encodeBranch(b *conditionBranchUI) []config.BotSubActionDef {
	if b == nil {
		return nil
	}
	mode := e.branchModeKey(b, b.modeSelect.Selected)
	targetID := e.actToID[b.actSelect.Selected]
	switch mode {
	case "custom":
		return slices.Clone(b.customSteps)
	case "break":
		return []config.BotSubActionDef{
			{ID: newBotItemID("step"), Kind: "break", Enabled: true},
		}
	case "run_action":
		if strings.TrimSpace(targetID) == "" {
			return nil
		}
		return []config.BotSubActionDef{
			{ID: newBotItemID("step"), Kind: "run_action", Enabled: true, TargetActionID: targetID},
		}
	case "run_action_break":
		var out []config.BotSubActionDef
		if strings.TrimSpace(targetID) != "" {
			out = append(out, config.BotSubActionDef{ID: newBotItemID("step"), Kind: "run_action", Enabled: true, TargetActionID: targetID})
		}
		out = append(out, config.BotSubActionDef{ID: newBotItemID("step"), Kind: "break", Enabled: true})
		return out
	default:
		return nil
	}
}

func decodeConditionBranch(steps []config.BotSubActionDef) (mode, targetActionID string, custom []config.BotSubActionDef) {
	switch len(steps) {
	case 0:
		return "continue", "", nil
	case 1:
		if strings.EqualFold(steps[0].Kind, "break") {
			return "break", "", nil
		}
		if strings.EqualFold(steps[0].Kind, "run_action") {
			return "run_action", steps[0].TargetActionID, nil
		}
	case 2:
		if strings.EqualFold(steps[0].Kind, "run_action") && strings.EqualFold(steps[1].Kind, "break") {
			return "run_action_break", steps[0].TargetActionID, nil
		}
	}
	return "custom", "", slices.Clone(steps)
}

func matchLHSPresetLabel(presets []botOption, val string) (string, bool) {
	trimmed := strings.TrimSpace(val)
	for _, opt := range presets {
		if opt.Label == trimmed {
			return opt.Key, true
		}
	}
	return "", false
}

func declaredConditionPresets(botCfg config.BotAutomationConfig, action *config.BotActionDef) []botOption {
	return declaredConditionPresetsWithStore(botCfg, action, nil)
}

func declaredConditionPresetsWithStore(botCfg config.BotAutomationConfig, action *config.BotActionDef, store *bot.Store) []botOption {
	var out []botOption
	seenGlobal := make(map[string]struct{})
	seenSession := make(map[string]struct{})
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		if strings.EqualFold(dv.Scope, "session") {
			seenSession[strings.ToLower(name)] = struct{}{}
			tok := "%session." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Session: %s (%s)", name, tok)})
		} else {
			seenGlobal[strings.ToLower(name)] = struct{}{}
			tok := "%global." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Global: %s (%s)", name, tok)})
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			tok := "%action." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Action: %s (%s)", name, tok)})
		}
	}
	if store != nil {
		for _, ve := range store.ListGlobalVars(false) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, dup := seenGlobal[strings.ToLower(name)]; dup {
				continue
			}
			tok := "%global." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Global: %s (%s)", name, tok)})
		}
		for _, ve := range store.ListGlobalVars(true) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, dup := seenSession[strings.ToLower(name)]; dup {
				continue
			}
			tok := "%session." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Session: %s (%s)", name, tok)})
		}
	}
	return out
}

func defaultListConditionPresets() []botOption {
	return []botOption{
		{Key: "%rawInput%", Label: "Full Message Input (%rawInput%)"},
		{Key: "%httpResponse%", Label: "HTTP Response Body (%httpResponse%)"},
	}
}

func declaredListConditionPresets(botCfg config.BotAutomationConfig, action *config.BotActionDef) []botOption {
	return declaredListConditionPresetsWithStore(botCfg, action, nil)
}

func declaredListConditionPresetsWithStore(botCfg config.BotAutomationConfig, action *config.BotActionDef, store *bot.Store) []botOption {
	var out []botOption
	seenGlobal := make(map[string]struct{})
	seenSession := make(map[string]struct{})
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		isSession := strings.EqualFold(dv.Scope, "session")
		if isSession {
			seenSession[strings.ToLower(name)] = struct{}{}
		} else {
			seenGlobal[strings.ToLower(name)] = struct{}{}
		}
		kind, _ := effectiveDeclaredVarKind(dv, store)
		if kind != "list" {
			continue
		}
		if isSession {
			tok := "%session." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Session List: %s (%s)", name, tok)})
		} else {
			tok := "%global." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Global List: %s (%s)", name, tok)})
		}
	}
	if store != nil {
		for _, ve := range store.ListGlobalVars(false) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenGlobal[strings.ToLower(name)]; ok {
				continue
			}
			if !strings.EqualFold(ve.Kind, "list") && !config.IsJSONStringArray(ve.Value) {
				continue
			}
			tok := "%global." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Global List: %s (%s)", name, tok)})
		}
		for _, ve := range store.ListGlobalVars(true) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenSession[strings.ToLower(name)]; ok {
				continue
			}
			if !strings.EqualFold(ve.Kind, "list") && !config.IsJSONStringArray(ve.Value) {
				continue
			}
			tok := "%session." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Session List: %s (%s)", name, tok)})
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			avCopy := av
			avCopy.Scope = "action"
			kind, _ := effectiveDeclaredVarKind(avCopy, nil)
			if kind != "list" {
				continue
			}
			tok := "%action." + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("Action List: %s (%s)", name, tok)})
		}
	}
	return append(out, defaultListConditionPresets()...)
}

func defaultNumericConditionPresets() []botOption {
	return []botOption{
		{Key: "%amount%", Label: "Event Amount (%amount%)"},
		{Key: "%count%", Label: "Item / Viewer Count (%count%)"},
		{Key: "%months%", Label: "Subscription Months (%months%)"},
		{Key: "%chatLines%", Label: "Session Chat Lines (%chatLines%)"},
		{Key: "%loopIndex%", Label: "Loop Index (%loopIndex%)"},
		{Key: "%loopIteration%", Label: "Loop Iteration 1-Based (%loopIteration%)"},
		{Key: "%loopCount%", Label: "Loop Total (%loopCount%)"},
		{Key: "%httpStatus%", Label: "HTTP Status Code (%httpStatus%)"},
	}
}

func declaredNumericConditionPresets(botCfg config.BotAutomationConfig, action *config.BotActionDef) []botOption {
	return declaredNumericConditionPresetsWithStore(botCfg, action, nil)
}

func declaredNumericConditionPresetsWithStore(botCfg config.BotAutomationConfig, action *config.BotActionDef, store *bot.Store) []botOption {
	var out []botOption
	seenGlobal := make(map[string]struct{})
	seenSession := make(map[string]struct{})
	addVar := func(scopeLabel, prefix, name, kind string) {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "int", "float":
			tok := prefix + name + "%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("%s: %s (%s)", scopeLabel, name, tok)})
		case "list":
			tok := prefix + name + ".count%"
			out = append(out, botOption{Key: tok, Label: fmt.Sprintf("%s List Count: %s (%s)", scopeLabel, name, tok)})
		}
	}
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		kind, _ := effectiveDeclaredVarKind(dv, store)
		if strings.EqualFold(dv.Scope, "session") {
			seenSession[strings.ToLower(name)] = struct{}{}
			addVar("Session", "%session.", name, kind)
		} else {
			seenGlobal[strings.ToLower(name)] = struct{}{}
			addVar("Global", "%global.", name, kind)
		}
	}
	if store != nil {
		for _, ve := range store.ListGlobalVars(false) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenGlobal[strings.ToLower(name)]; ok {
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(ve.Kind))
			if kind == "" && config.IsJSONStringArray(ve.Value) {
				kind = "list"
			}
			addVar("Global", "%global.", name, kind)
		}
		for _, ve := range store.ListGlobalVars(true) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenSession[strings.ToLower(name)]; ok {
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(ve.Kind))
			if kind == "" && config.IsJSONStringArray(ve.Value) {
				kind = "list"
			}
			addVar("Session", "%session.", name, kind)
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			avCopy := av
			avCopy.Scope = "action"
			kind, _ := effectiveDeclaredVarKind(avCopy, nil)
			addVar("Action", "%action.", name, kind)
		}
	}
	return append(out, defaultNumericConditionPresets()...)
}

func deriveListTemplateVars(botVars []TemplateVar) []TemplateVar {
	var out []TemplateVar
	seen := make(map[string]struct{})
	for _, tv := range botVars {
		v := strings.ToLower(strings.TrimSpace(tv.Var))
		d := strings.ToLower(tv.Desc)
		if strings.Contains(v, "<list>") {
			continue
		}
		if strings.Contains(d, "(list)") || v == "%rawinput%" || v == "%httpresponse%" {
			if _, dup := seen[v]; !dup {
				out = append(out, tv)
				seen[v] = struct{}{}
			}
		}
	}
	return out
}

func deriveNumericTemplateVars(botVars []TemplateVar) []TemplateVar {
	numericBuiltIns := map[string]bool{
		"%amount%": true, "%count%": true, "%unitamount%": true, "%months%": true,
		"%chatlines%": true, "%loopindex%": true, "%loopiteration%": true, "%loopcount%": true, "%httpstatus%": true, "%random(1,100)%": true,
	}
	var out []TemplateVar
	for _, tv := range botVars {
		v := strings.ToLower(strings.TrimSpace(tv.Var))
		d := strings.ToLower(tv.Desc)
		if strings.Contains(v, "<") {
			continue
		}
		if strings.Contains(d, "(int)") || strings.Contains(d, "(float)") || strings.HasSuffix(v, ".count%") || numericBuiltIns[v] {
			out = append(out, tv)
		}
	}
	return out
}

func isOBSSceneToken(lhs string) bool {
	switch strings.ToLower(strings.TrimSpace(lhs)) {
	case "%obs.scene%", "%obsscene%",
		"%obs.previousscene%", "%obspreviousscene%",
		"%obs.previewscene%", "%obspreviewscene%":
		return true
	default:
		return false
	}
}

func (e *botConditionEditor) isBooleanLHS(lhs string) bool {
	if isBooleanConditionToken(lhs) {
		return true
	}
	trimmed := strings.TrimSpace(lhs)
	if trimmed == "" {
		return false
	}
	for _, tv := range e.botVars {
		if strings.EqualFold(strings.TrimSpace(tv.Var), trimmed) &&
			strings.Contains(strings.ToLower(tv.Desc), "(bool)") {
			return true
		}
	}
	return false
}

func isBooleanConditionToken(lhs string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(lhs))
	if strings.HasPrefix(trimmed, "%obs.muted(") && strings.HasSuffix(trimmed, ")%") {
		return true
	}
	switch trimmed {
	case "%obs.connected%", "%obsconnected%",
		"%obs.streaming%", "%obsstreaming%",
		"%obs.recording%", "%obsrecording%",
		"%cc.paused%", "%ccpaused%", "%subtitles.paused%", "%subtitlespaused%",
		"%inputmuted%", "%lookupexists%":
		return true
	default:
		return false
	}
}
