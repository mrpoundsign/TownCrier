package ui

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

type ActivityEntry struct {
	ID             string
	Timestamp      time.Time
	Platform       string
	UserName       string
	DisplayName    string
	UserID         string
	Roles          []string
	Text           string
	Emotes         []chat.EmoteSpan
	TranslatedText string
	SourceLang     string
	ShowOriginal   bool
	Voice          string
	Kind           string
}

// TTSOutputModeOptions lists the selectable operational TTS output modes in the UI.
var TTSOutputModeOptions = []string{
	"Always On",
	"Auto-AFK (Enable on Idle)",
	"Always Off (Muted / Standby)",
}

// FormatTTSOutputModeLabel converts a canonical config TTS output mode into its UI display label.
func FormatTTSOutputModeLabel(mode string) string {
	switch config.NormalizeTTSOutputMode(mode) {
	case config.TTSModeAutoIdle:
		return "Auto-AFK (Enable on Idle)"
	case config.TTSModeAlwaysOff:
		return "Always Off (Muted / Standby)"
	default:
		return "Always On"
	}
}

// ParseTTSOutputModeLabel converts a UI display label back into its canonical config TTS output mode.
func ParseTTSOutputModeLabel(label string) string {
	switch label {
	case "Auto-AFK (Enable on Idle)":
		return config.TTSModeAutoIdle
	case "Always Off (Muted / Standby)":
		return config.TTSModeAlwaysOff
	default:
		return config.TTSModeAlwaysOn
	}
}

// FormatTTSModeStatusSummary returns a concise human-readable status badge for the given mode and idle state.
func FormatTTSModeStatusSummary(mode string, speakingActive, userIdle bool, timeoutSec int) string {
	if timeoutSec <= 0 {
		timeoutSec = config.DefaultIdleTimeoutSeconds
	}
	switch config.NormalizeTTSOutputMode(mode) {
	case config.TTSModeAutoIdle:
		if userIdle || speakingActive {
			return fmt.Sprintf("AFK (Idle ≥%ds) — TTS Speaking Active", timeoutSec)
		}
		return fmt.Sprintf("At Computer — TTS Paused (Enables after %ds idle)", timeoutSec)
	case config.TTSModeAlwaysOff:
		return "TTS Muted (Standby)"
	default:
		return "TTS Speaking Active"
	}
}

// TTSModeStatusDotResource returns the bundled vector dot resource matching the given TTS mode state.
func TTSModeStatusDotResource(mode string, speakingActive, userIdle bool) fyne.Resource {
	switch config.NormalizeTTSOutputMode(mode) {
	case config.TTSModeAutoIdle:
		if userIdle || speakingActive {
			return resStatusDotGreen
		}
		return resStatusDotAmber
	case config.TTSModeAlwaysOff:
		return resStatusDotSlate
	default:
		return resStatusDotGreen
	}
}

// DashboardView provides live monitoring, speech status, queue controls, and activity feed.
type DashboardView struct {
	window  fyne.Window
	session *app.Session

	mu            sync.Mutex
	activities    []ActivityEntry
	tabActive     bool
	closed        bool
	logBuilt      bool
	ttsEnabled    bool
	syncingModeUI bool
	emoteCache    *EmoteCache

	speakingCard       *SectionCard
	nowPlayingLabel    *wrappedCellLabel
	nowHeroBox         *fyne.Container
	nowHeroTop         *fyne.Container
	nowSpeakerText     *canvas.Text
	nowQuoteLabel      *wrappedCellLabel
	nowPlatIcon        *canvas.Image
	nowVoicePill       *fyne.Container
	nowVoicePillText   *canvas.Text
	nowMetaLabel       *widget.Label
	queueDepthLabel    *widget.Label
	nextUpLabel        *widget.Label
	ttsModeSelect      *widget.Select
	ttsModeStatusDot   *canvas.Image
	ttsModeStatusLabel *widget.Label
	pauseResumeBtn     *widget.Button
	skipBtn            *widget.Button
	clearBtn           *widget.Button
	topSection         *fyne.Container
	logView            *LogsView
	onAssignVoice      func(platform, username string)
	onTTSModeChanged   func(mode string)
	onStatus           func(msg string)
}

