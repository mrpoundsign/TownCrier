//! Speech router coordinating 4-tier voice resolution, speed scaling, username
//! naturalization, consecutive-speaker coalescing, spatial seat assignment, and
//! notification template formatting.
//!
//! Ported from Go `pkg/chat/router.go`.

use std::sync::Arc;

use chrono::{DateTime, Duration, Utc};
use parking_lot::Mutex;
use tc_config::{lookup_viewer, viewer_key, Config, PlatformConfig};
use tc_tts::{auto_voice_ids_for_models, voice_ids_for_models, MODEL_SUPERTONIC};

use crate::event::{Event, EventKind};
use crate::filter::has_visible_text;
use crate::gender::filter_permitted_voices;
use crate::naturalize::naturalize_username;
use crate::pronouns::PronounCache;
use crate::spatial_tracker::{AudienceSeat, ChatterSpatialSelectOptions, ChatterSpatialTracker};
use crate::voice_tracker::{ChatterVoiceSelectOptions, ChatterVoiceTracker};

/// Fully resolved voice, speed, pitch, spatial seat, and formatted text ready for TTS.
#[derive(Debug, Clone, PartialEq)]
pub struct ResolvedSpeech {
    pub text: String,
    pub voice_id: String,
    pub speed: f32,
    pub pitch: f32,
    pub speak_emotes: bool,
    pub coalesced: bool,
    pub spatial_seat: Option<AudienceSeat>,
    pub event: Option<Event>,
}

type ClockFn = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;
type VoicePoolProviderFn = Arc<dyn Fn(&Config) -> Vec<String> + Send + Sync>;

struct RouterState {
    now_fn: ClockFn,
    voice_pool_fn: Option<VoicePoolProviderFn>,
    last_speaker_key: String,
    last_spoken_name: String,
    last_speaker_at: Option<DateTime<Utc>>,
}

/// Coordinates voice resolution, text formatting, spatial seat assignment, and
/// consecutive-speaker coalescing across global and platform rules.
pub struct Router {
    state: Mutex<RouterState>,
    pronouns: PronounCache,
    voice_tracker: ChatterVoiceTracker,
    spatial_tracker: ChatterSpatialTracker,
}

impl std::fmt::Debug for Router {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Router").finish()
    }
}

impl Default for Router {
    fn default() -> Self {
        Self::new()
    }
}

impl Router {
    /// Creates a new speech router.
    pub fn new() -> Self {
        Self {
            state: Mutex::new(RouterState {
                now_fn: Arc::new(Utc::now),
                voice_pool_fn: None,
                last_speaker_key: String::new(),
                last_spoken_name: String::new(),
                last_speaker_at: None,
            }),
            pronouns: PronounCache::new(),
            voice_tracker: ChatterVoiceTracker::new(),
            spatial_tracker: ChatterSpatialTracker::new(),
        }
    }

    /// Clears active session chatter-to-voice collision-avoidance assignments.
    pub fn reset_chatter_voices(&self) {
        self.voice_tracker.reset();
    }

    /// Clears active session chatter spatial seat assignments.
    pub fn reset_chatter_positions(&self) {
        self.spatial_tracker.reset();
    }

    /// Commits the chosen voice for a message chatter into the session collision tracker.
    pub fn record_chatter_voice(&self, event: Option<&Event>, voice_id: &str) {
        let Some(event) = event else {
            return;
        };
        if event.kind != EventKind::Message || voice_id.trim().is_empty() {
            return;
        }
        let handle = if !event.user_name.trim().is_empty() {
            event.user_name.trim()
        } else if !event.display_name.trim().is_empty() {
            event.display_name.trim()
        } else {
            event.user_id.trim()
        };
        if handle.is_empty() {
            return;
        }
        self.voice_tracker.commit(&event.platform, handle, voice_id);
    }

