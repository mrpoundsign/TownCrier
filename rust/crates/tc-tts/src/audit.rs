//! Configuration voice usage auditing and bulk replacement helpers.
//!
//! Ported from Go `pkg/tts/audit.go`.

use std::collections::BTreeSet;

use tc_config::{
    normalize_voice_override_mode, BotActionDef, BotSubActionDef, Config, OVERRIDE_MODE_CUSTOM,
    OVERRIDE_MODE_GLOBAL,
};

use crate::engine::{voice_display_name, voice_id_from_label};
use crate::presets::{model_spec_by_id, voice_display_labels_for_models, voice_family};

pub const USAGE_KIND_GLOBAL: &str = "global";
pub const USAGE_KIND_VIEWER: &str = "viewer";
pub const USAGE_KIND_PLATFORM_OVERRIDE: &str = "platform_override";
pub const USAGE_KIND_PLATFORM_ALERT: &str = "platform_alert";
pub const USAGE_KIND_VOICE_DETECTION: &str = "voice_detection";
pub const USAGE_KIND_BOT_ACTION: &str = "bot_action";

/// Describes a single configuration reference to a voice.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct VoiceUsage {
    pub location: String,
    pub voice_id: String,
    pub voice_label: String,
    pub family_id: String,
    pub family_name: String,
    pub kind: String,
    pub viewer_key: String,
    pub platform: String,
    pub alert_key: String,
    pub action_id: String,
    pub sub_action_id: String,
    pub speed: f32,
}

/// Specifies a replacement voice (and optional speed) for a single [`VoiceUsage`].
#[derive(Debug, Clone, Default, PartialEq)]
pub struct VoiceReplacement {
    pub voice_id: String,
    pub speed: f32,
}

fn title_case_ascii(s: &str) -> String {
    let mut chars = s.chars();
    match chars.next() {
        Some(first) => first.to_uppercase().collect::<String>() + chars.as_str(),
        None => String::new(),
    }
}

/// Returns all configuration assignments using a voice belonging to any of `target_families`.
pub fn find_voice_usages<S: AsRef<str>>(cfg: &Config, target_families: &[S]) -> Vec<VoiceUsage> {
    if target_families.is_empty() {
        return Vec::new();
    }
    let target_set: BTreeSet<String> = target_families
        .iter()
        .map(|f| f.as_ref().trim().to_ascii_lowercase())
        .filter(|s| !s.is_empty())
        .collect();
    if target_set.is_empty() {
        return Vec::new();
    }

    let mut usages = Vec::new();
    let mut add_if_matches = |mut u: VoiceUsage| {
        let vid = u.voice_id.trim().to_string();
        if vid.is_empty() {
            return;
        }
        let fam = voice_family(&vid);
        if !target_set.contains(fam) {
            return;
        }
        let fam_name = model_spec_by_id(fam).map(|s| s.short_name).unwrap_or(fam);
        if u.speed <= 0.0 {
            u.speed = 1.0;
        }
        u.voice_id = voice_id_from_label(&vid);
        u.voice_label = voice_display_name(&vid);
        u.family_id = fam.to_string();
        u.family_name = fam_name.to_string();
        usages.push(u);
    };

    let global_speed = if cfg.global_chat_rules.default_speed > 0.0 {
        cfg.global_chat_rules.default_speed
    } else {
        1.0
    };
    add_if_matches(VoiceUsage {
        location: "Global Default Voice (Settings)".to_string(),
        voice_id: cfg.global_chat_rules.default_voice.clone(),
        kind: USAGE_KIND_GLOBAL.to_string(),
        speed: global_speed,
        ..Default::default()
    });

    // BTreeMap iterates keys in sorted order automatically.
    for (k, v) in &cfg.viewers {
        if v.ignored || v.voice.trim().is_empty() {
            continue;
        }
        let mut display_user = {
            let trimmed = v.user_id.trim();
            if trimmed.is_empty() {
                k.clone()
            } else {
                trimmed.to_string()
            }
        };
        if !v.nickname.is_empty() {
            display_user = format!("{display_user} ({})", v.nickname);
        }
        let spd = if v.speed > 0.0 { v.speed } else { global_speed };
        add_if_matches(VoiceUsage {
            location: format!("Chatter Voice: {display_user} (Viewers Tab)"),
            voice_id: v.voice.clone(),
            kind: USAGE_KIND_VIEWER.to_string(),
            viewer_key: k.clone(),
            speed: spd,
            ..Default::default()
        });
    }

    for (p_key, p_cfg) in &cfg.platforms {
        let plat_title = title_case_ascii(p_key);
        let is_custom = normalize_voice_override_mode(&p_cfg.overrides.voice_override_mode)
            == OVERRIDE_MODE_CUSTOM
            || p_cfg.overrides.override_rules;
        if is_custom && !p_cfg.overrides.default_voice.trim().is_empty() {
            let spd = if p_cfg.overrides.default_speed > 0.0 {
                p_cfg.overrides.default_speed
            } else {
                global_speed
            };
            add_if_matches(VoiceUsage {
                location: format!("{plat_title} Platform Default Voice Override"),
                voice_id: p_cfg.overrides.default_voice.clone(),
                kind: USAGE_KIND_PLATFORM_OVERRIDE.to_string(),
                platform: p_key.clone(),
                speed: spd,
                ..Default::default()
            });
        }

        for (n_key, n_cfg) in &p_cfg.notifications {
            if n_cfg.enabled && !n_cfg.voice.trim().is_empty() {
                add_if_matches(VoiceUsage {
                    location: format!("{plat_title} Alert ({n_key})"),
                    voice_id: n_cfg.voice.clone(),
                    kind: USAGE_KIND_PLATFORM_ALERT.to_string(),
                    platform: p_key.clone(),
                    alert_key: n_key.clone(),
                    speed: global_speed,
                    ..Default::default()
                });
            }
        }
    }

    usages
}

