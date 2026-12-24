//! Platform ReadRules evaluation, mention extraction, broadcaster handle normalization,
//! and reply/mention ignore filtering.
//!
//! Ported from Go `pkg/chat/rules.go`.

use std::collections::HashSet;

use tc_config::{
    normalize_ignore_mentions_mode, ReadRules, IGNORE_MENTIONS_ALL, IGNORE_MENTIONS_OFF,
    IGNORE_MENTIONS_REPLIES_AND_LEADING,
};

use crate::event::{Event, EventKind};

/// Determines whether an event passes platform `ReadRules` (PRD D18).
///
/// Returns `(should_speak, modified_text)`. When a command prefix is matched and stripped,
/// `modified_text` contains the remaining message body; otherwise it is empty.
pub fn evaluate_read_rules(event: Option<&Event>, rules: &ReadRules) -> (bool, String) {
    let Some(event) = event else {
        return (false, String::new());
    };

    // Stream notification events are governed by their dedicated Notification Events toggles.
    if event.kind != EventKind::Message {
        return (true, String::new());
    }

    // 1. Role Gate check (D18)
    if rules.role_gated {
        let mut matched_role = false;
        let min_level = rules.min_fan_club_level.max(1);
        for allowed in &rules.roles {
            if allowed.eq_ignore_ascii_case("fan_club") {
                if event.fan_club_level >= min_level
                    || (min_level == 1 && has_role(&event.roles, "fan_club"))
                {
                    matched_role = true;
                    break;
                }
                continue;
            }
            if has_role(&event.roles, allowed) {
                matched_role = true;
                break;
            }
        }
        if !matched_role {
            return (false, String::new());
        }
    }

    // 2. Paid chat messages
    if event.is_paid_or_event() && (rules.paid_only || rules.all_chat) {
        return (true, String::new());
    }

    if rules.paid_only && !rules.all_chat && !rules.prefix_only {
        return (false, String::new());
    }

    // Mode: PrefixOnly
    if rules.prefix_only {
        let prefix = {
            let trimmed = rules.prefix.trim();
            if trimmed.is_empty() {
                "!tts"
            } else {
                trimmed
            }
        };
        let trimmed_text = event.text.trim();
        let lower_text = trimmed_text.to_lowercase();
        let lower_prefix = prefix.to_lowercase();
        if lower_text.starts_with(&lower_prefix) {
            let remaining = trimmed_text
                .chars()
                .skip(prefix.chars().count())
                .collect::<String>()
                .trim()
                .to_string();
            return (true, remaining);
        }
        if !rules.all_chat {
            return (false, String::new());
        }
    }

    // Mode: AllChat
    if rules.all_chat {
        if rules.ignore_prefixes {
            let default_ignored = ["!".to_string()];
            let prefixes: &[String] = if rules.ignored_prefixes.is_empty() {
                &default_ignored
            } else {
                &rules.ignored_prefixes
            };
            let lower_text = event.text.trim().to_lowercase();
            for p in prefixes {
                let p_low = p.trim().to_lowercase();
                if !p_low.is_empty() && lower_text.starts_with(&p_low) {
                    return (false, String::new());
                }
            }
        }
        return (true, String::new());
    }

    (false, String::new())
}

fn has_role(roles: &[String], target: &str) -> bool {
    roles.iter().any(|r| r.eq_ignore_ascii_case(target))
}

fn is_mention_rune(c: char) -> bool {
    c.is_alphabetic() || c.is_numeric() || matches!(c, '_' | '-' | '.')
}

fn is_opening_punct(c: char) -> bool {
    matches!(c, '(' | '[' | '{' | '"' | '\'' | '<' | '“' | '‘')
}

/// Scans `text` for `@username` tokens (where `@` is at start of text or preceded by whitespace
/// or opening punctuation) and returns deduplicated usernames without the leading `@`.
/// Email addresses like `"user@example.com"` and bare `"@"` symbols are ignored.
pub fn extract_mentions(text: &str) -> Vec<String> {
    let chars: Vec<char> = text.chars().collect();
    let n = chars.len();
    let mut out = Vec::new();
    let mut seen = HashSet::new();

    let mut i = 0usize;
    while i < n {
        if chars[i] != '@' {
            i += 1;
            continue;
        }
        if i > 0 {
            let prev = chars[i - 1];
            if !prev.is_whitespace() && !is_opening_punct(prev) {
                i += 1;
                continue;
            }
        }
        let start = i + 1;
        let mut end = start;
        while end < n && is_mention_rune(chars[end]) {
            end += 1;
        }
        if end == start {
            i += 1;
            continue;
        }
        if end < n && chars[end] == '@' {
            i = end + 1;
            continue;
        }
        let raw_token: String = chars[start..end].iter().collect();
        let token = raw_token.trim_end_matches(['.', '-']);
        if !token.is_empty() && seen.insert(token.to_lowercase()) {
            out.push(token.to_string());
        }
        i = end;
    }
    out
}

