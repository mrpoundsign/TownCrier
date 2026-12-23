package ui

import (
	"fmt"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	varFallbackUngroupedKey = "__ungrouped__"
	varFallbackRuntimeKey   = "__runtime__"
	varFallbackUserKey      = "__user__"
)

func varCardKey(scope, name string) string {
	s := "global"
	if strings.EqualFold(strings.TrimSpace(scope), "session") {
		s = "session"
	}
	return s + ":" + strings.ToLower(strings.TrimSpace(name))
}

func runtimeVarCardKey(isSession bool, name string) string {
	if isSession {
		return "rt:session:" + strings.ToLower(strings.TrimSpace(name))
	}
	return "rt:global:" + strings.ToLower(strings.TrimSpace(name))
}

func userVarCardKey(platform, userID, name string) string {
	return fmt.Sprintf("user:%s:%s:%s",
		strings.ToLower(strings.TrimSpace(platform)),
		strings.TrimSpace(userID),
		strings.ToLower(strings.TrimSpace(name)),
	)
}

func (v *BotTabView) isVarExpanded(key string) bool {
	v.varEditMu.Lock()
	defer v.varEditMu.Unlock()
	return v.expandedVars != nil && v.expandedVars[key]
}

func (v *BotTabView) setVarExpanded(key string, expanded bool) {
	v.varEditMu.Lock()
	if v.expandedVars == nil {
		v.expandedVars = make(map[string]bool)
	}
	if expanded {
		v.expandedVars[key] = true
	} else {
		delete(v.expandedVars, key)
	}
	v.varEditMu.Unlock()
}

func (v *BotTabView) setVarDirty(key string, dirty bool) {
	v.varEditMu.Lock()
	if v.dirtyVarKeys == nil {
		v.dirtyVarKeys = make(map[string]bool)
	}
	if dirty {
		v.dirtyVarKeys[key] = true
	} else {
		delete(v.dirtyVarKeys, key)
	}
	v.varEditMu.Unlock()
}

const maskedSecretDisplay = "••••••••"

func (v *BotTabView) isVarRevealed(key string) bool {
	v.varEditMu.Lock()
	defer v.varEditMu.Unlock()
	return v.revealedVarKeys != nil && v.revealedVarKeys[key]
}

func (v *BotTabView) setVarRevealed(key string, revealed bool) {
	v.varEditMu.Lock()
	if v.revealedVarKeys == nil {
		v.revealedVarKeys = make(map[string]bool)
	}
	if revealed {
		v.revealedVarKeys[key] = true
	} else {
		delete(v.revealedVarKeys, key)
	}
	v.varEditMu.Unlock()
}

func formatBotVarDisplayValue(kind, val string, sensitive, revealed bool) string {
	if sensitive && !revealed {
		normKind := strings.ToLower(strings.TrimSpace(kind))
		if normKind == "list" {
			if len(config.ParseBotList(val)) == 0 {
				return "(empty)"
			}
			return maskedSecretDisplay
		}
		if strings.TrimSpace(val) == "" {
			return "(empty)"
		}
		return maskedSecretDisplay
	}
	return formatBotVarCardValue(kind, val)
}

func buildMaskedBotEntry(initialVal, placeholder string, onChange func()) (fyne.CanvasObject, *ScrollPassEntry, *widget.Button) {
	entry := NewScrollPassEntry()
	entry.Password = true
	entry.SetPlaceHolder(placeholder)
	entry.SetText(initialVal)
	if onChange != nil {
		entry.OnChanged = func(_ string) { onChange() }
	}
	var toggleBtn *widget.Button
	toggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		entry.Password = !entry.Password
		if entry.Password {
			toggleBtn.SetIcon(theme.VisibilityIcon())
		} else {
			toggleBtn.SetIcon(theme.VisibilityOffIcon())
		}
		entry.Refresh()
	})
	toggleBtn.Importance = widget.LowImportance
	row := container.NewBorder(nil, nil, nil, newPaddingBox(4, 0, 0, 0, toggleBtn), entry)
	return row, entry, toggleBtn
}

func (v *BotTabView) isVarDirty(key string) bool {
	v.varEditMu.Lock()
	defer v.varEditMu.Unlock()
	return v.dirtyVarKeys != nil && v.dirtyVarKeys[key]
}

func (v *BotTabView) clearSessionVarEditState() {
	v.varEditMu.Lock()
	for k := range v.dirtyVarKeys {
		if strings.HasPrefix(k, "session:") || strings.HasPrefix(k, "rt:session:") {
			delete(v.dirtyVarKeys, k)
		}
	}
	for k := range v.expandedVars {
		if strings.HasPrefix(k, "session:") || strings.HasPrefix(k, "rt:session:") {
			delete(v.expandedVars, k)
		}
	}
	v.varEditMu.Unlock()
}

func (v *BotTabView) hasDirtyVars() bool {
	v.varEditMu.Lock()
	defer v.varEditMu.Unlock()
	return len(v.dirtyVarKeys) > 0
}

func newBotVarTokenPill(token string) fyne.CanvasObject {
	varToken := canvas.NewText(token, colorChromeWhite)
	varToken.TextStyle = fyne.TextStyle{Monospace: true}
	varToken.TextSize = 11.5
	tokenPillBg := canvas.NewRectangle(colorInputWell)
	tokenPillBg.CornerRadius = 6
	tokenPillBg.StrokeColor = colorRowBorder
	tokenPillBg.StrokeWidth = 1
	return container.NewStack(tokenPillBg, newPaddingBox(5, 1, 5, 1, varToken))
}

// buildBotVarValueEditor builds a type-aware value editor widget and returns its CanvasObject
// along with a getter returning the current serialized value.
func buildBotVarValueEditor(kind, initialVal string, onChange func()) (fyne.CanvasObject, func() string) {
	return buildBotVarValueEditorWithOpts(kind, initialVal, false, onChange)
}

