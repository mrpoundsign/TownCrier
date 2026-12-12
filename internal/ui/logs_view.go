package ui

import (
	"context"
	"fmt"
	"image/color"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/bots"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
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

// uiRenderMu serializes background-goroutine UI render batches across views.
// In Fyne's headless test driver, fyne.Do(fn) executes directly on the calling
// goroutine without an event loop, so concurrent timer/status callbacks would
// otherwise access Fyne's process-wide font/theme caches in parallel.
var uiRenderMu sync.Mutex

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

// LogsView provides the Event Logs search UI, interactive date range pickers, live tail, and retention settings.
type LogsView struct {
	window  fyne.Window
	session *app.Session

	mu                  sync.Mutex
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
	searchTimer         *time.Timer
	renderTimer         *time.Timer
	liveRenderCoalesce  time.Duration
	renderWG            sync.WaitGroup
	tabActive           bool
	renderDirty         bool
	queryDirty          bool
	coalescingSTT       bool
	renderCount         uint64
	queryCancel         context.CancelFunc
	loadMoreCancel      context.CancelFunc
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
	chatRetSel           *widget.Select
	eventRetSel          *widget.Select
	chatScaleSel         *widget.Select
	chatScaleCustomEntry *widget.Entry
	chatScaleCustomBox   *fyne.Container
	chatScrollDirSel     *widget.Select
	summaryPosSel        *widget.Select
	animateEmotesCheck   *widget.Check
	showChatInputCheck   *widget.Check
	groupMessagesCheck   *widget.Check
	pruneBtn             *widget.Button
	coalesceSTTBtn       *widget.Button
	coalesceSTTRow       fyne.CanvasObject
	storageStatsRow      *fyne.Container
	addLiveLogBtn        *widget.Button
	disabledBanner       *fyne.Container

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
	toastTimer               *time.Timer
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
	listBox          *fyne.Container
	listLayout       *logListLayout
	listBg           *canvas.Rectangle
	listScroll       *container.Scroll
	subTabs          *container.AppTabs
	liveLogsCardsBox *fyne.Container
	openLiveWindows  map[string]*liveLogWindow

	tooltipLayer  *fyne.Container
	tooltipBubble *fyne.Container
	tooltipText   *canvas.Text
	emoteCache    *EmoteCache
	avatarCache   *AvatarCache

	headerLayout  *logTableLayout
	headerRowCols *fyne.Container

	rowCache          map[string]*cachedLogRow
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
	emoteRows           []*cachedLogRow
}

type cachedLogRow struct {
	entry         eventlog.Entry
	root          fyne.CanvasObject
	rowBg         *canvas.Rectangle
	divider       *canvas.Rectangle
	rowCols       *fyne.Container
	rowLayout     *logTableLayout
	ttsStatusCell *fyne.Container
	emoteCell     *emoteMessageCell
	grouped       bool
}

func (r *cachedLogRow) setEmotesOnScreen(visible bool) {
	if r != nil && r.emoteCell != nil {
		r.emoteCell.SetOnScreen(visible)
	}
}

func extractEmoteMessageCell(obj fyne.CanvasObject) *emoteMessageCell {
	if obj == nil {
		return nil
	}
	if ec, ok := obj.(*emoteMessageCell); ok {
		return ec
	}
	if c, ok := obj.(*fyne.Container); ok {
		for _, child := range c.Objects {
			if ec, ok := child.(*emoteMessageCell); ok {
				return ec
			}
		}
	}
	return nil
}

func (v *LogsView) initListBox() {
	v.listLayout = &logListLayout{onLayout: v.updateVisibleEmotes}
	v.listBox = container.New(v.listLayout)
}

// NewLogsView constructs a new LogsView bound to the active Session.
func NewLogsView(w fyne.Window, session *app.Session) *LogsView {
	v := &LogsView{
		window:            w,
		session:           session,
		pageSize:          logsPageSize,
		liveTail:          true,
		hideBots:          true,
		showSummary:       true,
		tabActive:         true,
		heldQueueExpanded: true,
		rowCache:          make(map[string]*cachedLogRow),
		showOriginalByID:  make(map[string]bool),
	}
	v.initListBox()
	return v
}

func (v *LogsView) effectivePageSize() int {
	if v == nil {
		return logsPageSize
	}
	v.mu.Lock()
	zc := v.zeroChrome
	ps := v.pageSize
	v.mu.Unlock()
	if zc {
		return liveLogChunkSize
	}
	if ps <= 0 {
		return logsPageSize
	}
	return ps
}

// SetTabActive notifies LogsView whether its containing tab is currently visible in the main window.
// While inactive, live-tail UI rebuilds are deferred until the tab becomes active again.
func (v *LogsView) SetTabActive(active bool) {
	v.mu.Lock()
	wasActive := v.tabActive
	v.tabActive = active
	dirty := v.renderDirty
	queryDirty := v.queryDirty
	if active {
		v.renderDirty = false
		v.queryDirty = false
	} else {
		v.stopRenderTimerLocked()
	}
	v.mu.Unlock()

	if active && !wasActive {
		if queryDirty {
			v.RefreshQuery()
			return
		}
		if dirty {
			fyne.Do(func() {
				v.renderEntries()
			})
			return
		}
	}
	if wasActive != active {
		fyne.Do(func() {
			v.updateVisibleEmotes()
		})
	}
}

// OnTabSelected is invoked when the Logs tab is selected in the main window.
// When Live Tail is already subscribed and active on page 0, SetTabActive(true) renders
// any deferred updates without blocking the UI thread on a redundant SQLite query,
// unless the excluded bot list changed in Settings.
func (v *LogsView) OnTabSelected() {
	v.mu.Lock()
	hasSub := v.unsubLive != nil
	isLive := v.liveTail && v.currentPage == 0
	hideBots := v.hideBots
	lastExcl := slices.Clone(v.lastExcludedUsers)
	v.mu.Unlock()

	if !hasSub {
		v.refreshSessionDropdown()
		v.subscribeLiveTail()
		v.RefreshQuery()
		return
	}
	if !isLive {
		v.runAsyncQuery()
		return
	}
	if hideBots && v.session != nil {
		v.invalidateCachedLogConfig()
		curExcl := v.excludedBotUsers(v.session.Config())
		if !slices.Equal(curExcl, lastExcl) {
			v.runAsyncQuery()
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

func (v *LogsView) stopRenderTimerLocked() {
	if v.renderTimer != nil {
		if v.renderTimer.Stop() {
			v.renderWG.Done()
		}
		v.renderTimer = nil
	}
}

func (v *LogsView) drainPendingLiveRender() {
	v.mu.Lock()
	v.stopRenderTimerLocked()
	v.mu.Unlock()
	v.renderWG.Wait()
}

func (v *LogsView) scheduleLiveRender() {
	v.mu.Lock()
	v.renderDirty = true
	if v.closed || !v.tabActive || v.renderTimer != nil {
		v.mu.Unlock()
		return
	}
	v.renderWG.Add(1)
	delay := v.liveRenderCoalesce
	if delay <= 0 {
		delay = liveRenderCoalesceDuration
	}
	v.renderTimer = time.AfterFunc(delay, func() {
		defer v.renderWG.Done()
		v.mu.Lock()
		v.renderTimer = nil
		active := v.tabActive && !v.closed
		dirty := v.renderDirty
		v.mu.Unlock()
		if active && dirty {
			fyne.Do(func() {
				v.renderEntries()
			})
		}
	})
	v.mu.Unlock()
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
	v.mu.Lock()
	pScale := v.presetChatScale
	v.mu.Unlock()
	if pScale > 0 {
		return NormalizeChatScale(pScale)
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
	v.mu.Lock()
	if v.scrollDirCached {
		dir := v.cachedScrollDir
		v.mu.Unlock()
		return dir
	}
	v.mu.Unlock()

	dir := config.ScrollDirectionDown
	if cfg := v.session.Config(); cfg != nil {
		dir = config.NormalizeLogScrollDirection(cfg.Logging.ChatScrollDirection)
	}
	v.mu.Lock()
	v.cachedScrollDir = dir
	v.scrollDirCached = true
	v.mu.Unlock()
	return dir
}

func (v *LogsView) effectiveScrollDirection() string {
	if v == nil {
		return config.ScrollDirectionDown
	}
	v.mu.Lock()
	pDir := v.presetScrollDir
	v.mu.Unlock()
	if norm := config.NormalizePresetScrollDirection(pDir); norm != "" {
		return norm
	}
	return v.defaultLogScrollDirection()
}

func (v *LogsView) isScrollUp() bool {
	return v.effectiveScrollDirection() == config.ScrollDirectionUp
}

func (v *LogsView) defaultLogSummaryPosition() string {
	if v != nil && v.session != nil && v.session.Config() != nil {
		return config.NormalizeLogSummaryPosition(v.session.Config().Logging.SummaryPosition)
	}
	return config.SummaryPositionTop
}

func (v *LogsView) effectiveSummaryPosition() string {
	if v == nil {
		return config.SummaryPositionTop
	}
	v.mu.Lock()
	pPos := v.presetSummaryPos
	v.mu.Unlock()
	if norm := config.NormalizePresetSummaryPosition(pPos); norm != "" {
		return norm
	}
	return v.defaultLogSummaryPosition()
}

func (v *LogsView) defaultLogGroupMessages() bool {
	if v == nil || v.session == nil {
		return false
	}
	v.mu.Lock()
	if v.groupMessagesCached {
		enabled := v.cachedGroupMessages
		v.mu.Unlock()
		return enabled
	}
	v.mu.Unlock()

	enabled := false
	if cfg := v.session.Config(); cfg != nil {
		enabled = cfg.Logging.GroupConsecutiveMessages
	}
	v.mu.Lock()
	v.cachedGroupMessages = enabled
	v.groupMessagesCached = true
	v.mu.Unlock()
	return enabled
}

func (v *LogsView) effectiveGroupMessages() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	pGroup := v.presetGroupMessages
	v.mu.Unlock()
	switch config.NormalizePresetGroupMessages(pGroup) {
	case config.PresetToggleOn:
		return true
	case config.PresetToggleOff:
		return false
	default:
		return v.defaultLogGroupMessages()
	}
}

func entryGroupKey(e eventlog.Entry) string {
	if e.IsPaidOrEvent || e.Outcome == eventlog.OutcomeHeldForReview || e.Outcome == eventlog.OutcomeModerationEvent {
		return ""
	}
	kind := strings.ToLower(strings.TrimSpace(e.Kind))
	if kind != "" && kind != "message" && kind != "chat" {
		return ""
	}
	plat := strings.ToLower(strings.TrimSpace(e.Platform))
	if uid := strings.TrimSpace(e.UserID); uid != "" {
		return plat + ":id:" + uid
	}
	if uname := strings.ToLower(strings.TrimSpace(e.UserName)); uname != "" {
		return plat + ":u:" + uname
	}
	if dname := strings.ToLower(strings.TrimSpace(e.DisplayName)); dname != "" {
		return plat + ":d:" + dname
	}
	return ""
}

func (v *LogsView) placeSummaryBannerLocked() {
	if v == nil || v.summaryTotalsContainer == nil {
		return
	}
	pos := v.effectiveSummaryPosition()
	syncSlot := func(slot *fyne.Container, wantVisible bool) {
		if slot == nil {
			return
		}
		if wantVisible {
			if len(slot.Objects) == 1 && slot.Objects[0] == v.summaryTotalsContainer {
				return
			}
			slot.Objects = []fyne.CanvasObject{v.summaryTotalsContainer}
			slot.Refresh()
		} else if len(slot.Objects) > 0 {
			slot.Objects = nil
			slot.Refresh()
		}
	}
	syncSlot(v.summaryTopSlot, pos == config.SummaryPositionTop)
	syncSlot(v.summaryBottomSlot, pos == config.SummaryPositionBottom)
}

func (v *LogsView) placeSummaryBanner() {
	uiRenderMu.Lock()
	v.placeSummaryBannerLocked()
	uiRenderMu.Unlock()
}

func (v *LogsView) scrollToLiveEdge() {
	if v == nil || v.listScroll == nil {
		return
	}
	if v.isScrollUp() {
		v.listScroll.ScrollToBottom()
	} else {
		v.listScroll.ScrollToTop()
	}
}

func (v *LogsView) isScrolledAwayFromLive(pos fyne.Position) bool {
	if v == nil || v.listScroll == nil || v.listBox == nil {
		return false
	}
	if !v.isScrollUp() {
		return pos.Y > 40
	}
	viewportH := v.listScroll.Size().Height
	contentH := v.listBox.Size().Height
	if contentH <= 0 {
		contentH = v.listBox.MinSize().Height
	}
	if viewportH <= 0 || contentH <= viewportH {
		return false
	}
	maxOffset := contentH - viewportH
	return (maxOffset - pos.Y) > 40
}

// ApplyLogLayout updates the summary banner placement and scroll direction, re-renders rows,
// and propagates inherited layout updates to any open Live Log pop-out windows.
func (v *LogsView) ApplyLogLayout() {
	v.invalidateCachedLogConfig()
	fyne.Do(func() {
		uiRenderMu.Lock()
		v.placeSummaryBannerLocked()
		uiRenderMu.Unlock()
		v.syncChatInputVisibility()
		v.syncChatTargetPicker()

		v.mu.Lock()
		v.scrolledFromTop = false
		v.pendingScrollToLive = true
		var openWins []*liveLogWindow
		for _, lw := range v.openLiveWindows {
			if lw != nil && lw.view != nil {
				openWins = append(openWins, lw)
			}
		}
		v.mu.Unlock()

		v.renderEntries()
		v.refreshLiveLogCards()

		for _, lw := range openWins {
			lw.view.ApplyLogLayout()
		}
	})
}

// ApplyChatScale updates the scoped chat panel theme, re-renders rows at the new scale,
// and propagates inherited scale updates to any open Live Log pop-out windows.
func (v *LogsView) ApplyChatScale() {
	v.invalidateCachedLogConfig()
	fyne.Do(func() {
		s := v.chatScaleFactor()
		if v.chatPanelThemeOverride != nil {
			uiRenderMu.Lock()
			v.chatPanelThemeOverride.Theme = NewScaledChatTheme(s)
			v.chatPanelThemeOverride.Refresh()
			uiRenderMu.Unlock()
		}
		if v.tableHeaderThemeOverride != nil {
			uiRenderMu.Lock()
			v.tableHeaderThemeOverride.Theme = NewScaledChatTheme(min(s, 1.0))
			v.tableHeaderThemeOverride.Refresh()
			uiRenderMu.Unlock()
		}
		v.mu.Lock()
		clearedRows := make([]*cachedLogRow, 0, len(v.rowCache))
		for _, r := range v.rowCache {
			clearedRows = append(clearedRows, r)
		}
		clear(v.rowCache)
		v.emoteRows = nil
		v.mu.Unlock()
		for _, r := range clearedRows {
			r.setEmotesOnScreen(false)
		}
		v.renderEntries()
		v.refreshLiveLogCards()

		v.mu.Lock()
		var inherited []*liveLogWindow
		for _, lw := range v.openLiveWindows {
			if lw != nil && lw.preset.ChatScale <= 0 && lw.view != nil {
				inherited = append(inherited, lw)
			}
		}
		v.mu.Unlock()

		for _, lw := range inherited {
			lw.view.ApplyChatScale()
		}
	})
}

func (v *LogsView) invalidateCachedLogConfig() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.styleCached = false
	v.scrollDirCached = false
	v.groupMessagesCached = false
	v.mu.Unlock()
}

func (v *LogsView) resolveLogStyleAndOpts() (ws.ChatTTSOverlayStyle, logTableColumnOpts) {
	if v == nil {
		st := ws.DefaultChatTTSOverlayStyle()
		return st, logTableColumnOpts{serviceMode: st.PlatformBadgeMode, hideTTS: !st.ShowStatusIcon}
	}
	v.mu.Lock()
	if v.styleCached {
		st := v.cachedLogStyle
		opts := v.cachedColOpts
		v.mu.Unlock()
		return st, opts
	}
	v.mu.Unlock()

	var st ws.ChatTTSOverlayStyle
	if v.session != nil {
		if cfg := v.session.Config(); cfg != nil {
			if cfg.Logging.EffectiveUseChatOverlayStyle() {
				st = ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON).EffectiveChatStyle()
			} else {
				st = ws.ParseChatTTSOverlayStyle(cfg.Logging.LogStyleJSON)
			}
			dir := config.NormalizeLogScrollDirection(cfg.Logging.ChatScrollDirection)
			v.mu.Lock()
			v.cachedScrollDir = dir
			v.scrollDirCached = true
			v.mu.Unlock()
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

	v.mu.Lock()
	v.cachedLogStyle = st
	v.cachedColOpts = opts
	v.styleCached = true
	v.mu.Unlock()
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
	v.invalidateCachedLogConfig()
	apply := func() {
		if v.headerLayout != nil && v.headerRowCols != nil {
			uiRenderMu.Lock()
			v.headerLayout.Invalidate()
			v.headerRowCols.Refresh()
			uiRenderMu.Unlock()
		}
		v.mu.Lock()
		clearedRows := make([]*cachedLogRow, 0, len(v.rowCache))
		for _, r := range v.rowCache {
			clearedRows = append(clearedRows, r)
		}
		clear(v.rowCache)
		v.emoteRows = nil
		tabActive := v.tabActive && !v.closed
		if !tabActive {
			v.renderDirty = true
		}
		var popOuts []*liveLogWindow
		for _, lw := range v.openLiveWindows {
			if lw != nil && lw.view != nil {
				popOuts = append(popOuts, lw)
			}
		}
		v.mu.Unlock()
		for _, r := range clearedRows {
			r.setEmotesOnScreen(false)
		}
		if tabActive {
			v.renderEntries()
		}
		for _, lw := range popOuts {
			lw.view.ApplyLogStyle()
		}
	}
	if fyne.CurrentApp() != nil {
		fyne.Do(apply)
	} else {
		apply()
	}
}

// SyncFromConfig updates the retention and chat scale controls from the active session config.
func (v *LogsView) SyncFromConfig() {
	v.invalidateCachedLogConfig()
	if v.session == nil || v.session.Config() == nil {
		return
	}
	cfg := v.session.Config()
	v.initializing = true
	defer func() { v.initializing = false }()

	if v.enableLogCheck != nil && v.enableLogCheck.Checked != cfg.Logging.Enabled {
		v.enableLogCheck.SetChecked(cfg.Logging.Enabled)
	}
	if v.logSTTCheck != nil && v.logSTTCheck.Checked != cfg.Logging.EffectiveLogSTT() {
		v.logSTTCheck.SetChecked(cfg.Logging.EffectiveLogSTT())
	}
	if v.logSTTWhenOfflineCheck != nil && v.logSTTWhenOfflineCheck.Checked != cfg.Logging.LogSTTWhenOffline {
		v.logSTTWhenOfflineCheck.SetChecked(cfg.Logging.LogSTTWhenOffline)
	}
	v.syncLogSTTWhenOfflineEnabled(cfg.Logging.Enabled, cfg.Logging.EffectiveLogSTT())
	pct := NormalizeChatScale(cfg.Logging.ChatScale)
	lbl := FormatChatScaleLabel(pct)
	if v.chatScaleSel != nil {
		v.chatScaleSel.SetSelected(lbl)
	}
	if v.chatScaleCustomEntry != nil {
		v.chatScaleCustomEntry.SetText(strconv.Itoa(pct))
	}
	if v.chatScaleCustomBox != nil {
		if lbl == ChatScaleLabelCustom {
			v.chatScaleCustomBox.Show()
		} else {
			v.chatScaleCustomBox.Hide()
		}
	}
	if v.animateEmotesCheck != nil && v.animateEmotesCheck.Checked != cfg.Logging.AnimateEmotes {
		v.animateEmotesCheck.SetChecked(cfg.Logging.AnimateEmotes)
	}
	if v.chatScrollDirSel != nil {
		v.chatScrollDirSel.SetSelected(formatLogScrollDirOption(cfg.Logging.ChatScrollDirection))
	}
	if v.summaryPosSel != nil {
		v.summaryPosSel.SetSelected(formatLogSummaryPosOption(cfg.Logging.SummaryPosition))
	}
	if v.showChatInputCheck != nil && v.showChatInputCheck.Checked != cfg.Logging.ShowChatInput {
		v.showChatInputCheck.SetChecked(cfg.Logging.ShowChatInput)
	}
	if v.groupMessagesCheck != nil && v.groupMessagesCheck.Checked != cfg.Logging.GroupConsecutiveMessages {
		v.groupMessagesCheck.SetChecked(cfg.Logging.GroupConsecutiveMessages)
	}
	v.syncChatInputVisibility()
	v.syncChatTargetPicker()
	if v.logStyleEd != nil {
		v.logStyleEd.RefreshFromConfig()
	}
	v.refreshLiveLogCards()
}

func (v *LogsView) setStatus(msg string) {
	fyne.Do(func() {
		if v.onStatus != nil {
			v.onStatus(msg)
		}
	})
}

func (v *LogsView) currentTableWidth() float32 {
	if v.listBox != nil && v.listBox.Size().Width > 0 {
		return v.listBox.Size().Width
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

// Close unsubscribes any active Live Tail listener, closes any open pop-out windows, and cancels any pending search timer or query.
func (v *LogsView) Close() {
	v.mu.Lock()
	v.closed = true
	unsub := v.unsubLive
	v.unsubLive = nil
	unsubHeld := v.unsubHeld
	v.unsubHeld = nil
	if v.searchTimer != nil {
		v.searchTimer.Stop()
		v.searchTimer = nil
	}
	if v.toastTimer != nil {
		v.toastTimer.Stop()
		v.toastTimer = nil
	}
	v.toastSeq++
	if v.logStyleEd != nil {
		v.logStyleEd.Close()
	}
	v.stopRenderTimerLocked()
	if v.queryCancel != nil {
		v.queryCancel()
		v.queryCancel = nil
	}
	if v.loadMoreCancel != nil {
		v.loadMoreCancel()
		v.loadMoreCancel = nil
	}
	v.loadingMore = false
	v.loadedOlderChunks = false
	v.scrolledFromTop = false
	v.pendingScrollToLive = true
	v.querySeq++
	var toClose []*liveLogWindow
	for _, lw := range v.openLiveWindows {
		if lw != nil {
			toClose = append(toClose, lw)
		}
	}
	v.openLiveWindows = nil
	cachedRows := make([]*cachedLogRow, 0, len(v.rowCache))
	for _, r := range v.rowCache {
		cachedRows = append(cachedRows, r)
	}
	clear(v.rowCache)
	v.mu.Unlock()
	for _, r := range cachedRows {
		r.setEmotesOnScreen(false)
	}
	if unsub != nil {
		unsub()
	}
	if unsubHeld != nil {
		unsubHeld()
	}
	for _, lw := range toClose {
		lw.Close()
	}
	v.renderWG.Wait()
	uiRenderMu.Lock()
	uiRenderMu.Unlock() //nolint:staticcheck // barrier ensuring any in-flight renderEntries completes before Close returns
}

// Build constructs the Chat Logs UI canvas object with Live Logs and Search History sub-tabs.
func (v *LogsView) Build() fyne.CanvasObject {
	v.mu.Lock()
	v.closed = false
	v.mu.Unlock()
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

	v.initListBox()
	listScroll := newPanelVScroll(v.listBox)
	v.listScroll = listScroll
	listScroll.OnScrolled = func(pos fyne.Position) {
		if v.tooltipBubble != nil && v.tooltipBubble.Visible() {
			v.tooltipBubble.Hide()
		}
		away := v.isScrolledAwayFromLive(pos)
		v.mu.Lock()
		v.scrolledFromTop = away
		v.mu.Unlock()
		v.updateVisibleEmotes()
	}
	if v.userSearchEntry != nil {
		v.userSearchEntry.SetParentScroll(listScroll)
	}
	if v.textSearchEntry != nil {
		v.textSearchEntry.SetParentScroll(listScroll)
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
		container.NewStack(v.listBg, newResizeNotifyContainer(listScroll, v.updateVisibleEmotes)),
	)
	v.chatPanelThemeOverride = container.NewThemeOverride(chatPanelBody, NewScaledChatTheme(v.chatScaleFactor()))

	v.refreshSessionDropdown()
	v.subscribeLiveTail()
	v.RefreshQuery()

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
		v.updateVisibleEmotes()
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
		loggingEnabled = v.session.Config().Logging.Enabled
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

	return container.NewStack(mainBox, v.toastLayer, v.tooltipLayer)
}

const logsIconLegendText = "Click any username to moderate"

func newFilterFieldLabel(text string) fyne.CanvasObject {
	lbl := canvas.NewText(text, colorSlateMuted)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = theme.TextSize()
	return container.NewCenter(container.NewPadded(lbl))
}

func newFixedFilterLabel(width float32, text string) fyne.CanvasObject {
	lbl := canvas.NewText(text, colorSlateMuted)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = theme.TextSize()
	return container.New(&fixedWidthLayout{width: width}, container.NewPadded(lbl))
}

func newBorderedControl(ctrl fyne.CanvasObject) fyne.CanvasObject {
	box := canvas.NewRectangle(colorInputWell)
	box.StrokeColor = colorInputBorder
	box.StrokeWidth = 1
	box.CornerRadius = 4
	return container.NewStack(box, ctrl)
}

func (v *LogsView) currentSummaryWidth() float32 {
	w := v.currentTableWidth() - 24
	if w < 200 {
		return 200
	}
	return w
}

func (v *LogsView) initSummaryTotalsBanner() {
	v.summaryTotalsLabel = widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	v.summaryTotalsItemsBox = container.New(&pillFlowLayout{getWidth: v.currentSummaryWidth, getScale: v.chatScaleFactor}, v.summaryTotalsLabel)
	totalsBg := canvas.NewRectangle(colorSlateSurface)
	totalsBorder := canvas.NewRectangle(colorSkyBlueDim)
	totalsBorder.SetMinSize(fyne.NewSize(1, 1))
	v.summaryTotalsContainer = container.NewStack(
		totalsBg,
		container.NewBorder(nil, totalsBorder, nil, nil, newPaddingBox(12, 5, 12, 5, v.summaryTotalsItemsBox)),
	)
	v.summaryTotalsContainer.Hide()
}

func pluralUnit(count int, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}

func pluralFloatUnit(count float64, singular, plural string) string {
	if count == 1 {
		return singular
	}
	return plural
}

func (v *LogsView) buildSummaryTotalsObjects(s eventlog.QuerySummary) []fyne.CanvasObject {
	var items []string
	if s.TotalBits > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalBits, pluralFloatUnit(s.TotalBits, "Bit", "Bits")))
	}
	if s.TotalDiamonds > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalDiamonds, pluralFloatUnit(s.TotalDiamonds, "Diamond", "Diamonds")))
	}
	if s.TotalJewels > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalJewels, pluralFloatUnit(s.TotalJewels, "Jewel", "Jewels")))
	}
	if len(s.SuperChatByCurr) > 0 {
		currs := make([]string, 0, len(s.SuperChatByCurr))
		for curr := range s.SuperChatByCurr {
			currs = append(currs, curr)
		}
		slices.Sort(currs)
		for _, curr := range currs {
			amt := s.SuperChatByCurr[curr]
			if amt > 0 {
				items = append(items, fmt.Sprintf("%.0f %s", amt, curr))
			}
		}
	}
	if s.TotalSubs > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalSubs, pluralUnit(s.TotalSubs, "Sub", "Subs")))
	}
	if s.TotalGiftSubs > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalGiftSubs, pluralUnit(s.TotalGiftSubs, "Gift Sub", "Gift Subs")))
	}
	if s.TotalKicks > 0 {
		items = append(items, fmt.Sprintf("%.0f %s", s.TotalKicks, pluralFloatUnit(s.TotalKicks, "Kick", "Kicks")))
	}
	if s.TotalFollows > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalFollows, pluralUnit(s.TotalFollows, "Follow", "Follows")))
	}
	if s.TotalRaids > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalRaids, pluralUnit(s.TotalRaids, "Raid", "Raids")))
	}
	if s.TotalRedemptions > 0 {
		items = append(items, fmt.Sprintf("%d %s", s.TotalRedemptions, pluralUnit(s.TotalRedemptions, "Redemption", "Redemptions")))
	}
	if len(items) == 0 {
		return nil
	}

	v.mu.Lock()
	selSession := v.selectedSessionID
	v.mu.Unlock()

	scale := v.chatScaleFactor()
	padS := chatPaddingScale(scale)
	var objs []fyne.CanvasObject
	switch {
	case v.zeroChrome && v.dashboardMode:
		scopeTitle := "Session Totals:"
		if selSession == sessionIDAll {
			scopeTitle = "All Sessions:"
		}
		scopeLbl := canvas.NewText(scopeTitle, colorSlateMuted)
		scopeLbl.TextSize = 12.5 * scale
		scopeLbl.TextStyle = fyne.TextStyle{Bold: true}
		objs = append(objs, container.NewCenter(newPaddingBox(0, 0, 2*padS, 0, scopeLbl)))
	case v.zeroChrome:
		objs = append(objs, container.NewCenter(NewScaledBadgePill("LIVE", badgeEmerald, scale)))
		scopeTitle := "This Session:"
		if selSession == sessionIDAll {
			scopeTitle = "All Sessions:"
		}
		scopeLbl := canvas.NewText(scopeTitle, colorSlateMuted)
		scopeLbl.TextSize = 12.5 * scale
		scopeLbl.TextStyle = fyne.TextStyle{Bold: true}
		objs = append(objs, container.NewCenter(newPaddingBox(2*padS, 0, 2*padS, 0, scopeLbl)))
	default:
		matchLbl := canvas.NewText("Matching Totals:", colorSlateMuted)
		matchLbl.TextSize = 12.5 * scale
		matchLbl.TextStyle = fyne.TextStyle{Bold: true}
		objs = append(objs, container.NewCenter(newPaddingBox(0, 0, 2*padS, 0, matchLbl)))
	}
	for _, text := range items {
		objs = append(objs, container.NewCenter(NewScaledBadgePill(text, badgeSlate, scale)))
	}
	return objs
}

