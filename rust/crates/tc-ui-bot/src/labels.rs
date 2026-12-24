//! Canonical Bot Automation option tables, natural sorting, duration formatting,
//! and template variable documentation.

use std::cmp::Ordering;
use tc_ui_kit::TemplateVarDoc;

/// Maps a canonical `config.json` key to a human-friendly UI label.
#[derive(Debug, Clone, Copy)]
pub struct BotOption {
    pub key: &'static str,
    pub label: &'static str,
}

/// Natural case-insensitive string comparator (`"Item 2" < "Item 10"`).
pub fn compare_natural_fold(a: &str, b: &str) -> Ordering {
    let ab = a.as_bytes();
    let bb = b.as_bytes();
    let mut ia = 0usize;
    let mut ib = 0usize;

    while ia < ab.len() && ib < bb.len() {
        let ca = a[ia..].chars().next().expect("valid char boundary");
        let cb = b[ib..].chars().next().expect("valid char boundary");

        if ca.is_ascii_digit() && cb.is_ascii_digit() {
            let mut ea = ia;
            while ea < ab.len() && ab[ea].is_ascii_digit() {
                ea += 1;
            }
            let mut eb = ib;
            while eb < bb.len() && bb[eb].is_ascii_digit() {
                eb += 1;
            }
            let na = a[ia..ea].trim_start_matches('0');
            let nb = b[ib..eb].trim_start_matches('0');
            let ord = na
                .len()
                .cmp(&nb.len())
                .then_with(|| na.cmp(nb))
                .then_with(|| (ea - ia).cmp(&(eb - ib)));
            if ord != Ordering::Equal {
                return ord;
            }
            ia = ea;
            ib = eb;
            continue;
        }

        let ord = ca
            .to_lowercase()
            .zip(cb.to_lowercase())
            .find_map(|(la, lb)| (la != lb).then(|| la.cmp(&lb)))
            .unwrap_or_else(|| ca.to_lowercase().count().cmp(&cb.to_lowercase().count()));
        if ord != Ordering::Equal {
            return ord;
        }
        ia += ca.len_utf8();
        ib += cb.len_utf8();
    }

    (ab.len() - ia).cmp(&(bb.len() - ib)).then_with(|| a.cmp(b))
}

/// Looks up the display label for `key`, falling back to `key` or the first option.
pub fn option_label<'a>(opts: &'a [BotOption], key: &'a str) -> &'a str {
    let clean = key.trim();
    if let Some(o) = opts.iter().find(|o| o.key.eq_ignore_ascii_case(clean)) {
        return o.label;
    }
    if clean.is_empty() {
        return opts.first().map(|o| o.label).unwrap_or("");
    }
    clean
}

/// Formats seconds into a concise human-readable interval (`"5m"`, `"1m 30s"`, `"45s"`).
pub fn format_timer_duration(secs: i32) -> String {
    let s = secs.max(0);
    if s == 0 {
        return "0s".to_string();
    }
    if s < 60 {
        return format!("{s}s");
    }
    if s < 3600 {
        let m = s / 60;
        let rem = s % 60;
        return if rem == 0 {
            format!("{m}m")
        } else {
            format!("{m}m {rem}s")
        };
    }
    let h = s / 3600;
    let m = (s % 3600) / 60;
    if m == 0 {
        format!("{h}h")
    } else {
        format!("{h}h {m}m")
    }
}