// NewDashboardView constructs a DashboardView linked to the active session.
func NewDashboardView(w fyne.Window, session *app.Session) *DashboardView {
	ttsOn := true
	if session != nil {
		ttsOn = session.Config().TTS.Enabled
	}
	v := &DashboardView{
		window:     w,
		session:    session,
		tabActive:  true,
		ttsEnabled: ttsOn,
		logView:    NewLogsView(w, session),
	}

	// Register queue event listeners
	if q := session.Queue(); q != nil {
		q.SetOnItemStarted(func(item *queue.Item) {
			fyne.Do(func() {
				v.updateCurrentlySpeaking(item)
			})
		})
		q.SetOnItemFinished(func(item *queue.Item) {
			fyne.Do(func() {
				v.updateFinishedSpeaking(item)
			})
		})
		q.SetOnQueueDepthChanged(func(depth int) {
			fyne.Do(func() {
				v.updateQueueDepth(depth)
			})
		})
	}

	// Register live stream event listener (used for in-memory fallback when disk event logging is off)
	session.SetOnEventDispatched(func(ev *chat.Event, voice string) {
		if ev == nil {
			return
		}
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = time.Now()
		}
		v.AddActivity(ActivityEntry{
			ID:             ev.ID,
			Timestamp:      ts,
			Platform:       ev.Platform,
			UserName:       ev.UserName,
			DisplayName:    ev.DisplayName,
			UserID:         ev.UserID,
			Roles:          slices.Clone(ev.Roles),
			Text:           ev.Text,
			Emotes:         ev.EmoteSpans,
			TranslatedText: ev.TranslatedText,
			SourceLang:     ev.SourceLang,
			Voice:          voice,
			Kind:           string(ev.Kind),
		})
	})

	return v
}

// SetOnAssignVoice sets a callback for when a voice is assigned to a chatter from the Dashboard.
func (v *DashboardView) SetOnAssignVoice(fn func(platform, username string)) {
	v.onAssignVoice = fn
	if v.logView != nil {
		v.logView.SetOnAssignVoice(fn)
	}
}

// SetStatusHandler registers a callback invoked when dashboard actions update status.
func (v *DashboardView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
	if v.logView != nil {
		v.logView.SetStatusHandler(fn)
	}
}

// SetEmoteCache overrides the EmoteCache used for inline emote rendering in the activity feed.
func (v *DashboardView) SetEmoteCache(cache *EmoteCache) {
	v.mu.Lock()
	v.emoteCache = cache
	lv := v.logView
	v.mu.Unlock()
	if lv != nil {
		lv.SetEmoteCache(cache)
	}
}

// Close marks the DashboardView closed and releases its embedded LogsView subscriptions and animated emotes.
func (v *DashboardView) Close() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.closed = true
	lv := v.logView
	v.mu.Unlock()

	if lv != nil {
		lv.Close()
	}
}

// SetOnTTSModeChanged registers a callback invoked when the user switches the TTS Output Mode from the Dashboard.
func (v *DashboardView) SetOnTTSModeChanged(fn func(mode string)) {
	v.onTTSModeChanged = fn
}

// Build creates the Fyne CanvasObject for the Dashboard tab.
func (v *DashboardView) Build() fyne.CanvasObject {
	speakingCard := v.buildSpeakingCard()
	controlsCard := v.buildControlsCard()
	activityCard := v.buildActivityCard()

	v.topSection = container.NewGridWithColumns(2, speakingCard, controlsCard)
	if !v.ttsEnabled {
		v.topSection.Hide()
	}

	return container.NewBorder(
		v.topSection,
		nil,
		nil,
		nil,
		activityCard,
	)
}

func (v *DashboardView) buildSpeakingCard() *SectionCard {
	initialText := "Idle (No speech active)"
	if !v.ttsEnabled {
		initialText = "TTS Disabled"
	}
	v.nowPlayingLabel = newClampedWrapLabel(initialText, fyne.TextStyle{Bold: true})

	v.nowPlatIcon = canvas.NewImageFromResource(resPlatformTwitch)
	v.nowPlatIcon.FillMode = canvas.ImageFillContain
	v.nowPlatIcon.SetMinSize(fyne.NewSize(16, 16))

	v.nowSpeakerText = canvas.NewText("", colorSkySoft)
	v.nowSpeakerText.TextStyle = fyne.TextStyle{Bold: true}
	v.nowSpeakerText.TextSize = 16

	pillFill, pillBorder, pillFg := badgeToneColors(badgeSky)
	pillBg := canvas.NewRectangle(pillFill)
	pillBg.CornerRadius = 10
	pillBg.StrokeColor = pillBorder
	pillBg.StrokeWidth = 1
	v.nowVoicePillText = canvas.NewText("", pillFg)
	v.nowVoicePillText.TextStyle = fyne.TextStyle{Bold: true}
	v.nowVoicePillText.TextSize = 12.5
	v.nowVoicePill = container.NewCenter(container.NewStack(pillBg, newPaddingBox(10, 4, 10, 4, v.nowVoicePillText)))
	v.nowVoicePill.Hide()

	v.nowQuoteLabel = newClampedWrapLabel("", fyne.TextStyle{Bold: true})
	v.nowMetaLabel = widget.NewLabel("")
	v.nowMetaLabel.Wrapping = fyne.TextWrapWord

	nowMetaRow := NewSubgroupBox(container.NewBorder(
		nil,
		nil,
		container.NewCenter(NewBadgePill("OUTPUT", badgeSlate)),
		nil,
		v.nowMetaLabel,
	))

	v.nowHeroTop = container.NewHBox(
		NewBadgePill("SPEAKING LIVE", badgeEmerald),
		container.NewCenter(v.nowPlatIcon),
		container.NewCenter(v.nowSpeakerText),
	)
	v.nowHeroBox = container.NewBorder(
		nil,
		nowMetaRow,
		nil, nil,
		container.NewVBox(v.nowHeroTop, NewAccentRowCard(v.nowQuoteLabel, badgeSky)),
	)
	v.nowHeroBox.Hide()

	cardContent := container.NewStack(
		v.nowPlayingLabel,
		v.nowHeroBox,
	)

	v.speakingCard = NewSectionCard("Currently Speaking", "Active speech output", cardContent)
	v.speakingCard.SetHeaderRight(v.nowVoicePill)
	return v.speakingCard
}

