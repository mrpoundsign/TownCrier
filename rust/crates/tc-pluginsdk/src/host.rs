//! Host capability wrapper and typed `SettingsMap` / `ActionArgs` helpers.

use std::collections::HashMap;
use std::sync::Arc;

use parking_lot::RwLock;
use tc_proto::plugin::v1 as pb;

use crate::errors::{from_proto, ApiError, SdkError};

/// Transport abstraction backing `Host` capability calls.
pub trait HostTransport: Send + Sync {
    fn call(&self, req: pb::PluginEnvelope) -> Result<pb::HostCallResponse, SdkError>;
}

/// Host local time zone metadata supplied during `Init`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HostLocation {
    pub tz_name: String,
    pub utc_offset_seconds: i32,
}

/// Exposes TownCrier's versioned Protobuf capabilities to a running plugin.
pub struct Host {
    tr: Option<Arc<dyn HostTransport>>,
    loc: RwLock<Option<HostLocation>>,
}

impl Host {
    /// Creates a `Host` backed by the provided transport.
    pub fn new(tr: Arc<dyn HostTransport>) -> Self {
        Self {
            tr: Some(tr),
            loc: RwLock::new(None),
        }
    }

    /// Creates a disconnected `Host` that returns `ERROR_CODE_HOST_NOT_READY` on calls.
    pub fn disconnected() -> Self {
        Self {
            tr: None,
            loc: RwLock::new(None),
        }
    }

    pub(crate) fn set_host_location(&self, tz_name: &str, utc_offset_seconds: i32) {
        let trimmed = tz_name.trim();
        if trimmed.is_empty() && utc_offset_seconds == 0 {
            return;
        }
        let name = if trimmed.is_empty() { "Local" } else { trimmed };
        *self.loc.write() = Some(HostLocation {
            tz_name: name.to_owned(),
            utc_offset_seconds,
        });
    }

    /// Returns the host's local time zone supplied at `Init`, if any.
    pub fn host_location(&self) -> Option<HostLocation> {
        self.loc.read().clone()
    }

    fn call(&self, req: pb::PluginEnvelope) -> Result<pb::HostCallResponse, SdkError> {
        let tr = self.tr.as_ref().ok_or_else(|| {
            ApiError::new(
                pb::ErrorCode::HostNotReady,
                "host transport is not initialized",
            )
        })?;
        let resp = tr.call(req)?;
        if !resp.ok {
            if let Some(api_err) = from_proto(resp.error.as_ref()) {
                return Err(SdkError::Api(api_err));
            }
            return Err(SdkError::Message(
                "host call failed without error details".into(),
            ));
        }
        Ok(resp)
    }

