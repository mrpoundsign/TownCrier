//! Streamer.bot WebSocket compatibility server/bridge, C# sidecar helpers,
//! and TikFinity outbound TikTok chat bridge.
//!
//! Ported from Go `internal/app/streamerbot_compat.go`.

use std::collections::HashMap;
use std::sync::{Arc, Weak};
use std::time::Duration;

use chrono::{TimeZone, Utc};
use serde_json::json;
use tc_compat_streamerbot::{
    BridgeEvent, BridgeState, BridgeStatus, WSActionInfo, WSBackend, WSBridge, WSBroadcasterInfo,
    WSBroadcasterPlatform, WSCodeTriggerInfo, WSCommandInfo, WSGlobalVar, WSServer, WSStateBackend,
    WSUserGlobalVar,
};
use tc_config::{
    parse_bot_list, BotCSharpScriptDef, Config, DEFAULT_STREAMER_BOT_HOST,
    DEFAULT_STREAMER_BOT_PORT, SECRET_STREAMER_BOT_BRIDGE_PASSWORD,
    SECRET_STREAMER_BOT_SERVER_PASSWORD,
};
use tc_pluginhost::PluginStatus;
use tc_proto::plugin::v1::{action_value, ActionArgs, ActionValue};

use crate::session::{run_sync, SBBridgeStatusFn, Session, SessionInner};

/// Capability declared by the optional .NET 8 Roslyn C# sidecar plugin.
pub const STREAMERBOT_CSHARP_CAPABILITY: &str = "compat.streamerbot.v1";
/// Default UUID for TownCrier-SBCompat.
pub const STREAMERBOT_CSHARP_DEFAULT_UUID: &str = "com.mrpoundsign.towncrier.sbcompat";

pub(crate) struct SessionSbBackend {
    weak: Weak<SessionInner>,
}

impl SessionSbBackend {
    fn session(&self) -> Option<Session> {
        Session::from_weak(&self.weak)
    }
}

impl WSStateBackend for SessionSbBackend {
    fn list_globals(&self, persisted: bool) -> Vec<WSGlobalVar> {
        let Some(s) = self.session() else {
            return Vec::new();
        };
        let Some(bot) = s.bot_engine() else {
            return Vec::new();
        };
        bot.store()
            .list_global_vars(!persisted)
            .into_iter()
            .map(|e| WSGlobalVar {
                name: e.key,
                value: parse_typed_bot_var_value(&e.kind, &e.value),
                last_write: (e.updated_at > 0)
                    .then(|| Utc.timestamp_opt(e.updated_at, 0).single())
                    .flatten(),
            })
            .collect()
    }

    fn get_global(&self, name: &str, persisted: bool) -> Option<WSGlobalVar> {
        let s = self.session()?;
        let bot = s.bot_engine()?;
        let e = bot.store().get_global_var(name, !persisted)?;
        Some(WSGlobalVar {
            name: e.key,
            value: parse_typed_bot_var_value(&e.kind, &e.value),
            last_write: (e.updated_at > 0)
                .then(|| Utc.timestamp_opt(e.updated_at, 0).single())
                .flatten(),
        })
    }

    fn list_user_globals(&self, platform: &str, variable: &str) -> Vec<WSUserGlobalVar> {
        let Some(s) = self.session() else {
            return Vec::new();
        };
        let Some(bot) = s.bot_engine() else {
            return Vec::new();
        };
        bot.store()
            .list_user_vars_by_key(platform, variable)
            .into_iter()
            .map(|e| WSUserGlobalVar {
                platform: e.platform,
                user_id: e.user_id.clone(),
                user_login: e.user_id.clone(),
                user_name: e.user_id,
                name: e.key,
                value: parse_typed_bot_var_value(&e.kind, &e.value),
                last_write: (e.updated_at > 0)
                    .then(|| Utc.timestamp_opt(e.updated_at, 0).single())
                    .flatten(),
            })
            .collect()
    }

