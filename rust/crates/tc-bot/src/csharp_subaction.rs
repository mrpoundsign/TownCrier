//! C# sidecar plugin action metadata helpers, follow-age calendar formatting,
//! and updated plugin argument merging.
//!
//! Ported from Go `internal/bot/csharp_subaction.go`.

use std::collections::HashMap;

use chrono::{DateTime, Datelike, NaiveDate, Timelike, Utc};
use tc_config::{BotCSharpScriptDef, BotSubActionDef};
use tc_proto::plugin::v1::{action_value::Kind, ActionArgs, ActionValue};

const TC_META_PREFIX: &str = "__tc_";
const TC_UNSET_ARGS_KEY: &str = "__tc_unset_args";

/// Formatted calendar components returned by [`format_follow_age_components`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FollowAgeComponents {
    pub long_str: String,
    pub short_str: String,
    pub years: i32,
    pub months: i32,
    pub days: i32,
    pub hours: i32,
    pub mins: i32,
    pub secs: i32,
}

pub(crate) fn is_csharp_plugin_action(action_id: &str) -> bool {
    matches!(
        action_id.trim(),
        "run_csharp_script" | "run_csharp_method" | "compile_csharp_script"
    )
}

pub(crate) fn format_csharp_plugin_trace_title(sa: &BotSubActionDef) -> String {
    match sa.plugin_action_id.trim() {
        "run_csharp_method" => {
            if let Some(m) = sa
                .params
                .get("method")
                .map(|s| s.trim())
                .filter(|s| !s.is_empty())
            {
                format!("C# Method ({m})")
            } else {
                "C# Method".to_string()
            }
        }
        "compile_csharp_script" => "C# Compile Check".to_string(),
        _ => "C# Script (Execute)".to_string(),
    }
}

fn set_pb_str(pb_args: &mut ActionArgs, k: &str, v: impl Into<String>) {
    pb_args.args.insert(
        k.to_string(),
        ActionValue {
            kind: Some(Kind::StringVal(v.into())),
        },
    );
}

#[allow(clippy::too_many_arguments)]
pub(crate) fn populate_csharp_plugin_args(
    pb_args: &mut ActionArgs,
    sa: &BotSubActionDef,
    script_def: Option<&BotCSharpScriptDef>,
    args: &HashMap<String, String>,
    platform: &str,
    channel: &str,
    user_id: &str,
    reply_id: &str,
    is_test: bool,
) {
    let eff_platform = {
        let p = platform.trim();
        if p.is_empty() {
            args.get("platform").map(|s| s.trim()).unwrap_or("")
        } else {
            p
        }
    };
    let eff_channel = {
        let c = channel.trim();
        if c.is_empty() {
            args.get("channel").map(|s| s.trim()).unwrap_or("")
        } else {
            c
        }
    };
    let eff_user_id = {
        let u = user_id.trim();
        if u.is_empty() {
            args.get("userId").map(|s| s.trim()).unwrap_or("")
        } else {
            u
        }
    };
    let eff_reply_id = {
        let r = reply_id.trim();
        if r.is_empty() {
            args.get("messageId").map(|s| s.trim()).unwrap_or("")
        } else {
            r
        }
    };

    if !eff_platform.is_empty()
        && args
            .get("commandSource")
            .map(|s| s.trim().is_empty())
            .unwrap_or(true)
    {
        set_pb_str(pb_args, "commandSource", eff_platform);
    }

    if args
        .get("targetUser")
        .map(|s| s.trim().is_empty())
        .unwrap_or(true)
    {
        pb_args.args.remove("targetUser");
    }

    // Streamer.bot exposes display name in "user" and lowercase login in "userName".
    if let Some(disp) = args
        .get("displayName")
        .map(|s| s.trim())
        .filter(|s| !s.is_empty())
    {
        let user_name_empty = args
            .get("userName")
            .map(|s| s.trim().is_empty())
            .unwrap_or(true);
        if user_name_empty {
            if let Some(u) = args.get("user").map(|s| s.trim()).filter(|s| !s.is_empty()) {
                set_pb_str(pb_args, "userName", u);
            }
        }
        set_pb_str(pb_args, "user", disp);
    }

    let mut method = sa
        .params
        .get("method")
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    if method.is_empty() && sa.plugin_action_id.trim() == "run_csharp_script" {
        method = "Execute".to_string();
    }

    let mut script_id = sa
        .params
        .get("script_id")
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    let mut script_name = sa
        .params
        .get("script_name")
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    let mut script_code = sa.params.get("code").cloned().unwrap_or_default();
    let mut refs: &[String] = &[];
    if let Some(def) = script_def {
        if !def.id.is_empty() {
            script_id = def.id.clone();
        }
        if !def.name.is_empty() {
            script_name = def.name.clone();
        }
        if !def.code.is_empty() {
            script_code = def.code.clone();
        }
        refs = &def.references;
    }
    let refs_json = if refs.is_empty() {
        "[]".to_string()
    } else {
        serde_json::to_string(refs).unwrap_or_else(|_| "[]".to_string())
    };

    set_pb_str(pb_args, "__tc_script_id", script_id);
    set_pb_str(pb_args, "__tc_script_name", script_name);
    set_pb_str(pb_args, "__tc_script_code", script_code);
    set_pb_str(pb_args, "__tc_script_refs", refs_json);
    set_pb_str(pb_args, "__tc_method", method);
    set_pb_str(pb_args, "__tc_platform", eff_platform);
    set_pb_str(pb_args, "__tc_channel", eff_channel);
    set_pb_str(pb_args, "__tc_user_id", eff_user_id);
    set_pb_str(pb_args, "__tc_reply_id", eff_reply_id);
    set_pb_str(
        pb_args,
        "__tc_event_source",
        map_csharp_event_source(eff_platform, args),
    );
    set_pb_str(
        pb_args,
        "__tc_event_type",
        map_csharp_event_type(eff_platform, args, is_test),
    );
    set_pb_str(pb_args, "__tc_is_test", is_test.to_string());
}

