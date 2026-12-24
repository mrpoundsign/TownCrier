//! Single-pass `%token%`, `~global~`, list accessor, date/time, and `$math(...)$` interpolation.
//!
//! Ported from Go `internal/bot/template.go`.

use std::collections::HashMap;

use chrono::{DateTime, FixedOffset, Local};
use rand::Rng;
use tc_config::parse_bot_list;

use crate::math::{contains_math_expr, eval_math_expressions};
use crate::store::Store;

/// Callback returning a dynamic token value for a lookup key.
pub type TokenLookupFn<'a> = &'a dyn Fn(&str) -> Option<String>;
/// Callback returning channel metadata for `(target, field)`.
pub type ChannelInfoLookupFn<'a> = &'a dyn Fn(&str, &str) -> Option<String>;

/// Variable & argument lookup context for [`interpolate`].
#[derive(Default)]
pub struct TemplateContext<'a> {
    pub args: Option<&'a HashMap<String, String>>,
    pub action_vars: Option<&'a HashMap<String, String>>,
    pub store: Option<&'a Store>,
    pub platform: &'a str,
    pub user_id: &'a str,
    pub now_func: Option<&'a dyn Fn() -> DateTime<FixedOffset>>,
    pub lookup_obs: Option<TokenLookupFn<'a>>,
    pub lookup_cc: Option<TokenLookupFn<'a>>,
    pub lookup_overlay: Option<TokenLookupFn<'a>>,
    pub lookup_channel_info: Option<ChannelInfoLookupFn<'a>>,
}

/// Expands `%key%`, `~global~`, `%global.key%`, `%session.key%`, `%action.key%`,
/// `%user.key%`, `%random(min,max)%`, `%pick(a,b,c)%`, and inline `$math(...)$`
/// expressions in a single pass so substituted values containing `%` or `~` cannot
/// trigger recursive expansion.
pub fn interpolate(tmpl: &str, ctx: &TemplateContext<'_>) -> String {
    if tmpl.is_empty() {
        return String::new();
    }
    let has_pct = tmpl.contains('%');
    let has_tilde = tmpl.contains('~');
    let has_math = contains_math_expr(tmpl);
    if !has_pct && !has_tilde && !has_math {
        return tmpl.to_string();
    }

    let mut out = if has_pct || has_tilde {
        let mut b = String::with_capacity(tmpl.len() + 16);
        let bytes = tmpl.as_bytes();
        let mut i = 0usize;
        while i < tmpl.len() {
            let ch = bytes[i];
            if ch == b'%' {
                if let Some(end_rel) = tmpl[i + 1..].find('%') {
                    let token = &tmpl[i + 1..i + 1 + end_rel];
                    if let Some(replacement) = eval_token(token, ctx) {
                        b.push_str(&replacement);
                        i = i + 1 + end_rel + 1;
                        continue;
                    }
                }
                b.push('%');
                i += 1;
                continue;
            }
            if ch == b'~' {
                if let Some(end_rel) = tmpl[i + 1..].find('~') {
                    let token = &tmpl[i + 1..i + 1 + end_rel];
                    if let Some(replacement) = eval_tilde_global_token(token, ctx) {
                        b.push_str(&replacement);
                        i = i + 1 + end_rel + 1;
                        continue;
                    }
                }
                b.push('~');
                i += 1;
                continue;
            }
            let c = tmpl[i..].chars().next().unwrap();
            b.push(c);
            i += c.len_utf8();
        }
        b
    } else {
        tmpl.to_string()
    };

    if contains_math_expr(&out) {
        out = eval_math_expressions(&out);
    }
    out
}

fn eval_tilde_global_token(token: &str, ctx: &TemplateContext<'_>) -> Option<String> {
    let trimmed = token.trim();
    if trimmed.is_empty() || trimmed.chars().any(char::is_whitespace) {
        return None;
    }
    let store = ctx.store?;
    let (base_key, accessor) = split_var_key_and_accessor(trimmed);
    if base_key.is_empty() {
        return None;
    }
    if let Some(e) = store.get_global_var(base_key, false) {
        return Some(resolve_list_accessor(&e.value, accessor));
    }
    if let Some(e) = store.get_global_var(base_key, true) {
        return Some(resolve_list_accessor(&e.value, accessor));
    }
    None
}

