package bot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

// PlatformActionRequest describes a platform-native bot sub-action request (e.g., Twitch shoutout/clip/chat modes, YouTube broadcast/cuepoint, Kick channel/reward).
type PlatformActionRequest struct {
	Platform    string
	Operation   string
	Mode        string
	Target      string
	RewardID    string
	Text        string
	Description string
	Color       string
	SendAs      string
	Category    string
	Tags        []string
	Duration    int
	Choices     []string
	Cost        int
	Count       int
	Prompt      string
	Additive    bool
	ExtraID     string
}

// PlatformActionResult returns metadata produced by a platform-native bot sub-action.
type PlatformActionResult struct {
	ClipURL         string
	ResolvedUser    string
	ResolvedDisplay string
	ResolvedID      string
	ResolvedTitle   string
	StreamTitle     string
	Category        string
	CategoryID      string
	Tags            []string
	ProfileImageURL string
	Description     string
	BroadcasterType string
	CreatedAt       string
	UserExists      *bool
	IsFollowing     *bool
	FollowedAt      time.Time
	IntResult       int
	BoolResult      *bool
	JSONResult      string
}

// ChannelInfo holds a broadcaster's current or most recent stream metadata for lazy template interpolation.
type ChannelInfo struct {
	Title    string
	Category string
}

// BotControlRequest toggles bot actions, commands, timers, or action groups from a bot sub-action.
type BotControlRequest struct {
	Operation string // "set_action_enabled", "set_command_enabled", "set_timer_enabled", "set_action_group_enabled"
	Target    string
	Mode      string // "enable", "disable", "toggle"
}

// SpeakTTSRequest configures a bot-initiated TTS utterance with optional voice, speed, pitch, and output routing.
type SpeakTTSRequest struct {
	Text     string
	VoiceID  string
	Speed    float32
	Pitch    float32
	HasPitch bool
	Priority int
	Username string
	OutputID string
}

// HostBridge connects the bot automation engine to TownCrier subsystems without import cycles.
type HostBridge struct {
	GetConfig              func() *config.Config
	IsStreamLive           func() bool
	SpeakTTS               func(text, voiceID string, speed float32, priority int, username string) error
	SpeakTTSOnOutput       func(text, voiceID string, speed float32, priority int, username, outputID string) error
	SpeakTTSWithOptions    func(req SpeakTTSRequest) error
	PlaySound              func(path string) error
	PlaySoundWithOptions   func(ctx context.Context, outputID, presetID, path string, volume float32) error
	SendChat               func(ctx context.Context, platform, channel, text, replyToMsgID string, asAnnouncement bool, sendAs string) error
	ConnectedChatPlatforms func() []string
	Moderate               func(ctx context.Context, platform, action, userID, userName, messageID string, durationSec int, reason string) error
	UpdateRedemptionStatus func(ctx context.Context, platform, rewardID, redemptionID, status string) error
	PlatformAction         func(ctx context.Context, req PlatformActionRequest) (PlatformActionResult, error)
	LookupChannelInfo      func(ctx context.Context, platform, userID, userLogin string) (ChannelInfo, error)
	LookupBroadcasterInfo  func(platform string) (id, login, displayName string)
	OverlayBroadcast        func(pluginUUID, eventName, jsonPayload string)
	SetOverlayObjectVisible func(target, mode string) (bool, error)
	IsOverlayObjectVisible  func(target string) (bool, bool)
	RunPluginAction            func(ctx context.Context, pluginUUID, actionID string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error)
	LookupPluginTriggerSamples func(triggerID string) map[string]string
	RunStreamerBotAction       func(ctx context.Context, actionIDOrName string, args map[string]string) error
	GetOBSPassword         func() string
	OnOBSStatus            func(st obs.ClientStatus)
	OnOBSEvent             func(ev obs.Event)
	ControlVoiceSubtitles  func(operation string) error
	IsVoiceSubtitlesPaused func() bool
	OnCommandTriggered     func(cmd config.BotCommandDef, ev *chat.Event, rawInput string)
	OnActionLifecycle      func(actionID, actionName string, completed bool)
	BotControl             func(req BotControlRequest) (bool, error)
	SendNotification       func(title, body string)
	PromptInput            func(ctx context.Context, title, prompt, defaultVal string) (string, bool)
	BotDataDir             string // Base directory for relative File I/O sub-action paths (optional)
	Logf                   func(format string, args ...any)
}

type timerState struct {
	lastFired time.Time
	lastLines uint64
	firedOnce bool
}

// Engine executes TownCrier's Streamer.bot-style triggers, queues, timers, Whisper voice triggers, and OBS v5 integration.
type Engine struct {
	store      *Store
	bridge     HostBridge
	queues     *queueManager
	cooldowns  *cooldownTracker
	obs        *obs.Client
	httpClient *http.Client

	mu                sync.Mutex
	closed            bool
	stopCh            chan struct{}
	chatLines         atomic.Uint64
	timerStates       map[string]timerState
	timerCursor       int
	lastAnyTimerFired time.Time
	timerWasLive      bool
	lastOBSCfg        config.BotOBSConfig
	wakeArmedUntil    time.Time
	nowFunc           func() time.Time
	firstWordsSeen    map[string]bool

	visualsMu     sync.RWMutex
	actionVisuals map[string]ActionVisual
}

// NewEngine constructs a Bot Automation Engine backed by store and bridge.
func NewEngine(store *Store, bridge HostBridge) *Engine {
	eng := &Engine{
		store:         store,
		bridge:        bridge,
		cooldowns:     newCooldownTracker(),
		httpClient:    &http.Client{Timeout: 10 * time.Second},
		stopCh:         make(chan struct{}),
		timerStates:    make(map[string]timerState),
		firstWordsSeen: make(map[string]bool),
		actionVisuals:  make(map[string]ActionVisual),
	}
	var qDefs []config.BotQueueDef
	if bridge.GetConfig != nil {
		if cfg := bridge.GetConfig(); cfg != nil {
			qDefs = cfg.Bot.Queues
		}
	}
	eng.queues = newQueueManager(qDefs)
	eng.obs = obs.NewClient(eng.onOBSEvent, func(st obs.ClientStatus) {
		if eng.bridge.OnOBSStatus != nil {
			eng.bridge.OnOBSStatus(st)
		}
	})
	return eng
}

// Store returns the engine's persistent/ephemeral variable and group store.
func (e *Engine) Store() *Store {
	return e.store
}

// OBSClient returns the embedded OBS WebSocket v5 client.
func (e *Engine) OBSClient() *obs.Client {
	return e.obs
}

// SetActionVisual updates the live external deck tile visual for actionID.
func (e *Engine) SetActionVisual(actionID string, vis ActionVisual) {
	id := strings.TrimSpace(actionID)
	if id == "" {
		return
	}
	e.visualsMu.Lock()
	if e.actionVisuals == nil {
		e.actionVisuals = make(map[string]ActionVisual)
	}
	e.actionVisuals[id] = vis
	e.visualsMu.Unlock()
}

// ClearActionVisual removes any live deck visual override for actionID, restoring its default appearance.
func (e *Engine) ClearActionVisual(actionID string) {
	id := strings.TrimSpace(actionID)
	if id == "" {
		return
	}
	e.visualsMu.Lock()
	delete(e.actionVisuals, id)
	e.visualsMu.Unlock()
}

// ActionVisual returns the current live deck visual override for actionID, if set.
func (e *Engine) ActionVisual(actionID string) (ActionVisual, bool) {
	id := strings.TrimSpace(actionID)
	if id == "" {
		return ActionVisual{}, false
	}
	e.visualsMu.RLock()
	vis, ok := e.actionVisuals[id]
	e.visualsMu.RUnlock()
	return vis, ok
}

// AllActionVisuals returns a copy of all currently set live Bot Action deck visuals keyed by action ID.
func (e *Engine) AllActionVisuals() map[string]ActionVisual {
	e.visualsMu.RLock()
	defer e.visualsMu.RUnlock()
	if len(e.actionVisuals) == 0 {
		return nil
	}
	out := make(map[string]ActionVisual, len(e.actionVisuals))
	maps.Copy(out, e.actionVisuals)
	return out
}

