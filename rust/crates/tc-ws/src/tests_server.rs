use std::sync::Arc;
use std::time::Duration;

use futures_util::{SinkExt, StreamExt};
use parking_lot::Mutex;
use prost::Message;
use reqwest::{redirect::Policy, Client};
use serde_json::json;
use tc_chat::EmoteSpan;
use tc_config::{
    normalize_tts_output_mode, LiveLogPreset, SCROLL_DIRECTION_DOWN, SCROLL_DIRECTION_UP,
    SUMMARY_POSITION_BOTTOM, SUMMARY_POSITION_TOP, TTS_MODE_ALWAYS_ON,
};
use tc_eventlog::{Entry, EventOutcome, QuerySummary};
use tc_proto::control::v1::{
    client_envelope, server_envelope, ClientEnvelope, CycleTtsModeCommand, PanicAction,
    QueueAction, ServerEnvelope, StateSnapshot, TtsOutputMode,
};
use tc_proto::protojson::server_envelope_from_json_bytes;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::http::HeaderValue;
use tokio_tungstenite::tungstenite::Message as WsMessage;

use crate::overlay::*;
use crate::overlay_subtitles::SubtitleEvent;
use crate::server::{mode_to_proto, Controller, Server, SpeakRequest};

type OverlaySubCallback = Arc<dyn Fn(OverlayStreamEvent) + Send + Sync>;

struct MockController {
    inner: Mutex<MockInner>,
}

struct MockInner {
    mode: String,
    idle_timeout: i32,
    panicked: bool,
    paused: bool,
    volume: f32,
    spoken: Vec<SpeakRequest>,
    overlay_subs: Vec<Option<OverlaySubCallback>>,
    overlay_emotes: Vec<EmoteSpan>,
    custom_css: String,
    style_json: String,
    unified_width: i32,
    unified_height: i32,
    unified_layout: String,
    chat_summary_pos: String,
    chat_scroll_dir: String,
    chat_group_msgs: bool,
}

impl MockController {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(MockInner {
                mode: TTS_MODE_ALWAYS_ON.to_string(),
                idle_timeout: 15,
                panicked: false,
                paused: false,
                volume: 1.0,
                spoken: Vec::new(),
                overlay_subs: Vec::new(),
                overlay_emotes: Vec::new(),
                custom_css: String::new(),
                style_json: String::new(),
                unified_width: 0,
                unified_height: 0,
                unified_layout: String::new(),
                chat_summary_pos: String::new(),
                chat_scroll_dir: String::new(),
                chat_group_msgs: false,
            }),
        })
    }

    fn emit_overlay_event(&self, ev: OverlayStreamEvent) {
        let subs: Vec<_> = self
            .inner
            .lock()
            .overlay_subs
            .iter()
            .filter_map(Clone::clone)
            .collect();
        for f in subs {
            f(ev.clone());
        }
    }
}

impl Controller for MockController {
    fn snapshot_state(&self) -> StateSnapshot {
        let st = self.inner.lock();
        StateSnapshot {
            tts_enabled: true,
            output_mode: mode_to_proto(&st.mode) as i32,
            idle_timeout_seconds: st.idle_timeout,
            speaking_active: st.mode == TTS_MODE_ALWAYS_ON,
            paused: st.paused,
            panicked: st.panicked,
            queue_depth: st.spoken.len() as i32,
            volume: st.volume,
            current_voice: "supertonic:f1".to_string(),
            ..Default::default()
        }
    }

    fn set_control_tts_mode(
        &self,
        mode: &str,
        idle_timeout_sec: Option<i32>,
    ) -> Result<(), String> {
        let mut st = self.inner.lock();
        st.mode = normalize_tts_output_mode(mode).to_string();
        if let Some(sec) = idle_timeout_sec {
            if sec > 0 {
                st.idle_timeout = sec;
            }
        }
        Ok(())
    }

    fn cycle_control_tts_mode(&self) -> String {
        let mut st = self.inner.lock();
        st.mode = tc_config::next_tts_output_mode(&st.mode).to_string();
        st.mode.clone()
    }

    fn speak_custom(&self, req: SpeakRequest) -> Result<(), String> {
        self.inner.lock().spoken.push(req);
        Ok(())
    }

    fn execute_panic_action(&self, action: PanicAction) -> Result<(), String> {
        let mut st = self.inner.lock();
        match action {
            PanicAction::Mute => st.panicked = true,
            PanicAction::Clear => st.panicked = false,
            _ => st.panicked = !st.panicked,
        }
        Ok(())
    }

    fn execute_queue_action(&self, action: QueueAction) -> Result<(), String> {
        let mut st = self.inner.lock();
        match action {
            QueueAction::Pause => st.paused = true,
            QueueAction::Resume => st.paused = false,
            _ => {}
        }
        Ok(())
    }

    fn adjust_volume(&self, volume: Option<f32>, delta: Option<f32>) -> Result<(), String> {
        let mut st = self.inner.lock();
        if let Some(v) = volume {
            st.volume = v;
        }
        if let Some(d) = delta {
            st.volume += d;
        }
        Ok(())
    }

    fn as_overlay_provider(&self) -> Option<&dyn OverlayProvider> {
        Some(self)
    }
    fn as_overlay_style_provider(&self) -> Option<&dyn OverlayStyleProvider> {
        Some(self)
    }
    fn as_unified_layout_provider(&self) -> Option<&dyn UnifiedLayoutProvider> {
        Some(self)
    }
    fn as_avatar_provider(&self) -> Option<&dyn AvatarProvider> {
        Some(self)
    }
}