func (v *DashboardView) buildControlsCard() *SectionCard {
	q := v.session.Queue()
	initialDepth := 0
	isPaused := false
	if q != nil {
		initialDepth = q.Depth()
		isPaused = q.IsPaused()
	}

	queueText := fmt.Sprintf("Queue: %d pending items", initialDepth)
	if !v.ttsEnabled {
		queueText = "TTS Disabled"
	}
	v.queueDepthLabel = widget.NewLabelWithStyle(queueText, fyne.TextAlignTrailing, fyne.TextStyle{Bold: true})

	pauseText := "Pause Speech"
	pauseIcon := theme.MediaPauseIcon()
	if isPaused {
		pauseText = "Resume Speech"
		pauseIcon = theme.MediaPlayIcon()
	}

	v.pauseResumeBtn = widget.NewButtonWithIcon(pauseText, pauseIcon, func() {
		if q == nil {
			return
		}
		if q.IsPaused() || q.IsPanicked() {
			q.Resume()
		} else {
			q.Pause()
		}
		v.SyncQueueState(q.IsPaused(), q.IsPanicked())
	})
	v.pauseResumeBtn.Importance = widget.HighImportance

	v.skipBtn = widget.NewButtonWithIcon("Skip Current", theme.MediaFastForwardIcon(), func() {
		if q != nil {
			q.Skip()
		}
	})

	v.clearBtn = widget.NewButtonWithIcon("Clear Pending Queue", theme.ContentClearIcon(), func() {
		if q != nil {
			q.Clear()
		}
	})
	v.clearBtn.Importance = widget.MediumImportance

	if !v.ttsEnabled {
		v.pauseResumeBtn.Disable()
		v.skipBtn.Disable()
		v.clearBtn.Disable()
	}

	curMode := config.TTSModeAlwaysOn
	speakingActive := true
	userIdle := false
	timeoutSec := config.DefaultIdleTimeoutSeconds
	if v.session != nil {
		cfg := v.session.Config()
		curMode = config.NormalizeTTSOutputMode(cfg.TTS.OutputMode)
		if cfg.TTS.IdleTimeoutSeconds > 0 {
			timeoutSec = cfg.TTS.IdleTimeoutSeconds
		}
		speakingActive = v.session.IsTTSSpeakingActive()
		userIdle = v.session.IsUserIdle()
	}

	v.ttsModeStatusDot = newStatusDotIcon(TTSModeStatusDotResource(curMode, speakingActive, userIdle))
	v.ttsModeStatusLabel = widget.NewLabelWithStyle(
		FormatTTSModeStatusSummary(curMode, speakingActive, userIdle, timeoutSec),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)

	v.ttsModeSelect = widget.NewSelect(TTSOutputModeOptions, func(selected string) {
		v.mu.Lock()
		syncing := v.syncingModeUI
		v.mu.Unlock()
		if syncing || v.session == nil {
			return
		}
		mode := ParseTTSOutputModeLabel(selected)
		_ = v.session.SetTTSOutputMode(mode)
		if v.onTTSModeChanged != nil {
			v.onTTSModeChanged(mode)
		}
	})
	v.mu.Lock()
	v.syncingModeUI = true
	v.mu.Unlock()
	v.ttsModeSelect.SetSelected(FormatTTSOutputModeLabel(curMode))
	v.mu.Lock()
	v.syncingModeUI = false
	v.mu.Unlock()

	if !v.ttsEnabled {
		v.ttsModeSelect.Disable()
	}

	modeRow := container.NewBorder(
		nil,
		nil,
		container.NewHBox(widget.NewLabel("TTS Mode:"), wrapSelectMinWidth(v.ttsModeSelect, TTSOutputModeOptions...)),
		nil,
		newStatusIndicatorRow(v.ttsModeStatusDot, v.ttsModeStatusLabel),
	)

	buttonsRow := container.NewHBox(
		v.pauseResumeBtn,
		newPaddingBox(8, 0, 0, 0, v.skipBtn),
		layout.NewSpacer(),
		v.clearBtn,
	)

	v.nextUpLabel = widget.NewLabel("")
	v.nextUpLabel.Wrapping = fyne.TextWrapWord
	nextUpDepth := 0
	if q != nil {
		nextUpDepth = q.Depth()
	}
	v.refreshNextUpSummary(nextUpDepth)
	nextUpRow := NewSubgroupBox(container.NewBorder(
		nil,
		nil,
		container.NewCenter(NewBadgePill("NEXT UP", badgeSlate)),
		nil,
		v.nextUpLabel,
	))

	cardContent := container.NewBorder(
		nil,
		nextUpRow,
		nil, nil,
		container.NewVBox(modeRow, widget.NewSeparator(), buttonsRow),
	)

	card := NewSectionCard("Queue & Playback Controls", "Manage live TTS output mode and speech queue", cardContent)
	card.SetHeaderRight(container.NewThemeOverride(v.queueDepthLabel, sharedSubtleTextTheme))
	return card
}

