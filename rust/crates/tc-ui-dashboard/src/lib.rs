#![forbid(unsafe_code)]
//! TownCrier Dashboard tab (`tc-ui-dashboard`).
//!
//! Provides live session controls, Currently Speaking status hero, Queue & Playback controls,
//! Quick Speak composer (with speed & semitone pitch), Quick-Assign Viewer Voice & Pitch card,
//! clickable Platform Status badges, live Microphone VU meter, STT/OBS/Remote health pills,
//! Held AutoMod Messages quick Approve/Deny strip, and bounded Recent Chat Activity feed.

pub mod cards;
pub mod types;

use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;

use chrono::Utc;
use egui::{ScrollArea, Ui};
use tc_app::Session;
use tc_chat::{Event as ChatEvent, EventKind};
use tc_config::{
    clamp_pitch_semitones, lookup_viewer_with_key, normalize_tts_output_mode, viewer_key,
    ViewerAccount, ViewerConfig, TTS_MODE_ALWAYS_ON,
};
use tc_queue::Item as QueueItem;
use tc_tts::DEFAULT_VOICE_ID;
use tc_ui_kit::{UiContext, UiEvent};

pub use types::{
    format_pitch_label, format_speaking_text_for_item, format_tts_mode_status_summary,
    format_tts_output_mode_label, parse_tts_output_mode_label, tts_mode_status_tone, ActivityEntry,
    HeldMessageView, MicStatusState, ObsStatusState, PlatformHealth, QuickAssignState,
    QuickSpeakState, RemoteStatusState, SttStatusState, MAX_ACTIVITIES, TTS_OUTPUT_MODE_OPTIONS,
};

static QUICK_SPEAK_SEQ: AtomicU64 = AtomicU64::new(1);

/// Stateful Dashboard tab view rendered inside TownCrier's main window shell.
pub struct DashboardView {
    pub session: Arc<Session>,
    pub activities: Vec<ActivityEntry>,
    pub rendered_activity_count: usize,
    pub render_dirty: bool,
    pub tab_active: bool,
    pub tts_enabled: bool,
    pub tts_mode: String,
    pub tts_speaking_active: bool,
    pub user_idle: bool,
    pub paused: bool,
    pub panicked: bool,
    pub queue_depth: usize,
    pub volume: f32,
    pub quick_speak: QuickSpeakState,
    pub quick_assign: QuickAssignState,
    pub platforms: Vec<PlatformHealth>,
    pub mic_status: MicStatusState,
    pub stt_status: SttStatusState,
    pub obs_status: ObsStatusState,
    pub remote_status: RemoteStatusState,
    pub held_dirty: bool,
    pub(crate) demo_held: Vec<HeldMessageView>,
}

impl DashboardView {
    /// Creates a new `DashboardView` bound to `session`, initialized from its current config.
    pub fn new(session: Arc<Session>) -> Self {
        let q = session.queue();
        let mut view = Self {
            activities: Vec::new(),
            rendered_activity_count: 0,
            render_dirty: false,
            tab_active: true,
            tts_enabled: true,
            tts_mode: TTS_MODE_ALWAYS_ON.to_string(),
            tts_speaking_active: true,
            user_idle: false,
            paused: q.is_paused(),
            panicked: q.is_panicked(),
            queue_depth: q.depth(),
            volume: 1.0,
            quick_speak: QuickSpeakState::default(),
            quick_assign: QuickAssignState::default(),
            platforms: vec![
                PlatformHealth::new("twitch"),
                PlatformHealth::new("youtube"),
                PlatformHealth::new("kick"),
                PlatformHealth::new("tiktok"),
            ],
            mic_status: MicStatusState::default(),
            stt_status: SttStatusState::default(),
            obs_status: ObsStatusState::default(),
            remote_status: RemoteStatusState::default(),
            held_dirty: false,
            demo_held: Vec::new(),
            session,
        };
        view.sync_from_config();
        view
    }