impl OverlayProvider for MockController {
    fn query_overlay_chat(
        &self,
        preset_id: &str,
        _limit: usize,
    ) -> Result<ChatOverlaySnapshot, String> {
        let pid = if preset_id.is_empty() {
            "latest-session"
        } else {
            preset_id
        };
        let st = self.inner.lock();
        Ok(ChatOverlaySnapshot {
            preset: LiveLogPreset {
                id: pid.to_string(),
                name: "Mock Preset".to_string(),
                show_summary: true,
                ..Default::default()
            },
            summary_position: st.chat_summary_pos.clone(),
            scroll_direction: st.chat_scroll_dir.clone(),
            group_messages: st.chat_group_msgs,
            scale: 125,
            entries: vec![Entry {
                id: "ev-1".to_string(),
                platform: "twitch".to_string(),
                user_name: "alice".to_string(),
                display_name: "Alice".to_string(),
                raw_text: "Hello OBS overlay!".to_string(),
                emotes: st.overlay_emotes.clone(),
                outcome: EventOutcome::Spoken,
                spoken: true,
                ..Default::default()
            }],
            summary: QuerySummary {
                total_subs: 3,
                ..Default::default()
            },
            ..Default::default()
        })
    }

    fn subscribe_overlay_chat(
        &self,
        _preset_id: &str,
        callback: Arc<dyn Fn(OverlayStreamEvent) + Send + Sync>,
    ) -> Box<dyn FnOnce() + Send> {
        let mut st = self.inner.lock();
        st.overlay_subs.push(Some(callback));
        let idx = st.overlay_subs.len() - 1;
        drop(st);
        Box::new(move || {
            // Note: tests keep controller alive for server lifetime.
            let _ = idx;
        })
    }
}

impl OverlayStyleProvider for MockController {
    fn get_overlay_style(&self) -> OverlayStyleConfig {
        let st = self.inner.lock();
        OverlayStyleConfig {
            custom_css: st.custom_css.clone(),
            style_json: st.style_json.clone(),
            tts_position: "bottom".to_string(),
            chat_summary_position: st.chat_summary_pos.clone(),
            chat_scroll_direction: st.chat_scroll_dir.clone(),
            chat_group_messages: st.chat_group_msgs,
            unified_width: if st.unified_width > 0 {
                st.unified_width
            } else {
                1920
            },
            unified_height: if st.unified_height > 0 {
                st.unified_height
            } else {
                1080
            },
            unified_layout_json: st.unified_layout.clone(),
            ..Default::default()
        }
    }

    fn save_overlay_style(&self, custom_css: &str, style_json: &str) -> Result<(), String> {
        let mut st = self.inner.lock();
        st.custom_css = custom_css.to_string();
        st.style_json = style_json.to_string();
        Ok(())
    }
}

impl UnifiedLayoutProvider for MockController {
    fn save_unified_layout(
        &self,
        width: i32,
        height: i32,
        layout_json: &str,
    ) -> Result<(), String> {
        let mut st = self.inner.lock();
        let (w, h) = tc_config::normalize_unified_overlay_size(width, height);
        st.unified_width = w;
        st.unified_height = h;
        st.unified_layout = layout_json.to_string();
        Ok(())
    }
}

impl AvatarProvider for MockController {
    fn resolve_user_avatar_url(&self, platform: &str, channel: &str, username: &str) -> String {
        if platform == "twitch" && username.eq_ignore_ascii_case("alice") {
            return "https://cdn.test/twitch-alice.png".to_string();
        }
        if platform == "kick"
            && channel.eq_ignore_ascii_case("chan")
            && username.eq_ignore_ascii_case("bob")
        {
            return "https://cdn.test/kick-bob.png".to_string();
        }
        String::new()
    }
}

#[tokio::test]
async fn server_dual_mode_protobuf_and_json_websocket() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let addr = srv.addr();

    let (mut proto_ws, _) =
        tokio_tungstenite::connect_async(format!("ws://{addr}/ws?format=protobuf"))
            .await
            .expect("connect proto ws");

    let init_msg = proto_ws.next().await.expect("init").expect("ok");
    let WsMessage::Binary(init_bytes) = init_msg else {
        panic!("expected binary frame for ?format=protobuf");
    };
    let init_env = ServerEnvelope::decode(init_bytes.as_ref()).expect("decode init");
    assert!(init_env.ok);
    match init_env.payload {
        Some(server_envelope::Payload::State(st)) => {
            assert_eq!(st.output_mode, TtsOutputMode::AlwaysOn as i32);
        }
        other => panic!("unexpected payload: {other:?}"),
    }

    let (mut json_ws, _) = tokio_tungstenite::connect_async(format!("ws://{addr}/ws"))
        .await
        .expect("connect json ws");
    let json_init = json_ws.next().await.expect("json init").expect("ok");
    assert!(matches!(json_init, WsMessage::Text(_)));

    let cycle_req = ClientEnvelope {
        request_id: "req-1".to_string(),
        command: Some(client_envelope::Command::CycleTtsMode(
            CycleTtsModeCommand {},
        )),
    }
    .encode_to_vec();
    proto_ws
        .send(WsMessage::Binary(cycle_req.into()))
        .await
        .expect("send cycle");

    let resp_msg = proto_ws.next().await.expect("resp").expect("ok");
    let WsMessage::Binary(resp_bytes) = resp_msg else {
        panic!("expected binary response");
    };
    let resp_env = ServerEnvelope::decode(resp_bytes.as_ref()).expect("decode resp");
    assert_eq!(resp_env.request_id, "req-1");
    match resp_env.payload {
        Some(server_envelope::Payload::State(st)) => {
            assert_eq!(st.output_mode, TtsOutputMode::AutoIdle as i32);
        }
        other => panic!("unexpected resp payload: {other:?}"),
    }

    let bcast_msg = json_ws.next().await.expect("bcast").expect("ok");
    let WsMessage::Text(bcast_text) = bcast_msg else {
        panic!("expected text broadcast");
    };
    let bcast_env =
        server_envelope_from_json_bytes(bcast_text.as_bytes()).expect("decode protojson");
    match bcast_env.payload {
        Some(server_envelope::Payload::State(st)) => {
            assert_eq!(st.output_mode, TtsOutputMode::AutoIdle as i32);
        }
        other => panic!("unexpected bcast payload: {other:?}"),
    }

    let speak_json = r#"{"request_id":"json-speak-1","action":"speak","text":"Hello from Streamer.bot","voice_id":"af_bella","speed":1.1}"#;
    json_ws
        .send(WsMessage::Text(speak_json.into()))
        .await
        .expect("send json speak");
    let speak_resp = json_ws.next().await.expect("speak resp").expect("ok");
    let WsMessage::Text(speak_text) = speak_resp else {
        panic!("expected text resp");
    };
    assert!(speak_text.contains("json-speak-1"));

    srv.stop().await;
}

