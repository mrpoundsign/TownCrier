package ui

import (
	"context"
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
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// --- Sub-tab 1: Commands & Voice ---

func (v *BotTabView) buildCommandsAndVoiceTab() fyne.CanvasObject {
	addCmdBtn := widget.NewButtonWithIcon("Add Command", theme.ContentAddIcon(), func() {
		v.openCommandDialog(-1)
	})
	addCmdBtn.Importance = widget.HighImportance

	v.commandsBrowser = newBotMasterDetailView(botMasterDetailConfig{
		CardTitle:              "Chat Commands",
		CardSubtitle:           "Respond to !commands across connected platforms before TTS chat filters run",
		ItemNoun:               "command",
		ItemNounPlural:         "commands",
		AllBucketTitle:         "All Commands",
		SearchPlaceholder:      "Search commands...",
		EmptyListText:          "No chat commands configured yet. Click 'Add Command' to create one.",
		EmptySelectionText:     "Expand a category on the left and select a command to inspect or edit it.",
		TipText:                "Tip: Pick a category and command on the left to inspect its trigger, cooldowns, and linked action.",
		CollapseSingleFallback: true,
		HeaderRightExtra:       []fyne.CanvasObject{addCmdBtn},
		Window:                 v.window,
		SortOptions: []botBrowserSortOption{
			{Key: "name_asc", Label: "Name (A–Z)"},
			{Key: "name_desc", Label: "Name (Z–A)"},
			{Key: "trigger", Label: "Trigger (A–Z)"},
			{Key: "enabled", Label: "Enabled First"},
		},
		OnRefresh: func() {
			v.refreshCommandsAndTriggers(v.currentConfig().Bot)
		},
	})
	v.commandsBox = v.commandsBrowser.detailBox

	addVoiceBtn := widget.NewButtonWithIcon("Add Voice Command", theme.ContentAddIcon(), func() {
		v.openVoiceCmdDialog(-1)
	})
	addVoiceBtn.Importance = widget.HighImportance

	v.voicePausedSlot = container.NewVBox()
	v.voiceBrowser = newBotMasterDetailView(botMasterDetailConfig{
		CardTitle:              "Whisper Voice Commands",
		CardSubtitle:           "Trigger actions when local Whisper STT hears a spoken phrase on your configured microphone",
		ItemNoun:               "voice command",
		ItemNounPlural:         "voice commands",
		AllBucketTitle:         "All Voice Commands",
		SearchPlaceholder:      "Search voice commands...",
		EmptyListText:          "No voice commands configured yet. Click 'Add Voice Command' to create one.",
		EmptySelectionText:     "Expand a category on the left and select a voice command to inspect or edit it.",
		TipText:                "Tip: Pick a category and voice command on the left to inspect its phrase, match mode, and linked action.",
		CollapseSingleFallback: true,
		TopSlot:                v.voicePausedSlot,
		HeaderRightExtra:       []fyne.CanvasObject{addVoiceBtn},
		Window:                 v.window,
		SortOptions: []botBrowserSortOption{
			{Key: "name_asc", Label: "Name (A–Z)"},
			{Key: "name_desc", Label: "Name (Z–A)"},
			{Key: "phrase", Label: "Phrase (A–Z)"},
			{Key: "enabled", Label: "Enabled First"},
		},
		OnRefresh: func() {
			v.refreshTimersAndVoice(v.currentConfig().Bot)
		},
	})
	v.voiceCmdsBox = v.voiceBrowser.detailBox

	cfg := v.currentConfig()
	v.voiceWakeWordEntry = NewScrollPassEntry()
	v.voiceWakeWordEntry.SetPlaceHolder("Optional, comma-separated (e.g. octothorpe, hey octo, (hey, ok) buddy) — 2–3+ syllables work best")
	v.voiceWakeWordEntry.SetText(cfg.VoiceDetection.WakeWord)
	v.voiceWakeInfoIcon = newHoverIconWithShower(theme.InfoIcon(), fyne.NewSize(16, 16), wakePhraseHoverTip(cfg.VoiceDetection.WakeWord), v.showTooltip, nil)
	v.voiceWakeWordEntry.OnChanged = func(text string) {
		if v.voiceWakeInfoIcon != nil {
			v.voiceWakeInfoIcon.tooltip = wakePhraseHoverTip(text)
		}
	}

	saveWakeSettings := func(word string, windowSec int) {
		clean := strings.TrimSpace(word)
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.VoiceDetection.WakeWord = clean
				if windowSec > 0 {
					c.VoiceDetection.WakeWindowSec = windowSec
				}
				config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
			})
		}
		v.Refresh()
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
		if clean == "" {
			v.reportStatus("Global wake phrase cleared (voice commands listen directly).")
		} else {
			v.reportStatus(fmt.Sprintf("Global wake phrase set to %q.", clean))
		}
	}
	v.voiceWakeWordEntry.OnSubmitted = func(text string) {
		saveWakeSettings(text, 0)
	}

	v.voiceWakeWindowSelect = widget.NewSelect(voiceWakeWindowOptions, func(selected string) {
		if v.initializing {
			return
		}
		sec := parseWakeWindowOption(selected)
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.VoiceDetection.WakeWindowSec = sec
				config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
			})
		}
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
		v.reportStatus(fmt.Sprintf("Wake phrase armed window set to %ds.", sec))
	})
	prevInit := v.initializing
	v.initializing = true
	v.voiceWakeWindowSelect.SetSelected(formatWakeWindowOption(cfg.VoiceDetection.EffectiveWakeWindowSec()))
	v.initializing = prevInit

	saveWakeBtn := widget.NewButton("Save Wake Phrase", func() {
		saveWakeSettings(v.voiceWakeWordEntry.Text, 0)
	})
	clearWakeBtn := widget.NewButton("Clear", func() {
		v.voiceWakeWordEntry.SetText("")
		saveWakeSettings("", 0)
	})

	v.voiceWakeSoundCheck = widget.NewCheck("Play beep when wake phrase activates", func(checked bool) {
		if v.initializing {
			return
		}
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.VoiceDetection.SetWakeSoundEnabled(checked)
			})
		}
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
		if checked {
			v.reportStatus("Wake-phrase activation beep enabled.")
		} else {
			v.reportStatus("Wake-phrase activation beep disabled.")
		}
	})
	prevInitSound := v.initializing
	v.initializing = true
	v.voiceWakeSoundCheck.SetChecked(cfg.VoiceDetection.EffectiveWakeSoundEnabled())
	v.initializing = prevInitSound

	testBeepBtn := widget.NewButton("Test Beep", func() {
		if v.session == nil {
			return
		}
		sess := v.session
		v.ensureTasks().Run(func(context.Context) UIEvent {
			_ = sess.PlayWakeWordChime()
			return nil
		})
	})

	v.voiceResponseLbl = widget.NewLabel(formatVoiceResponseSummary(cfg.VoiceDetection.ResponseVoiceID, cfg.VoiceDetection.ResponseSpeed, cfg.VoiceDetection.ResponsePitch))
	v.voiceResponseLbl.Truncation = fyne.TextTruncateEllipsis
	chooseRespVoiceBtn := widget.NewButtonWithIcon("Choose Voice…", theme.VolumeUpIcon(), func() {
		curVD := v.currentConfig().VoiceDetection
		initVoice := strings.TrimSpace(curVD.ResponseVoiceID)
		initSpeed := curVD.ResponseSpeed
		if initSpeed <= 0 {
			initSpeed = 1.0
		}
		ShowVoiceSpeedPitchDialogOnOutput(v.window, v.session, curVD.ResponseOutputID, "Select Bot / Response Voice", initVoice, initSpeed, curVD.ResponsePitch, func(newVoiceID string, newSpeed, newPitch float32) {
			if v.session != nil {
				_ = v.session.UpdateConfig(func(c *config.Config) {
					c.VoiceDetection.ResponseVoiceID = newVoiceID
					c.VoiceDetection.ResponseSpeed = newSpeed
					c.VoiceDetection.ResponsePitch = config.ClampPitchSemitones(newPitch)
					config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
				})
			}
			v.Refresh()
			if v.onConfigChanged != nil {
				v.onConfigChanged()
			}
			v.reportStatus("Bot / response voice set to " + formatVoiceResponseSummary(newVoiceID, newSpeed, newPitch))
		}, v.onStatus)
	})
	clearRespVoiceBtn := widget.NewButton("Use Default", func() {
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.VoiceDetection.ResponseVoiceID = ""
				c.VoiceDetection.ResponseSpeed = 0
				c.VoiceDetection.ResponsePitch = 0
			})
		}
		v.Refresh()
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
		v.reportStatus("Bot / response voice reset to Global Default.")
	})

	var respOutLabels []string
	respOutLabels, v.voiceRespOutLabelToID, v.voiceRespOutIDToLabel = v.audioOutputDisplayMap(*cfg, cfg.VoiceDetection.ResponseOutputID)
	v.voiceResponseOutSelect = widget.NewSelect(respOutLabels, func(selected string) {
		if v.initializing {
			return
		}
		outID := v.voiceRespOutLabelToID[selected]
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.VoiceDetection.ResponseOutputID = outID
				config.NormalizeVoiceDetectionConfig(&c.VoiceDetection)
			})
		}
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
		v.reportStatus("Bot / response output set to " + selected)
	})
	v.syncVoiceResponseOutputSelect(cfg)

	v.voiceMonitorStatusLbl = widget.NewLabel("Waiting for speech")
	clearFeedBtn := widget.NewButton("Clear Feed", func() {
		v.voiceFeedGen.Add(1)
		if v.session != nil {
			v.session.ClearRecentVoiceTranscripts()
		}
		v.voiceTranscriptHistory = nil
		v.refreshVoiceTranscriptFeed()
	})

	v.voiceTranscriptFeedLbl = widget.NewLabel("No Whisper transcripts heard yet. Speak into your mic or run a test phrase below.")
	v.voiceTranscriptFeedLbl.TextStyle = fyne.TextStyle{Monospace: true}
	v.voiceTranscriptFeedLbl.Wrapping = fyne.TextWrapWord

	v.voiceTranscriptScroll = container.NewVScroll(container.NewThemeOverride(v.voiceTranscriptFeedLbl, NewScaledChatTheme(0.85)))
	v.voiceTranscriptScroll.SetMinSize(fyne.NewSize(420, 130))

	v.voiceTestEntry = NewScrollPassEntry()
	v.voiceTestEntry.SetPlaceHolder("Type a sample phrase (e.g. Octo, say hello. or Auto say hello)")
	v.voiceTestResultLbl = widget.NewLabel("Tip: Whisper adds punctuation (like commas/periods); 'Contains Phrase' ignores punctuation and 'Phonetic / Sound-Alike' matches similar words like \"auto\" or \"otto\" for \"octo\".")
	v.voiceTestResultLbl.Wrapping = fyne.TextWrapWord

	runTestPhrase := func(execute bool) {
		raw := strings.TrimSpace(v.voiceTestEntry.Text)
		if raw == "" {
			v.voiceTestResultLbl.SetText("Enter a phrase above to test matching against your enabled voice commands.")
			return
		}
		if v.session == nil || v.session.BotEngine() == nil {
			v.voiceTestResultLbl.SetText("Bot engine unavailable.")
			return
		}
		ev := v.session.BotEngine().TestVoiceTranscript(raw, execute)
		v.voiceTestResultLbl.SetText(formatVoiceEvalSummary(ev))
	}
	v.voiceTestEntry.OnSubmitted = func(_ string) {
		runTestPhrase(false)
	}
	testMatchBtn := widget.NewButtonWithIcon("Test Match", theme.SearchIcon(), func() {
		runTestPhrase(false)
	})
	testRunBtn := widget.NewButtonWithIcon("Test & Run", theme.MediaPlayIcon(), func() {
		runTestPhrase(true)
	})
	testRunBtn.Importance = widget.HighImportance

	botVoiceCard := NewSectionCard(
		"Bot Voice & Output",
		"Default voice and configured audio output used by Bot / Response TTS actions and voice commands",
		NewSubgroupBox(container.NewVBox(
			NewFormRow(170, "Bot / Response Voice:", container.NewBorder(nil, nil, nil, container.NewHBox(chooseRespVoiceBtn, clearRespVoiceBtn), v.voiceResponseLbl)),
			NewFormRow(170, "Bot / Response Output:", v.voiceResponseOutSelect),
		)),
	)

	wakeForm := NewSubgroupBox(container.NewVBox(
		NewFormRow(170, "Wake Phrase (Optional):", container.NewBorder(nil, nil, nil, container.NewHBox(v.voiceWakeInfoIcon, saveWakeBtn, clearWakeBtn), v.voiceWakeWordEntry)),
		NewFormRow(170, "Armed Window:", container.NewHBox(wrapSelectMinWidth(v.voiceWakeWindowSelect, voiceWakeWindowOptions...))),
		container.NewHBox(v.voiceWakeSoundCheck, testBeepBtn),
	))
	feedHeader := container.NewHBox(NewBadgePill("Whisper Feed", badgeSky), layout.NewSpacer(), v.voiceMonitorStatusLbl, clearFeedBtn)
	testerRow := container.NewBorder(nil, nil, nil, container.NewHBox(testMatchBtn, testRunBtn), v.voiceTestEntry)

	monitorCard := NewSectionCard(
		"Live Whisper Monitor & Voice Command Tester",
		"See what Whisper hears from your mic, set a wake phrase, and test command matching without waiting on audio",
		container.NewVBox(
			NewSubsectionHeader("Wake Phrase"),
			wakeForm,
			NewSubsectionHeader("Live Transcript Feed"),
			feedHeader,
			NewSubgroupBox(v.voiceTranscriptScroll),
			NewSubsectionHeader("Interactive Phrase Tester"),
			testerRow,
			container.NewThemeOverride(v.voiceTestResultLbl, sharedCompactSubtleTextTheme),
		),
	)

	v.commandsPanel = newPagedSectionPanel([]panelSection{
		{Label: "Chat Commands", Target: v.commandsBrowser.card, FillHeight: true},
		{Label: "Whisper Voice", Target: v.voiceBrowser.card, FillHeight: true},
		{Label: "Live Mic Monitor", Target: monitorCard},
	})
	return container.NewBorder(newPaddingBox(0, 0, 0, 6, botVoiceCard), nil, nil, nil, v.commandsPanel.Root())
}

