//! Primary `LogsView` controller combining virtualized high-throughput row list,
//! filter toolbar, inline moderation bar, bottom chat composer, detached Live Log windows,
//! appearance style editor, and LLM Session Summary modal.
//!
//! Ported from Go `internal/ui/logs_view.go`.

use std::sync::Arc;

use chrono::{Duration, Utc};
use egui::{ComboBox, CornerRadius, Frame, Margin, RichText, ScrollArea, Stroke, TextEdit, Ui};
use tc_app::Session;
use tc_chat::Event as ChatEvent;
use tc_config::{default_live_log_presets, Config, LiveLogPreset};
use tc_eventlog::{Entry, EventOutcome, LiveUpdate, LiveUpdateKind, StreamSession, Subscription};
use tc_ui_kit::{
    badge_pill_small, empty_state, primary_button, BadgeTone, UiContext, UiEvent,
    COLOR_CARD_BORDER, COLOR_CARD_SURFACE, COLOR_DISABLED_SLATE, COLOR_PLACEHOLDER_GRAY,
    COLOR_SKY_SOFT,
};

use crate::composer::{ChatComposerState, ComposerSubmitRequest};
use crate::filter::{
    entry_matches_view_filter, row_height_for_density, LogEventKindFilter, LogFilterState,
    LogOutcomeFilter, LogStatsSnapshot,
};
use crate::live_window::{
    render_live_log_presets_tab, LiveLogWindowState, PresetEditorState, PresetTabAction,
};
use crate::moderation::{ModerationAction, ModerationBarState};
use crate::rows::{render_log_row, LogRowMedia};
use crate::style::{
    parse_chat_tts_overlay_style, style_bg_color32, ChatTTSOverlayStyle, LogStyleEditor,
};
use crate::summary::{SessionSummaryModal, SummaryGeneratorFn};

/// Maximum in-memory entries retained during live tailing to prevent unbounded growth.
pub const MAX_MEMORY_ENTRIES: usize = 50_000;

/// Default maximum row count loaded per SQLite query.
pub const DEFAULT_STORE_QUERY_LIMIT: usize = 1_000;

/// Sub-tabs hosted inside `LogsView`.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash)]
pub enum LogsSubTab {
    #[default]
    EventLogs,
    LiveLogs,
    Appearance,
}

/// Complete Event Logs view bound to a `tc_app::Session`.
pub struct LogsView {
    session: Arc<Session>,
    pub active_tab: LogsSubTab,
    pub filter: LogFilterState,
    pub composer: ChatComposerState,
    pub moderation: ModerationBarState,
    pub style_editor: LogStyleEditor,
    pub summary_modal: SessionSummaryModal,
    pub preset_editor: PresetEditorState,
    pub sessions: Vec<StreamSession>,
    pub latest_session_id: i64,
    pub presets: Vec<LiveLogPreset>,
    entries: Vec<Entry>,
    filtered_indices: Vec<usize>,
    filter_dirty: bool,
    stats_cache: LogStatsSnapshot,
    store_total_count: usize,
    demo_seeded: bool,
    pending_live: Arc<parking_lot::Mutex<Vec<LiveUpdate>>>,
    repaint_ctx: Arc<parking_lot::Mutex<Option<egui::Context>>>,
    _live_sub: Option<Subscription>,
    subscribed_mgr_ptr: usize,
    live_windows: Vec<LiveLogWindowState>,
    last_status: String,
    last_copied_text: Option<String>,
    pub event_dispatched_count: u64,
}

