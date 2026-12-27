package config

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

const (
	DefaultOBSHost = "127.0.0.1"
	DefaultOBSPort = 4455

	SecretOBSPassword = "bot_obs_password"

	DefaultStreamerBotHost     = "127.0.0.1"
	DefaultStreamerBotPort     = 8080
	DefaultStreamerBotEndpoint = "/"

	SecretStreamerBotServerPassword = "bot_sb_server_password"
	SecretStreamerBotBridgePassword = "bot_sb_bridge_password"

	TTSVoiceModeDefault        = "default"
	TTSVoiceModeBot            = "bot"
	TTSVoiceModeCustom         = "custom"
	BotVoiceAudioOutputSentinel = "@bot"
)

// NormalizeTTSVoiceMode normalizes a speak_tts VoiceMode string ("bot", "default", "custom", or "" for legacy unset).
func NormalizeTTSVoiceMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TTSVoiceModeBot:
		return TTSVoiceModeBot
	case TTSVoiceModeDefault:
		return TTSVoiceModeDefault
	case TTSVoiceModeCustom:
		return TTSVoiceModeCustom
	default:
		return ""
	}
}

// BotAutomationConfig configures TownCrier's Streamer.bot-class automation engine:
// triggers, commands, timed actions, Whisper voice commands, execution queues, variables, and OBS WebSocket v5.
type BotAutomationConfig struct {
	Enabled            bool                 `json:"enabled"`
	AllowRunProgram    bool                 `json:"allow_run_program,omitempty"`
	TimerMinGapSeconds int                  `json:"timer_min_gap_seconds,omitempty"`
	DeckExportMigrated bool                 `json:"deck_export_migrated,omitempty"`
	Commands           []BotCommandDef      `json:"commands,omitempty"`
	Actions            []BotActionDef       `json:"actions,omitempty"`
	Triggers           []BotTriggerDef      `json:"triggers,omitempty"`
	Timers             []BotTimerDef        `json:"timers,omitempty"`
	VoiceCommands      []BotVoiceCommandDef `json:"voice_commands,omitempty"`
	Queues             []BotQueueDef        `json:"queues,omitempty"`
	Variables          []BotVariableDef     `json:"variables,omitempty"`
	CSharpScripts      []BotCSharpScriptDef `json:"csharp_scripts,omitempty"`
	OBS                BotOBSConfig         `json:"obs"`
	StreamerBot        BotStreamerBotConfig `json:"streamerbot"`
}

// BotCSharpScriptDef persists an imported Streamer.bot C# script referenced by C# sidecar plugin actions.
type BotCSharpScriptDef struct {
	ID         string   `json:"id"`
	Name       string   `json:"name,omitempty"`
	ActionID   string   `json:"action_id,omitempty"`
	ActionName string   `json:"action_name,omitempty"`
	Code       string   `json:"code"`
	References []string `json:"references,omitempty"`
}

// BotVariableDef explicitly declares a Global, Session, or Per-Action bot variable with its type and default value.
type BotVariableDef struct {
	Name         string `json:"name"`
	Group        string `json:"group,omitempty"`
	Scope        string `json:"scope,omitempty"` // "global" (persists across restarts), "session" (resets on stream session start), "action" (per-run local)
	Kind         string `json:"kind,omitempty"`  // "string", "int", "float", "bool"
	DefaultValue string `json:"default_value,omitempty"`
	Sensitive    bool   `json:"sensitive,omitempty"`
}

// BotCommandDef defines a chat command trigger (e.g., !so, !lurk, !hug) and its permissions/cooldowns.
type BotCommandDef struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Group             string   `json:"group,omitempty"`
	Enabled           bool     `json:"enabled"`
	Trigger           string   `json:"trigger"`
	Aliases           []string `json:"aliases,omitempty"`
	MatchMode         string   `json:"match_mode,omitempty"` // "prefix" (default), "exact", "regex"
	CaseSensitive     bool     `json:"case_sensitive,omitempty"`
	ConsumeTTS        bool     `json:"consume_tts,omitempty"`
	GlobalCooldownSec int      `json:"global_cooldown_sec,omitempty"`
	UserCooldownSec   int      `json:"user_cooldown_sec,omitempty"`
	AllowedRoles      []string `json:"allowed_roles,omitempty"`  // empty = everyone; "broadcaster", "mod", "vip", "subscriber"
	AllowedGroups     []string `json:"allowed_groups,omitempty"` // optional named user groups
	Platforms         []string `json:"platforms,omitempty"`      // empty = all platforms
	ActionID          string   `json:"action_id"`
}

// BotTriggerDef binds a normalized stream, OBS, webhook, or plugin event to a BotActionDef.
type BotTriggerDef struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Group           string  `json:"group,omitempty"`
	Enabled         bool    `json:"enabled"`
	Source          string  `json:"source"`               // "platform_event", "plugin_trigger", "obs_event", "hotkey"
	EventKind       string  `json:"event_kind,omitempty"` // e.g. "follow", "sub", "cheer", "raid", "redemption", or plugin trigger_id
	Platform        string  `json:"platform,omitempty"`   // empty = any platform
	MinAmount       float64 `json:"min_amount,omitempty"`
	MaxAmount       float64 `json:"max_amount,omitempty"`
	RewardFilter    string  `json:"reward_filter,omitempty"`
	ItemFilterMode  string  `json:"item_filter_mode,omitempty"` // "exact" (default, case-insensitive), "contains", "regex"
	OBSInputFilter  string  `json:"obs_input_filter,omitempty"` // OBS input/scene name filter (blank = any)
	OBSMuteState    string  `json:"obs_mute_state,omitempty"`   // ""/"any", "muted", "unmuted" for InputMuteStateChanged
	CooldownSec     int     `json:"cooldown_sec,omitempty"`
	UserCooldownSec int     `json:"user_cooldown_sec,omitempty"`
	ConsumeTTS      bool    `json:"consume_tts,omitempty"`
	ActionID        string  `json:"action_id"`
}

