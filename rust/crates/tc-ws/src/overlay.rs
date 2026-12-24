//! OBS Browser Source overlay endpoints: unified canvas, chat, TTS, preview, designer,
//! style API, SSE event streams, and avatar redirect proxy.
//!
//! Ported from Go `internal/ws/overlay.go` and `internal/ws/overlay_unified.go`.

use std::collections::BTreeMap;
use std::convert::Infallible;
use std::sync::Arc;
use std::time::Duration;

use axum::body::{Body, Bytes};
use axum::extract::State;
use axum::http::{header, Method, StatusCode, Uri};
use axum::response::{IntoResponse, Response};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tc_config::{
    default_live_log_presets, normalize_chat_overlay_scroll_direction,
    normalize_chat_overlay_summary_position, normalize_unified_overlay_size, LiveLogPreset,
    PluginOverlayStyle, SCROLL_DIRECTION_DOWN, SCROLL_DIRECTION_UP, SUMMARY_POSITION_BOTTOM,
    SUMMARY_POSITION_TOP,
};
use tc_eventlog::{ContentUpdate, Entry, OutcomeUpdate, QuerySummary};
use tokio::sync::mpsc;

use crate::netutil::query_param;
use crate::overlay_assets::{overlay_revision, serve_embedded_overlay_html};
use crate::overlay_style::{
    hex_to_rgba, parse_chat_tts_overlay_style, parse_subtitles_overlay_style,
};
use crate::overlay_subtitles::tokio_stream_util::sse_body;
use crate::plugin_overlay::{PluginOverlayStyleEvent, PluginOverlayWidget};
use crate::server::Server;

/// Resolved LiveLogPreset metadata, initial entries, and summary metrics for `/overlay/chat`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ChatOverlaySnapshot {
    pub session_id: i64,
    pub fade_seconds: i32,
    pub preset: LiveLogPreset,
    pub show_summary: bool,
    pub summary_position: String,
    pub scroll_direction: String,
    pub group_messages: bool,
    pub show_tiktok_likes_counter: bool,
    pub show_tiktok_likes_feed: bool,
    pub tiktok_likes_total: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub tiktok_likes_channel: String,
    pub show_user_avatars: bool,
    pub scale: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub custom_css: String,
    pub entries: Vec<Entry>,
    pub summary: QuerySummary,
}

/// Persisted visual style and custom CSS for OBS Browser Source overlays.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct OverlayStyleConfig {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_mode: String,
    pub tts_enabled: bool,
    pub chat_enabled: bool,
    pub subtitles_enabled: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub target_languages: Vec<String>,
    pub tts_position: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_summary_position: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_scroll_direction: String,
    #[serde(skip_serializing_if = "is_false")]
    pub chat_group_messages: bool,
    pub custom_css: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub tts_custom_css: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub chat_custom_css: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub style_json: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub subtitles_custom_css: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub subtitles_style_json: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub subtitles_partial_mode: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub subtitles_max_lines: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_rev: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub unified_width: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub unified_height: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub unified_layout_json: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub plugin_widgets: Vec<PluginOverlayWidget>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub host_theme: BTreeMap<String, String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub target: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub plugin_uuid: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub widget_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub plugin_style: Option<PluginOverlayStyle>,
}

/// Custom JSON payload broadcast by a plugin to overlay subscribers.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PluginOverlayEvent {
    pub plugin_uuid: String,
    pub event_name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub payload: Option<Value>,
}

/// Live TikTok stream total like count for `/api/overlay/stream` subscribers.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct TikTokLikesUpdate {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub channel: String,
    pub total: i32,
}

/// Real-time Server-Sent Event pushed to `/api/overlay/stream` subscribers.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct OverlayStreamEvent {
    pub kind: String,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub session_id: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub entry: Option<Entry>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub update: Option<OutcomeUpdate>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub content: Option<ContentUpdate>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub tiktok_likes: Option<TikTokLikesUpdate>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub plugin: Option<PluginOverlayEvent>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub plugin_style: Option<PluginOverlayStyleEvent>,
}

