//! Instant fuzzy Settings search (`Ctrl+K`), alias index, keyboard navigation,
//! dropdown overlay, and highlighted jump target tracking.

use std::cmp::Ordering;
use std::collections::HashSet;
use std::time::{Duration, Instant};

use egui::{
    Align, Color32, CornerRadius, Frame, Layout, Margin, Pos2, Rect, RichText, Sense, Stroke, Ui,
    Vec2,
};
use tc_ui_kit::{
    badge_pill_small, BadgeTone, COLOR_CARD_BORDER, COLOR_CARD_HEADER_SEP, COLOR_CARD_SURFACE,
    COLOR_CHROME_WHITE, COLOR_RAIL_ACTIVE_BG, COLOR_SKY_BLUE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
    COLOR_SLATE_SURFACE,
};

use crate::sidebar::{SidebarGroup, COLOR_RAIL_ACTIVE_BORDER};
use crate::SettingsSection;

/// Maximum number of search matches displayed in the quick-jump overlay.
pub const SETTINGS_SEARCH_MAX_RESULTS: usize = 12;

/// Default duration a jumped-to target banner stays highlighted.
pub const SETTINGS_SEARCH_HIGHLIGHT_DURATION: Duration = Duration::from_millis(2400);

/// One searchable entry indexing a settings section, card, or individual control.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SettingsSearchEntry {
    pub section: SettingsSection,
    pub group: SidebarGroup,
    pub section_label: String,
    pub card_title: String,
    pub setting_title: String,
    pub keywords: String,
    /// `0` = specific setting, `1` = card/subsection, `2` = top-level section.
    pub priority: u8,
    pub order: usize,
}

impl SettingsSearchEntry {
    /// Formats the compact breadcrumb shown under a search result title.
    pub fn breadcrumb(&self) -> String {
        if self.card_title.is_empty() || self.card_title.eq_ignore_ascii_case(&self.section_label) {
            self.section_label.clone()
        } else {
            format!("{} / {}", self.section_label, self.card_title)
        }
    }
}

/// Active target banner displayed briefly after clicking a search match.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HighlightedTarget {
    pub section: SettingsSection,
    pub card_title: String,
    pub setting_title: String,
    pub set_at: Instant,
    pub duration: Duration,
}

impl HighlightedTarget {
    pub fn new(entry: &SettingsSearchEntry, duration: Duration) -> Self {
        Self {
            section: entry.section.clone(),
            card_title: entry.card_title.clone(),
            setting_title: entry.setting_title.clone(),
            set_at: Instant::now(),
            duration,
        }
    }

    pub fn is_expired(&self) -> bool {
        self.set_at.elapsed() >= self.duration
    }
}

/// Holds interactive Settings search query state, ranked matches, and highlight timer.
#[derive(Debug, Clone)]
pub struct SettingsSearchState {
    pub query: String,
    pub is_open: bool,
    pub request_focus: bool,
    pub selected_idx: usize,
    pub results: Vec<SettingsSearchEntry>,
    pub highlighted: Option<HighlightedTarget>,
    pub highlight_duration: Duration,
    index: Vec<SettingsSearchEntry>,
    index_dirty: bool,
}

impl Default for SettingsSearchState {
    fn default() -> Self {
        Self::new()
    }
}

impl SettingsSearchState {
    pub fn new() -> Self {
        Self {
            query: String::new(),
            is_open: false,
            request_focus: false,
            selected_idx: 0,
            results: Vec::new(),
            highlighted: None,
            highlight_duration: SETTINGS_SEARCH_HIGHLIGHT_DURATION,
            index: Vec::new(),
            index_dirty: true,
        }
    }

    /// Marks the search index stale so it rebuilds on the next query (e.g. plugin tabs changed).
    pub fn mark_dirty(&mut self) {
        self.index_dirty = true;
    }

    /// Ensures the internal search index is populated using the latest dynamic plugin views.
    pub fn ensure_index(&mut self, plugin_views: &[(String, String)]) {
        if self.index_dirty || self.index.is_empty() {
            self.index = build_settings_search_index(plugin_views);
            self.index_dirty = false;
        }
    }

    /// Returns the total number of indexed entries (rebuilding if dirty).
    pub fn index_len(&mut self, plugin_views: &[(String, String)]) -> usize {
        self.ensure_index(plugin_views);
        self.index.len()
    }

    /// Returns a slice of the currently built search index.
    pub fn index(&self) -> &[SettingsSearchEntry] {
        &self.index
    }

    /// Updates the query text, re-ranks matches, and opens/closes the overlay accordingly.
    pub fn set_query(&mut self, query: impl Into<String>, plugin_views: &[(String, String)]) {
        self.query = query.into();
        let trimmed = self.query.trim().to_string();
        if trimmed.is_empty() {
            self.results.clear();
            self.selected_idx = 0;
            self.is_open = false;
            return;
        }
        self.ensure_index(plugin_views);
        self.results =
            rank_settings_search_entries(&self.index, &trimmed, SETTINGS_SEARCH_MAX_RESULTS);
        self.selected_idx = 0;
        self.is_open = true;
    }

