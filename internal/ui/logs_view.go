package ui

import (
	"context"
	"fmt"
	"image/color"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/bots"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	logsPageSize               = 50
	liveLogChunkSize           = 100
	liveLogScrollThresholdPx   = float32(240)
	maxLiveTailRows            = 150
	searchDebounceDuration     = 200 * time.Millisecond
	liveRenderCoalesceDuration = 40 * time.Millisecond
)

var (
	defaultLiveRenderCoalesce = liveRenderCoalesceDuration
	colorLogViewportBg        = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF} // #FFFFFF
	colorLogViewportMutedText = color.NRGBA{R: 0x47, G: 0x55, B: 0x69, A: 0xFF} // #475569 (readable on white)
)

var logsPageSizeOptions = []string{
	"50 / page",
	"100 / page",
	"250 / page",
	"500 / page",
}

func parseLogsPageSize(label string) int {
	clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(label), "/ page"))
	if n, err := strconv.Atoi(clean); err == nil && n > 0 {
		return n
	}
	return logsPageSize
}

func formatLogsPageSize(n int) string {
	switch n {
	case 50, 100, 250, 500:
		return fmt.Sprintf("%d / page", n)
	default:
		return fmt.Sprintf("%d / page", logsPageSize)
	}
}

const (
	datePresetAllTime = "All Time"
	datePresetToday   = "Today"
	datePresetLast24h = "Last 24 Hours"
	datePresetLast7d  = "Last 7 Days"
	datePresetLast30d = "Last 30 Days"
	datePresetCustom  = "Custom Range"
)

const (
	platformOptionAll   = "All Platforms"
	sessionOptionAll    = "All Sessions"
	sessionOptionLatest = "Latest Session"
	sessionOptionMulti  = "Select Multiple..."
	sessionIDAll        = int64(0)
	sessionIDLatest     = int64(-1)
	sessionIDMulti      = int64(-2)
)

const (
	outcomeLabelAll      = "All Statuses"
	outcomeLabelSpoken   = "Spoken Only"
	outcomeLabelPassed   = "Passed Filters (Spoken + Queue-Dropped)"
	outcomeLabelDroppedQ = "Dropped in Queue (Stale / Panic / Mod / Skip)"
	outcomeLabelFiltered = "Filtered Out (Bot / Read Rules / Blocked)"
	outcomeLabelMod      = "Moderation Actions"
)

const (
	eventTypeAll         = "All Types"
	eventTypeChatOnly    = "Chat Only"
	eventTypeAlertsOnly  = "Alerts Only"
	eventTypeFollows     = "Follows"
	eventTypeSubs        = "Subscriptions"
	eventTypeCheers      = "Cheers / Gifts"
	eventTypeRaids       = "Raids / Hosts"
	eventTypeRedemptions = "Redemptions"
	eventTypeModeration  = "Moderation"
	eventTypeSTT         = "Voice (STT)"
)

// ---------------------------------------------------------------------------
// Immutable UIBus Events for LogsView
// ---------------------------------------------------------------------------

type logsLiveUpdateEvent struct {
	view *LogsView
	ev   eventlog.LiveUpdate
}

func (logsLiveUpdateEvent) uiEvent() {}

// OnDrop schedules a coalesced query reconciliation if a live event is evicted
// by shared-bus discrete overflow so rows, total count, and summary stay accurate.
func (e logsLiveUpdateEvent) OnDrop() {
	if e.view == nil || e.view.bus == nil {
		return
	}
	e.view.bus.Emit(logsOverflowRefreshEvent{view: e.view})
}

type logsOverflowRefreshEvent struct {
	view *LogsView
}

func (logsOverflowRefreshEvent) uiEvent() {}
func (e logsOverflowRefreshEvent) CoalesceKey() string {
	return fmt.Sprintf("logs.overflow.%p", e.view)
}

type logsHeldQueueChangedEvent struct {
	view *LogsView
}

func (logsHeldQueueChangedEvent) uiEvent() {}
func (e logsHeldQueueChangedEvent) CoalesceKey() string {
	return fmt.Sprintf("logs.held.%p", e.view)
}

type logsFlushRenderEvent struct {
	view *LogsView
}

func (logsFlushRenderEvent) uiEvent() {}
func (e logsFlushRenderEvent) CoalesceKey() string {
	return fmt.Sprintf("logs.render.%p", e.view)
}

type logsQueryResultEvent struct {
	view   *LogsView
	seq    uint64
	filter eventlog.QueryFilter
	res    *eventlog.QueryResult
	err    error
}

func (logsQueryResultEvent) uiEvent() {}

type logsLoadMoreResultEvent struct {
	view *LogsView
	seq  uint64
	res  *eventlog.QueryResult
	err  error
}

func (logsLoadMoreResultEvent) uiEvent() {}

type logsMaintenanceResultEvent struct {
	view         *LogsView
	eventCount   int
	sessCount    int
	dbSize       int64
	showCoalesce bool
}

func (logsMaintenanceResultEvent) uiEvent() {}
func (e logsMaintenanceResultEvent) CoalesceKey() string {
	return fmt.Sprintf("logs.maint.%p", e.view)
}

type logsSTTCoalescePreviewEvent struct {
	view    *LogsView
	preview eventlog.STTCompactResult
	err     error
}

func (logsSTTCoalescePreviewEvent) uiEvent() {}

type logsSTTCoalesceDoneEvent struct {
	view *LogsView
	res  eventlog.STTCompactResult
	err  error
}

func (logsSTTCoalesceDoneEvent) uiEvent() {}

type logsChatSendDoneEvent struct {
	view      *LogsView
	target    string
	sentNames []string
	errParts  []string
}

func (logsChatSendDoneEvent) uiEvent() {}

type logsToastHideEvent struct {
	view *LogsView
	seq  uint64
}

func (logsToastHideEvent) uiEvent() {}

type logsModActionDoneEvent struct {
	view         *LogsView
	msgID        string
	statusMsg    string
	toastTitle   string
	toastReason  string
	hideToast    bool
	refreshHeld  bool
	refreshQuery bool
	reenableBtns []*widget.Button
}

func (logsModActionDoneEvent) uiEvent() {}

type logsStyleSavedEvent struct {
	view      *LogsView
	statusMsg string
}

func (logsStyleSavedEvent) uiEvent() {}

type logsStatusEvent struct {
	view *LogsView
	msg  string
}

func (logsStatusEvent) uiEvent() {}

