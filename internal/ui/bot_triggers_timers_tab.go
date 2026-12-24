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

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/phrase"
)

// --- Sub-tab 3: Triggers & Timers ---

func (v *BotTabView) buildTriggersAndTimersTab() fyne.CanvasObject {
	addTrigBtn := widget.NewButtonWithIcon("Add Trigger", theme.ContentAddIcon(), func() {
		v.openTriggerDialog(-1)
	})
	addTrigBtn.Importance = widget.HighImportance

	v.triggersBrowser = newBotMasterDetailView(botMasterDetailConfig{
		CardTitle:              "Event Triggers",
		CardSubtitle:           "React to stream events (follow/sub/cheer/raid/redemption), plugin triggers, or OBS events",
		ItemNoun:               "trigger",
		ItemNounPlural:         "triggers",
		AllBucketTitle:         "All Triggers",
		SearchPlaceholder:      "Search triggers...",
		EmptyListText:          "No event triggers configured yet. Click 'Add Trigger' to create one.",
		EmptySelectionText:     "Expand a category on the left and select a trigger to inspect, test, or edit it.",
		TipText:                "Tip: Pick a category and trigger on the left to inspect its filters, test-fire it, or jump to its action.",
		CollapseSingleFallback: true,
		HeaderRightExtra:       []fyne.CanvasObject{addTrigBtn},
		Window:                 v.window,
		SortOptions: []botBrowserSortOption{
			{Key: "name_asc", Label: "Name (A–Z)"},
			{Key: "name_desc", Label: "Name (Z–A)"},
			{Key: "source", Label: "Source & Event"},
			{Key: "enabled", Label: "Enabled First"},
		},
		OnRefresh: func() {
			v.refreshCommandsAndTriggers(v.currentConfig().Bot)
		},
	})
	v.triggersBox = v.triggersBrowser.detailBox

	addTimerBtn := widget.NewButtonWithIcon("Add Timer", theme.ContentAddIcon(), func() {
		v.openTimerDialog(-1)
	})
	addTimerBtn.Importance = widget.HighImportance

	v.timerMinGapEntry = NewScrollPassEntry()
	v.timerMinGapEntry.SetPlaceHolder("0")
	v.timerMinGapEntry.SetText(strconv.Itoa(v.currentConfig().Bot.TimerMinGapSeconds))
	v.timerMinGapEntry.OnChanged = func(s string) {
		if v.initializing || v.session == nil {
			return
		}
		trimmed := strings.TrimSpace(s)
		val := 0
		if trimmed != "" {
			n, err := strconv.Atoi(trimmed)
			if err != nil || n < 0 {
				return
			}
			val = n
		}
		_ = v.session.UpdateConfig(func(c *config.Config) {
			c.Bot.TimerMinGapSeconds = val
			config.NormalizeBotAutomationConfig(&c.Bot)
		})
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
	}
	gapSize := v.timerMinGapEntry.MinSize()
	pacingBar := container.NewHBox(
		widget.NewLabel("Min Gap Between Timers (sec):"),
		container.NewGridWrap(fyne.NewSize(72, gapSize.Height), v.timerMinGapEntry),
		container.NewThemeOverride(widget.NewLabel("Spaces eligible timers fairly (0 = off; never delays !commands)"), sharedCompactSubtleTextTheme),
	)

	v.timersBrowser = newBotMasterDetailView(botMasterDetailConfig{
		CardTitle:              "Interval Timers",
		CardSubtitle:           "Fire actions on a fixed interval (optionally requiring live stream & minimum chat lines)",
		ItemNoun:               "timer",
		ItemNounPlural:         "timers",
		AllBucketTitle:         "All Timers",
		SearchPlaceholder:      "Search timers...",
		EmptyListText:          "No timers configured yet. Click 'Add Timer' to create one.",
		EmptySelectionText:     "Expand a category on the left and select a timer to inspect or edit it.",
		TipText:                "Tip: Pick a category and timer on the left to inspect its interval, chat-line gate, and linked action.",
		CollapseSingleFallback: true,
		TopSlot:                pacingBar,
		HeaderRightExtra:       []fyne.CanvasObject{addTimerBtn},
		Window:                 v.window,
		SortOptions: []botBrowserSortOption{
			{Key: "name_asc", Label: "Name (A–Z)"},
			{Key: "name_desc", Label: "Name (Z–A)"},
			{Key: "interval_asc", Label: "Interval (Short → Long)"},
			{Key: "interval_desc", Label: "Interval (Long → Short)"},
			{Key: "enabled", Label: "Enabled First"},
		},
		OnRefresh: func() {
			v.refreshTimersAndVoice(v.currentConfig().Bot)
		},
	})
	v.timersBox = v.timersBrowser.detailBox

	v.triggersTimersPanel = newPagedSectionPanel([]panelSection{
		{Label: "Event Triggers", Target: v.triggersBrowser.card, FillHeight: true},
		{Label: "Interval Timers", Target: v.timersBrowser.card, FillHeight: true},
	})
	v.triggersTimersScroll = v.triggersTimersPanel.Scroll()
	return v.triggersTimersPanel.Root()
}