func buildBotVarValueEditorWithOpts(kind, initialVal string, sensitive bool, onChange func()) (fyne.CanvasObject, func() string) {
	normKind := strings.ToLower(strings.TrimSpace(kind))
	if sensitive && normKind != "bool" && normKind != "boolean" {
		initText := initialVal
		placeholder := "Sensitive value"
		switch normKind {
		case "list", "array":
			initText = strings.Join(config.ParseBotList(initialVal), ", ")
			placeholder = "Comma-separated sensitive items"
		case "int", "integer":
			placeholder = "0"
		case "float", "double", "number":
			placeholder = "0.0"
		}
		row, entry, _ := buildMaskedBotEntry(initText, placeholder, onChange)
		return row, func() string {
			switch normKind {
			case "list", "array":
				return config.FormatBotList(config.ParseBotList(entry.Text))
			case "int", "integer", "float", "double", "number":
				return strings.TrimSpace(entry.Text)
			default:
				return entry.Text
			}
		}
	}
	switch normKind {
	case "list", "array":
		items := config.ParseBotList(initialVal)
		itemsBox := container.NewVBox()
		itemsSlot := container.NewVBox()

		var rebuildList func()
		rebuildList = func() {
			if len(items) == 0 {
				emptyLbl := widget.NewLabelWithStyle("(empty list — add items below)", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
				itemsBox.Objects = []fyne.CanvasObject{container.NewThemeOverride(emptyLbl, sharedCompactMutedTextTheme)}
			} else {
				rows := make([]fyne.CanvasObject, 0, len(items))
				for i, elem := range items {
					idx := i
					numLbl := canvas.NewText(fmt.Sprintf("%d.", idx+1), colorSkySoft)
					numLbl.TextStyle = fyne.TextStyle{Bold: true}
					numLbl.TextSize = 12.5
					itemLbl := widget.NewLabel(elem)
					itemLbl.Wrapping = fyne.TextWrapWord
					rmBtn := widget.NewButton("×", func() {
						if idx < len(items) {
							items = slices.Delete(items, idx, idx+1)
							if onChange != nil {
								onChange()
							}
							rebuildList()
						}
					})
					rmBtn.Importance = widget.LowImportance
					rows = append(rows, container.NewBorder(
						nil, nil,
						newPaddingBox(2, 0, 6, 0, container.NewCenter(numLbl)),
						container.NewCenter(rmBtn),
						itemLbl,
					))
				}
				itemsBox.Objects = rows
			}
			itemsBox.Refresh()

			if len(items) > 5 {
				sc := container.NewVScroll(itemsBox)
				sc.SetMinSize(fyne.NewSize(0, 170))
				itemsSlot.Objects = []fyne.CanvasObject{sc}
			} else {
				itemsSlot.Objects = []fyne.CanvasObject{itemsBox}
			}
			itemsSlot.Refresh()
		}
		rebuildList()

		addEntry := NewScrollPassEntry()
		addEntry.SetPlaceHolder("Add list item…")
		addItem := func() {
			clean := strings.TrimSpace(addEntry.Text)
			if clean == "" {
				return
			}
			items = append(items, clean)
			addEntry.SetText("")
			if onChange != nil {
				onChange()
			}
			rebuildList()
		}
		addEntry.OnSubmitted = func(_ string) {
			addItem()
		}
		addBtn := widget.NewButtonWithIcon("Add", theme.ContentAddIcon(), addItem)
		addRow := container.NewBorder(nil, nil, nil, newPaddingBox(6, 0, 0, 0, addBtn), addEntry)

		box := NewSubgroupBox(container.NewVBox(itemsSlot, addRow))
		return box, func() string {
			return config.FormatBotList(items)
		}

	case "bool", "boolean":
		sel := widget.NewSelect([]string{"false", "true"}, func(_ string) {
			if onChange != nil {
				onChange()
			}
		})
		if strings.EqualFold(strings.TrimSpace(initialVal), "true") {
			sel.SetSelected("true")
		} else {
			sel.SetSelected("false")
		}
		return sel, func() string {
			return sel.Selected
		}

	case "int", "integer", "float", "double", "number":
		entry := NewScrollPassEntry()
		if normKind == "float" || normKind == "double" || normKind == "number" {
			entry.SetPlaceHolder("0.0")
		} else {
			entry.SetPlaceHolder("0")
		}
		entry.SetText(initialVal)
		entry.OnChanged = func(_ string) {
			if onChange != nil {
				onChange()
			}
		}
		return entry, func() string {
			return strings.TrimSpace(entry.Text)
		}

	default:
		entry := widget.NewMultiLineEntry()
		entry.Wrapping = fyne.TextWrapWord
		entry.SetMinRowsVisible(3)
		entry.SetPlaceHolder("Text value")
		entry.SetText(initialVal)
		entry.OnChanged = func(_ string) {
			if onChange != nil {
				onChange()
			}
		}
		return entry, func() string {
			return entry.Text
		}
	}
}

func (v *BotTabView) buildDeclaredVarCard(b config.BotAutomationConfig, dv config.BotVariableDef, st *bot.Store) fyne.CanvasObject {
	name := strings.TrimSpace(dv.Name)
	isSession := strings.EqualFold(dv.Scope, "session")
	oldScope := "global"
	tokenPrefix := "%global."
	scopeText, scopeTone := "Global", badgeSky
	if isSession {
		oldScope = "session"
		tokenPrefix = "%session."
		scopeText, scopeTone = "Session", badgeAmber
	}

	effKind, liveVal := effectiveDeclaredVarKind(dv, st)
	kindLbl := botOptionLabel(botVarKindOptions, effKind)
	cardKey := varCardKey(oldScope, name)
	expanded := v.isVarExpanded(cardKey)
	revealed := v.isVarRevealed(cardKey)

	toggleText := ">"
	if expanded {
		toggleText = "v"
	}
	toggleBtn := widget.NewButton(toggleText, func() {
		if expanded {
			v.setVarDirty(cardKey, false)
			v.setVarRevealed(cardKey, false)
			v.setVarExpanded(cardKey, false)
		} else {
			v.setVarExpanded(cardKey, true)
		}
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})
	toggleBtn.Importance = widget.LowImportance

	token := fmt.Sprintf("%s%s%%", tokenPrefix, name)
	tokenPill := newBotVarTokenPill(token)

	currDisplay := formatBotVarDisplayValue(effKind, liveVal, dv.Sensitive, revealed)
	defDisplay := formatBotVarDisplayValue(effKind, dv.DefaultValue, dv.Sensitive, revealed)
	varInfoLbl := widget.NewLabel(fmt.Sprintf("%s  •  Current: %s  •  Default: %s", kindLbl, currDisplay, defDisplay))
	varInfoLbl.Wrapping = fyne.TextWrapWord
	varInfoRow := container.NewThemeOverride(varInfoLbl, sharedCompactSubtleTextTheme)

	editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		if expanded {
			v.setVarDirty(cardKey, false)
			v.setVarRevealed(cardKey, false)
			v.setVarExpanded(cardKey, false)
		} else {
			v.setVarExpanded(cardKey, true)
		}
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})

	currPreview := truncateConfirmPreview(formatBotVarDisplayValue(effKind, liveVal, dv.Sensitive, false), 120)
	defPreview := truncateConfirmPreview(formatBotVarDisplayValue(effKind, dv.DefaultValue, dv.Sensitive, false), 120)
	varScope := dv.Scope
	varName := name
	scopeLabel := scopeText

	resetBtn := widget.NewButton("Reset", func() {
		v.confirmDestructiveAction(
			fmt.Sprintf("Reset %s Variable", scopeLabel),
			fmt.Sprintf("Reset %s back to its default value?\n\nCurrent: %s\nDefault: %s", token, currPreview, defPreview),
			"Reset",
			func() {
				if v.session != nil && v.session.BotEngine() != nil {
					_ = v.session.BotEngine().ResetDeclaredVar(varScope, varName)
					v.setVarDirty(cardKey, false)
					v.setVarExpanded(cardKey, false)
					if v.varsBrowser != nil {
						v.varsBrowser.invalidateDetail()
					}
					v.Refresh()
					v.reportStatus(fmt.Sprintf("Reset %s to default.", token))
				}
			},
		)
	})
	if liveVal == dv.DefaultValue {
		resetBtn.Disable()
	}

	rmBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
		v.confirmDestructiveAction(
			fmt.Sprintf("Delete %s Variable", scopeLabel),
			fmt.Sprintf("Permanently delete %s and its stored value?\n\nCurrent: %s\n\nActions referencing this token will evaluate to empty.", token, currPreview),
			"Delete",
			func() {
				v.setVarDirty(cardKey, false)
				v.setVarRevealed(cardKey, false)
				v.setVarExpanded(cardKey, false)
				_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
					cfg.Variables = slices.DeleteFunc(cfg.Variables, func(item config.BotVariableDef) bool {
						return strings.EqualFold(item.Scope, varScope) && strings.EqualFold(item.Name, varName)
					})
				})
				if st != nil {
					_ = st.DeleteGlobalVar(varName, isSession)
				}
				v.Refresh()
				v.reportStatus(fmt.Sprintf("Deleted %s variable %q.", strings.ToLower(scopeLabel), varName))
			},
		)
	})
	rmBtn.Importance = widget.LowImportance

	topItems := []fyne.CanvasObject{
		toggleBtn,
		NewBadgePill(scopeText, scopeTone),
	}
	if grp := strings.TrimSpace(dv.Group); grp != "" {
		topItems = append(topItems, NewBadgePill(grp, badgeAmber))
	}
	if dv.Sensitive {
		topItems = append(topItems, NewBadgePill("Sensitive", badgeRose))
	}
	topItems = append(topItems, container.NewCenter(tokenPill), layout.NewSpacer())
	if dv.Sensitive {
		revealIcon := theme.VisibilityIcon()
		if revealed {
			revealIcon = theme.VisibilityOffIcon()
		}
		var revealBtn *widget.Button
		revealBtn = widget.NewButtonWithIcon("", revealIcon, func() {
			nextRevealed := !v.isVarRevealed(cardKey)
			v.setVarRevealed(cardKey, nextRevealed)
			if nextRevealed {
				revealBtn.SetIcon(theme.VisibilityOffIcon())
			} else {
				revealBtn.SetIcon(theme.VisibilityIcon())
			}
			curDisp := formatBotVarDisplayValue(effKind, liveVal, dv.Sensitive, nextRevealed)
			defDisp := formatBotVarDisplayValue(effKind, dv.DefaultValue, dv.Sensitive, nextRevealed)
			varInfoLbl.SetText(fmt.Sprintf("%s  •  Current: %s  •  Default: %s", kindLbl, curDisp, defDisp))
		})
		revealBtn.Importance = widget.LowImportance
		topItems = append(topItems, revealBtn)
	}
	topItems = append(topItems, editBtn, resetBtn, newPaddingBox(6, 0, 0, 0, rmBtn))
	top := container.NewHBox(topItems...)
	cardChildren := []fyne.CanvasObject{
		top,
		newPaddingBox(2, 2, 0, 1, varInfoRow),
	}

	if expanded {
		cardChildren = append(cardChildren, v.buildDeclaredVarInlineEditor(b, dv, effKind, liveVal, cardKey, st))
	}

	return NewCompactRowCard(container.NewVBox(cardChildren...))
}