// LogsView provides the Event Logs search UI, interactive date range pickers, live tail, and retention settings.
// All mutable UI state is owned exclusively by the Fyne UI thread via UIBus (zero view mutexes).
type LogsView struct {
	window  fyne.Window
	session *app.Session

	bus            *UIBus
	ownsBus        bool
	tasks          *TaskRunner
	unsubBus       func()
	unsubLiveBatch func()

	closed              bool
	entries             []eventlog.Entry
	totalCount          int
	currentPage         int
	pageSize            int
	liveTail            bool
	zeroChrome          bool
	dashboardMode       bool
	loadingMore         bool
	loadedOlderChunks   bool
	scrolledFromTop     bool
	pendingScrollToLive bool
	activeSpeakingID    string
	hideBots            bool
	showSummary         bool
	showSTT             bool
	fromDate            *time.Time
	toDate              *time.Time
	unsubLive           func()
	unsubHeld           func()
	liveRenderCoalesce  time.Duration
	tabActive           bool
	renderDirty         bool
	queryDirty          bool
	coalescingSTT       bool
	renderCount         uint64
	querySeq            uint64
	initializing        bool

	liveTailCheck    *widget.Check
	hideBotsCheck    *widget.Check
	showSummaryCheck *widget.Check
	showSTTCheck     *widget.Check
	datePresetSel    *widget.Select
	fromDateBtn      *widget.Button
	toDateBtn        *widget.Button
	platformSel      *widget.Select
	eventTypeSel     *widget.Select
	outcomeSel       *widget.Select
	userSearchEntry  *ScrollPassEntry
	textSearchEntry  *ScrollPassEntry

	enableLogCheck         *widget.Check
	logSTTCheck            *widget.Check
	logSTTWhenOfflineCheck *widget.Check
	chatRetSel             *widget.Select
	eventRetSel            *widget.Select
	chatScaleSel           *widget.Select
	chatScaleCustomEntry   *widget.Entry
	chatScaleCustomBox     *fyne.Container
	chatScrollDirSel       *widget.Select
	summaryPosSel          *widget.Select
	animateEmotesCheck     *widget.Check
	showChatInputCheck     *widget.Check
	groupMessagesCheck     *widget.Check
	pruneBtn               *widget.Button
	clearAvatarCacheBtn    *widget.Button
	coalesceSTTBtn         *widget.Button
	coalesceSTTRow         fyne.CanvasObject
	storageStatsRow        *fyne.Container
	statEventsVal          *canvas.Text
	statSessionsVal        *canvas.Text
	statDBSizeVal          *canvas.Text
	addLiveLogBtn          *widget.Button
	disabledBanner         *fyne.Container

	activePreset             *config.LiveLogPreset
	presetChatScale          int
	presetScrollDir          string
	presetSummaryPos         string
	presetShowChatInput      bool
	presetGroupMessages      string
	chatPanelThemeOverride   *container.ThemeOverride
	tableHeaderThemeOverride *container.ThemeOverride
	chatInputBar             *fyne.Container
	chatTargetPicker         *chatTargetPicker
	chatInputEntry           *widget.Entry
	chatSendBtn              *widget.Button
	toastLayer               *fyne.Container
	toastBox                 *fyne.Container
	toastTitleLbl            *widget.Label
	toastReasonLbl           *widget.Label
	toastSeq                 uint64
	toastDuration            time.Duration
	sendChatFn               func(ctx context.Context, platform, channel, text, replyToMsgID string, asAnnouncement bool, sendAs string) error
	connectedChatPlatformsFn func() []string

	selectedSessionID      int64
	selectedSessionIDs     []int64
	latestSessionID        int64
	selectedPlatform       string
	sessionMap             map[string]int64
	sessionSel             *widget.Select
	multiSessionBtn        *widget.Button
	summary                eventlog.QuerySummary
	summaryTotalsLabel     *widget.Label
	summaryTotalsItemsBox  *fyne.Container
	summaryTotalsContainer *fyne.Container
	summaryTopSlot         *fyne.Container
	summaryBottomSlot      *fyne.Container

	heldQueueContainer *fyne.Container
	heldQueueHeaderLbl *widget.Label
	heldQueueToggleBtn *widget.Button
	heldQueueItemsBox  *fyne.Container
	heldQueueKeyed     *KeyedContainer[string, heldQueueRowData]
	heldQueueExpanded  bool
	heldQueueSig       string
	heldPending        map[string]struct{}

	summaryLabel     *widget.Label
	hoverInfoLabel   *hoverCellLabel
	pageSizeSel      *widget.Select
	pageInfoLabel    *widget.Label
	prevPageBtn      *widget.Button
	nextPageBtn      *widget.Button
	filterToggleBtn  *widget.Button
	filterDrawer     *fyne.Container
	filtersExpanded  bool
	listWidget       *VirtualList
	listBg           *canvas.Rectangle
	listScroll       *container.Scroll
	subTabs          *container.AppTabs
	liveLogsCardsBox *fyne.Container
	liveLogsKeyed    *KeyedContainer[string, liveLogCardModel]
	openLiveWindows  map[string]*liveLogWindow

	tooltipLayer  *fyne.Container
	tooltipBubble *fyne.Container
	tooltipText   *canvas.Text
	emoteCache         *EmoteCache
	avatarCache        *AvatarCache
	sessionAvatarCache *AvatarCache

	headerLayout  *logTableLayout
	headerRowCols *fyne.Container

	displayItems      []logDisplayItem
	entryDisplayIdx   map[string]int
	heightCache       map[string]float32
	heightCacheWidth     float32
	heightCacheScale     float32
	heightCacheStyle     uint64
	heightCacheGroup     bool
	pendingPrependAnchor int
	styleSeq          uint64
	showOriginalByID  map[string]bool
	lastExcludedUsers []string

	onStatus               func(msg string)
	onAssignVoice          func(platform, username string)
	onChatScaleChanged     func(pct int)
	onLogLayoutChanged     func()
	onLogStyleChanged      func()
	onAnimateEmotesChanged func(enabled bool)
	onLiveLogsChanged      func()

	logStyleEd *logStyleEditor

	styleCached         bool
	cachedLogStyle      ws.ChatTTSOverlayStyle
	cachedColOpts       logTableColumnOpts
	scrollDirCached     bool
	cachedScrollDir     string
	groupMessagesCached bool
	cachedGroupMessages bool
}

var _ TabController = (*LogsView)(nil)

// NewLogsView constructs a new LogsView bound to the active Session with a standalone UIBus.
func NewLogsView(w fyne.Window, session *app.Session) *LogsView {
	return NewLogsViewWithBus(w, session, nil)
}

// NewLogsViewWithBus constructs a new LogsView bound to a shared window UIBus.
func NewLogsViewWithBus(w fyne.Window, session *app.Session, bus *UIBus) *LogsView {
	ownsBus := false
	if bus == nil {
		bus = NewUIBus()
		ownsBus = true
	}
	v := &LogsView{
		window:            w,
		session:           session,
		bus:               bus,
		ownsBus:           ownsBus,
		tasks:             NewTaskRunner(context.Background(), bus),
		pageSize:          logsPageSize,
		liveTail:          true,
		hideBots:          true,
		showSummary:       true,
		tabActive:         true,
		heldQueueExpanded:  true,
		liveRenderCoalesce: defaultLiveRenderCoalesce,
		entryDisplayIdx:    make(map[string]int),
		heightCache:        make(map[string]float32),
		showOriginalByID:   make(map[string]bool),
		heldPending:        make(map[string]struct{}),
	}
	v.subscribeBus()
	v.initListWidget()
	return v
}

func (v *LogsView) subscribeBus() {
	if v == nil || v.bus == nil {
		return
	}
	if v.unsubBus == nil {
		v.unsubBus = v.bus.SubscribeAll(v.OnEvent)
	}
	if v.unsubLiveBatch == nil {
		v.unsubLiveBatch = SubscribeBatch(v.bus, v.handleLiveUpdateBatch)
	}
}

func (v *LogsView) resetTaskRunner() {
	if v.tasks != nil {
		v.tasks.Close()
	}
	v.tasks = NewTaskRunner(context.Background(), v.bus)
}

