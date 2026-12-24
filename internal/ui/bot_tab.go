package ui

import (
	"cmp"
	"context"
	"fmt"
	"image/color"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/phrase"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// BotTabView provides the UI for Streamer.bot-class Bot Automation (Commands, Triggers,
// Actions & Sub-Actions, Timers, Whisper Voice Commands, Execution Queues, Variables, and OBS Studio v5).
type BotTabView struct {
	window          fyne.Window
	session         *app.Session
	onStatus        func(string)
	onConfigChanged func()

	engineStatusLbl *widget.Label
	obsStatusDot    *canvas.Image
	obsStatusLbl    *widget.Label
	obsBadgeMu      sync.Mutex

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
	actionsSidebarBox           *fyne.Container
	actionsSidebarScroll        *container.Scroll
	actionsBox                  *fyne.Container
	actionsDetailScroll         *container.Scroll
	actionsBody                 *fyne.Container
	actionsCard                 *SectionCard
	triggersTimersScroll  *container.Scroll
	timerMinGapEntry      *ScrollPassEntry
	timersBox             *fyne.Container
	voiceCmdsBox          *fyne.Container
	voicePausedSlot       *fyne.Container
	queuesBox             *fyne.Container
	varsBox               *fyne.Container
	varDeclareGroupSelect *widget.SelectEntry
	groupsBox             *fyne.Container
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
	voiceTranscriptMu      sync.Mutex
	voiceTranscriptHistory []bot.VoiceTranscriptEvent
	showTooltip            func(obj fyne.CanvasObject, tip string, hovered bool)

	selectedActionID            string
	firstVisibleActionID        string
	pendingScrollActionSidebar  bool
	expandedActions             map[string]bool
	expandedIfSteps             map[string]bool
	expandedCommentBlocks       map[string]bool
	expandedActionGroups        map[string]bool
	searchCollapsedActionGroups map[string]bool
	varEditMu            sync.Mutex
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
	sbServerStatusDot     *canvas.Image
	sbServerStatusLbl     *widget.Label
	sbServerEnabledChk    *widget.Check
	sbDedicatedChk        *widget.Check
	sbDebugLoggingChk     *widget.Check
	sbServerHostEntry     *ScrollPassEntry
	sbServerPortEntry     *ScrollPassEntry
	sbServerPasswordEntry *widget.Entry
	sbServerURLEntry      *ScrollPassEntry
	sbDedicatedURLEntry   *ScrollPassEntry

	sbBridgeStatusDot     *canvas.Image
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

	sbCSharpStatusDot  *canvas.Image
	sbCSharpStatusLbl  *widget.Label
	sbCSharpScriptsBox *fyne.Container
	sbCSharpResultLbl  *widget.Label
	sbOpenBotDataBtn   *widget.Button

	pluginStatusUnsub func()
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
	return &BotTabView{
		window:               w,
		session:              sess,
		onStatus:             onStatus,
		expandedActions:             make(map[string]bool),
		expandedIfSteps:             make(map[string]bool),
		expandedCommentBlocks:       make(map[string]bool),
		expandedActionGroups:        make(map[string]bool),
		searchCollapsedActionGroups: make(map[string]bool),
		expandedVars:         make(map[string]bool),
		dirtyVarKeys:         make(map[string]bool),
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
			v.refreshQueuesAndVars(v.currentConfig().Bot)
		}
	}

	if v.session != nil {
		v.session.SetOnOBSStatus(func(st obs.ClientStatus) {
			fyne.Do(func() {
				uiRenderMu.Lock()
				defer uiRenderMu.Unlock()
				v.updateOBSStatusBadge(st)
			})
		})
		v.session.SetOnStreamerBotBridgeStatus(func(st streamerbot.BridgeStatus) {
			fyne.Do(func() {
				uiRenderMu.Lock()
				defer uiRenderMu.Unlock()
				v.updateSBBridgeStatusBadge(st)
			})
		})
		if mgr := v.session.PluginManager(); mgr != nil && v.pluginStatusUnsub == nil {
			v.pluginStatusUnsub = mgr.SubscribeStatusChange(func() {
				fyne.Do(func() {
					uiRenderMu.Lock()
					defer uiRenderMu.Unlock()
					v.refreshSBCSharpCard(v.currentConfig().Bot)
				})
			})
		}
		v.session.AddOnVoiceTranscript(v.SyncVoiceTranscript)
		v.session.AddOnSTTStatus(v.SyncSTTStatus)
		if recent := v.session.RecentVoiceTranscripts(); len(recent) > 0 {
			v.voiceTranscriptMu.Lock()
			v.voiceTranscriptHistory = append([]bot.VoiceTranscriptEvent(nil), recent...)
			v.voiceTranscriptMu.Unlock()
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
	if !v.queuesTabActive.Load() {
		return
	}
	if !v.varsRefreshPending.CompareAndSwap(false, true) {
		return
	}
	fyne.Do(func() {
		v.varsRefreshPending.Store(false)
		if v.varsBox == nil || !v.queuesTabActive.Load() || v.hasDirtyVars() {
			return
		}
		v.refreshQueuesAndVars(v.currentConfig().Bot)
	})
}

// Refresh reloads all Bot Automation lists and status labels from Session.
func (v *BotTabView) Refresh() {
	uiRenderMu.Lock()
	defer uiRenderMu.Unlock()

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
}

func (v *BotTabView) updateOBSStatusBadge(st obs.ClientStatus) {
	v.obsBadgeMu.Lock()
	defer v.obsBadgeMu.Unlock()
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
		go func() {
			_ = v.session.PlayWakeWordChime()
		}()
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
		if v.session != nil {
			v.session.ClearRecentVoiceTranscripts()
		}
		v.voiceTranscriptMu.Lock()
		v.voiceTranscriptHistory = nil
		v.voiceTranscriptMu.Unlock()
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
	fyne.Do(func() {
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
	})
}

// SyncVoiceTranscript appends a live Whisper transcript evaluation to the monitor feed.
func (v *BotTabView) SyncVoiceTranscript(ev bot.VoiceTranscriptEvent) {
	v.voiceTranscriptMu.Lock()
	v.voiceTranscriptHistory = append(v.voiceTranscriptHistory, ev)
	if len(v.voiceTranscriptHistory) > 15 {
		v.voiceTranscriptHistory = v.voiceTranscriptHistory[len(v.voiceTranscriptHistory)-15:]
	}
	v.voiceTranscriptMu.Unlock()
	fyne.Do(func() {
		v.refreshVoiceTranscriptFeed()
	})
}

func (v *BotTabView) refreshVoiceTranscriptFeed() {
	if v.voiceTranscriptFeedLbl == nil {
		return
	}
	v.voiceTranscriptMu.Lock()
	items := slices.Clone(v.voiceTranscriptHistory)
	v.voiceTranscriptMu.Unlock()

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

// --- Sub-tab 2: Actions & Sub-Actions ---

func (v *BotTabView) buildActionsTab() fyne.CanvasObject {
	v.actionsSummaryBox = container.NewHBox()
	v.actionsSearchEntry = newActionSearchEntry()
	v.actionsSidebarBox = container.NewVBox()
	v.actionsSidebarScroll = newPanelVScroll(v.actionsSidebarBox)
	v.actionsBox = container.NewVBox()
	v.actionsDetailScroll = newPanelVScroll(v.actionsBox)
	v.initActionsDragLayer()

	clearBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		v.actionsSearchEntry.SetText("")
		if v.window != nil && v.window.Canvas() != nil {
			v.window.Canvas().Focus(v.actionsSearchEntry)
		}
	})
	clearBtn.Importance = widget.LowImportance
	clearBtn.Hide()
	v.actionsSearchEntry.Icon = theme.SearchIcon()
	v.actionsSearchEntry.ActionItem = clearBtn

	v.actionsSearchEntry.OnChanged = func(text string) {
		if text == "" {
			clearBtn.Hide()
		} else {
			clearBtn.Show()
		}
		clear(v.searchCollapsedActionGroups)
		v.refreshActions(v.currentConfig().Bot)
		if v.actionsSidebarScroll != nil {
			v.actionsSidebarScroll.ScrollToTop()
		}
	}
	v.actionsSearchEntry.OnSubmitted = func(_ string) {
		if strings.TrimSpace(v.actionsSearchEntry.Text) != "" && v.firstVisibleActionID != "" {
			v.selectedActionID = v.firstVisibleActionID
			v.refreshActions(v.currentConfig().Bot)
			if v.actionsDetailScroll != nil {
				v.actionsDetailScroll.ScrollToTop()
			}
		}
	}
	v.actionsSearchEntry.onKeyEscape = func() {
		if v.actionsSearchEntry.Text != "" {
			v.actionsSearchEntry.SetText("")
		}
	}

	addActBtn := widget.NewButtonWithIcon("New Action", theme.ContentAddIcon(), func() {
		v.openActionDialog(-1)
	})
	addActBtn.Importance = widget.HighImportance

	importSBBtn := widget.NewButtonWithIcon("Import .sb…", theme.FolderOpenIcon(), func() {
		v.openSBImportDialog()
	})

	expandAllBtn := widget.NewButton("Expand All", func() {
		b := v.currentConfig().Bot
		if v.expandedActionGroups == nil {
			v.expandedActionGroups = make(map[string]bool)
		}
		clear(v.searchCollapsedActionGroups)
		for _, a := range b.Actions {
			v.expandedActionGroups[strings.ToLower(strings.TrimSpace(a.Group))] = true
		}
		v.refreshActions(b)
	})
	collapseAllBtn := widget.NewButton("Collapse All", func() {
		b := v.currentConfig().Bot
		if v.actionsSearchEntry != nil && strings.TrimSpace(v.actionsSearchEntry.Text) != "" {
			if v.searchCollapsedActionGroups == nil {
				v.searchCollapsedActionGroups = make(map[string]bool)
			}
			v.searchCollapsedActionGroups[""] = true
			for _, a := range b.Actions {
				v.searchCollapsedActionGroups[strings.ToLower(strings.TrimSpace(a.Group))] = true
			}
			v.refreshActions(b)
			return
		}
		clear(v.expandedActionGroups)
		v.refreshActions(b)
	})

	sidebarPane := container.NewBorder(
		newPaddingBox(0, 0, 4, 6, v.actionsSearchEntry),
		nil,
		nil,
		nil,
		v.actionsSidebarScroll,
	)
	split := container.NewHSplit(sidebarPane, container.NewStack(v.actionsDetailScroll, v.actionsDragLayer))
	split.SetOffset(0.30)

	actionsTip := NewCalloutBanner("Tip: Pick a category & action on the left to view, reorder, duplicate/copy/paste (row menu or right-click), or test-run its sub-action steps.", badgeSky)
	v.actionsBody = container.NewBorder(
		newPaddingBox(0, 0, 0, 4, v.actionsSummaryBox),
		newPaddingBox(0, 4, 0, 0, actionsTip),
		nil,
		nil,
		split,
	)
	v.actionsCard = NewSectionCard(
		"Actions & Sub-Action Chains",
		"Ordered workflows of TTS, chat messages, moderation, variables, HTTP, OBS, and plugin actions",
		v.actionsBody,
	)
	v.actionsCard.SetHeaderRight(container.NewHBox(importSBBtn, expandAllBtn, collapseAllBtn, newPaddingBox(6, 0, 0, 0, addActBtn)))
	return v.actionsCard
}

func (v *BotTabView) clearActionSearchQuiet() {
	if v.actionsSearchEntry == nil || v.actionsSearchEntry.Text == "" {
		return
	}
	prev := v.actionsSearchEntry.OnChanged
	v.actionsSearchEntry.OnChanged = nil
	v.actionsSearchEntry.SetText("")
	v.actionsSearchEntry.OnChanged = prev
	if btn, ok := v.actionsSearchEntry.ActionItem.(*widget.Button); ok {
		btn.Hide()
	}
	clear(v.searchCollapsedActionGroups)
}

func (v *BotTabView) openSBImportDialog() {
	dlg := NewSBImportDialog(v.window, v.session, func(summary streamerbot.ApplySummary) {
		if len(summary.ImportedActionIDs) > 0 {
			v.clearActionSearchQuiet()
			v.selectedActionID = summary.ImportedActionIDs[0]
			v.pendingScrollActionSidebar = true
			if v.expandedActionGroups == nil {
				v.expandedActionGroups = make(map[string]bool)
			}
			actions := v.currentConfig().Bot.Actions
			hasNamed := len(actionGroupNames(actions)) > 0
			for _, a := range actions {
				if a.ID == v.selectedActionID {
					gk := strings.ToLower(strings.TrimSpace(a.Group))
					if !hasNamed {
						gk = ""
					}
					v.expandedActionGroups[gk] = true
					break
				}
			}
		}
		v.Refresh()
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
	}, v.onStatus)
	dlg.Show()
}

func (v *BotTabView) buildActionRowCard(b config.BotAutomationConfig, actIdx int, linkIdx botLinkIndex) fyne.CanvasObject {
	a := b.Actions[actIdx]
	qName := a.QueueID
	if qName == "" {
		qName = "default"
	}

	enabledChk := widget.NewCheck("Enabled", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
			if actIdx < len(cfg.Actions) {
				cfg.Actions[actIdx].Enabled = checked
			}
		})
	})
	deckChk := widget.NewCheck("Deck", func(checked bool) {
		if v.initializing {
			return
		}
		var targetLabel string
		updated := false
		_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
			curIdx := findActionIndexByID(cfg, a.ID, actIdx)
			if curIdx >= 0 {
				cfg.Actions[curIdx].ExposeToDeck = checked
				targetLabel = actionDisplayLabel(cfg.Actions[curIdx])
				updated = true
			}
		})
		if updated {
			if checked {
				v.reportStatus(fmt.Sprintf("Exported action %q to external decks.", targetLabel))
			} else {
				v.reportStatus(fmt.Sprintf("Hid action %q from external decks.", targetLabel))
			}
		}
	})
	v.initializing = true
	enabledChk.SetChecked(a.Enabled)
	deckChk.SetChecked(a.ExposeToDeck)
	v.initializing = false

	testBtn := widget.NewButtonWithIcon("Test Run", theme.MediaPlayIcon(), func() {
		v.selectedActionID = a.ID
		v.runSelectedActionTest()
	})
	addSubBtn := widget.NewButtonWithIcon("Add Step", theme.ContentAddIcon(), func() {
		v.openSubActionDialog(actIdx, -1)
	})
	pasteSubBtn := widget.NewButtonWithIcon("Paste Step", theme.ContentPasteIcon(), func() {
		v.pasteSubActionsAt(actIdx, a.ID, nil, -1)
	})
	editActBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		v.openActionDialog(actIdx)
	})
	delActBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
		curBot := v.currentConfig().Bot
		curAct := a
		if curIdx := findActionIndexByID(&curBot, a.ID, actIdx); curIdx >= 0 {
			curAct = curBot.Actions[curIdx]
		}
		stepTotal := countTotalSubActions(curAct.SubActions)
		msg := fmt.Sprintf("Delete action %q (%d sub-action step(s))?", actionDisplayLabel(curAct), stepTotal)
		if refs := describeActionReferences(curBot, curAct.ID); len(refs) > 0 {
			shown := refs
			extra := ""
			if len(shown) > 6 {
				extra = fmt.Sprintf("\n• (+%d more)", len(shown)-6)
				shown = shown[:6]
			}
			msg += "\n\nWarning — Still referenced by:\n• " + strings.Join(shown, "\n• ") + extra
		}
		v.confirmDestructiveAction("Delete Action", msg, "Delete", func() {
			deleted := false
			_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
				delIdx := findActionIndexByID(cfg, curAct.ID, actIdx)
				if delIdx >= 0 {
					cfg.Actions = slices.Delete(cfg.Actions, delIdx, delIdx+1)
					deleted = true
				}
			})
			if deleted {
				v.reportStatus(fmt.Sprintf("Deleted action %q.", actionDisplayLabel(curAct)))
			}
		})
	})
	delActBtn.Importance = widget.LowImportance

	subRows := make([]fyne.CanvasObject, 0, len(a.SubActions)*2+1)
	if len(a.SubActions) == 0 {
		subRows = append(subRows, widget.NewLabel("  (no sub-actions — click Add Step or Paste Step)"))
	} else {
		dragCtrl := newSubActionDragController(v, actIdx, a.ID, a)
		subRows = append(subRows, v.renderSubActionRows(b, actIdx, a.ID, a, nil, a.SubActions, 0, dragCtrl)...)
	}

	stepUnit := "steps"
	if len(a.SubActions) == 1 {
		stepUnit = "step"
	}
	qTone := badgeSlate
	if strings.Contains(strings.ToLower(v.queueName(b, qName)), "concurrent") {
		qTone = badgeSky
	}
	hdrItems := []fyne.CanvasObject{
		widget.NewLabelWithStyle(a.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
	}
	if grp := strings.TrimSpace(a.Group); grp != "" {
		hdrItems = append(hdrItems, NewBadgePill(grp, badgeAmber))
	}
	hdrItems = append(hdrItems,
		NewBadgePill(v.queueName(b, qName), qTone),
		NewBadgePill(fmt.Sprintf("%d %s", len(a.SubActions), stepUnit), badgeSlate),
	)
	if a.ExposeToDeck {
		hdrItems = append(hdrItems, NewBadgePill("Deck", badgeEmerald))
	}
	hdrItems = append(hdrItems,
		layout.NewSpacer(),
		deckChk,
		enabledChk,
		newPaddingBox(4, 0, 0, 0, container.NewThemeOverride(testBtn, sharedSkyButtonTheme)),
		addSubBtn,
		pasteSubBtn,
		editActBtn,
		newPaddingBox(4, 0, 0, 0, delActBtn),
	)
	hdr := container.NewHBox(hdrItems...)
	incomingLinks := linkIdx.incomingByAction[a.ID]
	outgoingLinks := linkIdx.outgoingByAction[a.ID]
	var linksStrip fyne.CanvasObject
	if len(incomingLinks) > 0 || len(outgoingLinks) > 0 {
		actWidthFn := func() float32 {
			if v.actionsBox != nil && v.actionsBox.Size().Width > 80 {
				return v.actionsBox.Size().Width - 28
			}
			return 640
		}
		var linkRows []fyne.CanvasObject
		if len(incomingLinks) > 0 {
			linkRows = append(linkRows, buildAssocPillsFlow(v, "Triggered by:", nil, nil, incomingLinks, botLinkMaxActionCardPills, actWidthFn, "Triggered / Called By"))
		}
		if len(outgoingLinks) > 0 {
			linkRows = append(linkRows, buildAssocPillsFlow(v, "Calls:", nil, nil, outgoingLinks, botLinkMaxActionCardPills, actWidthFn, "Outgoing Action Links"))
		}
		linksStrip = newPaddingBox(2, 2, 0, 2, container.NewVBox(linkRows...))
	}
	var detailItems []fyne.CanvasObject
	if len(a.Variables) > 0 {
		varBadges := make([]string, 0, len(a.Variables))
		for _, av := range a.Variables {
			avCopy := av
			avCopy.Scope = "action"
			effKind, _ := effectiveDeclaredVarKind(avCopy, nil)
			valDisp := formatBotVarDisplayValue(effKind, av.DefaultValue, av.Sensitive, false)
			varBadges = append(varBadges, fmt.Sprintf("%%action.%s%% (%s=%s)", av.Name, effKind, valDisp))
		}
		varLbl := widget.NewLabel("Action Vars: " + strings.Join(varBadges, ", "))
		varLbl.Wrapping = fyne.TextWrapWord
		detailItems = append(detailItems, container.NewThemeOverride(varLbl, sharedCompactSubtleTextTheme))
	}
	detailItems = append(detailItems, subRows...)
	detailsBox := newPaddingBox(6, 4, 0, 2, NewSubgroupBox(container.NewVBox(detailItems...)))

	if linksStrip != nil {
		return NewRowCard(container.NewVBox(hdr, linksStrip, detailsBox))
	}
	return NewRowCard(container.NewVBox(hdr, detailsBox))
}