    pub fn log(&self, level: pb::LogLevel, msg: impl Into<String>) {
        let _ = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::Log(pb::LogRequest {
                level: level as i32,
                message: msg.into(),
            })),
        });
    }

    pub fn speak(
        &self,
        text: impl Into<String>,
        voice_id: impl Into<String>,
        speed: f32,
        priority: i32,
        username: impl Into<String>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::Speak(pb::SpeakRequest {
                text: text.into(),
                voice_id: voice_id.into(),
                speed,
                priority,
                username: username.into(),
            })),
        })?;
        Ok(())
    }

    pub fn get_global_settings(&self) -> Result<pb::SettingsMap, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GetGlobalSettings(
                pb::GetGlobalSettingsRequest {},
            )),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::GlobalSettings(gs)) => {
                gs.settings.unwrap_or_default()
            }
            _ => pb::SettingsMap::default(),
        })
    }

    pub fn save_global_settings(&self, settings: pb::SettingsMap) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveGlobalSettings(
                pb::SaveGlobalSettingsRequest {
                    settings: Some(settings),
                },
            )),
        })?;
        Ok(())
    }

    pub fn set_timer(
        &self,
        timer_id: impl Into<String>,
        context: impl Into<String>,
        interval_ms: u32,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SetTimer(
                pb::SetTimerRequest {
                    timer_id: timer_id.into(),
                    context: context.into(),
                    interval_ms,
                },
            )),
        })?;
        Ok(())
    }

    pub fn http_do(&self, mut req: pb::HttpRequest) -> Result<Option<pb::HttpResponse>, SdkError> {
        req.r#async = false;
        req.async_id.clear();
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::HttpRequest(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::HttpResponse(r)) => Some(r),
            _ => None,
        })
    }

    pub fn http_fetch_async(
        &self,
        async_id: impl Into<String>,
        mut req: pb::HttpRequest,
    ) -> Result<(), SdkError> {
        req.r#async = true;
        req.async_id = async_id.into();
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::HttpRequest(req)),
        })?;
        Ok(())
    }

    pub fn kv_get(&self, key: impl Into<String>) -> Result<(Vec<u8>, bool), SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::KvGet(pb::KvGetRequest {
                key: key.into(),
            })),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::KvGet(kv)) => (kv.value, kv.found),
            _ => (Vec::new(), false),
        })
    }

    pub fn kv_set(&self, key: impl Into<String>, value: Vec<u8>) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::KvSet(pb::KvSetRequest {
                key: key.into(),
                value,
            })),
        })?;
        Ok(())
    }

    pub fn kv_delete(&self, key: impl Into<String>) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::KvDelete(
                pb::KvDeleteRequest { key: key.into() },
            )),
        })?;
        Ok(())
    }

    pub fn kv_list(&self, prefix: impl Into<String>, limit: u32) -> Result<Vec<String>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::KvList(pb::KvListRequest {
                prefix: prefix.into(),
                limit,
            })),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::KvList(kv)) => kv.keys,
            _ => Vec::new(),
        })
    }

    pub fn overlay_broadcast(
        &self,
        event_name: impl Into<String>,
        json_payload: impl Into<String>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::OverlayBroadcast(
                pb::OverlayBroadcastRequest {
                    event_name: event_name.into(),
                    json_payload: json_payload.into(),
                },
            )),
        })?;
        Ok(())
    }

    pub fn send_ui_snapshot(&self, snap: pb::UiSnapshot) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::PushUiSnapshot(snap)),
        })?;
        Ok(())
    }

    pub fn send_ui_patch(&self, batch: pb::UiPatchBatch) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::PushUiPatch(batch)),
        })?;
        Ok(())
    }

    pub fn send_chat(&self, req: pb::SendChatRequest) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SendChat(req)),
        })?;
        Ok(())
    }

    pub fn moderate(&self, req: pb::ModerateRequest) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::Moderate(req)),
        })?;
        Ok(())
    }

    pub fn get_var(
        &self,
        scope: pb::VarScope,
        platform: impl Into<String>,
        user_id: impl Into<String>,
        key: impl Into<String>,
    ) -> Result<(Option<pb::ActionValue>, bool), SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GetVar(pb::GetVarRequest {
                scope: scope as i32,
                platform: platform.into(),
                user_id: user_id.into(),
                key: key.into(),
            })),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::GetVar(gv)) => (gv.value, gv.found),
            _ => (None, false),
        })
    }

    pub fn set_var(
        &self,
        scope: pb::VarScope,
        platform: impl Into<String>,
        user_id: impl Into<String>,
        key: impl Into<String>,
        val: Option<pb::ActionValue>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SetVar(pb::SetVarRequest {
                scope: scope as i32,
                platform: platform.into(),
                user_id: user_id.into(),
                key: key.into(),
                value: val,
                delete: false,
            })),
        })?;
        Ok(())
    }

    pub fn delete_var(
        &self,
        scope: pb::VarScope,
        platform: impl Into<String>,
        user_id: impl Into<String>,
        key: impl Into<String>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SetVar(pb::SetVarRequest {
                scope: scope as i32,
                platform: platform.into(),
                user_id: user_id.into(),
                key: key.into(),
                value: None,
                delete: true,
            })),
        })?;
        Ok(())
    }

    pub fn emit_trigger(
        &self,
        trigger_id: impl Into<String>,
        args: Option<pb::ActionArgs>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::EmitTrigger(
                pb::EmitTriggerRequest {
                    trigger_id: trigger_id.into(),
                    args,
                },
            )),
        })?;
        Ok(())
    }

    pub fn run_bot_action(
        &self,
        action_id_or_name: impl Into<String>,
        args: Option<pb::ActionArgs>,
        run_immediately: bool,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::RunBotAction(
                pb::RunBotActionRequest {
                    action_id_or_name: action_id_or_name.into(),
                    args,
                    run_immediately,
                },
            )),
        })?;
        Ok(())
    }

    pub fn update_action_visual(&self, st: pb::ActionVisualState) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::UpdateActionVisual(st)),
        })?;
        Ok(())
    }

    pub fn obs_call(&self, req: pb::ObsRequest) -> Result<Option<pb::ObsResponse>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ObsRequest(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::ObsResponse(r)) => Some(r),
            _ => None,
        })
    }

    pub fn play_sound(
        &self,
        file_path: impl Into<String>,
        volume: f32,
        finish_before_continuing: bool,
    ) -> Result<f64, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::PlaySound(
                pb::PlaySoundRequest {
                    file_path: file_path.into(),
                    volume,
                    finish_before_continuing,
                },
            )),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::PlaySound(ps)) => ps.duration_seconds,
            _ => 0.0,
        })
    }

    pub fn group_op(&self, req: pb::GroupRequest) -> Result<Option<pb::GroupResponse>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GroupRequest(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::GroupResponse(r)) => Some(r),
            _ => None,
        })
    }

    pub fn list_vars(&self, req: pb::ListVarsRequest) -> Result<Vec<pb::VarItem>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ListVars(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::ListVars(lv)) => lv.items,
            _ => Vec::new(),
        })
    }

    pub fn platform_action(
        &self,
        req: pb::PlatformActionRequest,
    ) -> Result<Option<pb::PlatformActionResponse>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::PlatformAction(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::PlatformAction(r)) => Some(r),
            _ => None,
        })
    }

    pub fn bot_control(
        &self,
        req: pb::BotControlRequest,
    ) -> Result<Option<pb::BotControlResponse>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::BotControl(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::BotControl(r)) => Some(r),
            _ => None,
        })
    }

    pub fn ws_connect(
        &self,
        conn_id: impl Into<String>,
        raw_url: impl Into<String>,
        headers: HashMap<String, String>,
        subprotocols: Vec<String>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::WsConnect(
                pb::WsConnectRequest {
                    conn_id: conn_id.into(),
                    url: raw_url.into(),
                    headers,
                    subprotocols,
                },
            )),
        })?;
        Ok(())
    }

    pub fn ws_send_text(
        &self,
        conn_id: impl Into<String>,
        text: impl Into<String>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::WsSend(pb::WsSendRequest {
                conn_id: conn_id.into(),
                text: text.into(),
                binary: Vec::new(),
                is_binary: false,
            })),
        })?;
        Ok(())
    }

    pub fn ws_send_binary(
        &self,
        conn_id: impl Into<String>,
        data: Vec<u8>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::WsSend(pb::WsSendRequest {
                conn_id: conn_id.into(),
                text: String::new(),
                binary: data,
                is_binary: true,
            })),
        })?;
        Ok(())
    }

    pub fn ws_close(
        &self,
        conn_id: impl Into<String>,
        code: i32,
        reason: impl Into<String>,
    ) -> Result<(), SdkError> {
        self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::WsClose(pb::WsCloseRequest {
                conn_id: conn_id.into(),
                code,
                reason: reason.into(),
            })),
        })?;
        Ok(())
    }

    pub fn query_event_logs(
        &self,
        req: pb::QueryEventLogsRequest,
    ) -> Result<Option<pb::QueryEventLogsResponse>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::QueryEventLogs(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::QueryEventLogs(r)) => Some(r),
            _ => None,
        })
    }

    pub fn list_sessions(&self, limit: u32) -> Result<Option<pb::ListSessionsResponse>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::ListSessions(
                pb::ListSessionsRequest { limit },
            )),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::ListSessions(r)) => Some(r),
            _ => None,
        })
    }

    pub fn save_export_file(
        &self,
        filename: impl Into<String>,
        data: Vec<u8>,
    ) -> Result<String, SdkError> {
        self.save_export_file_to_setting(filename, data, "")
    }

    pub fn save_export_file_to_setting(
        &self,
        filename: impl Into<String>,
        data: Vec<u8>,
        target_setting_key: impl Into<String>,
    ) -> Result<String, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::SaveExportFile(
                pb::SaveExportFileRequest {
                    filename: filename.into(),
                    data,
                    target_setting_key: target_setting_key.into(),
                },
            )),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::SaveExportFile(r)) => r.saved_path,
            _ => String::new(),
        })
    }

    pub fn get_overlay_theme(&self) -> Result<HashMap<String, String>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GetOverlayTheme(
                pb::GetOverlayThemeRequest {},
            )),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::OverlayTheme(r)) => r.css_vars,
            _ => HashMap::new(),
        })
    }

    pub fn get_chat_filter_config(
        &self,
    ) -> Result<Option<pb::GetChatFilterConfigResponse>, SdkError> {
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::GetChatFilterConfig(
                pb::GetChatFilterConfigRequest {},
            )),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::ChatFilterConfig(r)) => Some(r),
            _ => None,
        })
    }

    pub fn llm_chat(
        &self,
        req: pb::LlmChatRequest,
    ) -> Result<Option<pb::LlmChatResponse>, SdkError> {
        if req.messages.is_empty() {
            return Err(ApiError::new(
                pb::ErrorCode::InvalidArgument,
                "LLMChat requires at least one message",
            )
            .into());
        }
        let resp = self.call(pb::PluginEnvelope {
            request_id: 0,
            payload: Some(pb::plugin_envelope::Payload::LlmChat(req)),
        })?;
        Ok(match resp.result {
            Some(pb::host_call_response::Result::LlmChat(r)) => Some(r),
            _ => None,
        })
    }
}