// OnShow implements TabController: activates rendering, refreshes if needed, and resumes animated emotes.
func (v *LogsView) OnShow() {
	v.bus.RunUI(func() {
		v.setTabActiveUI(true)
		v.onTabSelectedUI()
	})
}

// OnHide implements TabController: defers live renders and pauses animated emotes.
func (v *LogsView) OnHide() {
	v.bus.RunUI(func() {
		v.setTabActiveUI(false)
	})
}

// Dispose implements TabController: closes subscriptions, tasks, pop-out windows, and recycles widgets.
func (v *LogsView) Dispose() {
	v.Close()
}

// OnEvent handles discrete and coalesced UIBus events on the Fyne UI thread.
func (v *LogsView) OnEvent(ev UIEvent) {
	if v == nil || v.closed {
		return
	}
	switch e := ev.(type) {
	case logsHeldQueueChangedEvent:
		if e.view != v {
			return
		}
		v.renderHeldQueueUI()
	case logsOverflowRefreshEvent:
		if e.view != v {
			return
		}
		v.refreshSessionDropdown()
		if v.subTabs != nil || v.zeroChrome {
			if !v.tabActive {
				v.queryDirty = true
			} else {
				v.refreshQueryUI()
			}
		}
		v.refreshMaintenanceWidgets()
	case logsFlushRenderEvent:
		if e.view != v {
			return
		}
		if v.tabActive && v.renderDirty {
			v.renderEntriesUI()
		}
	case logsQueryResultEvent:
		if e.view != v || e.seq != v.querySeq {
			return
		}
		if e.err != nil {
			log.Printf("LogsView async query failed (platform=%q, session=%d): %v", e.filter.Platform, e.filter.SessionID, e.err)
			return
		}
		res := e.res
		if res == nil {
			res = &eventlog.QueryResult{}
		}
		v.entries = res.Entries
		v.totalCount = res.TotalCount
		v.lastExcludedUsers = slices.Clone(e.filter.ExcludedUsers)
		if !e.filter.SkipSummary {
			v.summary = res.Summary
		}
		v.renderEntriesUI()
	case logsLoadMoreResultEvent:
		if e.view != v {
			return
		}
		v.handleLoadMoreResultUI(e)
	case logsMaintenanceResultEvent:
		if e.view != v {
			return
		}
		v.applyMaintenanceResultUI(e)
	case logsSTTCoalescePreviewEvent:
		if e.view != v {
			return
		}
		v.handleSTTCoalescePreviewUI(e)
	case logsSTTCoalesceDoneEvent:
		if e.view != v {
			return
		}
		v.handleSTTCoalesceDoneUI(e)
	case logsChatSendDoneEvent:
		if e.view != v {
			return
		}
		v.handleChatSendDoneUI(e)
	case logsToastHideEvent:
		if e.view != v || e.seq != v.toastSeq {
			return
		}
		v.hideErrorToastUI()
	case logsModActionDoneEvent:
		if e.view != v {
			return
		}
		v.handleModActionDoneUI(e)
	case logsStyleSavedEvent:
		if e.view != v {
			return
		}
		v.applyLogStyleUI()
		if v.onLogStyleChanged != nil {
			v.onLogStyleChanged()
		}
		if e.statusMsg != "" && v.onStatus != nil {
			v.onStatus(e.statusMsg)
		}
	case logsStatusEvent:
		if e.view != v {
			return
		}
		if v.onStatus != nil {
			v.onStatus(e.msg)
		}
	}
}

func (v *LogsView) effectivePageSize() int {
	if v == nil {
		return logsPageSize
	}
	if v.zeroChrome {
		return liveLogChunkSize
	}
	if v.pageSize <= 0 {
		return logsPageSize
	}
	return v.pageSize
}

// SetTabActive notifies LogsView whether its containing tab is currently visible in the main window.
// While inactive, live-tail UI rebuilds are deferred and animated emotes pause until visible again.
func (v *LogsView) SetTabActive(active bool) {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.setTabActiveUI(active)
	})
}

func (v *LogsView) setTabActiveUI(active bool) {
	wasActive := v.tabActive
	v.tabActive = active
	dirty := v.renderDirty
	queryDirty := v.queryDirty
	if active {
		v.renderDirty = false
		v.queryDirty = false
	} else if v.tasks != nil {
		v.tasks.CancelKey("logs.render")
	}

	if active && !wasActive {
		if queryDirty {
			v.refreshQueryUI()
			return
		}
		if dirty {
			v.renderEntriesUI()
			return
		}
		if v.listWidget != nil {
			v.listWidget.RefreshData()
		}
	}
	if !active && wasActive && v.listWidget != nil {
		v.updateVisibleEmotes()
		v.listWidget.RecycleAll()
		return
	}
	if wasActive != active {
		v.updateVisibleEmotes()
	}
}

// OnTabSelected is invoked when the Logs tab is selected in the main window.
// When Live Tail is already subscribed and active on page 0, SetTabActive(true) renders
// any deferred updates without blocking the UI thread on a redundant SQLite query,
// unless the excluded bot list changed in Settings.
func (v *LogsView) OnTabSelected() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.onTabSelectedUI()
	})
}

func (v *LogsView) onTabSelectedUI() {
	hasSub := v.unsubLive != nil
	isLive := v.liveTail && v.currentPage == 0

	if !hasSub {
		v.refreshSessionDropdown()
		v.subscribeLiveTailUI()
		v.refreshQueryUI()
		return
	}
	if !isLive {
		v.runAsyncQueryUI()
		return
	}
	if v.hideBots && v.session != nil {
		v.invalidateCachedLogConfig()
		curExcl := v.excludedBotUsers(v.session.ConfigSnapshot())
		if !slices.Equal(curExcl, v.lastExcludedUsers) {
			v.runAsyncQueryUI()
		}
	} else {
		v.invalidateCachedLogConfig()
	}
}

func (v *LogsView) excludedBotUsers(cfg *config.Config) []string {
	if v.session != nil && v.session.Bots() != nil {
		return v.session.Bots().ExcludedUserNames(cfg)
	}
	return bots.ExcludedUserNames(cfg)
}

func (v *LogsView) drainPendingLiveRender() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		if v.tasks != nil {
			v.tasks.CancelKey("logs.render")
		}
		if v.tabActive && !v.closed && v.renderDirty {
			v.renderEntriesUI()
		}
	})
}

func (v *LogsView) scheduleLiveRenderUI() {
	v.renderDirty = true
	if v.closed || !v.tabActive {
		return
	}
	delay := v.liveRenderCoalesce
	if delay <= 0 {
		v.renderEntriesUI()
		return
	}
	if v.tasks == nil {
		v.renderEntriesUI()
		return
	}
	v.tasks.RunCoalesced("logs.render", delay, func(_ context.Context) UIEvent {
		return logsFlushRenderEvent{view: v}
	})
}

// SetEmoteCache overrides the EmoteCache used for inline emote rendering (useful in tests).
func (v *LogsView) SetEmoteCache(cache *EmoteCache) {
	v.emoteCache = cache
}

// SetAvatarCache overrides the AvatarCache used for circular user avatars (useful in tests).
func (v *LogsView) SetAvatarCache(cache *AvatarCache) {
	v.avatarCache = cache
}

// SetStatusHandler sets the status bar callback.
func (v *LogsView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
}