func (v *DashboardView) isEventLoggingActive() bool {
	return v.session != nil && v.session.EventLogger() != nil && v.session.EventLogger().IsEnabled()
}

func (v *DashboardView) defaultLiveLogPreset() config.LiveLogPreset {
	if v.session != nil && v.session.Config() != nil {
		return v.session.Config().ResolveLiveLogPreset("default-latest-session")
	}
	return config.DefaultLiveLogPresets()[0]
}

func activityEntryToLogEntry(e ActivityEntry) eventlog.Entry {
	ts := e.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	kind := strings.ToLower(strings.TrimSpace(e.Kind))
	if kind == "" {
		kind = "chat"
	}
	return eventlog.Entry{
		ID:             e.ID,
		CreatedAt:      ts,
		Platform:       e.Platform,
		Kind:           kind,
		UserID:         e.UserID,
		UserName:       e.UserName,
		DisplayName:    e.DisplayName,
		Roles:          slices.Clone(e.Roles),
		RawText:        e.Text,
		Emotes:         e.Emotes,
		TranslatedText: e.TranslatedText,
		SourceLang:     e.SourceLang,
		VoiceID:        e.Voice,
		PassedFilters:  true,
		Outcome:        eventlog.OutcomeQueued,
	}
}

func (v *DashboardView) buildActivityCard() *SectionCard {
	v.mu.Lock()
	if v.logView == nil {
		v.logView = NewLogsView(v.window, v.session)
		v.logView.SetEmoteCache(v.emoteCache)
		v.logView.SetStatusHandler(v.onStatus)
		v.logView.SetOnAssignVoice(v.onAssignVoice)
	}
	lv := v.logView
	tabActive := v.tabActive
	buffered := slices.Clone(v.activities)
	v.mu.Unlock()

	lv.dashboardMode = true
	preset := v.defaultLiveLogPreset()
	logContent := lv.buildZeroChrome(preset)
	lv.SetTabActive(tabActive)

	v.mu.Lock()
	v.logBuilt = true
	v.mu.Unlock()

	if !v.isEventLoggingActive() && len(buffered) > 0 {
		for _, entry := range buffered {
			lv.PushInMemoryEntry(activityEntryToLogEntry(entry))
		}
	}

	card := NewSectionCard("Live Activity Feed", "Recent chatter messages & alerts  •  Click username to moderate  •  Click TTS status for voice", newWidthClampContainer(logContent))
	return card
}

// SetTabActive notifies DashboardView whether its tab is currently visible in the main window.
// While inactive, activity feed widget rebuilds and animated emote frames are deferred until the tab becomes active again.
func (v *DashboardView) SetTabActive(active bool) {
	v.mu.Lock()
	wasActive := v.tabActive
	v.tabActive = active
	lv := v.logView
	built := v.logBuilt
	v.mu.Unlock()

	if lv != nil {
		lv.SetTabActive(active)
		if active && !wasActive && built && v.isEventLoggingActive() {
			lv.OnTabSelected()
		}
	}
}

// ApplyChatScale updates the embedded live log's scoped chat scale theme and re-renders rows.
func (v *DashboardView) ApplyChatScale() {
	if v == nil || v.logView == nil {
		return
	}
	v.logView.ApplyChatScale()
}