/// Optional controller extension to get and persist custom overlay CSS and style settings.
pub trait OverlayStyleProvider: Send + Sync {
    fn get_overlay_style(&self) -> OverlayStyleConfig;
    fn save_overlay_style(&self, custom_css: &str, style_json: &str) -> Result<(), String>;
}

/// Optional controller extension to persist the Unified OBS Canvas resolution and layout.
pub trait UnifiedLayoutProvider: Send + Sync {
    fn save_unified_layout(&self, width: i32, height: i32, layout_json: &str)
        -> Result<(), String>;
}

/// Optional controller extension to serve filtered live chat history and real-time events.
pub trait OverlayProvider: Send + Sync {
    fn query_overlay_chat(
        &self,
        preset_id: &str,
        limit: usize,
    ) -> Result<ChatOverlaySnapshot, String>;
    fn subscribe_overlay_chat(
        &self,
        preset_id: &str,
        callback: Arc<dyn Fn(OverlayStreamEvent) + Send + Sync>,
    ) -> Box<dyn FnOnce() + Send>;
}

/// Optional controller extension to lazily resolve and cache user avatar URLs.
pub trait AvatarProvider: Send + Sync {
    fn resolve_user_avatar_url(&self, platform: &str, channel: &str, username: &str) -> String;
}

fn is_false(b: &bool) -> bool {
    !*b
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

/// Parses TownCrier's Obsidian Slate Designer `style_json` and returns standardized `--tc-*`
/// CSS custom properties for plugin widgets with `supports_host_theme`.
pub fn resolve_host_theme_vars(style_json: &str) -> BTreeMap<String, String> {
    let st = parse_chat_tts_overlay_style(style_json);
    let (border_val, border_width, shadow_val) = if st.show_card_borders {
        (
            hex_to_rgba(&st.border_color, 65.0),
            "1px".to_string(),
            "0 12px 32px rgba(0, 0, 0, 0.55)".to_string(),
        )
    } else {
        (
            "transparent".to_string(),
            "0px".to_string(),
            "none".to_string(),
        )
    };
    let mut vars = BTreeMap::new();
    vars.insert(
        "--tc-bg".to_string(),
        hex_to_rgba(&st.bg_color, st.bg_opacity),
    );
    vars.insert("--tc-bg-solid".to_string(), st.bg_color);
    vars.insert(
        "--tc-bg-opacity".to_string(),
        format!("{:.2}", st.bg_opacity / 100.0),
    );
    vars.insert("--tc-border".to_string(), border_val);
    vars.insert("--tc-border-width".to_string(), border_width);
    vars.insert("--tc-shadow".to_string(), shadow_val);
    vars.insert("--tc-accent".to_string(), st.name_color);
    vars.insert("--tc-text".to_string(), st.text_color);
    vars.insert("--tc-muted".to_string(), "#94A3B8".to_string());
    vars.insert(
        "--tc-radius".to_string(),
        format!("{}px", st.card_radius as i64),
    );
    vars.insert(
        "--tc-font-scale".to_string(),
        format!("{:.2}", st.font_scale / 100.0),
    );
    vars
}

pub(crate) async fn handle_overlay_unified(State(srv): State<Server>, method: Method) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if srv.overlay_mode() != "unified" {
        return (
            StatusCode::NOT_FOUND,
            "Unified OBS Overlay is disabled in Individual mode",
        )
            .into_response();
    }
    if !srv.has_any_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Overlays are disabled in TownCrier Settings",
        )
            .into_response();
    }
    serve_embedded_overlay_html("unified.html")
}

pub(crate) async fn handle_overlay_tts(State(srv): State<Server>, method: Method) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if srv.overlay_mode() != "individual" {
        return (
            StatusCode::NOT_FOUND,
            "Individual OBS Overlays are disabled in Unified mode",
        )
            .into_response();
    }
    if !srv.is_tts_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Now-Speaking Overlay is disabled in TownCrier Settings",
        )
            .into_response();
    }
    serve_embedded_overlay_html("tts.html")
}

