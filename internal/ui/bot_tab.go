package ui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// Typed UIBus events owned by BotTabView.
type (
	botOBSStatusEvent struct {
		target *BotTabView
		status obs.ClientStatus
	}
	botSBBridgeStatusEvent struct {
		target *BotTabView
		status streamerbot.BridgeStatus
	}
	botPluginStatusEvent struct {
		target *BotTabView
	}
	botQueuesVarsRefreshEvent struct {
		target *BotTabView
	}
	botSTTStatusEvent struct {
		target       *BotTabView
		speaking     bool
		transcribing bool
		errText      string
	}
	botVoiceTranscriptEvent struct {
		target *BotTabView
		ev     bot.VoiceTranscriptEvent
		gen    uint64
	}
)

func (botOBSStatusEvent) uiEvent()         {}
func (botSBBridgeStatusEvent) uiEvent()    {}
func (botPluginStatusEvent) uiEvent()      {}
func (botQueuesVarsRefreshEvent) uiEvent() {}
func (botSTTStatusEvent) uiEvent()         {}
func (botVoiceTranscriptEvent) uiEvent()   {}

func (botOBSStatusEvent) CoalesceKey() string         { return "bot.obs_status" }
func (botSBBridgeStatusEvent) CoalesceKey() string    { return "bot.sb_bridge_status" }
func (botPluginStatusEvent) CoalesceKey() string      { return "bot.plugin_status" }
func (botQueuesVarsRefreshEvent) CoalesceKey() string { return "bot.queues_vars_refresh" }
func (botSTTStatusEvent) CoalesceKey() string         { return "bot.stt_status" }