    /// Synchronizes local UI state mirrors from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.tts_enabled = cfg.tts.enabled;
        self.tts_mode = normalize_tts_output_mode(&cfg.tts.output_mode).to_string();
        self.tts_speaking_active = self.session.is_tts_speaking_active();
        self.user_idle = self.session.is_user_idle();
        self.volume = cfg.audio.volume;
        self.mic_status.threshold_db = cfg.audio.mic_threshold_db;
        self.mic_status.gate_mode = cfg.audio.mic_gate_mode.clone();

        let default_voice = cfg.global_chat_rules.default_voice.trim();
        if (self.quick_speak.voice_id.trim().is_empty()
            || self.quick_speak.voice_id == DEFAULT_VOICE_ID)
            && !default_voice.is_empty()
        {
            self.quick_speak.voice_id = default_voice.to_string();
        }
        if cfg.global_chat_rules.default_speed > 0.0 {
            self.quick_speak.speed = cfg.global_chat_rules.default_speed.clamp(0.5, 2.0);
        }
        self.quick_speak.pitch = clamp_pitch_semitones(cfg.global_chat_rules.default_pitch);

        if (self.quick_assign.voice_id.trim().is_empty()
            || self.quick_assign.voice_id == DEFAULT_VOICE_ID)
            && !default_voice.is_empty()
        {
            self.quick_assign.voice_id = default_voice.to_string();
        }