// BotTimerDef runs an action periodically when interval/stream/chat-line thresholds are met.
type BotTimerDef struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Group               string `json:"group,omitempty"`
	Enabled             bool   `json:"enabled"`
	IntervalSeconds     int    `json:"interval_seconds"`
	InitialDelaySeconds int    `json:"initial_delay_seconds,omitempty"`
	LiveOnly            bool   `json:"live_only,omitempty"`
	MinChatLines        int    `json:"min_chat_lines,omitempty"`
	ResetOnManualRun    bool   `json:"reset_on_manual_run,omitempty"`
	IgnoreMinGap        bool   `json:"ignore_min_gap,omitempty"`
	ActionID            string `json:"action_id"`
}

// BotVoiceCommandDef binds a local Whisper STT transcript match to a BotActionDef.
type BotVoiceCommandDef struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Group          string `json:"group,omitempty"`
	Enabled        bool   `json:"enabled"`
	Phrase         string `json:"phrase"`
	MatchMode      string `json:"match_mode,omitempty"` // "contains" (default), "phonetic", "exact", "regex"
	IgnoreWakeWord bool   `json:"ignore_wake_word,omitempty"`
	CooldownSec    int    `json:"cooldown_sec,omitempty"`
	ActionID       string `json:"action_id"`
}

// BotQueueDef defines a named action execution queue.
type BotQueueDef struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Blocking   bool   `json:"blocking"`
	MaxPending int    `json:"max_pending,omitempty"`
}

// BotDeckVisualDef configures default or dynamically updated external deck tile appearance
// (PoundControl, Elgato Stream Deck, and companion surfaces) for a Bot Action.
type BotDeckVisualDef struct {
	Title           string `json:"title,omitempty"`
	Subtitle        string `json:"subtitle,omitempty"`
	Color           string `json:"color,omitempty"`            // Accent hex color (e.g. "#22C55E", "#EF4444", "#38BDF8")
	BackgroundColor string `json:"background_color,omitempty"` // Tile background hex (default "#0F172A")
	Icon            string `json:"icon,omitempty"`             // Preset key: "towncrier", "bolt", "mic", "mic_off", "volume", "volume_off", "eye", "eye_off", "broadcast", "record", "alert", "check", "play", "pause"
	State           int    `json:"state,omitempty"`            // 0 = normal, 1 = active/alert
	Reset           bool   `json:"reset,omitempty"`            // For deck_visual sub-action: clear dynamic override back to default
}

// BotActionDef defines a named ordered workflow of sub-actions executed in a queue.
type BotActionDef struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Group        string            `json:"group,omitempty"`
	Enabled      bool              `json:"enabled"`
	ExposeToDeck bool              `json:"expose_to_deck,omitempty"`
	QueueID      string            `json:"queue_id,omitempty"` // empty -> "default"
	StopOnError  bool              `json:"stop_on_error,omitempty"`
	DeckVisual   *BotDeckVisualDef `json:"deck_visual,omitempty"`
	Variables    []BotVariableDef  `json:"variables,omitempty"`
	TestArgs     map[string]string `json:"test_args,omitempty"`
	SubActions   []BotSubActionDef `json:"sub_actions,omitempty"`
}