pub fn action_value_string(v: impl Into<String>) -> pb::ActionValue {
    pb::ActionValue {
        kind: Some(pb::action_value::Kind::StringVal(v.into())),
    }
}

pub fn action_value_int(v: i64) -> pb::ActionValue {
    pb::ActionValue {
        kind: Some(pb::action_value::Kind::IntVal(v)),
    }
}

pub fn action_value_float(v: f64) -> pb::ActionValue {
    pb::ActionValue {
        kind: Some(pb::action_value::Kind::DoubleVal(v)),
    }
}

pub fn action_value_bool(v: bool) -> pb::ActionValue {
    pb::ActionValue {
        kind: Some(pb::action_value::Kind::BoolVal(v)),
    }
}

pub fn get_arg_string(a: Option<&pb::ActionArgs>, key: &str, fallback: &str) -> String {
    let Some(av) = a.and_then(|m| m.args.get(key)) else {
        return fallback.to_owned();
    };
    match &av.kind {
        Some(pb::action_value::Kind::StringVal(s)) => s.clone(),
        Some(pb::action_value::Kind::IntVal(i)) => i.to_string(),
        Some(pb::action_value::Kind::DoubleVal(f)) => f.to_string(),
        Some(pb::action_value::Kind::BoolVal(b)) => {
            if *b {
                "true".into()
            } else {
                "false".into()
            }
        }
        None => fallback.to_owned(),
    }
}