fn ctx_now(ctx: &TemplateContext<'_>) -> DateTime<FixedOffset> {
    if let Some(f) = ctx.now_func {
        f()
    } else {
        let local = Local::now();
        local.with_timezone(local.offset())
    }
}

fn format_sb_date_layout(now: DateTime<FixedOffset>, raw_fmt: &str) -> String {
    // Convert Streamer.bot / .NET-style date tokens to chrono strftime patterns.
    // Order longer tokens before shorter ones in a single scan.
    let mut out = String::with_capacity(raw_fmt.len() + 8);
    let mut i = 0usize;
    while i < raw_fmt.len() {
        let rest = &raw_fmt[i..];
        let (tok, rep) = if rest.starts_with("yyyy") {
            ("yyyy", "%Y")
        } else if rest.starts_with("MMMM") {
            ("MMMM", "%B")
        } else if rest.starts_with("dddd") {
            ("dddd", "%A")
        } else if rest.starts_with("MMM") {
            ("MMM", "%b")
        } else if rest.starts_with("ddd") {
            ("ddd", "%a")
        } else if rest.starts_with("fff") {
            ("fff", "%3f")
        } else if rest.starts_with("yy") {
            ("yy", "%y")
        } else if rest.starts_with("MM") {
            ("MM", "%m")
        } else if rest.starts_with("dd") {
            ("dd", "%d")
        } else if rest.starts_with("HH") {
            ("HH", "%H")
        } else if rest.starts_with("hh") {
            ("hh", "%I")
        } else if rest.starts_with("mm") {
            ("mm", "%M")
        } else if rest.starts_with("ss") {
            ("ss", "%S")
        } else if rest.starts_with("tt") {
            ("tt", "%p")
        } else if rest.starts_with('M') {
            ("M", "%-m")
        } else if rest.starts_with('d') {
            ("d", "%-d")
        } else if rest.starts_with('h') {
            ("h", "%-I")
        } else if rest.starts_with('m') {
            ("m", "%-M")
        } else if rest.starts_with('s') {
            ("s", "%-S")
        } else {
            let ch = rest.chars().next().unwrap();
            if ch == '%' {
                out.push_str("%%");
            } else {
                out.push(ch);
            }
            i += ch.len_utf8();
            continue;
        };
        out.push_str(rep);
        i += tok.len();
    }
    now.format(&out).to_string()
}

