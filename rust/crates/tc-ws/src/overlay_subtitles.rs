//! Multi-language Voice Subtitles overlay snapshot, style providers, and SSE stream.
//!
//! Ported from Go `internal/ws/overlay_subtitles.go`.

use std::convert::Infallible;
use std::time::Duration;

use axum::body::Body;
use axum::extract::State;
use axum::http::{header, Method, StatusCode};
use axum::response::{IntoResponse, Response};
use bytes::Bytes;
use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use tokio::sync::mpsc;
use tokio_stream_util::sse_body;

use crate::overlay_assets::{overlay_revision, serve_embedded_overlay_html};
use crate::overlay_style::{
    parse_chat_tts_overlay_style, parse_subtitles_overlay_style, ChatTTSOverlayStyle,
};
use crate::server::Server;

/// Single translated or original language row in a multi-language subtitle card.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct SubtitleLine {
    pub lang: String,
    pub label: String,
    pub text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub confirmed_text: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub provisional_text: String,
    #[serde(skip_serializing_if = "is_false")]
    pub is_original: bool,
}

/// Real-time Server-Sent Event pushed to `/api/overlay/subtitles/stream` subscribers.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct SubtitleEvent {
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub id: String,
    #[serde(skip_serializing_if = "is_false")]
    pub is_partial: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timestamp: Option<DateTime<Utc>>,
    #[serde(skip_serializing_if = "is_false")]
    pub speaking: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub source_lang: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub original_text: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub lines: Vec<SubtitleLine>,
}

/// Layout settings, custom CSS, and latest subtitle state for `/overlay/subtitles`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct SubtitleOverlaySnapshot {
    pub position: String,
    pub align: String,
    pub fade_seconds: i32,
    pub scale: i32,
    pub max_lines: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub partial_mode: String,
    pub target_languages: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub custom_css: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub style_json: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub overlay_rev: String,
    pub speaking: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub latest: Option<SubtitleEvent>,
}

/// Optional controller extension for Voice Subtitles config and active state.
pub trait SubtitlesOverlayProvider: Send + Sync {
    fn snapshot_overlay_subtitles(&self) -> SubtitleOverlaySnapshot;
}

/// Optional controller extension to persist Voice Subtitles custom CSS and style JSON.
pub trait SubtitlesStyleProvider: Send + Sync {
    fn get_subtitles_overlay_style(&self) -> (String, String);
    fn save_subtitles_overlay_style(
        &self,
        custom_css: &str,
        style_json: &str,
    ) -> Result<(), String>;
}

fn is_false(b: &bool) -> bool {
    !*b
}

pub(crate) async fn handle_overlay_subtitles(
    State(srv): State<Server>,
    method: Method,
) -> Response {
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
    if !srv.is_subtitles_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Voice Subtitles Overlay is disabled in TownCrier Settings",
        )
            .into_response();
    }
    serve_embedded_overlay_html("subtitles.html")
}

pub(crate) async fn handle_api_overlay_subtitles(
    State(srv): State<Server>,
    method: Method,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.is_subtitles_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Voice Subtitles Overlay is disabled in TownCrier Settings",
        )
            .into_response();
    }

    let mut snap = if let Some(prov) = srv.ctrl().as_subtitles_overlay_provider() {
        prov.snapshot_overlay_subtitles()
    } else {
        SubtitleOverlaySnapshot {
            position: "bottom".to_string(),
            align: "center".to_string(),
            fade_seconds: 10,
            scale: 100,
            max_lines: 2,
            partial_mode: "italic".to_string(),
            target_languages: vec!["en".to_string(), "tl".to_string(), "ja".to_string()],
            ..Default::default()
        }
    };

    if let Some(sub_style_prov) = srv.ctrl().as_subtitles_style_provider() {
        let (sub_css, sub_json) = sub_style_prov.get_subtitles_overlay_style();
        let sub_style = parse_subtitles_overlay_style(&sub_json);
        let global_style = match srv.ctrl().as_overlay_style_provider() {
            Some(sp) => parse_chat_tts_overlay_style(&sp.get_overlay_style().style_json),
            None => ChatTTSOverlayStyle::default(),
        };
        if sub_style.use_global_theme || sub_css.trim().is_empty() {
            snap.custom_css = sub_style.generate_css_with_theme(&global_style);
        } else {
            snap.custom_css = sub_css;
        }
        snap.style_json = sub_json;
    }
    snap.overlay_rev = overlay_revision().to_string();

    let body = serde_json::to_vec(&snap).unwrap_or_default();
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

pub(crate) async fn handle_api_overlay_subtitles_stream(
    State(srv): State<Server>,
    method: Method,
) -> Response {
    if method != Method::GET {
        return (StatusCode::METHOD_NOT_ALLOWED, "method not allowed").into_response();
    }
    if !srv.is_subtitles_overlay_enabled() {
        return (
            StatusCode::NOT_FOUND,
            "OBS Voice Subtitles Overlay is disabled in TownCrier Settings",
        )
            .into_response();
    }

    let mut stop_rx = srv.stop_receiver();
    if *stop_rx.borrow() {
        return (StatusCode::OK, Body::empty()).into_response();
    }

    let (ev_tx, mut ev_rx) = mpsc::channel::<SubtitleEvent>(64);
    let sub_id = srv.add_subtitle_stream_tx(ev_tx);
    let (out_tx, out_rx) = mpsc::channel::<Result<Bytes, Infallible>>(64);

    let srv_task = srv.clone();
    tokio::spawn(async move {
        struct Guard(Server, u64);
        impl Drop for Guard {
            fn drop(&mut self) {
                self.0.remove_subtitle_stream_tx(self.1);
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
                    if !srv_task.is_subtitles_overlay_enabled() {
                        break;
                    }
                    if out_tx.send(Ok(Bytes::from_static(b": ping\n\n"))).await.is_err() {
                        break;
                    }
                }
                maybe_ev = ev_rx.recv() => {
                    let Some(ev) = maybe_ev else { break; };
                    if !srv_task.is_subtitles_overlay_enabled() {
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

pub(crate) mod tokio_stream_util {
    use std::convert::Infallible;
    use std::pin::Pin;
    use std::task::{Context, Poll};

    use axum::body::Body;
    use axum::http::{header, StatusCode};
    use axum::response::{IntoResponse, Response};
    use bytes::Bytes;
    use futures_util::Stream;
    use tokio::sync::mpsc;

    struct RxStream(mpsc::Receiver<Result<Bytes, Infallible>>);

    impl Stream for RxStream {
        type Item = Result<Bytes, Infallible>;
        fn poll_next(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<Option<Self::Item>> {
            self.0.poll_recv(cx)
        }
    }

    pub fn sse_body(rx: mpsc::Receiver<Result<Bytes, Infallible>>) -> Response {
        (
            StatusCode::OK,
            [
                (header::CONTENT_TYPE, "text/event-stream"),
                (header::CACHE_CONTROL, "no-cache"),
                (header::CONNECTION, "keep-alive"),
            ],
            Body::from_stream(RxStream(rx)),
        )
            .into_response()
    }
}