#[tokio::test]
async fn server_http_rest_and_auth() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl.clone());
    srv.start("127.0.0.1", 0, "secret-token-123")
        .await
        .expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    assert_eq!(
        client
            .get(format!("{base}/api/status"))
            .send()
            .await
            .expect("unauth")
            .status(),
        401
    );

    assert_eq!(
        client
            .get(format!("{base}/api/status"))
            .bearer_auth("secret-token-123")
            .send()
            .await
            .expect("auth")
            .status(),
        200
    );

    let mode_resp = client
        .post(format!("{base}/api/mode?token=secret-token-123"))
        .json(&json!({"mode": "always_off", "idle_timeout_seconds": 30}))
        .send()
        .await
        .expect("mode");
    assert_eq!(mode_resp.status(), 200);
    let snap = ctrl.snapshot_state();
    assert_eq!(snap.output_mode, TtsOutputMode::AlwaysOff as i32);
    assert_eq!(snap.idle_timeout_seconds, 30);

    let vol_resp = client
        .post(format!("{base}/api/volume?token=secret-token-123"))
        .json(&json!({"delta": -0.25}))
        .send()
        .await
        .expect("vol");
    assert_eq!(vol_resp.status(), 200);
    let v = ctrl.snapshot_state().volume;
    assert!((v - 0.75).abs() < 0.01, "volume={v}");

    srv.stop().await;
}

#[tokio::test]
async fn server_overlay_endpoints_and_feature_gating() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl.clone());
    srv.set_overlay_mode("individual");
    srv.set_features(false, true, false);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let tts_resp = client
        .get(format!("{base}/overlay/tts"))
        .send()
        .await
        .expect("tts");
    assert_eq!(tts_resp.status(), 200);
    let tts_html = tts_resp.text().await.expect("body");
    assert!(tts_html.contains("TownCrier — Now Speaking Overlay"));
    for want in [
        "--font-scale: 1;",
        "--card-radius: 14px;",
        "font-size: calc(16px * var(--font-scale));",
        "border-radius: var(--card-radius);",
        "font-size: 0.72em;",
        "font-size: 1.02em;",
        "font-size: 0.74em;",
        "font-size: 1.22em;",
        r#"<style id="baseOverlayScale"></style>"#,
        r#"<style id="customOverlayCSS"></style>"#,
    ] {
        assert!(tts_html.contains(want), "tts.html missing {want}");
    }
    assert!(
        tts_html.find(r#"<style id="baseOverlayScale"></style>"#)
            < tts_html.find(r#"<style id="customOverlayCSS"></style>"#)
    );

    assert_eq!(
        client
            .get(format!("{base}/overlay/chat"))
            .send()
            .await
            .expect("chat disabled")
            .status(),
        404
    );
    assert_eq!(
        client
            .get(format!("{base}/api/status"))
            .send()
            .await
            .expect("ctrl disabled")
            .status(),
        403
    );

    // WebSocket works read-only when TTSOverlayEnabled=true
    let (mut ws, _) = tokio_tungstenite::connect_async(format!("ws://{}/ws", srv.addr()))
        .await
        .expect("ws connect");
    let _ = ws.next().await.expect("init");
    ws.send(WsMessage::Text(
        r#"{"request_id":"ro-1","action":"speak","text":"Should be rejected"}"#.into(),
    ))
    .await
    .expect("send speak");
    let ro = ws.next().await.expect("ro resp").expect("ok");
    let WsMessage::Text(ro_txt) = ro else {
        panic!("expected text");
    };
    assert!(ro_txt
        .to_lowercase()
        .contains("external control api is disabled"));

    // Enable chat overlay
    srv.set_features(false, true, true);
    let chat_html = client
        .get(format!("{base}/overlay/chat"))
        .send()
        .await
        .expect("chat html")
        .text()
        .await
        .expect("body");
    assert!(chat_html.contains("TownCrier — Live Chat Overlay"));
    for want in [
        "chat_reload",
        "session_id",
        "fade_seconds",
        "fading",
        r#"<style id="baseOverlayScale"></style>"#,
        r#"<style id="customOverlayCSS"></style>"#,
        "removeProperty('--font-scale')",
    ] {
        assert!(chat_html.contains(want), "chat.html missing {want}");
    }
    assert!(
        chat_html.find(r#"<style id="baseOverlayScale"></style>"#)
            < chat_html.find(r#"<style id="customOverlayCSS"></style>"#)
    );

    let snap: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat?preset=twitch-alerts"))
        .send()
        .await
        .expect("snap")
        .json()
        .await
        .expect("json");
    assert_eq!(snap.preset.id, "latest-session");
    assert_eq!(snap.entries.len(), 1);
    assert_eq!(snap.entries[0].raw_text, "Hello OBS overlay!");

    let snap_no_sum: ChatOverlaySnapshot = client
        .get(format!(
            "{base}/api/overlay/chat?preset=twitch-alerts&summary=0"
        ))
        .send()
        .await
        .expect("snap no sum")
        .json()
        .await
        .expect("json");
    assert!(!snap_no_sum.show_summary);
    assert!(!snap_no_sum.preset.show_summary);

    let snap_with_sum: ChatOverlaySnapshot = client
        .get(format!(
            "{base}/api/overlay/chat?preset=twitch-alerts&summary=1"
        ))
        .send()
        .await
        .expect("snap sum")
        .json()
        .await
        .expect("json");
    assert!(snap_with_sum.show_summary);
    assert!(snap_with_sum.preset.show_summary);

    // SSE /api/overlay/stream
    let sse_resp = client
        .get(format!("{base}/api/overlay/stream?preset=latest-session"))
        .send()
        .await
        .expect("sse");
    let mut stream = sse_resp.bytes_stream();
    let _ = stream.next().await; // connected
    let c2 = ctrl.clone();
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(30)).await;
        c2.emit_overlay_event(OverlayStreamEvent {
            kind: "append".to_string(),
            entry: Some(Entry {
                id: "ev-sse-1".to_string(),
                platform: "youtube".to_string(),
                user_name: "bob".to_string(),
                raw_text: "Live via SSE!".to_string(),
                ..Default::default()
            }),
            ..Default::default()
        });
    });
    let mut got_data = String::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = stream.next().await {
            got_data.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
            if got_data.contains("Live via SSE!") {
                break;
            }
        }
    })
    .await
    .expect("timeout sse");
    assert!(got_data.contains("Live via SSE!"));

    // Unified preview & designer
    srv.set_overlay_mode("unified");
    let body_preview = client
        .get(format!("{base}/overlay/preview"))
        .send()
        .await
        .expect("preview")
        .text()
        .await
        .expect("body");
    assert!(body_preview.contains("Live Overlay Preview"));
    for want in [
        r#"data-bg="checker""#,
        r#"data-bg="dark""#,
        r#"data-bg="light""#,
        "unifiedPreviewFrame",
        "q.set('preview', '1')",
        "fitFrame",
        "tc:unified:meta",
        "tc:overlay:close",
        "beforeunload",
        "pagehide",
    ] {
        assert!(body_preview.contains(want), "preview missing {want}");
    }
    assert!(!body_preview.contains("new EventSource"));

    let uni_prev = client
        .get(format!("{base}/overlay?preview=1"))
        .send()
        .await
        .expect("uni preview")
        .text()
        .await
        .expect("body");
    for want in [
        "renderPreviewDummyData",
        "StreamerFan42",
        "NightOwl",
        "Carlos_MX",
        "PixelHero",
        "se.finished",
        "se.text",
        "beforeunload",
        "pagehide",
        "closeAllStreams",
        "tc:unified:meta",
        "tc:overlay:close",
        "applyPluginStyleMsg",
    ] {
        assert!(uni_prev.contains(want), "unified?preview=1 missing {want}");
    }
    for bad in ["se.started", "se.spokenText"] {
        assert!(!uni_prev.contains(bad), "unexpected {bad}");
    }

    assert_eq!(
        client
            .get(format!("{base}/overlay/designer"))
            .send()
            .await
            .expect("designer off")
            .status(),
        404
    );

    srv.set_overlay_designer_enabled(true);
    let des_body = client
        .get(format!("{base}/overlay/designer"))
        .send()
        .await
        .expect("designer on")
        .text()
        .await
        .expect("body");
    assert!(des_body.contains("OBS Overlay Style Designer"));

    assert_eq!(
        client
            .post(format!("{base}/api/overlay/style"))
            .json(&json!({
                "custom_css": ".plat-badge{display:none!important;}",
                "style_json": r#"{"showPlatBadge":false}"#
            }))
            .send()
            .await
            .expect("save style")
            .status(),
        200
    );
    let got_style: OverlayStyleConfig = client
        .get(format!("{base}/api/overlay/style"))
        .send()
        .await
        .expect("get style")
        .json()
        .await
        .expect("json");
    assert_eq!(got_style.custom_css, ".plat-badge{display:none!important;}");

    srv.stop().await;
}

