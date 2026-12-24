use std::collections::BTreeMap;
use std::sync::Arc;

use parking_lot::Mutex;
use reqwest::Client;
use serde_json::json;
use tc_proto::control::v1::{PanicAction, QueueAction, StateSnapshot};

use crate::actions_api::{
    ActionProvider, ExternalActionCatalog, ExternalActionSettingField, ExternalActionSettingOption,
    ExternalActionVisual, ExternalBotAction, ExternalPluginAction,
};
use crate::server::{Controller, Server, SpeakRequest};

struct MockActionController {
    catalog: ExternalActionCatalog,
    state: Mutex<MockActionState>,
}

#[derive(Default)]
struct MockActionState {
    last_bot: String,
    last_bot_arg: BTreeMap<String, String>,
    last_bot_run_immediately: bool,
    last_plug: String,
    last_plug_ac: String,
    last_plug_ar: BTreeMap<String, String>,
}

impl Controller for MockActionController {
    fn snapshot_state(&self) -> StateSnapshot {
        StateSnapshot::default()
    }
    fn set_control_tts_mode(
        &self,
        _mode: &str,
        _idle_timeout_sec: Option<i32>,
    ) -> Result<(), String> {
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
    fn as_action_provider(&self) -> Option<&dyn ActionProvider> {
        Some(self)
    }
}

impl ActionProvider for MockActionController {
    fn list_external_actions(&self) -> ExternalActionCatalog {
        self.catalog.clone()
    }

    fn run_external_bot_action(
        &self,
        action_id_or_name: &str,
        args: BTreeMap<String, String>,
        run_immediately: bool,
    ) -> Result<(), String> {
        if action_id_or_name == "missing" {
            return Err("not found".to_string());
        }
        let mut st = self.state.lock();
        st.last_bot = action_id_or_name.to_string();
        st.last_bot_arg = args;
        st.last_bot_run_immediately = run_immediately;
        Ok(())
    }