// SetOnAssignVoice sets the callback invoked when a viewer voice override is saved from a log row.
func (v *LogsView) SetOnAssignVoice(fn func(platform, username string)) {
	v.onAssignVoice = fn
}

// SetOnChatScaleChanged sets the callback invoked when the default chat panel scale is updated in Settings.
func (v *LogsView) SetOnChatScaleChanged(fn func(pct int)) {
	v.onChatScaleChanged = fn
}

// SetOnLogLayoutChanged sets the callback invoked when the default log scroll direction or summary position is updated.
func (v *LogsView) SetOnLogLayoutChanged(fn func()) {
	v.onLogLayoutChanged = fn
}

// SetOnLogStyleChanged sets the callback invoked when log colorization, badge mode, or avatar settings change.
func (v *LogsView) SetOnLogStyleChanged(fn func()) {
	v.onLogStyleChanged = fn
}

// SetOnAnimateEmotesChanged sets the callback invoked when the Animate Emotes setting is toggled.
func (v *LogsView) SetOnAnimateEmotesChanged(fn func(enabled bool)) {
	v.onAnimateEmotesChanged = fn
}

func (v *LogsView) effectiveEmoteCache() *EmoteCache {
	if v != nil && v.emoteCache != nil {
		return v.emoteCache
	}
	return DefaultEmoteCache()
}

func (v *LogsView) effectiveAvatarCache() *AvatarCache {
	if v != nil && v.avatarCache != nil {
		return v.avatarCache
	}
	if v != nil && v.session != nil && v.session.AvatarStore() != nil {
		if v.sessionAvatarCache == nil || v.sessionAvatarCache.store != v.session.AvatarStore() {
			v.sessionAvatarCache = NewAvatarCacheWithStore(v.session.AvatarStore())
		}
		return v.sessionAvatarCache
	}
	return DefaultAvatarCache()
}

// SetOnLiveLogsChanged sets the callback invoked whenever saved Live Log presets are added, edited, or deleted.
func (v *LogsView) SetOnLiveLogsChanged(fn func()) {
	v.onLiveLogsChanged = fn
}

func (v *LogsView) defaultChatScalePct() int {
	if v.session != nil {
		return NormalizeChatScale(v.session.ChatScale())
	}
	return ChatScaleDefault
}

func (v *LogsView) effectiveChatScalePct() int {
	if v.presetChatScale > 0 {
		return NormalizeChatScale(v.presetChatScale)
	}
	return v.defaultChatScalePct()
}

func (v *LogsView) chatScaleFactor() float32 {
	return float32(v.effectiveChatScalePct()) / 100.0
}

var (
	logScrollDirOptions  = []string{"Scroll Down (Newest at Top)", "Scroll Up (Newest at Bottom)"}
	logSummaryPosOptions = []string{"Top (Default)", "Bottom"}
)

func formatLogScrollDirOption(dir string) string {
	if config.NormalizeLogScrollDirection(dir) == config.ScrollDirectionUp {
		return "Scroll Up (Newest at Bottom)"
	}
	return "Scroll Down (Newest at Top)"
}

func parseLogScrollDirOption(label string) string {
	if strings.Contains(strings.ToLower(label), "up") {
		return config.ScrollDirectionUp
	}
	return config.ScrollDirectionDown
}

func formatLogSummaryPosOption(pos string) string {
	if config.NormalizeLogSummaryPosition(pos) == config.SummaryPositionBottom {
		return "Bottom"
	}
	return "Top (Default)"
}

func parseLogSummaryPosOption(label string) string {
	if strings.EqualFold(strings.TrimSpace(label), "Bottom") {
		return config.SummaryPositionBottom
	}
	return config.SummaryPositionTop
}

func (v *LogsView) defaultLogScrollDirection() string {
	if v == nil || v.session == nil {
		return config.ScrollDirectionDown
	}
	if v.scrollDirCached {
		return v.cachedScrollDir
	}
	dir := config.ScrollDirectionDown
	if cfg := v.session.ConfigSnapshot(); cfg != nil {
		dir = config.NormalizeLogScrollDirection(cfg.Logging.ChatScrollDirection)
	}
	v.cachedScrollDir = dir
	v.scrollDirCached = true
	return dir
}

func (v *LogsView) effectiveScrollDirection() string {
	if v == nil {
		return config.ScrollDirectionDown
	}
	if norm := config.NormalizePresetScrollDirection(v.presetScrollDir); norm != "" {
		return norm
	}
	return v.defaultLogScrollDirection()
}

func (v *LogsView) isScrollUp() bool {
	return v.effectiveScrollDirection() == config.ScrollDirectionUp
}

func (v *LogsView) defaultLogSummaryPosition() string {
	if v != nil && v.session != nil {
		if cfg := v.session.ConfigSnapshot(); cfg != nil {
			return config.NormalizeLogSummaryPosition(cfg.Logging.SummaryPosition)
		}
	}
	return config.SummaryPositionTop
}

func (v *LogsView) effectiveSummaryPosition() string {
	if v == nil {
		return config.SummaryPositionTop
	}
	if norm := config.NormalizePresetSummaryPosition(v.presetSummaryPos); norm != "" {
		return norm
	}
	return v.defaultLogSummaryPosition()
}

func (v *LogsView) defaultLogGroupMessages() bool {
	if v == nil || v.session == nil {
		return false
	}
	if v.groupMessagesCached {
		return v.cachedGroupMessages
	}
	enabled := false
	if cfg := v.session.ConfigSnapshot(); cfg != nil {
		enabled = cfg.Logging.GroupConsecutiveMessages
	}
	v.cachedGroupMessages = enabled
	v.groupMessagesCached = true
	return enabled
}

func (v *LogsView) effectiveGroupMessages() bool {
	if v == nil {
		return false
	}
	switch config.NormalizePresetGroupMessages(v.presetGroupMessages) {
	case config.PresetToggleOn:
		return true
	case config.PresetToggleOff:
		return false
	default:
		return v.defaultLogGroupMessages()
	}
}

func (v *LogsView) scrollToLiveEdge() {
	if v == nil || v.listWidget == nil {
		return
	}
	if v.isScrollUp() {
		v.listWidget.ScrollToBottom()
	} else {
		v.listWidget.ScrollToTop()
	}
}

func (v *LogsView) isScrolledAwayFromLive(pos fyne.Position) bool {
	if v == nil || v.listWidget == nil {
		return false
	}
	if !v.isScrollUp() {
		return pos.Y > 40
	}
	viewportH := v.listWidget.ViewportHeight()
	contentH := v.listWidget.ContentHeight()
	if viewportH <= 0 || contentH <= viewportH {
		return false
	}
	maxOffset := contentH - viewportH
	return (maxOffset - pos.Y) > 40
}

// ApplyLogLayout updates the summary banner placement and scroll direction, re-renders rows,
// and propagates inherited layout updates to any open Live Log pop-out windows.
func (v *LogsView) ApplyLogLayout() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.applyLogLayoutUI()
	})
}

func (v *LogsView) applyLogLayoutUI() {
	v.invalidateCachedLogConfig()
	v.placeSummaryBanner()
	v.syncChatInputVisibility()
	v.syncChatTargetPicker()

	v.scrolledFromTop = false
	v.pendingScrollToLive = true
	v.invalidateRowHeights()
	v.renderEntriesUI()
	v.refreshLiveLogCards()

	for _, lw := range v.openLiveWindows {
		if lw != nil && lw.view != nil {
			lw.view.applyLogLayoutUI()
		}
	}
}