    fn get_broadcaster(&self) -> WSBroadcasterInfo {
        let Some(s) = self.session() else {
            return WSBroadcasterInfo::default();
        };
        let conn_plats = s.connected_outbound_chat_platforms();
        let (bot_id, bot_login, bot_disp) = if s.inner.twitch_bot_oauth.has_token() {
            s.inner.twitch_bot_oauth.stored_user()
        } else {
            (String::new(), String::new(), String::new())
        };
        let mut plats = HashMap::new();
        let mut connected = Vec::new();
        let mut disconnected = Vec::new();

        for plat in ["twitch", "youtube", "kick"] {
            let (id, login, mut disp) = s.lookup_bot_broadcaster_info(plat);
            let is_conn = conn_plats.iter().any(|p| p == plat);
            if is_conn {
                connected.push(plat.to_string());
            } else {
                disconnected.push(plat.to_string());
            }
            if id.is_empty() && login.is_empty() && disp.is_empty() && !is_conn {
                continue;
            }
            if disp.is_empty() {
                disp = login.clone();
            }
            let mut bp = WSBroadcasterPlatform {
                user_id: id,
                user_login: login,
                user_name: disp,
                connected: is_conn,
                bot_user_id: String::new(),
                bot_user_login: String::new(),
                bot_user_name: String::new(),
            };
            if plat == "twitch" {
                bp.bot_user_id = bot_id.clone();
                bp.bot_user_login = bot_login.clone();
                bp.bot_user_name = bot_disp.clone();
            }
            plats.insert(plat.to_string(), bp);
        }

        WSBroadcasterInfo {
            platforms: plats,
            connected,
            disconnected,
        }
    }

    fn list_commands(&self) -> Vec<WSCommandInfo> {
        let Some(s) = self.session() else {
            return Vec::new();
        };
        let cfg = s.config_snapshot();
        cfg.bot
            .commands
            .iter()
            .map(|c| {
                let mut triggers = Vec::with_capacity(1 + c.aliases.len());
                if !c.trigger.trim().is_empty() {
                    triggers.push(c.trigger.clone());
                }
                for a in &c.aliases {
                    if !a.trim().is_empty() {
                        triggers.push(a.clone());
                    }
                }
                let name = if c.name.trim().is_empty() && !triggers.is_empty() {
                    triggers[0].clone()
                } else {
                    c.name.trim().to_string()
                };
                WSCommandInfo {
                    id: c.id.clone(),
                    name,
                    enabled: c.enabled,
                    group: String::new(),
                    commands: triggers,
                    case_sensitive: c.case_sensitive,
                    sources: command_platforms_bitmask(&c.platforms),
                }
            })
            .collect()
    }

    fn list_code_triggers(&self) -> Vec<WSCodeTriggerInfo> {
        let Some(s) = self.session() else {
            return Vec::new();
        };
        let mut out = Vec::new();
        let mut seen = std::collections::HashSet::new();
        let cfg = s.config_snapshot();
        for tr in &cfg.bot.triggers {
            if !tr.source.trim().eq_ignore_ascii_case("plugin_trigger") {
                continue;
            }
            let ev_name = tr.event_kind.trim();
            if ev_name.is_empty() || !seen.insert(ev_name.to_lowercase()) {
                continue;
            }
            let name = if tr.name.trim().is_empty() {
                ev_name
            } else {
                tr.name.trim()
            };
            out.push(WSCodeTriggerInfo {
                name: name.to_string(),
                event_name: ev_name.to_string(),
                category: "Custom".to_string(),
            });
        }
        if let Some(pm) = s.plugin_manager() {
            for p in pm.plugins() {
                for td in &p.triggers {
                    let ev_name = td.id.trim();
                    if ev_name.is_empty() || !seen.insert(ev_name.to_lowercase()) {
                        continue;
                    }
                    let cat = if td.category.trim().is_empty() {
                        &p.name
                    } else {
                        td.category.trim()
                    };
                    let name = if td.name.trim().is_empty() {
                        ev_name
                    } else {
                        td.name.trim()
                    };
                    out.push(WSCodeTriggerInfo {
                        name: name.to_string(),
                        event_name: ev_name.to_string(),
                        category: cat.to_string(),
                    });
                }
            }
        }
        out
    }

    fn execute_code_trigger(
        &self,
        trigger_name: &str,
        args: HashMap<String, String>,
    ) -> Result<(), String> {
        let clean = trigger_name.trim();
        if clean.is_empty() {
            return Err("triggerName is required".to_string());
        }
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        let bot = s
            .bot_engine()
            .ok_or_else(|| "bot engine unavailable".to_string())?;
        bot.on_plugin_trigger(clean, args);
        Ok(())
    }
}