func formatSummaryTotals(s eventlog.QuerySummary) string {
	var parts []string
	if s.TotalBits > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalBits, pluralFloatUnit(s.TotalBits, "Bit", "Bits")))
	}
	if s.TotalDiamonds > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalDiamonds, pluralFloatUnit(s.TotalDiamonds, "Diamond", "Diamonds")))
	}
	if s.TotalJewels > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalJewels, pluralFloatUnit(s.TotalJewels, "Jewel", "Jewels")))
	}
	if len(s.SuperChatByCurr) > 0 {
		currs := make([]string, 0, len(s.SuperChatByCurr))
		for curr := range s.SuperChatByCurr {
			currs = append(currs, curr)
		}
		slices.Sort(currs)
		for _, curr := range currs {
			amt := s.SuperChatByCurr[curr]
			if amt > 0 {
				parts = append(parts, fmt.Sprintf("%.0f %s", amt, curr))
			}
		}
	}
	if s.TotalSubs > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalSubs, pluralUnit(s.TotalSubs, "Sub", "Subs")))
	}
	if s.TotalGiftSubs > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalGiftSubs, pluralUnit(s.TotalGiftSubs, "Gift Sub", "Gift Subs")))
	}
	if s.TotalKicks > 0 {
		parts = append(parts, fmt.Sprintf("%.0f %s", s.TotalKicks, pluralFloatUnit(s.TotalKicks, "Kick", "Kicks")))
	}
	if s.TotalFollows > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalFollows, pluralUnit(s.TotalFollows, "Follow", "Follows")))
	}
	if s.TotalRaids > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalRaids, pluralUnit(s.TotalRaids, "Raid", "Raids")))
	}
	if s.TotalRedemptions > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.TotalRedemptions, pluralUnit(s.TotalRedemptions, "Redemption", "Redemptions")))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "   •   ")
}