#[tokio::test]
async fn server_subtitles_overlay_and_sse() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl);
    srv.set_overlay_mode("individual");
    srv.set_features(false, false, false);
    srv.set_subtitles_overlay_enabled(true);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let sub_html = client
        .get(format!("{base}/overlay/subtitles"))
        .send()
        .await
        .expect("sub")
        .text()
        .await
        .expect("body");
    assert!(sub_html.contains("TownCrier — Multi-Language Voice Subtitles"));

    assert_eq!(
        client
            .get(format!("{base}/overlay/preview?target=subtitles"))
            .send()
            .await
            .expect("preview sub")
            .status(),
        200
    );
    srv.set_overlay_designer_enabled(true);
    assert_eq!(
        client
            .get(format!("{base}/overlay/designer"))
            .send()
            .await
            .expect("designer")
            .status(),
        200
    );

    let raw_snap = client
        .get(format!("{base}/api/overlay/subtitles"))
        .send()
        .await
        .expect("snap")
        .text()
        .await
        .expect("body");
    assert!(raw_snap.contains(r#""max_lines":2"#));
    let snap: crate::overlay_subtitles::SubtitleOverlaySnapshot =
        serde_json::from_str(&raw_snap).expect("decode");
    assert_eq!(snap.position, "bottom");
    assert_eq!(snap.max_lines, 2);
    assert_eq!(snap.partial_mode, "italic");
    assert!(!snap.overlay_rev.is_empty());
    assert_eq!(snap.target_languages, vec!["en", "tl", "ja"]);

    let sse_resp = client
        .get(format!("{base}/api/overlay/subtitles/stream"))
        .send()
        .await
        .expect("sub sse");
    let mut sub_stream = sse_resp.bytes_stream();
    let _ = sub_stream.next().await;

    let s2 = srv.clone();
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(40)).await;
        s2.broadcast_subtitle_event(SubtitleEvent {
            kind: "subtitle".to_string(),
            id: "sub-1".to_string(),
            is_partial: true,
            source_lang: "tl".to_string(),
            original_text: "Magandang gabi po!".to_string(),
            lines: vec![
                crate::overlay_subtitles::SubtitleLine {
                    lang: "tl".to_string(),
                    label: "FIL".to_string(),
                    text: "Magandang gabi po!".to_string(),
                    is_original: true,
                    ..Default::default()
                },
                crate::overlay_subtitles::SubtitleLine {
                    lang: "ja".to_string(),
                    label: "JA".to_string(),
                    text: "こんばんは！".to_string(),
                    ..Default::default()
                },
                crate::overlay_subtitles::SubtitleLine {
                    lang: "en".to_string(),
                    label: "EN".to_string(),
                    text: "Good evening!".to_string(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        });
    });

    let mut got_sse = String::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = sub_stream.next().await {
            got_sse.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
            if got_sse.contains("Good evening!") {
                break;
            }
        }
    })
    .await
    .expect("timeout sub sse");
    assert!(got_sse.contains("こんばんは！"));
    assert!(got_sse.contains(r#""is_partial":true"#));

    srv.set_overlay_mode("unified");
    let uni_body = client
        .get(format!("{base}/overlay"))
        .send()
        .await
        .expect("uni")
        .text()
        .await
        .expect("body");
    for want in [
        "TownCrier — Unified OBS Canvas Overlay",
        "--sub-text-align",
        "style.zIndex",
        "isolation: isolate",
        "/api/overlay/events",
        "ensureUnifiedReloadStream",
    ] {
        assert!(uni_body.contains(want), "unified.html missing {want}");
    }

    let des_body = client
        .get(format!("{base}/overlay/designer"))
        .send()
        .await
        .expect("designer")
        .text()
        .await
        .expect("body");
    for want in [
        "subTextOutline",
        "subOutlineColor",
        "subTextAlign",
        "subOverflowMode",
        "subOverflowDir",
        "subPartialMode",
        "provisional-tail",
        "confirmed",
        "subEdgeFade",
        "subPreviewHint",
        "tcPartialShimmer",
        "tcGarblePulse",
        "subShowCardBg",
        "hide_card_borders",
        "guideCenterX",
        "uniWidgetList",
        "uni-drag-handle",
        "style.zIndex",
        "z-index: 10000",
    ] {
        assert!(des_body.contains(want), "designer.html missing {want}");
    }

    srv.set_overlay_mode("individual");
    let sub_html2 = client
        .get(format!("{base}/overlay/subtitles"))
        .send()
        .await
        .expect("sub2")
        .text()
        .await
        .expect("body");
    for want in [
        "partial-blocks",
        "partial-garbled",
        "provisional-tail",
        "confirmed_text",
        "provisional_text",
        "overlay_rev",
        "rollingUtts",
        "fade-top",
        "fade-bottom",
        "tcPartialShimmer",
        "tcGarblePulse",
        "line-clamped",
        "--sub-max-lines",
        "max_lines",
        "updateLangEdgeFade",
    ] {
        assert!(sub_html2.contains(want), "subtitles.html missing {want}");
    }

    let ev_resp = client
        .get(format!("{base}/api/overlay/events"))
        .send()
        .await
        .expect("events sse");
    assert_eq!(ev_resp.status(), 200);
    let mut ev_stream = ev_resp.bytes_stream();
    let conn = ev_stream.next().await.expect("conn").expect("ok");
    assert!(String::from_utf8_lossy(&conn).contains(": connected"));

    let unified_layout = r#"{"tts":{"x":24,"y":4,"w":52,"h":16,"z":3,"scale":100,"visible":true},"chat":{"x":2,"y":36,"w":28,"h":60,"z":1,"scale":100,"visible":true},"subtitles":{"x":22,"y":74,"w":56,"h":22,"z":2,"scale":100,"visible":true}}"#;
    let save_resp = client
        .post(format!("{base}/api/overlay/style"))
        .json(&json!({
            "target": "unified",
            "unified_width": 1920,
            "unified_height": 1080,
            "unified_layout_json": unified_layout
        }))
        .send()
        .await
        .expect("save uni");
    assert_eq!(save_resp.status(), 200);

    let mut ev_buf = String::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = ev_stream.next().await {
            ev_buf.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
            if ev_buf.contains("event: reload") {
                break;
            }
        }
    })
    .await
    .expect("timeout reload");
    assert!(ev_buf.contains("event: reload"));

    let got_uni: OverlayStyleConfig = client
        .get(format!("{base}/api/overlay/style"))
        .send()
        .await
        .expect("get uni")
        .json()
        .await
        .expect("json");
    assert_eq!(got_uni.unified_layout_json, unified_layout);
    assert!(!got_uni.overlay_rev.is_empty());

    srv.set_subtitles_overlay_enabled(false);
    for route in ["/overlay/subtitles", "/overlay/preview"] {
        assert_eq!(
            client
                .get(format!("{base}{route}"))
                .send()
                .await
                .expect("disabled")
                .status(),
            404
        );
    }

    srv.stop().await;
}