// ApplyLogLayout updates the embedded live log's scroll direction and summary banner position.
func (v *DashboardView) ApplyLogLayout() {
	if v == nil || v.logView == nil {
		return
	}
	v.logView.ApplyLogLayout()
}

// ApplyLogStyle invalidates cached rows in the embedded live log so updated colors, badges, and avatars render immediately.
func (v *DashboardView) ApplyLogStyle() {
	if v == nil || v.logView == nil {
		return
	}
	v.logView.ApplyLogStyle()
}

// SyncLiveLogPreset reapplies the active default Live Log preset settings to the embedded dashboard log view.
func (v *DashboardView) SyncLiveLogPreset() {
	v.mu.Lock()
	lv := v.logView
	built := v.logBuilt
	v.mu.Unlock()
	if lv == nil || !built {
		return
	}
	lv.applyLivePreset(v.defaultLiveLogPreset())
}

// SyncLoggingState updates the embedded dashboard log view when disk event logging is toggled.
func (v *DashboardView) SyncLoggingState(enabled bool) {
	v.mu.Lock()
	lv := v.logView
	built := v.logBuilt
	v.mu.Unlock()
	if lv == nil || !built {
		return
	}
	if enabled && v.isEventLoggingActive() {
		lv.RefreshQuery()
	}
}

// RefreshLogs re-queries the embedded dashboard log view when SQLite logging is active (e.g., after a backup restore).
func (v *DashboardView) RefreshLogs() {
	v.mu.Lock()
	lv := v.logView
	built := v.logBuilt
	v.mu.Unlock()
	if lv == nil || !built || !v.isEventLoggingActive() {
		return
	}
	lv.RefreshQuery()
}

// AddActivity appends a new event to the live activity feed (thread-safe).
// When SQLite event logging is active, the embedded LogsView receives live updates directly from EventLogger.
// When disk logging is disabled or unavailable, entries are pushed into the embedded LogsView in memory.
func (v *DashboardView) AddActivity(entry ActivityEntry) {
	v.mu.Lock()
	// Keep last 50 entries in the in-memory ring buffer
	if len(v.activities) >= 50 {
		v.activities = v.activities[1:]
	}
	v.activities = append(v.activities, entry)
	lv := v.logView
	built := v.logBuilt
	v.mu.Unlock()

	if lv != nil && built && !v.isEventLoggingActive() {
		lv.PushInMemoryEntry(activityEntryToLogEntry(entry))
	}
}