// BuildRetentionCard constructs the Log Retention & Display settings card for the Settings tab.
func (v *LogsView) BuildRetentionCard() *SectionCard {
	cfg := config.DefaultConfig()
	if v.session != nil {
		cfg = v.session.Config()
	}

	v.enableLogCheck = widget.NewCheck("Enable Event Logging", func(checked bool) {
		if v.initializing || v.session == nil {
			return
		}
		_ = v.session.UpdateConfig(func(c *config.Config) {
			c.Logging.Enabled = checked
		})
		if v.session.EventLogger() != nil {
			v.session.EventLogger().SetEnabled(checked)
		}
		v.SyncLoggingState(checked)
		v.setStatus("Event logging setting saved.")
	})
	v.enableLogCheck.SetChecked(cfg.Logging.Enabled)

	v.logSTTCheck = widget.NewCheck("Log STT Transcripts", func(checked bool) {
		if v.initializing || v.session == nil {
			return
		}
		_ = v.session.UpdateConfig(func(c *config.Config) {
			c.Logging.SetLogSTT(checked)
		})
		loggingEnabled := v.enableLogCheck == nil || v.enableLogCheck.Checked
		v.syncLogSTTWhenOfflineEnabled(loggingEnabled, checked)
		if checked {
			v.setStatus("STT transcript logging enabled.")
		} else {
			v.setStatus("STT transcript logging disabled.")
		}
	})
	v.logSTTCheck.SetChecked(cfg.Logging.EffectiveLogSTT())

	v.logSTTWhenOfflineCheck = widget.NewCheck("Also Log STT Transcripts When Offline (Event Log & Plugins)", func(checked bool) {
		if v.initializing || v.session == nil {
			return
		}
		_ = v.session.UpdateConfig(func(c *config.Config) {
			c.Logging.LogSTTWhenOffline = checked
		})
		if checked {
			v.setStatus("Offline STT logging and plugin transcript dispatch enabled.")
		} else {
			v.setStatus("Offline STT logging and plugin transcript dispatch disabled (live streams only).")
		}
	})
	v.logSTTWhenOfflineCheck.SetChecked(cfg.Logging.LogSTTWhenOffline)
	v.syncLogSTTWhenOfflineEnabled(cfg.Logging.Enabled, cfg.Logging.EffectiveLogSTT())

	chatRetOptions := []string{"7 Days", "14 Days", "30 Days", "90 Days", "Keep Forever"}
	v.chatRetSel = widget.NewSelect(chatRetOptions, func(selected string) {
		if v.initializing || v.session == nil {
			return
		}
		days := parseRetentionDays(selected, 30)
		_ = v.session.UpdateConfig(func(c *config.Config) {
			c.Logging.ChatRetentionDays = days
		})
		if v.subTabs != nil {
			v.RefreshQuery()
		}
		v.setStatus("Chat log retention updated.")
	})
	v.chatRetSel.SetSelected(formatRetentionDays(cfg.Logging.ChatRetentionDays))

	eventRetOptions := []string{"30 Days", "90 Days", "180 Days", "365 Days", "Keep Forever"}
	v.eventRetSel = widget.NewSelect(eventRetOptions, func(selected string) {
		if v.initializing || v.session == nil {
			return
		}
		days := parseRetentionDays(selected, 90)
		_ = v.session.UpdateConfig(func(c *config.Config) {
			c.Logging.EventRetentionDays = days
		})
		if v.subTabs != nil {
			v.RefreshQuery()
		}
		v.setStatus("Alert/Paid log retention updated.")
	})
	v.eventRetSel.SetSelected(formatRetentionDays(cfg.Logging.EventRetentionDays))

	v.pruneBtn = widget.NewButtonWithIcon("Prune Expired Now", theme.DeleteIcon(), func() {
		if v.session == nil || v.session.EventLogger() == nil {
			return
		}
		deleted, err := v.session.EventLogger().PruneNow(context.Background())
		if err != nil {
			v.setStatus("Log prune error: " + err.Error())
			return
		}
		if v.subTabs != nil {
			v.RefreshQuery()
		}
		v.refreshMaintenanceWidgets(true)
		v.setStatus(fmt.Sprintf("Pruned %d expired log entries.", deleted))
	})
	v.pruneBtn.Importance = widget.MediumImportance

	v.coalesceSTTBtn = widget.NewButtonWithIcon("Coalesce STT Logs", theme.HistoryIcon(), func() {
		v.triggerHistoricalSTTCoalesce()
	})
	v.coalesceSTTBtn.Importance = widget.MediumImportance

	defaultScalePct := NormalizeChatScale(cfg.Logging.ChatScale)
	v.chatScaleCustomEntry = widget.NewEntry()
	v.chatScaleCustomEntry.SetPlaceHolder("50-300")
	v.chatScaleCustomEntry.SetText(strconv.Itoa(defaultScalePct))

	applyCustomDefaultScale := func(raw string, clampText bool) {
		if v.initializing || v.session == nil {
			return
		}
		clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "%"))
		val, err := strconv.Atoi(clean)
		if err != nil || val <= 0 {
			if clampText {
				fallback := v.defaultChatScalePct()
				v.initializing = true
				v.chatScaleCustomEntry.SetText(strconv.Itoa(fallback))
				v.initializing = false
			}
			return
		}
		if !clampText && (val < ChatScaleMin || val > ChatScaleMax) {
			return
		}
		pct := NormalizeChatScale(val)
		if clampText && strconv.Itoa(pct) != raw {
			v.initializing = true
			v.chatScaleCustomEntry.SetText(strconv.Itoa(pct))
			v.initializing = false
		}
		_ = v.session.UpdateConfig(func(c *config.Config) {
			c.Logging.ChatScale = pct
		})
		v.ApplyChatScale()
		if v.onChatScaleChanged != nil {
			v.onChatScaleChanged(pct)
		}
		v.setStatus(fmt.Sprintf("Default chat panel scale updated to %d%%.", pct))
	}

	v.chatScaleCustomEntry.OnChanged = func(s string) {
		applyCustomDefaultScale(s, false)
	}
	v.chatScaleCustomEntry.OnSubmitted = func(s string) {
		applyCustomDefaultScale(s, true)
	}

	v.chatScaleCustomBox = container.NewHBox(
		v.chatScaleCustomEntry,
		widget.NewLabel("% (50–300%)"),
	)

	v.chatScaleSel = widget.NewSelect(ChatScaleOptions(), func(selected string) {
		if v.initializing {
			return
		}
		pct, isCustom, _ := ParseChatScaleLabel(selected)
		if isCustom {
			cur := v.defaultChatScalePct()
			v.initializing = true
			v.chatScaleCustomEntry.SetText(strconv.Itoa(cur))
			v.initializing = false
			if v.chatScaleCustomBox != nil {
				v.chatScaleCustomBox.Show()
			}
			return
		}
		if v.chatScaleCustomBox != nil {
			v.chatScaleCustomBox.Hide()
		}
		v.initializing = true
		v.chatScaleCustomEntry.SetText(strconv.Itoa(pct))
		v.initializing = false
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.ChatScale = pct
			})
		}
		v.ApplyChatScale()
		if v.onChatScaleChanged != nil {
			v.onChatScaleChanged(pct)
		}
		v.setStatus(fmt.Sprintf("Default chat panel scale updated to %d%%.", pct))
	})
	initScaleLabel := FormatChatScaleLabel(defaultScalePct)
	v.chatScaleSel.SetSelected(initScaleLabel)
	if initScaleLabel == ChatScaleLabelCustom {
		v.chatScaleCustomBox.Show()
	} else {
		v.chatScaleCustomBox.Hide()
	}

	if !cfg.Logging.Enabled {
		v.logSTTCheck.Disable()
		v.logSTTWhenOfflineCheck.Disable()
		v.chatRetSel.Disable()
		v.eventRetSel.Disable()
		v.chatScaleSel.Disable()
		v.chatScaleCustomEntry.Disable()
		v.pruneBtn.Disable()
		v.coalesceSTTBtn.Disable()
	}

	v.animateEmotesCheck = widget.NewCheck("Animate Emotes in Logs & Activity Feed", func(checked bool) {
		if v.initializing {
			return
		}
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.AnimateEmotes = checked
			})
		}
		v.effectiveEmoteCache().SetAnimationEnabled(checked)
		if v.onAnimateEmotesChanged != nil {
			v.onAnimateEmotesChanged(checked)
		}
		if checked {
			v.setStatus("Animated emotes enabled.")
		} else {
			v.setStatus("Animated emotes disabled.")
		}
	})
	v.animateEmotesCheck.SetChecked(cfg.Logging.AnimateEmotes)

	v.chatScrollDirSel = widget.NewSelect(logScrollDirOptions, func(selected string) {
		if v.initializing {
			return
		}
		dir := parseLogScrollDirOption(selected)
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.ChatScrollDirection = dir
			})
		}
		v.ApplyLogLayout()
		if v.onLogLayoutChanged != nil {
			v.onLogLayoutChanged()
		}
		v.setStatus("Default log window scroll direction set to: " + selected)
	})
	v.chatScrollDirSel.SetSelected(formatLogScrollDirOption(cfg.Logging.ChatScrollDirection))

	v.summaryPosSel = widget.NewSelect(logSummaryPosOptions, func(selected string) {
		if v.initializing {
			return
		}
		pos := parseLogSummaryPosOption(selected)
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.SummaryPosition = pos
			})
		}
		v.ApplyLogLayout()
		if v.onLogLayoutChanged != nil {
			v.onLogLayoutChanged()
		}
		v.setStatus("Default alerts summary position set to: " + selected)
	})
	v.summaryPosSel.SetSelected(formatLogSummaryPosOption(cfg.Logging.SummaryPosition))

	v.showChatInputCheck = widget.NewCheck("Show Send Chat Bar in Chat Log Windows", func(checked bool) {
		if v.initializing {
			return
		}
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.ShowChatInput = checked
			})
		}
		v.ApplyLogLayout()
		if v.onLogLayoutChanged != nil {
			v.onLogLayoutChanged()
		}
		if checked {
			v.setStatus("Send Chat Bar enabled across chat log windows.")
		} else {
			v.setStatus("Send Chat Bar disabled (per-window presets still honored).")
		}
	})
	v.showChatInputCheck.SetChecked(cfg.Logging.ShowChatInput)

	v.groupMessagesCheck = widget.NewCheck("Group Consecutive Messages from Same User", func(checked bool) {
		if v.initializing {
			return
		}
		if v.session != nil {
			_ = v.session.UpdateConfig(func(c *config.Config) {
				c.Logging.GroupConsecutiveMessages = checked
			})
		}
		v.ApplyLogLayout()
		if v.onLogLayoutChanged != nil {
			v.onLogLayoutChanged()
		}
		if checked {
			v.setStatus("Consecutive messages from the same user are now grouped in log views.")
		} else {
			v.setStatus("Consecutive message grouping disabled in log views.")
		}
	})
	v.groupMessagesCheck.SetChecked(cfg.Logging.GroupConsecutiveMessages)

	retentionGroup := NewSubgroupBox(container.NewVBox(
		v.enableLogCheck,
		v.logSTTCheck,
		v.logSTTWhenOfflineCheck,
		NewFormRow(210, "Chat Message TTL:", wrapSelectMinWidth(v.chatRetSel, chatRetOptions...)),
		NewFormRow(210, "Alert & Paid Event TTL:", wrapSelectMinWidth(v.eventRetSel, eventRetOptions...)),
	))

	body := container.NewVBox(
		NewSubsectionHeader("Retention Policy"),
		retentionGroup,
	)
	return NewSectionCard("Log Retention Policy", "Configure automatic log expiration windows for chat and stream events", body)
}

// BuildChatDisplayCard constructs the Chat Feed Display card (scale, scroll direction, summary position & animated emotes) for General -> Display & Appearance.
func (v *LogsView) BuildChatDisplayCard() *SectionCard {
	if v.chatScaleSel == nil || v.animateEmotesCheck == nil || v.chatScrollDirSel == nil || v.summaryPosSel == nil || v.showChatInputCheck == nil || v.groupMessagesCheck == nil {
		_ = v.BuildRetentionCard()
	}
	displayGroup := NewSubgroupBox(container.NewVBox(
		NewFormRow(210, "Default Chat Panel Scale:", container.NewHBox(wrapSelectMinWidth(v.chatScaleSel, ChatScaleOptions()...), v.chatScaleCustomBox)),
		NewFormRow(210, "Default Chat Scroll Direction:", wrapSelectMinWidth(v.chatScrollDirSel, logScrollDirOptions...)),
		NewFormRow(210, "Default Alerts Summary Position:", wrapSelectMinWidth(v.summaryPosSel, logSummaryPosOptions...)),
		v.animateEmotesCheck,
		v.showChatInputCheck,
		v.groupMessagesCheck,
	))
	return NewSectionCard("Chat Feed Display", "Configure default chat font zoom, scroll direction, summary bar position, animated emotes, and chat send bar across Logs and Activity Feeds", displayGroup)
}