    fn select_spatial_seat(
        &self,
        event: Option<&Event>,
        cfg: Option<&Config>,
        commit: bool,
    ) -> Option<AudienceSeat> {
        let (event, cfg) = (event?, cfg?);
        if !cfg.audio.spatial_audio.enabled {
            return None;
        }
        if event.kind != EventKind::Message && !cfg.audio.spatial_audio.spatialize_alerts {
            return None;
        }
        let handle = spatial_handle_for_event(event);
        if handle.is_empty() {
            return None;
        }
        Some(self.spatial_tracker.select(&ChatterSpatialSelectOptions {
            platform: &event.platform,
            user_name: handle,
            display_name: &event.display_name,
            commit,
        }))
    }

    /// Atomically selects and commits a deterministic front-audience spatial seat for the
    /// event when spatial audio is enabled and applicable to the event kind.
    pub fn assign_chatter_position(
        &self,
        event: Option<&Event>,
        cfg: Option<&Config>,
    ) -> Option<AudienceSeat> {
        self.select_spatial_seat(event, cfg, true)
    }

    /// Commits the chosen spatial seat index for an event's chatter into the session tracker.
    pub fn record_chatter_position(&self, event: Option<&Event>, seat_index: usize) {
        let Some(event) = event else {
            return;
        };
        let handle = spatial_handle_for_event(event);
        if handle.is_empty() {
            return;
        }
        self.spatial_tracker
            .commit(&event.platform, handle, seat_index);
    }

    /// Returns a reference to the router's two-tier pronoun cache.
    pub fn pronoun_cache(&self) -> &PronounCache {
        &self.pronouns
    }

    /// Registers a callback returning the active pool of TTS voice IDs for chatter hashing.
    pub fn set_voice_pool_provider(&self, provider: Option<VoicePoolProviderFn>) {
        self.state.lock().voice_pool_fn = provider;
    }

    fn available_voices(&self, cfg: &Config) -> Vec<String> {
        let provider = self.state.lock().voice_pool_fn.clone();
        if let Some(f) = provider {
            let pool = f(cfg);
            if !pool.is_empty() {
                return pool;
            }
        }
        let models = cfg.tts.effective_enabled_models();
        let mut pool = voice_ids_for_models(&models);
        if cfg.global_chat_rules.auto_blend_count > 0 {
            pool.extend(auto_voice_ids_for_models(&models));
        }
        if pool.is_empty() {
            pool = voice_ids_for_models(&[MODEL_SUPERTONIC]);
        }
        pool
    }

    /// Overrides the time source used for consecutive-speaker coalescing windows.
    pub fn set_clock(&self, clock: Option<ClockFn>) {
        self.state.lock().now_fn = clock.unwrap_or_else(|| Arc::new(Utc::now));
    }

    fn now(&self) -> DateTime<Utc> {
        let f = self.state.lock().now_fn.clone();
        f()
    }

    /// Clears any active consecutive-speaker continuation state (e.g. on Panic Mute or reset).
    pub fn reset_speaker(&self) {
        let mut st = self.state.lock();
        st.last_speaker_key.clear();
        st.last_spoken_name.clear();
        st.last_speaker_at = None;
    }

    /// Updates the consecutive-speaker continuation state after an event has passed all
    /// filters and been accepted for speech.
    pub fn record_spoken(&self, event: Option<&Event>, cfg: Option<&Config>) {
        let default_cfg;
        let cfg = match cfg {
            Some(c) => c,
            None => {
                default_cfg = Config::default();
                &default_cfg
            }
        };
        let (speak_names, spoken_name) = match event {
            Some(ev) => (
                cfg.effective_chat_rules(&ev.platform).speak_names,
                resolve_spoken_name(ev, Some(cfg)),
            ),
            None => (false, String::new()),
        };
        let now = self.now();
        let mut st = self.state.lock();
        record_spoken_locked(&mut st, event, speak_names, &spoken_name, now);
    }

    /// Refreshes the continuation timestamp when an enqueued message from the active
    /// consecutive speaker finishes playing.
    pub fn touch_speaker(&self, event: Option<&Event>) {
        let Some(event) = event else {
            return;
        };
        if event.kind != EventKind::Message {
            return;
        }
        let sp_key = speaker_key(Some(event));
        if sp_key.is_empty() {
            return;
        }
        let now = self.now();
        let mut st = self.state.lock();
        if st.last_speaker_key == sp_key {
            st.last_speaker_at = Some(now);
        }
    }