/// Returns a short display tag for a sub-action kind.
pub fn sub_action_kind_badge(kind: &str) -> &'static str {
    match kind.trim().to_ascii_lowercase().as_str() {
        "speak_tts" => "TTS",
        "play_sound" => "SFX",
        "send_chat" => "CHAT",
        "moderate" => "MOD",
        "redemption_status" => "REDEEM",
        "platform_action" => "PLAT",
        "set_var" => "SET VAR",
        "inc_var" => "INC VAR",
        "delay" => "DELAY",
        "http_request" => "HTTP",
        "obs" => "OBS",
        k if k.starts_with("obs_") => "OBS",
        "voice_subtitles" => "CC",
        "plugin_action" => "PLUGIN",
        "streamerbot_action" => "SB",
        "overlay_broadcast" => "OVL EVT",
        "overlay_visibility" => "OVL VIS",
        "run_action" => "RUN",
        "foreach" => "FOREACH",
        "repeat" => "REPEAT",
        "while" => "WHILE",
        "if_else" => "IF/ELSE",
        "switch" => "SWITCH",
        "random_group" => "RANDOM",
        "file_io" => "FILE",
        "bot_control" => "BOT",
        "quote" => "QUOTE",
        "input_dialog" => "PROMPT",
        "run_program" => "EXEC",
        "notification" => "NOTIFY",
        "deck_visual" => "DECK",
        "comment" => "NOTE",
        "break" => "BREAK",
        _ => "STEP",
    }
}

/// Returns whether a sub-action kind holds nested child steps.
pub fn is_container_sub_action(kind: &str) -> bool {
    matches!(
        kind.trim().to_ascii_lowercase().as_str(),
        "if_else" | "foreach" | "repeat" | "while" | "switch" | "random_group"
    )
}

pub const SUB_ACTION_KIND_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "send_chat",
        label: "Send Chat Message",
    },
    BotOption {
        key: "speak_tts",
        label: "Speak Text-to-Speech (TTS)",
    },
    BotOption {
        key: "play_sound",
        label: "Play Sound / Alert Tone",
    },
    BotOption {
        key: "platform_action",
        label: "Platform Action",
    },
    BotOption {
        key: "moderate",
        label: "Moderate User / Message",
    },
    BotOption {
        key: "redemption_status",
        label: "Fulfill / Refund Redemption",
    },
    BotOption {
        key: "set_var",
        label: "Set Variable",
    },
    BotOption {
        key: "inc_var",
        label: "Increment Variable",
    },
    BotOption {
        key: "delay",
        label: "Wait / Delay",
    },
    BotOption {
        key: "http_request",
        label: "Send HTTP Request",
    },
    BotOption {
        key: "obs",
        label: "Control OBS Studio",
    },
    BotOption {
        key: "voice_subtitles",
        label: "Control Voice Subtitles (CC)",
    },
    BotOption {
        key: "plugin_action",
        label: "Run Plugin Action",
    },
    BotOption {
        key: "streamerbot_action",
        label: "Streamer.bot Remote Action",
    },
    BotOption {
        key: "overlay_broadcast",
        label: "Send Overlay Event",
    },
    BotOption {
        key: "overlay_visibility",
        label: "Overlay Object Visibility",
    },
    BotOption {
        key: "run_action",
        label: "Run Another Action",
    },
    BotOption {
        key: "foreach",
        label: "For Each (Loop Over List)",
    },
    BotOption {
        key: "repeat",
        label: "Repeat (Loop N Times)",
    },
    BotOption {
        key: "while",
        label: "While Loop",
    },
    BotOption {
        key: "if_else",
        label: "If / Else Condition",
    },
    BotOption {
        key: "switch",
        label: "Switch / Match Cases",
    },
    BotOption {
        key: "random_group",
        label: "Random Sub-Action Group",
    },
    BotOption {
        key: "file_io",
        label: "File I/O (Read / Write)",
    },
    BotOption {
        key: "bot_control",
        label: "Bot Control (State / Groups)",
    },
    BotOption {
        key: "quote",
        label: "Quotes (Add / Get / Delete)",
    },
    BotOption {
        key: "input_dialog",
        label: "Input Dialog (Prompt User)",
    },
    BotOption {
        key: "run_program",
        label: "Run Program (Opt-In)",
    },
    BotOption {
        key: "notification",
        label: "OS Desktop Notification",
    },
    BotOption {
        key: "deck_visual",
        label: "Set Deck Button Visual",
    },
    BotOption {
        key: "comment",
        label: "Comment / Log",
    },
    BotOption {
        key: "break",
        label: "Break / Continue / Stop",
    },
];

