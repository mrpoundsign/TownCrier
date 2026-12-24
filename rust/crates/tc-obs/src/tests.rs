// Go `internal/bot/obs` Test* Inventory Checklist:
// 1. TestOBSClientAuthCallsAndEvents                    (client_test.go)  -> test_obs_client_auth_calls_and_events
// 2. TestOBSDiscoverySceneHistoryAndGroupItems          (actions_test.go) -> test_obs_discovery_scene_history_and_group_items
// 3. TestOBSZoomTransformAndResetBaseline               (actions_test.go) -> test_obs_zoom_transform_and_reset_baseline
// 4. TestOBSAudioTextMediaTransitionStudioAndCustomRequest (actions_test.go) -> test_obs_audio_text_media_transition_studio_and_custom_request
// 5. TestOBSMuteCacheAndConnectedEvent                  (actions_test.go) -> test_obs_mute_cache_and_connected_event
// 6. TestOBSStreamAndRecordStateCache                   (actions_test.go) -> test_obs_stream_and_record_state_cache
// 7. TestOBSClientConcurrentCallsStatusAndDisconnectRace (race_test.go)   -> test_obs_client_concurrent_calls_status_and_disconnect_race
//
// Additional Rust unit tests for handshake error/timeout/correlation/validation:
// 8. test_compute_auth_vector
// 9. test_obs_auth_failure_and_call_timeout
// 10. test_obs_custom_request_validation_and_error_status
// 11. test_obs_start_stop_stream_and_disconnect_event

use std::collections::HashMap;
use std::sync::{Arc, OnceLock};
use std::time::Duration;

use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::State;
use axum::response::IntoResponse;
use axum::routing::get;
use axum::Router;
use parking_lot::Mutex;
use serde_json::{json, Map, Value};
use tokio::net::TcpListener;
use tokio::sync::{mpsc, oneshot};

use crate::client::{
    compute_auth, OP_EVENT, OP_HELLO, OP_IDENTIFIED, OP_IDENTIFY, OP_REQUEST, OP_REQUEST_RESPONSE,
};
use crate::{Client, ConnectionState, Event, ObsError};

#[derive(Debug, Clone)]
struct MockObsRequest {
    req_type: String,
    data: Map<String, Value>,
}

struct MockObsState {
    requests: Vec<MockObsRequest>,
    current_scene: String,
    preview_scene: String,
    studio_mode: bool,
    stream_active: bool,
    record_active: bool,
    filter_on: bool,
    item_enabled: bool,
    input_vol_mul: f64,
    input_vol_null: bool,
    input_muted: HashMap<String, bool>,
    transforms: HashMap<String, Map<String, Value>>,
    stall_requests: bool,
}

impl Default for MockObsState {
    fn default() -> Self {
        let mut input_muted = HashMap::new();
        input_muted.insert("Mic/Aux".to_string(), false);

        let mut transforms = HashMap::new();
        transforms.insert(
            "Main:Camera".to_string(),
            json!({
                "positionX": 100.0,
                "positionY": 200.0,
                "rotation": 0.0,
                "scaleX": 1.0,
                "scaleY": 1.0,
                "cropLeft": 0.0,
                "cropRight": 0.0,
                "cropTop": 0.0,
                "cropBottom": 0.0,
                "sourceWidth": 1920.0,
                "sourceHeight": 1080.0,
                "width": 800.0,
                "height": 450.0,
                "alignment": 5,
                "boundsType": "OBS_BOUNDS_NONE",
                "boundsWidth": 0.0,
                "boundsHeight": 0.0,
            })
            .as_object()
            .unwrap()
            .clone(),
        );
        transforms.insert(
            "Main:CenteredCam".to_string(),
            json!({
                "positionX": 960.0,
                "positionY": 540.0,
                "rotation": 0.0,
                "scaleX": 1.0,
                "scaleY": 1.0,
                "cropLeft": 0.0,
                "cropRight": 0.0,
                "cropTop": 0.0,
                "cropBottom": 0.0,
                "sourceWidth": 1920.0,
                "sourceHeight": 1080.0,
                "width": 600.0,
                "height": 400.0,
                "alignment": 0,
                "boundsType": "OBS_BOUNDS_NONE",
                "boundsWidth": 0.0,
                "boundsHeight": 0.0,
            })
            .as_object()
            .unwrap()
            .clone(),
        );
        transforms.insert(
            "Main:BoundedCam".to_string(),
            json!({
                "positionX": 50.0,
                "positionY": 60.0,
                "rotation": 0.0,
                "scaleX": 1.0,
                "scaleY": 1.0,
                "cropLeft": 0.0,
                "cropRight": 0.0,
                "cropTop": 0.0,
                "cropBottom": 0.0,
                "sourceWidth": 1920.0,
                "sourceHeight": 1080.0,
                "width": 400.0,
                "height": 200.0,
                "alignment": 5,
                "boundsType": "OBS_BOUNDS_SCALE_INNER",
                "boundsWidth": 400.0,
                "boundsHeight": 200.0,
            })
            .as_object()
            .unwrap()
            .clone(),
        );

        Self {
            requests: Vec::new(),
            current_scene: "Main".to_string(),
            preview_scene: "BRB".to_string(),
            studio_mode: false,
            stream_active: false,
            record_active: false,
            filter_on: false,
            item_enabled: true,
            input_vol_mul: 0.125,
            input_vol_null: false,
            input_muted,
            transforms,
            stall_requests: false,
        }
    }
}