    /// Applies the 4-tier voice resolution hierarchy, consecutive-speaker coalescing,
    /// and formatting rules to an event.
    pub fn resolve(&self, event: Option<&Event>, cfg: Option<&Config>) -> ResolvedSpeech {
        self.resolve_with_options(event, cfg, true)
    }

    /// Resolves voice, speed, and formatted speech text for an event.
    ///
    /// When `commit_state` is `true`, immediately updates consecutive-speaker and tracker state.
    /// When `false`, callers should call `record_spoken` / `record_chatter_voice` /
    /// `record_chatter_position` once the event is actually enqueued.
    pub fn resolve_with_options(
        &self,
        event: Option<&Event>,
        cfg: Option<&Config>,
        commit_state: bool,
    ) -> ResolvedSpeech {
        let Some(event) = event else {
            return ResolvedSpeech {
                text: String::new(),
                voice_id: "af_bella".to_string(),
                speed: 1.0,
                pitch: 0.0,
                speak_emotes: false,
                coalesced: false,
                spatial_seat: None,
                event: None,
            };
        };

        let default_cfg;
        let cfg = match cfg {
            Some(c) => c,
            None => {
                default_cfg = Config::default();
                &default_cfg
            }
        };

        // 1. Effective rules (Per-Setting Platform Overrides vs Global Rules)
        let eff = cfg.effective_chat_rules(&event.platform);
        let eff_pitch = cfg.effective_chat_pitch(&event.platform);
        let coalesce_sec = cfg.effective_coalesce_seconds(&event.platform);
        let p_cfg = cfg.platforms.get(&event.platform);

        // 2. Viewer Overrides (case-insensitive)
        let (viewer_voice, viewer_speed, viewer_pitch) = lookup_viewer(
            &cfg.viewers,
            &event.platform,
            &event.user_id,
            &event.user_name,
        )
        .map(|v| (v.voice.as_str(), v.speed, v.pitch))
        .unwrap_or(("", 0.0, 0.0));

        // 3. Resolve Voice (Viewer -> Event -> Smart Chatter Hash -> Platform -> Global)
        let mut voice_id = viewer_voice.to_string();
        if voice_id.is_empty() {
            voice_id = event.voice_override.clone();
        }
        let (hash_voices, smart_gender) = cfg.effective_chatter_voice_rules(&event.platform);
        if voice_id.is_empty() && event.kind == EventKind::Message && hash_voices {
            let handle = if !event.user_name.trim().is_empty() {
                event.user_name.trim()
            } else {
                event.user_id.trim()
            };
            let pool = self.available_voices(cfg);
            let permitted =
                filter_permitted_voices(&pool, &cfg.global_chat_rules.disabled_chatter_voices);
            let permitted_refs: Vec<&str> = permitted.iter().map(String::as_str).collect();
            let reserved = if cfg.global_chat_rules.avoid_reserved_chatter_voices {
                collect_reserved_chatter_voices(cfg, &eff.voice)
            } else {
                Vec::new()
            };
            let reserved_refs: Vec<&str> = reserved.iter().map(String::as_str).collect();

            voice_id = self.voice_tracker.select(&ChatterVoiceSelectOptions {
                platform: &event.platform,
                user_name: handle,
                display_name: &event.display_name,
                available_voices: &permitted_refs,
                default_voice: &eff.voice,
                smart_gender,
                unknown_policy: &cfg.global_chat_rules.unknown_gender_policy,
                pronouns: Some(&self.pronouns),
                reserved_voices: &reserved_refs,
                commit: commit_state,
            });
        }
        if voice_id.is_empty() {
            voice_id = eff.voice.clone();
        }
        if voice_id.is_empty() {
            voice_id = "af_bella".to_string();
        }

        // 4. Resolve Speed & Pitch
        let speed = resolve_effective_speed(eff.speed, viewer_speed);
        let mut pitch = resolve_effective_pitch(eff_pitch, viewer_pitch);
        if event.kind != EventKind::Message
            && tc_config::clamp_pitch_semitones(event.pitch_override) != 0.0
        {
            pitch = tc_config::clamp_pitch_semitones(event.pitch_override);
        }

        // 5. Spoken Display Name
        let spoken_name = resolve_spoken_name(event, Some(cfg));

        // 6. Consecutive Speaker Coalescing
        let sp_key = speaker_key(Some(event));
        let mut coalesced = false;
        let now = self.now();
        {
            let mut st = self.state.lock();
            if event.kind == EventKind::Message
                && eff.speak_names
                && !spoken_name.is_empty()
                && coalesce_sec > 0
                && !sp_key.is_empty()
                && st.last_speaker_key == sp_key
                && st.last_spoken_name == spoken_name
            {
                if let Some(last_at) = st.last_speaker_at {
                    if now.signed_duration_since(last_at)
                        <= Duration::seconds(i64::from(coalesce_sec))
                    {
                        coalesced = true;
                    }
                }
            }
            if commit_state {
                record_spoken_locked(&mut st, Some(event), eff.speak_names, &spoken_name, now);
            }
        }

        // 7. Format Spoken Text
        let mut text = if event.kind != EventKind::Message {
            format_event_text(event, &spoken_name, p_cfg)
        } else if eff.speak_names && !spoken_name.is_empty() && !coalesced {
            format!("{spoken_name} says: {}", event.text)
        } else {
            event.text.clone()
        };

        if eff.speak_platform_name && !event.platform.is_empty() && !coalesced {
            text = format!("{}, {text}", event.platform);
        }

        // 8. Front-Audience Spatial Seat (opt-in)
        let spatial_seat = self.select_spatial_seat(Some(event), Some(cfg), commit_state);

        ResolvedSpeech {
            text: text.trim().to_string(),
            voice_id,
            speed,
            pitch,
            speak_emotes: eff.speak_emotes,
            coalesced,
            spatial_seat,
            event: Some(event.clone()),
        }
    }
}