// SyncSTTStatus updates the live Whisper listening indicator in Bot -> Commands & Voice.
func (v *BotTabView) SyncSTTStatus(speaking, transcribing bool, errText string) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Emit(botSTTStatusEvent{
		target:       v,
		speaking:     speaking,
		transcribing: transcribing,
		errText:      errText,
	})
}

func (v *BotTabView) applySTTStatusUI(speaking, transcribing bool, errText string) {
	if v.voiceMonitorStatusLbl == nil {
		return
	}
	if strings.TrimSpace(errText) != "" {
		v.voiceMonitorStatusLbl.SetText("Error: " + strings.TrimSpace(errText))
		return
	}
	switch {
	case transcribing:
		v.voiceMonitorStatusLbl.SetText("Transcribing...")
	case speaking:
		v.voiceMonitorStatusLbl.SetText("Speaking...")
	default:
		if v.currentConfig().EffectiveVoiceDetectionEnabled() {
			v.voiceMonitorStatusLbl.SetText("Listening")
		} else {
			v.voiceMonitorStatusLbl.SetText("Voice Detection Off")
		}
	}
}

// SyncVoiceTranscript appends a live Whisper transcript evaluation to the monitor feed.
func (v *BotTabView) SyncVoiceTranscript(ev bot.VoiceTranscriptEvent) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Emit(botVoiceTranscriptEvent{
		target: v,
		ev:     ev,
		gen:    v.voiceFeedGen.Load(),
	})
}