fn eval_token(token: &str, ctx: &TemplateContext<'_>) -> Option<String> {
    let trimmed = token.trim();
    if trimmed.is_empty() {
        return None;
    }
    let lower = trimmed.to_ascii_lowercase();

    if lower.starts_with("random(") && trimmed.ends_with(')') {
        let inner = &trimmed["random(".len()..trimmed.len() - 1];
        let mut parts = inner.split(',');
        let (Some(p0), Some(p1), None) = (parts.next(), parts.next(), parts.next()) else {
            return None;
        };
        let (Ok(mut min_v), Ok(mut max_v)) = (p0.trim().parse::<i64>(), p1.trim().parse::<i64>())
        else {
            return None;
        };
        if max_v < min_v {
            std::mem::swap(&mut min_v, &mut max_v);
        }
        if min_v == max_v {
            return Some(min_v.to_string());
        }
        let val = rand::thread_rng().gen_range(min_v..=max_v);
        return Some(val.to_string());
    }

    if lower.starts_with("pick(") && trimmed.ends_with(')') {
        let inner = &trimmed["pick(".len()..trimmed.len() - 1];
        let parts: Vec<&str> = inner.split(',').collect();
        if parts.is_empty() {
            return None;
        }
        let idx = rand::thread_rng().gen_range(0..parts.len());
        return Some(parts[idx].trim().to_string());
    }

    if lower.starts_with("global.") {
        if let Some(store) = ctx.store {
            let raw_key = trimmed["global.".len()..].trim();
            let (base_key, accessor) = split_var_key_and_accessor(raw_key);
            if !base_key.is_empty() {
                if let Some(e) = store.get_global_var(base_key, false) {
                    return Some(resolve_list_accessor(&e.value, accessor));
                }
                if let Some(e) = store.get_global_var(base_key, true) {
                    return Some(resolve_list_accessor(&e.value, accessor));
                }
                return Some(resolve_list_accessor("", accessor));
            }
        }
    }

    if lower.starts_with("session.") {
        if let Some(store) = ctx.store {
            let raw_key = trimmed["session.".len()..].trim();
            let (base_key, accessor) = split_var_key_and_accessor(raw_key);
            if !base_key.is_empty() {
                if let Some(e) = store.get_global_var(base_key, true) {
                    return Some(resolve_list_accessor(&e.value, accessor));
                }
                return Some(resolve_list_accessor("", accessor));
            }
        }
    }

    if lower.starts_with("action.") || lower.starts_with("local.") {
        if let Some(av) = ctx.action_vars {
            let raw_key = trimmed.split_once('.').map(|(_, r)| r.trim()).unwrap_or("");
            let (base_key, accessor) = split_var_key_and_accessor(raw_key);
            if !base_key.is_empty() {
                if let Some(val) = av.get(base_key) {
                    return Some(resolve_list_accessor(val, accessor));
                }
                if let Some((_, val)) = av.iter().find(|(k, _)| k.eq_ignore_ascii_case(base_key)) {
                    return Some(resolve_list_accessor(val, accessor));
                }
                return Some(resolve_list_accessor("", accessor));
            }
        }
    }

    if let Some(lookup_ci) = ctx.lookup_channel_info {
        match lower.as_str() {
            "user.streamtitle" => {
                if let Some(v) = lookup_ci("user", "streamTitle") {
                    return Some(v);
                }
            }
            "user.category" => {
                if let Some(v) = lookup_ci("user", "category") {
                    return Some(v);
                }
            }
            "targetuser.streamtitle" => {
                if let Some(v) = lookup_ci("targetUser", "streamTitle") {
                    return Some(v);
                }
            }
            "targetuser.category" => {
                if let Some(v) = lookup_ci("targetUser", "category") {
                    return Some(v);
                }
            }
            _ => {}
        }
    }

    if lower.starts_with("user.") {
        if let Some(store) = ctx.store {
            let raw_key = trimmed["user.".len()..].trim();
            let (base_key, accessor) = split_var_key_and_accessor(raw_key);
            if !base_key.is_empty() {
                if let Some(e) = store.get_user_var(ctx.platform, ctx.user_id, base_key) {
                    return Some(resolve_list_accessor(&e.value, accessor));
                }
                return Some(resolve_list_accessor("", accessor));
            }
        }
    }

    if let Some(lookup_obs) = ctx.lookup_obs {
        let obs_key = match lower.as_str() {
            "obs.scene" | "obsscene" | "currentscene" => Some("scene".to_string()),
            "obs.previousscene" | "obspreviousscene" | "previousscene" => {
                Some("previous_scene".to_string())
            }
            "obs.previewscene" | "obspreviewscene" => Some("preview_scene".to_string()),
            "obs.connected" | "obsconnected" => Some("connected".to_string()),
            "obs.streaming" | "obsstreaming" => Some("streaming".to_string()),
            "obs.recording" | "obsrecording" => Some("recording".to_string()),
            _ if lower.starts_with("obs.muted(") && trimmed.ends_with(')') => {
                let inner = trimmed["obs.muted(".len()..trimmed.len() - 1]
                    .trim()
                    .trim_matches(['"', '\'']);
                if inner.is_empty() {
                    None
                } else {
                    Some(format!("muted:{inner}"))
                }
            }
            _ => None,
        };
        if let Some(k) = obs_key {
            if let Some(v) = lookup_obs(&k) {
                return Some(v);
            }
        }
    }

    if let Some(lookup_cc) = ctx.lookup_cc {
        if matches!(
            lower.as_str(),
            "cc.paused" | "ccpaused" | "subtitles.paused" | "subtitlespaused"
        ) {
            if let Some(v) = lookup_cc("paused") {
                return Some(v);
            }
        }
    }

    if let Some(lookup_ov) = ctx.lookup_overlay {
        let ov_key = if lower.starts_with("overlay.visible(") && trimmed.ends_with(')') {
            Some(
                trimmed["overlay.visible(".len()..trimmed.len() - 1]
                    .trim()
                    .trim_matches(['"', '\'']),
            )
        } else if lower.starts_with("overlay.visible:") {
            Some(
                trimmed["overlay.visible:".len()..]
                    .trim()
                    .trim_matches(['"', '\'']),
            )
        } else {
            None
        };
        if let Some(k) = ov_key.filter(|s| !s.is_empty()) {
            if let Some(v) = lookup_ov(k) {
                return Some(v);
            }
        }
    }

    if let Some(args) = ctx.args {
        if let Some(v) = args.get(trimmed) {
            return Some(v.clone());
        }
        if let Some((_, v)) = args.iter().find(|(k, _)| k.eq_ignore_ascii_case(trimmed)) {
            return Some(v.clone());
        }
    }

    match lower.as_str() {
        "date" => return Some(ctx_now(ctx).format("%Y/%m/%d").to_string()),
        "time" => return Some(ctx_now(ctx).format("%H:%M").to_string()),
        "longtime" => return Some(ctx_now(ctx).format("%H:%M:%S").to_string()),
        "unixtime" => return Some(ctx_now(ctx).timestamp().to_string()),
        "filedatetime" => return Some(ctx_now(ctx).format("%Y-%m-%d_%H-%M-%S").to_string()),
        "utcdate" => return Some(ctx_now(ctx).to_utc().format("%Y/%m/%d").to_string()),
        "utctime" => return Some(ctx_now(ctx).to_utc().format("%H:%M").to_string()),
        _ => {}
    }

    if lower.starts_with("date:") && trimmed.len() > "date:".len() {
        return Some(format_sb_date_layout(
            ctx_now(ctx),
            &trimmed["date:".len()..],
        ));
    }
    if lower.starts_with("time:") && trimmed.len() > "time:".len() {
        return Some(format_sb_date_layout(
            ctx_now(ctx),
            &trimmed["time:".len()..],
        ));
    }
    if lower.starts_with("utcdate:") && trimmed.len() > "utcdate:".len() {
        let utc = ctx_now(ctx).to_utc().fixed_offset();
        return Some(format_sb_date_layout(utc, &trimmed["utcdate:".len()..]));
    }
    if lower.starts_with("utctime:") && trimmed.len() > "utctime:".len() {
        let utc = ctx_now(ctx).to_utc().fixed_offset();
        return Some(format_sb_date_layout(utc, &trimmed["utctime:".len()..]));
    }

    None
}