// BotTabView provides the UI for Streamer.bot-class Bot Automation (Commands, Triggers,
// Actions & Sub-Actions, Timers, Whisper Voice Commands, Execution Queues, Variables, and OBS Studio v5).
type BotTabView struct {
	window          fyne.Window
	session         *app.Session
	onStatus        func(string)
	onConfigChanged func()

	bus           *UIBus
	ownBus        bool
	busSubscribed bool
	busUnsubs     []func()
	tasks         *TaskRunner
	closed        atomic.Bool

	engineStatusLbl *widget.Label
	obsStatusDot    *cachedSVGImage
	obsStatusLbl    *widget.Label

	commandsBox           *fyne.Container
	triggersBox           *fyne.Container
	commandsBrowser       *botMasterDetailView
	voiceBrowser          *botMasterDetailView
	triggersBrowser       *botMasterDetailView
	timersBrowser         *botMasterDetailView
	varsBrowser           *botMasterDetailView
	commandsPanel         *sectionedPanel
	triggersTimersPanel   *sectionedPanel
	subTabs               *container.AppTabs
	commandsVoiceTabItem  *container.TabItem
	actionsTabItem        *container.TabItem
	triggersTimersTabItem *container.TabItem
	actionsSummaryBox           *fyne.Container
	actionsSearchEntry          *actionSearchEntry
	actionsSidebarList          *VirtualList
	actionsSidebarRows          []botSidebarRowModel
	actionsSidebarEmptyBox      *fyne.Container
	actionsSidebarEmptyLbl      *widget.Label
	actionsSidebarNoMatchLbl    *widget.Label
	actionsSidebarClearBtn      *widget.Button
	actionsSidebarBox           *fyne.Container
	actionsSidebarScroll        *container.Scroll
	actionsBox                  *fyne.Container
	actionsEmptyDetail          fyne.CanvasObject
	actionsNoItemsDetail        fyne.CanvasObject
	actionsDetailScroll         *container.Scroll
	actionsBody                 *fyne.Container
	actionsCard                 *SectionCard
	triggersTimersScroll  *container.Scroll
	timerMinGapEntry      *ScrollPassEntry
	timersBox             *fyne.Container
	voiceCmdsBox          *fyne.Container
	voicePausedSlot       *fyne.Container
	queuesBox             *fyne.Container
	queuesKeyed           *KeyedContainer[string, botQueueRowData]
	varsBox               *fyne.Container
	varDeclareGroupSelect *widget.SelectEntry
	groupsBox             *fyne.Container
	groupsKeyed           *KeyedContainer[string, botGroupMemberRowData]
	groupsEmptyLbl        fyne.CanvasObject
	groupsUnavailLbl      fyne.CanvasObject
	queuesVarsPanel       *sectionedPanel
	queuesTabItem         *container.TabItem
	queuesTabActive       atomic.Bool
	varsRefreshPending    atomic.Bool

	voiceWakeWordEntry     *ScrollPassEntry
	voiceWakeInfoIcon      *hoverIconWidget
	voiceWakeWindowSelect  *widget.Select
	voiceWakeSoundCheck    *widget.Check
	voiceResponseLbl       *widget.Label
	voiceResponseOutSelect *widget.Select
	voiceRespOutLabelToID  map[string]string
	voiceRespOutIDToLabel  map[string]string
	voiceMonitorStatusLbl  *widget.Label
	voiceTranscriptFeedLbl *widget.Label
	voiceTranscriptScroll  *container.Scroll
	voiceTestEntry         *ScrollPassEntry
	voiceTestResultLbl     *widget.Label
	voiceTranscriptHistory []bot.VoiceTranscriptEvent
	voiceFeedGen           atomic.Uint64
	showTooltip            func(obj fyne.CanvasObject, tip string, hovered bool)

	selectedActionID            string
	firstVisibleActionID        string
	pendingScrollActionSidebar  bool
	expandedActions             map[string]bool
	expandedIfSteps             map[string]bool
	expandedCommentBlocks       map[string]bool
	expandedActionGroups        map[string]bool
	searchCollapsedActionGroups map[string]bool
	expandedVars         map[string]bool
	dirtyVarKeys         map[string]bool
	revealedVarKeys      map[string]bool
	testRunWg            sync.WaitGroup

	// OBS tab controls exposed for tests and programmatic updates.
	obsEnabledCheck  *widget.Check
	obsAutoReconnChk *widget.Check
	obsHostEntry     *ScrollPassEntry
	obsPortEntry     *ScrollPassEntry
	obsPasswordEntry *widget.Entry
	obsConnectBtn    *widget.Button
	obsDisconnectBtn *widget.Button
	obsTestBtn       *widget.Button
	obsInventoryLbl  *widget.Label
	obsRefreshBtn    *widget.Button

	// Streamer.bot compatibility tab controls exposed for tests and programmatic updates.
	sbServerStatusDot     *cachedSVGImage
	sbServerStatusLbl     *widget.Label
	sbServerEnabledChk    *widget.Check
	sbDedicatedChk        *widget.Check
	sbDebugLoggingChk     *widget.Check
	sbListenCtrl          *ListenHostControl
	sbServerHostEntry     *ScrollPassEntry
	sbServerHostSelect    *widget.Select
	sbServerHostMap       map[string]string
	sbCustomHostRow       fyne.CanvasObject
	sbRevealLANIPs        bool
	sbRevealNetBtn        *widget.Button
	sbLANIfaces           []ws.NetworkInterface
	sbIfaceEnumerator     func() []ws.NetworkInterface
	sbSharedRawURL        string
	sbDedicatedRawURL     string
	sbServerPortEntry     *ScrollPassEntry
	sbServerPasswordEntry *widget.Entry
	sbGeneratePasswordBtn *widget.Button
	sbCopyPasswordBtn     *widget.Button
	sbServerURLEntry      *ScrollPassEntry
	sbDedicatedURLEntry   *ScrollPassEntry

	sbBridgeStatusDot     *cachedSVGImage
	sbBridgeStatusLbl     *widget.Label
	sbBridgeActionsLbl    *widget.Label
	sbBridgeEnabledChk    *widget.Check
	sbBridgeAutoReconnChk *widget.Check
	sbBridgeForwardChk    *widget.Check
	sbBridgeHostEntry     *ScrollPassEntry
	sbBridgePortEntry     *ScrollPassEntry
	sbBridgeEndpointEntry *ScrollPassEntry
	sbBridgePasswordEntry *widget.Entry
	sbBridgeConnectBtn    *widget.Button
	sbBridgeDisconnBtn    *widget.Button
	sbBridgeTestBtn       *widget.Button

	sbCSharpStatusDot    *cachedSVGImage
	sbCSharpStatusLbl    *widget.Label
	sbAllowOAuthCredsChk *widget.Check
	sbCSharpScriptsBox   *fyne.Container
	sbCSharpResultLbl  *widget.Label
	sbOpenBotDataBtn   *widget.Button

	pluginStatusUnsub func()
	tabHidden         atomic.Bool
	initializing      bool
	confirmActionFn   func(title, message, confirmLabel string, onConfirm func())
	copiedSubActions  *subActionClipboardPayload

	actionsDragLayer    *fyne.Container
	actionsDragLine     *canvas.Rectangle
	actionsDragDot      *canvas.Rectangle
	actionsDragBadgeBg  *canvas.Rectangle
	actionsDragBadgeTxt *canvas.Text
	actionsDragBadge    *fyne.Container
	dragPosFn           func(obj fyne.CanvasObject) fyne.Position
}