func showQuickAssignDialog(win fyne.Window, session *app.Session, platform, username string, onAssignVoice func(platform, username string), onStatus func(msg string)) {
	var enabledModels []string
	if session != nil {
		enabledModels = session.Config().TTS.EffectiveEnabledModels()
	}
	voiceLabels := tts.VoiceDisplayLabelsForModels(enabledModels)
	initVoice := tts.DefaultVoiceID
	if len(voiceLabels) > 0 {
		initVoice = tts.VoiceIDFromLabel(voiceLabels[0])
	}

	voiceField := NewVoiceSpeedPitchField(
		win,
		session,
		"Select Chatter Voice, Speed & Pitch",
		initVoice,
		1.0,
		0,
		nil,
		onStatus,
	)
	voiceField.SetBaseSpeedProvider(func() float32 {
		if session == nil || session.Config() == nil {
			return 1.0
		}
		_, _, _, _, _, _, spd := session.Config().EffectiveChatRules(strings.ToLower(strings.TrimSpace(platform)))
		if spd > 0 {
			return spd
		}
		if session.Config().GlobalChatRules.DefaultSpeed > 0 {
			return session.Config().GlobalChatRules.DefaultSpeed
		}
		return 1.0
	})
	voiceField.SetBasePitchProvider(func() float32 {
		if session == nil || session.Config() == nil {
			return 0
		}
		return session.Config().EffectiveChatPitch(strings.ToLower(strings.TrimSpace(platform)))
	})

	ignoreCheck := widget.NewCheck("Ignore this chatter (silent)", nil)

	const newProfileOption = "(New / Standalone Profile)"
	profileOptions := []string{newProfileOption}
	profileKeyByLabel := make(map[string]string)

	var matchedKey string
	var matchedVC config.ViewerConfig
	var hasMatch bool

	if session != nil {
		cfg := session.Config()
		matchedKey, matchedVC, hasMatch = config.LookupViewerWithKey(cfg.Viewers, platform, username, username)

		sortedKeys := make([]string, 0, len(cfg.Viewers))
		for k := range cfg.Viewers {
			sortedKeys = append(sortedKeys, k)
		}
		slices.Sort(sortedKeys)
		for _, k := range sortedKeys {
			vc := cfg.Viewers[k]
			lbl := formatViewerAccountsTitle(vc)
			profileOptions = append(profileOptions, lbl)
			profileKeyByLabel[lbl] = k
		}
	}

	linkSelect := widget.NewSelect(profileOptions, nil)
	linkSelect.SetSelected(newProfileOption)

	applyViewerToWidgets := func(vc config.ViewerConfig) {
		voice := voiceField.VoiceID()
		if vc.Voice != "" {
			voice = vc.Voice
		}
		speed := voiceField.Speed()
		if vc.Speed > 0 {
			speed = vc.Speed
		}
		voiceField.SetVoiceSpeedPitch(voice, speed, vc.Pitch)
		ignoreCheck.SetChecked(vc.Ignored)
	}

	if hasMatch {
		for lbl, k := range profileKeyByLabel {
			if k == matchedKey {
				linkSelect.SetSelected(lbl)
				break
			}
		}
		applyViewerToWidgets(matchedVC)
	}

	linkSelect.OnChanged = func(selected string) {
		if session == nil {
			return
		}
		if k, ok := profileKeyByLabel[selected]; ok {
			if vc, exists := session.Config().Viewers[k]; exists {
				applyViewerToWidgets(vc)
			}
		}
	}

	formContent := container.NewVBox(
		widget.NewLabel(fmt.Sprintf("Assign voice for: %s (%s)", username, platform)),
		widget.NewLabel("Link to Existing Viewer Profile:"),
		linkSelect,
		container.NewBorder(nil, nil, widget.NewLabel("Voice, Speed & Pitch:"), nil, voiceField.Container),
		ignoreCheck,
	)

	dialog.ShowCustomConfirm("Assign Chatter Voice", "Save", "Cancel", formContent, func(confirmed bool) {
		if !confirmed {
			return
		}
		_ = session.UpdateConfig(func(cfg *config.Config) {
			if cfg.Viewers == nil {
				cfg.Viewers = make(map[string]config.ViewerConfig)
			}

			selectedKey := profileKeyByLabel[linkSelect.Selected]
			if selectedKey != "" {
				if existing, ok := cfg.Viewers[selectedKey]; ok {
					accs := existing.EffectiveAccounts()
					alreadyHas := false
					for _, a := range accs {
						if a.Platform == platform && a.UserID == username {
							alreadyHas = true
							break
						}
					}
					if !alreadyHas {
						accs = append(accs, config.ViewerAccount{Platform: platform, UserID: username})
					}
					existing.Accounts = accs
					if len(accs) > 0 && existing.UserID == "" {
						existing.Platform = accs[0].Platform
						existing.UserID = accs[0].UserID
					}
					existing.Voice = voiceField.VoiceID()
					existing.Speed = voiceField.Speed()
					existing.Pitch = voiceField.Pitch()
					existing.Ignored = ignoreCheck.Checked
					cfg.Viewers[selectedKey] = existing
					return
				}
			}

			key := config.ViewerKey(platform, username)
			cfg.Viewers[key] = config.ViewerConfig{
				Platform: platform,
				UserID:   username,
				Accounts: []config.ViewerAccount{{Platform: platform, UserID: username}},
				Voice:    voiceField.VoiceID(),
				Speed:    voiceField.Speed(),
				Pitch:    voiceField.Pitch(),
				Ignored:  ignoreCheck.Checked,
			}
		})
		if onAssignVoice != nil {
			onAssignVoice(platform, username)
		}
		if onStatus != nil {
			onStatus("Assigned voice for " + username)
		}
	}, win)
}

// SyncTTSState updates the Dashboard controls to reflect whether TTS is enabled or disabled.
func (v *DashboardView) SyncTTSState(enabled bool) {
	v.mu.Lock()
	v.ttsEnabled = enabled
	v.mu.Unlock()

	fyne.Do(func() {
		if v.topSection != nil {
			if enabled {
				v.topSection.Show()
			} else {
				v.topSection.Hide()
			}
		}
		if enabled {
			if v.nowPlayingLabel != nil {
				v.nowPlayingLabel.SetText("Idle (No speech active)")
			}
			if v.queueDepthLabel != nil {
				depth := 0
				if v.session != nil && v.session.Queue() != nil {
					depth = v.session.Queue().Depth()
				}
				v.queueDepthLabel.SetText(fmt.Sprintf("Queue: %d pending items", depth))
				v.refreshNextUpSummary(depth)
			}
			if v.pauseResumeBtn != nil {
				v.pauseResumeBtn.Enable()
			}
			if v.skipBtn != nil {
				v.skipBtn.Enable()
			}
			if v.clearBtn != nil {
				v.clearBtn.Enable()
			}
			if v.ttsModeSelect != nil {
				v.ttsModeSelect.Enable()
			}
		} else if v.ttsModeSelect != nil {
			v.ttsModeSelect.Disable()
		}
	})
}