impl LogsView {
    /// Constructs a new `LogsView` bound to `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            active_tab: LogsSubTab::EventLogs,
            filter: LogFilterState::default(),
            composer: ChatComposerState::new(),
            moderation: ModerationBarState::new(),
            style_editor: LogStyleEditor::new(ChatTTSOverlayStyle::default()),
            summary_modal: SessionSummaryModal::new(),
            preset_editor: PresetEditorState::default(),
            sessions: Vec::new(),
            latest_session_id: 0,
            presets: default_live_log_presets(),
            entries: Vec::new(),
            filtered_indices: Vec::new(),
            filter_dirty: true,
            stats_cache: LogStatsSnapshot::default(),
            store_total_count: 0,
            demo_seeded: false,
            pending_live: Arc::new(parking_lot::Mutex::new(Vec::new())),
            repaint_ctx: Arc::new(parking_lot::Mutex::new(None)),
            _live_sub: None,
            subscribed_mgr_ptr: 0,
            live_windows: Vec::new(),
            last_status: String::new(),
            last_copied_text: None,
            event_dispatched_count: 0,
        };
        view.sync_from_config();
        view.ensure_live_subscription();
        view.refresh_from_store(DEFAULT_STORE_QUERY_LIMIT);
        view
    }

    /// Synchronizes presets, appearance settings, scale, scroll direction, and chat bar visibility from `Session`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        if cfg.logging.live_logs.is_empty() {
            self.presets = default_live_log_presets();
        } else {
            self.presets = cfg.logging.live_logs.clone();
        }
        if cfg.logging.chat_scale > 0 {
            self.filter.font_scale = (cfg.logging.chat_scale as f32 / 100.0).clamp(0.6, 2.5);
        }
        self.filter.newest_at_bottom = !cfg
            .logging
            .chat_scroll_direction
            .trim()
            .eq_ignore_ascii_case("down");
        self.composer.visible = cfg.logging.show_chat_input || self.composer.visible;
        self.style_editor.sync_from_config(&cfg);
        let style = self.style_editor.style.clone();
        let animate = self.style_editor.animate_emotes;
        for win in &mut self.live_windows {
            win.style = style.clone();
            win.animate_emotes = animate;
        }
        self.filter_dirty = true;
    }

    /// Ensures we are subscribed to the session's current `tc_eventlog::Manager`.
    /// Returns `true` if a new subscription was established.
    fn ensure_live_subscription(&mut self) -> bool {
        let Some(mgr) = self.session.event_logger() else {
            if self.subscribed_mgr_ptr != 0 {
                self._live_sub = None;
                self.subscribed_mgr_ptr = 0;
            }
            return false;
        };
        let ptr = Arc::as_ptr(&mgr) as usize;
        if ptr == self.subscribed_mgr_ptr && self._live_sub.is_some() {
            return false;
        }
        let pending = Arc::clone(&self.pending_live);
        let repaint = Arc::clone(&self.repaint_ctx);
        let sub = mgr.subscribe(move |upd| {
            pending.lock().push(upd);
            if let Some(ctx) = repaint.lock().as_ref() {
                ctx.request_repaint();
            }
        });
        self._live_sub = Some(sub);
        self.subscribed_mgr_ptr = ptr;
        true
    }

    /// Drains any queued live-tail updates from `tc_eventlog::Manager` and refreshes
    /// if the attached event logger changed or requested a reset.
    pub fn poll_live_updates(&mut self, egui_ctx: Option<&egui::Context>) {
        if let Some(ctx) = egui_ctx {
            let mut slot = self.repaint_ctx.lock();
            if slot.is_none() {
                *slot = Some(ctx.clone());
            }
        }

        let resubscribed = self.ensure_live_subscription();
        if resubscribed && !self.demo_seeded {
            self.refresh_from_store(DEFAULT_STORE_QUERY_LIMIT);
        }

        let updates: Vec<LiveUpdate> = {
            let mut guard = self.pending_live.lock();
            if guard.is_empty() {
                return;
            }
            std::mem::take(&mut *guard)
        };

        let mut needs_reset = false;
        for upd in updates {
            match upd.kind {
                LiveUpdateKind::Reset => {
                    needs_reset = true;
                }
                LiveUpdateKind::Append => {
                    if let Some(entry) = upd.entry.as_ref() {
                        if entry.session_id > self.latest_session_id {
                            self.latest_session_id = entry.session_id;
                        }
                        self.upsert_entry(entry.clone());
                    }
                    for win in &mut self.live_windows {
                        win.apply_live_update(&upd, MAX_MEMORY_ENTRIES);
                    }
                }
                LiveUpdateKind::Outcome => {
                    if let Some(outcome_upd) = upd.update.as_ref() {
                        if let Some(existing) =
                            self.entries.iter_mut().find(|e| e.id == upd.event_id)
                        {
                            existing.spoken = outcome_upd.spoken;
                            existing.outcome = outcome_upd.outcome.clone();
                            existing.outcome_detail = outcome_upd.outcome_detail.clone();
                            if outcome_upd.speed > 0.0 {
                                existing.speed = outcome_upd.speed;
                            }
                            if outcome_upd.updated_at.is_some() {
                                existing.updated_at = outcome_upd.updated_at;
                            }
                            self.filter_dirty = true;
                        }
                    }
                    for win in &mut self.live_windows {
                        win.apply_live_update(&upd, MAX_MEMORY_ENTRIES);
                    }
                }
                LiveUpdateKind::Update => {
                    if let Some(content) = upd.content.as_ref() {
                        if let Some(existing) =
                            self.entries.iter_mut().find(|e| e.id == upd.event_id)
                        {
                            existing.raw_text = content.raw_text.clone();
                            existing.translated_text = content.translated_text.clone();
                            existing.source_lang = content.source_lang.clone();
                            existing.outcome_detail = content.outcome_detail.clone();
                            if content.updated_at.is_some() {
                                existing.updated_at = content.updated_at;
                            }
                            self.filter_dirty = true;
                        }
                    }
                    for win in &mut self.live_windows {
                        win.apply_live_update(&upd, MAX_MEMORY_ENTRIES);
                    }
                }
            }
        }

        if needs_reset && !self.demo_seeded {
            self.refresh_from_store(DEFAULT_STORE_QUERY_LIMIT);
            if let Some(mgr) = self.session.event_logger() {
                for win in &mut self.live_windows {
                    win.refresh_from_store(&mgr, self.latest_session_id, DEFAULT_STORE_QUERY_LIMIT);
                }
            }
        }
    }

    fn upsert_entry(&mut self, entry: Entry) {
        if entry.session_id > self.latest_session_id {
            self.latest_session_id = entry.session_id;
        }
        if !entry.id.is_empty() {
            if let Some(existing) = self.entries.iter_mut().find(|e| e.id == entry.id) {
                *existing = entry;
                self.filter_dirty = true;
                return;
            }
        }
        self.entries.push(entry);
        if self.entries.len() > MAX_MEMORY_ENTRIES {
            let overflow = self.entries.len() - MAX_MEMORY_ENTRIES;
            self.entries.drain(0..overflow);
        }
        self.filter_dirty = true;
    }

    /// Replaces the custom LLM summary generator hook (e.g. Ollama / remote worker).
    pub fn set_summary_generator(&mut self, gen: Option<SummaryGeneratorFn>) {
        self.summary_modal.set_generator(gen);
    }

    /// Handles a reactive `UiEvent` from `tc_ui_kit::UiBus`.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::EventDispatched { event, outcome } => {
                self.event_dispatched_count += 1;
                let entry = entry_from_chat_event(event, outcome, self.session.active_session_id());
                let has_db = self.session.event_logger().is_some();
                self.upsert_entry(entry.clone());
                if !has_db {
                    let upd = LiveUpdate {
                        kind: LiveUpdateKind::Append,
                        entry: Some(entry),
                        event_id: String::new(),
                        update: None,
                        content: None,
                    };
                    for win in &mut self.live_windows {
                        win.apply_live_update(&upd, MAX_MEMORY_ENTRIES);
                    }
                }
            }
            UiEvent::ConfigChanged => {
                self.sync_from_config();
            }
            UiEvent::HeldChanged => {
                self.sync_held_messages_from_session();
            }
            _ => {}
        }
    }

    /// Appends new entries to the live in-memory buffer and marks the filtered index cache dirty.
    pub fn push_entries(&mut self, mut entries: Vec<Entry>) {
        if entries.is_empty() {
            return;
        }
        for e in &entries {
            if e.session_id > self.latest_session_id {
                self.latest_session_id = e.session_id;
            }
        }
        self.entries.append(&mut entries);
        if self.entries.len() > MAX_MEMORY_ENTRIES {
            let overflow = self.entries.len() - MAX_MEMORY_ENTRIES;
            self.entries.drain(0..overflow);
        }
        self.filter_dirty = true;
    }

    /// Clears all in-memory entries.
    pub fn clear_entries(&mut self) {
        self.entries.clear();
        self.filtered_indices.clear();
        self.stats_cache = LogStatsSnapshot::default();
        self.store_total_count = 0;
        self.moderation.selected_entry_id = None;
        self.filter_dirty = false;
    }

    /// Returns a read-only view of all loaded entries.
    pub fn entries(&self) -> &[Entry] {
        &self.entries
    }

    /// Ensures the cached filtered index list is up to date and returns it.
    pub fn filtered_indices(&mut self) -> &[usize] {
        self.ensure_filtered();
        &self.filtered_indices
    }

    /// Returns the number of entries matching the active filter.
    pub fn filtered_count(&mut self) -> usize {
        self.ensure_filtered();
        self.filtered_indices.len()
    }

    /// Returns the latest status string recorded by user actions.
    pub fn last_status(&self) -> &str {
        &self.last_status
    }

    /// Returns the last text copied via the moderation bar.
    pub fn last_copied_text(&self) -> Option<&str> {
        self.last_copied_text.as_deref()
    }

    /// Mutable access to detached Live Log windows (used by `tc-ui-shell` multi-viewport loop).
    pub fn open_live_windows(&mut self) -> &mut Vec<LiveLogWindowState> {
        &mut self.live_windows
    }

    /// Opens or focuses a detached Live Log window for `preset`.
    pub fn open_live_window(&mut self, preset: LiveLogPreset) {
        self.refresh_sessions_from_store();
        let default_scroll_dir = self.session.config().logging.chat_scroll_direction.clone();
        if let Some(existing) = self
            .live_windows
            .iter_mut()
            .find(|w| w.preset.id == preset.id && !preset.id.is_empty())
        {
            existing.open = true;
            existing.apply_preset_with_scroll_default(preset, &default_scroll_dir);
            if let Some(mgr) = self.session.event_logger() {
                existing.refresh_from_store(
                    &mgr,
                    self.latest_session_id,
                    DEFAULT_STORE_QUERY_LIMIT,
                );
            }
            return;
        }
        let mut win = LiveLogWindowState::from_preset_with_scroll_default(
            preset,
            self.style_editor.style.clone(),
            &default_scroll_dir,
        );
        win.animate_emotes = self.style_editor.animate_emotes;
        if let Some(mgr) = self.session.event_logger() {
            win.refresh_from_store(&mgr, self.latest_session_id, DEFAULT_STORE_QUERY_LIMIT);
        }
        self.live_windows.push(win);
    }

    /// Loads sessions and recent entries from the attached `tc_eventlog::Manager` if present.
    pub fn refresh_sessions_from_store(&mut self) {
        if let Some(mgr) = self.session.event_logger() {
            if let Ok(sessions) = mgr.list_sessions(50) {
                self.latest_session_id = sessions
                    .iter()
                    .map(|s| s.id)
                    .max()
                    .unwrap_or(self.latest_session_id);
                self.sessions = sessions;
            }
        }
    }

    /// Queries the attached `tc_eventlog::Manager` with the current filter and replaces buffer.
    pub fn refresh_from_store(&mut self, limit: usize) {
        self.refresh_sessions_from_store();
        let Some(mgr) = self.session.event_logger() else {
            self.filter_dirty = true;
            return;
        };
        let q = self.filter.to_query_filter(self.latest_session_id, limit);
        match mgr.query(&q) {
            Ok(mut res) => {
                // SqliteBackend returns newest-first (DESC); keep chronological order (oldest -> newest).
                res.entries.reverse();
                self.store_total_count = res.total_count;
                self.entries = res.entries;
                self.demo_seeded = false;
                self.filter_dirty = true;
            }
            Err(err) => {
                tracing::warn!("Event log SQLite query failed: {err}");
                self.last_status = format!("Event log query failed: {err}");
            }
        }
    }

    /// Refreshes entries from SQLite when DB-backed and not currently displaying demo data.
    pub fn refresh_from_store_if_db(&mut self) {
        if !self.demo_seeded && self.session.event_logger().is_some() {
            self.ensure_live_subscription();
            self.refresh_from_store(DEFAULT_STORE_QUERY_LIMIT);
        }
    }

    /// Seeds realistic multi-platform demo entries (useful for demo mode and stress tests).
    pub fn seed_demo_data(&mut self, count: usize) {
        self.demo_seeded = true;
        let now = Utc::now();
        let platforms = ["twitch", "youtube", "kick", "tiktok"];
        let names = [
            ("PixelPioneer", "#38BDF8", vec!["moderator".to_string()]),
            ("NovaStream", "#A78BFA", vec!["vip".to_string()]),
            ("EchoWave", "#34D399", vec!["subscriber".to_string()]),
            ("CobaltCat", "#FBBF24", vec![]),
            ("NightBot", "#94A3B8", vec!["bot".to_string()]),
            ("SakuraJP", "#FB7185", vec!["subscriber".to_string()]),
        ];
        let messages = [
            "Hello everyone! Ready for today's stream!",
            "That Rust rewrite is looking super crisp and fast.",
            "Can we check the audio balance on the mic?",
            "GG! Amazing clutch right there!",
            "こんにちは！配信楽しみです！",
            "Subscribed for 6 months! Keep up the awesome work!",
            "Wait did you see that frame time drop?",
            "Testing TTS voice routing with a longer message.",
        ];
        let outcomes = [
            (EventOutcome::Spoken, true, true),
            (EventOutcome::Spoken, true, true),
            (EventOutcome::Spoken, true, true),
            (EventOutcome::Queued, true, false),
            (EventOutcome::Skipped, true, false),
            (EventOutcome::DroppedBot, false, false),
            (EventOutcome::DroppedReadRules, false, false),
            (EventOutcome::HeldForReview, false, false),
            (EventOutcome::ErrorTts, true, false),
        ];

        let mut out = Vec::with_capacity(count);
        for i in 0..count {
            let (name, color, roles) = &names[i % names.len()];
            let is_stt = i % 19 == 0;
            let plat = if is_stt {
                "local"
            } else {
                platforms[i % platforms.len()]
            };
            let (outcome, passed, spoken) = if is_stt {
                (EventOutcome::Stt, true, false)
            } else {
                let (o, p, s) = &outcomes[i % outcomes.len()];
                (o.clone(), *p, *s)
            };
            let kind = if is_stt {
                "stt"
            } else if i % 29 == 0 {
                "sub"
            } else if i % 41 == 0 {
                "cheer"
            } else if i % 53 == 0 {
                "follow"
            } else {
                "message"
            };
            let translated = if !is_stt && i % 6 == 4 {
                "Hello! Looking forward to the stream!".to_string()
            } else {
                String::new()
            };
            let source_lang = if translated.is_empty() {
                String::new()
            } else {
                "ja".to_string()
            };

            let raw_text = if !is_stt && i % 5 == 1 {
                format!("{} PogChamp (#{})", messages[i % messages.len()], i)
            } else {
                format!("{} (#{})", messages[i % messages.len()], i)
            };
            let emotes = if raw_text.contains("PogChamp") {
                let byte_idx = raw_text.find("PogChamp").unwrap();
                let start_rune = raw_text[..byte_idx].chars().count();
                vec![tc_chat::EmoteSpan {
                    start: start_rune,
                    end: start_rune + "PogChamp".chars().count(),
                    id: "demo-pog".to_string(),
                    name: "PogChamp".to_string(),
                    url: "https://demo.local/emotes/pog.svg".to_string(),
                    ..Default::default()
                }]
            } else {
                Vec::new()
            };
            let avatar_url = match *name {
                "PixelPioneer" => "https://demo.local/avatars/alice.svg",
                "NovaStream" => "https://demo.local/avatars/nova.svg",
                "EchoWave" => "https://demo.local/avatars/pixel.svg",
                "SakuraJP" => "https://demo.local/avatars/kenji.svg",
                _ => "",
            };
            let origin_detail = match i % 4 {
                0 => "Processed on Remote LAN",
                1 => "Processed via Cloud API",
                2 => "Processed Locally",
                _ => "",
            };

            out.push(Entry {
                id: format!("demo-{i}"),
                session_id: ((i % 3) + 1) as i64,
                created_at: Some(now - Duration::seconds((count.saturating_sub(i)) as i64)),
                platform: plat.to_string(),
                channel: "towncrier".to_string(),
                kind: kind.to_string(),
                is_paid_or_event: matches!(kind, "sub" | "cheer" | "follow"),
                user_id: format!("u-{}", i % names.len()),
                user_name: name.to_ascii_lowercase(),
                display_name: (*name).to_string(),
                avatar_url: avatar_url.to_string(),
                user_color: (*color).to_string(),
                roles: roles.clone(),
                raw_text,
                emotes,
                translated_text: translated,
                source_lang,
                voice_id: if passed {
                    "af_bella".to_string()
                } else {
                    String::new()
                },
                speed: if spoken { 1.0 } else { 0.0 },
                amount: if kind == "cheer" { 100.0 } else { 0.0 },
                passed_filters: passed,
                spoken,
                outcome,
                outcome_detail: origin_detail.to_string(),
                ..Default::default()
            });
        }
        self.push_entries(out);
    }

    /// Re-runs the LLM/analytics session summary modal over currently filtered entries.
    pub fn generate_session_summary(&mut self) {
        self.ensure_filtered();
        let slice: Vec<Entry> = self
            .filtered_indices
            .iter()
            .map(|&idx| self.entries[idx].clone())
            .collect();
        let sid = if self.filter.selected_session_id > 0 {
            self.filter.selected_session_id
        } else {
            self.latest_session_id
        };
        let label = if sid > 0 {
            format!("Session #{sid}")
        } else {
            "All Filtered".to_string()
        };
        self.summary_modal.open_and_generate(&slice, sid, label);
    }

    /// Main `egui` entry point for the Logs tab.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        self.poll_live_updates(Some(ui.ctx()));

        // Sub-tab switcher bar
        ui.horizontal(|ui| {
            ui.selectable_value(&mut self.active_tab, LogsSubTab::EventLogs, "Event Logs");
            ui.selectable_value(
                &mut self.active_tab,
                LogsSubTab::LiveLogs,
                format!("Live Logs ({})", self.presets.len()),
            );
            ui.selectable_value(
                &mut self.active_tab,
                LogsSubTab::Appearance,
                "Style & Colors",
            );

            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                if !self.live_windows.is_empty() {
                    let open_count = self.live_windows.iter().filter(|w| w.open).count();
                    if open_count > 0 {
                        badge_pill_small(ui, &format!("{open_count} pop-out"), BadgeTone::Sky);
                    }
                }
                if primary_button(ui, "Summarize Session").clicked() {
                    self.generate_session_summary();
                }
                if ui.small_button("Seed Demo").clicked() {
                    self.seed_demo_data(250);
                    ctx.toast_info("Seeded 250 demo log entries.");
                }
            });
        });

        ui.add_space(4.0);

        match self.active_tab {
            LogsSubTab::EventLogs => self.ui_event_logs_tab(ui, ctx),
            LogsSubTab::LiveLogs => self.ui_live_logs_tab(ui, ctx),
            LogsSubTab::Appearance => self.ui_appearance_tab(ui, ctx),
        }

        // Remove closed detached windows cleanly
        self.live_windows.retain(|w| w.open);

        // Render LLM Session Summary modal if open
        if self.summary_modal.ui(ui.ctx()) {
            self.generate_session_summary();
        }
    }

    fn ui_event_logs_tab(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        self.ui_filter_toolbar(ui);
        self.ensure_filtered();

        if self.filter.show_summary {
            self.ui_summary_strip(ui);
        }

        // Held-for-review FIFO banner
        let held_entries: Vec<&Entry> = self
            .entries
            .iter()
            .filter(|e| e.outcome == EventOutcome::HeldForReview)
            .collect();
        let has_held = !held_entries.is_empty();
        if let Some(action) = self.moderation.ui_held_banner(ui, &held_entries) {
            self.execute_moderation_action(action, ui, ctx);
        }
        if has_held {
            ui.add_space(6.0);
        }

        // Inline moderation bar for selected row
        if let Some(sel_id) = self.moderation.selected_entry_id.clone() {
            if let Some(entry) = self.entries.iter().find(|e| e.id == sel_id).cloned() {
                if let Some(action) = self.moderation.ui_inline_bar(ui, &entry) {
                    self.execute_moderation_action(action, ui, ctx);
                }
                ui.add_space(4.0);
            }
        }

        // Virtualized row viewport
        let composer_reserve = if self.composer.visible { 54.0 } else { 8.0 };
        let list_height = (ui.available_height() - composer_reserve).max(160.0);
        let row_h = row_height_for_density(self.filter.density, self.filter.font_scale);
        let total_rows = self.filtered_indices.len();

        Frame::NONE
            .fill(style_bg_color32(&self.style_editor.style))
            .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
            .corner_radius(CornerRadius::same(7))
            .inner_margin(Margin::symmetric(6, 6))
            .show(ui, |ui| {
                ui.set_min_width(ui.available_width());
                ui.allocate_ui(egui::vec2(ui.available_width(), list_height), |ui| {
                    ui.set_clip_rect(ui.max_rect());
                    if total_rows == 0 {
                        empty_state(
                            ui,
                            "No event log entries match the active filters",
                            "Clear filters, connect a platform, or click Seed Demo to preview.",
                        );
                        return;
                    }

                    let selected_id = self.moderation.selected_entry_id.clone();
                    let style = &self.style_editor.style;
                    let group_consecutive = self.style_editor.group_consecutive;
                    let newest_at_bottom = self.filter.newest_at_bottom;
                    let row_media = LogRowMedia {
                        media: &ctx.media,
                        rt: Some(&ctx.rt),
                        animate_emotes: self.style_editor.animate_emotes,
                    };
                    let mut clicked_id: Option<String> = None;

                    ScrollArea::vertical()
                        .id_salt("tc_logs_virtual_scroll")
                        .auto_shrink([false, false])
                        .stick_to_bottom(self.filter.auto_scroll && newest_at_bottom)
                        .show_rows(ui, row_h, total_rows, |ui, row_range| {
                            let mut prev_user: Option<&str> = None;
                            for visible_idx in row_range {
                                let pos = if newest_at_bottom {
                                    visible_idx
                                } else {
                                    total_rows - 1 - visible_idx
                                };
                                let entry_idx = self.filtered_indices[pos];
                                let entry = &self.entries[entry_idx];
                                let is_selected = selected_id.as_deref() == Some(entry.id.as_str());
                                let grouped = group_consecutive
                                    && prev_user == Some(entry.user_name.as_str())
                                    && !entry.user_name.is_empty();
                                prev_user = Some(entry.user_name.as_str());

                                let resp = render_log_row(
                                    ui,
                                    entry,
                                    visible_idx,
                                    row_h,
                                    self.filter.density,
                                    self.filter.font_scale,
                                    is_selected,
                                    grouped,
                                    style,
                                    &row_media,
                                );
                                if resp.hovered() {
                                    self.moderation.hovered_entry_id = Some(entry.id.clone());
                                }
                                if resp.clicked() {
                                    clicked_id = Some(if is_selected {
                                        String::new()
                                    } else {
                                        entry.id.clone()
                                    });
                                }
                            }
                        });

                    if let Some(cid) = clicked_id {
                        self.moderation.selected_entry_id =
                            if cid.is_empty() { None } else { Some(cid) };
                    }
                });
            });

        // Bottom Send Chat composer
        if self.composer.visible {
            ui.add_space(4.0);
            if let Some(req) = self.composer.ui(ui, "main_logs") {
                self.dispatch_composer_submit(req, ctx);
            }
        }
    }

    fn ui_filter_toolbar(&mut self, ui: &mut Ui) {
        let mut changed = false;

        Frame::NONE
            .fill(COLOR_CARD_SURFACE)
            .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
            .corner_radius(CornerRadius::same(7))
            .inner_margin(Margin::symmetric(10, 7))
            .show(ui, |ui| {
                ui.set_min_width(ui.available_width());

                // Row 1: Search, Session, Kind, Outcome, Reset
                ui.horizontal_wrapped(|ui| {
                    let search_resp = ui.add(
                        TextEdit::singleline(&mut self.filter.search_query)
                            .hint_text(
                                RichText::new("Search text / user / FTS5...")
                                    .color(COLOR_PLACEHOLDER_GRAY),
                            )
                            .desired_width(210.0),
                    );
                    if search_resp.changed() {
                        changed = true;
                    }

                    let session_label = match self.filter.selected_session_id {
                        0 => "All Sessions".to_string(),
                        -1 => "Latest Session".to_string(),
                        sid => format!("Session #{sid}"),
                    };
                    ComboBox::from_id_salt("logs_session_picker")
                        .selected_text(session_label)
                        .width(128.0)
                        .show_ui(ui, |ui| {
                            if ui
                                .selectable_value(
                                    &mut self.filter.selected_session_id,
                                    0,
                                    "All Sessions",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            if ui
                                .selectable_value(
                                    &mut self.filter.selected_session_id,
                                    -1,
                                    "Latest Session",
                                )
                                .changed()
                            {
                                changed = true;
                            }
                            for sess in &self.sessions {
                                let lbl = format!(
                                    "Session #{} ({})",
                                    sess.id,
                                    sess.started_at.format("%m/%d %H:%M")
                                );
                                if ui
                                    .selectable_value(
                                        &mut self.filter.selected_session_id,
                                        sess.id,
                                        lbl,
                                    )
                                    .changed()
                                {
                                    changed = true;
                                }
                            }
                        });

                    ComboBox::from_id_salt("logs_kind_picker")
                        .selected_text(self.filter.kind.label())
                        .width(120.0)
                        .show_ui(ui, |ui| {
                            for &k in LogEventKindFilter::ALL {
                                if ui
                                    .selectable_value(&mut self.filter.kind, k, k.label())
                                    .changed()
                                {
                                    changed = true;
                                }
                            }
                        });

                    ComboBox::from_id_salt("logs_outcome_picker")
                        .selected_text(self.filter.outcome.label())
                        .width(136.0)
                        .show_ui(ui, |ui| {
                            for &o in LogOutcomeFilter::ALL {
                                if ui
                                    .selectable_value(&mut self.filter.outcome, o, o.label())
                                    .changed()
                                {
                                    changed = true;
                                }
                            }
                        });

                    if ui.small_button("Refresh").clicked() {
                        self.refresh_from_store(DEFAULT_STORE_QUERY_LIMIT);
                        if let Some(mgr) = self.session.event_logger() {
                            for win in &mut self.live_windows {
                                win.refresh_from_store(
                                    &mgr,
                                    self.latest_session_id,
                                    DEFAULT_STORE_QUERY_LIMIT,
                                );
                            }
                        }
                    }
                    if ui.small_button("Reset").clicked() {
                        self.filter.reset_filters();
                        changed = true;
                    }
                    if ui.small_button("Clear").clicked() {
                        self.clear_entries();
                    }
                });

                ui.add_space(3.0);

                // Row 2: Platform checkboxes + Density / Font Scale / Auto-scroll / Composer toggles
                ui.horizontal_wrapped(|ui| {
                    if ui
                        .checkbox(&mut self.filter.platforms.twitch, "Twitch")
                        .changed()
                    {
                        changed = true;
                    }
                    if ui
                        .checkbox(&mut self.filter.platforms.youtube, "YouTube")
                        .changed()
                    {
                        changed = true;
                    }
                    if ui
                        .checkbox(&mut self.filter.platforms.kick, "Kick")
                        .changed()
                    {
                        changed = true;
                    }
                    if ui
                        .checkbox(&mut self.filter.platforms.tiktok, "TikTok")
                        .changed()
                    {
                        changed = true;
                    }
                    if ui.checkbox(&mut self.filter.platforms.stt, "STT").changed() {
                        self.filter.show_stt = self.filter.platforms.stt;
                        changed = true;
                    }

                    ui.separator();

                    if ui
                        .checkbox(&mut self.filter.hide_bots, "Hide Bots")
                        .changed()
                    {
                        changed = true;
                    }
                    ui.checkbox(&mut self.filter.auto_scroll, "Auto-scroll");
                    ui.checkbox(&mut self.composer.visible, "Chat Bar");

                    ui.separator();

                    if ui
                        .small_button(format!("Density: {}", self.filter.density.label()))
                        .clicked()
                    {
                        self.filter.density = self.filter.density.next();
                    }

                    if ui.small_button("A-").clicked() {
                        self.filter.font_scale = (self.filter.font_scale - 0.1).clamp(0.6, 2.5);
                    }
                    ui.label(
                        RichText::new(format!("{:.0}%", self.filter.font_scale * 100.0))
                            .size(11.5)
                            .color(COLOR_SKY_SOFT),
                    );
                    if ui.small_button("A+").clicked() {
                        self.filter.font_scale = (self.filter.font_scale + 0.1).clamp(0.6, 2.5);
                    }
                });
            });

        if changed {
            self.filter_dirty = true;
            if !self.demo_seeded && self.session.event_logger().is_some() {
                self.refresh_from_store(DEFAULT_STORE_QUERY_LIMIT);
            }
        }
        ui.add_space(4.0);
    }

    fn ui_summary_strip(&self, ui: &mut Ui) {
        let s = &self.stats_cache;
        ui.horizontal_wrapped(|ui| {
            badge_pill_small(ui, &format!("{} shown", s.total), BadgeTone::Sky);
            badge_pill_small(ui, &format!("{} spoken", s.spoken), BadgeTone::Emerald);
            if s.skipped > 0 {
                badge_pill_small(ui, &format!("{} skipped", s.skipped), BadgeTone::Slate);
            }
            if s.blocked > 0 {
                badge_pill_small(ui, &format!("{} blocked", s.blocked), BadgeTone::Rose);
            }
            if s.held > 0 {
                badge_pill_small(ui, &format!("{} held", s.held), BadgeTone::Amber);
            }
            if s.errors > 0 {
                badge_pill_small(ui, &format!("{} errors", s.errors), BadgeTone::Rose);
            }
            if s.stt > 0 {
                badge_pill_small(ui, &format!("{} stt", s.stt), BadgeTone::Purple);
            }
            if s.summary.total_subs > 0 {
                badge_pill_small(
                    ui,
                    &format!("{} subs", s.summary.total_subs),
                    BadgeTone::Purple,
                );
            }
            if s.summary.total_bits > 0.0 {
                badge_pill_small(
                    ui,
                    &format!("{:.0} bits", s.summary.total_bits),
                    BadgeTone::Amber,
                );
            }
            let count_label = if self.store_total_count > self.entries.len() {
                format!(
                    "({} loaded / {} in DB)",
                    self.entries.len(),
                    self.store_total_count
                )
            } else {
                format!("({} buffered)", self.entries.len())
            };
            ui.label(
                RichText::new(count_label)
                    .size(11.0)
                    .color(COLOR_DISABLED_SLATE),
            );
        });
        ui.add_space(3.0);
    }

    fn ui_live_logs_tab(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        if let Some(action) =
            render_live_log_presets_tab(ui, &self.presets, &mut self.preset_editor)
        {
            match action {
                PresetTabAction::OpenWindow(preset) => {
                    let name = preset.name.clone();
                    self.open_live_window(preset);
                    ctx.toast_info(format!("Opened Live Log window: {name}"));
                }
                PresetTabAction::SavePreset(preset) => {
                    let id = preset.id.clone();
                    let name = preset.name.clone();
                    if let Some(existing) = self.presets.iter_mut().find(|p| p.id == id) {
                        *existing = preset.clone();
                    } else {
                        self.presets.push(preset.clone());
                    }
                    let presets_clone = self.presets.clone();
                    let _ = self.session.update_config(move |c: &mut Config| {
                        c.logging.live_logs = presets_clone;
                    });
                    let default_scroll_dir =
                        self.session.config().logging.chat_scroll_direction.clone();
                    if let Some(win) = self.live_windows.iter_mut().find(|w| w.preset.id == id) {
                        win.apply_preset_with_scroll_default(preset, &default_scroll_dir);
                        if let Some(mgr) = self.session.event_logger() {
                            win.refresh_from_store(
                                &mgr,
                                self.latest_session_id,
                                DEFAULT_STORE_QUERY_LIMIT,
                            );
                        }
                    }
                    ctx.toast_success(format!("Saved Live Log preset: {name}"));
                }
                PresetTabAction::DeletePreset(id) => {
                    self.presets.retain(|p| p.id != id);
                    self.live_windows.retain(|w| w.preset.id != id);
                    let presets_clone = self.presets.clone();
                    let _ = self.session.update_config(move |c: &mut Config| {
                        c.logging.live_logs = presets_clone;
                    });
                    ctx.toast_info("Removed Live Log preset.");
                }
            }
        }
    }

    fn ui_appearance_tab(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let cfg = self.session.config();
        let overlay_seed =
            parse_chat_tts_overlay_style(&cfg.websocket.overlay_style_json).effective_chat_style();
        if self
            .style_editor
            .ui_with_overlay_seed(ui, Some(&overlay_seed))
        {
            let synced = self.style_editor.synced_with_overlay;
            let animate = self.style_editor.animate_emotes;
            let group = self.style_editor.group_consecutive;
            let json = self.style_editor.style.marshal_json_string();
            let style_copy = self.style_editor.style.clone();
            let _ = self.session.update_config(move |c: &mut Config| {
                c.logging.set_use_chat_overlay_style(synced);
                c.logging.animate_emotes = animate;
                c.logging.group_consecutive_messages = group;
                if !synced {
                    c.logging.log_style_json = json;
                }
            });
            for win in &mut self.live_windows {
                win.style = style_copy.clone();
                win.animate_emotes = animate;
            }
            ctx.emit(UiEvent::ConfigChanged);
            ctx.set_status(if synced {
                "Desktop logs synced to Live Chat Overlay style."
            } else {
                "Updated desktop log appearance settings."
            });
        }
    }

    fn dispatch_composer_submit(&mut self, req: ComposerSubmitRequest, ctx: &mut UiContext) {
        let target_label = req.target.label().to_string();
        let text = req.text.clone();
        self.last_status = format!("Sending message to {target_label}...");
        ChatComposerState::dispatch_to_session(
            Arc::clone(&self.session),
            &ctx.rt,
            req,
            move |res| {
                if let Err(err) = res {
                    tracing::warn!("Send chat failed ({target_label}): {err}");
                }
            },
        );
        ctx.set_status(format!("Queued outbound chat message: {text}"));
    }

    fn execute_moderation_action(
        &mut self,
        action: ModerationAction,
        ui: &mut Ui,
        ctx: &mut UiContext,
    ) {
        match action {
            ModerationAction::CopyText { text, .. } => {
                ui.ctx().copy_text(text.clone());
                self.last_copied_text = Some(text);
                self.last_status = "Copied message text to clipboard.".to_string();
                ctx.toast_success("Copied message text.");
            }
            ModerationAction::ReplyTo { entry_id } => {
                if let Some(e) = self.entries.iter().find(|e| e.id == entry_id) {
                    let user = if !e.display_name.is_empty() {
                        e.display_name.clone()
                    } else {
                        e.user_name.clone()
                    };
                    self.composer
                        .set_reply_to(e.id.clone(), e.platform.clone(), user, &e.raw_text);
                    self.last_status = format!("Replying to @{}", e.user_name);
                }
            }
            ModerationAction::ToggleLocalMute { entry_id } => {
                if let Some(e) = self.entries.iter().find(|e| e.id == entry_id).cloned() {
                    let muted = self.moderation.toggle_user_mute(&e.platform, &e.user_name);
                    let _ = self.session.toggle_local_mute_user_tts(
                        &e.platform,
                        &e.user_id,
                        &e.user_name,
                    );
                    self.last_status = if muted {
                        format!("Muted @{} locally in TTS.", e.user_name)
                    } else {
                        format!("Unmuted @{} locally in TTS.", e.user_name)
                    };
                }
            }
            ModerationAction::ReplayTts { entry_id } => {
                if let Some(e) = self.entries.iter().find(|e| e.id == entry_id).cloned() {
                    let session = Arc::clone(&self.session);
                    let mut ev = chat_event_from_entry(&e);
                    ctx.spawn(async move {
                        let _ = session.dispatch_event(&mut ev);
                    });
                    self.last_status = format!("Replaying TTS for @{}", e.user_name);
                    ctx.toast_info(format!("Replayed message from @{}", e.user_name));
                }
            }
            ModerationAction::Delete { entry_id } => {
                if let Some(e) = self.entries.iter_mut().find(|e| e.id == entry_id) {
                    let cloned = e.clone();
                    e.outcome = EventOutcome::DroppedModeration;
                    e.outcome_detail = "Deleted by moderator".to_string();
                    e.spoken = false;
                    self.filter_dirty = true;
                    let session = Arc::clone(&self.session);
                    ctx.spawn(async move {
                        let _ = session.moderate_delete_message(&cloned).await;
                    });
                    self.last_status = format!("Deleted message {}", entry_id);
                }
            }
            ModerationAction::Timeout {
                entry_id,
                duration_sec,
            } => {
                if let Some(e) = self.entries.iter_mut().find(|e| e.id == entry_id) {
                    let user_name = e.user_name.clone();
                    let cloned = e.clone();
                    e.outcome = EventOutcome::DroppedModeration;
                    e.outcome_detail = format!("Timed out ({duration_sec}s)");
                    e.spoken = false;
                    self.filter_dirty = true;
                    let session = Arc::clone(&self.session);
                    ctx.spawn(async move {
                        let _ = session
                            .moderate_timeout_user(&cloned, duration_sec, "")
                            .await;
                    });
                    self.last_status = format!("Timed out @{user_name} for {duration_sec}s");
                }
            }
            ModerationAction::Ban { entry_id } => {
                if let Some(e) = self.entries.iter_mut().find(|e| e.id == entry_id) {
                    let user_name = e.user_name.clone();
                    let cloned = e.clone();
                    e.outcome = EventOutcome::DroppedModeration;
                    e.outcome_detail = "Permanently banned by moderator".to_string();
                    e.spoken = false;
                    self.filter_dirty = true;
                    let session = Arc::clone(&self.session);
                    ctx.spawn(async move {
                        let _ = session.moderate_ban_user(&cloned, "").await;
                    });
                    self.last_status = format!("Banned @{user_name}");
                }
            }
            ModerationAction::ApproveHeld { entry_id } => {
                let raw_id = entry_id
                    .strip_prefix("held-")
                    .unwrap_or(&entry_id)
                    .to_string();
                if let Some(e) = self.entries.iter_mut().find(|e| e.id == entry_id) {
                    e.outcome = EventOutcome::Queued;
                    e.outcome_detail = "AutoMod Approved".to_string();
                    e.passed_filters = true;
                    self.filter_dirty = true;
                }
                let session = Arc::clone(&self.session);
                ctx.spawn(async move {
                    let _ = session.resolve_held_message(&raw_id, "ALLOW").await;
                });
                self.last_status = format!("Approved held message {entry_id}");
            }
            ModerationAction::DenyHeld { entry_id } => {
                let raw_id = entry_id
                    .strip_prefix("held-")
                    .unwrap_or(&entry_id)
                    .to_string();
                if let Some(e) = self.entries.iter_mut().find(|e| e.id == entry_id) {
                    e.outcome = EventOutcome::DroppedModeration;
                    e.outcome_detail = "AutoMod Denied".to_string();
                    self.filter_dirty = true;
                }
                let session = Arc::clone(&self.session);
                ctx.spawn(async move {
                    let _ = session.resolve_held_message(&raw_id, "DENY").await;
                });
                self.last_status = format!("Denied held message {entry_id}");
            }
        }
    }

    fn sync_held_messages_from_session(&mut self) {
        let held = self.session.held_messages();
        let mut added = false;
        for h in held {
            let id = format!("held-{}", h.message_id);
            if self.entries.iter().any(|e| e.id == id) {
                continue;
            }
            self.entries.push(Entry {
                id,
                session_id: self.session.active_session_id(),
                created_at: Some(h.held_at),
                platform: "twitch".to_string(),
                channel: h.channel,
                kind: "message".to_string(),
                user_id: h.user_id,
                user_name: h.user_login,
                display_name: h.user_name,
                raw_text: h.text,
                outcome: EventOutcome::HeldForReview,
                outcome_detail: h.reason,
                ..Default::default()
            });
            added = true;
        }
        if added {
            self.filter_dirty = true;
        }
    }

    fn ensure_filtered(&mut self) {
        if !self.filter_dirty {
            return;
        }
        self.filtered_indices.clear();
        for (i, entry) in self.entries.iter().enumerate() {
            if entry_matches_view_filter(entry, &self.filter, self.latest_session_id) {
                self.filtered_indices.push(i);
            }
        }
        self.stats_cache =
            LogStatsSnapshot::from_entries(self.filtered_indices.iter().map(|&i| &self.entries[i]));
        self.filter_dirty = false;
    }
}

