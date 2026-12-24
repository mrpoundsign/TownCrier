//! Plugin-scoped OBS overlay asset serving, widget metadata, style resolution, and SSE events.
//!
//! Ported from Go `internal/ws/plugin_overlay.go`.

use std::collections::BTreeMap;
use std::convert::Infallible;
use std::time::Duration;

use async_trait::async_trait;
use axum::body::Body;
use axum::extract::State;
use axum::http::{header, Method, StatusCode, Uri};
use axum::response::{IntoResponse, Response};
use bytes::Bytes;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use tc_config::PluginOverlayStyle;
use tokio::sync::mpsc;

use crate::netutil::{path_percent_decode, query_param};
use crate::overlay::OverlayStreamEvent;
use crate::overlay_subtitles::tokio_stream_util::sse_body;
use crate::server::Server;

/// Optional controller extension to serve plugin overlay assets.
#[async_trait]
pub trait PluginOverlayProvider: Send + Sync {
    async fn get_plugin_overlay_asset(
        &self,
        plugin_uuid: &str,
        asset_path: &str,
    ) -> Result<Option<(String, Vec<u8>)>, String>;
}

/// One dropdown choice inside a plugin widget's style schema.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct PluginOverlaySelectOption {
    pub label: String,
    pub value: String,
}

/// One editable visual setting in a plugin overlay widget's Designer form.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PluginOverlayWidgetField {
    pub key: String,
    pub label: String,
    #[serde(rename = "type")]
    pub field_type: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub section: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub default: Option<Value>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub placeholder: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub help: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub options: Vec<PluginOverlaySelectOption>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub min: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub max: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub step: Option<f64>,
}

/// Plugin-declared OBS overlay widget exposed to Unified Canvas and Style Designer.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PluginOverlayWidget {
    pub key: String,
    pub plugin_uuid: String,
    pub plugin_name: String,
    pub widget_id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub description: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub icon_name: String,
    pub entry_asset: String,
    pub default_x: f64,
    pub default_y: f64,
    pub default_w: f64,
    pub default_h: f64,
    pub min_w: f64,
    pub min_h: f64,
    pub default_visible: bool,
    pub supports_host_theme: bool,
    pub allow_custom_css: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub style_schema: Vec<PluginOverlayWidgetField>,
    pub style: PluginOverlayStyle,
}

/// Delivers widget style settings and resolved TownCrier host CSS variables to overlays.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct PluginOverlayStyleEvent {
    pub plugin_uuid: String,
    pub widget_id: String,
    pub style: PluginOverlayStyle,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub host_theme: BTreeMap<String, String>,
}

/// Optional controller extension to enumerate plugin overlay widgets and persist Designer styles.
pub trait PluginOverlayWidgetProvider: Send + Sync {
    fn list_plugin_overlay_widgets(&self) -> Vec<PluginOverlayWidget>;
    fn get_plugin_overlay_style(&self, plugin_uuid: &str, widget_id: &str) -> PluginOverlayStyle;
    fn save_plugin_overlay_style(
        &self,
        plugin_uuid: &str,
        widget_id: &str,
        style: PluginOverlayStyle,
    ) -> Result<(), String>;
}

/// Canonical config map key for a plugin widget's saved style.
pub fn plugin_overlay_style_storage_key(plugin_uuid: &str, widget_id: &str) -> String {
    format!("{}:{}", plugin_uuid.trim(), widget_id.trim())
}

/// Canonical `UnifiedLayoutJSON` key for a plugin widget slot.
pub fn plugin_widget_layout_key(plugin_uuid: &str, widget_id: &str) -> String {
    format!("plugin:{}:{}", plugin_uuid.trim(), widget_id.trim())
}

/// Reports whether `content_type` (ignoring charset parameters) is allowed for plugin overlay assets.
pub fn is_allowed_overlay_mime(content_type: &str) -> bool {
    let base = content_type
        .split(';')
        .next()
        .unwrap_or("")
        .trim()
        .to_ascii_lowercase();
    matches!(
        base.as_str(),
        "text/html"
            | "text/css"
            | "application/javascript"
            | "text/javascript"
            | "image/png"
            | "image/jpeg"
            | "image/webp"
            | "image/gif"
            | "image/svg+xml"
            | "application/json"
    )
}

/// Validates and cleans a relative plugin overlay asset path, rejecting traversal or null bytes.
pub fn sanitize_overlay_asset_path(raw: &str) -> Option<String> {
    if raw.contains('\0') || raw.contains('\\') {
        return None;
    }
    let trimmed = raw.trim();
    if trimmed.is_empty() || trimmed == "/" {
        return Some("index.html".to_string());
    }
    let mut parts: Vec<&str> = Vec::new();
    for seg in trimmed.split('/') {
        if seg == ".." {
            return None;
        }
        if seg.is_empty() || seg == "." {
            continue;
        }
        parts.push(seg);
    }
    if parts.is_empty() {
        return Some("index.html".to_string());
    }
    Some(parts.join("/"))
}