pub const CONDITION_OPERATOR_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "eq",
        label: "Equals (==)",
    },
    BotOption {
        key: "neq",
        label: "Not Equals (!=)",
    },
    BotOption {
        key: "contains",
        label: "Contains",
    },
    BotOption {
        key: "not_contains",
        label: "Does Not Contain",
    },
    BotOption {
        key: "starts_with",
        label: "Starts With",
    },
    BotOption {
        key: "ends_with",
        label: "Ends With",
    },
    BotOption {
        key: "gt",
        label: "Greater Than (>)",
    },
    BotOption {
        key: "gte",
        label: "Greater or Equal (>=)",
    },
    BotOption {
        key: "lt",
        label: "Less Than (<)",
    },
    BotOption {
        key: "lte",
        label: "Less or Equal (<=)",
    },
    BotOption {
        key: "regex",
        label: "Matches Regex",
    },
    BotOption {
        key: "exists",
        label: "Exists (Non-Empty)",
    },
    BotOption {
        key: "empty",
        label: "Is Empty",
    },
    BotOption {
        key: "in_list",
        label: "List Contains Item",
    },
    BotOption {
        key: "obs_scene_eq",
        label: "OBS Scene Equals",
    },
    BotOption {
        key: "obs_muted",
        label: "OBS Input Is Muted",
    },
    BotOption {
        key: "obs_streaming",
        label: "OBS Is Streaming",
    },
    BotOption {
        key: "obs_recording",
        label: "OBS Is Recording",
    },
];

pub const COMMAND_MATCH_MODE_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "exact",
        label: "Exact Command (!cmd)",
    },
    BotOption {
        key: "starts_with",
        label: "Starts With",
    },
    BotOption {
        key: "contains",
        label: "Contains",
    },
    BotOption {
        key: "regex",
        label: "Regex Pattern",
    },
];

pub const VOICE_MATCH_MODE_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "contains",
        label: "Contains Phrase",
    },
    BotOption {
        key: "exact",
        label: "Exact Phrase",
    },
    BotOption {
        key: "starts_with",
        label: "Starts With",
    },
    BotOption {
        key: "regex",
        label: "Regex Pattern",
    },
];

pub const TRIGGER_SOURCE_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "platform_event",
        label: "Platform Event",
    },
    BotOption {
        key: "obs_event",
        label: "OBS Studio Event",
    },
    BotOption {
        key: "plugin_trigger",
        label: "Plugin Trigger",
    },
    BotOption {
        key: "hotkey",
        label: "Global Hotkey",
    },
];

pub const PLATFORM_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "",
        label: "Any Platform",
    },
    BotOption {
        key: "twitch",
        label: "Twitch",
    },
    BotOption {
        key: "youtube",
        label: "YouTube",
    },
    BotOption {
        key: "kick",
        label: "Kick",
    },
    BotOption {
        key: "tiktok",
        label: "TikTok",
    },
];

pub const PLATFORM_EVENT_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "chat",
        label: "Chat Message",
    },
    BotOption {
        key: "first_words",
        label: "First Words of Stream",
    },
    BotOption {
        key: "follow",
        label: "New Follower",
    },
    BotOption {
        key: "subscribe",
        label: "Subscription / Member",
    },
    BotOption {
        key: "resub",
        label: "Resubscription",
    },
    BotOption {
        key: "gift_sub",
        label: "Gift Subscription",
    },
    BotOption {
        key: "cheer",
        label: "Cheer / Bits",
    },
    BotOption {
        key: "tip",
        label: "Tip / Super Chat",
    },
    BotOption {
        key: "raid",
        label: "Incoming Raid",
    },
    BotOption {
        key: "outgoing_raid",
        label: "Outgoing Raid",
    },
    BotOption {
        key: "redemption",
        label: "Channel Point Redemption",
    },
    BotOption {
        key: "like",
        label: "Likes Burst",
    },
    BotOption {
        key: "stream_online",
        label: "Stream Online",
    },
    BotOption {
        key: "stream_offline",
        label: "Stream Offline",
    },
];

