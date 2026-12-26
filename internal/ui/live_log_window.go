package ui

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// liveLogWindow represents an active zero-chrome pop-out Live Log window for a saved preset.
type liveLogWindow struct {
	preset config.LiveLogPreset
	win    fyne.Window
	view   *LogsView
}

// Close closes the pop-out window and unsubscribes its live tail listener.
func (lw *liveLogWindow) Close() {
	if lw == nil {
		return
	}
	if lw.view != nil {
		lw.view.Close()
	}
	if lw.win != nil {
		lw.win.Close()
	}
}

func (v *LogsView) effectiveLiveLogPresets() []config.LiveLogPreset {
	if v.session != nil {
		if cfg := v.session.ConfigSnapshot(); cfg != nil {
			presets := cfg.Logging.LiveLogs
			if len(presets) > 0 {
				out := make([]config.LiveLogPreset, len(presets))
				copy(out, presets)
				return out
			}
		}
	}
	return config.DefaultLiveLogPresets()
}

type liveLogCardModel struct {
	preset          config.LiveLogPreset
	loggingOn       bool
	isOverlaySource bool
	sig             string
}

func liveLogCardSignature(p config.LiveLogPreset, loggingOn bool, isOverlaySource bool) string {
	return fmt.Sprintf("%q|%q|%q|%q|%q|%q|%q|%q|%t|%t|%t|%t|%d|%q|%q|%q|%t|%t",
		p.ID, p.Name, p.SessionMode, p.Platform, p.EventType, p.Outcome,
		p.UserQuery, p.TextQuery,
		p.HideBots, p.ShowSummary, p.ShowChatInput, p.ShowSTT,
		p.ChatScale, p.ScrollDirection, p.SummaryPosition, p.GroupMessages, loggingOn, isOverlaySource)
}

func (v *LogsView) buildLiveLogsTab() fyne.CanvasObject {
	headerTitle := canvas.NewText("Saved Live Log Views", colorChromeWhite)
	headerTitle.TextStyle = fyne.TextStyle{Bold: true}
	headerTitle.TextSize = theme.TextHeadingSize()

	headerSub := widget.NewLabel("Click Open Window on any card to launch a dedicated zero-chrome live log window. Use Add Live Log to create custom filtered views.")
	headerSub.Wrapping = fyne.TextWrapWord

	addBtn := widget.NewButtonWithIcon("Add Live Log", theme.ContentAddIcon(), func() {
		v.showLiveLogPresetDialog(nil)
	})
	addBtn.Importance = widget.HighImportance
	v.addLiveLogBtn = addBtn
	if v.session != nil && !v.session.ConfigSnapshot().Logging.Enabled {
		addBtn.Disable()
	}

	headerRow := newPaddingBox(6, 0, 6, 4, container.NewBorder(nil, nil, nil, container.NewCenter(addBtn), container.NewVBox(headerTitle, headerSub)))

	v.liveLogsCardsBox = container.NewVBox()
	v.liveLogsKeyed = NewKeyedContainer(
		v.liveLogsCardsBox,
		func(_ string, m liveLogCardModel) fyne.CanvasObject {
			return v.buildLiveLogPresetCard(m.preset, m.loggingOn, m.isOverlaySource)
		},
		func(obj fyne.CanvasObject, _ string, m liveLogCardModel) {
			holder, ok := obj.(*fyne.Container)
			if !ok || len(holder.Objects) == 0 {
				return
			}
			// Only rebuild card inner content when the preset signature actually changed.
			if cardBox, ok := holder.Objects[0].(*liveLogCardBox); ok && cardBox.sig == m.sig {
				return
			}
			holder.Objects = []fyne.CanvasObject{v.buildLiveLogPresetCardBox(m.preset, m.loggingOn, m.isOverlaySource, m.sig)}
			holder.Refresh()
		},
	)
	v.refreshLiveLogCards()

	makeWorkflowTip := func(title, desc string, accent color.NRGBA) fyne.CanvasObject {
		bar := canvas.NewRectangle(accent)
		bar.SetMinSize(fyne.NewSize(3, 16))
		bar.CornerRadius = 2
		t := canvas.NewText(title, colorChromeWhite)
		t.TextStyle = fyne.TextStyle{Bold: true}
		t.TextSize = 13
		lbl := widget.NewLabel(desc)
		lbl.Wrapping = fyne.TextWrapWord
		return newPaddingBox(4, 2, 4, 2, container.NewVBox(
			container.NewHBox(bar, t),
			container.NewThemeOverride(lbl, sharedMutedTextTheme),
		))
	}

	workflowStrip := container.NewVBox(
		NewSubsectionHeader("Workflow Tips & OBS Integration"),
		NewSubgroupBox(container.NewGridWithColumns(3,
			makeWorkflowTip("Detached Pop-Out Windows", "Open any preset as a compact, borderless feed built for OBS docks or a second monitor.", colorSkyBlue),
			makeWorkflowTip("OBS Browser Overlay", "Assign any saved view to /overlay/chat inside Settings > OBS & Overlays.", colorSuccessGreen),
			makeWorkflowTip("Independent Chat Zoom", "Set custom 50% to 300% text scaling per view without changing the main app.", colorWarningAmber),
		)),
	)

	content := container.NewVBox(
		headerRow,
		widget.NewSeparator(),
		v.liveLogsCardsBox,
		newPaddingBox(6, 8, 6, 0, workflowStrip),
	)
	return newPanelVScroll(newPaddingBox(10, 8, 16, 12, content))
}

