use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use futures_util::StreamExt;
use parking_lot::Mutex;
use reqwest::Client;
use serde_json::json;
use tc_config::PluginOverlayStyle;
use tc_proto::control::v1::{PanicAction, QueueAction, StateSnapshot};

use crate::overlay::{OverlayStyleConfig, OverlayStyleProvider};
use crate::plugin_overlay::*;
use crate::server::{Controller, Server, SpeakRequest};

struct MockPluginOverlayController {
    inner: Mutex<MockPluginOverlayInner>,
}

struct MockPluginOverlayInner {
    assets: BTreeMap<String, (String, Vec<u8>)>,
    widgets: Vec<PluginOverlayWidget>,
    widget_styles: BTreeMap<String, PluginOverlayStyle>,
    overlay_style: OverlayStyleConfig,
}

impl Controller for MockPluginOverlayController {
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
    fn as_overlay_style_provider(&self) -> Option<&dyn OverlayStyleProvider> {
        Some(self)
    }
    fn as_plugin_overlay_provider(&self) -> Option<&dyn PluginOverlayProvider> {
        Some(self)
    }
    fn as_plugin_overlay_widget_provider(&self) -> Option<&dyn PluginOverlayWidgetProvider> {
        Some(self)
    }
}

#[async_trait]
impl PluginOverlayProvider for MockPluginOverlayController {
    async fn get_plugin_overlay_asset(
        &self,
        plugin_uuid: &str,
        asset_path: &str,
    ) -> Result<Option<(String, Vec<u8>)>, String> {
        let key = format!("{plugin_uuid}:{asset_path}");
        Ok(self.inner.lock().assets.get(&key).cloned())
    }
}

impl OverlayStyleProvider for MockPluginOverlayController {
    fn get_overlay_style(&self) -> OverlayStyleConfig {
        self.inner.lock().overlay_style.clone()
    }
    fn save_overlay_style(&self, custom_css: &str, style_json: &str) -> Result<(), String> {
        let mut st = self.inner.lock();
        st.overlay_style.custom_css = custom_css.to_string();
        st.overlay_style.style_json = style_json.to_string();
        Ok(())
    }
}

impl PluginOverlayWidgetProvider for MockPluginOverlayController {
    fn list_plugin_overlay_widgets(&self) -> Vec<PluginOverlayWidget> {
        let st = self.inner.lock();
        st.widgets
            .iter()
            .map(|w| {
                let mut cp = w.clone();
                cp.style = st
                    .widget_styles
                    .get(&plugin_overlay_style_storage_key(
                        &w.plugin_uuid,
                        &w.widget_id,
                    ))
                    .cloned()
                    .unwrap_or_default();
                cp
            })
            .collect()
    }

    fn get_plugin_overlay_style(&self, plugin_uuid: &str, widget_id: &str) -> PluginOverlayStyle {
        self.inner
            .lock()
            .widget_styles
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
        self.inner.lock().widget_styles.insert(
            plugin_overlay_style_storage_key(plugin_uuid, widget_id),
            style,
        );
        Ok(())
    }
}

