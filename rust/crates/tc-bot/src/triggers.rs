//! Cooldown tracking, command/voice/platform trigger matching, and event argument construction.
//!
//! Ported from Go `internal/bot/triggers.go`.

use std::collections::HashMap;
use std::sync::LazyLock;

use chrono::{DateTime, Duration, Utc};
use parking_lot::Mutex;
use regex::Regex;
use tc_chat::{Event, EventKind};
use tc_config::{BotCommandDef, BotTriggerDef, BotVoiceCommandDef};
use tc_phrase::expand;

use crate::store::Store;
use crate::voice_match::{
    match_tokens_contains, match_tokens_phonetic, normalize_voice_text, voice_tokens,
};

static DOTNET_NAMED_GROUP_RE: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"\(\?<([A-Za-z_][A-Za-z0-9_]*)>").expect("valid static regex"));

/// Translates Streamer.bot / .NET regex syntax (`(?I)`, `(?<name>...)`) into RE2/Rust regex syntax.
pub(crate) fn translate_dotnet_regex(pat: &str) -> String {
    let out = pat.replace("(?I)", "(?i)");
    DOTNET_NAMED_GROUP_RE
        .replace_all(&out, "(?P<$1>")
        .into_owned()
}

struct CooldownMaps {
    global: HashMap<String, DateTime<Utc>>,
    per_user: HashMap<String, DateTime<Utc>>,
}

/// Thread-safe global and per-user cooldown tracker.
pub(crate) struct CooldownTracker {
    maps: Mutex<CooldownMaps>,
}

impl CooldownTracker {
    pub(crate) fn new() -> Self {
        Self {
            maps: Mutex::new(CooldownMaps {
                global: HashMap::new(),
                per_user: HashMap::new(),
            }),
        }
    }

    pub(crate) fn allow_and_stamp(
        &self,
        key: &str,
        user_key: &str,
        global_sec: i32,
        user_sec: i32,
        now: DateTime<Utc>,
    ) -> bool {
        let mut m = self.maps.lock();
        if let Some(&exp) = m.global.get(key) {
            if now < exp {
                return false;
            }
        }
        if !user_key.is_empty() {
            let uk = format!("{key}|{user_key}");
            if let Some(&exp) = m.per_user.get(&uk) {
                if now < exp {
                    return false;
                }
            }
            if let Some(wk) = wildcard_user_key(user_key) {
                let wuk = format!("{key}|{wk}");
                if let Some(&exp) = m.per_user.get(&wuk) {
                    if now < exp {
                        return false;
                    }
                }
            }
        }

        if global_sec > 0 {
            m.global
                .insert(key.to_string(), now + Duration::seconds(global_sec as i64));
        }
        if user_sec > 0 && !user_key.is_empty() {
            m.per_user.insert(
                format!("{key}|{user_key}"),
                now + Duration::seconds(user_sec as i64),
            );
        }
        true
    }

    pub(crate) fn reset_global(&self, key: &str) {
        self.maps.lock().global.remove(key);
    }

    pub(crate) fn add_global(&self, key: &str, seconds: i32, now: DateTime<Utc>) {
        let mut m = self.maps.lock();
        if seconds <= 0 {
            m.global.remove(key);
            return;
        }
        let base = m
            .global
            .get(key)
            .copied()
            .filter(|&exp| exp > now)
            .unwrap_or(now);
        m.global
            .insert(key.to_string(), base + Duration::seconds(seconds as i64));
    }

    pub(crate) fn reset_user(&self, key: &str, platform: &str, user_id: &str) {
        let p = platform.trim().to_ascii_lowercase();
        let uid = user_id.trim().to_ascii_lowercase();
        if uid.is_empty() {
            return;
        }
        let prefix = format!("{key}|");
        let mut m = self.maps.lock();
        m.per_user.retain(|k, _| {
            let Some(rest) = k.strip_prefix(&prefix) else {
                return true;
            };
            let parts: Vec<&str> = rest.splitn(3, ':').collect();
            !(parts.len() >= 2
                && (p.is_empty() || parts[0] == p)
                && (parts[1] == uid || (parts.len() == 3 && parts[2] == uid)))
        });
    }

