#![forbid(unsafe_code)]
//! Unified Settings view coordinator built on the TownCrier Obsidian Slate design system.
//!
//! Combines a grouped collapsible left navigation sidebar, instant fuzzy `Ctrl+K` settings
//! search with highlighted target banners, dynamic plugin settings sub-tabs, and full
//! event forwarding to all Wave 1 Settings views.

pub mod search;
pub mod sidebar;

use std::collections::HashMap;
use std::sync::Arc;

use egui::{Align, Key, Layout, Margin, RichText, Sense, Stroke, TextEdit, Ui, Vec2};
use tc_app::Session;
use tc_pluginhost::RunState;
use tc_proto::plugin::v1 as pb;
use tc_ui_kit::{
    platform_svg_icon, SvgIcon, UiContext, UiEvent, COLOR_CARD_HEADER_SEP, COLOR_DISABLED_SLATE,
    COLOR_SLATE_MUTED,
};
use tc_ui_overlays::OverlaysTabView;
use tc_ui_platforms::{KickTabView, TikTokTabView, TwitchTabView, YouTubeTabView};
use tc_ui_plugins::{PluginTabHost, PluginsTabView};
use tc_ui_settings_core::{
    AboutSettingsView, AudioSettingsView, GeneralSettingsView, LogsBackupsSettingsView,
    RemoteSettingsView, RulesSafetySettingsView, TranslationSettingsView, TtsSettingsView,
};
use tc_ui_voice_subtitles::{SpeechRecTabView, SubtitlesTabView};

pub use search::{
    build_settings_search_index, rank_settings_search_entries, settings_search_aliases,
    HighlightedTarget, SettingsSearchEntry, SettingsSearchState,
    SETTINGS_SEARCH_HIGHLIGHT_DURATION, SETTINGS_SEARCH_MAX_RESULTS,
};
pub use sidebar::{
    SidebarGroup, SidebarItem, SidebarState, COLOR_RAIL_ACTIVE_BORDER, COLOR_SIDEBAR_SURFACE,
    SIDEBAR_WIDTH,
};

/// Active section displayed inside [`SettingsView`].
#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub enum SettingsSection {
    General,
    TextToSpeech,
    AudioDevices,
    Translation,
    SpeechRecognition,
    Subtitles,
    RulesSafety,
    ObsOverlays,
    RemoteProcessing,
    LogsBackups,
    Plugins,
    Twitch,
    YouTube,
    TikTok,
    Kick,
    About,
    PluginView(String),
}

impl SettingsSection {
    /// Returns the sidebar group that owns this section.
    pub const fn group(&self) -> SidebarGroup {
        match self {
            Self::General | Self::TextToSpeech | Self::AudioDevices | Self::Translation => {
                SidebarGroup::Core
            }
            Self::SpeechRecognition | Self::Subtitles => SidebarGroup::Voice,
            Self::ObsOverlays | Self::RulesSafety | Self::RemoteProcessing | Self::LogsBackups => {
                SidebarGroup::Broadcast
            }
            Self::Plugins | Self::PluginView(_) => SidebarGroup::Extensions,
            Self::Twitch | Self::YouTube | Self::Kick | Self::TikTok => SidebarGroup::Platforms,
            Self::About => SidebarGroup::Info,
        }
    }