/// Returns the best default voice ID from `remaining_models`.
pub fn default_replacement_voice<S: AsRef<str>>(
    cfg: Option<&Config>,
    remaining_models: &[S],
) -> String {
    let rem_set: BTreeSet<String> = remaining_models
        .iter()
        .map(|m| m.as_ref().trim().to_ascii_lowercase())
        .collect();
    if let Some(c) = cfg {
        let raw = c.global_chat_rules.default_voice.trim();
        if !raw.is_empty() {
            let vid = voice_id_from_label(raw);
            if !vid.is_empty() && rem_set.contains(voice_family(&vid)) {
                return vid;
            }
        }
    }
    if let Some(first) = voice_display_labels_for_models(remaining_models).first() {
        return voice_id_from_label(first);
    }
    "af_heart".to_string()
}

/// Mutates `cfg` in-place to apply the chosen replacement voices for each usage.
pub fn apply_voice_usage_replacements(
    cfg: &mut Config,
    usages: &[VoiceUsage],
    replacements: &[VoiceReplacement],
) {
    for (u, rep) in usages.iter().zip(replacements.iter()) {
        let trimmed = rep.voice_id.trim();
        let vid = if trimmed.is_empty() {
            String::new()
        } else {
            voice_id_from_label(trimmed)
        };
        let spd = rep.speed;

        match u.kind.as_str() {
            USAGE_KIND_GLOBAL => {
                if !vid.is_empty() {
                    cfg.global_chat_rules.default_voice = vid;
                }
                if spd > 0.0 {
                    cfg.global_chat_rules.default_speed = spd;
                }
            }
            USAGE_KIND_VIEWER => {
                if let Some(mut vc) = cfg.viewers.remove(&u.viewer_key) {
                    vc.voice = vid.clone();
                    if spd > 0.0 {
                        vc.speed = spd;
                    }
                    let keep = !vid.is_empty()
                        || !vc.nickname.trim().is_empty()
                        || vc.ignored
                        || vc.allowed;
                    if keep {
                        cfg.viewers.insert(u.viewer_key.clone(), vc);
                    }
                }
            }
            USAGE_KIND_PLATFORM_OVERRIDE => {
                if let Some(p_cfg) = cfg.platforms.get_mut(&u.platform) {
                    if vid.is_empty() {
                        p_cfg.overrides.voice_override_mode = OVERRIDE_MODE_GLOBAL.to_string();
                        p_cfg.overrides.default_voice.clear();
                        p_cfg.overrides.override_rules = false;
                    } else {
                        p_cfg.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.to_string();
                        p_cfg.overrides.default_voice = vid;
                        if spd > 0.0 {
                            p_cfg.overrides.default_speed = spd;
                        }
                    }
                }
            }
            USAGE_KIND_PLATFORM_ALERT => {
                if let Some(p_cfg) = cfg.platforms.get_mut(&u.platform) {
                    if let Some(n_cfg) = p_cfg.notifications.get_mut(&u.alert_key) {
                        n_cfg.voice = vid;
                    }
                }
            }
            USAGE_KIND_VOICE_DETECTION => {
                cfg.voice_detection.response_voice_id = vid;
                if spd > 0.0 {
                    cfg.voice_detection.response_speed = spd;
                }
            }
            USAGE_KIND_BOT_ACTION => {
                replace_bot_sub_action_voice(
                    &mut cfg.bot.actions,
                    &u.action_id,
                    &u.sub_action_id,
                    &vid,
                    spd,
                );
            }
            _ => {}
        }
    }
}