// SyncTTSModeState updates the Dashboard's TTS Output Mode selector and live AFK/At-Computer indicator.
func (v *DashboardView) SyncTTSModeState(mode string, speakingActive bool, userIdle bool) {
	fyne.Do(func() {
		timeoutSec := config.DefaultIdleTimeoutSeconds
		if v.session != nil {
			if t := v.session.Config().TTS.IdleTimeoutSeconds; t > 0 {
				timeoutSec = t
			}
		}
		if v.ttsModeSelect != nil {
			targetLabel := FormatTTSOutputModeLabel(mode)
			if v.ttsModeSelect.Selected != targetLabel {
				v.mu.Lock()
				v.syncingModeUI = true
				v.mu.Unlock()
				v.ttsModeSelect.SetSelected(targetLabel)
				v.mu.Lock()
				v.syncingModeUI = false
				v.mu.Unlock()
			}
		}
		if v.ttsModeStatusLabel != nil {
			setStatusIndicator(
				v.ttsModeStatusDot,
				v.ttsModeStatusLabel,
				TTSModeStatusDotResource(mode, speakingActive, userIdle),
				FormatTTSModeStatusSummary(mode, speakingActive, userIdle, timeoutSec),
			)
		}
	})
}

// SyncQueueState updates the Dashboard's speaking label and pause/resume button to reflect queue/panic state.
func (v *DashboardView) SyncQueueState(paused, panicked bool) {
	if !v.ttsEnabled {
		if v.nowPlayingLabel != nil {
			v.nowPlayingLabel.SetText("TTS Disabled")
		}
		if v.pauseResumeBtn != nil {
			v.pauseResumeBtn.Disable()
		}
		return
	}
	if v.pauseResumeBtn != nil {
		switch {
		case panicked:
			v.pauseResumeBtn.SetText("Unmute & Resume")
			v.pauseResumeBtn.SetIcon(theme.MediaPlayIcon())
		case paused:
			v.pauseResumeBtn.SetText("Resume Speech")
			v.pauseResumeBtn.SetIcon(theme.MediaPlayIcon())
		default:
			v.pauseResumeBtn.SetText("Pause Speech")
			v.pauseResumeBtn.SetIcon(theme.MediaPauseIcon())
		}
	}
	if v.nowPlayingLabel != nil {
		var current *queue.Item
		micPaused := false
		depth := 0
		if v.session != nil && v.session.Queue() != nil {
			q := v.session.Queue()
			current = q.CurrentItem()
			micPaused = q.IsMicPaused()
			depth = q.Depth()
		}
		v.refreshNextUpSummary(depth)
		idle := current == nil
		switch {
		case panicked:
			v.setSpeakingHeroVisible(false)
			v.nowPlayingLabel.SetText("PANIC MUTE ACTIVE — All TTS Silenced (Click Unmute or press Esc to resume)")
		case paused && idle:
			v.setSpeakingHeroVisible(false)
			v.nowPlayingLabel.SetText("Speech Paused")
		case micPaused && idle:
			v.setSpeakingHeroVisible(false)
			v.nowPlayingLabel.SetText("Speech Paused (Mic Active)")
		case !idle:
			v.updateCurrentlySpeaking(current)
		default:
			v.setSpeakingHeroVisible(false)
			v.nowPlayingLabel.SetText("Idle (No speech active)")
		}
	}
}

func (v *DashboardView) formatSpeakingText(item *queue.Item) string {
	speaker := "Unknown"
	if item.Event != nil && item.Event.UserName != "" {
		speaker = item.Event.UserName
	}
	prefix := "Speaking"
	if v.session != nil && v.session.Queue() != nil {
		q := v.session.Queue()
		switch {
		case q.IsPaused():
			prefix = "Paused"
		case q.IsMicPaused():
			prefix = "Paused (Mic Active)"
		}
	}
	return fmt.Sprintf("%s — %s: %q  •  Voice: %s  •  Speed: %.2fx",
		prefix, speaker, item.Text, cleanVoiceDisplayName(item.VoiceID), item.Speed)
}