func (v *BotTabView) refreshVoiceTranscriptFeed() {
	if v.voiceTranscriptFeedLbl == nil {
		return
	}
	items := v.voiceTranscriptHistory

	if len(items) == 0 {
		v.voiceTranscriptFeedLbl.SetText("No Whisper transcripts heard yet. Speak into your mic or run a test phrase below.")
		return
	}
	var sb strings.Builder
	for i, it := range items {
		if i > 0 {
			sb.WriteByte('\n')
		}
		ts := "--:--:--"
		if !it.Timestamp.IsZero() {
			ts = it.Timestamp.Local().Format("15:04:05")
		}
		var meta []string
		if lang := strings.TrimSpace(it.DetectedLang); lang != "" {
			meta = append(meta, lang)
		}
		if it.DecodeMs > 0 {
			meta = append(meta, fmt.Sprintf("%dms", it.DecodeMs))
		}
		metaStr := ""
		if len(meta) > 0 {
			metaStr = " (" + strings.Join(meta, ", ") + ")"
		}
		note := strings.TrimSpace(it.Note)
		if note != "" {
			note = " — " + note
		}
		fmt.Fprintf(&sb, "[%s] %q%s%s", ts, it.RawText, metaStr, note)
	}
	v.voiceTranscriptFeedLbl.SetText(sb.String())
	if v.voiceTranscriptScroll != nil {
		v.voiceTranscriptScroll.ScrollToBottom()
	}
}