    /// Requests keyboard focus for the search input and opens matches if text is present.
    pub fn open(&mut self, plugin_views: &[(String, String)]) {
        self.request_focus = true;
        let trimmed = self.query.trim().to_string();
        if !trimmed.is_empty() {
            self.ensure_index(plugin_views);
            self.results =
                rank_settings_search_entries(&self.index, &trimmed, SETTINGS_SEARCH_MAX_RESULTS);
            self.is_open = true;
        }
    }

    /// Closes the dropdown overlay without clearing the query text.
    pub fn dismiss(&mut self) {
        self.is_open = false;
    }

    /// Clears the query text, matches, and hides the overlay.
    pub fn clear(&mut self) {
        self.query.clear();
        self.results.clear();
        self.selected_idx = 0;
        self.is_open = false;
    }

    /// Moves the highlighted row selection by `delta` with wrap-around.
    pub fn move_selection(&mut self, delta: isize) {
        let len = self.results.len();
        if len == 0 {
            self.selected_idx = 0;
            return;
        }
        let cur = self.selected_idx.min(len - 1) as isize;
        let next = (cur + delta).rem_euclid(len as isize);
        self.selected_idx = next as usize;
    }

    /// Returns the currently selected match, if any.
    pub fn selected_entry(&self) -> Option<&SettingsSearchEntry> {
        self.results.get(self.selected_idx)
    }

    /// Activates the target highlight banner for `entry`.
    pub fn highlight_entry(&mut self, entry: &SettingsSearchEntry) {
        self.highlighted = Some(HighlightedTarget::new(entry, self.highlight_duration));
    }

    /// Clears any active highlight banner.
    pub fn clear_highlight(&mut self) {
        self.highlighted = None;
    }

    /// Returns the active highlight target if it has not expired.
    pub fn active_highlight(&mut self) -> Option<&HighlightedTarget> {
        if let Some(h) = &self.highlighted {
            if h.is_expired() {
                self.highlighted = None;
            }
        }
        self.highlighted.as_ref()
    }
}