#[tokio::test]
async fn plugin_overlay_routes_and_sse() {
    let mut assets = BTreeMap::new();
    assets.insert(
        "com.example.dj:index.html".to_string(),
        (
            "text/html; charset=utf-8".to_string(),
            b"<html>DJ</html>".to_vec(),
        ),
    );
    assets.insert(
        "com.example.dj:bad.exe".to_string(),
        ("application/octet-stream".to_string(), b"MZ".to_vec()),
    );

    let ctrl = Arc::new(MockPluginOverlayController {
        inner: Mutex::new(MockPluginOverlayInner {
            assets,
            widgets: Vec::new(),
            widget_styles: BTreeMap::new(),
            overlay_style: OverlayStyleConfig::default(),
        }),
    });

    let srv = Server::new(ctrl);
    srv.set_overlay_mode("individual");
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let resp = client
        .get(format!("{base}/plugins/com.example.dj/overlay"))
        .send()
        .await
        .expect("get overlay");
    assert_eq!(resp.status(), 200);
    assert_eq!(resp.text().await.expect("body"), "<html>DJ</html>");

    let resp2 = client
        .get(format!("{base}/plugins/com.example.dj/overlay/..%2Fsecret"))
        .send()
        .await
        .expect("get traversal");
    assert_eq!(resp2.status(), 400);

    let resp3 = client
        .get(format!("{base}/plugins/com.example.dj/overlay/bad.exe"))
        .send()
        .await
        .expect("get bad mime");
    assert_eq!(resp3.status(), 403);

    let sse_resp = client
        .get(format!("{base}/plugins/com.example.dj/events"))
        .send()
        .await
        .expect("sse");
    assert_eq!(sse_resp.status(), 200);
    let mut stream = sse_resp.bytes_stream();
    let first = tokio::time::timeout(Duration::from_secs(3), stream.next())
        .await
        .expect("timeout")
        .expect("chunk")
        .expect("ok");
    assert!(String::from_utf8_lossy(&first).contains(": connected"));

    srv.broadcast_plugin_event("com.example.other", "ignored", r#"{"x":1}"#);
    srv.broadcast_plugin_event("com.example.dj", "now_playing", r#"{"title":"Track A"}"#);

    let mut out = String::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = stream.next().await {
            out.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
            if out.contains("Track A") {
                break;
            }
        }
    })
    .await
    .expect("timeout waiting for plugin event");
    assert!(out.contains("event: now_playing"));
    assert!(out.contains("Track A"));
    assert!(!out.contains("ignored"));

    srv.stop().await;
}