type liveLogCardBox struct {
	widget.BaseWidget
	sig   string
	child fyne.CanvasObject
}

func (b *liveLogCardBox) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(b.child)
}

func (v *LogsView) buildLiveLogPresetCard(preset config.LiveLogPreset, loggingOn bool, isOverlaySource bool) fyne.CanvasObject {
	sig := liveLogCardSignature(preset, loggingOn, isOverlaySource)
	return container.NewStack(v.buildLiveLogPresetCardBox(preset, loggingOn, isOverlaySource, sig))
}

func (v *LogsView) buildLiveLogPresetCardBox(preset config.LiveLogPreset, loggingOn bool, isOverlaySource bool, sig string) *liveLogCardBox {
	p := preset
	openBtn := widget.NewButtonWithIcon("Open Window", theme.VisibilityIcon(), func() {
		v.OpenLiveLogWindow(p)
	})
	openBtn.Importance = widget.HighImportance
	if !loggingOn {
		openBtn.Disable()
	}

	editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		cp := p
		v.showLiveLogPresetDialog(&cp)
	})
	editBtn.Importance = widget.MediumImportance

	delBtn := widget.NewButtonWithIcon("Delete", theme.DeleteIcon(), func() {
		v.deleteLiveLogPreset(p.ID)
	})
	delBtn.Importance = widget.MediumImportance

	sessLbl := "All Sessions"
	if strings.EqualFold(strings.TrimSpace(p.SessionMode), "latest") {
		sessLbl = "Latest Session"
	}
	platLbl := strings.TrimSpace(p.Platform)
	if platLbl == "" {
		platLbl = platformOptionAll
	}
	var pills []fyne.CanvasObject
	pills = append(pills, NewBadgePill(sessLbl, badgeSky))
	pills = append(pills, NewBadgePill(platLbl, badgeSlate))
	if evType := strings.TrimSpace(p.EventType); evType != "" && evType != eventTypeAll {
		pills = append(pills, NewBadgePill(evType, badgeAmber))
	}
	if p.HideBots {
		pills = append(pills, NewBadgePill("Hide Bots", badgeEmerald))
	}
	if p.ShowChatInput {
		pills = append(pills, NewBadgePill("Send Chat", badgeSky))
	}
	if p.ShowSTT {
		pills = append(pills, NewBadgePill("STT", badgeSky))
	}
	if p.ChatScale > 0 {
		pills = append(pills, NewBadgePill(fmt.Sprintf("%d%% Scale", NormalizeChatScale(p.ChatScale)), badgeSlate))
	} else {
		pills = append(pills, NewBadgePill("Default Scale", badgeSlate))
	}
	if normDir := config.NormalizePresetScrollDirection(p.ScrollDirection); normDir != "" {
		if normDir == config.ScrollDirectionUp {
			pills = append(pills, NewBadgePill("Scroll Up", badgeSlate))
		} else {
			pills = append(pills, NewBadgePill("Scroll Down", badgeSlate))
		}
	}
	if normPos := config.NormalizePresetSummaryPosition(p.SummaryPosition); normPos != "" {
		if normPos == config.SummaryPositionBottom {
			pills = append(pills, NewBadgePill("Summary: Bottom", badgeSlate))
		} else {
			pills = append(pills, NewBadgePill("Summary: Top", badgeSlate))
		}
	}
	switch config.NormalizePresetGroupMessages(p.GroupMessages) {
	case config.PresetToggleOn:
		pills = append(pills, NewBadgePill("Grouped", badgeSlate))
	case config.PresetToggleOff:
		pills = append(pills, NewBadgePill("Ungrouped", badgeSlate))
	}
	pillsRow := container.NewHBox(pills...)

	actions := container.NewHBox(
		openBtn,
		NewGap(8, 1),
		editBtn,
		NewGap(8, 1),
		container.NewThemeOverride(delBtn, sharedDangerButtonTheme),
	)
	cardBody := newPaddingBox(0, 2, 0, 2, container.NewBorder(nil, nil, container.NewCenter(pillsRow), container.NewCenter(actions), nil))
	card := NewSectionCard(p.Name, "", cardBody)
	if isOverlaySource {
		card.SetHeaderRight(NewBadgePill("OBS Chat Overlay", badgeEmerald))
		card.AccentColor = colorSuccessGreen
	}
	box := &liveLogCardBox{
		sig:   sig,
		child: newPaddingBox(0, 3, 0, 3, card),
	}
	box.ExtendBaseWidget(box)
	return box
}