func formatTimerDuration(sec int) string {
	if sec >= 60 && sec%60 == 0 {
		return fmt.Sprintf("%d min", sec/60)
	}
	return fmt.Sprintf("%ds", sec)
}

// voicePhraseMatchTip renders the single-line hover text listing the phrases a voice command matches.
// The MainWindow tooltip renders through canvas.Text, which cannot display newlines or bullets,
// so this stays plain ASCII on one line.
func voicePhraseMatchTip(expanded []string) string {
	if len(expanded) == 0 {
		return ""
	}
	const maxTipPhrases = 6
	limit := min(len(expanded), maxTipPhrases)
	quoted := make([]string, limit)
	for i := range limit {
		quoted[i] = fmt.Sprintf("%q", expanded[i])
	}
	suffix := ""
	if len(expanded) > limit {
		suffix = fmt.Sprintf(", ...plus %d more", len(expanded)-limit)
	}
	name := "phrases"
	if len(expanded) == 1 {
		name = "phrase"
	}
	return fmt.Sprintf("Matches %d %s: %s%s", len(expanded), name, strings.Join(quoted, ", "), suffix)
}

func (v *BotTabView) hideTooltip() {
	if v.showTooltip != nil {
		v.showTooltip(nil, "", false)
	}
}

func (v *BotTabView) refreshTimersAndVoice(b config.BotAutomationConfig) {
	v.hideTooltip()
	linkIdx := buildBotLinkIndex(b, v)
	timerWidthFn := func() float32 {
		if v.timersBox != nil && v.timersBox.Size().Width > 80 {
			return v.timersBox.Size().Width - 24
		}
		return 640
	}
	voiceWidthFn := func() float32 {
		if v.voiceCmdsBox != nil && v.voiceCmdsBox.Size().Width > 80 {
			return v.voiceCmdsBox.Size().Width - 24
		}
		return 640
	}
	if v.timerMinGapEntry != nil {
		wantText := strconv.Itoa(b.TimerMinGapSeconds)
		curTrimmed := strings.TrimSpace(v.timerMinGapEntry.Text)
		if curTrimmed != wantText && (curTrimmed != "" || b.TimerMinGapSeconds != 0) {
			v.initializing = true
			v.timerMinGapEntry.SetText(wantText)
			v.initializing = false
		}
	}
	if v.timersBrowser != nil {
		enabledCount := 0
		items := make([]botBrowserItem, len(b.Timers))
		for i, t := range b.Timers {
			if t.Enabled {
				enabledCount++
			}
			title := strings.TrimSpace(t.Name)
			if title == "" {
				title = "Timer"
			}
			items[i] = botBrowserItem{
				ID:      t.ID,
				Title:   title,
				Badge:   formatTimerDuration(t.IntervalSeconds),
				Enabled: t.Enabled,
				Group:   strings.TrimSpace(t.Group),
				SearchText: strings.Join([]string{
					t.Name, t.Group, formatTimerDuration(t.IntervalSeconds),
					v.actionName(b, t.ActionID), t.ID,
				}, " "),
			}
		}
		sortKey := v.timersBrowser.activeSortKey()
		tmCmp := func(i, j int) int {
			switch sortKey {
			case "name_desc":
				return compareNaturalFold(items[j].Title, items[i].Title)
			case "interval_asc":
				if c := cmp.Compare(b.Timers[i].IntervalSeconds, b.Timers[j].IntervalSeconds); c != 0 {
					return c
				}
			case "interval_desc":
				if c := cmp.Compare(b.Timers[j].IntervalSeconds, b.Timers[i].IntervalSeconds); c != 0 {
					return c
				}
			case "enabled":
				if b.Timers[i].Enabled != b.Timers[j].Enabled {
					if b.Timers[i].Enabled {
						return -1
					}
					return 1
				}
			}
			return compareNaturalFold(items[i].Title, items[j].Title)
		}
		for si := range v.timersBrowser.cfg.SortOptions {
			v.timersBrowser.cfg.SortOptions[si].Less = tmCmp
		}
		summaryPills := []fyne.CanvasObject{
			NewBadgePill(fmt.Sprintf("%d Timers", len(b.Timers)), badgeSlate),
			NewBadgePill(fmt.Sprintf("%d Enabled", enabledCount), badgeEmerald),
		}
		v.timersBrowser.render(items, summaryPills, nil, func(idx int) fyne.CanvasObject {
			t := b.Timers[idx]
			intervalLabel := "Every " + formatTimerDuration(t.IntervalSeconds)
			var timerMeta []string
			timerMeta = append(timerMeta, intervalLabel)
			if t.InitialDelaySeconds > 0 {
				timerMeta = append(timerMeta, "Start after "+formatTimerDuration(t.InitialDelaySeconds))
			}
			if t.MinChatLines > 0 {
				timerMeta = append(timerMeta, fmt.Sprintf("Min %d chat lines", t.MinChatLines))
			}
			if t.LiveOnly {
				timerMeta = append(timerMeta, "Live stream only")
			}
			if t.ResetOnManualRun {
				timerMeta = append(timerMeta, "Resets on manual run")
			}
			if t.IgnoreMinGap {
				timerMeta = append(timerMeta, "Ignores min gap")
			}
			timerSub := strings.Join(timerMeta, " • ")

			chk := widget.NewCheck("Enabled", func(checked bool) {
				if v.initializing {
					return
				}
				_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
					if curIdx := findItemIndexByID(cfg.Timers, t.ID, idx, func(it config.BotTimerDef) string { return it.ID }); curIdx >= 0 {
						cfg.Timers[curIdx].Enabled = checked
					}
				})
			})
			v.initializing = true
			chk.SetChecked(t.Enabled)
			v.initializing = false

			editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
				v.openTimerDialog(idx)
			})
			delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				msg := fmt.Sprintf("Delete timer %q?", t.Name)
				v.confirmDestructiveAction("Delete Timer", msg, "Delete", func() {
					deleted := false
					_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
						delIdx := findItemIndexByID(cfg.Timers, t.ID, idx, func(it config.BotTimerDef) string { return it.ID })
						if delIdx >= 0 {
							cfg.Timers = slices.Delete(cfg.Timers, delIdx, delIdx+1)
							deleted = true
						}
					})
					if deleted {
						v.reportStatus(fmt.Sprintf("Deleted timer %q.", t.Name))
					}
				})
			})
			delBtn.Importance = widget.MediumImportance
			tLeft := []fyne.CanvasObject{widget.NewLabelWithStyle(t.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})}
			if grp := strings.TrimSpace(t.Group); grp != "" {
				tLeft = append(tLeft, NewBadgePill(grp, badgeAmber))
			}
			tLeft = append(tLeft, NewBadgePill(intervalLabel, badgeSky))
			if t.LiveOnly {
				tLeft = append(tLeft, NewBadgePill("Live Only", badgeEmerald))
			}
			top := container.NewHBox(append(tLeft, layout.NewSpacer(), chk, editBtn, container.NewThemeOverride(delBtn, sharedDangerButtonTheme))...)
			actLink := linkIdx.actionTargetLink(b, t.ActionID, v)
			var leadTap func()
			if actLink.Kind == "missing_action" {
				leadTap = func() { v.openTimerDialog(idx) }
			}
			siblings := linkIdx.siblingLinksFor(t.ActionID, "timer", t.ID)
			pillsRow := buildAssocPillsFlow(v, "", &actLink, leadTap, siblings, botLinkMaxRowSiblingPills, timerWidthFn, "Shared Action Links")
			sub := widget.NewLabel(timerSub)
			sub.Wrapping = fyne.TextWrapWord
			return NewCompactRowCard(container.NewVBox(top, newPaddingBox(2, 2, 0, 1, pillsRow), container.NewThemeOverride(sub, sharedCompactSubtleTextTheme)))
		})
	}

	if v.voiceBrowser != nil {
		fullCfg := v.currentConfig()
		vdOn := fullCfg.EffectiveVoiceDetectionEnabled()
		wakeWord := strings.TrimSpace(fullCfg.VoiceDetection.WakeWord)
		if v.voiceWakeWordEntry != nil && v.voiceWakeWordEntry.Text != fullCfg.VoiceDetection.WakeWord {
			prevInit := v.initializing
			v.initializing = true
			v.voiceWakeWordEntry.SetText(fullCfg.VoiceDetection.WakeWord)
			v.initializing = prevInit
		}
		if v.voiceWakeWindowSelect != nil {
			prevInit := v.initializing
			v.initializing = true
			v.voiceWakeWindowSelect.SetSelected(formatWakeWindowOption(fullCfg.VoiceDetection.EffectiveWakeWindowSec()))
			v.initializing = prevInit
		}
		if v.voiceWakeSoundCheck != nil {
			prevInit := v.initializing
			v.initializing = true
			v.voiceWakeSoundCheck.SetChecked(fullCfg.VoiceDetection.EffectiveWakeSoundEnabled())
			v.initializing = prevInit
		}
		if v.voiceResponseLbl != nil {
			v.voiceResponseLbl.SetText(formatVoiceResponseSummary(fullCfg.VoiceDetection.ResponseVoiceID, fullCfg.VoiceDetection.ResponseSpeed, fullCfg.VoiceDetection.ResponsePitch))
		}
		v.syncVoiceResponseOutputSelect(fullCfg)
		if v.voiceMonitorStatusLbl != nil {
			if vdOn {
				if !strings.Contains(v.voiceMonitorStatusLbl.Text, "Speaking") && !strings.Contains(v.voiceMonitorStatusLbl.Text, "Transcribing") && !strings.HasPrefix(v.voiceMonitorStatusLbl.Text, "Error:") {
					v.voiceMonitorStatusLbl.SetText("Listening")
				}
			} else {
				v.voiceMonitorStatusLbl.SetText("Voice Detection Off")
			}
		}
		if v.voicePausedSlot != nil {
			if !vdOn && len(b.VoiceCommands) > 0 {
				enableVDBtn := widget.NewButton("Enable Voice Detection", func() {
					if v.session != nil {
						_ = v.session.UpdateConfig(func(c *config.Config) {
							c.SetVoiceDetectionEnabled(true)
						})
					}
					v.Refresh()
					if v.onConfigChanged != nil {
						v.onConfigChanged()
					}
					v.reportStatus("Voice Detection enabled for Bot Voice Commands.")
				})
				enableVDBtn.Importance = widget.HighImportance
				banner := container.NewBorder(
					nil, nil, nil,
					enableVDBtn,
					NewCalloutBanner("Voice Detection is disabled — voice commands are paused.", badgeAmber),
				)
				v.voicePausedSlot.Objects = []fyne.CanvasObject{banner}
				v.voicePausedSlot.Show()
			} else {
				v.voicePausedSlot.Objects = nil
				v.voicePausedSlot.Hide()
			}
			v.voicePausedSlot.Refresh()
		}

		enabledCount := 0
		items := make([]botBrowserItem, len(b.VoiceCommands))
		for i, vc := range b.VoiceCommands {
			if vc.Enabled {
				enabledCount++
			}
			title := strings.TrimSpace(vc.Name)
			if title == "" {
				title = strings.TrimSpace(vc.Phrase)
			}
			if title == "" {
				title = "Untitled Voice Command"
			}
			modeLbl := botOptionLabel(botVoiceMatchModeOptions, vc.MatchMode)
			items[i] = botBrowserItem{
				ID:      vc.ID,
				Title:   title,
				Badge:   modeLbl,
				Enabled: vc.Enabled,
				Group:   strings.TrimSpace(vc.Group),
				SearchText: strings.Join([]string{
					vc.Name, vc.Phrase, vc.Group, modeLbl,
					v.actionName(b, vc.ActionID), vc.ID,
				}, " "),
			}
		}
		sortKey := v.voiceBrowser.activeSortKey()
		vcCmp := func(i, j int) int {
			switch sortKey {
			case "name_desc":
				return compareNaturalFold(items[j].Title, items[i].Title)
			case "phrase":
				if c := compareNaturalFold(b.VoiceCommands[i].Phrase, b.VoiceCommands[j].Phrase); c != 0 {
					return c
				}
			case "enabled":
				if b.VoiceCommands[i].Enabled != b.VoiceCommands[j].Enabled {
					if b.VoiceCommands[i].Enabled {
						return -1
					}
					return 1
				}
			}
			return compareNaturalFold(items[i].Title, items[j].Title)
		}
		for si := range v.voiceBrowser.cfg.SortOptions {
			v.voiceBrowser.cfg.SortOptions[si].Less = vcCmp
		}
		summaryPills := []fyne.CanvasObject{
			NewBadgePill(fmt.Sprintf("%d Voice Cmds", len(b.VoiceCommands)), badgeSlate),
			NewBadgePill(fmt.Sprintf("%d Enabled", enabledCount), badgeEmerald),
		}
		v.voiceBrowser.render(items, summaryPills, nil, func(idx int) fyne.CanvasObject {
			item := b.VoiceCommands[idx]
			chk := widget.NewCheck("Enabled", func(checked bool) {
				if v.initializing {
					return
				}
				if v.session != nil {
					_ = v.session.UpdateConfig(func(c *config.Config) {
						if curIdx := findItemIndexByID(c.Bot.VoiceCommands, item.ID, idx, func(it config.BotVoiceCommandDef) string { return it.ID }); curIdx >= 0 {
							c.Bot.VoiceCommands[curIdx].Enabled = checked
							if checked && strings.TrimSpace(c.Bot.VoiceCommands[curIdx].Phrase) != "" {
								c.SetVoiceDetectionEnabled(true)
							}
						}
						config.NormalizeBotAutomationConfig(&c.Bot)
					})
					v.Refresh()
					if v.onConfigChanged != nil {
						v.onConfigChanged()
					}
				}
			})
			v.initializing = true
			chk.SetChecked(item.Enabled)
			v.initializing = false

			editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
				v.openVoiceCmdDialog(idx)
			})
			delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				msg := fmt.Sprintf("Delete voice command %q (%q)?", item.Name, truncateConfirmPreview(item.Phrase, 60))
				v.confirmDestructiveAction("Delete Voice Command", msg, "Delete", func() {
					deleted := false
					_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
						delIdx := findItemIndexByID(cfg.VoiceCommands, item.ID, idx, func(it config.BotVoiceCommandDef) string { return it.ID })
						if delIdx >= 0 {
							cfg.VoiceCommands = slices.Delete(cfg.VoiceCommands, delIdx, delIdx+1)
							deleted = true
						}
					})
					if deleted {
						v.reportStatus(fmt.Sprintf("Deleted voice command %q.", item.Name))
					}
				})
			})
			delBtn.Importance = widget.MediumImportance

			expanded := phrase.Expand(item.Phrase)
			phraseLbl := newHoverText(fmt.Sprintf("%q", item.Phrase), colorSkySoft, 11.5, voicePhraseMatchTip(expanded), v.showTooltip)
			matchLbl := botOptionLabel(botVoiceMatchModeOptions, item.MatchMode)
			topLeft := []fyne.CanvasObject{
				widget.NewLabelWithStyle(item.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			}
			if grp := strings.TrimSpace(item.Group); grp != "" {
				topLeft = append(topLeft, NewBadgePill(grp, badgeAmber))
			}
			topLeft = append(topLeft,
				container.NewCenter(phraseLbl),
				NewBadgePill(matchLbl, badgeSlate),
			)
			if len(expanded) > 1 {
				topLeft = append(topLeft, NewBadgePill(fmt.Sprintf("(%d phrases)", len(expanded)), badgeSlate))
			}
			if item.Enabled && !vdOn {
				topLeft = append(topLeft, NewBadgePill("Paused", badgeAmber))
			}
			top := container.NewHBox(append(topLeft, layout.NewSpacer(), chk, editBtn, container.NewThemeOverride(delBtn, sharedDangerButtonTheme))...)

			metaText := fmt.Sprintf("Cooldown: %ds", item.CooldownSec)
			subTxt := canvas.NewText(metaText, colorSlateMuted)
			subTxt.TextSize = 11
			subItems := []fyne.CanvasObject{container.NewCenter(subTxt)}
			if wakeWord != "" {
				if item.IgnoreWakeWord {
					subItems = append(subItems, NewBadgePill("Always Listens", badgeEmerald))
				} else {
					subItems = append(subItems, NewBadgePill("Requires Wake Phrase", badgeSky))
				}
			}
			actLink := linkIdx.actionTargetLink(b, item.ActionID, v)
			var leadTap func()
			if actLink.Kind == "missing_action" {
				leadTap = func() { v.openVoiceCmdDialog(idx) }
			}
			siblings := linkIdx.siblingLinksFor(item.ActionID, "voice", item.ID)
			pillsRow := buildAssocPillsFlow(v, "", &actLink, leadTap, siblings, botLinkMaxRowSiblingPills, voiceWidthFn, "Shared Action Links")
			return NewCompactRowCard(container.NewVBox(
				top,
				newPaddingBox(2, 2, 0, 1, pillsRow),
				newPaddingBox(2, 1, 0, 1, container.NewHBox(subItems...)),
			))
		})
	}
}