func formatVoiceEvalSummary(ev bot.VoiceTranscriptEvent) string {
	var parts []string
	if strings.TrimSpace(ev.Normalized) != "" {
		parts = append(parts, fmt.Sprintf("Normalized: %q", ev.Normalized))
	}
	if strings.TrimSpace(ev.WakeWord) != "" {
		parts = append(parts, fmt.Sprintf("Wake (%s): %s", ev.WakeWord, ev.WakeState))
	}
	header := strings.Join(parts, " • ")
	var lines []string
	if ev.Note != "" {
		lines = append(lines, ev.Note)
	}
	if header != "" {
		lines = append(lines, header)
	}
	for _, m := range ev.Matches {
		state := "WOULD TRIGGER"
		switch {
		case m.Fired:
			state = "FIRED"
		case m.SkipReason != "" && m.SkipReason != "dry run":
			state = "SKIPPED (" + m.SkipReason + ")"
		}
		lines = append(lines, fmt.Sprintf("• %s [%s] → %s (%s)", m.CommandName, state, m.ActionName, botOptionLabel(botVoiceMatchModeOptions, m.MatchMode)))
	}
	return strings.Join(lines, "\n")
}

func (v *BotTabView) syncVoiceResponseOutputSelect(fullCfg *config.Config) {
	if v.voiceResponseOutSelect == nil {
		return
	}
	var cfgVal config.Config
	if fullCfg != nil {
		cfgVal = *fullCfg
	}
	labels, l2id, id2l := v.audioOutputDisplayMap(cfgVal, cfgVal.VoiceDetection.ResponseOutputID)
	v.voiceRespOutLabelToID = l2id
	v.voiceRespOutIDToLabel = id2l
	selected := id2l[""]
	if lbl, ok := id2l[strings.TrimSpace(cfgVal.VoiceDetection.ResponseOutputID)]; ok {
		selected = lbl
	}
	prevInit := v.initializing
	v.initializing = true
	v.voiceResponseOutSelect.Options = labels
	v.voiceResponseOutSelect.SetSelected(selected)
	v.voiceResponseOutSelect.Refresh()
	v.initializing = prevInit
}

func formatVoiceResponseSummary(voiceID string, speed float32, pitch float32) string {
	clean := strings.TrimSpace(voiceID)
	clampedPitch := config.ClampPitchSemitones(pitch)
	if clean == "" {
		if speed > 0 || clampedPitch != 0 {
			var parts []string
			if speed > 0 {
				parts = append(parts, fmt.Sprintf("%.2fx", speed))
			}
			if clampedPitch != 0 {
				parts = append(parts, FormatPitchSemitones(clampedPitch))
			}
			return fmt.Sprintf("Global Default TTS Voice (%s)", strings.Join(parts, " • "))
		}
		return "Global Default TTS Voice"
	}
	if speed > 0 || clampedPitch != 0 {
		return FormatVoiceSpeedPitchSummary(clean, speed, clampedPitch)
	}
	return tts.VoiceDisplayName(clean)
}