impl MockObsState {
    fn handle_request(
        &mut self,
        req_type: &str,
        data: &Map<String, Value>,
    ) -> (Value, bool, i64, String) {
        let s = |k: &str| {
            data.get(k)
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_string()
        };
        let b = |k: &str, def: bool| data.get(k).and_then(Value::as_bool).unwrap_or(def);
        let i = |k: &str, def: i64| data.get(k).and_then(Value::as_i64).unwrap_or(def);
        let f = |k: &str, def: f64| data.get(k).and_then(Value::as_f64).unwrap_or(def);

        match req_type {
            "GetVersion" => (
                json!({"obsVersion": "30.2.3", "obsWebSocketVersion": "5.4.2"}),
                true,
                100,
                String::new(),
            ),
            "GetSceneList" => (
                json!({
                    "currentProgramSceneName": self.current_scene,
                    "currentPreviewSceneName": self.preview_scene,
                    "scenes": [
                        {"sceneName": "BRB"},
                        {"sceneName": "Enhance"},
                        {"sceneName": "Main"}
                    ]
                }),
                true,
                100,
                String::new(),
            ),
            "GetCurrentProgramScene" => (
                json!({"currentProgramSceneName": self.current_scene}),
                true,
                100,
                String::new(),
            ),
            "SetCurrentProgramScene" => {
                self.current_scene = s("sceneName");
                (json!({}), true, 100, String::new())
            }
            "SetCurrentPreviewScene" => {
                self.preview_scene = s("sceneName");
                (json!({}), true, 100, String::new())
            }
            "GetSceneItemList" => {
                if s("sceneName") == "Main" {
                    (
                        json!({
                            "sceneItems": [
                                {"sourceName": "Alerts", "sceneItemId": 10, "sceneItemEnabled": true, "isGroup": false},
                                {"sourceName": "CamGroup", "sceneItemId": 11, "sceneItemEnabled": true, "isGroup": true},
                                {"sourceName": "Camera", "sceneItemId": 12, "sceneItemEnabled": self.item_enabled, "isGroup": false}
                            ]
                        }),
                        true,
                        100,
                        String::new(),
                    )
                } else {
                    (json!({"sceneItems": []}), true, 100, String::new())
                }
            }
            "GetGroupSceneItemList" => {
                if s("sceneName") == "CamGroup" {
                    (
                        json!({
                            "sceneItems": [
                                {"sourceName": "NestedCam", "sceneItemId": 99, "sceneItemEnabled": self.item_enabled, "isGroup": false}
                            ]
                        }),
                        true,
                        100,
                        String::new(),
                    )
                } else {
                    (json!({"sceneItems": []}), true, 100, String::new())
                }
            }
            "GetSceneItemId" => {
                let key = format!("{}:{}", s("sceneName"), s("sourceName"));
                match key.as_str() {
                    "Main:Camera" => (json!({"sceneItemId": 12}), true, 100, String::new()),
                    "Main:CenteredCam" => (json!({"sceneItemId": 13}), true, 100, String::new()),
                    "Main:BoundedCam" => (json!({"sceneItemId": 14}), true, 100, String::new()),
                    _ => (Value::Null, false, 600, "not found".to_string()),
                }
            }
            "GetSceneItemEnabled" => (
                json!({"sceneItemEnabled": self.item_enabled}),
                true,
                100,
                String::new(),
            ),
            "SetSceneItemEnabled" => {
                self.item_enabled = b("sceneItemEnabled", false);
                (json!({}), true, 100, String::new())
            }
            "GetInputList" => (
                json!({
                    "inputs": [
                        {"inputName": "Mic/Aux", "inputKind": "wasapi_input_capture"},
                        {"inputName": "BannerText", "inputKind": "text_gdiplus_v3"},
                        {"inputName": "IntroClip", "inputKind": "ffmpeg_source"}
                    ]
                }),
                true,
                100,
                String::new(),
            ),
            "GetSceneTransitionList" => (
                json!({
                    "transitions": [
                        {"transitionName": "Fade"},
                        {"transitionName": "Move"}
                    ]
                }),
                true,
                100,
                String::new(),
            ),
            "GetSourceFilterList" => (
                json!({
                    "filters": [
                        {"filterName": "EnhanceMove", "filterKind": "move_source_filter", "filterEnabled": self.filter_on},
                        {"filterName": "DramaticRed", "filterKind": "color_filter_v2", "filterEnabled": false}
                    ]
                }),
                true,
                100,
                String::new(),
            ),
            "GetSourceFilter" => (
                json!({"filterEnabled": self.filter_on}),
                true,
                100,
                String::new(),
            ),
            "SetSourceFilterEnabled" => {
                self.filter_on = b("filterEnabled", false);
                (json!({}), true, 100, String::new())
            }
            "GetSceneItemTransform" => {
                let scene = s("sceneName");
                let id = i("sceneItemId", 0);
                let key = match (scene.as_str(), id) {
                    ("Main", 12) => "Main:Camera",
                    ("Main", 13) => "Main:CenteredCam",
                    ("Main", 14) => "Main:BoundedCam",
                    _ => "",
                };
                if let Some(tr) = self.transforms.get(key) {
                    (json!({"sceneItemTransform": tr}), true, 100, String::new())
                } else {
                    (Value::Null, false, 600, "missing transform".to_string())
                }
            }
            "SetSceneItemTransform" => {
                if let Some(tr) = data.get("sceneItemTransform").and_then(Value::as_object) {
                    for forbidden in ["width", "height", "sourceWidth", "sourceHeight"] {
                        if tr.contains_key(forbidden) {
                            return (
                                Value::Null,
                                false,
                                400,
                                format!("read-only transform field sent: {forbidden}"),
                            );
                        }
                    }
                }
                (json!({}), true, 100, String::new())
            }
            "GetInputVolume" => {
                if self.input_vol_null {
                    (json!({"inputVolumeDb": null}), true, 100, String::new())
                } else {
                    (
                        json!({"inputVolumeMul": self.input_vol_mul}),
                        true,
                        100,
                        String::new(),
                    )
                }
            }
            "SetInputVolume" => {
                self.input_vol_mul = f("inputVolumeMul", self.input_vol_mul);
                (json!({}), true, 100, String::new())
            }
            "GetInputMute" => {
                let input = s("inputName");
                if let Some(&muted) = self.input_muted.get(&input) {
                    (json!({"inputMuted": muted}), true, 100, String::new())
                } else {
                    (Value::Null, false, 600, "input not found".to_string())
                }
            }
            "SetInputMute" => {
                let input = s("inputName");
                self.input_muted.insert(input, b("inputMuted", false));
                (json!({}), true, 100, String::new())
            }
            "ToggleInputMute" => {
                let input = s("inputName");
                let next = !self.input_muted.get(&input).copied().unwrap_or(false);
                self.input_muted.insert(input, next);
                (json!({"inputMuted": next}), true, 100, String::new())
            }
            "GetStudioModeEnabled" => (
                json!({"studioModeEnabled": self.studio_mode}),
                true,
                100,
                String::new(),
            ),
            "SetStudioModeEnabled" => {
                self.studio_mode = b("studioModeEnabled", false);
                (json!({}), true, 100, String::new())
            }
            "GetStreamStatus" => (
                json!({"outputActive": self.stream_active}),
                true,
                100,
                String::new(),
            ),
            "GetRecordStatus" => (
                json!({"outputActive": self.record_active}),
                true,
                100,
                String::new(),
            ),
            "ToggleStream" => {
                self.stream_active = !self.stream_active;
                (
                    json!({"outputActive": self.stream_active}),
                    true,
                    100,
                    String::new(),
                )
            }
            "ToggleRecord" => {
                self.record_active = !self.record_active;
                (
                    json!({"outputActive": self.record_active}),
                    true,
                    100,
                    String::new(),
                )
            }
            "StartStream" => {
                self.stream_active = true;
                (json!({}), true, 100, String::new())
            }
            "StopStream" => {
                self.stream_active = false;
                (json!({}), true, 100, String::new())
            }
            "CustomEcho" => (json!({"echoed": s("who")}), true, 100, String::new()),
            "FailMe" => (Value::Null, false, 501, "boom".to_string()),
            _ => (json!({}), true, 100, String::new()),
        }
    }
}