    fn run_external_plugin_action(
        &self,
        plugin_uuid: &str,
        action_id: &str,
        args: BTreeMap<String, String>,
    ) -> Result<(), String> {
        if plugin_uuid.is_empty() || action_id.is_empty() {
            return Err("missing ids".to_string());
        }
        let mut st = self.state.lock();
        st.last_plug = plugin_uuid.to_string();
        st.last_plug_ac = action_id.to_string();
        st.last_plug_ar = args;
        Ok(())
    }
}

#[tokio::test]
async fn http_external_actions_endpoints() {
    let ctrl = Arc::new(MockActionController {
        catalog: ExternalActionCatalog {
            bot_actions: vec![ExternalBotAction {
                id: "act-1".to_string(),
                name: "Announce Live".to_string(),
                group: String::new(),
                enabled: true,
                queue_id: "default".to_string(),
                default_title: "Announce".to_string(),
                default_color: "#22C55E".to_string(),
                default_image: "data:image/svg+xml;base64,botdef".to_string(),
                hide_title: true,
                visual: Some(ExternalActionVisual {
                    title: "MIC".to_string(),
                    subtitle: "LIVE".to_string(),
                    color: "#22C55E".to_string(),
                    image: "data:image/svg+xml;base64,botlive".to_string(),
                    ..Default::default()
                }),
            }],
            plugin_actions: vec![ExternalPluginAction {
                plugin_uuid: "com.github.mrpoundsign.crowddj".to_string(),
                plugin_name: "CrowdDJ".to_string(),
                action_id: "skip".to_string(),
                action_name: "Skip Song".to_string(),
                description: String::new(),
                controllers: vec!["Keypad".to_string()],
                default_title: "SKIP".to_string(),
                default_color: "#06B6D4".to_string(),
                default_image: "data:image/svg+xml;utf8,test".to_string(),
                hide_title: true,
                settings_schema: vec![ExternalActionSettingField {
                    key: "mode".to_string(),
                    label: "Mode".to_string(),
                    field_type: "select".to_string(),
                    section: String::new(),
                    default: Some(json!("toggle")),
                    placeholder: String::new(),
                    help: String::new(),
                    options: vec![ExternalActionSettingOption {
                        label: "Toggle".to_string(),
                        value: "toggle".to_string(),
                    }],
                    file_extensions: Vec::new(),
                    required: false,
                }],
                visual: Some(ExternalActionVisual {
                    title: "SKIP".to_string(),
                    subtitle: "Queue: 2".to_string(),
                    color: "#06B6D4".to_string(),
                    image: "data:image/svg+xml;utf8,live".to_string(),
                    ..Default::default()
                }),
            }],
        },
        state: Mutex::new(MockActionState::default()),
    });

    let srv = Server::new(ctrl.clone());
    srv.start("127.0.0.1", 0, "").await.expect("start server");
    let base = format!("http://{}", srv.addr());
    let client = Client::new();

    let resp = client
        .get(format!("{base}/api/actions"))
        .send()
        .await
        .expect("get actions");
    assert_eq!(resp.status(), 200);
    let cat: ExternalActionCatalog = resp.json().await.expect("decode catalog");
    assert_eq!(cat.bot_actions.len(), 1);
    assert_eq!(cat.bot_actions[0].default_color, "#22C55E");
    assert!(cat.bot_actions[0].hide_title);
    assert_eq!(
        cat.bot_actions[0].visual.as_ref().expect("visual").subtitle,
        "LIVE"
    );
    assert_eq!(cat.plugin_actions.len(), 1);
    assert_eq!(cat.plugin_actions[0].action_id, "skip");
    assert!(cat.plugin_actions[0].hide_title);
    assert_eq!(cat.plugin_actions[0].settings_schema.len(), 1);
    assert_eq!(cat.plugin_actions[0].settings_schema[0].key, "mode");
    assert_eq!(
        cat.plugin_actions[0]
            .visual
            .as_ref()
            .expect("visual")
            .subtitle,
        "Queue: 2"
    );

    let bot_resp = client
        .post(format!("{base}/api/bot/run"))
        .json(&json!({"action_id": "act-1", "args": {"user": "tester"}}))
        .send()
        .await
        .expect("post bot run");
    assert_eq!(bot_resp.status(), 200);
    {
        let st = ctrl.state.lock();
        assert_eq!(st.last_bot, "act-1");
        assert_eq!(
            st.last_bot_arg.get("user").map(String::as_str),
            Some("tester")
        );
        assert!(!st.last_bot_run_immediately);
    }

    let bot_imm_resp = client
        .post(format!("{base}/api/bot/run"))
        .json(&json!({"action_id": "act-1", "run_immediately": true}))
        .send()
        .await
        .expect("post bot run immediate");
    assert_eq!(bot_imm_resp.status(), 200);
    assert!(ctrl.state.lock().last_bot_run_immediately);

    let plug_resp = client
        .post(format!("{base}/api/plugins/run"))
        .json(&json!({
            "plugin_uuid": "com.github.mrpoundsign.crowddj",
            "action_id": "skip",
            "args": {"reason": "deck"}
        }))
        .send()
        .await
        .expect("post plugin run");
    assert_eq!(plug_resp.status(), 200);
    {
        let st = ctrl.state.lock();
        assert_eq!(st.last_plug, "com.github.mrpoundsign.crowddj");
        assert_eq!(st.last_plug_ac, "skip");
        assert_eq!(
            st.last_plug_ar.get("reason").map(String::as_str),
            Some("deck")
        );
    }

    // Regression: Go PoundControl-TownCrier marshals nil map[string]string as "args": null.
    let plug_null_resp = client
        .post(format!("{base}/api/plugins/run"))
        .json(&json!({
            "plugin_uuid": "com.github.mrpoundsign.crowddj",
            "action_id": "play_pause",
            "args": null
        }))
        .send()
        .await
        .expect("post plugin run with null args");
    assert_eq!(plug_null_resp.status(), 200);
    {
        let st = ctrl.state.lock();
        assert_eq!(st.last_plug, "com.github.mrpoundsign.crowddj");
        assert_eq!(st.last_plug_ac, "play_pause");
        assert!(st.last_plug_ar.is_empty());
    }

    let plug_scalar_resp = client
        .post(format!("{base}/api/plugins/run"))
        .json(&json!({
            "plugin_uuid": "com.github.mrpoundsign.crowddj",
            "action_id": "volume",
            "args": {"step": 5, "mute": false, "ignored": null}
        }))
        .send()
        .await
        .expect("post plugin run with scalar args");
    assert_eq!(plug_scalar_resp.status(), 200);
    {
        let st = ctrl.state.lock();
        assert_eq!(st.last_plug_ar.get("step").map(String::as_str), Some("5"));
        assert_eq!(
            st.last_plug_ar.get("mute").map(String::as_str),
            Some("false")
        );
        assert!(!st.last_plug_ar.contains_key("ignored"));
    }

    let bot_null_resp = client
        .post(format!("{base}/api/bot/run"))
        .json(&json!({
            "action_id": "act-1",
            "args": null,
            "run_immediately": null
        }))
        .send()
        .await
        .expect("post bot run with null fields");
    assert_eq!(bot_null_resp.status(), 200);
    {
        let st = ctrl.state.lock();
        assert_eq!(st.last_bot, "act-1");
        assert!(st.last_bot_arg.is_empty());
        assert!(!st.last_bot_run_immediately);
    }

    srv.stop().await;
}