func (v *BotTabView) refreshCommandsAndTriggers(b config.BotAutomationConfig) {
	linkIdx := buildBotLinkIndex(b, v)
	cmdWidthFn := func() float32 {
		if v.commandsBox != nil && v.commandsBox.Size().Width > 80 {
			return v.commandsBox.Size().Width - 28
		}
		return 640
	}
	trigWidthFn := func() float32 {
		if v.triggersBox != nil && v.triggersBox.Size().Width > 80 {
			return v.triggersBox.Size().Width - 28
		}
		return 640
	}
	if v.commandsBrowser != nil {
		enabledCount := 0
		items := make([]botBrowserItem, len(b.Commands))
		for i, c := range b.Commands {
			if c.Enabled {
				enabledCount++
			}
			title := strings.TrimSpace(c.Name)
			if title == "" {
				title = strings.TrimSpace(c.Trigger)
			}
			if title == "" {
				title = "Untitled Command"
			}
			actName := v.actionName(b, c.ActionID)
			items[i] = botBrowserItem{
				ID:      c.ID,
				Title:   title,
				Badge:   strings.TrimSpace(c.Trigger),
				Enabled: c.Enabled,
				Group:   strings.TrimSpace(c.Group),
				SearchText: strings.Join([]string{
					c.Name, c.Trigger, strings.Join(c.Aliases, " "), c.Group,
					botOptionLabel(botCommandMatchModeOptions, c.MatchMode),
					strings.Join(c.AllowedRoles, " "), strings.Join(c.AllowedGroups, " "),
					strings.Join(c.Platforms, " "), actName, c.ID,
				}, " "),
			}
		}
		sortKey := v.commandsBrowser.activeSortKey()
		v.commandsBrowser.cfg.SortOptions[0].Less = func(i, j int) int {
			switch sortKey {
			case "name_desc":
				return compareNaturalFold(items[j].Title, items[i].Title)
			case "trigger":
				if c := compareNaturalFold(b.Commands[i].Trigger, b.Commands[j].Trigger); c != 0 {
					return c
				}
			case "enabled":
				if b.Commands[i].Enabled != b.Commands[j].Enabled {
					if b.Commands[i].Enabled {
						return -1
					}
					return 1
				}
			}
			return compareNaturalFold(items[i].Title, items[j].Title)
		}
		// Keep all sort options pointing at the same comparator using activeSortKey.
		for si := range v.commandsBrowser.cfg.SortOptions {
			v.commandsBrowser.cfg.SortOptions[si].Less = v.commandsBrowser.cfg.SortOptions[0].Less
		}
		summaryPills := []fyne.CanvasObject{
			NewBadgePill(fmt.Sprintf("%d Commands", len(b.Commands)), badgeSlate),
			NewBadgePill(fmt.Sprintf("%d Enabled", enabledCount), badgeEmerald),
		}
		v.commandsBrowser.render(items, summaryPills, nil, func(idx int) fyne.CanvasObject {
			c := b.Commands[idx]
			mode := botOptionLabel(botCommandMatchModeOptions, c.MatchMode)
			var details []string
			if len(c.Aliases) > 0 {
				details = append(details, "Aliases: "+strings.Join(c.Aliases, ", "))
			}
			var cdParts []string
			if c.GlobalCooldownSec > 0 {
				cdParts = append(cdParts, fmt.Sprintf("%ds global", c.GlobalCooldownSec))
			}
			if c.UserCooldownSec > 0 {
				cdParts = append(cdParts, fmt.Sprintf("%ds user", c.UserCooldownSec))
			}
			if len(cdParts) > 0 {
				details = append(details, "Cooldown: "+strings.Join(cdParts, " / "))
			}
			if len(c.AllowedRoles) > 0 {
				details = append(details, "Roles: "+strings.Join(c.AllowedRoles, ", "))
			}
			if len(c.AllowedGroups) > 0 {
				details = append(details, "Groups: "+strings.Join(c.AllowedGroups, ", "))
			}
			if len(c.Platforms) > 0 {
				details = append(details, "Platforms: "+strings.Join(c.Platforms, ", "))
			}

			enabledChk := widget.NewCheck("Enabled", func(checked bool) {
				if v.initializing {
					return
				}
				_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
					if curIdx := findItemIndexByID(cfg.Commands, c.ID, idx, func(it config.BotCommandDef) string { return it.ID }); curIdx >= 0 {
						cfg.Commands[curIdx].Enabled = checked
					}
				})
			})
			v.initializing = true
			enabledChk.SetChecked(c.Enabled)
			v.initializing = false

			editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
				v.openCommandDialog(idx)
			})
			delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				msg := fmt.Sprintf("Delete chat command %q (%s)?", c.Name, c.Trigger)
				v.confirmDestructiveAction("Delete Command", msg, "Delete", func() {
					deleted := false
					_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
						delIdx := findItemIndexByID(cfg.Commands, c.ID, idx, func(it config.BotCommandDef) string { return it.ID })
						if delIdx >= 0 {
							cfg.Commands = slices.Delete(cfg.Commands, delIdx, delIdx+1)
							deleted = true
						}
					})
					if deleted {
						v.reportStatus(fmt.Sprintf("Deleted command %q.", c.Name))
					}
				})
			})
			delBtn.Importance = widget.MediumImportance

			trigLbl := canvas.NewText(c.Trigger, colorSkySoft)
			trigLbl.TextStyle = fyne.TextStyle{Monospace: true}
			trigLbl.TextSize = 12
			nameLbl := widget.NewLabelWithStyle(c.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			leftMeta := []fyne.CanvasObject{container.NewCenter(trigLbl), nameLbl}
			if grp := strings.TrimSpace(c.Group); grp != "" {
				leftMeta = append(leftMeta, NewBadgePill(grp, badgeAmber))
			}
			leftMeta = append(leftMeta, NewBadgePill(mode, badgeSlate))
			if c.ConsumeTTS {
				leftMeta = append(leftMeta, NewBadgePill("Suppresses TTS", badgeAmber))
			}
			top := container.NewHBox(append(leftMeta, layout.NewSpacer(), enabledChk, editBtn, container.NewThemeOverride(delBtn, sharedDangerButtonTheme))...)
			actLink := linkIdx.actionTargetLink(b, c.ActionID, v)
			var leadTap func()
			if actLink.Kind == "missing_action" {
				leadTap = func() { v.openCommandDialog(idx) }
			}
			siblings := linkIdx.siblingLinksFor(c.ActionID, "command", c.ID)
			pillsRow := buildAssocPillsFlow(v, "", &actLink, leadTap, siblings, botLinkMaxRowSiblingPills, cmdWidthFn, "Shared Action Links")
			cardBody := []fyne.CanvasObject{top, newPaddingBox(2, 2, 0, 1, pillsRow)}
			if len(details) > 0 {
				subTxt := canvas.NewText(strings.Join(details, " • "), colorSlateMuted)
				subTxt.TextSize = 11
				cardBody = append(cardBody, newPaddingBox(2, 1, 0, 1, subTxt))
			}
			return NewCompactRowCard(container.NewVBox(cardBody...))
		})
	}

	if v.triggersBrowser != nil {
		enabledCount := 0
		items := make([]botBrowserItem, len(b.Triggers))
		for i, t := range b.Triggers {
			if t.Enabled {
				enabledCount++
			}
			src := strings.TrimSpace(t.Source)
			srcShort := "Platform"
			switch {
			case strings.EqualFold(src, "obs_event"):
				srcShort = "OBS"
			case strings.EqualFold(src, "plugin_trigger"):
				srcShort = "Plugin"
			}
			title := strings.TrimSpace(t.Name)
			if title == "" {
				title = strings.TrimSpace(t.EventKind)
			}
			if title == "" {
				title = "Untitled Trigger"
			}
			var evLbl string
			switch {
			case strings.EqualFold(src, "plugin_trigger"):
				evLbl = v.pluginTriggerName(t.EventKind)
			case strings.EqualFold(src, "obs_event"):
				evLbl = botOptionLabel(botOBSEventPresetOptions, t.EventKind)
			default:
				evLbl = botOptionLabel(botPlatformEventOptions, t.EventKind)
			}
			items[i] = botBrowserItem{
				ID:      t.ID,
				Title:   title,
				Badge:   srcShort,
				Enabled: t.Enabled,
				Group:   strings.TrimSpace(t.Group),
				SearchText: strings.Join([]string{
					t.Name, t.Group, srcShort, botOptionLabel(botTriggerSourceOptions, src),
					t.Platform, botOptionLabel(botPlatformOptions, t.Platform),
					t.EventKind, evLbl, t.RewardFilter, t.OBSInputFilter,
					v.actionName(b, t.ActionID), t.ID,
				}, " "),
			}
		}
		sortKey := v.triggersBrowser.activeSortKey()
		trigCmp := func(i, j int) int {
			switch sortKey {
			case "name_desc":
				return compareNaturalFold(items[j].Title, items[i].Title)
			case "source":
				if c := compareNaturalFold(items[i].Badge, items[j].Badge); c != 0 {
					return c
				}
				if c := compareNaturalFold(b.Triggers[i].EventKind, b.Triggers[j].EventKind); c != 0 {
					return c
				}
			case "enabled":
				if b.Triggers[i].Enabled != b.Triggers[j].Enabled {
					if b.Triggers[i].Enabled {
						return -1
					}
					return 1
				}
			}
			return compareNaturalFold(items[i].Title, items[j].Title)
		}
		for si := range v.triggersBrowser.cfg.SortOptions {
			v.triggersBrowser.cfg.SortOptions[si].Less = trigCmp
		}
		summaryPills := []fyne.CanvasObject{
			NewBadgePill(fmt.Sprintf("%d Triggers", len(b.Triggers)), badgeSlate),
			NewBadgePill(fmt.Sprintf("%d Enabled", enabledCount), badgeEmerald),
		}
		v.triggersBrowser.render(items, summaryPills, nil, func(idx int) fyne.CanvasObject {
			t := b.Triggers[idx]
			src := strings.TrimSpace(t.Source)
			var meta []string
			var eventLabel string
			switch {
			case strings.EqualFold(src, "plugin_trigger"):
				eventLabel = v.pluginTriggerName(t.EventKind)
			case strings.EqualFold(src, "obs_event"):
				eventLabel = botOptionLabel(botOBSEventPresetOptions, t.EventKind)
			default:
				eventLabel = botOptionLabel(botPlatformEventOptions, t.EventKind)
				platLabel := botOptionLabel(botPlatformOptions, t.Platform)
				if platLabel != "" {
					meta = append(meta, platLabel)
				}
			}
			meta = append(meta, botOptionLabel(botTriggerSourceOptions, src)+": "+eventLabel)
			if strings.EqualFold(src, "obs_event") {
				if sf := strings.TrimSpace(t.OBSInputFilter); sf != "" {
					meta = append(meta, fmt.Sprintf("Source: %q", sf))
				}
				if ms := strings.ToLower(strings.TrimSpace(t.OBSMuteState)); ms == "muted" || ms == "unmuted" {
					meta = append(meta, botOptionLabel(botOBSMuteStateFilterOptions, ms))
				}
			}
			if rf := strings.TrimSpace(t.RewardFilter); rf != "" {
				modeLbl := ""
				if m := strings.ToLower(strings.TrimSpace(t.ItemFilterMode)); m != "" && m != "exact" {
					modeLbl = " [" + botOptionLabel(botItemFilterModeOptions, m) + "]"
				}
				meta = append(meta, fmt.Sprintf("Item: %q%s", rf, modeLbl))
			}
			if t.MinAmount > 0 || t.MaxAmount > 0 {
				spec, _ := findPlatformEventSpec(t.EventKind)
				unit := platformEventAmountUnit(spec, t.Platform)
				if unit != "" {
					unit = " " + unit
				}
				switch {
				case t.MinAmount > 0 && t.MaxAmount > 0 && t.MinAmount == t.MaxAmount:
					meta = append(meta, fmt.Sprintf("Exact: %g%s", t.MinAmount, unit))
				case t.MinAmount > 0 && t.MaxAmount > 0:
					meta = append(meta, fmt.Sprintf("Range: %g–%g%s", t.MinAmount, t.MaxAmount, unit))
				case t.MinAmount > 0:
					meta = append(meta, fmt.Sprintf("Min: %g+%s", t.MinAmount, unit))
				default:
					meta = append(meta, fmt.Sprintf("Max: ≤%g%s", t.MaxAmount, unit))
				}
			}
			if t.CooldownSec > 0 || t.UserCooldownSec > 0 {
				meta = append(meta, fmt.Sprintf("CD: %ds global / %ds user", t.CooldownSec, t.UserCooldownSec))
			}
			if t.ConsumeTTS {
				meta = append(meta, "Suppresses TTS")
			}
			subText := strings.Join(meta, " • ")

			enabledChk := widget.NewCheck("Enabled", func(checked bool) {
				if v.initializing {
					return
				}
				_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
					if curIdx := findItemIndexByID(cfg.Triggers, t.ID, idx, func(it config.BotTriggerDef) string { return it.ID }); curIdx >= 0 {
						cfg.Triggers[curIdx].Enabled = checked
					}
				})
			})
			v.initializing = true
			enabledChk.SetChecked(t.Enabled)
			v.initializing = false

			testBtn := widget.NewButtonWithIcon("Test", theme.MediaPlayIcon(), func() {
				if v.session == nil || v.session.BotEngine() == nil {
					v.reportStatus("Bot engine unavailable.")
					return
				}
				if err := v.session.BotEngine().TestTrigger(t); err != nil {
					v.reportStatus("Trigger test failed: " + err.Error())
					return
				}
				v.reportStatus(fmt.Sprintf("Tested trigger %q → %s.", t.Name, v.actionName(b, t.ActionID)))
			})
			editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
				v.openTriggerDialog(idx)
			})
			delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				msg := fmt.Sprintf("Delete event trigger %q?", t.Name)
				v.confirmDestructiveAction("Delete Trigger", msg, "Delete", func() {
					deleted := false
					_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
						delIdx := findItemIndexByID(cfg.Triggers, t.ID, idx, func(it config.BotTriggerDef) string { return it.ID })
						if delIdx >= 0 {
							cfg.Triggers = slices.Delete(cfg.Triggers, delIdx, delIdx+1)
							deleted = true
						}
					})
					if deleted {
						v.reportStatus(fmt.Sprintf("Deleted trigger %q.", t.Name))
					}
				})
			})
			delBtn.Importance = widget.MediumImportance
			srcBadge := NewBadgePill(botOptionLabel(botTriggerSourceOptions, src), badgeSky)
			left := []fyne.CanvasObject{widget.NewLabelWithStyle(t.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})}
			if grp := strings.TrimSpace(t.Group); grp != "" {
				left = append(left, NewBadgePill(grp, badgeAmber))
			}
			left = append(left, srcBadge)
			if t.ConsumeTTS {
				left = append(left, NewBadgePill("Suppresses TTS", badgeAmber))
			}
			top := container.NewHBox(append(left, layout.NewSpacer(), enabledChk, testBtn, editBtn, container.NewThemeOverride(delBtn, sharedDangerButtonTheme))...)
			actLink := linkIdx.actionTargetLink(b, t.ActionID, v)
			var leadTap func()
			if actLink.Kind == "missing_action" {
				leadTap = func() { v.openTriggerDialog(idx) }
			}
			siblings := linkIdx.siblingLinksFor(t.ActionID, "trigger", t.ID)
			pillsRow := buildAssocPillsFlow(v, "", &actLink, leadTap, siblings, botLinkMaxRowSiblingPills, trigWidthFn, "Shared Action Links")
			sub := widget.NewLabel(subText)
			sub.Wrapping = fyne.TextWrapWord
			return NewCompactRowCard(container.NewVBox(top, newPaddingBox(2, 2, 0, 1, pillsRow), container.NewThemeOverride(sub, sharedCompactSubtleTextTheme)))
		})
	}
}

