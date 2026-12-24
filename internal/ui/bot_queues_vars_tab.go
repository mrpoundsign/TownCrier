package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type botQueueRowData struct {
	idx         int
	queue       config.BotQueueDef
	displayName string
	stat        bot.QueueStat
	isBuiltIn   bool
}

type botGroupMemberRowData struct {
	group  string
	member bot.GroupMember
}

// --- Sub-tab 4: Queues & Variables ---

func (v *BotTabView) buildQueuesAndVarsTab() fyne.CanvasObject {
	v.queuesBox = container.NewVBox()
	v.groupsBox = container.NewVBox()

	addQBtn := widget.NewButtonWithIcon("Add Queue", theme.ContentAddIcon(), func() {
		v.openQueueDialog(-1)
	})
	addQBtn.Importance = widget.HighImportance
	clearQBtn := widget.NewButtonWithIcon("Clear All Queues", theme.ContentClearIcon(), func() {
		if v.session != nil && v.session.BotEngine() != nil {
			v.session.BotEngine().ClearQueues()
			v.reportStatus("Cleared all bot execution queues.")
			v.Refresh()
		}
	})
	clearQBtn.Importance = widget.MediumImportance

	queueMaintHint := canvas.NewText("Built-in queues cannot be deleted; Clear drains pending jobs.", colorSlateMuted)
	queueMaintHint.TextSize = 12.5
	queueFooter := newPaddingBox(0, 4, 0, 0, container.NewBorder(
		nil, nil,
		container.NewCenter(queueMaintHint),
		clearQBtn,
	))

	queuesCard := NewSectionCard(
		"Execution Queues",
		"Blocking (FIFO) and Concurrent workers executing actions safely without stalling TTS",
		container.NewVBox(v.queuesBox, queueFooter),
	)
	queuesCard.SetHeaderRight(addQBtn)

	varScopeSelect := widget.NewSelect(botOptionLabels(botGlobalVarScopeOptions), nil)
	varScopeSelect.SetSelected(botOptionLabel(botGlobalVarScopeOptions, "global_persistent"))
	existingVarGroups := botGroupNames(v.currentConfig().Bot.Variables, func(d config.BotVariableDef) string { return d.Group })
	varGroupSelect := widget.NewSelectEntry(existingVarGroups)
	varGroupSelect.SetPlaceHolder("Optional group")
	v.varDeclareGroupSelect = varGroupSelect
	varKeyEntry := NewScrollPassEntry()
	varKeyEntry.SetPlaceHolder("variable name (e.g. deathCount)")
	varKindSelect := widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, "string"))
	varValEntry := NewScrollPassEntry()
	varValEntry.SetPlaceHolder("default value")
	var varValToggleBtn *widget.Button
	varValToggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		varValEntry.Password = !varValEntry.Password
		if varValEntry.Password {
			varValToggleBtn.SetIcon(theme.VisibilityIcon())
		} else {
			varValToggleBtn.SetIcon(theme.VisibilityOffIcon())
		}
		varValEntry.Refresh()
	})
	varValToggleBtn.Importance = widget.LowImportance
	varValToggleBtn.Hide()
	varSensitiveChk := widget.NewCheck("Sensitive (mask value in UI & test traces)", func(checked bool) {
		varValEntry.Password = checked
		if checked {
			varValToggleBtn.SetIcon(theme.VisibilityIcon())
			varValToggleBtn.Show()
		} else {
			varValToggleBtn.Hide()
		}
		varValEntry.Refresh()
	})
	varValField := container.NewBorder(nil, nil, nil, varValToggleBtn, varValEntry)
	varKindSelect.OnChanged = func(sel string) {
		if botOptionKey(botVarKindOptions, sel) == "list" {
			varValEntry.SetPlaceHolder("comma-separated items (e.g. GZClayground, FriendTwo) or blank")
		} else {
			varValEntry.SetPlaceHolder("default value")
		}
	}
	var declareDrawer fyne.CanvasObject
	setVarBtn := widget.NewButtonWithIcon("Save Variable", theme.ContentAddIcon(), func() {
		name := strings.TrimSpace(varKeyEntry.Text)
		if name == "" {
			v.reportStatus("Variable name cannot be empty.")
			return
		}
		scope := "global"
		if botOptionKey(botGlobalVarScopeOptions, varScopeSelect.Selected) == "session" {
			scope = "session"
		}
		group := strings.TrimSpace(varGroupSelect.Text)
		kindKey := botOptionKey(botVarKindOptions, varKindSelect.Selected)
		defVal := varValEntry.Text
		if kindKey == "list" {
			defVal = config.FormatBotList(config.ParseBotList(defVal))
		}
		err := v.updateBotConfig(func(b *config.BotAutomationConfig) {
			nv := config.BotVariableDef{
				Name:         name,
				Group:        group,
				Scope:        scope,
				Kind:         kindKey,
				DefaultValue: defVal,
				Sensitive:    varSensitiveChk.Checked,
			}
			replaced := false
			for i := range b.Variables {
				if strings.EqualFold(b.Variables[i].Scope, scope) && strings.EqualFold(b.Variables[i].Name, name) {
					b.Variables[i] = nv
					replaced = true
					break
				}
			}
			if !replaced {
				b.Variables = append(b.Variables, nv)
			}
		})
		if err != nil {
			v.reportStatus("Declare variable failed: " + err.Error())
			return
		}
		if st := v.botStore(); st != nil {
			_ = st.SetGlobalVar(name, kindKey, defVal, scope == "session")
		}
		if v.varsBrowser != nil {
			newKey := varCardKey(scope, name)
			if curSel := v.varsBrowser.selectedID; curSel != "" && curSel != newKey && v.isVarDirty(curSel) {
				v.varsBrowser.expandGroup(group, varFallbackUngroupedKey)
			} else {
				v.varsBrowser.selectAndRevealGroup(newKey, group, varFallbackUngroupedKey)
			}
		}
		varKeyEntry.SetText("")
		varGroupSelect.SetText("")
		varValEntry.SetText("")
		varSensitiveChk.SetChecked(false)
		if declareDrawer != nil {
			declareDrawer.Hide()
		}
		v.Refresh()
		v.reportStatus(fmt.Sprintf("Declared %s variable %q.", scope, name))
	})
	setVarBtn.Importance = widget.HighImportance
	resetSessVarsBtn := widget.NewButtonWithIcon("Reset Session Vars", theme.ViewRefreshIcon(), func() {
		v.confirmDestructiveAction(
			"Reset Session Variables",
			"Reset all Session variables back to their declared defaults?\n\nGlobal variables will not be affected.",
			"Reset All",
			func() {
				if v.session != nil && v.session.BotEngine() != nil {
					if err := v.session.BotEngine().ResetSessionVarsWithError(); err != nil {
						v.reportStatus("Failed to reset session variables: " + err.Error())
						return
					}
					v.clearSessionVarEditState()
					if v.varsBrowser != nil && (strings.HasPrefix(v.varsBrowser.selectedID, "session:") || strings.HasPrefix(v.varsBrowser.selectedID, "rt:session:")) {
						v.varsBrowser.invalidateDetail()
					}
					v.Refresh()
					v.reportStatus("Session variables reset to declared defaults.")
				}
			},
		)
	})
	resetSessVarsBtn.Importance = widget.MediumImportance

	declareDrawer = container.NewVBox(
		NewSubsectionHeader("Declare New Variable"),
		NewSubgroupBox(container.NewVBox(
			container.NewBorder(
				nil, nil, nil,
				newPaddingBox(10, 0, 0, 0, newBotFieldColumn("", setVarBtn)),
				container.NewGridWithColumns(
					5,
					newBotFieldColumn("SCOPE", varScopeSelect),
					newBotFieldColumn("GROUP", varGroupSelect),
					newBotFieldColumn("VARIABLE NAME", varKeyEntry),
					newBotFieldColumn("TYPE", varKindSelect),
					newBotFieldColumn("DEFAULT VALUE", varValField),
				),
			),
			varSensitiveChk,
		)),
	)
	declareDrawer.Hide()

	declareToggleBtn := widget.NewButtonWithIcon("Declare Variable", theme.ContentAddIcon(), func() {
		if declareDrawer.Visible() {
			declareDrawer.Hide()
		} else {
			declareDrawer.Show()
		}
		refreshPanelVScroll(v.queuesVarsPanel.Scroll())
	})
	declareToggleBtn.Importance = widget.HighImportance

	varsHelpBanner := NewCalloutBanner(
		"Global (%global.<name>%) persists across restarts; Session (%session.<name>%) resets each stream. Per-Action variables live on individual Actions.",
		badgeSky,
	)
	sessHint := canvas.NewText("Reset restores all Session variables to their declared defaults.", colorSlateMuted)
	sessHint.TextSize = 12.5
	varsFooter := newPaddingBox(0, 4, 0, 0, container.NewBorder(
		nil, nil,
		container.NewCenter(sessHint),
		resetSessVarsBtn,
	))

	varsCardTop := container.NewVBox(varsHelpBanner, declareDrawer)
	v.varsBrowser = newBotMasterDetailView(botMasterDetailConfig{
		CardTitle:              "Variables (Global, Session, Runtime & Per-User)",
		CardSubtitle:           "Persistent global, per-stream session, undeclared runtime, and per-user variables",
		ItemNoun:               "variable",
		ItemNounPlural:         "variables",
		SearchPlaceholder:      "Search variables...",
		EmptyListText:          "No variables declared or stored yet. Click 'Declare Variable' to add one.",
		EmptySelectionText:     "Expand a category on the left and select a variable to inspect or edit it.",
		CollapseSingleFallback: false,
		TopSlot:                varsCardTop,
		BottomSlot:             varsFooter,
		HeaderRightExtra:       []fyne.CanvasObject{declareToggleBtn},
		Window:                 v.window,
		SortOptions: []botBrowserSortOption{
			{Key: "name_asc", Label: "Name (A–Z)"},
			{Key: "name_desc", Label: "Name (Z–A)"},
			{Key: "scope", Label: "Scope (Global → Session → User)"},
			{Key: "kind", Label: "Type (A–Z)"},
		},
		OnRefresh: func() {
			v.refreshQueuesAndVars(v.currentConfig().Bot)
		},
		ShouldPreserveDetail: func(selectedID string) bool {
			return v.isVarDirty(selectedID)
		},
		ConfirmChangeSelection: func(currentID, _ string, proceed func()) {
			v.confirmDestructiveAction(
				"Discard Unsaved Changes",
				"You have unsaved changes to this variable. Discard them and switch?",
				"Discard",
				func() {
					v.setVarDirty(currentID, false)
					v.setVarExpanded(currentID, false)
					proceed()
				},
			)
		},
	})
	v.varsBox = v.varsBrowser.detailBox

	grpNameEntry := NewScrollPassEntry()
	grpNameEntry.SetPlaceHolder("group (e.g. regulars)")
	grpPlatEntry := NewScrollPassEntry()
	grpPlatEntry.SetText("twitch")
	grpUserIDEntry := NewScrollPassEntry()
	grpUserIDEntry.SetPlaceHolder("user ID")
	grpUserNameEntry := NewScrollPassEntry()
	grpUserNameEntry.SetPlaceHolder("username")
	addGrpBtn := widget.NewButton("Add Member", func() {
		st := v.botStore()
		if st == nil {
			return
		}
		if err := st.AddUserToGroup(grpNameEntry.Text, grpPlatEntry.Text, grpUserIDEntry.Text, grpUserNameEntry.Text); err != nil {
			v.reportStatus("Add member failed: " + err.Error())
			return
		}
		grpUserIDEntry.SetText("")
		grpUserNameEntry.SetText("")
		v.Refresh()
	})
	v.groupsUnavailLbl = widget.NewLabel("Bot store unavailable.")
	v.groupsUnavailLbl.Hide()
	v.groupsEmptyLbl = NewCompactRowCard(container.NewThemeOverride(widget.NewLabel("No group members stored yet."), sharedCompactMutedTextTheme))
	v.groupsEmptyLbl.Hide()
	groupsCard := NewSectionCard(
		"Permission Groups",
		"Named user groups referenced by chat command AllowedGroups",
		container.NewVBox(
			container.NewGridWithColumns(5, grpNameEntry, grpPlatEntry, grpUserIDEntry, grpUserNameEntry, addGrpBtn),
			v.groupsUnavailLbl,
			v.groupsEmptyLbl,
			v.groupsBox,
		),
	)

	v.queuesVarsPanel = newPagedSectionPanel([]panelSection{
		{Label: "Variables", Target: v.varsBrowser.card, FillHeight: true},
		{Label: "Execution Queues", Target: queuesCard},
		{Label: "Permission Groups", Target: groupsCard},
	})
	return v.queuesVarsPanel.Root()
}