func (v *LogsView) refreshLiveLogCards() {
	if v.liveLogsCardsBox == nil || v.liveLogsKeyed == nil {
		return
	}
	presets := v.effectiveLiveLogPresets()
	loggingOn := true
	chatOverlayActive := false
	activeOverlayPresetID := ""
	if v.session != nil {
		if cfg := v.session.ConfigSnapshot(); cfg != nil {
			loggingOn = cfg.Logging.Enabled
			if cfg.Logging.Enabled && cfg.WebSocket.ChatOverlayEnabled {
				chatOverlayActive = true
				activeOverlayPresetID = cfg.ResolveLiveLogPreset(cfg.WebSocket.ChatOverlayPresetID).ID
			}
		}
	}
	items := make([]KeyedItem[string, liveLogCardModel], 0, len(presets))
	for _, p := range presets {
		isOverlaySource := chatOverlayActive && activeOverlayPresetID != "" && p.ID == activeOverlayPresetID
		items = append(items, KeyedItem[string, liveLogCardModel]{
			Key: p.ID,
			Data: liveLogCardModel{
				preset:          p,
				loggingOn:       loggingOn,
				isOverlaySource: isOverlaySource,
				sig:             liveLogCardSignature(p, loggingOn, isOverlaySource),
			},
		})
	}
	v.liveLogsKeyed.Reconcile(items)
}

func (v *LogsView) saveLiveLogPreset(p config.LiveLogPreset) {
	v.bus.RunUI(func() {
		if strings.TrimSpace(p.ID) == "" {
			p.ID = fmt.Sprintf("live-log-%d", time.Now().UnixNano())
		}
		if strings.TrimSpace(p.Name) == "" {
			p.Name = "Live Log"
		}

		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				if len(c.Logging.LiveLogs) == 0 {
					c.Logging.LiveLogs = config.DefaultLiveLogPresets()
				}
				replaced := false
				for i := range c.Logging.LiveLogs {
					if c.Logging.LiveLogs[i].ID == p.ID {
						c.Logging.LiveLogs[i] = p
						replaced = true
						break
					}
				}
				if !replaced {
					c.Logging.LiveLogs = append(c.Logging.LiveLogs, p)
				}
			})
		}

		if openWin := v.openLiveWindows[p.ID]; openWin != nil {
			openWin.preset = p
			if openWin.win != nil {
				openWin.win.SetTitle("TownCrier — " + p.Name)
			}
			if openWin.view != nil {
				openWin.view.applyLivePreset(p)
			}
		}

		v.refreshLiveLogCards()
		if v.onLiveLogsChanged != nil {
			v.onLiveLogsChanged()
		}
		v.setStatus(fmt.Sprintf("Saved Live Log '%s'.", p.Name))
	})
}

func (v *LogsView) deleteLiveLogPreset(id string) {
	v.bus.RunUI(func() {
		openWin := v.openLiveWindows[id]
		delete(v.openLiveWindows, id)
		if openWin != nil {
			openWin.Close()
		}

		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				filtered := make([]config.LiveLogPreset, 0, len(c.Logging.LiveLogs))
				for _, item := range c.Logging.LiveLogs {
					if item.ID != id {
						filtered = append(filtered, item)
					}
				}
				c.Logging.LiveLogs = filtered
			})
		}

		v.refreshLiveLogCards()
		if v.onLiveLogsChanged != nil {
			v.onLiveLogsChanged()
		}
		v.setStatus("Removed Live Log card.")
	})
}