func formatStorageBytes(n int64) string {
	if n <= 0 {
		return "0 KB"
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	kb := float64(n) / 1024.0
	if kb < 1024.0 {
		return fmt.Sprintf("%.0f KB", kb)
	}
	mb := kb / 1024.0
	return fmt.Sprintf("%.1f MB", mb)
}

func (v *LogsView) fetchStorageStats() (eventCount, sessCount int, dbSize int64) {
	if v.session != nil && v.session.EventLogger() != nil {
		logger := v.session.EventLogger()
		ctx := context.Background()
		if res, err := logger.Query(ctx, eventlog.QueryFilter{Limit: 1}); err == nil && res != nil {
			eventCount = res.TotalCount
		}
		if sessions, err := logger.ListSessions(ctx, 1000); err == nil {
			sessCount = len(sessions)
		}
		dbSize = logger.DBFileSize()
	}
	return eventCount, sessCount, dbSize
}

func (v *LogsView) shouldShowCoalesceSTTRow() bool {
	if v.session == nil {
		return false
	}
	ctx := context.Background()
	if v.session.IsSTTLogsCompacted(ctx) {
		return false
	}
	preview, err := v.session.CompactHistoricalSTTLogs(ctx, true)
	return err == nil && preview.RowsRemoved > 0
}

func (v *LogsView) refreshMaintenanceWidgets(alreadyOnUIThread bool) {
	v.mu.Lock()
	closed := v.closed
	statsRow := v.storageStatsRow
	coalesceRow := v.coalesceSTTRow
	v.mu.Unlock()
	if closed || (statsRow == nil && coalesceRow == nil) {
		return
	}
	apply := func(eventCount, sessCount int, dbSize int64, showCoalesce bool) {
		v.mu.Lock()
		isClosed := v.closed
		v.mu.Unlock()
		if isClosed {
			return
		}
		if statsRow != nil {
			statsRow.Objects = []fyne.CanvasObject{
				NewStatTile("Stored Events", strconv.Itoa(eventCount), "Indexed SQLite records", colorSkyBlue),
				NewStatTile("Stream Sessions", strconv.Itoa(sessCount), "Recorded broadcast runs", colorSuccessGreen),
				NewStatTile("Database Size", formatStorageBytes(dbSize), "Local eventlog.db footprint", colorWarningAmber),
			}
			statsRow.Refresh()
		}
		if coalesceRow != nil {
			if showCoalesce {
				coalesceRow.Show()
			} else {
				coalesceRow.Hide()
			}
		}
	}
	v.runCoalesceTask(func() {
		eventCount, sessCount, dbSize := v.fetchStorageStats()
		showCoalesce := v.shouldShowCoalesceSTTRow()
		if alreadyOnUIThread && testing.Testing() {
			apply(eventCount, sessCount, dbSize, showCoalesce)
			return
		}
		fyne.Do(func() {
			apply(eventCount, sessCount, dbSize, showCoalesce)
		})
	})
}

// BuildStorageMaintenanceCard constructs the SQLite storage summary and manual cleanup card for Settings -> Event Logs.
func (v *LogsView) BuildStorageMaintenanceCard() *SectionCard {
	if v.pruneBtn == nil || v.coalesceSTTBtn == nil {
		_ = v.BuildRetentionCard()
	}
	v.storageStatsRow = container.NewGridWithColumns(3,
		NewStatTile("Stored Events", "...", "Indexed SQLite records", colorSkyBlue),
		NewStatTile("Stream Sessions", "...", "Recorded broadcast runs", colorSuccessGreen),
		NewStatTile("Database Size", "...", "Local eventlog.db footprint", colorWarningAmber),
	)

	pruneDesc := widget.NewLabel("Delete chat and alert records older than your active retention windows and reclaim database space.")
	pruneDesc.Wrapping = fyne.TextWrapWord
	pruneRow := NewRowCard(container.NewBorder(nil, nil, nil, container.NewCenter(container.NewThemeOverride(v.pruneBtn, sharedDangerButtonTheme)), container.NewThemeOverride(pruneDesc, sharedSubtleTextTheme)))

	coalesceDesc := widget.NewLabel("Merge fragmented historical voice (STT) rows across mid-sentence pauses (creates an automatic SQLite backup first).")
	coalesceDesc.Wrapping = fyne.TextWrapWord
	v.coalesceSTTRow = NewRowCard(container.NewBorder(nil, nil, nil, container.NewCenter(v.coalesceSTTBtn), container.NewThemeOverride(coalesceDesc, sharedSubtleTextTheme)))
	v.coalesceSTTRow.Hide()
	v.refreshMaintenanceWidgets(true)

	body := container.NewVBox(
		NewSubsectionHeader("Database Footprint"),
		v.storageStatsRow,
		NewSubsectionHeader("Manual Cleanup"),
		pruneRow,
		v.coalesceSTTRow,
	)
	return NewSectionCard("Storage & Database Maintenance", "Monitor local event log storage and prune expired records on demand", body)
}

func (v *LogsView) syncLogSTTWhenOfflineEnabled(loggingEnabled, logSTTEnabled bool) {
	if v.logSTTWhenOfflineCheck == nil {
		return
	}
	if loggingEnabled && logSTTEnabled {
		v.logSTTWhenOfflineCheck.Enable()
	} else {
		v.logSTTWhenOfflineCheck.Disable()
	}
}
func (v *LogsView) setCoalescingSTTBusy(busy bool) bool {
	v.mu.Lock()
	if busy {
		if v.coalescingSTT || v.closed {
			v.mu.Unlock()
			return false
		}
		v.coalescingSTT = true
	} else {
		v.coalescingSTT = false
	}
	btn := v.coalesceSTTBtn
	v.mu.Unlock()

	if btn != nil {
		fyne.Do(func() {
			if busy {
				btn.Disable()
			} else if v.session != nil && v.session.Config() != nil && v.session.Config().Logging.Enabled {
				btn.Enable()
			}
		})
	}
	return true
}

func (v *LogsView) runCoalesceTask(work func()) {
	if testing.Testing() {
		work()
		return
	}
	go work()
}

func (v *LogsView) triggerHistoricalSTTCoalesce() {
	if v.session == nil || !v.setCoalescingSTTBusy(true) {
		return
	}
	v.runCoalesceTask(func() {
		preview, err := v.session.CompactHistoricalSTTLogs(context.Background(), true)
		if err != nil {
			v.setCoalescingSTTBusy(false)
			fyne.Do(func() {
				v.setStatus("STT log coalesce error: " + err.Error())
				if v.window != nil {
					dialog.ShowError(err, v.window)
				}
			})
			return
		}
		if preview.RowsRemoved == 0 {
			v.setCoalescingSTTBusy(false)
			v.refreshMaintenanceWidgets(false)
			fyne.Do(func() {
				msg := "Historical STT logs are already clean — no fragmented rows found."
				v.setStatus(msg)
				if v.window != nil {
					dialog.ShowInformation("Coalesce STT Logs", msg, v.window)
				}
			})
			return
		}
		if v.window == nil {
			v.applyHistoricalSTTCoalesceLocked(preview.MaxCreatedAtMs)
			return
		}
		confirmMsg := fmt.Sprintf(
			"Merge %d fragmented voice (STT) rows across %d thought groups?\n\nSTT rows: %d -> %d (-%d rows).\n\nA full SQLite backup will be created automatically alongside events.db before any rows are modified.",
			preview.RowsRemoved+preview.MergedGroups,
			preview.MergedGroups,
			preview.ScannedRows,
			preview.AfterRows,
			preview.RowsRemoved,
		)
		maxCreatedAtMs := preview.MaxCreatedAtMs
		fyne.Do(func() {
			dialog.ShowConfirm("Coalesce Historical STT Logs", confirmMsg, func(ok bool) {
				if !ok {
					v.setCoalescingSTTBusy(false)
					return
				}
				v.runCoalesceTask(func() {
					v.applyHistoricalSTTCoalesceLocked(maxCreatedAtMs)
				})
			}, v.window)
		})
	})
}

func (v *LogsView) applyHistoricalSTTCoalesce() {
	if v.session == nil || !v.setCoalescingSTTBusy(true) {
		return
	}
	v.runCoalesceTask(func() {
		v.applyHistoricalSTTCoalesceLocked(0)
	})
}

func (v *LogsView) applyHistoricalSTTCoalesceLocked(maxCreatedAtMs int64) {
	defer v.setCoalescingSTTBusy(false)
	if v.session == nil {
		return
	}
	res, err := v.session.CompactHistoricalSTTLogsUpTo(context.Background(), false, maxCreatedAtMs)
	if err != nil {
		fyne.Do(func() {
			v.setStatus("STT log coalesce error: " + err.Error())
			if v.window != nil {
				dialog.ShowError(err, v.window)
			}
		})
		return
	}
	v.refreshMaintenanceWidgets(false)
	fyne.Do(func() {
		if res.RowsRemoved == 0 {
			v.setStatus("Historical STT logs are already clean — no fragmented rows found.")
			return
		}
		msg := fmt.Sprintf("Coalesced %d fragmented STT rows into %d entries (%d -> %d).", res.RowsRemoved+res.MergedGroups, res.MergedGroups, res.ScannedRows, res.AfterRows)
		if res.BackupPath != "" {
			msg += " Backup saved: " + filepath.Base(res.BackupPath)
		}
		v.setStatus(msg)
		if v.window != nil {
			dialog.ShowInformation("Coalesce STT Logs Complete", msg, v.window)
		}
	})
}

// SyncLoggingState updates retention and live tail controls to reflect whether event logging is enabled.
func (v *LogsView) SyncLoggingState(enabled bool) {
	fyne.Do(func() {
		if v.enableLogCheck != nil && v.enableLogCheck.Checked != enabled {
			v.initializing = true
			v.enableLogCheck.SetChecked(enabled)
			v.initializing = false
		}
		if v.logSTTCheck != nil {
			if enabled {
				v.logSTTCheck.Enable()
			} else {
				v.logSTTCheck.Disable()
			}
		}
		v.syncLogSTTWhenOfflineEnabled(enabled, v.logSTTCheck != nil && v.logSTTCheck.Checked)
		if v.chatRetSel != nil {
			if enabled {
				v.chatRetSel.Enable()
			} else {
				v.chatRetSel.Disable()
			}
		}
		if v.eventRetSel != nil {
			if enabled {
				v.eventRetSel.Enable()
			} else {
				v.eventRetSel.Disable()
			}
		}
		if v.chatScaleSel != nil {
			if enabled {
				v.chatScaleSel.Enable()
			} else {
				v.chatScaleSel.Disable()
			}
		}
		if v.chatScaleCustomEntry != nil {
			if enabled {
				v.chatScaleCustomEntry.Enable()
			} else {
				v.chatScaleCustomEntry.Disable()
			}
		}
		if v.pruneBtn != nil {
			if enabled {
				v.pruneBtn.Enable()
			} else {
				v.pruneBtn.Disable()
			}
		}
		if v.coalesceSTTBtn != nil {
			if enabled {
				v.coalesceSTTBtn.Enable()
			} else {
				v.coalesceSTTBtn.Disable()
			}
		}
		if v.disabledBanner != nil {
			if enabled {
				v.disabledBanner.Hide()
			} else {
				v.disabledBanner.Show()
			}
		}
		if v.liveTailCheck != nil {
			if enabled {
				v.liveTailCheck.Enable()
			} else {
				v.liveTailCheck.Disable()
			}
		}
		if v.addLiveLogBtn != nil {
			if enabled {
				v.addLiveLogBtn.Enable()
			} else {
				v.addLiveLogBtn.Disable()
			}
		}
		v.refreshLiveLogCards()
	})
}

func (v *LogsView) buildFilterDrawer() (fyne.CanvasObject, *fyne.Container) {
	v.liveTailCheck = widget.NewCheck("Follow New Events", func(checked bool) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.liveTail = checked
		if checked {
			v.currentPage = 0
		}
		v.mu.Unlock()
		if checked {
			v.RefreshQuery()
		}
	})
	v.liveTailCheck.SetChecked(true)

	v.hideBotsCheck = widget.NewCheck("Hide Bots", func(checked bool) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.hideBots = checked
		v.currentPage = 0
		v.mu.Unlock()
		v.RefreshQuery()
	})
	v.hideBotsCheck.SetChecked(v.hideBots)

	v.showSummaryCheck = widget.NewCheck("Show Summary", func(checked bool) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.showSummary = checked
		v.mu.Unlock()
		v.renderEntries()
	})
	v.showSummaryCheck.SetChecked(v.showSummary)

	v.showSTTCheck = widget.NewCheck("Show STT", func(checked bool) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.showSTT = checked
		v.currentPage = 0
		v.mu.Unlock()
		v.RefreshQuery()
	})
	v.showSTTCheck.SetChecked(v.showSTT)

	presets := []string{
		datePresetAllTime,
		datePresetToday,
		datePresetLast24h,
		datePresetLast7d,
		datePresetLast30d,
		datePresetCustom,
	}
	v.datePresetSel = widget.NewSelect(presets, func(selected string) {
		if v.initializing {
			return
		}
		now := time.Now()
		switch selected {
		case datePresetAllTime:
			v.setDateRange(nil, nil)
		case datePresetToday:
			start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			end := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, int(time.Second-time.Nanosecond), now.Location())
			v.setDateRange(&start, &end)
		case datePresetLast24h:
			start := now.Add(-24 * time.Hour)
			v.setDateRange(&start, nil)
		case datePresetLast7d:
			start := now.AddDate(0, 0, -7)
			v.setDateRange(&start, nil)
		case datePresetLast30d:
			start := now.AddDate(0, 0, -30)
			v.setDateRange(&start, nil)
		}
		v.currentPage = 0
		v.RefreshQuery()
	})
	v.datePresetSel.SetSelected(datePresetAllTime)

	v.fromDateBtn = widget.NewButtonWithIcon("From: Any", theme.CalendarIcon(), func() {
		v.showDatePickerDialog("Select Start Date (From)", v.fromDate, false, func(chosen *time.Time) {
			v.initializing = true
			v.datePresetSel.SetSelected(datePresetCustom)
			v.initializing = false
			v.setDateRange(chosen, v.toDate)
			v.currentPage = 0
			v.RefreshQuery()
		})
	})

	v.toDateBtn = widget.NewButtonWithIcon("To: Any", theme.CalendarIcon(), func() {
		v.showDatePickerDialog("Select End Date (To)", v.toDate, true, func(chosen *time.Time) {
			v.initializing = true
			v.datePresetSel.SetSelected(datePresetCustom)
			v.initializing = false
			v.setDateRange(v.fromDate, chosen)
			v.currentPage = 0
			v.RefreshQuery()
		})
	})

	v.sessionMap = map[string]int64{
		sessionOptionAll:    sessionIDAll,
		sessionOptionLatest: sessionIDLatest,
		sessionOptionMulti:  sessionIDMulti,
	}
	v.sessionSel = widget.NewSelect([]string{sessionOptionAll, sessionOptionLatest, sessionOptionMulti}, func(selected string) {
		if v.initializing {
			return
		}
		sid := v.sessionMap[selected]
		if sid == sessionIDMulti {
			v.showMultiSessionDialog()
			return
		}
		v.mu.Lock()
		v.selectedSessionID = sid
		v.selectedSessionIDs = nil
		v.currentPage = 0
		v.mu.Unlock()
		if v.multiSessionBtn != nil {
			v.multiSessionBtn.SetText("Multi")
		}
		v.RefreshQuery()
	})
	v.sessionSel.SetSelected(sessionOptionAll)

	v.multiSessionBtn = widget.NewButton("Multi", func() {
		v.showMultiSessionDialog()
	})
	v.multiSessionBtn.Importance = widget.MediumImportance

	v.platformSel = widget.NewSelect([]string{platformOptionAll, "Twitch", "YouTube", "TikTok", "Kick"}, func(selected string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.selectedPlatform = normalizePlatformOption(selected)
		v.currentPage = 0
		v.mu.Unlock()
		v.RefreshQuery()
	})
	v.platformSel.SetSelected(platformOptionAll)

	v.eventTypeSel = widget.NewSelect([]string{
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
	}, func(_ string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.currentPage = 0
		v.mu.Unlock()
		v.RefreshQuery()
	})
	v.eventTypeSel.SetSelected(eventTypeAll)

	v.outcomeSel = widget.NewSelect([]string{
		outcomeLabelAll,
		outcomeLabelSpoken,
		outcomeLabelPassed,
		outcomeLabelDroppedQ,
		outcomeLabelFiltered,
		outcomeLabelMod,
	}, func(_ string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.currentPage = 0
		v.mu.Unlock()
		v.RefreshQuery()
	})
	v.outcomeSel.SetSelected(outcomeLabelAll)

	v.userSearchEntry = NewScrollPassEntry()
	v.userSearchEntry.SetPlaceHolder("Username or user ID...")
	v.userSearchEntry.OnChanged = func(_ string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.currentPage = 0
		v.mu.Unlock()
		v.scheduleSearch()
	}

	v.textSearchEntry = NewScrollPassEntry()
	v.textSearchEntry.SetPlaceHolder("Search message or spoken text...")
	v.textSearchEntry.OnChanged = func(_ string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		v.currentPage = 0
		v.mu.Unlock()
		v.scheduleSearch()
	}

	clearAllBtn := widget.NewButtonWithIcon("Clear All", theme.ContentClearIcon(), func() {
		v.ResetFilters()
	})
	clearAllBtn.Importance = widget.MediumImportance

	refreshBtn := widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		v.refreshSessionDropdown()
		v.RefreshQuery()
	})
	refreshBtn.Importance = widget.HighImportance

	sessionControls := container.NewBorder(nil, nil, nil, newPaddingBox(8, 0, 0, 0, newBorderedControl(v.multiSessionBtn)), newBorderedControl(v.sessionSel))

	searchFields := container.NewGridWithColumns(2,
		newPaddingBox(0, 0, 8, 0, container.NewBorder(nil, nil, newFixedFilterLabel(76, "User / ID:"), nil, v.userSearchEntry)),
		container.NewBorder(nil, nil, newFixedFilterLabel(74, "Message:"), nil, v.textSearchEntry),
	)
	row1 := container.NewBorder(
		nil,
		nil,
		nil,
		newPaddingBox(8, 0, 0, 0, container.NewHBox(clearAllBtn, newPaddingBox(6, 0, 0, 0, refreshBtn))),
		searchFields,
	)

	row2 := container.NewGridWithColumns(4,
		newPaddingBox(0, 0, 10, 0, container.NewBorder(nil, nil, newFixedFilterLabel(72, "Session:"), nil, sessionControls)),
		newPaddingBox(0, 0, 10, 0, container.NewBorder(nil, nil, newFixedFilterLabel(76, "Platform:"), nil, newBorderedControl(v.platformSel))),
		newPaddingBox(0, 0, 10, 0, container.NewBorder(nil, nil, newFixedFilterLabel(92, "Event Type:"), nil, newBorderedControl(v.eventTypeSel))),
		container.NewBorder(nil, nil, newFixedFilterLabel(90, "TTS Status:"), nil, newBorderedControl(v.outcomeSel)),
	)

	dateControls := container.NewHBox(
		newFixedFilterLabel(52, "Date:"),
		newBorderedControl(v.datePresetSel),
		newPaddingBox(6, 0, 0, 0, newBorderedControl(v.fromDateBtn)),
		newPaddingBox(6, 0, 0, 0, newBorderedControl(v.toDateBtn)),
	)

	row3 := container.NewBorder(
		nil,
		nil,
		container.NewHBox(v.hideBotsCheck, v.showSummaryCheck, v.showSTTCheck, v.liveTailCheck, newPaddingBox(18, 0, 0, 0, dateControls)),
		nil,
	)

	return NewRowCard(row1), container.NewStack(NewSubgroupBox(container.NewVBox(
		row2,
		newPaddingBox(0, 4, 0, 0, row3),
	)))
}

func (v *LogsView) refreshSessionDropdown() {
	if v.sessionSel == nil {
		return
	}
	var sessions []eventlog.StreamSession
	if v.session != nil && v.session.EventLogger() != nil {
		sList, err := v.session.EventLogger().ListSessions(context.Background(), 25)
		if err == nil {
			sessions = sList
		}
	}

	options := []string{sessionOptionAll, sessionOptionLatest, sessionOptionMulti}
	newMap := map[string]int64{
		sessionOptionAll:    sessionIDAll,
		sessionOptionLatest: sessionIDLatest,
		sessionOptionMulti:  sessionIDMulti,
	}

	activeSID := int64(0)
	if v.session != nil {
		activeSID = v.session.ActiveSessionID()
	}

	latestSID := activeSID
	if latestSID <= 0 && len(sessions) > 0 {
		latestSID = sessions[0].ID
	}
	v.mu.Lock()
	v.latestSessionID = latestSID
	multiCount := len(v.selectedSessionIDs)
	v.mu.Unlock()

	for _, s := range sessions {
		durStr := ""
		endStr := "LIVE"
		if !s.EndedAt.IsZero() {
			endStr = s.EndedAt.Local().Format("15:04")
			dur := s.EndedAt.Sub(s.StartedAt).Round(time.Minute)
			durStr = fmt.Sprintf(" (%s)", dur)
		} else if s.ID == activeSID {
			endStr = "LIVE NOW"
		}
		platStr := strings.Join(s.Platforms, "/")
		if platStr == "" {
			platStr = "Stream"
		}
		label := fmt.Sprintf("#%d: %s %s–%s%s", s.ID, platStr, s.StartedAt.Local().Format("01/02 15:04"), endStr, durStr)
		if s.ID == activeSID {
			label = "• " + label
		}
		options = append(options, label)
		newMap[label] = s.ID
	}

	v.sessionMap = newMap
	v.sessionSel.Options = options
	selectedLabel := sessionOptionAll
	if multiCount > 0 {
		selectedLabel = sessionOptionMulti
	} else {
		for lbl, id := range v.sessionMap {
			if id == v.selectedSessionID {
				selectedLabel = lbl
				break
			}
		}
	}
	prevInit := v.initializing
	v.initializing = true
	v.sessionSel.SetSelected(selectedLabel)
	v.initializing = prevInit
	v.sessionSel.Refresh()
}

// SetSelectedSessions configures the search filter to match one or more specific session IDs.
func (v *LogsView) SetSelectedSessions(ids []int64) {
	var clean []int64
	for _, id := range ids {
		if id > 0 && !slices.Contains(clean, id) {
			clean = append(clean, id)
		}
	}
	v.mu.Lock()
	switch len(clean) {
	case 0:
		v.selectedSessionIDs = nil
		v.selectedSessionID = sessionIDAll
	case 1:
		v.selectedSessionIDs = nil
		v.selectedSessionID = clean[0]
	default:
		v.selectedSessionIDs = clean
		v.selectedSessionID = sessionIDMulti
	}
	v.currentPage = 0
	v.mu.Unlock()

	if v.multiSessionBtn != nil {
		if len(clean) > 1 {
			v.multiSessionBtn.SetText(fmt.Sprintf("Multi (%d)", len(clean)))
		} else {
			v.multiSessionBtn.SetText("Multi")
		}
	}
	v.refreshSessionDropdown()
	v.RefreshQuery()
}