func (v *BotTabView) botStore() *bot.Store {
	if v.session == nil || v.session.BotEngine() == nil {
		return nil
	}
	return v.session.BotEngine().Store()
}

func (v *BotTabView) refreshQueuesAndVars(b config.BotAutomationConfig) {
	v.ensureBus().RunUI(func() {
		v.refreshQueuesAndVarsLocked(b)
	})
}

type botQueueRowWidgets struct {
	root        fyne.CanvasObject
	rowBox      *fyne.Container
	titleLbl    *widget.Label
	builtInWrap *fyne.Container
	builtInPill *StatusPill
	modePill    *StatusPill
	runPill     *StatusPill
	pendPill    *StatusPill
	capText     *canvas.Text
	data        botQueueRowData
}

func bindBotQueueRow(rw *botQueueRowWidgets, d botQueueRowData) {
	rw.data = d
	if rw.titleLbl.Text != d.displayName {
		rw.titleLbl.SetText(d.displayName)
	}
	if d.isBuiltIn {
		rw.builtInWrap.Show()
	} else {
		rw.builtInWrap.Hide()
	}
	mode := "Concurrent"
	modeTone := badgeSky
	if d.queue.Blocking {
		mode = "Blocking"
		modeTone = badgeSlate
	}
	rw.modePill.SetState(mode, modeTone)

	runTone := badgeSlate
	if d.stat.Running > 0 {
		runTone = badgeSky
	}
	rw.runPill.SetState(fmt.Sprintf("%d Running", d.stat.Running), runTone)

	pendTone := badgeSlate
	if d.stat.Pending > 0 {
		pendTone = badgeAmber
	}
	rw.pendPill.SetState(fmt.Sprintf("%d Pending", d.stat.Pending), pendTone)

	capTxt := fmt.Sprintf("Cap %d", d.queue.MaxPending)
	if rw.capText.Text != capTxt {
		rw.capText.Text = capTxt
		rw.capText.Refresh()
	}
	if rw.rowBox != nil {
		rw.rowBox.Refresh()
	}
	if rw.root != nil {
		rw.root.Refresh()
	}
}