// BotSubActionDef configures a single atomic step inside a BotActionDef.
// Built-in kinds:
//   - "speak_tts": text, voice_mode ("bot"|"default"|"custom"), voice_id, speed, pitch, priority, audio_output_id
//   - "play_sound": sound_preset, sound_path, sound_volume, audio_output_id
//   - "send_chat": platform, channel, text, as_announcement
//   - "moderate": platform, operation ("delete"|"timeout"|"ban"|"unban"), target, duration_seconds, reason
//   - "set_var": scope ("global_persistent"|"global_ephemeral"|"user_persistent"), key, var_kind, value, delete
//   - "inc_var": scope, key, delta
//   - "if_else": lhs, operator ("eq"|"neq"|"contains"|"regex"|"not_regex"|"list_contains"|"list_not_contains"|"gt"|"gte"|"lt"|"lte"|"empty"|"not_empty"), rhs, then_sub_actions, else_sub_actions
//   - "while": lhs, operator, rhs, case_insensitive, delay_ms, sub_actions
//   - "break": mode (""|"action" halts action chain; "loop" exits enclosing loop; "continue" skips to next loop iteration)
//   - "delay": delay_ms, delay_expr
//   - "http_request": method, url, body, headers, save_var
//   - "run_action": target_action_id
//   - "foreach": mode ("inline"|"action"), list_source, item_var, delay_ms, sub_actions (inline) or target_action_id + stop_on_break (action)
//   - "repeat": mode ("inline"|"action"), repeat_count, delay_ms, sub_actions (inline) or target_action_id + stop_on_break (action)
//   - "overlay_broadcast": plugin_uuid, event_name, payload
//   - "overlay_visibility": target (unified overlay widget key), mode ("toggle"|"show"|"hide")
//   - "obs": obs_operation, scene, source, item_enabled, input, muted, text
//   - "voice_subtitles": operation ("pause"|"resume"|"toggle"|"clear")
//   - "plugin_action": plugin_uuid, plugin_action_id, params
//   - "redemption_status": platform, redemption_status ("FULFILLED"|"CANCELED"), reward_id, redemption_id
//   - "file_io": operation ("read_random_line"|"read_line"|"read_lines"|"write_line"|"append_line"|"file_exists"|"folder_exists"), file_path, value, text, save_var
//   - "bot_control": operation ("set_action_enabled"|"set_command_enabled"|"set_timer_enabled"|"set_action_group_enabled"|"add_user_to_group"|"remove_user_from_group"|"clear_group"|"pause_queue"|"resume_queue"|"pause_all_queues"|"resume_all_queues"), target, mode, platform, key
//   - "random_group": sub_actions (child sub-actions with optional weight)
//   - "deck_visual": target_action_id, deck_visual (title, subtitle, color, background_color, icon, state, reset)
//   - "quote": mode ("random"|"by_id"), operation ("get"|"add"|"delete"), value, text, key
//   - "input_dialog": title, text, default_value, save_var
//   - "run_program": file_path, program_args, working_dir, wait_for_exit, save_var, approved
//   - "comment": operation (""|"log"), text, comment_color
//   - "notification": title, text
type BotSubActionDef struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Enabled     bool   `json:"enabled"`
	StopOnError bool   `json:"stop_on_error,omitempty"`

	// Shared / Speech / Chat
	Title             string   `json:"title,omitempty"`
	Text              string   `json:"text,omitempty"`
	CommentColor      string   `json:"comment_color,omitempty"`
	VoiceMode         string   `json:"voice_mode,omitempty"`
	VoiceID           string   `json:"voice_id,omitempty"`
	Speed             float32  `json:"speed,omitempty"`
	Pitch             float32  `json:"pitch,omitempty"`
	Priority          int      `json:"priority,omitempty"`
	SoundPath         string   `json:"sound_path,omitempty"`
	SoundPreset       string   `json:"sound_preset,omitempty"`
	SoundVolume       float32  `json:"sound_volume,omitempty"`
	AudioOutputID     string   `json:"audio_output_id,omitempty"`
	Platform          string   `json:"platform,omitempty"`
	Platforms         []string `json:"platforms,omitempty"`
	Channel           string   `json:"channel,omitempty"`
	ReplyToMessageID  string   `json:"reply_to_message_id,omitempty"`
	AsAnnouncement    bool     `json:"as_announcement,omitempty"`
	AnnouncementColor string   `json:"announcement_color,omitempty"`
	SendAs            string   `json:"send_as,omitempty"` // "", "auto", "bot", "broadcaster"

	// Moderation & Platform Actions
	Operation        string   `json:"operation,omitempty"`
	Mode             string   `json:"mode,omitempty"`
	Target           string   `json:"target,omitempty"`
	DurationSeconds  int      `json:"duration_seconds,omitempty"`
	Reason           string   `json:"reason,omitempty"`
	RedemptionStatus string   `json:"redemption_status,omitempty"` // "FULFILLED" or "CANCELED"
	RewardID         string   `json:"reward_id,omitempty"`
	RedemptionID     string   `json:"redemption_id,omitempty"`
	ChannelCategory  string   `json:"channel_category,omitempty"`
	ChannelTags      []string `json:"channel_tags,omitempty"`

	// Variables
	Scope        string  `json:"scope,omitempty"`
	Key          string  `json:"key,omitempty"`
	VarKind      string  `json:"var_kind,omitempty"`
	Value        string  `json:"value,omitempty"`
	DefaultValue string  `json:"default_value,omitempty"`
	ValueMode    string  `json:"value_mode,omitempty"`    // "", "direct", "regex_extract", "regex_replace"
	RegexPattern string  `json:"regex_pattern,omitempty"` // Go RE2 pattern for regex_extract / regex_replace
	RegexOutput  string  `json:"regex_output,omitempty"`  // output/replacement template ($1, ${name}, or literal)
	Delta        float64 `json:"delta,omitempty"`
	Delete       bool    `json:"delete,omitempty"`

	// Flow control & timing
	LHS             string            `json:"lhs,omitempty"`
	Operator        string            `json:"operator,omitempty"`
	RHS             string            `json:"rhs,omitempty"`
	CaseInsensitive *bool             `json:"case_insensitive,omitempty"`
	ThenSubActions  []BotSubActionDef `json:"then_sub_actions,omitempty"`
	ElseSubActions  []BotSubActionDef `json:"else_sub_actions,omitempty"`
	SubActions      []BotSubActionDef `json:"sub_actions,omitempty"`
	Weight          float64           `json:"weight,omitempty"`
	DelayMs         int               `json:"delay_ms,omitempty"`
	DelayExpr       string            `json:"delay_expr,omitempty"`
	TargetActionID  string            `json:"target_action_id,omitempty"`
	ListSource      string            `json:"list_source,omitempty"`
	ItemVar         string            `json:"item_var,omitempty"`
	RepeatCount     string            `json:"repeat_count,omitempty"`
	StopOnBreak     bool              `json:"stop_on_break,omitempty"`
	FilePath        string            `json:"file_path,omitempty"`
	Count           int               `json:"count,omitempty"`
	ProgramArgs     string            `json:"program_args,omitempty"`
	WorkingDir      string            `json:"working_dir,omitempty"`
	WaitForExit     bool              `json:"wait_for_exit,omitempty"`
	Approved        bool              `json:"approved,omitempty"`

	// HTTP request
	Method    string            `json:"method,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      string            `json:"body,omitempty"`
	SaveVar   string            `json:"save_var,omitempty"`
	ParseJSON bool              `json:"parse_json,omitempty"`
	Prefix    string            `json:"prefix,omitempty"`

	// Overlay & Plugins & Deck Visuals
	PluginUUID     string            `json:"plugin_uuid,omitempty"`
	PluginActionID string            `json:"plugin_action_id,omitempty"`
	EventName      string            `json:"event_name,omitempty"`
	Payload        string            `json:"payload,omitempty"`
	Params         map[string]string `json:"params,omitempty"`
	DeckVisual     *BotDeckVisualDef `json:"deck_visual,omitempty"`

	// OBS Studio WebSocket v5
	OBSOperation   string           `json:"obs_operation,omitempty"` // "set_scene", "previous_scene", "set_source_visible", "set_filter_enabled", "zoom_source", "set_transform", "reset_transform", "set_mute", "set_volume", "set_text", "media_action", "refresh_browser", "set_transition", "studio_mode", "toggle_record", "toggle_stream", "save_replay", "custom_request"
	OBSMode        string           `json:"obs_mode,omitempty"`
	OBSScene       string           `json:"obs_scene,omitempty"`
	OBSSource      string           `json:"obs_source,omitempty"`
	OBSVisible     bool             `json:"obs_visible,omitempty"`
	OBSFilter      string           `json:"obs_filter,omitempty"`
	OBSInput       string           `json:"obs_input,omitempty"`
	OBSMuted       bool             `json:"obs_muted,omitempty"`
	OBSVolumePct   float64          `json:"obs_volume_pct,omitempty"`
	OBSTransition  string           `json:"obs_transition,omitempty"`
	OBSDurationMs  int              `json:"obs_duration_ms,omitempty"`
	OBSZoomFactor  float64          `json:"obs_zoom_factor,omitempty"`
	OBSTransform   *BotOBSTransform `json:"obs_transform,omitempty"`
	OBSRequestType string           `json:"obs_request_type,omitempty"`
	OBSRequestData string           `json:"obs_request_data,omitempty"`
}

// BotOBSTransform holds optional OBS scene item transform parameters (nil fields are left unchanged).
type BotOBSTransform struct {
	PositionX  *float64 `json:"position_x,omitempty"`
	PositionY  *float64 `json:"position_y,omitempty"`
	ScaleX     *float64 `json:"scale_x,omitempty"`
	ScaleY     *float64 `json:"scale_y,omitempty"`
	Rotation   *float64 `json:"rotation,omitempty"`
	CropLeft   *float64 `json:"crop_left,omitempty"`
	CropRight  *float64 `json:"crop_right,omitempty"`
	CropTop    *float64 `json:"crop_top,omitempty"`
	CropBottom *float64 `json:"crop_bottom,omitempty"`
}

// BotOBSConfig stores non-secret OBS Studio WebSocket v5 connection settings.
// The OBS WebSocket password lives in the OS keyring via secrets.Store.
type BotOBSConfig struct {
	Enabled       bool   `json:"enabled"`
	AutoReconnect bool   `json:"auto_reconnect"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
}