// OpenLiveLogWindow opens or focuses a zero-chrome pop-out window for the given LiveLogPreset.
func (v *LogsView) OpenLiveLogWindow(preset config.LiveLogPreset) fyne.Window {
	var result fyne.Window
	v.bus.RunUI(func() {
		if v.openLiveWindows == nil {
			v.openLiveWindows = make(map[string]*liveLogWindow)
		}
		if existing, ok := v.openLiveWindows[preset.ID]; ok && existing != nil && existing.win != nil {
			existing.win.Show()
			bringWindowToForegroundFunc(existing.win)
			result = existing.win
			return
		}

		appInstance := fyne.CurrentApp()
		if appInstance == nil {
			return
		}

		win := appInstance.NewWindow("TownCrier — " + preset.Name)
		win.Resize(fyne.NewSize(860, 514))

		popView := NewLogsViewWithBus(win, v.session, v.bus)
		popView.SetEmoteCache(v.emoteCache)
		popView.SetAvatarCache(v.effectiveAvatarCache())
		popView.SetStatusHandler(v.onStatus)
		popView.SetOnAssignVoice(v.onAssignVoice)
		popView.SetOnLogStyleChanged(v.onLogStyleChanged)
		popView.zeroChrome = true

		content := popView.buildZeroChrome(preset)
		win.SetContent(content)

		lw := &liveLogWindow{
			preset: preset,
			win:    win,
			view:   popView,
		}
		v.openLiveWindows[preset.ID] = lw

		win.SetOnClosed(func() {
			popView.Close()
			v.bus.RunUI(func() {
				if v.openLiveWindows != nil && v.openLiveWindows[preset.ID] == lw {
					delete(v.openLiveWindows, preset.ID)
				}
			})
		})

		win.Show()
		result = win
	})
	return result
}

// buildZeroChrome constructs a zero-configuration-chrome Live Log view for pop-out windows.
// Only the optional Alerts Summary banner and the live log table are rendered.
func (v *LogsView) buildZeroChrome(preset config.LiveLogPreset) fyne.CanvasObject {
	var root fyne.CanvasObject
	v.bus.RunUI(func() {
		v.zeroChrome = true
		v.closed = false
		v.subscribeBus()
		v.resetTaskRunner()
		v.initializing = true
		defer func() { v.initializing = false }()

		v.tooltipBubble, v.tooltipText = buildTooltipBubble()
		v.tooltipLayer = container.NewWithoutLayout(v.tooltipBubble)

		v.initSummaryTotalsBanner()

		v.heldQueueContainer = v.buildHeldQueueBanner()

		v.initListWidget()

		v.summaryTopSlot = container.NewStack()
		v.summaryBottomSlot = container.NewStack()
		v.placeSummaryBanner()

		topItems := []fyne.CanvasObject{
			v.summaryTopSlot,
			v.heldQueueContainer,
			v.buildTableHeader(),
		}
		topSection := container.NewVBox(topItems...)

		v.listBg = canvas.NewRectangle(colorLogViewportBg)
		mainLayout := container.NewBorder(
			topSection,
			v.summaryBottomSlot,
			nil,
			nil,
			container.NewStack(v.listBg, v.listWidget),
		)
		v.chatPanelThemeOverride = container.NewThemeOverride(mainLayout, NewScaledChatTheme(v.chatScaleFactor()))

		v.chatInputBar = v.buildChatInputBar()
		v.toastLayer = v.buildToastLayer()

		v.setLivePresetState(preset)
		v.subscribeLiveTailUI()
		v.refreshQueryUI()

		outerLayout := container.NewBorder(nil, v.chatInputBar, nil, nil, v.chatPanelThemeOverride)
		root = container.NewStack(outerLayout, v.toastLayer, v.tooltipLayer)
	})
	return root
}

func canonicalPlatformOption(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all", "all platforms":
		return platformOptionAll
	case "twitch":
		return "Twitch"
	case "youtube":
		return "YouTube"
	case "tiktok":
		return "TikTok"
	case "kick":
		return "Kick"
	default:
		return platformOptionAll
	}
}

func canonicalEventTypeOption(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all", "all types":
		return eventTypeAll
	case "chat only", "chat messages only", "chat", "message":
		return eventTypeChatOnly
	case "alerts only", "stream alerts & paid only", "alerts":
		return eventTypeAlertsOnly
	case "follows", "follow":
		return eventTypeFollows
	case "subscriptions", "subs & giftsubs", "sub":
		return eventTypeSubs
	case "cheers / gifts", "cheers / super chats / gifts", "cheer":
		return eventTypeCheers
	case "raids / hosts", "raids", "raid":
		return eventTypeRaids
	case "redemptions", "channel point redemptions", "redemption":
		return eventTypeRedemptions
	case "moderation", "moderation actions":
		return eventTypeModeration
	case "voice (stt)", "stt", "voice":
		return eventTypeSTT
	default:
		return eventTypeAll
	}
}