/// Builds the complete searchable index across all built-in Settings sections,
/// cards, controls, keyword aliases, and dynamically mounted plugin settings sub-tabs.
pub fn build_settings_search_index(plugin_views: &[(String, String)]) -> Vec<SettingsSearchEntry> {
    let mut entries = Vec::new();
    let mut seen = HashSet::new();

    let mut add = |section: SettingsSection,
                   card_title: &str,
                   setting_title: &str,
                   keywords: &str,
                   priority: u8| {
        let section_label = section.default_label().to_string();
        let card = card_title.trim();
        let setting = setting_title.trim();
        if setting.is_empty() {
            return;
        }
        let dedupe_key = format!(
            "{}\0{}\0{}",
            section_label.to_ascii_lowercase(),
            card.to_ascii_lowercase(),
            setting.to_ascii_lowercase()
        );
        if !seen.insert(dedupe_key) {
            return;
        }
        let mut kw = keywords.trim().to_string();
        let aliases = settings_search_aliases(&section_label, card, setting);
        if !aliases.is_empty() {
            if !kw.is_empty() {
                kw.push(' ');
            }
            kw.push_str(&aliases);
        }
        let order = entries.len();
        entries.push(SettingsSearchEntry {
            group: section.group(),
            section,
            section_label,
            card_title: card.to_string(),
            setting_title: setting.to_string(),
            keywords: kw,
            priority,
            order,
        });
    };

    // --- Core: General ---
    use SettingsSection as S;
    add(
        S::General,
        "General",
        "General",
        "features display tray hotkeys stream deck",
        2,
    );
    add(
        S::General,
        "Features & Services",
        "Enable Text-to-Speech (TTS)",
        "tts speech voice synthesizer",
        0,
    );
    add(
        S::General,
        "Features & Services",
        "Enable Bot Automation",
        "bot automation streamer.bot streamerbot triggers actions",
        0,
    );
    add(
        S::General,
        "Features & Services",
        "Enable Event Logging",
        "logging sqlite database history",
        0,
    );
    add(
        S::General,
        "Features & Services",
        "Enable Voice Subtitles",
        "subtitles cc captions",
        0,
    );
    add(
        S::General,
        "Features & Services",
        "Service Visibility",
        "show hide twitch youtube kick tiktok tabs",
        1,
    );
    add(
        S::General,
        "Display & Appearance",
        "UI Scale",
        "dpi zoom font size scaling 75 85 90 100 115 125 150 auto",
        0,
    );
    add(
        S::General,
        "System Tray",
        "Keep in system tray on close",
        "minimize tray background close hide notification area",
        0,
    );
    add(
        S::General,
        "System Tray",
        "Start minimized to system tray",
        "tray startup launch minimized --minimized",
        0,
    );
    add(
        S::General,
        "Global Hotkeys",
        "Panic Mute Hotkey",
        "hotkeys shortcut mute esc stop ctrl shift m",
        0,
    );
    add(
        S::General,
        "Global Hotkeys",
        "TTS Mode Toggle Hotkey",
        "hotkeys shortcut cycle auto idle mute",
        0,
    );
    add(
        S::General,
        "Stream Deck Integration",
        "Stream Deck Plugin",
        "elgato stream deck poundcontrol integration keys",
        0,
    );

    // --- Core: Text-to-Speech ---
    add(
        S::TextToSpeech,
        "Text-to-Speech",
        "Text-to-Speech",
        "tts voice kokoro supertonic pitch semitones",
        2,
    );
    add(
        S::TextToSpeech,
        "TTS Output Mode",
        "Output Mode",
        "always on always off auto idle timeout",
        0,
    );
    add(
        S::TextToSpeech,
        "Hardware Preset & Impact",
        "Hardware Preset",
        "gpu directml vram ram cpu fast low ram performance",
        0,
    );
    add(
        S::TextToSpeech,
        "Model Packs",
        "Voice Model Packs",
        "kokoro-82m supertonic download onnx int8 fp32",
        0,
    );
    add(
        S::TextToSpeech,
        "Global Default Voice",
        "Default Voice & Speed",
        "voice picker speed rate narrator",
        0,
    );
    add(
        S::TextToSpeech,
        "Global Default Voice",
        "Pitch Shift (Semitones)",
        "pitch semitones -12 +12 tuning voice shift",
        0,
    );
    add(
        S::TextToSpeech,
        "Voice Blender",
        "Custom Voice Blender",
        "blend mix interpolate style vector saved custom voices kokoro supertonic",
        0,
    );
    add(
        S::TextToSpeech,
        "Queue & Catchup",
        "Queue Staleness & Fast Catchup",
        "ttl 30s drop stale burst speed catchup",
        0,
    );
    add(
        S::TextToSpeech,
        "Test Synthesis",
        "Test Speech",
        "preview speak test phrase",
        0,
    );

    // --- Core: Audio & Devices ---
    add(
        S::AudioDevices,
        "Audio & Devices",
        "Audio & Devices",
        "audio speaker output volume spatial hrtf chimes",
        2,
    );
    add(
        S::AudioDevices,
        "Primary Audio Output",
        "Audio Output Device",
        "speaker playback wasapi virtual cable headset output volume",
        0,
    );
    add(
        S::AudioDevices,
        "Extra Named Outputs",
        "Secondary Audio Outputs",
        "extra named outputs routing multi-output",
        0,
    );
    add(
        S::AudioDevices,
        "3D Audience Spatial Audio",
        "3D Spatial Audio (HRTF)",
        "spatial audio hrtf binaural headphones stage width distance room ambience pan",
        0,
    );
    add(
        S::AudioDevices,
        "Sounds & Alert Chimes",
        "Sounds & Alerts",
        "chime alert beep notification wake offline fallback cooldown wav mp3 earcon",
        0,
    );
    add(
        S::AudioDevices,
        "Sounds & Alert Chimes",
        "Offline / Auto-AFK Fallback Sound",
        "alert sound chime fallback",
        0,
    );

    // --- Core: Translation ---
    add(
        S::Translation,
        "Translation",
        "Translation",
        "translate language deepl google mymemory libretranslate ollama",
        2,
    );
    add(
        S::Translation,
        "General Translation",
        "Enable Chat Translation",
        "auto detect language translate",
        0,
    );
    add(
        S::Translation,
        "General Translation",
        "Target Language",
        "english spanish french german japanese korean mandarin tagalog",
        0,
    );
    add(
        S::Translation,
        "General Translation",
        "Minimum Confidence & Routing",
        "priority round robin threshold",
        0,
    );
    add(
        S::Translation,
        "General Translation",
        "Play Translation Chime",
        "chime notification cue before speak",
        0,
    );
    add(
        S::Translation,
        "Translation Providers",
        "Provider Chain & API Keys",
        "mymemory google cloud deepl libretranslate ollama remote lan worker api key",
        0,
    );
    add(
        S::Translation,
        "Ignore Phrases",
        "Ignore Phrases & Test Translation",
        "skip exclude phrase test box",
        0,
    );

    // --- Voice: Speech Recognition ---
    add(
        S::SpeechRecognition,
        "Speech Recognition",
        "Speech Recognition",
        "whisper stt voice detection mic wake word transcript",
        2,
    );
    add(
        S::SpeechRecognition,
        "Whisper Engine",
        "Enable Voice Detection (STT)",
        "whisper speech to text ggml sherpa",
        0,
    );
    add(
        S::SpeechRecognition,
        "Whisper Engine",
        "Whisper Model & Compute Device",
        "dgpu igpu cpu threads vad threshold silence",
        0,
    );
    add(
        S::SpeechRecognition,
        "Spoken Languages",
        "Spoken Languages",
        "source language detection multilingual",
        0,
    );
    add(
        S::SpeechRecognition,
        "Vocabulary & Aliases",
        "Vocabulary & Alias Dictionary",
        "prompt terms auto-seed chatters voice commands rolling context",
        0,
    );
    add(
        S::SpeechRecognition,
        "Microphone Input",
        "Microphone Input & Gating",
        "mic input capture device vu meter ducking threshold release db",
        0,
    );
    add(
        S::SpeechRecognition,
        "Wake Phrase",
        "Wake Phrase Activation",
        "wake word activation beep chirp voice command window",
        0,
    );
    add(
        S::SpeechRecognition,
        "Voice Command Response",
        "Response Voice, Speed & Pitch",
        "pitch semitones reply output",
        0,
    );
    add(
        S::SpeechRecognition,
        "OBS Mic Mute Sync",
        "OBS Mic Mute Sync",
        "obs input mute sync",
        0,
    );
    add(
        S::SpeechRecognition,
        "Live Transcript",
        "Recent Voice Transcript Feed",
        "transcript history",
        0,
    );

    // --- Voice: Subtitles ---
    add(
        S::Subtitles,
        "Subtitles",
        "Subtitles",
        "cc captions closed captions multilingual obs overlay",
        2,
    );
    add(
        S::Subtitles,
        "Core Toggles",
        "Enable Subtitles & OBS Overlay",
        "closed captions browser source",
        0,
    );
    add(
        S::Subtitles,
        "Languages",
        "Source & Target Languages",
        "spoken translated subtitle languages reorder",
        0,
    );
    add(
        S::Subtitles,
        "Layout & Behavior",
        "Partial Stabilization & Max Lines",
        "italic position alignment fade scale",
        0,
    );
    add(
        S::Subtitles,
        "Visual Style",
        "Subtitle Colors & Live Preview",
        "font background preview test phrase",
        0,
    );

    // --- Broadcast: OBS & Overlays ---
    add(
        S::ObsOverlays,
        "OBS & Overlays",
        "OBS & Overlays",
        "obs websocket browser source overlay canvas css tiktok likes",
        2,
    );
    add(
        S::ObsOverlays,
        "Overview & URLs",
        "OBS Overlay URLs & WebSocket",
        "websocket api token port host lan dual pc browser source",
        0,
    );
    add(
        S::ObsOverlays,
        "Unified Canvas",
        "Unified 16:9 Canvas Editor",
        "wysiwyg drag resize snap layer alignment",
        0,
    );
    add(
        S::ObsOverlays,
        "TTS & Chat Style",
        "Chat Scroll Direction",
        "scroll up down newest top bottom order obs chat overlay",
        0,
    );
    add(
        S::ObsOverlays,
        "TTS & Chat Style",
        "Events & Likes Bar",
        "summary banner position top bottom likes counter",
        0,
    );
    add(
        S::ObsOverlays,
        "TTS & Chat Style",
        "TikTok Likes Display Mode",
        "tiktok likes popup ticker bottom compact feed rows heart tap obs chat overlay",
        0,
    );
    add(
        S::ObsOverlays,
        "TTS & Chat Style",
        "Badges, Avatars & Grouping",
        "group consecutive messages platform badge user avatars pfp colors",
        0,
    );
    add(
        S::ObsOverlays,
        "Subtitles & Custom CSS",
        "Custom CSS Editor",
        "css stylesheet theme override",
        0,
    );

    // --- Broadcast: Rules & Safety ---
    add(
        S::RulesSafety,
        "Rules & Safety",
        "Rules & Safety",
        "chat rules safety profanity bad words bots pronunciation",
        2,
    );
    add(
        S::RulesSafety,
        "Chat Rules",
        "Speak Names & Coalesce",
        "naturalize repeat consecutive username",
        0,
    );
    add(
        S::RulesSafety,
        "Chat Rules",
        "Emotes & Spam Protection",
        "deduplicate strip prefixes zalgo ascii braille copypasta duplicate words",
        0,
    );
    add(
        S::RulesSafety,
        "Chat Rules",
        "Allow @ mentions to broadcaster",
        "mentions reply at broadcaster self",
        0,
    );
    add(
        S::RulesSafety,
        "Chat Rules",
        "Ignore Mentions & Alert",
        "ignored-mention alert chime",
        0,
    );
    add(
        S::RulesSafety,
        "Chat Rules",
        "Chatter Voice Assignment",
        "hash smart gender unknown policy auto blend reserved voices",
        0,
    );
    add(
        S::RulesSafety,
        "Safety & Blocked Words",
        "Bad Words & Profanity Filter",
        "swear filter safety blocklist custom blocked words",
        0,
    );
    add(
        S::RulesSafety,
        "Bot Filtering",
        "Ignore Broadcaster / Streamer Self-Chat",
        "self chat streamer own messages mute host owner",
        0,
    );
    add(
        S::RulesSafety,
        "Bot Filtering",
        "Ignore Known Stream Bots",
        "nightbot streamelements fossabot moobot bot filter",
        0,
    );
    add(
        S::RulesSafety,
        "Bot Filtering",
        "Custom Bot Blocklist",
        "ignore user blocklist bot filter",
        0,
    );
    add(
        S::RulesSafety,
        "Pronunciation Replacements",
        "Pronunciation & Phrase Expansion",
        "replace phonetic word expansion",
        0,
    );

    // --- Broadcast: Remote Processing ---
    add(
        S::RemoteProcessing,
        "Remote Processing",
        "Remote Processing",
        "remote lan gpu worker offload ollama discovery",
        2,
    );
    add(
        S::RemoteProcessing,
        "Worker Connection",
        "Remote Worker URL & Token",
        "endpoint auth token discovery beacon health latency",
        0,
    );
    add(
        S::RemoteProcessing,
        "Offload Routing",
        "Per-Model Routing (Local vs Remote)",
        "offload tts stt translate vram impact fallback local ollama",
        0,
    );

    // --- Broadcast: Logs & Backups ---
    add(
        S::LogsBackups,
        "Logs & Backups",
        "Logs & Backups",
        "logs backups export import restore zip json sqlite retention",
        2,
    );
    add(
        S::LogsBackups,
        "Event Logging",
        "Retention Policy & Cleanup",
        "sqlite database prune chat event retention days",
        0,
    );
    add(
        S::LogsBackups,
        "STT Privacy",
        "Log Speech Transcripts",
        "privacy offline stt logging",
        0,
    );
    add(
        S::LogsBackups,
        "Backups & Restore",
        "Export & Import Backups",
        "backups export import restore json zip recovery archive",
        0,
    );

    // --- Extensions: Plugins ---
    add(
        S::Plugins,
        "Plugins",
        "Plugins",
        "wasm wazero native subprocess plugins curated catalog trust",
        2,
    );
    add(
        S::Plugins,
        "Plugin System",
        "Enable Plugins",
        "wasm native subprocess protobuf",
        0,
    );
    add(
        S::Plugins,
        "Plugin System",
        "Browse Curated Plugins",
        "ed25519 catalog install",
        0,
    );
    add(
        S::Plugins,
        "Plugin System",
        "Extra Plugin Paths & Reload",
        "folder path reload",
        0,
    );
    add(
        S::Plugins,
        "WASM Compilation Cache",
        "WASM Compilation Cache",
        "wazero wazero cache disk cache clear precompiled",
        0,
    );
    add(
        S::Plugins,
        "Installed Plugins",
        "Native Plugin Trust Approval",
        "sha256 fingerprint awaiting trust unsandboxed security permissions allowed hosts",
        0,
    );

    // --- Platforms: Twitch, YouTube, Kick, TikTok ---
    add(
        S::Twitch,
        "Twitch",
        "Twitch",
        "twitch irc eventsub oauth bits cheer raid",
        2,
    );
    add(
        S::Twitch,
        "Connection & OAuth",
        "Broadcaster & Bot Account OAuth",
        "device code login secondary bot",
        0,
    );
    add(
        S::Twitch,
        "Connection & Read Rules",
        "Role Gated Read Rules",
        "twitch role broadcaster mod vip subscriber follower command prefix",
        0,
    );
    add(
        S::Twitch,
        "Features & Alerts",
        "Channel Point Rewards & Mod Commands",
        "channel point redemption skip mute",
        0,
    );
    add(
        S::Twitch,
        "Notifications",
        "Twitch Notifications",
        "sub resub gift sub watch streak cheer bits raid",
        0,
    );
    add(
        S::Twitch,
        "Overrides",
        "Twitch Voice & Pitch Overrides",
        "pitch semitones speed voice override",
        0,
    );

    add(
        S::YouTube,
        "YouTube",
        "YouTube",
        "youtube live super chat sticker member pkce oauth",
        2,
    );
    add(
        S::YouTube,
        "Connection & OAuth",
        "YouTube PKCE OAuth",
        "multi-profile latency",
        0,
    );
    add(
        S::YouTube,
        "Connection & Read Rules",
        "Role Gated Read Rules",
        "youtube role owner moderator verified member",
        0,
    );
    add(
        S::YouTube,
        "Notifications",
        "YouTube Notifications",
        "super chat super sticker jewels gift membership",
        0,
    );
    add(
        S::YouTube,
        "Overrides",
        "YouTube Voice & Pitch Overrides",
        "pitch semitones speed voice override",
        0,
    );

    add(S::Kick, "Kick", "Kick", "kick pkce oauth kicks raid", 2);
    add(
        S::Kick,
        "Connection & OAuth",
        "Kick PKCE OAuth & Channel Lookup",
        "channel info lookup",
        0,
    );
    add(
        S::Kick,
        "Connection & Read Rules",
        "Role Gated Read Rules",
        "kick role broadcaster mod vip og founder subscriber follower",
        0,
    );
    add(
        S::Kick,
        "Notifications",
        "Kick Notifications",
        "sub resub gift sub kicks reward redemption host raid",
        0,
    );
    add(
        S::Kick,
        "Overrides",
        "Kick Voice & Pitch Overrides",
        "pitch semitones speed voice override",
        0,
    );

    add(
        S::TikTok,
        "TikTok",
        "TikTok",
        "tiktok live tikfinity streamer.bot gifts fan club likes",
        2,
    );
    add(
        S::TikTok,
        "Connection & Bridge",
        "TikFinity / Streamer.bot Bridge",
        "streamer.bot streamerbot outbound chat host port",
        0,
    );
    add(
        S::TikTok,
        "Connection & Read Rules",
        "Fan Club Level Gating",
        "tiktok role super fan top gifter fan club",
        0,
    );
    add(
        S::TikTok,
        "Notifications",
        "TikTok Notifications",
        "gift combo diamonds follow share sub renewal likes",
        0,
    );
    add(
        S::TikTok,
        "Overrides",
        "TikTok Voice & Pitch Overrides",
        "pitch semitones speed voice override",
        0,
    );

    // --- Info: About ---
    add(
        S::About,
        "About",
        "About",
        "version license agpl-3.0 github releases docs diagnostic paths",
        2,
    );
    add(
        S::About,
        "TownCrier",
        "Version & License",
        "agpl-3.0 github repository releases documentation",
        0,
    );
    add(
        S::About,
        "Software Updates",
        "Check for Updates",
        "updates startup release notes",
        0,
    );
    add(
        S::About,
        "Diagnostic Paths",
        "Local Paths & Event DB",
        "config log file model dir events.db",
        0,
    );

    // --- Dynamic Plugin Settings Sub-tabs ---
    for (key, title) in plugin_views {
        let label = if title.trim().is_empty() {
            key.as_str()
        } else {
            title.trim()
        };
        let section = S::PluginView(key.clone());
        let order = entries.len();
        entries.push(SettingsSearchEntry {
            group: SidebarGroup::Extensions,
            section,
            section_label: label.to_string(),
            card_title: "Plugin Settings".to_string(),
            setting_title: label.to_string(),
            keywords: format!("plugin extension settings {label} {key}"),
            priority: 1,
            order,
        });
    }

    entries
}