func (v *BotTabView) refreshActions(b config.BotAutomationConfig) {
	v.hideSubActionDragOverlay()
	if v.actionsBox == nil {
		return
	}
	searchQuery := ""
	if v.actionsSearchEntry != nil {
		searchQuery = v.actionsSearchEntry.Text
	}
	searching := strings.TrimSpace(searchQuery) != ""
	v.firstVisibleActionID = ""

	namedGroups := actionGroupNames(b.Actions)
	if len(b.Actions) == 0 {
		if v.actionsSummaryBox != nil {
			v.actionsSummaryBox.Objects = []fyne.CanvasObject{
				NewBadgePill("0 Actions", badgeSlate),
				NewBadgePill("0 Enabled", badgeEmerald),
				NewBadgePill("0 Total Steps", badgeSky),
				layout.NewSpacer(),
			}
			v.actionsSummaryBox.Refresh()
		}
		if v.actionsSidebarBox != nil {
			v.actionsSidebarBox.Objects = []fyne.CanvasObject{
				widget.NewLabel("No actions yet."),
			}
			v.actionsSidebarBox.Refresh()
		}
		v.actionsBox.Objects = []fyne.CanvasObject{
			widget.NewLabel("No actions configured yet. Click 'New Action' or 'Import .sb…' to build a workflow."),
		}
		v.actionsBox.Refresh()
		if v.actionsBody != nil {
			v.actionsBody.Refresh()
		}
		if v.actionsCard != nil {
			v.actionsCard.Refresh()
		}
		refreshPanelVScroll(v.actionsSidebarScroll)
		refreshPanelVScroll(v.actionsDetailScroll)
		return
	}

	type groupBucket struct {
		key          string
		title        string
		indices      []int
		enabledCount int
	}
	var buckets []*groupBucket
	matchedCount := 0
	hasNamedGroups := len(namedGroups) > 0
	if !hasNamedGroups {
		all := &groupBucket{key: "", title: "All Actions"}
		for _, idx := range sortedActionIndices(b.Actions) {
			if !actionMatchesSearch(b.Actions[idx], hasNamedGroups, searchQuery) {
				continue
			}
			all.indices = append(all.indices, idx)
			matchedCount++
			if b.Actions[idx].Enabled {
				all.enabledCount++
			}
		}
		buckets = []*groupBucket{all}
	} else {
		buckets = make([]*groupBucket, 0, len(namedGroups)+1)
		byKey := make(map[string]*groupBucket, len(namedGroups)+1)
		for _, gName := range namedGroups {
			k := strings.ToLower(gName)
			gb := &groupBucket{key: k, title: gName}
			buckets = append(buckets, gb)
			byKey[k] = gb
		}
		ungrouped := &groupBucket{key: "", title: "Ungrouped"}
		for _, idx := range sortedActionIndices(b.Actions) {
			a := b.Actions[idx]
			if !actionMatchesSearch(a, hasNamedGroups, searchQuery) {
				continue
			}
			k := strings.ToLower(strings.TrimSpace(a.Group))
			target := ungrouped
			if k != "" {
				if gb, ok := byKey[k]; ok {
					target = gb
				}
			}
			target.indices = append(target.indices, idx)
			matchedCount++
			if a.Enabled {
				target.enabledCount++
			}
		}
		if len(ungrouped.indices) > 0 {
			buckets = append(buckets, ungrouped)
		}
	}

	if v.actionsSummaryBox != nil {
		enabledCount := 0
		totalSteps := 0
		for _, a := range b.Actions {
			if a.Enabled {
				enabledCount++
			}
			totalSteps += len(a.SubActions)
		}
		summaryPills := []fyne.CanvasObject{
			NewBadgePill(fmt.Sprintf("%d Actions", len(b.Actions)), badgeSlate),
			NewBadgePill(fmt.Sprintf("%d Enabled", enabledCount), badgeEmerald),
			NewBadgePill(fmt.Sprintf("%d Total Steps", totalSteps), badgeSky),
		}
		if len(namedGroups) > 0 {
			groupUnit := "Groups"
			if len(namedGroups) == 1 {
				groupUnit = "Group"
			}
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d %s", len(namedGroups), groupUnit), badgeAmber))
		}
		if searching {
			matchTone := badgeSky
			if matchedCount == 0 {
				matchTone = badgeAmber
			}
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d of %d Matching", matchedCount, len(b.Actions)), matchTone))
		}
		summaryPills = append(summaryPills, layout.NewSpacer())
		v.actionsSummaryBox.Objects = summaryPills
		v.actionsSummaryBox.Refresh()
	}

	// Resolve currently selected action for the right-hand detail pane.
	// By default everything starts collapsed with no action selected until the user clicks one.
	selectedIdx := -1
	for i, a := range b.Actions {
		if a.ID == v.selectedActionID {
			selectedIdx = i
			break
		}
	}
	if selectedIdx < 0 && v.selectedActionID == "" && len(v.expandedActions) > 0 {
		for i, a := range b.Actions {
			if v.expandedActions[a.ID] {
				selectedIdx = i
				v.selectedActionID = a.ID
				break
			}
		}
	}
	if selectedIdx < 0 {
		v.selectedActionID = ""
	}

	for _, gb := range buckets {
		if len(gb.indices) > 0 {
			v.firstVisibleActionID = b.Actions[gb.indices[0]].ID
			break
		}
	}

	if v.actionsSidebarBox != nil {
		if searching && matchedCount == 0 {
			v.pendingScrollActionSidebar = false
			noMatchLbl := widget.NewLabel(fmt.Sprintf("No actions match %q.", strings.TrimSpace(searchQuery)))
			noMatchLbl.Wrapping = fyne.TextWrapWord
			clearSearchBtn := widget.NewButtonWithIcon("Clear Search", theme.CancelIcon(), func() {
				if v.actionsSearchEntry != nil {
					v.actionsSearchEntry.SetText("")
					if v.window != nil && v.window.Canvas() != nil {
						v.window.Canvas().Focus(v.actionsSearchEntry)
					}
				}
			})
			clearSearchBtn.Importance = widget.LowImportance
			v.actionsSidebarBox.Objects = []fyne.CanvasObject{
				newPaddingBox(8, 8, 8, 4, container.NewThemeOverride(noMatchLbl, sharedCompactMutedTextTheme)),
				newPaddingBox(8, 0, 8, 4, clearSearchBtn),
			}
			v.actionsSidebarBox.Refresh()
		} else {
			sidebarRows := make([]fyne.CanvasObject, 0, len(buckets)*2)
			pad := sharedCompactActionsTheme.Size(theme.SizeNamePadding)
			var yAccum, selRowTop, selRowH float32
			foundSelRow := false
			for _, gb := range buckets {
				if len(gb.indices) == 0 {
					continue
				}
				groupKey := gb.key
				var isExpanded bool
				if searching {
					isExpanded = v.searchCollapsedActionGroups == nil || !v.searchCollapsedActionGroups[groupKey]
				} else {
					isExpanded = v.expandedActionGroups != nil && v.expandedActionGroups[groupKey]
				}

				catRow := newActionCategoryRow(gb.title, strconv.Itoa(len(gb.indices)), isExpanded, func() {
					if searching {
						if v.searchCollapsedActionGroups == nil {
							v.searchCollapsedActionGroups = make(map[string]bool)
						}
						if isExpanded {
							v.searchCollapsedActionGroups[groupKey] = true
						} else {
							delete(v.searchCollapsedActionGroups, groupKey)
						}
					} else {
						if v.expandedActionGroups == nil {
							v.expandedActionGroups = make(map[string]bool)
						}
						if isExpanded {
							delete(v.expandedActionGroups, groupKey)
						} else {
							v.expandedActionGroups[groupKey] = true
						}
					}
					v.refreshActions(v.currentConfig().Bot)
				})
				sidebarRows = append(sidebarRows, catRow)
				if yAccum > 0 {
					yAccum += pad
				}
				yAccum += catRow.MinSize().Height

				if isExpanded {
					for _, actIdx := range gb.indices {
						a := b.Actions[actIdx]
						actID := a.ID
						itemRow := newActionItemRow(a.Name, strconv.Itoa(len(a.SubActions)), a.Enabled, actID == v.selectedActionID, func() {
							v.selectedActionID = actID
							v.refreshActions(v.currentConfig().Bot)
							if v.actionsDetailScroll != nil {
								v.actionsDetailScroll.ScrollToTop()
							}
						})
						sidebarRows = append(sidebarRows, itemRow)
						if yAccum > 0 {
							yAccum += pad
						}
						rowH := itemRow.MinSize().Height
						if actID == v.selectedActionID {
							selRowTop = yAccum
							selRowH = rowH
							foundSelRow = true
						}
						yAccum += rowH
					}
				}
			}
			v.actionsSidebarBox.Objects = sidebarRows
			v.actionsSidebarBox.Refresh()
			if v.pendingScrollActionSidebar {
				v.pendingScrollActionSidebar = false
				if foundSelRow {
					scrollSidebarToRow(v.actionsSidebarScroll, selRowTop, selRowH, yAccum)
				}
			}
		}
	}

	if selectedIdx >= 0 && selectedIdx < len(b.Actions) {
		linkIdx := buildBotLinkIndex(b, v)
		v.actionsBox.Objects = []fyne.CanvasObject{v.buildActionRowCard(b, selectedIdx, linkIdx)}
	} else {
		emptyLbl := widget.NewLabel("Expand a category on the left and select an action to inspect or edit its sub-action steps.")
		emptyLbl.Wrapping = fyne.TextWrapWord
		v.actionsBox.Objects = []fyne.CanvasObject{
			newPaddingBox(12, 16, 12, 16, container.NewThemeOverride(emptyLbl, sharedCompactMutedTextTheme)),
		}
	}
	v.actionsBox.Refresh()
	if v.actionsBody != nil {
		v.actionsBody.Refresh()
	}
	if v.actionsCard != nil {
		v.actionsCard.Refresh()
	}
	refreshPanelVScroll(v.actionsSidebarScroll)
	refreshPanelVScroll(v.actionsDetailScroll)
}

func cleanBotScopeLabel(scope string) string {
	switch canonicalBotVarScope(scope) {
	case "session":
		return "Session"
	case "action":
		return "Per-Action"
	case "user_persistent":
		return "Per-User"
	case "arg":
		return "Argument"
	default:
		return "Global"
	}
}

func summarizeSendChatPlatforms(sa config.BotSubActionDef) string {
	targets := sa.TargetChatPlatforms()
	if len(targets) == 0 {
		return "Triggering / Connected"
	}
	if len(targets) == 1 && targets[0] == "all" {
		return "All Connected"
	}
	labels := make([]string, 0, len(targets))
	for _, t := range targets {
		labels = append(labels, modPlatformDisplayName(t))
	}
	return strings.Join(labels, ", ")
}

func buildAudioOutputDisplayMap(fullCfg config.Config, savedID string) (labels []string, labelToID map[string]string, idToLabel map[string]string) {
	const defaultOutputLabel = "Default (Primary Output)"
	labels = []string{defaultOutputLabel}
	labelToID = map[string]string{defaultOutputLabel: ""}
	idToLabel = map[string]string{"": defaultOutputLabel}

	nameCounts := make(map[string]int, len(fullCfg.Audio.Outputs))
	for _, out := range fullCfg.Audio.Outputs {
		name := strings.TrimSpace(out.Name)
		if name == "" {
			name = out.ID
		}
		nameCounts[name]++
	}
	seenCounts := make(map[string]int, len(fullCfg.Audio.Outputs))
	for _, out := range fullCfg.Audio.Outputs {
		base := strings.TrimSpace(out.Name)
		if base == "" {
			base = out.ID
		}
		lbl := base
		if nameCounts[base] > 1 {
			seenCounts[base]++
			lbl = fmt.Sprintf("%s (#%d)", base, seenCounts[base])
		}
		labels = append(labels, lbl)
		labelToID[lbl] = out.ID
		idToLabel[out.ID] = lbl
	}
	if len(labels) > 2 {
		sortStringsNaturalFold(labels[1:])
	}
	cleanSaved := strings.TrimSpace(savedID)
	if cleanSaved != "" {
		if _, ok := idToLabel[cleanSaved]; !ok {
			if out, found := fullCfg.Audio.FindAudioOutput(cleanSaved); found {
				if lbl, exists := idToLabel[out.ID]; exists {
					idToLabel[cleanSaved] = lbl
					return labels, labelToID, idToLabel
				}
			}
			missingLbl := fmt.Sprintf("Missing Output (%s)", cleanSaved)
			labels = append(labels, missingLbl)
			labelToID[missingLbl] = cleanSaved
			idToLabel[cleanSaved] = missingLbl
		}
	}
	return labels, labelToID, idToLabel
}

func (v *BotTabView) audioOutputDisplayMap(fullCfg config.Config, savedID string) (labels []string, labelToID map[string]string, idToLabel map[string]string) {
	return buildAudioOutputDisplayMap(fullCfg, savedID)
}

func (v *BotTabView) audioOutputName(id string) string {
	clean := strings.TrimSpace(id)
	if clean == "" {
		return ""
	}
	cfg := v.currentConfig()
	if clean == config.BotVoiceAudioOutputSentinel {
		if cfg != nil {
			if respID := strings.TrimSpace(cfg.VoiceDetection.ResponseOutputID); respID != "" {
				if out, ok := cfg.Audio.FindAudioOutput(respID); ok && strings.TrimSpace(out.Name) != "" {
					return "Bot Output (" + out.Name + ")"
				}
				return "Bot Output (" + respID + ")"
			}
		}
		return "Bot Output (Primary)"
	}
	if cfg != nil {
		if out, ok := cfg.Audio.FindAudioOutput(clean); ok && strings.TrimSpace(out.Name) != "" {
			return out.Name
		}
	}
	return clean
}

func (v *BotTabView) isActionExclusivelyVoiceLinked(b config.BotAutomationConfig, actionID string) bool {
	cleanID := strings.TrimSpace(actionID)
	if cleanID == "" {
		return false
	}
	linkIdx := buildBotLinkIndex(b, v)
	links := linkIdx.incomingByAction[cleanID]
	if len(links) == 0 {
		return false
	}
	for _, l := range links {
		if l.Kind != "voice" {
			return false
		}
	}
	return true
}

func (v *BotTabView) summarizeSubAction(b config.BotAutomationConfig, sa config.BotSubActionDef) string {
	out := v.summarizeSubActionInner(b, sa)
	if sa.StopOnError && !isNonFailingSubActionKind(sa.Kind) {
		out += " [stop on error]"
	}
	return out
}

func isNonFailingSubActionKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "comment", "break", "delay":
		return true
	default:
		return false
	}
}