func (v *BotTabView) openCommandDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	editing := idx >= 0 && idx < len(cfg.Commands)
	var cur config.BotCommandDef
	if editing {
		cur = cfg.Commands[idx]
	} else {
		cur = config.BotCommandDef{ID: newBotItemID("cmd"), Enabled: true, MatchMode: "prefix"}
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetText(cur.Name)
	existingCmdGroups := botGroupNames(cfg.Commands, func(c config.BotCommandDef) string { return c.Group })
	groupWidget, groupEntry := newBotGroupSelectEntry(existingCmdGroups, cur.Group, "Optional group (e.g. Fun, Mod)")
	trigEntry := widget.NewEntry()
	trigEntry.SetPlaceHolder("!so")
	trigEntry.SetText(cur.Trigger)
	aliasesEntry := widget.NewEntry()
	aliasesEntry.SetPlaceHolder("!shoutout, !sh")
	aliasesEntry.SetText(strings.Join(cur.Aliases, ", "))
	modeSelect := widget.NewSelect(botOptionLabels(botCommandMatchModeOptions), nil)
	modeSelect.SetSelected(botOptionLabel(botCommandMatchModeOptions, cur.MatchMode))
	caseChk := widget.NewCheck("Case Sensitive", nil)
	caseChk.SetChecked(cur.CaseSensitive)
	consumeChk := widget.NewCheck("Suppress TTS Speech (Consume Command)", nil)
	consumeChk.SetChecked(cur.ConsumeTTS)
	globalCDEntry := widget.NewEntry()
	globalCDEntry.SetText(strconv.Itoa(cur.GlobalCooldownSec))
	userCDEntry := widget.NewEntry()
	userCDEntry.SetText(strconv.Itoa(cur.UserCooldownSec))
	rolesEntry := widget.NewEntry()
	rolesEntry.SetPlaceHolder("broadcaster, mod, vip, subscriber (blank = everyone)")
	rolesEntry.SetText(strings.Join(cur.AllowedRoles, ", "))
	groupsEntry := widget.NewEntry()
	groupsEntry.SetPlaceHolder("regulars, team (optional)")
	groupsEntry.SetText(strings.Join(cur.AllowedGroups, ", "))
	platsEntry := widget.NewEntry()
	platsEntry.SetPlaceHolder("twitch, youtube, kick, tiktok (blank = all)")
	platsEntry.SetText(strings.Join(cur.Platforms, ", "))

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
			widget.NewFormItem("Trigger", trigEntry),
			widget.NewFormItem("Match Mode", modeSelect),
			widget.NewFormItem("Aliases", aliasesEntry),
			widget.NewFormItem("Action", actPickerRow),
			widget.NewFormItem("Global CD (s)", globalCDEntry),
			widget.NewFormItem("User CD (s)", userCDEntry),
			widget.NewFormItem("Allowed Roles", rolesEntry),
			widget.NewFormItem("Allowed Groups", groupsEntry),
			widget.NewFormItem("Platforms", platsEntry),
		),
		caseChk,
		consumeChk,
	)

	title := "Add Chat Command"
	if editing {
		title = "Edit Chat Command"
	}
	scrollForm := container.NewVScroll(form)
	scrollForm.SetMinSize(fyne.NewSize(360, 260))
	showCompactBotConfirm(title, "Save", "Cancel", scrollForm, func(ok bool) {
		if !ok {
			return
		}
		gcd, _ := strconv.Atoi(strings.TrimSpace(globalCDEntry.Text))
		ucd, _ := strconv.Atoi(strings.TrimSpace(userCDEntry.Text))
		cur.Name = strings.TrimSpace(nameEntry.Text)
		if cur.Name == "" {
			cur.Name = strings.TrimSpace(trigEntry.Text)
		}
		cur.Group = strings.TrimSpace(groupEntry.Text)
		cur.Trigger = strings.TrimSpace(trigEntry.Text)
		cur.MatchMode = botOptionKey(botCommandMatchModeOptions, modeSelect.Selected)
		cur.Aliases = splitCommaTrim(aliasesEntry.Text)
		cur.CaseSensitive = caseChk.Checked
		cur.ConsumeTTS = consumeChk.Checked
		cur.GlobalCooldownSec = max(0, gcd)
		cur.UserCooldownSec = max(0, ucd)
		cur.AllowedRoles = splitCommaTrim(rolesEntry.Text)
		cur.AllowedGroups = splitCommaTrim(groupsEntry.Text)
		cur.Platforms = splitCommaTrim(platsEntry.Text)
		cur.ActionID = labelToID[actSelect.Selected]
		if v.commandsBrowser != nil {
			v.commandsBrowser.selectAndReveal(cur.ID, cur.Group)
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if editing && idx < len(b.Commands) {
				b.Commands[idx] = cur
			} else {
				b.Commands = append(b.Commands, cur)
			}
		})
	}, v.window, 560, 500)
}