impl WSBackend for SessionSbBackend {
    fn app_version(&self) -> String {
        "0.5.0-beta2".to_string()
    }

    fn instance_id(&self) -> String {
        self.session()
            .map(|s| s.inner.sb_instance_id.clone())
            .unwrap_or_default()
    }

    fn list_actions(&self) -> Vec<WSActionInfo> {
        let Some(s) = self.session() else {
            return Vec::new();
        };
        let cfg = s.config_snapshot();
        let mut trig_counts: HashMap<&str, usize> = HashMap::new();
        for c in &cfg.bot.commands {
            *trig_counts.entry(c.action_id.as_str()).or_insert(0) += 1;
        }
        for t in &cfg.bot.triggers {
            *trig_counts.entry(t.action_id.as_str()).or_insert(0) += 1;
        }
        for t in &cfg.bot.timers {
            *trig_counts.entry(t.action_id.as_str()).or_insert(0) += 1;
        }

        cfg.bot
            .actions
            .iter()
            .map(|a| {
                let group = if a.group.trim().is_empty() {
                    "None".to_string()
                } else {
                    a.group.trim().to_string()
                };
                WSActionInfo {
                    id: a.id.clone(),
                    name: a.name.clone(),
                    enabled: a.enabled,
                    group,
                    subaction_count: a.sub_actions.len() as i32,
                    trigger_count: trig_counts.get(a.id.as_str()).copied().unwrap_or(0) as i32,
                }
            })
            .collect()
    }

    fn do_action(
        &self,
        action_id: &str,
        action_name: &str,
        args: HashMap<String, String>,
    ) -> Result<(), String> {
        let target = if !action_id.trim().is_empty() {
            action_id.trim()
        } else {
            action_name.trim()
        };
        if target.is_empty() {
            return Err("action id or name is required".to_string());
        }
        let s = self.session().ok_or_else(|| "session closed".to_string())?;
        s.run_external_bot_action(target, args, false)
    }

    fn as_state_backend(&self) -> Option<&dyn WSStateBackend> {
        Some(self)
    }
}

pub(crate) fn command_platforms_bitmask(platforms: &[String]) -> i32 {
    let mut mask = 0;
    for p in platforms {
        match p.trim().to_lowercase().as_str() {
            "twitch" => mask |= 1,
            "youtube" => mask |= 2,
            "kick" => mask |= 8,
            _ => {}
        }
    }
    mask
}

pub(crate) fn parse_typed_bot_var_value(kind: &str, val: &str) -> serde_json::Value {
    match kind.trim().to_lowercase().as_str() {
        "int" | "integer" => {
            if let Ok(n) = val.trim().parse::<i64>() {
                return json!(n);
            }
        }
        "float" | "double" | "number" => {
            if let Ok(f) = val.trim().parse::<f64>() {
                return json!(f);
            }
        }
        "bool" | "boolean" => {
            if let Ok(b) = val.trim().parse::<bool>() {
                return json!(b);
            }
        }
        "list" | "array" => {
            return json!(parse_bot_list(val));
        }
        _ => {}
    }
    json!(val)
}

impl Session {
    pub(crate) fn init_streamerbot_compat(&self) {
        let backend: Arc<dyn WSBackend> = Arc::new(SessionSbBackend {
            weak: self.downgrade(),
        });
        let srv = WSServer::new(backend);
        *self.inner.sb_server.write() = Some(srv);

        let w_ev = self.downgrade();
        let w_st = self.downgrade();
        let bridge = WSBridge::new(
            Some(Arc::new(move |ev: BridgeEvent| {
                if let Some(s) = Session::from_weak(&w_ev) {
                    s.handle_streamerbot_bridge_event(ev);
                }
            })),
            Some(Arc::new(move |st: BridgeStatus| {
                if let Some(s) = Session::from_weak(&w_st) {
                    let cb = s.inner.sb_bridge_state.lock().on_status.clone();
                    if let Some(f) = cb {
                        f(st);
                    }
                }
            })),
        );
        *self.inner.sb_bridge.write() = Some(bridge);
    }