func (v *LogsView) showMultiSessionDialog() {
	var sessions []eventlog.StreamSession
	if v.session != nil && v.session.EventLogger() != nil {
		if sList, err := v.session.EventLogger().ListSessions(context.Background(), 50); err == nil {
			sessions = sList
		}
	}

	activeSID := int64(0)
	if v.session != nil {
		activeSID = v.session.ActiveSessionID()
	}

	optLabels := make([]string, 0, len(sessions))
	labelToID := make(map[string]int64, len(sessions))
	var preSelected []string

	v.mu.Lock()
	currentMulti := slices.Clone(v.selectedSessionIDs)
	currentSingle := v.selectedSessionID
	v.mu.Unlock()

	for _, s := range sessions {
		endStr := "LIVE"
		durStr := ""
		if !s.EndedAt.IsZero() {
			endStr = s.EndedAt.Local().Format("15:04")
			dur := s.EndedAt.Sub(s.StartedAt).Round(time.Minute)
			durStr = fmt.Sprintf(" (%s)", dur)
		} else if s.ID == activeSID {
			endStr = "LIVE NOW"
		}
		platStr := strings.Join(s.Platforms, "/")
		if platStr == "" {
			platStr = "Stream"
		}
		label := fmt.Sprintf("#%d: %s %s–%s%s", s.ID, platStr, s.StartedAt.Local().Format("01/02 15:04"), endStr, durStr)
		if s.ID == activeSID {
			label = "• " + label
		}
		optLabels = append(optLabels, label)
		labelToID[label] = s.ID
		if slices.Contains(currentMulti, s.ID) || (len(currentMulti) == 0 && currentSingle == s.ID) {
			preSelected = append(preSelected, label)
		}
	}

	checkGroup := widget.NewCheckGroup(optLabels, nil)
	checkGroup.SetSelected(preSelected)

	selectAllBtn := widget.NewButton("Select All", func() {
		checkGroup.SetSelected(optLabels)
	})
	clearBtn := widget.NewButton("Clear", func() {
		checkGroup.SetSelected(nil)
	})

	scrollBox := container.NewVScroll(checkGroup)
	scrollBox.SetMinSize(fyne.NewSize(420, 260))

	content := container.NewBorder(
		container.NewHBox(widget.NewLabel("Choose one or more stream sessions:"), selectAllBtn, clearBtn),
		nil,
		nil,
		nil,
		scrollBox,
	)

	dialog.ShowCustomConfirm("Select Stream Sessions", "Apply", "Cancel", content, func(ok bool) {
		if !ok {
			v.refreshSessionDropdown()
			return
		}
		var chosen []int64
		for _, lbl := range checkGroup.Selected {
			if id, exists := labelToID[lbl]; exists && id > 0 {
				chosen = append(chosen, id)
			}
		}
		v.SetSelectedSessions(chosen)
	}, v.window)
}

func (v *LogsView) resolveSessionID(selectedID int64) int64 {
	if selectedID != sessionIDLatest {
		return selectedID
	}
	if v.session != nil {
		if active := v.session.ActiveSessionID(); active > 0 {
			return active
		}
	}
	v.mu.Lock()
	latest := v.latestSessionID
	v.mu.Unlock()
	if latest > 0 {
		return latest
	}
	if v.session != nil && v.session.EventLogger() != nil {
		if sList, err := v.session.EventLogger().ListSessions(context.Background(), 1); err == nil && len(sList) > 0 {
			v.mu.Lock()
			v.latestSessionID = sList[0].ID
			v.mu.Unlock()
			return sList[0].ID
		}
	}
	return 0
}

func (v *LogsView) buildPaginationBar() *fyne.Container {
	v.filterToggleBtn = widget.NewButton("> Filters", func() {
		v.filtersExpanded = !v.filtersExpanded
		if v.filtersExpanded {
			v.filterToggleBtn.SetText("v Filters")
			if v.filterDrawer != nil {
				v.filterDrawer.Show()
			}
		} else {
			v.filterToggleBtn.SetText("> Filters")
			if v.filterDrawer != nil {
				v.filterDrawer.Hide()
			}
		}
	})

	v.summaryLabel = widget.NewLabelWithStyle("0 matching events", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.hoverInfoLabel = v.newHoverCellLabel(logsIconLegendText, "", fyne.TextStyle{})
	v.hoverInfoLabel.Alignment = fyne.TextAlignCenter
	v.hoverInfoLabel.textColor = color.NRGBA{R: 0xDD, G: 0xE7, B: 0xF2, A: 0xFF}
	v.hoverInfoLabel.textSize = 13.5
	v.hoverInfoLabel.innerPad = chatBaseInnerPadding()

	v.pageSizeSel = widget.NewSelect(logsPageSizeOptions, func(selected string) {
		if v.initializing {
			return
		}
		newSize := parseLogsPageSize(selected)
		v.mu.Lock()
		v.pageSize = newSize
		v.currentPage = 0
		v.scrolledFromTop = false
		v.pendingScrollToLive = true
		v.mu.Unlock()
		v.scrollToLiveEdge()
		v.RefreshQuery()
	})
	prevInit := v.initializing
	v.initializing = true
	v.pageSizeSel.SetSelected(formatLogsPageSize(v.effectivePageSize()))
	v.initializing = prevInit
	pageSizeSpacer := canvas.NewRectangle(color.Transparent)
	pageSizeSpacer.SetMinSize(fyne.NewSize(120, 1))
	pageSizeCtrl := newBorderedControl(container.NewStack(pageSizeSpacer, v.pageSizeSel))

	v.pageInfoLabel = widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	v.pageInfoLabel.Hide()

	v.prevPageBtn = widget.NewButtonWithIcon("Prev", theme.NavigateBackIcon(), func() {
		v.mu.Lock()
		if v.currentPage > 0 {
			v.currentPage--
		}
		v.scrolledFromTop = false
		v.pendingScrollToLive = true
		v.mu.Unlock()
		v.scrollToLiveEdge()
		v.RefreshQuery()
	})
	v.prevPageBtn.Disable()

	v.nextPageBtn = widget.NewButtonWithIcon("Next", theme.NavigateNextIcon(), func() {
		v.mu.Lock()
		v.currentPage++
		v.liveTail = false
		v.scrolledFromTop = false
		v.pendingScrollToLive = true
		v.mu.Unlock()
		if v.liveTailCheck != nil {
			v.liveTailCheck.SetChecked(false)
		}
		v.scrollToLiveEdge()
		v.RefreshQuery()
	})
	v.nextPageBtn.Disable()

	leftBox := container.NewHBox(v.filterToggleBtn, widget.NewSeparator(), v.summaryLabel)
	navBox := container.NewHBox(pageSizeCtrl, widget.NewSeparator(), v.prevPageBtn, v.pageInfoLabel, v.nextPageBtn)
	return container.NewBorder(nil, widget.NewSeparator(), leftBox, navBox, v.hoverInfoLabel)
}

func (v *LogsView) buildTableHeader() fyne.CanvasObject {
	headerBg := canvas.NewRectangle(colorSlateSurface)
	bottomBorder := canvas.NewRectangle(colorSlateBorder)
	bottomBorder.SetMinSize(fyne.NewSize(1, 1))

	colHdr := func(title string, align fyne.TextAlign) *widget.Label {
		lbl := widget.NewLabelWithStyle(title, align, fyne.TextStyle{Bold: true})
		lbl.Truncation = fyne.TextTruncateEllipsis
		return lbl
	}

	v.headerLayout = &logTableLayout{
		getWidth: v.currentTableWidth,
		getScale: v.chatScaleFactor,
		getOpts:  v.effectiveColumnOpts,
		isHeader: true,
	}
	cols := container.New(v.headerLayout,
		colHdr("Time", fyne.TextAlignLeading),
		colHdr("Service", fyne.TextAlignCenter),
		colHdr("User", fyne.TextAlignLeading),
		colHdr("Message", fyne.TextAlignLeading),
		colHdr("TTS Status", fyne.TextAlignCenter),
	)
	v.headerRowCols = cols
	v.tableHeaderThemeOverride = container.NewThemeOverride(cols, NewScaledChatTheme(min(v.chatScaleFactor(), 1.0)))

	return container.NewStack(
		headerBg,
		container.NewBorder(nil, bottomBorder, nil, nil, v.tableHeaderThemeOverride),
	)
}

// ResetFilters clears all active search filters and restores Live Tail mode.
func (v *LogsView) ResetFilters() {
	v.initializing = true
	v.selectedSessionID = sessionIDAll
	v.selectedSessionIDs = nil
	if v.sessionSel != nil {
		v.sessionSel.SetSelected(sessionOptionAll)
	}
	if v.multiSessionBtn != nil {
		v.multiSessionBtn.SetText("Multi")
	}
	v.setDateRange(nil, nil)
	if v.datePresetSel != nil {
		v.datePresetSel.SetSelected(datePresetAllTime)
	}
	if v.platformSel != nil {
		v.platformSel.SetSelected(platformOptionAll)
	}
	if v.eventTypeSel != nil {
		v.eventTypeSel.SetSelected(eventTypeAll)
	}
	if v.outcomeSel != nil {
		v.outcomeSel.SetSelected(outcomeLabelAll)
	}
	if v.userSearchEntry != nil {
		v.userSearchEntry.SetText("")
	}
	if v.textSearchEntry != nil {
		v.textSearchEntry.SetText("")
	}
	if v.liveTailCheck != nil {
		v.liveTailCheck.SetChecked(true)
	}
	if v.hideBotsCheck != nil {
		v.hideBotsCheck.SetChecked(true)
	}
	if v.showSummaryCheck != nil {
		v.showSummaryCheck.SetChecked(true)
	}
	if v.showSTTCheck != nil {
		v.showSTTCheck.SetChecked(false)
	}
	v.mu.Lock()
	v.activePreset = nil
	v.selectedPlatform = ""
	v.liveTail = true
	v.hideBots = true
	v.showSummary = true
	v.showSTT = false
	v.currentPage = 0
	v.mu.Unlock()
	v.initializing = false

	v.RefreshQuery()
}

func normalizePlatformOption(opt string) string {
	clean := strings.ToLower(strings.TrimSpace(opt))
	switch clean {
	case "", "all", strings.ToLower(platformOptionAll):
		return ""
	default:
		return clean
	}
}

func (v *LogsView) setDateRange(from, to *time.Time) {
	v.mu.Lock()
	v.fromDate = from
	v.toDate = to
	v.mu.Unlock()

	if v.fromDateBtn != nil {
		if from == nil || from.IsZero() {
			v.fromDateBtn.SetText("From: Any")
		} else {
			v.fromDateBtn.SetText("From: " + from.Format("2006-01-02 15:04:05"))
		}
	}
	if v.toDateBtn != nil {
		if to == nil || to.IsZero() {
			v.toDateBtn.SetText("To: Any")
		} else {
			v.toDateBtn.SetText("To: " + to.Format("2006-01-02 15:04:05"))
		}
	}
}

func (v *LogsView) currentFilter() eventlog.QueryFilter {
	v.mu.Lock()
	from := v.fromDate
	to := v.toDate
	page := v.currentPage
	hideBots := v.hideBots
	showSTT := v.showSTT
	selectedSession := v.selectedSessionID
	multiSessions := slices.Clone(v.selectedSessionIDs)
	plat := v.selectedPlatform
	var presetCopy *config.LiveLogPreset
	if v.activePreset != nil {
		cp := *v.activePreset
		presetCopy = &cp
	}
	v.mu.Unlock()

	sessionID := int64(0)
	if len(multiSessions) == 0 {
		sessionID = v.resolveSessionID(selectedSession)
	}

	limit := v.effectivePageSize()

	if presetCopy != nil {
		var excludedUsers []string
		if presetCopy.HideBots {
			var cfg *config.Config
			if v.session != nil {
				cfg = v.session.Config()
			}
			excludedUsers = v.excludedBotUsers(cfg)
		}
		f := eventlog.FilterFromPreset(*presetCopy, sessionID, excludedUsers, limit)
		if len(multiSessions) > 0 {
			f.SessionID = 0
			f.SessionIDs = multiSessions
		}
		f.From = from
		f.To = to
		f.Offset = page * limit
		f.SkipSummary = page > 0
		return f
	}

	if v.platformSel != nil {
		plat = normalizePlatformOption(v.platformSel.Selected)
	}

	kindFilter := ""
	if v.eventTypeSel != nil {
		switch v.eventTypeSel.Selected {
		case eventTypeChatOnly:
			kindFilter = "chat"
		case eventTypeAlertsOnly:
			kindFilter = "alerts"
		case eventTypeFollows:
			kindFilter = "follow"
		case eventTypeSubs:
			kindFilter = "sub"
		case eventTypeCheers:
			kindFilter = "cheer"
		case eventTypeRaids:
			kindFilter = "raid"
		case eventTypeRedemptions:
			kindFilter = "redemption"
		case eventTypeModeration:
			kindFilter = "moderation"
		case eventTypeSTT:
			kindFilter = "stt"
		}
	}

	mode := eventlog.FilterOutcomeAll
	if v.outcomeSel != nil {
		switch v.outcomeSel.Selected {
		case outcomeLabelSpoken:
			mode = eventlog.FilterOutcomeSpokenOnly
		case outcomeLabelPassed:
			mode = eventlog.FilterOutcomePassedFilters
		case outcomeLabelDroppedQ:
			mode = eventlog.FilterOutcomeDroppedQueue
		case outcomeLabelFiltered:
			mode = eventlog.FilterOutcomeFilteredOut
		case outcomeLabelMod:
			mode = eventlog.FilterOutcomeModeration
		}
	}

	userQ := ""
	if v.userSearchEntry != nil {
		userQ = strings.TrimSpace(v.userSearchEntry.GetText())
	}
	textQ := ""
	if v.textSearchEntry != nil {
		textQ = strings.TrimSpace(v.textSearchEntry.GetText())
	}

	var excludedUsers []string
	if hideBots {
		var cfg *config.Config
		if v.session != nil {
			cfg = v.session.Config()
		}
		excludedUsers = v.excludedBotUsers(cfg)
	}

	return eventlog.QueryFilter{
		SessionID:     sessionID,
		SessionIDs:    multiSessions,
		From:          from,
		To:            to,
		Platform:      plat,
		KindFilter:    kindFilter,
		UserQuery:     userQ,
		TextQuery:     textQ,
		OutcomeMode:   mode,
		HideBots:      hideBots,
		ShowSTT:       showSTT,
		ExcludedUsers: excludedUsers,
		Limit:         limit,
		Offset:        page * limit,
		SkipSummary:   page > 0,
	}
}

// scheduleSearch debounces rapid keystrokes in the user and message search fields
// before running an asynchronous database query off the UI thread.
func (v *LogsView) scheduleSearch() {
	v.mu.Lock()
	v.querySeq++
	if v.searchTimer != nil {
		v.searchTimer.Stop()
	}
	if v.queryCancel != nil {
		v.queryCancel()
		v.queryCancel = nil
	}
	v.searchTimer = time.AfterFunc(searchDebounceDuration, func() {
		v.runAsyncQuery()
	})
	v.mu.Unlock()
}

func (v *LogsView) runAsyncQuery() {
	filter := v.currentFilter()

	v.mu.Lock()
	if v.queryCancel != nil {
		v.queryCancel()
	}
	if v.loadMoreCancel != nil {
		v.loadMoreCancel()
		v.loadMoreCancel = nil
	}
	v.loadingMore = false
	v.loadedOlderChunks = false
	v.scrolledFromTop = false
	v.pendingScrollToLive = true
	v.querySeq++
	seq := v.querySeq
	ctx, cancel := context.WithCancel(context.Background())
	v.queryCancel = cancel
	v.mu.Unlock()

	defer cancel()

	var res *eventlog.QueryResult
	if v.session != nil && v.session.EventLogger() != nil {
		r, err := v.session.EventLogger().Query(ctx, filter)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("LogsView async query failed (platform=%q, session=%d): %v", filter.Platform, filter.SessionID, err)
			}
			return
		}
		res = r
	}
	if res == nil {
		res = &eventlog.QueryResult{}
	}

	v.mu.Lock()
	if ctx.Err() != nil || v.querySeq != seq {
		v.mu.Unlock()
		return
	}
	v.entries = res.Entries
	v.totalCount = res.TotalCount
	v.lastExcludedUsers = slices.Clone(filter.ExcludedUsers)
	if !filter.SkipSummary {
		v.summary = res.Summary
	}
	v.mu.Unlock()

	fyne.Do(func() {
		v.renderEntries()
	})
}

// RefreshQuery executes the current QueryFilter against the session's EventLogger and updates the UI.
func (v *LogsView) RefreshQuery() {
	v.refreshQueryWithFilter(v.currentFilter(), 0)
}