/// Returns supplemental synonym keywords for matching common user search terms.
pub fn settings_search_aliases(section: &str, card: &str, setting: &str) -> String {
    let combined = format!("{section} {card} {setting}").to_ascii_lowercase();
    let mut extra: Vec<&'static str> = Vec::new();
    let mut add_if = |needle: &str, aliases: &'static str| {
        if combined.contains(needle) {
            extra.push(aliases);
        }
    };

    add_if("pitch", "semitones shift tone tuning frequency");
    add_if("wazero", "wasm cache compilation precompiled");
    add_if("tiktok", "likes popup ticker heart tap");
    add_if(
        "broadcaster",
        "self chat self-chat streamer own messages mute host owner",
    );
    add_if(
        "known stream bots",
        "nightbot streamelements fossabot moobot bot filter",
    );
    add_if("custom bot", "ignore user blocklist bot filter");
    add_if("gpu", "directml hardware acceleration performance cpu");
    add_if("ui scale", "dpi zoom font size display scaling");
    add_if(
        "system tray",
        "minimize tray background close hide notification area",
    );
    add_if("hotkey", "shortcut mute esc stop panic ctrl shift m");
    add_if("websocket", "obs overlay api token port host lan dual pc");
    add_if("stream deck", "elgato poundcontrol plugin integration");
    add_if(
        "spatial",
        "3d binaural headphones hrtf stage width distance room ambience pan",
    );
    add_if(
        "chime",
        "alert beep notification wake offline sound wav mp3",
    );
    add_if(
        "whisper",
        "stt speech to text speech recognition cc subtitles",
    );
    add_if("backup", "export import restore json zip recovery");
    add_if("streamer.bot", "streamerbot tikfinity bridge automation");

    extra.join(" ")
}