pub(crate) async fn handle_overlay_chat(State(srv): State<Server>, method: Method) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if srv.overlay_mode() != "individual" {
        return (
            StatusCode::NOT_FOUND,
            "Individual OBS Overlays are disabled in Unified mode",
        )
            .into_response();
    }
    if !srv.is_chat_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Live Chat Overlay is disabled in TownCrier Settings",
        )
            .into_response();
    }
    serve_embedded_overlay_html("chat.html")
}

pub(crate) async fn handle_overlay_designer(State(srv): State<Server>, method: Method) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.is_overlay_designer_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "Web Overlay Designer is disabled in TownCrier Settings",
        )
            .into_response();
    }
    if !srv.has_any_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Overlays are disabled in TownCrier Settings",
        )
            .into_response();
    }
    serve_embedded_overlay_html("designer.html")
}

pub(crate) async fn handle_overlay_preview(
    State(srv): State<Server>,
    method: Method,
    uri: Uri,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.has_any_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Overlays are disabled in TownCrier Settings",
        )
            .into_response();
    }
    let target = query_param(uri.query().unwrap_or(""), "target")
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase();
    if target.is_empty() || target == "unified" {
        if srv.overlay_mode() != "unified" {
            return (
                StatusCode::NOT_FOUND,
                "Unified OBS Overlay Preview is disabled in Individual mode",
            )
                .into_response();
        }
    } else if srv.overlay_mode() != "individual" {
        return (
            StatusCode::NOT_FOUND,
            "Individual OBS Overlay Previews are disabled in Unified mode",
        )
            .into_response();
    }
    serve_embedded_overlay_html("preview.html")
}

fn populate_overlay_style_meta(srv: &Server, cfg: &mut OverlayStyleConfig) {
    cfg.overlay_mode = srv.overlay_mode().to_string();
    cfg.tts_enabled = srv.is_tts_overlay_enabled();
    cfg.chat_enabled = srv.is_chat_overlay_enabled();
    cfg.subtitles_enabled = srv.is_subtitles_overlay_enabled();
    if cfg.tts_position.is_empty() {
        cfg.tts_position = "bottom".to_string();
    }
    cfg.chat_summary_position =
        normalize_chat_overlay_summary_position(&cfg.chat_summary_position).to_string();
    cfg.chat_scroll_direction =
        normalize_chat_overlay_scroll_direction(&cfg.chat_scroll_direction).to_string();
    let (uw, uh) = normalize_unified_overlay_size(cfg.unified_width, cfg.unified_height);
    cfg.unified_width = uw;
    cfg.unified_height = uh;
    let global_style = parse_chat_tts_overlay_style(&cfg.style_json);
    cfg.tts_custom_css = global_style.generate_tts_css();
    cfg.chat_custom_css = global_style.generate_chat_css();
    if let Some(sub_style_prov) = srv.ctrl().as_subtitles_style_provider() {
        let (sc, sj) = sub_style_prov.get_subtitles_overlay_style();
        cfg.subtitles_custom_css = sc;
        cfg.subtitles_style_json = sj;
    }
    let sub_style = parse_subtitles_overlay_style(&cfg.subtitles_style_json);
    if sub_style.use_global_theme || cfg.subtitles_custom_css.trim().is_empty() {
        cfg.subtitles_custom_css = sub_style.generate_css_with_theme(&global_style);
    }
    if let Some(sub_prov) = srv.ctrl().as_subtitles_overlay_provider() {
        let snap = sub_prov.snapshot_overlay_subtitles();
        if !snap.target_languages.is_empty() {
            cfg.target_languages = snap.target_languages;
        }
        if !snap.partial_mode.is_empty() {
            cfg.subtitles_partial_mode = snap.partial_mode;
        }
        if snap.max_lines != 0 {
            cfg.subtitles_max_lines = snap.max_lines;
        }
    }
    cfg.host_theme = resolve_host_theme_vars(&cfg.style_json);
    cfg.overlay_rev = overlay_revision().to_string();
    if let Some(pw_prov) = srv.ctrl().as_plugin_overlay_widget_provider() {
        cfg.plugin_widgets = pw_prov.list_plugin_overlay_widgets();
    }
}