func (v *BotTabView) openTimerDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	editing := idx >= 0 && idx < len(cfg.Timers)
	var cur config.BotTimerDef
	if editing {
		cur = cfg.Timers[idx]
	} else {
		cur = config.BotTimerDef{ID: newBotItemID("tm"), Enabled: true, IntervalSeconds: 300, LiveOnly: true}
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetText(cur.Name)
	existingTmGroups := botGroupNames(cfg.Timers, func(tm config.BotTimerDef) string { return tm.Group })
	groupWidget, groupEntry := newBotGroupSelectEntry(existingTmGroups, cur.Group, "Optional group (e.g. Reminders, Socials)")
	intEntry := widget.NewEntry()
	intEntry.SetText(strconv.Itoa(cur.IntervalSeconds))
	initDelayEntry := widget.NewEntry()
	initDelayEntry.SetPlaceHolder("0 = full interval")
	initDelayEntry.SetText(strconv.Itoa(cur.InitialDelaySeconds))
	linesEntry := widget.NewEntry()
	linesEntry.SetText(strconv.Itoa(cur.MinChatLines))
	liveChk := widget.NewCheck("Only run while stream is live", nil)
	liveChk.SetChecked(cur.LiveOnly)
	resetManualChk := widget.NewCheck("Reset cooldown when action runs manually", nil)
	resetManualChk.SetChecked(cur.ResetOnManualRun)
	ignoreGapChk := widget.NewCheck("Ignore global min gap between timers", nil)
	ignoreGapChk.SetChecked(cur.IgnoreMinGap)

	actLabels, labelToID, idToLabel := v.actionDisplayMap(cfg)
	actSelect := widget.NewSelect(actLabels, nil)
	if lbl, ok := idToLabel[cur.ActionID]; ok {
		actSelect.SetSelected(lbl)
	} else if len(actLabels) > 0 {
		actSelect.SetSelected(actLabels[0])
	}

	actPickerRow := newSearchableSelectTrigger(actSelect, "Select Bot action...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Bot Action",
			"Search Bot actions...",
			botActionPickerItems(cfg, ""),
			labelToID[actSelect.Selected],
			func(it botPickerItem) {
				if lbl, ok := idToLabel[it.Key]; ok {
					actSelect.SetSelected(lbl)
				}
			},
		)
	})

	form := container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Name", nameEntry),
			widget.NewFormItem("Group", groupWidget),
			widget.NewFormItem("Interval (sec)", intEntry),
			widget.NewFormItem("Initial Delay (sec)", initDelayEntry),
			widget.NewFormItem("Min Chat Lines", linesEntry),
			widget.NewFormItem("Action", actPickerRow),
		),
		liveChk,
		resetManualChk,
		ignoreGapChk,
	)
	showCompactBotConfirm("Timer", "Save", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		sec, _ := strconv.Atoi(strings.TrimSpace(intEntry.Text))
		initDelay, _ := strconv.Atoi(strings.TrimSpace(initDelayEntry.Text))
		lines, _ := strconv.Atoi(strings.TrimSpace(linesEntry.Text))
		cur.Name = strings.TrimSpace(nameEntry.Text)
		if cur.Name == "" {
			cur.Name = "Timer"
		}
		cur.Group = strings.TrimSpace(groupEntry.Text)
		cur.IntervalSeconds = max(1, sec)
		cur.InitialDelaySeconds = max(0, initDelay)
		cur.MinChatLines = max(0, lines)
		cur.LiveOnly = liveChk.Checked
		cur.ResetOnManualRun = resetManualChk.Checked
		cur.IgnoreMinGap = ignoreGapChk.Checked
		cur.ActionID = labelToID[actSelect.Selected]
		if v.timersBrowser != nil {
			v.timersBrowser.selectAndReveal(cur.ID, cur.Group)
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if editing && idx < len(b.Timers) {
				b.Timers[idx] = cur
			} else {
				b.Timers = append(b.Timers, cur)
			}
		})
	}, v.window, 500, 400)
}