    /// Returns the canonical display label for built-in sections (or `"Plugin"` for dynamic views).
    pub const fn default_label(&self) -> &'static str {
        match self {
            Self::General => "General",
            Self::TextToSpeech => "Text-to-Speech",
            Self::AudioDevices => "Audio & Devices",
            Self::Translation => "Translation",
            Self::SpeechRecognition => "Speech Recognition",
            Self::Subtitles => "Subtitles",
            Self::RulesSafety => "Rules & Safety",
            Self::ObsOverlays => "OBS & Overlays",
            Self::RemoteProcessing => "Remote Processing",
            Self::LogsBackups => "Logs & Backups",
            Self::Plugins => "Plugins",
            Self::Twitch => "Twitch",
            Self::YouTube => "YouTube",
            Self::Kick => "Kick",
            Self::TikTok => "TikTok",
            Self::About => "About",
            Self::PluginView(_) => "Plugin",
        }
    }

    /// Returns the canonical navigation key string for this section.
    pub fn key(&self) -> &str {
        match self {
            Self::General => "general",
            Self::TextToSpeech => "tts",
            Self::AudioDevices => "audio",
            Self::Translation => "translation",
            Self::SpeechRecognition => "speech_rec",
            Self::Subtitles => "subtitles",
            Self::RulesSafety => "rules",
            Self::ObsOverlays => "overlays",
            Self::RemoteProcessing => "remote",
            Self::LogsBackups => "logs",
            Self::Plugins => "plugins",
            Self::Twitch => "twitch",
            Self::YouTube => "youtube",
            Self::Kick => "kick",
            Self::TikTok => "tiktok",
            Self::About => "about",
            Self::PluginView(k) => k.as_str(),
        }
    }

    /// Maps a canonical navigation key (case-insensitive) to its [`SettingsSection`].
    pub fn from_key(key: &str) -> Option<Self> {
        match key.trim().to_ascii_lowercase().as_str() {
            "general" => Some(Self::General),
            "tts" => Some(Self::TextToSpeech),
            "audio" => Some(Self::AudioDevices),
            "translation" => Some(Self::Translation),
            "speech_rec" => Some(Self::SpeechRecognition),
            "subtitles" => Some(Self::Subtitles),
            "rules" => Some(Self::RulesSafety),
            "overlays" => Some(Self::ObsOverlays),
            "remote" => Some(Self::RemoteProcessing),
            "logs" => Some(Self::LogsBackups),
            "plugins" => Some(Self::Plugins),
            "twitch" => Some(Self::Twitch),
            "youtube" => Some(Self::YouTube),
            "kick" => Some(Self::Kick),
            "tiktok" => Some(Self::TikTok),
            "about" => Some(Self::About),
            _ => None,
        }
    }
}

struct PluginSubTab {
    key: String,
    title: String,
    host: PluginTabHost,
}

/// Unified Settings view coordinating the left sidebar, fuzzy search, breadcrumb header,
/// dynamic plugin settings sub-tabs, and all Wave 1 Settings sub-views.
pub struct SettingsView {
    session: Arc<Session>,
    pub active_section: SettingsSection,
    sidebar: SidebarState,
    search: SettingsSearchState,
    platform_statuses: HashMap<String, String>,
    // Cached feature flags for subtle sidebar indicators
    tts_enabled: bool,
    translation_enabled: bool,
    voice_detection_enabled: bool,
    subtitles_enabled: bool,
    logging_enabled: bool,
    // Wave 1 views
    general: GeneralSettingsView,
    tts: TtsSettingsView,
    audio: AudioSettingsView,
    translation: TranslationSettingsView,
    speech_rec: SpeechRecTabView,
    subtitles: SubtitlesTabView,
    rules_safety: RulesSafetySettingsView,
    overlays: OverlaysTabView,
    remote: RemoteSettingsView,
    logs_backups: LogsBackupsSettingsView,
    plugins: PluginsTabView,
    twitch: TwitchTabView,
    youtube: YouTubeTabView,
    tiktok: TikTokTabView,
    kick: KickTabView,
    about: AboutSettingsView,
    plugin_subtabs: Vec<PluginSubTab>,
}