// NewBotTabView creates a BotTabView bound to session.
func NewBotTabView(w fyne.Window, sess *app.Session, onStatus func(string)) *BotTabView {
	return NewBotTabViewWithBus(w, sess, onStatus, nil)
}

// NewBotTabViewWithBus creates a BotTabView attached to a shared UIBus.
func NewBotTabViewWithBus(w fyne.Window, sess *app.Session, onStatus func(string), bus *UIBus) *BotTabView {
	v := &BotTabView{
		window:                      w,
		session:                     sess,
		onStatus:                    onStatus,
		bus:                         bus,
		expandedActions:             make(map[string]bool),
		expandedIfSteps:             make(map[string]bool),
		expandedCommentBlocks:       make(map[string]bool),
		expandedActionGroups:        make(map[string]bool),
		searchCollapsedActionGroups: make(map[string]bool),
		expandedVars:                make(map[string]bool),
		dirtyVarKeys:                make(map[string]bool),
	}
	v.ensureBus()
	return v
}

// SetBus attaches a shared UIBus to BotTabView.
func (v *BotTabView) SetBus(bus *UIBus) {
	if bus == nil || v.bus == bus {
		return
	}
	v.unsubscribeBus()
	if v.tasks != nil {
		v.tasks.Close()
		v.tasks = nil
	}
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
	}
	v.bus = bus
	v.varsRefreshPending.Store(false)
	v.subscribeBusEvents()
}

func (v *BotTabView) ensureBus() *UIBus {
	if v.bus == nil {
		v.bus = NewUIBus()
		v.ownBus = true
	}
	if !v.busSubscribed {
		v.subscribeBusEvents()
	}
	return v.bus
}

func (v *BotTabView) ensureTasks() *TaskRunner {
	if v.tasks == nil {
		v.tasks = NewTaskRunner(context.Background(), v.ensureBus())
	}
	return v.tasks
}

func (v *BotTabView) subscribeBusEvents() {
	if v.bus == nil || v.busSubscribed {
		return
	}
	v.busSubscribed = true
	v.busUnsubs = append(v.busUnsubs, v.bus.SubscribeAll(func(ev UIEvent) {
		v.OnEvent(ev)
	}))
}

func (v *BotTabView) unsubscribeBus() {
	for _, unsub := range v.busUnsubs {
		if unsub != nil {
			unsub()
		}
	}
	v.busUnsubs = nil
	v.busSubscribed = false
}

// OnShow implements TabController.
func (v *BotTabView) OnShow() {
	v.tabHidden.Store(false)
	v.Refresh()
}

// OnHide implements TabController.
func (v *BotTabView) OnHide() {
	v.tabHidden.Store(true)
	v.hideTooltip()
}

// Dispose implements TabController.
func (v *BotTabView) Dispose() {
	v.Close()
}

// Close releases background tasks, subscriptions, and owned UIBus resources.
func (v *BotTabView) Close() {
	if v == nil {
		return
	}
	v.closed.Store(true)
	if v.session != nil {
		v.session.SetOnOBSStatus(nil)
		v.session.SetOnStreamerBotBridgeStatus(nil)
	}
	if st := v.botStore(); st != nil {
		st.SetOnChange(nil)
	}
	if v.pluginStatusUnsub != nil {
		v.pluginStatusUnsub()
		v.pluginStatusUnsub = nil
	}
	if v.tasks != nil {
		v.tasks.CloseWithTimeout(2 * time.Second)
	}
	v.unsubscribeBus()
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
	}
}