fn map_csharp_event_source(platform: &str, args: &HashMap<String, String>) -> &'static str {
    match platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => "Twitch",
        "youtube" => "YouTube",
        "kick" => "Kick",
        "tiktok" => "TikTok",
        "obs" => "Obs",
        _ => {
            if args.get("obsEvent").is_some_and(|s| !s.trim().is_empty()) {
                "Obs"
            } else if args.get("command").is_some_and(|s| !s.trim().is_empty()) {
                "Command"
            } else {
                "General"
            }
        }
    }
}

fn map_csharp_event_type(
    platform: &str,
    args: &HashMap<String, String>,
    is_test: bool,
) -> &'static str {
    if let Some(et) = args
        .get("eventType")
        .map(|s| s.trim())
        .filter(|s| !s.is_empty())
    {
        return match et {
            "CommandTriggered" => "CommandTriggered",
            "TimedAction" => "TimedAction",
            "Test" => "Test",
            _ => "Custom",
        };
    }
    if args.get("command").is_some_and(|s| !s.trim().is_empty()) {
        return "CommandTriggered";
    }
    if args.get("timerName").is_some_and(|s| !s.trim().is_empty()) {
        return "TimedAction";
    }
    if let Some(oe) = args
        .get("obsEvent")
        .map(|s| s.trim())
        .filter(|s| !s.is_empty())
    {
        let out_active_false = args
            .get("outputActive")
            .is_some_and(|s| s.trim().eq_ignore_ascii_case("false"));
        return match oe {
            "CurrentProgramSceneChanged" => "ObsSceneChanged",
            "StreamStateChanged" if out_active_false => "ObsStreamingStopped",
            "StreamStateChanged" => "ObsStreamingStarted",
            "RecordStateChanged" if out_active_false => "ObsRecordingStopped",
            "RecordStateChanged" => "ObsRecordingStarted",
            _ => "ObsEvent",
        };
    }
    let kind = args
        .get("kind")
        .map(|s| s.trim().to_ascii_lowercase())
        .unwrap_or_default();
    match (platform.trim().to_ascii_lowercase().as_str(), kind.as_str()) {
        ("twitch", "message") => "TwitchChatMessage",
        ("twitch", "announcement") => "TwitchAnnouncement",
        ("twitch", "follow") => "TwitchFollow",
        ("twitch", "sub") => "TwitchSub",
        ("twitch", "resub") => "TwitchReSub",
        ("twitch", "giftsub" | "gift_sub" | "gift_redemption") => "TwitchGiftSub",
        ("twitch", "cheer") => "TwitchCheer",
        ("twitch", "raid") => "TwitchRaid",
        ("twitch", "redemption") => "TwitchRewardRedemption",
        ("youtube", "message") => "YouTubeMessage",
        ("youtube", "superchat" | "super_chat") => "YouTubeSuperChat",
        ("youtube", "supersticker" | "super_sticker") => "YouTubeSuperSticker",
        ("youtube", "sub" | "resub") => "YouTubeNewSponsor",
        ("youtube", "giftsub" | "gift_sub") => "YouTubeGiftMembershipReceived",
        ("kick", "message") => "KickChatMessage",
        ("kick", "follow") => "KickFollow",
        ("kick", "sub") => "KickSubscription",
        ("kick", "resub") => "KickResubscription",
        ("kick", "giftsub" | "gift_sub") => "KickGiftSubscription",
        _ if is_test => "Test",
        _ => "Custom",
    }
}