#[tokio::test]
async fn overlay_emote_and_cheermote_support() {
    let ctrl = MockController::new();
    ctrl.inner.lock().overlay_emotes = vec![EmoteSpan {
        start: 6,
        end: 14,
        id: "cheermote:cheer".to_string(),
        name: "Cheer100".to_string(),
        url: "https://d3aqoihi2n8ty8.cloudfront.net/actions/cheer/dark/animated/100/2.gif"
            .to_string(),
        bits: 100,
        color: "#9c3ee8".to_string(),
        owner_id: String::new(),
    }];

    let srv = Server::new(ctrl);
    srv.set_features(false, true, true);
    srv.set_subtitles_overlay_enabled(true);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    for (route, mode) in [("/overlay/chat", "individual"), ("/overlay", "unified")] {
        srv.set_overlay_mode(mode);
        let resp = client
            .get(format!("{base}{route}"))
            .send()
            .await
            .expect("req");
        assert_eq!(resp.status(), 200);
        let body = resp.text().await.expect("body");
        for want in [
            "/overlay/assets/emotes.js",
            "TownCrierOverlay.appendChatMessage",
            "cheermote-bits",
        ] {
            assert!(body.contains(want), "{route} missing {want}");
        }
    }

    srv.set_auth_token("test-overlay-secret");
    let asset = client
        .get(format!("{base}/overlay/assets/emotes.js"))
        .send()
        .await
        .expect("asset");
    assert_eq!(asset.status(), 200);
    assert!(asset
        .headers()
        .get("content-type")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .contains("application/javascript"));
    let asset_body = asset.text().await.expect("body");
    for want in [
        "TownCrierEmotes",
        "Array.from(",
        "buildEmoteNode",
        "TownCrierEmotes.renderTextWithEmotes",
        "TownCrierEmotes.renderTranslatedWithEmotes",
    ] {
        assert!(asset_body.contains(want), "emotes.js missing {want}");
    }

    assert_eq!(
        client
            .get(format!("{base}/overlay/assets/chat.html"))
            .send()
            .await
            .expect("html asset")
            .status(),
        404
    );
    srv.set_auth_token("");

    let prev = client
        .get(format!("{base}/overlay?preview=1"))
        .send()
        .await
        .expect("prev")
        .text()
        .await
        .expect("body");
    assert!(prev.contains("cheermote-bits"));
    assert!(prev.contains("Cheer100"));
    assert!(prev.contains("appendChatEntry"));

    srv.set_overlay_designer_enabled(true);
    let des = client
        .get(format!("{base}/overlay/designer"))
        .send()
        .await
        .expect("des")
        .text()
        .await
        .expect("body");
    assert!(des.contains("cheermote-bits"));
    assert!(des.contains(r#"class="emote""#));

    let snap: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat"))
        .send()
        .await
        .expect("snap")
        .json()
        .await
        .expect("json");
    assert_eq!(snap.entries[0].emotes[0].bits, 100);
    assert_eq!(snap.entries[0].emotes[0].color, "#9c3ee8");

    srv.stop().await;
}

#[tokio::test]
async fn server_wildcard_bind_addr_and_loopback_reachability() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl);
    srv.start("0.0.0.0", 0, "").await.expect("start 0.0.0.0");
    let port = srv.port();
    assert!(port > 0);
    assert_eq!(srv.addr(), format!("0.0.0.0:{port}"));
    assert!(srv.matches_config("0.0.0.0", port));
    assert!(srv.matches_config("0.0.0.0", 0));
    assert!(srv.is_loopback_bound());

    let res = Client::new()
        .get(format!("http://127.0.0.1:{port}/api/status"))
        .send()
        .await
        .expect("loopback status");
    assert_eq!(res.status(), 200);

    srv.stop().await;
}