fn split_var_key_and_accessor(key_expr: &str) -> (&str, &str) {
    let trimmed = key_expr.trim();
    if trimmed.is_empty() {
        return ("", "");
    }
    if trimmed.ends_with(']') {
        if let Some(lb) = trimmed.rfind('[') {
            if lb > 0 {
                let idx_str = trimmed[lb + 1..trimmed.len() - 1].trim();
                if idx_str.parse::<usize>().is_ok() {
                    return (trimmed[..lb].trim(), &trimmed[lb..]);
                }
            }
        }
    }
    let lower = trimmed.to_ascii_lowercase();
    for suf in [".count", ".length", ".join", ".random"] {
        if lower.ends_with(suf) && trimmed.len() > suf.len() {
            let cut = trimmed.len() - suf.len();
            return (trimmed[..cut].trim(), &trimmed[cut..]);
        }
    }
    (trimmed, "")
}

fn resolve_list_accessor(raw_val: &str, accessor: &str) -> String {
    if accessor.is_empty() {
        return raw_val.to_string();
    }
    let items = parse_bot_list(raw_val);
    match accessor.to_ascii_lowercase().as_str() {
        ".count" | ".length" => items.len().to_string(),
        ".join" => items.join(", "),
        ".random" => {
            if items.is_empty() {
                String::new()
            } else {
                let idx = rand::thread_rng().gen_range(0..items.len());
                items[idx].clone()
            }
        }
        _ if accessor.starts_with('[') && accessor.ends_with(']') => {
            let idx = accessor[1..accessor.len() - 1].trim().parse::<usize>();
            match idx {
                Ok(i) if i < items.len() => items[i].clone(),
                _ => String::new(),
            }
        }
        _ => raw_val.to_string(),
    }
}
