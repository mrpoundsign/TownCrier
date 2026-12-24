//! Sub-action execution engine, condition evaluation, JSON-aware interpolation,
//! file I/O security boundaries, SSRF-guarded HTTP requests, OBS v5 dispatch,
//! inline/legacy loops, and `run_program` hardening.
//!
//! Ported from Go `internal/bot/subactions.go`.

use std::collections::{HashMap, HashSet};
use std::future::Future;
use std::path::{Component, Path, PathBuf};
use std::pin::Pin;
use std::sync::LazyLock;
use std::time::{Duration, Instant};

use chrono::{Local, TimeZone, Utc};
use rand::seq::SliceRandom;
use rand::Rng;
use regex::Regex;
use reqwest::header::{HeaderMap, HeaderName, HeaderValue};
use reqwest::{Method, Url};
use serde_json::{Map, Value};
use tc_chat::EventKind;
use tc_config::{
    format_bot_list, is_reserved_bot_loop_arg_name, parse_bot_list, BotActionDef,
    BotAutomationConfig, BotOBSTransform, BotSubActionDef, BotVariableDef,
};
use tc_netguard::{is_subpath, validate_public_url};
use tc_proto::plugin::v1::{action_value::Kind, ActionArgs, ActionValue};
use tokio::io::AsyncReadExt;
use tokio::sync::watch;

use crate::csharp_subaction::{
    format_csharp_plugin_trace_title, format_follow_age_components, is_csharp_plugin_action,
    merge_updated_plugin_args, populate_csharp_plugin_args,
};
use crate::deck_visual::{
    default_bot_action_visual, normalize_deck_icon, render_bot_deck_tile_svg, sanitize_hex_color,
    ActionVisual, DEFAULT_BOT_DECK_BG, DEFAULT_BOT_DECK_COLOR, DEFAULT_BOT_DECK_ICON,
};
use crate::engine::{
    BotControlRequest, ChannelInfo, Engine, PlatformActionRequest, SpeakTtsRequest,
};
use crate::store::mutate_list_items;
use crate::template::{interpolate, TemplateContext};
use crate::trace::{
    mask_sensitive_value, trace_action_label, trace_scope_label, truncate_trace_detail,
    ActionRunResult, StepStatus, StepTrace, VarChange, SENSITIVE_VALUE_MASK,
};
use crate::triggers::translate_dotnet_regex;

pub const MAX_ACTION_DEPTH: usize = 8;
pub const MAX_FOR_EACH_ITERATIONS: usize = 250;
pub const MAX_REPEAT_ITERATIONS: usize = 250;
pub const MAX_WHILE_ITERATIONS: usize = 1000;
const MAX_BOT_FILE_READ_BYTES: u64 = 2 << 20;
const MAX_HTTP_RESPONSE_BYTES: usize = 256 * 1024;
const MAX_PROGRAM_OUTPUT_BYTES: usize = 64 * 1024;

static BOT_VAR_PLACEHOLDER_RE: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"%[^%\s]+%").expect("valid static regex"));

type BoxSubFut<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

pub(crate) struct ExecState {
    pub cancel_rx: watch::Receiver<bool>,
    pub args: HashMap<String, String>,
    pub action_vars: Option<HashMap<String, String>>,
    pub action_var_kinds: HashMap<String, String>,
    pub action_var_sensitive: HashMap<String, bool>,
    pub channel_info_cache: HashMap<String, ChannelInfo>,
    pub platform: String,
    pub user_id: String,
    pub channel: String,
    pub reply_id: String,
    pub depth: usize,
    pub broken: bool,
    pub loop_break: bool,
    pub loop_continue: bool,
    pub loop_depth: usize,
    pub is_test: bool,
    pub trace: Option<ActionRunResult>,
    pub trace_depth: usize,
    pub current_action_name: String,
}

impl ExecState {
    pub(crate) fn is_canceled(&self) -> bool {
        *self.cancel_rx.borrow()
    }

    pub(crate) fn trace_enabled(&self) -> bool {
        self.trace.is_some()
    }

    pub(crate) fn record_step(
        &mut self,
        kind: &str,
        summary: impl Into<String>,
        detail: impl Into<String>,
        status: StepStatus,
        dur: Duration,
    ) {
        let Some(trace) = self.trace.as_mut() else {
            return;
        };
        let index = trace.steps.len() + 1;
        trace.steps.push(StepTrace {
            index,
            depth: self.trace_depth,
            action_name: self.current_action_name.clone(),
            kind: kind.to_string(),
            summary: summary.into(),
            detail: detail.into(),
            status,
            duration: dur,
        });
    }

    #[allow(clippy::too_many_arguments)]
    pub(crate) fn record_var_change_raw(
        &mut self,
        scope: &str,
        key: &str,
        kind: &str,
        before: &str,
        after: &str,
        deleted: bool,
        sensitive: bool,
    ) {
        let Some(trace) = self.trace.as_mut() else {
            return;
        };
        let masked_before = if sensitive {
            mask_sensitive_value(before, true)
        } else {
            before.to_string()
        };
        let masked_after = if sensitive && !deleted {
            mask_sensitive_value(after, true)
        } else {
            after.to_string()
        };
        trace.var_changes.push(VarChange {
            scope: scope.to_string(),
            key: key.to_string(),
            kind: kind.to_string(),
            before: masked_before,
            after: masked_after,
            deleted,
            sensitive,
        });
    }
}

fn save_loop_args(args: &HashMap<String, String>, keys: &[&str]) -> Vec<(String, Option<String>)> {
    keys.iter()
        .filter(|k| !k.is_empty())
        .map(|&k| (k.to_string(), args.get(k).cloned()))
        .collect()
}

fn restore_loop_args(args: &mut HashMap<String, String>, saved: Vec<(String, Option<String>)>) {
    for (k, v) in saved {
        match v {
            Some(val) => {
                args.insert(k, val);
            }
            None => {
                args.remove(&k);
            }
        }
    }
}

async fn wait_cancelable_delay(mut cancel_rx: watch::Receiver<bool>, delay_ms: i32) -> bool {
    if delay_ms <= 0 {
        return true;
    }
    if *cancel_rx.borrow() {
        return false;
    }
    let sleep = tokio::time::sleep(Duration::from_millis(delay_ms as u64));
    tokio::pin!(sleep);
    tokio::select! {
        _ = &mut sleep => true,
        _ = cancel_rx.changed() => false,
    }
}