/// Ranks `entries` against `query` using multi-token exact, prefix, word-prefix,
/// substring, and fuzzy subsequence scoring.
pub fn rank_settings_search_entries(
    entries: &[SettingsSearchEntry],
    query: &str,
    limit: usize,
) -> Vec<SettingsSearchEntry> {
    let tokens = tokenize_search_query(query);
    if tokens.is_empty() || entries.is_empty() {
        return Vec::new();
    }

    let mut scored: Vec<(i32, &SettingsSearchEntry)> = entries
        .iter()
        .filter_map(|e| score_search_entry(e, query, &tokens).map(|s| (s, e)))
        .collect();

    scored.sort_by(|(sa, ea), (sb, eb)| {
        sb.cmp(sa)
            .then_with(|| ea.priority.cmp(&eb.priority))
            .then_with(|| ea.order.cmp(&eb.order))
            .then_with(|| Ordering::Equal)
    });

    if limit > 0 && scored.len() > limit {
        scored.truncate(limit);
    }

    scored.into_iter().map(|(_, e)| e.clone()).collect()
}

fn tokenize_search_query(query: &str) -> Vec<String> {
    query
        .trim()
        .to_ascii_lowercase()
        .split_whitespace()
        .filter(|tok| !tok.is_empty())
        .map(ToString::to_string)
        .collect()
}