func (v *BotTabView) buildDeclaredVarInlineEditor(
	b config.BotAutomationConfig,
	dv config.BotVariableDef,
	effKind, liveVal, cardKey string,
	st *bot.Store,
) fyne.CanvasObject {
	oldName := strings.TrimSpace(dv.Name)
	oldGroup := strings.TrimSpace(dv.Group)
	isSession := strings.EqualFold(dv.Scope, "session")
	oldScope := "global"
	if isSession {
		oldScope = "session"
	}

	markDirty := func() {
		v.setVarDirty(cardKey, true)
	}

	nameEntry := NewScrollPassEntry()
	nameEntry.SetPlaceHolder("variable name")
	nameEntry.SetText(oldName)
	nameEntry.OnChanged = func(_ string) { markDirty() }

	existingGroups := botGroupNames(b.Variables, func(d config.BotVariableDef) string { return d.Group })
	groupWidget, groupEntry := newBotGroupSelectEntry(existingGroups, oldGroup, "Optional group")
	groupEntry.OnChanged = func(_ string) { markDirty() }

	scopeSel := widget.NewSelect(botOptionLabels(botGlobalVarScopeOptions), func(_ string) {
		markDirty()
	})
	if isSession {
		scopeSel.SetSelected(botOptionLabel(botGlobalVarScopeOptions, "session"))
	} else {
		scopeSel.SetSelected(botOptionLabel(botGlobalVarScopeOptions, "global_persistent"))
	}

	draftCur := liveVal
	draftDef := dv.DefaultValue
	var getCurVal, getDefVal func() string
	curSlot := container.NewVBox()
	defSlot := container.NewVBox()

	rebuildValueSlots := func(kindKey string, sensitive bool) {
		curObj, curFn := buildBotVarValueEditorWithOpts(kindKey, draftCur, sensitive, markDirty)
		getCurVal = curFn
		curSlot.Objects = []fyne.CanvasObject{curObj}
		curSlot.Refresh()

		defObj, defFn := buildBotVarValueEditorWithOpts(kindKey, draftDef, sensitive, markDirty)
		getDefVal = defFn
		defSlot.Objects = []fyne.CanvasObject{defObj}
		defSlot.Refresh()
	}
	rebuildValueSlots(effKind, dv.Sensitive)

	var sensitiveChk *widget.Check
	syncingKind := false
	kindSel := widget.NewSelect(botOptionLabels(botVarKindOptions), func(sel string) {
		if syncingKind {
			return
		}
		if getCurVal != nil {
			draftCur = getCurVal()
		}
		if getDefVal != nil {
			draftDef = getDefVal()
		}
		nextKind := botOptionKey(botVarKindOptions, sel)
		rebuildValueSlots(nextKind, sensitiveChk != nil && sensitiveChk.Checked)
		markDirty()
	})
	syncingKind = true
	kindSel.SetSelected(botOptionLabel(botVarKindOptions, effKind))
	syncingKind = false

	sensitiveChk = widget.NewCheck("Sensitive (mask value in UI & test traces)", func(checked bool) {
		if syncingKind {
			return
		}
		if getCurVal != nil {
			draftCur = getCurVal()
		}
		if getDefVal != nil {
			draftDef = getDefVal()
		}
		curKind := botOptionKey(botVarKindOptions, kindSel.Selected)
		rebuildValueSlots(curKind, checked)
		markDirty()
	})
	syncingKind = true
	sensitiveChk.SetChecked(dv.Sensitive)
	syncingKind = false

	errTxt := canvas.NewText("", colorDangerRed)
	errTxt.TextStyle = fyne.TextStyle{Bold: true}
	errTxt.TextSize = 12
	errTxt.Hide()

	cancelBtn := widget.NewButton("Cancel", func() {
		v.setVarDirty(cardKey, false)
		v.setVarRevealed(cardKey, false)
		v.setVarExpanded(cardKey, false)
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})

	saveBtn := widget.NewButtonWithIcon("Save Changes", theme.ConfirmIcon(), func() {
		newName := strings.TrimSpace(nameEntry.Text)
		if newName == "" {
			errTxt.Text = "Variable name cannot be empty."
			errTxt.Show()
			errTxt.Refresh()
			return
		}
		newScope := "global"
		if botOptionKey(botGlobalVarScopeOptions, scopeSel.Selected) == "session" {
			newScope = "session"
		}
		newKind := botOptionKey(botVarKindOptions, kindSel.Selected)
		newCurVal := ""
		if getCurVal != nil {
			newCurVal = getCurVal()
		}
		newDefVal := ""
		if getDefVal != nil {
			newDefVal = getDefVal()
		}
		if newKind == "list" {
			newCurVal = config.FormatBotList(config.ParseBotList(newCurVal))
			newDefVal = config.FormatBotList(config.ParseBotList(newDefVal))
		}

		// Validate no collision with a different declared variable in target scope.
		curCfg := v.currentConfig().Bot
		for _, other := range curCfg.Variables {
			otherScope := "global"
			if strings.EqualFold(other.Scope, "session") {
				otherScope = "session"
			}
			isSelf := otherScope == oldScope && strings.EqualFold(strings.TrimSpace(other.Name), oldName)
			if isSelf {
				continue
			}
			if otherScope == newScope && strings.EqualFold(strings.TrimSpace(other.Name), newName) {
				errTxt.Text = fmt.Sprintf("A %s variable named %q already exists.", newScope, newName)
				errTxt.Show()
				errTxt.Refresh()
				return
			}
		}

		errTxt.Hide()
		newGroup := strings.TrimSpace(groupEntry.Text)
		newCardKey := varCardKey(newScope, newName)
		v.setVarDirty(cardKey, false)
		v.setVarRevealed(cardKey, false)
		v.setVarExpanded(cardKey, false)
		if v.varsBrowser != nil {
			v.varsBrowser.selectAndRevealGroup(newCardKey, newGroup, varFallbackUngroupedKey)
		}

		if st != nil {
			if oldScope != newScope || oldName != newName {
				_ = st.DeleteGlobalVar(oldName, isSession)
			}
			_ = st.SetGlobalVar(newName, newKind, newCurVal, newScope == "session")
		}

		var stats config.BotVarRefactorStats
		needsRefactor := oldScope != newScope || oldName != newName || !strings.EqualFold(effKind, newKind)
		if err := v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
			updated := false
			newDef := config.BotVariableDef{
				Name:         newName,
				Group:        newGroup,
				Scope:        newScope,
				Kind:         newKind,
				DefaultValue: newDefVal,
				Sensitive:    sensitiveChk.Checked,
			}
			for i := range cfg.Variables {
				itemScope := "global"
				if strings.EqualFold(cfg.Variables[i].Scope, "session") {
					itemScope = "session"
				}
				if itemScope == oldScope && strings.EqualFold(strings.TrimSpace(cfg.Variables[i].Name), oldName) {
					cfg.Variables[i] = newDef
					updated = true
					break
				}
			}
			if !updated {
				cfg.Variables = append(cfg.Variables, newDef)
			}
			if needsRefactor {
				stats = config.RefactorBotVariableUsages(cfg, oldScope, oldName, newScope, newName, newKind)
			}
		}); err != nil {
			v.reportStatus("Save variable failed: " + err.Error())
			return
		}

		newTokenPrefix := "%global."
		if newScope == "session" {
			newTokenPrefix = "%session."
		}
		if stats.ReferencesUpdated > 0 {
			v.reportStatus(fmt.Sprintf("Saved %s%s%% (updated %d reference(s) across %d action(s)).",
				newTokenPrefix, newName, stats.ReferencesUpdated, stats.ActionsUpdated))
		} else {
			v.reportStatus(fmt.Sprintf("Saved %s%s%%.", newTokenPrefix, newName))
		}
	})
	saveBtn.Importance = widget.HighImportance

	metaRow := container.NewGridWithColumns(
		4,
		newBotFieldColumn("VARIABLE NAME", nameEntry),
		newBotFieldColumn("GROUP", groupWidget),
		newBotFieldColumn("SCOPE", scopeSel),
		newBotFieldColumn("TYPE", kindSel),
	)
	valuesGrid := container.NewGridWithColumns(
		2,
		newBotFieldColumn("CURRENT VALUE", curSlot),
		newBotFieldColumn("DEFAULT VALUE", defSlot),
	)
	btnRow := container.NewHBox(container.NewCenter(errTxt), layout.NewSpacer(), cancelBtn, saveBtn)

	return newPaddingBox(14, 4, 0, 2, NewSubgroupBox(container.NewVBox(
		metaRow,
		valuesGrid,
		sensitiveChk,
		btnRow,
	)))
}