func (v *BotTabView) summarizeSubActionInner(b config.BotAutomationConfig, sa config.BotSubActionDef) string {
	switch sa.Kind {
	case "speak_tts":
		base := fmt.Sprintf("Speak TTS: %q", sa.Text)
		switch config.NormalizeTTSVoiceMode(sa.VoiceMode) {
		case config.TTSVoiceModeBot:
			base = fmt.Sprintf("Speak TTS (Bot Voice): %q", sa.Text)
		case config.TTSVoiceModeDefault:
			base = fmt.Sprintf("Speak TTS: %q", sa.Text)
		case config.TTSVoiceModeCustom:
			if strings.TrimSpace(sa.VoiceID) != "" {
				voiceLbl := cleanVoiceDisplayName(sa.VoiceID)
				if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
					voiceLbl += ", " + FormatPitchSemitones(p)
				}
				base = fmt.Sprintf("Speak TTS (%s): %q", voiceLbl, sa.Text)
			} else if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
				base = fmt.Sprintf("Speak TTS (%s): %q", FormatPitchSemitones(p), sa.Text)
			}
		default:
			if strings.TrimSpace(sa.VoiceID) != "" {
				voiceLbl := cleanVoiceDisplayName(sa.VoiceID)
				if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
					voiceLbl += ", " + FormatPitchSemitones(p)
				}
				base = fmt.Sprintf("Speak TTS (%s): %q", voiceLbl, sa.Text)
			} else if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
				base = fmt.Sprintf("Speak TTS (%s): %q", FormatPitchSemitones(p), sa.Text)
			}
		}
		if outName := v.audioOutputName(sa.AudioOutputID); outName != "" {
			return base + " -> " + outName
		}
		return base
	case "send_chat":
		return fmt.Sprintf("Send Chat (%s): %q", summarizeSendChatPlatforms(sa), sa.Text)
	case "play_sound":
		src := strings.TrimSpace(sa.SoundPath)
		if strings.TrimSpace(sa.SoundPreset) != "" {
			src = audio.SoundPresetLabel(sa.SoundPreset)
		}
		if src == "" {
			src = "(none)"
		}
		summary := "Play Sound: " + src
		if sa.SoundVolume > 0 {
			if pct := int(sa.SoundVolume*100 + 0.5); pct != 100 {
				summary += fmt.Sprintf(" (%d%%)", pct)
			}
		}
		if outName := v.audioOutputName(sa.AudioOutputID); outName != "" {
			summary += " -> " + outName
		}
		return summary
	case "platform_action":
		platName := modPlatformDisplayName(sa.Platform)
		if strings.TrimSpace(sa.Platform) == "" {
			platName = "Twitch"
		}
		op := strings.ToLower(strings.TrimSpace(sa.Operation))
		switch op {
		case "lookup_user":
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Lookup User %s", platName, target)
		case "broadcaster_info":
			return fmt.Sprintf("Platform (%s): Get Broadcaster Info", platName)
		case "follow_age":
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Follow Age %s", platName, target)
		case "shoutout":
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Shoutout %s", platName, target)
		case "announcement":
			if c := strings.TrimSpace(sa.AnnouncementColor); c != "" {
				return fmt.Sprintf("Platform (%s): Announcement [%s] %q", platName, c, sa.Text)
			}
			return fmt.Sprintf("Platform (%s): Announcement %q", platName, sa.Text)
		case "toggle_reward":
			rw := strings.TrimSpace(sa.RewardID)
			if rw == "" {
				rw = strings.TrimSpace(sa.Target)
			}
			return fmt.Sprintf("Platform (%s): Reward (%s) %q", platName, botOptionLabel(botRewardToggleModeOptions, sa.Mode), rw)
		case "clear_chat":
			return fmt.Sprintf("Platform (%s): Clear Chat", platName)
		case "chat_mode":
			return fmt.Sprintf("Platform (%s): Chat Mode → %s", platName, botOptionLabel(botTwitchChatModeOptions, sa.Mode))
		case "shield_mode":
			return fmt.Sprintf("Platform (%s): Shield Mode → %s", platName, botOptionLabel(botShieldModeOptions, sa.Mode))
		case "commercial":
			dur := sa.DurationSeconds
			if dur <= 0 {
				dur = 30
			}
			return fmt.Sprintf("Platform (%s): Commercial (%ds)", platName, dur)
		case "raid":
			if strings.EqualFold(strings.TrimSpace(sa.Mode), "cancel") {
				return fmt.Sprintf("Platform (%s): Cancel Raid", platName)
			}
			target := strings.TrimSpace(sa.Target)
			if target == "" {
				target = "%targetUser%"
			}
			return fmt.Sprintf("Platform (%s): Raid %s", platName, target)
		case "update_broadcast":
			return fmt.Sprintf("Platform (%s): Update Broadcast %q", platName, sa.Text)
		case "ad_break":
			dur := sa.DurationSeconds
			if dur <= 0 {
				if strings.EqualFold(sa.Platform, "kick") {
					dur = 60
				} else {
					dur = 30
				}
			}
			if strings.EqualFold(sa.Platform, "kick") {
				return fmt.Sprintf("Platform (%s): Run Ad Break (%ds)", platName, dur)
			}
			return fmt.Sprintf("Platform (%s): Ad Break Cuepoint (%ds)", platName, dur)
		case "create_clip":
			if sv := strings.TrimSpace(sa.SaveVar); sv != "" {
				return fmt.Sprintf("Platform (%s): Create Clip → %%%s%%", platName, sv)
			}
			return fmt.Sprintf("Platform (%s): Create Clip", platName)
		case "stream_marker":
			if desc := strings.TrimSpace(sa.Text); desc != "" {
				return fmt.Sprintf("Platform (%s): Stream Marker %q", platName, desc)
			}
			return fmt.Sprintf("Platform (%s): Create Stream Marker", platName)
		case "update_channel_info":
			var parts []string
			if t := strings.TrimSpace(sa.Text); t != "" {
				parts = append(parts, fmt.Sprintf("title=%q", t))
			}
			if c := strings.TrimSpace(sa.ChannelCategory); c != "" {
				parts = append(parts, "category="+c)
			}
			if len(sa.ChannelTags) > 0 {
				parts = append(parts, "tags="+strings.Join(sa.ChannelTags, ","))
			}
			if len(parts) > 0 {
				return fmt.Sprintf("Platform (%s): Update Channel (%s)", platName, strings.Join(parts, ", "))
			}
			return fmt.Sprintf("Platform (%s): Update Channel Info", platName)
		default:
			opts := botPlatformOpOptionsFor(sa.Platform)
			return fmt.Sprintf("Platform (%s): %s", platName, botOptionLabel(opts, sa.Operation))
		}
	case "moderate":
		return fmt.Sprintf("Moderate %s: %s %s", modPlatformDisplayName(sa.Platform), botOptionLabel(botModerationOpOptions, sa.Operation), sa.Target)
	case "redemption_status":
		stLbl := botOptionLabel(botRedemptionStatusOptions, sa.RedemptionStatus)
		if strings.TrimSpace(sa.RedemptionStatus) == "" {
			stLbl = botOptionLabel(botRedemptionStatusOptions, "FULFILLED")
		}
		var extras []string
		if p := strings.TrimSpace(sa.Platform); p != "" {
			extras = append(extras, p)
		}
		if r := strings.TrimSpace(sa.RewardID); r != "" {
			extras = append(extras, "reward="+r)
		}
		if len(extras) > 0 {
			return fmt.Sprintf("Redemption: %s (%s)", stLbl, strings.Join(extras, ", "))
		}
		return "Redemption: " + stLbl
	case "set_var":
		valDisp := fmt.Sprintf("%q", sa.Value)
		if isBotSubActionVarSensitive(b, v.selectedActionID, sa) && strings.TrimSpace(sa.Value) != "" {
			valDisp = maskedSecretDisplay
		}
		switch strings.ToLower(strings.TrimSpace(sa.ValueMode)) {
		case "list_add_unique":
			return fmt.Sprintf("Set Var (%s): %s += unique %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		case "list_append":
			return fmt.Sprintf("Set Var (%s): %s += %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		case "list_remove":
			return fmt.Sprintf("Set Var (%s): %s -= %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		case "list_clear":
			return fmt.Sprintf("Set Var (%s): %s = [] (Clear List)", cleanBotScopeLabel(sa.Scope), sa.Key)
		case "regex_extract":
			return fmt.Sprintf("Set Var (%s): %s = regex extract /%s/ -> %q on %s", cleanBotScopeLabel(sa.Scope), sa.Key, sa.RegexPattern, sa.RegexOutput, valDisp)
		case "regex_replace":
			return fmt.Sprintf("Set Var (%s): %s = regex replace /%s/ -> %q on %s", cleanBotScopeLabel(sa.Scope), sa.Key, sa.RegexPattern, sa.RegexOutput, valDisp)
		default:
			return fmt.Sprintf("Set Var (%s): %s = %s", cleanBotScopeLabel(sa.Scope), sa.Key, valDisp)
		}
	case "inc_var":
		return fmt.Sprintf("Inc Var (%s): %s += %g", cleanBotScopeLabel(sa.Scope), sa.Key, sa.Delta)
	case "if_else":
		opLabel := botOptionLabel(botConditionOperatorOptions, sa.Operator)
		if isTextConditionOp(sa.Operator) && !sa.IsCaseInsensitive() {
			opLabel += " (case-sensitive)"
		}
		base := fmt.Sprintf("If %q %s %q", sa.LHS, opLabel, sa.RHS)
		if len(sa.ThenSubActions) == 0 && len(sa.ElseSubActions) == 0 {
			return base
		}
		var parts []string
		if len(sa.ThenSubActions) > 0 {
			parts = append(parts, "Then: "+v.summarizeConditionBranch(b, sa.ThenSubActions))
		}
		if len(sa.ElseSubActions) > 0 {
			parts = append(parts, "Else: "+v.summarizeConditionBranch(b, sa.ElseSubActions))
		}
		return base + " (" + strings.Join(parts, "; ") + ")"
	case "delay":
		if expr := strings.TrimSpace(sa.DelayExpr); expr != "" {
			return fmt.Sprintf("Wait %s ms", expr)
		}
		return fmt.Sprintf("Wait %d ms", sa.DelayMs)
	case "http_request":
		return fmt.Sprintf("HTTP %s %s", sa.Method, sa.URL)
	case "run_action":
		return "Run Action > " + v.actionName(b, sa.TargetActionID)
	case "foreach":
		itemVar := strings.TrimSpace(sa.ItemVar)
		if itemVar == "" {
			itemVar = "item"
		}
		var base string
		if sa.IsInlineLoop() {
			stepWord := "steps"
			if len(sa.SubActions) == 1 {
				stepWord = "step"
			}
			base = fmt.Sprintf("For Each %%%s%% in %q (%d %s)", itemVar, strings.TrimSpace(sa.ListSource), len(sa.SubActions), stepWord)
		} else {
			base = fmt.Sprintf("For Each %%%s%% in %q -> %s", itemVar, strings.TrimSpace(sa.ListSource), v.actionName(b, sa.TargetActionID))
		}
		var extras []string
		if sa.DelayMs > 0 {
			extras = append(extras, fmt.Sprintf("%dms delay", sa.DelayMs))
		}
		if !sa.IsInlineLoop() && sa.StopOnBreak {
			extras = append(extras, "stop on break")
		}
		if len(extras) > 0 {
			return base + " (" + strings.Join(extras, ", ") + ")"
		}
		return base
	case "repeat":
		cnt := strings.TrimSpace(sa.RepeatCount)
		if cnt == "" {
			cnt = "0"
		}
		var base string
		if sa.IsInlineLoop() {
			stepWord := "steps"
			if len(sa.SubActions) == 1 {
				stepWord = "step"
			}
			base = fmt.Sprintf("Repeat %s time(s) (%d %s)", cnt, len(sa.SubActions), stepWord)
		} else {
			base = fmt.Sprintf("Repeat %s time(s) -> %s", cnt, v.actionName(b, sa.TargetActionID))
		}
		var extras []string
		if sa.DelayMs > 0 {
			extras = append(extras, fmt.Sprintf("%dms delay", sa.DelayMs))
		}
		if !sa.IsInlineLoop() && sa.StopOnBreak {
			extras = append(extras, "stop on break")
		}
		if len(extras) > 0 {
			return base + " (" + strings.Join(extras, ", ") + ")"
		}
		return base
	case "overlay_broadcast":
		return fmt.Sprintf("Overlay Event (%s): %s", v.pluginName(sa.PluginUUID), sa.EventName)
	case "overlay_visibility":
		mode := strings.TrimSpace(sa.Mode)
		if mode == "" {
			mode = "toggle"
		}
		return fmt.Sprintf("Unified Overlay: %s • %s", botOptionLabel(botOverlayVisibilityModeOptions, mode), v.overlayObjectLabel(sa.Target))
	case "obs":
		if strings.EqualFold(sa.OBSOperation, "set_scene") && strings.TrimSpace(sa.OBSScene) != "" {
			if m := strings.TrimSpace(sa.OBSMode); m != "" && !strings.EqualFold(m, "program") {
				return fmt.Sprintf("OBS: Switch Scene (%s) • %s", botOptionLabel(botOBSSceneTargetOptions, m), strings.TrimSpace(sa.OBSScene))
			}
			return "OBS: Switch Scene • " + strings.TrimSpace(sa.OBSScene)
		}
		if strings.EqualFold(sa.OBSOperation, "toggle_stream") {
			switch strings.ToLower(strings.TrimSpace(sa.OBSMode)) {
			case "start":
				return "OBS: Start Streaming"
			case "stop":
				return "OBS: Stop Streaming"
			default:
				return "OBS: Toggle Streaming"
			}
		}
		if strings.EqualFold(sa.OBSOperation, "set_mute") {
			verb := "Toggle Mute"
			switch strings.ToLower(strings.TrimSpace(sa.OBSMode)) {
			case "mute":
				verb = "Mute Input"
			case "unmute":
				verb = "Unmute Input"
			}
			if inp := strings.TrimSpace(sa.OBSInput); inp != "" {
				return fmt.Sprintf("OBS: %s • %s", verb, inp)
			}
			return "OBS: " + verb
		}
		opLbl := botOptionLabel(botOBSOperationOptions, sa.OBSOperation)
		var details []string
		if s := strings.TrimSpace(sa.OBSScene); s != "" {
			details = append(details, "scene="+s)
		}
		if s := strings.TrimSpace(sa.OBSSource); s != "" {
			details = append(details, "src="+s)
		}
		if s := strings.TrimSpace(sa.OBSFilter); s != "" {
			details = append(details, "filter="+s)
		}
		if s := strings.TrimSpace(sa.OBSInput); s != "" {
			details = append(details, "input="+s)
		}
		if s := strings.TrimSpace(sa.OBSTransition); s != "" {
			details = append(details, "transition="+s)
		}
		if strings.EqualFold(sa.OBSOperation, "zoom_source") && sa.OBSZoomFactor > 0 {
			details = append(details, fmt.Sprintf("factor=%.2gx", sa.OBSZoomFactor))
		}
		if strings.EqualFold(sa.OBSOperation, "set_volume") {
			if strings.EqualFold(sa.OBSMode, "step") {
				details = append(details, fmt.Sprintf("delta=%+.0f%%", sa.OBSVolumePct))
			} else {
				details = append(details, fmt.Sprintf("vol=%.0f%%", sa.OBSVolumePct))
			}
		}
		if strings.EqualFold(sa.OBSOperation, "custom_request") && strings.TrimSpace(sa.OBSRequestType) != "" {
			details = append(details, "req="+strings.TrimSpace(sa.OBSRequestType))
		}
		if m := strings.TrimSpace(sa.OBSMode); m != "" && (!strings.EqualFold(sa.OBSOperation, "set_scene") || !strings.EqualFold(m, "program")) {
			details = append(details, "mode="+m)
		}
		if len(details) > 0 {
			return fmt.Sprintf("OBS: %s (%s)", opLbl, strings.Join(details, " "))
		}
		return "OBS: " + opLbl
	case "voice_subtitles":
		op := strings.TrimSpace(sa.Operation)
		if op == "" {
			op = "toggle"
		}
		return "Voice Subtitles (CC): " + botOptionLabel(botVoiceSubtitlesOpOptions, op)
	case "plugin_action":
		if summary, ok := formatCSharpPluginSubActionSummary(sa); ok {
			return summary
		}
		summary := fmt.Sprintf("Plugin Action: %s — %s", v.pluginName(sa.PluginUUID), v.pluginActionName(sa.PluginUUID, sa.PluginActionID))
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(sa.Params)) {
			if strings.HasPrefix(k, "__tc_") {
				continue
			}
			if val := strings.TrimSpace(sa.Params[k]); val != "" {
				parts = append(parts, k+"="+val)
			}
		}
		if len(parts) > 0 {
			summary += " (" + strings.Join(parts, ", ") + ")"
		}
		return summary
	case "deck_visual":
		target := "This Action"
		if cleanID := strings.TrimSpace(sa.TargetActionID); cleanID != "" {
			target = v.actionName(b, cleanID)
		}
		dv := sa.DeckVisual
		if dv != nil && dv.Reset {
			return fmt.Sprintf("Set Deck Visual: %s (Reset to Default)", target)
		}
		var detail []string
		if dv != nil {
			if c := strings.TrimSpace(dv.Color); c != "" {
				detail = append(detail, c)
			}
			if t := strings.TrimSpace(dv.Title); t != "" {
				detail = append(detail, fmt.Sprintf("%q", t))
			}
			if s := strings.TrimSpace(dv.Subtitle); s != "" {
				detail = append(detail, "("+s+")")
			}
			if len(detail) == 0 && strings.TrimSpace(dv.Icon) != "" {
				detail = append(detail, "icon="+dv.Icon)
			}
		}
		if len(detail) == 0 {
			return "Set Deck Visual: " + target
		}
		return fmt.Sprintf("Set Deck Visual: %s → %s", target, strings.Join(detail, " "))
	case "streamerbot_action":
		return "Streamer.bot Action: " + strings.TrimSpace(sa.TargetActionID)
	case "file_io":
		return fmt.Sprintf("File I/O (%s): %s", botOptionLabel(botFileIOOpOptions, sa.Operation), strings.TrimSpace(sa.FilePath))
	case "bot_control":
		opLbl := botOptionLabel(botBotControlOpOptions, sa.Operation)
		if t := strings.TrimSpace(sa.Target); t != "" {
			return fmt.Sprintf("Bot Control: %s • %s", opLbl, t)
		}
		return "Bot Control: " + opLbl
	case "quote":
		op := strings.TrimSpace(sa.Operation)
		if op == "" {
			op = "get"
		}
		return fmt.Sprintf("Quote (%s)", op)
	case "input_dialog":
		if t := strings.TrimSpace(sa.Title); t != "" {
			return "Input Dialog: " + t
		}
		return "Input Dialog"
	case "run_program":
		state := "Blocked (Needs Approval)"
		if sa.Approved {
			state = "Approved"
		}
		if p := strings.TrimSpace(sa.FilePath); p != "" {
			return fmt.Sprintf("Run Program (%s): %s", state, p)
		}
		return "Run Program (" + state + ")"
	case "while":
		opLbl := botOptionLabel(botConditionOperatorOptions, sa.Operator)
		return fmt.Sprintf("While %q %s %q (%d step(s))", sa.LHS, opLbl, sa.RHS, len(sa.SubActions))
	case "notification":
		title := strings.TrimSpace(sa.Title)
		msg := strings.TrimSpace(sa.Text)
		if title != "" && msg != "" {
			return fmt.Sprintf("Notification: %s — %s", title, msg)
		}
		if title != "" {
			return "Notification: " + title
		}
		if msg != "" {
			return "Notification: " + msg
		}
		return "OS Desktop Notification"
	case "random_group":
		return fmt.Sprintf("Random Group (%d step(s))", len(sa.SubActions))
	case "comment":
		prefix := "Comment"
		if strings.EqualFold(strings.TrimSpace(sa.Operation), "log") {
			prefix = "Log"
		}
		if txt := strings.TrimSpace(sa.Text); txt != "" {
			return fmt.Sprintf("%s: %s", prefix, txt)
		}
		return prefix
	case "break":
		switch sa.BreakMode() {
		case "loop":
			return "Break Loop (Exit Enclosing Loop)"
		case "continue":
			return "Continue Loop (Next Iteration)"
		default:
			return "Stop Action (Break)"
		}
	default:
		return botOptionLabel(botSubActionKindOptions, sa.Kind)
	}
}

func (v *BotTabView) summarizeConditionBranch(b config.BotAutomationConfig, steps []config.BotSubActionDef) string {
	mode, targetID, custom := decodeConditionBranch(steps)
	switch mode {
	case "break":
		return "Stop"
	case "run_action":
		return "Run " + v.actionName(b, targetID)
	case "run_action_break":
		return "Run " + v.actionName(b, targetID) + " & Stop"
	default:
		if len(custom) == 1 {
			return "1 step"
		}
		return fmt.Sprintf("%d steps", len(custom))
	}
}

func (v *BotTabView) openActionDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	editing := idx >= 0 && idx < len(cfg.Actions)
	var cur config.BotActionDef
	if editing {
		cur = cfg.Actions[idx]
	} else {
		cur = config.BotActionDef{ID: newBotItemID("act"), Enabled: true, QueueID: "default", StopOnError: true}
	}
	stopOnErrorChk := widget.NewCheck("Stop action if any step errors", nil)
	stopOnErrorChk.SetChecked(cur.StopOnError)
	curVars := slices.Clone(cur.Variables)
	curTestArgs := maps.Clone(cur.TestArgs)
	if curTestArgs == nil {
		curTestArgs = make(map[string]string)
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetText(cur.Name)

	existingGroups := actionGroupNames(cfg.Actions)
	var groupWidget fyne.CanvasObject
	var groupEntry *widget.Entry
	if len(existingGroups) > 0 {
		groupSelect := widget.NewSelectEntry(existingGroups)
		groupSelect.SetPlaceHolder("Optional group (e.g. Shoutouts, OBS)")
		groupSelect.SetText(cur.Group)
		groupWidget = groupSelect
		groupEntry = &groupSelect.Entry
	} else {
		groupEntry = widget.NewEntry()
		groupEntry.SetPlaceHolder("Optional group (e.g. Shoutouts, OBS)")
		groupEntry.SetText(cur.Group)
		groupWidget = groupEntry
	}

	qLabels, qLabelToID, qIDToLabel := v.queueDisplayMap(cfg)
	qSelect := widget.NewSelect(qLabels, nil)
	if lbl, ok := qIDToLabel[cur.QueueID]; ok {
		qSelect.SetSelected(lbl)
	} else if len(qLabels) > 0 {
		qSelect.SetSelected(qLabels[0])
	}

	varNameEntry := widget.NewEntry()
	varNameEntry.SetPlaceHolder("name (e.g. stepCount)")
	varKindSel := widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	varKindSel.SetSelected(botOptionLabel(botVarKindOptions, "string"))
	varDefEntry := widget.NewEntry()
	varDefEntry.SetPlaceHolder("default value")
	var varDefToggleBtn *widget.Button
	varDefToggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		varDefEntry.Password = !varDefEntry.Password
		if varDefEntry.Password {
			varDefToggleBtn.SetIcon(theme.VisibilityIcon())
		} else {
			varDefToggleBtn.SetIcon(theme.VisibilityOffIcon())
		}
		varDefEntry.Refresh()
	})
	varDefToggleBtn.Importance = widget.LowImportance
	varDefToggleBtn.Hide()
	varDefSensChk := widget.NewCheck("Sensitive (mask value)", func(checked bool) {
		varDefEntry.Password = checked
		if checked {
			varDefToggleBtn.SetIcon(theme.VisibilityIcon())
			varDefToggleBtn.Show()
		} else {
			varDefToggleBtn.Hide()
		}
		varDefEntry.Refresh()
	})
	varDefBox := container.NewBorder(nil, nil, nil, varDefToggleBtn, varDefEntry)
	revealedActionVars := make(map[string]bool)
	actionVarsBox := container.NewVBox()
	type actionVarRename struct {
		oldName string
		newName string
		newKind string
	}
	var pendingActionVarRenames []actionVarRename

	var refreshActionVars func()
	refreshActionVars = func() {
		if len(curVars) == 0 {
			actionVarsBox.Objects = []fyne.CanvasObject{
				widget.NewLabelWithStyle("No per-action variables declared yet.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}),
			}
			actionVarsBox.Refresh()
			return
		}
		rows := make([]fyne.CanvasObject, 0, len(curVars))
		for i, av := range curVars {
			vIdx := i
			avCopy := av
			avCopy.Scope = "action"
			effKind, _ := effectiveDeclaredVarKind(avCopy, nil)
			varKeyLower := strings.ToLower(strings.TrimSpace(av.Name))
			revealed := revealedActionVars[varKeyLower]
			editVarBtn := widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), func() {
				if vIdx >= len(curVars) {
					return
				}
				oldName := strings.TrimSpace(curVars[vIdx].Name)
				oldKind := curVars[vIdx].Kind
				openEditActionVarDialog(v.window, curVars, vIdx, func(updated config.BotVariableDef) {
					curVars[vIdx] = updated
					if oldName != updated.Name || !strings.EqualFold(oldKind, updated.Kind) {
						pendingActionVarRenames = append(pendingActionVarRenames, actionVarRename{
							oldName: oldName,
							newName: updated.Name,
							newKind: updated.Kind,
						})
					}
					delete(revealedActionVars, strings.ToLower(strings.TrimSpace(oldName)))
					refreshActionVars()
				})
			})
			editVarBtn.Importance = widget.LowImportance
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				if vIdx < len(curVars) {
					delete(revealedActionVars, strings.ToLower(strings.TrimSpace(curVars[vIdx].Name)))
					curVars = slices.Delete(curVars, vIdx, vIdx+1)
					refreshActionVars()
				}
			})
			rmBtn.Importance = widget.LowImportance
			valDisp := formatBotVarDisplayValue(effKind, av.DefaultValue, av.Sensitive, revealed)
			sensTag := ""
			if av.Sensitive {
				sensTag = " [Sensitive]"
			}
			lbl := widget.NewLabel(fmt.Sprintf("%%action.%s%% (%s%s) • default = %s", av.Name, botOptionLabel(botVarKindOptions, effKind), sensTag, valDisp))
			lbl.Wrapping = fyne.TextWrapWord
			btnItems := make([]fyne.CanvasObject, 0, 3)
			if av.Sensitive {
				revIcon := theme.VisibilityIcon()
				if revealed {
					revIcon = theme.VisibilityOffIcon()
				}
				revBtn := widget.NewButtonWithIcon("", revIcon, func() {
					revealedActionVars[varKeyLower] = !revealed
					refreshActionVars()
				})
				revBtn.Importance = widget.LowImportance
				btnItems = append(btnItems, revBtn)
			}
			btnItems = append(btnItems, editVarBtn, rmBtn)
			rows = append(rows, container.NewBorder(nil, nil, nil, newPaddingBox(8, 0, 0, 0, container.NewHBox(btnItems...)), lbl))
		}
		actionVarsBox.Objects = rows
		actionVarsBox.Refresh()
	}
	refreshActionVars()

	addActionVarBtn := widget.NewButtonWithIcon("Add Variable", theme.ContentAddIcon(), func() {
		name := strings.TrimSpace(varNameEntry.Text)
		if name == "" {
			return
		}
		kind := botOptionKey(botVarKindOptions, varKindSel.Selected)
		defVal := varDefEntry.Text
		if kind == "list" {
			defVal = config.FormatBotList(config.ParseBotList(defVal))
		}
		nv := config.BotVariableDef{
			Name:         name,
			Scope:        "action",
			Kind:         kind,
			DefaultValue: defVal,
			Sensitive:    varDefSensChk.Checked,
		}
		replaced := false
		for i := range curVars {
			if strings.EqualFold(curVars[i].Name, name) {
				curVars[i] = nv
				replaced = true
				break
			}
		}
		if !replaced {
			curVars = append(curVars, nv)
		}
		varNameEntry.SetText("")
		varDefEntry.SetText("")
		varDefSensChk.SetChecked(false)
		delete(revealedActionVars, strings.ToLower(strings.TrimSpace(name)))
		refreshActionVars()
	})

	testArgKeyEntry := widget.NewSelectEntry([]string{
		"amount", "arg0", "count", "displayName", "item",
		"message", "platform", "rawInput", "reward", "targetUser", "user",
	})
	testArgKeyEntry.SetPlaceHolder("token (e.g. arg0)")
	testArgValEntry := widget.NewEntry()
	testArgValEntry.SetPlaceHolder("test value (e.g. @KarenChauDesigns)")
	testArgsBox := container.NewVBox()

	var refreshTestArgs func()
	refreshTestArgs = func() {
		if len(curTestArgs) == 0 {
			testArgsBox.Objects = []fyne.CanvasObject{
				widget.NewLabelWithStyle("No custom Test Run overrides yet (defaults: user=\"tester\", arg0=\"test\").", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}),
			}
			testArgsBox.Refresh()
			return
		}
		keys := slices.Sorted(maps.Keys(curTestArgs))
		rows := make([]fyne.CanvasObject, 0, len(keys))
		for _, k := range keys {
			argKey := k
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				delete(curTestArgs, argKey)
				refreshTestArgs()
			})
			lbl := widget.NewLabel(fmt.Sprintf("%%%s%% = %q", argKey, curTestArgs[argKey]))
			lbl.Wrapping = fyne.TextWrapWord
			rows = append(rows, container.NewBorder(nil, nil, nil, newPaddingBox(8, 0, 0, 0, container.NewVBox(rmBtn)), lbl))
		}
		testArgsBox.Objects = rows
		testArgsBox.Refresh()
	}
	refreshTestArgs()

	addTestArgBtn := widget.NewButtonWithIcon("Add Test Var", theme.ContentAddIcon(), func() {
		k := strings.TrimSpace(strings.Trim(strings.TrimSpace(testArgKeyEntry.Text), "%"))
		if k == "" {
			return
		}
		curTestArgs[k] = testArgValEntry.Text
		testArgKeyEntry.SetText("")
		testArgValEntry.SetText("")
		refreshTestArgs()
	})

	exportToDeckChk := widget.NewCheck("Export to Deck (PoundControl / Stream Deck)", nil)
	exportToDeckChk.SetChecked(cur.ExposeToDeck)
	exportToDeckHint := widget.NewLabel("Unchecked actions stay hidden as internal/library actions and won't appear in PoundControl or Stream Deck pickers.")
	exportToDeckHint.Wrapping = fyne.TextWrapWord

	deckEditor := newBotActionDefaultDeckEditor(v.window, cur.DeckVisual, v.botTemplateVars(cfg, &cur), v.onStatus)
	deckAcc := widget.NewAccordion(
		widget.NewAccordionItem("Deck Button Appearance (Optional)", deckEditor.CanvasObject()),
	)
	if deckEditor.HasCustom() {
		deckAcc.Open(0)
	}

	form := container.NewVScroll(container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Action Name", nameEntry),
			widget.NewFormItem("Group", groupWidget),
			widget.NewFormItem("Execution Queue", qSelect),
			widget.NewFormItem("Error Handling", stopOnErrorChk),
		),
		widget.NewSeparator(),
		exportToDeckChk,
		container.NewThemeOverride(exportToDeckHint, sharedSubtleTextTheme),
		deckAcc,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Per-Action Variables (reset to default on each run of this action)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		container.NewVBox(
			container.NewGridWithColumns(4, varNameEntry, varKindSel, varDefBox, addActionVarBtn),
			varDefSensChk,
		),
		actionVarsBox,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Test Run Variables (applied only when pressing Test Run)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		container.NewGridWithColumns(3, testArgKeyEntry, testArgValEntry, addTestArgBtn),
		testArgsBox,
	))
	form.SetMinSize(fyne.NewSize(380, 280))

	title := "New Bot Action"
	if editing {
		title = "Edit Bot Action"
	}
	showCompactBotConfirm(title, "Save", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		cur.Name = strings.TrimSpace(nameEntry.Text)
		if cur.Name == "" {
			cur.Name = "Untitled Action"
		}
		cur.Group = strings.TrimSpace(groupEntry.Text)
		if v.expandedActionGroups == nil {
			v.expandedActionGroups = make(map[string]bool)
		}
		v.expandedActionGroups[strings.ToLower(cur.Group)] = true
		if qID, ok := qLabelToID[qSelect.Selected]; ok {
			cur.QueueID = qID
		}
		cur.ExposeToDeck = exportToDeckChk.Checked
		cur.StopOnError = stopOnErrorChk.Checked
		deckEditor.ApplyTo(&cur)
		cur.Variables = curVars
		refactoredRefs := 0
		for _, rn := range pendingActionVarRenames {
			refactoredRefs += config.RefactorActionVariableUsages(&cur, rn.oldName, rn.newName, rn.newKind)
		}
		if len(curTestArgs) == 0 {
			cur.TestArgs = nil
		} else {
			cur.TestArgs = maps.Clone(curTestArgs)
		}
		if !editing {
			v.clearActionSearchQuiet()
			v.selectedActionID = cur.ID
			v.pendingScrollActionSidebar = true
		} else if v.actionsSearchEntry != nil && strings.TrimSpace(v.actionsSearchEntry.Text) != "" {
			nextActions := slices.Clone(v.currentConfig().Bot.Actions)
			if idx < len(nextActions) {
				nextActions[idx] = cur
			}
			hasNamed := len(actionGroupNames(nextActions)) > 0
			if !actionMatchesSearch(cur, hasNamed, v.actionsSearchEntry.Text) {
				v.clearActionSearchQuiet()
			}
			v.pendingScrollActionSidebar = true
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if editing && idx < len(b.Actions) {
				b.Actions[idx] = cur
			} else {
				b.Actions = append(b.Actions, cur)
			}
		})
		if refactoredRefs > 0 {
			v.reportStatus(fmt.Sprintf("Saved action %q (updated %d per-action variable reference(s)).", cur.Name, refactoredRefs))
		}
	}, v.window, 620, 540)
}