pub(crate) async fn handle_api_overlay_style(
    State(srv): State<Server>,
    method: Method,
    body: Bytes,
) -> Response {
    if !srv.has_any_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Overlays are disabled in TownCrier Settings",
        )
            .into_response();
    }
    let style_prov = srv.ctrl().as_overlay_style_provider();
    let sub_style_prov = srv.ctrl().as_subtitles_style_provider();
    let layout_prov = srv.ctrl().as_unified_layout_provider();
    let pw_prov = srv.ctrl().as_plugin_overlay_widget_provider();

    match method {
        Method::GET => {
            let mut cfg = style_prov
                .map(OverlayStyleProvider::get_overlay_style)
                .unwrap_or_default();
            populate_overlay_style_meta(&srv, &mut cfg);
            let raw = serde_json::to_vec(&cfg).unwrap_or_default();
            (
                StatusCode::OK,
                [
                    (header::CONTENT_TYPE, "application/json"),
                    (header::CACHE_CONTROL, "no-store"),
                ],
                raw,
            )
                .into_response()
        }
        Method::POST => {
            let req: OverlayStyleConfig = match serde_json::from_slice(&body) {
                Ok(r) => r,
                Err(_) => {
                    return (StatusCode::BAD_REQUEST, "invalid JSON payload").into_response();
                }
            };
            let target = req.target.trim().to_ascii_lowercase();
            match target.as_str() {
                "subtitles" => {
                    if let Some(sp) = sub_style_prov {
                        if let Err(err) = sp.save_subtitles_overlay_style(
                            &req.subtitles_custom_css,
                            &req.subtitles_style_json,
                        ) {
                            return (StatusCode::INTERNAL_SERVER_ERROR, err).into_response();
                        }
                    } else if let Some(sp) = style_prov {
                        if let Err(err) = sp.save_overlay_style(
                            &req.subtitles_custom_css,
                            &req.subtitles_style_json,
                        ) {
                            return (StatusCode::INTERNAL_SERVER_ERROR, err).into_response();
                        }
                    }
                }
                "unified" => {
                    if let Some(lp) = layout_prov {
                        if let Err(err) = lp.save_unified_layout(
                            req.unified_width,
                            req.unified_height,
                            &req.unified_layout_json,
                        ) {
                            return (StatusCode::INTERNAL_SERVER_ERROR, err).into_response();
                        }
                    }
                }
                "plugin_widget" => {
                    let Some(pwp) = pw_prov else {
                        return (
                            StatusCode::SERVICE_UNAVAILABLE,
                            "plugin overlay widget provider unavailable",
                        )
                            .into_response();
                    };
                    let plugin_uuid = req.plugin_uuid.trim();
                    let widget_id = req.widget_id.trim();
                    let Some(ps) = &req.plugin_style else {
                        return (
                            StatusCode::BAD_REQUEST,
                            "plugin_uuid, widget_id, and plugin_style are required",
                        )
                            .into_response();
                    };
                    if plugin_uuid.is_empty() || widget_id.is_empty() {
                        return (
                            StatusCode::BAD_REQUEST,
                            "plugin_uuid, widget_id, and plugin_style are required",
                        )
                            .into_response();
                    }
                    if let Err(err) =
                        pwp.save_plugin_overlay_style(plugin_uuid, widget_id, ps.clone())
                    {
                        return (StatusCode::INTERNAL_SERVER_ERROR, err).into_response();
                    }
                }
                _ => {
                    if let Some(sp) = style_prov {
                        if let Err(err) = sp.save_overlay_style(&req.custom_css, &req.style_json) {
                            return (StatusCode::INTERNAL_SERVER_ERROR, err).into_response();
                        }
                    }
                }
            }

            let mut out = style_prov
                .map(OverlayStyleProvider::get_overlay_style)
                .unwrap_or_else(|| req.clone());
            populate_overlay_style_meta(&srv, &mut out);

            if target == "plugin_widget" {
                if let Some(ps) = req.plugin_style {
                    srv.broadcast_plugin_style(
                        &req.plugin_uuid,
                        &req.widget_id,
                        ps,
                        out.host_theme.clone(),
                    );
                }
            } else if target.is_empty() || target == "chat_tts" {
                for pw in &out.plugin_widgets {
                    if pw.supports_host_theme && pw.style.use_host_theme {
                        srv.broadcast_plugin_style(
                            &pw.plugin_uuid,
                            &pw.widget_id,
                            pw.style.clone(),
                            out.host_theme.clone(),
                        );
                    }
                }
            }
            srv.broadcast_overlay_reload();

            let raw = serde_json::to_vec(&out).unwrap_or_default();
            (
                StatusCode::OK,
                [
                    (header::CONTENT_TYPE, "application/json"),
                    (header::CACHE_CONTROL, "no-store"),
                ],
                raw,
            )
                .into_response()
        }
        _ => (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response(),
    }
}