// BotStreamerBotConfig configures TownCrier's inbound Streamer.bot WebSocket compatibility server
// and optional outbound WebSocket bridge to an external Streamer.bot instance.
// Optional passwords live in the OS keyring via secrets.Store.
type BotStreamerBotConfig struct {
	ServerEnabled       bool   `json:"server_enabled"`
	DedicatedListener   bool   `json:"dedicated_listener,omitempty"`
	ServerHost          string `json:"server_host,omitempty"`
	ServerPort          int    `json:"server_port,omitempty"`
	BridgeEnabled       bool   `json:"bridge_enabled"`
	BridgeAutoReconnect bool   `json:"bridge_auto_reconnect"`
	BridgeHost          string `json:"bridge_host,omitempty"`
	BridgePort          int    `json:"bridge_port,omitempty"`
	BridgeEndpoint               string `json:"bridge_endpoint,omitempty"`
	BridgeForwardEvents          bool   `json:"bridge_forward_events,omitempty"`
	DebugLogging                 bool   `json:"debug_logging,omitempty"`
	AllowCSharpOAuthCredentials  bool   `json:"allow_csharp_oauth_credentials,omitempty"`
}

// DefaultBotAutomationConfig returns sensible default bot automation settings with Disabled state.
func DefaultBotAutomationConfig() BotAutomationConfig {
	return BotAutomationConfig{
		Enabled:            false,
		DeckExportMigrated: true,
		Queues: []BotQueueDef{
			{ID: "default", Name: "Default (Blocking)", Blocking: true, MaxPending: 64},
			{ID: "concurrent", Name: "Concurrent (Instant)", Blocking: false, MaxPending: 128},
		},
		OBS: BotOBSConfig{
			Enabled:       false,
			AutoReconnect: true,
			Host:          DefaultOBSHost,
			Port:          DefaultOBSPort,
		},
		StreamerBot: BotStreamerBotConfig{
			ServerEnabled:       false,
			DedicatedListener:   false,
			ServerHost:          DefaultStreamerBotHost,
			ServerPort:          DefaultStreamerBotPort,
			BridgeEnabled:       false,
			BridgeAutoReconnect: true,
			BridgeHost:          DefaultStreamerBotHost,
			BridgePort:          DefaultStreamerBotPort,
			BridgeEndpoint:      DefaultStreamerBotEndpoint,
		},
	}
}