#[tokio::test]
async fn plugin_overlay_widgets_replay_state_style_designer_and_sdk() {
    let mut assets = BTreeMap::new();
    assets.insert(
        "com.example.dj:now_playing.html".to_string(),
        (
            "text/html; charset=utf-8".to_string(),
            b"<html>DJ Widget</html>".to_vec(),
        ),
    );
    let mut init_vals = BTreeMap::new();
    init_vals.insert("accent_color".to_string(), json!("#A855F7"));
    let mut widget_styles = BTreeMap::new();
    widget_styles.insert(
        "com.example.dj:now_playing".to_string(),
        PluginOverlayStyle {
            values: init_vals,
            custom_css: String::new(),
            use_host_theme: true,
            hide_card_borders: false,
        },
    );

    let ctrl = Arc::new(MockPluginOverlayController {
        inner: Mutex::new(MockPluginOverlayInner {
            assets,
            widgets: vec![PluginOverlayWidget {
                key: plugin_widget_layout_key("com.example.dj", "now_playing"),
                plugin_uuid: "com.example.dj".to_string(),
                plugin_name: "CrowdDJ".to_string(),
                widget_id: "now_playing".to_string(),
                name: "Now Playing".to_string(),
                entry_asset: "now_playing.html".to_string(),
                default_x: 60.0,
                default_y: 70.0,
                default_w: 35.0,
                default_h: 20.0,
                min_w: 15.0,
                min_h: 10.0,
                default_visible: true,
                supports_host_theme: true,
                allow_custom_css: true,
                style_schema: vec![PluginOverlayWidgetField {
                    key: "accent_color".to_string(),
                    label: "Accent".to_string(),
                    field_type: "color".to_string(),
                    default: Some(json!("#38BDF8")),
                    ..Default::default()
                }],
                ..Default::default()
            }],
            widget_styles,
            overlay_style: OverlayStyleConfig {
                style_json:
                    r##"{"nameColor":"#22D3EE","bgColor":"#111827","bgOpacity":80,"cardRadius":16}"##
                        .to_string(),
                ..Default::default()
            },
        }),
    });

    let srv = Server::new(ctrl.clone());
    srv.set_features(false, false, false);
    srv.set_subtitles_overlay_enabled(false);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    srv.broadcast_plugin_event(
        "com.example.dj",
        "now_playing",
        r#"{"title":"Before Connect"}"#,
    );

    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let des_disabled = client
        .get(format!("{base}/overlay/designer"))
        .send()
        .await
        .expect("designer off");
    assert_eq!(des_disabled.status(), 404);

    srv.set_overlay_designer_enabled(true);
    for route in [
        "/overlay",
        "/overlay/preview",
        "/overlay/designer",
        "/overlay/assets/sdk.js",
    ] {
        let resp = client
            .get(format!("{base}{route}"))
            .send()
            .await
            .expect("get route");
        assert_eq!(resp.status(), 200, "route={route}");
        let body = resp.text().await.expect("body");
        match route {
            "/overlay/assets/sdk.js" => assert!(body.contains("TownCrierOverlay")),
            "/overlay" => assert!(body.contains("plugin-widget-frame")),
            "/overlay/preview" => {
                assert!(body.contains("unifiedPreviewFrame"));
                assert!(body.contains(r#"data-bg="checker""#));
            }
            "/overlay/designer" => {
                assert!(body.contains("controlsPluginWidget"));
                assert!(body.contains("pluginPreviewFrame"));
            }
            _ => unreachable!(),
        }
    }

    let style_meta: OverlayStyleConfig = client
        .get(format!("{base}/api/overlay/style"))
        .send()
        .await
        .expect("style")
        .json()
        .await
        .expect("json");
    assert_eq!(style_meta.plugin_widgets.len(), 1);
    assert_eq!(
        style_meta.plugin_widgets[0].key,
        "plugin:com.example.dj:now_playing"
    );
    assert_eq!(
        style_meta.host_theme.get("--tc-accent").map(String::as_str),
        Some("#22D3EE")
    );
    assert_eq!(
        style_meta.host_theme.get("--tc-radius").map(String::as_str),
        Some("16px")
    );

    let state_body: serde_json::Value = client
        .get(format!("{base}/plugins/com.example.dj/state"))
        .send()
        .await
        .expect("state")
        .json()
        .await
        .expect("json");
    assert!(state_body["events"]["now_playing"]
        .to_string()
        .contains("Before Connect"));

    let ws_ev: PluginOverlayStyleEvent = client
        .get(format!(
            "{base}/plugins/com.example.dj/widget-style?widget=now_playing"
        ))
        .send()
        .await
        .expect("ws style")
        .json()
        .await
        .expect("json");
    assert_eq!(
        ws_ev.style.values.get("accent_color"),
        Some(&json!("#A855F7"))
    );
    assert!(ws_ev.style.use_host_theme);

    let sse_resp = client
        .get(format!(
            "{base}/plugins/com.example.dj/events?widget=now_playing"
        ))
        .send()
        .await
        .expect("sse");
    let mut stream = sse_resp.bytes_stream();
    let mut replay_buf = String::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Some(chunk) = stream.next().await {
            replay_buf.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
            if replay_buf.contains("Before Connect") && replay_buf.contains("#A855F7") {
                break;
            }
        }
    })
    .await
    .expect("timeout replay");
    assert!(replay_buf.contains("Before Connect"));
    assert!(replay_buf.contains("event: style"));
    assert!(replay_buf.contains("#A855F7"));

    let post_resp = client
        .post(format!("{base}/api/overlay/style"))
        .json(&json!({
            "target": "plugin_widget",
            "plugin_uuid": "com.example.dj",
            "widget_id": "now_playing",
            "plugin_style": {
                "values": {"accent_color": "#10B981"},
                "custom_css": ".card { opacity: 0.75; }",
                "use_host_theme": false,
                "hide_card_borders": true
            }
        }))
        .send()
        .await
        .expect("post plugin style");
    assert_eq!(post_resp.status(), 200);
    let saved = ctrl.get_plugin_overlay_style("com.example.dj", "now_playing");
    assert_eq!(saved.values.get("accent_color"), Some(&json!("#10B981")));
    assert!(saved.hide_card_borders);

    let mut live_buf = replay_buf;
    tokio::time::timeout(Duration::from_secs(3), async {
        if !live_buf.contains("#10B981") {
            while let Some(chunk) = stream.next().await {
                live_buf.push_str(&String::from_utf8_lossy(&chunk.expect("ok")));
                if live_buf.contains("#10B981") {
                    break;
                }
            }
        }
    })
    .await
    .expect("timeout live style");
    assert!(live_buf.contains("#10B981"));
    assert!(live_buf.contains(r#""hide_card_borders":true"#));

    let sdk_body = client
        .get(format!("{base}/overlay/assets/sdk.js"))
        .send()
        .await
        .expect("sdk")
        .text()
        .await
        .expect("body");
    assert!(sdk_body.contains("tc-plugin-border-override"));

    ctrl.inner.lock().widgets.clear();
    let res404 = client
        .get(format!("{base}/overlay"))
        .send()
        .await
        .expect("overlay 404");
    assert_eq!(res404.status(), 404);

    srv.stop().await;
}

#[tokio::test]
async fn overlay_mode_strict_route_gating() {
    let mut assets = BTreeMap::new();
    assets.insert(
        "com.example.dj:index.html".to_string(),
        (
            "text/html; charset=utf-8".to_string(),
            b"<html><body>deck</body></html>".to_vec(),
        ),
    );
    assets.insert(
        "com.example.dj:app.js".to_string(),
        (
            "application/javascript".to_string(),
            b"console.log('ok');".to_vec(),
        ),
    );

    let ctrl = Arc::new(MockPluginOverlayController {
        inner: Mutex::new(MockPluginOverlayInner {
            assets,
            widgets: vec![PluginOverlayWidget {
                key: "plugin:com.example.dj:deck".to_string(),
                plugin_uuid: "com.example.dj".to_string(),
                widget_id: "deck".to_string(),
                entry_asset: "index.html".to_string(),
                ..Default::default()
            }],
            widget_styles: BTreeMap::new(),
            overlay_style: OverlayStyleConfig::default(),
        }),
    });

    let srv = Server::new(ctrl);
    srv.set_features(false, true, true);
    srv.set_subtitles_overlay_enabled(true);
    srv.start("127.0.0.1", 0, "").await.expect("start");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    srv.set_overlay_mode("unified");
    for (path, want) in [
        ("/overlay", 200),
        ("/overlay/preview", 200),
        ("/overlay/preview?target=unified", 200),
        ("/plugins/com.example.dj/overlay?embedded=1", 200),
        ("/plugins/com.example.dj/overlay/app.js", 200),
        ("/overlay/tts", 404),
        ("/overlay/chat", 404),
        ("/overlay/subtitles", 404),
        ("/overlay/preview?target=chat", 404),
        ("/plugins/com.example.dj/overlay", 404),
    ] {
        let code = client
            .get(format!("{base}{path}"))
            .send()
            .await
            .expect("req")
            .status()
            .as_u16();
        assert_eq!(code, want, "unified path={path}");
    }

    srv.set_overlay_mode("individual");
    for (path, want) in [
        ("/overlay", 404),
        ("/overlay/preview", 404),
        ("/overlay/preview?target=unified", 404),
        ("/overlay/tts", 200),
        ("/overlay/chat", 200),
        ("/overlay/subtitles", 200),
        ("/overlay/preview?target=tts", 200),
        ("/overlay/preview?target=chat", 200),
        ("/overlay/preview?target=subtitles", 200),
        ("/plugins/com.example.dj/overlay", 200),
    ] {
        let code = client
            .get(format!("{base}{path}"))
            .send()
            .await
            .expect("req")
            .status()
            .as_u16();
        assert_eq!(code, want, "individual path={path}");
    }

    srv.stop().await;
}