fn entry_from_chat_event(event: &ChatEvent, outcome_raw: &str, session_id: i64) -> Entry {
    let outcome = if outcome_raw.trim().is_empty() {
        EventOutcome::Queued
    } else {
        EventOutcome::from_str_lossy(outcome_raw)
    };
    let spoken = outcome == EventOutcome::Spoken;
    let passed_filters = matches!(
        outcome,
        EventOutcome::Queued | EventOutcome::Spoken | EventOutcome::Skipped
    );
    Entry {
        id: if event.id.is_empty() {
            format!("ev-{}", uuid::Uuid::new_v4())
        } else {
            event.id.clone()
        },
        session_id,
        created_at: Some(event.timestamp),
        platform: event.platform.clone(),
        channel: event.channel.clone(),
        kind: event.kind.as_str().to_string(),
        is_paid_or_event: event.is_paid_or_event(),
        is_action: event.is_action,
        user_id: event.user_id.clone(),
        user_name: event.user_name.clone(),
        display_name: event.display_name.clone(),
        avatar_url: event.avatar_url.clone(),
        user_color: event.user_color.clone(),
        roles: event.roles.clone(),
        raw_text: event.text.clone(),
        emotes: event.emote_spans.clone(),
        translated_text: event.translated_text.clone(),
        source_lang: event.source_lang.clone(),
        amount: event.amount,
        unit_amount: event.unit_amount,
        currency: event.currency.clone(),
        item_name: event.item_name.clone(),
        sub_tier: event.sub_tier.clone(),
        recipient: event.recipient.clone(),
        reward_id: event.reward_id.clone(),
        reward_title: event.reward_title.clone(),
        months: event.months,
        count: event.count,
        passed_filters,
        spoken,
        outcome,
        ..Default::default()
    }
}