pub fn set_arg_string(a: &mut pb::ActionArgs, key: impl Into<String>, val: impl Into<String>) {
    a.args.insert(key.into(), action_value_string(val));
}

pub fn set_arg_int(a: &mut pb::ActionArgs, key: impl Into<String>, val: i64) {
    a.args.insert(key.into(), action_value_int(val));
}

pub fn set_arg_float(a: &mut pb::ActionArgs, key: impl Into<String>, val: f64) {
    a.args.insert(key.into(), action_value_float(val));
}

pub fn set_arg_bool(a: &mut pb::ActionArgs, key: impl Into<String>, val: bool) {
    a.args.insert(key.into(), action_value_bool(val));
}

pub fn get_setting_string(m: Option<&pb::SettingsMap>, key: &str, fallback: &str) -> String {
    let Some(sv) = m.and_then(|map| map.values.get(key)) else {
        return fallback.to_owned();
    };
    match &sv.kind {
        Some(pb::setting_value::Kind::StringVal(s)) => s.clone(),
        Some(pb::setting_value::Kind::InfoVal(info)) => info.text.clone(),
        Some(pb::setting_value::Kind::LinkVal(link)) => link.url.clone(),
        Some(pb::setting_value::Kind::NumberVal(n)) => n.to_string(),
        Some(pb::setting_value::Kind::BoolVal(b)) => {
            if *b {
                "true".into()
            } else {
                "false".into()
            }
        }
        _ => fallback.to_owned(),
    }
}

pub fn get_setting_number(m: Option<&pb::SettingsMap>, key: &str, fallback: f64) -> f64 {
    match m
        .and_then(|map| map.values.get(key))
        .and_then(|sv| sv.kind.as_ref())
    {
        Some(pb::setting_value::Kind::NumberVal(n)) => *n,
        _ => fallback,
    }
}

pub fn get_setting_bool(m: Option<&pb::SettingsMap>, key: &str, fallback: bool) -> bool {
    match m
        .and_then(|map| map.values.get(key))
        .and_then(|sv| sv.kind.as_ref())
    {
        Some(pb::setting_value::Kind::BoolVal(b)) => *b,
        _ => fallback,
    }
}

pub fn set_setting_string(m: &mut pb::SettingsMap, key: impl Into<String>, val: impl Into<String>) {
    m.values.insert(
        key.into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::StringVal(val.into())),
        },
    );
}