func (v *BotTabView) pluginTriggerOptions() pluginTriggerChoices {
	res := pluginTriggerChoices{
		OptToID:  make(map[string]string),
		IDToOpt:  make(map[string]string),
		IDToDesc: make(map[string]string),
		IDToArgs: make(map[string][]*pluginv1.TriggerArgDescriptor),
	}
	if v.session != nil && v.session.PluginManager() != nil {
		for _, p := range v.session.PluginManager().Plugins() {
			for _, td := range p.Triggers {
				tName := strings.TrimSpace(td.GetName())
				if tName == "" {
					tName = td.GetId()
				}
				lbl := fmt.Sprintf("%s — %s", p.Name, tName)
				res.Options = append(res.Options, lbl)
				res.OptToID[lbl] = td.GetId()
				res.IDToOpt[td.GetId()] = lbl
				res.IDToDesc[td.GetId()] = td.GetDescription()
				if len(td.GetArgs()) > 0 {
					res.IDToArgs[td.GetId()] = td.GetArgs()
				}
			}
		}
	}
	sortStringsNaturalFold(res.Options)
	return res
}

func (v *BotTabView) botTemplateVars(botCfg config.BotAutomationConfig, action *config.BotActionDef) []TemplateVar {
	vars := BotTemplateVarsWithDeclared(botCfg, action, v.botStore())
	if v.session != nil && v.session.PluginManager() != nil {
		vars = append(vars, PluginTriggerTemplateVars(v.session.PluginManager().Plugins())...)
	}
	return vars
}