func formatHTTPHeaderLines(headers map[string]string) string {
	if len(headers) == 0 {
		return ""
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	slices.Sort(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, strings.TrimSpace(k)+": "+headers[k])
	}
	return strings.Join(lines, "\n")
}

func parseHTTPHeaderLines(raw string) map[string]string {
	var out map[string]string
	for line := range strings.SplitSeq(raw, "\n") {
		clean := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if clean == "" {
			continue
		}
		k, v, ok := strings.Cut(clean, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		key = http.CanonicalHeaderKey(key)
		out[key] = strings.TrimSpace(v)
	}
	return out
}

func (v *BotTabView) openSubActionDialog(actIdx, stepIdx int) {
	v.openSubActionDialogAt(actIdx, nil, stepIdx)
}

func (v *BotTabView) openSubActionDialogAt(actIdx int, path []subActionBranchRef, stepIdx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	if actIdx < 0 || actIdx >= len(cfg.Actions) {
		return
	}
	targetSlice, ok := resolveSubActionSlice(&cfg.Actions[actIdx], path)
	if !ok {
		return
	}
	editing := stepIdx >= 0 && stepIdx < len(*targetSlice)
	var cur config.BotSubActionDef
	if editing {
		cur = (*targetSlice)[stepIdx]
		if isCSharpSidecarStep(cur) {
			v.openCSharpStepEditorDialog(actIdx, cfg.Actions[actIdx].ID, path, stepIdx)
			return
		}
	} else {
		cur = config.BotSubActionDef{ID: newBotItemID("step"), Kind: "send_chat", Enabled: true}
	}
	targetPath := slices.Clone(path)

	kindSelect := widget.NewSelect(botOptionLabels(botSubActionKindOptions), nil)
	kindSelect.SetSelected(botOptionLabel(botSubActionKindOptions, cur.Kind))
	if kindSelect.Selected == "" {
		kindSelect.SetSelected(botOptionLabel(botSubActionKindOptions, "send_chat"))
	}

	textEntry := widget.NewMultiLineEntry()
	textEntry.SetMinRowsVisible(2)
	textEntry.SetText(cur.Text)

	notifTitleEntry := widget.NewEntry()
	notifTitleEntry.SetPlaceHolder("TownCrier")
	notifTitleEntry.SetText(cur.Title)

	fullCfg := v.currentConfig()
	var cfgVal config.Config
	if fullCfg != nil {
		cfgVal = *fullCfg
	}
	outLabels, outLabelToID, outIDToLabel := v.audioOutputDisplayMap(cfgVal, cur.AudioOutputID)
	selectedOutLabel := outIDToLabel[""]
	if lbl, ok := outIDToLabel[strings.TrimSpace(cur.AudioOutputID)]; ok {
		selectedOutLabel = lbl
	}

	const (
		soundSrcPreset = "Built-in Alert / Beep"
		soundSrcFile   = "Custom Audio File (.wav / .mp3)"
	)
	presets := audio.BuiltinSoundPresets()
	presetLabels := make([]string, 0, len(presets))
	presetLabelToID := make(map[string]string, len(presets))
	presetIDToLabel := make(map[string]string, len(presets))
	for _, p := range presets {
		presetLabels = append(presetLabels, p.Name)
		presetLabelToID[p.Name] = p.ID
		presetIDToLabel[p.ID] = p.Name
	}
	sortStringsNaturalFold(presetLabels)
	soundPresetSelect := widget.NewSelect(presetLabels, nil)
	if lbl, ok := presetIDToLabel[strings.ToLower(strings.TrimSpace(cur.SoundPreset))]; ok {
		soundPresetSelect.SetSelected(lbl)
	} else if len(presetLabels) > 0 {
		soundPresetSelect.SetSelected(presetLabels[0])
	}

	soundPathEntry := widget.NewEntry()
	soundPathEntry.SetPlaceHolder("Path to .wav or .mp3 audio file (supports %variables%)")
	soundPathEntry.SetText(cur.SoundPath)

	soundOutputSelect := widget.NewSelect(outLabels, nil)
	soundOutputSelect.SetSelected(selectedOutLabel)

	initSoundVol := cur.SoundVolume
	if initSoundVol <= 0 {
		initSoundVol = 1.0
	}
	initSoundVolPct := min(200, max(10, int(initSoundVol*100+0.5)))
	soundVolLbl := widget.NewLabel(fmt.Sprintf("%d%%", initSoundVolPct))
	soundVolSlider := widget.NewSlider(10, 200)
	soundVolSlider.Step = 5
	soundVolSlider.SetValue(float64(initSoundVolPct))
	soundVolSlider.OnChanged = func(val float64) {
		soundVolLbl.SetText(fmt.Sprintf("%d%%", int(val+0.5)))
	}
	soundVolRow := container.NewBorder(nil, nil, nil, soundVolLbl, soundVolSlider)

	soundSourceBox := container.NewVBox()
	var soundSourceSelect *widget.Select
	syncSoundSourceFields := func(src string) {
		if src == soundSrcFile {
			soundSourceBox.Objects = []fyne.CanvasObject{
				widget.NewForm(widget.NewFormItem("Audio File Path", soundPathEntry)),
			}
		} else {
			soundSourceBox.Objects = []fyne.CanvasObject{
				widget.NewForm(widget.NewFormItem("Built-in Sound", soundPresetSelect)),
			}
		}
		soundSourceBox.Refresh()
	}
	soundSourceSelect = widget.NewSelect([]string{soundSrcPreset, soundSrcFile}, syncSoundSourceFields)
	if strings.TrimSpace(cur.SoundPreset) != "" || strings.TrimSpace(cur.SoundPath) == "" {
		soundSourceSelect.SetSelected(soundSrcPreset)
	} else {
		soundSourceSelect.SetSelected(soundSrcFile)
	}
	syncSoundSourceFields(soundSourceSelect.Selected)

	testSoundBtn := widget.NewButtonWithIcon("Test Sound", theme.MediaPlayIcon(), func() {
		if v.session == nil {
			v.reportStatus("Audio test requires an active session.")
			return
		}
		outID := outLabelToID[soundOutputSelect.Selected]
		vol := float32(soundVolSlider.Value) / 100.0
		var presetID, pathStr string
		if soundSourceSelect.Selected == soundSrcPreset {
			presetID = presetLabelToID[soundPresetSelect.Selected]
		} else {
			pathStr = strings.TrimSpace(soundPathEntry.Text)
		}
		go func() {
			if _, err := v.session.PlaySoundWithOptions(context.Background(), outID, presetID, pathStr, vol, false); err != nil {
				v.reportStatus("Warning: Sound test failed: " + err.Error())
			} else {
				v.reportStatus("Played test sound on " + soundOutputSelect.Selected)
			}
		}()
	})

	eventNameEntry := widget.NewEntry()
	eventNameEntry.SetPlaceHolder("e.g. alert_triggered")
	eventNameEntry.SetText(cur.EventName)

	payloadEntry := widget.NewMultiLineEntry()
	payloadEntry.SetMinRowsVisible(2)
	payloadEntry.SetPlaceHolder(`e.g. {"user":"%user%"}`)
	payloadEntry.SetText(cur.Payload)

	platEntry := widget.NewEntry()
	platEntry.SetPlaceHolder("blank = triggering platform")
	platEntry.SetText(cur.Platform)

	opSelect := widget.NewSelect(botOptionLabels(botModerationOpOptions), nil)
	if cur.Operation != "" {
		opSelect.SetSelected(botOptionLabel(botModerationOpOptions, cur.Operation))
	} else {
		opSelect.SetSelected(botOptionLabel(botModerationOpOptions, "timeout"))
	}
	vsOpSelect := widget.NewSelect(botOptionLabels(botVoiceSubtitlesOpOptions), nil)
	if strings.EqualFold(cur.Kind, "voice_subtitles") && strings.TrimSpace(cur.Operation) != "" {
		vsOpSelect.SetSelected(botOptionLabel(botVoiceSubtitlesOpOptions, cur.Operation))
	} else {
		vsOpSelect.SetSelected(botOptionLabel(botVoiceSubtitlesOpOptions, "toggle"))
	}
	vsHintLbl := widget.NewLabelWithStyle("Pauses, resumes, or clears live Voice Subtitles (CC) while keeping Bot Voice Commands active.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	vsHintLbl.Wrapping = fyne.TextWrapWord
	targetEntry := widget.NewEntry()
	targetEntry.SetText(cur.Target)
	durEntry := widget.NewEntry()
	durEntry.SetText(strconv.Itoa(cur.DurationSeconds))

	fileOpSelect := widget.NewSelect(botOptionLabels(botFileIOOpOptions), nil)
	if strings.EqualFold(cur.Kind, "file_io") && strings.TrimSpace(cur.Operation) != "" {
		fileOpSelect.SetSelected(botOptionLabel(botFileIOOpOptions, cur.Operation))
	} else {
		fileOpSelect.SetSelected(botOptionLabel(botFileIOOpOptions, "read_random_line"))
	}
	filePathEntry := widget.NewEntry()
	filePathEntry.SetPlaceHolder("Path to .txt file (supports %variables%)")
	filePathEntry.SetText(cur.FilePath)
	fileLineIdxEntry := widget.NewEntry()
	fileLineIdxEntry.SetPlaceHolder("0-based line index (for Read Specific Line)")
	fileLineIdxEntry.SetText(cur.Value)
	fileSaveVarEntry := widget.NewEntry()
	fileSaveVarEntry.SetPlaceHolder("rawLine (default)")
	fileSaveVarEntry.SetText(cur.SaveVar)

	bcOpSelect := widget.NewSelect(botOptionLabels(botBotControlOpOptions), nil)
	if strings.EqualFold(cur.Kind, "bot_control") && strings.TrimSpace(cur.Operation) != "" {
		bcOpSelect.SetSelected(botOptionLabel(botBotControlOpOptions, cur.Operation))
	} else {
		bcOpSelect.SetSelected(botOptionLabel(botBotControlOpOptions, "set_action_enabled"))
	}
	bcOpTrigger := newSearchableSelectTrigger(bcOpSelect, "Select bot control operation...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Bot Control Operation",
			"Search bot control operations...",
			botBotControlOpPickerItems(),
			botOptionKey(botBotControlOpOptions, bcOpSelect.Selected),
			func(it botPickerItem) {
				bcOpSelect.SetSelected(it.Label)
			},
		)
	})
	bcModeEntry := widget.NewEntry()
	bcModeEntry.SetPlaceHolder("enable / disable / toggle / clear")
	bcModeEntry.SetText(cur.Mode)
	bcUserKeyEntry := widget.NewEntry()
	bcUserKeyEntry.SetPlaceHolder("blank = triggering %user%")
	bcUserKeyEntry.SetText(cur.Key)

	breakModeSelect := widget.NewSelect(botOptionLabels(botBreakModeOptions), nil)
	breakModeSelect.SetSelected(botOptionLabel(botBreakModeOptions, cur.BreakMode()))
	breakHintLbl := widget.NewLabel("Stop Action halts the entire action. Break Loop exits only the enclosing Repeat/For Each/While loop. Continue Loop skips to the next iteration.")
	breakHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	breakHintLbl.Wrapping = fyne.TextWrapWord

	commentLogSelect := widget.NewSelect([]string{"Comment (trace note only)", "Log Message (write to bot log)"}, nil)
	if strings.EqualFold(cur.Kind, "comment") && strings.EqualFold(strings.TrimSpace(cur.Operation), "log") {
		commentLogSelect.SetSelected("Log Message (write to bot log)")
	} else {
		commentLogSelect.SetSelected("Comment (trace note only)")
	}

	defaultCommentSwatchCol := color.NRGBA{R: 0x64, G: 0x74, B: 0x8B, A: 0xFF}
	initCommentHex := config.NormalizeCommentColor(cur.CommentColor)
	initCommentCol := defaultCommentSwatchCol
	if parsedCol, ok := parseHexColor(initCommentHex); ok {
		initCommentCol = parsedCol
	}
	commentColorEntry := widget.NewEntry()
	commentColorEntry.SetPlaceHolder("#0080ff (optional — blank for default)")
	commentColorEntry.SetText(initCommentHex)
	var commentColorSwatch *colorSwatchButton
	commentColorSwatch = newColorSwatchButton(initCommentCol, func() {
		if v.window == nil {
			return
		}
		curCol := defaultCommentSwatchCol
		if parsedCol, ok := parseHexColor(config.NormalizeCommentColor(commentColorEntry.Text)); ok {
			curCol = parsedCol
		}
		picker := dialog.NewColorPicker("Comment Highlight Color", "Select highlight color", func(picked color.Color) {
			if picked == nil {
				return
			}
			n := color.NRGBAModel.Convert(picked).(color.NRGBA)
			n.A = 0xFF
			hex := formatHexColor(n)
			commentColorEntry.SetText(hex)
			commentColorSwatch.SetFill(n)
		}, v.window)
		picker.Advanced = true
		picker.SetColor(curCol)
		picker.Show()
	})
	commentColorEntry.OnChanged = func(txt string) {
		if parsedCol, ok := parseHexColor(config.NormalizeCommentColor(txt)); ok {
			commentColorSwatch.SetFill(parsedCol)
		} else {
			commentColorSwatch.SetFill(defaultCommentSwatchCol)
		}
	}
	clearCommentColorBtn := widget.NewButton("Clear", func() {
		commentColorEntry.SetText("")
	})
	clearCommentColorBtn.Importance = widget.LowImportance
	commentColorRow := container.NewBorder(nil, nil, commentColorSwatch, clearCommentColorBtn, commentColorEntry)

	redemptionStatusSelect := widget.NewSelect(botOptionLabels(botRedemptionStatusOptions), nil)
	if strings.TrimSpace(cur.RedemptionStatus) != "" {
		redemptionStatusSelect.SetSelected(botOptionLabel(botRedemptionStatusOptions, cur.RedemptionStatus))
	} else {
		redemptionStatusSelect.SetSelected(botOptionLabel(botRedemptionStatusOptions, "FULFILLED"))
	}
	rewardIDEntry := widget.NewEntry()
	rewardIDEntry.SetPlaceHolder("blank = %rewardId% (from triggering redemption)")
	rewardIDEntry.SetText(cur.RewardID)
	redemptionIDEntry := widget.NewEntry()
	redemptionIDEntry.SetPlaceHolder("blank = %redemptionId% (from triggering redemption)")
	redemptionIDEntry.SetText(cur.RedemptionID)

	curAction := &cfg.Actions[actIdx]
	botVars := v.botTemplateVars(cfg, curAction)
	condPresets := declaredConditionPresetsWithStore(cfg, curAction, v.botStore())

	incScopeOpts := botVarScopeOptions[:4]
	initScope := canonicalBotVarScope(cur.Scope)
	if initScope == "arg" {
		initScope = "global_persistent"
	}
	scopeSelect := widget.NewSelect(botOptionLabels(incScopeOpts), nil)
	scopeSelect.SetSelected(botOptionLabel(incScopeOpts, initScope))

	varKindSelect := widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, cur.VarKind))

	userKeyEntry := widget.NewEntry()
	userKeyEntry.SetPlaceHolder("Per-user variable name")
	userKeyEntry.SetText(cur.Key)

	varKeyHintLbl := widget.NewLabel("")
	varKeyHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	varKeyHintLbl.Wrapping = fyne.TextWrapWord

	var varOptionToKey map[string]string
	var varKeyToKind map[string]string
	var syncingVarKey bool
	varKeySelect := widget.NewSelect(nil, func(sel string) {
		if syncingVarKey {
			return
		}
		if k, ok := varOptionToKey[sel]; ok {
			if kind, hasKind := varKeyToKind[k]; hasKind && kind != "" {
				varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, kind))
			}
		}
	})
	varKeyBox := container.NewVBox(varKeySelect, varKeyHintLbl)

	syncVarKeyOptions := func(scopeKey, preferredKey string) {
		if scopeKey == "user_persistent" {
			varKeyBox.Objects = []fyne.CanvasObject{userKeyEntry}
			varKeyBox.Refresh()
			return
		}
		varOptionToKey, varKeyToKind = populateBotVarKeyChoices(cfg, curAction, scopeKey, preferredKey, []string{"int", "float"}, varKeySelect, varKeyHintLbl, varKindSelect, &syncingVarKey)
		varKeyBox.Objects = []fyne.CanvasObject{varKeySelect, varKeyHintLbl}
		varKeyBox.Refresh()
	}

	syncVarKeyOptions(initScope, cur.Key)
	scopeSelect.OnChanged = func(sel string) {
		nextScope := botOptionKey(incScopeOpts, sel)
		pref := strings.TrimSpace(cur.Key)
		if k, ok := varOptionToKey[varKeySelect.Selected]; ok {
			pref = k
		}
		syncVarKeyOptions(nextScope, pref)
	}

	setVarEditor := newBotSetVarEditor(v.window, cfg, curAction, cur, botVars, v.onStatus)
	var missingScopesFn func(platform, operation string) []string
	if v.session != nil {
		missingScopesFn = v.session.MissingPlatformActionScopes
	}
	platformEditor := newBotPlatformActionEditor(v.window, cur, botVars, v.onStatus, missingScopesFn)

	deltaEntry := widget.NewEntry()
	if cur.Delta != 0 {
		deltaEntry.SetText(strconv.FormatFloat(cur.Delta, 'f', -1, 64))
	} else {
		deltaEntry.SetText("1")
	}

	delayEntry := widget.NewEntry()
	delayEntry.SetPlaceHolder("Milliseconds (e.g. 500) or %var% / $math(...)$")
	if strings.TrimSpace(cur.DelayExpr) != "" {
		delayEntry.SetText(cur.DelayExpr)
	} else {
		delayEntry.SetText(strconv.Itoa(cur.DelayMs))
	}

	httpMethodSelect := widget.NewSelect([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, nil)
	if m := strings.ToUpper(strings.TrimSpace(cur.Method)); m != "" {
		httpMethodSelect.SetSelected(m)
	} else {
		httpMethodSelect.SetSelected("GET")
	}
	httpURLEntry := widget.NewEntry()
	httpURLEntry.SetText(cur.URL)
	httpHeadersEntry := widget.NewMultiLineEntry()
	httpHeadersEntry.SetMinRowsVisible(2)
	httpHeadersEntry.SetPlaceHolder("Optional headers (one per line), e.g.\nContent-Type: application/json\nAuthorization: Bearer %var%")
	httpHeadersEntry.SetText(formatHTTPHeaderLines(cur.Headers))
	httpBodyEntry := widget.NewMultiLineEntry()
	httpBodyEntry.SetMinRowsVisible(3)
	httpBodyEntry.SetPlaceHolder("Optional body (JSON bodies default to Content-Type: application/json)")
	httpBodyEntry.SetText(cur.Body)
	httpSaveVarEntry := widget.NewEntry()
	httpSaveVarEntry.SetText(cur.SaveVar)
	httpParseJSONCheck := widget.NewCheck("Flatten JSON response fields into args (e.g. %var.field%)", nil)
	httpParseJSONCheck.SetChecked(cur.ParseJSON)

	obsEditor := newOBSSubActionEditor(v.window, v.obsClient(), cur, botVars, v.onStatus)

	// Cascading Plugin -> Action pickers (no raw UUIDs or Action IDs exposed in UI)
	pluginLabels, pluginLabelToUUID, pluginUUIDToLabel, pluginByUUID := v.pluginDisplayMap(cur.PluginUUID)
	selectedPluginUUID := strings.TrimSpace(cur.PluginUUID)
	selectedPluginActionID := strings.TrimSpace(cur.PluginActionID)

	pluginParamsEditor := newBotPluginParamsEditor(v.window, cur.Params, botVars, v.onStatus)
	syncPluginActionParams := func() {
		var pPtr *pluginhost.PluginStatus
		if st, ok := pluginByUUID[selectedPluginUUID]; ok {
			pPtr = &st
		}
		pluginParamsEditor.SetAction(findPluginActionDescriptor(pPtr, selectedPluginActionID))
	}

	var actLabelToID map[string]string
	var actDescByID map[string]string
	pluginActDescLbl := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	pluginActDescLbl.Wrapping = fyne.TextWrapWord

	pluginActSelect := widget.NewSelect(nil, func(sel string) {
		if id, ok := actLabelToID[sel]; ok {
			selectedPluginActionID = id
			pluginActDescLbl.SetText(actDescByID[id])
		} else {
			selectedPluginActionID = ""
			pluginActDescLbl.SetText("")
		}
		syncPluginActionParams()
	})
	pluginActSelect.PlaceHolder = "Select an action..."

	allPluginActionItems := func() []botPickerItem {
		var items []botPickerItem
		for _, pLbl := range pluginLabels {
			uuid := pluginLabelToUUID[pLbl]
			st, ok := pluginByUUID[uuid]
			if !ok {
				continue
			}
			actLbls, actToID, _, actDescs := pluginActionDisplayMap(&st, "")
			for _, aLbl := range actLbls {
				actID := actToID[aLbl]
				items = append(items, botPickerItem{
					Key:      uuid + "\x00" + actID,
					Label:    aLbl,
					Group:    st.Name,
					Detail:   st.Name,
					Keywords: strings.TrimSpace(actDescs[actID] + " " + actID + " " + st.Name + " " + uuid),
				})
			}
		}
		return items
	}

	var pluginActTrigger *searchableSelectTrigger
	syncPluginActions := func(pluginUUID, preferredActionID string) {
		var pPtr *pluginhost.PluginStatus
		if st, ok := pluginByUUID[pluginUUID]; ok {
			pPtr = &st
		}
		var actLabels []string
		var actIDToLabel map[string]string
		actLabels, actLabelToID, actIDToLabel, actDescByID = pluginActionDisplayMap(pPtr, preferredActionID)
		pluginActSelect.Options = actLabels
		if len(actLabels) == 0 {
			pluginActSelect.ClearSelected()
			pluginActSelect.Disable()
			selectedPluginActionID = ""
			pluginActDescLbl.SetText("Selected plugin exports no actions.")
			pluginActSelect.Refresh()
			if pluginActTrigger != nil {
				pluginActTrigger.Refresh()
			}
			syncPluginActionParams()
			return
		}
		pluginActSelect.Enable()
		if lbl, ok := actIDToLabel[preferredActionID]; ok {
			pluginActSelect.SetSelected(lbl)
		} else {
			pluginActSelect.SetSelected(actLabels[0])
		}
		pluginActSelect.Refresh()
		if pluginActTrigger != nil {
			pluginActTrigger.Refresh()
		}
		syncPluginActionParams()
	}

	pluginSelect := widget.NewSelect(pluginLabels, func(sel string) {
		if uuid, ok := pluginLabelToUUID[sel]; ok {
			prevUUID := selectedPluginUUID
			selectedPluginUUID = uuid
			prefAct := ""
			if prevUUID == uuid {
				prefAct = selectedPluginActionID
			}
			syncPluginActions(uuid, prefAct)
		}
	})
	pluginSelect.PlaceHolder = "No plugins installed"
	pluginActTrigger = newSearchableSelectTrigger(pluginActSelect, "Select plugin action...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Plugin Action",
			"Search across all plugins (e.g. goxlr mute, spotify, obs)...",
			allPluginActionItems(),
			selectedPluginUUID+"\x00"+selectedPluginActionID,
			func(it botPickerItem) {
				parts := strings.SplitN(it.Key, "\x00", 2)
				if len(parts) != 2 {
					return
				}
				uuid, actID := parts[0], parts[1]
				selectedPluginActionID = actID
				if selectedPluginUUID != uuid {
					selectedPluginUUID = uuid
					if pLbl, ok := pluginUUIDToLabel[uuid]; ok {
						pluginSelect.SetSelected(pLbl)
						return
					}
				}
				syncPluginActions(uuid, actID)
			},
		)
	}).SetAllowWhenEmpty(len(allPluginActionItems()) > 0)
	if len(pluginLabels) == 0 {
		pluginSelect.Disable()
		pluginActSelect.Disable()
		pluginActTrigger.Refresh()
		pluginParamsEditor.SetAction(nil)
	} else {
		if lbl, ok := pluginUUIDToLabel[selectedPluginUUID]; ok {
			pluginSelect.SetSelected(lbl)
		} else {
			pluginSelect.SetSelected(pluginLabels[0])
		}
	}

	overlayPluginLabels, overlayPluginLabelToUUID, overlayPluginUUIDToLabel, _ := v.pluginDisplayMap(cur.PluginUUID)
	selectedOverlayPluginUUID := strings.TrimSpace(cur.PluginUUID)
	overlayPluginSelect := widget.NewSelect(overlayPluginLabels, func(sel string) {
		if uuid, ok := overlayPluginLabelToUUID[sel]; ok {
			selectedOverlayPluginUUID = uuid
		}
	})
	overlayPluginSelect.PlaceHolder = "No plugins installed"
	if len(overlayPluginLabels) == 0 {
		overlayPluginSelect.Disable()
	} else if lbl, ok := overlayPluginUUIDToLabel[selectedOverlayPluginUUID]; ok {
		overlayPluginSelect.SetSelected(lbl)
	} else {
		overlayPluginSelect.SetSelected(overlayPluginLabels[0])
	}

	overlayObjOpts := v.overlayObjectOptions()
	const customOverlayObjLabel = "Custom / Template..."
	overlayObjLabels := append(botOptionLabels(overlayObjOpts), customOverlayObjLabel)
	overlayObjTargetEntry := widget.NewEntry()
	overlayObjTargetEntry.SetPlaceHolder("e.g. tts, chat, subtitles, plugin:uuid:widget, or %var%")
	if strings.EqualFold(cur.Kind, "overlay_visibility") && strings.TrimSpace(cur.Target) != "" {
		overlayObjTargetEntry.SetText(cur.Target)
	} else {
		overlayObjTargetEntry.SetText("tts")
	}
	var syncingOverlayObj bool
	var overlayObjSelect *widget.Select
	syncOverlayObjSelectFromEntry := func(txt string) {
		if overlayObjSelect == nil || syncingOverlayObj {
			return
		}
		syncingOverlayObj = true
		defer func() { syncingOverlayObj = false }()
		clean := strings.TrimSpace(txt)
		for _, opt := range overlayObjOpts {
			if strings.EqualFold(opt.Key, clean) {
				overlayObjSelect.SetSelected(opt.Label)
				return
			}
		}
		overlayObjSelect.SetSelected(customOverlayObjLabel)
	}
	overlayObjSelect = widget.NewSelect(overlayObjLabels, func(sel string) {
		if syncingOverlayObj || sel == "" || sel == customOverlayObjLabel {
			return
		}
		syncingOverlayObj = true
		overlayObjTargetEntry.SetText(botOptionKey(overlayObjOpts, sel))
		syncingOverlayObj = false
	})
	overlayObjTargetEntry.OnChanged = syncOverlayObjSelectFromEntry
	syncOverlayObjSelectFromEntry(overlayObjTargetEntry.Text)

	overlayObjModeSelect := widget.NewSelect(botOptionLabels(botOverlayVisibilityModeOptions), nil)
	if strings.EqualFold(cur.Kind, "overlay_visibility") && strings.TrimSpace(cur.Mode) != "" {
		overlayObjModeSelect.SetSelected(botOptionLabel(botOverlayVisibilityModeOptions, cur.Mode))
	} else {
		overlayObjModeSelect.SetSelected(botOptionLabel(botOverlayVisibilityModeOptions, "toggle"))
	}
	overlayObjHintLbl := widget.NewLabelWithStyle("Shows, hides, or toggles a widget on the Unified OBS Overlay (/overlay). Check state with %overlay.visible(tts)% or %overlayObjectVisible%.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	overlayObjHintLbl.Wrapping = fyne.TextWrapWord

	targetActLabels, targetMap, targetRevMap := v.actionDisplayMap(cfg)
	targetActSelect := widget.NewSelect(targetActLabels, nil)
	if lbl, ok := targetRevMap[cur.TargetActionID]; ok {
		targetActSelect.SetSelected(lbl)
	} else if len(targetActLabels) > 0 {
		targetActSelect.SetSelected(targetActLabels[0])
	}
	targetActPickerRow := newSearchableSelectTrigger(targetActSelect, "Select target action...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Target Action",
			"Search Bot actions...",
			botActionPickerItems(cfg, ""),
			targetMap[targetActSelect.Selected],
			func(it botPickerItem) {
				if lbl, ok := targetRevMap[it.Key]; ok {
					targetActSelect.SetSelected(lbl)
				}
			},
		)
	})

	sbTargetEntry := widget.NewEntry()
	sbTargetEntry.SetPlaceHolder("Remote Streamer.bot Action Name or GUID")
	if cur.Kind == "streamerbot_action" {
		sbTargetEntry.SetText(cur.TargetActionID)
	}
	sbParamsEntry := widget.NewMultiLineEntry()
	sbParamsEntry.SetPlaceHolder("Optional key=value args (one per line), e.g. target=%targetUser%")
	sbParamsEntry.SetMinRowsVisible(3)
	if len(cur.Params) > 0 {
		var pLines []string
		for k, val := range cur.Params {
			pLines = append(pLines, k+"="+val)
		}
		slices.Sort(pLines)
		sbParamsEntry.SetText(strings.Join(pLines, "\n"))
	}
	var sbRemoteTrigger fyne.CanvasObject
	if v.session != nil && v.session.StreamerBotBridge() != nil {
		if remoteActs := v.session.StreamerBotBridge().CachedActions(); len(remoteActs) > 0 {
			opts := make([]string, 0, len(remoteActs))
			sbItems := make([]botPickerItem, 0, len(remoteActs))
			for _, ra := range remoteActs {
				lbl := ra.Name
				if lbl == "" {
					lbl = ra.ID
				}
				if lbl == "" {
					continue
				}
				opts = append(opts, lbl)
				grp := strings.TrimSpace(ra.Group)
				if grp == "" {
					grp = "Streamer.bot"
				}
				detail := ""
				if !ra.Enabled {
					detail = "disabled"
				}
				sbItems = append(sbItems, botPickerItem{
					Key:      lbl,
					Label:    lbl,
					Group:    grp,
					Detail:   detail,
					Keywords: strings.TrimSpace(ra.Name + " " + ra.Group + " " + ra.ID),
				})
			}
			sbRemoteSelect := widget.NewSelect(func() []string {
				sortStringsNaturalFold(opts)
				return opts
			}(), func(sel string) {
				if sel != "" {
					sbTargetEntry.SetText(sel)
				}
			})
			sbRemoteSelect.PlaceHolder = "Pick from connected Streamer.bot..."
			sbRemoteTrigger = newSearchableSelectTrigger(sbRemoteSelect, "Pick from connected Streamer.bot...", func() {
				openSearchablePickerDialog(
					v.window,
					"Pick Remote Streamer.bot Action",
					"Search remote Streamer.bot actions...",
					sbItems,
					sbRemoteSelect.Selected,
					func(it botPickerItem) {
						sbRemoteSelect.SetSelected(it.Label)
					},
				)
			})
		}
	}

	listBotVars := BotListTemplateVars(cfg, curAction, v.botStore())
	numericBotVars := BotNumericTemplateVars(cfg, curAction, v.botStore())
	listCondPresets := declaredListConditionPresetsWithStore(cfg, curAction, v.botStore())
	numericCondPresets := declaredNumericConditionPresetsWithStore(cfg, curAction, v.botStore())

	defaultToBotVoice := strings.TrimSpace(cfgVal.VoiceDetection.ResponseVoiceID) != "" &&
		config.NormalizeTTSVoiceMode(cur.VoiceMode) == "" &&
		strings.TrimSpace(cur.VoiceID) == "" &&
		v.isActionExclusivelyVoiceLinked(cfg, curAction.ID)
	speakTTSEditor := newBotSpeakTTSEditor(v.window, v.session, cfgVal, cur, defaultToBotVoice, botVars, v.onStatus)
	sendChatEditor := newBotSendChatEditor(v.window, cur, botVars, v.onStatus)
	condEditor := newBotConditionEditor(v.window, v.obsClient(), cur, targetActLabels, targetMap, targetRevMap, botVars, condPresets, v.onStatus)
	condEditor.SetTypedChoices(listCondPresets, numericCondPresets, listBotVars, numericBotVars)
	forEachEditor := newBotForEachEditor(v.window, cfg, curAction, cur, targetActLabels, targetMap, targetRevMap, listBotVars, v.onStatus)
	repeatEditor := newBotRepeatEditor(v.window, cur, targetActLabels, targetMap, targetRevMap, numericBotVars, v.onStatus)
	deckVisualEditor := newBotDeckVisualEditor(v.window, cur, targetActLabels, targetMap, targetRevMap, botVars, v.onStatus)

	stopOnStepErrorChk := widget.NewCheck("Stop action if this step errors", nil)
	stopOnStepErrorChk.SetChecked(cur.StopOnError)

	detailsBox := container.NewVBox()
	rebuildDetails := func(selectedLabel string) {
		k := botOptionKey(botSubActionKindOptions, selectedLabel)
		if isNonFailingSubActionKind(k) {
			stopOnStepErrorChk.Hide()
		} else {
			stopOnStepErrorChk.Show()
		}
		var items []*widget.FormItem
		switch k {
		case "send_chat":
			detailsBox.Objects = []fyne.CanvasObject{sendChatEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "speak_tts":
			detailsBox.Objects = []fyne.CanvasObject{speakTTSEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "play_sound":
			detailsBox.Objects = []fyne.CanvasObject{
				container.NewVBox(
					widget.NewForm(widget.NewFormItem("Sound Source", soundSourceSelect)),
					soundSourceBox,
					widget.NewForm(
						widget.NewFormItem("Audio Output", soundOutputSelect),
						widget.NewFormItem("Volume", soundVolRow),
					),
					container.NewHBox(testSoundBtn, layout.NewSpacer()),
				),
			}
			detailsBox.Refresh()
			return
		case "platform_action":
			detailsBox.Objects = []fyne.CanvasObject{platformEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "moderate":
			items = append(items,
				widget.NewFormItem("Platform", platEntry),
				widget.NewFormItem("Operation", opSelect),
				widget.NewFormItem("Target User/Msg", targetEntry),
				widget.NewFormItem("Duration (s)", durEntry),
			)
		case "redemption_status":
			items = append(items,
				widget.NewFormItem("Action", redemptionStatusSelect),
				widget.NewFormItem("Platform", platEntry),
				widget.NewFormItem("Reward ID", withBotVarHelpVars(v.window, "Reward ID", rewardIDEntry, botVars, v.onStatus)),
				widget.NewFormItem("Redemption ID", withBotVarHelpVars(v.window, "Redemption ID", redemptionIDEntry, botVars, v.onStatus)),
			)
		case "set_var":
			detailsBox.Objects = []fyne.CanvasObject{setVarEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "inc_var":
			items = append(items,
				widget.NewFormItem("Scope", scopeSelect),
				widget.NewFormItem("Variable", varKeyBox),
				widget.NewFormItem("Delta", deltaEntry),
			)
		case "delay":
			items = append(items, widget.NewFormItem("Delay (ms)", withBotVarHelpVars(v.window, "Delay (ms)", delayEntry, botVars, v.onStatus)))
		case "http_request":
			items = append(items,
				widget.NewFormItem("Method", httpMethodSelect),
				widget.NewFormItem("URL", withBotVarHelpVars(v.window, "HTTP URL", httpURLEntry, botVars, v.onStatus)),
				widget.NewFormItem("Headers", withBotVarHelpVars(v.window, "HTTP Headers", httpHeadersEntry, botVars, v.onStatus)),
				widget.NewFormItem("Body", withBotVarHelpVars(v.window, "HTTP Body", httpBodyEntry, botVars, v.onStatus)),
				widget.NewFormItem("Save Response Var", httpSaveVarEntry),
				widget.NewFormItem("Parse JSON", httpParseJSONCheck),
			)
		case "obs":
			detailsBox.Objects = []fyne.CanvasObject{obsEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "voice_subtitles":
			items = append(items,
				widget.NewFormItem("Action", vsOpSelect),
				widget.NewFormItem("", vsHintLbl),
			)
		case "plugin_action":
			detailsBox.Objects = []fyne.CanvasObject{
				container.NewVBox(
					widget.NewForm(
						widget.NewFormItem("Plugin", pluginSelect),
						widget.NewFormItem("Action", pluginActTrigger),
						widget.NewFormItem("", pluginActDescLbl),
					),
					pluginParamsEditor.CanvasObject(),
				),
			}
			detailsBox.Refresh()
			return
		case "deck_visual":
			detailsBox.Objects = []fyne.CanvasObject{deckVisualEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "streamerbot_action":
			if sbRemoteTrigger != nil {
				items = append(items, widget.NewFormItem("Connected Actions", sbRemoteTrigger))
			}
			items = append(items,
				widget.NewFormItem("Remote Action", sbTargetEntry),
				widget.NewFormItem("Arguments", sbParamsEntry),
			)
		case "overlay_broadcast":
			items = append(items,
				widget.NewFormItem("Plugin", overlayPluginSelect),
				widget.NewFormItem("Event Name", eventNameEntry),
				widget.NewFormItem("JSON Payload", payloadEntry),
			)
		case "overlay_visibility":
			items = append(items,
				widget.NewFormItem("Overlay Object", overlayObjSelect),
				widget.NewFormItem("Target Key / Token", withBotVarHelpVars(v.window, "Overlay Object Key", overlayObjTargetEntry, botVars, v.onStatus)),
				widget.NewFormItem("Action", overlayObjModeSelect),
				widget.NewFormItem("", overlayObjHintLbl),
			)
		case "run_action":
			items = append(items, widget.NewFormItem("Target Action", targetActPickerRow))
		case "foreach":
			detailsBox.Objects = []fyne.CanvasObject{forEachEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "repeat":
			detailsBox.Objects = []fyne.CanvasObject{repeatEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "if_else":
			detailsBox.Objects = []fyne.CanvasObject{condEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "while":
			whileHint := widget.NewLabel(fmt.Sprintf("Repeats %d nested step(s) while condition is true (capped at 1000 iterations).", len(cur.SubActions)))
			whileHint.TextStyle = fyne.TextStyle{Italic: true}
			whileHint.Wrapping = fyne.TextWrapWord
			detailsBox.Objects = []fyne.CanvasObject{container.NewVBox(condEditor.CanvasObject(), whileHint)}
			detailsBox.Refresh()
			return
		case "notification":
			items = append(items,
				widget.NewFormItem("Title", withBotVarHelpVars(v.window, "Notification Title", notifTitleEntry, botVars, v.onStatus)),
				widget.NewFormItem("Message", withBotVarHelpVars(v.window, "Notification Message", textEntry, botVars, v.onStatus)),
			)
		case "file_io":
			items = append(items,
				widget.NewFormItem("File Operation", fileOpSelect),
				widget.NewFormItem("File Path", filePathEntry),
				widget.NewFormItem("Write Text", withBotVarHelpVars(v.window, "File Write Text", textEntry, botVars, v.onStatus)),
				widget.NewFormItem("Line Index", fileLineIdxEntry),
				widget.NewFormItem("Save Var", fileSaveVarEntry),
			)
		case "bot_control":
			items = append(items,
				widget.NewFormItem("Operation", bcOpTrigger),
				widget.NewFormItem("Target (ID/Name/Group/Queue)", targetEntry),
				widget.NewFormItem("Mode", bcModeEntry),
				widget.NewFormItem("User (Group ops)", bcUserKeyEntry),
				widget.NewFormItem("Platform (Group ops)", platEntry),
			)
		case "random_group":
			rgInfo := widget.NewLabel(fmt.Sprintf("Picks one enabled branch at random (%d branch(es) configured).", len(cur.SubActions)))
			rgInfo.Wrapping = fyne.TextWrapWord
			detailsBox.Objects = []fyne.CanvasObject{rgInfo}
			detailsBox.Refresh()
			return
		case "comment":
			if strings.HasPrefix(commentLogSelect.Selected, "Log") {
				items = append(items,
					widget.NewFormItem("Mode", commentLogSelect),
					widget.NewFormItem("Log Text", withBotVarHelpVars(v.window, "Log Text", textEntry, botVars, v.onStatus)),
				)
			} else {
				items = append(items,
					widget.NewFormItem("Mode", commentLogSelect),
					widget.NewFormItem("Highlight Color", commentColorRow),
					widget.NewFormItem("Comment", textEntry),
				)
			}
		case "break":
			items = append(items,
				widget.NewFormItem("Behavior", breakModeSelect),
				widget.NewFormItem("", breakHintLbl),
			)
		}
		if len(items) == 0 {
			detailsBox.Objects = []fyne.CanvasObject{widget.NewLabel("No extra parameters required.")}
		} else {
			detailsBox.Objects = []fyne.CanvasObject{widget.NewForm(items...)}
		}
		detailsBox.Refresh()
	}
	commentLogSelect.OnChanged = func(_ string) {
		if botOptionKey(botSubActionKindOptions, kindSelect.Selected) == "comment" {
			rebuildDetails(kindSelect.Selected)
		}
	}
	kindSelect.OnChanged = rebuildDetails
	rebuildDetails(kindSelect.Selected)
	kindPickerRow := newSearchableSelectTrigger(kindSelect, "Select step kind...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Sub-Action Kind",
			"Search step kinds (e.g. obs, plugin, chat, var)...",
			botSubActionKindPickerItems(),
			botOptionKey(botSubActionKindOptions, kindSelect.Selected),
			func(it botPickerItem) {
				kindSelect.SetSelected(it.Label)
			},
		)
	})

	body := container.NewVScroll(container.NewVBox(
		widget.NewForm(widget.NewFormItem("Step Kind", kindPickerRow)),
		detailsBox,
		stopOnStepErrorChk,
	))
	body.SetMinSize(fyne.NewSize(400, 300))

	title := "Add Sub-Action"
	if editing {
		title = "Edit Sub-Action"
	}
	showCompactBotConfirm(title, "Save", "Cancel", body, func(ok bool) {
		defer obsEditor.Close()
		defer condEditor.Close()
		if !ok {
			return
		}
		cur.Kind = botOptionKey(botSubActionKindOptions, kindSelect.Selected)
		if isNonFailingSubActionKind(cur.Kind) {
			cur.StopOnError = false
		} else {
			cur.StopOnError = stopOnStepErrorChk.Checked
		}
		cur.Platform = strings.TrimSpace(platEntry.Text)
		cur.Platforms = nil
		cur.AsAnnouncement = false
		cur.AnnouncementColor = ""
		cur.SendAs = ""
		switch cur.Kind {
		case "send_chat":
			sendChatEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "speak_tts":
			speakTTSEditor.ApplyTo(&cur)
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "play_sound":
			cur.AudioOutputID = outLabelToID[soundOutputSelect.Selected]
			cur.SoundVolume = float32(soundVolSlider.Value) / 100.0
			if soundSourceSelect.Selected == soundSrcPreset {
				cur.SoundPreset = presetLabelToID[soundPresetSelect.Selected]
				cur.SoundPath = ""
			} else {
				cur.SoundPreset = ""
				cur.SoundPath = strings.TrimSpace(soundPathEntry.Text)
			}
		case "overlay_broadcast":
			cur.Payload = payloadEntry.Text
			cur.EventName = strings.TrimSpace(eventNameEntry.Text)
			cur.PluginUUID = selectedOverlayPluginUUID
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "overlay_visibility":
			cur.Mode = botOptionKey(botOverlayVisibilityModeOptions, overlayObjModeSelect.Selected)
			cur.Target = strings.TrimSpace(overlayObjTargetEntry.Text)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "plugin_action":
			cur.PluginUUID = selectedPluginUUID
			cur.PluginActionID = selectedPluginActionID
			cur.Params = pluginParamsEditor.Params()
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "deck_visual":
			deckVisualEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "streamerbot_action":
			cur.Params = parseKeyValueLines(sbParamsEntry.Text)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "obs":
			obsEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "if_else":
			condEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "while":
			condEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		default:
			cur.Text = textEntry.Text
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		}
		if cur.Kind != "speak_tts" {
			cur.VoiceMode = ""
			cur.VoiceID = ""
			cur.Speed = 0
		}
		switch cur.Kind {
		case "moderate":
			cur.Operation = botOptionKey(botModerationOpOptions, opSelect.Selected)
		case "voice_subtitles":
			cur.Operation = botOptionKey(botVoiceSubtitlesOpOptions, vsOpSelect.Selected)
		case "file_io":
			cur.Operation = botOptionKey(botFileIOOpOptions, fileOpSelect.Selected)
		case "bot_control":
			cur.Operation = botOptionKey(botBotControlOpOptions, bcOpSelect.Selected)
		case "comment":
			if strings.HasPrefix(commentLogSelect.Selected, "Log") {
				cur.Operation = "log"
				cur.CommentColor = ""
			} else {
				cur.Operation = ""
				cur.CommentColor = config.NormalizeCommentColor(commentColorEntry.Text)
			}
		default:
			cur.Operation = ""
			cur.CommentColor = ""
		}
		cur.FilePath = strings.TrimSpace(filePathEntry.Text)
		switch cur.Kind {
		case "bot_control":
			cur.Mode = strings.TrimSpace(bcModeEntry.Text)
		case "break":
			cur.Mode = botOptionKey(botBreakModeOptions, breakModeSelect.Selected)
		case "platform_action", "obs", "overlay_visibility":
		default:
			cur.Mode = ""
		}
		if cur.Kind != "overlay_visibility" {
			cur.Target = strings.TrimSpace(targetEntry.Text)
		}
		cur.DurationSeconds, _ = strconv.Atoi(strings.TrimSpace(durEntry.Text))
		if cur.Kind == "redemption_status" {
			cur.RedemptionStatus = botOptionKey(botRedemptionStatusOptions, redemptionStatusSelect.Selected)
			cur.RewardID = strings.TrimSpace(rewardIDEntry.Text)
			cur.RedemptionID = strings.TrimSpace(redemptionIDEntry.Text)
		} else {
			cur.RedemptionStatus = ""
			cur.RewardID = ""
			cur.RedemptionID = ""
		}
		cur.Scope = botOptionKey(incScopeOpts, scopeSelect.Selected)
		switch {
		case cur.Kind == "bot_control":
			cur.Key = strings.TrimSpace(bcUserKeyEntry.Text)
		case cur.Scope == "user_persistent":
			cur.Key = strings.TrimSpace(userKeyEntry.Text)
		default:
			cur.Key = strings.TrimSpace(varOptionToKey[varKeySelect.Selected])
		}
		cur.VarKind = botOptionKey(botVarKindOptions, varKindSelect.Selected)
		if cur.Kind == "file_io" {
			cur.Value = strings.TrimSpace(fileLineIdxEntry.Text)
		} else {
			cur.Value = ""
		}
		cur.ValueMode = ""
		cur.RegexPattern = ""
		cur.RegexOutput = ""
		cur.Delta, _ = strconv.ParseFloat(strings.TrimSpace(deltaEntry.Text), 64)
		if cur.Kind == "delay" {
			rawDelay := strings.TrimSpace(delayEntry.Text)
			if n, err := strconv.Atoi(rawDelay); err == nil {
				cur.DelayMs = max(0, n)
				cur.DelayExpr = ""
			} else {
				cur.DelayMs = 0
				cur.DelayExpr = rawDelay
			}
		} else {
			cur.DelayMs, _ = strconv.Atoi(strings.TrimSpace(delayEntry.Text))
			cur.DelayExpr = ""
		}
		if cur.Kind == "notification" {
			cur.Title = strings.TrimSpace(notifTitleEntry.Text)
		} else {
			cur.Title = ""
		}
		if cur.Kind == "http_request" {
			cur.Method = httpMethodSelect.Selected
			cur.URL = strings.TrimSpace(httpURLEntry.Text)
			cur.Headers = parseHTTPHeaderLines(httpHeadersEntry.Text)
			cur.Body = httpBodyEntry.Text
			cur.ParseJSON = httpParseJSONCheck.Checked
		} else {
			cur.Method = ""
			cur.URL = ""
			cur.Headers = nil
			cur.Body = ""
			if cur.Kind != "obs" {
				cur.ParseJSON = false
			}
		}
		if cur.Kind == "file_io" {
			cur.SaveVar = strings.TrimSpace(fileSaveVarEntry.Text)
		} else {
			cur.SaveVar = strings.TrimSpace(httpSaveVarEntry.Text)
		}
		switch cur.Kind {
		case "streamerbot_action":
			cur.TargetActionID = strings.TrimSpace(sbTargetEntry.Text)
		case "deck_visual":
			cur.Params = nil
		default:
			cur.TargetActionID = targetMap[targetActSelect.Selected]
			if cur.Kind != "plugin_action" {
				cur.Params = nil
			}
		}
		if cur.Kind != "deck_visual" {
			cur.DeckVisual = nil
		}
		switch cur.Kind {
		case "foreach":
			forEachEditor.ApplyTo(&cur)
			cur.RepeatCount = ""
		case "repeat":
			repeatEditor.ApplyTo(&cur)
			cur.ListSource = ""
			cur.ItemVar = ""
		default:
			cur.ListSource = ""
			cur.ItemVar = ""
			cur.RepeatCount = ""
			cur.StopOnBreak = false
		}
		if cur.Kind == "set_var" {
			setVarEditor.ApplyTo(&cur)
		}
		if cur.Kind == "platform_action" {
			platformEditor.ApplyTo(&cur)
		} else {
			cur.ChannelCategory = ""
			cur.ChannelTags = nil
		}
		if cur.Kind != "if_else" && cur.Kind != "while" && cur.Kind != "set_var" {
			cur.CaseInsensitive = nil
		}
		if cur.Kind != "if_else" && cur.Kind != "while" {
			cur.LHS = ""
			cur.Operator = ""
			cur.RHS = ""
		}

		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if actIdx < 0 || actIdx >= len(b.Actions) {
				return
			}
			sl, ok := resolveSubActionSlice(&b.Actions[actIdx], targetPath)
			if !ok {
				return
			}
			if editing && stepIdx >= 0 && stepIdx < len(*sl) {
				(*sl)[stepIdx] = cur
			} else {
				newIdx := len(*sl)
				*sl = append(*sl, cur)
				if cur.Kind == "if_else" || cur.HasBodyBlock() {
					if v.expandedIfSteps == nil {
						v.expandedIfSteps = make(map[string]bool)
					}
					v.expandedIfSteps[v.ifStepExpandKey(b.Actions[actIdx].ID, targetPath, cur, newIdx)] = true
				}
			}
		})
	}, v.window, 660, 560)
}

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
	groupsCard := NewSectionCard(
		"Permission Groups",
		"Named user groups referenced by chat command AllowedGroups",
		container.NewVBox(
			container.NewGridWithColumns(5, grpNameEntry, grpPlatEntry, grpUserIDEntry, grpUserNameEntry, addGrpBtn),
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
	uiRenderMu.Lock()
	defer uiRenderMu.Unlock()
	v.refreshQueuesAndVarsLocked(b)
}

func (v *BotTabView) refreshQueuesAndVarsLocked(b config.BotAutomationConfig) {

	if v.queuesBox != nil {
		statsByID := make(map[string]bot.QueueStat)
		if v.session != nil && v.session.BotEngine() != nil {
			for _, st := range v.session.BotEngine().QueueStats() {
				statsByID[st.ID] = st
			}
		}
		rows := make([]fyne.CanvasObject, 0, len(b.Queues))
		for i, q := range b.Queues {
			idx := i
			st := statsByID[q.ID]
			mode := "Concurrent"
			if q.Blocking {
				mode = "Blocking"
			}
			modeTone := badgeSky
			if q.Blocking {
				modeTone = badgeSlate
			}
			qTitle := widget.NewLabelWithStyle(v.queueName(b, q.ID), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			qCap := canvas.NewText(fmt.Sprintf("Cap %d", q.MaxPending), colorSlateMuted)
			qCap.TextSize = 13
			runTone := badgeSlate
			if st.Running > 0 {
				runTone = badgeSky
			}
			pendTone := badgeSlate
			if st.Pending > 0 {
				pendTone = badgeAmber
			}
			editBtn := widget.NewButton("Edit", func() {
				v.openQueueDialog(idx)
			})
			isBuiltIn := q.ID == "default" || q.ID == "concurrent"
			var titleItems = []fyne.CanvasObject{qTitle}
			if isBuiltIn {
				titleItems = append(titleItems, container.NewCenter(NewBadgePill("Built-in", badgeSlate)))
			}
			titleSlot := container.New(&fixedWidthLayout{width: 245}, container.NewHBox(titleItems...))
			modeSlot := container.New(&fixedWidthLayout{width: 96}, container.NewCenter(NewBadgePill(mode, modeTone)))

			var trailing fyne.CanvasObject
			if !isBuiltIn {
				delBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
					msg := fmt.Sprintf("Delete execution queue %q?\n\nActions assigned to this queue will fall back to the default queue.", q.Name)
					v.confirmDestructiveAction("Delete Queue", msg, "Delete", func() {
						deleted := false
						_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
							delIdx := findItemIndexByID(cfg.Queues, q.ID, idx, func(it config.BotQueueDef) string { return it.ID })
							if delIdx >= 0 {
								cfg.Queues = slices.Delete(cfg.Queues, delIdx, delIdx+1)
								deleted = true
							}
						})
						if deleted {
							v.reportStatus(fmt.Sprintf("Deleted queue %q.", q.Name))
						}
					})
				})
				delBtn.Importance = widget.LowImportance
				trailing = newPaddingBox(8, 0, 0, 0, delBtn)
			}
			rowObjs := []fyne.CanvasObject{
				titleSlot,
				modeSlot,
				NewBadgePill(fmt.Sprintf("%d Running", st.Running), runTone),
				NewBadgePill(fmt.Sprintf("%d Pending", st.Pending), pendTone),
				newPaddingBox(8, 0, 0, 0, container.NewCenter(qCap)),
				layout.NewSpacer(),
				editBtn,
			}
			if trailing != nil {
				rowObjs = append(rowObjs, trailing)
			}
			rows = append(rows, NewCompactRowCard(container.NewHBox(rowObjs...)))
		}
		v.queuesBox.Objects = rows
		v.queuesBox.Refresh()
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
		if st == nil {
			v.groupsBox.Objects = []fyne.CanvasObject{widget.NewLabel("Bot store unavailable.")}
		} else {
			var rows []fyne.CanvasObject
			for _, grp := range st.ListGroups() {
				gName := grp
				for _, mem := range st.ListGroupMembers(gName) {
					m := mem
					rm := widget.NewButton("", func() {
						_ = st.RemoveUserFromGroup(gName, m.Platform, m.UserID)
						v.Refresh()
					})
					rm.SetIcon(theme.DeleteIcon())
					rows = append(rows, container.NewHBox(
						widget.NewLabel(fmt.Sprintf("[%s] %s (%s:%s)", gName, m.UserName, m.Platform, m.UserID)),
						layout.NewSpacer(),
						rm,
					))
				}
			}
			if len(rows) == 0 {
				rows = append(rows, NewCompactRowCard(container.NewThemeOverride(widget.NewLabel("No group members stored yet."), sharedCompactMutedTextTheme)))
			}
			v.groupsBox.Objects = rows
		}
		v.groupsBox.Refresh()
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

// --- Sub-tab 5: OBS Studio WebSocket v5 ---

func (v *BotTabView) buildOBSTab() fyne.CanvasObject {
	v.obsEnabledCheck = widget.NewCheck("Enable OBS Studio WebSocket v5 Integration", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.OBS.Enabled = checked
		})
	})

	v.obsAutoReconnChk = widget.NewCheck("Auto-Connect & Reconnect Automatically", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.OBS.AutoReconnect = checked
		})
	})

	v.obsHostEntry = NewScrollPassEntry()
	v.obsHostEntry.SetPlaceHolder(config.DefaultOBSHost)
	v.obsPortEntry = NewScrollPassEntry()
	v.obsPortEntry.SetPlaceHolder(strconv.Itoa(config.DefaultOBSPort))
	v.obsPasswordEntry = widget.NewPasswordEntry()
	v.obsPasswordEntry.SetPlaceHolder("Stored encrypted in OS Keyring (never config.json)")

	v.obsConnectBtn = widget.NewButtonWithIcon("Save & Connect OBS", theme.LoginIcon(), v.saveAndConnectOBS)
	v.obsConnectBtn.Importance = widget.HighImportance
	v.obsDisconnectBtn = widget.NewButtonWithIcon("Disconnect", theme.LogoutIcon(), func() {
		if v.session != nil && v.session.BotEngine() != nil && v.session.BotEngine().OBSClient() != nil {
			v.session.BotEngine().OBSClient().Disconnect()
			v.reportStatus("OBS WebSocket disconnected.")
			v.Refresh()
		}
	})
	v.obsTestBtn = widget.NewButtonWithIcon("Test Connection", theme.ConfirmIcon(), v.testOBSConnection)
	v.obsInventoryLbl = widget.NewLabel("")
	v.obsInventoryLbl.Wrapping = fyne.TextWrapWord
	v.obsRefreshBtn = widget.NewButtonWithIcon("Refresh OBS Lists", theme.ViewRefreshIcon(), func() {
		client := v.obsClient()
		if client == nil || !client.IsConnected() {
			v.reportStatus("Connect to OBS Studio first.")
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = client.ListScenes(ctx, true)
			_, _ = client.ListInputs(ctx, true)
			_, _ = client.ListTransitions(ctx, true)
			fyne.Do(func() {
				v.refreshOBSInventorySummary()
				v.reportStatus("Refreshed OBS scenes, inputs, and transitions.")
			})
		}()
	})

	credRows := container.NewVBox(
		container.NewGridWithColumns(
			2,
			NewFormRow(155, "OBS Host:", v.obsHostEntry),
			NewFormRow(90, "OBS Port:", v.obsPortEntry),
		),
		NewFormRow(155, "WebSocket Password:", v.obsPasswordEntry),
	)

	card := NewSectionCard(
		"OBS Studio WebSocket v5",
		"Configure obs-websocket (Tools > WebSocket Server Settings in OBS Studio v28+)",
		container.NewVBox(
			NewAccentRowCard(container.NewVBox(
				newStatusIndicatorRow(v.obsStatusDot, v.obsStatusLbl),
				container.NewThemeOverride(v.obsInventoryLbl, sharedSubtleTextTheme),
			), badgeEmerald),
			container.NewGridWithColumns(2, v.obsEnabledCheck, v.obsAutoReconnChk),
			NewSubsectionHeader("Connection Credentials"),
			credRows,
			newPaddingBox(0, 4, 0, 2, container.NewHBox(v.obsConnectBtn, v.obsDisconnectBtn, v.obsTestBtn, v.obsRefreshBtn)),
		),
	)
	capsCard := NewSectionCard(
		"OBS Studio Capabilities",
		"Sub-actions and state queries exposed via obs-websocket v5",
		NewSubgroupBox(container.NewVBox(
			NewCompactRowCard(container.NewBorder(nil, nil, NewBadgePill("Scenes & Transitions", badgeSky), nil,
				container.NewThemeOverride(widget.NewLabel("Switch program scenes, trigger Studio Mode transitions, and read active scene state."), sharedSubtleTextTheme))),
			NewCompactRowCard(container.NewBorder(nil, nil, NewBadgePill("Sources & Filters", badgeEmerald), nil,
				container.NewThemeOverride(widget.NewLabel("Show/hide sources, toggle filters, and zoom or reset scene item transforms smoothly."), sharedSubtleTextTheme))),
			NewCompactRowCard(container.NewBorder(nil, nil, NewBadgePill("Audio & Recording", badgeSlate), nil,
				container.NewThemeOverride(widget.NewLabel("Mute/unmute OBS audio inputs, save replay buffers, and manage stream/record state."), sharedSubtleTextTheme))),
		)),
	)

	v.refreshOBSInventorySummary()
	return newPanelVScroll(container.NewVBox(card, newPaddingBox(0, 4, 0, 0, capsCard)))
}