impl Engine {
    pub(crate) fn execute_action<'a>(
        &'a self,
        cfg: &'a BotAutomationConfig,
        action: &'a BotActionDef,
        st: &'a mut ExecState,
    ) -> BoxSubFut<'a, ()> {
        Box::pin(async move {
            if !action.enabled || st.is_canceled() || st.depth >= MAX_ACTION_DEPTH {
                return;
            }
            let prev_action_name = st.current_action_name.clone();
            let prev_aid = st.args.get("actionId").cloned();
            let prev_aname = st.args.get("actionName").cloned();

            let set_aid = prev_aid
                .as_deref()
                .map(|s| s.trim().is_empty())
                .unwrap_or(true);
            let set_aname = prev_aname
                .as_deref()
                .map(|s| s.trim().is_empty())
                .unwrap_or(true);
            if set_aid {
                st.args.insert("actionId".into(), action.id.clone());
            }
            if set_aname {
                st.args.insert("actionName".into(), action.name.clone());
            }
            st.current_action_name = trace_action_label(&action.name, &action.id);
            if !st.is_test {
                self.notify_action_lifecycle(&action.id, &action.name, false);
            }

            if st.action_vars.is_none() {
                let mut av = HashMap::with_capacity(action.variables.len());
                let mut avk = HashMap::with_capacity(action.variables.len());
                let mut avs = HashMap::with_capacity(action.variables.len());
                for v in &action.variables {
                    let name = v.name.trim();
                    if name.is_empty() {
                        continue;
                    }
                    av.insert(name.to_string(), v.default_value.clone());
                    avk.insert(name.to_string(), v.kind.clone());
                    avs.insert(name.to_string(), v.sensitive);
                }
                st.action_vars = Some(av);
                st.action_var_kinds = avk;
                st.action_var_sensitive = avs;
            }

            for sa in &action.sub_actions {
                if st.is_canceled() || st.broken || st.loop_break || st.loop_continue {
                    break;
                }
                if !sa.enabled {
                    if st.trace_enabled() {
                        st.record_step(
                            &sa.kind,
                            sa.kind.clone(),
                            "Step is disabled",
                            StepStatus::Skipped,
                            Duration::ZERO,
                        );
                    }
                    continue;
                }
                self.execute_sub_action(cfg, sa, st).await;
            }

            if !st.is_test {
                self.notify_action_lifecycle(&action.id, &action.name, true);
            }
            st.current_action_name = prev_action_name;
            if set_aid {
                match prev_aid {
                    Some(v) => {
                        st.args.insert("actionId".into(), v);
                    }
                    None => {
                        st.args.remove("actionId");
                    }
                }
            }
            if set_aname {
                match prev_aname {
                    Some(v) => {
                        st.args.insert("actionName".into(), v);
                    }
                    None => {
                        st.args.remove("actionName");
                    }
                }
            }
        })
    }

    async fn resolve_obs_value(&self, key: &str) -> Option<String> {
        let obs = self.obs_client();
        match key {
            "connected" => Some(obs.is_connected().to_string()),
            "streaming" => {
                if !obs.is_connected() {
                    Some("false".to_string())
                } else {
                    let active =
                        tokio::time::timeout(Duration::from_secs(2), obs.resolve_stream_active())
                            .await
                            .unwrap_or(false);
                    Some(active.to_string())
                }
            }
            "recording" => {
                if !obs.is_connected() {
                    Some("false".to_string())
                } else {
                    let active =
                        tokio::time::timeout(Duration::from_secs(2), obs.resolve_record_active())
                            .await
                            .unwrap_or(false);
                    Some(active.to_string())
                }
            }
            "scene" => {
                let s = tokio::time::timeout(
                    Duration::from_secs(2),
                    obs.resolve_current_program_scene(),
                )
                .await
                .unwrap_or_default();
                Some(s)
            }
            "previous_scene" => Some(obs.previous_program_scene()),
            "preview_scene" => Some(obs.current_preview_scene()),
            _ => {
                if let Some(input_name) = key.strip_prefix("muted:") {
                    let muted = tokio::time::timeout(
                        Duration::from_secs(2),
                        obs.resolve_input_mute(input_name),
                    )
                    .await
                    .ok()
                    .flatten();
                    Some(muted.map(|b| b.to_string()).unwrap_or_default())
                } else {
                    None
                }
            }
        }
    }

    async fn resolve_channel_info_token(
        &self,
        st: &mut ExecState,
        subject: &str,
        field: &str,
    ) -> Option<String> {
        let plat = {
            let p = st.platform.trim().to_ascii_lowercase();
            if p.is_empty() {
                st.args
                    .get("platform")
                    .map(|s| s.trim().to_ascii_lowercase())
                    .unwrap_or_default()
            } else {
                p
            }
        };

        let (uid, login) = match subject {
            "user" => {
                let uid = {
                    let u = st.user_id.trim();
                    if u.is_empty() {
                        st.args
                            .get("userId")
                            .map(|s| s.trim().to_string())
                            .unwrap_or_default()
                    } else {
                        u.to_string()
                    }
                };
                let login = st
                    .args
                    .get("user")
                    .map(|s| s.trim().to_string())
                    .unwrap_or_default();
                (uid, login)
            }
            "targetUser" => {
                let mut login = st
                    .args
                    .get("targetUser")
                    .map(|s| s.trim().trim_start_matches('@').to_string())
                    .unwrap_or_default();
                if login.is_empty() {
                    login = st
                        .args
                        .get("arg0")
                        .map(|s| s.trim().trim_start_matches('@').to_string())
                        .unwrap_or_default();
                }
                let mut uid = String::new();
                if !login.is_empty() {
                    let user_arg = st.args.get("user").map(|s| s.trim()).unwrap_or("");
                    let lookup_u = st.args.get("lookupUser").map(|s| s.trim()).unwrap_or("");
                    let lookup_id = st.args.get("lookupUserId").map(|s| s.trim()).unwrap_or("");
                    if login.eq_ignore_ascii_case(user_arg) {
                        uid = {
                            let u = st.user_id.trim();
                            if u.is_empty() {
                                st.args
                                    .get("userId")
                                    .map(|s| s.trim().to_string())
                                    .unwrap_or_default()
                            } else {
                                u.to_string()
                            }
                        };
                    } else if login.eq_ignore_ascii_case(lookup_u) && !lookup_id.is_empty() {
                        uid = lookup_id.to_string();
                    }
                }
                (uid, login)
            }
            _ => (String::new(), String::new()),
        };

        if st.is_test && (uid == "test-user-1" || login.eq_ignore_ascii_case("tester")) {
            let info = ChannelInfo {
                title: "Test Stream Title".to_string(),
                category: "Just Chatting".to_string(),
            };
            return Some(pick_channel_info_field(&info, field));
        }

        if (uid.is_empty() && login.is_empty()) || !self.has_lookup_channel_info() {
            return Some(String::new());
        }

        let cache_key = if !uid.is_empty() {
            format!("{plat}|id:{uid}")
        } else {
            format!("{plat}|login:{}", login.to_ascii_lowercase())
        };
        if let Some(cached) = st.channel_info_cache.get(&cache_key) {
            return Some(pick_channel_info_field(cached, field));
        }

        let info = match tokio::time::timeout(
            Duration::from_secs(3),
            self.call_lookup_channel_info(&plat, &uid, &login),
        )
        .await
        {
            Ok(Ok(i)) => i,
            Ok(Err(e)) => {
                self.logf(&format!(
                    "Channel info lookup ({plat} {uid}/{login}) failed: {e}"
                ));
                st.channel_info_cache
                    .insert(cache_key, ChannelInfo::default());
                return Some(String::new());
            }
            Err(_) => {
                self.logf(&format!(
                    "Channel info lookup ({plat} {uid}/{login}) timed out"
                ));
                st.channel_info_cache
                    .insert(cache_key, ChannelInfo::default());
                return Some(String::new());
            }
        };

        st.channel_info_cache.insert(cache_key, info.clone());
        if !uid.is_empty() && !login.is_empty() {
            st.channel_info_cache.insert(
                format!("{plat}|login:{}", login.to_ascii_lowercase()),
                info.clone(),
            );
        }
        Some(pick_channel_info_field(&info, field))
    }

    pub(crate) async fn interpolate_state(&self, raw: &str, st: &mut ExecState) -> String {
        if raw.is_empty() {
            return String::new();
        }
        let mut obs_cache: HashMap<String, String> = HashMap::new();
        let mut ci_cache: HashMap<(String, String), String> = HashMap::new();

        // Lazily pre-resolve ONLY referenced async OBS/ChannelInfo tokens before single-pass interpolation.
        if raw.contains('%') {
            let mut obs_keys = HashSet::new();
            let mut ci_keys = HashSet::new();
            scan_async_tokens(raw, &mut obs_keys, &mut ci_keys);
            for k in obs_keys {
                if let Some(v) = self.resolve_obs_value(&k).await {
                    obs_cache.insert(k, v);
                }
            }
            for (subj, field) in ci_keys {
                if let Some(v) = self.resolve_channel_info_token(st, &subj, &field).await {
                    ci_cache.insert((subj, field), v);
                }
            }
        }

        let obs_fn = |key: &str| obs_cache.get(key).cloned();
        let ci_fn = |subj: &str, field: &str| {
            ci_cache
                .get(&(subj.to_string(), field.to_string()))
                .cloned()
        };
        let cc_fn = |key: &str| {
            if key == "paused" {
                Some(self.is_voice_subtitles_paused().to_string())
            } else {
                None
            }
        };
        let ov_fn = |key: &str| self.is_overlay_object_visible(key).map(|b| b.to_string());

        let store = self.store();
        let ctx = TemplateContext {
            args: Some(&st.args),
            action_vars: st.action_vars.as_ref(),
            store: Some(store),
            platform: &st.platform,
            user_id: &st.user_id,
            now_func: None,
            lookup_obs: Some(&obs_fn),
            lookup_cc: Some(&cc_fn),
            lookup_overlay: Some(&ov_fn),
            lookup_channel_info: Some(&ci_fn),
        };
        interpolate(raw, &ctx)
    }

    async fn interpolate_json_value(&self, v: Value, st: &mut ExecState) -> Value {
        match v {
            Value::String(s) => Value::String(self.interpolate_state(&s, st).await),
            Value::Array(arr) => {
                let mut out = Vec::with_capacity(arr.len());
                for item in arr {
                    out.push(Box::pin(self.interpolate_json_value(item, st)).await);
                }
                Value::Array(out)
            }
            Value::Object(map) => {
                let mut out = Map::with_capacity(map.len());
                for (k, item) in map {
                    let nk = self.interpolate_state(&k, st).await;
                    let nv = Box::pin(self.interpolate_json_value(item, st)).await;
                    out.insert(nk, nv);
                }
                Value::Object(out)
            }
            other => other,
        }
    }

    async fn interpolate_json_aware(&self, raw: &str, st: &mut ExecState) -> String {
        let trimmed = raw.trim();
        if trimmed.is_empty() || (!trimmed.starts_with('{') && !trimmed.starts_with('[')) {
            return self.interpolate_state(raw, st).await;
        }
        let Ok(parsed) = serde_json::from_str::<Value>(trimmed) else {
            return self.interpolate_state(raw, st).await;
        };
        let interpolated = self.interpolate_json_value(parsed, st).await;
        serde_json::to_string(&interpolated).unwrap_or_else(|_| raw.to_string())
    }

    fn execute_sub_action<'a>(
        &'a self,
        cfg: &'a BotAutomationConfig,
        sa: &'a BotSubActionDef,
        st: &'a mut ExecState,
    ) -> BoxSubFut<'a, ()> {
        Box::pin(async move {
            let step_start = Instant::now();
            let kind = sa.kind.trim().to_ascii_lowercase();
            match kind.as_str() {
                "speak_tts" => self.exec_speak_tts(sa, st, step_start).await,
                "play_sound" => self.exec_play_sound(sa, st, step_start).await,
                "send_chat" => self.exec_send_chat(sa, st, step_start).await,
                "moderate" => self.exec_moderate(sa, st, step_start).await,
                "redemption_status" => self.exec_redemption_status(sa, st, step_start).await,
                "platform_action" => self.exec_platform_sub_action(sa, st).await,
                "set_var" => self.exec_set_var_sub_action(cfg, sa, st, step_start).await,
                "inc_var" => self.exec_inc_var_sub_action(sa, st, step_start).await,
                "if_else" => self.exec_if_else(cfg, sa, st, step_start).await,
                "while" => self.exec_while_sub_action(cfg, sa, st, step_start).await,
                "break" => match sa.break_mode() {
                    "loop" => {
                        if st.loop_depth > 0 {
                            st.loop_break = true;
                            st.record_step(
                                "break",
                                "Break Loop",
                                "Exited enclosing loop",
                                StepStatus::Break,
                                step_start.elapsed(),
                            );
                        } else {
                            st.broken = true;
                            st.record_step(
                                "break",
                                "Break Loop",
                                "Not inside a loop — halted remaining steps",
                                StepStatus::Warning,
                                step_start.elapsed(),
                            );
                        }
                    }
                    "continue" => {
                        if st.loop_depth > 0 {
                            st.loop_continue = true;
                            st.record_step(
                                "break",
                                "Continue Loop",
                                "Skipped to next loop iteration",
                                StepStatus::Ok,
                                step_start.elapsed(),
                            );
                        } else {
                            st.record_step(
                                "break",
                                "Continue Loop",
                                "Skipped: not inside a loop",
                                StepStatus::Warning,
                                step_start.elapsed(),
                            );
                        }
                    }
                    _ => {
                        st.broken = true;
                        st.record_step(
                            "break",
                            "Stop Action (Break)",
                            "Halted remaining steps",
                            StepStatus::Break,
                            step_start.elapsed(),
                        );
                    }
                },
                "delay" => {
                    let mut ms = sa.delay_ms;
                    if !sa.delay_expr.trim().is_empty() {
                        let raw = self.interpolate_state(sa.delay_expr.trim(), st).await;
                        if let Ok(f) = raw.trim().parse::<f64>() {
                            if f.is_finite() {
                                ms = (f.round() as i32).max(0);
                            }
                        }
                    }
                    if ms > 0 && !wait_cancelable_delay(st.cancel_rx.clone(), ms).await {
                        st.record_step(
                            "delay",
                            "Wait / Delay",
                            format!("Canceled during {ms} ms delay"),
                            StepStatus::Warning,
                            step_start.elapsed(),
                        );
                        return;
                    }
                    st.record_step(
                        "delay",
                        "Wait / Delay",
                        format!("Waited {ms} ms"),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
                "http_request" => self.exec_http_sub_action(sa, st).await,
                "run_action" => self.exec_run_action(cfg, sa, st, step_start).await,
                "foreach" => self.exec_for_each_sub_action(cfg, sa, st, step_start).await,
                "repeat" => self.exec_repeat_sub_action(cfg, sa, st, step_start).await,
                "overlay_broadcast" => {
                    if !self.has_overlay_broadcast() {
                        st.record_step(
                            "overlay_broadcast",
                            "Overlay Event",
                            "Warning: overlay broadcast bridge unavailable",
                            StepStatus::Warning,
                            step_start.elapsed(),
                        );
                        return;
                    }
                    let payload = self.interpolate_json_aware(&sa.payload, st).await;
                    self.call_overlay_broadcast(&sa.plugin_uuid, &sa.event_name, &payload);
                    st.record_step(
                        "overlay_broadcast",
                        "Overlay Event",
                        format!(
                            "Event {:?} payload={}",
                            sa.event_name,
                            truncate_trace_detail(&payload, 180)
                        ),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
                "overlay_visibility" => self.exec_overlay_visibility(sa, st, step_start).await,
                "obs" => self.exec_obs_sub_action(sa, st).await,
                "voice_subtitles" => {
                    if !self.has_control_voice_subtitles() {
                        st.record_step(
                            "voice_subtitles",
                            "Voice Subtitles",
                            "Warning: voice subtitles bridge unavailable",
                            StepStatus::Warning,
                            step_start.elapsed(),
                        );
                        return;
                    }
                    let op = {
                        let s = sa.operation.trim().to_ascii_lowercase();
                        if s.is_empty() {
                            "toggle".to_string()
                        } else {
                            s
                        }
                    };
                    match self.call_control_voice_subtitles(&op) {
                        Ok(()) => st.record_step(
                            "voice_subtitles",
                            "Voice Subtitles",
                            format!("Op: {op}"),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        ),
                        Err(e) => {
                            self.logf(&format!("Voice subtitles sub-action ({op}) failed: {e}"));
                            st.record_step(
                                "voice_subtitles",
                                "Voice Subtitles",
                                format!("Op: {op} — error: {e}"),
                                StepStatus::Error,
                                step_start.elapsed(),
                            );
                        }
                    }
                }
                "plugin_action" => self.exec_plugin_action(cfg, sa, st, step_start).await,
                "streamerbot_action" => self.exec_streamerbot_action(sa, st, step_start).await,
                "comment" => {
                    if sa.operation.trim().eq_ignore_ascii_case("log") {
                        let text = self.interpolate_state(&sa.text, st).await;
                        self.logf(&format!("[Bot Log] {text}"));
                        st.record_step(
                            "comment",
                            "Log Message",
                            truncate_trace_detail(&text, 240),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        );
                        return;
                    }
                    if st.trace_enabled() {
                        st.record_step(
                            "comment",
                            "Comment",
                            truncate_trace_detail(&sa.text, 240),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        );
                    }
                }
                "file_io" => self.exec_file_io_sub_action(sa, st).await,
                "bot_control" => self.exec_bot_control_sub_action(sa, st).await,
                "random_group" => self.exec_random_group_sub_action(cfg, sa, st).await,
                "deck_visual" => self.exec_deck_visual_sub_action(cfg, sa, st).await,
                "quote" => self.exec_quote_sub_action(sa, st).await,
                "input_dialog" => self.exec_input_dialog_sub_action(sa, st).await,
                "run_program" => self.exec_run_program_sub_action(cfg, sa, st).await,
                "notification" => {
                    let mut title = self
                        .interpolate_state(&sa.title, st)
                        .await
                        .trim()
                        .to_string();
                    if title.is_empty() {
                        title = "TownCrier".to_string();
                    }
                    let body = self
                        .interpolate_state(&sa.text, st)
                        .await
                        .trim()
                        .to_string();
                    self.call_send_notification(&title, &body);
                    self.logf(&format!("[Bot Notification] {title}: {body}"));
                    st.record_step(
                        "notification",
                        "Desktop Notification",
                        truncate_trace_detail(&format!("{title}: {body}"), 200),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
                _ => {}
            }
        })
    }

    async fn exec_speak_tts(&self, sa: &BotSubActionDef, st: &mut ExecState, step_start: Instant) {
        let text = self
            .interpolate_state(&sa.text, st)
            .await
            .trim()
            .to_string();
        if text.is_empty() {
            st.record_step(
                "speak_tts",
                "Speak TTS",
                "Skipped: resolved speech text is empty",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        if !self.has_speak_tts() {
            st.record_step(
                "speak_tts",
                "Speak TTS",
                format!(
                    "Warning: TTS bridge unavailable (text: {:?})",
                    truncate_trace_detail(&text, 200)
                ),
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let user = st
            .args
            .get("displayName")
            .filter(|s| !s.is_empty())
            .or_else(|| st.args.get("user"))
            .cloned()
            .unwrap_or_default();
        let full_cfg = self.current_full_config();
        let mode = tc_config::normalize_tts_voice_mode(&sa.voice_mode);
        let mut voice_id = String::new();
        let mut speed = 0.0_f32;
        let mut pitch = 0.0_f32;
        let mut has_pitch = false;

        match mode {
            tc_config::TTS_VOICE_MODE_BOT => {
                if let Some(ref cfg) = full_cfg {
                    voice_id = cfg.voice_detection.response_voice_id.trim().to_string();
                    if cfg.voice_detection.response_speed > 0.0 {
                        speed = cfg.voice_detection.response_speed;
                    }
                    let resp_pitch =
                        tc_config::clamp_pitch_semitones(cfg.voice_detection.response_pitch);
                    if !voice_id.is_empty()
                        || cfg.voice_detection.response_speed > 0.0
                        || resp_pitch != 0.0
                    {
                        pitch = resp_pitch;
                        has_pitch = true;
                    }
                }
            }
            tc_config::TTS_VOICE_MODE_DEFAULT => {
                // Inherit global defaults.
            }
            tc_config::TTS_VOICE_MODE_CUSTOM => {
                voice_id = sa.voice_id.trim().to_string();
                speed = sa.speed;
                pitch = tc_config::clamp_pitch_semitones(sa.pitch);
                has_pitch = true;
            }
            _ => {
                speed = sa.speed;
                let p = tc_config::clamp_pitch_semitones(sa.pitch);
                if p != 0.0 {
                    pitch = p;
                    has_pitch = true;
                }
                let clean_voice = sa.voice_id.trim();
                if !clean_voice.is_empty() {
                    voice_id = clean_voice.to_string();
                    has_pitch = true;
                } else if st.args.get("voicePhrase").is_some_and(|s| !s.is_empty()) {
                    if let Some(ref cfg) = full_cfg {
                        voice_id = cfg.voice_detection.response_voice_id.trim().to_string();
                        if speed <= 0.0 && cfg.voice_detection.response_speed > 0.0 {
                            speed = cfg.voice_detection.response_speed;
                        }
                        let resp_pitch =
                            tc_config::clamp_pitch_semitones(cfg.voice_detection.response_pitch);
                        if !has_pitch
                            && (!voice_id.is_empty()
                                || cfg.voice_detection.response_speed > 0.0
                                || resp_pitch != 0.0)
                        {
                            pitch = resp_pitch;
                            has_pitch = true;
                        }
                    }
                }
            }
        }

        let raw_out = sa.audio_output_id.trim();
        let output_id = if raw_out == tc_config::BOT_VOICE_AUDIO_OUTPUT_SENTINEL {
            full_cfg
                .as_ref()
                .map(|c| c.voice_detection.response_output_id.trim().to_string())
                .unwrap_or_default()
        } else if raw_out.is_empty()
            && mode.is_empty()
            && sa.voice_id.trim().is_empty()
            && st.args.get("voicePhrase").is_some_and(|s| !s.is_empty())
        {
            full_cfg
                .as_ref()
                .map(|c| c.voice_detection.response_output_id.trim().to_string())
                .unwrap_or_default()
        } else {
            raw_out.to_string()
        };

        let res = self.call_speak_tts_with_options(SpeakTtsRequest {
            text: text.clone(),
            voice_id: voice_id.clone(),
            speed,
            pitch,
            has_pitch,
            priority: sa.priority,
            username: user,
            output_id: output_id.clone(),
        });
        let mut detail = format!("Text: {:?}", truncate_trace_detail(&text, 240));
        if mode == tc_config::TTS_VOICE_MODE_BOT && !voice_id.is_empty() {
            detail.push_str(&format!(" (bot voice: {voice_id})"));
        } else if mode == tc_config::TTS_VOICE_MODE_BOT {
            detail.push_str(" (bot voice: default)");
        } else if mode == tc_config::TTS_VOICE_MODE_DEFAULT {
            detail.push_str(" (default voice)");
        } else if !voice_id.is_empty() {
            detail.push_str(&format!(" (voice: {voice_id})"));
        }
        if !output_id.is_empty() {
            detail.push_str(&format!(" -> output: {output_id}"));
        }
        match res {
            Ok(()) => st.record_step(
                "speak_tts",
                "Speak TTS",
                detail,
                StepStatus::Ok,
                step_start.elapsed(),
            ),
            Err(e) => st.record_step(
                "speak_tts",
                "Speak TTS",
                format!("{detail} — error: {e}"),
                StepStatus::Error,
                step_start.elapsed(),
            ),
        }
    }

    async fn exec_play_sound(&self, sa: &BotSubActionDef, st: &mut ExecState, step_start: Instant) {
        let preset = sa.sound_preset.trim();
        let sound_path = self
            .interpolate_state(&sa.sound_path, st)
            .await
            .trim()
            .to_string();
        let raw_output_id = sa.audio_output_id.trim();
        let resolved_output_id = if raw_output_id == tc_config::BOT_VOICE_AUDIO_OUTPUT_SENTINEL {
            self.current_full_config()
                .map(|c| c.voice_detection.response_output_id.trim().to_string())
                .unwrap_or_default()
        } else {
            raw_output_id.to_string()
        };
        let output_id = resolved_output_id.as_str();
        let vol = if sa.sound_volume <= 0.0 {
            1.0
        } else {
            sa.sound_volume
        };
        if preset.is_empty() && sound_path.is_empty() {
            st.record_step(
                "play_sound",
                "Play Sound",
                "Skipped: sound preset and path are both empty",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        if !self.can_play_sound(preset, output_id) {
            let target = if !preset.is_empty() {
                format!("preset:{preset}")
            } else {
                sound_path
            };
            st.record_step(
                "play_sound",
                "Play Sound",
                format!("Warning: sound bridge unavailable ({target})"),
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let res = self
            .call_play_sound(output_id, preset, &sound_path, vol)
            .await;
        let mut target = if !preset.is_empty() {
            format!("Preset: {preset}")
        } else {
            format!("Path: {sound_path}")
        };
        if !output_id.is_empty() {
            target.push_str(&format!(" -> output: {output_id}"));
        }
        match res {
            Ok(()) => st.record_step(
                "play_sound",
                "Play Sound",
                target,
                StepStatus::Ok,
                step_start.elapsed(),
            ),
            Err(e) => st.record_step(
                "play_sound",
                "Play Sound",
                format!("{target} — error: {e}"),
                StepStatus::Error,
                step_start.elapsed(),
            ),
        }
    }

    async fn exec_send_chat(&self, sa: &BotSubActionDef, st: &mut ExecState, step_start: Instant) {
        if !self.has_send_chat() {
            self.logf("[Bot] Send Chat skipped: chat bridge unavailable");
            st.record_step(
                "send_chat",
                "Send Chat",
                "Warning: chat bridge unavailable",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let text = self
            .interpolate_state(&sa.text, st)
            .await
            .trim()
            .to_string();
        if text.is_empty() {
            self.logf("[Bot] Send Chat skipped: resolved message text is empty");
            st.record_step(
                "send_chat",
                "Send Chat",
                "Skipped: resolved message text is empty",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let targets = self.resolve_send_chat_targets(sa, st);
        if targets.is_empty() {
            self.logf(&format!(
                "[Bot] Send Chat skipped ({:?}): no target or connected outbound chat platforms",
                truncate_trace_detail(&text, 80)
            ));
            st.record_step(
                "send_chat",
                "Send Chat",
                "Skipped: no target or connected outbound chat platforms",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let mut ch = self
            .interpolate_state(&sa.channel, st)
            .await
            .trim()
            .to_string();
        if ch.is_empty() {
            ch = st.channel.clone();
        }
        let reply_to = self
            .interpolate_state(&sa.reply_to_message_id, st)
            .await
            .trim()
            .to_string();

        let mut err_parts = Vec::new();
        for plat in &targets {
            let (as_ann, send_as) = if plat == "twitch" {
                (sa.as_announcement, sa.send_as.as_str())
            } else {
                (false, "")
            };
            if let Err(e) = self
                .call_send_chat(plat, &ch, &text, &reply_to, as_ann, send_as)
                .await
            {
                self.logf(&format!("[Bot] Send Chat ({plat}) failed: {e}"));
                err_parts.push(format!("{plat}: {e}"));
            }
        }
        let detail = format!(
            "[{}] {:?}",
            targets.join(", "),
            truncate_trace_detail(&text, 240)
        );
        if !err_parts.is_empty() {
            st.record_step(
                "send_chat",
                "Send Chat",
                format!("{detail} — error: {}", err_parts.join("; ")),
                StepStatus::Error,
                step_start.elapsed(),
            );
        } else {
            st.record_step(
                "send_chat",
                "Send Chat",
                detail,
                StepStatus::Ok,
                step_start.elapsed(),
            );
        }
    }

    async fn exec_moderate(&self, sa: &BotSubActionDef, st: &mut ExecState, step_start: Instant) {
        if !self.has_moderate() {
            st.record_step(
                "moderate",
                "Moderate",
                "Warning: moderation bridge unavailable",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let plat = {
            let p = sa.platform.trim();
            if p.is_empty() {
                st.platform.clone()
            } else {
                p.to_string()
            }
        };
        let target = self
            .interpolate_state(&sa.target, st)
            .await
            .trim()
            .to_string();
        let reason = self
            .interpolate_state(&sa.reason, st)
            .await
            .trim()
            .to_string();
        let msg_id = if sa.operation.eq_ignore_ascii_case("delete") && !target.is_empty() {
            target.clone()
        } else {
            st.reply_id.clone()
        };
        let res = self
            .call_moderate(
                &plat,
                &sa.operation,
                &st.user_id,
                &target,
                &msg_id,
                sa.duration_seconds,
                &reason,
            )
            .await;
        let detail = format!("[{plat}] {} target={target:?}", sa.operation);
        match res {
            Ok(()) => st.record_step(
                "moderate",
                "Moderate",
                detail,
                StepStatus::Ok,
                step_start.elapsed(),
            ),
            Err(e) => st.record_step(
                "moderate",
                "Moderate",
                format!("{detail} — error: {e}"),
                StepStatus::Error,
                step_start.elapsed(),
            ),
        }
    }

    async fn exec_redemption_status(
        &self,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        if !self.has_update_redemption_status() {
            st.record_step(
                "redemption_status",
                "Redemption Status",
                "Warning: redemption bridge unavailable",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let mut plat = self
            .interpolate_state(&sa.platform, st)
            .await
            .trim()
            .to_string();
        if plat.is_empty() {
            plat = st.platform.clone();
        }
        if plat.is_empty() {
            plat = "twitch".to_string();
        }
        let mut reward_id = self
            .interpolate_state(&sa.reward_id, st)
            .await
            .trim()
            .to_string();
        if reward_id.is_empty() {
            reward_id = st
                .args
                .get("rewardId")
                .map(|s| s.trim().to_string())
                .unwrap_or_default();
        }
        let mut redemption_id = self
            .interpolate_state(&sa.redemption_id, st)
            .await
            .trim()
            .to_string();
        if redemption_id.is_empty() {
            redemption_id = st
                .args
                .get("redemptionId")
                .map(|s| s.trim().to_string())
                .unwrap_or_default();
        }
        if redemption_id.is_empty() {
            redemption_id = st.reply_id.trim().to_string();
        }
        let status = {
            let s = sa.redemption_status.trim().to_ascii_uppercase();
            if s.is_empty() {
                "FULFILLED".to_string()
            } else {
                s
            }
        };
        let res = self
            .call_update_redemption_status(&plat, &reward_id, &redemption_id, &status)
            .await;
        let detail =
            format!("[{plat}] {status} (reward={reward_id:?}, redemption={redemption_id:?})");
        match res {
            Ok(()) => st.record_step(
                "redemption_status",
                "Redemption Status",
                detail,
                StepStatus::Ok,
                step_start.elapsed(),
            ),
            Err(e) => {
                self.logf(&format!(
                    "Redemption status sub-action ({status}) failed: {e}"
                ));
                st.record_step(
                    "redemption_status",
                    "Redemption Status",
                    format!("{detail} — error: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
            }
        }
    }

    async fn exec_if_else(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let lhs_interp = self.interpolate_state(&sa.lhs, st).await;
        let lhs = normalize_empty_condition_lhs(&sa.lhs, &lhs_interp, &sa.operator);
        let rhs = self.interpolate_state(&sa.rhs, st).await;
        let matched = eval_condition_with_captures(
            &lhs,
            &sa.operator,
            &rhs,
            sa.is_case_insensitive(),
            Some(&mut st.args),
        );
        let (branch, branch_label) = if matched {
            (&sa.then_sub_actions, "Then")
        } else {
            (&sa.else_sub_actions, "Else")
        };
        if st.trace_enabled() {
            let op_disp = if sa.operator.trim().is_empty() {
                "eq"
            } else {
                sa.operator.as_str()
            };
            let detail = format!(
                "{:?} {} {:?} → {} ({}: {} step(s))",
                truncate_trace_detail(&lhs, 80),
                op_disp,
                truncate_trace_detail(&rhs, 80),
                matched,
                branch_label,
                branch.len()
            );
            st.record_step(
                "if_else",
                "If / Else Condition",
                detail,
                StepStatus::Ok,
                step_start.elapsed(),
            );
            st.trace_depth += 1;
        }
        for child in branch {
            if st.is_canceled() || st.broken || st.loop_break || st.loop_continue {
                break;
            }
            if !child.enabled {
                if st.trace_enabled() {
                    st.record_step(
                        &child.kind,
                        child.kind.clone(),
                        "Step is disabled",
                        StepStatus::Skipped,
                        Duration::ZERO,
                    );
                }
                continue;
            }
            self.execute_sub_action(cfg, child, st).await;
        }
        if st.trace_enabled() {
            st.trace_depth = st.trace_depth.saturating_sub(1);
        }
    }

    async fn exec_run_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let target_id = sa.target_action_id.trim();
        if target_id.is_empty() {
            st.record_step(
                "run_action",
                "Run Action",
                "Skipped: no target action specified",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let Some(found) = find_bot_action_by_id_or_name(cfg, target_id) else {
            st.record_step(
                "run_action",
                "Run Action",
                format!("Warning: target action {target_id:?} not found"),
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        };
        if !found.enabled {
            st.record_step(
                "run_action",
                "Run Action",
                format!(
                    "Skipped: target action {:?} is disabled",
                    trace_action_label(&found.name, &found.id)
                ),
                StepStatus::Skipped,
                step_start.elapsed(),
            );
            return;
        }
        st.record_step(
            "run_action",
            "Run Action",
            format!("Running {}", trace_action_label(&found.name, &found.id)),
            StepStatus::Ok,
            step_start.elapsed(),
        );
        let mut child_state = ExecState {
            cancel_rx: st.cancel_rx.clone(),
            args: st.args.clone(),
            action_vars: None,
            action_var_kinds: HashMap::new(),
            action_var_sensitive: HashMap::new(),
            channel_info_cache: st.channel_info_cache.clone(),
            platform: st.platform.clone(),
            user_id: st.user_id.clone(),
            channel: st.channel.clone(),
            reply_id: st.reply_id.clone(),
            depth: st.depth + 1,
            broken: false,
            loop_break: false,
            loop_continue: false,
            loop_depth: 0,
            is_test: st.is_test,
            trace: st.trace.take(),
            trace_depth: st.trace_depth + 1,
            current_action_name: String::new(),
        };
        self.execute_action(cfg, found, &mut child_state).await;
        st.trace = child_state.trace;
        st.channel_info_cache = child_state.channel_info_cache;
        st.args.extend(child_state.args);
    }

    async fn exec_overlay_visibility(
        &self,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        if !self.has_set_overlay_object_visible() {
            st.record_step(
                "overlay_visibility",
                "Unified Overlay Object",
                "Warning: overlay visibility bridge unavailable",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let target = self
            .interpolate_state(&sa.target, st)
            .await
            .trim()
            .to_string();
        if target.is_empty() {
            st.record_step(
                "overlay_visibility",
                "Unified Overlay Object",
                "Overlay object target is required",
                StepStatus::Error,
                step_start.elapsed(),
            );
            return;
        }
        let mut mode = self
            .interpolate_state(&sa.mode, st)
            .await
            .trim()
            .to_ascii_lowercase();
        if mode.is_empty() {
            mode = "toggle".to_string();
        }
        if !matches!(
            mode.as_str(),
            "toggle" | "show" | "enable" | "hide" | "disable"
        ) {
            st.record_step(
                "overlay_visibility",
                "Unified Overlay Object",
                format!("Unsupported overlay visibility mode {mode:?}"),
                StepStatus::Error,
                step_start.elapsed(),
            );
            return;
        }
        match self.call_set_overlay_object_visible(&target, &mode) {
            Ok(visible) => {
                st.args
                    .insert("overlayObjectVisible".into(), visible.to_string());
                st.record_step(
                    "overlay_visibility",
                    "Unified Overlay Object",
                    format!("{target} ({mode}) -> visible={visible}"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            Err(e) => {
                self.logf(&format!(
                    "Overlay visibility sub-action ({mode} {target}) failed: {e}"
                ));
                st.record_step(
                    "overlay_visibility",
                    "Unified Overlay Object",
                    format!("{target} ({mode}) — error: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
            }
        }
    }

    async fn exec_plugin_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let is_csharp = is_csharp_plugin_action(&sa.plugin_action_id);
        let step_title = if is_csharp {
            format_csharp_plugin_trace_title(sa)
        } else {
            "Plugin Action".to_string()
        };
        if !self.has_run_plugin_action()
            || sa.plugin_uuid.trim().is_empty()
            || sa.plugin_action_id.trim().is_empty()
        {
            st.record_step(
                "plugin_action",
                step_title,
                "Warning: plugin bridge unavailable or action ID missing",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let mut script_def = None;
        if is_csharp {
            let script_id = sa.params.get("script_id").map(|s| s.trim()).unwrap_or("");
            script_def = cfg.csharp_scripts.iter().find(|sc| sc.id == script_id);
            let inline_code_empty = sa
                .params
                .get("code")
                .map(|s| s.trim().is_empty())
                .unwrap_or(true);
            if script_def.is_none() && inline_code_empty {
                st.record_step(
                    "plugin_action",
                    step_title,
                    format!("C# script {script_id:?} not found in bot config"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
                return;
            }
        }

        let mut pb_args = ActionArgs {
            args: HashMap::with_capacity(st.args.len() + sa.params.len() + 12),
        };
        for (k, v) in &st.args {
            pb_args.args.insert(
                k.clone(),
                ActionValue {
                    kind: Some(Kind::StringVal(v.clone())),
                },
            );
        }
        for (k, v) in &sa.params {
            let interp = self.interpolate_state(v, st).await;
            pb_args.args.insert(
                k.clone(),
                ActionValue {
                    kind: Some(Kind::StringVal(interp)),
                },
            );
        }
        if is_csharp {
            populate_csharp_plugin_args(
                &mut pb_args,
                sa,
                script_def,
                &st.args,
                &st.platform,
                &st.channel,
                &st.user_id,
                &st.reply_id,
                st.is_test,
            );
        }

        match self
            .call_run_plugin_action(&sa.plugin_uuid, &sa.plugin_action_id, pb_args)
            .await
        {
            Ok((cont, updated)) => {
                if let Some(upd) = updated.as_ref() {
                    merge_updated_plugin_args(&mut st.args, upd);
                }
                if is_csharp {
                    if let Some(save_var) = sa
                        .params
                        .get("save_result_var")
                        .map(|s| s.trim())
                        .filter(|s| !s.is_empty())
                    {
                        let res_val = cont.to_string();
                        st.args.insert(save_var.to_string(), res_val.clone());
                        st.record_step(
                            "plugin_action",
                            step_title,
                            format!("{} (saved {save_var} = {res_val})", sa.plugin_action_id),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        );
                        return;
                    }
                }
                if !cont {
                    st.broken = true;
                    st.record_step(
                        "plugin_action",
                        step_title,
                        format!("{} (stopped chain)", sa.plugin_action_id),
                        StepStatus::Break,
                        step_start.elapsed(),
                    );
                } else {
                    st.record_step(
                        "plugin_action",
                        step_title,
                        sa.plugin_action_id.clone(),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
            }
            Err(e) => {
                st.record_step(
                    "plugin_action",
                    step_title,
                    format!("{} — error: {e}", sa.plugin_action_id),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
            }
        }
    }

    async fn exec_streamerbot_action(
        &self,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let target = self
            .interpolate_state(&sa.target_action_id, st)
            .await
            .trim()
            .to_string();
        if !self.has_run_streamerbot_action() || target.is_empty() {
            st.record_step(
                "streamerbot_action",
                "Streamer.bot Remote Action",
                "Warning: Streamer.bot bridge unavailable or target action missing",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let mut merged = HashMap::with_capacity(sa.params.len() + 5);
        for k in ["user", "displayName", "platform", "message", "rawInput"] {
            if let Some(v) = st.args.get(k).filter(|s| !s.is_empty()) {
                merged.insert(k.to_string(), v.clone());
            }
        }
        for (k, v) in &sa.params {
            let ck = k.trim();
            if !ck.is_empty() {
                merged.insert(ck.to_string(), self.interpolate_state(v, st).await);
            }
        }
        match self.call_run_streamerbot_action(&target, merged).await {
            Ok(()) => st.record_step(
                "streamerbot_action",
                "Streamer.bot Remote Action",
                target,
                StepStatus::Ok,
                step_start.elapsed(),
            ),
            Err(e) => {
                self.logf(&format!(
                    "Streamer.bot Remote Action {target:?} failed: {e}"
                ));
                st.record_step(
                    "streamerbot_action",
                    "Streamer.bot Remote Action",
                    format!("{target} — error: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
            }
        }
    }

    async fn exec_deck_visual_sub_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
    ) {
        let step_start = Instant::now();
        let raw_target = sa.target_action_id.trim();
        let target_act;
        let mut target_id = raw_target.to_string();
        if raw_target.is_empty() {
            target_id = st
                .args
                .get("actionId")
                .map(|s| s.trim().to_string())
                .unwrap_or_default();
            target_act = cfg.actions.iter().find(|a| a.id == target_id);
        } else {
            target_act = cfg
                .actions
                .iter()
                .find(|a| a.id == raw_target || a.name.eq_ignore_ascii_case(raw_target));
            if let Some(act) = target_act {
                target_id = act.id.clone();
            } else if target_id != st.args.get("actionId").map(|s| s.trim()).unwrap_or("")
                && sa.deck_visual.is_none()
            {
                st.record_step(
                    "deck_visual",
                    "Set Deck Visual",
                    format!("Skipped: target action {raw_target:?} not found"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
        }
        if target_id.is_empty() {
            st.record_step(
                "deck_visual",
                "Set Deck Visual",
                "Skipped: unable to determine target action ID",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let target_label = target_act
            .map(|a| trace_action_label(&a.name, &a.id))
            .unwrap_or_else(|| target_id.clone());

        if let Some(dv) = sa.deck_visual.as_ref() {
            if dv.reset {
                self.clear_action_visual(&target_id);
                st.record_step(
                    "deck_visual",
                    "Set Deck Visual",
                    format!("Reset {target_label} to default"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
                return;
            }
        }

        let (mut title, mut subtitle, mut color, mut bg, mut icon, mut state) =
            if let Some(existing) = self.action_visual(&target_id) {
                (
                    existing.title,
                    existing.subtitle,
                    existing.color,
                    existing.background_color,
                    existing.icon,
                    existing.state,
                )
            } else if let Some(act) = target_act {
                let def = default_bot_action_visual(act);
                (
                    def.title,
                    def.subtitle,
                    def.color,
                    def.background_color,
                    def.icon,
                    def.state,
                )
            } else {
                (
                    target_id.clone(),
                    String::new(),
                    DEFAULT_BOT_DECK_COLOR.to_string(),
                    DEFAULT_BOT_DECK_BG.to_string(),
                    DEFAULT_BOT_DECK_ICON.to_string(),
                    0,
                )
            };

        if let Some(dv) = sa.deck_visual.as_ref() {
            let t = self
                .interpolate_state(&dv.title, st)
                .await
                .trim()
                .to_string();
            if !t.is_empty() {
                title = t;
            }
            if !dv.subtitle.trim().is_empty() {
                subtitle = self
                    .interpolate_state(&dv.subtitle, st)
                    .await
                    .trim()
                    .to_string();
            }
            let c_raw = self.interpolate_state(&dv.color, st).await;
            let c = sanitize_hex_color(&c_raw, "");
            if !c.is_empty() {
                color = c;
            }
            let b_raw = self.interpolate_state(&dv.background_color, st).await;
            let b = sanitize_hex_color(&b_raw, "");
            if !b.is_empty() {
                bg = b;
            }
            if !dv.icon.trim().is_empty() {
                icon = normalize_deck_icon(&dv.icon).to_string();
            }
            state = dv.state;
        }

        let fb = if subtitle.is_empty() {
            title.clone()
        } else {
            subtitle.clone()
        };
        let image = render_bot_deck_tile_svg(&icon, &color, &bg, &title, &subtitle, state);
        self.set_action_visual(
            &target_id,
            ActionVisual {
                title: title.clone(),
                subtitle: subtitle.clone(),
                color: color.clone(),
                background_color: bg,
                image,
                icon,
                state,
                has_progress: false,
                progress_percent: 0,
                feedback_value: fb,
            },
        );
        let mut detail = format!("{target_label} → {color} • {title:?}");
        if !subtitle.is_empty() {
            detail.push_str(&format!(" ({subtitle})"));
        }
        st.record_step(
            "deck_visual",
            "Set Deck Visual",
            detail,
            StepStatus::Ok,
            step_start.elapsed(),
        );
    }

    fn read_var_before_trace(
        &self,
        scope: &str,
        key: &str,
        st: &ExecState,
    ) -> (String, String, bool) {
        match scope {
            "arg" => match resolve_action_var_key(&st.args, key) {
                Some(canon) => (
                    st.args.get(&canon).cloned().unwrap_or_default(),
                    "string".to_string(),
                    true,
                ),
                None => (String::new(), "string".to_string(), false),
            },
            "action" => {
                if let Some(av) = st.action_vars.as_ref() {
                    if let Some(canon) = resolve_action_var_key(av, key) {
                        return (
                            av.get(&canon).cloned().unwrap_or_default(),
                            st.action_var_kinds.get(&canon).cloned().unwrap_or_default(),
                            true,
                        );
                    }
                }
                (String::new(), String::new(), false)
            }
            "user" => match self.store().get_user_var(&st.platform, &st.user_id, key) {
                Some(uv) => (uv.value, uv.kind, true),
                None => (String::new(), String::new(), false),
            },
            "session" => match self.store().get_global_var(key, true) {
                Some(gv) => (gv.value, gv.kind, true),
                None => (String::new(), String::new(), false),
            },
            _ => match self.store().get_global_var(key, false) {
                Some(gv) => (gv.value, gv.kind, true),
                None => (String::new(), String::new(), false),
            },
        }
    }

    fn is_var_sensitive(
        &self,
        cfg: &BotAutomationConfig,
        scope_lbl: &str,
        key: &str,
        st: &ExecState,
    ) -> bool {
        match scope_lbl.trim().to_ascii_lowercase().as_str() {
            "action" => {
                if st.action_var_sensitive.is_empty() {
                    return false;
                }
                if let Some(av) = st.action_vars.as_ref() {
                    if let Some(canon) = resolve_action_var_key(av, key) {
                        return st
                            .action_var_sensitive
                            .get(&canon)
                            .copied()
                            .unwrap_or(false);
                    }
                }
                st.action_var_sensitive
                    .iter()
                    .find(|(k, _)| k.eq_ignore_ascii_case(key.trim()))
                    .map(|(_, &s)| s)
                    .unwrap_or(false)
            }
            "global" | "session" => cfg.is_variable_sensitive(scope_lbl, key),
            _ => false,
        }
    }

    #[allow(clippy::too_many_arguments)]
    fn record_var_change(
        &self,
        cfg: &BotAutomationConfig,
        st: &mut ExecState,
        scope: &str,
        key: &str,
        kind: &str,
        before: &str,
        after: &str,
        deleted: bool,
    ) -> bool {
        let sens = self.is_var_sensitive(cfg, scope, key, st);
        st.record_var_change_raw(scope, key, kind, before, after, deleted, sens);
        sens
    }

    async fn exec_set_var_sub_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let key = self.interpolate_state(&sa.key, st).await.trim().to_string();
        let mode = sa.value_mode.trim().to_ascii_lowercase();
        let scope_lbl = trace_scope_label(&sa.scope);
        if key.is_empty() {
            st.record_step(
                "set_var",
                "Set Variable",
                "Skipped: variable key is empty",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let (before_val, before_kind, before_exists) =
            self.read_var_before_trace(scope_lbl, &key, st);
        let mut eff_kind = if sa.var_kind.trim().is_empty() {
            before_kind
        } else {
            sa.var_kind.trim().to_string()
        };

        if !sa.delete && is_list_set_var_mode(&mode) {
            let item = if mode != "list_clear" {
                self.interpolate_state(&sa.value, st)
                    .await
                    .trim()
                    .to_string()
            } else {
                String::new()
            };
            let ci = sa.is_case_insensitive();
            let after_val: String;
            let mut err = None;
            match scope_lbl {
                "arg" => {
                    let canon =
                        resolve_action_var_key(&st.args, &key).unwrap_or_else(|| key.clone());
                    let cur = st.args.get(&canon).map(String::as_str).unwrap_or("");
                    let next = mutate_list_items(&parse_bot_list(cur), &mode, &item, ci);
                    after_val = format_bot_list(&next);
                    st.args.insert(canon, after_val.clone());
                }
                "action" => {
                    let canon = st
                        .action_vars
                        .as_ref()
                        .and_then(|av| resolve_action_var_key(av, &key));
                    let Some(canon) = canon else {
                        st.record_step(
                            "set_var",
                            "Set Variable",
                            format!("Skipped: per-action variable {key:?} is not declared"),
                            StepStatus::Warning,
                            step_start.elapsed(),
                        );
                        return;
                    };
                    let av = st.action_vars.as_mut().unwrap();
                    let cur = av.get(&canon).map(String::as_str).unwrap_or("");
                    let next = mutate_list_items(&parse_bot_list(cur), &mode, &item, ci);
                    after_val = format_bot_list(&next);
                    av.insert(canon.clone(), after_val.clone());
                    st.action_var_kinds.insert(canon, "list".to_string());
                }
                "user" => match self.store().mutate_user_list_var(
                    &st.platform,
                    &st.user_id,
                    &key,
                    &mode,
                    &item,
                    ci,
                ) {
                    Ok(next) => after_val = format_bot_list(&next),
                    Err(e) => {
                        after_val = String::new();
                        err = Some(e);
                    }
                },
                "session" => match self
                    .store()
                    .mutate_global_list_var(&key, &mode, &item, ci, true)
                {
                    Ok(next) => after_val = format_bot_list(&next),
                    Err(e) => {
                        after_val = String::new();
                        err = Some(e);
                    }
                },
                _ => match self
                    .store()
                    .mutate_global_list_var(&key, &mode, &item, ci, false)
                {
                    Ok(next) => after_val = format_bot_list(&next),
                    Err(e) => {
                        after_val = String::new();
                        err = Some(e);
                    }
                },
            }
            if let Some(e) = err {
                st.record_step(
                    "set_var",
                    "Set Variable",
                    format!("{scope_lbl}.{key} ({mode}) — error: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
                return;
            }
            let sens = self.record_var_change(
                cfg,
                st,
                scope_lbl,
                &key,
                "list",
                &before_val,
                &after_val,
                false,
            );
            let detail = if mode == "list_clear" {
                format!("{scope_lbl}.{key} (list_clear) → []")
            } else {
                let item_disp = if sens && !item.trim().is_empty() {
                    SENSITIVE_VALUE_MASK.to_string()
                } else {
                    truncate_trace_detail(&item, 80)
                };
                let after_disp = if sens {
                    mask_sensitive_value(&after_val, true)
                } else {
                    truncate_trace_detail(&after_val, 140)
                };
                format!("{scope_lbl}.{key} ({mode} {item_disp:?}) → {after_disp}")
            };
            st.record_step(
                "set_var",
                "Set Variable",
                detail,
                StepStatus::Ok,
                step_start.elapsed(),
            );
            return;
        }

        let mut val = String::new();
        if !sa.delete {
            let Some(v) = self.evaluate_set_var_value(sa, st).await else {
                st.record_step(
                    "set_var",
                    "Set Variable",
                    format!("{scope_lbl}.{key} unchanged ({mode} did not match or was invalid)"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            };
            val = v;
            if val.is_empty() && !sa.default_value.trim().is_empty() {
                val = self.interpolate_state(&sa.default_value, st).await;
            }
        }

        let mut after_val = val.clone();
        let mut err = None;
        match scope_lbl {
            "arg" => {
                let canon = resolve_action_var_key(&st.args, &key).unwrap_or_else(|| key.clone());
                if sa.delete {
                    st.args.remove(&canon);
                    after_val.clear();
                } else {
                    st.args.insert(canon, val);
                }
                eff_kind = "string".to_string();
            }
            "action" => {
                let canon = st
                    .action_vars
                    .as_ref()
                    .and_then(|av| resolve_action_var_key(av, &key));
                let Some(canon) = canon else {
                    st.record_step(
                        "set_var",
                        "Set Variable",
                        format!("Skipped: per-action variable {key:?} is not declared"),
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                };
                let av = st.action_vars.as_mut().unwrap();
                if sa.delete {
                    av.insert(canon, String::new());
                    after_val.clear();
                } else {
                    let is_list = st
                        .action_var_kinds
                        .get(&canon)
                        .is_some_and(|k| k.eq_ignore_ascii_case("list"))
                        || sa.var_kind.eq_ignore_ascii_case("list");
                    if is_list {
                        val = format_bot_list(&parse_bot_list(&val));
                        eff_kind = "list".to_string();
                    } else if eff_kind.is_empty() {
                        eff_kind = st.action_var_kinds.get(&canon).cloned().unwrap_or_default();
                    }
                    after_val = val.clone();
                    av.insert(canon, val);
                }
            }
            "user" => {
                if sa.delete {
                    err = self
                        .store()
                        .delete_user_var(&st.platform, &st.user_id, &key)
                        .err();
                    after_val.clear();
                } else {
                    err = self
                        .store()
                        .set_user_var(&st.platform, &st.user_id, &key, &sa.var_kind, &val)
                        .err();
                    if let Some(uv) = self.store().get_user_var(&st.platform, &st.user_id, &key) {
                        after_val = uv.value;
                        eff_kind = uv.kind;
                    }
                }
            }
            "session" => {
                if sa.delete {
                    err = self.store().delete_global_var(&key, true).err();
                    after_val.clear();
                } else {
                    let kind = if sa.var_kind.trim().is_empty() {
                        declared_var_kind(&cfg.variables, "session", &key)
                    } else {
                        sa.var_kind.as_str()
                    };
                    err = self.store().set_global_var(&key, kind, &val, true).err();
                    if let Some(gv) = self.store().get_global_var(&key, true) {
                        after_val = gv.value;
                        eff_kind = gv.kind;
                    }
                }
            }
            _ => {
                if sa.delete {
                    err = self.store().delete_global_var(&key, false).err();
                    after_val.clear();
                } else {
                    let kind = if sa.var_kind.trim().is_empty() {
                        declared_var_kind(&cfg.variables, "global", &key)
                    } else {
                        sa.var_kind.as_str()
                    };
                    err = self.store().set_global_var(&key, kind, &val, false).err();
                    if let Some(gv) = self.store().get_global_var(&key, false) {
                        after_val = gv.value;
                        eff_kind = gv.kind;
                    }
                }
            }
        }

        if let Some(e) = err {
            st.record_step(
                "set_var",
                "Set Variable",
                format!("{scope_lbl}.{key} — error: {e}"),
                StepStatus::Error,
                step_start.elapsed(),
            );
            return;
        }
        if eff_kind.is_empty() {
            eff_kind = "string".to_string();
        }
        if sa.delete {
            if before_exists {
                self.record_var_change(cfg, st, scope_lbl, &key, &eff_kind, &before_val, "", true);
            }
            st.record_step(
                "set_var",
                "Set Variable",
                format!("Deleted {scope_lbl}.{key}"),
                StepStatus::Ok,
                step_start.elapsed(),
            );
            return;
        }
        let sens = self.record_var_change(
            cfg,
            st,
            scope_lbl,
            &key,
            &eff_kind,
            &before_val,
            &after_val,
            false,
        );
        let val_disp = if sens {
            let m = mask_sensitive_value(&after_val, true);
            if m.is_empty() {
                "(empty)".to_string()
            } else {
                m
            }
        } else {
            format!("{:?}", truncate_trace_detail(&after_val, 160))
        };
        st.record_step(
            "set_var",
            "Set Variable",
            format!("{scope_lbl}.{key} = {val_disp}"),
            StepStatus::Ok,
            step_start.elapsed(),
        );
    }

    async fn evaluate_set_var_value(
        &self,
        sa: &BotSubActionDef,
        st: &mut ExecState,
    ) -> Option<String> {
        let raw_val = self.interpolate_state(&sa.value, st).await;
        let mode = sa.value_mode.trim().to_ascii_lowercase();
        match mode.as_str() {
            "" | "direct" => Some(raw_val),
            "regex_replace" | "regex_extract" => {
                let mut pat = sa.regex_pattern.trim().to_string();
                if pat.is_empty() {
                    self.logf(&format!(
                        "Set Variable ({mode}) skipped: empty regex pattern"
                    ));
                    return None;
                }
                pat = translate_dotnet_regex(&pat);
                if sa.is_case_insensitive() && !pat.starts_with("(?i)") && !pat.starts_with("(?-i)")
                {
                    pat.insert_str(0, "(?i)");
                }
                let re = match Regex::new(&pat) {
                    Ok(r) => r,
                    Err(e) => {
                        self.logf(&format!(
                            "Set Variable ({mode}) invalid regex {:?}: {e}",
                            sa.regex_pattern
                        ));
                        return None;
                    }
                };
                let mut out_tmpl = self.interpolate_state(&sa.regex_output, st).await;
                if mode == "regex_replace" {
                    return Some(re.replace_all(&raw_val, out_tmpl.as_str()).into_owned());
                }
                let caps = re.captures(&raw_val)?;
                if out_tmpl.is_empty() {
                    out_tmpl = if re.captures_len() > 1 {
                        "$1".to_string()
                    } else {
                        "$0".to_string()
                    };
                }
                let mut expanded = String::new();
                caps.expand(&out_tmpl, &mut expanded);
                Some(expanded)
            }
            _ => Some(raw_val),
        }
    }

    async fn exec_inc_var_sub_action(
        &self,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let cfg = self.current_bot_config();
        let key = self.interpolate_state(&sa.key, st).await.trim().to_string();
        let delta = if sa.delta == 0.0 { 1.0 } else { sa.delta };
        let scope_lbl = trace_scope_label(&sa.scope);
        if key.is_empty() {
            st.record_step(
                "inc_var",
                "Increment Variable",
                "Skipped: variable key is empty",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let (before_val, before_kind, _) = self.read_var_before_trace(scope_lbl, &key, st);
        let mut after_val = String::new();
        let mut eff_kind = before_kind;
        let mut err = None;

        match scope_lbl {
            "action" => {
                let canon = st
                    .action_vars
                    .as_ref()
                    .and_then(|av| resolve_action_var_key(av, &key));
                let Some(canon) = canon else {
                    st.record_step(
                        "inc_var",
                        "Increment Variable",
                        format!("Skipped: per-action variable {key:?} is not declared"),
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                };
                let av = st.action_vars.as_mut().unwrap();
                let cur_val: f64 = av
                    .get(&canon)
                    .map(|s| s.trim().parse().unwrap_or(0.0))
                    .unwrap_or(0.0);
                let new_val = cur_val + delta;
                let kind = st
                    .action_var_kinds
                    .get(&canon)
                    .map(String::as_str)
                    .unwrap_or("");
                after_val = format_action_inc_number(new_val, kind, delta);
                av.insert(canon.clone(), after_val.clone());
                st.args.insert(canon.clone(), after_val.clone());
                eff_kind = kind.to_string();
            }
            "user" => match self
                .store()
                .increment_user_var(&st.platform, &st.user_id, &key, delta)
            {
                Ok(new_val) => {
                    after_val = format!("{new_val}");
                    st.args.insert(key.clone(), after_val.clone());
                    if let Some(uv) = self.store().get_user_var(&st.platform, &st.user_id, &key) {
                        after_val = uv.value;
                        eff_kind = uv.kind;
                    }
                }
                Err(e) => err = Some(e),
            },
            "session" => match self.store().increment_global_var(&key, delta, true) {
                Ok(new_val) => {
                    after_val = format!("{new_val}");
                    st.args.insert(key.clone(), after_val.clone());
                    if let Some(gv) = self.store().get_global_var(&key, true) {
                        after_val = gv.value;
                        eff_kind = gv.kind;
                    }
                }
                Err(e) => err = Some(e),
            },
            _ => match self.store().increment_global_var(&key, delta, false) {
                Ok(new_val) => {
                    after_val = format!("{new_val}");
                    st.args.insert(key.clone(), after_val.clone());
                    if let Some(gv) = self.store().get_global_var(&key, false) {
                        after_val = gv.value;
                        eff_kind = gv.kind;
                    }
                }
                Err(e) => err = Some(e),
            },
        }

        if let Some(e) = err {
            st.record_step(
                "inc_var",
                "Increment Variable",
                format!("{scope_lbl}.{key} += {delta} — error: {e}"),
                StepStatus::Error,
                step_start.elapsed(),
            );
            return;
        }
        if eff_kind.is_empty() {
            eff_kind = "int".to_string();
        }
        let sens = self.record_var_change(
            &cfg,
            st,
            scope_lbl,
            &key,
            &eff_kind,
            &before_val,
            &after_val,
            false,
        );
        let b_disp = if sens {
            mask_sensitive_value(&before_val, true)
        } else {
            format!("{before_val:?}")
        };
        let a_disp = if sens {
            mask_sensitive_value(&after_val, true)
        } else {
            format!("{after_val:?}")
        };
        st.record_step(
            "inc_var",
            "Increment Variable",
            format!("{scope_lbl}.{key} += {delta} ({b_disp} → {a_disp})"),
            StepStatus::Ok,
            step_start.elapsed(),
        );
    }

    async fn exec_platform_sub_action(&self, sa: &BotSubActionDef, st: &mut ExecState) {
        let step_start = Instant::now();
        macro_rules! fail {
            ($msg:expr) => {{
                let msg = $msg.to_string();
                st.args.insert("platformActionError".into(), msg.clone());
                st.broken = true;
                self.logf(&format!("Platform action failed (stopping action): {msg}"));
                st.record_step(
                    "platform_action",
                    "Platform Action",
                    format!("Error: {msg}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
                return;
            }};
        }

        if !self.has_platform_action() {
            fail!("platform action bridge unavailable");
        }

        let mut plat = self
            .interpolate_state(&sa.platform, st)
            .await
            .trim()
            .to_ascii_lowercase();
        if plat.is_empty() {
            plat = st.platform.trim().to_ascii_lowercase();
        }
        if plat.is_empty() {
            plat = "twitch".to_string();
        }
        let op = self
            .interpolate_state(&sa.operation, st)
            .await
            .trim()
            .to_ascii_lowercase();
        if op.is_empty() {
            fail!("platform action operation is required");
        }
        let mut mode = self
            .interpolate_state(&sa.mode, st)
            .await
            .trim()
            .to_ascii_lowercase();

        let raw_target = sa.target.trim();
        let mut target = self
            .interpolate_state(&sa.target, st)
            .await
            .trim()
            .to_string();
        if !raw_target.is_empty()
            && target == raw_target
            && target.starts_with('%')
            && target.ends_with('%')
            && target.matches('%').count() == 2
        {
            target.clear();
        }
        if raw_target.is_empty()
            && (op == "shoutout"
                || op == "lookup_user"
                || op == "follow_age"
                || (op == "raid" && mode != "cancel"))
        {
            target = st
                .args
                .get("targetUser")
                .map(|s| s.trim().to_string())
                .unwrap_or_default();
            if target.is_empty() {
                target = st
                    .args
                    .get("arg0")
                    .map(|s| s.trim().to_string())
                    .unwrap_or_default();
            }
            if target.is_empty()
                && st
                    .args
                    .get("kind")
                    .is_some_and(|k| k.trim().eq_ignore_ascii_case(EventKind::Raid.as_str()))
            {
                target = st
                    .args
                    .get("user")
                    .map(|s| s.trim().to_string())
                    .unwrap_or_default();
            }
        }
        target = target.trim().trim_start_matches('@').trim().to_string();

        let mut reward_id = self
            .interpolate_state(&sa.reward_id, st)
            .await
            .trim()
            .to_string();
        if op == "toggle_reward" && reward_id.is_empty() {
            reward_id = target.clone();
        }
        let text = self
            .interpolate_state(&sa.text, st)
            .await
            .trim()
            .to_string();
        let description = self
            .interpolate_state(&sa.reason, st)
            .await
            .trim()
            .to_string();
        let category = self
            .interpolate_state(&sa.channel_category, st)
            .await
            .trim()
            .to_string();
        let mut tags = Vec::new();
        for raw_tag in &sa.channel_tags {
            let ct = self.interpolate_state(raw_tag, st).await.trim().to_string();
            if !ct.is_empty() {
                tags.push(ct);
            }
        }

        if op == "broadcaster_info" {
            let req = PlatformActionRequest {
                platform: plat.clone(),
                operation: op,
                ..Default::default()
            };
            match self.call_platform_action(req).await {
                Ok(res) => {
                    st.args.remove("platformActionError");
                    let disp = if res.resolved_display.trim().is_empty() {
                        res.resolved_user.clone()
                    } else {
                        res.resolved_display.clone()
                    };
                    st.args.insert("broadcastUser".into(), disp.clone());
                    st.args
                        .insert("broadcastUserName".into(), res.resolved_user.clone());
                    st.args
                        .insert("broadcastUserId".into(), res.resolved_id.clone());
                    let broadcaster = if res.resolved_user.trim().is_empty() {
                        disp.clone()
                    } else {
                        res.resolved_user.clone()
                    };
                    st.args.insert("broadcaster".into(), broadcaster);
                    st.args
                        .insert("broadcasterId".into(), res.resolved_id.clone());
                    st.args.insert("category".into(), res.category.clone());
                    st.args.insert("broadcastTitle".into(), res.stream_title);
                    st.args.insert("broadcastGame".into(), res.category);
                    st.record_step(
                        "platform_action",
                        "Platform Action (Broadcaster Info)",
                        format!("[{plat}] {disp} ({})", res.resolved_id),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
                Err(e) => {
                    st.args.insert("platformActionError".into(), e.to_string());
                    self.logf(&format!("Platform broadcaster_info failed: {e}"));
                    st.record_step(
                        "platform_action",
                        "Platform Action (Broadcaster Info)",
                        format!("[{plat}] error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                }
            }
            return;
        }

        if op == "follow_age" {
            let clear = |args: &mut HashMap<String, String>| {
                args.insert("isFollowing".into(), "false".into());
                for k in [
                    "followAgeLong",
                    "followAgeShort",
                    "followAge",
                    "followDate",
                    "followDateUtc",
                    "followAgeYears",
                    "followAgeMonths",
                    "followAgeDays",
                    "followAgeHours",
                    "followAgeMinutes",
                    "followAgeSeconds",
                ] {
                    args.remove(k);
                }
            };
            if target.is_empty() {
                clear(&mut st.args);
                st.record_step(
                    "platform_action",
                    "Platform Action (Follow Age)",
                    "Skipped: target username is empty (isFollowing=false)",
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
            let req = PlatformActionRequest {
                platform: plat.clone(),
                operation: op,
                target: target.clone(),
                ..Default::default()
            };
            match self.call_platform_action(req).await {
                Ok(res) => {
                    st.args.remove("platformActionError");
                    if res.is_following == Some(true) {
                        if let Some(followed_at) = res.followed_at {
                            let fa = format_follow_age_components(followed_at, Utc::now());
                            st.args.insert("isFollowing".into(), "true".into());
                            st.args.insert("followAgeLong".into(), fa.long_str.clone());
                            st.args.insert("followAgeShort".into(), fa.short_str);
                            st.args.insert("followAge".into(), fa.long_str.clone());
                            st.args.insert(
                                "followDate".into(),
                                followed_at
                                    .with_timezone(&Local)
                                    .format("%Y-%m-%d %H:%M:%S")
                                    .to_string(),
                            );
                            st.args
                                .insert("followDateUtc".into(), followed_at.to_rfc3339());
                            st.args
                                .insert("followAgeYears".into(), fa.years.to_string());
                            st.args
                                .insert("followAgeMonths".into(), fa.months.to_string());
                            st.args.insert("followAgeDays".into(), fa.days.to_string());
                            st.args
                                .insert("followAgeHours".into(), fa.hours.to_string());
                            st.args
                                .insert("followAgeMinutes".into(), fa.mins.to_string());
                            st.args
                                .insert("followAgeSeconds".into(), fa.secs.to_string());
                            st.record_step(
                                "platform_action",
                                "Platform Action (Follow Age)",
                                format!("[{plat}] {target:?} → following ({})", fa.long_str),
                                StepStatus::Ok,
                                step_start.elapsed(),
                            );
                            return;
                        }
                    }
                    clear(&mut st.args);
                    st.record_step(
                        "platform_action",
                        "Platform Action (Follow Age)",
                        format!("[{plat}] {target:?} → not following"),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
                Err(e) => {
                    st.args.insert("platformActionError".into(), e.to_string());
                    clear(&mut st.args);
                    self.logf(&format!("Platform follow_age failed: {e}"));
                    st.record_step(
                        "platform_action",
                        "Platform Action (Follow Age)",
                        format!("[{plat}] {target:?} — error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                }
            }
            return;
        }

        if op == "lookup_user" {
            let clear = |args: &mut HashMap<String, String>| {
                args.insert("lookupExists".into(), "false".into());
                args.insert("lookupUser".into(), String::new());
                args.insert("lookupDisplayName".into(), String::new());
                args.insert("lookupUserId".into(), String::new());
                args.insert("lookupStreamTitle".into(), String::new());
                args.insert("lookupCategory".into(), String::new());
                for k in [
                    "targetUser",
                    "targetUserName",
                    "targetUserId",
                    "targetUserProfileImageUrl",
                    "targetDescription",
                    "targetCreatedAt",
                    "targetIsPartner",
                    "targetIsAffiliate",
                    "game",
                    "gameId",
                    "status",
                    "tags",
                    "tagsDelimited",
                ] {
                    args.remove(k);
                }
            };
            if target.is_empty() {
                clear(&mut st.args);
                st.record_step(
                    "platform_action",
                    "Platform Action (Lookup User)",
                    "Skipped: target username is empty (lookupExists=false)",
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
            let req = PlatformActionRequest {
                platform: plat.clone(),
                operation: op,
                target: target.clone(),
                ..Default::default()
            };
            match self.call_platform_action(req).await {
                Ok(res) => {
                    st.args.remove("platformActionError");
                    let exists = res.user_exists == Some(true);
                    let disp = if res.resolved_display.trim().is_empty() {
                        res.resolved_user.clone()
                    } else {
                        res.resolved_display.clone()
                    };
                    st.args.insert("lookupExists".into(), exists.to_string());
                    st.args
                        .insert("lookupUser".into(), res.resolved_user.clone());
                    st.args.insert("lookupDisplayName".into(), disp.clone());
                    st.args
                        .insert("lookupUserId".into(), res.resolved_id.clone());
                    st.args
                        .insert("lookupStreamTitle".into(), res.stream_title.clone());
                    st.args
                        .insert("lookupCategory".into(), res.category.clone());
                    if exists {
                        let btype = res.broadcaster_type.trim().to_ascii_lowercase();
                        st.args.insert("targetUser".into(), disp.clone());
                        st.args.insert("targetUserName".into(), res.resolved_user);
                        st.args.insert("targetUserId".into(), res.resolved_id);
                        st.args
                            .insert("targetUserProfileImageUrl".into(), res.profile_image_url);
                        st.args.insert("targetDescription".into(), res.description);
                        st.args.insert("targetCreatedAt".into(), res.created_at);
                        st.args
                            .insert("targetIsPartner".into(), (btype == "partner").to_string());
                        st.args.insert(
                            "targetIsAffiliate".into(),
                            (btype == "affiliate").to_string(),
                        );
                        st.args.insert("game".into(), res.category.clone());
                        st.args.insert("category".into(), res.category);
                        st.args.insert("gameId".into(), res.category_id);
                        st.args.insert("status".into(), res.stream_title);
                        st.args.insert("tags".into(), res.tags.join(", "));
                        st.args.insert("tagsDelimited".into(), res.tags.join(","));
                    } else {
                        for k in [
                            "targetUser",
                            "targetUserName",
                            "targetUserId",
                            "targetUserProfileImageUrl",
                            "targetDescription",
                            "targetCreatedAt",
                            "targetIsPartner",
                            "targetIsAffiliate",
                            "game",
                            "category",
                            "gameId",
                            "status",
                            "tags",
                            "tagsDelimited",
                        ] {
                            st.args.remove(k);
                        }
                    }
                    st.record_step(
                        "platform_action",
                        "Platform Action (Lookup User)",
                        format!("[{plat}] {target:?} → exists={exists} ({disp})"),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
                Err(e) => {
                    st.args.insert("platformActionError".into(), e.to_string());
                    clear(&mut st.args);
                    self.logf(&format!("Platform lookup_user failed: {e}"));
                    st.record_step(
                        "platform_action",
                        "Platform Action (Lookup User)",
                        format!("[{plat}] {target:?} — error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                }
            }
            return;
        }

        match op.as_str() {
            "shoutout" if target.is_empty() => fail!("shoutout target username is required"),
            "announcement" if text.is_empty() => fail!("announcement message text is required"),
            "toggle_reward" => {
                if reward_id.is_empty() {
                    fail!("reward ID or title is required");
                }
                if mode.is_empty() {
                    mode = "enable".to_string();
                }
            }
            "toggle_reward_group" => {
                if target.is_empty() {
                    fail!("reward group name is required");
                }
                if mode.is_empty() {
                    mode = "enable".to_string();
                }
            }
            "chat_mode" if mode.is_empty() => mode = "slow_on".to_string(),
            "shield_mode" if mode.is_empty() => mode = "on".to_string(),
            "raid" => {
                if mode.is_empty() {
                    mode = "start".to_string();
                }
                if mode != "cancel" && target.is_empty() {
                    fail!("raid target username is required");
                }
            }
            "update_channel_info" if text.is_empty() && category.is_empty() && tags.is_empty() => {
                fail!("update channel info requires a title, category, or at least one tag");
            }
            "update_broadcast" if text.is_empty() && description.is_empty() => {
                fail!("update broadcast requires a title or description");
            }
            _ => {}
        }

        let choices = if op == "create_poll" || op == "create_prediction" {
            tags.clone()
        } else {
            Vec::new()
        };
        let cost = if op == "update_reward" {
            sa.duration_seconds
        } else {
            0
        };
        let reward_color = if op == "update_reward" && !sa.value.trim().is_empty() {
            self.interpolate_state(&sa.value, st)
                .await
                .trim()
                .to_string()
        } else {
            sa.announcement_color.clone()
        };

        let req = PlatformActionRequest {
            platform: plat.clone(),
            operation: op.clone(),
            mode: mode.clone(),
            target: target.clone(),
            reward_id: reward_id.clone(),
            text: text.clone(),
            description: description.clone(),
            prompt: description,
            color: reward_color,
            send_as: sa.send_as.clone(),
            category: category.clone(),
            tags,
            choices,
            cost,
            count: sa.count,
            duration: sa.duration_seconds,
            additive: false,
            extra_id: target.clone(),
        };

        let res = match self.call_platform_action(req).await {
            Ok(r) => r,
            Err(e) => fail!(e.to_string()),
        };

        st.args.remove("platformActionError");
        match op.as_str() {
            "viewer_count" => {
                st.args
                    .insert("viewerCount".into(), res.int_result.to_string());
                if let Some(live) = res.bool_result {
                    st.args.insert("isLive".into(), live.to_string());
                }
            }
            "follower_count" => {
                st.args
                    .insert("followerCount".into(), res.int_result.to_string());
            }
            "team_info" => {
                let teams: Vec<Value> = serde_json::from_str(&res.json_result).unwrap_or_default();
                st.args.insert("teamCount".into(), teams.len().to_string());
                if let Some(first) = teams.first() {
                    st.args.insert("foundTeam".into(), "True".into());
                    st.args.insert(
                        "teamId".into(),
                        first.get("id").and_then(Value::as_str).unwrap_or("").into(),
                    );
                    st.args.insert(
                        "teamName".into(),
                        first
                            .get("team_name")
                            .and_then(Value::as_str)
                            .unwrap_or("")
                            .into(),
                    );
                    st.args.insert(
                        "teamDisplayName".into(),
                        first
                            .get("team_display_name")
                            .and_then(Value::as_str)
                            .unwrap_or("")
                            .into(),
                    );
                } else {
                    st.args.insert("foundTeam".into(), "False".into());
                    st.args.remove("teamId");
                    st.args.remove("teamName");
                    st.args.remove("teamDisplayName");
                }
            }
            "random_users" => {
                let users: Vec<Value> = serde_json::from_str(&res.json_result).unwrap_or_default();
                st.args
                    .insert("randomUsersCount".into(), users.len().to_string());
                for (i, u) in users.iter().enumerate() {
                    let id = u.get("ID").and_then(Value::as_str).unwrap_or("");
                    let login = u.get("Login").and_then(Value::as_str).unwrap_or("");
                    let disp_raw = u.get("DisplayName").and_then(Value::as_str).unwrap_or("");
                    let disp = if disp_raw.is_empty() { login } else { disp_raw };
                    st.args.insert(format!("randomUser{i}"), disp.into());
                    st.args.insert(format!("randomUserName{i}"), login.into());
                    st.args.insert(format!("randomUserId{i}"), id.into());
                    if i == 0 {
                        st.args.insert("randomUser".into(), disp.into());
                        st.args.insert("randomUserName".into(), login.into());
                        st.args.insert("randomUserId".into(), id.into());
                    }
                }
            }
            "present_user" => {
                let parsed: Value = serde_json::from_str(&res.json_result).unwrap_or(Value::Null);
                let total = parsed.get("total").and_then(Value::as_i64).unwrap_or(0);
                st.args.insert("presentUserCount".into(), total.to_string());
                if let Some(u) = parsed.get("user").filter(|v| v.is_object()) {
                    let id = u.get("ID").and_then(Value::as_str).unwrap_or("");
                    let login = u.get("Login").and_then(Value::as_str).unwrap_or("");
                    let disp_raw = u.get("DisplayName").and_then(Value::as_str).unwrap_or("");
                    let disp = if disp_raw.is_empty() { login } else { disp_raw };
                    if !id.is_empty() || !login.is_empty() {
                        st.args.insert("presentUserFound".into(), "True".into());
                        st.args.insert("presentUser".into(), disp.into());
                        st.args.insert("presentUserName".into(), login.into());
                        st.args.insert("presentUserId".into(), id.into());
                    } else {
                        st.args.insert("presentUserFound".into(), "False".into());
                    }
                } else {
                    st.args.insert("presentUserFound".into(), "False".into());
                }
            }
            _ => {}
        }

        let mut clip_save_err = None;
        if !res.clip_url.is_empty() {
            st.args.insert("clipUrl".into(), res.clip_url.clone());
            let save_key = sa.save_var.trim();
            if !save_key.is_empty() {
                let (before_val, _, _) = self.read_var_before_trace("session", save_key, st);
                st.args.insert(save_key.to_string(), res.clip_url.clone());
                if let Err(e) = self
                    .store()
                    .set_global_var(save_key, "string", &res.clip_url, true)
                {
                    clip_save_err = Some(e);
                } else {
                    let cfg = self.current_bot_config();
                    self.record_var_change(
                        &cfg,
                        st,
                        "session",
                        save_key,
                        "string",
                        &before_val,
                        &res.clip_url,
                        false,
                    );
                }
            }
        }
        if !res.resolved_user.is_empty() {
            st.args
                .insert("shoutoutUser".into(), res.resolved_user.clone());
        }
        if !res.resolved_id.is_empty() {
            st.args
                .insert("shoutoutUserId".into(), res.resolved_id.clone());
        }

        let mut detail = match op.as_str() {
            "shoutout" => format!("[{plat}] Shoutout → {target}"),
            "announcement" => {
                if !sa.announcement_color.is_empty() {
                    format!(
                        "[{plat}] Announcement ({}): {:?}",
                        sa.announcement_color,
                        truncate_trace_detail(&text, 240)
                    )
                } else {
                    format!(
                        "[{plat}] Announcement: {:?}",
                        truncate_trace_detail(&text, 240)
                    )
                }
            }
            "toggle_reward" => {
                let lbl = if res.resolved_title.is_empty() {
                    &reward_id
                } else {
                    &res.resolved_title
                };
                format!("[{plat}] Reward {mode}: {lbl:?}")
            }
            "toggle_reward_group" => format!("[{plat}] Reward group {target:?} → {mode}"),
            "viewer_count" => format!("[{plat}] Viewer count → {}", res.int_result),
            "follower_count" => format!("[{plat}] Follower count → {}", res.int_result),
            "team_info" => format!(
                "[{plat}] Team info (found={})",
                st.args.get("foundTeam").map(String::as_str).unwrap_or("")
            ),
            "random_users" => format!(
                "[{plat}] Random users ({})",
                st.args
                    .get("randomUsersCount")
                    .map(String::as_str)
                    .unwrap_or("")
            ),
            "present_user" => format!(
                "[{plat}] Present user (found={})",
                st.args
                    .get("presentUserFound")
                    .map(String::as_str)
                    .unwrap_or("")
            ),
            "clear_chat" => format!("[{plat}] Cleared chat"),
            "chat_mode" => {
                if sa.duration_seconds > 0 && (mode == "slow_on" || mode == "follower_on") {
                    format!("[{plat}] Chat mode → {mode} ({})", sa.duration_seconds)
                } else {
                    format!("[{plat}] Chat mode → {mode}")
                }
            }
            "shield_mode" => format!("[{plat}] Shield Mode → {mode}"),
            "commercial" => {
                let dur = if sa.duration_seconds <= 0 {
                    30
                } else {
                    sa.duration_seconds
                };
                format!("[{plat}] Started {dur}s commercial")
            }
            "raid" => {
                if mode == "cancel" {
                    format!("[{plat}] Cancelled outgoing raid")
                } else {
                    format!("[{plat}] Started raid → {target}")
                }
            }
            "create_clip" => {
                if res.clip_url.is_empty() {
                    format!("[{plat}] Clip created")
                } else {
                    format!("[{plat}] Clip created: {}", res.clip_url)
                }
            }
            "stream_marker" => format!("[{plat}] Stream marker {text:?}"),
            "update_channel_info" => {
                format!("[{plat}] Updated channel info (title={text:?} category={category:?})")
            }
            "update_broadcast" => format!("[{plat}] Updated broadcast (title={text:?})"),
            "ad_break" => {
                let dur = if sa.duration_seconds <= 0 {
                    if plat == "kick" {
                        60
                    } else {
                        30
                    }
                } else {
                    sa.duration_seconds
                };
                if plat == "kick" {
                    format!("[{plat}] Started {dur}s ad break")
                } else {
                    format!("[{plat}] Inserted {dur}s ad break cuepoint")
                }
            }
            _ => format!("[{plat}] {op}"),
        };

        let status = if let Some(e) = clip_save_err {
            detail.push_str(&format!(" (save var error: {e})"));
            StepStatus::Warning
        } else {
            StepStatus::Ok
        };
        st.record_step(
            "platform_action",
            "Platform Action",
            detail,
            status,
            step_start.elapsed(),
        );
    }

    async fn exec_http_sub_action(&self, sa: &BotSubActionDef, st: &mut ExecState) {
        let step_start = Instant::now();
        let raw_url = self.interpolate_state(&sa.url, st).await.trim().to_string();
        let lower_url = raw_url.to_ascii_lowercase();
        if !lower_url.starts_with("http://") && !lower_url.starts_with("https://") {
            st.record_step(
                "http_request",
                "HTTP Request",
                format!("Skipped: invalid or empty URL {raw_url:?}"),
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        if let Err(msg) = validate_bot_http_url(&sa.url, &raw_url) {
            st.record_step(
                "http_request",
                "HTTP Request",
                format!("Blocked: {msg}"),
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        if !self.allow_private_http() {
            if let Err(e) = validate_public_url(&raw_url).await {
                st.record_step(
                    "http_request",
                    "HTTP Request",
                    format!("Blocked: {e}"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
        }

        let method_str = {
            let m = sa.method.trim().to_ascii_uppercase();
            if m.is_empty() {
                "GET".to_string()
            } else {
                m
            }
        };
        let method = match Method::from_bytes(method_str.as_bytes()) {
            Ok(m) => m,
            Err(e) => {
                st.record_step(
                    "http_request",
                    "HTTP Request",
                    format!("{method_str} {raw_url} — invalid method: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
                return;
            }
        };

        let mut interpolated_headers: HashMap<String, String> = HashMap::new();
        for (hk, hv) in &sa.headers {
            interpolated_headers.insert(hk.clone(), self.interpolate_state(hv, st).await);
        }

        let mut req_builder = self
            .http_client()
            .request(method.clone(), &raw_url)
            .timeout(Duration::from_secs(10));

        if !interpolated_headers.is_empty() {
            let mut hmap = HeaderMap::new();
            for (hk, hv) in &interpolated_headers {
                if let (Ok(name), Ok(val)) = (
                    HeaderName::from_bytes(hk.as_bytes()),
                    HeaderValue::from_str(hv),
                ) {
                    hmap.insert(name, val);
                }
            }
            req_builder = req_builder.headers(hmap);
        }

        if !sa.body.is_empty() {
            let body_str = if has_non_json_content_type(&interpolated_headers) {
                self.interpolate_state(&sa.body, st).await
            } else {
                self.interpolate_json_aware(&sa.body, st).await
            };
            req_builder = req_builder.body(body_str);
        }

        let resp = match req_builder.send().await {
            Ok(r) => r,
            Err(e) => {
                st.record_step(
                    "http_request",
                    "HTTP Request",
                    format!("{method_str} {raw_url} — error: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
                return;
            }
        };

        let status_code = resp.status().as_u16();
        let mut raw = Vec::new();
        let mut resp = resp;
        while let Ok(Some(chunk)) = resp.chunk().await {
            let remaining = MAX_HTTP_RESPONSE_BYTES.saturating_sub(raw.len());
            if remaining == 0 {
                break;
            }
            let take = remaining.min(chunk.len());
            raw.extend_from_slice(&chunk[..take]);
            if take < chunk.len() {
                break;
            }
        }
        let resp_text = String::from_utf8_lossy(&raw).trim().to_string();
        st.args.insert("httpStatus".into(), status_code.to_string());
        st.args.insert("httpResponse".into(), resp_text.clone());

        let mut saved_sensitive = false;
        let mut save_var_err = None;
        let key = sa.save_var.trim();
        if !key.is_empty() {
            let (before_val, _, _) = self.read_var_before_trace("session", key, st);
            st.args.insert(key.to_string(), resp_text.clone());
            match self.store().set_global_var(key, "string", &resp_text, true) {
                Ok(()) => {
                    let cfg = self.current_bot_config();
                    saved_sensitive = self.record_var_change(
                        &cfg,
                        st,
                        "session",
                        key,
                        "string",
                        &before_val,
                        &resp_text,
                        false,
                    );
                }
                Err(e) => {
                    save_var_err = Some(e);
                    saved_sensitive = self
                        .current_bot_config()
                        .is_variable_sensitive("session", key);
                }
            }
        }

        if sa.parse_json && !resp_text.is_empty() {
            if let Ok(parsed) = serde_json::from_str::<Value>(&resp_text) {
                let prefix = if key.is_empty() { "json" } else { key };
                flatten_json_to_args(prefix, &parsed, &mut st.args, 0);
            }
        }

        let mut detail = format!(
            "{method_str} {raw_url} → HTTP {status_code} ({} bytes)",
            raw.len()
        );
        if !resp_text.is_empty() {
            if saved_sensitive {
                detail.push_str(&format!(": {SENSITIVE_VALUE_MASK}"));
            } else {
                detail.push_str(&format!(": {}", truncate_trace_detail(&resp_text, 120)));
            }
        }
        let status = if status_code >= 400 || save_var_err.is_some() {
            StepStatus::Warning
        } else {
            StepStatus::Ok
        };
        if let Some(e) = save_var_err {
            detail.push_str(&format!(" (save var error: {e})"));
        }
        st.record_step(
            "http_request",
            "HTTP Request",
            detail,
            status,
            step_start.elapsed(),
        );
    }

    async fn exec_obs_sub_action(&self, sa: &BotSubActionDef, st: &mut ExecState) {
        let step_start = Instant::now();
        let op = sa.obs_operation.trim().to_ascii_lowercase();
        let obs = self.obs_client();
        if !obs.is_connected() {
            self.logf(&format!(
                "OBS sub-action {op:?} skipped: OBS is not connected"
            ));
            st.record_step(
                "obs",
                "Control OBS",
                format!("Skipped ({op}): OBS is not connected"),
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let mode = sa.obs_mode.trim().to_ascii_lowercase();
        let scene = self
            .interpolate_state(&sa.obs_scene, st)
            .await
            .trim()
            .to_string();
        let source = self
            .interpolate_state(&sa.obs_source, st)
            .await
            .trim()
            .to_string();
        let filter = self
            .interpolate_state(&sa.obs_filter, st)
            .await
            .trim()
            .to_string();
        let input = self
            .interpolate_state(&sa.obs_input, st)
            .await
            .trim()
            .to_string();
        let transition = self
            .interpolate_state(&sa.obs_transition, st)
            .await
            .trim()
            .to_string();

        let timeout = Duration::from_secs(5);
        let err: Option<String> = match op.as_str() {
            "set_scene" if !scene.is_empty() => {
                let res = if mode == "preview" {
                    tokio::time::timeout(timeout, obs.set_current_preview_scene(&scene)).await
                } else {
                    tokio::time::timeout(timeout, obs.set_current_program_scene(&scene)).await
                };
                extract_timeout_obs_err(res)
            }
            "get_current_scene" => {
                let cur = tokio::time::timeout(timeout, obs.resolve_current_program_scene())
                    .await
                    .unwrap_or_default();
                st.args.insert("currentScene".into(), cur.clone());
                st.args.insert("obs.scene".into(), cur);
                None
            }
            "previous_scene" => extract_timeout_obs_err(
                tokio::time::timeout(timeout, obs.switch_to_previous_scene()).await,
            ),
            "set_source_visible" if !source.is_empty() => {
                let vis_mode = if mode.is_empty() {
                    if sa.obs_visible {
                        "show"
                    } else {
                        "hide"
                    }
                } else {
                    mode.as_str()
                };
                extract_timeout_obs_err(
                    tokio::time::timeout(
                        timeout,
                        obs.set_scene_item_enabled_mode(&scene, &source, vis_mode),
                    )
                    .await,
                )
            }
            "set_filter_enabled" => {
                let target = if source.is_empty() { &scene } else { &source };
                if !target.is_empty() && !filter.is_empty() {
                    let fm = if mode.is_empty() {
                        "toggle"
                    } else {
                        mode.as_str()
                    };
                    extract_timeout_obs_err(
                        tokio::time::timeout(
                            timeout,
                            obs.set_source_filter_enabled_mode(target, &filter, fm),
                        )
                        .await,
                    )
                } else {
                    None
                }
            }
            "zoom_source" if !source.is_empty() => extract_timeout_obs_err(
                tokio::time::timeout(
                    timeout,
                    obs.zoom_scene_item(&scene, &source, sa.obs_zoom_factor),
                )
                .await,
            ),
            "set_transform" if !source.is_empty() => {
                if let Some(t) = sa.obs_transform.as_ref() {
                    let fields = transform_fields_from_config(t);
                    if !fields.is_empty() {
                        extract_timeout_obs_err(
                            tokio::time::timeout(
                                timeout,
                                obs.set_scene_item_transform_fields(&scene, &source, fields),
                            )
                            .await,
                        )
                    } else {
                        None
                    }
                } else {
                    None
                }
            }
            "reset_transform" if !source.is_empty() => extract_timeout_obs_err(
                tokio::time::timeout(timeout, obs.reset_scene_item_transform(&scene, &source))
                    .await,
            ),
            "set_mute" if !input.is_empty() => {
                let mute_mode = if mode.is_empty() {
                    if sa.obs_muted {
                        "mute"
                    } else {
                        "unmute"
                    }
                } else {
                    mode.as_str()
                };
                extract_timeout_obs_err(
                    tokio::time::timeout(timeout, obs.set_input_mute_mode(&input, mute_mode)).await,
                )
            }
            "set_volume" if !input.is_empty() => extract_timeout_obs_err(
                tokio::time::timeout(
                    timeout,
                    obs.set_input_volume_pct(&input, sa.obs_volume_pct, mode == "step"),
                )
                .await,
            ),
            "set_text" if !input.is_empty() => {
                let text = self.interpolate_state(&sa.text, st).await;
                extract_timeout_obs_err(
                    tokio::time::timeout(timeout, obs.set_text_source(&input, &text)).await,
                )
            }
            "media_action" if !input.is_empty() => extract_timeout_obs_err(
                tokio::time::timeout(timeout, obs.trigger_media_action(&input, &mode)).await,
            ),
            "refresh_browser" if !input.is_empty() => extract_timeout_obs_err(
                tokio::time::timeout(timeout, obs.refresh_browser_source(&input)).await,
            ),
            "set_transition" if !transition.is_empty() => extract_timeout_obs_err(
                tokio::time::timeout(
                    timeout,
                    obs.set_current_scene_transition(&transition, sa.obs_duration_ms as i64),
                )
                .await,
            ),
            "studio_mode" => extract_timeout_obs_err(
                tokio::time::timeout(timeout, obs.studio_mode_action(&mode)).await,
            ),
            "toggle_record" => {
                extract_timeout_obs_err(tokio::time::timeout(timeout, obs.toggle_record()).await)
            }
            "toggle_stream" => {
                let res = match mode.as_str() {
                    "start" => tokio::time::timeout(timeout, obs.start_stream()).await,
                    "stop" => tokio::time::timeout(timeout, obs.stop_stream()).await,
                    _ => tokio::time::timeout(timeout, obs.toggle_stream()).await,
                };
                extract_timeout_obs_err(res)
            }
            "save_replay" => extract_timeout_obs_err(
                tokio::time::timeout(timeout, obs.save_replay_buffer()).await,
            ),
            "custom_request" => {
                let req_type = self
                    .interpolate_state(&sa.obs_request_type, st)
                    .await
                    .trim()
                    .to_string();
                if !req_type.is_empty() {
                    let req_data = self.interpolate_json_aware(&sa.obs_request_data, st).await;
                    match tokio::time::timeout(timeout, obs.custom_request(&req_type, &req_data))
                        .await
                    {
                        Ok(Ok(resp)) => {
                            if !resp.is_empty() {
                                if let Ok(raw) = serde_json::to_string(&resp) {
                                    st.args.insert("obsResponse".into(), raw.clone());
                                    if sa.parse_json || !sa.prefix.trim().is_empty() {
                                        let prefix = if sa.prefix.trim().is_empty() {
                                            "obsRaw"
                                        } else {
                                            sa.prefix.trim()
                                        };
                                        st.args.insert(prefix.to_string(), raw);
                                        let val = Value::Object(resp);
                                        flatten_json_to_args(prefix, &val, &mut st.args, 0);
                                    }
                                }
                            }
                            None
                        }
                        Ok(Err(e)) => Some(e.to_string()),
                        Err(_) => Some("OBS request timed out".to_string()),
                    }
                } else {
                    None
                }
            }
            _ => None,
        };

        let mut parts = vec![op.clone()];
        if !scene.is_empty() {
            parts.push(format!("scene={scene}"));
        }
        if !source.is_empty() {
            parts.push(format!("source={source}"));
        }
        if !input.is_empty() {
            parts.push(format!("input={input}"));
        }
        if !filter.is_empty() {
            parts.push(format!("filter={filter}"));
        }
        let detail = parts.join(" • ");
        if let Some(e) = err {
            self.logf(&format!("OBS sub-action {op:?} failed: {e}"));
            st.record_step(
                "obs",
                "Control OBS",
                format!("{detail} — error: {e}"),
                StepStatus::Error,
                step_start.elapsed(),
            );
        } else {
            st.record_step(
                "obs",
                "Control OBS",
                detail,
                StepStatus::Ok,
                step_start.elapsed(),
            );
        }
    }

    async fn exec_file_io_sub_action(&self, sa: &BotSubActionDef, st: &mut ExecState) {
        let step_start = Instant::now();
        if sa.file_path.trim().is_empty() {
            st.record_step(
                "file_io",
                "File I/O",
                "Skipped: empty file path",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let raw_fp = sa.file_path.clone();
        let resolved_fp = self.interpolate_state(&raw_fp, st).await;
        let path = match resolve_bot_file_path(&raw_fp, &resolved_fp, self.bot_data_dir()) {
            Ok(p) => p,
            Err(e) => {
                st.record_step(
                    "file_io",
                    "File I/O",
                    format!("Blocked: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
                return;
            }
        };
        let op = {
            let s = sa.operation.trim().to_ascii_lowercase();
            if s.is_empty() {
                "read_random_line".to_string()
            } else {
                s
            }
        };
        let save_var = {
            let s = self
                .interpolate_state(&sa.save_var, st)
                .await
                .trim()
                .to_string();
            if s.is_empty() {
                "rawLine".to_string()
            } else {
                s
            }
        };
        let base_name = path
            .file_name()
            .map(|s| s.to_string_lossy().into_owned())
            .unwrap_or_else(|| path.display().to_string());

        match op.as_str() {
            "read_random_line" => {
                let content = match read_file_capped(&path) {
                    Ok(c) => c,
                    Err(e) => {
                        st.record_step(
                            "file_io",
                            "File I/O",
                            format!("read_random_line {:?} — error: {e}", path.display()),
                            StepStatus::Error,
                            step_start.elapsed(),
                        );
                        return;
                    }
                };
                let lines = split_clean_lines(&content, true);
                st.args.insert("lineCount".into(), lines.len().to_string());
                if lines.is_empty() {
                    st.args.insert(save_var, String::new());
                    st.args.insert("randomLine".into(), String::new());
                    st.record_step(
                        "file_io",
                        "File I/O",
                        format!("read_random_line {:?} — file empty", path.display()),
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                }
                if sa.count <= 1 {
                    let idx = rand::thread_rng().gen_range(0..lines.len());
                    let picked = lines[idx].clone();
                    st.args.insert(save_var.clone(), picked.clone());
                    st.args.insert("randomLine".into(), picked.clone());
                    st.args.insert("randomLine0".into(), picked);
                    st.record_step(
                        "file_io",
                        "File I/O",
                        format!(
                            "read_random_line {base_name:?} -> %{save_var}% ({} lines)",
                            lines.len()
                        ),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                } else {
                    let n_pick = (sa.count as usize).min(lines.len());
                    let mut indices: Vec<usize> = (0..lines.len()).collect();
                    indices.shuffle(&mut rand::thread_rng());
                    for (i, &li) in indices.iter().take(n_pick).enumerate() {
                        st.args.insert(format!("randomLine{i}"), lines[li].clone());
                    }
                    let picked = lines[indices[0]].clone();
                    st.args.insert(save_var, picked.clone());
                    st.args.insert("randomLine".into(), picked);
                    st.record_step(
                        "file_io",
                        "File I/O",
                        format!(
                            "read_random_line {base_name:?} x{n_pick} ({} lines)",
                            lines.len()
                        ),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
            }
            "read_line" => {
                let content = match read_file_capped(&path) {
                    Ok(c) => c,
                    Err(e) => {
                        st.record_step(
                            "file_io",
                            "File I/O",
                            format!("read_line {:?} — error: {e}", path.display()),
                            StepStatus::Error,
                            step_start.elapsed(),
                        );
                        return;
                    }
                };
                let lines = split_clean_lines(&content, false);
                let idx_str = self
                    .interpolate_state(&sa.value, st)
                    .await
                    .trim()
                    .to_string();
                match idx_str.parse::<isize>() {
                    Ok(idx) if idx >= 0 && (idx as usize) < lines.len() => {
                        st.args
                            .insert(save_var.clone(), lines[idx as usize].clone());
                        st.record_step(
                            "file_io",
                            "File I/O",
                            format!("read_line {base_name:?}[{idx}] -> %{save_var}%"),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        );
                    }
                    _ => {
                        st.args.insert(save_var, String::new());
                        st.record_step(
                            "file_io",
                            "File I/O",
                            format!(
                                "read_line {base_name:?} index {idx_str:?} out of range (0..{})",
                                lines.len() as isize - 1
                            ),
                            StepStatus::Warning,
                            step_start.elapsed(),
                        );
                    }
                }
            }
            "read_lines" | "read_text" => {
                let content = match read_file_capped(&path) {
                    Ok(c) => c,
                    Err(e) => {
                        st.record_step(
                            "file_io",
                            "File I/O",
                            format!("{op} {:?} — error: {e}", path.display()),
                            StepStatus::Error,
                            step_start.elapsed(),
                        );
                        return;
                    }
                };
                let trimmed = content.trim_end_matches(['\r', '\n']);
                st.args.insert(save_var.clone(), trimmed.to_string());
                let lines = split_clean_lines(trimmed, false);
                st.args
                    .insert(format!("{save_var}Count"), lines.len().to_string());
                for (i, ln) in lines.iter().take(200).enumerate() {
                    st.args.insert(format!("line{i}"), ln.clone());
                }
                st.record_step(
                    "file_io",
                    "File I/O",
                    format!(
                        "{op} {base_name:?} -> %{save_var}% ({} bytes)",
                        trimmed.len()
                    ),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "write_line" | "write_text" => {
                let text = self.interpolate_state(&sa.text, st).await;
                if let Some(parent) = path.parent() {
                    if !parent.as_os_str().is_empty() {
                        if let Err(e) = std::fs::create_dir_all(parent) {
                            st.record_step(
                                "file_io",
                                "File I/O",
                                format!("{op} mkdir {:?} — error: {e}", path.display()),
                                StepStatus::Error,
                                step_start.elapsed(),
                            );
                            return;
                        }
                    }
                }
                if let Err(e) = std::fs::write(&path, text.as_bytes()) {
                    st.record_step(
                        "file_io",
                        "File I/O",
                        format!("{op} {:?} — error: {e}", path.display()),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                    return;
                }
                st.record_step(
                    "file_io",
                    "File I/O",
                    format!("{op} {base_name:?} ({} bytes)", text.len()),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "append_line" => {
                let mut text = self.interpolate_state(&sa.text, st).await;
                if !text.ends_with('\n') {
                    text.push('\n');
                }
                if let Some(parent) = path.parent() {
                    if !parent.as_os_str().is_empty() {
                        if let Err(e) = std::fs::create_dir_all(parent) {
                            st.record_step(
                                "file_io",
                                "File I/O",
                                format!("append_line mkdir {:?} — error: {e}", path.display()),
                                StepStatus::Error,
                                step_start.elapsed(),
                            );
                            return;
                        }
                    }
                }
                use std::io::Write;
                let res = std::fs::OpenOptions::new()
                    .create(true)
                    .append(true)
                    .open(&path)
                    .and_then(|mut f| f.write_all(text.as_bytes()));
                if let Err(e) = res {
                    st.record_step(
                        "file_io",
                        "File I/O",
                        format!("append_line {:?} — error: {e}", path.display()),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                    return;
                }
                st.record_step(
                    "file_io",
                    "File I/O",
                    format!("append_line {base_name:?} ({} bytes)", text.len()),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "file_exists" => {
                let target_var = if sa.save_var.trim().is_empty() {
                    "fileExists".to_string()
                } else {
                    save_var
                };
                let exists = std::fs::metadata(&path).is_ok_and(|m| !m.is_dir());
                let val = if exists { "True" } else { "False" };
                st.args.insert(target_var.clone(), val.to_string());
                st.record_step(
                    "file_io",
                    "File I/O",
                    format!("file_exists {base_name:?} -> %{target_var}% = {val}"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "folder_exists" => {
                let target_var = if sa.save_var.trim().is_empty() {
                    "folderExists".to_string()
                } else {
                    save_var
                };
                let exists = std::fs::metadata(&path).is_ok_and(|m| m.is_dir());
                let val = if exists { "True" } else { "False" };
                st.args.insert(target_var.clone(), val.to_string());
                st.record_step(
                    "file_io",
                    "File I/O",
                    format!("folder_exists {base_name:?} -> %{target_var}% = {val}"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            _ => {
                st.record_step(
                    "file_io",
                    "File I/O",
                    format!("Unsupported file operation {op:?}"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
            }
        }
    }

    async fn exec_bot_control_sub_action(&self, sa: &BotSubActionDef, st: &mut ExecState) {
        let step_start = Instant::now();
        let op = sa.operation.trim().to_ascii_lowercase();
        let target = self
            .interpolate_state(&sa.target, st)
            .await
            .trim()
            .to_string();
        let mode = sa.mode.trim().to_ascii_lowercase();

        match op.as_str() {
            "add_user_to_group" | "remove_user_from_group" | "clear_group" => {
                if target.is_empty() {
                    st.record_step(
                        "bot_control",
                        "Bot Control",
                        format!("{op} skipped: empty group"),
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                }
                if op == "clear_group" {
                    match self.store().clear_group(&target) {
                        Ok(()) => st.record_step(
                            "bot_control",
                            "Bot Control",
                            format!("Cleared user group {target:?}"),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        ),
                        Err(e) => st.record_step(
                            "bot_control",
                            "Bot Control",
                            format!("clear_group {target:?} — error: {e}"),
                            StepStatus::Error,
                            step_start.elapsed(),
                        ),
                    }
                    return;
                }
                let mut plat = self
                    .interpolate_state(&sa.platform, st)
                    .await
                    .trim()
                    .to_ascii_lowercase();
                if plat.is_empty() {
                    plat = st.platform.trim().to_ascii_lowercase();
                }
                let mut uname = self.interpolate_state(&sa.key, st).await.trim().to_string();
                let cur_user = st.args.get("user").map(|s| s.trim()).unwrap_or("");
                if uname.is_empty() {
                    uname = cur_user.to_string();
                }
                let mut uid = st.user_id.trim().to_string();
                if uid.is_empty() {
                    uid = st
                        .args
                        .get("userId")
                        .map(|s| s.trim().to_string())
                        .unwrap_or_default();
                }
                if !uname.is_empty()
                    && !cur_user.is_empty()
                    && !uname.eq_ignore_ascii_case(cur_user)
                {
                    uid.clear();
                }
                if uid.is_empty() {
                    uid = uname.clone();
                }
                if op == "add_user_to_group" {
                    match self.store().add_user_to_group(&target, &plat, &uid, &uname) {
                        Ok(()) => st.record_step(
                            "bot_control",
                            "Bot Control",
                            format!("Added {uname:?} ({plat}) to group {target:?}"),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        ),
                        Err(e) => st.record_step(
                            "bot_control",
                            "Bot Control",
                            format!("add_user_to_group {target:?} — error: {e}"),
                            StepStatus::Error,
                            step_start.elapsed(),
                        ),
                    }
                    return;
                }
                let res = if !uname.is_empty()
                    && ((!sa.key.is_empty() && !uname.eq_ignore_ascii_case(cur_user))
                        || uid.is_empty())
                {
                    self.store()
                        .remove_user_from_group_by_name(&target, &plat, &uname)
                } else {
                    self.store().remove_user_from_group(&target, &plat, &uid)
                };
                match res {
                    Ok(()) => st.record_step(
                        "bot_control",
                        "Bot Control",
                        format!("Removed {uname:?} ({plat}) from group {target:?}"),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    ),
                    Err(e) => st.record_step(
                        "bot_control",
                        "Bot Control",
                        format!("remove_user_from_group {target:?} — error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    ),
                }
            }
            "user_in_group" => {
                if target.is_empty() {
                    st.args.insert("inGroup".into(), "False".into());
                    st.record_step(
                        "bot_control",
                        "Bot Control",
                        "user_in_group skipped: empty group",
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                }
                let mut plat = self
                    .interpolate_state(&sa.platform, st)
                    .await
                    .trim()
                    .to_ascii_lowercase();
                if plat.is_empty() {
                    plat = st.platform.trim().to_ascii_lowercase();
                }
                if plat.is_empty() {
                    plat = "twitch".to_string();
                }
                let cur_user = st
                    .args
                    .get("user")
                    .map(|s| s.trim().to_string())
                    .unwrap_or_default();
                let mut uname = self.interpolate_state(&sa.key, st).await.trim().to_string();
                if uname.is_empty() {
                    uname = cur_user.clone();
                }
                let mut uid = st.user_id.trim().to_string();
                if uid.is_empty() {
                    uid = st
                        .args
                        .get("userId")
                        .map(|s| s.trim().to_string())
                        .unwrap_or_default();
                }
                if !uname.is_empty() && !uname.eq_ignore_ascii_case(&cur_user) {
                    uid.clear();
                }
                let mut in_grp = false;
                if !uid.is_empty() {
                    in_grp = self.store().is_user_in_group(&target, &plat, &uid);
                }
                if !in_grp && !uname.is_empty() {
                    in_grp = self
                        .store()
                        .is_user_in_group_by_name(&target, &plat, &uname);
                }
                let val = if in_grp { "True" } else { "False" };
                st.args.insert("inGroup".into(), val.to_string());
                st.record_step(
                    "bot_control",
                    "Bot Control",
                    format!("user_in_group {uname:?} in {target:?} -> {val}"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "get_commands" => {
                let cfg = self.current_bot_config();
                let mut triggers = Vec::new();
                let mut infos = Vec::new();
                for cmd in &cfg.commands {
                    if !target.is_empty() && !cmd.group.trim().eq_ignore_ascii_case(&target) {
                        continue;
                    }
                    if !cmd.trigger.trim().is_empty() {
                        triggers.push(cmd.trigger.trim().to_string());
                    }
                    infos.push(serde_json::json!({
                        "id": cmd.id,
                        "name": cmd.name,
                        "group": cmd.group,
                        "trigger": cmd.trigger,
                        "enabled": cmd.enabled,
                    }));
                }
                let save_var = {
                    let s = self
                        .interpolate_state(&sa.save_var, st)
                        .await
                        .trim()
                        .to_string();
                    if s.is_empty() {
                        "commands".to_string()
                    } else {
                        s
                    }
                };
                st.args.insert(save_var.clone(), triggers.join(", "));
                st.args
                    .insert("commandCount".into(), infos.len().to_string());
                if let Ok(raw) = serde_json::to_string(&infos) {
                    st.args.insert(format!("{save_var}Json"), raw);
                }
                st.record_step(
                    "bot_control",
                    "Bot Control",
                    format!("get_commands ({} matched) -> %{save_var}%", infos.len()),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "pause_queue" => {
                let ok = self.pause_queue(&target);
                st.record_step(
                    "bot_control",
                    "Bot Control",
                    format!("pause_queue {target:?} (ok={ok})"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "resume_queue" => {
                let clear_q = mode == "clear";
                let ok = self.resume_queue(&target, clear_q);
                st.record_step(
                    "bot_control",
                    "Bot Control",
                    format!("resume_queue {target:?} clear={clear_q} (ok={ok})"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "pause_all_queues" => {
                self.pause_all_queues();
                st.record_step(
                    "bot_control",
                    "Bot Control",
                    "Paused all queues",
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "resume_all_queues" => {
                let clear_q = mode == "clear";
                self.resume_all_queues(clear_q);
                st.record_step(
                    "bot_control",
                    "Bot Control",
                    format!("Resumed all queues (clear={clear_q})"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            "set_action_enabled"
            | "set_command_enabled"
            | "set_timer_enabled"
            | "set_action_group_enabled" => {
                if !self.has_bot_control() {
                    st.record_step(
                        "bot_control",
                        "Bot Control",
                        "Warning: bot control bridge unavailable",
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                }
                let eff_mode = if mode.is_empty() {
                    "toggle".to_string()
                } else {
                    mode
                };
                match self.call_bot_control(BotControlRequest {
                    operation: op.clone(),
                    target: target.clone(),
                    mode: eff_mode.clone(),
                }) {
                    Ok(ok) => st.record_step(
                        "bot_control",
                        "Bot Control",
                        format!("{op} {target:?} mode={eff_mode} (matched={ok})"),
                        if ok {
                            StepStatus::Ok
                        } else {
                            StepStatus::Warning
                        },
                        step_start.elapsed(),
                    ),
                    Err(e) => st.record_step(
                        "bot_control",
                        "Bot Control",
                        format!("{op} {target:?} ({eff_mode}) — error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    ),
                }
            }
            _ => {
                st.record_step(
                    "bot_control",
                    "Bot Control",
                    format!("Unsupported bot_control operation {op:?}"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
            }
        }
    }

    async fn exec_random_group_sub_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
    ) {
        let step_start = Instant::now();
        let mut enabled = Vec::new();
        let mut total_weight = 0.0f64;
        for child in &sa.sub_actions {
            if !child.enabled {
                continue;
            }
            let w = if child.weight <= 0.0 {
                1.0
            } else {
                child.weight
            };
            enabled.push(child);
            total_weight += w;
        }
        if enabled.is_empty() {
            st.record_step(
                "random_group",
                "Random Group",
                "Skipped: no enabled steps in group",
                StepStatus::Skipped,
                step_start.elapsed(),
            );
            return;
        }
        let mut chosen_idx = enabled.len() - 1;
        let r = rand::thread_rng().gen::<f64>() * total_weight;
        let mut acc = 0.0f64;
        for (i, child) in enabled.iter().enumerate() {
            let w = if child.weight <= 0.0 {
                1.0
            } else {
                child.weight
            };
            acc += w;
            if r < acc {
                chosen_idx = i;
                break;
            }
        }
        st.record_step(
            "random_group",
            "Random Group",
            format!("Picked 1 of {} (choice #{})", enabled.len(), chosen_idx + 1),
            StepStatus::Ok,
            step_start.elapsed(),
        );
        if st.trace_enabled() {
            st.trace_depth += 1;
        }
        self.execute_sub_action(cfg, enabled[chosen_idx], st).await;
        if st.trace_enabled() {
            st.trace_depth = st.trace_depth.saturating_sub(1);
        }
    }

    async fn exec_inline_block_steps(
        &self,
        cfg: &BotAutomationConfig,
        steps: &[BotSubActionDef],
        st: &mut ExecState,
    ) {
        for child in steps {
            if st.is_canceled() || st.broken || st.loop_break || st.loop_continue {
                return;
            }
            if !child.enabled {
                if st.trace_enabled() {
                    st.record_step(
                        &child.kind,
                        child.kind.clone(),
                        "Step is disabled",
                        StepStatus::Skipped,
                        Duration::ZERO,
                    );
                }
                continue;
            }
            self.execute_sub_action(cfg, child, st).await;
        }
    }

    async fn exec_for_each_sub_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let inline = sa.is_inline_loop();
        let target_action = if !inline {
            let target_id = sa.target_action_id.trim();
            if target_id.is_empty() || st.depth >= MAX_ACTION_DEPTH {
                st.record_step(
                    "foreach",
                    "For Each",
                    "Skipped: missing target action or max depth reached",
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
            let Some(found) = find_bot_action_by_id_or_name(cfg, target_id) else {
                st.record_step(
                    "foreach",
                    "For Each",
                    format!("Skipped: target action {target_id:?} unavailable or disabled"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            };
            if !found.enabled {
                st.record_step(
                    "foreach",
                    "For Each",
                    format!("Skipped: target action {target_id:?} unavailable or disabled"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
            Some(found)
        } else {
            None
        };

        let raw_list = self.interpolate_state(&sa.list_source, st).await;
        let mut items = parse_bot_list(&raw_list);
        if items.is_empty() {
            st.record_step(
                "foreach",
                "For Each",
                format!("List {:?} is empty (0 iterations)", sa.list_source.trim()),
                StepStatus::Ok,
                step_start.elapsed(),
            );
            return;
        }
        let capped = items.len() > MAX_FOR_EACH_ITERATIONS;
        if capped {
            self.logf(&format!(
                "For Each capped at {MAX_FOR_EACH_ITERATIONS} items (list had {} items)",
                items.len()
            ));
            items.truncate(MAX_FOR_EACH_ITERATIONS);
        }
        let item_key = {
            let k = sa.item_var.trim();
            if k.is_empty() {
                "item"
            } else {
                k
            }
        };
        if is_reserved_bot_loop_arg_name(item_key) {
            let msg = format!(
                "Skipped: item argument {item_key:?} collides with reserved loop counter (loopIndex, loopIteration, loopCount)"
            );
            self.logf(&format!("For Each skipped: {msg}"));
            st.record_step(
                "foreach",
                "For Each",
                msg,
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let mut loop_detail = if inline {
            format!(
                "{} item(s) (%{item_key}%, {} step(s))",
                items.len(),
                sa.sub_actions.len()
            )
        } else {
            let ta = target_action.unwrap();
            format!(
                "{} item(s) -> {} (%{item_key}%)",
                items.len(),
                trace_action_label(&ta.name, &ta.id)
            )
        };
        if capped {
            loop_detail.push_str(&format!(" [capped at {MAX_FOR_EACH_ITERATIONS}]"));
        }
        st.record_step(
            "foreach",
            "For Each",
            loop_detail,
            StepStatus::Ok,
            step_start.elapsed(),
        );

        let total_str = items.len().to_string();
        if inline {
            let saved = save_loop_args(
                &st.args,
                &[item_key, "loopIndex", "loopIteration", "loopCount"],
            );
            st.loop_depth += 1;
            for (i, elem) in items.iter().enumerate() {
                if st.is_canceled() || st.broken {
                    break;
                }
                st.args.insert(item_key.to_string(), elem.clone());
                st.args.insert("loopIndex".into(), i.to_string());
                st.args.insert("loopIteration".into(), (i + 1).to_string());
                st.args.insert("loopCount".into(), total_str.clone());
                if st.trace_enabled() {
                    st.trace_depth += 1;
                    st.record_step(
                        "foreach",
                        format!("Iteration {}/{}", i + 1, items.len()),
                        format!("%{item_key}% = {:?}", truncate_trace_detail(elem, 120)),
                        StepStatus::Ok,
                        Duration::ZERO,
                    );
                }
                self.exec_inline_block_steps(cfg, &sa.sub_actions, st).await;
                if st.trace_enabled() {
                    st.trace_depth = st.trace_depth.saturating_sub(1);
                }
                if st.broken {
                    break;
                }
                if st.loop_break {
                    st.loop_break = false;
                    break;
                }
                if st.loop_continue {
                    st.loop_continue = false;
                }
                if sa.delay_ms > 0
                    && i + 1 < items.len()
                    && !wait_cancelable_delay(st.cancel_rx.clone(), sa.delay_ms).await
                {
                    break;
                }
            }
            st.loop_depth = st.loop_depth.saturating_sub(1);
            restore_loop_args(&mut st.args, saved);
            return;
        }

        let ta = target_action.unwrap();
        for (i, elem) in items.iter().enumerate() {
            if st.is_canceled() || st.broken || st.loop_break || st.loop_continue {
                return;
            }
            let mut child_args = st.args.clone();
            child_args.insert(item_key.to_string(), elem.clone());
            child_args.insert("loopIndex".into(), i.to_string());
            child_args.insert("loopIteration".into(), (i + 1).to_string());
            child_args.insert("loopCount".into(), total_str.clone());
            if st.trace_enabled() {
                st.trace_depth += 1;
                st.record_step(
                    "foreach",
                    format!("Iteration {}/{}", i + 1, items.len()),
                    format!("%{item_key}% = {:?}", truncate_trace_detail(elem, 120)),
                    StepStatus::Ok,
                    Duration::ZERO,
                );
            }
            let mut child_state = ExecState {
                cancel_rx: st.cancel_rx.clone(),
                args: child_args,
                action_vars: None,
                action_var_kinds: HashMap::new(),
                action_var_sensitive: HashMap::new(),
                channel_info_cache: st.channel_info_cache.clone(),
                platform: st.platform.clone(),
                user_id: st.user_id.clone(),
                channel: st.channel.clone(),
                reply_id: st.reply_id.clone(),
                depth: st.depth + 1,
                broken: false,
                loop_break: false,
                loop_continue: false,
                loop_depth: 0,
                is_test: st.is_test,
                trace: st.trace.take(),
                trace_depth: st.trace_depth + 1,
                current_action_name: String::new(),
            };
            self.execute_action(cfg, ta, &mut child_state).await;
            st.trace = child_state.trace;
            st.channel_info_cache = child_state.channel_info_cache;
            if st.trace_enabled() {
                st.trace_depth = st.trace_depth.saturating_sub(1);
            }
            if child_state.broken && sa.stop_on_break {
                break;
            }
            if sa.delay_ms > 0
                && i + 1 < items.len()
                && !wait_cancelable_delay(st.cancel_rx.clone(), sa.delay_ms).await
            {
                return;
            }
        }
    }

    async fn exec_repeat_sub_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let inline = sa.is_inline_loop();
        let target_action = if !inline {
            let target_id = sa.target_action_id.trim();
            if target_id.is_empty() || st.depth >= MAX_ACTION_DEPTH {
                st.record_step(
                    "repeat",
                    "Repeat",
                    "Skipped: missing target action or max depth reached",
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
            let Some(found) = find_bot_action_by_id_or_name(cfg, target_id) else {
                st.record_step(
                    "repeat",
                    "Repeat",
                    format!("Skipped: target action {target_id:?} unavailable or disabled"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            };
            if !found.enabled {
                st.record_step(
                    "repeat",
                    "Repeat",
                    format!("Skipped: target action {target_id:?} unavailable or disabled"),
                    StepStatus::Warning,
                    step_start.elapsed(),
                );
                return;
            }
            Some(found)
        } else {
            None
        };

        let raw_count = self
            .interpolate_state(&sa.repeat_count, st)
            .await
            .trim()
            .to_string();
        let Some(mut count) = parse_repeat_count(&raw_count) else {
            st.record_step(
                "repeat",
                "Repeat",
                format!("Skipped: invalid repeat count {raw_count:?}"),
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        };
        if count == 0 {
            st.record_step(
                "repeat",
                "Repeat",
                format!("Count {count} (0 iterations)"),
                StepStatus::Ok,
                step_start.elapsed(),
            );
            return;
        }
        let capped = count > MAX_REPEAT_ITERATIONS;
        if capped {
            self.logf(&format!(
                "Repeat capped at {MAX_REPEAT_ITERATIONS} runs (requested {count})"
            ));
            count = MAX_REPEAT_ITERATIONS;
        }
        let mut loop_detail = if inline {
            format!("{count} time(s) ({} step(s))", sa.sub_actions.len())
        } else {
            let ta = target_action.unwrap();
            format!(
                "{count} time(s) -> {}",
                trace_action_label(&ta.name, &ta.id)
            )
        };
        if capped {
            loop_detail.push_str(&format!(" [capped at {MAX_REPEAT_ITERATIONS}]"));
        }
        st.record_step(
            "repeat",
            "Repeat",
            loop_detail,
            StepStatus::Ok,
            step_start.elapsed(),
        );

        let total_str = count.to_string();
        if inline {
            let saved = save_loop_args(&st.args, &["loopIndex", "loopIteration", "loopCount"]);
            st.loop_depth += 1;
            for i in 0..count {
                if st.is_canceled() || st.broken {
                    break;
                }
                st.args.insert("loopIndex".into(), i.to_string());
                st.args.insert("loopIteration".into(), (i + 1).to_string());
                st.args.insert("loopCount".into(), total_str.clone());
                if st.trace_enabled() {
                    st.trace_depth += 1;
                    st.record_step(
                        "repeat",
                        format!("Iteration {}/{count}", i + 1),
                        format!("Run {} of {count}", i + 1),
                        StepStatus::Ok,
                        Duration::ZERO,
                    );
                }
                self.exec_inline_block_steps(cfg, &sa.sub_actions, st).await;
                if st.trace_enabled() {
                    st.trace_depth = st.trace_depth.saturating_sub(1);
                }
                if st.broken {
                    break;
                }
                if st.loop_break {
                    st.loop_break = false;
                    break;
                }
                if st.loop_continue {
                    st.loop_continue = false;
                }
                if sa.delay_ms > 0
                    && i + 1 < count
                    && !wait_cancelable_delay(st.cancel_rx.clone(), sa.delay_ms).await
                {
                    break;
                }
            }
            st.loop_depth = st.loop_depth.saturating_sub(1);
            restore_loop_args(&mut st.args, saved);
            return;
        }

        let ta = target_action.unwrap();
        for i in 0..count {
            if st.is_canceled() || st.broken || st.loop_break || st.loop_continue {
                return;
            }
            let mut child_args = st.args.clone();
            child_args.insert("loopIndex".into(), i.to_string());
            child_args.insert("loopIteration".into(), (i + 1).to_string());
            child_args.insert("loopCount".into(), total_str.clone());
            if st.trace_enabled() {
                st.trace_depth += 1;
                st.record_step(
                    "repeat",
                    format!("Iteration {}/{count}", i + 1),
                    format!("Run {} of {count}", i + 1),
                    StepStatus::Ok,
                    Duration::ZERO,
                );
            }
            let mut child_state = ExecState {
                cancel_rx: st.cancel_rx.clone(),
                args: child_args,
                action_vars: None,
                action_var_kinds: HashMap::new(),
                action_var_sensitive: HashMap::new(),
                channel_info_cache: st.channel_info_cache.clone(),
                platform: st.platform.clone(),
                user_id: st.user_id.clone(),
                channel: st.channel.clone(),
                reply_id: st.reply_id.clone(),
                depth: st.depth + 1,
                broken: false,
                loop_break: false,
                loop_continue: false,
                loop_depth: 0,
                is_test: st.is_test,
                trace: st.trace.take(),
                trace_depth: st.trace_depth + 1,
                current_action_name: String::new(),
            };
            self.execute_action(cfg, ta, &mut child_state).await;
            st.trace = child_state.trace;
            st.channel_info_cache = child_state.channel_info_cache;
            if st.trace_enabled() {
                st.trace_depth = st.trace_depth.saturating_sub(1);
            }
            if child_state.broken && sa.stop_on_break {
                break;
            }
            if sa.delay_ms > 0
                && i + 1 < count
                && !wait_cancelable_delay(st.cancel_rx.clone(), sa.delay_ms).await
            {
                return;
            }
        }
    }

    async fn exec_while_sub_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
        step_start: Instant,
    ) {
        let saved = save_loop_args(&st.args, &["loopIndex", "loopIteration"]);
        st.loop_depth += 1;
        let mut iterations = 0usize;
        let mut capped = false;
        while iterations < MAX_WHILE_ITERATIONS {
            if st.is_canceled() || st.broken {
                break;
            }
            st.args.insert("loopIndex".into(), iterations.to_string());
            st.args
                .insert("loopIteration".into(), (iterations + 1).to_string());
            let lhs_interp = self.interpolate_state(&sa.lhs, st).await;
            let lhs = normalize_empty_condition_lhs(&sa.lhs, &lhs_interp, &sa.operator);
            let rhs = self.interpolate_state(&sa.rhs, st).await;
            if !eval_condition_with_captures(
                &lhs,
                &sa.operator,
                &rhs,
                sa.is_case_insensitive(),
                Some(&mut st.args),
            ) {
                break;
            }
            iterations += 1;
            if st.trace_enabled() {
                st.trace_depth += 1;
            }
            self.exec_inline_block_steps(cfg, &sa.sub_actions, st).await;
            if st.trace_enabled() {
                st.trace_depth = st.trace_depth.saturating_sub(1);
            }
            if st.broken {
                break;
            }
            if st.loop_break {
                st.loop_break = false;
                break;
            }
            if st.loop_continue {
                st.loop_continue = false;
            }
            if sa.delay_ms > 0 && !wait_cancelable_delay(st.cancel_rx.clone(), sa.delay_ms).await {
                break;
            }
            if iterations == MAX_WHILE_ITERATIONS {
                capped = true;
            }
        }
        st.loop_depth = st.loop_depth.saturating_sub(1);
        restore_loop_args(&mut st.args, saved);
        if capped {
            self.logf(&format!(
                "While loop capped at {MAX_WHILE_ITERATIONS} iterations"
            ));
            st.record_step(
                "while",
                "While Loop",
                format!("Ran {iterations} iterations [capped at {MAX_WHILE_ITERATIONS}]"),
                StepStatus::Warning,
                step_start.elapsed(),
            );
        } else {
            st.record_step(
                "while",
                "While Loop",
                format!("Completed {iterations} iteration(s)"),
                StepStatus::Ok,
                step_start.elapsed(),
            );
        }
    }

    async fn exec_quote_sub_action(&self, sa: &BotSubActionDef, st: &mut ExecState) {
        let step_start = Instant::now();
        let op = {
            let s = sa.operation.trim().to_ascii_lowercase();
            if s.is_empty() {
                "get".to_string()
            } else {
                s
            }
        };
        match op.as_str() {
            "add" => {
                let mut text = self
                    .interpolate_state(&sa.text, st)
                    .await
                    .trim()
                    .to_string();
                if text.is_empty() && !sa.key.trim().is_empty() {
                    if let Some(canon) = resolve_action_var_key(&st.args, sa.key.trim()) {
                        text = st
                            .args
                            .get(&canon)
                            .map(|s| s.trim().to_string())
                            .unwrap_or_default();
                    }
                }
                if text.is_empty() {
                    st.record_step(
                        "quote",
                        "Add Quote",
                        "Skipped: quote text is empty",
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                }
                let plat = {
                    let p = st.platform.trim().to_ascii_lowercase();
                    if p.is_empty() {
                        "twitch".to_string()
                    } else {
                        p
                    }
                };
                let user = st
                    .args
                    .get("displayName")
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .or_else(|| st.args.get("user").map(|s| s.trim()))
                    .unwrap_or("")
                    .to_string();
                let game = st
                    .args
                    .get("category")
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .or_else(|| st.args.get("game").map(|s| s.trim()))
                    .unwrap_or("")
                    .to_string();
                match self
                    .store()
                    .add_quote(&plat, &st.user_id, &user, &game, &text)
                {
                    Ok(id) => {
                        st.args.insert("quoteId".into(), id.to_string());
                        st.args.insert("quote".into(), text.clone());
                        st.args
                            .insert("quoteCount".into(), self.store().quote_count().to_string());
                        st.record_step(
                            "quote",
                            "Add Quote",
                            format!("Added quote #{id}: {:?}", truncate_trace_detail(&text, 120)),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        );
                    }
                    Err(e) => st.record_step(
                        "quote",
                        "Add Quote",
                        format!("Error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    ),
                }
            }
            "delete" => {
                let id_str = self
                    .interpolate_state(&sa.value, st)
                    .await
                    .trim()
                    .to_string();
                let Ok(id) = id_str.parse::<i32>() else {
                    st.args.insert("quoteDeleted".into(), "False".into());
                    st.record_step(
                        "quote",
                        "Delete Quote",
                        format!("Skipped: invalid quote ID {id_str:?}"),
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                };
                if id <= 0 {
                    st.args.insert("quoteDeleted".into(), "False".into());
                    st.record_step(
                        "quote",
                        "Delete Quote",
                        format!("Skipped: invalid quote ID {id_str:?}"),
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                }
                match self.store().delete_quote(id) {
                    Ok(deleted) => {
                        let d_str = if deleted { "True" } else { "False" };
                        st.args.insert("quoteDeleted".into(), d_str.to_string());
                        st.args
                            .insert("quoteCount".into(), self.store().quote_count().to_string());
                        st.record_step(
                            "quote",
                            "Delete Quote",
                            format!("Quote #{id} deleted={d_str}"),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        );
                    }
                    Err(e) => {
                        st.args.insert("quoteDeleted".into(), "False".into());
                        st.record_step(
                            "quote",
                            "Delete Quote",
                            format!("Error: {e}"),
                            StepStatus::Error,
                            step_start.elapsed(),
                        );
                    }
                }
            }
            _ => {
                let entry = if sa.mode.trim().eq_ignore_ascii_case("by_id") {
                    let id_str = self
                        .interpolate_state(&sa.value, st)
                        .await
                        .trim()
                        .to_string();
                    id_str
                        .parse::<i32>()
                        .ok()
                        .filter(|&id| id > 0)
                        .and_then(|id| self.store().get_quote(id))
                } else {
                    self.store().get_random_quote()
                };
                st.args
                    .insert("quoteCount".into(), self.store().quote_count().to_string());
                let Some(entry) = entry else {
                    st.args.insert("quoteFound".into(), "False".into());
                    st.args.insert("quote".into(), String::new());
                    st.args.insert("quoteId".into(), "0".into());
                    st.record_step(
                        "quote",
                        "Get Quote",
                        "No quote found",
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                    return;
                };
                let ts_str = Utc
                    .timestamp_opt(entry.timestamp, 0)
                    .single()
                    .map(|dt| {
                        dt.with_timezone(&Local)
                            .format("%Y-%m-%d %H:%M:%S")
                            .to_string()
                    })
                    .unwrap_or_default();
                st.args.insert("quoteFound".into(), "True".into());
                st.args.insert("quoteId".into(), entry.id.to_string());
                st.args.insert("quote".into(), entry.quote.clone());
                st.args.insert("quoteUser".into(), entry.user_name.clone());
                st.args.insert("quoteUserId".into(), entry.user_id.clone());
                st.args.insert("quoteGame".into(), entry.game_name.clone());
                st.args.insert("quoteTimestamp".into(), ts_str.clone());
                if !st.is_test && st.depth < 2 {
                    let mut trig_args = HashMap::new();
                    trig_args.insert("quoteId".into(), entry.id.to_string());
                    trig_args.insert("quote".into(), entry.quote.clone());
                    trig_args.insert("quoteUser".into(), entry.user_name);
                    trig_args.insert("quoteUserId".into(), entry.user_id);
                    trig_args.insert("quoteGame".into(), entry.game_name);
                    trig_args.insert("quoteTimestamp".into(), ts_str);
                    trig_args.insert("platform".into(), entry.platform);
                    self.on_plugin_trigger("quote_show", trig_args);
                }
                st.record_step(
                    "quote",
                    "Get Quote",
                    format!(
                        "Quote #{}: {:?}",
                        entry.id,
                        truncate_trace_detail(&entry.quote, 120)
                    ),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
        }
    }

    async fn exec_input_dialog_sub_action(&self, sa: &BotSubActionDef, st: &mut ExecState) {
        let step_start = Instant::now();
        let mut title = self
            .interpolate_state(&sa.title, st)
            .await
            .trim()
            .to_string();
        if title.is_empty() {
            title = "Input Required".to_string();
        }
        let prompt = self
            .interpolate_state(&sa.text, st)
            .await
            .trim()
            .to_string();
        let def_val = self.interpolate_state(&sa.default_value, st).await;
        let save_var = {
            let s = self
                .interpolate_state(&sa.save_var, st)
                .await
                .trim()
                .to_string();
            if s.is_empty() {
                "userInput".to_string()
            } else {
                s
            }
        };
        if self.has_prompt_input() && !st.is_test {
            match self.call_prompt_input(&title, &prompt, &def_val).await {
                Some(val) => {
                    st.args.insert(save_var.clone(), val.clone());
                    st.args.insert("inputCanceled".into(), "False".into());
                    st.record_step(
                        "input_dialog",
                        "Input Dialog",
                        format!(
                            "{title} -> %{save_var}% = {:?}",
                            truncate_trace_detail(&val, 120)
                        ),
                        StepStatus::Ok,
                        step_start.elapsed(),
                    );
                }
                None => {
                    st.args.insert(save_var, def_val.clone());
                    st.args.insert("inputCanceled".into(), "True".into());
                    st.record_step(
                        "input_dialog",
                        "Input Dialog",
                        format!(
                            "{title} canceled (used default {:?})",
                            truncate_trace_detail(&def_val, 80)
                        ),
                        StepStatus::Warning,
                        step_start.elapsed(),
                    );
                }
            }
        } else {
            st.args.insert(save_var.clone(), def_val.clone());
            st.args.insert("inputCanceled".into(), "False".into());
            st.record_step(
                "input_dialog",
                "Input Dialog",
                format!(
                    "{title} -> %{save_var}% = {:?} (headless default)",
                    truncate_trace_detail(&def_val, 120)
                ),
                StepStatus::Ok,
                step_start.elapsed(),
            );
        }
    }

    async fn exec_run_program_sub_action(
        &self,
        cfg: &BotAutomationConfig,
        sa: &BotSubActionDef,
        st: &mut ExecState,
    ) {
        let step_start = Instant::now();
        if !cfg.allow_run_program || !sa.approved {
            let msg = "Blocked: Run Program requires BotAutomationConfig.AllowRunProgram opt-in and per-step approval";
            self.logf(&format!("[Bot] {msg} (target={:?})", sa.file_path));
            st.record_step(
                "run_program",
                "Run Program",
                msg,
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let prog = sa.file_path.trim();
        if prog.is_empty() {
            st.record_step(
                "run_program",
                "Run Program",
                "Skipped: program path is empty",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        if BOT_VAR_PLACEHOLDER_RE.is_match(prog) {
            st.record_step(
                "run_program",
                "Run Program",
                "Blocked: Run Program executable path cannot contain variable placeholders",
                StepStatus::Warning,
                step_start.elapsed(),
            );
            return;
        }
        let raw_tokens = split_shell_args(&sa.program_args);
        let mut args = Vec::with_capacity(raw_tokens.len());
        for tok in raw_tokens {
            args.push(self.interpolate_state(&tok, st).await);
        }
        let work_dir = sa.working_dir.trim();
        let base_name = Path::new(prog)
            .file_name()
            .map(|s| s.to_string_lossy().into_owned())
            .unwrap_or_else(|| prog.to_string());

        let mut cmd = tokio::process::Command::new(prog);
        cmd.args(&args);
        if !work_dir.is_empty() {
            cmd.current_dir(work_dir);
        }

        if sa.wait_for_exit {
            cmd.stdout(std::process::Stdio::piped())
                .stderr(std::process::Stdio::piped());
            let mut child = match cmd.spawn() {
                Ok(c) => c,
                Err(e) => {
                    st.args.insert("programExitCode".into(), "1".into());
                    st.record_step(
                        "run_program",
                        "Run Program",
                        format!("{base_name} exited with error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                    return;
                }
            };
            let stdout = child.stdout.take();
            let stderr = child.stderr.take();
            let res = tokio::time::timeout(Duration::from_secs(30), async {
                let mut combined = Vec::new();
                if let Some(mut out) = stdout {
                    let _ = out.read_to_end(&mut combined).await;
                }
                if let Some(mut err) = stderr {
                    let mut eb = Vec::new();
                    let _ = err.read_to_end(&mut eb).await;
                    combined.extend_from_slice(&eb);
                }
                let status = child.wait().await;
                (combined, status)
            })
            .await;

            match res {
                Ok((mut out_bytes, Ok(status))) => {
                    if out_bytes.len() > MAX_PROGRAM_OUTPUT_BYTES {
                        out_bytes.truncate(MAX_PROGRAM_OUTPUT_BYTES);
                    }
                    let out_text = String::from_utf8_lossy(&out_bytes).trim().to_string();
                    let save_var = self
                        .interpolate_state(&sa.save_var, st)
                        .await
                        .trim()
                        .to_string();
                    if !save_var.is_empty() {
                        st.args.insert(save_var, out_text);
                    }
                    let code = status.code().unwrap_or(1);
                    st.args.insert("programExitCode".into(), code.to_string());
                    if status.success() {
                        st.record_step(
                            "run_program",
                            "Run Program",
                            format!("Ran {base_name} (exit 0)"),
                            StepStatus::Ok,
                            step_start.elapsed(),
                        );
                    } else {
                        st.record_step(
                            "run_program",
                            "Run Program",
                            format!("{base_name} exited with code {code}"),
                            StepStatus::Error,
                            step_start.elapsed(),
                        );
                    }
                }
                Ok((_, Err(e))) => {
                    st.args.insert("programExitCode".into(), "1".into());
                    st.record_step(
                        "run_program",
                        "Run Program",
                        format!("{base_name} exited with error: {e}"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                }
                Err(_) => {
                    let _ = child.kill().await;
                    st.args.insert("programExitCode".into(), "1".into());
                    st.record_step(
                        "run_program",
                        "Run Program",
                        format!("{base_name} timed out after 30s"),
                        StepStatus::Error,
                        step_start.elapsed(),
                    );
                }
            }
            return;
        }

        match cmd.spawn() {
            Ok(mut child) => {
                tokio::spawn(async move {
                    let _ = child.wait().await;
                });
                st.record_step(
                    "run_program",
                    "Run Program",
                    format!("Started {base_name}"),
                    StepStatus::Ok,
                    step_start.elapsed(),
                );
            }
            Err(e) => {
                st.record_step(
                    "run_program",
                    "Run Program",
                    format!("Start {base_name} failed: {e}"),
                    StepStatus::Error,
                    step_start.elapsed(),
                );
            }
        }
    }

    fn resolve_send_chat_targets(&self, sa: &BotSubActionDef, st: &ExecState) -> Vec<String> {
        let configured = sa.target_chat_platforms();
        if configured.len() == 1 && configured[0] == "all" {
            return self.connected_chat_platforms();
        }
        if !configured.is_empty() {
            return configured;
        }
        let trig_plat = st.platform.trim().to_ascii_lowercase();
        if !trig_plat.is_empty() {
            return vec![trig_plat];
        }
        self.connected_chat_platforms()
    }
}

fn scan_async_tokens(
    raw: &str,
    obs_keys: &mut HashSet<String>,
    ci_keys: &mut HashSet<(String, String)>,
) {
    let bytes = raw.as_bytes();
    let mut i = 0usize;
    while i < raw.len() {
        if bytes[i] == b'%' {
            if let Some(end_rel) = raw[i + 1..].find('%') {
                let tok = raw[i + 1..i + 1 + end_rel].trim();
                let low = tok.to_ascii_lowercase();
                match low.as_str() {
                    "obs.scene" | "obsscene" | "currentscene" => {
                        obs_keys.insert("scene".to_string());
                    }
                    "obs.previousscene" | "obspreviousscene" | "previousscene" => {
                        obs_keys.insert("previous_scene".to_string());
                    }
                    "obs.previewscene" | "obspreviewscene" => {
                        obs_keys.insert("preview_scene".to_string());
                    }
                    "obs.connected" | "obsconnected" => {
                        obs_keys.insert("connected".to_string());
                    }
                    "obs.streaming" | "obsstreaming" => {
                        obs_keys.insert("streaming".to_string());
                    }
                    "obs.recording" | "obsrecording" => {
                        obs_keys.insert("recording".to_string());
                    }
                    "user.streamtitle" => {
                        ci_keys.insert(("user".to_string(), "streamTitle".to_string()));
                    }
                    "user.category" => {
                        ci_keys.insert(("user".to_string(), "category".to_string()));
                    }
                    "targetuser.streamtitle" => {
                        ci_keys.insert(("targetUser".to_string(), "streamTitle".to_string()));
                    }
                    "targetuser.category" => {
                        ci_keys.insert(("targetUser".to_string(), "category".to_string()));
                    }
                    _ if low.starts_with("obs.muted(") && tok.ends_with(')') => {
                        let inner = tok["obs.muted(".len()..tok.len() - 1]
                            .trim()
                            .trim_matches(['"', '\'']);
                        if !inner.is_empty() {
                            obs_keys.insert(format!("muted:{inner}"));
                        }
                    }
                    _ => {}
                }
                i = i + 1 + end_rel + 1;
                continue;
            }
        }
        let ch = raw[i..].chars().next().unwrap();
        i += ch.len_utf8();
    }
}

fn pick_channel_info_field(ci: &ChannelInfo, field: &str) -> String {
    match field {
        "streamTitle" => ci.title.clone(),
        "category" => ci.category.clone(),
        _ => String::new(),
    }
}

fn has_non_json_content_type(headers: &HashMap<String, String>) -> bool {
    for (k, v) in headers {
        if k.trim().eq_ignore_ascii_case("Content-Type") {
            let ct = v.trim().to_ascii_lowercase();
            if !ct.is_empty() && !ct.contains("json") {
                return true;
            }
        }
    }
    false
}

fn extract_timeout_obs_err(
    res: Result<Result<(), tc_obs::ObsError>, tokio::time::error::Elapsed>,
) -> Option<String> {
    match res {
        Ok(Ok(())) => None,
        Ok(Err(e)) => Some(e.to_string()),
        Err(_) => Some("OBS request timed out".to_string()),
    }
}

fn transform_fields_from_config(t: &BotOBSTransform) -> Map<String, Value> {
    let mut fields = Map::new();
    if let Some(v) = t.position_x {
        fields.insert("positionX".into(), Value::from(v));
    }
    if let Some(v) = t.position_y {
        fields.insert("positionY".into(), Value::from(v));
    }
    if let Some(v) = t.scale_x {
        fields.insert("scaleX".into(), Value::from(v));
    }
    if let Some(v) = t.scale_y {
        fields.insert("scaleY".into(), Value::from(v));
    }
    if let Some(v) = t.rotation {
        fields.insert("rotation".into(), Value::from(v));
    }
    if let Some(v) = t.crop_left {
        fields.insert("cropLeft".into(), Value::from(v));
    }
    if let Some(v) = t.crop_right {
        fields.insert("cropRight".into(), Value::from(v));
    }
    if let Some(v) = t.crop_top {
        fields.insert("cropTop".into(), Value::from(v));
    }
    if let Some(v) = t.crop_bottom {
        fields.insert("cropBottom".into(), Value::from(v));
    }
    fields
}

fn is_list_set_var_mode(mode: &str) -> bool {
    matches!(
        mode.trim().to_ascii_lowercase().as_str(),
        "list_add_unique" | "list_append" | "list_remove" | "list_clear"
    )
}

fn resolve_action_var_key(m: &HashMap<String, String>, key: &str) -> Option<String> {
    if key.is_empty() {
        return None;
    }
    if m.contains_key(key) {
        return Some(key.to_string());
    }
    m.keys().find(|k| k.eq_ignore_ascii_case(key)).cloned()
}

fn declared_var_kind<'a>(vars: &'a [BotVariableDef], scope: &str, key: &str) -> &'a str {
    vars.iter()
        .find(|v| v.scope.eq_ignore_ascii_case(scope) && v.name.eq_ignore_ascii_case(key))
        .map(|v| v.kind.as_str())
        .unwrap_or("")
}

fn format_action_inc_number(val: f64, kind: &str, delta: f64) -> String {
    if (kind.is_empty() || kind == "int") && delta.fract() == 0.0 && val.fract() == 0.0 {
        format!("{}", val as i64)
    } else {
        format!("{val}")
    }
}

fn is_unresolved_single_token(raw_expr: &str, interpolated: &str) -> bool {
    let raw = raw_expr.trim();
    raw.len() >= 3
        && raw.starts_with('%')
        && raw.ends_with('%')
        && !raw[1..raw.len() - 1].contains('%')
        && !raw[1..raw.len() - 1].chars().any(char::is_whitespace)
        && interpolated.trim() == raw
}

fn normalize_empty_condition_lhs(raw_expr: &str, interpolated: &str, op: &str) -> String {
    match op.trim().to_ascii_lowercase().as_str() {
        "empty" | "not_empty" if is_unresolved_single_token(raw_expr, interpolated) => {
            String::new()
        }
        _ => interpolated.to_string(),
    }
}

/// Evaluates a condition expression without capturing regex groups.
pub fn eval_condition(lhs: &str, op: &str, rhs: &str, case_insensitive: bool) -> bool {
    eval_condition_with_captures(lhs, op, rhs, case_insensitive, None)
}

/// Evaluates a condition expression, optionally injecting regex captures (`%match[N]%`, named groups)
/// into `dst_args`.
pub fn eval_condition_with_captures(
    lhs: &str,
    op: &str,
    rhs: &str,
    case_insensitive: bool,
    dst_args: Option<&mut HashMap<String, String>>,
) -> bool {
    let op_low = op.trim().to_ascii_lowercase();
    match op_low.as_str() {
        "neq" | "!=" => {
            if case_insensitive {
                !lhs.eq_ignore_ascii_case(rhs)
            } else {
                lhs != rhs
            }
        }
        "contains" => {
            if case_insensitive {
                lhs.to_ascii_lowercase().contains(&rhs.to_ascii_lowercase())
            } else {
                lhs.contains(rhs)
            }
        }
        "regex" | "not_regex" => {
            let mut pat = translate_dotnet_regex(rhs.trim());
            let mut matched = false;
            if !pat.is_empty() {
                if case_insensitive && !pat.starts_with("(?i)") && !pat.starts_with("(?-i)") {
                    pat.insert_str(0, "(?i)");
                }
                if let Ok(re) = Regex::new(&pat) {
                    if let Some(dst) = dst_args {
                        if op_low != "not_regex" {
                            if let Some(caps) = re.captures(lhs) {
                                matched = true;
                                for i in 0..caps.len() {
                                    let val = caps.get(i).map(|m| m.as_str()).unwrap_or("");
                                    dst.insert(format!("match[{i}]"), val.to_string());
                                }
                                for name in re.capture_names().flatten() {
                                    let val = caps.name(name).map(|m| m.as_str()).unwrap_or("");
                                    dst.insert(name.to_string(), val.to_string());
                                }
                            }
                        } else {
                            matched = re.is_match(lhs);
                        }
                    } else {
                        matched = re.is_match(lhs);
                    }
                }
            }
            if op_low == "not_regex" {
                !matched
            } else {
                matched
            }
        }
        "list_contains" | "in_list" => {
            let want = rhs.trim();
            if want.is_empty() {
                return false;
            }
            parse_bot_list(lhs).into_iter().any(|it| {
                if case_insensitive {
                    it.eq_ignore_ascii_case(want)
                } else {
                    it == want
                }
            })
        }
        "list_not_contains" | "not_in_list" => {
            !eval_condition(lhs, "list_contains", rhs, case_insensitive)
        }
        "empty" => lhs.trim().is_empty(),
        "not_empty" => !lhs.trim().is_empty(),
        "gt" | ">" | "gte" | ">=" | "lt" | "<" | "lte" | "<=" => {
            let (Ok(lf), Ok(rf)) = (lhs.trim().parse::<f64>(), rhs.trim().parse::<f64>()) else {
                return false;
            };
            match op_low.as_str() {
                "gt" | ">" => lf > rf,
                "gte" | ">=" => lf >= rf,
                "lt" | "<" => lf < rf,
                "lte" | "<=" => lf <= rf,
                _ => false,
            }
        }
        _ => {
            if case_insensitive {
                lhs.eq_ignore_ascii_case(rhs)
            } else {
                lhs == rhs
            }
        }
    }
}

pub(crate) fn validate_bot_http_url(template_url: &str, resolved_url: &str) -> Result<(), String> {
    if resolved_url.contains(['\r', '\n', '\0']) {
        return Err("URL contains invalid control characters".to_string());
    }
    let parsed = Url::parse(resolved_url).map_err(|e| format!("invalid URL: {e}"))?;
    let scheme = parsed.scheme().to_ascii_lowercase();
    if (scheme != "http" && scheme != "https") || parsed.host_str().is_none() {
        return Err("URL must use http:// or https:// with a valid host".to_string());
    }

    let tpl = template_url.trim();
    if let Some(scheme_end) = tpl.find("://") {
        let after_scheme = &tpl[scheme_end + 3..];
        let delim_idx = after_scheme
            .find(['/', '?', '#'])
            .unwrap_or(after_scheme.len());
        let authority_end = scheme_end + 3 + delim_idx;
        let tpl_authority = &tpl[scheme_end + 3..authority_end];
        let has_userinfo = !parsed.username().is_empty() || parsed.password().is_some();
        if has_userinfo && !tpl_authority.contains('@') {
            return Err("interpolated URL injected unexpected userinfo authority".to_string());
        }
        let first_var = tpl.find('%');
        if first_var.is_none() || first_var.unwrap() >= authority_end {
            if let Ok(static_parsed) = Url::parse(&tpl[..authority_end]) {
                let s_host = static_parsed.host_str().unwrap_or("");
                let r_host = parsed.host_str().unwrap_or("");
                if !s_host.is_empty()
                    && (!parsed.scheme().eq_ignore_ascii_case(static_parsed.scheme())
                        || !r_host.eq_ignore_ascii_case(s_host)
                        || parsed.port() != static_parsed.port())
                {
                    return Err(format!(
                        "interpolated URL changed scheme or host from {s_host:?} to {r_host:?}"
                    ));
                }
            }
        }
    }
    Ok(())
}

fn normalize_lexical(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for comp in path.components() {
        match comp {
            Component::Prefix(p) => out.push(p.as_os_str()),
            Component::RootDir => out.push(comp.as_os_str()),
            Component::CurDir => {}
            Component::ParentDir => match out.components().next_back() {
                Some(Component::Normal(_)) => {
                    out.pop();
                }
                Some(Component::RootDir) | Some(Component::Prefix(_)) => {}
                None | Some(Component::ParentDir) | Some(Component::CurDir) => {
                    out.push(Component::ParentDir);
                }
            },
            Component::Normal(s) => out.push(s),
        }
    }
    out
}

fn resolve_bot_file_path(
    template_path: &str,
    resolved_path: &str,
    base_dir: &str,
) -> Result<PathBuf, String> {
    let tpl = template_path.trim();
    if tpl.is_empty() {
        return Err("empty file path".to_string());
    }
    if tpl.contains('\0') {
        return Err("file path contains null byte".to_string());
    }
    let is_tpl_abs = Path::new(tpl).is_absolute();
    let resolved = resolved_path.trim();
    if resolved.is_empty() {
        return Err("empty file path".to_string());
    }
    if resolved.contains('\0') {
        return Err("file path contains null byte".to_string());
    }

    if !is_tpl_abs {
        if Path::new(resolved).is_absolute() {
            return Err(format!(
                "relative file path {tpl:?} resolved to absolute path {resolved:?}"
            ));
        }
        let clean_base = base_dir.trim();
        if !clean_base.is_empty() {
            let joined = normalize_lexical(&Path::new(clean_base).join(resolved));
            if !is_subpath(clean_base, &joined) {
                return Err(format!("file path {resolved:?} escapes bot data directory"));
            }
            return Ok(joined);
        }
        let clean = normalize_lexical(Path::new(resolved));
        if clean.as_os_str().is_empty()
            || clean == Path::new(".")
            || clean
                .components()
                .next()
                .is_some_and(|c| matches!(c, Component::ParentDir))
        {
            return Err(format!("file path {resolved:?} escapes working directory"));
        }
        return Ok(clean);
    }

    let clean = normalize_lexical(Path::new(resolved));
    if let Some((prefix, _)) = tpl.split_once('%') {
        let static_base = if prefix.ends_with('/') || prefix.ends_with('\\') {
            normalize_lexical(Path::new(prefix))
        } else {
            Path::new(prefix)
                .parent()
                .map(normalize_lexical)
                .unwrap_or_else(|| PathBuf::from("/"))
        };
        if !is_subpath(&static_base, &clean) {
            return Err(format!(
                "file path {:?} escapes base directory {:?}",
                clean.display(),
                static_base.display()
            ));
        }
    }
    Ok(clean)
}

fn read_file_capped(path: &Path) -> Result<String, String> {
    let meta = std::fs::metadata(path).map_err(|e| e.to_string())?;
    if meta.len() > MAX_BOT_FILE_READ_BYTES {
        return Err(format!(
            "file size {} exceeds {MAX_BOT_FILE_READ_BYTES} byte limit",
            meta.len()
        ));
    }
    let bytes = std::fs::read(path).map_err(|e| e.to_string())?;
    Ok(String::from_utf8_lossy(&bytes).into_owned())
}

fn split_clean_lines(content: &str, drop_empty: bool) -> Vec<String> {
    let normalized = content.replace("\r\n", "\n");
    normalized
        .split('\n')
        .map(|ln| ln.trim_end_matches('\r'))
        .filter(|ln| !drop_empty || !ln.is_empty())
        .map(ToString::to_string)
        .collect()
}

fn find_bot_action_by_id_or_name<'a>(
    cfg: &'a BotAutomationConfig,
    target_id: &str,
) -> Option<&'a BotActionDef> {
    cfg.actions
        .iter()
        .find(|a| a.id == target_id || a.name.eq_ignore_ascii_case(target_id))
}

fn parse_repeat_count(raw: &str) -> Option<usize> {
    let clean = raw.trim();
    if clean.is_empty() {
        return None;
    }
    if let Ok(n) = clean.parse::<i64>() {
        return Some(if n <= 0 {
            0
        } else {
            n.min(i32::MAX as i64) as usize
        });
    }
    let f = clean.parse::<f64>().ok()?;
    if !f.is_finite() {
        return None;
    }
    if f > MAX_REPEAT_ITERATIONS as f64 {
        return Some(MAX_REPEAT_ITERATIONS + 1);
    }
    if f <= 0.0 {
        return Some(0);
    }
    Some(f as usize)
}

#[cfg(test)]
pub(crate) fn split_and_interpolate_program_args(
    raw_args: &str,
    mut interpolate: impl FnMut(&str) -> String,
) -> Vec<String> {
    split_shell_args(raw_args)
        .into_iter()
        .map(|tok| interpolate(&tok))
        .collect()
}

fn split_shell_args(raw: &str) -> Vec<String> {
    let mut args = Vec::new();
    let mut cur = String::new();
    let mut quote: Option<char> = None;
    let mut in_token = false;
    for ch in raw.chars() {
        if let Some(q) = quote {
            if ch == q {
                quote = None;
            } else {
                cur.push(ch);
            }
        } else if ch == '"' || ch == '\'' {
            quote = Some(ch);
            in_token = true;
        } else if ch.is_whitespace() {
            if in_token {
                args.push(std::mem::take(&mut cur));
                in_token = false;
            }
        } else {
            cur.push(ch);
            in_token = true;
        }
    }
    if in_token {
        args.push(cur);
    }
    args
}

fn flatten_json_to_args(
    prefix: &str,
    val: &Value,
    dst: &mut HashMap<String, String>,
    depth: usize,
) {
    if depth > 8 {
        return;
    }
    match val {
        Value::Object(map) => {
            for (k, item) in map {
                let key = if prefix.is_empty() {
                    k.clone()
                } else {
                    format!("{prefix}.{k}")
                };
                flatten_json_to_args(&key, item, dst, depth + 1);
            }
        }
        Value::Array(arr) => {
            if !prefix.is_empty() {
                dst.insert(format!("{prefix}.length"), arr.len().to_string());
            }
            for (i, item) in arr.iter().take(50).enumerate() {
                let key = if prefix.is_empty() {
                    i.to_string()
                } else {
                    format!("{prefix}.{i}")
                };
                flatten_json_to_args(&key, item, dst, depth + 1);
            }
        }
        Value::String(s) => {
            if !prefix.is_empty() {
                dst.insert(prefix.to_string(), s.clone());
            }
        }
        Value::Number(n) => {
            if !prefix.is_empty() {
                dst.insert(prefix.to_string(), n.to_string());
            }
        }
        Value::Bool(b) => {
            if !prefix.is_empty() {
                dst.insert(prefix.to_string(), b.to_string());
            }
        }
        Value::Null => {}
    }
}