pub(crate) async fn handle_plugin_routes(
    State(srv): State<Server>,
    method: Method,
    uri: Uri,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }

    // Use raw path and decode after splitting prefix so `%2F` inside asset paths
    // (e.g. `..%2Fsecret`) is preserved and rejected with 400 Bad Request.
    let raw_path = uri.path();
    let Some(rest_raw) = raw_path.strip_prefix("/plugins/") else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let Some(slash) = rest_raw.find('/') else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let plugin_uuid = path_percent_decode(&rest_raw[..slash]).trim().to_string();
    let sub_decoded = path_percent_decode(&rest_raw[slash + 1..]);
    if plugin_uuid.is_empty() || plugin_uuid.contains("..") || plugin_uuid.contains('/') {
        return (StatusCode::BAD_REQUEST, "invalid plugin uuid").into_response();
    }

    let query = uri.query().unwrap_or("");

    if sub_decoded == "events" {
        handle_plugin_overlay_events(srv, &plugin_uuid, query).await
    } else if sub_decoded == "state" {
        handle_plugin_overlay_state(&srv, &plugin_uuid)
    } else if sub_decoded == "widget-style" {
        handle_plugin_overlay_widget_style(&srv, &plugin_uuid, query)
    } else if sub_decoded == "overlay" {
        serve_plugin_overlay_asset(&srv, &plugin_uuid, "index.html", query).await
    } else if let Some(asset) = sub_decoded.strip_prefix("overlay/") {
        serve_plugin_overlay_asset(&srv, &plugin_uuid, asset, query).await
    } else {
        StatusCode::NOT_FOUND.into_response()
    }
}

async fn serve_plugin_overlay_asset(
    srv: &Server,
    plugin_uuid: &str,
    raw_asset: &str,
    query: &str,
) -> Response {
    let Some(clean_asset) = sanitize_overlay_asset_path(raw_asset) else {
        return (StatusCode::BAD_REQUEST, "invalid overlay asset path").into_response();
    };
    let is_html =
        clean_asset == "index.html" || clean_asset.to_ascii_lowercase().ends_with(".html");
    let embedded = query_param(query, "embedded").as_deref() == Some("1");
    if srv.overlay_mode() == "unified" && is_html && !embedded {
        return (
            StatusCode::NOT_FOUND,
            "Individual plugin overlays are disabled in Unified mode",
        )
            .into_response();
    }

    let Some(prov) = srv.ctrl().as_plugin_overlay_provider() else {
        return (
            StatusCode::SERVICE_UNAVAILABLE,
            "plugin overlay provider unavailable",
        )
            .into_response();
    };

    match prov
        .get_plugin_overlay_asset(plugin_uuid, &clean_asset)
        .await
    {
        Err(err) => (StatusCode::BAD_GATEWAY, err).into_response(),
        Ok(None) => StatusCode::NOT_FOUND.into_response(),
        Ok(Some((mut ct, body))) => {
            if ct.trim().is_empty() && is_html {
                ct = "text/html; charset=utf-8".to_string();
            }
            if !is_allowed_overlay_mime(&ct) {
                return (
                    StatusCode::FORBIDDEN,
                    format!("disallowed overlay asset content-type: {ct}"),
                )
                    .into_response();
            }
            let Ok(ct_val) = axum::http::HeaderValue::from_str(&ct) else {
                return (StatusCode::BAD_GATEWAY, "invalid content-type header").into_response();
            };
            (
                StatusCode::OK,
                [
                    (header::CONTENT_TYPE, ct_val),
                    (
                        header::CACHE_CONTROL,
                        axum::http::HeaderValue::from_static("no-store"),
                    ),
                    (
                        header::X_CONTENT_TYPE_OPTIONS,
                        axum::http::HeaderValue::from_static("nosniff"),
                    ),
                ],
                body,
            )
                .into_response()
        }
    }
}

fn resolve_plugin_widget_style(
    srv: &Server,
    plugin_uuid: &str,
    widget_id: &str,
) -> PluginOverlayStyleEvent {
    let mut wid = widget_id.trim().to_string();
    let mut style = PluginOverlayStyle::default();
    if let Some(pw_prov) = srv.ctrl().as_plugin_overlay_widget_provider() {
        if wid.is_empty() {
            for w in pw_prov.list_plugin_overlay_widgets() {
                if w.plugin_uuid == plugin_uuid {
                    wid = w.widget_id;
                    break;
                }
            }
        }
        if !wid.is_empty() {
            style = pw_prov.get_plugin_overlay_style(plugin_uuid, &wid);
        }
    }
    PluginOverlayStyleEvent {
        plugin_uuid: plugin_uuid.to_string(),
        widget_id: wid,
        style,
        host_theme: srv.resolved_host_theme(),
    }
}