func (v *DashboardView) setSpeakingHeroVisible(visible bool) {
	if v.nowPlayingLabel != nil {
		if visible {
			v.nowPlayingLabel.Hide()
		} else {
			v.nowPlayingLabel.Show()
		}
	}
	if v.nowVoicePill != nil {
		if visible {
			v.nowVoicePill.Show()
		} else {
			v.nowVoicePill.Hide()
		}
		v.nowVoicePill.Refresh()
	}
	if v.nowHeroTop != nil {
		v.nowHeroTop.Refresh()
	}
	if v.nowHeroBox != nil {
		if visible {
			v.nowHeroBox.Show()
		} else {
			v.nowHeroBox.Hide()
		}
		v.nowHeroBox.Refresh()
	}
	if v.speakingCard != nil {
		v.speakingCard.Refresh()
	}
	if v.topSection != nil {
		v.topSection.Refresh()
	}
}

func (v *DashboardView) updateCurrentlySpeaking(item *queue.Item) {
	if !v.ttsEnabled || v.nowPlayingLabel == nil || item == nil {
		return
	}
	if v.session != nil && v.session.IsPanicked() {
		return
	}
	v.nowPlayingLabel.SetText(v.formatSpeakingText(item))
	if v.nowHeroBox != nil {
		speaker := "Unknown"
		plat := ""
		if item.Event != nil {
			if item.Event.UserName != "" {
				speaker = item.Event.UserName
			}
			plat = item.Event.Platform
		}
		if v.nowPlatIcon != nil {
			v.nowPlatIcon.Resource = platformIconResource(plat)
			v.nowPlatIcon.Refresh()
		}
		if v.nowSpeakerText != nil {
			v.nowSpeakerText.Text = speaker
			v.nowSpeakerText.Refresh()
		}
		if v.nowQuoteLabel != nil {
			v.nowQuoteLabel.SetText(fmt.Sprintf("%q", item.Text))
		}
		if v.nowVoicePillText != nil {
			v.nowVoicePillText.Text = fmt.Sprintf("%s • %.2fx", cleanVoiceDisplayName(item.VoiceID), item.Speed)
			v.nowVoicePillText.Refresh()
		}
		if v.nowMetaLabel != nil {
			outDesc := "Direct WASAPI Audio Output"
			if v.session != nil && v.session.Config() != nil && strings.TrimSpace(v.session.Config().Audio.DeviceName) != "" {
				outDesc = strings.TrimSpace(v.session.Config().Audio.DeviceName)
			}
			v.nowMetaLabel.SetText(outDesc + "  •  Low-latency Neural TTS Active")
		}
		if v.logView != nil && item.Event != nil && item.Event.ID != "" {
			v.logView.SetActiveSpeakingID(item.Event.ID)
		}
		v.setSpeakingHeroVisible(true)
	}
}

func (v *DashboardView) updateFinishedSpeaking(item *queue.Item) {
	if !v.ttsEnabled || v.nowPlayingLabel == nil {
		return
	}
	if v.logView != nil {
		v.logView.SetActiveSpeakingID("")
	}
	v.setSpeakingHeroVisible(false)
	if v.session != nil && v.session.IsPanicked() {
		v.nowPlayingLabel.SetText("PANIC MUTE ACTIVE — All TTS Silenced (Click Unmute or press Esc to resume)")
		return
	}
	if v.session != nil && v.session.Queue() != nil {
		q := v.session.Queue()
		if q.IsPaused() {
			v.nowPlayingLabel.SetText("Speech Paused")
			return
		}
		if q.IsMicPaused() {
			v.nowPlayingLabel.SetText("Speech Paused (Mic Active)")
			return
		}
	}
	v.nowPlayingLabel.SetText("Idle (No speech active)")
}

func (v *DashboardView) refreshNextUpSummary(depth int) {
	if v.nextUpLabel == nil {
		return
	}
	if !v.ttsEnabled {
		v.nextUpLabel.SetText("TTS output disabled")
		return
	}
	if v.session != nil && v.session.IsPanicked() {
		v.nextUpLabel.SetText("Output muted — pending speech held until unmuted")
		return
	}
	if v.session != nil && v.session.Queue() != nil && v.session.Queue().IsPaused() {
		if depth > 0 {
			v.nextUpLabel.SetText(fmt.Sprintf("Speech paused — %d queued item(s) waiting", depth))
		} else {
			v.nextUpLabel.SetText("Speech paused — incoming messages will queue")
		}
		return
	}
	switch {
	case depth <= 0:
		v.nextUpLabel.SetText("Queue idle — incoming messages speak immediately")
	case depth == 1:
		v.nextUpLabel.SetText("1 queued message waiting in speech buffer")
	default:
		v.nextUpLabel.SetText(fmt.Sprintf("%d queued messages waiting in speech buffer", depth))
	}
}

func (v *DashboardView) updateQueueDepth(depth int) {
	if !v.ttsEnabled || v.queueDepthLabel == nil {
		return
	}
	v.queueDepthLabel.SetText(fmt.Sprintf("Queue: %d pending items", depth))
	v.refreshNextUpSummary(depth)
}