// ApplyChatScale updates the scoped chat panel theme, re-renders rows at the new scale,
// and propagates inherited scale updates to any open Live Log pop-out windows.
func (v *LogsView) ApplyChatScale() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.applyChatScaleUI()
	})
}

func (v *LogsView) applyChatScaleUI() {
	v.invalidateCachedLogConfig()
	s := v.chatScaleFactor()
	if v.chatPanelThemeOverride != nil {
		v.chatPanelThemeOverride.Theme = NewScaledChatTheme(s)
		v.chatPanelThemeOverride.Refresh()
	}
	if v.tableHeaderThemeOverride != nil {
		v.tableHeaderThemeOverride.Theme = NewScaledChatTheme(min(s, 1.0))
		v.tableHeaderThemeOverride.Refresh()
	}
	v.styleSeq++
	v.invalidateRowHeights()
	if v.listWidget != nil {
		v.listWidget.DrainPool()
	}
	v.renderEntriesUI()
	v.refreshLiveLogCards()

	for _, lw := range v.openLiveWindows {
		if lw != nil && lw.preset.ChatScale <= 0 && lw.view != nil {
			lw.view.applyChatScaleUI()
		}
	}
}

func (v *LogsView) invalidateCachedLogConfig() {
	if v == nil {
		return
	}
	v.styleCached = false
	v.scrollDirCached = false
	v.groupMessagesCached = false
}

func (v *LogsView) resolveLogStyleAndOpts() (ws.ChatTTSOverlayStyle, logTableColumnOpts) {
	if v == nil {
		st := ws.DefaultChatTTSOverlayStyle()
		return st, logTableColumnOpts{serviceMode: st.PlatformBadgeMode, hideTTS: !st.ShowStatusIcon}
	}
	if v.styleCached {
		return v.cachedLogStyle, v.cachedColOpts
	}

	var st ws.ChatTTSOverlayStyle
	if v.session != nil {
		if cfg := v.session.ConfigSnapshot(); cfg != nil {
			if cfg.Logging.EffectiveUseChatOverlayStyle() {
				st = ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON).EffectiveChatStyle()
			} else {
				st = ws.ParseChatTTSOverlayStyle(cfg.Logging.LogStyleJSON)
			}
			v.cachedScrollDir = config.NormalizeLogScrollDirection(cfg.Logging.ChatScrollDirection)
			v.scrollDirCached = true
		} else {
			st = ws.DefaultChatTTSOverlayStyle()
		}
	} else {
		st = ws.DefaultChatTTSOverlayStyle()
	}
	opts := logTableColumnOpts{
		serviceMode: st.PlatformBadgeMode,
		hideTTS:     !st.ShowStatusIcon,
	}

	v.cachedLogStyle = st
	v.cachedColOpts = opts
	v.styleCached = true
	return st, opts
}

func (v *LogsView) effectiveLogStyle() ws.ChatTTSOverlayStyle {
	st, _ := v.resolveLogStyleAndOpts()
	return st
}

func (v *LogsView) effectiveColumnOpts() logTableColumnOpts {
	_, opts := v.resolveLogStyleAndOpts()
	return opts
}

// ApplyLogStyle invalidates cached log rows and column headers so updated colors, platform backgrounds,
// badge modes, and avatars render immediately across active views and any open Live Log pop-out windows,
// while deferring re-renders on inactive tabs until they become visible.
func (v *LogsView) ApplyLogStyle() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.applyLogStyleUI()
	})
}

func (v *LogsView) applyLogStyleUI() {
	v.invalidateCachedLogConfig()
	if v.headerLayout != nil && v.headerRowCols != nil {
		v.headerLayout.Invalidate()
		v.headerRowCols.Refresh()
	}
	v.styleSeq++
	v.invalidateRowHeights()
	if v.listWidget != nil {
		v.listWidget.DrainPool()
	}
	if v.tabActive && !v.closed {
		v.renderEntriesUI()
	} else {
		v.renderDirty = true
	}
	for _, lw := range v.openLiveWindows {
		if lw != nil && lw.view != nil {
			lw.view.applyLogStyleUI()
		}
	}
}

func (v *LogsView) setStatus(msg string) {
	if v == nil || v.closed {
		return
	}
	if v.bus != nil {
		v.bus.Emit(logsStatusEvent{view: v, msg: msg})
		return
	}
	if v.onStatus != nil {
		v.onStatus(msg)
	}
}

func (v *LogsView) currentTableWidth() float32 {
	if v.listWidget != nil {
		if w := v.listWidget.Size().Width; w > 0 {
			return w
		}
	}
	if v.tooltipLayer != nil && v.tooltipLayer.Size().Width > 0 {
		return v.tooltipLayer.Size().Width
	}
	if v.window != nil && v.window.Canvas() != nil && v.window.Canvas().Size().Width > 0 {
		return v.window.Canvas().Size().Width - 32
	}
	return 880
}