// OnEvent handles typed UIBus events exclusively on the Fyne UI thread.
func (v *BotTabView) OnEvent(ev UIEvent) {
	if v.closed.Load() {
		return
	}
	switch e := ev.(type) {
	case botOBSStatusEvent:
		if e.target != v {
			return
		}
		v.updateOBSStatusBadge(e.status)
	case botSBBridgeStatusEvent:
		if e.target != v {
			return
		}
		v.updateSBBridgeStatusBadge(e.status)
	case botPluginStatusEvent:
		if e.target != v {
			return
		}
		v.refreshSBCSharpCard(v.readConfig().Bot)
	case botQueuesVarsRefreshEvent:
		if e.target != v {
			return
		}
		v.varsRefreshPending.Store(false)
		if v.varsBox == nil || !v.queuesTabActive.Load() || v.hasDirtyVars() {
			return
		}
		v.refreshQueuesAndVars(v.readConfig().Bot)
	case botSTTStatusEvent:
		if e.target != v {
			return
		}
		v.applySTTStatusUI(e.speaking, e.transcribing, e.errText)
	case botVoiceTranscriptEvent:
		if e.target != v || e.gen != v.voiceFeedGen.Load() {
			return
		}
		v.voiceTranscriptHistory = append(v.voiceTranscriptHistory, e.ev)
		if len(v.voiceTranscriptHistory) > 15 {
			v.voiceTranscriptHistory = v.voiceTranscriptHistory[len(v.voiceTranscriptHistory)-15:]
		}
		v.refreshVoiceTranscriptFeed()
	}
}

func newBotFieldColumn(title string, ctrl fyne.CanvasObject) fyne.CanvasObject {
	txt := title
	if txt == "" {
		txt = " "
	}
	lbl := canvas.NewText(txt, colorSlateMuted)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 11
	return container.NewVBox(lbl, ctrl)
}

// SetStatusHandler registers a status bar callback.
func (v *BotTabView) SetStatusHandler(fn func(string)) {
	v.onStatus = fn
}

// SetOnConfigChanged registers a callback invoked when BotTabView mutates config (e.g. auto-enabling Voice Detection).
func (v *BotTabView) SetOnConfigChanged(fn func()) {
	v.onConfigChanged = fn
}

// SetTooltipShower registers the hover-tooltip presenter (MainWindow reuses its window-level tooltip layer).
func (v *BotTabView) SetTooltipShower(fn func(obj fyne.CanvasObject, tip string, hovered bool)) {
	v.showTooltip = fn
}

func (v *BotTabView) reportStatus(msg string) {
	if v.onStatus != nil {
		v.onStatus(msg)
	}
}

func (v *BotTabView) currentConfig() *config.Config {
	if v.session == nil {
		return config.DefaultConfig()
	}
	return v.session.Config()
}

// readConfig returns a shared immutable config snapshot for read-only UI inspections.
// Callers must not mutate the returned Config or any of its nested slices or maps.
func (v *BotTabView) readConfig() *config.Config {
	if v.session == nil {
		return config.DefaultConfig()
	}
	return v.session.ConfigSnapshot()
}

func (v *BotTabView) updateBotConfig(fn func(b *config.BotAutomationConfig)) error {
	if v.session == nil {
		return nil
	}
	err := v.session.UpdateConfig(func(c *config.Config) {
		fn(&c.Bot)
		config.NormalizeBotAutomationConfig(&c.Bot)
	})
	v.Refresh()
	if v.onConfigChanged != nil {
		v.onConfigChanged()
	}
	return err
}

var botItemIDSeq atomic.Uint64

func newBotItemID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), botItemIDSeq.Add(1))
}