// NormalizeBotAutomationConfig ensures required queues and OBS/Streamer.bot defaults are populated.
func NormalizeBotAutomationConfig(b *BotAutomationConfig) {
	if b == nil {
		return
	}
	if strings.TrimSpace(b.OBS.Host) == "" {
		b.OBS.Host = DefaultOBSHost
	}
	if b.OBS.Port <= 0 || b.OBS.Port > 65535 {
		b.OBS.Port = DefaultOBSPort
	}
	if strings.TrimSpace(b.StreamerBot.ServerHost) == "" {
		b.StreamerBot.ServerHost = DefaultStreamerBotHost
	}
	if b.StreamerBot.ServerPort <= 0 || b.StreamerBot.ServerPort > 65535 {
		b.StreamerBot.ServerPort = DefaultStreamerBotPort
	}
	if strings.TrimSpace(b.StreamerBot.BridgeHost) == "" {
		b.StreamerBot.BridgeHost = DefaultStreamerBotHost
	}
	if b.StreamerBot.BridgePort <= 0 || b.StreamerBot.BridgePort > 65535 {
		b.StreamerBot.BridgePort = DefaultStreamerBotPort
	}
	ep := strings.TrimSpace(b.StreamerBot.BridgeEndpoint)
	if ep == "" {
		ep = DefaultStreamerBotEndpoint
	} else if !strings.HasPrefix(ep, "/") {
		ep = "/" + ep
	}
	b.StreamerBot.BridgeEndpoint = ep
	hasDefault := false
	hasConcurrent := false
	for i := range b.Queues {
		if strings.EqualFold(b.Queues[i].ID, "default") {
			hasDefault = true
		}
		if strings.EqualFold(b.Queues[i].ID, "concurrent") {
			hasConcurrent = true
		}
	}
	if !hasDefault {
		b.Queues = append([]BotQueueDef{{ID: "default", Name: "Default (Blocking)", Blocking: true, MaxPending: 64}}, b.Queues...)
	}
	if !hasConcurrent {
		b.Queues = append(b.Queues, BotQueueDef{ID: "concurrent", Name: "Concurrent (Instant)", Blocking: false, MaxPending: 128})
	}
	b.TimerMinGapSeconds = max(0, b.TimerMinGapSeconds)
	for i := range b.Commands {
		b.Commands[i].Group = strings.TrimSpace(b.Commands[i].Group)
	}
	for i := range b.Triggers {
		b.Triggers[i].Group = strings.TrimSpace(b.Triggers[i].Group)
	}
	for i := range b.Timers {
		b.Timers[i].InitialDelaySeconds = max(0, b.Timers[i].InitialDelaySeconds)
		b.Timers[i].MinChatLines = max(0, b.Timers[i].MinChatLines)
		b.Timers[i].Group = strings.TrimSpace(b.Timers[i].Group)
	}
	for i := range b.VoiceCommands {
		b.VoiceCommands[i].Group = strings.TrimSpace(b.VoiceCommands[i].Group)
	}
	b.Variables = normalizeBotVariables(b.Variables, false)
	for i := range b.Actions {
		b.Actions[i].Group = strings.TrimSpace(b.Actions[i].Group)
		b.Actions[i].Variables = normalizeBotVariables(b.Actions[i].Variables, true)
		b.Actions[i].TestArgs = normalizeBotTestArgs(b.Actions[i].TestArgs)
		normalizeBotSubActions(b.Actions[i].SubActions)
	}
	if len(b.CSharpScripts) > 0 {
		cleanScripts := make([]BotCSharpScriptDef, 0, len(b.CSharpScripts))
		seenScripts := make(map[string]bool, len(b.CSharpScripts))
		for _, sc := range b.CSharpScripts {
			sc.ID = strings.TrimSpace(sc.ID)
			if sc.ID == "" || seenScripts[sc.ID] {
				continue
			}
			seenScripts[sc.ID] = true
			cleanScripts = append(cleanScripts, sc)
		}
		b.CSharpScripts = cleanScripts
	}
	if !b.DeckExportMigrated {
		migrateBotDeckExports(b)
		b.DeckExportMigrated = true
	}
}