struct MockServerConfig {
    auth: Option<(String, String, String)>, // (password, salt, challenge)
    initial_event: Option<(String, Value)>,
    obs_version: String,
    state: Arc<Mutex<MockObsState>>,
}

struct MockObsServer {
    host: String,
    port: u16,
    state: Arc<Mutex<MockObsState>>,
    shutdown: Option<oneshot::Sender<()>>,
}

impl MockObsServer {
    async fn start(auth: Option<(&str, &str, &str)>, initial_event: Option<(&str, Value)>) -> Self {
        let state = Arc::new(Mutex::new(MockObsState::default()));
        let cfg = Arc::new(MockServerConfig {
            auth: auth.map(|(p, s, c)| (p.to_string(), s.to_string(), c.to_string())),
            initial_event: initial_event.map(|(t, d)| (t.to_string(), d)),
            obs_version: "30.2.0".to_string(),
            state: Arc::clone(&state),
        });

        let app = Router::new().route("/", get(ws_handler)).with_state(cfg);

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let (tx, rx) = oneshot::channel();

        tokio::spawn(async move {
            let _ = axum::serve(listener, app)
                .with_graceful_shutdown(async move {
                    let _ = rx.await;
                })
                .await;
        });

        Self {
            host: addr.ip().to_string(),
            port: addr.port(),
            state,
            shutdown: Some(tx),
        }
    }

    fn find_requests(&self, req_type: &str) -> Vec<MockObsRequest> {
        self.state
            .lock()
            .requests
            .iter()
            .filter(|r| r.req_type == req_type)
            .cloned()
            .collect()
    }
}

impl Drop for MockObsServer {
    fn drop(&mut self) {
        if let Some(tx) = self.shutdown.take() {
            let _ = tx.send(());
        }
    }
}

async fn send_env(ws: &mut WebSocket, op: u64, d: Value) -> bool {
    let payload = json!({ "op": op, "d": d }).to_string();
    ws.send(Message::Text(payload.into())).await.is_ok()
}