fn score_search_entry(e: &SettingsSearchEntry, raw_query: &str, tokens: &[String]) -> Option<i32> {
    let q_lower = raw_query.trim().to_ascii_lowercase();
    let setting_lower = e.setting_title.to_ascii_lowercase();
    let card_lower = e.card_title.to_ascii_lowercase();
    let sec_lower = e.section_label.to_ascii_lowercase();
    let grp_lower = e.group.label().to_ascii_lowercase();
    let kw_lower = e.keywords.to_ascii_lowercase();

    let mut score = 0i32;

    for tok in tokens {
        let tok_score = if setting_lower == *tok {
            130
        } else if setting_lower.starts_with(tok) {
            100
        } else if has_word_prefix(&setting_lower, tok) {
            85
        } else if setting_lower.contains(tok) {
            66
        } else if has_word_prefix(&card_lower, tok) {
            50
        } else if card_lower.contains(tok) {
            38
        } else if has_word_prefix(&sec_lower, tok) {
            36
        } else if sec_lower.contains(tok) {
            26
        } else if grp_lower.contains(tok) {
            20
        } else if kw_lower.contains(tok) {
            22
        } else if let Some(fz) = fuzzy_subsequence_score(&setting_lower, tok) {
            fz
        } else if let Some(fz) = fuzzy_subsequence_score(&card_lower, tok) {
            (fz - 4).max(1)
        } else {
            let fz = fuzzy_subsequence_score(&sec_lower, tok)?;
            (fz - 6).max(1)
        };
        score += tok_score;
    }

    if setting_lower.contains(&q_lower) {
        score += 45;
    } else if card_lower.contains(&q_lower) || sec_lower.contains(&q_lower) {
        score += 20;
    } else if kw_lower.contains(&q_lower) {
        score += 12;
    }

    score += match e.priority {
        0 => 14,
        1 => 6,
        _ => 0,
    };

    Some(score)
}