pub(crate) async fn handle_api_overlay_chat(
    State(srv): State<Server>,
    method: Method,
    uri: Uri,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.is_chat_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Live Chat Overlay is disabled in TownCrier Settings",
        )
            .into_response();
    }

    let q = uri.query().unwrap_or("");
    let get_lower = |k| {
        query_param(q, k)
            .unwrap_or_default()
            .trim()
            .to_ascii_lowercase()
    };
    let summary_param = get_lower("summary");
    let summary_pos_param = get_lower("summary_pos");
    let scroll_param = get_lower("scroll");
    let group_param = get_lower("group");
    let likes_param = get_lower("likes");
    let likes_feed_param = get_lower("likes_feed");
    let limit = query_param(q, "limit")
        .and_then(|s| s.trim().parse::<usize>().ok())
        .filter(|&n| n > 0 && n <= 100)
        .unwrap_or(25);

    let apply_layout_overrides = |snap: &mut ChatOverlaySnapshot| {
        snap.summary_position =
            normalize_chat_overlay_summary_position(&snap.summary_position).to_string();
        snap.scroll_direction =
            normalize_chat_overlay_scroll_direction(&snap.scroll_direction).to_string();
        if summary_pos_param == SUMMARY_POSITION_TOP || summary_pos_param == SUMMARY_POSITION_BOTTOM
        {
            snap.summary_position = summary_pos_param.clone();
        }
        if scroll_param == SCROLL_DIRECTION_UP || scroll_param == SCROLL_DIRECTION_DOWN {
            snap.scroll_direction = scroll_param.clone();
        }
        match group_param.as_str() {
            "1" | "true" | "on" | "yes" => snap.group_messages = true,
            "0" | "false" | "off" | "no" => snap.group_messages = false,
            _ => {}
        }
    };

    let Some(prov) = srv.ctrl().as_overlay_provider() else {
        let mut def_preset = default_live_log_presets()
            .into_iter()
            .next()
            .unwrap_or_default();
        def_preset.show_summary = false;
        let mut snap = ChatOverlaySnapshot {
            preset: def_preset,
            show_summary: false,
            summary_position: SUMMARY_POSITION_BOTTOM.to_string(),
            scroll_direction: SCROLL_DIRECTION_UP.to_string(),
            scale: 100,
            entries: Vec::new(),
            ..Default::default()
        };
        apply_layout_overrides(&mut snap);
        let raw = serde_json::to_vec(&snap).unwrap_or_default();
        return (
            StatusCode::OK,
            [(header::CONTENT_TYPE, "application/json")],
            raw,
        )
            .into_response();
    };

    let mut snap = match prov.query_overlay_chat("", limit) {
        Ok(s) => s,
        Err(err) => return (StatusCode::INTERNAL_SERVER_ERROR, err).into_response(),
    };

    match summary_param.as_str() {
        "1" | "true" | "on" | "yes" => {
            snap.show_summary = true;
            snap.preset.show_summary = true;
        }
        "0" | "false" | "off" | "no" => {
            snap.show_summary = false;
            snap.preset.show_summary = false;
        }
        _ => {}
    }
    match likes_param.as_str() {
        "1" | "true" | "on" | "yes" => snap.show_tiktok_likes_counter = true,
        "0" | "false" | "off" | "no" => snap.show_tiktok_likes_counter = false,
        _ => {}
    }
    match likes_feed_param.as_str() {
        "1" | "true" | "on" | "yes" => snap.show_tiktok_likes_feed = true,
        "0" | "false" | "off" | "no" => snap.show_tiktok_likes_feed = false,
        _ => {}
    }
    apply_layout_overrides(&mut snap);

    if let Some(style_prov) = srv.ctrl().as_overlay_style_provider() {
        let st = style_prov.get_overlay_style();
        if !st.style_json.trim().is_empty() {
            snap.custom_css = parse_chat_tts_overlay_style(&st.style_json).generate_chat_css();
        }
    }

    let raw = serde_json::to_vec(&snap).unwrap_or_default();
    (
        StatusCode::OK,
        [
            (header::CONTENT_TYPE, "application/json"),
            (header::CACHE_CONTROL, "no-store"),
        ],
        raw,
    )
        .into_response()
}