pub const OBS_EVENT_PRESET_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "CurrentProgramSceneChanged",
        label: "Program Scene Changed",
    },
    BotOption {
        key: "CurrentPreviewSceneChanged",
        label: "Preview Scene Changed",
    },
    BotOption {
        key: "SceneItemEnableStateChanged",
        label: "Source Visibility Changed",
    },
    BotOption {
        key: "InputMuteStateChanged",
        label: "Input Mute Changed",
    },
    BotOption {
        key: "StreamStateChanged",
        label: "Stream State Changed",
    },
    BotOption {
        key: "RecordStateChanged",
        label: "Record State Changed",
    },
    BotOption {
        key: "ReplayBufferSaved",
        label: "Replay Buffer Saved",
    },
    BotOption {
        key: "Connected",
        label: "OBS Connected",
    },
    BotOption {
        key: "ObsDisconnected",
        label: "OBS Disconnected",
    },
];

pub const OBS_OPERATION_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "set_scene",
        label: "Switch Program Scene",
    },
    BotOption {
        key: "previous_scene",
        label: "Switch to Previous Scene",
    },
    BotOption {
        key: "set_preview_scene",
        label: "Set Preview Scene",
    },
    BotOption {
        key: "set_scene_item_enabled",
        label: "Set Source Visibility",
    },
    BotOption {
        key: "set_filter_enabled",
        label: "Set Source Filter State",
    },
    BotOption {
        key: "set_input_mute",
        label: "Mute / Unmute Audio Input",
    },
    BotOption {
        key: "set_input_volume",
        label: "Set Input Volume (%)",
    },
    BotOption {
        key: "set_text_source",
        label: "Set Text Source Content",
    },
    BotOption {
        key: "media_action",
        label: "Media Input Action",
    },
    BotOption {
        key: "set_transition",
        label: "Set Active Transition",
    },
    BotOption {
        key: "studio_mode",
        label: "Toggle Studio Mode",
    },
    BotOption {
        key: "toggle_stream",
        label: "Toggle Streaming",
    },
    BotOption {
        key: "start_stream",
        label: "Start Streaming",
    },
    BotOption {
        key: "stop_stream",
        label: "Stop Streaming",
    },
    BotOption {
        key: "toggle_record",
        label: "Toggle Recording",
    },
    BotOption {
        key: "save_replay_buffer",
        label: "Save Replay Buffer",
    },
    BotOption {
        key: "refresh_browser_source",
        label: "Refresh Browser Source",
    },
    BotOption {
        key: "zoom_scene_item",
        label: "Zoom Scene Item",
    },
    BotOption {
        key: "reset_transform",
        label: "Reset Scene Item Transform",
    },
    BotOption {
        key: "custom_request",
        label: "Custom OBS v5 Request",
    },
];

pub const MODERATE_OPERATION_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "timeout",
        label: "Timeout User",
    },
    BotOption {
        key: "ban",
        label: "Ban User",
    },
    BotOption {
        key: "unban",
        label: "Unban User",
    },
    BotOption {
        key: "delete_message",
        label: "Delete Message",
    },
    BotOption {
        key: "clear_chat",
        label: "Clear Chat",
    },
    BotOption {
        key: "slow",
        label: "Slow Mode",
    },
    BotOption {
        key: "followers_only",
        label: "Followers-Only Mode",
    },
    BotOption {
        key: "sub_only",
        label: "Subscriber-Only Mode",
    },
    BotOption {
        key: "emote_only",
        label: "Emote-Only Mode",
    },
];

pub const VAR_SCOPE_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "global",
        label: "Global (Persisted)",
    },
    BotOption {
        key: "session",
        label: "Session (Current Stream)",
    },
    BotOption {
        key: "action",
        label: "Action (Local)",
    },
    BotOption {
        key: "user",
        label: "User (Per Viewer)",
    },
    BotOption {
        key: "arg",
        label: "Argument (Call Scope)",
    },
];