func truncateTooltip(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func (v *LogsView) showTooltipForObject(obj fyne.CanvasObject, tip string, hovered bool) {
	if !hovered || tip == "" {
		if v.tooltipBubble != nil {
			v.tooltipBubble.Hide()
			if v.window != nil && v.window.Canvas() != nil {
				v.window.Canvas().Refresh(v.tooltipBubble)
			}
		}
		if v.hoverInfoLabel != nil {
			v.hoverInfoLabel.SetText(logsIconLegendText)
		}
		return
	}

	shortTip := truncateTooltip(tip, 110)
	if v.hoverInfoLabel != nil {
		v.hoverInfoLabel.SetText(shortTip)
	}
	if v.tooltipBubble == nil || v.tooltipText == nil || v.tooltipLayer == nil {
		return
	}

	v.tooltipText.Text = shortTip
	v.tooltipText.Refresh()
	bubbleSize := v.tooltipBubble.MinSize()
	v.tooltipBubble.Resize(bubbleSize)

	appInstance := fyne.CurrentApp()
	if appInstance == nil || appInstance.Driver() == nil {
		return
	}
	objPos := appInstance.Driver().AbsolutePositionForObject(obj)
	layerPos := appInstance.Driver().AbsolutePositionForObject(v.tooltipLayer)
	rel := objPos.Subtract(layerPos)

	x := rel.X + (obj.Size().Width-bubbleSize.Width)/2
	layerSize := v.tooltipLayer.Size()
	if layerSize.Width > 0 && x+bubbleSize.Width > layerSize.Width-8 {
		x = layerSize.Width - bubbleSize.Width - 8
	}
	if x < 8 {
		x = 8
	}
	y := rel.Y - bubbleSize.Height - 4
	if y < 4 {
		y = rel.Y + obj.Size().Height + 4
	}

	v.tooltipBubble.Move(fyne.NewPos(x, y))
	v.tooltipBubble.Show()
	v.tooltipBubble.Refresh()
	if v.window != nil && v.window.Canvas() != nil {
		v.window.Canvas().Refresh(v.tooltipBubble)
	}
}

// Close unsubscribes any active Live Tail listener, closes any open pop-out windows, and cancels all pending tasks.
func (v *LogsView) Close() {
	if v == nil {
		return
	}
	var toClose []*liveLogWindow
	var unsub, unsubHeld func()
	var tasks *TaskRunner
	alreadyClosed := false
	v.bus.RunUI(func() {
		if v.closed {
			alreadyClosed = true
			return
		}
		v.closed = true
		tasks = v.tasks
		unsub = v.unsubLive
		v.unsubLive = nil
		unsubHeld = v.unsubHeld
		v.unsubHeld = nil
		v.toastSeq++
		if v.logStyleEd != nil {
			v.logStyleEd.Close()
		}
		v.loadingMore = false
		v.loadedOlderChunks = false
		v.scrolledFromTop = false
		v.pendingScrollToLive = true
		v.querySeq++
		for _, lw := range v.openLiveWindows {
			if lw != nil {
				toClose = append(toClose, lw)
			}
		}
		v.openLiveWindows = nil
		if v.listWidget != nil {
			v.listWidget.DrainPool()
		}
		if v.heldQueueKeyed != nil {
			v.heldQueueKeyed.Dispose()
		}
		if v.liveLogsKeyed != nil {
			v.liveLogsKeyed.Dispose()
		}
		if v.unsubBus != nil {
			v.unsubBus()
			v.unsubBus = nil
		}
		if v.unsubLiveBatch != nil {
			v.unsubLiveBatch()
			v.unsubLiveBatch = nil
		}
	})
	if alreadyClosed {
		return
	}
	if unsub != nil {
		unsub()
	}
	if unsubHeld != nil {
		unsubHeld()
	}
	if tasks != nil {
		tasks.CloseWithTimeout(2 * time.Second)
	}
	for _, lw := range toClose {
		lw.Close()
	}
	if v.ownsBus && v.bus != nil {
		v.bus.Close()
	}
}

// Build constructs the Chat Logs UI canvas object with Live Logs and Search History sub-tabs.
func (v *LogsView) Build() fyne.CanvasObject {
	var root fyne.CanvasObject
	v.bus.RunUI(func() {
		v.closed = false
		v.subscribeBus()
		v.resetTaskRunner()
		v.initializing = true
		defer func() { v.initializing = false }()

		v.tooltipBubble, v.tooltipText = buildTooltipBubble()
		v.tooltipLayer = container.NewWithoutLayout(v.tooltipBubble)

		// Initialize retention widgets as well so programmatic/test access works seamlessly.
		_ = v.BuildRetentionCard()

		v.initSummaryTotalsBanner()

		v.heldQueueContainer = v.buildHeldQueueBanner()

		primarySearch, advFilters := v.buildFilterDrawer()
		v.filterDrawer = advFilters
		v.filterDrawer.Hide()
		v.filtersExpanded = false

		compactTopBar := v.buildPaginationBar()
		tableHeader := v.buildTableHeader()

		v.initListWidget()
		if v.userSearchEntry != nil {
			v.userSearchEntry.SetParentScroll(v.listWidget)
		}
		if v.textSearchEntry != nil {
			v.textSearchEntry.SetParentScroll(v.listWidget)
		}

		topSection := container.NewVBox(
			compactTopBar,
			primarySearch,
			v.filterDrawer,
		)

		v.summaryTopSlot = container.NewStack()
		v.summaryBottomSlot = container.NewStack()
		v.placeSummaryBanner()

		chatPanelHeader := container.NewVBox(
			v.summaryTopSlot,
			v.heldQueueContainer,
			tableHeader,
		)
		v.listBg = canvas.NewRectangle(colorLogViewportBg)
		chatPanelBody := container.NewBorder(
			chatPanelHeader,
			v.summaryBottomSlot,
			nil,
			nil,
			container.NewStack(v.listBg, v.listWidget),
		)
		v.chatPanelThemeOverride = container.NewThemeOverride(chatPanelBody, NewScaledChatTheme(v.chatScaleFactor()))

		v.refreshSessionDropdown()
		v.subscribeLiveTailUI()
		v.refreshQueryUI()

		v.chatInputBar = v.buildChatInputBar()
		v.toastLayer = v.buildToastLayer()

		searchLayout := container.NewBorder(
			topSection,
			v.chatInputBar,
			nil,
			nil,
			v.chatPanelThemeOverride,
		)

		v.subTabs = container.NewAppTabs(
			container.NewTabItemWithIcon("Live Logs", theme.VisibilityIcon(), v.buildLiveLogsTab()),
			container.NewTabItemWithIcon("Search History", theme.SearchIcon(), searchLayout),
		)
		v.subTabs.OnSelected = func(_ *container.TabItem) {
			v.bus.RunUI(func() {
				v.updateVisibleEmotes()
			})
		}

		bannerBg := canvas.NewRectangle(color.NRGBA{R: 69, G: 26, B: 3, A: 240})
		bannerBg.CornerRadius = 4
		bannerText := widget.NewLabelWithStyle("Warning: Live Event Logging is disabled in Settings. Inbound stream events and chat messages are not being recorded to disk.", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
		v.disabledBanner = container.NewStack(
			bannerBg,
			container.NewPadded(bannerText),
		)

		loggingEnabled := true
		if v.session != nil {
			loggingEnabled = v.session.ConfigSnapshot().Logging.Enabled
		}
		if !loggingEnabled {
			v.disabledBanner.Show()
			if v.liveTailCheck != nil {
				v.liveTailCheck.Disable()
			}
		} else {
			v.disabledBanner.Hide()
		}

		mainBox := container.NewBorder(
			v.disabledBanner,
			nil,
			nil,
			nil,
			v.subTabs,
		)

		root = container.NewStack(mainBox, v.toastLayer, v.tooltipLayer)
	})
	return root
}

// scheduleSearch debounces rapid keystrokes in the user and message search fields
// before running an asynchronous database query off the UI thread via TaskRunner.
func (v *LogsView) scheduleSearch() {
	if v == nil || v.closed {
		return
	}
	v.querySeq++
	if v.tasks == nil {
		v.runAsyncQueryUI()
		return
	}
	v.tasks.CancelKey("logs.query")
	v.tasks.RunDebounced("logs.search", searchDebounceDuration, func(_ context.Context) UIEvent {
		// Read filter safely on the UI thread via bus, then query asynchronously.
		v.bus.Post(func() {
			if !v.closed {
				v.runAsyncQueryUI()
			}
		})
		return nil
	})
}

func (v *LogsView) runAsyncQueryUI() {
	if v.closed {
		return
	}
	filter := v.currentFilter()
	v.loadingMore = false
	v.loadedOlderChunks = false
	v.scrolledFromTop = false
	v.pendingScrollToLive = true
	v.querySeq++
	seq := v.querySeq
	if v.tasks != nil {
		v.tasks.CancelKey("logs.load_more")
	}
	if v.session == nil || v.session.EventLogger() == nil {
		v.entries = nil
		v.totalCount = 0
		v.lastExcludedUsers = slices.Clone(filter.ExcludedUsers)
		if !filter.SkipSummary {
			v.summary = eventlog.QuerySummary{}
		}
		v.renderEntriesUI()
		return
	}
	logger := v.session.EventLogger()
	if v.tasks == nil {
		res, err := logger.Query(context.Background(), filter)
		v.OnEvent(logsQueryResultEvent{view: v, seq: seq, filter: filter, res: res, err: err})
		return
	}
	v.tasks.RunLatest("logs.query", func(ctx context.Context) UIEvent {
		res, err := logger.Query(ctx, filter)
		if ctx.Err() != nil {
			return nil
		}
		return logsQueryResultEvent{view: v, seq: seq, filter: filter, res: res, err: err}
	})
}

// RefreshQuery executes the current QueryFilter against the session's EventLogger and updates the UI.
func (v *LogsView) RefreshQuery() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.refreshQueryUI()
	})
}