// SetHTTPClient overrides the outbound HTTP client for sub-action testing.
func (e *Engine) SetHTTPClient(c *http.Client) {
	if c != nil {
		e.httpClient = c
	}
}

// Start launches the background timer scheduler and syncs initial OBS configuration and declared variables.
func (e *Engine) Start() {
	e.SyncConfig()
	go e.timerLoop()
}

// SyncConfig updates queue workers, declared variables, and OBS auto-connect state from the latest Session config.
func (e *Engine) SyncConfig() {
	cfg := e.currentBotConfig()
	if e.queues != nil {
		e.queues.Sync(cfg.Queues)
	}
	e.syncDeclaredVars(cfg)
	e.syncOBS(cfg)
}

func (e *Engine) syncDeclaredVars(cfg config.BotAutomationConfig) {
	if e.store == nil {
		return
	}
	for _, v := range cfg.Variables {
		name := strings.TrimSpace(v.Name)
		if name == "" {
			continue
		}
		ephem := strings.EqualFold(strings.TrimSpace(v.Scope), "session")
		_ = e.store.SetGlobalVarIfAbsent(name, v.Kind, v.DefaultValue, ephem)
	}
}

func (e *Engine) declaredSessionDefaults() []VarEntry {
	cfg := e.currentBotConfig()
	out := make([]VarEntry, 0, len(cfg.Variables))
	for _, v := range cfg.Variables {
		if strings.EqualFold(strings.TrimSpace(v.Scope), "session") {
			name := strings.TrimSpace(v.Name)
			if name != "" {
				out = append(out, VarEntry{
					Key:   name,
					Kind:  v.Kind,
					Value: v.DefaultValue,
				})
			}
		}
	}
	return out
}

func (e *Engine) syncDeclaredSessionVars() error {
	if e.store == nil {
		return nil
	}
	for _, v := range e.declaredSessionDefaults() {
		if err := e.store.SetGlobalVarIfAbsent(v.Key, v.Kind, v.Value, true); err != nil {
			return err
		}
	}
	return nil
}

// SessionBindingMismatched reports whether a stored session binding conflicts with targetID/targetStartedAt.
func SessionBindingMismatched(storedID int64, storedStartedAt time.Time, targetID int64, targetStartedAt time.Time) bool {
	if targetID <= 0 || storedID <= 0 {
		return false
	}
	if storedID != targetID {
		return true
	}
	if !targetStartedAt.IsZero() && !storedStartedAt.IsZero() {
		return !storedStartedAt.Equal(targetStartedAt.UTC().Truncate(time.Millisecond))
	}
	return false
}

// OnStreamSessionStart resets session-scoped variables to their declared defaults when a fresh stream session begins.
func (e *Engine) OnStreamSessionStart() {
	e.ResetSessionVars()
}

// OnStreamSessionStarted atomically resets session-scoped variables for a fresh stream session and binds them to sessionID/startedAt.
func (e *Engine) OnStreamSessionStarted(sessionID int64, startedAt time.Time, streamIdentity string) error {
	if e == nil || e.store == nil {
		return errors.New("bot variable store unavailable")
	}
	meta := &SessionMetaUpdate{
		UpdateSessionID:         true,
		SessionID:               sessionID,
		UpdateSessionStartedAt:  true,
		SessionStartedAt:        startedAt,
		UpdateSessionLastActive: true,
		SessionLastActive:       time.Time{},
		UpdateStreamLastLive:    true,
		StreamLastLive:          e.now(),
		UpdateStreamIdentity:    true,
		StreamIdentity:          streamIdentity,
	}
	if err := e.store.ResetSessionState(e.declaredSessionDefaults(), meta); err != nil {
		if e.bridge.Logf != nil {
			e.bridge.Logf("[Bot] Failed to reset session variables on stream start: %v", err)
		}
		return err
	}
	return nil
}

// BindStreamSession binds an already-live stream's existing session variables to a newly attached event-log session
// without resetting modified values, unless the store is already bound to a different session.
func (e *Engine) BindStreamSession(sessionID int64, startedAt time.Time, streamIdentity string) error {
	if e == nil || e.store == nil {
		return errors.New("bot variable store unavailable")
	}
	storedSID := e.store.SessionID()
	storedStartedAt := e.store.SessionStartedAt()
	if SessionBindingMismatched(storedSID, storedStartedAt, sessionID, startedAt) {
		return e.OnStreamSessionStarted(sessionID, startedAt, streamIdentity)
	}
	if err := e.syncDeclaredSessionVars(); err != nil {
		return err
	}
	if sessionID > 0 {
		if err := e.store.SetSessionID(sessionID); err != nil {
			return err
		}
		if !startedAt.IsZero() {
			if err := e.store.SetSessionStartedAt(startedAt); err != nil {
				return err
			}
		}
	}
	if merged := MergeStreamIdentities(e.store.StreamIdentity(), streamIdentity); merged != "" {
		if err := e.store.SetStreamIdentity(merged); err != nil {
			return err
		}
	}
	return e.store.SetStreamLastLive(e.now())
}

// OnStreamSessionResumed preserves persisted session-scoped variables when resuming sessionID,
// resetting atomically if the stored session variables belonged to a different stream session, event log, or channel.
func (e *Engine) OnStreamSessionResumed(sessionID int64, startedAt time.Time, streamIdentity string) error {
	if e == nil || e.store == nil {
		return errors.New("bot variable store unavailable")
	}
	storedSID := e.store.SessionID()
	storedStartedAt := e.store.SessionStartedAt()
	storedIdent := e.store.StreamIdentity()
	hasUnboundState := storedSID == 0 && (!e.store.SessionLastActive().IsZero() || !e.store.StreamLastLive().IsZero())

	mismatch := SessionBindingMismatched(storedSID, storedStartedAt, sessionID, startedAt) || (sessionID > 0 && hasUnboundState)
	if !mismatch && sessionID == 0 && streamIdentity != "" && storedIdent != "" && !StreamIdentityMatchesAny(storedIdent, streamIdentity) {
		mismatch = true
	}
	if mismatch {
		return e.OnStreamSessionStarted(sessionID, startedAt, streamIdentity)
	}

	if err := e.syncDeclaredSessionVars(); err != nil {
		return err
	}
	if sessionID > 0 {
		if err := e.store.SetSessionID(sessionID); err != nil {
			return err
		}
		if !startedAt.IsZero() {
			if err := e.store.SetSessionStartedAt(startedAt); err != nil {
				return err
			}
		}
	}
	if merged := MergeStreamIdentities(storedIdent, streamIdentity); merged != "" {
		if err := e.store.SetStreamIdentity(merged); err != nil {
			return err
		}
	}
	return e.store.SetStreamLastLive(e.now())
}

// TouchStreamActivity records live stream activity so session resume windows survive relaunches.
func (e *Engine) TouchStreamActivity(at time.Time) error {
	if e == nil || e.store == nil {
		return errors.New("bot variable store unavailable")
	}
	if at.IsZero() {
		at = e.now()
	}
	return e.store.SetStreamLastLive(at)
}

func (e *Engine) clearExpiredSessionMeta(streamLastLive time.Time, sessionID int64, startedAt time.Time) {
	meta := &SessionMetaUpdate{
		UpdateSessionID:         true,
		SessionID:               sessionID,
		UpdateSessionStartedAt:  true,
		SessionStartedAt:        startedAt,
		UpdateSessionLastActive: true,
		SessionLastActive:       time.Time{},
		UpdateStreamLastLive:    true,
		StreamLastLive:          streamLastLive,
		UpdateStreamIdentity:    true,
		StreamIdentity:          "",
	}
	if err := e.store.ResetSessionState(e.declaredSessionDefaults(), meta); err != nil && e.bridge.Logf != nil {
		e.bridge.Logf("[Bot] Failed to reconcile expired session variables at startup: %v", err)
	}
}