pub const VAR_KIND_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "string",
        label: "String",
    },
    BotOption {
        key: "int",
        label: "Integer",
    },
    BotOption {
        key: "float",
        label: "Decimal / Float",
    },
    BotOption {
        key: "bool",
        label: "Boolean",
    },
    BotOption {
        key: "list",
        label: "List (JSON Array)",
    },
    BotOption {
        key: "json",
        label: "JSON Object",
    },
];

pub const SET_VAR_VALUE_MODE_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "set",
        label: "Set Value",
    },
    BotOption {
        key: "math",
        label: "Evaluate Math Expression",
    },
    BotOption {
        key: "regex",
        label: "Extract Regex Match",
    },
    BotOption {
        key: "list_append",
        label: "Append to List",
    },
    BotOption {
        key: "list_remove",
        label: "Remove from List",
    },
    BotOption {
        key: "list_clear",
        label: "Clear List",
    },
];

pub const BREAK_MODE_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "action",
        label: "Stop Action (Halt Remaining)",
    },
    BotOption {
        key: "loop",
        label: "Break Loop (Exit Enclosing)",
    },
    BotOption {
        key: "continue",
        label: "Continue Loop (Next Item)",
    },
];

pub const LOOP_EXEC_MODE_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "inline",
        label: "Inline Steps (Code Block)",
    },
    BotOption {
        key: "action",
        label: "Run Target Action",
    },
];

pub const HTTP_METHOD_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "GET",
        label: "GET",
    },
    BotOption {
        key: "POST",
        label: "POST",
    },
    BotOption {
        key: "PUT",
        label: "PUT",
    },
    BotOption {
        key: "PATCH",
        label: "PATCH",
    },
    BotOption {
        key: "DELETE",
        label: "DELETE",
    },
];

pub const SOUND_PRESET_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "",
        label: "Custom File Path",
    },
    BotOption {
        key: "chime",
        label: "Chime",
    },
    BotOption {
        key: "ding",
        label: "Ding",
    },
    BotOption {
        key: "pop",
        label: "Pop",
    },
    BotOption {
        key: "alert",
        label: "Alert",
    },
    BotOption {
        key: "success",
        label: "Success",
    },
    BotOption {
        key: "warning",
        label: "Warning",
    },
];

pub const DECK_ICON_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "towncrier",
        label: "TownCrier (Default)",
    },
    BotOption {
        key: "bell",
        label: "Bell / Alert",
    },
    BotOption {
        key: "chat",
        label: "Chat Bubble",
    },
    BotOption {
        key: "mic",
        label: "Microphone",
    },
    BotOption {
        key: "mute",
        label: "Mute",
    },
    BotOption {
        key: "volume",
        label: "Speaker / TTS",
    },
    BotOption {
        key: "play",
        label: "Play",
    },
    BotOption {
        key: "pause",
        label: "Pause",
    },
    BotOption {
        key: "stop",
        label: "Stop",
    },
    BotOption {
        key: "scene",
        label: "OBS Scene",
    },
    BotOption {
        key: "camera",
        label: "Camera",
    },
    BotOption {
        key: "record",
        label: "Record",
    },
    BotOption {
        key: "stream",
        label: "Stream / Live",
    },
    BotOption {
        key: "bolt",
        label: "Lightning / Trigger",
    },
    BotOption {
        key: "star",
        label: "Star / Highlight",
    },
    BotOption {
        key: "heart",
        label: "Heart",
    },
    BotOption {
        key: "music",
        label: "Music / SFX",
    },
    BotOption {
        key: "timer",
        label: "Timer",
    },
    BotOption {
        key: "gear",
        label: "Settings",
    },
];

pub const DECK_COLOR_PRESETS: &[&str] = &[
    "#38BDF8", "#22C55E", "#F59E0B", "#EF4444", "#A855F7", "#EC4899", "#F8FAFC", "#64748B",
];

pub const COMMENT_COLOR_PRESETS: &[&str] = &[
    "#38BDF8", "#22C55E", "#F59E0B", "#EF4444", "#A855F7", "#64748B",
];