#[tokio::test]
async fn server_last_error_recorded_and_cleared() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl);
    assert!(srv.start("203.0.113.1", 0, "").await.is_err());
    assert!(!srv.last_error().is_empty());
    assert!(!srv.is_running());

    srv.start("127.0.0.1", 0, "").await.expect("recover");
    assert!(srv.last_error().is_empty());
    srv.stop().await;
}

#[tokio::test]
async fn with_loopback_only_guard() {
    assert!(crate::netutil::is_loopback_remote_addr("127.0.0.1:54321"));
    assert!(crate::netutil::is_loopback_remote_addr("[::1]:54321"));
    assert!(!crate::netutil::is_loopback_remote_addr(
        "192.168.1.99:54321"
    ));
    assert!(!crate::netutil::is_loopback_remote_addr(""));

    use axum::body::Body;
    use axum::http::{Request, StatusCode};
    use axum::routing::get;
    use axum::Router;
    use tower::ServiceExt;

    let srv = Server::new(MockController::new());
    let app = Router::new()
        .route("/debug/pprof/", get(|| async { StatusCode::OK }))
        .layer(axum::middleware::from_fn_with_state(
            srv.clone(),
            crate::server::loopback_only_middleware,
        ));

    for addr in ["127.0.0.1:54321", "[::1]:54321"] {
        let mut req = Request::builder()
            .uri("/debug/pprof/")
            .body(Body::empty())
            .expect("req");
        req.extensions_mut().insert(axum::extract::ConnectInfo(
            addr.parse::<std::net::SocketAddr>().expect("sock"),
        ));
        let resp = app.clone().oneshot(req).await.expect("resp");
        assert_eq!(resp.status(), StatusCode::OK, "addr={addr}");
    }

    let mut req_remote = Request::builder()
        .uri("/debug/pprof/")
        .body(Body::empty())
        .expect("req");
    req_remote
        .extensions_mut()
        .insert(axum::extract::ConnectInfo(
            "192.168.1.99:54321"
                .parse::<std::net::SocketAddr>()
                .expect("sock"),
        ));
    let resp = app.clone().oneshot(req_remote).await.expect("resp");
    assert_eq!(resp.status(), StatusCode::FORBIDDEN);

    let req_empty = Request::builder()
        .uri("/debug/pprof/")
        .body(Body::empty())
        .expect("req");
    let resp = app.oneshot(req_empty).await.expect("resp");
    assert_eq!(resp.status(), StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn broadcast_overlay_chat_reload_targets_chat_stream_only() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl);
    srv.set_features(false, false, true);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let chat_resp = client
        .get(format!("{base}/api/overlay/stream"))
        .send()
        .await
        .expect("chat sse");
    let mut chat_stream = chat_resp.bytes_stream();
    let c0 = chat_stream.next().await.expect("c0").expect("ok");
    assert!(String::from_utf8_lossy(&c0).contains(": connected"));

    let ev_resp = client
        .get(format!("{base}/api/overlay/events"))
        .send()
        .await
        .expect("ev sse");
    let mut ev_stream = ev_resp.bytes_stream();
    let e0 = ev_stream.next().await.expect("e0").expect("ok");
    assert!(String::from_utf8_lossy(&e0).contains(": connected"));

    let uni_body = client
        .get(format!("{base}/overlay"))
        .send()
        .await
        .expect("uni")
        .text()
        .await
        .expect("body");
    for want in [
        "chat_reload",
        "session_id",
        "fade_seconds",
        "#widgetChat .msg.fading",
    ] {
        assert!(uni_body.contains(want), "unified missing {want}");
    }

    srv.broadcast_overlay_chat_reload(42);

    let mut chat_buf = String::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = chat_stream.next().await {
            chat_buf.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
            if chat_buf.contains("chat_reload") {
                break;
            }
        }
    })
    .await
    .expect("timeout chat_reload");
    let data = chat_buf
        .lines()
        .find_map(|l| l.strip_prefix("data: "))
        .expect("data line");
    let ev: OverlayStreamEvent = serde_json::from_str(data).expect("parse");
    assert_eq!(ev.kind, "chat_reload");
    assert_eq!(ev.session_id, 42);

    let unexpected = tokio::time::timeout(Duration::from_millis(150), ev_stream.next()).await;
    assert!(
        unexpected.is_err(),
        "events stream should not receive chat_reload"
    );

    srv.stop().await;
}