func (v *LogsView) refreshQueryUI() {
	if v.closed {
		return
	}
	filter := v.currentFilter()
	if v.tasks != nil {
		v.tasks.CancelKey("logs.search")
		v.tasks.CancelKey("logs.query")
		v.tasks.CancelKey("logs.load_more")
		v.tasks.CancelKey("logs.render")
	}
	v.loadingMore = false
	v.loadedOlderChunks = false
	v.scrolledFromTop = false
	v.pendingScrollToLive = true
	v.querySeq++

	var res *eventlog.QueryResult
	if v.session != nil && v.session.EventLogger() != nil {
		r, err := v.session.EventLogger().Query(context.Background(), filter)
		if err != nil {
			log.Printf("LogsView query failed (platform=%q, session=%d): %v", filter.Platform, filter.SessionID, err)
		} else if r != nil {
			res = r
		}
	}
	if res == nil {
		res = &eventlog.QueryResult{}
	}
	if v.closed {
		return
	}
	v.entries = res.Entries
	v.totalCount = res.TotalCount
	v.lastExcludedUsers = slices.Clone(filter.ExcludedUsers)
	if !filter.SkipSummary {
		v.summary = res.Summary
	}
	v.renderEntriesUI()
}

func (v *LogsView) subscribeLiveTailUI() {
	if v.unsubLive != nil {
		v.unsubLive()
		v.unsubLive = nil
	}
	if v.unsubHeld != nil {
		v.unsubHeld()
		v.unsubHeld = nil
	}
	v.closed = false
	if v.session == nil {
		return
	}

	if v.session.EventLogger() != nil {
		v.unsubLive = v.session.EventLogger().Subscribe(func(ev eventlog.LiveUpdate) {
			if v.bus != nil {
				v.bus.Emit(logsLiveUpdateEvent{view: v, ev: ev})
			}
		})
	}

	v.unsubHeld = v.session.SubscribeHeldMessages(func() {
		if v.bus != nil {
			v.bus.Emit(logsHeldQueueChangedEvent{view: v})
		}
	})
}

func (v *LogsView) handleLiveUpdateBatch(events []logsLiveUpdateEvent) {
	if v == nil || v.closed {
		return
	}
	needRender := false
	needRefreshQuery := false
	needRefreshMaintenance := false
	needSessionRefresh := false

	var filter eventlog.QueryFilter
	filterLoaded := false
	getFilter := func() eventlog.QueryFilter {
		if !filterLoaded {
			filter = v.currentFilter()
			filterLoaded = true
		}
		return filter
	}

	var appended []eventlog.Entry

	for _, item := range events {
		if item.view != v {
			continue
		}
		ev := item.ev
		if ev.Kind == eventlog.LiveUpdateReset {
			if v.subTabs != nil || v.zeroChrome {
				needRefreshQuery = true
			}
			needRefreshMaintenance = true
			continue
		}

		if ev.Kind == eventlog.LiveUpdateAppend && ev.Entry != nil && ev.Entry.SessionID > 0 {
			if ev.Entry.SessionID > v.latestSessionID {
				v.latestSessionID = ev.Entry.SessionID
				needSessionRefresh = true
				filterLoaded = false
				if v.selectedSessionID == sessionIDLatest {
					needRefreshQuery = true
					continue
				}
			}
		}

		if !v.liveTail || v.currentPage != 0 || needRefreshQuery {
			continue
		}

		curFilter := getFilter()

		switch ev.Kind {
		case eventlog.LiveUpdateAppend:
			if ev.Entry == nil || !entryMatchesFilter(*ev.Entry, curFilter) {
				continue
			}
			if ev.Entry.ID != "" && (entryIDPresent(v.entries, ev.Entry.ID) || entryIDPresent(appended, ev.Entry.ID)) {
				continue
			}
			appended = append(appended, *ev.Entry)
			v.totalCount++
			if !curFilter.SkipSummary {
				v.summary.AddEntry(*ev.Entry)
			}
			needRender = true

		case eventlog.LiveUpdateOutcome:
			updated := false
			for i := range appended {
				if appended[i].ID == ev.EventID {
					appended[i].Spoken = ev.Update.Spoken
					appended[i].Outcome = ev.Update.Outcome
					appended[i].OutcomeDetail = ev.Update.OutcomeDetail
					if ev.Update.Speed > 0 {
						appended[i].Speed = ev.Update.Speed
					}
					appended[i].UpdatedAt = ev.Update.UpdatedAt
					updated = true
					break
				}
			}
			if !updated {
				for i := range v.entries {
					if v.entries[i].ID == ev.EventID {
						v.entries[i].Spoken = ev.Update.Spoken
						v.entries[i].Outcome = ev.Update.Outcome
						v.entries[i].OutcomeDetail = ev.Update.OutcomeDetail
						if ev.Update.Speed > 0 {
							v.entries[i].Speed = ev.Update.Speed
						}
						v.entries[i].UpdatedAt = ev.Update.UpdatedAt
						delete(v.heightCache, ev.EventID)
						updated = true
						break
					}
				}
			}
			if !v.tabActive {
				v.renderDirty = true
				if curFilter.OutcomeMode != "" && curFilter.OutcomeMode != eventlog.FilterOutcomeAll {
					v.queryDirty = true
				}
				continue
			}
			if updated {
				if curFilter.OutcomeMode != "" && curFilter.OutcomeMode != eventlog.FilterOutcomeAll {
					needRefreshQuery = true
				} else {
					needRender = true
				}
			} else if curFilter.OutcomeMode == eventlog.FilterOutcomeSpokenOnly || curFilter.OutcomeMode == eventlog.FilterOutcomeDroppedQueue {
				needRefreshQuery = true
			}

		case eventlog.LiveUpdateUpdate:
			updated := false
			for i := range appended {
				if appended[i].ID == ev.EventID {
					appended[i].RawText = ev.Content.RawText
					appended[i].TranslatedText = ev.Content.TranslatedText
					appended[i].SourceLang = ev.Content.SourceLang
					appended[i].OutcomeDetail = ev.Content.OutcomeDetail
					appended[i].UpdatedAt = ev.Content.UpdatedAt
					updated = true
					break
				}
			}
			if !updated {
				for i := range v.entries {
					if v.entries[i].ID == ev.EventID {
						v.entries[i].RawText = ev.Content.RawText
						v.entries[i].TranslatedText = ev.Content.TranslatedText
						v.entries[i].SourceLang = ev.Content.SourceLang
						v.entries[i].OutcomeDetail = ev.Content.OutcomeDetail
						v.entries[i].UpdatedAt = ev.Content.UpdatedAt
						delete(v.heightCache, ev.EventID)
						updated = true
						break
					}
				}
			}
			if !v.tabActive {
				v.renderDirty = true
				if curFilter.TextQuery != "" {
					v.queryDirty = true
				}
				continue
			}
			if updated {
				if curFilter.TextQuery != "" {
					needRefreshQuery = true
				} else {
					needRender = true
				}
			} else if curFilter.TextQuery != "" {
				needRefreshQuery = true
			}
		}
	}

	if len(appended) > 0 && !needRefreshQuery {
		// Prepend newest batch in reverse arrival order (newest at index 0) in a single allocation.
		next := make([]eventlog.Entry, len(appended)+len(v.entries))
		for i, entry := range appended {
			next[len(appended)-1-i] = entry
		}
		copy(next[len(appended):], v.entries)
		v.entries = next

		curFilter := getFilter()
		const maxLiveTailHistoryCap = 2000
		trimLimit := max(maxLiveTailRows, curFilter.Limit)
		if v.loadedOlderChunks || v.scrolledFromTop {
			trimLimit = max(trimLimit, maxLiveTailHistoryCap)
		}
		if len(v.entries) > trimLimit {
			for _, evicted := range v.entries[trimLimit:] {
				delete(v.heightCache, evicted.ID)
				delete(v.showOriginalByID, evicted.ID)
			}
			v.entries = v.entries[:trimLimit]
		}
		if !v.scrolledFromTop {
			v.pendingScrollToLive = true
		} else if !v.isScrollUp() && v.listWidget != nil {
			// Anchor scroll offset in Scroll Down mode when prepending above the viewport.
			v.pendingPrependAnchor += len(appended)
		}
	}

	if needSessionRefresh {
		v.refreshSessionDropdown()
	}
	if needRefreshQuery {
		if !v.tabActive {
			v.queryDirty = true
		} else {
			v.refreshQueryUI()
		}
	} else if needRender {
		v.scheduleLiveRenderUI()
	}
	if needRefreshMaintenance {
		v.refreshMaintenanceWidgets()
	}
}