        let q = self.session.queue();
        self.paused = q.is_paused();
        self.panicked = q.is_panicked() || self.session.is_panicked();
        self.queue_depth = q.depth();
    }

    /// Renders the complete Dashboard tab inside `ui`.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        // Refresh live queue snapshot every frame without overwriting pushed UI events.
        let q = self.session.queue();
        self.paused = q.is_paused();
        self.panicked = q.is_panicked() || self.session.is_panicked();
        self.queue_depth = q.depth();

        if self.tab_active && self.render_dirty {
            self.rendered_activity_count = self.activities.len();
            self.render_dirty = false;
        }

        ScrollArea::vertical()
            .id_salt("dashboard_root_scroll")
            .auto_shrink([false, false])
            .show(ui, |ui| {
                // Platform Status + Mic VU + Subsystem health strip
                cards::render_platform_and_health_strip(self, ui, ctx);
                ui.add_space(6.0);

                // Held AutoMod Messages quick Approve/Deny strip (only shown when non-empty)
                if !self.held_messages_for_display().is_empty() {
                    cards::render_held_messages_strip(self, ui, ctx);
                    ui.add_space(8.0);
                }

                // Balanced 2-column mission-control grid eliminating the top-left dead void:
                // Left column: Currently Speaking + Live Activity Feed (always scannable live)
                // Right column: Queue & Playback Controls + Quick Speak
                ui.columns(2, |cols| {
                    if self.tts_enabled {
                        cards::render_speaking_card(self, &mut cols[0]);
                        cols[0].add_space(8.0);
                    }
                    cards::render_activity_card(self, &mut cols[0], ctx);

                    cards::render_controls_card(self, &mut cols[1], ctx);
                    cols[1].add_space(8.0);
                    cards::render_quick_speak_card(self, &mut cols[1], ctx);
                });
                ui.add_space(8.0);

                // Quick-Assign Viewer Voice & Pitch card below the live row
                cards::render_quick_assign_card(self, ui, ctx);
                ui.add_space(12.0);
            });
    }

    /// Processes reactive `UiEvent` messages pushed from `UiBus`.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::EventDispatched { event: ev, outcome } => {
                self.push_chat_event(ev, outcome);
            }
            UiEvent::PlatformStatus {
                platform,
                status,
                detail,
            } => {
                let norm = platform.trim().to_ascii_lowercase();
                if let Some(slot) = self.platforms.iter_mut().find(|p| p.platform == norm) {
                    slot.status = status.clone();
                    slot.detail = detail.clone();
                } else {
                    self.platforms.push(PlatformHealth {
                        platform: norm,
                        status: status.clone(),
                        detail: detail.clone(),
                    });
                }
            }
            UiEvent::MicLevel { db, speaking } => {
                self.mic_status.db = (*db).clamp(-60.0, 0.0);
                self.mic_status.speaking = *speaking;
            }
            UiEvent::MicMuteStateChanged => {
                self.mic_status.muted = self.session.mic_monitor().is_muted();
            }
            UiEvent::TtsModeState {
                mode,
                speaking_active,
                user_idle,
            } => {
                self.sync_tts_mode_state(mode, *speaking_active, *user_idle);
            }
            UiEvent::VolumeChanged(v) => {
                self.volume = v.clamp(0.0, 1.0);
            }
            UiEvent::SttStatus {
                speaking,
                transcribing,
                err,
            } => {
                self.stt_status.speaking = *speaking;
                self.stt_status.transcribing = *transcribing;
                self.stt_status.err = err.clone();
            }
            UiEvent::ObsStatus(st) => {
                self.obs_status.state = format!("{:?}", st.state);
                self.obs_status.address = st.address.clone();
                self.obs_status.version = st.obs_version.clone();
                self.obs_status.last_error = st.last_error.clone();
            }
            UiEvent::RemoteStatus {
                connected,
                info,
                err,
            } => {
                self.remote_status.connected = *connected;
                self.remote_status.state = info.state.clone();
                self.remote_status.provider = info.provider.clone();
                self.remote_status.version = info.version.clone();
                self.remote_status.err = err.clone();
            }
            UiEvent::HeldChanged => {
                self.held_dirty = true;
            }
            UiEvent::ConfigChanged => {
                self.sync_from_config();
            }
            _ => {}
        }
    }

    /// Seeds realistic sample data for isolated visual previews, docshots, or `--demo` mode.
    pub fn seed_demo_data(&mut self) {
        self.platforms = vec![
            PlatformHealth {
                platform: "twitch".into(),
                status: "connected".into(),
                detail: "#mrpoundsign".into(),
            },
            PlatformHealth {
                platform: "youtube".into(),
                status: "connected".into(),
                detail: "Live Stream".into(),
            },
            PlatformHealth {
                platform: "kick".into(),
                status: "connecting".into(),
                detail: "Joining channel...".into(),
            },
            PlatformHealth {
                platform: "tiktok".into(),
                status: "disconnected".into(),
                detail: "Offline".into(),
            },
        ];

        self.mic_status.db = -24.5;
        self.mic_status.threshold_db = -35.0;
        self.mic_status.speaking = true;

        self.obs_status = ObsStatusState {
            state: "Connected".into(),
            address: "ws://127.0.0.1:4455".into(),
            version: "31.0.2".into(),
            last_error: String::new(),
        };
        self.remote_status = RemoteStatusState {
            connected: true,
            state: "ready".into(),
            provider: "CUDA".into(),
            version: "1.4.0".into(),
            err: String::new(),
        };
        self.stt_status = SttStatusState {
            speaking: false,
            transcribing: false,
            err: String::new(),
        };

        self.activities.clear();
        let now = Utc::now();
        struct DemoSample {
            id: &'static str,
            plat: &'static str,
            user: &'static str,
            color: &'static str,
            avatar: &'static str,
            roles: &'static [&'static str],
            text: &'static str,
            voice: &'static str,
            outcome: &'static str,
            kind: &'static str,
            translated: &'static str,
            lang: &'static str,
        }
        let samples: &[DemoSample] = &[
            DemoSample {
                id: "demo-1",
                plat: "twitch",
                user: "AliceDev",
                color: "#A78BFA",
                avatar: "https://demo.local/avatars/alice.svg",
                roles: &["moderator", "subscriber"],
                text: "Hey everyone! Audio sounds super crisp today. PogChamp",
                voice: "af_bella",
                outcome: "spoken",
                kind: "chat",
                translated: "",
                lang: "",
            },
            DemoSample {
                id: "demo-2",
                plat: "youtube",
                user: "Kenji",
                color: "#38BDF8",
                avatar: "https://demo.local/avatars/kenji.svg",
                roles: &["subscriber"],
                text: "こんにちは！今日も楽しみにしています",
                voice: "jf_alpha",
                outcome: "queued",
                kind: "chat",
                translated: "Hello! Looking forward to today too",
                lang: "ja",
            },
            DemoSample {
                id: "demo-3",
                plat: "kick",
                user: "PixelPilot",
                color: "#34D399",
                avatar: "https://demo.local/avatars/pixel.svg",
                roles: &["vip"],
                text: "Just subscribed for 6 months! Hype!",
                voice: "am_adam",
                outcome: "spoken",
                kind: "sub",
                translated: "",
                lang: "",
            },
            DemoSample {
                id: "demo-4",
                plat: "tiktok",
                user: "NovaStreams",
                color: "#FB7185",
                avatar: "https://demo.local/avatars/nova.svg",
                roles: &["follower"],
                text: "Just dropped by from the clip!",
                voice: "af_sarah",
                outcome: "spoken",
                kind: "follow",
                translated: "",
                lang: "",
            },
        ];
        for s in samples {
            let emotes = if s.text.contains("PogChamp") {
                let start = s.text.find("PogChamp").unwrap();
                let start_rune = s.text[..start].chars().count();
                vec![tc_chat::EmoteSpan {
                    start: start_rune,
                    end: start_rune + "PogChamp".chars().count(),
                    id: "demo-pog".into(),
                    name: "PogChamp".into(),
                    url: "https://demo.local/emotes/pog.svg".into(),
                    ..Default::default()
                }]
            } else {
                Vec::new()
            };
            self.add_activity(ActivityEntry {
                id: s.id.into(),
                timestamp: now,
                platform: s.plat.into(),
                user_name: s.user.to_ascii_lowercase(),
                display_name: s.user.into(),
                user_id: s.id.into(),
                avatar_url: s.avatar.into(),
                user_color: s.color.into(),
                roles: s.roles.iter().map(|r| (*r).to_string()).collect(),
                is_action: false,
                text: s.text.into(),
                emotes,
                translated_text: s.translated.into(),
                source_lang: s.lang.into(),
                voice: s.voice.into(),
                kind: s.kind.into(),
                outcome: s.outcome.into(),
            });
        }

        self.demo_held = vec![HeldMessageView {
            message_id: "demo-held-1".into(),
            channel: "mrpoundsign".into(),
            user_display: "NewViewer42".into(),
            text: "Check out this cool link for the overlay setup!".into(),
            reason: "automod:links".into(),
            is_demo: true,
        }];

        self.quick_speak.text = "Welcome to the stream! Thanks for hanging out.".into();
        self.quick_speak.pitch = 1.5;
        self.quick_assign.platform = "twitch".into();
        self.quick_assign.username = "AliceDev".into();
        self.quick_assign.pitch = -2.0;
        self.render_dirty = false;
        self.rendered_activity_count = self.activities.len();
    }

    /// Returns whether the embedded SQLite event logger is currently active.
    pub fn is_event_logging_active(&self) -> bool {
        self.session
            .event_logger()
            .map(|m| m.is_enabled())
            .unwrap_or(false)
    }

    /// Appends an [`ActivityEntry`] into the bounded ring buffer (`MAX_ACTIVITIES = 50`).
    /// When `is_event_logging_active()` is true, duplicate IDs already present are skipped.
    /// While `tab_active` is false, rendering is deferred (`render_dirty = true`).
    pub fn add_activity(&mut self, entry: ActivityEntry) {
        if self.is_event_logging_active()
            && !entry.id.is_empty()
            && self.activities.iter().any(|e| e.id == entry.id)
        {
            return;
        }
        if self.activities.len() >= MAX_ACTIVITIES {
            self.activities.remove(0);
        }
        self.activities.push(entry);
        if self.tab_active {
            self.rendered_activity_count = self.activities.len();
            self.render_dirty = false;
        } else {
            self.render_dirty = true;
        }
    }

    /// Converts a dispatched [`ChatEvent`] into an [`ActivityEntry`] and appends it.
    pub fn push_chat_event(&mut self, ev: &ChatEvent, outcome: &str) {
        let entry = ActivityEntry {
            id: ev.id.clone(),
            timestamp: ev.timestamp,
            platform: ev.platform.clone(),
            user_name: ev.user_name.clone(),
            display_name: ev.display_name.clone(),
            user_id: ev.user_id.clone(),
            avatar_url: ev.avatar_url.clone(),
            user_color: ev.user_color.clone(),
            roles: ev.roles.clone(),
            is_action: ev.is_action,
            text: ev.text.clone(),
            emotes: ev.emote_spans.clone(),
            translated_text: ev.translated_text.clone(),
            source_lang: ev.source_lang.clone(),
            voice: ev.voice_override.clone(),
            kind: ev.kind.as_str().to_string(),
            outcome: outcome.to_string(),
        };
        self.add_activity(entry);
    }

    /// Clears the in-memory activity feed.
    pub fn clear_activities(&mut self) {
        self.activities.clear();
        self.rendered_activity_count = 0;
        self.render_dirty = false;
    }

    /// Notifies `DashboardView` whether its tab is currently visible.
    /// While inactive, activity feed render updates are deferred until re-activation.
    pub fn set_tab_active(&mut self, active: bool) {
        let was_active = self.tab_active;
        self.tab_active = active;
        if active && !was_active && self.render_dirty {
            self.rendered_activity_count = self.activities.len();
            self.render_dirty = false;
        }
    }

    /// Updates local state mirrors when TTS is enabled or disabled.
    pub fn sync_tts_state(&mut self, enabled: bool) {
        self.tts_enabled = enabled;
        self.queue_depth = self.session.queue().depth();
    }

    /// Updates the Dashboard's TTS Output Mode selector and live AFK/At-Computer indicator.
    pub fn sync_tts_mode_state(&mut self, mode: &str, speaking_active: bool, user_idle: bool) {
        self.tts_mode = normalize_tts_output_mode(mode).to_string();
        self.tts_speaking_active = speaking_active;
        self.user_idle = user_idle;
    }

    /// Updates paused/panicked state mirrors from queue callbacks or UI actions.
    pub fn sync_queue_state(&mut self, paused: bool, panicked: bool) {
        self.paused = paused;
        self.panicked = panicked;
        self.queue_depth = self.session.queue().depth();
    }

    /// Sets and persists the TTS output mode through `Session`.
    pub fn set_tts_output_mode(&mut self, mode: &str) {
        let norm = normalize_tts_output_mode(mode);
        let _ = self.session.set_tts_output_mode(norm);
        self.tts_mode = norm.to_string();
        self.tts_speaking_active = self.session.is_tts_speaking_active();
        self.user_idle = self.session.is_user_idle();
    }

    /// Cycles the TTS output mode (`always_on` -> `auto_idle` -> `always_off` -> `always_on`).
    pub fn cycle_tts_output_mode(&mut self) -> &'static str {
        let next = self.session.cycle_tts_output_mode();
        self.tts_mode = next.to_string();
        self.tts_speaking_active = self.session.is_tts_speaking_active();
        self.user_idle = self.session.is_user_idle();
        next
    }

    /// Clamps and updates the Quick Speak pitch offset in semitones `[-12.0, +12.0]`.
    pub fn set_quick_speak_pitch(&mut self, pitch_semitones: f32) {
        self.quick_speak.pitch = clamp_pitch_semitones(pitch_semitones);
    }

    /// Clamps and updates the Quick-Assign viewer pitch offset in semitones `[-12.0, +12.0]`.
    pub fn set_quick_assign_pitch(&mut self, pitch_semitones: f32) {
        self.quick_assign.pitch = clamp_pitch_semitones(pitch_semitones);
    }

    /// Submits the current Quick Speak message directly into `session.queue()`.
    pub fn quick_speak_submit(&mut self) -> Result<String, String> {
        let text = self.quick_speak.text.trim().to_string();
        if text.is_empty() {
            return Err("Quick Speak message cannot be empty".to_string());
        }
        if !self.session.config().tts.enabled {
            return Err("TTS is disabled".to_string());
        }
        let voice_id = if self.quick_speak.voice_id.trim().is_empty() {
            let def = self.session.config().global_chat_rules.default_voice;
            if def.trim().is_empty() {
                DEFAULT_VOICE_ID.to_string()
            } else {
                def
            }
        } else {
            self.quick_speak.voice_id.trim().to_string()
        };
        let speed = self.quick_speak.speed.clamp(0.5, 2.0);
        let pitch = clamp_pitch_semitones(self.quick_speak.pitch);
        self.quick_speak.speed = speed;
        self.quick_speak.pitch = pitch;

        let seq = QUICK_SPEAK_SEQ.fetch_add(1, Ordering::Relaxed);
        let now = Utc::now();
        let id = format!("dash-qs-{}-{seq}", now.timestamp_millis());
        let ev = ChatEvent {
            id: id.clone(),
            platform: "dashboard".to_string(),
            kind: EventKind::Message,
            timestamp: now,
            user_name: "QuickSpeak".to_string(),
            display_name: "Quick Speak".to_string(),
            text: text.clone(),
            voice_override: voice_id.clone(),
            ..Default::default()
        };

        self.session
            .queue()
            .enqueue(QueueItem {
                id: id.clone(),
                event: Some(ev.clone()),
                text,
                voice_id: voice_id.clone(),
                speed,
                pitch,
                enqueued_at: None,
                priority: 0,
                output_id: String::new(),
                spatial: None,
                is_alert_template: false,
            })
            .map_err(|e| e.to_string())?;

        self.push_chat_event(&ev, "queued");
        self.quick_speak.text.clear();
        self.queue_depth = self.session.queue().depth();
        Ok(format!(
            "Queued Quick Speak ({voice_id}, {speed:.2}x, {})",
            format_pitch_label(pitch)
        ))
    }

    /// Loads an existing viewer profile key into the Quick-Assign form.
    pub fn load_quick_assign_profile(&mut self, key: &str) {
        let cfg = self.session.config();
        if let Some(vc) = cfg.viewers.get(key) {
            self.quick_assign.link_profile_key = key.to_string();
            if !vc.voice.trim().is_empty() {
                self.quick_assign.voice_id = vc.voice.clone();
            }
            if vc.speed > 0.0 {
                self.quick_assign.speed = vc.speed.clamp(0.5, 2.0);
            }
            self.quick_assign.pitch = clamp_pitch_semitones(vc.pitch);
            self.quick_assign.ignored = vc.ignored;
        }
    }

    /// Prefills Quick-Assign for a `(platform, username)` clicked from the Activity feed.
    pub fn prefill_quick_assign(&mut self, platform: &str, username: &str) {
        let clean_plat = platform.trim().to_ascii_lowercase();
        let clean_user = username.trim().to_string();
        if !clean_plat.is_empty() {
            self.quick_assign.platform = clean_plat.clone();
        }
        self.quick_assign.username = clean_user.clone();
        self.quick_assign.link_profile_key.clear();

        let cfg = self.session.config();
        if let Some((key, vc)) =
            lookup_viewer_with_key(&cfg.viewers, &clean_plat, &clean_user, &clean_user)
        {
            let k = key.to_string();
            let voice = vc.voice.clone();
            let speed = vc.speed;
            let pitch = vc.pitch;
            let ignored = vc.ignored;
            self.quick_assign.link_profile_key = k;
            if !voice.trim().is_empty() {
                self.quick_assign.voice_id = voice;
            }
            if speed > 0.0 {
                self.quick_assign.speed = speed.clamp(0.5, 2.0);
            }
            self.quick_assign.pitch = clamp_pitch_semitones(pitch);
            self.quick_assign.ignored = ignored;
        }
    }

    /// Persists the Quick-Assign viewer voice/speed/pitch/ignore override into `session.config()`.
    pub fn quick_assign_save(&mut self) -> Result<String, String> {
        let platform = self.quick_assign.platform.trim().to_ascii_lowercase();
        let username = self.quick_assign.username.trim().to_string();
        if username.is_empty() {
            return Err("Username is required for quick-assign".to_string());
        }
        if platform.is_empty() {
            return Err("Platform is required for quick-assign".to_string());
        }

        let voice = self.quick_assign.voice_id.trim().to_string();
        let speed = self.quick_assign.speed.clamp(0.5, 2.0);
        let pitch = clamp_pitch_semitones(self.quick_assign.pitch);
        let ignored = self.quick_assign.ignored;
        let link_key = self.quick_assign.link_profile_key.trim().to_string();

        self.quick_assign.speed = speed;
        self.quick_assign.pitch = pitch;

        self.session.update_config(|cfg| {
            if !link_key.is_empty() {
                if let Some(existing) = cfg.viewers.get_mut(&link_key) {
                    let mut accs = existing.effective_accounts();
                    let already = accs.iter().any(|a| {
                        a.platform == platform && a.user_id.eq_ignore_ascii_case(&username)
                    });
                    if !already {
                        accs.push(ViewerAccount {
                            platform: platform.clone(),
                            user_id: username.clone(),
                        });
                    }
                    existing.accounts = accs;
                    if existing.user_id.is_empty() {
                        if let Some(first) = existing.accounts.first() {
                            existing.platform = first.platform.clone();
                            existing.user_id = first.user_id.clone();
                        }
                    }
                    existing.voice = voice.clone();
                    existing.speed = speed;
                    existing.pitch = pitch;
                    existing.ignored = ignored;
                    return;
                }
            }

            let key = viewer_key(&platform, &username);
            cfg.viewers.insert(
                key,
                ViewerConfig {
                    platform: platform.clone(),
                    user_id: username.clone(),
                    accounts: vec![ViewerAccount {
                        platform: platform.clone(),
                        user_id: username.clone(),
                    }],
                    voice: voice.clone(),
                    speed,
                    pitch,
                    nickname: String::new(),
                    ignored,
                    allowed: false,
                },
            );
        })?;

        Ok(format!(
            "Assigned {username} ({platform}) → {voice} @ {speed:.2}x, {}",
            format_pitch_label(pitch)
        ))
    }

    /// Returns the combined list of held AutoMod messages for display.
    pub fn held_messages_for_display(&self) -> Vec<HeldMessageView> {
        let mut out: Vec<HeldMessageView> = self
            .session
            .held_messages()
            .into_iter()
            .map(|h| HeldMessageView {
                message_id: h.message_id,
                channel: h.channel,
                user_display: if !h.user_name.trim().is_empty() {
                    h.user_name
                } else {
                    h.user_login
                },
                text: h.text,
                reason: h.reason,
                is_demo: false,
            })
            .collect();
        for d in &self.demo_held {
            out.push(d.clone());
        }
        out
    }

    /// Returns the human-readable Next Up summary text matching Go `DashboardView.refreshNextUpSummary`.
    pub fn next_up_summary(&self, depth: usize, paused: bool, panicked: bool) -> String {
        if !self.tts_enabled {
            return "TTS output disabled".to_string();
        }
        if panicked {
            return "Output muted — pending speech held until unmuted".to_string();
        }
        if paused {
            return if depth > 0 {
                format!("Speech paused — {depth} queued item(s) waiting")
            } else {
                "Speech paused — incoming messages will queue".to_string()
            };
        }
        match depth {
            0 => "Queue idle — incoming messages speak immediately".to_string(),
            1 => "1 queued message waiting in speech buffer".to_string(),
            n => format!("{n} queued messages waiting in speech buffer"),
        }
    }
}

#[cfg(test)]
mod tests;