// ReconcileSessionVars aligns persisted session-scoped variables with the current stream session
// or resume window at startup before going live.
func (e *Engine) ReconcileSessionVars(hasEventLog bool, latestSessionID int64, latestStartedAt, latestLastActive time.Time, resumeWindow time.Duration) {
	if e == nil || e.store == nil {
		return
	}
	if resumeWindow <= 0 {
		resumeWindow = 60 * time.Minute
	}
	now := e.now()
	storedSID := e.store.SessionID()
	storedStartedAt := e.store.SessionStartedAt()
	varLastActive := e.store.SessionLastActive()
	streamLastLive := e.store.StreamLastLive()

	if hasEventLog {
		effectiveLastActive := latestLastActive
		if latestSessionID > 0 && storedSID == latestSessionID && !SessionBindingMismatched(storedSID, storedStartedAt, latestSessionID, latestStartedAt) {
			if !streamLastLive.IsZero() && streamLastLive.After(effectiveLastActive) {
				effectiveLastActive = streamLastLive
			}
		}
		if latestSessionID > 0 && !effectiveLastActive.IsZero() && now.Sub(effectiveLastActive) <= resumeWindow {
			hasUnboundState := storedSID == 0 && (!varLastActive.IsZero() || !streamLastLive.IsZero())
			if SessionBindingMismatched(storedSID, storedStartedAt, latestSessionID, latestStartedAt) || hasUnboundState {
				e.clearExpiredSessionMeta(effectiveLastActive, latestSessionID, latestStartedAt)
			}
			return
		}
		expiredBound := storedSID > 0
		expiredStream := !streamLastLive.IsZero() && now.Sub(streamLastLive) > resumeWindow
		expiredVars := !varLastActive.IsZero() && now.Sub(varLastActive) > resumeWindow
		if expiredBound || expiredStream || expiredVars {
			e.clearExpiredSessionMeta(time.Time{}, 0, time.Time{})
		}
		return
	}

	lastActive := streamLastLive
	if varLastActive.After(lastActive) {
		lastActive = varLastActive
	}
	if !lastActive.IsZero() && now.Sub(lastActive) > resumeWindow {
		e.clearExpiredSessionMeta(time.Time{}, 0, time.Time{})
	}
}

// ResetSessionVars clears all session-scoped variables and re-seeds declared session defaults.
func (e *Engine) ResetSessionVars() {
	if err := e.ResetSessionVarsWithError(); err != nil && e.bridge.Logf != nil {
		e.bridge.Logf("[Bot] Failed to reset session variables: %v", err)
	}
}

// ResetSessionVarsWithError atomically clears all session-scoped variables, re-seeds declared session defaults,
// and returns any underlying store error.
func (e *Engine) ResetSessionVarsWithError() error {
	if e == nil || e.store == nil {
		return errors.New("bot variable store unavailable")
	}
	return e.store.ResetSessionState(e.declaredSessionDefaults(), nil)
}

// ResetDeclaredVar resets a declared global or session variable in the store to its configured default value.
func (e *Engine) ResetDeclaredVar(scope, name string) error {
	if e.store == nil {
		return errors.New("bot variable store unavailable")
	}
	cleanName := strings.TrimSpace(name)
	wantSession := strings.EqualFold(strings.TrimSpace(scope), "session") || strings.EqualFold(strings.TrimSpace(scope), "global_ephemeral")
	cfg := e.currentBotConfig()
	for _, v := range cfg.Variables {
		isSession := strings.EqualFold(strings.TrimSpace(v.Scope), "session")
		if isSession == wantSession && strings.EqualFold(strings.TrimSpace(v.Name), cleanName) {
			return e.store.SetGlobalVar(v.Name, v.Kind, v.DefaultValue, isSession)
		}
	}
	return fmt.Errorf("declared variable %q not found", name)
}

func (e *Engine) syncOBS(cfg config.BotAutomationConfig) {
	if e.obs == nil {
		return
	}
	host := strings.TrimSpace(cfg.OBS.Host)
	if host == "" {
		host = config.DefaultOBSHost
	}
	port := cfg.OBS.Port
	if port <= 0 {
		port = config.DefaultOBSPort
	}

	e.mu.Lock()
	shouldRun := cfg.OBS.Enabled && cfg.OBS.AutoReconnect
	changed := e.lastOBSCfg.Host != host || e.lastOBSCfg.Port != port || e.lastOBSCfg.Enabled != cfg.OBS.Enabled || e.lastOBSCfg.AutoReconnect != cfg.OBS.AutoReconnect
	e.lastOBSCfg = config.BotOBSConfig{
		Enabled:       cfg.OBS.Enabled,
		AutoReconnect: cfg.OBS.AutoReconnect,
		Host:          host,
		Port:          port,
	}
	e.mu.Unlock()

	if !shouldRun {
		if changed && e.obs.Status().State != obs.StateDisconnected {
			e.obs.Disconnect()
		}
		return
	}
	if changed || e.obs.Status().State == obs.StateDisconnected {
		pw := ""
		if e.bridge.GetOBSPassword != nil {
			pw = e.bridge.GetOBSPassword()
		}
		e.obs.StartAutoReconnect(host, port, pw)
	}
}

// ClearQueues clears all queued and currently running bot jobs.
func (e *Engine) ClearQueues() {
	if e.queues != nil {
		e.queues.ClearQueues()
	}
}

// QueueStats returns live queue counts for the UI.
func (e *Engine) QueueStats() []QueueStat {
	if e.queues == nil {
		return nil
	}
	return e.queues.Stats()
}

// PauseQueue pauses execution of the named bot queue (or "default" if empty).
func (e *Engine) PauseQueue(nameOrID string) bool {
	if e.queues == nil {
		return false
	}
	return e.queues.PauseQueue(nameOrID)
}

// ResumeQueue resumes the named paused bot queue, optionally clearing pending jobs.
func (e *Engine) ResumeQueue(nameOrID string, clear bool) bool {
	if e.queues == nil {
		return false
	}
	return e.queues.ResumeQueue(nameOrID, clear)
}

// PauseAllQueues pauses all bot execution queues.
func (e *Engine) PauseAllQueues() {
	if e.queues != nil {
		e.queues.PauseAllQueues()
	}
}

// ResumeAllQueues resumes all paused bot execution queues, optionally clearing pending jobs.
func (e *Engine) ResumeAllQueues(clear bool) {
	if e.queues != nil {
		e.queues.ResumeAllQueues(clear)
	}
}

// ResolveCommandCooldownKey resolves a command ID, name, or trigger to its cooldown tracker key.
func (e *Engine) ResolveCommandCooldownKey(cmdIDOrName string) (string, bool) {
	needle := strings.TrimSpace(cmdIDOrName)
	if needle == "" {
		return "", false
	}
	cfg := e.currentBotConfig()
	for _, cmd := range cfg.Commands {
		if cmd.ID == needle || strings.EqualFold(cmd.Name, needle) || strings.EqualFold(cmd.Trigger, needle) {
			return "cmd:" + cmd.ID + ":" + cmd.Trigger, true
		}
	}
	return "", false
}

// ResetCommandGlobalCooldown clears any active global cooldown for the specified command.
func (e *Engine) ResetCommandGlobalCooldown(cmdIDOrName string) bool {
	key, ok := e.ResolveCommandCooldownKey(cmdIDOrName)
	if !ok || e.cooldowns == nil {
		return false
	}
	e.cooldowns.resetGlobal(key)
	return true
}

// AddCommandGlobalCooldown extends (or starts) the global cooldown for the specified command by seconds.
func (e *Engine) AddCommandGlobalCooldown(cmdIDOrName string, seconds int) bool {
	key, ok := e.ResolveCommandCooldownKey(cmdIDOrName)
	if !ok || e.cooldowns == nil {
		return false
	}
	e.cooldowns.addGlobal(key, seconds, e.now())
	return true
}

// ResetCommandUserCooldown clears any active per-user cooldown for the specified command and user.
func (e *Engine) ResetCommandUserCooldown(cmdIDOrName, platform, userID string) bool {
	key, ok := e.ResolveCommandCooldownKey(cmdIDOrName)
	if !ok || e.cooldowns == nil {
		return false
	}
	e.cooldowns.resetUser(key, platform, userID)
	return true
}