    pub(crate) fn add_user(
        &self,
        key: &str,
        platform: &str,
        user_id: &str,
        seconds: i32,
        now: DateTime<Utc>,
    ) {
        if seconds <= 0 {
            return;
        }
        let p = {
            let s = platform.trim().to_ascii_lowercase();
            if s.is_empty() {
                "twitch".to_string()
            } else {
                s
            }
        };
        let uid = user_id.trim().to_ascii_lowercase();
        if uid.is_empty() {
            return;
        }
        let wk = format!("{key}|{p}:{uid}:*");
        let mut m = self.maps.lock();
        let base = m
            .per_user
            .get(&wk)
            .copied()
            .filter(|&exp| exp > now)
            .unwrap_or(now);
        m.per_user
            .insert(wk, base + Duration::seconds(seconds as i64));
    }

    pub(crate) fn reset_all_users(&self, key: &str) {
        let prefix = format!("{key}|");
        self.maps
            .lock()
            .per_user
            .retain(|k, _| !k.starts_with(&prefix));
    }
}

fn wildcard_user_key(user_key: &str) -> Option<String> {
    let lower = user_key.trim().to_ascii_lowercase();
    let parts: Vec<&str> = lower.splitn(3, ':').collect();
    if parts.len() < 2 || parts[0].is_empty() || parts[1].is_empty() {
        return None;
    }
    Some(format!("{}:{}:*", parts[0], parts[1]))
}

pub(crate) fn strip_reply_mention_for_command(ev: &Event) -> String {
    let text = ev.text.trim();
    if !ev.is_reply || !text.starts_with('@') {
        return text.to_string();
    }
    let Some(sp) = text.find(char::is_whitespace) else {
        return text.to_string();
    };
    let mention = text[1..sp].trim_end_matches([',', ':']);
    let reply_user = ev.reply_to_user.trim();
    if reply_user.is_empty() || mention.eq_ignore_ascii_case(reply_user) {
        text[sp..].trim().to_string()
    } else {
        text.to_string()
    }
}

pub(crate) struct CommandMatch {
    pub raw_input: String,
    pub positional: Vec<String>,
    pub captures: HashMap<String, String>,
}

pub(crate) fn match_command_pattern(cmd: &BotCommandDef, text: &str) -> Option<CommandMatch> {
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return None;
    }
    let mode = {
        let m = cmd.match_mode.trim().to_ascii_lowercase();
        if m.is_empty() {
            "prefix".to_string()
        } else {
            m
        }
    };

    let mut candidates = Vec::with_capacity(1 + cmd.aliases.len());
    let trig = cmd.trigger.trim();
    if !trig.is_empty() {
        candidates.push(trig);
    }
    for a in &cmd.aliases {
        let ca = a.trim();
        if !ca.is_empty() {
            candidates.push(ca);
        }
    }
    if candidates.is_empty() {
        return None;
    }

    for pat in candidates {
        match mode.as_str() {
            "regex" => {
                let mut expr = translate_dotnet_regex(pat);
                if !cmd.case_sensitive && !expr.starts_with("(?i)") && !expr.starts_with("(?-i)") {
                    expr.insert_str(0, "(?i)");
                }
                let Ok(re) = Regex::new(&expr) else {
                    continue;
                };
                if let Some(caps) = re.captures(trimmed) {
                    let mut captures = HashMap::new();
                    for i in 0..caps.len() {
                        if let Some(m) = caps.get(i) {
                            captures.insert(format!("match[{i}]"), m.as_str().to_string());
                        } else {
                            captures.insert(format!("match[{i}]"), String::new());
                        }
                    }
                    for name in re.capture_names().flatten() {
                        let val = caps
                            .name(name)
                            .map(|m| m.as_str().to_string())
                            .unwrap_or_default();
                        captures.insert(name.to_string(), val);
                    }
                    let rest = if caps.len() > 1 {
                        caps.get(1)
                            .map(|m| m.as_str().trim().to_string())
                            .unwrap_or_default()
                    } else if let Some(m0) = caps.get(0) {
                        trimmed[m0.end()..].trim().to_string()
                    } else {
                        String::new()
                    };
                    let positional = rest.split_whitespace().map(ToString::to_string).collect();
                    return Some(CommandMatch {
                        raw_input: rest,
                        positional,
                        captures,
                    });
                }
            }
            "exact" => {
                let ok = if cmd.case_sensitive {
                    trimmed == pat
                } else {
                    trimmed.eq_ignore_ascii_case(pat)
                };
                if ok {
                    return Some(CommandMatch {
                        raw_input: String::new(),
                        positional: Vec::new(),
                        captures: HashMap::new(),
                    });
                }
            }
            _ => {
                // "prefix": exact token match followed by optional arguments
                let fields: Vec<&str> = trimmed.split_whitespace().collect();
                let Some(&head) = fields.first() else {
                    continue;
                };
                let ok = if cmd.case_sensitive {
                    head == pat
                } else {
                    head.eq_ignore_ascii_case(pat)
                };
                if ok {
                    let rest = trimmed[head.len()..].trim().to_string();
                    let positional = fields[1..].iter().map(|s| (*s).to_string()).collect();
                    return Some(CommandMatch {
                        raw_input: rest,
                        positional,
                        captures: HashMap::new(),
                    });
                }
            }
        }
    }
    None
}