func (v *LogsView) refreshQueryWithFilter(filter eventlog.QueryFilter, reservedSeq uint64) {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	if reservedSeq > 0 && v.querySeq != reservedSeq {
		v.mu.Unlock()
		return
	}
	if v.searchTimer != nil {
		v.searchTimer.Stop()
		v.searchTimer = nil
	}
	if v.toastTimer != nil {
		v.toastTimer.Stop()
		v.toastTimer = nil
	}
	v.toastSeq++
	if v.logStyleEd != nil {
		v.logStyleEd.Close()
	}
	v.stopRenderTimerLocked()
	if v.queryCancel != nil {
		v.queryCancel()
		v.queryCancel = nil
	}
	if v.loadMoreCancel != nil {
		v.loadMoreCancel()
		v.loadMoreCancel = nil
	}
	v.loadingMore = false
	v.loadedOlderChunks = false
	v.scrolledFromTop = false
	v.pendingScrollToLive = true
	var seq uint64
	if reservedSeq > 0 {
		seq = reservedSeq
	} else {
		v.querySeq++
		seq = v.querySeq
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.queryCancel = cancel
	v.mu.Unlock()
	defer cancel()

	var res *eventlog.QueryResult
	if v.session != nil && v.session.EventLogger() != nil {
		r, err := v.session.EventLogger().Query(ctx, filter)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("LogsView query failed (platform=%q, session=%d): %v", filter.Platform, filter.SessionID, err)
		} else if r != nil {
			res = r
		}
	}
	if ctx.Err() != nil {
		return
	}
	if res == nil {
		res = &eventlog.QueryResult{}
	}

	v.mu.Lock()
	if v.closed || v.querySeq != seq {
		v.mu.Unlock()
		return
	}
	v.entries = res.Entries
	v.totalCount = res.TotalCount
	v.lastExcludedUsers = slices.Clone(filter.ExcludedUsers)
	if !filter.SkipSummary {
		v.summary = res.Summary
	}
	v.mu.Unlock()

	fyne.Do(func() {
		v.mu.Lock()
		stale := v.closed || v.querySeq != seq
		v.mu.Unlock()
		if stale {
			return
		}
		v.renderEntries()
	})
}

func (v *LogsView) subscribeLiveTail() {
	v.Close()
	v.mu.Lock()
	v.closed = false
	v.mu.Unlock()
	if v.session == nil {
		return
	}

	if v.session.EventLogger() != nil {
		unsub := v.session.EventLogger().Subscribe(func(ev eventlog.LiveUpdate) {
			if ev.Kind == eventlog.LiveUpdateReset {
				v.mu.Lock()
				closed := v.closed
				v.mu.Unlock()
				if closed {
					return
				}
				fyne.Do(func() {
					v.mu.Lock()
					closedNow := v.closed
					builtNow := v.subTabs != nil || v.zeroChrome
					v.mu.Unlock()
					if closedNow {
						return
					}
					var filter eventlog.QueryFilter
					var resetSeq uint64
					if builtNow {
						filter = v.currentFilter()
						v.mu.Lock()
						if v.closed {
							v.mu.Unlock()
							return
						}
						v.querySeq++
						resetSeq = v.querySeq
						v.mu.Unlock()
					}
					v.runCoalesceTask(func() {
						if builtNow {
							v.refreshQueryWithFilter(filter, resetSeq)
						}
						v.refreshMaintenanceWidgets(false)
					})
				})
				return
			}
			if ev.Kind == eventlog.LiveUpdateAppend && ev.Entry != nil && ev.Entry.SessionID > 0 {
				v.mu.Lock()
				prevLatest := v.latestSessionID
				selectedMode := v.selectedSessionID
				if ev.Entry.SessionID > v.latestSessionID {
					v.latestSessionID = ev.Entry.SessionID
				}
				newLatest := v.latestSessionID
				v.mu.Unlock()

				if newLatest != prevLatest {
					fyne.Do(func() {
						v.refreshSessionDropdown()
					})
					if selectedMode == sessionIDLatest {
						v.RefreshQuery()
						return
					}
				}
			}

			v.mu.Lock()
			isLive := v.liveTail && v.currentPage == 0
			v.mu.Unlock()
			if !isLive {
				return
			}

			filter := v.currentFilter()

			switch ev.Kind {
			case eventlog.LiveUpdateAppend:
				if ev.Entry == nil || !entryMatchesFilter(*ev.Entry, filter) {
					return
				}
				v.mu.Lock()
				v.entries = append([]eventlog.Entry{*ev.Entry}, v.entries...)
				trimLimit := max(maxLiveTailRows, filter.Limit)
				if !v.loadedOlderChunks && !v.scrolledFromTop && len(v.entries) > trimLimit {
					v.entries = v.entries[:trimLimit]
				}
				if !v.scrolledFromTop {
					v.pendingScrollToLive = true
				}
				v.totalCount++
				if !filter.SkipSummary {
					v.summary.AddEntry(*ev.Entry)
				}
				v.mu.Unlock()

				v.scheduleLiveRender()

			case eventlog.LiveUpdateOutcome:
				v.mu.Lock()
				tabActive := v.tabActive && !v.closed
				updated := false
				for i := range v.entries {
					if v.entries[i].ID == ev.EventID {
						v.entries[i].Spoken = ev.Update.Spoken
						v.entries[i].Outcome = ev.Update.Outcome
						v.entries[i].OutcomeDetail = ev.Update.OutcomeDetail
						if ev.Update.Speed > 0 {
							v.entries[i].Speed = ev.Update.Speed
						}
						v.entries[i].UpdatedAt = ev.Update.UpdatedAt
						updated = true
						break
					}
				}
				if !tabActive {
					v.renderDirty = true
					if filter.OutcomeMode != "" && filter.OutcomeMode != eventlog.FilterOutcomeAll {
						v.queryDirty = true
					}
					v.mu.Unlock()
					return
				}
				v.mu.Unlock()

				if updated {
					// If an outcome filter is active (e.g. Spoken Only), re-run query so newly spoken items appear
					if filter.OutcomeMode != "" && filter.OutcomeMode != eventlog.FilterOutcomeAll {
						v.RefreshQuery()
						return
					}
					v.scheduleLiveRender()
				} else if filter.OutcomeMode == eventlog.FilterOutcomeSpokenOnly || filter.OutcomeMode == eventlog.FilterOutcomeDroppedQueue {
					v.RefreshQuery()
				}

			case eventlog.LiveUpdateUpdate:
				v.mu.Lock()
				tabActive := v.tabActive && !v.closed
				updated := false
				for i := range v.entries {
					if v.entries[i].ID == ev.EventID {
						v.entries[i].RawText = ev.Content.RawText
						v.entries[i].TranslatedText = ev.Content.TranslatedText
						v.entries[i].SourceLang = ev.Content.SourceLang
						v.entries[i].OutcomeDetail = ev.Content.OutcomeDetail
						v.entries[i].UpdatedAt = ev.Content.UpdatedAt
						updated = true
						break
					}
				}
				if !tabActive {
					v.renderDirty = true
					if filter.TextQuery != "" {
						v.queryDirty = true
					}
					v.mu.Unlock()
					return
				}
				v.mu.Unlock()

				if updated {
					if filter.TextQuery != "" {
						v.RefreshQuery()
						return
					}
					v.scheduleLiveRender()
				} else if filter.TextQuery != "" {
					v.RefreshQuery()
				}
			}
		})

		v.mu.Lock()
		v.unsubLive = unsub
		v.mu.Unlock()
	}

	unsubHeld := v.session.SubscribeHeldMessages(func() {
		fyne.Do(func() {
			v.renderHeldQueue()
		})
	})
	v.mu.Lock()
	v.unsubHeld = unsubHeld
	v.mu.Unlock()
}

func entryMatchesFilter(e eventlog.Entry, f eventlog.QueryFilter) bool {
	return eventlog.EntryMatchesFilter(e, f)
}

func (v *LogsView) maybeLoadMoreOnScroll(pos fyne.Position) {
	if v == nil || v.listScroll == nil || v.listBox == nil {
		return
	}
	v.mu.Lock()
	canLoad := v.zeroChrome && !v.closed && !v.loadingMore && len(v.entries) < v.totalCount
	v.mu.Unlock()
	if !canLoad {
		return
	}

	scrollUp := v.isScrollUp()
	viewportH := v.listScroll.Size().Height
	contentH := v.listBox.Size().Height
	if contentH <= 0 {
		contentH = v.listBox.MinSize().Height
	}
	if viewportH <= 0 || contentH <= viewportH {
		return
	}
	if scrollUp {
		if pos.Y <= liveLogScrollThresholdPx {
			v.loadMoreOlderEntriesAsync()
		}
	} else if pos.Y+viewportH >= contentH-liveLogScrollThresholdPx {
		v.loadMoreOlderEntriesAsync()
	}
}

func (v *LogsView) loadMoreOlderEntriesAsync() {
	if v == nil || v.session == nil || v.session.EventLogger() == nil {
		return
	}

	v.mu.Lock()
	if v.closed || !v.zeroChrome || v.loadingMore || len(v.entries) >= v.totalCount {
		v.mu.Unlock()
		return
	}
	v.loadingMore = true
	if v.loadMoreCancel != nil {
		v.loadMoreCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.loadMoreCancel = cancel
	seq := v.querySeq
	offset := len(v.entries)
	v.renderWG.Add(1)
	v.mu.Unlock()

	go v.loadMoreOlderEntries(ctx, cancel, seq, offset)
}

func (v *LogsView) loadMoreOlderEntries(ctx context.Context, cancel context.CancelFunc, seq uint64, offset int) {
	defer cancel()
	defer v.renderWG.Done()

	filter := v.currentFilter()
	filter.Limit = liveLogChunkSize
	filter.Offset = offset
	filter.SkipSummary = true

	var res *eventlog.QueryResult
	var err error
	if v.session != nil && v.session.EventLogger() != nil {
		res, err = v.session.EventLogger().Query(ctx, filter)
	}

	v.mu.Lock()
	if v.querySeq == seq {
		v.loadingMore = false
		v.loadMoreCancel = nil
	}
	if err != nil || ctx.Err() != nil || v.closed || v.querySeq != seq {
		v.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			log.Printf("LogsView load-more query failed (offset=%d): %v", offset, err)
		}
		return
	}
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
	v.mu.Unlock()

	fyne.Do(func() {
		v.mu.Lock()
		closed := v.closed || v.querySeq != seq
		v.mu.Unlock()
		if closed {
			return
		}
		scrollUp := v.isScrollUp()
		var oldH float32
		if scrollUp && v.listBox != nil {
			uiRenderMu.Lock()
			oldH = v.listBox.MinSize().Height
			uiRenderMu.Unlock()
		}
		v.renderEntries()
		if scrollUp && appended > 0 && v.listBox != nil && v.listScroll != nil {
			uiRenderMu.Lock()
			newH := v.listBox.MinSize().Height
			if delta := newH - oldH; delta > 0 {
				v.listScroll.Offset.Y += delta
				v.listScroll.Refresh()
			}
			uiRenderMu.Unlock()
			v.updateVisibleEmotes()
		}
	})
}

// PushInMemoryEntry prepends a synthetic eventlog.Entry directly into the view's live list.
// Used by DashboardView when disk event logging is disabled or unavailable so the dashboard
// still renders using the full LogsView table layout, tooltips, and emote gating.
func (v *LogsView) PushInMemoryEntry(entry eventlog.Entry) {
	if v == nil {
		return
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now()
	}

	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	if entry.ID == "" {
		v.renderCount++
		entry.ID = fmt.Sprintf("inmem-%d-%d", entry.CreatedAt.UnixNano(), v.renderCount)
	}
	v.entries = append([]eventlog.Entry{entry}, v.entries...)
	if len(v.entries) > maxLiveTailRows {
		v.entries = v.entries[:maxLiveTailRows]
	}
	v.totalCount++
	v.summary.AddEntry(entry)
	if !v.scrolledFromTop {
		v.pendingScrollToLive = true
	}
	if !v.tabActive {
		v.renderDirty = true
		v.mu.Unlock()
		return
	}
	v.renderDirty = false
	v.mu.Unlock()

	fyne.Do(func() {
		v.renderEntries()
	})
}

func (v *LogsView) renderEntries() {
	uiRenderMu.Lock()
	defer func() {
		v.mu.Lock()
		v.mu.Unlock() //nolint:staticcheck // establishes happens-before edge after Fyne cache updates
		uiRenderMu.Unlock()
	}()

	if v.listBox == nil {
		return
	}

	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	v.renderDirty = false
	v.renderCount++
	entries := make([]eventlog.Entry, len(v.entries))
	copy(entries, v.entries)
	total := v.totalCount
	page := v.currentPage
	zeroChrome := v.zeroChrome
	loadingMore := v.loadingMore
	loadedOlder := v.loadedOlderChunks
	showSum := v.showSummary
	summary := v.summary.Clone()
	snapToLive := v.pendingScrollToLive
	v.pendingScrollToLive = false
	v.mu.Unlock()

	scrollUp := v.isScrollUp()
	pageSize := v.effectivePageSize()

	v.placeSummaryBannerLocked()
	v.renderHeldQueueLocked()

	if v.summaryLabel != nil {
		if total == 0 || len(entries) == 0 {
			v.summaryLabel.SetText("0 matching events")
		} else {
			offsetBase := page * pageSize
			if zeroChrome {
				offsetBase = 0
			}
			startIdx := offsetBase + 1
			endIdx := startIdx + len(entries) - 1
			v.summaryLabel.SetText(fmt.Sprintf("Showing %d–%d of %d matching events", startIdx, endIdx, total))
		}
	}

	if v.summaryTotalsLabel != nil {
		txt := formatSummaryTotals(summary)
		if showSum && txt != "" {
			v.summaryTotalsLabel.SetText(txt)
			if v.summaryTotalsItemsBox != nil {
				v.summaryTotalsItemsBox.Objects = v.buildSummaryTotalsObjects(summary)
				v.summaryTotalsItemsBox.Refresh()
			}
			if v.summaryTotalsContainer != nil {
				v.summaryTotalsContainer.Show()
				v.summaryTotalsContainer.Refresh()
			}
		} else {
			v.summaryTotalsLabel.SetText("")
			if v.summaryTotalsItemsBox != nil {
				v.summaryTotalsItemsBox.Objects = nil
				v.summaryTotalsItemsBox.Refresh()
			}
			if v.summaryTotalsContainer != nil {
				v.summaryTotalsContainer.Hide()
				v.summaryTotalsContainer.Refresh()
			}
		}
	}

	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	if v.pageInfoLabel != nil {
		if totalPages > 0 {
			v.pageInfoLabel.SetText(fmt.Sprintf("Page %d of %d", page+1, totalPages))
			v.pageInfoLabel.Show()
		} else {
			v.pageInfoLabel.SetText("")
			v.pageInfoLabel.Hide()
		}
	}

	singlePage := page == 0 && total <= pageSize
	if v.prevPageBtn != nil {
		if singlePage {
			v.prevPageBtn.Hide()
		} else {
			v.prevPageBtn.Show()
			if page > 0 {
				v.prevPageBtn.Enable()
			} else {
				v.prevPageBtn.Disable()
			}
		}
	}
	if v.nextPageBtn != nil {
		if singlePage {
			v.nextPageBtn.Hide()
		} else {
			v.nextPageBtn.Show()
			if (page+1)*pageSize < total {
				v.nextPageBtn.Enable()
			} else {
				v.nextPageBtn.Disable()
			}
		}
	}

	v.mu.Lock()
	if v.rowCache == nil {
		v.rowCache = make(map[string]*cachedLogRow)
	}
	v.mu.Unlock()

	newObjects := make([]fyne.CanvasObject, 0, len(entries)+10)
	activeIDs := make(map[string]bool, len(entries))

	if len(entries) == 0 {
		v.mu.Lock()
		clearedRows := make([]*cachedLogRow, 0, len(v.rowCache))
		for _, r := range v.rowCache {
			clearedRows = append(clearedRows, r)
		}
		clear(v.rowCache)
		v.emoteRows = nil
		v.mu.Unlock()
		for _, r := range clearedRows {
			r.setEmotesOnScreen(false)
		}
		if v.listLayout != nil {
			v.listLayout.SetFlushRows(nil)
		}
		s := v.chatScaleFactor()
		padS := chatPaddingScale(s)
		emptyTxt := canvas.NewText("No matching log entries found.", colorLogViewportMutedText)
		emptyTxt.TextStyle = fyne.TextStyle{Italic: true}
		emptyTxt.TextSize = 13 * s
		newObjects = append(newObjects, newPaddingBox(0, 14*padS, 0, 14*padS, container.NewCenter(emptyTxt)))
	} else {
		appendLoadMoreBanner := func() {
			if !zeroChrome || len(entries) == 0 {
				return
			}
			s := v.chatScaleFactor()
			padS := chatPaddingScale(s)
			switch {
			case len(entries) < total && loadingMore:
				lbl := canvas.NewText("Loading older events...", colorLogViewportMutedText)
				lbl.TextSize = 12.5 * s
				newObjects = append(newObjects, newPaddingBox(0, 8*padS, 0, 8*padS, container.NewCenter(lbl)))
			case len(entries) < total:
				btn := widget.NewButton(fmt.Sprintf("Load Older Events (showing %d of %d)", len(entries), total), func() {
					v.loadMoreOlderEntriesAsync()
				})
				btn.Importance = widget.MediumImportance
				newObjects = append(newObjects, newPaddingBox(0, 8*padS, 0, 8*padS, container.NewCenter(btn)))
			case loadedOlder:
				lbl := canvas.NewText(fmt.Sprintf("All %d matching events loaded", len(entries)), colorLogViewportMutedText)
				lbl.TextSize = 12.5 * s
				newObjects = append(newObjects, newPaddingBox(0, 8*padS, 0, 8*padS, container.NewCenter(lbl)))
			}
		}

		if scrollUp {
			appendLoadMoreBanner()
		}

		lastDateKey := ""
		prevGroupKey := ""
		groupIdx := -1
		groupEnabled := v.effectiveGroupMessages()
		flushRows := make(map[fyne.CanvasObject]bool)
		n := len(entries)
		activeStyle := v.effectiveLogStyle()
		var activeEmoteRows []*cachedLogRow
		for displayIdx := range n {
			srcIdx := displayIdx
			if scrollUp {
				srcIdx = n - 1 - displayIdx
			}
			entry := entries[srcIdx]
			activeIDs[entry.ID] = true
			localTime := entry.CreatedAt.Local()
			dateKey := localTime.Format("2006-01-02")
			if dateKey != lastDateKey {
				lastDateKey = dateKey
				prevGroupKey = ""
				newObjects = append(newObjects, v.buildDateSeparatorRow(localTime))
			}

			curGroupKey := ""
			if groupEnabled {
				curGroupKey = entryGroupKey(entry)
			}
			isGrouped := groupEnabled && curGroupKey != "" && curGroupKey == prevGroupKey
			prevGroupKey = curGroupKey

			hasGroupedNext := false
			if groupEnabled && curGroupKey != "" && displayIdx+1 < n {
				nextSrcIdx := displayIdx + 1
				if scrollUp {
					nextSrcIdx = n - 1 - (displayIdx + 1)
				}
				nextEntry := entries[nextSrcIdx]
				nextDateKey := nextEntry.CreatedAt.Local().Format("2006-01-02")
				if nextDateKey == dateKey && entryGroupKey(nextEntry) == curGroupKey {
					hasGroupedNext = true
				}
			}

			if !isGrouped {
				groupIdx++
			}
			targetBg := resolveLogRowColors(groupIdx, entry, activeStyle)

			v.mu.Lock()
			cached, ok := v.rowCache[entry.ID]
			v.mu.Unlock()

			var rowObj fyne.CanvasObject
			var rowRef *cachedLogRow
			if ok && cached != nil && cached.root != nil && cached.grouped == isGrouped &&
				cached.entry.RawText == entry.RawText &&
				cached.entry.TranslatedText == entry.TranslatedText &&
				cached.entry.SourceLang == entry.SourceLang {
				// In-place update of TTS status icon if outcome changed
				if cached.entry.Spoken != entry.Spoken || cached.entry.Outcome != entry.Outcome || cached.entry.OutcomeDetail != entry.OutcomeDetail || cached.entry.Speed != entry.Speed {
					cached.entry = entry
					if cached.rowCols != nil && len(cached.rowCols.Objects) > 4 {
						ttsCell := v.ttsStatusIcons(entry)
						if !activeStyle.ShowStatusIcon {
							ttsCell.Hide()
						}
						cached.ttsStatusCell = ttsCell
						cached.rowCols.Objects[4] = ttsCell
						if cached.rowLayout != nil {
							cached.rowLayout.Invalidate()
						}
						cached.rowCols.Refresh()
					}
				}
				// Update row background (preserving event/platform colors across live ticks)
				if cached.rowBg != nil && cached.rowBg.FillColor != targetBg {
					cached.rowBg.FillColor = targetBg
					cached.rowBg.Refresh()
				}
				if cached.divider != nil {
					if hasGroupedNext {
						if cached.divider.Visible() {
							cached.divider.Hide()
							cached.root.Refresh()
						}
					} else if !cached.divider.Visible() {
						cached.divider.Show()
						cached.root.Refresh()
					}
				}
				rowObj = cached.root
				rowRef = cached
			} else {
				if ok && cached != nil {
					cached.setEmotesOnScreen(false)
				}
				rowObj, rowRef = v.buildLogRowWithRefAndStyle(groupIdx, entry, activeStyle, isGrouped)
				if rowRef != nil && rowRef.divider != nil && hasGroupedNext {
					rowRef.divider.Hide()
				}
				v.mu.Lock()
				v.rowCache[entry.ID] = rowRef
				v.mu.Unlock()
			}
			if isGrouped && rowObj != nil {
				flushRows[rowObj] = true
			}
			if rowRef != nil && rowRef.emoteCell != nil {
				activeEmoteRows = append(activeEmoteRows, rowRef)
			}
			newObjects = append(newObjects, rowObj)
		}
		if v.listLayout != nil {
			v.listLayout.SetFlushRows(flushRows)
		}

		// Prune dead rows from cache
		v.mu.Lock()
		v.emoteRows = activeEmoteRows
		var prunedRows []*cachedLogRow
		for id, r := range v.rowCache {
			if !activeIDs[id] {
				prunedRows = append(prunedRows, r)
				delete(v.rowCache, id)
			}
		}
		v.mu.Unlock()
		for _, r := range prunedRows {
			r.setEmotesOnScreen(false)
		}

		if !scrollUp {
			appendLoadMoreBanner()
		}
	}

	v.listBox.Objects = newObjects
	v.listBox.Refresh()
	if v.listScroll != nil {
		v.listScroll.Refresh()
		if snapToLive {
			if scrollUp {
				v.listScroll.ScrollToBottom()
			} else {
				v.listScroll.ScrollToTop()
			}
		}
	}
	v.updateVisibleEmotes()

	v.mu.Lock()
	stillDirty := v.renderDirty && v.tabActive && !v.closed
	v.mu.Unlock()
	if stillDirty {
		v.scheduleLiveRender()
	}
}