func hasCustomDeckVisual(dv *BotDeckVisualDef) bool {
	if dv == nil {
		return false
	}
	return strings.TrimSpace(dv.Title) != "" ||
		strings.TrimSpace(dv.Subtitle) != "" ||
		strings.TrimSpace(dv.Color) != "" ||
		strings.TrimSpace(dv.BackgroundColor) != "" ||
		strings.TrimSpace(dv.Icon) != "" ||
		dv.State != 0
}

func collectDeckVisualTargets(subs []BotSubActionDef, ownerID string, ids, names map[string]bool) {
	for _, sa := range subs {
		if strings.EqualFold(strings.TrimSpace(sa.Kind), "deck_visual") {
			target := strings.TrimSpace(sa.TargetActionID)
			if target == "" {
				if ownerID != "" {
					ids[ownerID] = true
				}
			} else {
				ids[target] = true
				names[strings.ToLower(target)] = true
			}
		}
		if len(sa.ThenSubActions) > 0 {
			collectDeckVisualTargets(sa.ThenSubActions, ownerID, ids, names)
		}
		if len(sa.ElseSubActions) > 0 {
			collectDeckVisualTargets(sa.ElseSubActions, ownerID, ids, names)
		}
		if len(sa.SubActions) > 0 {
			collectDeckVisualTargets(sa.SubActions, ownerID, ids, names)
		}
	}
}

func migrateBotDeckExports(b *BotAutomationConfig) {
	if b == nil || len(b.Actions) == 0 {
		return
	}
	targetIDs := make(map[string]bool)
	targetNames := make(map[string]bool)
	for _, a := range b.Actions {
		collectDeckVisualTargets(a.SubActions, strings.TrimSpace(a.ID), targetIDs, targetNames)
	}
	for i := range b.Actions {
		a := &b.Actions[i]
		id := strings.TrimSpace(a.ID)
		nameLow := strings.ToLower(strings.TrimSpace(a.Name))
		if hasCustomDeckVisual(a.DeckVisual) ||
			(id != "" && targetIDs[id]) ||
			(nameLow != "" && targetNames[nameLow]) {
			a.ExposeToDeck = true
		}
	}
}

var canonicalOutboundChatPlatforms = []string{"twitch", "youtube", "kick"}

// NormalizeChatPlatforms normalizes multi-select outbound chat platform targets (returning nil for auto/triggering).
func NormalizeChatPlatforms(platforms []string, legacyPlatform string) []string {
	var raw []string
	if len(platforms) > 0 {
		raw = platforms
	} else if trimmed := strings.TrimSpace(legacyPlatform); trimmed != "" {
		raw = strings.Split(trimmed, ",")
	}
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		p := strings.ToLower(strings.TrimSpace(item))
		if p == "" {
			continue
		}
		if p == "all" || p == "connected" {
			return []string{"all"}
		}
		seen[p] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for _, canon := range canonicalOutboundChatPlatforms {
		if _, ok := seen[canon]; ok {
			out = append(out, canon)
			delete(seen, canon)
		}
	}
	if len(seen) > 0 {
		for _, item := range raw {
			p := strings.ToLower(strings.TrimSpace(item))
			if _, ok := seen[p]; ok {
				out = append(out, p)
				delete(seen, p)
			}
		}
	}
	return out
}

// TargetChatPlatforms resolves configured outbound chat platforms (nil for auto/triggering).
func (s BotSubActionDef) TargetChatPlatforms() []string {
	return NormalizeChatPlatforms(s.Platforms, s.Platform)
}

func normalizeAnnouncementColor(color string) string {
	switch strings.ToLower(strings.TrimSpace(color)) {
	case "primary", "blue", "green", "orange", "purple":
		return strings.ToLower(strings.TrimSpace(color))
	default:
		return ""
	}
}

func normalizeBotSubActions(subs []BotSubActionDef) {
	for i := range subs {
		subs[i].Pitch = ClampPitchSemitones(subs[i].Pitch)
		subs[i].AnnouncementColor = normalizeAnnouncementColor(subs[i].AnnouncementColor)
		if strings.EqualFold(strings.TrimSpace(subs[i].Kind), "send_chat") {
			subs[i].Platforms = NormalizeChatPlatforms(subs[i].Platforms, subs[i].Platform)
			if len(subs[i].Platforms) == 1 && subs[i].Platforms[0] != "all" {
				subs[i].Platform = subs[i].Platforms[0]
			} else {
				subs[i].Platform = ""
			}
		}
		if len(subs[i].ThenSubActions) > 0 {
			normalizeBotSubActions(subs[i].ThenSubActions)
		}
		if len(subs[i].ElseSubActions) > 0 {
			normalizeBotSubActions(subs[i].ElseSubActions)
		}
		if len(subs[i].SubActions) > 0 {
			normalizeBotSubActions(subs[i].SubActions)
		}
	}
}

func normalizeBotTestArgs(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		clean := strings.TrimSpace(strings.Trim(strings.TrimSpace(k), "%"))
		if clean == "" {
			continue
		}
		out[clean] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeBotVarKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "int", "integer":
		return "int"
	case "float", "double", "number":
		return "float"
	case "bool", "boolean":
		return "bool"
	case "list", "array":
		return "list"
	default:
		return "string"
	}
}

// IsJSONStringArray reports whether raw is a JSON-encoded string array (e.g. "[]" or `["a","b"]`).
func IsJSONStringArray(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
		return false
	}
	var parsed []string
	return json.Unmarshal([]byte(trimmed), &parsed) == nil
}