fn has_word_prefix(haystack: &str, token: &str) -> bool {
    let bytes = haystack.as_bytes();
    for (i, ch) in haystack.char_indices() {
        let at_boundary = i == 0 || !bytes[i - 1].is_ascii_alphanumeric();
        if at_boundary && haystack[i..].starts_with(token) {
            return true;
        }
        let _ = ch;
    }
    false
}

/// Returns a small positive score if every character of `needle` appears in order in `haystack`.
/// Only engages for needles of length >= 3 to prevent noisy single-letter matches.
fn fuzzy_subsequence_score(haystack: &str, needle: &str) -> Option<i32> {
    let n_chars: Vec<char> = needle.chars().collect();
    if n_chars.len() < 3 {
        return None;
    }
    let h_chars: Vec<char> = haystack.chars().collect();
    let mut ni = 0usize;
    let mut consecutive = 0i32;
    let mut last_match: Option<usize> = None;
    let mut score = 0i32;

    for (hi, hc) in h_chars.iter().enumerate() {
        if ni >= n_chars.len() {
            break;
        }
        if *hc == n_chars[ni] {
            let is_boundary = hi == 0 || !h_chars[hi - 1].is_alphanumeric();
            if last_match == Some(hi.saturating_sub(1)) {
                consecutive += 1;
                score += 4 + consecutive.min(4);
            } else {
                consecutive = 0;
                score += if is_boundary { 4 } else { 1 };
            }
            last_match = Some(hi);
            ni += 1;
        }
    }

    if ni == n_chars.len() {
        Some(score.min(18))
    } else {
        None
    }
}

/// Renders the floating Settings quick-jump search results overlay.
/// Returns `Some(entry)` when the user clicks a result, or sets `dismissed` if clicking outside.
pub fn render_search_overlay(
    egui_ctx: &egui::Context,
    anchor_pos: Pos2,
    max_height: f32,
    state: &mut SettingsSearchState,
) -> (Option<SettingsSearchEntry>, bool) {
    let mut chosen: Option<SettingsSearchEntry> = None;
    let mut dismissed = false;

    let drop_w = 500.0_f32.min((egui_ctx.content_rect().width() - 24.0).max(280.0));
    let drop_h = max_height.clamp(160.0, 460.0);

    let area_resp = egui::Area::new(egui::Id::unique("tc_settings_search_overlay"))
        .order(egui::Order::Foreground)
        .fixed_pos(anchor_pos)
        .show(egui_ctx, |ui| {
            Frame::NONE
                .fill(COLOR_CARD_SURFACE)
                .stroke(Stroke::new(1.5, COLOR_SKY_BLUE))
                .corner_radius(CornerRadius::same(10))
                .inner_margin(Margin::ZERO)
                .show(ui, |ui| {
                    ui.set_width(drop_w);
                    ui.set_max_height(drop_h);

                    // Header bar
                    Frame::NONE
                        .fill(tc_ui_kit::COLOR_CARD_HEADER)
                        .corner_radius(CornerRadius {
                            nw: 9,
                            ne: 9,
                            sw: 0,
                            se: 0,
                        })
                        .inner_margin(Margin::symmetric(12, 7))
                        .show(ui, |ui| {
                            ui.horizontal(|ui| {
                                let header = match state.results.len() {
                                    0 => "NO MATCHES".to_string(),
                                    1 => "1 MATCH".to_string(),
                                    n => format!("{n} MATCHES"),
                                };
                                ui.label(
                                    RichText::new(header)
                                        .size(10.5)
                                        .strong()
                                        .color(COLOR_SKY_SOFT),
                                );
                                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                    ui.label(
                                        RichText::new("↑↓ navigate · Enter jump · Esc close")
                                            .size(10.5)
                                            .color(COLOR_SLATE_MUTED),
                                    );
                                });
                            });
                        });

                    let (sep_rect, _) =
                        ui.allocate_exact_size(Vec2::new(drop_w, 1.0), Sense::hover());
                    ui.painter().line_segment(
                        [sep_rect.left_top(), sep_rect.right_top()],
                        Stroke::new(1.0, COLOR_CARD_HEADER_SEP),
                    );

                    // Results list
                    egui::ScrollArea::vertical()
                        .id_salt("tc_settings_search_scroll")
                        .max_height((drop_h - 64.0).max(80.0))
                        .show(ui, |ui| {
                            ui.add_space(4.0);
                            if state.results.is_empty() {
                                ui.vertical_centered(|ui| {
                                    ui.add_space(12.0);
                                    ui.label(
                                        RichText::new("No matching settings found.")
                                            .italics()
                                            .color(COLOR_SLATE_MUTED),
                                    );
                                    ui.label(
                                        RichText::new(
                                            "Try pitch, wazero cache, HRTF, OBS, Whisper, or hotkeys.",
                                        )
                                        .size(11.0)
                                        .color(tc_ui_kit::COLOR_DISABLED_SLATE),
                                    );
                                    ui.add_space(12.0);
                                });
                            } else {
                                for (i, entry) in state.results.iter().enumerate() {
                                    let is_selected = i == state.selected_idx;
                                    let row_resp =
                                        render_search_result_row(ui, entry, is_selected);
                                    if row_resp.hovered() {
                                        state.selected_idx = i;
                                    }
                                    if row_resp.clicked() {
                                        chosen = Some(entry.clone());
                                    }
                                }
                            }
                            ui.add_space(4.0);
                        });

                    // Footer bar
                    let (fsep, _) =
                        ui.allocate_exact_size(Vec2::new(drop_w, 1.0), Sense::hover());
                    ui.painter().line_segment(
                        [fsep.left_top(), fsep.right_top()],
                        Stroke::new(1.0, COLOR_CARD_HEADER_SEP),
                    );
                    Frame::NONE
                        .inner_margin(Margin::symmetric(12, 5))
                        .show(ui, |ui| {
                            let hint = match state.results.len() {
                                0 => "Press Esc to close search".to_string(),
                                1 => "1 match — press Enter or click to jump".to_string(),
                                n => format!("Showing {n} matches — press Enter or click to jump"),
                            };
                            ui.label(
                                RichText::new(hint)
                                    .size(11.0)
                                    .color(COLOR_SLATE_MUTED),
                            );
                        });
                });
        });

    // Dismiss when clicking outside the overlay (except on the top search box area above anchor_pos).
    if chosen.is_none() {
        let clicked_outside = egui_ctx.input(|i| {
            i.pointer.primary_clicked()
                && i.pointer
                    .interact_pos()
                    .is_some_and(|p| !area_resp.response.rect.contains(p) && p.y > anchor_pos.y)
        });
        if clicked_outside {
            dismissed = true;
        }
    }

    (chosen, dismissed)
}