fn spatial_handle_for_event(event: &Event) -> &str {
    if !event.user_name.trim().is_empty() {
        return event.user_name.trim();
    }
    if !event.user_id.trim().is_empty() {
        return event.user_id.trim();
    }
    event.display_name.trim()
}

/// Returns the canonical lowercased `"platform:userid"` (or username fallback) speaker key.
pub fn speaker_key(event: Option<&Event>) -> String {
    let Some(event) = event else {
        return String::new();
    };
    let mut id_or_name = event.user_id.trim();
    if id_or_name.is_empty() {
        id_or_name = event.user_name.trim();
    }
    if id_or_name.is_empty() {
        id_or_name = event.display_name.trim();
    }
    id_or_name = id_or_name.trim_start_matches('@');
    if id_or_name.is_empty() {
        return String::new();
    }
    viewer_key(&event.platform, id_or_name)
}

/// Resolves the spoken name for an event (respecting viewer nickname override, invisible-text
/// fallback, leading `@` stripping, and optional username naturalization).
pub(crate) fn resolve_spoken_name(event: &Event, cfg: Option<&Config>) -> String {
    if let Some(cfg) = cfg {
        if !cfg.viewers.is_empty() {
            if let Some(v) = lookup_viewer(
                &cfg.viewers,
                &event.platform,
                &event.user_id,
                &event.user_name,
            ) {
                let nick = v.nickname.trim();
                if !nick.is_empty() {
                    return nick.trim_start_matches('@').to_string();
                }
            }
        }
    }

    let raw = if has_visible_text(&event.display_name) {
        &event.display_name
    } else {
        &event.user_name
    };
    let mut spoken = raw.trim().trim_start_matches('@').to_string();
    if !spoken.is_empty() && cfg.is_some_and(|c| c.effective_naturalize_names(&event.platform)) {
        spoken = naturalize_username(&spoken);
    }
    spoken
}