/// Returns all configuration assignments referencing the exact canonical `voice_id`,
/// including Global Default, Viewers, Platform Overrides/Alerts, Voice Detection, and Bot TTS sub-actions.
pub fn find_specific_voice_usages(cfg: &Config, voice_id: &str) -> Vec<VoiceUsage> {
    if voice_id.trim().is_empty() {
        return Vec::new();
    }
    let target_id = voice_id_from_label(voice_id).trim().to_ascii_lowercase();
    if target_id.is_empty() {
        return Vec::new();
    }

    let fam = voice_family(&target_id);
    let fam_name = model_spec_by_id(fam).map(|s| s.short_name).unwrap_or(fam);

    let matches = |raw: &str| {
        let clean = raw.trim();
        !clean.is_empty() && voice_id_from_label(clean).eq_ignore_ascii_case(&target_id)
    };

    let mut usages = Vec::new();
    let mut add = |mut u: VoiceUsage| {
        if u.speed <= 0.0 {
            u.speed = 1.0;
        }
        u.voice_id = target_id.clone();
        u.voice_label = voice_display_name(&target_id);
        u.family_id = fam.to_string();
        u.family_name = fam_name.to_string();
        usages.push(u);
    };

    let global_speed = if cfg.global_chat_rules.default_speed > 0.0 {
        cfg.global_chat_rules.default_speed
    } else {
        1.0
    };
    if matches(&cfg.global_chat_rules.default_voice) {
        add(VoiceUsage {
            location: "Global Default Voice (Settings)".to_string(),
            kind: USAGE_KIND_GLOBAL.to_string(),
            speed: global_speed,
            ..Default::default()
        });
    }

    for (k, v) in &cfg.viewers {
        if v.ignored || !matches(&v.voice) {
            continue;
        }
        let mut display_user = {
            let trimmed = v.user_id.trim();
            if trimmed.is_empty() {
                k.clone()
            } else {
                trimmed.to_string()
            }
        };
        if !v.nickname.is_empty() {
            display_user = format!("{display_user} ({})", v.nickname);
        }
        let spd = if v.speed > 0.0 { v.speed } else { global_speed };
        add(VoiceUsage {
            location: format!("Chatter Voice: {display_user} (Viewers Tab)"),
            kind: USAGE_KIND_VIEWER.to_string(),
            viewer_key: k.clone(),
            speed: spd,
            ..Default::default()
        });
    }

    for (p_key, p_cfg) in &cfg.platforms {
        let plat_title = title_case_ascii(p_key);
        let is_custom = normalize_voice_override_mode(&p_cfg.overrides.voice_override_mode)
            == OVERRIDE_MODE_CUSTOM
            || p_cfg.overrides.override_rules;
        if is_custom && matches(&p_cfg.overrides.default_voice) {
            let spd = if p_cfg.overrides.default_speed > 0.0 {
                p_cfg.overrides.default_speed
            } else {
                global_speed
            };
            add(VoiceUsage {
                location: format!("{plat_title} Platform Default Voice Override"),
                kind: USAGE_KIND_PLATFORM_OVERRIDE.to_string(),
                platform: p_key.clone(),
                speed: spd,
                ..Default::default()
            });
        }

        for (n_key, n_cfg) in &p_cfg.notifications {
            if matches(&n_cfg.voice) {
                add(VoiceUsage {
                    location: format!("{plat_title} Alert ({n_key})"),
                    kind: USAGE_KIND_PLATFORM_ALERT.to_string(),
                    platform: p_key.clone(),
                    alert_key: n_key.clone(),
                    speed: global_speed,
                    ..Default::default()
                });
            }
        }
    }

    if matches(&cfg.voice_detection.response_voice_id) {
        let spd = if cfg.voice_detection.response_speed > 0.0 {
            cfg.voice_detection.response_speed
        } else {
            global_speed
        };
        add(VoiceUsage {
            location: "Voice Command Confirmation Voice (Speech Recognition)".to_string(),
            kind: USAGE_KIND_VOICE_DETECTION.to_string(),
            speed: spd,
            ..Default::default()
        });
    }

    fn walk_sub_actions(
        act: &BotActionDef,
        subs: &[BotSubActionDef],
        global_speed: f32,
        target_id: &str,
        add: &mut dyn FnMut(VoiceUsage),
    ) {
        for sa in subs {
            let sa_voice = sa.voice_id.trim();
            if sa.kind.trim().eq_ignore_ascii_case("speak_tts")
                && !sa_voice.is_empty()
                && voice_id_from_label(sa_voice).eq_ignore_ascii_case(target_id)
            {
                let act_name = {
                    let t = act.name.trim();
                    if t.is_empty() {
                        &act.id
                    } else {
                        t
                    }
                };
                let spd = if sa.speed > 0.0 {
                    sa.speed
                } else {
                    global_speed
                };
                add(VoiceUsage {
                    location: format!("Bot Action: {act_name}"),
                    kind: USAGE_KIND_BOT_ACTION.to_string(),
                    action_id: act.id.clone(),
                    sub_action_id: sa.id.clone(),
                    speed: spd,
                    ..Default::default()
                });
            }
            if !sa.then_sub_actions.is_empty() {
                walk_sub_actions(act, &sa.then_sub_actions, global_speed, target_id, add);
            }
            if !sa.else_sub_actions.is_empty() {
                walk_sub_actions(act, &sa.else_sub_actions, global_speed, target_id, add);
            }
            if !sa.sub_actions.is_empty() {
                walk_sub_actions(act, &sa.sub_actions, global_speed, target_id, add);
            }
        }
    }

    for act in &cfg.bot.actions {
        walk_sub_actions(act, &act.sub_actions, global_speed, &target_id, &mut add);
    }

    usages
}

