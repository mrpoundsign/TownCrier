//! External Bot Automation and Plugin action catalog & runner HTTP endpoints.
//!
//! Ported from Go `internal/ws/actions_api.go`.

use std::collections::BTreeMap;

use axum::body::Bytes;
use axum::extract::State;
use axum::http::{header, Method, StatusCode};
use axum::response::{IntoResponse, Response};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::Value;

use crate::server::Server;

/// Configured TownCrier bot action selectable from hardware decks.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ExternalBotAction {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    pub enabled: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub queue_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_image: String,
    #[serde(skip_serializing_if = "is_false")]
    pub hide_title: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub visual: Option<ExternalActionVisual>,
}

/// Selectable option on an exported action parameter.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct ExternalActionSettingOption {
    pub label: String,
    pub value: String,
}

/// Exported plugin action parameter field for deck inspectors.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ExternalActionSettingField {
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
    pub options: Vec<ExternalActionSettingOption>,
    #[serde(rename = "fileExtensions", skip_serializing_if = "Vec::is_empty")]
    pub file_extensions: Vec<String>,
    #[serde(skip_serializing_if = "is_false")]
    pub required: bool,
}

/// Live dynamic visual state for a plugin action tile or dial.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct ExternalActionVisual {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub subtitle: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub background_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub image: String,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub state: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub has_progress: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub progress_percent: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feedback_value: String,
}

/// Exported action registered by an active TownCrier plugin.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ExternalPluginAction {
    pub plugin_uuid: String,
    pub plugin_name: String,
    pub action_id: String,
    pub action_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub description: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub controllers: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_color: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub default_image: String,
    #[serde(skip_serializing_if = "is_false")]
    pub hide_title: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub settings_schema: Vec<ExternalActionSettingField>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub visual: Option<ExternalActionVisual>,
}

/// Catalog of all Bot Automation actions and Plugin actions currently runnable.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ExternalActionCatalog {
    pub bot_actions: Vec<ExternalBotAction>,
    pub plugin_actions: Vec<ExternalPluginAction>,
}

/// Optional controller extension exposing Bot Automation and Plugin actions over HTTP REST.
pub trait ActionProvider: Send + Sync {
    fn list_external_actions(&self) -> ExternalActionCatalog;
    fn run_external_bot_action(
        &self,
        action_id_or_name: &str,
        args: BTreeMap<String, String>,
        run_immediately: bool,
    ) -> Result<(), String>;
    fn run_external_plugin_action(
        &self,
        plugin_uuid: &str,
        action_id: &str,
        args: BTreeMap<String, String>,
    ) -> Result<(), String>;
}

#[derive(Serialize)]
struct ActionApiResponse {
    ok: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    error: String,
}