pub const ROLE_OPTIONS: &[&str] = &[
    "everyone",
    "follower",
    "subscriber",
    "vip",
    "moderator",
    "broadcaster",
];

pub const OUTBOUND_PLATFORMS: &[&str] = &["twitch", "youtube", "kick"];

pub const ANNOUNCEMENT_COLORS: &[&str] = &["primary", "blue", "green", "orange", "purple"];

pub const FILE_IO_OP_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "read_random_line",
        label: "Read Random Line",
    },
    BotOption {
        key: "read_line",
        label: "Read Specific Line",
    },
    BotOption {
        key: "read_lines",
        label: "Read Entire File",
    },
    BotOption {
        key: "write_line",
        label: "Write File",
    },
    BotOption {
        key: "append_line",
        label: "Append Line to File",
    },
    BotOption {
        key: "file_exists",
        label: "Check File Exists",
    },
    BotOption {
        key: "folder_exists",
        label: "Check Folder Exists",
    },
];

pub const BOT_CONTROL_OP_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "set_action_enabled",
        label: "Set Action State",
    },
    BotOption {
        key: "set_action_group_enabled",
        label: "Set Action Group State",
    },
    BotOption {
        key: "set_command_enabled",
        label: "Set Command State",
    },
    BotOption {
        key: "set_timer_enabled",
        label: "Set Timer State",
    },
    BotOption {
        key: "add_user_to_group",
        label: "Add User to Group",
    },
    BotOption {
        key: "remove_user_from_group",
        label: "Remove User from Group",
    },
    BotOption {
        key: "user_in_group",
        label: "Check User in Group",
    },
    BotOption {
        key: "clear_group",
        label: "Clear User Group",
    },
];

pub const QUOTE_OP_OPTIONS: &[BotOption] = &[
    BotOption {
        key: "add",
        label: "Add Quote",
    },
    BotOption {
        key: "get",
        label: "Get Quote by ID",
    },
    BotOption {
        key: "random",
        label: "Get Random Quote",
    },
    BotOption {
        key: "delete",
        label: "Delete Quote",
    },
    BotOption {
        key: "count",
        label: "Count Quotes",
    },
];

pub const BOT_TEMPLATE_VARS: &[TemplateVarDoc] = &[
    TemplateVarDoc {
        token: "%user%",
        description: "Display name of the triggering viewer",
    },
    TemplateVarDoc {
        token: "%userId%",
        description: "Platform user ID",
    },
    TemplateVarDoc {
        token: "%targetUser%",
        description: "Target viewer for shoutouts/raids/mod",
    },
    TemplateVarDoc {
        token: "%message%",
        description: "Chat message text or redemption prompt",
    },
    TemplateVarDoc {
        token: "%rawInput%",
        description: "Arguments passed after a !command",
    },
    TemplateVarDoc {
        token: "%arg0%",
        description: "First space-separated command argument",
    },
    TemplateVarDoc {
        token: "%platform%",
        description: "Origin platform (twitch/youtube/kick/tiktok)",
    },
    TemplateVarDoc {
        token: "%amount%",
        description: "Bits, tip, or gift count",
    },
    TemplateVarDoc {
        token: "%reward%",
        description: "Channel point reward title",
    },
    TemplateVarDoc {
        token: "%months%",
        description: "Subscription duration in months",
    },
    TemplateVarDoc {
        token: "%obs.scene%",
        description: "Current OBS program scene name",
    },
    TemplateVarDoc {
        token: "%obs.previousScene%",
        description: "Previous OBS program scene name",
    },
    TemplateVarDoc {
        token: "%global.key%",
        description: "Persisted global bot variable",
    },
    TemplateVarDoc {
        token: "%session.key%",
        description: "Current-stream session variable",
    },
    TemplateVarDoc {
        token: "%action.key%",
        description: "Action-local temporary variable",
    },
    TemplateVarDoc {
        token: "%voicePhrase%",
        description: "Matched Whisper voice transcript",
    },
];