fn render_search_result_row(
    ui: &mut Ui,
    entry: &SettingsSearchEntry,
    selected: bool,
) -> egui::Response {
    let width = ui.available_width() - 12.0;
    let (outer, resp) = ui.allocate_exact_size(Vec2::new(width.max(220.0), 46.0), Sense::click());
    let rect = outer.translate(Vec2::new(6.0, 0.0));
    let hovered = resp.hovered();

    let (bg, stroke, accent, title_col) = if selected {
        (
            COLOR_RAIL_ACTIVE_BG,
            Stroke::new(1.0, COLOR_RAIL_ACTIVE_BORDER),
            Some(COLOR_SKY_BLUE),
            COLOR_CHROME_WHITE,
        )
    } else if hovered {
        (
            COLOR_SLATE_SURFACE,
            Stroke::new(1.0, COLOR_CARD_BORDER),
            None,
            COLOR_CHROME_WHITE,
        )
    } else {
        (Color32::TRANSPARENT, Stroke::NONE, None, COLOR_SLATE_MUTED)
    };

    if bg != Color32::TRANSPARENT || stroke != Stroke::NONE {
        ui.painter().rect(
            rect.shrink2(Vec2::new(0.0, 1.0)),
            CornerRadius::same(6),
            bg,
            stroke,
            egui::StrokeKind::Inside,
        );
    }

    if let Some(accent_col) = accent {
        let bar = Rect::from_min_size(
            egui::pos2(rect.left() + 4.0, rect.center().y - 13.0),
            Vec2::new(3.0, 26.0),
        );
        ui.painter()
            .rect_filled(bar, CornerRadius::same(2), accent_col);
    }

    // Section badge pill on right
    let pill_w = 104.0;
    let pill_rect = Rect::from_min_size(
        egui::pos2(rect.right() - pill_w - 8.0, rect.center().y - 10.0),
        Vec2::new(pill_w, 20.0),
    );
    ui.scope_builder(egui::UiBuilder::new().max_rect(pill_rect), |ui| {
        ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
            badge_pill_small(
                ui,
                &entry.section_label,
                if selected {
                    BadgeTone::Sky
                } else {
                    BadgeTone::Slate
                },
            );
        });
    });

    let text_x = rect.left() + 14.0;
    let text_w = (pill_rect.left() - text_x - 8.0).max(80.0);
    let title_galley = ui.painter().layout_no_wrap(
        entry.setting_title.clone(),
        egui::FontId::proportional(13.0),
        title_col,
    );
    let crumb_galley = ui.painter().layout_no_wrap(
        entry.breadcrumb(),
        egui::FontId::proportional(11.0),
        COLOR_SKY_SOFT,
    );
    let title_rect = Rect::from_min_size(
        egui::pos2(text_x, rect.top() + 6.0),
        Vec2::new(text_w, title_galley.size().y),
    );
    ui.painter()
        .with_clip_rect(title_rect)
        .galley(title_rect.min, title_galley, title_col);

    let crumb_rect = Rect::from_min_size(
        egui::pos2(text_x, rect.top() + 24.0),
        Vec2::new(text_w, crumb_galley.size().y),
    );
    ui.painter()
        .with_clip_rect(crumb_rect)
        .galley(crumb_rect.min, crumb_galley, COLOR_SKY_SOFT);

    resp
}