func buildActionTestRunArgs(act *config.BotActionDef) map[string]string {
	args := map[string]string{
		"platform":    "twitch",
		"user":        "tester",
		"displayName": "tester",
		"userId":      "test-user-1",
		"message":     "test run",
		"arg0":        "test",
		"targetUser":  "test",
		"rawInput":    "test",
	}
	if act == nil || len(act.TestArgs) == 0 {
		return args
	}
	overridden := make(map[string]bool, len(act.TestArgs))
	for rawKey, val := range act.TestArgs {
		k := strings.TrimSpace(strings.Trim(strings.TrimSpace(rawKey), "%"))
		if k == "" {
			continue
		}
		args[k] = val
		overridden[k] = true
	}
	if overridden["arg0"] && !overridden["targetUser"] {
		args["targetUser"] = strings.TrimPrefix(strings.TrimSpace(args["arg0"]), "@")
	}
	if overridden["arg0"] && !overridden["rawInput"] {
		args["rawInput"] = args["arg0"]
	}
	if overridden["user"] && !overridden["displayName"] {
		args["displayName"] = args["user"]
	}
	return args
}

func (v *BotTabView) syncOBSFieldsFromConfig(b config.BotAutomationConfig) {
	v.initializing = true
	defer func() { v.initializing = false }()

	if v.obsEnabledCheck != nil && v.obsEnabledCheck.Checked != b.OBS.Enabled {
		v.obsEnabledCheck.SetChecked(b.OBS.Enabled)
	}
	if v.obsAutoReconnChk != nil && v.obsAutoReconnChk.Checked != b.OBS.AutoReconnect {
		v.obsAutoReconnChk.SetChecked(b.OBS.AutoReconnect)
	}
	if v.obsHostEntry != nil {
		host := b.OBS.Host
		if host == "" {
			host = config.DefaultOBSHost
		}
		if v.obsHostEntry.Text != host {
			v.obsHostEntry.SetText(host)
		}
	}
	if v.obsPortEntry != nil {
		port := b.OBS.Port
		if port <= 0 {
			port = config.DefaultOBSPort
		}
		portStr := strconv.Itoa(port)
		if v.obsPortEntry.Text != portStr {
			v.obsPortEntry.SetText(portStr)
		}
	}
	if v.obsPasswordEntry != nil && v.session != nil && v.session.Secrets() != nil {
		pw, _ := v.session.Secrets().Get(config.SecretOBSPassword)
		if v.obsPasswordEntry.Text != pw {
			v.obsPasswordEntry.SetText(pw)
		}
	}
}