/// Computes human-readable long/short follow age durations and calendar components.
pub fn format_follow_age_components(
    from: DateTime<Utc>,
    now: DateTime<Utc>,
) -> FollowAgeComponents {
    if from > now {
        return FollowAgeComponents {
            long_str: "less than a minute".to_string(),
            short_str: "<1m".to_string(),
            years: 0,
            months: 0,
            days: 0,
            hours: 0,
            mins: 0,
            secs: 0,
        };
    }

    let mut years = now.year() - from.year();
    let mut months = now.month() as i32 - from.month() as i32;
    let mut days = now.day() as i32 - from.day() as i32;
    let mut hours = now.hour() as i32 - from.hour() as i32;
    let mut mins = now.minute() as i32 - from.minute() as i32;
    let mut secs = now.second() as i32 - from.second() as i32;

    if secs < 0 {
        secs += 60;
        mins -= 1;
    }
    if mins < 0 {
        mins += 60;
        hours -= 1;
    }
    if hours < 0 {
        hours += 24;
        days -= 1;
    }
    if days < 0 {
        days += days_in_month(now.year(), now.month() as i32 - 1);
        months -= 1;
    }
    if months < 0 {
        months += 12;
        years -= 1;
    }

    let mut long_parts = Vec::new();
    let mut short_parts = Vec::new();
    let mut add_part = |val: i32, singular: &str, plural: &str, short_unit: &str| {
        if val <= 0 {
            return;
        }
        let unit = if val == 1 { singular } else { plural };
        long_parts.push(format!("{val} {unit}"));
        short_parts.push(format!("{val}{short_unit}"));
    };

    add_part(years, "year", "years", "y");
    add_part(months, "month", "months", "mo");
    add_part(days, "day", "days", "d");
    if years == 0 && months == 0 && days == 0 {
        add_part(hours, "hour", "hours", "h");
        add_part(mins, "minute", "minutes", "m");
    }

    if long_parts.is_empty() {
        FollowAgeComponents {
            long_str: "less than a minute".to_string(),
            short_str: "<1m".to_string(),
            years,
            months,
            days,
            hours,
            mins,
            secs,
        }
    } else {
        FollowAgeComponents {
            long_str: long_parts.join(", "),
            short_str: short_parts.join(" "),
            years,
            months,
            days,
            hours,
            mins,
            secs,
        }
    }
}

fn days_in_month(mut year: i32, mut month: i32) -> i32 {
    while month <= 0 {
        month += 12;
        year -= 1;
    }
    let (next_year, next_month) = if month == 12 {
        (year + 1, 1)
    } else {
        (year, (month + 1) as u32)
    };
    let first_of_next = NaiveDate::from_ymd_opt(next_year, next_month, 1)
        .unwrap_or_else(|| NaiveDate::from_ymd_opt(year, 1, 1).unwrap());
    first_of_next
        .pred_opt()
        .map(|d| d.day() as i32)
        .unwrap_or(30)
}

pub(crate) fn merge_updated_plugin_args(dst: &mut HashMap<String, String>, updated: &ActionArgs) {
    if let Some(unset_val) = updated.args.get(TC_UNSET_ARGS_KEY) {
        if let Some(Kind::StringVal(raw)) = unset_val.kind.as_ref() {
            let trimmed = raw.trim();
            if !trimmed.is_empty() {
                if let Ok(keys) = serde_json::from_str::<Vec<String>>(trimmed) {
                    for k in keys {
                        let clean = k.trim();
                        if !clean.is_empty() {
                            dst.remove(clean);
                        }
                    }
                }
            }
        }
    }
    for (k, v) in &updated.args {
        if k.starts_with(TC_META_PREFIX) {
            continue;
        }
        match v.kind.as_ref() {
            Some(Kind::StringVal(s)) => {
                dst.insert(k.clone(), s.clone());
            }
            Some(Kind::IntVal(i)) => {
                dst.insert(k.clone(), i.to_string());
            }
            Some(Kind::DoubleVal(d)) => {
                dst.insert(k.clone(), format!("{d}"));
            }
            Some(Kind::BoolVal(b)) => {
                dst.insert(k.clone(), b.to_string());
            }
            None => {}
        }
    }
}