func (v *BotTabView) buildRuntimeVarCard(ve bot.VarEntry, isSession bool, st *bot.Store) fyne.CanvasObject {
	oldScope := "global"
	tokenPrefix := "%global."
	scopeText, scopeTone := "Global", badgeSky
	if isSession {
		oldScope = "session"
		tokenPrefix = "%session."
		scopeText, scopeTone = "Session", badgeAmber
	}
	effKind := strings.ToLower(strings.TrimSpace(ve.Kind))
	if effKind == "" {
		effKind = "string"
	}
	if effKind == "string" && config.IsJSONStringArray(ve.Value) {
		effKind = "list"
	}
	kindLbl := botOptionLabel(botVarKindOptions, effKind)
	cardKey := runtimeVarCardKey(isSession, ve.Key)
	expanded := v.isVarExpanded(cardKey)

	toggleText := ">"
	if expanded {
		toggleText = "v"
	}
	toggleBtn := widget.NewButton(toggleText, func() {
		if expanded {
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)
		} else {
			v.setVarExpanded(cardKey, true)
		}
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})
	toggleBtn.Importance = widget.LowImportance

	token := fmt.Sprintf("%s%s%%", tokenPrefix, ve.Key)
	currDisplay := formatBotVarCardValue(effKind, ve.Value)
	infoLbl := widget.NewLabel(fmt.Sprintf("%s  •  Current: %s", kindLbl, currDisplay))
	infoLbl.Wrapping = fyne.TextWrapWord

	editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		if expanded {
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)
		} else {
			v.setVarExpanded(cardKey, true)
		}
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})

	key := ve.Key
	isE := isSession
	runtimeScopeLabel := botOptionLabel(botVarScopeOptions, "global_persistent")
	if isSession {
		runtimeScopeLabel = botOptionLabel(botVarScopeOptions, "session")
	}
	runtimePreview := truncateConfirmPreview(currDisplay, 120)
	rmBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
		v.confirmDestructiveAction(
			"Delete Runtime Variable",
			fmt.Sprintf("Permanently delete runtime %s variable %q?\n\nCurrent: %s", runtimeScopeLabel, key, runtimePreview),
			"Delete",
			func() {
				v.setVarDirty(cardKey, false)
				v.setVarExpanded(cardKey, false)
				if st != nil {
					_ = st.DeleteGlobalVar(key, isE)
				}
				v.Refresh()
				v.reportStatus(fmt.Sprintf("Deleted runtime variable %q.", key))
			},
		)
	})
	rmBtn.Importance = widget.LowImportance

	top := container.NewHBox(
		toggleBtn,
		NewBadgePill(scopeText, scopeTone),
		NewBadgePill("Runtime", badgeSlate),
		container.NewCenter(newBotVarTokenPill(token)),
		layout.NewSpacer(),
		editBtn,
		newPaddingBox(6, 0, 0, 0, rmBtn),
	)
	cardChildren := []fyne.CanvasObject{
		top,
		newPaddingBox(2, 2, 0, 1, container.NewThemeOverride(infoLbl, sharedCompactSubtleTextTheme)),
	}

	if expanded {
		markDirty := func() { v.setVarDirty(cardKey, true) }
		nameEntry := NewScrollPassEntry()
		nameEntry.SetText(key)
		nameEntry.OnChanged = func(_ string) { markDirty() }

		existingGroups := botGroupNames(v.currentConfig().Bot.Variables, func(d config.BotVariableDef) string { return d.Group })
		groupWidget, groupEntry := newBotGroupSelectEntry(existingGroups, "", "Group (promotes to Declared)")
		groupEntry.OnChanged = func(_ string) { markDirty() }

		scopeSel := widget.NewSelect(botOptionLabels(botGlobalVarScopeOptions), func(_ string) {
			markDirty()
		})
		if isSession {
			scopeSel.SetSelected(botOptionLabel(botGlobalVarScopeOptions, "session"))
		} else {
			scopeSel.SetSelected(botOptionLabel(botGlobalVarScopeOptions, "global_persistent"))
		}

		draftVal := ve.Value
		var getVal func() string
		valSlot := container.NewVBox()
		rebuildSlot := func(k string, sensitive bool) {
			obj, fn := buildBotVarValueEditorWithOpts(k, draftVal, sensitive, markDirty)
			getVal = fn
			valSlot.Objects = []fyne.CanvasObject{obj}
			valSlot.Refresh()
		}
		rebuildSlot(effKind, false)

		var sensitiveChk *widget.Check
		syncingKind := false
		kindSel := widget.NewSelect(botOptionLabels(botVarKindOptions), func(sel string) {
			if syncingKind {
				return
			}
			if getVal != nil {
				draftVal = getVal()
			}
			rebuildSlot(botOptionKey(botVarKindOptions, sel), sensitiveChk != nil && sensitiveChk.Checked)
			markDirty()
		})
		syncingKind = true
		kindSel.SetSelected(botOptionLabel(botVarKindOptions, effKind))
		syncingKind = false

		sensitiveChk = widget.NewCheck("Sensitive (promotes to Declared variable & masks value)", func(checked bool) {
			if syncingKind {
				return
			}
			if getVal != nil {
				draftVal = getVal()
			}
			curKind := botOptionKey(botVarKindOptions, kindSel.Selected)
			rebuildSlot(curKind, checked)
			markDirty()
		})

		errTxt := canvas.NewText("", colorDangerRed)
		errTxt.TextStyle = fyne.TextStyle{Bold: true}
		errTxt.TextSize = 12
		errTxt.Hide()

		cancelBtn := widget.NewButton("Cancel", func() {
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)
			v.refreshQueuesAndVars(v.currentConfig().Bot)
		})
		saveBtn := widget.NewButtonWithIcon("Save Changes", theme.ConfirmIcon(), func() {
			newName := strings.TrimSpace(nameEntry.Text)
			if newName == "" {
				errTxt.Text = "Variable name cannot be empty."
				errTxt.Show()
				errTxt.Refresh()
				return
			}
			newScope := "global"
			if botOptionKey(botGlobalVarScopeOptions, scopeSel.Selected) == "session" {
				newScope = "session"
			}
			newKind := botOptionKey(botVarKindOptions, kindSel.Selected)
			newVal := ""
			if getVal != nil {
				newVal = getVal()
			}
			if newKind == "list" {
				newVal = config.FormatBotList(config.ParseBotList(newVal))
			}

			// Avoid colliding with another existing variable in the target scope.
			curCfg := v.currentConfig().Bot
			for _, dv := range curCfg.Variables {
				dvScope := "global"
				if strings.EqualFold(dv.Scope, "session") {
					dvScope = "session"
				}
				if dvScope == newScope && strings.EqualFold(strings.TrimSpace(dv.Name), newName) {
					errTxt.Text = fmt.Sprintf("A declared %s variable named %q already exists.", newScope, newName)
					errTxt.Show()
					errTxt.Refresh()
					return
				}
			}
			if st != nil && (newScope != oldScope || !strings.EqualFold(newName, key)) {
				if _, exists := st.GetGlobalVar(newName, newScope == "session"); exists {
					errTxt.Text = fmt.Sprintf("A runtime %s variable named %q already exists.", newScope, newName)
					errTxt.Show()
					errTxt.Refresh()
					return
				}
			}

			errTxt.Hide()
			newGroup := strings.TrimSpace(groupEntry.Text)
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)

			if st != nil {
				if newScope != oldScope || key != newName {
					_ = st.DeleteGlobalVar(key, isSession)
				}
				_ = st.SetGlobalVar(newName, newKind, newVal, newScope == "session")
			}

			var stats config.BotVarRefactorStats
			promoteSensitive := sensitiveChk.Checked
			promoteDeclared := promoteSensitive || newGroup != ""
			if promoteDeclared && v.varsBrowser != nil {
				v.varsBrowser.selectAndRevealGroup(varCardKey(newScope, newName), newGroup, varFallbackUngroupedKey)
			} else if v.varsBrowser != nil {
				v.varsBrowser.selectAndRevealGroup(runtimeVarCardKey(newScope == "session", newName), "", varFallbackRuntimeKey)
			}
			if promoteDeclared || oldScope != newScope || key != newName || !strings.EqualFold(effKind, newKind) {
				if err := v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
					if promoteDeclared {
						cfg.Variables = append(cfg.Variables, config.BotVariableDef{
							Name:         newName,
							Group:        newGroup,
							Scope:        newScope,
							Kind:         newKind,
							DefaultValue: newVal,
							Sensitive:    promoteSensitive,
						})
					}
					if oldScope != newScope || key != newName || !strings.EqualFold(effKind, newKind) {
						stats = config.RefactorBotVariableUsages(cfg, oldScope, key, newScope, newName, newKind)
					}
				}); err != nil {
					v.reportStatus("Save variable failed: " + err.Error())
					return
				}
			} else {
				v.Refresh()
			}

			newPrefix := "%global."
			if newScope == "session" {
				newPrefix = "%session."
			}
			switch {
			case promoteSensitive:
				v.reportStatus(fmt.Sprintf("Marked %s%s%% as Sensitive.", newPrefix, newName))
			case newGroup != "":
				v.reportStatus(fmt.Sprintf("Promoted %s%s%% to Declared group %q.", newPrefix, newName, newGroup))
			case stats.ReferencesUpdated > 0:
				v.reportStatus(fmt.Sprintf("Saved %s%s%% (updated %d reference(s) across %d action(s)).",
					newPrefix, newName, stats.ReferencesUpdated, stats.ActionsUpdated))
			default:
				v.reportStatus(fmt.Sprintf("Saved %s%s%%.", newPrefix, newName))
			}
		})
		saveBtn.Importance = widget.HighImportance

		editor := newPaddingBox(14, 4, 0, 2, NewSubgroupBox(container.NewVBox(
			container.NewGridWithColumns(
				4,
				newBotFieldColumn("VARIABLE NAME", nameEntry),
				newBotFieldColumn("GROUP", groupWidget),
				newBotFieldColumn("SCOPE", scopeSel),
				newBotFieldColumn("TYPE", kindSel),
			),
			newBotFieldColumn("CURRENT VALUE", valSlot),
			sensitiveChk,
			container.NewHBox(container.NewCenter(errTxt), layout.NewSpacer(), cancelBtn, saveBtn),
		)))
		cardChildren = append(cardChildren, editor)
	}

	return NewCompactRowCard(container.NewVBox(cardChildren...))
}