async fn recv_env(ws: &mut WebSocket) -> Option<Value> {
    while let Some(Ok(msg)) = ws.recv().await {
        if let Message::Text(text) = msg {
            return serde_json::from_str::<Value>(&text).ok();
        }
    }
    None
}

async fn ws_handler(
    ws: WebSocketUpgrade,
    State(cfg): State<Arc<MockServerConfig>>,
) -> impl IntoResponse {
    ws.on_upgrade(move |socket| handle_socket(socket, cfg))
}

async fn handle_socket(mut ws: WebSocket, cfg: Arc<MockServerConfig>) {
    let mut hello = json!({
        "obsWebSocketVersion": "5.4.2",
        "rpcVersion": 1,
    });
    if let Some((_, salt, challenge)) = &cfg.auth {
        hello["authentication"] = json!({
            "salt": salt,
            "challenge": challenge,
        });
    }
    if !send_env(&mut ws, OP_HELLO, hello).await {
        return;
    }

    let Some(ident) = recv_env(&mut ws).await else {
        return;
    };
    if ident.get("op").and_then(Value::as_u64) != Some(OP_IDENTIFY) {
        return;
    }
    if let Some((password, salt, challenge)) = &cfg.auth {
        let got_auth = ident
            .pointer("/d/authentication")
            .and_then(Value::as_str)
            .unwrap_or("");
        if got_auth != compute_auth(password, salt, challenge) {
            return;
        }
    }

    if !send_env(&mut ws, OP_IDENTIFIED, json!({ "negotiatedRpcVersion": 1 })).await {
        return;
    }

    if let Some((ev_type, ev_data)) = &cfg.initial_event {
        let _ = send_env(
            &mut ws,
            OP_EVENT,
            json!({
                "eventType": ev_type,
                "eventData": ev_data,
            }),
        )
        .await;
    }

    while let Some(env) = recv_env(&mut ws).await {
        if env.get("op").and_then(Value::as_u64) != Some(OP_REQUEST) {
            continue;
        }
        let d = env
            .get("d")
            .and_then(Value::as_object)
            .cloned()
            .unwrap_or_default();
        let req_type = d
            .get("requestType")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string();
        let req_id = d
            .get("requestId")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string();
        let req_data = d
            .get("requestData")
            .and_then(Value::as_object)
            .cloned()
            .unwrap_or_default();

        let (resp_data, ok, code, comment, stalled) = {
            let mut st = cfg.state.lock();
            st.requests.push(MockObsRequest {
                req_type: req_type.clone(),
                data: req_data.clone(),
            });
            if st.stall_requests && req_type != "GetVersion" {
                (Value::Null, true, 100, String::new(), true)
            } else if req_type == "GetVersion" && cfg.auth.is_some() {
                (
                    json!({"obsVersion": cfg.obs_version, "obsWebSocketVersion": "5.4.2"}),
                    true,
                    100,
                    String::new(),
                    false,
                )
            } else {
                let (data, ok, code, comment) = st.handle_request(&req_type, &req_data);
                (data, ok, code, comment, false)
            }
        };

        if stalled {
            continue;
        }

        let mut resp = json!({
            "requestType": req_type,
            "requestId": req_id,
            "requestStatus": {
                "result": ok,
                "code": code,
            },
        });
        if !comment.is_empty() {
            resp["requestStatus"]["comment"] = json!(comment);
        }
        if !resp_data.is_null() {
            resp["responseData"] = resp_data;
        }
        if !send_env(&mut ws, OP_REQUEST_RESPONSE, resp).await {
            return;
        }
    }
}