fn handle_plugin_overlay_state(srv: &Server, plugin_uuid: &str) -> Response {
    let cached = srv.snapshot_plugin_events(plugin_uuid);
    let mut events = serde_json::Map::with_capacity(cached.len());
    for ev in cached {
        let payload = ev.payload.unwrap_or_else(|| json!({}));
        events.insert(ev.event_name, payload);
    }
    let mut styles = BTreeMap::new();
    if let Some(pw_prov) = srv.ctrl().as_plugin_overlay_widget_provider() {
        for widget in pw_prov.list_plugin_overlay_widgets() {
            if widget.plugin_uuid == plugin_uuid {
                styles.insert(widget.widget_id, widget.style);
            }
        }
    }
    let body = serde_json::to_vec(&json!({
        "events": events,
        "styles": styles,
        "host_theme": srv.resolved_host_theme(),
    }))
    .unwrap_or_default();
    (
        StatusCode::OK,
        [
            (header::CONTENT_TYPE, "application/json"),
            (header::CACHE_CONTROL, "no-store"),
        ],
        body,
    )
        .into_response()
}

fn handle_plugin_overlay_widget_style(srv: &Server, plugin_uuid: &str, query: &str) -> Response {
    let widget_id = query_param(query, "widget").unwrap_or_default();
    let ev = resolve_plugin_widget_style(srv, plugin_uuid, &widget_id);
    let body = serde_json::to_vec(&ev).unwrap_or_default();
    (
        StatusCode::OK,
        [
            (header::CONTENT_TYPE, "application/json"),
            (header::CACHE_CONTROL, "no-store"),
        ],
        body,
    )
        .into_response()
}

async fn handle_plugin_overlay_events(srv: Server, plugin_uuid: &str, query: &str) -> Response {
    let mut stop_rx = srv.stop_receiver();
    if *stop_rx.borrow() {
        return (StatusCode::OK, Body::empty()).into_response();
    }

    let widget_filter = query_param(query, "widget")
        .map(|s| s.trim().to_string())
        .unwrap_or_default();
    let plugin_uuid = plugin_uuid.to_string();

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

        // Replay cached latest payload per event name immediately on connect.
        for cached_ev in srv_task.snapshot_plugin_events(&plugin_uuid) {
            if let Ok(raw) = serde_json::to_string(&cached_ev) {
                let frame = if !cached_ev.event_name.is_empty() {
                    format!("event: {}\ndata: {raw}\n\n", cached_ev.event_name)
                } else {
                    format!("data: {raw}\n\n")
                };
                if out_tx.send(Ok(Bytes::from(frame))).await.is_err() {
                    return;
                }
            }
        }
        if !widget_filter.is_empty() {
            let init_style = resolve_plugin_widget_style(&srv_task, &plugin_uuid, &widget_filter);
            if let Ok(raw_style) = serde_json::to_string(&init_style) {
                let frame = format!("event: style\ndata: {raw_style}\n\n");
                if out_tx.send(Ok(Bytes::from(frame))).await.is_err() {
                    return;
                }
            }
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
                    if out_tx.send(Ok(Bytes::from_static(b": ping\n\n"))).await.is_err() {
                        break;
                    }
                }
                maybe_ev = ev_rx.recv() => {
                    let Some(ev) = maybe_ev else { break; };
                    if ev.kind == "reload" {
                        if out_tx.send(Ok(Bytes::from_static(b"event: reload\ndata: {}\n\n"))).await.is_err() {
                            break;
                        }
                        continue;
                    }
                    if ev.kind == "plugin_style" {
                        if let Some(ps) = &ev.plugin_style {
                            if ps.plugin_uuid == plugin_uuid
                                && (widget_filter.is_empty()
                                    || ps.widget_id.is_empty()
                                    || ps.widget_id == widget_filter)
                            {
                                if let Ok(raw) = serde_json::to_string(ps) {
                                    let frame = format!("event: style\ndata: {raw}\n\n");
                                    if out_tx.send(Ok(Bytes::from(frame))).await.is_err() {
                                        break;
                                    }
                                }
                            }
                        }
                        continue;
                    }
                    if ev.kind != "plugin" {
                        continue;
                    }
                    let Some(p) = &ev.plugin else { continue; };
                    if p.plugin_uuid != plugin_uuid {
                        continue;
                    }
                    if let Ok(raw) = serde_json::to_string(p) {
                        let ev_name = p.event_name.trim();
                        let frame = if !ev_name.is_empty() {
                            format!("event: {ev_name}\ndata: {raw}\n\n")
                        } else {
                            format!("data: {raw}\n\n")
                        };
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