func (v *BotTabView) openTriggerDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	editing := idx >= 0 && idx < len(cfg.Triggers)
	var cur config.BotTriggerDef
	if editing {
		cur = cfg.Triggers[idx]
	} else {
		cur = config.BotTriggerDef{ID: newBotItemID("trig"), Enabled: true, Source: "platform_event", EventKind: "follow", ItemFilterMode: "exact"}
	}

	actLabels, labelToID, idToLabel := v.actionDisplayMap(cfg)
	existingTrigGroups := botGroupNames(cfg.Triggers, func(t config.BotTriggerDef) string { return t.Group })
	ed := newBotTriggerEditor(v.window, v.session, cur, v.pluginTriggerOptions(), actLabels, labelToID, idToLabel, existingTrigGroups, v.onStatus)

	scroll := newPanelVScroll(ed.CanvasObject())
	scroll.SetMinSize(fyne.NewSize(380, 280))
	ed.SetOnLayoutChanged(func() {
		refreshPanelVScroll(scroll)
	})

	title := "Add Event Trigger"
	if editing {
		title = "Edit Event Trigger"
	}
	showCompactBotConfirm(title, "Save", "Cancel", scroll, func(ok bool) {
		defer ed.Close()
		if !ok {
			return
		}
		ed.ApplyTo(&cur)
		if v.triggersBrowser != nil {
			v.triggersBrowser.selectAndReveal(cur.ID, cur.Group)
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if editing && idx < len(b.Triggers) {
				b.Triggers[idx] = cur
			} else {
				b.Triggers = append(b.Triggers, cur)
			}
		})
	}, v.window, 600, 520)
	ed.Relayout()
}