async fn wait_until<F>(timeout: Duration, mut cond: F)
where
    F: FnMut() -> bool,
{
    let deadline = tokio::time::Instant::now() + timeout;
    loop {
        if cond() {
            return;
        }
        assert!(
            tokio::time::Instant::now() < deadline,
            "timed out waiting for condition"
        );
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
}

fn assert_close(actual: f64, expected: f64, eps: f64) {
    assert!(
        (actual - expected).abs() <= eps,
        "expected {expected} ± {eps}, got {actual}"
    );
}

// 1. TestOBSClientAuthCallsAndEvents
#[tokio::test]
async fn test_obs_client_auth_calls_and_events() {
    let srv = MockObsServer::start(
        Some(("secret123", "saltABC", "chalXYZ")),
        Some(("CurrentProgramSceneChanged", json!({"sceneName": "Gaming"}))),
    )
    .await;

    let (ev_tx, mut ev_rx) = mpsc::channel(8);
    let client = Client::new(
        Some(Arc::new(move |ev: Event| {
            let _ = ev_tx.try_send(ev);
        })),
        None,
    );

    client
        .connect(&srv.host, srv.port, "secret123")
        .await
        .unwrap();

    let st = client.status();
    assert_eq!(st.state, ConnectionState::Connected);
    assert_eq!(st.obs_version, "30.2.0");

    let ev = tokio::time::timeout(Duration::from_secs(2), async {
        loop {
            let e = ev_rx.recv().await.expect("event channel closed");
            if e.event_type == "CurrentProgramSceneChanged" {
                break e;
            }
        }
    })
    .await
    .expect("timed out waiting for OBS event");
    assert_eq!(
        ev.data.get("sceneName").and_then(Value::as_str),
        Some("Gaming")
    );

    client
        .set_current_program_scene("StartingSoon")
        .await
        .unwrap();
    client
        .set_scene_item_enabled("Main", "Camera", false)
        .await
        .unwrap();
    client.set_input_mute("Mic/Aux", true).await.unwrap();
    client.toggle_record().await.unwrap();
    client.toggle_stream().await.unwrap();
    client.save_replay_buffer().await.unwrap();
    client.refresh_browser_source("ChatOverlay").await.unwrap();

    for req_type in [
        "SetCurrentProgramScene",
        "GetSceneItemId",
        "SetSceneItemEnabled",
        "SetInputMute",
        "ToggleRecord",
        "ToggleStream",
        "SaveReplayBuffer",
        "PressInputPropertiesButton",
    ] {
        assert!(
            !srv.find_requests(req_type).is_empty(),
            "expected request {req_type}"
        );
    }

    client.disconnect().await;
}

// 2. TestOBSDiscoverySceneHistoryAndGroupItems
#[tokio::test]
async fn test_obs_discovery_scene_history_and_group_items() {
    let srv = MockObsServer::start(None, None).await;
    let client = Client::new(None, None);
    client.connect(&srv.host, srv.port, "").await.unwrap();

    let scenes = client.list_scenes(true).await.unwrap();
    assert_eq!(scenes, vec!["Main", "Enhance", "BRB"]);
    assert_eq!(client.current_program_scene(), "Main");

    let items = client.list_scene_items("", true).await.unwrap();
    assert_eq!(items.len(), 4);
    assert_eq!(items[0].source_name, "Camera");
    assert_eq!(items[1].source_name, "CamGroup");
    assert!(items[1].is_group);
    assert_eq!(items[2].source_name, "NestedCam");
    assert_eq!(items[2].group_name, "CamGroup");
    assert_eq!(items[3].source_name, "Alerts");

    let inputs = client.list_inputs(true).await.unwrap();
    assert_eq!(inputs.len(), 3);
    assert_eq!(inputs[1].name, "BannerText");
    assert_eq!(inputs[1].kind, "text_gdiplus_v3");

    let transitions = client.list_transitions(true).await.unwrap();
    assert_eq!(transitions, vec!["Fade", "Move"]);

    let filters = client.list_source_filters("Camera").await.unwrap();
    assert_eq!(filters.len(), 2);
    assert_eq!(filters[0].name, "EnhanceMove");

    let snap = client.discovery_snapshot();
    assert_eq!(snap.current_scene, "Main");
    assert_eq!(snap.scenes, vec!["Main", "Enhance", "BRB"]);

    // Switching scenes records previous scene and allows switch_to_previous_scene.
    client.set_current_program_scene("Enhance").await.unwrap();
    assert_eq!(client.current_program_scene(), "Enhance");
    assert_eq!(client.previous_program_scene(), "Main");
    client.switch_to_previous_scene().await.unwrap();
    assert_eq!(client.current_program_scene(), "Main");
    assert_eq!(client.previous_program_scene(), "Enhance");

    client.set_current_preview_scene("BRB").await.unwrap();

    // Toggle visibility on a nested group item resolves CamGroup + sceneItemId 99.
    client
        .set_scene_item_enabled_mode("", "NestedCam", "toggle")
        .await
        .unwrap();
    let vis_reqs = srv.find_requests("SetSceneItemEnabled");
    assert!(!vis_reqs.is_empty());
    let last_vis = vis_reqs.last().unwrap();
    assert_eq!(
        last_vis.data.get("sceneName").and_then(Value::as_str),
        Some("CamGroup")
    );
    assert_eq!(
        last_vis.data.get("sceneItemId").and_then(Value::as_i64),
        Some(99)
    );
    assert_eq!(
        last_vis
            .data
            .get("sceneItemEnabled")
            .and_then(Value::as_bool),
        Some(false)
    );

    // Toggle filter on Camera.
    client
        .set_source_filter_enabled_mode("Camera", "EnhanceMove", "toggle")
        .await
        .unwrap();
    let flt_reqs = srv.find_requests("SetSourceFilterEnabled");
    assert_eq!(flt_reqs.len(), 1);
    assert_eq!(
        flt_reqs[0]
            .data
            .get("filterEnabled")
            .and_then(Value::as_bool),
        Some(true)
    );

    client.disconnect().await;
}

// 3. TestOBSZoomTransformAndResetBaseline
#[tokio::test]
async fn test_obs_zoom_transform_and_reset_baseline() {
    let srv = MockObsServer::start(None, None).await;
    let client = Client::new(None, None);
    client.connect(&srv.host, srv.port, "").await.unwrap();

    // 1. Top-left alignment (5): pos=(100,200), size=(800,450), factor=1.5 -> pos=(-100, 87.5), scale=1.5
    client.zoom_scene_item("Main", "Camera", 1.5).await.unwrap();
    let reqs = srv.find_requests("SetSceneItemTransform");
    assert_eq!(reqs.len(), 1);
    let tr = reqs[0].data["sceneItemTransform"].as_object().unwrap();
    assert_close(tr["positionX"].as_f64().unwrap(), -100.0, 0.001);
    assert_close(tr["positionY"].as_f64().unwrap(), 87.5, 0.001);
    assert_close(tr["scaleX"].as_f64().unwrap(), 1.5, 0.001);
    assert_close(tr["scaleY"].as_f64().unwrap(), 1.5, 0.001);

    // 2. Reset restores exact baseline (100, 200, scale 1.0) and clears baseline.
    client
        .reset_scene_item_transform("Main", "Camera")
        .await
        .unwrap();
    let reqs = srv.find_requests("SetSceneItemTransform");
    assert_eq!(reqs.len(), 2);
    let restored = reqs[1].data["sceneItemTransform"].as_object().unwrap();
    assert_close(restored["positionX"].as_f64().unwrap(), 100.0, 0.001);
    assert_close(restored["positionY"].as_f64().unwrap(), 200.0, 0.001);
    assert_close(restored["scaleX"].as_f64().unwrap(), 1.0, 0.001);

    // 3. Center alignment (0): pos stays unchanged at (960, 540).
    client
        .zoom_scene_item("Main", "CenteredCam", 1.25)
        .await
        .unwrap();
    let reqs = srv.find_requests("SetSceneItemTransform");
    assert_eq!(reqs.len(), 3);
    let centered = reqs[2].data["sceneItemTransform"].as_object().unwrap();
    assert_close(centered["positionX"].as_f64().unwrap(), 960.0, 0.001);
    assert_close(centered["positionY"].as_f64().unwrap(), 540.0, 0.001);
    assert_close(centered["scaleX"].as_f64().unwrap(), 1.25, 0.001);

    // 4. Bounds mode scales boundsWidth/boundsHeight instead of scaleX/scaleY.
    client
        .zoom_scene_item("Main", "BoundedCam", 1.5)
        .await
        .unwrap();
    let reqs = srv.find_requests("SetSceneItemTransform");
    assert_eq!(reqs.len(), 4);
    let bounded = reqs[3].data["sceneItemTransform"].as_object().unwrap();
    assert_close(bounded["boundsWidth"].as_f64().unwrap(), 600.0, 0.001);
    assert_close(bounded["boundsHeight"].as_f64().unwrap(), 300.0, 0.001);
    assert!(!bounded.contains_key("scaleX"));

    // 5. Reset without prior baseline sends clean default reset.
    client
        .reset_scene_item_transform("Main", "Camera")
        .await
        .unwrap();
    let reqs = srv.find_requests("SetSceneItemTransform");
    assert_eq!(reqs.len(), 5);
    let fallback = reqs[4].data["sceneItemTransform"].as_object().unwrap();
    assert_close(fallback["scaleX"].as_f64().unwrap(), 1.0, 0.001);
    assert_close(fallback["rotation"].as_f64().unwrap(), 0.0, 0.001);

    client.disconnect().await;
}

// 4. TestOBSAudioTextMediaTransitionStudioAndCustomRequest
#[tokio::test]
async fn test_obs_audio_text_media_transition_studio_and_custom_request() {
    let srv = MockObsServer::start(None, None).await;
    let client = Client::new(None, None);
    client.connect(&srv.host, srv.port, "").await.unwrap();

    assert!(client.get_input_mute("   ").await.is_err());

    let muted = client.get_input_mute("Mic/Aux").await.unwrap();
    assert!(!muted);

    client
        .set_input_mute_mode("Mic/Aux", "toggle")
        .await
        .unwrap();
    assert_eq!(srv.find_requests("ToggleInputMute").len(), 1);

    let muted = client.get_input_mute("Mic/Aux").await.unwrap();
    assert!(muted);

    client.set_input_mute("Mic/Aux", false).await.unwrap();
    let muted = client.get_input_mute("Mic/Aux").await.unwrap();
    assert!(!muted);

    // Relative step: 50% + 25% = 75% -> mul = 0.75^3 = 0.421875
    client
        .set_input_volume_pct("Mic/Aux", 25.0, true)
        .await
        .unwrap();
    let vol_reqs = srv.find_requests("SetInputVolume");
    assert_eq!(vol_reqs.len(), 1);
    assert_close(
        vol_reqs[0].data["inputVolumeMul"].as_f64().unwrap(),
        0.421875,
        0.0001,
    );

    // Null dB (-inf) treated as 0% + 40% -> 40% -> mul = 0.064
    srv.state.lock().input_vol_null = true;
    client
        .set_input_volume_pct("Mic/Aux", 40.0, true)
        .await
        .unwrap();
    let vol_reqs = srv.find_requests("SetInputVolume");
    assert_eq!(vol_reqs.len(), 2);
    assert_close(
        vol_reqs[1].data["inputVolumeMul"].as_f64().unwrap(),
        0.064,
        0.0001,
    );

    client
        .set_text_source("BannerText", "Hello Stream!")
        .await
        .unwrap();
    let txt_reqs = srv.find_requests("SetInputSettings");
    assert_eq!(txt_reqs.len(), 1);
    assert_eq!(
        txt_reqs[0].data.get("inputName").and_then(Value::as_str),
        Some("BannerText")
    );

    client
        .trigger_media_action("IntroClip", "restart")
        .await
        .unwrap();
    let med_reqs = srv.find_requests("TriggerMediaInputAction");
    assert_eq!(med_reqs.len(), 1);
    assert_eq!(
        med_reqs[0].data.get("mediaAction").and_then(Value::as_str),
        Some("OBS_WEBSOCKET_MEDIA_INPUT_ACTION_RESTART")
    );

    client
        .set_current_scene_transition("Move", 450)
        .await
        .unwrap();
    assert_eq!(srv.find_requests("SetCurrentSceneTransition").len(), 1);
    let dur_reqs = srv.find_requests("SetCurrentSceneTransitionDuration");
    assert_eq!(dur_reqs.len(), 1);
    assert_eq!(
        dur_reqs[0]
            .data
            .get("transitionDuration")
            .and_then(Value::as_i64),
        Some(450)
    );

    client.studio_mode_action("toggle").await.unwrap();
    assert_eq!(srv.find_requests("SetStudioModeEnabled").len(), 1);
    client.studio_mode_action("transition").await.unwrap();
    assert_eq!(srv.find_requests("TriggerStudioModeTransition").len(), 1);

    let resp = client
        .custom_request("CustomEcho", r#"{"who":"Alice"}"#)
        .await
        .unwrap();
    assert_eq!(resp.get("echoed").and_then(Value::as_str), Some("Alice"));

    client.disconnect().await;
}

// 5. TestOBSMuteCacheAndConnectedEvent
#[tokio::test]
async fn test_obs_mute_cache_and_connected_event() {
    let srv = MockObsServer::start(None, None).await;
    let connected = Arc::new(Mutex::new(Vec::<Event>::new()));
    let connected_cb = Arc::clone(&connected);

    let client = Client::new(
        Some(Arc::new(move |ev: Event| {
            if ev.event_type == "Connected" {
                connected_cb.lock().push(ev);
            }
        })),
        None,
    );

    client.connect(&srv.host, srv.port, "").await.unwrap();

    wait_until(Duration::from_secs(2), || connected.lock().len() == 1).await;

    assert_eq!(client.resolve_input_mute("mic/aux").await, Some(false));

    // set_input_mute_mode caches toggled state.
    client
        .set_input_mute_mode("Mic/Aux", "toggle")
        .await
        .unwrap();
    assert_eq!(client.resolve_input_mute("Mic/Aux").await, Some(true));

    // set_input_mute updates cache directly.
    client.set_input_mute("Mic/Aux", false).await.unwrap();
    assert_eq!(client.resolve_input_mute("Mic/Aux").await, Some(false));

    // Event cache updates: InputMuteStateChanged -> InputNameChanged -> InputRemoved.
    client.apply_event_state(&Event {
        event_type: "InputMuteStateChanged".to_string(),
        data: json!({"inputName": "Mic/Aux", "inputMuted": true})
            .as_object()
            .unwrap()
            .clone(),
    });
    assert_eq!(client.resolve_input_mute("Mic/Aux").await, Some(true));

    client.apply_event_state(&Event {
        event_type: "InputNameChanged".to_string(),
        data: json!({"oldInputName": "Mic/Aux", "inputName": "PodcastMic"})
            .as_object()
            .unwrap()
            .clone(),
    });
    assert_eq!(client.resolve_input_mute("PodcastMic").await, Some(true));

    client.apply_event_state(&Event {
        event_type: "InputRemoved".to_string(),
        data: json!({"inputName": "PodcastMic"})
            .as_object()
            .unwrap()
            .clone(),
    });
    // Server returns error for unknown "PodcastMic", so cache miss returns None.
    assert_eq!(client.resolve_input_mute("PodcastMic").await, None);

    client.disconnect().await;
}

// 6. TestOBSStreamAndRecordStateCache
#[tokio::test]
async fn test_obs_stream_and_record_state_cache() {
    let srv = MockObsServer::start(None, None).await;
    {
        let mut st = srv.state.lock();
        st.stream_active = true;
        st.record_active = false;
    }

    let snapshot = Arc::new(Mutex::new((false, false, false)));
    let snapshot_cb = Arc::clone(&snapshot);
    let client_slot: Arc<OnceLock<Client>> = Arc::new(OnceLock::new());
    let client_slot_cb = Arc::clone(&client_slot);

    let client = Client::new(
        Some(Arc::new(move |ev: Event| {
            if ev.event_type == "Connected" {
                let c = client_slot_cb.get().unwrap().clone();
                let snapshot_cb = Arc::clone(&snapshot_cb);
                tokio::spawn(async move {
                    let s = c.resolve_stream_active().await;
                    let r = c.resolve_record_active().await;
                    *snapshot_cb.lock() = (true, s, r);
                });
            }
        })),
        None,
    );
    let _ = client_slot.set(client.clone());

    // Disconnected resolves false.
    assert!(!client.resolve_stream_active().await);
    assert!(!client.resolve_record_active().await);

    client.connect(&srv.host, srv.port, "").await.unwrap();

    wait_until(Duration::from_secs(2), || snapshot.lock().0).await;

    let (_, stream_at_conn, record_at_conn) = *snapshot.lock();
    assert!(
        stream_at_conn,
        "stream status should be hydrated before Connected fires"
    );
    assert!(
        !record_at_conn,
        "record status should be hydrated before Connected fires"
    );

    // toggle_stream / toggle_record update cache directly from RPC outputActive responses.
    client.toggle_stream().await.unwrap();
    assert!(!client.resolve_stream_active().await);
    client.toggle_record().await.unwrap();
    assert!(client.resolve_record_active().await);

    // Live OBS events keep cache in sync.
    client.apply_event_state(&Event {
        event_type: "StreamStateChanged".to_string(),
        data: json!({"outputActive": true}).as_object().unwrap().clone(),
    });
    client.apply_event_state(&Event {
        event_type: "RecordStateChanged".to_string(),
        data: json!({"outputActive": false}).as_object().unwrap().clone(),
    });
    assert!(client.resolve_stream_active().await);
    assert!(!client.resolve_record_active().await);

    // Disconnect clears state back to false.
    client.disconnect().await;
    assert!(!client.resolve_stream_active().await);
    assert!(!client.resolve_record_active().await);
}

// 7. TestOBSClientConcurrentCallsStatusAndDisconnectRace
#[tokio::test]
async fn test_obs_client_concurrent_calls_status_and_disconnect_race() {
    let srv = MockObsServer::start(None, None).await;
    let status_count = Arc::new(Mutex::new(0usize));
    let status_cb = Arc::clone(&status_count);

    let client = Client::new(
        None,
        Some(Arc::new(move |_st| {
            *status_cb.lock() += 1;
        })),
    );

    client.connect(&srv.host, srv.port, "").await.unwrap();

    let mut handles = Vec::new();
    for _ in 0..3 {
        let c = client.clone();
        handles.push(tokio::spawn(async move {
            for _ in 0..15 {
                let _ = c
                    .call_with_timeout("GetVersion", None, Duration::from_secs(1))
                    .await;
                let _ = c.status();
                let _ = c.is_connected();
            }
        }));
    }

    let c = client.clone();
    let host = srv.host.clone();
    let port = srv.port;
    handles.push(tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(15)).await;
        c.start_auto_reconnect(&host, port, "");
        tokio::time::sleep(Duration::from_millis(15)).await;
        c.disconnect().await;
    }));

    for h in handles {
        h.await.unwrap();
    }

    assert!(*status_count.lock() >= 1);
}