// ParseBotList parses either a JSON string array (e.g. ["a","b"]) or comma/newline-separated
// items into trimmed, non-empty list elements.
func ParseBotList(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var parsed []string
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			out := make([]string, 0, len(parsed))
			for _, item := range parsed {
				if clean := strings.TrimSpace(item); clean != "" {
					out = append(out, clean)
				}
			}
			return out
		}
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if clean := strings.TrimSpace(p); clean != "" {
			out = append(out, clean)
		}
	}
	return out
}

// FormatBotList serializes list items as a canonical compact JSON array ("[]" when empty).
func FormatBotList(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func normalizeBotVarScope(scope string, actionOnly bool) string {
	if actionOnly {
		return "action"
	}
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "session", "global_ephemeral", "ephemeral":
		return "session"
	default:
		return "global"
	}
}

func normalizeBotVariables(vars []BotVariableDef, actionOnly bool) []BotVariableDef {
	if len(vars) == 0 {
		return nil
	}
	out := make([]BotVariableDef, 0, len(vars))
	seen := make(map[string]int, len(vars))
	for _, v := range vars {
		name := strings.TrimSpace(v.Name)
		if name == "" {
			continue
		}
		normKind := normalizeBotVarKind(v.Kind)
		if normKind == "string" && IsJSONStringArray(v.DefaultValue) {
			normKind = "list"
		}
		defVal := v.DefaultValue
		if normKind == "list" {
			defVal = FormatBotList(ParseBotList(v.DefaultValue))
		}
		group := ""
		if !actionOnly {
			group = strings.TrimSpace(v.Group)
		}
		norm := BotVariableDef{
			Name:         name,
			Group:        group,
			Scope:        normalizeBotVarScope(v.Scope, actionOnly),
			Kind:         normKind,
			DefaultValue: defVal,
			Sensitive:    v.Sensitive,
		}
		dedupeKey := norm.Scope + "\x00" + strings.ToLower(norm.Name)
		if idx, dup := seen[dedupeKey]; dup {
			out[idx] = norm
		} else {
			seen[dedupeKey] = len(out)
			out = append(out, norm)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IsCaseInsensitive reports whether text comparisons or regex transforms ignore case (defaults to true).
func (s BotSubActionDef) IsCaseInsensitive() bool {
	if s.CaseInsensitive == nil {
		return true
	}
	return *s.CaseInsensitive
}

// IsInlineLoop reports whether a repeat or foreach sub-action executes its inline SubActions
// block rather than calling an external TargetActionID.
// Legacy steps with Mode == "" and a TargetActionID resolve to false ("action") even if they
// contain leftover SubActions from a previous step kind.
func (s BotSubActionDef) IsInlineLoop() bool {
	kind := strings.ToLower(strings.TrimSpace(s.Kind))
	if kind != "repeat" && kind != "foreach" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(s.Mode)) {
	case "inline":
		return true
	case "action":
		return false
	default:
		return strings.TrimSpace(s.TargetActionID) == ""
	}
}

// HasBodyBlock reports whether the sub-action owns an inline child SubActions block
// (while, random_group, or inline repeat/foreach).
func (s BotSubActionDef) HasBodyBlock() bool {
	kind := strings.ToLower(strings.TrimSpace(s.Kind))
	return kind == "while" || kind == "random_group" || s.IsInlineLoop()
}

// BreakMode returns the normalized break scope ("action", "loop", or "continue").
func (s BotSubActionDef) BreakMode() string {
	switch strings.ToLower(strings.TrimSpace(s.Mode)) {
	case "loop":
		return "loop"
	case "continue":
		return "continue"
	default:
		return "action"
	}
}

// IsReservedBotLoopArgName reports whether name collides with built-in loop counter arguments.
func IsReservedBotLoopArgName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "loopindex", "loopiteration", "loopcount":
		return true
	default:
		return false
	}
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneDeckVisual(v *BotDeckVisualDef) *BotDeckVisualDef {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func cloneOBSTransform(t *BotOBSTransform) *BotOBSTransform {
	if t == nil {
		return nil
	}
	return &BotOBSTransform{
		PositionX:  cloneFloat64Ptr(t.PositionX),
		PositionY:  cloneFloat64Ptr(t.PositionY),
		ScaleX:     cloneFloat64Ptr(t.ScaleX),
		ScaleY:     cloneFloat64Ptr(t.ScaleY),
		Rotation:   cloneFloat64Ptr(t.Rotation),
		CropLeft:   cloneFloat64Ptr(t.CropLeft),
		CropRight:  cloneFloat64Ptr(t.CropRight),
		CropTop:    cloneFloat64Ptr(t.CropTop),
		CropBottom: cloneFloat64Ptr(t.CropBottom),
	}
}

// CloneSubActions returns a deep copy of src, cloning all nested sub-action trees, maps, slices, and pointers.
func CloneSubActions(src []BotSubActionDef) []BotSubActionDef {
	return cloneSubActions(src)
}

// CloneSubAction returns a deep copy of a single BotSubActionDef.
func CloneSubAction(src BotSubActionDef) BotSubActionDef {
	return cloneSubActions([]BotSubActionDef{src})[0]
}

// CloneCSharpScript returns a copy of src with its References slice cloned.
func CloneCSharpScript(src BotCSharpScriptDef) BotCSharpScriptDef {
	cp := src
	cp.References = slices.Clone(src.References)
	return cp
}

func cloneSubActions(src []BotSubActionDef) []BotSubActionDef {
	if len(src) == 0 {
		return nil
	}
	out := make([]BotSubActionDef, len(src))
	for i, s := range src {
		out[i] = s
		if s.Headers != nil {
			h := make(map[string]string, len(s.Headers))
			maps.Copy(h, s.Headers)
			out[i].Headers = h
		}
		if s.Params != nil {
			p := make(map[string]string, len(s.Params))
			maps.Copy(p, s.Params)
			out[i].Params = p
		}
		out[i].CaseInsensitive = cloneBoolPtr(s.CaseInsensitive)
		out[i].Platforms = slices.Clone(s.Platforms)
		out[i].ChannelTags = slices.Clone(s.ChannelTags)
		out[i].DeckVisual = cloneDeckVisual(s.DeckVisual)
		out[i].OBSTransform = cloneOBSTransform(s.OBSTransform)
		out[i].ThenSubActions = cloneSubActions(s.ThenSubActions)
		out[i].ElseSubActions = cloneSubActions(s.ElseSubActions)
		out[i].SubActions = cloneSubActions(s.SubActions)
	}
	return out
}

func cloneBotAutomationConfig(b BotAutomationConfig) BotAutomationConfig {
	out := b
	out.Commands = slices.Clone(b.Commands)
	for i := range out.Commands {
		out.Commands[i].Aliases = slices.Clone(b.Commands[i].Aliases)
		out.Commands[i].AllowedRoles = slices.Clone(b.Commands[i].AllowedRoles)
		out.Commands[i].AllowedGroups = slices.Clone(b.Commands[i].AllowedGroups)
		out.Commands[i].Platforms = slices.Clone(b.Commands[i].Platforms)
	}
	out.Triggers = slices.Clone(b.Triggers)
	out.Timers = slices.Clone(b.Timers)
	out.VoiceCommands = slices.Clone(b.VoiceCommands)
	out.Queues = slices.Clone(b.Queues)
	out.Variables = slices.Clone(b.Variables)
	if len(b.CSharpScripts) > 0 {
		out.CSharpScripts = make([]BotCSharpScriptDef, len(b.CSharpScripts))
		for i, sc := range b.CSharpScripts {
			out.CSharpScripts[i] = sc
			out.CSharpScripts[i].References = slices.Clone(sc.References)
		}
	}
	if len(b.Actions) > 0 {
		out.Actions = make([]BotActionDef, len(b.Actions))
		for i, a := range b.Actions {
			out.Actions[i] = a
			out.Actions[i].DeckVisual = cloneDeckVisual(a.DeckVisual)
			out.Actions[i].Variables = slices.Clone(a.Variables)
			out.Actions[i].TestArgs = maps.Clone(a.TestArgs)
			out.Actions[i].SubActions = cloneSubActions(a.SubActions)
		}
	}
	return out
}

// IsActionVariableSensitive reports whether a declared per-action variable is marked sensitive.
func (a BotActionDef) IsActionVariableSensitive(key string) bool {
	target := strings.TrimSpace(key)
	if target == "" {
		return false
	}
	for _, v := range a.Variables {
		if strings.EqualFold(strings.TrimSpace(v.Name), target) {
			return v.Sensitive
		}
	}
	return false
}

// IsVariableSensitive reports whether a declared Global or Session variable is marked sensitive.
func (b BotAutomationConfig) IsVariableSensitive(scope, key string) bool {
	targetKey := strings.TrimSpace(key)
	if targetKey == "" {
		return false
	}
	var targetScope string
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global_ephemeral", "session":
		targetScope = "session"
	case "", "global", "global_persistent":
		targetScope = "global"
	default:
		return false
	}
	for _, v := range b.Variables {
		vScope := "global"
		if strings.EqualFold(strings.TrimSpace(v.Scope), "session") {
			vScope = "session"
		}
		if vScope == targetScope && strings.EqualFold(strings.TrimSpace(v.Name), targetKey) {
			return v.Sensitive
		}
	}
	return false
}

// HasEnabledVoiceCommands reports whether Bot Automation and at least one Whisper voice command are enabled.
func (b BotAutomationConfig) HasEnabledVoiceCommands() bool {
	if !b.Enabled {
		return false
	}
	for _, vc := range b.VoiceCommands {
		if vc.Enabled && strings.TrimSpace(vc.Phrase) != "" && strings.TrimSpace(vc.ActionID) != "" {
			return true
		}
	}
	return false
}

// NormalizeCommentColor canonicalizes #RGB, #RRGGBB, or #AARRGGBB hex strings into lowercase #rrggbb.
// Returns "" if raw is empty or not a valid hex color.
func NormalizeCommentColor(raw string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	if clean == "" {
		return ""
	}
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return ""
		}
	}
	switch len(clean) {
	case 3:
		return "#" + strings.ToLower(string([]byte{clean[0], clean[0], clean[1], clean[1], clean[2], clean[2]}))
	case 6:
		return "#" + strings.ToLower(clean)
	case 8:
		return "#" + strings.ToLower(clean[2:])
	default:
		return ""
	}
}