func (v *BotTabView) saveOBSSettings() (host string, port int, pw string) {
	host = strings.TrimSpace(v.obsHostEntry.Text)
	if host == "" {
		host = config.DefaultOBSHost
	}
	port, _ = strconv.Atoi(strings.TrimSpace(v.obsPortEntry.Text))
	if port <= 0 || port > 65535 {
		port = config.DefaultOBSPort
	}
	pw = v.obsPasswordEntry.Text
	if v.session != nil && v.session.Secrets() != nil {
		if pw == "" {
			_ = v.session.Secrets().Delete(config.SecretOBSPassword)
		} else {
			_ = v.session.Secrets().Set(config.SecretOBSPassword, pw)
		}
	}
	autoConn := v.obsAutoReconnChk != nil && v.obsAutoReconnChk.Checked
	_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
		b.OBS.Enabled = true
		b.OBS.Host = host
		b.OBS.Port = port
		b.OBS.AutoReconnect = autoConn
	})
	return host, port, pw
}

func (v *BotTabView) saveAndConnectOBS() {
	host, port, pw := v.saveOBSSettings()
	if v.session == nil || v.session.BotEngine() == nil || v.session.BotEngine().OBSClient() == nil {
		v.reportStatus("OBS settings saved.")
		return
	}
	client := v.session.BotEngine().OBSClient()
	if v.obsAutoReconnChk != nil && v.obsAutoReconnChk.Checked {
		client.StartAutoReconnect(host, port, pw)
		v.reportStatus(fmt.Sprintf("Connecting to OBS WebSocket at %s:%d...", host, port))
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		err := client.Connect(ctx, host, port, pw)
		fyne.Do(func() {
			if err != nil {
				v.reportStatus("OBS connection failed: " + err.Error())
			} else {
				v.reportStatus("Connected to OBS WebSocket.")
			}
			v.Refresh()
		})
	}()
}