fn record_spoken_locked(
    st: &mut RouterState,
    event: Option<&Event>,
    speak_names: bool,
    spoken_name: &str,
    now: DateTime<Utc>,
) {
    if let Some(event) = event {
        if event.kind == EventKind::Message
            && speak_names
            && !spoken_name.is_empty()
            && !event.text.trim().is_empty()
        {
            let sp_key = speaker_key(Some(event));
            if !sp_key.is_empty() {
                st.last_speaker_key = sp_key;
                st.last_spoken_name = spoken_name.to_string();
                st.last_speaker_at = Some(now);
                return;
            }
        }
    }
    st.last_speaker_key.clear();
    st.last_spoken_name.clear();
    st.last_speaker_at = None;
}

/// Computes the final TTS synthesis speed by multiplying the effective default/platform base
/// speed (defaulting to `1.0` when `<= 0`) by a per-user multiplier (defaulting to `1.0`
/// when `<= 0`), clamped to `[0.25, 3.0]`.
pub fn resolve_effective_speed(base_speed: f32, viewer_multiplier: f32) -> f32 {
    let base = if base_speed <= 0.0 { 1.0 } else { base_speed };
    let mult = if viewer_multiplier <= 0.0 {
        1.0
    } else {
        viewer_multiplier
    };
    (base * mult).clamp(0.25, 3.0)
}

/// Computes the final TTS pitch offset in semitones by adding a per-user pitch offset
/// to the effective default/platform base pitch, clamped to `[-12.0, +12.0]`.
pub fn resolve_effective_pitch(base_pitch: f32, viewer_offset: f32) -> f32 {
    tc_config::clamp_pitch_semitones(
        tc_config::clamp_pitch_semitones(base_pitch)
            + tc_config::clamp_pitch_semitones(viewer_offset),
    )
}