// AddCommandUserCooldown extends (or starts) a per-user cooldown for the specified command and user by seconds.
func (e *Engine) AddCommandUserCooldown(cmdIDOrName, platform, userID string, seconds int) bool {
	key, ok := e.ResolveCommandCooldownKey(cmdIDOrName)
	if !ok || e.cooldowns == nil {
		return false
	}
	e.cooldowns.addUser(key, platform, userID, seconds, e.now())
	return true
}

// ResetCommandAllUserCooldowns clears all per-user cooldowns for the specified command.
func (e *Engine) ResetCommandAllUserCooldowns(cmdIDOrName string) bool {
	key, ok := e.ResolveCommandCooldownKey(cmdIDOrName)
	if !ok || e.cooldowns == nil {
		return false
	}
	e.cooldowns.resetAllUsers(key)
	return true
}

// ConnectOBS connects to OBS WebSocket v5 using configured host, port, and password.
func (e *Engine) ConnectOBS(ctx context.Context) error {
	if e.obs == nil {
		return errors.New("obs client unavailable")
	}
	cfg := e.currentBotConfig()
	host := strings.TrimSpace(cfg.OBS.Host)
	if host == "" {
		host = config.DefaultOBSHost
	}
	port := cfg.OBS.Port
	if port <= 0 {
		port = config.DefaultOBSPort
	}
	var pw string
	if e.bridge.GetOBSPassword != nil {
		pw = e.bridge.GetOBSPassword()
	}
	return e.obs.Connect(ctx, host, port, pw)
}

// DisconnectOBS closes any active OBS WebSocket connection.
func (e *Engine) DisconnectOBS() {
	if e.obs != nil {
		e.obs.Disconnect()
	}
}

// Close stops timers, queues, OBS connection, and the SQLite variable store.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	close(e.stopCh)
	e.mu.Unlock()

	if e.queues != nil {
		e.queues.Close()
	}
	if e.obs != nil {
		e.obs.Disconnect()
	}
	if e.store != nil {
		return e.store.Close()
	}
	return nil
}

func (e *Engine) currentBotConfig() config.BotAutomationConfig {
	if e.bridge.GetConfig != nil {
		if cfg := e.bridge.GetConfig(); cfg != nil {
			return cfg.Bot
		}
	}
	return config.DefaultBotAutomationConfig()
}

// OnEvent evaluates normalized stream events against enabled chat commands and platform triggers.
// Returns consumeTTS=true if a matching enabled command suppresses TTS speaking for this message.
func (e *Engine) OnEvent(ev *chat.Event) (consumeTTS bool) {
	if ev == nil {
		return false
	}
	cfg := e.currentBotConfig()
	if !cfg.Enabled {
		return false
	}

	if ev.Kind == chat.EventKindMessage {
		e.chatLines.Add(1)
	}

	if ev.Kind == chat.EventKindRedemption && e.store != nil && strings.TrimSpace(ev.RewardID) != "" && strings.TrimSpace(ev.UserID) != "" {
		_ = e.store.IncrementRewardUserCounter(ev.RewardID, ev.UserID, ev.UserName, ev.DisplayName)
	}

	now := e.now()
	userKey := strings.ToLower(strings.TrimSpace(ev.Platform + ":" + ev.UserID + ":" + ev.UserName))

	// 1. Evaluate chat commands
	if ev.Kind == chat.EventKindMessage {
		cmdText := stripReplyMentionForCommand(ev)
		for _, cmd := range cfg.Commands {
			if !cmd.Enabled || strings.TrimSpace(cmd.ActionID) == "" {
				continue
			}
			matched, rawInput, positional, captures := matchCommandPattern(cmd, cmdText)
			if !matched {
				continue
			}
			if !userAuthorizedForCommand(cmd, ev, e.store) {
				continue
			}
			if !e.cooldowns.allowAndStamp("cmd:"+cmd.ID+":"+cmd.Trigger, userKey, cmd.GlobalCooldownSec, cmd.UserCooldownSec, now) {
				e.OnPluginTrigger("command_cooldown", map[string]string{
					"command":   cmd.Trigger,
					"commandId": cmd.ID,
					"user":      ev.UserName,
					"userId":    ev.UserID,
					"platform":  ev.Platform,
					"channel":   ev.Channel,
				})
				continue
			}
			args := buildEventArgs(ev, rawInput, positional)
			if len(captures) > 0 {
				maps.Copy(args, captures)
			}
			args["triggerName"] = "Command"
			args["command"] = cmd.Trigger
			args["commandId"] = cmd.ID
			cmdName := strings.TrimSpace(cmd.Name)
			if cmdName == "" {
				cmdName = cmd.Trigger
			}
			args["commandName"] = cmdName
			args["eventType"] = "CommandTriggered"
			if ev.Platform != "" {
				args["commandSource"] = ev.Platform
			}
			e.injectUserGroupsArg(args, ev)
			e.injectCachedBroadcasterArgs(args, ev.Platform)
			if e.bridge.OnCommandTriggered != nil {
				e.bridge.OnCommandTriggered(cmd, ev, rawInput)
			}
			e.dispatchActionByID(cfg, cmd.ActionID, args, ev.Platform, ev.UserID, ev.Channel, ev.ID, false)
			if cmd.ConsumeTTS {
				consumeTTS = true
			}
		}

		// 1b. Evaluate First Words triggers (first chat message from user in this session).
		if userKey != "" {
			e.mu.Lock()
			isFirst := !e.firstWordsSeen[userKey]
			if isFirst {
				e.firstWordsSeen[userKey] = true
			}
			e.mu.Unlock()
			if isFirst {
				for _, tr := range cfg.Triggers {
					if !tr.Enabled || !strings.EqualFold(strings.TrimSpace(tr.Source), "platform_event") ||
						!strings.EqualFold(strings.TrimSpace(tr.EventKind), "first_words") || strings.TrimSpace(tr.ActionID) == "" {
						continue
					}
					if p := strings.TrimSpace(tr.Platform); p != "" && !strings.EqualFold(p, ev.Platform) {
						continue
					}
					if (tr.CooldownSec > 0 || tr.UserCooldownSec > 0) && !e.cooldowns.allowAndStamp("trig:"+tr.ID, userKey, tr.CooldownSec, tr.UserCooldownSec, now) {
						continue
					}
					args := buildEventArgs(ev, ev.Text, strings.Fields(ev.Text))
					args["triggerId"] = tr.ID
					args["triggerName"] = "First Words"
					e.injectUserGroupsArg(args, ev)
					e.injectCachedBroadcasterArgs(args, ev.Platform)
					e.dispatchActionByID(cfg, tr.ActionID, args, ev.Platform, ev.UserID, ev.Channel, ev.ID, false)
					if tr.ConsumeTTS {
						consumeTTS = true
					}
				}
			}
		}
	}

	// 2. Evaluate platform event triggers
	for _, tr := range cfg.Triggers {
		if !matchPlatformTrigger(tr, ev) || strings.TrimSpace(tr.ActionID) == "" {
			continue
		}
		if (tr.CooldownSec > 0 || tr.UserCooldownSec > 0) && !e.cooldowns.allowAndStamp("trig:"+tr.ID, userKey, tr.CooldownSec, tr.UserCooldownSec, now) {
			continue
		}
		args := buildEventArgs(ev, ev.Text, platformTriggerPositionalArgs(ev))
		args["triggerId"] = tr.ID
		args["triggerName"] = string(ev.Kind)
		e.injectUserGroupsArg(args, ev)
		e.injectCachedBroadcasterArgs(args, ev.Platform)
		e.dispatchActionByID(cfg, tr.ActionID, args, ev.Platform, ev.UserID, ev.Channel, ev.ID, false)
		if tr.ConsumeTTS {
			consumeTTS = true
		}
	}

	return consumeTTS
}