func (v *BotTabView) refreshQueuesAndVarsLocked(b config.BotAutomationConfig) {
	if v.queuesBox != nil {
		statsByID := make(map[string]bot.QueueStat)
		if v.session != nil && v.session.BotEngine() != nil {
			for _, st := range v.session.BotEngine().QueueStats() {
				statsByID[st.ID] = st
			}
		}
		if v.queuesKeyed == nil {
			rowMap := make(map[string]*botQueueRowWidgets)
			v.queuesKeyed = NewKeyedContainer[string, botQueueRowData](
				v.queuesBox,
				func(key string, d botQueueRowData) fyne.CanvasObject {
					builtInPill := NewStatusPill("Built-in", badgeSlate)
					builtInWrap := container.NewCenter(builtInPill)
					rw := &botQueueRowWidgets{
						titleLbl:    widget.NewLabelWithStyle(d.displayName, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
						builtInWrap: builtInWrap,
						builtInPill: builtInPill,
						modePill:    NewStatusPill("Blocking", badgeSlate),
						runPill:     NewStatusPill("0 Running", badgeSlate),
						pendPill:    NewStatusPill("0 Pending", badgeSlate),
						capText:     canvas.NewText("", colorSlateMuted),
						data:        d,
					}
					rw.capText.TextSize = 13

					editBtn := widget.NewButton("Edit", func() {
						v.openQueueDialog(rw.data.idx)
					})
					titleSlot := container.New(&fixedWidthLayout{width: 245}, container.NewHBox(rw.titleLbl, builtInWrap))
					modeSlot := container.New(&fixedWidthLayout{width: 96}, container.NewCenter(rw.modePill))
					rowItems := []fyne.CanvasObject{
						titleSlot,
						modeSlot,
						rw.runPill,
						rw.pendPill,
						newPaddingBox(8, 0, 0, 0, container.NewCenter(rw.capText)),
						layout.NewSpacer(),
						editBtn,
					}
					if !d.isBuiltIn {
						delBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
							cur := rw.data
							msg := fmt.Sprintf("Delete execution queue %q?\n\nActions assigned to this queue will fall back to the default queue.", cur.queue.Name)
							v.confirmDestructiveAction("Delete Queue", msg, "Delete", func() {
								deleted := false
								_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
									delIdx := findItemIndexByID(cfg.Queues, cur.queue.ID, cur.idx, func(it config.BotQueueDef) string { return it.ID })
									if delIdx >= 0 {
										cfg.Queues = slices.Delete(cfg.Queues, delIdx, delIdx+1)
										deleted = true
									}
								})
								if deleted {
									v.reportStatus(fmt.Sprintf("Deleted queue %q.", cur.queue.Name))
								}
							})
						})
						delBtn.Importance = widget.LowImportance
						rowItems = append(rowItems, newPaddingBox(8, 0, 0, 0, delBtn))
					}
					rw.rowBox = container.NewHBox(rowItems...)
					rw.root = NewCompactRowCard(rw.rowBox)
					bindBotQueueRow(rw, d)
					rowMap[key] = rw
					return rw.root
				},
				func(_ fyne.CanvasObject, key string, d botQueueRowData) {
					if rw := rowMap[key]; rw != nil {
						bindBotQueueRow(rw, d)
					}
				},
			)
			v.queuesKeyed.SetDisposeFunc(func(_ fyne.CanvasObject, key string) {
				delete(rowMap, key)
			})
		}
		qItems := make([]KeyedItem[string, botQueueRowData], 0, len(b.Queues))
		for i, q := range b.Queues {
			qItems = append(qItems, KeyedItem[string, botQueueRowData]{
				Key: q.ID,
				Data: botQueueRowData{
					idx:         i,
					queue:       q,
					displayName: v.queueName(b, q.ID),
					stat:        statsByID[q.ID],
					isBuiltIn:   q.ID == "default" || q.ID == "concurrent",
				},
			})
		}
		v.queuesKeyed.Reconcile(qItems)
	}

	st := v.botStore()
	if v.varDeclareGroupSelect != nil {
		v.varDeclareGroupSelect.SetOptions(botGroupNames(b.Variables, func(d config.BotVariableDef) string { return d.Group }))
	}
	if v.varsBrowser != nil {
		type varEntryItem struct {
			item      botBrowserItem
			scopeRank int
			kind      string
			build     func() fyne.CanvasObject
		}
		var entries []varEntryItem
		declaredGlobal := make(map[string]struct{})
		declaredSession := make(map[string]struct{})
		globalCount, sessionCount, runtimeCount, userCount := 0, 0, 0, 0

		for _, dv := range b.Variables {
			dvCopy := dv
			name := strings.TrimSpace(dvCopy.Name)
			if name == "" {
				continue
			}
			isSession := strings.EqualFold(dvCopy.Scope, "session")
			scopeKey := "global"
			scopeLbl := "Global"
			tokenPrefix := "%global."
			dotCol := colorSkyBlue
			scopeRank := 0
			if isSession {
				scopeKey = "session"
				scopeLbl = "Session"
				tokenPrefix = "%session."
				dotCol = colorWarningAmber
				scopeRank = 1
				declaredSession[strings.ToLower(name)] = struct{}{}
				sessionCount++
			} else {
				declaredGlobal[strings.ToLower(name)] = struct{}{}
				globalCount++
			}
			effKind, liveVal := effectiveDeclaredVarKind(dvCopy, st)
			kindLbl := botOptionLabel(botVarKindOptions, effKind)
			token := tokenPrefix + name + "%"
			searchParts := []string{name, token, dvCopy.Group, scopeLbl, effKind, kindLbl}
			// Never include sensitive variable values or defaults in search haystacks.
			if !dvCopy.Sensitive {
				searchParts = append(searchParts, liveVal, dvCopy.DefaultValue)
			}
			entries = append(entries, varEntryItem{
				item: botBrowserItem{
					ID:            varCardKey(scopeKey, name),
					Title:         name,
					Badge:         scopeLbl,
					Enabled:       true,
					DotColor:      dotCol,
					Group:         strings.TrimSpace(dvCopy.Group),
					FallbackKey:   varFallbackUngroupedKey,
					FallbackTitle: "Ungrouped",
					SearchText:    strings.Join(searchParts, " "),
				},
				scopeRank: scopeRank,
				kind:      effKind,
				build: func() fyne.CanvasObject {
					return v.buildDeclaredVarCard(b, dvCopy, st)
				},
			})
		}

		if st != nil {
			for _, ephem := range []bool{false, true} {
				seenMap := declaredGlobal
				scopeLbl := "Global"
				tokenPrefix := "%global."
				scopeRank := 2
				if ephem {
					seenMap = declaredSession
					scopeLbl = "Session"
					tokenPrefix = "%session."
					scopeRank = 3
				}
				isSession := ephem
				for _, ve := range st.ListGlobalVars(ephem) {
					if _, declared := seenMap[strings.ToLower(ve.Key)]; declared {
						continue
					}
					veCopy := ve
					effKind := strings.ToLower(strings.TrimSpace(veCopy.Kind))
					if effKind == "" {
						effKind = "string"
					}
					if effKind == "string" && config.IsJSONStringArray(veCopy.Value) {
						effKind = "list"
					}
					kindLbl := botOptionLabel(botVarKindOptions, effKind)
					token := tokenPrefix + veCopy.Key + "%"
					runtimeCount++
					entries = append(entries, varEntryItem{
						item: botBrowserItem{
							ID:            runtimeVarCardKey(isSession, veCopy.Key),
							Title:         veCopy.Key,
							Badge:         scopeLbl,
							Enabled:       true,
							DotColor:      colorSlateMuted,
							FallbackKey:   varFallbackRuntimeKey,
							FallbackTitle: "Runtime (Undeclared)",
							SearchText:    strings.Join([]string{veCopy.Key, token, scopeLbl, "runtime undeclared", effKind, kindLbl, veCopy.Value}, " "),
						},
						scopeRank: scopeRank,
						kind:      effKind,
						build: func() fyne.CanvasObject {
							return v.buildRuntimeVarCard(veCopy, isSession, st)
						},
					})
				}
			}
			for _, uv := range st.ListUserVars("", "") {
				uvCopy := uv
				effKind := strings.ToLower(strings.TrimSpace(uvCopy.Kind))
				if effKind == "" {
					effKind = "string"
				}
				if effKind == "string" && config.IsJSONStringArray(uvCopy.Value) {
					effKind = "list"
				}
				kindLbl := botOptionLabel(botVarKindOptions, effKind)
				token := "%user." + uvCopy.Key + "%"
				badge := uvCopy.Platform + "/" + uvCopy.UserID
				userCount++
				entries = append(entries, varEntryItem{
					item: botBrowserItem{
						ID:            userVarCardKey(uvCopy.Platform, uvCopy.UserID, uvCopy.Key),
						Title:         uvCopy.Key,
						Badge:         badge,
						Enabled:       true,
						DotColor:      colorSlateMuted,
						FallbackKey:   varFallbackUserKey,
						FallbackTitle: "Per-User",
						SearchText:    strings.Join([]string{uvCopy.Key, token, uvCopy.Platform, uvCopy.UserID, "user per-user", effKind, kindLbl, uvCopy.Value}, " "),
					},
					scopeRank: 4,
					kind:      effKind,
					build: func() fyne.CanvasObject {
						return v.buildUserVarCard(uvCopy, st)
					},
				})
			}
		}

		items := make([]botBrowserItem, len(entries))
		for i := range entries {
			items[i] = entries[i].item
		}
		sortKey := v.varsBrowser.activeSortKey()
		varCmp := func(i, j int) int {
			switch sortKey {
			case "name_desc":
				return compareNaturalFold(items[j].Title, items[i].Title)
			case "scope":
				if c := cmp.Compare(entries[i].scopeRank, entries[j].scopeRank); c != 0 {
					return c
				}
			case "kind":
				if c := compareNaturalFold(entries[i].kind, entries[j].kind); c != 0 {
					return c
				}
			}
			return compareNaturalFold(items[i].Title, items[j].Title)
		}
		for si := range v.varsBrowser.cfg.SortOptions {
			v.varsBrowser.cfg.SortOptions[si].Less = varCmp
		}
		summaryPills := []fyne.CanvasObject{
			NewBadgePill(fmt.Sprintf("%d Vars", len(entries)), badgeSlate),
		}
		if globalCount > 0 {
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d Global", globalCount), badgeSky))
		}
		if sessionCount > 0 {
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d Session", sessionCount), badgeAmber))
		}
		if runtimeCount > 0 {
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d Runtime", runtimeCount), badgeSlate))
		}
		if userCount > 0 {
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d Per-User", userCount), badgeSlate))
		}
		fallbacks := []botBrowserFallbackBucket{
			{Key: varFallbackUngroupedKey, Title: "Ungrouped"},
			{Key: varFallbackRuntimeKey, Title: "Runtime (Undeclared)"},
			{Key: varFallbackUserKey, Title: "Per-User"},
		}
		v.varsBrowser.render(items, summaryPills, fallbacks, func(idx int) fyne.CanvasObject {
			return entries[idx].build()
		})
	}

	if v.groupsBox != nil {
		if v.groupsKeyed == nil {
			lblMap := make(map[string]*widget.Label)
			dataMap := make(map[string]botGroupMemberRowData)
			v.groupsKeyed = NewKeyedContainer[string, botGroupMemberRowData](
				v.groupsBox,
				func(key string, d botGroupMemberRowData) fyne.CanvasObject {
					lbl := widget.NewLabel(fmt.Sprintf("[%s] %s (%s:%s)", d.group, d.member.UserName, d.member.Platform, d.member.UserID))
					lblMap[key] = lbl
					dataMap[key] = d
					rm := widget.NewButton("", func() {
						cur := dataMap[key]
						if store := v.botStore(); store != nil {
							_ = store.RemoveUserFromGroup(cur.group, cur.member.Platform, cur.member.UserID)
							v.Refresh()
						}
					})
					rm.SetIcon(theme.DeleteIcon())
					return container.NewHBox(lbl, layout.NewSpacer(), rm)
				},
				func(_ fyne.CanvasObject, key string, d botGroupMemberRowData) {
					dataMap[key] = d
					if lbl := lblMap[key]; lbl != nil {
						want := fmt.Sprintf("[%s] %s (%s:%s)", d.group, d.member.UserName, d.member.Platform, d.member.UserID)
						if lbl.Text != want {
							lbl.SetText(want)
						}
					}
				},
			)
			v.groupsKeyed.SetDisposeFunc(func(_ fyne.CanvasObject, key string) {
				delete(lblMap, key)
				delete(dataMap, key)
			})
		}
		if st == nil {
			v.groupsKeyed.Reconcile(nil)
			if v.groupsUnavailLbl != nil {
				v.groupsUnavailLbl.Show()
			}
			if v.groupsEmptyLbl != nil {
				v.groupsEmptyLbl.Hide()
			}
		} else {
			if v.groupsUnavailLbl != nil {
				v.groupsUnavailLbl.Hide()
			}
			var items []KeyedItem[string, botGroupMemberRowData]
			for _, grp := range st.ListGroups() {
				for _, mem := range st.ListGroupMembers(grp) {
					k := grp + "\x00" + mem.Platform + "\x00" + mem.UserID
					items = append(items, KeyedItem[string, botGroupMemberRowData]{
						Key:  k,
						Data: botGroupMemberRowData{group: grp, member: mem},
					})
				}
			}
			if v.groupsEmptyLbl != nil {
				if len(items) == 0 {
					v.groupsEmptyLbl.Show()
				} else {
					v.groupsEmptyLbl.Hide()
				}
			}
			v.groupsKeyed.Reconcile(items)
		}
	}
	refreshPanelVScroll(v.queuesVarsPanel.Scroll())
}