func (v *BotTabView) testOBSConnection() {
	host, port, pw := v.saveOBSSettings()
	if v.session == nil || v.session.BotEngine() == nil || v.session.BotEngine().OBSClient() == nil {
		v.reportStatus("OBS client unavailable.")
		return
	}
	client := v.session.BotEngine().OBSClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if !client.IsConnected() {
			if err := client.Connect(ctx, host, port, pw); err != nil {
				fyne.Do(func() {
					v.reportStatus("OBS test failed: " + err.Error())
					v.Refresh()
				})
				return
			}
		}
		_, err := client.Call(ctx, "GetVersion", nil)
		fyne.Do(func() {
			if err != nil {
				v.reportStatus("OBS GetVersion failed: " + err.Error())
			} else {
				st := client.Status()
				v.reportStatus(fmt.Sprintf("OBS Studio %s responding at %s", st.OBSVersion, st.Address))
			}
			v.Refresh()
		})
	}()
}

func splitCommaTrim(raw string) []string {
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func varKindAllowed(kind string, allowedKinds []string) bool {
	if len(allowedKinds) == 0 {
		return true
	}
	norm := strings.ToLower(strings.TrimSpace(kind))
	if norm == "" {
		norm = "string"
	}
	for _, ak := range allowedKinds {
		if strings.EqualFold(norm, strings.TrimSpace(ak)) {
			return true
		}
	}
	return false
}

func emptyBotVarHint(scopeKey string, allowedKinds []string) string {
	typeDesc := ""
	switch {
	case len(allowedKinds) == 1 && strings.EqualFold(allowedKinds[0], "list"):
		typeDesc = "List / Array "
	case len(allowedKinds) == 1 && strings.EqualFold(allowedKinds[0], "string"):
		typeDesc = "Text "
	case len(allowedKinds) > 0 && varKindAllowed("int", allowedKinds) && varKindAllowed("float", allowedKinds):
		typeDesc = "numeric (Int / Float) "
	}
	if scopeKey == "action" {
		return fmt.Sprintf("No %sPer-Action variables declared yet. Click Edit on this Action to declare one.", typeDesc)
	}
	return fmt.Sprintf("No %svariables declared for this scope yet. Declare one in Bot → Queues & Variables.", typeDesc)
}

func populateBotVarKeyChoices(
	cfg config.BotAutomationConfig,
	curAction *config.BotActionDef,
	scopeKey, preferredKey string,
	allowedKinds []string,
	varKeySelect *widget.Select,
	varKeyHintLbl *widget.Label,
	varKindSelect *widget.Select,
	syncing *bool,
) (varOptionToKey, varKeyToKind map[string]string) {
	var opts []string
	varOptionToKey = make(map[string]string)
	varKeyToKind = make(map[string]string)
	keyToOpt := make(map[string]string)
	allDeclared := make(map[string]struct{})

	addVar := func(name, kind string) {
		allDeclared[strings.ToLower(name)] = struct{}{}
		if !varKindAllowed(kind, allowedKinds) {
			return
		}
		lbl := fmt.Sprintf("%s (%s)", name, botOptionLabel(botVarKindOptions, kind))
		opts = append(opts, lbl)
		varOptionToKey[lbl] = name
		varKeyToKind[name] = kind
		keyToOpt[strings.ToLower(name)] = lbl
	}

	switch scopeKey {
	case "action":
		if curAction != nil {
			for _, av := range curAction.Variables {
				avCopy := av
				avCopy.Scope = "action"
				effKind, _ := effectiveDeclaredVarKind(avCopy, nil)
				addVar(av.Name, effKind)
			}
		}
	case "session":
		for _, dv := range cfg.Variables {
			if strings.EqualFold(dv.Scope, "session") {
				effKind, _ := effectiveDeclaredVarKind(dv, nil)
				addVar(dv.Name, effKind)
			}
		}
	default:
		for _, dv := range cfg.Variables {
			if !strings.EqualFold(dv.Scope, "session") {
				effKind, _ := effectiveDeclaredVarKind(dv, nil)
				addVar(dv.Name, effKind)
			}
		}
	}

	sortStringsNaturalFold(opts)
	cleanPref := strings.TrimSpace(preferredKey)
	if cleanPref != "" {
		_, inScope := allDeclared[strings.ToLower(cleanPref)]
		if _, exists := keyToOpt[strings.ToLower(cleanPref)]; !exists && !inScope {
			legacyLbl := cleanPref + " (Undeclared)"
			opts = append(opts, legacyLbl)
			varOptionToKey[legacyLbl] = cleanPref
			keyToOpt[strings.ToLower(cleanPref)] = legacyLbl
		}
	}

	*syncing = true
	varKeySelect.Options = opts
	if len(opts) == 0 {
		varKeySelect.ClearSelected()
		varKeySelect.Disable()
		varKeyHintLbl.SetText(emptyBotVarHint(scopeKey, allowedKinds))
		varKeyHintLbl.Show()
	} else {
		varKeySelect.Enable()
		if lbl, ok := keyToOpt[strings.ToLower(cleanPref)]; ok {
			varKeySelect.SetSelected(lbl)
		} else {
			varKeySelect.SetSelected(opts[0])
		}
		varKeyHintLbl.Hide()
	}
	varKeySelect.Refresh()
	*syncing = false

	if selKey, ok := varOptionToKey[varKeySelect.Selected]; ok {
		if kind, hasKind := varKeyToKind[selKey]; hasKind && kind != "" && varKindSelect != nil {
			varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, kind))
		}
	}
	return varOptionToKey, varKeyToKind
}

type botSetVarEditor struct {
	win       fyne.Window
	cfg       config.BotAutomationConfig
	curAction *config.BotActionDef
	botVars   []TemplateVar
	onStatus  func(string)

	syncing        bool
	varOptionToKey map[string]string
	varKeyToKind   map[string]string

	scopeSelect        *widget.Select
	userKeyEntry       *widget.Entry
	argKeyEntry        *widget.SelectEntry
	varKeySelect       *widget.Select
	varKeyHintLbl      *widget.Label
	varKeyBox          *fyne.Container
	varKindSelect      *widget.Select
	modeSelect         *widget.Select
	valEntry           *widget.Entry
	defaultValEntry    *widget.Entry
	valRevealed        bool
	defRevealed        bool
	valToggleBtn       *widget.Button
	defToggleBtn       *widget.Button
	regexPatternEntry  *widget.Entry
	regexOutputEntry   *widget.Entry
	caseInsensitiveChk *widget.Check
	regexHintLbl       *widget.Label
	root               *fyne.Container
}

func newBotSetVarEditor(
	win fyne.Window,
	cfg config.BotAutomationConfig,
	curAction *config.BotActionDef,
	cur config.BotSubActionDef,
	botVars []TemplateVar,
	onStatus func(string),
) *botSetVarEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	ed := &botSetVarEditor{
		win:       win,
		cfg:       cfg,
		curAction: curAction,
		botVars:   botVars,
		onStatus:  onStatus,
	}

	initScope := canonicalBotVarScope(cur.Scope)
	ed.scopeSelect = widget.NewSelect(botOptionLabels(botVarScopeOptions), nil)
	ed.scopeSelect.SetSelected(botOptionLabel(botVarScopeOptions, initScope))

	ed.varKindSelect = widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	ed.varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, cur.VarKind))

	ed.userKeyEntry = widget.NewEntry()
	ed.userKeyEntry.SetPlaceHolder("Per-user variable name")
	ed.userKeyEntry.SetText(cur.Key)

	ed.argKeyEntry = widget.NewSelectEntry([]string{"arg0", "arg1", "arg2", "targetUser", "rawInput"})
	ed.argKeyEntry.SetPlaceHolder("Argument name (e.g. arg0, targetUser)")
	ed.argKeyEntry.SetText(cur.Key)

	ed.varKeyHintLbl = widget.NewLabel("")
	ed.varKeyHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.varKeyHintLbl.Wrapping = fyne.TextWrapWord

	ed.modeSelect = widget.NewSelect(botOptionLabels(botSetVarModeOptions), nil)
	initMode := strings.ToLower(strings.TrimSpace(cur.ValueMode))
	if initMode == "" && strings.TrimSpace(cur.Key) != "" {
		initMode = "direct"
	}

	ed.varKeySelect = widget.NewSelect(nil, func(sel string) {
		if ed.syncing {
			return
		}
		if k, ok := ed.varOptionToKey[sel]; ok {
			if kind, hasKind := ed.varKeyToKind[k]; hasKind && kind != "" {
				ed.syncing = true
				ed.varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, kind))
				ed.syncing = false
			}
		}
		curScope := botOptionKey(botVarScopeOptions, ed.scopeSelect.Selected)
		curMode := botOptionKey(botSetVarModeOptions, ed.modeSelect.Selected)
		ed.valRevealed = false
		ed.defRevealed = false
		ed.syncModesForKind(ed.selectedVarKind(curScope), curMode)
		ed.rebuild()
	})
	ed.varKindSelect.OnChanged = func(_ string) {
		if ed.syncing {
			return
		}
		curScope := botOptionKey(botVarScopeOptions, ed.scopeSelect.Selected)
		curMode := botOptionKey(botSetVarModeOptions, ed.modeSelect.Selected)
		ed.syncModesForKind(ed.selectedVarKind(curScope), curMode)
		ed.rebuild()
	}
	ed.varKeyBox = container.NewVBox(ed.varKeySelect, ed.varKeyHintLbl)

	ed.valEntry = widget.NewEntry()
	ed.valEntry.SetPlaceHolder("Value or %token% (e.g. %arg0%)")
	ed.valEntry.SetText(cur.Value)
	ed.valToggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		ed.valRevealed = !ed.valRevealed
		if ed.valRevealed {
			ed.valToggleBtn.SetIcon(theme.VisibilityOffIcon())
		} else {
			ed.valToggleBtn.SetIcon(theme.VisibilityIcon())
		}
		ed.valEntry.Password = !ed.valRevealed
		ed.valEntry.Refresh()
	})
	ed.valToggleBtn.Importance = widget.LowImportance

	ed.defaultValEntry = widget.NewEntry()
	ed.defaultValEntry.SetPlaceHolder("Optional fallback when value is empty")
	ed.defaultValEntry.SetText(cur.DefaultValue)
	ed.defToggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		ed.defRevealed = !ed.defRevealed
		if ed.defRevealed {
			ed.defToggleBtn.SetIcon(theme.VisibilityOffIcon())
		} else {
			ed.defToggleBtn.SetIcon(theme.VisibilityIcon())
		}
		ed.defaultValEntry.Password = !ed.defRevealed
		ed.defaultValEntry.Refresh()
	})
	ed.defToggleBtn.Importance = widget.LowImportance

	ed.regexPatternEntry = widget.NewEntry()
	ed.regexPatternEntry.SetPlaceHolder("e.g. ^@?([A-Za-z0-9_]+)$")
	ed.regexPatternEntry.SetText(cur.RegexPattern)

	ed.regexOutputEntry = widget.NewEntry()
	ed.regexOutputEntry.SetPlaceHolder("e.g. $1, ${name}, or GZClayground (blank = $1/$0)")
	ed.regexOutputEntry.SetText(cur.RegexOutput)

	ed.caseInsensitiveChk = widget.NewCheck("Case Insensitive (ignore uppercase/lowercase)", nil)
	ed.caseInsensitiveChk.SetChecked(cur.IsCaseInsensitive())

	ed.regexHintLbl = widget.NewLabel("Regex Extract leaves the variable unchanged if no match is found; use $1/${name} for captures or a literal value to normalize.")
	ed.regexHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.regexHintLbl.Wrapping = fyne.TextWrapWord

	ed.root = container.NewVBox()
	ed.syncScopeKey(initScope, cur.Key, initMode)
	ed.rebuild()

	ed.scopeSelect.OnChanged = func(sel string) {
		if ed.syncing {
			return
		}
		nextScope := botOptionKey(botVarScopeOptions, sel)
		pref := strings.TrimSpace(cur.Key)
		switch {
		case nextScope == "arg" && strings.TrimSpace(ed.argKeyEntry.Text) != "":
			pref = strings.TrimSpace(ed.argKeyEntry.Text)
		case nextScope == "user_persistent" && strings.TrimSpace(ed.userKeyEntry.Text) != "":
			pref = strings.TrimSpace(ed.userKeyEntry.Text)
		default:
			if k, ok := ed.varOptionToKey[ed.varKeySelect.Selected]; ok {
				pref = k
			}
		}
		curMode := botOptionKey(botSetVarModeOptions, ed.modeSelect.Selected)
		ed.valRevealed = false
		ed.defRevealed = false
		ed.syncScopeKey(nextScope, pref, curMode)
		ed.rebuild()
	}
	ed.modeSelect.OnChanged = func(_ string) {
		if ed.syncing {
			return
		}
		ed.rebuild()
	}

	return ed
}

func setVarModesForKind(kind string) []botOption {
	pick := func(keys ...string) []botOption {
		out := make([]botOption, 0, len(keys))
		for _, k := range keys {
			for _, opt := range botSetVarModeOptions {
				if opt.Key == k {
					out = append(out, opt)
					break
				}
			}
		}
		return out
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "list":
		return pick("list_add_unique", "list_append", "list_remove", "list_clear", "direct")
	case "int", "float", "bool":
		return pick("direct")
	default:
		return pick("direct", "regex_extract", "regex_replace")
	}
}

func (e *botSetVarEditor) isDeclaredVarSelected(scope string) bool {
	if scope == "arg" || scope == "user_persistent" {
		return false
	}
	selKey := strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
	if selKey == "" {
		return true
	}
	_, declared := e.varKeyToKind[selKey]
	return declared
}

func (e *botSetVarEditor) selectedVarKind(scope string) string {
	switch scope {
	case "arg":
		return "string"
	case "user_persistent":
		k := botOptionKey(botVarKindOptions, e.varKindSelect.Selected)
		if k == "" {
			return "string"
		}
		return k
	default:
		if selKey, ok := e.varOptionToKey[e.varKeySelect.Selected]; ok {
			if kind, declared := e.varKeyToKind[selKey]; declared && strings.TrimSpace(kind) != "" {
				return strings.ToLower(strings.TrimSpace(kind))
			}
		}
		k := botOptionKey(botVarKindOptions, e.varKindSelect.Selected)
		if k == "" {
			return "string"
		}
		return k
	}
}

func (e *botSetVarEditor) syncModesForKind(kind, preferredMode string) {
	allowed := setVarModesForKind(kind)
	if len(allowed) == 0 {
		allowed = setVarModesForKind("string")
	}
	chosen := allowed[0].Key
	cleanPref := strings.ToLower(strings.TrimSpace(preferredMode))
	for _, opt := range allowed {
		if strings.EqualFold(opt.Key, cleanPref) {
			chosen = opt.Key
			break
		}
	}
	e.syncing = true
	e.modeSelect.Options = botOptionLabels(allowed)
	e.modeSelect.SetSelected(botOptionLabel(allowed, chosen))
	e.modeSelect.Refresh()
	e.syncing = false
}

func (e *botSetVarEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botSetVarEditor) syncScopeKey(scopeKey, preferredKey, preferredMode string) {
	switch scopeKey {
	case "arg":
		if strings.TrimSpace(e.argKeyEntry.Text) == "" && strings.TrimSpace(preferredKey) != "" {
			e.argKeyEntry.SetText(strings.TrimSpace(preferredKey))
		}
		e.syncing = true
		e.varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, "string"))
		e.varKindSelect.Disable()
		e.syncing = false
		e.syncModesForKind("string", preferredMode)
		e.varKeyBox.Objects = []fyne.CanvasObject{e.argKeyEntry}
		e.varKeyBox.Refresh()
	case "user_persistent":
		e.varKindSelect.Enable()
		e.syncModesForKind(e.selectedVarKind(scopeKey), preferredMode)
		e.varKeyBox.Objects = []fyne.CanvasObject{e.userKeyEntry}
		e.varKeyBox.Refresh()
	default:
		e.varOptionToKey, e.varKeyToKind = populateBotVarKeyChoices(e.cfg, e.curAction, scopeKey, preferredKey, nil, e.varKeySelect, e.varKeyHintLbl, e.varKindSelect, &e.syncing)
		if e.isDeclaredVarSelected(scopeKey) {
			e.varKindSelect.Disable()
		} else {
			e.varKindSelect.Enable()
		}
		e.syncModesForKind(e.selectedVarKind(scopeKey), preferredMode)
		e.varKeyBox.Objects = []fyne.CanvasObject{e.varKeySelect, e.varKeyHintLbl}
		e.varKeyBox.Refresh()
	}
}

func isBotSubActionVarSensitive(b config.BotAutomationConfig, selectedActionID string, sa config.BotSubActionDef) bool {
	if !strings.EqualFold(strings.TrimSpace(sa.Kind), "set_var") && !strings.EqualFold(strings.TrimSpace(sa.Kind), "inc_var") {
		return false
	}
	scope := canonicalBotVarScope(sa.Scope)
	key := strings.TrimSpace(sa.Key)
	if key == "" {
		return false
	}
	switch scope {
	case "action":
		for _, a := range b.Actions {
			if selectedActionID != "" && a.ID == selectedActionID {
				return a.IsActionVariableSensitive(key)
			}
		}
		if sa.ID != "" {
			for _, a := range b.Actions {
				if subActionsContainID(a.SubActions, sa.ID) && a.IsActionVariableSensitive(key) {
					return true
				}
			}
		}
		return false
	case "global_persistent", "session":
		return b.IsVariableSensitive(scope, key)
	default:
		return false
	}
}

func subActionsContainID(steps []config.BotSubActionDef, id string) bool {
	for _, s := range steps {
		if s.ID == id {
			return true
		}
		if subActionsContainID(s.ThenSubActions, id) ||
			subActionsContainID(s.ElseSubActions, id) ||
			subActionsContainID(s.SubActions, id) {
			return true
		}
	}
	return false
}

func (e *botSetVarEditor) isSelectedVarSensitive(scope string) bool {
	switch scope {
	case "arg", "user_persistent":
		return false
	case "action":
		if e.curAction == nil {
			return false
		}
		selKey := strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
		return e.curAction.IsActionVariableSensitive(selKey)
	default:
		selKey := strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
		return e.cfg.IsVariableSensitive(scope, selKey)
	}
}

func (e *botSetVarEditor) syncSensitiveMasking(sensitive bool) {
	if !sensitive {
		e.valEntry.Password = false
		e.defaultValEntry.Password = false
		e.valEntry.Refresh()
		e.defaultValEntry.Refresh()
		return
	}
	e.valEntry.Password = !e.valRevealed
	if e.valRevealed {
		e.valToggleBtn.SetIcon(theme.VisibilityOffIcon())
	} else {
		e.valToggleBtn.SetIcon(theme.VisibilityIcon())
	}
	e.defaultValEntry.Password = !e.defRevealed
	if e.defRevealed {
		e.defToggleBtn.SetIcon(theme.VisibilityOffIcon())
	} else {
		e.defToggleBtn.SetIcon(theme.VisibilityIcon())
	}
	e.valEntry.Refresh()
	e.defaultValEntry.Refresh()
}