func (v *BotTabView) buildUserVarCard(uv bot.UserVarEntry, st *bot.Store) fyne.CanvasObject {
	plat, uid, key := uv.Platform, uv.UserID, uv.Key
	effKind := strings.ToLower(strings.TrimSpace(uv.Kind))
	if effKind == "" {
		effKind = "string"
	}
	if effKind == "string" && config.IsJSONStringArray(uv.Value) {
		effKind = "list"
	}
	kindLbl := botOptionLabel(botVarKindOptions, effKind)
	cardKey := userVarCardKey(plat, uid, key)
	expanded := v.isVarExpanded(cardKey)

	toggleText := ">"
	if expanded {
		toggleText = "v"
	}
	toggleBtn := widget.NewButton(toggleText, func() {
		if expanded {
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)
		} else {
			v.setVarExpanded(cardKey, true)
		}
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})
	toggleBtn.Importance = widget.LowImportance

	currDisplay := formatBotVarCardValue(effKind, uv.Value)
	infoLbl := widget.NewLabel(fmt.Sprintf("%s  •  Current: %s", kindLbl, currDisplay))
	infoLbl.Wrapping = fyne.TextWrapWord

	editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		if expanded {
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)
		} else {
			v.setVarExpanded(cardKey, true)
		}
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})

	userValPreview := truncateConfirmPreview(currDisplay, 120)
	rmBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
		v.confirmDestructiveAction(
			"Delete User Variable",
			fmt.Sprintf("Permanently delete user variable %q for %s/%s?\n\nCurrent: %s", key, plat, uid, userValPreview),
			"Delete",
			func() {
				v.setVarDirty(cardKey, false)
				v.setVarExpanded(cardKey, false)
				if st != nil {
					_ = st.DeleteUserVar(plat, uid, key)
				}
				v.Refresh()
				v.reportStatus(fmt.Sprintf("Deleted user variable %q.", key))
			},
		)
	})
	rmBtn.Importance = widget.LowImportance

	top := container.NewHBox(
		toggleBtn,
		NewBadgePill("Per-User", badgeSlate),
		NewBadgePill(plat+"/"+uid, badgeSky),
		container.NewCenter(newBotVarTokenPill("%user."+key+"%")),
		layout.NewSpacer(),
		editBtn,
		newPaddingBox(6, 0, 0, 0, rmBtn),
	)
	cardChildren := []fyne.CanvasObject{
		top,
		newPaddingBox(2, 2, 0, 1, container.NewThemeOverride(infoLbl, sharedCompactSubtleTextTheme)),
	}

	if expanded {
		markDirty := func() { v.setVarDirty(cardKey, true) }
		nameEntry := NewScrollPassEntry()
		nameEntry.SetText(key)
		nameEntry.OnChanged = func(_ string) { markDirty() }

		draftVal := uv.Value
		var getVal func() string
		valSlot := container.NewVBox()
		rebuildSlot := func(k string) {
			obj, fn := buildBotVarValueEditor(k, draftVal, markDirty)
			getVal = fn
			valSlot.Objects = []fyne.CanvasObject{obj}
			valSlot.Refresh()
		}
		rebuildSlot(effKind)

		syncingKind := false
		kindSel := widget.NewSelect(botOptionLabels(botVarKindOptions), func(sel string) {
			if syncingKind {
				return
			}
			if getVal != nil {
				draftVal = getVal()
			}
			rebuildSlot(botOptionKey(botVarKindOptions, sel))
			markDirty()
		})
		syncingKind = true
		kindSel.SetSelected(botOptionLabel(botVarKindOptions, effKind))
		syncingKind = false

		errTxt := canvas.NewText("", colorDangerRed)
		errTxt.TextStyle = fyne.TextStyle{Bold: true}
		errTxt.TextSize = 12
		errTxt.Hide()

		cancelBtn := widget.NewButton("Cancel", func() {
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)
			v.refreshQueuesAndVars(v.currentConfig().Bot)
		})
		saveBtn := widget.NewButtonWithIcon("Save Changes", theme.ConfirmIcon(), func() {
			newName := strings.TrimSpace(nameEntry.Text)
			if newName == "" {
				errTxt.Text = "Variable name cannot be empty."
				errTxt.Show()
				errTxt.Refresh()
				return
			}
			newKind := botOptionKey(botVarKindOptions, kindSel.Selected)
			newVal := ""
			if getVal != nil {
				newVal = getVal()
			}
			if newKind == "list" {
				newVal = config.FormatBotList(config.ParseBotList(newVal))
			}

			errTxt.Hide()
			v.setVarDirty(cardKey, false)
			v.setVarExpanded(cardKey, false)

			if st != nil {
				if key != newName {
					_ = st.DeleteUserVar(plat, uid, key)
				}
				_ = st.SetUserVar(plat, uid, newName, newKind, newVal)
			}
			v.Refresh()
			v.reportStatus(fmt.Sprintf("Saved user variable %%user.%s%% for %s/%s.", newName, plat, uid))
		})
		saveBtn.Importance = widget.HighImportance

		editor := newPaddingBox(14, 4, 0, 2, NewSubgroupBox(container.NewVBox(
			container.NewGridWithColumns(
				2,
				newBotFieldColumn("VARIABLE NAME", nameEntry),
				newBotFieldColumn("TYPE", kindSel),
			),
			newBotFieldColumn("CURRENT VALUE", valSlot),
			container.NewHBox(container.NewCenter(errTxt), layout.NewSpacer(), cancelBtn, saveBtn),
		)))
		cardChildren = append(cardChildren, editor)
	}

	return NewCompactRowCard(container.NewVBox(cardChildren...))
}