pub(crate) async fn handle_api_overlay_stream(
    State(srv): State<Server>,
    method: Method,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.is_chat_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Live Chat Overlay is disabled in TownCrier Settings",
        )
            .into_response();
    }
    let Some(prov) = srv.ctrl().as_overlay_provider() else {
        return (
            StatusCode::SERVICE_UNAVAILABLE,
            "overlay provider unavailable",
        )
            .into_response();
    };

    let mut stop_rx = srv.stop_receiver();
    if *stop_rx.borrow() {
        return (StatusCode::OK, Body::empty()).into_response();
    }

    let (ev_tx, mut ev_rx) = mpsc::channel::<OverlayStreamEvent>(64);
    let sub_id = srv.add_overlay_stream_tx(ev_tx.clone());
    let unsub = prov.subscribe_overlay_chat(
        "",
        Arc::new(move |ev| {
            let _ = ev_tx.try_send(ev);
        }),
    );
    let (out_tx, out_rx) = mpsc::channel::<Result<Bytes, Infallible>>(64);

    let srv_task = srv.clone();
    tokio::spawn(async move {
        struct Guard(Server, u64, Option<Box<dyn FnOnce() + Send>>);
        impl Drop for Guard {
            fn drop(&mut self) {
                if let Some(u) = self.2.take() {
                    u();
                }
                self.0.remove_overlay_stream_tx(self.1);
            }
        }
        let _guard = Guard(srv_task.clone(), sub_id, Some(unsub));

        if out_tx
            .send(Ok(Bytes::from_static(b": connected\n\n")))
            .await
            .is_err()
        {
            return;
        }
        let mut keep_alive = tokio::time::interval(Duration::from_secs(15));
        keep_alive.tick().await;

        loop {
            tokio::select! {
                _ = stop_rx.changed() => {
                    if *stop_rx.borrow() {
                        break;
                    }
                }
                _ = keep_alive.tick() => {
                    if !srv_task.is_chat_overlay_enabled() {
                        break;
                    }
                    if out_tx.send(Ok(Bytes::from_static(b": ping\n\n"))).await.is_err() {
                        break;
                    }
                }
                maybe_ev = ev_rx.recv() => {
                    let Some(ev) = maybe_ev else { break; };
                    if !srv_task.is_chat_overlay_enabled() {
                        break;
                    }
                    if let Ok(raw) = serde_json::to_string(&ev) {
                        let frame = format!("data: {raw}\n\n");
                        if out_tx.send(Ok(Bytes::from(frame))).await.is_err() {
                            break;
                        }
                    }
                }
            }
        }
    });

    sse_body(out_rx)
}