func entryMatchesFilter(e eventlog.Entry, f eventlog.QueryFilter) bool {
	return eventlog.EntryMatchesFilter(e, f)
}

func (v *LogsView) maybeLoadMoreOnScroll(pos fyne.Position) {
	if v == nil || v.listWidget == nil {
		return
	}
	if !v.zeroChrome || v.closed || v.loadingMore || len(v.entries) >= v.totalCount {
		return
	}

	scrollUp := v.isScrollUp()
	viewportH := v.listWidget.ViewportHeight()
	contentH := v.listWidget.ContentHeight()
	if viewportH <= 0 || contentH <= viewportH {
		return
	}
	if scrollUp {
		if pos.Y <= liveLogScrollThresholdPx {
			v.loadMoreOlderEntriesAsyncUI()
		}
	} else if pos.Y+viewportH >= contentH-liveLogScrollThresholdPx {
		v.loadMoreOlderEntriesAsyncUI()
	}
}

func (v *LogsView) loadMoreOlderEntriesAsync() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.loadMoreOlderEntriesAsyncUI()
	})
}

func (v *LogsView) loadMoreOlderEntriesAsyncUI() {
	if v == nil || v.session == nil || v.session.EventLogger() == nil {
		return
	}
	if v.closed || !v.zeroChrome || v.loadingMore || len(v.entries) >= v.totalCount {
		return
	}
	v.loadingMore = true
	seq := v.querySeq
	offset := len(v.entries)
	filter := v.currentFilter()
	filter.Limit = liveLogChunkSize
	filter.Offset = offset
	filter.SkipSummary = true
	logger := v.session.EventLogger()

	if v.tasks == nil {
		res, err := logger.Query(context.Background(), filter)
		v.handleLoadMoreResultUI(logsLoadMoreResultEvent{view: v, seq: seq, res: res, err: err})
		return
	}
	v.tasks.RunLatest("logs.load_more", func(ctx context.Context) UIEvent {
		res, err := logger.Query(ctx, filter)
		if ctx.Err() != nil {
			return nil
		}
		return logsLoadMoreResultEvent{view: v, seq: seq, res: res, err: err}
	})
}

func (v *LogsView) handleLoadMoreResultUI(e logsLoadMoreResultEvent) {
	if e.seq == v.querySeq {
		v.loadingMore = false
	}
	if e.err != nil {
		log.Printf("LogsView load-more query failed: %v", e.err)
		return
	}
	if v.closed || e.seq != v.querySeq {
		return
	}
	res := e.res
	if res == nil {
		res = &eventlog.QueryResult{}
	}

	seen := make(map[string]bool, len(v.entries))
	for i := range v.entries {
		if v.entries[i].ID != "" {
			seen[v.entries[i].ID] = true
		}
	}
	appended := 0
	for i := range res.Entries {
		id := res.Entries[i].ID
		if id != "" && seen[id] {
			continue
		}
		if id != "" {
			seen[id] = true
		}
		v.entries = append(v.entries, res.Entries[i])
		appended++
	}
	if appended > 0 || len(res.Entries) > 0 {
		v.loadedOlderChunks = true
	}
	if len(res.Entries) == 0 {
		v.totalCount = len(v.entries)
	} else {
		v.totalCount = max(v.totalCount, max(res.TotalCount, len(v.entries)))
	}

	scrollUp := v.isScrollUp()
	var oldH float32
	if scrollUp && v.listWidget != nil {
		oldH = v.listWidget.ContentHeight()
	}
	v.renderEntriesUI()
	if scrollUp && appended > 0 && v.listWidget != nil {
		newH := v.listWidget.ContentHeight()
		if delta := newH - oldH; delta > 0 {
			cur := v.listWidget.ScrollOffset()
			v.listWidget.SetScrollOffset(fyne.NewPos(cur.X, cur.Y+delta))
		}
		v.updateVisibleEmotes()
	}
}

// PushInMemoryEntry prepends a synthetic eventlog.Entry directly into the view's live list.
// Used by DashboardView when disk event logging is disabled or unavailable so the dashboard
// still renders using the full LogsView table layout, tooltips, and emote gating.
func (v *LogsView) PushInMemoryEntry(entry eventlog.Entry) {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		if v.closed {
			return
		}
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = time.Now()
		}
		if entry.ID == "" {
			v.renderCount++
			entry.ID = fmt.Sprintf("inmem-%d-%d", entry.CreatedAt.UnixNano(), v.renderCount)
		}
		if len(v.entries) < maxLiveTailRows {
			v.entries = append(v.entries, eventlog.Entry{})
		} else {
			for i := maxLiveTailRows - 1; i < len(v.entries); i++ {
				dropped := v.entries[i]
				delete(v.heightCache, dropped.ID)
				delete(v.showOriginalByID, dropped.ID)
			}
			clear(v.entries[maxLiveTailRows:])
			v.entries = v.entries[:maxLiveTailRows]
		}
		copy(v.entries[1:], v.entries[:len(v.entries)-1])
		v.entries[0] = entry
		v.totalCount++
		v.summary.AddEntry(entry)
		if !v.scrolledFromTop {
			v.pendingScrollToLive = true
		}
		if !v.tabActive {
			v.renderDirty = true
			return
		}
		v.renderDirty = false
		v.renderEntriesUI()
	})
}

func entryIDPresent(entries []eventlog.Entry, id string) bool {
	if id == "" {
		return false
	}
	for i := range entries {
		if entries[i].ID == id {
			return true
		}
	}
	return false
}