fn chat_event_from_entry(entry: &Entry) -> ChatEvent {
    let kind = entry.kind.parse().unwrap_or(tc_chat::EventKind::Message);
    ChatEvent {
        id: format!("replay-{}", entry.id),
        platform: entry.platform.clone(),
        channel: entry.channel.clone(),
        kind,
        timestamp: Utc::now(),
        user_id: entry.user_id.clone(),
        user_name: entry.user_name.clone(),
        display_name: entry.display_name.clone(),
        avatar_url: entry.avatar_url.clone(),
        user_color: entry.user_color.clone(),
        roles: entry.roles.clone(),
        is_action: entry.is_action,
        text: if !entry.raw_text.is_empty() {
            entry.raw_text.clone()
        } else {
            entry.spoken_text.clone()
        },
        emote_spans: entry.emotes.clone(),
        translated_text: entry.translated_text.clone(),
        source_lang: entry.source_lang.clone(),
        amount: entry.amount,
        unit_amount: entry.unit_amount,
        currency: entry.currency.clone(),
        item_name: entry.item_name.clone(),
        sub_tier: entry.sub_tier.clone(),
        recipient: entry.recipient.clone(),
        months: entry.months,
        count: entry.count,
        reward_id: entry.reward_id.clone(),
        reward_title: entry.reward_title.clone(),
        ..Default::default()
    }
}