// 8. Known OBS WebSocket v5 auth vector check.
#[test]
fn test_compute_auth_vector() {
    // Official OBS WebSocket v5 example vector:
    // password = "supersecretpassword", salt = "lM1GMEuimDEX0Y9s", challenge = "+IxH4CnCIqpX1rM9CSCJM3KZoKvGojXYhIyNTuWvAN8="
    let auth = compute_auth(
        "supersecretpassword",
        "lM1GMEuimDEX0Y9s",
        "+IxH4CnCIqpX1rM9CSCJM3KZoKvGojXYhIyNTuWvAN8=",
    );
    assert_eq!(auth, "ktM2LF0ukJ1bAEDCItaz+kWDVLrAuUaVsfHQpHFhGHs=");
}

// 9. Handshake auth failure and request timeout.
#[tokio::test]
async fn test_obs_auth_failure_and_call_timeout() {
    let srv = MockObsServer::start(Some(("right-pass", "salt1", "chal1")), None).await;
    let client = Client::new(None, None);

    let err = client
        .connect_with_timeout(&srv.host, srv.port, "wrong-pass", Duration::from_secs(2))
        .await
        .unwrap_err();
    assert!(matches!(err, ObsError::Handshake(_)));
    assert_eq!(client.status().state, ConnectionState::Error);

    client
        .connect(&srv.host, srv.port, "right-pass")
        .await
        .unwrap();

    srv.state.lock().stall_requests = true;
    let err = client
        .call_with_timeout("GetSceneList", None, Duration::from_millis(120))
        .await
        .unwrap_err();
    assert!(matches!(err, ObsError::Timeout));

    client.disconnect().await;
}