#[tokio::test]
async fn overlay_avatar_endpoint_tiktok_likes_stream_and_query_overrides() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl);
    srv.set_overlay_mode("individual");
    srv.set_features(false, false, true);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());

    let no_redir = Client::builder()
        .redirect(Policy::none())
        .build()
        .expect("client");

    let hit = no_redir
        .get(format!(
            "{base}/api/overlay/avatar?platform=twitch&user=alice"
        ))
        .send()
        .await
        .expect("hit");
    assert_eq!(hit.status(), 302);
    assert_eq!(
        hit.headers().get("location").and_then(|v| v.to_str().ok()),
        Some("https://cdn.test/twitch-alice.png")
    );
    assert!(hit
        .headers()
        .get("cache-control")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .contains("max-age=3600"));

    assert_eq!(
        no_redir
            .get(format!(
                "{base}/api/overlay/avatar?platform=twitch&user=nobody"
            ))
            .send()
            .await
            .expect("miss")
            .status(),
        404
    );
    assert_eq!(
        no_redir
            .get(format!(
                "{base}/api/overlay/avatar?platform=youtube&user=alice"
            ))
            .send()
            .await
            .expect("bad plat")
            .status(),
        404
    );

    let snap_on: ChatOverlaySnapshot = no_redir
        .get(format!("{base}/api/overlay/chat?likes=1&likes_feed=1"))
        .send()
        .await
        .expect("on")
        .json()
        .await
        .expect("json");
    assert!(snap_on.show_tiktok_likes_counter && snap_on.show_tiktok_likes_feed);

    let snap_off: ChatOverlaySnapshot = no_redir
        .get(format!("{base}/api/overlay/chat?likes=0&likes_feed=0"))
        .send()
        .await
        .expect("off")
        .json()
        .await
        .expect("json");
    assert!(!snap_off.show_tiktok_likes_counter && !snap_off.show_tiktok_likes_feed);

    let sse = no_redir
        .get(format!("{base}/api/overlay/stream"))
        .send()
        .await
        .expect("sse");
    let mut stream = sse.bytes_stream();
    let _ = stream.next().await;
    srv.broadcast_overlay_tiktok_likes("creator", 1234);

    let mut buf = String::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = stream.next().await {
            buf.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
            if buf.contains("tiktok_likes") {
                break;
            }
        }
    })
    .await
    .expect("timeout likes");
    let data = buf
        .lines()
        .find_map(|l| l.strip_prefix("data: "))
        .expect("data");
    let ev: OverlayStreamEvent = serde_json::from_str(data).expect("parse");
    let likes = ev.tiktok_likes.expect("likes");
    assert_eq!(ev.kind, "tiktok_likes");
    assert_eq!(likes.channel, "creator");
    assert_eq!(likes.total, 1234);

    srv.stop().await;
}

#[tokio::test]
async fn overlay_chat_summary_position_and_scroll_direction() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl.clone());
    srv.set_overlay_mode("individual");
    srv.set_features(false, false, true);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let snap_def: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat"))
        .send()
        .await
        .expect("def")
        .json()
        .await
        .expect("json");
    assert_eq!(snap_def.summary_position, SUMMARY_POSITION_BOTTOM);
    assert_eq!(snap_def.scroll_direction, SCROLL_DIRECTION_UP);

    let style_def: OverlayStyleConfig = client
        .get(format!("{base}/api/overlay/style"))
        .send()
        .await
        .expect("style def")
        .json()
        .await
        .expect("json");
    assert_eq!(style_def.chat_summary_position, SUMMARY_POSITION_BOTTOM);
    assert_eq!(style_def.chat_scroll_direction, SCROLL_DIRECTION_UP);

    {
        let mut st = ctrl.inner.lock();
        st.chat_summary_pos = SUMMARY_POSITION_TOP.to_string();
        st.chat_scroll_dir = SCROLL_DIRECTION_DOWN.to_string();
    }

    let snap_cfg: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat"))
        .send()
        .await
        .expect("cfg")
        .json()
        .await
        .expect("json");
    assert_eq!(snap_cfg.summary_position, SUMMARY_POSITION_TOP);
    assert_eq!(snap_cfg.scroll_direction, SCROLL_DIRECTION_DOWN);

    let style_cfg: OverlayStyleConfig = client
        .get(format!("{base}/api/overlay/style"))
        .send()
        .await
        .expect("style cfg")
        .json()
        .await
        .expect("json");
    assert_eq!(style_cfg.chat_summary_position, SUMMARY_POSITION_TOP);
    assert_eq!(style_cfg.chat_scroll_direction, SCROLL_DIRECTION_DOWN);

    let ov1: ChatOverlaySnapshot = client
        .get(format!(
            "{base}/api/overlay/chat?summary_pos=bottom&scroll=up"
        ))
        .send()
        .await
        .expect("ov1")
        .json()
        .await
        .expect("json");
    assert_eq!(ov1.summary_position, SUMMARY_POSITION_BOTTOM);
    assert_eq!(ov1.scroll_direction, SCROLL_DIRECTION_UP);

    {
        let mut st = ctrl.inner.lock();
        st.chat_summary_pos.clear();
        st.chat_scroll_dir.clear();
    }

    let ov2: ChatOverlaySnapshot = client
        .get(format!(
            "{base}/api/overlay/chat?summary_pos=top&scroll=down"
        ))
        .send()
        .await
        .expect("ov2")
        .json()
        .await
        .expect("json");
    assert_eq!(ov2.summary_position, SUMMARY_POSITION_TOP);
    assert_eq!(ov2.scroll_direction, SCROLL_DIRECTION_DOWN);

    srv.stop().await;
}