// Build constructs the complete Bot Automation workspace.
func (v *BotTabView) Build() fyne.CanvasObject {
	v.engineStatusLbl = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.obsStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.obsStatusLbl = widget.NewLabelWithStyle("OBS Disconnected", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	v.commandsVoiceTabItem = container.NewTabItemWithIcon("Commands & Voice", theme.MailReplyAllIcon(), container.NewThemeOverride(v.buildCommandsAndVoiceTab(), sharedCompactActionsTheme))
	v.actionsTabItem = container.NewTabItemWithIcon("Actions & Sub-Actions", theme.MediaPlayIcon(), container.NewThemeOverride(v.buildActionsTab(), sharedCompactActionsTheme))
	v.triggersTimersTabItem = container.NewTabItemWithIcon("Triggers & Timers", theme.HistoryIcon(), container.NewThemeOverride(v.buildTriggersAndTimersTab(), sharedCompactActionsTheme))
	v.queuesTabItem = container.NewTabItemWithIcon("Queues & Variables", theme.StorageIcon(), container.NewThemeOverride(v.buildQueuesAndVarsTab(), sharedCompactActionsTheme))
	subTabs := container.NewAppTabs(
		v.commandsVoiceTabItem,
		v.actionsTabItem,
		v.triggersTimersTabItem,
		v.queuesTabItem,
		container.NewTabItemWithIcon("OBS Studio", theme.ComputerIcon(), container.NewThemeOverride(v.buildOBSTab(), sharedCompactActionsTheme)),
		container.NewTabItemWithIcon("Streamer.bot", theme.SettingsIcon(), container.NewThemeOverride(v.buildStreamerBotTab(), sharedCompactActionsTheme)),
	)
	v.subTabs = subTabs
	subTabs.OnSelected = func(item *container.TabItem) {
		active := item == v.queuesTabItem
		v.queuesTabActive.Store(active)
		if active {
			v.refreshQueuesAndVars(v.readConfig().Bot)
		}
	}

	if v.session != nil {
		bus := v.ensureBus()
		v.session.SetOnOBSStatus(func(st obs.ClientStatus) {
			if v.closed.Load() {
				return
			}
			bus.Emit(botOBSStatusEvent{target: v, status: st})
		})
		v.session.SetOnStreamerBotBridgeStatus(func(st streamerbot.BridgeStatus) {
			if v.closed.Load() {
				return
			}
			bus.Emit(botSBBridgeStatusEvent{target: v, status: st})
		})
		if mgr := v.session.PluginManager(); mgr != nil && v.pluginStatusUnsub == nil {
			v.pluginStatusUnsub = mgr.SubscribeStatusChange(func() {
				if v.closed.Load() {
					return
				}
				bus.Emit(botPluginStatusEvent{target: v})
			})
		}
		v.session.AddOnVoiceTranscript(v.SyncVoiceTranscript)
		v.session.AddOnSTTStatus(v.SyncSTTStatus)
		if recent := v.session.RecentVoiceTranscripts(); len(recent) > 0 {
			v.voiceTranscriptHistory = append([]bot.VoiceTranscriptEvent(nil), recent...)
			v.refreshVoiceTranscriptFeed()
		}
	}

	v.Refresh()
	if st := v.botStore(); st != nil {
		st.SetOnChange(v.scheduleQueuesAndVarsRefresh)
	}
	return subTabs
}

func (v *BotTabView) scheduleQueuesAndVarsRefresh() {
	if v.closed.Load() || v.tabHidden.Load() || !v.queuesTabActive.Load() {
		return
	}
	if !v.varsRefreshPending.CompareAndSwap(false, true) {
		return
	}
	if bus := v.bus; bus != nil {
		bus.Emit(botQueuesVarsRefreshEvent{target: v})
	} else {
		v.varsRefreshPending.Store(false)
	}
}

// Refresh reloads all Bot Automation lists and status labels from Session.
func (v *BotTabView) Refresh() {
	v.ensureBus().RunUI(func() {
		cfg := v.currentConfig()
		if v.engineStatusLbl != nil {
			if cfg.Bot.Enabled {
				v.engineStatusLbl.SetText("Bot Engine: Active")
			} else {
				v.engineStatusLbl.SetText("Bot Engine: Disabled (enable in Settings → General)")
			}
		}
		if v.obsStatusLbl != nil {
			st := obs.ClientStatus{State: obs.StateDisconnected}
			if v.session != nil && v.session.BotEngine() != nil && v.session.BotEngine().OBSClient() != nil {
				st = v.session.BotEngine().OBSClient().Status()
			}
			v.updateOBSStatusBadge(st)
		}
		v.refreshCommandsAndTriggers(cfg.Bot)
		v.refreshActions(cfg.Bot)
		v.refreshTimersAndVoice(cfg.Bot)
		v.refreshQueuesAndVarsLocked(cfg.Bot)
		v.syncOBSFieldsFromConfig(cfg.Bot)
		v.syncStreamerBotFieldsFromConfig(cfg.Bot)
	})
}

func (v *BotTabView) updateOBSStatusBadge(st obs.ClientStatus) {
	if v.obsStatusLbl == nil {
		return
	}
	dotRes := resStatusDotSlate
	next := "OBS Disconnected"
	switch st.State {
	case obs.StateConnected:
		dotRes = resStatusDotGreen
		ver := strings.TrimSpace(st.OBSVersion)
		if ver != "" {
			next = fmt.Sprintf("Connected — OBS %s (%s)", ver, st.Address)
		} else {
			next = fmt.Sprintf("Connected — OBS (%s)", st.Address)
		}
	case obs.StateConnecting:
		dotRes = resStatusDotAmber
		next = fmt.Sprintf("Connecting (%s)...", st.Address)
	case obs.StateError:
		dotRes = resStatusDotRed
		next = "OBS Error: " + st.LastError
	}
	setStatusIndicator(v.obsStatusDot, v.obsStatusLbl, dotRes, next)
	v.refreshOBSInventorySummary()
}

func (v *BotTabView) refreshOBSInventorySummary() {
	if v.obsInventoryLbl == nil {
		return
	}
	client := v.obsClient()
	if client == nil || !client.IsConnected() {
		v.obsInventoryLbl.SetText("Connect to OBS Studio to discover scenes, sources, inputs, filters, and transitions automatically.")
		if v.obsRefreshBtn != nil {
			v.obsRefreshBtn.Disable()
		}
		return
	}
	snap := client.DiscoverySnapshot()
	cur := snap.CurrentScene
	if cur == "" {
		cur = "(unknown)"
	}
	v.obsInventoryLbl.SetText(fmt.Sprintf(
		"Discovered: %d scenes • %d inputs • %d transitions • Active scene: %s",
		len(snap.Scenes), len(snap.Inputs), len(snap.Transitions), cur,
	))
	if v.obsRefreshBtn != nil {
		v.obsRefreshBtn.Enable()
	}
}

func (v *BotTabView) obsClient() *obs.Client {
	if v.session == nil || v.session.BotEngine() == nil {
		return nil
	}
	return v.session.BotEngine().OBSClient()
}

func sortedDisplayIndices[T any](items []T, nameFn func(T) string) []int {
	indices := make([]int, len(items))
	for i := range items {
		indices[i] = i
	}
	slices.SortFunc(indices, func(i, j int) int {
		if c := compareNaturalFold(nameFn(items[i]), nameFn(items[j])); c != 0 {
			return c
		}
		return cmp.Compare(i, j)
	})
	return indices
}

func sortedActionIndices(actions []config.BotActionDef) []int {
	return sortedDisplayIndices(actions, func(a config.BotActionDef) string {
		n := strings.TrimSpace(a.Name)
		if n == "" {
			return "Untitled Action"
		}
		return n
	})
}

func actionGroupNames(actions []config.BotActionDef) []string {
	seen := make(map[string]string)
	for _, a := range actions {
		g := strings.TrimSpace(a.Group)
		if g == "" {
			continue
		}
		key := strings.ToLower(g)
		if _, ok := seen[key]; !ok {
			seen[key] = g
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for _, g := range seen {
		out = append(out, g)
	}
	sortStringsNaturalFold(out)
	return out
}

func actionDisplayLabel(a config.BotActionDef) string {
	name := strings.TrimSpace(a.Name)
	if name == "" {
		name = "Untitled Action"
	}
	if grp := strings.TrimSpace(a.Group); grp != "" {
		return grp + " / " + name
	}
	return name
}

func sortedActionIndicesByGroup(actions []config.BotActionDef) []int {
	indices := make([]int, len(actions))
	for i := range actions {
		indices[i] = i
	}
	slices.SortFunc(indices, func(i, j int) int {
		gi := strings.TrimSpace(actions[i].Group)
		gj := strings.TrimSpace(actions[j].Group)
		if (gi == "") != (gj == "") {
			if gi == "" {
				return 1
			}
			return -1
		}
		if c := compareNaturalFold(gi, gj); c != 0 {
			return c
		}
		ni := strings.TrimSpace(actions[i].Name)
		if ni == "" {
			ni = "Untitled Action"
		}
		nj := strings.TrimSpace(actions[j].Name)
		if nj == "" {
			nj = "Untitled Action"
		}
		if c := compareNaturalFold(ni, nj); c != 0 {
			return c
		}
		return cmp.Compare(i, j)
	})
	return indices
}

func (v *BotTabView) actionDisplayMap(b config.BotAutomationConfig) (labels []string, labelToID map[string]string, idToLabel map[string]string) {
	labelToID = make(map[string]string, len(b.Actions))
	idToLabel = make(map[string]string, len(b.Actions))

	nameCounts := make(map[string]int, len(b.Actions))
	baseNames := make([]string, len(b.Actions))
	for i, a := range b.Actions {
		lbl := actionDisplayLabel(a)
		baseNames[i] = lbl
		nameCounts[lbl]++
	}

	seenCounts := make(map[string]int, len(b.Actions))
	for _, i := range sortedActionIndicesByGroup(b.Actions) {
		a := b.Actions[i]
		name := baseNames[i]
		lbl := name
		if nameCounts[name] > 1 {
			seenCounts[name]++
			lbl = fmt.Sprintf("%s (#%d)", name, seenCounts[name])
		}
		labels = append(labels, lbl)
		labelToID[lbl] = a.ID
		idToLabel[a.ID] = lbl
	}
	return labels, labelToID, idToLabel
}

func (v *BotTabView) actionName(b config.BotAutomationConfig, actionID string) string {
	clean := strings.TrimSpace(actionID)
	for _, a := range b.Actions {
		if a.ID == clean {
			return actionDisplayLabel(a)
		}
	}
	for _, a := range b.Actions {
		if strings.EqualFold(strings.TrimSpace(a.Name), clean) {
			return actionDisplayLabel(a)
		}
	}
	if clean == "" {
		return "(none)"
	}
	return actionID
}

func (v *BotTabView) queueDisplayMap(b config.BotAutomationConfig) (labels []string, labelToID map[string]string, idToLabel map[string]string) {
	labelToID = make(map[string]string, len(b.Queues))
	idToLabel = make(map[string]string, len(b.Queues))

	nameCounts := make(map[string]int, len(b.Queues))
	baseNames := make([]string, len(b.Queues))
	for i, q := range b.Queues {
		name := strings.TrimSpace(q.Name)
		if name == "" {
			name = q.ID
		}
		baseNames[i] = name
		nameCounts[name]++
	}

	seenCounts := make(map[string]int, len(b.Queues))
	for i, q := range b.Queues {
		name := baseNames[i]
		lbl := name
		if nameCounts[name] > 1 {
			seenCounts[name]++
			lbl = fmt.Sprintf("%s (#%d)", name, seenCounts[name])
		}
		labels = append(labels, lbl)
		labelToID[lbl] = q.ID
		idToLabel[q.ID] = lbl
	}
	sortStringsNaturalFold(labels)
	return labels, labelToID, idToLabel
}

func (v *BotTabView) queueName(b config.BotAutomationConfig, queueID string) string {
	if strings.TrimSpace(queueID) == "" {
		queueID = "default"
	}
	for _, q := range b.Queues {
		if q.ID == queueID {
			if strings.TrimSpace(q.Name) != "" {
				return q.Name
			}
			return q.ID
		}
	}
	return queueID
}

func (v *BotTabView) pluginDisplayMap(savedUUID string) (labels []string, labelToUUID map[string]string, uuidToLabel map[string]string, byUUID map[string]pluginhost.PluginStatus) {
	labelToUUID = make(map[string]string)
	uuidToLabel = make(map[string]string)
	byUUID = make(map[string]pluginhost.PluginStatus)

	if v.session != nil && v.session.PluginManager() != nil {
		plugins := v.session.PluginManager().Plugins()
		nameCounts := make(map[string]int, len(plugins))
		for _, p := range plugins {
			if p.State == pluginhost.StatusDisabled {
				continue
			}
			name := strings.TrimSpace(p.Name)
			if name == "" {
				name = p.UUID
			}
			nameCounts[name]++
		}
		seen := make(map[string]int, len(plugins))
		for _, p := range plugins {
			if p.State == pluginhost.StatusDisabled {
				continue
			}
			byUUID[p.UUID] = p
			name := strings.TrimSpace(p.Name)
			if name == "" {
				name = p.UUID
			}
			lbl := name
			if nameCounts[name] > 1 {
				seen[name]++
				lbl = fmt.Sprintf("%s (#%d)", name, seen[name])
			}
			labels = append(labels, lbl)
			labelToUUID[lbl] = p.UUID
			uuidToLabel[p.UUID] = lbl
		}
	}
	sortStringsNaturalFold(labels)

	if clean := strings.TrimSpace(savedUUID); clean != "" {
		if _, ok := uuidToLabel[clean]; !ok {
			lbl := fmt.Sprintf("Offline Plugin (%s)", clean)
			labels = append(labels, lbl)
			labelToUUID[lbl] = clean
			uuidToLabel[clean] = lbl
		}
	}
	return labels, labelToUUID, uuidToLabel, byUUID
}

func pluginActionDisplayMap(p *pluginhost.PluginStatus, savedActionID string) (labels []string, labelToID map[string]string, idToLabel map[string]string, descByID map[string]string) {
	labelToID = make(map[string]string)
	idToLabel = make(map[string]string)
	descByID = make(map[string]string)

	if p != nil {
		nameCounts := make(map[string]int, len(p.Actions))
		for _, ad := range p.Actions {
			name := strings.TrimSpace(ad.GetName())
			if name == "" {
				name = ad.GetId()
			}
			nameCounts[name]++
		}
		seen := make(map[string]int, len(p.Actions))
		for _, ad := range p.Actions {
			name := strings.TrimSpace(ad.GetName())
			if name == "" {
				name = ad.GetId()
			}
			lbl := name
			if nameCounts[name] > 1 {
				seen[name]++
				lbl = fmt.Sprintf("%s (#%d)", name, seen[name])
			}
			labels = append(labels, lbl)
			labelToID[lbl] = ad.GetId()
			idToLabel[ad.GetId()] = lbl
			descByID[ad.GetId()] = strings.TrimSpace(ad.GetDescription())
		}
	}
	sortStringsNaturalFold(labels)

	if clean := strings.TrimSpace(savedActionID); clean != "" {
		if _, ok := idToLabel[clean]; !ok {
			lbl := clean + " (Offline)"
			labels = append(labels, lbl)
			labelToID[lbl] = clean
			idToLabel[clean] = lbl
		}
	}
	return labels, labelToID, idToLabel, descByID
}

func (v *BotTabView) pluginName(uuid string) string {
	clean := strings.TrimSpace(uuid)
	if clean == "" {
		return "(none)"
	}
	if v.session != nil && v.session.PluginManager() != nil {
		for _, p := range v.session.PluginManager().Plugins() {
			if p.UUID == clean {
				if strings.TrimSpace(p.Name) != "" {
					return p.Name
				}
				return p.UUID
			}
		}
	}
	return clean
}

func (v *BotTabView) pluginActionName(uuid, actionID string) string {
	cleanUUID := strings.TrimSpace(uuid)
	cleanAct := strings.TrimSpace(actionID)
	if cleanAct == "" {
		return "(none)"
	}
	if v.session != nil && v.session.PluginManager() != nil {
		for _, p := range v.session.PluginManager().Plugins() {
			if p.UUID == cleanUUID {
				for _, ad := range p.Actions {
					if ad.GetId() == cleanAct {
						if strings.TrimSpace(ad.GetName()) != "" {
							return ad.GetName()
						}
						return ad.GetId()
					}
				}
			}
		}
	}
	return cleanAct
}

func (v *BotTabView) overlayObjectOptions() []botOption {
	opts := []botOption{
		{Key: "tts", Label: "Now Speaking (tts)"},
		{Key: "chat", Label: "Live Chat (chat)"},
		{Key: "subtitles", Label: "Voice Subtitles (subtitles)"},
	}
	if v.session != nil {
		for _, pw := range v.session.ListPluginOverlayWidgets() {
			name := strings.TrimSpace(pw.Name)
			if name == "" {
				name = pw.WidgetID
			}
			pName := strings.TrimSpace(pw.PluginName)
			lbl := name
			if pName != "" {
				lbl = pName + " — " + name
			}
			opts = append(opts, botOption{Key: pw.Key, Label: lbl})
		}
	}
	return opts
}

func (v *BotTabView) overlayObjectLabel(target string) string {
	clean := strings.TrimSpace(target)
	if clean == "" {
		return "(none)"
	}
	for _, opt := range v.overlayObjectOptions() {
		if strings.EqualFold(opt.Key, clean) {
			return opt.Label
		}
	}
	return clean
}

func (v *BotTabView) pluginTriggerName(triggerID string) string {
	clean := strings.TrimSpace(triggerID)
	if clean == "" {
		return "(none)"
	}
	if v.session != nil && v.session.PluginManager() != nil {
		for _, p := range v.session.PluginManager().Plugins() {
			for _, td := range p.Triggers {
				if td.GetId() == clean {
					name := strings.TrimSpace(td.GetName())
					if name == "" {
						name = td.GetId()
					}
					if strings.TrimSpace(p.Name) != "" {
						return p.Name + " — " + name
					}
					return name
				}
			}
		}
	}
	return clean
}



func (v *BotTabView) confirmDestructiveAction(title, message, confirmLabel string, onConfirm func()) {
	if onConfirm == nil {
		return
	}
	if v.confirmActionFn != nil {
		v.confirmActionFn(title, message, confirmLabel, onConfirm)
		return
	}
	if v.window == nil {
		return
	}
	if strings.TrimSpace(confirmLabel) == "" {
		confirmLabel = "Confirm"
	}
	dlg := dialog.NewConfirm(title, message, func(ok bool) {
		if ok {
			onConfirm()
		}
	}, v.window)
	dlg.SetDismissText("Cancel")
	dlg.SetConfirmText(confirmLabel)
	dlg.SetConfirmImportance(widget.DangerImportance)
	dlg.Show()
}

func truncateConfirmPreview(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}
