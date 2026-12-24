use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use futures_util::StreamExt;
use parking_lot::Mutex;
use reqwest::{redirect::Policy, Client};
use serde_json::json;
use tc_config::{LiveLogPreset, PluginOverlayStyle};
use tc_eventlog::Entry;
use tc_proto::control::v1::{PanicAction, QueueAction, StateSnapshot};

use crate::overlay::*;
use crate::overlay_subtitles::*;
use crate::plugin_overlay::*;
use crate::server::{Controller, Server, SpeakRequest};

struct RaceOverlayCtrl {
    inner: Mutex<RaceInner>,
}

struct RaceInner {
    sub_custom: String,
    sub_style: String,
    plugin_style: BTreeMap<String, PluginOverlayStyle>,
    overlay_subs: Vec<Arc<dyn Fn(OverlayStreamEvent) + Send + Sync>>,
    custom_css: String,
    style_json: String,
}

impl RaceOverlayCtrl {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(RaceInner {
                sub_custom: String::new(),
                sub_style: String::new(),
                plugin_style: BTreeMap::new(),
                overlay_subs: Vec::new(),
                custom_css: String::new(),
                style_json: String::new(),
            }),
        })
    }

    fn emit_overlay_event(&self, ev: OverlayStreamEvent) {
        let subs = self.inner.lock().overlay_subs.clone();
        for f in subs {
            f(ev.clone());
        }
    }
}

impl Controller for RaceOverlayCtrl {
    fn snapshot_state(&self) -> StateSnapshot {
        StateSnapshot::default()
    }
    fn set_control_tts_mode(&self, _mode: &str, _idle: Option<i32>) -> Result<(), String> {
        Ok(())
    }
    fn cycle_control_tts_mode(&self) -> String {
        "always_on".to_string()
    }
    fn speak_custom(&self, _req: SpeakRequest) -> Result<(), String> {
        Ok(())
    }
    fn execute_panic_action(&self, _action: PanicAction) -> Result<(), String> {
        Ok(())
    }
    fn execute_queue_action(&self, _action: QueueAction) -> Result<(), String> {
        Ok(())
    }
    fn adjust_volume(&self, _volume: Option<f32>, _delta: Option<f32>) -> Result<(), String> {
        Ok(())
    }
    fn as_overlay_provider(&self) -> Option<&dyn OverlayProvider> {
        Some(self)
    }
    fn as_overlay_style_provider(&self) -> Option<&dyn OverlayStyleProvider> {
        Some(self)
    }
    fn as_subtitles_overlay_provider(&self) -> Option<&dyn SubtitlesOverlayProvider> {
        Some(self)
    }
    fn as_subtitles_style_provider(&self) -> Option<&dyn SubtitlesStyleProvider> {
        Some(self)
    }
    fn as_plugin_overlay_provider(&self) -> Option<&dyn PluginOverlayProvider> {
        Some(self)
    }
    fn as_plugin_overlay_widget_provider(&self) -> Option<&dyn PluginOverlayWidgetProvider> {
        Some(self)
    }
}

impl OverlayProvider for RaceOverlayCtrl {
    fn query_overlay_chat(
        &self,
        _preset_id: &str,
        _limit: usize,
    ) -> Result<ChatOverlaySnapshot, String> {
        Ok(ChatOverlaySnapshot {
            preset: LiveLogPreset {
                id: "latest-session".to_string(),
                ..Default::default()
            },
            scale: 100,
            ..Default::default()
        })
    }

    fn subscribe_overlay_chat(
        &self,
        _preset_id: &str,
        callback: Arc<dyn Fn(OverlayStreamEvent) + Send + Sync>,
    ) -> Box<dyn FnOnce() + Send> {
        self.inner.lock().overlay_subs.push(callback);
        Box::new(|| {})
    }
}