func canonicalOutcomeOption(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all", "all statuses", "all events":
		return outcomeLabelAll
	case "spoken only", "spoken_only":
		return outcomeLabelSpoken
	case "passed filters (spoken + queue-dropped)", "passed filters (spoken + queued)", "passed_filters":
		return outcomeLabelPassed
	case "dropped in queue (stale / panic / mod / skip)", "dropped in queue (stale / panic / skipped)", "dropped_queue":
		return outcomeLabelDroppedQ
	case "filtered out (bot / read rules / blocked)", "filtered out (bots / rules / thresholds)", "filtered_out":
		return outcomeLabelFiltered
	case "moderation actions", "moderation":
		return outcomeLabelMod
	default:
		return outcomeLabelAll
	}
}

func (v *LogsView) setLivePresetState(preset config.LiveLogPreset) {
	v.invalidateCachedLogConfig()
	prevInit := v.initializing
	v.initializing = true
	defer func() { v.initializing = prevInit }()

	sid := sessionIDLatest
	if strings.EqualFold(strings.TrimSpace(preset.SessionMode), "all") {
		sid = sessionIDAll
	}

	platOpt := canonicalPlatformOption(preset.Platform)
	evTypeOpt := canonicalEventTypeOption(preset.EventType)
	outcomeOpt := canonicalOutcomeOption(preset.Outcome)

	if v.platformSel != nil {
		v.platformSel.SetSelected(platOpt)
	}
	if v.eventTypeSel != nil {
		v.eventTypeSel.SetSelected(evTypeOpt)
	}
	if v.outcomeSel != nil {
		v.outcomeSel.SetSelected(outcomeOpt)
	}
	if v.userSearchEntry != nil {
		v.userSearchEntry.SetText(preset.UserQuery)
	}
	if v.textSearchEntry != nil {
		v.textSearchEntry.SetText(preset.TextQuery)
	}
	if v.showSTTCheck != nil {
		v.showSTTCheck.SetChecked(preset.ShowSTT)
	}

	presetCopy := preset
	v.activePreset = &presetCopy
	v.selectedSessionID = sid
	v.selectedSessionIDs = nil
	v.selectedPlatform = normalizePlatformOption(platOpt)
	v.hideBots = preset.HideBots
	v.showSummary = preset.ShowSummary
	v.showSTT = preset.ShowSTT
	v.presetChatScale = preset.ChatScale
	v.presetScrollDir = config.NormalizePresetScrollDirection(preset.ScrollDirection)
	v.presetSummaryPos = config.NormalizePresetSummaryPosition(preset.SummaryPosition)
	v.presetShowChatInput = preset.ShowChatInput
	v.presetGroupMessages = config.NormalizePresetGroupMessages(preset.GroupMessages)
	v.liveTail = true
	v.scrolledFromTop = false
	v.pendingScrollToLive = true
	v.currentPage = 0
	v.styleSeq++
	v.invalidateRowHeights()
	if v.listWidget != nil {
		v.listWidget.DrainPool()
	}

	if v.chatPanelThemeOverride != nil {
		v.chatPanelThemeOverride.Theme = NewScaledChatTheme(v.chatScaleFactor())
		v.chatPanelThemeOverride.Refresh()
	}
	if v.tableHeaderThemeOverride != nil {
		v.tableHeaderThemeOverride.Theme = NewScaledChatTheme(min(v.chatScaleFactor(), 1.0))
		v.tableHeaderThemeOverride.Refresh()
	}

	v.placeSummaryBanner()
	if v.chatTargetPicker != nil {
		if normPlat := normalizePlatformOption(platOpt); normPlat != "" {
			v.chatTargetPicker.SetSelected(normPlat)
		} else {
			v.chatTargetPicker.SetSelected("all")
		}
		v.syncChatTargetPicker()
	}
	v.syncChatInputVisibility()
}

func (v *LogsView) applyLivePreset(preset config.LiveLogPreset) {
	v.bus.RunUI(func() {
		v.setLivePresetState(preset)
		v.refreshQueryUI()
	})
}