func (e *Engine) injectUserGroupsArg(args map[string]string, ev *chat.Event) {
	if args == nil || ev == nil || e.store == nil {
		return
	}
	uid := strings.TrimSpace(ev.UserID)
	if uid == "" {
		uid = strings.TrimSpace(ev.UserName)
	}
	if uid == "" {
		return
	}
	groups := e.store.UserGroups(ev.Platform, uid)
	if len(groups) > 0 {
		args["userGroups"] = strings.Join(groups, ",")
	}
}

func (e *Engine) injectCachedBroadcasterArgs(args map[string]string, platform string) {
	if args == nil || e.bridge.LookupBroadcasterInfo == nil {
		return
	}
	id, login, disp := e.bridge.LookupBroadcasterInfo(platform)
	if id == "" && login == "" && disp == "" {
		return
	}
	if disp == "" {
		disp = login
	}
	if args["broadcastUser"] == "" && disp != "" {
		args["broadcastUser"] = disp
	}
	if args["broadcastUserName"] == "" && login != "" {
		args["broadcastUserName"] = login
	}
	if args["broadcastUserId"] == "" && id != "" {
		args["broadcastUserId"] = id
	}
	broadcaster := login
	if broadcaster == "" {
		broadcaster = disp
	}
	if args["broadcaster"] == "" && broadcaster != "" {
		args["broadcaster"] = broadcaster
	}
	if args["broadcasterId"] == "" && id != "" {
		args["broadcasterId"] = id
	}
}

func (e *Engine) now() time.Time {
	if e.nowFunc != nil {
		return e.nowFunc()
	}
	return time.Now()
}

// OnVoiceTranscript evaluates finalized Whisper STT transcripts against enabled voice command triggers.
func (e *Engine) OnVoiceTranscript(transcript string) VoiceTranscriptEvent {
	return e.evaluateVoiceTranscript(transcript, false)
}

// TestVoiceTranscript evaluates transcript against enabled voice commands without requiring Whisper audio,
// optionally executing matched actions when execute is true.
func (e *Engine) TestVoiceTranscript(transcript string, execute bool) VoiceTranscriptEvent {
	return e.evaluateVoiceTranscript(transcript, !execute)
}

func (e *Engine) evaluateVoiceTranscript(transcript string, dryRun bool) VoiceTranscriptEvent {
	now := e.now()
	trimmed := strings.TrimSpace(transcript)
	ev := VoiceTranscriptEvent{
		Timestamp:  now,
		RawText:    trimmed,
		Normalized: NormalizeVoiceText(trimmed),
	}

	var fullCfg *config.Config
	if e.bridge.GetConfig != nil {
		fullCfg = e.bridge.GetConfig()
	}
	var cfg config.BotAutomationConfig
	var wakeWord string
	wakeWindowSec := config.DefaultVoiceWakeWindowSec
	if fullCfg != nil {
		cfg = fullCfg.Bot
		wakeWord = strings.TrimSpace(fullCfg.VoiceDetection.WakeWord)
		wakeWindowSec = fullCfg.VoiceDetection.EffectiveWakeWindowSec()
	} else {
		cfg = e.currentBotConfig()
	}
	ev.WakeWord = wakeWord

	if !dryRun {
		if fullCfg != nil && !fullCfg.EffectiveVoiceCommandsEnabled() {
			ev.Note = "Voice commands paused (Voice Detection or Bot Automation disabled)"
			return ev
		}
		if !cfg.Enabled {
			ev.Note = "Bot Automation disabled"
			return ev
		}
	}
	if trimmed == "" {
		ev.Note = "Empty transcript"
		return ev
	}

	actionNames := make(map[string]string, len(cfg.Actions))
	for _, act := range cfg.Actions {
		name := strings.TrimSpace(act.Name)
		if name == "" {
			name = act.ID
		}
		actionNames[act.ID] = name
	}

	var (
		hasWake                  = wakeWord != ""
		wakeMatchedSameUtterance bool
		afterWake                string
		windowArmed              bool
		standaloneWake           bool
	)
	if hasWake {
		wakeMatchedSameUtterance, afterWake = stripWakeWord(trimmed, wakeWord)
		e.mu.Lock()
		windowArmed = !e.wakeArmedUntil.IsZero() && now.Before(e.wakeArmedUntil)
		if wakeMatchedSameUtterance && strings.TrimSpace(afterWake) == "" {
			standaloneWake = true
			if !dryRun {
				e.wakeArmedUntil = now.Add(time.Duration(wakeWindowSec) * time.Second)
			}
		}
		e.mu.Unlock()
	}

	switch {
	case !hasWake:
		ev.WakeState = ""
		ev.Effective = trimmed
	case standaloneWake:
		ev.WakeState = "armed"
		ev.Effective = ""
	case wakeMatchedSameUtterance:
		ev.WakeState = "same_utterance"
		ev.Effective = afterWake
	case windowArmed:
		ev.WakeState = "armed_window"
		ev.Effective = trimmed
	default:
		ev.WakeState = "waiting"
		ev.Effective = trimmed
	}

	type pendingDispatch struct {
		vc   config.BotVoiceCommandDef
		text string
	}
	var dispatches []pendingDispatch
	var consumedArmedWindow bool
	var firedNames []string
	var matchedNames []string

	for _, vc := range cfg.VoiceCommands {
		if !vc.Enabled || strings.TrimSpace(vc.ActionID) == "" {
			continue
		}
		if standaloneWake && !vc.IgnoreWakeWord {
			continue
		}

		var ok bool
		var matchedText string
		if !vc.IgnoreWakeWord && hasWake && ev.WakeState == "waiting" {
			if wouldMatch, text := matchVoicePhrase(vc, trimmed); wouldMatch {
				ev.Matches = append(ev.Matches, VoiceCommandMatch{
					CommandID:   vc.ID,
					CommandName: vc.Name,
					Phrase:      vc.Phrase,
					MatchMode:   vc.MatchMode,
					ActionID:    vc.ActionID,
					ActionName:  actionNames[vc.ActionID],
					MatchedText: text,
					Fired:       false,
					SkipReason:  fmt.Sprintf("waiting for wake phrase %q", wakeWord),
				})
			}
			continue
		}

		if vc.IgnoreWakeWord || !hasWake || ev.WakeState == "armed_window" {
			ok, matchedText = matchVoicePhrase(vc, trimmed)
		} else if ev.WakeState == "same_utterance" {
			ok, matchedText = matchVoicePhrase(vc, afterWake)
			if !ok {
				ok, matchedText = matchVoicePhrase(vc, trimmed)
			}
		}
		if !ok {
			continue
		}

		actName := actionNames[vc.ActionID]
		if !dryRun && vc.CooldownSec > 0 && !e.cooldowns.allowAndStamp("voice:"+vc.ID+":"+vc.Phrase, "", vc.CooldownSec, 0, now) {
			ev.Matches = append(ev.Matches, VoiceCommandMatch{
				CommandID:   vc.ID,
				CommandName: vc.Name,
				Phrase:      vc.Phrase,
				MatchMode:   vc.MatchMode,
				ActionID:    vc.ActionID,
				ActionName:  actName,
				MatchedText: matchedText,
				Fired:       false,
				SkipReason:  fmt.Sprintf("cooldown (%ds)", vc.CooldownSec),
			})
			continue
		}

		if !vc.IgnoreWakeWord && ev.WakeState == "armed_window" {
			consumedArmedWindow = true
		}

		skipReason := ""
		if dryRun {
			skipReason = "dry run"
		}
		ev.Matches = append(ev.Matches, VoiceCommandMatch{
			CommandID:   vc.ID,
			CommandName: vc.Name,
			Phrase:      vc.Phrase,
			MatchMode:   vc.MatchMode,
			ActionID:    vc.ActionID,
			ActionName:  actName,
			MatchedText: matchedText,
			Fired:       !dryRun,
			SkipReason:  skipReason,
		})
		matchedNames = append(matchedNames, vc.Name)
		if !dryRun {
			firedNames = append(firedNames, vc.Name)
			dispatches = append(dispatches, pendingDispatch{vc: vc, text: matchedText})
		}
	}

	if !dryRun {
		if consumedArmedWindow {
			e.mu.Lock()
			e.wakeArmedUntil = time.Time{}
			e.mu.Unlock()
		}
		for _, d := range dispatches {
			args := map[string]string{
				"user":        "",
				"displayName": "",
				"transcript":  d.text,
				"rawInput":    d.text,
				"voicePhrase": d.vc.Phrase,
			}
			e.injectCachedBroadcasterArgs(args, "twitch")
			e.dispatchActionByID(cfg, d.vc.ActionID, args, "", "", "", "", false)
		}
	}

	switch {
	case len(firedNames) > 0:
		ev.Note = "Triggered: " + strings.Join(firedNames, ", ")
	case dryRun && len(matchedNames) > 0:
		ev.Note = "Would trigger: " + strings.Join(matchedNames, ", ")
	case standaloneWake:
		if dryRun {
			ev.Note = fmt.Sprintf("Would arm wake phrase %q for %ds", wakeWord, wakeWindowSec)
		} else {
			ev.Note = fmt.Sprintf("Wake phrase %q armed for %ds", wakeWord, wakeWindowSec)
		}
	case len(ev.Matches) > 0:
		ev.Note = "Skipped: " + ev.Matches[0].SkipReason
	case ev.WakeState == "waiting":
		ev.Note = fmt.Sprintf("Waiting for wake phrase %q", wakeWord)
	default:
		ev.Note = "No voice command matched"
	}
	if dryRun && (!cfg.Enabled || (fullCfg != nil && !fullCfg.EffectiveVoiceCommandsEnabled())) {
		ev.Note += " (live voice commands currently paused)"
	}

	return ev
}