pub fn set_setting_number(m: &mut pb::SettingsMap, key: impl Into<String>, val: f64) {
    m.values.insert(
        key.into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::NumberVal(val)),
        },
    );
}

pub fn set_setting_bool(m: &mut pb::SettingsMap, key: impl Into<String>, val: bool) {
    m.values.insert(
        key.into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::BoolVal(val)),
        },
    );
}

pub fn set_setting_info(
    m: &mut pb::SettingsMap,
    key: impl Into<String>,
    text: impl Into<String>,
    copyable: bool,
) {
    m.values.insert(
        key.into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::InfoVal(pb::InfoValue {
                text: text.into(),
                copyable,
            })),
        },
    );
}

pub fn set_setting_link(
    m: &mut pb::SettingsMap,
    key: impl Into<String>,
    raw_url: impl Into<String>,
    label: impl Into<String>,
) {
    m.values.insert(
        key.into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::LinkVal(pb::LinkValue {
                url: raw_url.into(),
                label: label.into(),
            })),
        },
    );
}

pub fn set_setting_button(
    m: &mut pb::SettingsMap,
    key: impl Into<String>,
    label: impl Into<String>,
    disabled: bool,
) {
    m.values.insert(
        key.into(),
        pb::SettingValue {
            kind: Some(pb::setting_value::Kind::ButtonVal(pb::ButtonValue {
                label: label.into(),
                disabled,
            })),
        },
    );
}

#[cfg(test)]
mod tests {
    use super::*;

    // Mirrors Go: TestSettingsMapHelpers
    #[test]
    fn settings_map_helpers() {
        let mut m = pb::SettingsMap::default();
        set_setting_string(&mut m, "name", "TownCrier");
        set_setting_number(&mut m, "limit", 42.0);
        set_setting_bool(&mut m, "enabled", true);
        set_setting_info(&mut m, "status", "Connected", true);
        set_setting_link(&mut m, "auth", "https://example.com", "Authorize");
        set_setting_button(&mut m, "btn", "Click", false);

        assert_eq!(get_setting_string(Some(&m), "name", ""), "TownCrier");
        assert_eq!(get_setting_number(Some(&m), "limit", 0.0), 42.0);
        assert!(get_setting_bool(Some(&m), "enabled", false));
        assert_eq!(get_setting_string(Some(&m), "status", ""), "Connected");
        assert_eq!(
            get_setting_string(Some(&m), "auth", ""),
            "https://example.com"
        );
        assert_eq!(get_setting_string(Some(&m), "limit", ""), "42");
        assert_eq!(get_setting_string(Some(&m), "enabled", ""), "true");
        assert_eq!(get_setting_string(Some(&m), "missing", "fb"), "fb");
        assert_eq!(get_setting_string(None, "name", "fb"), "fb");
    }

    #[test]
    fn action_args_helpers() {
        let mut args = pb::ActionArgs::default();
        set_arg_string(&mut args, "s", "hello");
        set_arg_int(&mut args, "i", 7);
        set_arg_float(&mut args, "f", 2.5);
        set_arg_bool(&mut args, "b", true);

        assert_eq!(get_arg_string(Some(&args), "s", ""), "hello");
        assert_eq!(get_arg_string(Some(&args), "i", ""), "7");
        assert_eq!(get_arg_string(Some(&args), "f", ""), "2.5");
        assert_eq!(get_arg_string(Some(&args), "b", ""), "true");
        assert_eq!(get_arg_string(Some(&args), "nope", "fallback"), "fallback");
    }

    #[test]
    fn llm_chat_rejects_empty_messages() {
        let h = Host::disconnected();
        let err = h.llm_chat(pb::LlmChatRequest::default()).unwrap_err();
        match err {
            SdkError::Api(a) => assert_eq!(a.code, pb::ErrorCode::InvalidArgument),
            other => panic!("expected ApiError::InvalidArgument, got {other:?}"),
        }
    }

    #[test]
    fn host_location_defaults_blank_tz_to_local() {
        let h = Host::disconnected();
        assert!(h.host_location().is_none());

        h.set_host_location("", 0);
        assert!(h.host_location().is_none());

        h.set_host_location("", -28800);
        assert_eq!(
            h.host_location(),
            Some(HostLocation {
                tz_name: "Local".into(),
                utc_offset_seconds: -28800,
            })
        );

        h.set_host_location("  PST  ", -28800);
        assert_eq!(
            h.host_location(),
            Some(HostLocation {
                tz_name: "PST".into(),
                utc_offset_seconds: -28800,
            })
        );
    }
}