// 10. Custom request validation and OBS error response mapping.
#[tokio::test]
async fn test_obs_custom_request_validation_and_error_status() {
    let srv = MockObsServer::start(None, None).await;
    let client = Client::new(None, None);
    client.connect(&srv.host, srv.port, "").await.unwrap();

    assert!(matches!(
        client.custom_request("  ", "{}").await,
        Err(ObsError::InvalidInput(_))
    ));
    assert!(matches!(
        client.custom_request("CustomEcho", "{bad json").await,
        Err(ObsError::InvalidJson(_))
    ));

    let err = client.custom_request("FailMe", "{}").await.unwrap_err();
    assert!(matches!(
        err,
        ObsError::RequestFailed { code: 501, ref comment, .. } if comment == "boom"
    ));

    client.disconnect().await;
}

// 11. start_stream / stop_stream and ObsDisconnected event.
#[tokio::test]
async fn test_obs_start_stop_stream_and_disconnect_event() {
    let srv = MockObsServer::start(None, None).await;
    let saw_disconnect = Arc::new(Mutex::new(false));
    let saw_disconnect_cb = Arc::clone(&saw_disconnect);

    let client = Client::new(
        Some(Arc::new(move |ev: Event| {
            if ev.event_type == "ObsDisconnected" {
                *saw_disconnect_cb.lock() = true;
            }
        })),
        None,
    );

    client.connect(&srv.host, srv.port, "").await.unwrap();
    client.start_stream().await.unwrap();
    assert!(client.resolve_stream_active().await);
    client.stop_stream().await.unwrap();
    assert!(!client.resolve_stream_active().await);

    client.disconnect().await;
    wait_until(Duration::from_secs(2), || *saw_disconnect.lock()).await;
}