func (v *LogsView) buildDateSeparatorRow(t time.Time) fyne.CanvasObject {
	sepBg := canvas.NewRectangle(color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0xFF})
	accentLine := canvas.NewRectangle(colorRowBorder)
	accentLine.SetMinSize(fyne.NewSize(1, 1))

	dateStr := t.Format("Monday, January 2, 2006")
	lbl := v.newHoverCellLabel(dateStr, t.Format("2006-01-02"), fyne.TextStyle{Bold: true})
	lbl.fullWidth = true

	return container.NewStack(
		sepBg,
		container.NewBorder(nil, accentLine, nil, nil, lbl),
	)
}

func effectiveEventKindForColor(e eventlog.Entry) string {
	if e.Outcome == eventlog.OutcomeHeldForReview {
		return "held_for_review"
	}
	if e.Outcome == eventlog.OutcomeModerationEvent {
		return "moderation"
	}
	return e.Kind
}

func resolveLogRowColors(rowIdx int, e eventlog.Entry, st ws.ChatTTSOverlayStyle) color.Color {
	// Event colors are solid row backgrounds, never tints: an event row always
	// renders its configured color exactly, ahead of platform and zebra styling.
	if st.EventTypeColors {
		effKind := effectiveEventKindForColor(e)
		if accentHex, hasEv := st.EventAccentForPlatform(e.Platform, effKind); hasEv {
			if ac, aOK := parseHexColor(accentHex); aOK {
				return ac
			}
		}
	}
	baseCol, ok := parseHexColor(st.BgColor)
	if !ok {
		baseCol = colorObsidianSlate
	}
	if st.PlatformRowColors {
		if platHex, hasPlat := st.PlatformBgHex(e.Platform); hasPlat {
			if pc, pOK := parseHexColor(platHex); pOK {
				baseCol = pc
			}
		}
	}
	if rowIdx >= 0 && rowIdx%2 == 1 {
		baseCol = color.NRGBA{
			R: uint8(min(255, int(baseCol.R)+6)),
			G: uint8(min(255, int(baseCol.G)+9)),
			B: uint8(min(255, int(baseCol.B)+12)),
			A: baseCol.A,
		}
	}
	return baseCol
}

func resolveLogUserColor(e eventlog.Entry, st ws.ChatTTSOverlayStyle) color.NRGBA {
	hexStr := st.NameColor
	if st.PlatformNameColors {
		if pHex, ok := ws.PlatformNameHex(e.Platform); ok {
			hexStr = pHex
		}
	}
	if st.UseUserNameColors && strings.TrimSpace(e.UserColor) != "" {
		hexStr = e.UserColor
	}
	col, ok := parseHexColor(hexStr)
	if !ok {
		col = color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF}
	}
	return ensureReadableOnDark(col)
}

func logAlertBadgeLabel(e eventlog.Entry) string {
	if e.Outcome == eventlog.OutcomeHeldForReview {
		return "HELD"
	}
	if e.Outcome == eventlog.OutcomeModerationEvent {
		return "MOD"
	}
	if e.Outcome == eventlog.OutcomeSTT {
		return "STT"
	}
	switch strings.ToLower(strings.TrimSpace(e.Kind)) {
	case "gift":
		return "GIFT"
	case "cheer", "bits_powerup", "bits_badge_tier":
		return "CHEER"
	case "superchat", "super_chat", "supersticker", "super_sticker", "charity_donation":
		return "SUPER CHAT"
	case "sub", "resub", "sub_upgrade", "membership":
		return "SUB"
	case "gift_sub", "giftsub", "gift_redemption", "gift_membership":
		return "GIFT SUB"
	case "raid":
		return "RAID"
	case "announcement":
		return "ANNOUNCE"
	case "follow":
		return "FOLLOW"
	case "share":
		return "SHARE"
	case "redemption":
		return "REDEEM"
	case "watch_streak":
		return "STREAK"
	case "like":
		return "LIKE"
	case "moderation":
		return "MOD"
	case "stt":
		return "STT"
	default:
		return ""
	}
}

func logAlertBadge(kind string) (string, badgeTone) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "gift":
		return "GIFT", badgeAmber
	case "cheer", "bits_powerup", "bits_badge_tier":
		return "CHEER", badgeAmber
	case "superchat", "super_chat", "supersticker", "super_sticker", "charity_donation":
		return "SUPER CHAT", badgeEmerald
	case "sub", "resub", "sub_upgrade", "membership":
		return "SUB", badgeSky
	case "gift_sub", "giftsub", "gift_redemption", "gift_membership":
		return "GIFT SUB", badgeSky
	case "raid", "announcement":
		return "RAID", badgeSky
	case "redemption", "held_for_review":
		if strings.EqualFold(strings.TrimSpace(kind), "held_for_review") {
			return "HELD", badgeAmber
		}
		return "REDEEM", badgeEmerald
	case "watch_streak":
		return "STREAK", badgeAmber
	case "follow", "share":
		return "FOLLOW", badgeSlate
	case "like":
		return "LIKE", badgeRose
	case "moderation":
		return "MOD", badgeRose
	case "stt":
		return "STT", badgeSky
	default:
		return "", badgeSlate
	}
}

// SetActiveSpeakingID highlights the currently speaking entry row with an active Speaking status pill
// and restores any previous active row's resting TTS status in place.
func (v *LogsView) SetActiveSpeakingID(entryID string) {
	if v == nil {
		return
	}
	v.mu.Lock()
	prevID := v.activeSpeakingID
	if prevID == entryID {
		v.mu.Unlock()
		return
	}
	v.activeSpeakingID = entryID
	var toRefresh []*cachedLogRow
	if prevID != "" {
		if r := v.rowCache[prevID]; r != nil {
			toRefresh = append(toRefresh, r)
		}
	}
	if entryID != "" {
		if r := v.rowCache[entryID]; r != nil {
			toRefresh = append(toRefresh, r)
		}
	}
	v.mu.Unlock()

	for _, r := range toRefresh {
		if r.rowCols != nil && len(r.rowCols.Objects) > 4 {
			ttsCell := v.ttsStatusIcons(r.entry)
			r.ttsStatusCell = ttsCell
			r.rowCols.Objects[4] = ttsCell
			if r.rowLayout != nil {
				r.rowLayout.Invalidate()
			}
			r.rowCols.Refresh()
		}
	}
}

func (v *LogsView) newHoverPillContainer(pill fyne.CanvasObject, tooltip string, onTap func()) *hoverStatusPillWidget {
	w := &hoverStatusPillWidget{
		pill:    pill,
		tooltip: tooltip,
		onHover: v.showTooltipForObject,
		onTap:   onTap,
	}
	w.ExtendBaseWidget(w)
	return w
}

func (v *LogsView) buildLogRowWithRefAndStyle(rowIdx int, e eventlog.Entry, st ws.ChatTTSOverlayStyle, grouped bool) (fyne.CanvasObject, *cachedLogRow) {
	s := v.chatScaleFactor()
	icS := chatIconScale(s)
	iconSz := fyne.NewSize(20*icS, 20*icS)

	// [0] Time column (HH:MM:SS, never truncated; date is shown on date separator banners)
	localTS := e.CreatedAt.Local().Format("15:04:05")
	timeTip := fmt.Sprintf("Time: %s Local (%s UTC)",
		e.CreatedAt.Local().Format("2006-01-02 15:04:05"),
		e.CreatedAt.UTC().Format("2006-01-02 15:04:05"))
	timeCell := newPaddingBox(4*chatPaddingScale(s), 4*chatPaddingScale(s), 0, 0, v.newTimeCellLabel(localTS, timeTip))

	// [1] Service column & [2] User & Role/Tag icons column (omitted for grouped continuation rows;
	// keep un-hidden empty containers because logTableLayout.Layout calls Show() on non-zero columns).
	var svcCell fyne.CanvasObject
	var userCell fyne.CanvasObject
	if grouped {
		svcCell = container.NewStack()
		userCell = container.NewStack()
	} else {
		// [1] Service column (top-aligned for multi-line rows; respects PlatformBadgeMode: tag/icon/both/off)
		platRes, platTip := entryPlatformIconAndTip(e)
		topPad := canvas.NewRectangle(color.Transparent)
		topPad.SetMinSize(fyne.NewSize(1, 4*s))
		svcMode := strings.ToLower(strings.TrimSpace(st.PlatformBadgeMode))
		var svcInner fyne.CanvasObject
		switch svcMode {
		case "off":
			svcInner = container.NewStack()
		case "tag":
			svcInner = v.newHoverPillContainer(NewScaledPlatformTagPill(e.Platform, s), platTip, nil)
		case "both":
			tagPill := v.newHoverPillContainer(NewScaledPlatformTagPill(e.Platform, s), platTip, nil)
			svcInner = container.NewHBox(v.newHoverIcon(platRes, iconSz, platTip, nil), tagPill)
		default: // "icon"
			svcInner = v.newHoverIcon(platRes, iconSz, platTip, nil)
		}
		svcBox := container.NewVBox(topPad, container.NewCenter(svcInner))
		if svcMode == "off" {
			svcBox.Hide()
		}
		svcCell = svcBox

		// [2] User & Role/Tag icons (plus optional circular user avatar) column
		isEmptySTTUser := (strings.EqualFold(e.Kind, "stt") || e.Outcome == eventlog.OutcomeSTT) &&
			strings.TrimSpace(e.DisplayName) == "" && strings.TrimSpace(e.UserName) == ""
		if isEmptySTTUser {
			userCell = container.NewStack()
		} else {
			displayName := e.DisplayName
			if displayName == "" {
				displayName = e.UserName
			}
			if displayName == "" {
				displayName = "—"
			}

			userTip := "User: " + displayName
			if e.UserName != "" && !strings.EqualFold(e.UserName, displayName) {
				userTip += " (@" + e.UserName + ")"
			}
			if e.UserID != "" {
				userTip += " • ID: " + e.UserID
			}
			if len(e.Roles) > 0 {
				userTip += " • Tags: " + strings.Join(e.Roles, ", ")
			}
			if e.Recipient != "" {
				userTip += " • Recipient: @" + e.Recipient
			}
			if e.ItemName != "" {
				userTip += " • Item: " + e.ItemName
				if e.UnitAmount > 0 {
					userTip += fmt.Sprintf(" (%.0f each)", e.UnitAmount)
				}
			}
			if e.SubTier != "" {
				userTip += " • Tier: " + e.SubTier
			}

			uName := e.UserName
			if uName == "" {
				uName = e.DisplayName
			}
			var onUserTap func()
			if uName != "" && e.Kind != "moderation" && e.Kind != "stt" {
				userTip += " • Click for recent chat, profile & moderation"
				entryCopy := e
				onUserTap = func() {
					v.showUserModerationModal(entryCopy)
				}
			}

			roleIcons := v.userRoleIcons(e)

			userNameLabel := v.newClickableWrappedUserLabel(displayName, userTip, fyne.TextStyle{Bold: true}, onUserTap)
			userNameLabel.SetTextColor(resolveLogUserColor(e, st))
			userTextObj := fyne.CanvasObject(userNameLabel)

			var avWidget *avatarIconWidget
			if st.ShowUserAvatars {
				avKey := strings.ToLower(strings.TrimSpace(e.Platform)) + ":" + strings.ToLower(strings.TrimSpace(uName))
				if uName == "" {
					avKey = strings.ToLower(strings.TrimSpace(e.Platform)) + ":" + strings.ToLower(strings.TrimSpace(displayName))
				}
				var resolveFn func(context.Context) string
				if strings.TrimSpace(e.AvatarURL) == "" && v.session != nil && uName != "" &&
					(strings.EqualFold(e.Platform, "twitch") || strings.EqualFold(e.Platform, "kick")) {
					sess := v.session
					plat := e.Platform
					ch := e.Channel
					usr := uName
					resolveFn = func(ctx context.Context) string {
						return sess.ResolveUserAvatarURL(ctx, plat, ch, usr)
					}
				}
				avWidget = newAvatarIconWidget(nil, iconSz, userTip, v.showTooltipForObject)
				initRes := v.effectiveAvatarCache().Load(avKey, e.AvatarURL, resolveFn, displayName, e.Platform, func(loaded fyne.Resource) {
					avWidget.SetResource(loaded)
				})
				avWidget.mu.Lock()
				avWidget.res = initRes
				avWidget.mu.Unlock()
			}

			switch {
			case len(roleIcons) > 0 && avWidget != nil:
				iconBox := container.NewHBox(roleIcons...)
				userCell = container.New(&userBadgeCellLayout{scale: s, avatarObj: avWidget}, userTextObj, iconBox, avWidget)
			case len(roleIcons) > 0:
				iconBox := container.NewHBox(roleIcons...)
				userCell = container.New(&userBadgeCellLayout{scale: s}, userTextObj, iconBox)
			case avWidget != nil:
				userCell = container.New(&userBadgeCellLayout{scale: s, avatarObj: avWidget}, userTextObj, avWidget)
			default:
				userCell = userTextObj
			}
		}
	}

	// [3] Message column (expanding flex, word-wrapped with inline emote support and translation toggle)
	msgCell := v.buildMessageCellWithStyle(e, s, st)

	// [4] Self-explanatory TTS Status column
	ttsStatusCell := v.ttsStatusIcons(e)
	if !st.ShowStatusIcon {
		ttsStatusCell.Hide()
	}

	rowLayout := &logTableLayout{getWidth: v.currentTableWidth, getScale: v.chatScaleFactor, getOpts: v.effectiveColumnOpts}
	rowCols := container.New(rowLayout,
		timeCell,
		svcCell,
		userCell,
		msgCell,
		ttsStatusCell,
	)
	var rowBody fyne.CanvasObject = rowCols

	bgColor := resolveLogRowColors(rowIdx, e, st)
	rowBg := canvas.NewRectangle(bgColor)
	divider := canvas.NewRectangle(color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0xFF})
	divider.SetMinSize(fyne.NewSize(1, 1))

	root := container.NewStack(
		rowBg,
		container.NewBorder(nil, divider, nil, nil, rowBody),
	)

	cached := &cachedLogRow{
		entry:         e,
		root:          root,
		rowBg:         rowBg,
		divider:       divider,
		rowCols:       rowCols,
		rowLayout:     rowLayout,
		ttsStatusCell: ttsStatusCell,
		emoteCell:     extractEmoteMessageCell(msgCell),
		grouped:       grouped,
	}

	return root, cached
}