fn format_event_text(event: &Event, spoken_name: &str, p_cfg: Option<&PlatformConfig>) -> String {
    let configured_template = p_cfg
        .and_then(|p| p.notifications.get(event.kind.as_str()))
        .map(|n| n.template.as_str())
        .filter(|t| !t.is_empty());

    let template = match configured_template {
        Some(t) => t,
        None => match event.kind {
            EventKind::Sub => "{user} just subscribed!",
            EventKind::Resub => "{user} resubscribed for {months} months!",
            EventKind::GiftSub => "{user} gifted {count} subscriptions!",
            EventKind::GiftRedemption => {
                if !event.recipient.trim().is_empty() {
                    "{user} received a gift membership from {recipient}!"
                } else {
                    "{user} received a gift membership!"
                }
            }
            EventKind::SubUpgrade => {
                if !event.text.is_empty() {
                    "{user} upgraded their subscription! {message}"
                } else {
                    "{user} upgraded their subscription!"
                }
            }
            EventKind::Cheer => {
                if !event.text.is_empty() {
                    "{user} cheered {amount} bits! {message}"
                } else {
                    "{user} cheered {amount} bits!"
                }
            }
            EventKind::BitsBadgeTier => {
                if !event.text.is_empty() {
                    "{user} unlocked the {amount} bits badge! {message}"
                } else {
                    "{user} unlocked the {amount} bits badge!"
                }
            }
            EventKind::Raid => "{user} is raiding with {count} viewers!",
            EventKind::OutgoingRaid => "Raiding {user} with {count} viewers!",
            EventKind::Follow => "{user} is now following!",
            EventKind::WatchStreak => {
                if !event.text.is_empty() {
                    "{user} is on a {count} stream watch streak! {message}"
                } else {
                    "{user} is on a {count} stream watch streak!"
                }
            }
            EventKind::Redemption => {
                if !event.reward_title.is_empty() && !event.text.is_empty() {
                    "{user} redeemed {reward}: {message}"
                } else if !event.reward_title.is_empty() {
                    "{user} redeemed {reward}!"
                } else if !event.text.is_empty() {
                    "{user} redeemed: {message}"
                } else {
                    "{user} redeemed a reward!"
                }
            }
            EventKind::SuperChat => {
                if !event.text.is_empty() {
                    "{user} sent {amount} {currency}! {message}"
                } else {
                    "{user} sent {amount} {currency}!"
                }
            }
            EventKind::SuperSticker => "{user} sent a super sticker!",
            EventKind::Gift => "{user} sent {count} {gift}!",
            EventKind::CharityDonation => {
                if !event.text.is_empty() {
                    "{user} donated {amount} {currency}! {message}"
                } else {
                    "{user} donated {amount} {currency}!"
                }
            }
            EventKind::Announcement => {
                if !event.text.is_empty() {
                    "Announcement from {user}: {message}"
                } else {
                    "Announcement from {user}!"
                }
            }
            EventKind::Share => "{user} shared the stream!",
            _ => {
                if !event.text.is_empty() {
                    "{user}: {message}"
                } else {
                    "{user}"
                }
            }
        },
    };

    let count_val = if event.count <= 0 { 1 } else { event.count };
    let count_str = count_val.to_string();
    let months_str = event.months.max(1).to_string();
    let amount_str = format_amount(event.amount);

    let reward_name = {
        let r = event.reward_title.trim();
        if r.is_empty() {
            "a reward"
        } else {
            r
        }
    };
    let gift_name = {
        let i = event.item_name.trim();
        let r = event.reward_title.trim();
        let t = event.text.trim();
        if !i.is_empty() {
            i
        } else if !r.is_empty() {
            r
        } else if !t.is_empty() {
            t
        } else {
            "gifts"
        }
    };
    let recipient_name = {
        let r = event.recipient.trim();
        if r.is_empty() {
            "someone"
        } else {
            r
        }
    };
    let msg_text = event.text.trim();

    let out = replace_template_tokens(
        template,
        &[
            ("{user}", spoken_name),
            ("{amount}", &amount_str),
            ("{bits}", &amount_str),
            ("{diamonds}", &amount_str),
            ("{currency}", &event.currency),
            ("{months}", &months_str),
            ("{count}", &count_str),
            ("{streak}", &count_str),
            ("{viewers}", &count_str),
            ("{reward}", reward_name),
            ("{gift}", gift_name),
            ("{recipient}", recipient_name),
            ("{message}", msg_text),
        ],
    );

    out.trim()
        .trim_end_matches([':', '-', ' '])
        .trim()
        .to_string()
}

/// Performs single-pass non-overlapping placeholder replacement (matching Go's `strings.NewReplacer`).
fn replace_template_tokens(template: &str, pairs: &[(&str, &str)]) -> String {
    let mut out = String::with_capacity(template.len());
    let mut rest = template;
    while !rest.is_empty() {
        let mut matched = false;
        for &(key, val) in pairs {
            if let Some(after) = rest.strip_prefix(key) {
                out.push_str(val);
                rest = after;
                matched = true;
                break;
            }
        }
        if !matched {
            let Some(ch) = rest.chars().next() else {
                break;
            };
            out.push(ch);
            rest = &rest[ch.len_utf8()..];
        }
    }
    out
}

fn collect_reserved_chatter_voices(cfg: &Config, effective_default_voice: &str) -> Vec<String> {
    let mut reserved = Vec::new();
    let eff = effective_default_voice.trim();
    if !eff.is_empty() {
        reserved.push(eff.to_string());
    }
    let glob = cfg.global_chat_rules.default_voice.trim();
    if !glob.is_empty() {
        reserved.push(glob.to_string());
    }
    for viewer in cfg.viewers.values() {
        if viewer.ignored {
            continue;
        }
        let v = viewer.voice.trim();
        if !v.is_empty() {
            reserved.push(v.to_string());
        }
    }
    reserved
}

fn format_amount(amount: f64) -> String {
    if amount.fract() == 0.0 && amount.is_finite() {
        format!("{}", amount as i64)
    } else {
        format!("{amount:.2}")
    }
}