impl SettingsView {
    /// Creates a new [`SettingsView`] wired to `session` and all Wave 1 sub-views.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            general: GeneralSettingsView::new(Arc::clone(&session)),
            tts: TtsSettingsView::new(Arc::clone(&session)),
            audio: AudioSettingsView::new(Arc::clone(&session)),
            translation: TranslationSettingsView::new(Arc::clone(&session)),
            speech_rec: SpeechRecTabView::new(Arc::clone(&session)),
            subtitles: SubtitlesTabView::new(Arc::clone(&session)),
            rules_safety: RulesSafetySettingsView::new(Arc::clone(&session)),
            overlays: OverlaysTabView::new(Arc::clone(&session)),
            remote: RemoteSettingsView::new(Arc::clone(&session)),
            logs_backups: LogsBackupsSettingsView::new(Arc::clone(&session)),
            plugins: PluginsTabView::new(Arc::clone(&session)),
            twitch: TwitchTabView::new(Arc::clone(&session)),
            youtube: YouTubeTabView::new(Arc::clone(&session)),
            tiktok: TikTokTabView::new(Arc::clone(&session)),
            kick: KickTabView::new(Arc::clone(&session)),
            about: AboutSettingsView::new(Arc::clone(&session)),
            plugin_subtabs: Vec::new(),
            session,
            active_section: SettingsSection::General,
            sidebar: SidebarState::new(),
            search: SettingsSearchState::new(),
            platform_statuses: HashMap::new(),
            tts_enabled: true,
            translation_enabled: false,
            voice_detection_enabled: false,
            subtitles_enabled: false,
            logging_enabled: true,
        };
        view.sync_feature_flags();
        view.sync_plugin_tabs();
        view
    }

    fn sync_feature_flags(&mut self) {
        let cfg = self.session.config();
        self.tts_enabled = cfg.tts.enabled;
        self.translation_enabled = cfg.translation.enabled;
        self.voice_detection_enabled = cfg.effective_voice_detection_enabled();
        self.subtitles_enabled = cfg.effective_voice_subtitles_enabled();
        self.logging_enabled = cfg.logging.enabled;
    }

    fn plugin_view_pairs(&self) -> Vec<(String, String)> {
        self.plugin_subtabs
            .iter()
            .map(|p| (p.key.clone(), p.title.clone()))
            .collect()
    }

    /// Returns the currently active [`SettingsSection`].
    pub fn active_section(&self) -> &SettingsSection {
        &self.active_section
    }

    /// Returns mutable access to the embedded [`PluginsTabView`].
    pub fn plugins_tab_mut(&mut self) -> &mut PluginsTabView {
        &mut self.plugins
    }

    /// Injects an OS or mock [`tc_audio::DeviceEnumerator`] into Audio and Speech Recognition views.
    pub fn set_device_enumerator(&mut self, enumerator: Arc<dyn tc_audio::DeviceEnumerator>) {
        self.audio.set_device_enumerator(Arc::clone(&enumerator));
        self.speech_rec.set_device_enumerator(enumerator);
    }

    /// Returns immutable access to the embedded [`AboutSettingsView`].
    pub fn about_view(&self) -> &AboutSettingsView {
        &self.about
    }

    /// Returns the current ranked search results.
    pub fn search_results(&self) -> &[SettingsSearchEntry] {
        &self.search.results
    }

    /// Returns the current search query text.
    pub fn search_query(&self) -> &str {
        &self.search.query
    }

    /// Programmatically sets the search query and updates ranked matches.
    pub fn set_search_query(&mut self, query: impl Into<String>) {
        let pairs = self.plugin_view_pairs();
        self.search.set_query(query, &pairs);
    }

    /// Returns whether the search results dropdown overlay is currently open.
    pub fn is_search_open(&self) -> bool {
        self.search.is_open
    }

    /// Closes the search overlay without clearing the query text.
    pub fn dismiss_search(&mut self) {
        self.search.dismiss();
    }

    /// Returns the active highlighted search target banner, if not expired.
    pub fn highlighted_target(&mut self) -> Option<&HighlightedTarget> {
        self.search.active_highlight()
    }

    /// Returns the display label for `section` (resolving dynamic plugin sub-tab titles).
    pub fn section_label(&self, section: &SettingsSection) -> String {
        if let SettingsSection::PluginView(key) = section {
            if let Some(tab) = self.plugin_subtabs.iter().find(|p| &p.key == key) {
                return tab.title.clone();
            }
        }
        section.default_label().to_string()
    }

    /// Selects `section`, expands its sidebar group, and dismisses the search dropdown.
    pub fn select_section(&mut self, section: SettingsSection) {
        self.sidebar.expand_for_section(&section);
        self.search.dismiss();
        self.active_section = section;
    }

    /// Selects a built-in section by canonical key (`"twitch"`, `"youtube"`, `"kick"`,
    /// `"tiktok"`, `"plugins"`, `"tts"`, `"audio"`, `"translation"`, `"speech_rec"`,
    /// `"subtitles"`, `"rules"`, `"overlays"`, `"remote"`, `"logs"`, `"about"`, `"general"`),
    /// or a mounted plugin settings sub-tab key.
    pub fn select_section_by_key(&mut self, key: &str) -> bool {
        if let Some(sec) = SettingsSection::from_key(key) {
            self.select_section(sec);
            return true;
        }
        if self.plugin_subtabs.iter().any(|p| p.key == key) {
            self.select_section(SettingsSection::PluginView(key.to_string()));
            return true;
        }
        false
    }

    /// Focuses the Settings search bar and re-opens matches if a query is already entered.
    pub fn open_search(&mut self) {
        let pairs = self.plugin_view_pairs();
        self.search.open(&pairs);
    }

    /// Synchronizes cached feature flags and all Wave 1 sub-views from `session.config()`.
    pub fn sync_from_config(&mut self) {
        self.sync_feature_flags();
        self.general.sync_from_config();
        self.tts.sync_from_config();
        self.audio.sync_from_config();
        self.translation.sync_from_config();
        self.speech_rec.sync_from_config();
        self.subtitles.sync_from_config();
        self.rules_safety.sync_from_config();
        self.overlays.sync_from_config();
        self.remote.sync_from_config();
        self.logs_backups.sync_from_config();
        self.plugins.sync_from_config();
        self.twitch.sync_from_config();
        self.youtube.sync_from_config();
        self.tiktok.sync_from_config();
        self.kick.sync_from_config();
        self.about.sync_from_config();
        self.search.mark_dirty();
    }

    /// Reconciles dynamic `PluginTabHost` settings sub-tabs from `session.plugin_manager()`.
    pub fn sync_plugin_tabs(&mut self) {
        let Some(mgr) = self.session.plugin_manager() else {
            if !self.plugin_subtabs.is_empty() {
                self.plugin_subtabs.clear();
                self.search.mark_dirty();
            }
            if matches!(self.active_section, SettingsSection::PluginView(_)) {
                self.active_section = SettingsSection::Plugins;
            }
            return;
        };

        let mut desired: Vec<(String, String, String, String)> = Vec::new();
        for p in mgr.plugins() {
            if p.state == RunState::Disabled {
                continue;
            }
            for vd in &p.views {
                if vd.placement != pb::ViewPlacement::SettingsSubtab as i32 {
                    continue;
                }
                let key = format!("{}:{}", p.uuid, vd.id);
                let title = if vd.title.trim().is_empty() {
                    p.name.clone()
                } else {
                    vd.title.trim().to_string()
                };
                desired.push((key, p.uuid.clone(), vd.id.clone(), title));
            }
        }

        let desired_keys: Vec<String> = desired.iter().map(|d| d.0.clone()).collect();
        let existing_keys: Vec<String> =
            self.plugin_subtabs.iter().map(|p| p.key.clone()).collect();
        if desired_keys == existing_keys {
            // Update titles in place if any changed.
            let mut title_changed = false;
            for (tab, (_, _, _, title)) in self.plugin_subtabs.iter_mut().zip(desired.iter()) {
                if tab.title != *title {
                    tab.title = title.clone();
                    title_changed = true;
                }
            }
            if title_changed {
                self.search.mark_dirty();
            }
            if let SettingsSection::PluginView(active_key) = &self.active_section {
                if !self.plugin_subtabs.iter().any(|p| &p.key == active_key) {
                    self.active_section = SettingsSection::Plugins;
                }
            }
            return;
        }

        let mut existing: HashMap<String, PluginSubTab> = self
            .plugin_subtabs
            .drain(..)
            .map(|t| (t.key.clone(), t))
            .collect();

        for (key, uuid, view_id, title) in desired {
            if let Some(mut tab) = existing.remove(&key) {
                tab.title = title;
                self.plugin_subtabs.push(tab);
            } else {
                let host = PluginTabHost::new(Arc::clone(&mgr), uuid, &title, view_id);
                self.plugin_subtabs.push(PluginSubTab { key, title, host });
            }
        }

        if let SettingsSection::PluginView(active_key) = &self.active_section {
            if !self.plugin_subtabs.iter().any(|p| &p.key == active_key) {
                self.active_section = SettingsSection::Plugins;
            }
        }

        self.search.mark_dirty();
    }

    /// Returns the ordered keys of currently mounted plugin settings sub-tabs.
    pub fn plugin_subtab_keys(&self) -> Vec<String> {
        self.plugin_subtabs.iter().map(|p| p.key.clone()).collect()
    }

    /// Reports whether any plugin is currently awaiting native trust approval.
    pub fn has_untrusted_plugins(&self) -> bool {
        self.plugins.has_untrusted_plugins()
    }

    /// Opens the Update Available modal dialog with sanitized release notes.
    pub fn open_update_dialog(&mut self, tag: String, body: String, url: String) {
        self.about.update_dialog.open(tag, body, url);
    }

    /// Returns whether `group` is currently collapsed in the sidebar.
    pub fn is_group_collapsed(&self, group: SidebarGroup) -> bool {
        self.sidebar.is_collapsed(group)
    }

    /// Collapses or expands `group` in the sidebar.
    pub fn set_group_collapsed(&mut self, group: SidebarGroup, collapsed: bool) {
        self.sidebar.set_collapsed(group, collapsed);
    }

    /// Returns the last tracked connection status string for `platform` (`"offline"` default).
    pub fn platform_status(&self, platform: &str) -> &str {
        self.platform_statuses
            .get(&platform.to_ascii_lowercase())
            .map(String::as_str)
            .unwrap_or("offline")
    }

    /// Forwards reactive [`UiEvent`] notifications to the sidebar state and all sub-views.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::PlatformStatus {
                platform, status, ..
            } => {
                self.platform_statuses
                    .insert(platform.to_ascii_lowercase(), status.to_ascii_lowercase());
                self.twitch.handle_event(event);
                self.youtube.handle_event(event);
                self.tiktok.handle_event(event);
                self.kick.handle_event(event);
            }
            UiEvent::ConfigChanged => {
                self.sync_from_config();
            }
            UiEvent::PluginStatusChanged => {
                self.sync_plugin_tabs();
                self.plugins.handle_event(event);
                self.overlays.handle_event(event);
                for tab in &mut self.plugin_subtabs {
                    tab.host.handle_event(event);
                }
            }
            UiEvent::PluginUiUpdate(_) => {
                for tab in &mut self.plugin_subtabs {
                    tab.host.handle_event(event);
                }
            }
            UiEvent::OverlayLayoutChanged => {
                self.overlays.handle_event(event);
            }
            UiEvent::RemoteStatus { .. } => {
                self.remote.handle_event(event);
                self.translation.handle_event(event);
                self.speech_rec.handle_event(event);
            }
            UiEvent::MicLevel { .. } => {
                self.speech_rec.handle_event(event);
            }
            UiEvent::SttStatus { .. } => {
                self.speech_rec.handle_event(event);
                self.subtitles.handle_event(event);
            }
            UiEvent::VoiceTranscript(_) => {
                self.speech_rec.handle_event(event);
            }
            UiEvent::VoiceSubtitle(_) => {
                self.subtitles.handle_event(event);
            }
            UiEvent::UpdateAvailable { .. } => {
                self.about.handle_event(event);
            }
            UiEvent::VolumeChanged(_) => {
                self.audio.handle_event(event);
            }
            _ => {}
        }
    }

    fn build_group_items(&self, group: SidebarGroup) -> Vec<SidebarItem> {
        let untrusted = self.has_untrusted_plugins();
        match group {
            SidebarGroup::Core => vec![
                SidebarItem::new(SettingsSection::General, "General")
                    .with_icon(SvgIcon::TabGeneral),
                SidebarItem::new(SettingsSection::TextToSpeech, "Text-to-Speech")
                    .with_icon(SvgIcon::TabTts)
                    .with_disabled_hint(!self.tts_enabled),
                SidebarItem::new(SettingsSection::AudioDevices, "Audio & Devices")
                    .with_icon(SvgIcon::TabAudioDevices),
                SidebarItem::new(SettingsSection::Translation, "Translation")
                    .with_icon(SvgIcon::TabTranslation)
                    .with_disabled_hint(!self.translation_enabled),
            ],
            SidebarGroup::Voice => vec![
                SidebarItem::new(SettingsSection::SpeechRecognition, "Speech Recognition")
                    .with_icon(SvgIcon::TabSpeechRec)
                    .with_disabled_hint(!self.voice_detection_enabled),
                SidebarItem::new(SettingsSection::Subtitles, "Subtitles")
                    .with_icon(SvgIcon::TabVoiceSubtitles)
                    .with_disabled_hint(!self.subtitles_enabled),
            ],
            SidebarGroup::Broadcast => vec![
                SidebarItem::new(SettingsSection::ObsOverlays, "OBS & Overlays")
                    .with_icon(SvgIcon::TabOverlays),
                SidebarItem::new(SettingsSection::RulesSafety, "Rules & Safety")
                    .with_icon(SvgIcon::TabRulesSafety),
                SidebarItem::new(SettingsSection::RemoteProcessing, "Remote Processing")
                    .with_icon(SvgIcon::OriginRemote),
                SidebarItem::new(SettingsSection::LogsBackups, "Logs & Backups")
                    .with_icon(SvgIcon::TabLogStorage)
                    .with_disabled_hint(!self.logging_enabled),
            ],
            SidebarGroup::Extensions => {
                let mut items = vec![SidebarItem::new(SettingsSection::Plugins, "Plugins")
                    .with_icon(SvgIcon::TabPlugins)
                    .with_warning_badge(untrusted)];
                for tab in &self.plugin_subtabs {
                    items.push(
                        SidebarItem::new(
                            SettingsSection::PluginView(tab.key.clone()),
                            tab.title.clone(),
                        )
                        .with_icon(SvgIcon::TabPlugins),
                    );
                }
                items
            }
            SidebarGroup::Platforms => vec![
                SidebarItem::new(SettingsSection::Twitch, "Twitch")
                    .with_icon(platform_svg_icon("twitch"))
                    .with_status_key(self.platform_status("twitch")),
                SidebarItem::new(SettingsSection::YouTube, "YouTube")
                    .with_icon(platform_svg_icon("youtube"))
                    .with_status_key(self.platform_status("youtube")),
                SidebarItem::new(SettingsSection::Kick, "Kick")
                    .with_icon(platform_svg_icon("kick"))
                    .with_status_key(self.platform_status("kick")),
                SidebarItem::new(SettingsSection::TikTok, "TikTok")
                    .with_icon(platform_svg_icon("tiktok"))
                    .with_status_key(self.platform_status("tiktok")),
            ],
            SidebarGroup::Info => {
                vec![SidebarItem::new(SettingsSection::About, "About").with_icon(SvgIcon::TabAbout)]
            }
        }
    }

    fn jump_to_entry(&mut self, entry: &SettingsSearchEntry) {
        self.select_section(entry.section.clone());
        self.search.highlight_entry(entry);
    }

    fn handle_shortcuts(&mut self, egui_ctx: &egui::Context) {
        let open_search = egui_ctx.input_mut(|i| {
            i.consume_key(egui::Modifiers::COMMAND, Key::K)
                || i.consume_key(egui::Modifiers::CTRL, Key::K)
        });
        if open_search {
            self.open_search();
        }
    }

    /// Renders the complete unified Settings workspace.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let egui_ctx = ui.ctx().clone();
        self.handle_shortcuts(&egui_ctx);

        let total_rect = ui.available_rect_before_wrap();
        let sidebar_w = SIDEBAR_WIDTH.min((total_rect.width() * 0.35).max(160.0));
        let sep_w = 1.0;
        let content_w = (total_rect.width() - sidebar_w - sep_w).max(200.0);
        let full_h = total_rect.height().max(120.0);

        let mut search_anchor = egui::pos2(total_rect.left() + 8.0, total_rect.top() + 48.0);
        let mut clicked_entry: Option<SettingsSearchEntry> = None;

        ui.horizontal_top(|ui| {
            ui.spacing_mut().item_spacing.x = 0.0;

            // Left sidebar
            ui.allocate_ui_with_layout(
                Vec2::new(sidebar_w, full_h),
                Layout::top_down(Align::Min),
                |ui| {
                    sidebar::sidebar_frame().show(ui, |ui| {
                        ui.set_min_size(Vec2::new(sidebar_w, full_h));
                        ui.set_max_width(sidebar_w);

                        // Top search input
                        let search_frame = egui::Frame::NONE
                            .inner_margin(Margin::symmetric(8, 8))
                            .show(ui, |ui| {
                                let pairs = self.plugin_view_pairs();
                                let search_id = egui::Id::unique("tc_settings_search_input");
                                ui.horizontal(|ui| {
                                    let has_text = !self.search.query.is_empty();
                                    let edit_w = if has_text {
                                        (sidebar_w - 42.0).max(80.0)
                                    } else {
                                        (sidebar_w - 18.0).max(80.0)
                                    };
                                    let resp = ui.add(
                                        TextEdit::singleline(&mut self.search.query)
                                            .id(search_id)
                                            .hint_text("Search settings… (Ctrl+K)")
                                            .desired_width(edit_w),
                                    );
                                    if self.search.request_focus {
                                        resp.request_focus();
                                        self.search.request_focus = false;
                                    }
                                    if resp.changed() {
                                        let q = self.search.query.clone();
                                        self.search.set_query(q, &pairs);
                                    }
                                    if resp.gained_focus() && !self.search.query.trim().is_empty() {
                                        let q = self.search.query.clone();
                                        self.search.set_query(q, &pairs);
                                    }
                                    if resp.has_focus() {
                                        let down = ui.input(|i| i.key_pressed(Key::ArrowDown));
                                        let up = ui.input(|i| i.key_pressed(Key::ArrowUp));
                                        let enter = ui.input(|i| i.key_pressed(Key::Enter));
                                        let esc = ui.input(|i| i.key_pressed(Key::Escape));
                                        if down {
                                            if !self.search.is_open
                                                && !self.search.query.trim().is_empty()
                                            {
                                                let q = self.search.query.clone();
                                                self.search.set_query(q, &pairs);
                                            } else {
                                                self.search.move_selection(1);
                                            }
                                        } else if up {
                                            self.search.move_selection(-1);
                                        } else if enter && self.search.is_open {
                                            clicked_entry = self.search.selected_entry().cloned();
                                        } else if esc {
                                            if self.search.is_open {
                                                self.search.dismiss();
                                            } else if !self.search.query.is_empty() {
                                                self.search.clear();
                                            }
                                        }
                                    }
                                    if has_text && ui.small_button("×").clicked() {
                                        self.search.clear();
                                    }
                                });
                            });
                        search_anchor = egui::pos2(
                            search_frame.response.rect.left() + 8.0,
                            search_frame.response.rect.bottom() + 2.0,
                        );

                        // Horizontal divider beneath search box
                        let (sep_rect, _) =
                            ui.allocate_exact_size(Vec2::new(sidebar_w, 1.0), Sense::hover());
                        ui.painter().line_segment(
                            [sep_rect.left_top(), sep_rect.right_top()],
                            Stroke::new(1.0, COLOR_CARD_HEADER_SEP),
                        );

                        // Scrollable grouped sidebar navigation
                        egui::ScrollArea::vertical()
                            .id_salt("tc_settings_sidebar_scroll")
                            .auto_shrink([false, false])
                            .max_height(
                                (full_h - search_frame.response.rect.height() - 2.0).max(60.0),
                            )
                            .show(ui, |ui| {
                                egui::Frame::NONE
                                    .inner_margin(Margin::symmetric(8, 6))
                                    .show(ui, |ui| {
                                        let untrusted = self.has_untrusted_plugins();
                                        let mut to_select: Option<SettingsSection> = None;

                                        for (gi, &group) in SidebarGroup::ALL.iter().enumerate() {
                                            if gi > 0 {
                                                sidebar::render_sidebar_divider(ui);
                                            }
                                            let collapsed = self.sidebar.is_collapsed(group);
                                            let warn_dot = collapsed
                                                && group == SidebarGroup::Extensions
                                                && untrusted;
                                            if sidebar::render_sidebar_group_header(
                                                ui, group, collapsed, warn_dot,
                                            )
                                            .clicked()
                                            {
                                                self.sidebar.toggle(group);
                                            }

                                            if !collapsed {
                                                for item in self.build_group_items(group) {
                                                    let selected =
                                                        self.active_section == item.section;
                                                    if sidebar::render_sidebar_row(
                                                        ui, &item, selected,
                                                    )
                                                    .clicked()
                                                    {
                                                        to_select = Some(item.section);
                                                    }
                                                }
                                            }
                                        }

                                        if let Some(sec) = to_select {
                                            self.select_section(sec);
                                        }
                                    });
                            });
                    });
                },
            );

            // 1px vertical separator
            let (vsep, _) = ui.allocate_exact_size(Vec2::new(sep_w, full_h), Sense::hover());
            ui.painter().line_segment(
                [vsep.left_top(), vsep.left_bottom()],
                Stroke::new(1.0, COLOR_CARD_HEADER_SEP),
            );

            // Right content pane
            ui.allocate_ui_with_layout(
                Vec2::new(content_w, full_h),
                Layout::top_down(Align::Min),
                |ui| {
                    ui.set_min_size(Vec2::new(content_w, full_h));
                    ui.set_max_width(content_w);

                    let active_label = self.section_label(&self.active_section);
                    sidebar::render_breadcrumb_header(ui, &self.active_section, &active_label);

                    let active_highlight = self
                        .search
                        .active_highlight()
                        .filter(|h| h.section == self.active_section)
                        .map(|h| (h.card_title.clone(), h.setting_title.clone()));

                    egui::Frame::NONE
                        .inner_margin(Margin::symmetric(14, 10))
                        .show(ui, |ui| {
                            if let Some((card_title, setting_title)) = active_highlight {
                                if sidebar::render_highlighted_target_banner(
                                    ui,
                                    &card_title,
                                    &setting_title,
                                ) {
                                    self.search.clear_highlight();
                                }
                                ui.add_space(8.0);
                            }

                            self.render_active_section(ui, ctx);
                        });
                },
            );
        });

        // Search overlay rendered on top
        if self.search.is_open && !self.search.query.trim().is_empty() {
            let max_h = (total_rect.bottom() - search_anchor.y - 12.0).max(160.0);
            let (overlay_chosen, dismissed) =
                search::render_search_overlay(&egui_ctx, search_anchor, max_h, &mut self.search);
            if let Some(entry) = overlay_chosen {
                clicked_entry = Some(entry);
            } else if dismissed {
                self.search.dismiss();
            }
        }

        if let Some(entry) = clicked_entry {
            self.jump_to_entry(&entry);
        }

        // Render UpdateDialog even when another section is active.
        if self.active_section != SettingsSection::About && self.about.update_dialog.is_open() {
            self.about.update_dialog.ui(&egui_ctx, ctx);
        }
    }

    fn render_active_section(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        match &self.active_section {
            SettingsSection::General => self.general.ui(ui, ctx),
            SettingsSection::TextToSpeech => self.tts.ui(ui, ctx),
            SettingsSection::AudioDevices => self.audio.ui(ui, ctx),
            SettingsSection::Translation => self.translation.ui(ui, ctx),
            SettingsSection::SpeechRecognition => self.speech_rec.ui(ui, ctx),
            SettingsSection::Subtitles => self.subtitles.ui(ui, ctx),
            SettingsSection::RulesSafety => self.rules_safety.ui(ui, ctx),
            SettingsSection::ObsOverlays => self.overlays.ui(ui, ctx),
            SettingsSection::RemoteProcessing => self.remote.ui(ui, ctx),
            SettingsSection::LogsBackups => self.logs_backups.ui(ui, ctx),
            SettingsSection::Plugins => self.plugins.ui(ui, ctx),
            SettingsSection::Twitch => self.twitch.ui(ui, ctx),
            SettingsSection::YouTube => self.youtube.ui(ui, ctx),
            SettingsSection::Kick => self.kick.ui(ui, ctx),
            SettingsSection::TikTok => self.tiktok.ui(ui, ctx),
            SettingsSection::About => self.about.ui(ui, ctx),
            SettingsSection::PluginView(key) => {
                if let Some(tab) = self.plugin_subtabs.iter_mut().find(|p| &p.key == key) {
                    tab.host.ui(ui, ctx);
                } else {
                    ui.vertical_centered(|ui| {
                        ui.add_space(32.0);
                        ui.label(
                            RichText::new("Plugin view unavailable.")
                                .size(14.0)
                                .color(COLOR_SLATE_MUTED),
                        );
                        ui.label(
                            RichText::new("It may have been disabled or unloaded.")
                                .size(12.0)
                                .color(COLOR_DISABLED_SLATE),
                        );
                    });
                }
            }
        }
    }
}

#[cfg(test)]
mod tests;