func (v *LogsView) isLogTableVisible() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	active := v.tabActive && !v.closed
	v.mu.Unlock()
	if !active {
		return false
	}
	return v.subTabs == nil || v.subTabs.SelectedIndex() == 1
}

func (v *LogsView) updateVisibleEmotes() {
	if v == nil {
		return
	}
	v.mu.Lock()
	if len(v.emoteRows) == 0 {
		v.mu.Unlock()
		return
	}
	rows := slices.Clone(v.emoteRows)
	v.mu.Unlock()

	scroll := v.listScroll
	tableVisible := v.isLogTableVisible() && scroll != nil && scroll.Size().Height > 0
	var viewTop, viewBottom float32
	if tableVisible {
		viewTop = scroll.Offset.Y
		viewBottom = viewTop + scroll.Size().Height
	}

	for _, r := range rows {
		if !tableVisible || r.root == nil {
			r.setEmotesOnScreen(false)
			continue
		}
		pos := r.root.Position()
		sz := r.root.Size()
		onScreen := sz.Height > 0 && (pos.Y+sz.Height) > viewTop && pos.Y < viewBottom
		r.setEmotesOnScreen(onScreen)
	}
}

func (v *LogsView) buildMessageCell(e eventlog.Entry, s float32) fyne.CanvasObject {
	return v.buildMessageCellWithStyle(e, s, v.effectiveLogStyle())
}

func (v *LogsView) buildMessageCellWithStyle(e eventlog.Entry, s float32, st ws.ChatTTSOverlayStyle) fyne.CanvasObject {
	var leadingPills []fyne.CanvasObject
	if alertLabel := logAlertBadgeLabel(e); alertLabel != "" {
		var pill fyne.CanvasObject
		if st.EventTypeColors {
			if accentHex, ok := st.EventAccentForPlatform(e.Platform, effectiveEventKindForColor(e)); ok {
				if ac, aOK := parseHexColor(accentHex); aOK {
					pill = NewScaledCustomBadgePill(alertLabel, ac, s)
				}
			}
		}
		if pill == nil {
			_, alertTone := logAlertBadge(effectiveEventKindForColor(e))
			pill = NewScaledBadgePill(alertLabel, alertTone, s)
		}
		leadingPills = append(leadingPills, pill)
	}

	textCol, ok := parseHexColor(st.TextColor)
	if !ok {
		textCol = colorChromeWhite
	}
	transCol, ok := parseHexColor(st.TransColor)
	if !ok {
		transCol = color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF}
	}

	rawText, ctcpAction, actionPrefixRunes := chat.StripCTCPAction(e.RawText)
	isAction := e.IsAction || ctcpAction
	emotes := e.Emotes
	if actionPrefixRunes > 0 && len(emotes) > 0 {
		emotes = chat.ShiftEmoteSpans(emotes, -actionPrefixRunes, utf8.RuneCountInString(rawText))
	}
	msgStyle := fyne.TextStyle{Italic: isAction}

	hasTranslation := strings.TrimSpace(e.TranslatedText) != ""
	var textBody fyne.CanvasObject

	if !hasTranslation {
		msgTip := ""
		if e.SpokenText != "" && !strings.EqualFold(e.SpokenText, rawText) {
			msgTip = "Spoken as: " + e.SpokenText
		}
		if len(emotes) > 0 {
			ec := newScaledEmoteMessageCell(v.emoteCache, s, v.showTooltipForObject)
			ec.SetTextColor(textCol)
			ec.SetTextStyle(msgStyle)
			ec.SetContent(e.Platform, rawText, emotes, msgTip, "")
			textBody = ec
		} else {
			msgLine := strings.ReplaceAll(strings.TrimSpace(rawText), "\n", " ")
			if msgLine == "" {
				msgLine = fmt.Sprintf("(%s event)", e.Kind)
			}
			msgLbl := v.newWrappedCellLabel(msgLine, msgTip, msgStyle)
			msgLbl.SetTextColor(textCol)
			textBody = msgLbl
		}
	} else {
		v.mu.Lock()
		if v.showOriginalByID == nil {
			v.showOriginalByID = make(map[string]bool)
		}
		showOrig := v.showOriginalByID[e.ID]
		v.mu.Unlock()

		srcLang := e.SourceLang
		if srcLang == "" {
			srcLang = "auto"
		}
		langName := translate.LanguageName(srcLang)
		targetLang := "en"
		if v.session != nil && v.session.Config() != nil {
			targetLang = config.NormalizeTranslationTargetLang(v.session.Config().Translation.TargetLang)
		}

		entryID := e.ID
		entryCopy := e
		toggleTap := func() {
			v.ToggleEntryTranslationView(entryID, entryCopy)
		}

		if showOrig {
			tip := fmt.Sprintf("Showing original %s (%s) • Click to show translation: %s", langName, srcLang, e.TranslatedText)
			if strings.EqualFold(e.Kind, "stt") {
				tip = fmt.Sprintf("Showing original voice transcript (%s) • Click to show translation: %s", langName, e.TranslatedText)
			}
			leadingPills = append(leadingPills, v.newHoverStatusPill("Original", badgeSlate, tip, toggleTap))
			if len(emotes) > 0 {
				ec := newScaledEmoteMessageCell(v.emoteCache, s, v.showTooltipForObject)
				ec.SetTextColor(textCol)
				ec.SetTextStyle(msgStyle)
				ec.SetContent(e.Platform, rawText, emotes, tip, "")
				textBody = ec
			} else {
				origLine := strings.ReplaceAll(strings.TrimSpace(rawText), "\n", " ")
				origLbl := v.newWrappedCellLabel(origLine, tip, msgStyle)
				origLbl.SetTextColor(textCol)
				textBody = origLbl
			}
		} else {
			tip := fmt.Sprintf("Translated from %s (%s → %s) • Click to show original: %s", langName, srcLang, targetLang, rawText)
			transTag := "Translated"
			if strings.EqualFold(e.Kind, "stt") {
				tip = fmt.Sprintf("Voice subtitle translation (%s) • Click to show original: %s", langName, rawText)
			} else if srcLang != "" && !strings.EqualFold(srcLang, "auto") {
				transTag = fmt.Sprintf("%s→%s", strings.ToUpper(srcLang), strings.ToUpper(targetLang))
			}
			leadingPills = append(leadingPills, v.newHoverStatusPill(transTag, badgeSlate, tip, toggleTap))
			transLine := strings.ReplaceAll(strings.TrimSpace(e.TranslatedText), "\n", " ")
			transLbl := v.newWrappedCellLabel(transLine, tip, fyne.TextStyle{Italic: true})
			transLbl.SetTextColor(transCol)
			textBody = transLbl
		}
	}

	if len(leadingPills) > 0 {
		padS := chatPaddingScale(s)
		padL := chatBaseInnerPadding() * padS
		pillSlot := newPaddingBox(padL, 3*padS, 2*padS, 0, container.NewVBox(container.NewHBox(leadingPills...)))
		return container.New(&msgPillBodyLayout{scale: s}, pillSlot, textBody)
	}
	return textBody
}

// ToggleEntryTranslationView flips a translated log row between italicized translated text and original text.
func (v *LogsView) ToggleEntryTranslationView(entryID string, fallbackEntry eventlog.Entry) {
	if entryID == "" {
		return
	}
	v.mu.Lock()
	if v.showOriginalByID == nil {
		v.showOriginalByID = make(map[string]bool)
	}
	v.showOriginalByID[entryID] = !v.showOriginalByID[entryID]
	cached := v.rowCache[entryID]
	v.mu.Unlock()

	s := v.chatScaleFactor()
	if cached != nil && cached.rowCols != nil && len(cached.rowCols.Objects) > 3 {
		entry := cached.entry
		if entry.ID == "" {
			entry = fallbackEntry
		}
		cached.setEmotesOnScreen(false)
		msgCell := v.buildMessageCell(entry, s)
		cached.emoteCell = extractEmoteMessageCell(msgCell)
		cached.rowCols.Objects[3] = msgCell
		if cached.rowLayout != nil {
			cached.rowLayout.Invalidate()
		}
		cached.rowCols.Refresh()
		v.mu.Lock()
		var activeEmoteRows []*cachedLogRow
		for _, r := range v.rowCache {
			if r != nil && r.emoteCell != nil {
				activeEmoteRows = append(activeEmoteRows, r)
			}
		}
		v.emoteRows = activeEmoteRows
		v.mu.Unlock()
		if v.listBox != nil {
			v.listBox.Refresh()
		}
		v.updateVisibleEmotes()
		return
	}
	v.renderEntries()
}

// IsShowingOriginalText reports whether the given log entry ID is currently toggled to display original text.
func (v *LogsView) IsShowingOriginalText(entryID string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.showOriginalByID[entryID]
}

func (v *LogsView) showAssignVoiceDialog(platform, username string) {
	if v.session == nil {
		return
	}
	showQuickAssignDialog(v.window, v.session, platform, username, func(p, u string) {
		if v.onAssignVoice != nil {
			v.onAssignVoice(p, u)
		}
		if v.session.EventLogger() != nil && v.session.EventLogger().IsEnabled() {
			v.RefreshQuery()
		} else {
			v.renderEntries()
		}
	}, v.onStatus)
}

// showDatePickerDialog opens an interactive Calendar Date Picker modal with month/year navigation,
// a 7-column day grid, direct YYYY-MM-DD input, and Today / Clear buttons.
func (v *LogsView) showDatePickerDialog(title string, initial *time.Time, endOfDay bool, onSelect func(*time.Time)) {
	now := time.Now()
	viewDate := now
	if initial != nil && !initial.IsZero() {
		viewDate = initial.Local()
	}

	dateEntry := widget.NewEntry()
	dateEntry.SetPlaceHolder("YYYY-MM-DD")
	if initial != nil && !initial.IsZero() {
		dateEntry.SetText(initial.Local().Format("2006-01-02"))
	}

	timeEntry := widget.NewEntry()
	timeEntry.SetPlaceHolder("HH:MM:SS")
	switch {
	case initial != nil && !initial.IsZero():
		timeEntry.SetText(initial.Local().Format("15:04:05"))
	case endOfDay:
		timeEntry.SetText("23:59:59")
	default:
		timeEntry.SetText("00:00:00")
	}

	monthLabel := widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	gridBox := container.NewGridWithColumns(7)

	var renderCalendar func()
	renderCalendar = func() {
		monthLabel.SetText(viewDate.Format("January 2006"))
		gridBox.Objects = nil

		for _, wd := range []string{"Su", "Mo", "Tu", "We", "Th", "Fr", "Sa"} {
			gridBox.Add(widget.NewLabelWithStyle(wd, fyne.TextAlignCenter, fyne.TextStyle{Bold: true}))
		}

		firstOfMonth := time.Date(viewDate.Year(), viewDate.Month(), 1, 0, 0, 0, 0, now.Location())
		startWeekday := int(firstOfMonth.Weekday())
		daysInMonth := time.Date(viewDate.Year(), viewDate.Month()+1, 0, 0, 0, 0, 0, now.Location()).Day()

		for range startWeekday {
			gridBox.Add(widget.NewLabel(""))
		}

		selectedStr := strings.TrimSpace(dateEntry.Text)
		for day := 1; day <= daysInMonth; day++ {
			d := day
			dayDate := time.Date(viewDate.Year(), viewDate.Month(), d, 0, 0, 0, 0, now.Location())
			dayStr := dayDate.Format("2006-01-02")
			btn := widget.NewButton(strconv.Itoa(d), func() {
				dateEntry.SetText(dayStr)
				renderCalendar()
			})
			if dayStr == selectedStr {
				btn.Importance = widget.HighImportance
			}
			gridBox.Add(btn)
		}
		gridBox.Refresh()
	}

	prevMonthBtn := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
		viewDate = viewDate.AddDate(0, -1, 0)
		renderCalendar()
	})
	nextMonthBtn := widget.NewButtonWithIcon("", theme.NavigateNextIcon(), func() {
		viewDate = viewDate.AddDate(0, 1, 0)
		renderCalendar()
	})

	todayBtn := widget.NewButton("Today", func() {
		viewDate = time.Now()
		dateEntry.SetText(viewDate.Format("2006-01-02"))
		renderCalendar()
	})
	nowBtn := widget.NewButton("Now", func() {
		viewDate = time.Now()
		dateEntry.SetText(viewDate.Format("2006-01-02"))
		timeEntry.SetText(viewDate.Format("15:04:05"))
		renderCalendar()
	})
	clearBtn := widget.NewButton("Clear (Any)", func() {
		dateEntry.SetText("")
		timeEntry.SetText("")
		renderCalendar()
	})

	renderCalendar()

	navRow := container.NewBorder(nil, nil, prevMonthBtn, nextMonthBtn, monthLabel)
	entryRow := container.NewBorder(nil, nil, widget.NewLabel("Date (YYYY-MM-DD):"), container.NewHBox(todayBtn, nowBtn, clearBtn), dateEntry)
	timeRow := container.NewBorder(nil, nil, widget.NewLabel("Time (HH:MM:SS):"), nil, timeEntry)

	content := container.NewVBox(
		navRow,
		gridBox,
		widget.NewSeparator(),
		entryRow,
		timeRow,
	)

	dialog.ShowCustomConfirm(title, "Apply", "Cancel", content, func(ok bool) {
		if !ok {
			return
		}
		dTxt := strings.TrimSpace(dateEntry.Text)
		if dTxt == "" {
			onSelect(nil)
			return
		}
		tTxt := strings.TrimSpace(timeEntry.Text)
		if tTxt == "" {
			if endOfDay {
				tTxt = "23:59:59"
			} else {
				tTxt = "00:00:00"
			}
		}

		combined := dTxt + " " + tTxt
		parsed, err := time.ParseInLocation("2006-01-02 15:04:05", combined, now.Location())
		if err != nil {
			parsed, err = time.ParseInLocation("2006-01-02 15:04", combined, now.Location())
			if err != nil {
				parsed, err = time.ParseInLocation("2006-01-02", dTxt, now.Location())
				if err != nil {
					v.setStatus("Warning: Invalid date/time format. Use YYYY-MM-DD and HH:MM:SS.")
					return
				}
				if endOfDay {
					parsed = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 23, 59, 59, 0, now.Location())
				}
			}
		}
		onSelect(&parsed)
	}, v.window)
}

func parseRetentionDays(label string, fallback int) int {
	switch label {
	case "7 Days":
		return 7
	case "14 Days":
		return 14
	case "30 Days":
		return 30
	case "90 Days":
		return 90
	case "180 Days":
		return 180
	case "365 Days":
		return 365
	case "Keep Forever":
		return 0
	default:
		return fallback
	}
}

func formatRetentionDays(days int) string {
	switch days {
	case 0:
		return "Keep Forever"
	case 7:
		return "7 Days"
	case 14:
		return "14 Days"
	case 30:
		return "30 Days"
	case 90:
		return "90 Days"
	case 180:
		return "180 Days"
	case 365:
		return "365 Days"
	default:
		return "30 Days"
	}
}