func (v *BotTabView) openVoiceCmdDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	editing := idx >= 0 && idx < len(cfg.VoiceCommands)
	var cur config.BotVoiceCommandDef
	if editing {
		cur = cfg.VoiceCommands[idx]
	} else {
		cur = config.BotVoiceCommandDef{ID: newBotItemID("vc"), Enabled: true, MatchMode: "contains"}
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetText(cur.Name)
	existingVCGroups := botGroupNames(cfg.VoiceCommands, func(vc config.BotVoiceCommandDef) string { return vc.Group })
	groupWidget, groupEntry := newBotGroupSelectEntry(existingVCGroups, cur.Group, "Optional group (e.g. Audio, Scenes)")
	phraseEntry := widget.NewEntry()
	phraseEntry.SetPlaceHolder("e.g. (activate, switch to) desktop")
	phraseEntry.SetText(cur.Phrase)
	phrasePreviewLbl := widget.NewLabel("")
	phrasePreviewLbl.Wrapping = fyne.TextWrapWord
	phrasePreviewLbl.Hide()
	updatePhrasePreview := func(text string) {
		expanded := phrase.Expand(text)
		if len(expanded) <= 1 {
			phrasePreviewLbl.SetText("")
			phrasePreviewLbl.Hide()
			return
		}
		limit := min(len(expanded), 6)
		quoted := make([]string, limit)
		for i := range limit {
			quoted[i] = fmt.Sprintf("%q", expanded[i])
		}
		suffix := ""
		if len(expanded) > limit {
			suffix = ", …"
		}
		phrasePreviewLbl.SetText(fmt.Sprintf("Expands to %d phrases: %s%s", len(expanded), strings.Join(quoted, ", "), suffix))
		phrasePreviewLbl.Show()
	}
	phraseEntry.OnChanged = updatePhrasePreview
	updatePhrasePreview(cur.Phrase)
	modeSelect := widget.NewSelect(botOptionLabels(botVoiceMatchModeOptions), nil)
	modeSelect.SetSelected(botOptionLabel(botVoiceMatchModeOptions, cur.MatchMode))
	cdEntry := widget.NewEntry()
	cdEntry.SetText(strconv.Itoa(cur.CooldownSec))

	actLabels, labelToID, idToLabel := v.actionDisplayMap(cfg)
	actSelect := widget.NewSelect(actLabels, nil)
	if lbl, ok := idToLabel[cur.ActionID]; ok {
		actSelect.SetSelected(lbl)
	} else if len(actLabels) > 0 {
		actSelect.SetSelected(actLabels[0])
	}

	ignoreWakeChk := widget.NewCheck("Always listen (bypass global wake phrase)", nil)
	ignoreWakeChk.SetChecked(cur.IgnoreWakeWord)
	globalWake := strings.TrimSpace(v.currentConfig().VoiceDetection.WakeWord)
	wakeHintText := "No global wake phrase configured (all enabled phrases match directly)."
	if globalWake != "" {
		wakeHintText = fmt.Sprintf("Global wake phrase is %q — this command waits for it unless bypassed.", globalWake)
	}
	wakeHint := widget.NewLabel(wakeHintText)
	wakeHint.Wrapping = fyne.TextWrapWord

	actPickerRow := newSearchableSelectTrigger(actSelect, "Select Bot action...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Bot Action",
			"Search Bot actions...",
			botActionPickerItems(cfg, ""),
			labelToID[actSelect.Selected],
			func(it botPickerItem) {
				if lbl, ok := idToLabel[it.Key]; ok {
					actSelect.SetSelected(lbl)
				}
			},
		)
	})

	form := container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Name", nameEntry),
			widget.NewFormItem("Group", groupWidget),
			widget.NewFormItem("Phrase", phraseEntry),
			widget.NewFormItem("Match Mode", modeSelect),
			widget.NewFormItem("Cooldown (s)", cdEntry),
			widget.NewFormItem("Action", actPickerRow),
		),
		phrasePreviewLbl,
		ignoreWakeChk,
		wakeHint,
	)
	showCompactBotConfirm("Whisper Voice Command", "Save", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		cd, _ := strconv.Atoi(strings.TrimSpace(cdEntry.Text))
		cur.Name = strings.TrimSpace(nameEntry.Text)
		if cur.Name == "" {
			cur.Name = strings.TrimSpace(phraseEntry.Text)
		}
		cur.Group = strings.TrimSpace(groupEntry.Text)
		cur.Phrase = strings.TrimSpace(phraseEntry.Text)
		cur.MatchMode = botOptionKey(botVoiceMatchModeOptions, modeSelect.Selected)
		cur.IgnoreWakeWord = ignoreWakeChk.Checked
		cur.CooldownSec = max(0, cd)
		cur.ActionID = labelToID[actSelect.Selected]
		if v.voiceBrowser != nil {
			v.voiceBrowser.selectAndReveal(cur.ID, cur.Group)
		}
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				if editing && idx < len(c.Bot.VoiceCommands) {
					c.Bot.VoiceCommands[idx] = cur
				} else {
					c.Bot.VoiceCommands = append(c.Bot.VoiceCommands, cur)
				}
				if cur.Enabled && strings.TrimSpace(cur.Phrase) != "" {
					c.SetVoiceDetectionEnabled(true)
				}
				config.NormalizeBotAutomationConfig(&c.Bot)
			})
			v.Refresh()
			if v.onConfigChanged != nil {
				v.onConfigChanged()
			}
		}
	}, v.window, 520, 430)
}