func (v *BotTabView) openQueueDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	editing := idx >= 0 && idx < len(cfg.Queues)
	var cur config.BotQueueDef
	if editing {
		cur = cfg.Queues[idx]
	} else {
		cur = config.BotQueueDef{ID: newBotItemID("q"), Blocking: true, MaxPending: 64}
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetText(cur.Name)
	maxEntry := widget.NewEntry()
	maxEntry.SetText(strconv.Itoa(cur.MaxPending))
	blockChk := widget.NewCheck("Blocking (run one action at a time in FIFO order)", nil)
	blockChk.SetChecked(cur.Blocking)

	form := container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Display Name", nameEntry),
			widget.NewFormItem("Max Pending", maxEntry),
		),
		blockChk,
	)
	showCompactBotConfirm("Execution Queue", "Save", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		mp, _ := strconv.Atoi(strings.TrimSpace(maxEntry.Text))
		cur.Name = strings.TrimSpace(nameEntry.Text)
		if cur.Name == "" {
			cur.Name = "Custom Queue"
		}
		cur.MaxPending = max(1, mp)
		cur.Blocking = blockChk.Checked
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if editing && idx < len(b.Queues) {
				b.Queues[idx] = cur
			} else {
				b.Queues = append(b.Queues, cur)
			}
		})
	}, v.window, 480, 340)
}