#[tokio::test]
async fn overlay_chat_group_messages() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl.clone());
    srv.set_overlay_mode("individual");
    srv.set_features(false, true, true);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let snap_def: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat"))
        .send()
        .await
        .expect("def")
        .json()
        .await
        .expect("json");
    assert!(!snap_def.group_messages);

    let style_def: OverlayStyleConfig = client
        .get(format!("{base}/api/overlay/style"))
        .send()
        .await
        .expect("style def")
        .json()
        .await
        .expect("json");
    assert!(!style_def.chat_group_messages);

    ctrl.inner.lock().chat_group_msgs = true;
    let snap_cfg: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat"))
        .send()
        .await
        .expect("cfg")
        .json()
        .await
        .expect("json");
    assert!(snap_cfg.group_messages);
    let style_cfg: OverlayStyleConfig = client
        .get(format!("{base}/api/overlay/style"))
        .send()
        .await
        .expect("style cfg")
        .json()
        .await
        .expect("json");
    assert!(style_cfg.chat_group_messages);

    let off: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat?group=0"))
        .send()
        .await
        .expect("off")
        .json()
        .await
        .expect("json");
    assert!(!off.group_messages);

    ctrl.inner.lock().chat_group_msgs = false;
    let on: ChatOverlaySnapshot = client
        .get(format!("{base}/api/overlay/chat?group=1"))
        .send()
        .await
        .expect("on")
        .json()
        .await
        .expect("json");
    assert!(on.group_messages);

    for (route, mode, wants) in [
        (
            "/overlay/chat",
            "individual",
            vec!["appendChatMessage", "groupMessages", ".msg-line"],
        ),
        (
            "/overlay",
            "unified",
            vec![
                "appendChatMessage",
                "chatGroupMessages",
                "#widgetChat .msg-line",
            ],
        ),
        (
            "/overlay/assets/emotes.js",
            "unified",
            vec![
                "chatGroupKey",
                "appendChatMessage",
                "msg-grouped",
                "msg-line",
            ],
        ),
    ] {
        srv.set_overlay_mode(mode);
        let body = client
            .get(format!("{base}{route}"))
            .send()
            .await
            .expect("req")
            .text()
            .await
            .expect("body");
        for w in wants {
            assert!(body.contains(w), "{route} missing {w}");
        }
    }

    srv.stop().await;
}

#[tokio::test]
async fn cors_and_origin_hardening() {
    let ctrl = MockController::new();
    let srv = Server::new(ctrl);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let ws_url = format!("ws://{}/ws", srv.addr());
    let client = Client::new();

    let evil = client
        .get(format!("{base}/api/status"))
        .header("Origin", "https://evil.example.com")
        .send()
        .await
        .expect("evil");
    assert_eq!(evil.status(), 403);
    assert!(evil.headers().get("access-control-allow-origin").is_none());

    let local = client
        .get(format!("{base}/api/status"))
        .header("Origin", "http://localhost:3000")
        .send()
        .await
        .expect("local");
    assert_eq!(local.status(), 200);
    assert_eq!(
        local
            .headers()
            .get("access-control-allow-origin")
            .and_then(|v| v.to_str().ok()),
        Some("http://localhost:3000")
    );

    let mut evil_ws_req = ws_url.clone().into_client_request().expect("req");
    evil_ws_req.headers_mut().insert(
        "Origin",
        HeaderValue::from_static("https://evil.example.com"),
    );
    assert!(
        tokio_tungstenite::connect_async(evil_ws_req).await.is_err(),
        "expected cross-origin /ws without auth token to fail"
    );

    let mut local_ws_req = ws_url.into_client_request().expect("req");
    local_ws_req
        .headers_mut()
        .insert("Origin", HeaderValue::from_static("http://127.0.0.1:8765"));
    assert!(tokio_tungstenite::connect_async(local_ws_req).await.is_ok());

    let pprof_evil = client
        .get(format!("{base}/debug/pprof/"))
        .header("Origin", "https://evil.example.com")
        .send()
        .await
        .expect("pprof evil");
    assert_eq!(pprof_evil.status(), 403);
    assert!(pprof_evil
        .headers()
        .get("access-control-allow-origin")
        .is_none());

    let pprof_local = client
        .get(format!("{base}/debug/pprof/"))
        .send()
        .await
        .expect("pprof local");
    assert_eq!(pprof_local.status(), 200);
    assert!(pprof_local
        .headers()
        .get("access-control-allow-origin")
        .is_none());

    srv.set_auth_token("secret-token-123");
    let authed = client
        .get(format!("{base}/api/status"))
        .header("Origin", "https://remote.example.com")
        .bearer_auth("secret-token-123")
        .send()
        .await
        .expect("authed");
    assert_eq!(authed.status(), 200);
    assert_eq!(
        authed
            .headers()
            .get("access-control-allow-origin")
            .and_then(|v| v.to_str().ok()),
        Some("*")
    );

    srv.stop().await;
}