// OnPluginTrigger dispatches a custom plugin trigger emitted via Host.EmitTrigger.
func (e *Engine) OnPluginTrigger(triggerID string, args map[string]string) {
	cfg := e.currentBotConfig()
	if !cfg.Enabled || strings.TrimSpace(triggerID) == "" {
		return
	}
	now := e.now()
	plat := strings.ToLower(strings.TrimSpace(args["platform"]))
	uid := strings.ToLower(strings.TrimSpace(args["userId"]))
	uname := strings.ToLower(strings.TrimSpace(args["userName"]))
	if uname == "" {
		uname = strings.ToLower(strings.TrimSpace(args["user"]))
	}
	var userKey string
	if uid != "" || uname != "" {
		if uid == "" {
			uid = uname
		}
		userKey = plat + ":" + uid + ":" + uname
	}
	for _, tr := range cfg.Triggers {
		if !tr.Enabled || !strings.EqualFold(strings.TrimSpace(tr.Source), "plugin_trigger") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(tr.EventKind), strings.TrimSpace(triggerID)) {
			continue
		}
		if (tr.CooldownSec > 0 || tr.UserCooldownSec > 0) && !e.cooldowns.allowAndStamp("plugtrig:"+tr.ID, userKey, tr.CooldownSec, tr.UserCooldownSec, now) {
			continue
		}
		merged := maps.Clone(args)
		if merged == nil {
			merged = make(map[string]string)
		}
		merged["triggerId"] = triggerID
		replyID := strings.TrimSpace(merged["messageId"])
		if replyID == "" {
			replyID = strings.TrimSpace(merged["msgId"])
		}
		e.dispatchActionByID(cfg, tr.ActionID, merged, merged["platform"], merged["userId"], merged["channel"], replyID, false)
	}
}

func (e *Engine) onOBSEvent(ev obs.Event) {
	if strings.TrimSpace(ev.Type) == "" {
		return
	}
	if e.bridge.OnOBSEvent != nil {
		e.bridge.OnOBSEvent(ev)
	}
	cfg := e.currentBotConfig()
	if !cfg.Enabled {
		return
	}
	now := time.Now()
	for _, tr := range cfg.Triggers {
		if !tr.Enabled || !strings.EqualFold(strings.TrimSpace(tr.Source), "obs_event") {
			continue
		}
		if !matchOBSEventKind(tr.EventKind, ev.Type) {
			continue
		}
		if filter := strings.TrimSpace(tr.OBSInputFilter); filter != "" {
			inputName, _ := ev.Data["inputName"].(string)
			sceneName, _ := ev.Data["sceneName"].(string)
			if !strings.EqualFold(strings.TrimSpace(inputName), filter) && !strings.EqualFold(strings.TrimSpace(sceneName), filter) {
				continue
			}
		}
		var muteState string
		if strings.EqualFold(ev.Type, "InputMuteStateChanged") {
			muted, _ := ev.Data["inputMuted"].(bool)
			if muted {
				muteState = "muted"
			} else {
				muteState = "unmuted"
			}
			wantMute := strings.ToLower(strings.TrimSpace(tr.OBSMuteState))
			if (wantMute == "muted" && !muted) || (wantMute == "unmuted" && muted) {
				continue
			}
		}
		if tr.CooldownSec > 0 && !e.cooldowns.allowAndStamp("obstrig:"+tr.ID, "", tr.CooldownSec, 0, now) {
			continue
		}
		args := map[string]string{"obsEvent": ev.Type}
		for k, v := range ev.Data {
			args[k] = fmt.Sprint(v)
		}
		if muteState != "" {
			args["muteState"] = muteState
		}
		e.dispatchActionByID(cfg, tr.ActionID, args, "", "", "", "", false)
	}
}

// RunActionByID invokes an action by ID or name (used by UI "Test Run", plugins, and sub-actions).
func (e *Engine) RunActionByID(actionIDOrName string, args map[string]string, runImmediately bool) error {
	return e.runAction(actionIDOrName, args, runImmediately, "")
}

// TestActionByID synchronously executes an action with isTest=true and captures a full step-by-step
// execution trace and variable mutation summary for the UI "Test Run" results dialog.
func (e *Engine) TestActionByID(ctx context.Context, actionIDOrName string, args map[string]string) (*ActionRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := e.currentBotConfig()
	target := strings.TrimSpace(actionIDOrName)
	if target == "" {
		return nil, errors.New("action ID or name cannot be empty")
	}
	var found *config.BotActionDef
	for i := range cfg.Actions {
		if cfg.Actions[i].ID == target || strings.EqualFold(cfg.Actions[i].Name, target) {
			cp := cfg.Actions[i]
			found = &cp
			break
		}
	}
	if found == nil {
		return nil, fmt.Errorf("bot action %q not found", actionIDOrName)
	}

	started := time.Now()
	inputCopy := maps.Clone(args)
	if inputCopy == nil {
		inputCopy = make(map[string]string)
	}
	plat := strings.TrimSpace(inputCopy["platform"])
	if plat == "" {
		plat = "twitch"
	}
	e.injectCachedBroadcasterArgs(inputCopy, plat)
	res := &ActionRunResult{
		ActionID:   found.ID,
		ActionName: traceActionLabel(found.Name, found.ID),
		StartedAt:  started,
		InputArgs:  maps.Clone(inputCopy),
	}

	if !found.Enabled {
		res.Status = "disabled"
		res.Duration = time.Since(started)
		return res, nil
	}

	st := &execState{
		ctx:      ctx,
		args:     inputCopy,
		platform: inputCopy["platform"],
		userID:   inputCopy["userId"],
		channel:  inputCopy["channel"],
		replyID:  inputCopy["messageId"],
		isTest:   true,
		trace:    res,
	}

	e.executeAction(ctx, cfg, *found, st)
	res.Duration = time.Since(started)
	if len(st.actionVars) > 0 {
		finalVars := make(map[string]string, len(st.actionVars))
		for k, v := range st.actionVars {
			finalVars[k] = maskSensitiveValue(v, st.actionVarSensitive[k])
		}
		res.FinalActionVars = finalVars
	}
	if len(st.args) > 0 {
		res.FinalArgs = maps.Clone(st.args)
	}

	var firstErr string
	for _, step := range res.Steps {
		if step.Status == StepStatusError {
			firstErr = step.Detail
			break
		}
	}
	switch {
	case ctx.Err() != nil:
		res.Status = "canceled"
		res.Error = ctx.Err().Error()
	case firstErr != "":
		res.Status = "error"
		res.Error = firstErr
	case st.broken:
		res.Status = "stopped"
	default:
		res.Status = "completed"
	}
	return res, nil
}