/// Checks whether `text` begins with an `@username` mention (optionally after leading
/// whitespace or opening punctuation) and returns the username without `@`.
pub fn extract_leading_mention(text: &str) -> Option<String> {
    let chars: Vec<char> = text.trim().chars().collect();
    let mut idx = 0usize;
    while idx < chars.len() && is_opening_punct(chars[idx]) {
        idx += 1;
    }
    if idx >= chars.len() || chars[idx] != '@' {
        return None;
    }
    let start = idx + 1;
    let mut end = start;
    while end < chars.len() && is_mention_rune(chars[end]) {
        end += 1;
    }
    if end == start || (end < chars.len() && chars[end] == '@') {
        return None;
    }
    let raw_token: String = chars[start..end].iter().collect();
    let token = raw_token.trim_end_matches(['.', '-']);
    if token.is_empty() {
        None
    } else {
        Some(token.to_string())
    }
}

/// Extracts the canonical lowercase username/handle from a platform account setting, stripping
/// URL schemes/hosts, `/live` paths, Kick `#chatroom_id` suffixes, and leading `@`.
pub fn normalize_broadcaster_handle(account_name: &str) -> String {
    let mut s = account_name.trim().to_string();
    if s.is_empty() {
        return String::new();
    }

    if let Some(scheme_pos) = s.find("://") {
        let after_scheme = &s[scheme_pos + 3..];
        if let Some(path_start) = after_scheme.find('/') {
            let path = &after_scheme[path_start..];
            if !path.is_empty() {
                s = path.to_string();
            }
        }
    } else {
        let lower = s.to_lowercase();
        for dom in [
            "twitch.tv/",
            "www.twitch.tv/",
            "youtube.com/",
            "www.youtube.com/",
            "kick.com/",
            "www.kick.com/",
            "tiktok.com/",
            "www.tiktok.com/",
        ] {
            if let Some(idx) = lower.find(dom) {
                s = s[idx + dom.len()..].to_string();
                break;
            }
        }
    }

    if let Some(hash_idx) = s.find('#') {
        s.truncate(hash_idx);
    }
    if let Some(q_idx) = s.find('?') {
        s.truncate(q_idx);
    }

    let mut slice = s.trim_matches('/');
    if slice.len() >= 5 && slice[slice.len() - 5..].eq_ignore_ascii_case("/live") {
        slice = &slice[..slice.len() - 5];
    }
    let lower_path = slice.to_lowercase();
    if lower_path.starts_with("c/") {
        slice = &slice[2..];
    } else if lower_path.starts_with("channel/") {
        slice = &slice[8..];
    } else if lower_path.starts_with("user/") {
        slice = &slice[5..];
    }
    if let Some(slash_idx) = slice.find('/') {
        slice = &slice[..slash_idx];
    }

    slice.trim().trim_start_matches('@').trim().to_lowercase()
}

/// Reports whether a chat message should be skipped based on the effective ignore-mentions mode
/// (`"off"`, `"replies_and_leading"`, `"all"`) and `allow_broadcaster`.
/// Stream notification events and paid chat messages are never ignored.
pub fn should_ignore_mention_or_reply(
    event: Option<&Event>,
    mode: &str,
    allow_broadcaster: bool,
    broadcaster_account: &str,
) -> bool {
    let Some(event) = event else {
        return false;
    };
    if event.kind != EventKind::Message || event.is_paid_or_event() {
        return false;
    }

    let norm_mode = normalize_ignore_mentions_mode(mode);
    if norm_mode == IGNORE_MENTIONS_OFF {
        return false;
    }

    let broadcaster = normalize_broadcaster_handle(broadcaster_account);
    let owned_mentions;
    let mentions: &[String] = if event.mentions.is_empty() {
        owned_mentions = extract_mentions(&event.text);
        &owned_mentions
    } else {
        &event.mentions
    };
    let leading_user = extract_leading_mention(&event.text);
    let reply_user = normalize_broadcaster_handle(&event.reply_to_user);

    match norm_mode {
        IGNORE_MENTIONS_REPLIES_AND_LEADING => {
            if !event.is_reply && leading_user.is_none() {
                return false;
            }
            if allow_broadcaster && !broadcaster.is_empty() {
                if event.is_reply {
                    if !reply_user.is_empty() {
                        let leading_ok = leading_user
                            .as_deref()
                            .is_none_or(|l| l.eq_ignore_ascii_case(&broadcaster));
                        return !(reply_user.eq_ignore_ascii_case(&broadcaster) && leading_ok);
                    }
                    if let Some(lead) = leading_user.as_deref() {
                        if lead.eq_ignore_ascii_case(&broadcaster) {
                            return false;
                        }
                    }
                    return true;
                }
                if let Some(lead) = leading_user.as_deref() {
                    if lead.eq_ignore_ascii_case(&broadcaster) {
                        return false;
                    }
                }
            }
            true
        }
        IGNORE_MENTIONS_ALL => {
            if !event.is_reply && mentions.is_empty() && leading_user.is_none() {
                return false;
            }
            if allow_broadcaster && !broadcaster.is_empty() {
                let mut targets = Vec::new();
                if event.is_reply && !reply_user.is_empty() {
                    targets.push(reply_user.clone());
                }
                if let Some(lead) = leading_user.as_deref() {
                    targets.push(lead.to_string());
                }
                for m in mentions {
                    let clean = normalize_broadcaster_handle(m);
                    if !clean.is_empty() {
                        targets.push(clean);
                    }
                }
                if !targets.is_empty()
                    && targets.iter().all(|t| t.eq_ignore_ascii_case(&broadcaster))
                {
                    return false;
                }
            }
            true
        }
        _ => false,
    }
}