    fn handle_streamerbot_bridge_event(&self, ev: BridgeEvent) {
        let cfg = self.config_snapshot();
        if !cfg.bot.enabled || !cfg.bot.streamerbot.bridge_forward_events {
            return;
        }
        let Some(bot) = self.bot_engine() else {
            return;
        };
        let mut args = HashMap::new();
        args.insert("sbSource".to_string(), ev.source.clone());
        args.insert("sbEventType".to_string(), ev.event_type.clone());
        if !ev.timestamp.is_empty() {
            args.insert("sbTimeStamp".to_string(), ev.timestamp.clone());
        }
        for (k, v) in &ev.data {
            if v.is_null() {
                continue;
            }
            let s = match v {
                serde_json::Value::String(st) => st.clone(),
                other => other.to_string(),
            };
            args.insert(k.clone(), s);
        }
        if let Some(u) = ev.data.get("user").and_then(|v| v.as_object()) {
            if let Some(dn) = u.get("displayName").and_then(|v| v.as_str()) {
                if !dn.is_empty() {
                    args.insert("displayName".to_string(), dn.to_string());
                }
            }
            if let Some(nm) = u.get("name").and_then(|v| v.as_str()) {
                if !nm.is_empty() {
                    args.insert("user".to_string(), nm.to_string());
                }
            }
            if let Some(id) = u.get("id").and_then(|v| v.as_str()) {
                if !id.is_empty() {
                    args.insert("userId".to_string(), id.to_string());
                }
            }
        }
        let trig_id = format!("streamerbot.{}.{}", ev.source, ev.event_type);
        bot.on_plugin_trigger(trig_id.trim(), args);
    }

    pub(crate) fn sync_streamerbot_compat(&self, cfg: &Config) {
        let sb = &cfg.bot.streamerbot;
        if let Some(srv) = self.streamerbot_server() {
            srv.set_debug(sb.debug_logging);
            srv.set_password(self.streamerbot_server_password());
            srv.set_shared_enabled(sb.server_enabled);
            if sb.dedicated_listener {
                if !Self::is_test_build() || sb.server_port != DEFAULT_STREAMER_BOT_PORT {
                    let host = sb.server_host.clone();
                    let port = sb.server_port.max(0) as u16;
                    let srv_c = srv.clone();
                    let _ = run_sync(self.inner.rt_handle.as_ref(), async move {
                        srv_c.start_dedicated(&host, port).await
                    });
                }
            } else {
                let srv_c = srv.clone();
                run_sync(self.inner.rt_handle.as_ref(), async move {
                    srv_c.stop_dedicated().await;
                });
            }
        }

        let Some(bridge) = self.streamerbot_bridge() else {
            return;
        };
        let pw = self.streamerbot_bridge_password();
        let bridge_key = format!(
            "{}|{}|{}:{}{}|{}|{}",
            sb.bridge_enabled,
            sb.bridge_auto_reconnect,
            sb.bridge_host,
            sb.bridge_port,
            sb.bridge_endpoint,
            sb.bridge_forward_events,
            pw
        );
        let prev_key = {
            let mut st = self.inner.sb_bridge_state.lock();
            std::mem::replace(&mut st.last_key, bridge_key.clone())
        };
        if !sb.bridge_enabled {
            if bridge.status().state != BridgeState::Disconnected {
                run_sync(self.inner.rt_handle.as_ref(), async move {
                    bridge.disconnect().await;
                });
            }
            return;
        }
        if Self::is_test_build() {
            return;
        }
        if bridge_key != prev_key || bridge.status().state == BridgeState::Disconnected {
            let host = sb.bridge_host.clone();
            let port = sb.bridge_port.max(0) as u16;
            let endpoint = sb.bridge_endpoint.clone();
            let auto_reconnect = sb.bridge_auto_reconnect;
            let forward = sb.bridge_forward_events;
            if let Some(ref h) = self.inner.rt_handle {
                h.spawn(async move {
                    let _ = tokio::time::timeout(
                        Duration::from_secs(5),
                        bridge.connect(&host, port, &endpoint, &pw, auto_reconnect, forward),
                    )
                    .await;
                });
            }
        }
    }

    pub(crate) fn stop_streamerbot_compat(&self) {
        if let Some(srv) = self.streamerbot_server() {
            run_sync(self.inner.rt_handle.as_ref(), async move {
                srv.stop_dedicated().await;
            });
        }
        if let Some(bridge) = self.streamerbot_bridge() {
            run_sync(self.inner.rt_handle.as_ref(), async move {
                bridge.disconnect().await;
            });
        }
    }