func (v *LogsView) previewLiveLogPreset(p config.LiveLogPreset) {
	v.bus.RunUI(func() {
		if strings.TrimSpace(p.ID) == "" {
			return
		}
		if openWin := v.openLiveWindows[p.ID]; openWin != nil {
			if openWin.win != nil && strings.TrimSpace(p.Name) != "" {
				openWin.win.SetTitle("TownCrier — " + strings.TrimSpace(p.Name))
			}
			if openWin.view != nil {
				openWin.view.applyLivePreset(p)
			}
		}
	})
}

func (v *LogsView) showLiveLogPresetDialog(existing *config.LiveLogPreset) {
	title := "Add Live Log"
	preset := config.LiveLogPreset{
		Name:        "New Live Log",
		SessionMode: "latest",
		HideBots:    true,
		ShowSummary: true,
		Platform:    platformOptionAll,
		EventType:   eventTypeAll,
		Outcome:     outcomeLabelAll,
	}
	var originalPreset config.LiveLogPreset
	hasOriginal := existing != nil
	if existing != nil {
		title = "Edit Live Log — " + existing.Name
		preset = *existing
		originalPreset = *existing
	}

	var dialogInitializing = true
	defer func() { dialogInitializing = false }()

	nameEntry := widget.NewEntry()
	nameEntry.SetPlaceHolder("Live Log Name (e.g. Latest Session, Twitch Alerts)...")
	nameEntry.SetText(preset.Name)

	hideBotsCheck := widget.NewCheck("Hide Bots", nil)
	hideBotsCheck.SetChecked(preset.HideBots)

	showSummaryCheck := widget.NewCheck("Show Alerts Summary", nil)
	showSummaryCheck.SetChecked(preset.ShowSummary)

	showChatInputCheck := widget.NewCheck("Send Chat Bar", nil)
	showChatInputCheck.SetChecked(preset.ShowChatInput)

	showSTTCheck := widget.NewCheck("Show STT", nil)
	showSTTCheck.SetChecked(preset.ShowSTT)

	sessionOpts := []string{sessionOptionLatest, sessionOptionAll}
	sessionSel := widget.NewSelect(sessionOpts, nil)
	if strings.EqualFold(strings.TrimSpace(preset.SessionMode), "all") {
		sessionSel.SetSelected(sessionOptionAll)
	} else {
		sessionSel.SetSelected(sessionOptionLatest)
	}

	platSel := widget.NewSelect([]string{platformOptionAll, "Twitch", "YouTube", "TikTok", "Kick"}, nil)
	platSel.SetSelected(canonicalPlatformOption(preset.Platform))

	typeSel := widget.NewSelect([]string{
		eventTypeAll,
		eventTypeChatOnly,
		eventTypeAlertsOnly,
		eventTypeFollows,
		eventTypeSubs,
		eventTypeCheers,
		eventTypeRaids,
		eventTypeRedemptions,
		eventTypeModeration,
		eventTypeSTT,
	}, nil)
	typeSel.SetSelected(canonicalEventTypeOption(preset.EventType))

	statusSel := widget.NewSelect([]string{
		outcomeLabelAll,
		outcomeLabelSpoken,
		outcomeLabelPassed,
		outcomeLabelDroppedQ,
		outcomeLabelFiltered,
		outcomeLabelMod,
	}, nil)
	statusSel.SetSelected(canonicalOutcomeOption(preset.Outcome))

	userEntry := widget.NewEntry()
	userEntry.SetPlaceHolder("Username, display name, or unique user ID...")
	userEntry.SetText(preset.UserQuery)

	msgEntry := widget.NewEntry()
	msgEntry.SetPlaceHolder("Search message or spoken text...")
	msgEntry.SetText(preset.TextQuery)

	defaultPct := v.defaultChatScalePct()
	customScaleEntry := widget.NewEntry()
	customScaleEntry.SetPlaceHolder("50-300")
	initCustomVal := defaultPct
	if preset.ChatScale > 0 {
		initCustomVal = NormalizeChatScale(preset.ChatScale)
	}
	customScaleEntry.SetText(strconv.Itoa(initCustomVal))
	customScaleBox := container.NewBorder(nil, nil, nil, widget.NewLabel("%"), customScaleEntry)

	var scaleSel *widget.Select
	var scrollDirSel *widget.Select
	var summaryPosSel *widget.Select
	var groupSel *widget.Select

	defaultScrollDir := v.defaultLogScrollDirection()
	scrollDefaultOpt := "Default (Scroll Down)"
	if defaultScrollDir == config.ScrollDirectionUp {
		scrollDefaultOpt = "Default (Scroll Up)"
	}
	scrollDirOpts := []string{scrollDefaultOpt, "Scroll Down (Newest at Top)", "Scroll Up (Newest at Bottom)"}

	defaultSummaryPos := v.defaultLogSummaryPosition()
	summaryDefaultOpt := "Default (Top)"
	if defaultSummaryPos == config.SummaryPositionBottom {
		summaryDefaultOpt = "Default (Bottom)"
	}
	summaryPosOpts := []string{summaryDefaultOpt, "Top", "Bottom"}

	groupDefaultOpt := "Default (Off)"
	if v.defaultLogGroupMessages() {
		groupDefaultOpt = "Default (On)"
	}
	groupOpts := []string{groupDefaultOpt, "On", "Off"}

	buildDraft := func(clampCustom bool) (config.LiveLogPreset, bool) {
		draft := preset
		draft.Name = strings.TrimSpace(nameEntry.Text)
		if draft.Name == "" {
			draft.Name = "Live Log"
		}
		if sessionSel.Selected == sessionOptionAll {
			draft.SessionMode = "all"
		} else {
			draft.SessionMode = "latest"
		}
		draft.HideBots = hideBotsCheck.Checked
		draft.ShowSummary = showSummaryCheck.Checked
		draft.ShowChatInput = showChatInputCheck.Checked
		draft.ShowSTT = showSTTCheck.Checked
		draft.Platform = platSel.Selected
		draft.EventType = typeSel.Selected
		draft.Outcome = statusSel.Selected
		draft.UserQuery = strings.TrimSpace(userEntry.Text)
		draft.TextQuery = strings.TrimSpace(msgEntry.Text)

		switch scrollDirSel.Selected {
		case "Scroll Up (Newest at Bottom)":
			draft.ScrollDirection = config.ScrollDirectionUp
		case "Scroll Down (Newest at Top)":
			draft.ScrollDirection = config.ScrollDirectionDown
		default:
			draft.ScrollDirection = ""
		}
		switch summaryPosSel.Selected {
		case "Top":
			draft.SummaryPosition = config.SummaryPositionTop
		case "Bottom":
			draft.SummaryPosition = config.SummaryPositionBottom
		default:
			draft.SummaryPosition = ""
		}
		switch groupSel.Selected {
		case "On":
			draft.GroupMessages = config.PresetToggleOn
		case "Off":
			draft.GroupMessages = config.PresetToggleOff
		default:
			draft.GroupMessages = ""
		}

		pct, isCustom, isInherit := ParseChatScaleLabel(scaleSel.Selected)
		switch {
		case isInherit:
			draft.ChatScale = 0
		case isCustom:
			if clampCustom {
				draft.ChatScale = ParseCustomChatScaleInput(customScaleEntry.Text, defaultPct)
			} else {
				clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(customScaleEntry.Text), "%"))
				val, err := strconv.Atoi(clean)
				if err != nil || val < ChatScaleMin || val > ChatScaleMax {
					return draft, false
				}
				draft.ChatScale = val
			}
		default:
			draft.ChatScale = pct
		}
		return draft, true
	}

	triggerLivePreview := func(clampCustom bool) {
		if dialogInitializing || !hasOriginal {
			return
		}
		if draft, valid := buildDraft(clampCustom); valid {
			v.previewLiveLogPreset(draft)
		}
	}

	scaleSel = widget.NewSelect(ChatScalePresetOptions(defaultPct), func(selected string) {
		_, isCustom, _ := ParseChatScaleLabel(selected)
		if isCustom {
			customScaleBox.Show()
		} else {
			customScaleBox.Hide()
		}
		triggerLivePreview(false)
	})
	initScaleLbl := FormatPresetChatScaleLabel(preset.ChatScale, defaultPct)
	scaleSel.SetSelected(initScaleLbl)
	if initScaleLbl == ChatScaleLabelCustom {
		customScaleBox.Show()
	} else {
		customScaleBox.Hide()
	}

	scrollDirSel = widget.NewSelect(scrollDirOpts, func(_ string) {
		triggerLivePreview(false)
	})
	switch config.NormalizePresetScrollDirection(preset.ScrollDirection) {
	case config.ScrollDirectionUp:
		scrollDirSel.SetSelected("Scroll Up (Newest at Bottom)")
	case config.ScrollDirectionDown:
		scrollDirSel.SetSelected("Scroll Down (Newest at Top)")
	default:
		scrollDirSel.SetSelected(scrollDefaultOpt)
	}

	summaryPosSel = widget.NewSelect(summaryPosOpts, func(_ string) {
		triggerLivePreview(false)
	})
	switch config.NormalizePresetSummaryPosition(preset.SummaryPosition) {
	case config.SummaryPositionTop:
		summaryPosSel.SetSelected("Top")
	case config.SummaryPositionBottom:
		summaryPosSel.SetSelected("Bottom")
	default:
		summaryPosSel.SetSelected(summaryDefaultOpt)
	}

	groupSel = widget.NewSelect(groupOpts, func(_ string) {
		triggerLivePreview(false)
	})
	switch config.NormalizePresetGroupMessages(preset.GroupMessages) {
	case config.PresetToggleOn:
		groupSel.SetSelected("On")
	case config.PresetToggleOff:
		groupSel.SetSelected("Off")
	default:
		groupSel.SetSelected(groupDefaultOpt)
	}

	customScaleEntry.OnChanged = func(_ string) {
		triggerLivePreview(false)
	}
	customScaleEntry.OnSubmitted = func(_ string) {
		parsed := ParseCustomChatScaleInput(customScaleEntry.Text, defaultPct)
		dialogInitializing = true
		customScaleEntry.SetText(strconv.Itoa(parsed))
		dialogInitializing = false
		triggerLivePreview(true)
	}

	nameEntry.OnChanged = func(_ string) { triggerLivePreview(false) }
	hideBotsCheck.OnChanged = func(_ bool) { triggerLivePreview(false) }
	showSummaryCheck.OnChanged = func(_ bool) { triggerLivePreview(false) }
	showChatInputCheck.OnChanged = func(_ bool) { triggerLivePreview(false) }
	showSTTCheck.OnChanged = func(_ bool) { triggerLivePreview(false) }
	sessionSel.OnChanged = func(_ string) { triggerLivePreview(false) }
	platSel.OnChanged = func(_ string) { triggerLivePreview(false) }
	typeSel.OnChanged = func(_ string) { triggerLivePreview(false) }
	statusSel.OnChanged = func(_ string) { triggerLivePreview(false) }
	userEntry.OnChanged = func(_ string) { triggerLivePreview(false) }
	msgEntry.OnChanged = func(_ string) { triggerLivePreview(false) }

	nameRow := container.NewBorder(nil, nil, newFilterFieldLabel("Name:"), nil, nameEntry)
	togglesRow := container.NewHBox(
		hideBotsCheck,
		showSummaryCheck,
		showChatInputCheck,
		showSTTCheck,
		widget.NewSeparator(),
		newFilterFieldLabel("Chat Scale:"),
		newBorderedControl(scaleSel),
		customScaleBox,
	)

	midRow := container.NewGridWithColumns(2,
		container.NewBorder(nil, nil, newFilterFieldLabel("Session:"), nil, newBorderedControl(sessionSel)),
		container.NewBorder(nil, nil, newFilterFieldLabel("Platform:"), nil, newBorderedControl(platSel)),
		container.NewBorder(nil, nil, newFilterFieldLabel("Type:"), nil, newBorderedControl(typeSel)),
		container.NewBorder(nil, nil, newFilterFieldLabel("Status:"), nil, newBorderedControl(statusSel)),
	)

	layoutRow := container.NewGridWithColumns(3,
		container.NewBorder(nil, nil, newFilterFieldLabel("Scroll:"), nil, newBorderedControl(scrollDirSel)),
		container.NewBorder(nil, nil, newFilterFieldLabel("Summary:"), nil, newBorderedControl(summaryPosSel)),
		container.NewBorder(nil, nil, newFilterFieldLabel("Group User:"), nil, newBorderedControl(groupSel)),
	)

	searchRow := container.NewGridWithColumns(2,
		container.NewBorder(nil, nil, newFilterFieldLabel("User / ID:"), nil, userEntry),
		container.NewBorder(nil, nil, newFilterFieldLabel("Message:"), nil, msgEntry),
	)

	formBox := container.NewVBox(
		nameRow,
		togglesRow,
		widget.NewSeparator(),
		midRow,
		layoutRow,
		searchRow,
	)
	formWrap := container.NewPadded(formBox)

	if v.window == nil {
		return
	}
	d := dialog.NewCustomConfirm(title, "Save", "Cancel", formWrap, func(ok bool) {
		if !ok {
			if hasOriginal {
				v.previewLiveLogPreset(originalPreset)
			}
			return
		}
		finalDraft, _ := buildDraft(true)
		v.saveLiveLogPreset(finalDraft)
	}, v.window)
	d.Resize(fyne.NewSize(680, 360))
	d.Show()
}