func openEditActionVarDialog(
	win fyne.Window,
	existing []config.BotVariableDef,
	editIdx int,
	onSave func(updated config.BotVariableDef),
) {
	if win == nil || editIdx < 0 || editIdx >= len(existing) {
		return
	}
	orig := existing[editIdx]
	origKind := strings.ToLower(strings.TrimSpace(orig.Kind))
	if origKind == "" {
		origKind = "string"
	}
	if origKind == "string" && config.IsJSONStringArray(orig.DefaultValue) {
		origKind = "list"
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetText(orig.Name)

	draftDef := orig.DefaultValue
	var getDefVal func() string
	defSlot := container.NewVBox()
	rebuildDef := func(kindKey string, sensitive bool) {
		obj, fn := buildBotVarValueEditorWithOpts(kindKey, draftDef, sensitive, nil)
		getDefVal = fn
		defSlot.Objects = []fyne.CanvasObject{obj}
		defSlot.Refresh()
	}
	rebuildDef(origKind, orig.Sensitive)

	var sensitiveChk *widget.Check
	syncing := false
	kindSel := widget.NewSelect(botOptionLabels(botVarKindOptions), func(sel string) {
		if syncing {
			return
		}
		if getDefVal != nil {
			draftDef = getDefVal()
		}
		rebuildDef(botOptionKey(botVarKindOptions, sel), sensitiveChk != nil && sensitiveChk.Checked)
	})
	syncing = true
	kindSel.SetSelected(botOptionLabel(botVarKindOptions, origKind))
	syncing = false

	sensitiveChk = widget.NewCheck("Sensitive (mask value in UI & test traces)", func(checked bool) {
		if syncing {
			return
		}
		if getDefVal != nil {
			draftDef = getDefVal()
		}
		rebuildDef(botOptionKey(botVarKindOptions, kindSel.Selected), checked)
	})
	syncing = true
	sensitiveChk.SetChecked(orig.Sensitive)
	syncing = false

	errTxt := canvas.NewText("", colorDangerRed)
	errTxt.TextStyle = fyne.TextStyle{Bold: true}
	errTxt.TextSize = 12
	errTxt.Hide()

	body := container.NewVScroll(container.NewVBox(
		newBotFieldColumn("VARIABLE NAME", nameEntry),
		newBotFieldColumn("TYPE", kindSel),
		newBotFieldColumn("DEFAULT VALUE", defSlot),
		sensitiveChk,
		errTxt,
	))
	body.SetMinSize(fyne.NewSize(460, 290))

	var dlg dialog.Dialog
	cancelBtn := widget.NewButton("Cancel", func() {
		if dlg != nil {
			dlg.Hide()
		}
	})
	saveBtn := widget.NewButtonWithIcon("Save", theme.ConfirmIcon(), func() {
		newName := strings.TrimSpace(nameEntry.Text)
		if newName == "" {
			errTxt.Text = "Variable name cannot be empty."
			errTxt.Show()
			errTxt.Refresh()
			return
		}
		for i, other := range existing {
			if i == editIdx {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(other.Name), newName) {
				errTxt.Text = fmt.Sprintf("Per-action variable %q already exists.", newName)
				errTxt.Show()
				errTxt.Refresh()
				return
			}
		}
		newKind := botOptionKey(botVarKindOptions, kindSel.Selected)
		defVal := ""
		if getDefVal != nil {
			defVal = getDefVal()
		}
		if newKind == "list" {
			defVal = config.FormatBotList(config.ParseBotList(defVal))
		}
		if dlg != nil {
			dlg.Hide()
		}
		if onSave != nil {
			onSave(config.BotVariableDef{
				Name:         newName,
				Scope:        "action",
				Kind:         newKind,
				DefaultValue: defVal,
				Sensitive:    sensitiveChk.Checked,
			})
		}
	})
	saveBtn.Importance = widget.HighImportance

	content := container.NewBorder(
		nil,
		newPaddingBox(0, 8, 0, 0, container.NewHBox(layout.NewSpacer(), cancelBtn, saveBtn)),
		nil, nil,
		body,
	)
	dlg = dialog.NewCustomWithoutButtons(
		"Edit Per-Action Variable",
		container.NewThemeOverride(newPaddingBox(10, 6, 10, 6, content), sharedCompactActionsTheme),
		win,
	)
	dlg.Resize(fitBotDialogSize(win, 500, 380))
	dlg.Show()
}