    pub(crate) fn close_streamerbot_compat(&self) {
        if let Some(srv) = self.streamerbot_server() {
            run_sync(self.inner.rt_handle.as_ref(), async move {
                srv.close().await;
            });
        }
        if let Some(bridge) = self.streamerbot_bridge() {
            run_sync(self.inner.rt_handle.as_ref(), async move {
                bridge.close().await;
            });
        }
    }

    pub(crate) fn broadcast_streamerbot_custom_event(&self, event_name: &str, json_payload: &str) {
        if let Some(srv) = self.streamerbot_server() {
            if srv.is_active() {
                srv.broadcast_custom_event(event_name, json_payload);
            }
        }
    }

    pub fn streamerbot_server(&self) -> Option<WSServer> {
        self.inner.sb_server.read().clone()
    }

    pub fn streamerbot_bridge(&self) -> Option<WSBridge> {
        self.inner.sb_bridge.read().clone()
    }

    pub fn set_on_streamerbot_bridge_status(&self, f: Option<SBBridgeStatusFn>) {
        self.inner.sb_bridge_state.lock().on_status = f;
    }

    pub async fn connect_streamerbot_bridge(&self) -> Result<(), String> {
        let bridge = self
            .streamerbot_bridge()
            .ok_or_else(|| "streamer.bot bridge unavailable".to_string())?;
        let cfg = self.config();
        let sb = &cfg.bot.streamerbot;
        bridge
            .connect(
                &sb.bridge_host,
                sb.bridge_port.max(0) as u16,
                &sb.bridge_endpoint,
                &self.streamerbot_bridge_password(),
                sb.bridge_auto_reconnect,
                sb.bridge_forward_events,
            )
            .await
            .map_err(|e| e.to_string())
    }

    pub async fn disconnect_streamerbot_bridge(&self) {
        if let Some(bridge) = self.streamerbot_bridge() {
            bridge.disconnect().await;
        }
    }

    pub async fn test_streamerbot_bridge(
        &self,
        host: &str,
        port: u16,
        endpoint: &str,
        password: &str,
    ) -> Result<BridgeStatus, String> {
        let probe = WSBridge::new(None, None);
        let res = probe
            .connect(host, port, endpoint, password, false, false)
            .await;
        let st = probe.status();
        probe.close().await;
        res.map_err(|e| e.to_string())?;
        Ok(st)
    }

    pub fn streamerbot_server_password(&self) -> String {
        self.inner
            .secrets
            .get(SECRET_STREAMER_BOT_SERVER_PASSWORD)
            .unwrap_or_default()
    }

    pub fn set_streamerbot_server_password(&self, pw: &str) -> Result<(), String> {
        if pw.is_empty() {
            let _ = self
                .inner
                .secrets
                .delete(SECRET_STREAMER_BOT_SERVER_PASSWORD);
            if let Some(srv) = self.streamerbot_server() {
                srv.set_password("");
            }
            return Ok(());
        }
        self.inner
            .secrets
            .set(SECRET_STREAMER_BOT_SERVER_PASSWORD, pw)
            .map_err(|e| e.to_string())?;
        if let Some(srv) = self.streamerbot_server() {
            srv.set_password(pw);
        }
        Ok(())
    }

    pub fn streamerbot_bridge_password(&self) -> String {
        self.inner
            .secrets
            .get(SECRET_STREAMER_BOT_BRIDGE_PASSWORD)
            .unwrap_or_default()
    }

    pub fn set_streamerbot_bridge_password(&self, pw: &str) -> Result<(), String> {
        if pw.is_empty() {
            let _ = self
                .inner
                .secrets
                .delete(SECRET_STREAMER_BOT_BRIDGE_PASSWORD);
            return Ok(());
        }
        self.inner
            .secrets
            .set(SECRET_STREAMER_BOT_BRIDGE_PASSWORD, pw)
            .map_err(|e| e.to_string())
    }

    pub fn csharp_sidecar_plugin_uuid(&self) -> String {
        self.plugin_manager()
            .and_then(|pm| pm.find_running_plugin_by_capability(STREAMERBOT_CSHARP_CAPABILITY))
            .unwrap_or_default()
    }

    pub fn csharp_sidecar_status(&self) -> Option<PluginStatus> {
        self.plugin_manager()
            .and_then(|pm| pm.find_plugin_by_capability(STREAMERBOT_CSHARP_CAPABILITY))
    }