pub(crate) async fn handle_api_overlay_events(
    State(srv): State<Server>,
    method: Method,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.has_any_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Overlays are disabled in TownCrier Settings",
        )
            .into_response();
    }

    let mut stop_rx = srv.stop_receiver();
    if *stop_rx.borrow() {
        return (StatusCode::OK, Body::empty()).into_response();
    }

    let (ev_tx, mut ev_rx) = mpsc::channel::<OverlayStreamEvent>(64);
    let sub_id = srv.add_overlay_stream_tx(ev_tx);
    let (out_tx, out_rx) = mpsc::channel::<Result<Bytes, Infallible>>(64);

    let srv_task = srv.clone();
    tokio::spawn(async move {
        struct Guard(Server, u64);
        impl Drop for Guard {
            fn drop(&mut self) {
                self.0.remove_overlay_stream_tx(self.1);
            }
        }
        let _guard = Guard(srv_task.clone(), sub_id);

        if out_tx
            .send(Ok(Bytes::from_static(b": connected\n\n")))
            .await
            .is_err()
        {
            return;
        }
        let mut keep_alive = tokio::time::interval(Duration::from_secs(15));
        keep_alive.tick().await;

        loop {
            tokio::select! {
                _ = stop_rx.changed() => {
                    if *stop_rx.borrow() {
                        break;
                    }
                }
                _ = keep_alive.tick() => {
                    if !srv_task.has_any_overlay_enabled() {
                        break;
                    }
                    if out_tx.send(Ok(Bytes::from_static(b": ping\n\n"))).await.is_err() {
                        break;
                    }
                }
                maybe_ev = ev_rx.recv() => {
                    let Some(ev) = maybe_ev else { break; };
                    if !srv_task.has_any_overlay_enabled() {
                        break;
                    }
                    match ev.kind.as_str() {
                        "reload" => {
                            if out_tx
                                .send(Ok(Bytes::from_static(
                                    b"event: reload\ndata: {\"kind\":\"reload\"}\n\n",
                                )))
                                .await
                                .is_err()
                            {
                                break;
                            }
                        }
                        "plugin_style" => {
                            if let Some(ps) = &ev.plugin_style {
                                if let Ok(raw) = serde_json::to_string(ps) {
                                    let frame = format!("event: plugin_style\ndata: {raw}\n\n");
                                    if out_tx.send(Ok(Bytes::from(frame))).await.is_err() {
                                        break;
                                    }
                                }
                            }
                        }
                        _ => {}
                    }
                }
            }
        }
    });

    sse_body(out_rx)
}

pub(crate) async fn handle_api_overlay_avatar(
    State(srv): State<Server>,
    method: Method,
    uri: Uri,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.has_any_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Overlays are disabled in TownCrier Settings",
        )
            .into_response();
    }

    let q = uri.query().unwrap_or("");
    let platform = query_param(q, "platform")
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase();
    let username = query_param(q, "user")
        .unwrap_or_default()
        .trim()
        .to_string();
    let channel = query_param(q, "channel")
        .unwrap_or_default()
        .trim()
        .to_string();

    if (platform != "twitch" && platform != "kick") || username.is_empty() {
        return StatusCode::NOT_FOUND.into_response();
    }

    let Some(prov) = srv.ctrl().as_avatar_provider() else {
        return (
            StatusCode::NOT_FOUND,
            [(header::CACHE_CONTROL, "public, max-age=300")],
        )
            .into_response();
    };

    let avatar_url = prov
        .resolve_user_avatar_url(&platform, &channel, &username)
        .trim()
        .to_string();
    if !avatar_url.starts_with("https://") && !avatar_url.starts_with("http://") {
        return (
            StatusCode::NOT_FOUND,
            [(header::CACHE_CONTROL, "public, max-age=300")],
        )
            .into_response();
    }

    let Ok(loc) = axum::http::HeaderValue::from_str(&avatar_url) else {
        return (
            StatusCode::NOT_FOUND,
            [(header::CACHE_CONTROL, "public, max-age=300")],
        )
            .into_response();
    };

    (
        StatusCode::FOUND,
        [
            (header::LOCATION, loc),
            (
                header::CACHE_CONTROL,
                axum::http::HeaderValue::from_static("public, max-age=3600"),
            ),
        ],
    )
        .into_response()
}