fn is_false(b: &bool) -> bool {
    !*b
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

fn json_response<T: Serialize>(status: StatusCode, payload: &T) -> Response {
    let body = serde_json::to_vec(payload).unwrap_or_default();
    (
        status,
        [(header::CONTENT_TYPE, "application/json; charset=utf-8")],
        body,
    )
        .into_response()
}

pub(crate) async fn handle_http_list_actions(
    State(srv): State<Server>,
    method: Method,
) -> Response {
    if method != Method::GET {
        return json_response(
            StatusCode::METHOD_NOT_ALLOWED,
            &ActionApiResponse {
                ok: false,
                error: "method not allowed".to_string(),
            },
        );
    }
    let cat = match srv.ctrl().as_action_provider() {
        Some(prov) => prov.list_external_actions(),
        None => ExternalActionCatalog::default(),
    };
    json_response(StatusCode::OK, &cat)
}

pub(crate) fn deserialize_string_or_null<'de, D>(deserializer: D) -> Result<String, D::Error>
where
    D: Deserializer<'de>,
{
    Ok(Option::<String>::deserialize(deserializer)?.unwrap_or_default())
}

pub(crate) fn deserialize_bool_or_null<'de, D>(deserializer: D) -> Result<bool, D::Error>
where
    D: Deserializer<'de>,
{
    Ok(Option::<bool>::deserialize(deserializer)?.unwrap_or_default())
}

pub(crate) fn deserialize_string_map_or_null<'de, D>(
    deserializer: D,
) -> Result<BTreeMap<String, String>, D::Error>
where
    D: Deserializer<'de>,
{
    let Some(raw) = Option::<BTreeMap<String, Value>>::deserialize(deserializer)? else {
        return Ok(BTreeMap::new());
    };
    let mut out = BTreeMap::new();
    for (k, v) in raw {
        let s = match v {
            Value::Null => continue,
            Value::String(s) => s,
            Value::Number(n) => n.to_string(),
            Value::Bool(b) => b.to_string(),
            other => other.to_string(),
        };
        out.insert(k, s);
    }
    Ok(out)
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct RunBotActionRequest {
    #[serde(deserialize_with = "deserialize_string_or_null")]
    action_id: String,
    #[serde(deserialize_with = "deserialize_string_or_null")]
    action_id_or_name: String,
    #[serde(deserialize_with = "deserialize_string_map_or_null")]
    args: BTreeMap<String, String>,
    #[serde(deserialize_with = "deserialize_bool_or_null")]
    run_immediately: bool,
}

pub(crate) async fn handle_http_run_bot_action(
    State(srv): State<Server>,
    method: Method,
    body: Bytes,
) -> Response {
    if method != Method::POST {
        return json_response(
            StatusCode::METHOD_NOT_ALLOWED,
            &ActionApiResponse {
                ok: false,
                error: "method not allowed".to_string(),
            },
        );
    }
    if srv.ctrl().as_action_provider().is_none() {
        return json_response(
            StatusCode::SERVICE_UNAVAILABLE,
            &ActionApiResponse {
                ok: false,
                error: "action provider unavailable".to_string(),
            },
        );
    }
    let slice = &body[..body.len().min(32 * 1024)];
    let req: RunBotActionRequest = if slice.is_empty() {
        RunBotActionRequest::default()
    } else {
        match serde_json::from_slice(slice) {
            Ok(r) => r,
            Err(_) => {
                return json_response(
                    StatusCode::BAD_REQUEST,
                    &ActionApiResponse {
                        ok: false,
                        error: "invalid JSON payload".to_string(),
                    },
                );
            }
        }
    };
    let target = if !req.action_id.trim().is_empty() {
        req.action_id.trim().to_string()
    } else {
        req.action_id_or_name.trim().to_string()
    };
    if target.is_empty() {
        return json_response(
            StatusCode::BAD_REQUEST,
            &ActionApiResponse {
                ok: false,
                error: "action_id is required".to_string(),
            },
        );
    }
    let srv_bg = srv.clone();
    let args = req.args;
    let run_immediately = req.run_immediately;
    let res = tokio::task::spawn_blocking(move || {
        let Some(prov) = srv_bg.ctrl().as_action_provider() else {
            return Err("action provider unavailable".to_string());
        };
        prov.run_external_bot_action(&target, args, run_immediately)
    })
    .await
    .unwrap_or_else(|e| Err(format!("action task panicked: {e}")));
    match res {
        Ok(()) => json_response(
            StatusCode::OK,
            &ActionApiResponse {
                ok: true,
                error: String::new(),
            },
        ),
        Err(err) => json_response(
            StatusCode::BAD_REQUEST,
            &ActionApiResponse {
                ok: false,
                error: err,
            },
        ),
    }
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct RunPluginActionRequest {
    #[serde(deserialize_with = "deserialize_string_or_null")]
    plugin_uuid: String,
    #[serde(deserialize_with = "deserialize_string_or_null")]
    action_id: String,
    #[serde(deserialize_with = "deserialize_string_map_or_null")]
    args: BTreeMap<String, String>,
}

pub(crate) async fn handle_http_run_plugin_action(
    State(srv): State<Server>,
    method: Method,
    body: Bytes,
) -> Response {
    if method != Method::POST {
        return json_response(
            StatusCode::METHOD_NOT_ALLOWED,
            &ActionApiResponse {
                ok: false,
                error: "method not allowed".to_string(),
            },
        );
    }
    if srv.ctrl().as_action_provider().is_none() {
        return json_response(
            StatusCode::SERVICE_UNAVAILABLE,
            &ActionApiResponse {
                ok: false,
                error: "action provider unavailable".to_string(),
            },
        );
    }
    let slice = &body[..body.len().min(32 * 1024)];
    let req: RunPluginActionRequest = if slice.is_empty() {
        RunPluginActionRequest::default()
    } else {
        match serde_json::from_slice(slice) {
            Ok(r) => r,
            Err(_) => {
                return json_response(
                    StatusCode::BAD_REQUEST,
                    &ActionApiResponse {
                        ok: false,
                        error: "invalid JSON payload".to_string(),
                    },
                );
            }
        }
    };
    let plugin_uuid = req.plugin_uuid.trim().to_string();
    let action_id = req.action_id.trim().to_string();
    if plugin_uuid.is_empty() || action_id.is_empty() {
        return json_response(
            StatusCode::BAD_REQUEST,
            &ActionApiResponse {
                ok: false,
                error: "plugin_uuid and action_id are required".to_string(),
            },
        );
    }
    let srv_bg = srv.clone();
    let args = req.args;
    let res = tokio::task::spawn_blocking(move || {
        let Some(prov) = srv_bg.ctrl().as_action_provider() else {
            return Err("action provider unavailable".to_string());
        };
        prov.run_external_plugin_action(&plugin_uuid, &action_id, args)
    })
    .await
    .unwrap_or_else(|e| Err(format!("plugin action task panicked: {e}")));
    match res {
        Ok(()) => json_response(
            StatusCode::OK,
            &ActionApiResponse {
                ok: true,
                error: String::new(),
            },
        ),
        Err(err) => json_response(
            StatusCode::BAD_REQUEST,
            &ActionApiResponse {
                ok: false,
                error: err,
            },
        ),
    }
}