impl OverlayStyleProvider for RaceOverlayCtrl {
    fn get_overlay_style(&self) -> OverlayStyleConfig {
        let st = self.inner.lock();
        OverlayStyleConfig {
            custom_css: st.custom_css.clone(),
            style_json: st.style_json.clone(),
            tts_position: "bottom".to_string(),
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

impl SubtitlesOverlayProvider for RaceOverlayCtrl {
    fn snapshot_overlay_subtitles(&self) -> SubtitleOverlaySnapshot {
        SubtitleOverlaySnapshot {
            position: "bottom".to_string(),
            align: "center".to_string(),
            fade_seconds: 5,
            scale: 100,
            partial_mode: "italic".to_string(),
            target_languages: vec!["en".to_string(), "tl".to_string()],
            ..Default::default()
        }
    }
}

impl SubtitlesStyleProvider for RaceOverlayCtrl {
    fn get_subtitles_overlay_style(&self) -> (String, String) {
        let st = self.inner.lock();
        (st.sub_custom.clone(), st.sub_style.clone())
    }
    fn save_subtitles_overlay_style(
        &self,
        custom_css: &str,
        style_json: &str,
    ) -> Result<(), String> {
        let mut st = self.inner.lock();
        st.sub_custom = custom_css.to_string();
        st.sub_style = style_json.to_string();
        Ok(())
    }
}

impl PluginOverlayWidgetProvider for RaceOverlayCtrl {
    fn list_plugin_overlay_widgets(&self) -> Vec<PluginOverlayWidget> {
        let st = self.inner.lock();
        let style = st
            .plugin_style
            .get("com.example.race:widget")
            .cloned()
            .unwrap_or_default();
        vec![PluginOverlayWidget {
            key: plugin_widget_layout_key("com.example.race", "widget"),
            plugin_uuid: "com.example.race".to_string(),
            plugin_name: "RacePlugin".to_string(),
            widget_id: "widget".to_string(),
            name: "Race Widget".to_string(),
            default_w: 30.0,
            default_h: 20.0,
            min_w: 10.0,
            min_h: 8.0,
            default_visible: true,
            supports_host_theme: true,
            allow_custom_css: true,
            style,
            ..Default::default()
        }]
    }
    fn get_plugin_overlay_style(&self, plugin_uuid: &str, widget_id: &str) -> PluginOverlayStyle {
        self.inner
            .lock()
            .plugin_style
            .get(&plugin_overlay_style_storage_key(plugin_uuid, widget_id))
            .cloned()
            .unwrap_or_default()
    }
    fn save_plugin_overlay_style(
        &self,
        plugin_uuid: &str,
        widget_id: &str,
        style: PluginOverlayStyle,
    ) -> Result<(), String> {
        self.inner.lock().plugin_style.insert(
            plugin_overlay_style_storage_key(plugin_uuid, widget_id),
            style,
        );
        Ok(())
    }
}

#[async_trait]
impl PluginOverlayProvider for RaceOverlayCtrl {
    async fn get_plugin_overlay_asset(
        &self,
        _plugin_uuid: &str,
        asset_path: &str,
    ) -> Result<Option<(String, Vec<u8>)>, String> {
        if asset_path == "index.html" {
            return Ok(Some((
                "text/html; charset=utf-8".to_string(),
                b"<html></html>".to_vec(),
            )));
        }
        Ok(None)
    }
}

#[tokio::test]
async fn server_sse_broadcast_and_stop_race() {
    let ctrl = RaceOverlayCtrl::new();
    let srv = Server::new(ctrl.clone());
    srv.set_features(true, true, true);
    srv.set_subtitles_overlay_enabled(true);
    srv.set_overlay_designer_enabled(true);
    srv.start("127.0.0.1", 0, "race-token")
        .await
        .expect("start");

    let base_url = format!("http://{}", srv.addr());
    let sse_paths = [
        "/api/overlay/stream?token=race-token",
        "/api/overlay/events?token=race-token",
        "/api/overlay/subtitles/stream?token=race-token",
        "/plugins/com.example.race/events?widget=widget&token=race-token",
    ];

    let (ready_tx, mut ready_rx) = tokio::sync::mpsc::channel(sse_paths.len());
    let mut sse_handles = Vec::new();
    for p in sse_paths {
        let url = format!("{base_url}{p}");
        let tx = ready_tx.clone();
        sse_handles.push(tokio::spawn(async move {
            let client = Client::new();
            let Ok(resp) = client.get(url).send().await else {
                return;
            };
            let mut stream = resp.bytes_stream();
            if let Some(Ok(_)) = stream.next().await {
                let _ = tx.send(()).await;
            }
            while let Some(Ok(_)) = stream.next().await {}
        }));
    }
    drop(ready_tx);

    for _ in 0..sse_paths.len() {
        tokio::time::timeout(Duration::from_secs(3), ready_rx.recv())
            .await
            .expect("timed out waiting for SSE connect")
            .expect("ready channel");
    }

    let s1 = srv.clone();
    let w1 = tokio::spawn(async move {
        for i in 0..25 {
            s1.broadcast_overlay_tiktok_likes("creator", 100 + i);
            s1.broadcast_overlay_chat_reload((i + 1) as i64);
            s1.broadcast_overlay_reload();
        }
    });

    let s2 = srv.clone();
    let w2 = tokio::spawn(async move {
        for i in 0..25 {
            s2.broadcast_subtitle_event(SubtitleEvent {
                kind: "subtitle".to_string(),
                id: format!("sub-{i}"),
                original_text: "hello".to_string(),
                ..Default::default()
            });
            s2.broadcast_plugin_event("com.example.race", "tick", &format!(r#"{{"n":{i}}}"#));
            let mut ht = BTreeMap::new();
            ht.insert("--tc-accent".to_string(), "#38BDF8".to_string());
            s2.broadcast_plugin_style(
                "com.example.race",
                "widget",
                PluginOverlayStyle {
                    use_host_theme: true,
                    ..Default::default()
                },
                ht,
            );
        }
    });

    let c3 = ctrl.clone();
    let w3 = tokio::spawn(async move {
        for i in 0..20 {
            c3.emit_overlay_event(OverlayStreamEvent {
                kind: "append".to_string(),
                entry: Some(Entry {
                    id: format!("ev-{i}"),
                    session_id: 1,
                    platform: "twitch".to_string(),
                    user_name: "alice".to_string(),
                    raw_text: "hi".to_string(),
                    ..Default::default()
                }),
                ..Default::default()
            });
        }
    });

    let u4 = base_url.clone();
    let w4 = tokio::spawn(async move {
        let client = Client::builder()
            .redirect(Policy::none())
            .timeout(Duration::from_secs(2))
            .build()
            .expect("client");
        for _ in 0..15 {
            let _ = client
                .get(format!(
                    "{u4}/api/overlay/avatar?platform=twitch&user=alice&token=race-token"
                ))
                .send()
                .await;
        }
    });

    let u5 = base_url.clone();
    let w5 = tokio::spawn(async move {
        let client = Client::new();
        for i in 0..15 {
            let _ = client
                .post(format!("{u5}/api/overlay/style?token=race-token"))
                .json(&json!({
                    "target": "chat_tts",
                    "custom_css": format!(".msg {{ opacity: 0.{}; }}", i % 9 + 1),
                    "style_json": r#"{"fontScale":110}"#
                }))
                .send()
                .await;
        }
    });

    let u6 = base_url.clone();
    let w6 = tokio::spawn(async move {
        let client = Client::new();
        for _ in 0..15 {
            let _ = client
                .get(format!("{u6}/api/overlay/style?token=race-token"))
                .send()
                .await;
        }
    });

    let _ = tokio::join!(w1, w2, w3, w4, w5, w6);

    let stop_start = Instant::now();
    tokio::time::timeout(Duration::from_secs(3), srv.stop())
        .await
        .expect("Server::stop timed out");
    assert!(
        stop_start.elapsed() < Duration::from_secs(1),
        "Server::stop stalled: {:?}",
        stop_start.elapsed()
    );

    for h in sse_handles {
        tokio::time::timeout(Duration::from_secs(2), h)
            .await
            .expect("SSE task did not exit")
            .expect("task join");
    }
}

#[tokio::test]
async fn handle_sse_exits_immediately_when_stop_chan_closed_race() {
    let ctrl = RaceOverlayCtrl::new();
    let srv = Server::new(ctrl);
    srv.set_features(true, true, true);
    srv.set_subtitles_overlay_enabled(true);

    // Server never started -> stop_rx is already closed
    assert!(srv.is_stopped_for_sse());

    let rx = srv.stop_receiver();
    assert!(*rx.borrow());
}