pub(crate) fn user_authorized_for_command(cmd: &BotCommandDef, ev: &Event, store: &Store) -> bool {
    if !cmd.platforms.is_empty()
        && !cmd
            .platforms
            .iter()
            .any(|p| p.trim().eq_ignore_ascii_case(&ev.platform))
    {
        return false;
    }
    if cmd.allowed_roles.is_empty() && cmd.allowed_groups.is_empty() {
        return true;
    }
    for r in &cmd.allowed_roles {
        let cr = r.trim().to_ascii_lowercase();
        if cr == "everyone" {
            return true;
        }
        for user_role in &ev.roles {
            let ur = user_role.trim().to_ascii_lowercase();
            if ur == cr || (cr == "mod" && ur == "moderator") || (cr == "moderator" && ur == "mod")
            {
                return true;
            }
        }
    }
    if !cmd.allowed_groups.is_empty() {
        let uid = {
            let u = ev.user_id.trim();
            if u.is_empty() {
                ev.user_name.trim()
            } else {
                u
            }
        };
        for g in &cmd.allowed_groups {
            if store.is_user_in_group(g, &ev.platform, uid) {
                return true;
            }
        }
    }
    false
}

/// Evaluates a voice command definition against `transcript`, expanding `tc-phrase` choice groups
/// for non-regex match modes.
pub(crate) fn match_voice_phrase(vc: &BotVoiceCommandDef, transcript: &str) -> Option<String> {
    let trimmed = transcript.trim();
    let phrase_text = vc.phrase.trim();
    if trimmed.is_empty() || phrase_text.is_empty() {
        return None;
    }
    let mode = vc.match_mode.trim().to_ascii_lowercase();
    if mode == "regex" {
        let mut expr = phrase_text.to_string();
        if !expr.starts_with("(?i)") {
            expr.insert_str(0, "(?i)");
        }
        let re = Regex::new(&expr).ok()?;
        return if re.is_match(trimmed) {
            Some(trimmed.to_string())
        } else {
            None
        };
    }
    for candidate in expand(phrase_text) {
        if let Some(matched) = match_voice_phrase_candidate(&candidate, trimmed, &mode) {
            return Some(matched);
        }
    }
    None
}