func (e *botSetVarEditor) rebuild() {
	scope := botOptionKey(botVarScopeOptions, e.scopeSelect.Selected)
	kind := e.selectedVarKind(scope)
	allowedModes := setVarModesForKind(kind)
	mode := botOptionKey(allowedModes, e.modeSelect.Selected)
	sensitive := e.isSelectedVarSensitive(scope)
	e.syncSensitiveMasking(sensitive)
	wrapSensitive := func(field fyne.CanvasObject, btn *widget.Button) fyne.CanvasObject {
		if !sensitive {
			return field
		}
		return container.NewBorder(nil, nil, nil, newPaddingBox(4, 0, 0, 0, btn), field)
	}
	keyLabel := "Variable"
	if scope == "arg" {
		keyLabel = "Argument"
	}

	items := []*widget.FormItem{
		widget.NewFormItem("Scope", e.scopeSelect),
		widget.NewFormItem(keyLabel, e.varKeyBox),
	}
	if scope == "user_persistent" || (scope != "arg" && !e.isDeclaredVarSelected(scope)) {
		items = append(items, widget.NewFormItem("Type", e.varKindSelect))
	}
	if len(allowedModes) > 1 {
		items = append(items, widget.NewFormItem("Value Mode", e.modeSelect))
	}

	switch mode {
	case "regex_extract", "regex_replace":
		items = append(items,
			widget.NewFormItem("Source Value", withBotVarHelpVars(e.win, "Source Value", e.valEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("Regex Pattern", e.regexPatternEntry),
			widget.NewFormItem("Output Template", withBotVarHelpVars(e.win, "Regex Output", e.regexOutputEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("Matching", e.caseInsensitiveChk),
			widget.NewFormItem("", e.regexHintLbl),
		)
	case "list_add_unique", "list_append", "list_remove":
		e.valEntry.SetPlaceHolder("Item to add or remove (e.g. %user% or %arg0%)")
		items = append(items,
			widget.NewFormItem("Item Value", withBotVarHelpVars(e.win, "List Item Value", e.valEntry, e.botVars, e.onStatus)),
		)
		if mode == "list_add_unique" || mode == "list_remove" {
			items = append(items, widget.NewFormItem("Matching", e.caseInsensitiveChk))
		}
		listHint := "Adds the item only if it is not already in the list (atomic across concurrent runs)."
		switch mode {
		case "list_append":
			listHint = "Appends the item to the end of the list even if duplicates exist."
		case "list_remove":
			listHint = "Removes all matching items from the list."
		}
		hintLbl := widget.NewLabel(listHint)
		hintLbl.TextStyle = fyne.TextStyle{Italic: true}
		hintLbl.Wrapping = fyne.TextWrapWord
		items = append(items, widget.NewFormItem("", hintLbl))
	case "list_clear":
		clearHint := widget.NewLabel("Removes all items from the list (resets to []).")
		clearHint.TextStyle = fyne.TextStyle{Italic: true}
		clearHint.Wrapping = fyne.TextWrapWord
		items = append(items, widget.NewFormItem("", clearHint))
	default:
		if kind == "list" {
			e.valEntry.SetPlaceHolder("Comma-separated items (e.g. Alice, Bob) or %token%")
		} else {
			e.valEntry.SetPlaceHolder("Value or %token% (e.g. %arg0%)")
		}
		items = append(items,
			widget.NewFormItem("Value", wrapSensitive(withBotVarHelpVars(e.win, "Variable Value", e.valEntry, e.botVars, e.onStatus), e.valToggleBtn)),
			widget.NewFormItem("Default Value", wrapSensitive(withBotVarHelpVars(e.win, "Default Value", e.defaultValEntry, e.botVars, e.onStatus), e.defToggleBtn)),
		)
	}

	e.root.Objects = []fyne.CanvasObject{widget.NewForm(items...)}
	e.root.Refresh()
}

func (e *botSetVarEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.Scope = botOptionKey(botVarScopeOptions, e.scopeSelect.Selected)
	switch dst.Scope {
	case "arg":
		dst.Key = strings.TrimSpace(e.argKeyEntry.Text)
	case "user_persistent":
		dst.Key = strings.TrimSpace(e.userKeyEntry.Text)
	default:
		dst.Key = strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
	}
	dst.VarKind = e.selectedVarKind(dst.Scope)
	mode := botOptionKey(setVarModesForKind(dst.VarKind), e.modeSelect.Selected)
	switch mode {
	case "regex_extract", "regex_replace":
		dst.Value = e.valEntry.Text
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = strings.TrimSpace(e.regexPatternEntry.Text)
		dst.RegexOutput = e.regexOutputEntry.Text
		ci := e.caseInsensitiveChk.Checked
		dst.CaseInsensitive = &ci
	case "list_add_unique", "list_remove":
		dst.Value = e.valEntry.Text
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		ci := e.caseInsensitiveChk.Checked
		dst.CaseInsensitive = &ci
	case "list_append":
		dst.Value = e.valEntry.Text
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		dst.CaseInsensitive = nil
	case "list_clear":
		dst.Value = ""
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		dst.CaseInsensitive = nil
	default:
		dst.Value = e.valEntry.Text
		dst.DefaultValue = e.defaultValEntry.Text
		dst.ValueMode = ""
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		dst.CaseInsensitive = nil
	}
}

func formatBotVarCardValue(kind, raw string) string {
	if !strings.EqualFold(strings.TrimSpace(kind), "list") {
		return fmt.Sprintf("%q", raw)
	}
	items := config.ParseBotList(raw)
	if len(items) == 0 {
		return "0 items"
	}
	preview := items
	suffix := ""
	if len(items) > 3 {
		preview = items[:3]
		suffix = ", …"
	}
	return fmt.Sprintf("%d items: %s%s", len(items), strings.Join(preview, ", "), suffix)
}

func declaredListTokens(botCfg config.BotAutomationConfig, action *config.BotActionDef) []string {
	var globalTokens, sessionTokens, actionTokens []string
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		kind, _ := effectiveDeclaredVarKind(dv, nil)
		if kind != "list" {
			continue
		}
		if strings.EqualFold(dv.Scope, "session") {
			sessionTokens = append(sessionTokens, fmt.Sprintf("%%session.%s%%", name))
		} else {
			globalTokens = append(globalTokens, fmt.Sprintf("%%global.%s%%", name))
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
			actionTokens = append(actionTokens, fmt.Sprintf("%%action.%s%%", name))
		}
	}
	out := make([]string, 0, len(globalTokens)+len(sessionTokens)+len(actionTokens))
	out = append(out, globalTokens...)
	out = append(out, sessionTokens...)
	out = append(out, actionTokens...)
	return out
}

func filterBotListHelpVars(cfg config.BotAutomationConfig, action *config.BotActionDef, provided []TemplateVar) []TemplateVar {
	allowed := make(map[string]struct{})
	for _, tok := range declaredListTokens(cfg, action) {
		allowed[strings.ToLower(tok)] = struct{}{}
	}
	allowed["%rawinput%"] = struct{}{}
	allowed["%httpresponse%"] = struct{}{}

	var filtered []TemplateVar
	seen := make(map[string]struct{})
	for _, tv := range provided {
		key := strings.ToLower(strings.TrimSpace(tv.Var))
		if strings.Contains(key, "<list>") {
			continue
		}
		_, isAllowed := allowed[key]
		isListDesc := strings.Contains(strings.ToLower(tv.Desc), "(list)")
		if isAllowed || isListDesc {
			if _, dup := seen[key]; !dup {
				filtered = append(filtered, tv)
				seen[key] = struct{}{}
			}
		}
	}
	if len(filtered) == 0 {
		return BotListTemplateVars(cfg, action, nil)
	}
	for _, fallback := range []TemplateVar{
		{Var: "%rawInput%", Desc: "Comma-separated arguments typed after a !command"},
		{Var: "%httpResponse%", Desc: "JSON array or comma/newline-separated HTTP response body"},
	} {
		key := strings.ToLower(fallback.Var)
		if _, dup := seen[key]; !dup {
			filtered = append(filtered, fallback)
			seen[key] = struct{}{}
		}
	}
	return filtered
}

type botForEachEditor struct {
	targetMap    map[string]string
	listHelpVars []TemplateVar

	modeSelect       *widget.Select
	listSourceEntry  *widget.Entry
	listSourceSelect *widget.SelectEntry
	listHintLbl      *widget.Label
	targetActSelect  *widget.Select
	targetActRow     *fyne.Container
	itemVarEntry     *widget.SelectEntry
	delayEntry       *widget.Entry
	stopOnBreakChk   *widget.Check
	stopOnBreakRow   *fyne.Container
	hintLbl          *widget.Label
	root             *fyne.Container
}

func newBotForEachEditor(
	win fyne.Window,
	cfg config.BotAutomationConfig,
	curAction *config.BotActionDef,
	cur config.BotSubActionDef,
	targetActLabels []string,
	targetMap, targetRevMap map[string]string,
	botVars []TemplateVar,
	onStatus func(string),
) *botForEachEditor {
	listVars := filterBotListHelpVars(cfg, curAction, botVars)
	ed := &botForEachEditor{
		targetMap:    targetMap,
		listHelpVars: listVars,
	}

	var listTokens []string
	seenTok := make(map[string]struct{})
	for _, tok := range declaredListTokens(cfg, curAction) {
		k := strings.ToLower(strings.TrimSpace(tok))
		if _, dup := seenTok[k]; !dup {
			listTokens = append(listTokens, tok)
			seenTok[k] = struct{}{}
		}
	}
	for _, tv := range listVars {
		if !strings.Contains(strings.ToLower(tv.Desc), "(list)") {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(tv.Var))
		if _, dup := seenTok[k]; !dup {
			listTokens = append(listTokens, tv.Var)
			seenTok[k] = struct{}{}
		}
	}

	sortStringsNaturalFold(listTokens)
	ed.listHintLbl = widget.NewLabel("")
	ed.listHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.listHintLbl.Wrapping = fyne.TextWrapWord

	var listSourceRow fyne.CanvasObject
	if len(listTokens) > 0 {
		ed.listSourceSelect = widget.NewSelectEntry(listTokens)
		ed.listSourceEntry = &ed.listSourceSelect.Entry
		ed.listSourceSelect.SetPlaceHolder("e.g. %session.shouted_out%")
		ed.listSourceSelect.SetText(cur.ListSource)
		ed.listHintLbl.SetText(fmt.Sprintf("Pick from %d declared List / Array variable(s), or type a %%token%% / comma-separated list.", len(listTokens)))
		listSourceRow = withBotVarHelpSelectVars(win, "List Source", ed.listSourceSelect, listVars, onStatus)
	} else {
		ed.listSourceEntry = widget.NewEntry()
		ed.listSourceEntry.SetPlaceHolder("e.g. %session.shouted_out%")
		ed.listSourceEntry.SetText(cur.ListSource)
		ed.listHintLbl.SetText("No List / Array variables declared yet — declare one in Bot → Queues & Variables, or type a %token% / comma-separated list.")
		listSourceRow = withBotVarHelpVars(win, "List Source", ed.listSourceEntry, listVars, onStatus)
	}

	ed.targetActSelect = widget.NewSelect(targetActLabels, nil)
	if lbl, ok := targetRevMap[cur.TargetActionID]; ok {
		ed.targetActSelect.SetSelected(lbl)
	} else if len(targetActLabels) > 0 {
		ed.targetActSelect.SetSelected(targetActLabels[0])
	}
	targetActTrigger := newSearchableSelectTrigger(ed.targetActSelect, "Select target action...", func() {
		openSearchablePickerDialog(
			win,
			"Pick Target Action",
			"Search Bot actions...",
			botActionLabelsToPickerItems(targetActLabels, targetMap),
			targetMap[ed.targetActSelect.Selected],
			func(it botPickerItem) {
				ed.targetActSelect.SetSelected(it.Label)
			},
		)
	})

	ed.itemVarEntry = widget.NewSelectEntry([]string{"arg0", "item", "targetUser"})
	ed.itemVarEntry.SetPlaceHolder("item")
	itemVar := strings.TrimSpace(cur.ItemVar)
	if itemVar == "" {
		itemVar = "item"
	}
	ed.itemVarEntry.SetText(itemVar)

	ed.delayEntry = widget.NewEntry()
	ed.delayEntry.SetPlaceHolder("0")
	ed.delayEntry.SetText(strconv.Itoa(max(0, cur.DelayMs)))

	ed.stopOnBreakChk = widget.NewCheck("Stop loop if target action stops (Break / Error)", nil)
	ed.stopOnBreakChk.SetChecked(cur.StopOnBreak)

	ed.hintLbl = widget.NewLabel("")
	ed.hintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.hintLbl.Wrapping = fyne.TextWrapWord

	initMode := "inline"
	if strings.TrimSpace(cur.ID) != "" {
		tmp := cur
		tmp.Kind = "foreach"
		if !tmp.IsInlineLoop() {
			initMode = "action"
		}
	}

	ed.targetActRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Target Action", targetActTrigger)))
	ed.stopOnBreakRow = container.NewVBox(widget.NewForm(widget.NewFormItem("On Break / Error", ed.stopOnBreakChk)))

	syncMode := func(selected string) {
		modeKey := botOptionKey(botLoopExecModeOptions, selected)
		if modeKey == "action" {
			ed.targetActRow.Show()
			ed.stopOnBreakRow.Show()
		} else {
			ed.targetActRow.Hide()
			ed.stopOnBreakRow.Hide()
		}
		if arg := strings.TrimSpace(ed.itemVarEntry.Text); config.IsReservedBotLoopArgName(arg) {
			ed.hintLbl.SetText(fmt.Sprintf("Warning: %q collides with a reserved loop counter (loopIndex, loopIteration, loopCount) and cannot be used as the Item Argument.", arg))
			return
		}
		if modeKey == "action" {
			ed.hintLbl.SetText("Runs the target action once per list item in order. Each iteration sets the chosen argument (e.g. %item% or %arg0%) plus %loopIndex% (0-based) and %loopCount%. Unchecked Break/Error skips only the current item; capped at 250 items.")
		} else {
			ed.hintLbl.SetText("Executes nested inline steps once per list item in order (add steps inside the For Each block after saving). Each iteration sets the chosen argument (e.g. %item%) plus %loopIndex% (0-based), %loopIteration% (1-based), and %loopCount%. Use Break Loop or Continue Loop inside; capped at 250 items.")
		}
	}

	ed.itemVarEntry.OnChanged = func(_ string) {
		if ed.modeSelect != nil {
			syncMode(ed.modeSelect.Selected)
		}
	}

	ed.modeSelect = widget.NewSelect(botOptionLabels(botLoopExecModeOptions), syncMode)
	ed.modeSelect.SetSelected(botOptionLabel(botLoopExecModeOptions, initMode))
	syncMode(ed.modeSelect.Selected)

	topForm := widget.NewForm(
		widget.NewFormItem("Execution Mode", ed.modeSelect),
		widget.NewFormItem("List Source", listSourceRow),
		widget.NewFormItem("", ed.listHintLbl),
	)
	bottomForm := widget.NewForm(
		widget.NewFormItem("Item Argument", ed.itemVarEntry),
		widget.NewFormItem("Delay Between Items (ms)", ed.delayEntry),
	)
	ed.root = container.NewVBox(topForm, ed.targetActRow, bottomForm, ed.stopOnBreakRow, ed.hintLbl)
	return ed
}

func (e *botForEachEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botForEachEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	modeKey := botOptionKey(botLoopExecModeOptions, e.modeSelect.Selected)
	if modeKey != "action" {
		modeKey = "inline"
	}
	dst.Mode = modeKey
	dst.ListSource = strings.TrimSpace(e.listSourceEntry.Text)
	if modeKey == "action" {
		dst.TargetActionID = e.targetMap[e.targetActSelect.Selected]
		dst.StopOnBreak = e.stopOnBreakChk.Checked
	} else {
		dst.TargetActionID = ""
		dst.StopOnBreak = false
	}
	itemVar := strings.TrimSpace(e.itemVarEntry.Text)
	if itemVar == "" {
		itemVar = "item"
	}
	dst.ItemVar = itemVar
	delayMs, _ := strconv.Atoi(strings.TrimSpace(e.delayEntry.Text))
	dst.DelayMs = max(0, delayMs)
}

type botRepeatEditor struct {
	targetMap       map[string]string
	modeSelect      *widget.Select
	countEntry      *widget.Entry
	targetActSelect *widget.Select
	targetActRow    *fyne.Container
	delayEntry      *widget.Entry
	stopOnBreakChk  *widget.Check
	stopOnBreakRow  *fyne.Container
	hintLbl         *widget.Label
	root            *fyne.Container
}

func newBotRepeatEditor(
	win fyne.Window,
	cur config.BotSubActionDef,
	targetActLabels []string,
	targetMap, targetRevMap map[string]string,
	numericVars []TemplateVar,
	onStatus func(string),
) *botRepeatEditor {
	ed := &botRepeatEditor{
		targetMap: targetMap,
	}
	ed.countEntry = widget.NewEntry()
	ed.countEntry.SetPlaceHolder("3 or %var%")
	countText := strings.TrimSpace(cur.RepeatCount)
	if countText == "" && strings.TrimSpace(cur.ID) == "" {
		countText = "3"
	}
	ed.countEntry.SetText(countText)
	countRow := withBotVarHelpVars(win, "Repeat Count", ed.countEntry, numericVars, onStatus)

	ed.targetActSelect = widget.NewSelect(targetActLabels, nil)
	if lbl, ok := targetRevMap[cur.TargetActionID]; ok {
		ed.targetActSelect.SetSelected(lbl)
	} else if len(targetActLabels) > 0 {
		ed.targetActSelect.SetSelected(targetActLabels[0])
	}
	targetActTrigger := newSearchableSelectTrigger(ed.targetActSelect, "Select target action...", func() {
		openSearchablePickerDialog(
			win,
			"Pick Target Action",
			"Search Bot actions...",
			botActionLabelsToPickerItems(targetActLabels, targetMap),
			targetMap[ed.targetActSelect.Selected],
			func(it botPickerItem) {
				ed.targetActSelect.SetSelected(it.Label)
			},
		)
	})

	ed.delayEntry = widget.NewEntry()
	ed.delayEntry.SetPlaceHolder("0")
	ed.delayEntry.SetText(strconv.Itoa(max(0, cur.DelayMs)))

	ed.stopOnBreakChk = widget.NewCheck("Stop loop if target action stops (Break / Error)", nil)
	ed.stopOnBreakChk.SetChecked(cur.StopOnBreak)

	ed.hintLbl = widget.NewLabel("")
	ed.hintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.hintLbl.Wrapping = fyne.TextWrapWord

	initMode := "inline"
	if strings.TrimSpace(cur.ID) != "" {
		tmp := cur
		tmp.Kind = "repeat"
		if !tmp.IsInlineLoop() {
			initMode = "action"
		}
	}

	ed.targetActRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Target Action", targetActTrigger)))
	ed.stopOnBreakRow = container.NewVBox(widget.NewForm(widget.NewFormItem("On Break / Error", ed.stopOnBreakChk)))

	syncMode := func(selected string) {
		modeKey := botOptionKey(botLoopExecModeOptions, selected)
		if modeKey == "action" {
			ed.targetActRow.Show()
			ed.stopOnBreakRow.Show()
			ed.hintLbl.SetText("Runs the target action N times in order (literal number or %variable%). Each iteration sets %loopIndex% (0-based), %loopIteration% (1-based), and %loopCount%. Unchecked Break/Error skips only the current iteration; capped at 250 runs.")
		} else {
			ed.targetActRow.Hide()
			ed.stopOnBreakRow.Hide()
			ed.hintLbl.SetText("Executes nested inline steps N times in order (add steps inside the Repeat block after saving). Each iteration sets %loopIndex% (0-based), %loopIteration% (1-based), and %loopCount%. Use Break Loop or Continue Loop inside; capped at 250 runs.")
		}
	}

	ed.modeSelect = widget.NewSelect(botOptionLabels(botLoopExecModeOptions), syncMode)
	ed.modeSelect.SetSelected(botOptionLabel(botLoopExecModeOptions, initMode))
	syncMode(ed.modeSelect.Selected)

	topForm := widget.NewForm(
		widget.NewFormItem("Execution Mode", ed.modeSelect),
		widget.NewFormItem("Repeat Count", countRow),
	)
	delayForm := widget.NewForm(
		widget.NewFormItem("Delay Between Runs (ms)", ed.delayEntry),
	)
	ed.root = container.NewVBox(topForm, ed.targetActRow, delayForm, ed.stopOnBreakRow, ed.hintLbl)
	return ed
}

func (e *botRepeatEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botRepeatEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	modeKey := botOptionKey(botLoopExecModeOptions, e.modeSelect.Selected)
	if modeKey != "action" {
		modeKey = "inline"
	}
	dst.Mode = modeKey
	dst.RepeatCount = strings.TrimSpace(e.countEntry.Text)
	if modeKey == "action" {
		dst.TargetActionID = e.targetMap[e.targetActSelect.Selected]
		dst.StopOnBreak = e.stopOnBreakChk.Checked
	} else {
		dst.TargetActionID = ""
		dst.StopOnBreak = false
	}
	delayMs, _ := strconv.Atoi(strings.TrimSpace(e.delayEntry.Text))
	dst.DelayMs = max(0, delayMs)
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