// RunActionAsync invokes an action asynchronously via the bot execution queues so callers (such as HTTP
// or plugin RPC handlers) never block on long-running delay sub-actions. When bypassQueue is true, the
// action is dispatched onto the built-in non-blocking "concurrent" queue instead of its configured queue.
func (e *Engine) RunActionAsync(actionIDOrName string, args map[string]string, bypassQueue bool) error {
	queueOverride := ""
	if bypassQueue {
		queueOverride = "concurrent"
	}
	return e.runAction(actionIDOrName, args, false, queueOverride)
}

func (e *Engine) runAction(actionIDOrName string, args map[string]string, runImmediately bool, queueOverride string) error {
	cfg := e.currentBotConfig()
	target := strings.TrimSpace(actionIDOrName)
	if target == "" {
		return errors.New("action ID or name cannot be empty")
	}
	for _, act := range cfg.Actions {
		if act.ID == target || strings.EqualFold(act.Name, target) {
			e.dispatchActionByIDWithQueue(cfg, act.ID, args, args["platform"], args["userId"], args["channel"], args["messageId"], runImmediately, queueOverride)
			return nil
		}
	}
	return fmt.Errorf("bot action %q not found", actionIDOrName)
}

// TestTrigger synthesizes a realistic event matching tr and runs its bound action for UI testing.
func (e *Engine) TestTrigger(tr config.BotTriggerDef) error {
	cfg := e.currentBotConfig()
	actionID := strings.TrimSpace(tr.ActionID)
	if actionID == "" {
		return errors.New("trigger has no bound action")
	}
	var found *config.BotActionDef
	for i := range cfg.Actions {
		if cfg.Actions[i].ID == actionID || strings.EqualFold(cfg.Actions[i].Name, actionID) {
			cp := cfg.Actions[i]
			found = &cp
			break
		}
	}
	if found == nil {
		return fmt.Errorf("bound action %q not found", actionID)
	}
	if !found.Enabled {
		return fmt.Errorf("bound action %q is disabled", found.Name)
	}

	src := strings.ToLower(strings.TrimSpace(tr.Source))
	if src == "" {
		src = "platform_event"
	}

	switch src {
	case "plugin_trigger":
		args := map[string]string{
			"triggerId":   tr.EventKind,
			"platform":    strings.TrimSpace(tr.Platform),
			"user":        "tester",
			"displayName": "Tester",
			"userId":      "test-user-1",
		}
		if e.bridge.LookupPluginTriggerSamples != nil {
			for k, v := range e.bridge.LookupPluginTriggerSamples(tr.EventKind) {
				if strings.TrimSpace(k) == "" || v == "" {
					continue
				}
				if k == "platform" && strings.TrimSpace(tr.Platform) != "" {
					continue
				}
				args[k] = v
			}
			args["triggerId"] = tr.EventKind
		}
		replyID := strings.TrimSpace(args["messageId"])
		if replyID == "" {
			replyID = strings.TrimSpace(args["msgId"])
		}
		e.dispatchAction(cfg, found.ID, args, args["platform"], args["userId"], args["channel"], replyID, false, "", true, false)
		return nil
	case "obs_event":
		args := map[string]string{
			"obsEvent":  tr.EventKind,
			"triggerId": tr.ID,
		}
		switch strings.ToLower(strings.TrimSpace(tr.EventKind)) {
		case "inputmutestatechanged":
			inputName := strings.TrimSpace(tr.OBSInputFilter)
			if inputName == "" {
				inputName = "Mic/Aux"
			}
			muted := !strings.EqualFold(strings.TrimSpace(tr.OBSMuteState), "unmuted")
			muteState := "muted"
			if !muted {
				muteState = "unmuted"
			}
			args["inputName"] = inputName
			args["inputMuted"] = strconv.FormatBool(muted)
			args["muteState"] = muteState
		case "connected":
			args["address"] = "127.0.0.1:4455"
		default:
			sceneName := "Main Scene"
			if strings.TrimSpace(tr.OBSInputFilter) != "" {
				sceneName = strings.TrimSpace(tr.OBSInputFilter)
			}
			args["sceneName"] = sceneName
		}
		e.dispatchAction(cfg, found.ID, args, "", "", "", "", false, "", true, false)
		return nil
	default:
		ev := synthesizeTestTriggerEvent(tr)
		args := buildEventArgs(ev, ev.Text, platformTriggerPositionalArgs(ev))
		args["triggerId"] = tr.ID
		e.dispatchAction(cfg, found.ID, args, ev.Platform, ev.UserID, ev.Channel, ev.ID, false, "", true, false)
		return nil
	}
}

func platformTriggerPositionalArgs(ev *chat.Event) []string {
	if ev == nil {
		return nil
	}
	if ev.Kind == chat.EventKindMessage || ev.Kind == chat.EventKindRedemption {
		return strings.Fields(ev.Text)
	}
	return nil
}

func synthesizeTestTriggerEvent(tr config.BotTriggerDef) *chat.Event {
	plat := strings.ToLower(strings.TrimSpace(tr.Platform))
	if plat == "" {
		plat = "twitch"
	}
	kind := chat.EventKind(strings.ToLower(strings.TrimSpace(tr.EventKind)))
	if kind == "" || kind == "any_paid" {
		switch plat {
		case "youtube":
			kind = chat.EventKindSuperChat
		case "kick", "tiktok":
			kind = chat.EventKindGift
		default:
			kind = chat.EventKindCheer
		}
	}

	amt := tr.MinAmount
	if amt <= 0 {
		switch kind {
		case chat.EventKindCheer:
			amt = 100
		case chat.EventKindRedemption:
			amt = 500
		case chat.EventKindSuperChat, chat.EventKindSuperSticker, chat.EventKindCharityDonation:
			amt = 10
		case chat.EventKindGift:
			amt = 100
		case chat.EventKindRaid:
			amt = 25
		case chat.EventKindLike:
			amt = 15
		default:
			amt = 1
		}
	}
	if tr.MaxAmount > 0 && amt > tr.MaxAmount {
		amt = tr.MaxAmount
	}

	item := strings.TrimSpace(tr.RewardFilter)
	if item == "" {
		switch kind {
		case chat.EventKindRedemption:
			item = "Hydrate"
		case chat.EventKindGift:
			switch plat {
			case "tiktok":
				item = "Rose"
			case "youtube":
				item = "Heart"
			default:
				item = "Kicks"
			}
		case chat.EventKindSuperSticker:
			item = "Super Sticker"
		}
	}

	ev := &chat.Event{
		ID:          fmt.Sprintf("test-trig-%d", time.Now().UnixNano()),
		Platform:    plat,
		Channel:     "testchannel",
		Kind:        kind,
		Timestamp:   time.Now(),
		UserID:      "test-user-1",
		UserName:    "tester",
		DisplayName: "Tester",
		Text:        "Test trigger message",
		Amount:      amt,
		Count:       max(1, int(amt)),
		RewardTitle: item,
		ItemName:    item,
	}

	switch kind {
	case chat.EventKindCheer:
		ev.Currency = "bits"
		ev.UnitAmount = 1
	case chat.EventKindRedemption:
		ev.Currency = "points"
		ev.RewardID = "test-reward-id"
	case chat.EventKindSuperChat, chat.EventKindSuperSticker, chat.EventKindCharityDonation, chat.EventKind("donation"):
		ev.Currency = "USD"
		ev.UnitAmount = amt
		ev.Count = 1
	case chat.EventKindGift:
		switch plat {
		case "tiktok":
			ev.Currency = "Diamonds"
			ev.Count = 1
			ev.UnitAmount = amt
		case "youtube":
			ev.Currency = "Jewels"
			ev.Count = 1
			ev.UnitAmount = amt
		default:
			ev.Currency = "kicks"
			ev.UnitAmount = 1
		}
	case chat.EventKindResub:
		ev.Months = max(1, int(amt))
		ev.Amount = 0
		ev.SubTier = "Tier 1"
	case chat.EventKindSub:
		ev.Months = 1
		ev.Amount = 0
		ev.SubTier = "Tier 1"
	case chat.EventKindGiftSub:
		ev.Amount = 0
		ev.SubTier = "Tier 1"
	case chat.EventKindLike:
		ev.Currency = "likes"
		ev.UnitAmount = amt
	case chat.EventKindRaid:
		ev.Text = fmt.Sprintf("raided with %d viewers!", max(1, int(amt)))
	case chat.EventKindFollow, chat.EventKindShare, chat.EventKindAnnouncement:
		ev.Amount = 0
		ev.Count = 0
	}
	return ev
}