fn match_voice_phrase_candidate(candidate: &str, trimmed: &str, mode: &str) -> Option<String> {
    match mode {
        "exact" => {
            let norm_t = normalize_voice_text(trimmed);
            let norm_p = normalize_voice_text(candidate);
            if norm_p.is_empty() {
                if trimmed.eq_ignore_ascii_case(candidate) {
                    return Some(trimmed.to_string());
                }
                return None;
            }
            if norm_t == norm_p {
                Some(trimmed.to_string())
            } else {
                None
            }
        }
        "phonetic" => {
            let spoken = voice_tokens(trimmed);
            let target = voice_tokens(candidate);
            if target.is_empty() {
                return if trimmed
                    .to_ascii_lowercase()
                    .contains(&candidate.to_ascii_lowercase())
                {
                    Some(trimmed.to_string())
                } else {
                    None
                };
            }
            match_tokens_phonetic(&spoken, &target).map(|_| trimmed.to_string())
        }
        _ => {
            // "contains"
            let spoken = voice_tokens(trimmed);
            let target = voice_tokens(candidate);
            if target.is_empty() {
                return if trimmed
                    .to_ascii_lowercase()
                    .contains(&candidate.to_ascii_lowercase())
                {
                    Some(trimmed.to_string())
                } else {
                    None
                };
            }
            match_tokens_contains(&spoken, &target).map(|_| trimmed.to_string())
        }
    }
}

fn is_any_paid_event_kind(k: EventKind) -> bool {
    matches!(
        k,
        EventKind::Cheer
            | EventKind::SuperChat
            | EventKind::SuperSticker
            | EventKind::Gift
            | EventKind::CharityDonation
    )
}

fn trigger_event_numeric_value(ev: &Event) -> f64 {
    match ev.kind {
        EventKind::Raid
        | EventKind::OutgoingRaid
        | EventKind::GiftSub
        | EventKind::WatchStreak
        | EventKind::Like => {
            if ev.count > 0 {
                ev.count as f64
            } else {
                ev.amount
            }
        }
        EventKind::Gift | EventKind::BitsBadgeTier => {
            if ev.amount > 0.0 {
                ev.amount
            } else {
                ev.count as f64
            }
        }
        EventKind::Resub => {
            if ev.amount > 0.0 {
                ev.amount
            } else {
                ev.months as f64
            }
        }
        _ => ev.amount,
    }
}

fn item_filter_applies_to_kind(k: EventKind) -> bool {
    matches!(
        k,
        EventKind::Redemption | EventKind::Gift | EventKind::SuperSticker | EventKind::Cheer
    )
}

fn match_item_filter(filter: &str, candidate: &str, mode: &str) -> bool {
    let f = filter.trim();
    let c = candidate.trim();
    if f.is_empty() || c.is_empty() {
        return false;
    }
    match mode.trim().to_ascii_lowercase().as_str() {
        "contains" => c.to_ascii_lowercase().contains(&f.to_ascii_lowercase()),
        "regex" => {
            let mut expr = f.to_string();
            if !expr.starts_with("(?i)") && !expr.starts_with("(?-i)") {
                expr.insert_str(0, "(?i)");
            }
            Regex::new(&expr).is_ok_and(|re| re.is_match(c))
        }
        _ => f.eq_ignore_ascii_case(c),
    }
}

pub(crate) fn match_platform_trigger(tr: &BotTriggerDef, ev: &Event) -> bool {
    if !tr.enabled || !tr.source.trim().eq_ignore_ascii_case("platform_event") {
        return false;
    }
    let p = tr.platform.trim();
    if !p.is_empty() && !p.eq_ignore_ascii_case(&ev.platform) {
        return false;
    }
    let k = tr.event_kind.trim();
    if !k.is_empty() {
        if k.eq_ignore_ascii_case("first_words") {
            return false;
        }
        if k.eq_ignore_ascii_case("any_paid") {
            if !is_any_paid_event_kind(ev.kind) {
                return false;
            }
        } else if !k.eq_ignore_ascii_case(ev.kind.as_str()) {
            return false;
        }
    }
    if tr.min_amount > 0.0 || tr.max_amount > 0.0 {
        let val = trigger_event_numeric_value(ev);
        if tr.min_amount > 0.0 && val < tr.min_amount {
            return false;
        }
        if tr.max_amount > 0.0 && val > tr.max_amount {
            return false;
        }
    }
    let rf = tr.reward_filter.trim();
    if !rf.is_empty() && item_filter_applies_to_kind(ev.kind) {
        let matched = match_item_filter(rf, &ev.reward_title, &tr.item_filter_mode)
            || match_item_filter(rf, &ev.reward_id, &tr.item_filter_mode)
            || match_item_filter(rf, &ev.item_name, &tr.item_filter_mode);
        if !matched {
            return false;
        }
    }
    true
}