fn replace_bot_sub_action_voice(
    actions: &mut [BotActionDef],
    action_id: &str,
    sub_action_id: &str,
    vid: &str,
    spd: f32,
) {
    fn update_subs(subs: &mut [BotSubActionDef], sub_action_id: &str, vid: &str, spd: f32) {
        for sa in subs {
            if sa.id == sub_action_id && sa.kind.trim().eq_ignore_ascii_case("speak_tts") {
                sa.voice_id = vid.to_string();
                if vid.is_empty() {
                    sa.speed = 0.0;
                } else if spd > 0.0 {
                    sa.speed = spd;
                }
            }
            if !sa.then_sub_actions.is_empty() {
                update_subs(&mut sa.then_sub_actions, sub_action_id, vid, spd);
            }
            if !sa.else_sub_actions.is_empty() {
                update_subs(&mut sa.else_sub_actions, sub_action_id, vid, spd);
            }
            if !sa.sub_actions.is_empty() {
                update_subs(&mut sa.sub_actions, sub_action_id, vid, spd);
            }
        }
    }
    for act in actions {
        if act.id == action_id {
            update_subs(&mut act.sub_actions, sub_action_id, vid, spd);
            return;
        }
    }
}

/// Returns the model families present in `current_enabled` but absent in `next_enabled`.
pub fn disabled_model_families<S1: AsRef<str>, S2: AsRef<str>>(
    current_enabled: &[S1],
    next_enabled: &[S2],
) -> Vec<String> {
    let next_set: BTreeSet<String> = next_enabled
        .iter()
        .map(|m| m.as_ref().trim().to_ascii_lowercase())
        .collect();
    current_enabled
        .iter()
        .map(|m| m.as_ref().trim().to_ascii_lowercase())
        .filter(|clean| !clean.is_empty() && !next_set.contains(clean))
        .collect()
}

/// Formats a human-friendly blocking explanation listing all assigned voices preventing a model pack from being disabled.
pub fn format_voice_usages_warning(usages: &[VoiceUsage]) -> String {
    if usages.is_empty() {
        return String::new();
    }
    let mut family_names = Vec::new();
    let mut seen = BTreeSet::new();
    for u in usages {
        if seen.insert(u.family_name.clone()) {
            family_names.push(u.family_name.clone());
        }
    }

    let mut out = format!(
        "Cannot disable {} because {} assigned voice(s) currently use it:\n\n",
        family_names.join(", "),
        usages.len()
    );
    const MAX_SHOWN: usize = 8;
    for (i, u) in usages.iter().enumerate() {
        if i >= MAX_SHOWN {
            out.push_str(&format!(
                "• ...and {} more assigned voice(s)\n",
                usages.len() - MAX_SHOWN
            ));
            break;
        }
        out.push_str(&format!("• {} → {}\n", u.location, u.voice_label));
    }
    out.push_str("\nTo disable this voice pack, keep your desired replacement pack enabled, reassign the voice(s) listed above in the Voices or Viewers tab, and then disable this pack.");
    out
}