    pub fn compile_csharp_script(&self, script_id: &str) -> Result<(), String> {
        let cfg = self.config();
        let clean_id = script_id.trim();
        let found = cfg
            .bot
            .csharp_scripts
            .iter()
            .find(|s| s.id == clean_id)
            .cloned()
            .ok_or_else(|| format!("c# script {clean_id:?} not found in bot config"))?;
        self.compile_csharp_source(&found)
    }

    pub fn compile_csharp_source(&self, script: &BotCSharpScriptDef) -> Result<(), String> {
        let pm = self
            .plugin_manager()
            .ok_or_else(|| "plugin manager unavailable".to_string())?;
        let uuid = self.csharp_sidecar_plugin_uuid();
        if uuid.is_empty() {
            return Err("c# sidecar plugin is not running".to_string());
        }
        let refs_json = serde_json::to_string(&script.references).unwrap_or_else(|_| "[]".into());
        let mut args = HashMap::new();
        for (k, v) in [
            ("script_id", script.id.as_str()),
            ("script_name", script.name.as_str()),
            ("__tc_script_id", script.id.as_str()),
            ("__tc_script_name", script.name.as_str()),
            ("__tc_script_code", script.code.as_str()),
            ("__tc_script_refs", refs_json.as_str()),
        ] {
            args.insert(
                k.to_string(),
                ActionValue {
                    kind: Some(action_value::Kind::StringVal(v.to_string())),
                },
            );
        }
        pm.run_plugin_action(
            &tc_pluginhost::CancelToken::new().with_timeout(Duration::from_secs(30)),
            &uuid,
            "compile_csharp_script",
            Some(ActionArgs { args }),
        )
        .map(|_| ())
        .map_err(|e| e.to_string())
    }

    pub(crate) fn is_tiktok_outbound_chat_ready(&self) -> bool {
        let cfg = self.config_snapshot();
        let enabled = cfg
            .platforms
            .get("tiktok")
            .is_some_and(|p| p.tikfinity_outbound_enabled);
        if !enabled {
            return false;
        }
        self.streamerbot_server()
            .is_some_and(|srv| srv.is_active() && srv.client_count() > 0)
    }

    pub fn tikfinity_bridge_status(&self) -> (bool, bool, usize, String) {
        let cfg = self.config_snapshot();
        let enabled = cfg
            .platforms
            .get("tiktok")
            .is_some_and(|p| p.tikfinity_outbound_enabled);
        let sb = &cfg.bot.streamerbot;
        let host = if sb.server_host.trim().is_empty() {
            DEFAULT_STREAMER_BOT_HOST
        } else {
            sb.server_host.trim()
        };
        let port = if sb.server_port > 0 {
            sb.server_port
        } else {
            DEFAULT_STREAMER_BOT_PORT
        };
        let dedicated_addr = format!("ws://{host}:{port}/");
        let (sb_active, client_count) = self
            .streamerbot_server()
            .map(|srv| (srv.is_active(), srv.client_count()))
            .unwrap_or((false, 0));
        (enabled, sb_active, client_count, dedicated_addr)
    }

    pub(crate) fn send_tiktok_chat_via_tikfinity(&self, text: &str) -> Result<(), String> {
        let cfg = self.config_snapshot();
        let enabled = cfg
            .platforms
            .get("tiktok")
            .is_some_and(|p| p.tikfinity_outbound_enabled);
        if !enabled {
            return Err(
                "tiktok outbound chat via TikFinity is disabled (enable it on the TikTok tab)"
                    .to_string(),
            );
        }
        let srv = self.streamerbot_server().ok_or_else(|| {
            "streamer.bot WebSocket server is not running (enable it in Bot → SB Compat or on the TikTok tab)"
                .to_string()
        })?;
        if !srv.is_active() {
            return Err(
                "streamer.bot WebSocket server is not running (enable it in Bot → SB Compat or on the TikTok tab)"
                    .to_string(),
            );
        }
        if srv.client_count() == 0 {
            return Err(
                "no Streamer.bot WebSocket clients connected (connect TikFinity → Setup → Streamer.bot Connection)"
                    .to_string(),
            );
        }
        let raw = json!({
            "action": "sendChatbotMessage",
            "args": {
                "message": text,
            }
        });
        srv.broadcast_custom_event("sendChatbotMessage", &raw.to_string());
        Ok(())
    }
}