pub(crate) fn build_event_args(
    ev: &Event,
    raw_input: &str,
    positional: &[String],
) -> HashMap<String, String> {
    let mut user = ev.user_name.trim().to_string();
    let mut disp = ev.display_name.trim().to_string();
    if disp.is_empty() {
        disp = user.clone();
    }
    if user.is_empty() {
        user = disp.clone();
    }
    let target_user = if let Some(first) = positional.first() {
        first.trim().trim_start_matches('@').to_string()
    } else if !ev.recipient.is_empty() {
        ev.recipient.trim().trim_start_matches('@').to_string()
    } else if ev.kind == EventKind::Raid {
        user.clone()
    } else {
        String::new()
    };

    let amount_str = if ev.amount > 0.0 {
        format!("{}", ev.amount)
    } else if ev.count > 0 {
        ev.count.to_string()
    } else if ev.months > 0 {
        ev.months.to_string()
    } else {
        String::new()
    };

    let mut reward = ev.reward_title.trim().to_string();
    let mut item = ev.item_name.trim().to_string();
    if item.is_empty() {
        item = reward.clone();
    }
    if reward.is_empty() {
        reward = item.clone();
    }

    let count_str = if ev.count > 0 {
        ev.count.to_string()
    } else {
        String::new()
    };
    let unit_amount_str = if ev.unit_amount > 0.0 {
        format!("{}", ev.unit_amount)
    } else {
        String::new()
    };
    let months_str = if ev.months > 0 {
        ev.months.to_string()
    } else {
        String::new()
    };
    let redemption_id = if ev.kind == EventKind::Redemption {
        ev.id.clone()
    } else {
        String::new()
    };

    let mut is_broadcaster = false;
    let mut is_moderator = false;
    let mut is_vip = false;
    let mut is_subscribed = false;
    let mut is_founder = false;
    for r in &ev.roles {
        match r.trim().to_ascii_lowercase().as_str() {
            "broadcaster" | "streamer" | "owner" => is_broadcaster = true,
            "mod" | "moderator" => is_moderator = true,
            "vip" => is_vip = true,
            "subscriber" | "sub" => is_subscribed = true,
            "founder" => {
                is_founder = true;
                is_subscribed = true;
            }
            _ => {}
        }
    }
    let role_rank = if is_broadcaster {
        "4"
    } else if is_moderator {
        "3"
    } else if is_vip {
        "2"
    } else if is_subscribed {
        "1"
    } else {
        "0"
    };

    let mut args = HashMap::with_capacity(48 + positional.len() * 3);
    args.insert("user".into(), user.clone());
    args.insert("userName".into(), user.to_ascii_lowercase());
    args.insert("userId".into(), ev.user_id.clone());
    args.insert("userType".into(), ev.platform.trim().to_ascii_lowercase());
    args.insert("displayName".into(), disp);
    args.insert("platform".into(), ev.platform.clone());
    args.insert("channel".into(), ev.channel.clone());
    args.insert("kind".into(), ev.kind.as_str().to_string());
    args.insert("message".into(), ev.text.clone());
    args.insert("messageId".into(), ev.id.clone());
    args.insert("msgId".into(), ev.id.clone());
    args.insert("color".into(), ev.user_color.clone());
    args.insert("rawInput".into(), raw_input.to_string());
    args.insert("rawInputEscaped".into(), escape_sb_arg_string(raw_input));
    args.insert("rawInputUrlEncoded".into(), query_escape(raw_input));
    args.insert("targetUser".into(), target_user);
    args.insert("amount".into(), amount_str.clone());
    args.insert("currency".into(), ev.currency.clone());
    args.insert("item".into(), item);
    args.insert("count".into(), count_str.clone());
    args.insert("unitAmount".into(), unit_amount_str);
    args.insert("months".into(), months_str.clone());
    args.insert("subTier".into(), ev.sub_tier.clone());
    args.insert("reward".into(), reward.clone());
    args.insert("rewardId".into(), ev.reward_id.clone());
    args.insert("redemptionId".into(), redemption_id);
    args.insert("roles".into(), ev.roles.join(","));
    args.insert("role".into(), role_rank.into());
    args.insert("isBroadcaster".into(), is_broadcaster.to_string());
    args.insert("isModerator".into(), is_moderator.to_string());
    args.insert("isVip".into(), is_vip.to_string());
    args.insert("isSubscribed".into(), is_subscribed.to_string());
    args.insert("isSubscriber".into(), is_subscribed.to_string());
    args.insert("isFounder".into(), is_founder.to_string());
    args.insert("isReply".into(), ev.is_reply.to_string());
    args.insert("replyUser".into(), ev.reply_to_user.clone());
    args.insert(
        "reply.userName".into(),
        if ev.is_reply {
            ev.reply_to_user.clone()
        } else {
            String::new()
        },
    );
    args.insert(
        "reply.msgBody".into(),
        if ev.is_reply {
            ev.reply_to_text.trim().to_string()
        } else {
            String::new()
        },
    );
    args.insert("userGroups".into(), String::new());

    match ev.kind {
        EventKind::Cheer => {
            args.insert("bits".into(), (ev.amount as i64).to_string());
        }
        EventKind::Sub | EventKind::Resub | EventKind::GiftSub | EventKind::GiftRedemption => {
            args.insert("tier".into(), ev.sub_tier.clone());
            args.insert("cumulative".into(), months_str.clone());
            args.insert("cumulativeMonths".into(), months_str.clone());
            args.insert("monthsSubscribed".into(), months_str.clone());
            args.insert("streakMonths".into(), months_str);
            args.insert("recipientUser".into(), ev.recipient.clone());
            args.insert(
                "recipientUserName".into(),
                ev.recipient.trim().to_ascii_lowercase(),
            );
            args.insert("gifts".into(), count_str);
        }
        EventKind::Raid | EventKind::OutgoingRaid => {
            args.insert("viewers".into(), count_str);
        }
        EventKind::Redemption => {
            args.insert("rewardName".into(), reward.clone());
            args.insert("rewardTitle".into(), reward);
            args.insert("rewardCost".into(), amount_str);
            args.insert("input".into(), ev.text.clone());
        }
        _ => {}
    }

    for (i, p) in positional.iter().enumerate() {
        args.insert(format!("arg{i}"), p.clone());
        args.insert(format!("input{i}"), p.clone());
        args.insert(format!("inputUrlEncoded{i}"), query_escape(p));
    }
    args
}

/// Escapes a string matching Streamer.bot's `rawInputEscaped` argument convention.
pub(crate) fn escape_sb_arg_string(s: &str) -> String {
    if s.is_empty() {
        return String::new();
    }
    let mut b = String::with_capacity(s.len() + 4);
    for ch in s.chars() {
        match ch {
            '\\' => b.push_str(r"\\"),
            '"' => b.push_str(r#"\""#),
            '\r' => b.push_str(r"\r"),
            '\n' => b.push_str(r"\n"),
            '\t' => b.push_str(r"\t"),
            c => b.push(c),
        }
    }
    b
}

/// Percent-encodes `s` matching Go `url.QueryEscape` (space as `+`, uppercase hex).
fn query_escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for byte in s.bytes() {
        match byte {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                out.push(byte as char);
            }
            b' ' => out.push('+'),
            b => {
                const HEX: &[u8; 16] = b"0123456789ABCDEF";
                out.push('%');
                out.push(HEX[(b >> 4) as usize] as char);
                out.push(HEX[(b & 0x0F) as usize] as char);
            }
        }
    }
    out
}