func (e *Engine) dispatchActionByID(
	cfg config.BotAutomationConfig,
	actionID string,
	args map[string]string,
	platform, userID, channel, replyID string,
	runImmediately bool,
) {
	e.dispatchAction(cfg, actionID, args, platform, userID, channel, replyID, runImmediately, "", false, false)
}

func (e *Engine) dispatchActionByIDWithQueue(
	cfg config.BotAutomationConfig,
	actionID string,
	args map[string]string,
	platform, userID, channel, replyID string,
	runImmediately bool,
	queueOverride string,
) {
	e.dispatchAction(cfg, actionID, args, platform, userID, channel, replyID, runImmediately, queueOverride, false, false)
}

func (e *Engine) dispatchAction(
	cfg config.BotAutomationConfig,
	actionID string,
	args map[string]string,
	platform, userID, channel, replyID string,
	runImmediately bool,
	queueOverride string,
	isTest bool,
	isTimer bool,
) {
	var found *config.BotActionDef
	for i := range cfg.Actions {
		if cfg.Actions[i].ID == actionID || strings.EqualFold(cfg.Actions[i].Name, actionID) {
			cp := cfg.Actions[i]
			found = &cp
			break
		}
	}
	if found == nil || !found.Enabled {
		return
	}
	if !isTest && !isTimer {
		e.resetTimersForManualAction(cfg, found.ID, found.Name, e.now())
	}

	st := &execState{
		args:     maps.Clone(args),
		platform: platform,
		userID:   userID,
		channel:  channel,
		replyID:  replyID,
		isTest:   isTest,
	}
	if st.args == nil {
		st.args = make(map[string]string)
	}

	if runImmediately {
		e.executeAction(context.Background(), cfg, *found, st)
		return
	}
	if e.queues != nil {
		actionCopy := *found
		cfgCopy := cfg
		queueID := actionCopy.QueueID
		if queueOverride != "" {
			queueID = queueOverride
		}
		e.queues.Enqueue(queueID, func(ctx context.Context) {
			e.executeAction(ctx, cfgCopy, actionCopy, st)
		})
	}
}

func (e *Engine) timerLoop() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-e.stopCh:
			return
		case now := <-ticker.C:
			e.evaluateTimers(now)
		}
	}
}

func (e *Engine) resetTimersForManualAction(cfg config.BotAutomationConfig, actionID, actionName string, now time.Time) {
	if len(cfg.Timers) == 0 {
		return
	}
	lines := e.chatLines.Load()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, tm := range cfg.Timers {
		if !tm.Enabled || !tm.ResetOnManualRun || tm.IntervalSeconds <= 0 {
			continue
		}
		target := strings.TrimSpace(tm.ActionID)
		if target == "" {
			continue
		}
		if target == actionID || (actionName != "" && strings.EqualFold(target, actionName)) {
			e.timerStates[tm.ID] = timerState{lastFired: now, lastLines: lines, firedOnce: true}
		}
	}
}

type pendingTimer struct {
	name     string
	actionID string
	args     map[string]string
}

func (e *Engine) collectFiredTimers(cfg config.BotAutomationConfig, now time.Time, live bool, lines uint64) []pendingTimer {
	e.mu.Lock()
	defer e.mu.Unlock()

	wentLive := live && !e.timerWasLive
	e.timerWasLive = live

	if !cfg.Enabled || len(cfg.Timers) == 0 {
		return nil
	}

	activeIDs := make(map[string]struct{}, len(cfg.Timers))
	for _, tm := range cfg.Timers {
		if !tm.Enabled || tm.IntervalSeconds <= 0 || strings.TrimSpace(tm.ActionID) == "" {
			continue
		}
		activeIDs[tm.ID] = struct{}{}
		if _, ok := e.timerStates[tm.ID]; !ok || (wentLive && tm.LiveOnly) {
			e.timerStates[tm.ID] = timerState{lastFired: now, lastLines: lines, firedOnce: false}
		}
	}
	for id := range e.timerStates {
		if _, ok := activeIDs[id]; !ok {
			delete(e.timerStates, id)
		}
	}

	minGap := time.Duration(max(0, cfg.TimerMinGapSeconds)) * time.Second
	inGap := minGap > 0 && !e.lastAnyTimerFired.IsZero() && now.Sub(e.lastAnyTimerFired) < minGap
	pacedFired := false

	var pending []pendingTimer
	linesStr := strconv.FormatUint(lines, 10)
	n := len(cfg.Timers)
	start := e.timerCursor % n
	for offset := range n {
		idx := (start + offset) % n
		tm := cfg.Timers[idx]
		if !tm.Enabled || tm.IntervalSeconds <= 0 || strings.TrimSpace(tm.ActionID) == "" {
			continue
		}
		if !tm.IgnoreMinGap && (inGap || pacedFired) {
			continue
		}
		if tm.LiveOnly && !live {
			continue
		}
		st := e.timerStates[tm.ID]
		requiredWait := time.Duration(tm.IntervalSeconds) * time.Second
		if !st.firedOnce && tm.InitialDelaySeconds > 0 {
			requiredWait = time.Duration(tm.InitialDelaySeconds) * time.Second
		}
		if now.Sub(st.lastFired) < requiredWait {
			continue
		}
		if tm.MinChatLines > 0 && int(lines-st.lastLines) < tm.MinChatLines {
			continue
		}
		e.timerStates[tm.ID] = timerState{lastFired: now, lastLines: lines, firedOnce: true}
		if !tm.IgnoreMinGap {
			e.lastAnyTimerFired = now
			e.timerCursor = (idx + 1) % n
			if minGap > 0 {
				pacedFired = true
			}
		}
		pending = append(pending, pendingTimer{
			name:     tm.Name,
			actionID: tm.ActionID,
			args: map[string]string{
				"user":        "",
				"displayName": "",
				"timerId":     tm.ID,
				"timerName":   tm.Name,
				"triggerName": "Timed Actions",
				"chatLines":   linesStr,
			},
		})
	}
	return pending
}

func (e *Engine) evaluateTimers(now time.Time) {
	cfg := e.currentBotConfig()
	live := false
	if e.bridge.IsStreamLive != nil {
		live = e.bridge.IsStreamLive()
	}
	lines := e.chatLines.Load()

	pending := e.collectFiredTimers(cfg, now, live, lines)
	for _, d := range pending {
		e.injectCachedBroadcasterArgs(d.args, "twitch")
		e.logf("[Bot] Timer %q fired -> action %q", d.name, d.actionID)
		e.dispatchAction(cfg, d.actionID, d.args, "", "", "", "", false, "", false, true)
	}
}

func matchOBSEventKind(triggerKind, eventType string) bool {
	tk := strings.ToLower(strings.TrimSpace(triggerKind))
	et := strings.ToLower(strings.TrimSpace(eventType))
	if tk == et {
		return true
	}
	if (tk == "obsconnected" || tk == "connected") && (et == "obsconnected" || et == "connected") {
		return true
	}
	if (tk == "obsdisconnected" || tk == "disconnected") && (et == "obsdisconnected" || et == "disconnected") {
		return true
	}
	return false
}

func (e *Engine) logf(format string, args ...any) {
	if e.bridge.Logf != nil {
		e.bridge.Logf(format, args...)
	}
}
