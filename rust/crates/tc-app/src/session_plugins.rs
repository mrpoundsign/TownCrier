//! Plugin host callback handlers for bot vars, OBS, play sound, groups,
//! platform actions, bot control, event log queries, sessions, and chat filter config.
//!
//! Ported from Go `internal/app/session_plugins.go`.

use std::collections::HashSet;
use std::time::Duration;

use chrono::{TimeZone, Utc};
use serde::Serialize;
use tc_bot::{ActionVisual, BotControlRequest as BotEngineControlRequest, PlatformActionRequest};
use tc_eventlog::QueryFilter;
use tc_platform_twitch::DEFAULT_TWITCH_CLIENT_ID;
use tc_platform_youtube::StreamInfo;
use tc_proto::plugin::v1::{
    action_value, ActionValue, BotActionInfo, BotCommandInfo, BotControlRequest,
    BotControlResponse, EmoteSpan as ProtoEmoteSpan, EventLogEntry, GetChatFilterConfigResponse,
    GroupMemberInfo, GroupRequest, GroupResponse, ListSessionsRequest, ListSessionsResponse,
    ListVarsRequest, ListVarsResponse, ObsRequest, ObsResponse,
    PlatformActionRequest as ProtoPlatformActionRequest, PlatformActionResponse,
    PlatformRewardInfo, PlaySoundRequest, PlaySoundResponse, QueryEventLogsRequest,
    QueryEventLogsResponse, SetVarRequest, StreamSessionInfo, VarItem, VarScope,
};

use crate::session::{NotificationHandlerFn, PromptInputHandlerFn, Session};

pub(crate) fn bot_action_value_to_string(v: Option<&ActionValue>) -> String {
    bot_action_value_to_kind_and_string(v).1
}

pub(crate) fn bot_action_value_to_kind_and_string(
    v: Option<&ActionValue>,
) -> (&'static str, String) {
    let Some(val) = v else {
        return ("string", String::new());
    };
    match val.kind.as_ref() {
        Some(action_value::Kind::IntVal(n)) => ("int", n.to_string()),
        Some(action_value::Kind::DoubleVal(f)) => ("float", f.to_string()),
        Some(action_value::Kind::BoolVal(b)) => ("bool", b.to_string()),
        Some(action_value::Kind::StringVal(s)) => ("string", s.clone()),
        None => ("string", String::new()),
    }
}

pub(crate) fn bot_var_to_action_value(kind: &str, val: &str) -> ActionValue {
    match kind.trim().to_lowercase().as_str() {
        "int" | "integer" => {
            if let Ok(n) = val.trim().parse::<i64>() {
                return ActionValue {
                    kind: Some(action_value::Kind::IntVal(n)),
                };
            }
        }
        "float" | "double" | "number" => {
            if let Ok(f) = val.trim().parse::<f64>() {
                return ActionValue {
                    kind: Some(action_value::Kind::DoubleVal(f)),
                };
            }
        }
        "bool" | "boolean" => {
            if let Ok(b) = val.trim().parse::<bool>() {
                return ActionValue {
                    kind: Some(action_value::Kind::BoolVal(b)),
                };
            }
        }
        _ => {}
    }
    ActionValue {
        kind: Some(action_value::Kind::StringVal(val.to_string())),
    }
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct SbYouTubeBroadcast<'a> {
    id: &'a str,
    channel_id: &'a str,
    live_chat_id: &'a str,
    title: &'a str,
    status: &'static str,
}

fn marshal_youtube_monitored_broadcasts(
    streams: &[StreamInfo],
    channel_id: &str,
) -> Result<String, String> {
    let items: Vec<SbYouTubeBroadcast<'_>> = streams
        .iter()
        .map(|st| SbYouTubeBroadcast {
            id: &st.video_id,
            channel_id,
            live_chat_id: &st.live_chat_id,
            title: &st.title,
            status: "live",
        })
        .collect();
    serde_json::to_string(&items).map_err(|e| e.to_string())
}

fn resolve_bot_control_enabled(mode: &str, current: bool) -> bool {
    match mode.trim().to_lowercase().as_str() {
        "enable" | "enabled" | "true" | "on" | "1" => true,
        "disable" | "disabled" | "false" | "off" | "0" => false,
        "toggle" => !current,
        _ => current,
    }
}

impl Session {
    pub(crate) fn get_bot_var_proto(
        &self,
        req: &tc_proto::plugin::v1::GetVarRequest,
    ) -> Result<(Option<ActionValue>, bool), String> {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "bot store unavailable".to_string())?;
        let st = bot.store();
        let entry = match VarScope::try_from(req.scope).ok() {
            Some(VarScope::UserPersistent) => st
                .get_user_var(&req.platform, &req.user_id, &req.key)
                .map(|v| (v.kind, v.value)),
            Some(VarScope::GlobalEphemeral) => {
                st.get_global_var(&req.key, true).map(|v| (v.kind, v.value))
            }
            _ => st
                .get_global_var(&req.key, false)
                .map(|v| (v.kind, v.value)),
        };
        Ok(match entry {
            Some((kind, value)) => (Some(bot_var_to_action_value(&kind, &value)), true),
            None => (None, false),
        })
    }

    pub(crate) fn set_bot_var_proto(&self, req: &SetVarRequest) -> Result<(), String> {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "bot store unavailable".to_string())?;
        let st = bot.store();
        let scope = VarScope::try_from(req.scope).ok();
        if req.delete {
            return match scope {
                Some(VarScope::UserPersistent) => {
                    st.delete_user_var(&req.platform, &req.user_id, &req.key)
                }
                Some(VarScope::GlobalEphemeral) => st.delete_global_var(&req.key, true),
                _ => st.delete_global_var(&req.key, false),
            }
            .map_err(|e| e.to_string());
        }
        let (kind, val) = bot_action_value_to_kind_and_string(req.value.as_ref());
        match scope {
            Some(VarScope::UserPersistent) => {
                st.set_user_var(&req.platform, &req.user_id, &req.key, kind, &val)
            }
            Some(VarScope::GlobalEphemeral) => st.set_global_var(&req.key, kind, &val, true),
            _ => st.set_global_var(&req.key, kind, &val, false),
        }
        .map_err(|e| e.to_string())
    }

    pub(crate) async fn handle_plugin_obs(&self, req: &ObsRequest) -> Result<ObsResponse, String> {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "obs client unavailable".to_string())?;
        let client = bot.obs_client();
        let op = if req.operation.trim().is_empty() {
            "raw".to_string()
        } else {
            req.operation.trim().to_lowercase()
        };
        match op.as_str() {
            "status" => Ok(ObsResponse {
                connected: client.is_connected(),
                current_scene: client.current_program_scene(),
                response_data_json: "{}".to_string(),
            }),
            "connect" => {
                bot.connect_obs().await.map_err(|e| e.to_string())?;
                Ok(ObsResponse {
                    connected: client.is_connected(),
                    current_scene: client.current_program_scene(),
                    response_data_json: "{}".to_string(),
                })
            }
            "disconnect" => {
                bot.disconnect_obs().await;
                Ok(ObsResponse {
                    connected: client.is_connected(),
                    current_scene: client.current_program_scene(),
                    response_data_json: "{}".to_string(),
                })
            }
            "raw" => {
                let resp = client
                    .custom_request(&req.request_type, req.request_data_json.trim())
                    .await
                    .map_err(|e| e.to_string())?;
                let json_str = serde_json::to_string(&resp).unwrap_or_else(|_| "{}".to_string());
                Ok(ObsResponse {
                    connected: client.is_connected(),
                    current_scene: client.current_program_scene(),
                    response_data_json: json_str,
                })
            }
            other => Err(format!("unsupported obs operation {other:?}")),
        }
    }

    pub(crate) async fn handle_plugin_play_sound(
        &self,
        req: &PlaySoundRequest,
    ) -> Result<PlaySoundResponse, String> {
        let dur = self
            .play_sound_file_with_options(&req.file_path, req.volume, req.finish_before_continuing)
            .await?;
        Ok(PlaySoundResponse {
            duration_seconds: dur,
        })
    }

    pub(crate) fn handle_plugin_group(&self, req: &GroupRequest) -> Result<GroupResponse, String> {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "bot store unavailable".to_string())?;
        let st = bot.store();
        let op = req.operation.trim().to_lowercase();
        let grp = req.group_name.trim();
        let plat = if req.platform.trim().is_empty() {
            "twitch".to_string()
        } else {
            req.platform.trim().to_lowercase()
        };
        let uid = req.user_id.trim();
        let uname = req.user_name.trim();

        match op.as_str() {
            "exists" => Ok(GroupResponse {
                result: st.group_exists(grp),
                ..Default::default()
            }),
            "add_group" => {
                st.add_group(grp).map_err(|e| e.to_string())?;
                Ok(GroupResponse {
                    result: true,
                    ..Default::default()
                })
            }
            "delete_group" => {
                st.delete_group(grp).map_err(|e| e.to_string())?;
                Ok(GroupResponse {
                    result: true,
                    ..Default::default()
                })
            }
            "clear_group" => {
                st.clear_group(grp).map_err(|e| e.to_string())?;
                Ok(GroupResponse {
                    result: true,
                    ..Default::default()
                })
            }
            "list_groups" => Ok(GroupResponse {
                result: true,
                groups: st.list_groups(),
                ..Default::default()
            }),
            "add_user" => {
                let eff_uid = if uid.is_empty() {
                    uname.trim_start_matches('@').to_lowercase()
                } else {
                    uid.to_string()
                };
                st.add_user_to_group(grp, &plat, &eff_uid, uname)
                    .map_err(|e| e.to_string())?;
                Ok(GroupResponse {
                    result: true,
                    ..Default::default()
                })
            }
            "remove_user" => {
                if !uid.is_empty() {
                    st.remove_user_from_group(grp, &plat, uid)
                } else {
                    st.remove_user_from_group_by_name(grp, &plat, uname)
                }
                .map_err(|e| e.to_string())?;
                Ok(GroupResponse {
                    result: true,
                    ..Default::default()
                })
            }
            "in_group" => {
                let ok = if !uid.is_empty() {
                    st.is_user_in_group(grp, &plat, uid)
                        || (!uname.is_empty() && st.is_user_in_group_by_name(grp, &plat, uname))
                } else {
                    st.is_user_in_group_by_name(grp, &plat, uname)
                };
                Ok(GroupResponse {
                    result: ok,
                    ..Default::default()
                })
            }
            "list_members" => {
                let members = st
                    .list_group_members(grp)
                    .into_iter()
                    .map(|m| GroupMemberInfo {
                        group_name: m.group_name,
                        platform: m.platform,
                        user_id: m.user_id,
                        user_name: m.user_name,
                    })
                    .collect();
                Ok(GroupResponse {
                    result: true,
                    members,
                    ..Default::default()
                })
            }
            other => Err(format!("unsupported group operation {other:?}")),
        }
    }

    pub(crate) fn handle_plugin_list_vars(
        &self,
        req: &ListVarsRequest,
    ) -> Result<ListVarsResponse, String> {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "bot store unavailable".to_string())?;
        let st = bot.store();
        let scope = VarScope::try_from(req.scope).ok();
        if req.delete_all && scope == Some(VarScope::UserPersistent) {
            st.delete_all_user_vars_by_key(&req.platform, &req.key)
                .map_err(|e| e.to_string())?;
            return Ok(ListVarsResponse::default());
        }
        let items = match scope {
            Some(VarScope::UserPersistent) => st
                .list_user_vars_by_key(&req.platform, &req.key)
                .into_iter()
                .map(|e| VarItem {
                    platform: e.platform,
                    user_id: e.user_id,
                    key: e.key,
                    value: Some(bot_var_to_action_value(&e.kind, &e.value)),
                    updated_at_unix: e.updated_at,
                })
                .collect(),
            Some(VarScope::GlobalEphemeral) => st
                .list_global_vars(true)
                .into_iter()
                .map(|e| VarItem {
                    platform: String::new(),
                    user_id: String::new(),
                    key: e.key,
                    value: Some(bot_var_to_action_value(&e.kind, &e.value)),
                    updated_at_unix: e.updated_at,
                })
                .collect(),
            _ => st
                .list_global_vars(false)
                .into_iter()
                .map(|e| VarItem {
                    platform: String::new(),
                    user_id: String::new(),
                    key: e.key,
                    value: Some(bot_var_to_action_value(&e.kind, &e.value)),
                    updated_at_unix: e.updated_at,
                })
                .collect(),
        };
        Ok(ListVarsResponse { items })
    }

    pub(crate) async fn handle_plugin_platform_action(
        &self,
        req: &ProtoPlatformActionRequest,
    ) -> Result<PlatformActionResponse, String> {
        let plat = if req.platform.trim().is_empty() {
            "twitch".to_string()
        } else {
            req.platform.trim().to_lowercase()
        };
        let op = req.operation.trim().to_lowercase();
        match op.as_str() {
            "broadcaster_cached" => {
                let (id, login, disp) = self.lookup_bot_broadcaster_info(&plat);
                let exists = !id.is_empty() || !login.is_empty() || !disp.is_empty();
                Ok(PlatformActionResponse {
                    resolved_id: id,
                    resolved_user: login,
                    resolved_display: disp,
                    user_exists: exists,
                    ..Default::default()
                })
            }
            "bot_info" => {
                if plat == "twitch" && self.inner.twitch_bot_oauth.has_token() {
                    let (id, login, disp) = self.inner.twitch_bot_oauth.stored_user();
                    if !id.is_empty() || !login.is_empty() || !disp.is_empty() {
                        return Ok(PlatformActionResponse {
                            resolved_id: id,
                            resolved_user: login,
                            resolved_display: disp,
                            user_exists: true,
                            ..Default::default()
                        });
                    }
                }
                let (id, login, disp) = self.lookup_bot_broadcaster_info(&plat);
                let exists = !id.is_empty() || !login.is_empty() || !disp.is_empty();
                Ok(PlatformActionResponse {
                    resolved_id: id,
                    resolved_user: login,
                    resolved_display: disp,
                    user_exists: exists,
                    ..Default::default()
                })
            }
            "list_rewards" => {
                let rewards = match plat.as_str() {
                    "twitch" => self
                        .list_twitch_custom_rewards()
                        .await?
                        .into_iter()
                        .map(|r| PlatformRewardInfo {
                            id: r.id,
                            title: r.title,
                            prompt: r.prompt,
                            cost: r.cost,
                            background_color: String::new(),
                            input_required: r.is_user_input_required,
                            paused: r.is_paused,
                            enabled: r.is_enabled,
                        })
                        .collect(),
                    "kick" => self
                        .list_kick_custom_rewards()
                        .await?
                        .into_iter()
                        .map(|r| PlatformRewardInfo {
                            id: r.id,
                            title: r.title,
                            prompt: r.prompt,
                            cost: r.cost,
                            background_color: String::new(),
                            input_required: r.is_user_input_required,
                            paused: r.is_paused,
                            enabled: r.is_enabled,
                        })
                        .collect(),
                    other => {
                        return Err(format!("list_rewards not supported on platform {other:?}"))
                    }
                };
                Ok(PlatformActionResponse {
                    rewards,
                    ..Default::default()
                })
            }
            "redemption_status" => {
                self.update_platform_redemption_status(
                    &plat,
                    &req.reward_id,
                    &req.redemption_id,
                    &req.mode,
                )
                .await?;
                Ok(PlatformActionResponse {
                    user_exists: true,
                    ..Default::default()
                })
            }
            "oauth_credentials" => {
                if plat != "twitch" {
                    return Err(format!(
                        "oauth_credentials not supported on platform {plat:?}"
                    ));
                }
                let cid = {
                    let c = self.inner.twitch_oauth.client_id();
                    if c.trim().is_empty() {
                        DEFAULT_TWITCH_CLIENT_ID.to_string()
                    } else {
                        c
                    }
                };
                let token = if self.inner.twitch_oauth.has_token() {
                    self.inner
                        .twitch_oauth
                        .get_valid_access_token()
                        .await
                        .unwrap_or_default()
                } else {
                    String::new()
                };
                let exists = !token.is_empty();
                let json_result = serde_json::json!({
                    "token": token,
                    "clientId": cid,
                })
                .to_string();
                Ok(PlatformActionResponse {
                    json_result,
                    user_exists: exists,
                    ..Default::default()
                })
            }
            "monitored_broadcasts" => {
                if plat != "youtube" {
                    return Err(format!(
                        "monitored_broadcasts not supported on platform {plat:?}"
                    ));
                }
                let streams = self.inner.youtube_connector.active_streams();
                let mut channel_id = self.lookup_bot_broadcaster_info("youtube").0;
                if self.inner.youtube_oauth.has_token() {
                    if let Ok(tok) = self.inner.youtube_oauth.load_token() {
                        if !tok.channel_id.trim().is_empty() {
                            channel_id = tok.channel_id.trim().to_string();
                        }
                    }
                }
                let json_result = marshal_youtube_monitored_broadcasts(&streams, &channel_id)?;
                Ok(PlatformActionResponse {
                    json_result,
                    user_exists: !streams.is_empty(),
                    ..Default::default()
                })
            }
            "send_notification" => {
                self.send_os_notification(&req.text, &req.description);
                Ok(PlatformActionResponse {
                    user_exists: true,
                    ..Default::default()
                })
            }
            "discord_webhook" => {
                let url = req.target.trim();
                let low = url.to_lowercase();
                if !low.starts_with("https://") && !low.starts_with("http://") {
                    return Ok(PlatformActionResponse {
                        user_exists: false,
                        ..Default::default()
                    });
                }
                let mut payload = serde_json::Map::new();
                payload.insert("content".to_string(), serde_json::json!(req.text));
                if !req.description.trim().is_empty() {
                    payload.insert(
                        "username".to_string(),
                        serde_json::json!(req.description.trim()),
                    );
                }
                if !req.prompt.trim().is_empty() {
                    payload.insert(
                        "avatar_url".to_string(),
                        serde_json::json!(req.prompt.trim()),
                    );
                }
                let client = reqwest::Client::builder()
                    .timeout(Duration::from_secs(10))
                    .build()
                    .map_err(|e| e.to_string())?;
                let ok = client
                    .post(url)
                    .json(&payload)
                    .send()
                    .await
                    .is_ok_and(|r| r.status().is_success());
                Ok(PlatformActionResponse {
                    user_exists: ok,
                    ..Default::default()
                })
            }
            "reward_user_counters" => {
                let json_result = if let Some(bot) = self.bot_engine() {
                    let counters = bot.store().get_reward_user_counters(&req.reward_id);
                    serde_json::to_string(&counters).map_err(|e| e.to_string())?
                } else {
                    "[]".to_string()
                };
                Ok(PlatformActionResponse {
                    json_result,
                    ..Default::default()
                })
            }
            "increment_users_var" => {
                let bot = self
                    .bot_engine()
                    .ok_or_else(|| "bot store unavailable".to_string())?;
                let delta: f64 = req
                    .text
                    .trim()
                    .parse()
                    .map_err(|e| format!("invalid increment delta {:?}: {e}", req.text))?;
                let choice_refs: Vec<&str> = req.choices.iter().map(String::as_str).collect();
                bot.store()
                    .increment_users_var(&plat, &choice_refs, &req.target, delta)
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResponse {
                    user_exists: true,
                    ..Default::default()
                })
            }
            "increment_all_users_var" => {
                let bot = self
                    .bot_engine()
                    .ok_or_else(|| "bot store unavailable".to_string())?;
                let delta: f64 = req
                    .text
                    .trim()
                    .parse()
                    .map_err(|e| format!("invalid increment delta {:?}: {e}", req.text))?;
                bot.store()
                    .increment_all_users_var(&plat, &req.target, delta)
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResponse {
                    user_exists: true,
                    ..Default::default()
                })
            }
            "quote_add" => {
                let bot = self
                    .bot_engine()
                    .ok_or_else(|| "bot store unavailable".to_string())?;
                let (uid, uname) = if req.mode.trim().eq_ignore_ascii_case("by_id") {
                    (req.target.trim(), "")
                } else {
                    ("", req.target.trim())
                };
                let id = bot
                    .store()
                    .add_quote(&plat, uid, uname, &req.category, &req.text)
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResponse {
                    resolved_id: id.to_string(),
                    user_exists: true,
                    ..Default::default()
                })
            }
            "quote_get" => {
                let Some(bot) = self.bot_engine() else {
                    return Ok(PlatformActionResponse {
                        user_exists: false,
                        ..Default::default()
                    });
                };
                match bot.store().get_quote(req.cost) {
                    Some(entry) => {
                        let json_result =
                            serde_json::to_string(&entry).map_err(|e| e.to_string())?;
                        Ok(PlatformActionResponse {
                            json_result,
                            user_exists: true,
                            ..Default::default()
                        })
                    }
                    None => Ok(PlatformActionResponse {
                        user_exists: false,
                        ..Default::default()
                    }),
                }
            }
            "quote_count" => {
                let count = self
                    .bot_engine()
                    .map(|b| b.store().quote_count())
                    .unwrap_or(0);
                Ok(PlatformActionResponse {
                    resolved_id: count.to_string(),
                    user_exists: true,
                    ..Default::default()
                })
            }
            "quote_delete" => {
                let bot = self
                    .bot_engine()
                    .ok_or_else(|| "bot store unavailable".to_string())?;
                let deleted = bot
                    .store()
                    .delete_quote(req.cost)
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResponse {
                    user_exists: deleted,
                    ..Default::default()
                })
            }
            "deck_visual_set" => {
                let bot = self
                    .bot_engine()
                    .ok_or_else(|| "bot engine unavailable".to_string())?;
                let mut button_id = req.target.trim().to_string();
                if button_id.is_empty() {
                    return Err("buttonId is required".to_string());
                }
                let mut vis = if let Some(existing) = bot.action_visual(&button_id) {
                    existing
                } else {
                    let cfg = self.config_snapshot();
                    if let Some(a) = cfg
                        .bot
                        .actions
                        .iter()
                        .find(|a| a.id == button_id || a.name.eq_ignore_ascii_case(&button_id))
                    {
                        button_id = a.id.clone();
                        tc_bot::default_bot_action_visual(a)
                    } else {
                        ActionVisual {
                            title: button_id.clone(),
                            color: tc_bot::DEFAULT_BOT_DECK_COLOR.to_string(),
                            background_color: tc_bot::DEFAULT_BOT_DECK_BG.to_string(),
                            icon: tc_bot::DEFAULT_BOT_DECK_ICON.to_string(),
                            ..Default::default()
                        }
                    }
                };
                match req.mode.trim().to_lowercase().as_str() {
                    "title" => vis.title = req.text.clone(),
                    "background_color" => {
                        if !req.color.trim().is_empty() {
                            vis.background_color = req.color.trim().to_string();
                        }
                    }
                    "value" => vis.subtitle = req.text.clone(),
                    _ => {}
                }
                let fb = if vis.subtitle.is_empty() {
                    &vis.title
                } else {
                    &vis.subtitle
                };
                vis.feedback_value = fb.clone();
                vis.image = tc_bot::render_bot_deck_tile_svg(
                    &vis.icon,
                    &vis.color,
                    &vis.background_color,
                    &vis.title,
                    &vis.subtitle,
                    vis.state,
                );
                bot.set_action_visual(&button_id, vis);
                Ok(PlatformActionResponse {
                    user_exists: true,
                    ..Default::default()
                })
            }
            _ => {
                let res = self
                    .execute_platform_action(PlatformActionRequest {
                        platform: plat,
                        operation: op,
                        mode: req.mode.clone(),
                        target: req.target.clone(),
                        reward_id: req.reward_id.clone(),
                        text: req.text.clone(),
                        description: req.description.clone(),
                        color: req.color.clone(),
                        send_as: req.send_as.clone(),
                        category: req.category.clone(),
                        tags: req.tags.clone(),
                        duration: req.duration,
                        choices: req.choices.clone(),
                        cost: req.cost,
                        count: 0,
                        prompt: req.prompt.clone(),
                        additive: req.additive,
                        extra_id: req.extra_id.clone(),
                    })
                    .await?;
                Ok(PlatformActionResponse {
                    clip_url: res.clip_url,
                    resolved_user: res.resolved_user,
                    resolved_display: res.resolved_display,
                    resolved_id: res.resolved_id,
                    resolved_title: res.resolved_title,
                    stream_title: res.stream_title,
                    category: res.category,
                    category_id: res.category_id,
                    tags: res.tags,
                    profile_image_url: res.profile_image_url,
                    description: res.description,
                    broadcaster_type: res.broadcaster_type,
                    created_at: res.created_at,
                    json_result: res.json_result,
                    user_exists: res.user_exists.unwrap_or(false),
                    is_following: res.is_following.unwrap_or(false),
                    followed_at_unix: res.followed_at.map(|t| t.timestamp()).unwrap_or(0),
                    ..Default::default()
                })
            }
        }
    }

    pub(crate) fn handle_bot_control_sub_action(
        &self,
        req: BotEngineControlRequest,
    ) -> Result<bool, String> {
        let mode = req.mode.trim().to_lowercase();
        self.set_bot_target_enabled(&req.operation, &req.target, |cur| {
            resolve_bot_control_enabled(&mode, cur)
        })
    }

    fn set_bot_target_enabled<F>(&self, op: &str, target: &str, next_fn: F) -> Result<bool, String>
    where
        F: Fn(bool) -> bool,
    {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "bot engine unavailable".to_string())?;
        let norm_op = op.trim().to_lowercase();
        let needle = target.trim();
        if needle.is_empty() {
            return Ok(false);
        }
        let mut matched = false;
        self.update_config(|c| match norm_op.as_str() {
            "set_action_enabled" => {
                for a in &mut c.bot.actions {
                    if a.id == needle || a.name.eq_ignore_ascii_case(needle) {
                        a.enabled = next_fn(a.enabled);
                        matched = true;
                    }
                }
            }
            "set_action_group_enabled" => {
                for a in &mut c.bot.actions {
                    if a.group.trim().eq_ignore_ascii_case(needle) {
                        a.enabled = next_fn(a.enabled);
                        matched = true;
                    }
                }
            }
            "set_command_enabled" => {
                for cmd in &mut c.bot.commands {
                    if cmd.id == needle
                        || cmd.name.eq_ignore_ascii_case(needle)
                        || cmd.trigger.eq_ignore_ascii_case(needle)
                    {
                        cmd.enabled = next_fn(cmd.enabled);
                        matched = true;
                    }
                }
            }
            "set_timer_enabled" => {
                for tm in &mut c.bot.timers {
                    if tm.id == needle || tm.name.eq_ignore_ascii_case(needle) {
                        tm.enabled = next_fn(tm.enabled);
                        matched = true;
                    }
                }
            }
            _ => {}
        })?;
        if matched {
            bot.sync_config();
        }
        Ok(matched)
    }

    pub(crate) fn handle_plugin_bot_control(
        &self,
        req: &BotControlRequest,
    ) -> Result<BotControlResponse, String> {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "bot engine unavailable".to_string())?;
        let op = req.operation.trim().to_lowercase();
        let target = req.target.trim();

        match op.as_str() {
            "action_exists" => {
                let exists = self
                    .config_snapshot()
                    .bot
                    .actions
                    .iter()
                    .any(|a| a.id == target || a.name.eq_ignore_ascii_case(target));
                Ok(BotControlResponse {
                    result: exists,
                    ..Default::default()
                })
            }
            "list_actions" => {
                let actions = self
                    .config_snapshot()
                    .bot
                    .actions
                    .iter()
                    .map(|a| BotActionInfo {
                        id: a.id.clone(),
                        name: a.name.clone(),
                        enabled: a.enabled,
                        group: a.group.clone(),
                        queue_id: a.queue_id.clone(),
                    })
                    .collect();
                Ok(BotControlResponse {
                    result: true,
                    actions,
                    ..Default::default()
                })
            }
            "set_action_enabled"
            | "set_action_group_enabled"
            | "set_command_enabled"
            | "set_timer_enabled" => {
                let matched = self.set_bot_target_enabled(&op, target, |_| req.enabled)?;
                Ok(BotControlResponse {
                    result: matched,
                    ..Default::default()
                })
            }
            "list_commands" => {
                let commands = self
                    .config_snapshot()
                    .bot
                    .commands
                    .iter()
                    .map(|cmd| {
                        let mut triggers = Vec::with_capacity(1 + cmd.aliases.len());
                        if !cmd.trigger.trim().is_empty() {
                            triggers.push(cmd.trigger.clone());
                        }
                        for al in &cmd.aliases {
                            if !al.trim().is_empty() {
                                triggers.push(al.clone());
                            }
                        }
                        let name = if cmd.name.trim().is_empty() {
                            cmd.trigger.clone()
                        } else {
                            cmd.name.clone()
                        };
                        BotCommandInfo {
                            id: cmd.id.clone(),
                            name,
                            enabled: cmd.enabled,
                            group: cmd.group.clone(),
                            match_mode: cmd.match_mode.clone(),
                            triggers,
                            case_sensitive: cmd.case_sensitive,
                        }
                    })
                    .collect();
                Ok(BotControlResponse {
                    result: true,
                    commands,
                    ..Default::default()
                })
            }
            "command_reset_global_cooldown" => Ok(BotControlResponse {
                result: bot.reset_command_global_cooldown(target),
                ..Default::default()
            }),
            "command_add_global_cooldown" => Ok(BotControlResponse {
                result: bot.add_command_global_cooldown(target, req.value),
                ..Default::default()
            }),
            "command_reset_user_cooldown" => Ok(BotControlResponse {
                result: bot.reset_command_user_cooldown(target, &req.platform, &req.user_id),
                ..Default::default()
            }),
            "command_add_user_cooldown" => Ok(BotControlResponse {
                result: bot.add_command_user_cooldown(
                    target,
                    &req.platform,
                    &req.user_id,
                    req.value,
                ),
                ..Default::default()
            }),
            "command_reset_all_user_cooldowns" => Ok(BotControlResponse {
                result: bot.reset_command_all_user_cooldowns(target),
                ..Default::default()
            }),
            "command_set_global_cooldown_duration" => {
                let mut matched = false;
                let val = req.value.max(0);
                self.update_config(|c| {
                    for cmd in &mut c.bot.commands {
                        if cmd.id == target
                            || cmd.name.eq_ignore_ascii_case(target)
                            || cmd.trigger.eq_ignore_ascii_case(target)
                        {
                            cmd.global_cooldown_sec = val;
                            matched = true;
                        }
                    }
                })?;
                if matched {
                    bot.sync_config();
                }
                Ok(BotControlResponse {
                    result: matched,
                    ..Default::default()
                })
            }
            "command_set_user_cooldown_duration" => {
                let mut matched = false;
                let val = req.value.max(0);
                self.update_config(|c| {
                    for cmd in &mut c.bot.commands {
                        if cmd.id == target
                            || cmd.name.eq_ignore_ascii_case(target)
                            || cmd.trigger.eq_ignore_ascii_case(target)
                        {
                            cmd.user_cooldown_sec = val;
                            matched = true;
                        }
                    }
                })?;
                if matched {
                    bot.sync_config();
                }
                Ok(BotControlResponse {
                    result: matched,
                    ..Default::default()
                })
            }
            "get_timer_state" => {
                let enabled = self
                    .config_snapshot()
                    .bot
                    .timers
                    .iter()
                    .find(|tm| tm.id == target || tm.name.eq_ignore_ascii_case(target))
                    .is_some_and(|tm| tm.enabled);
                Ok(BotControlResponse {
                    result: enabled,
                    ..Default::default()
                })
            }
            "set_timer_interval" => {
                let mut matched = false;
                let val = req.value.max(1);
                self.update_config(|c| {
                    for tm in &mut c.bot.timers {
                        if tm.id == target || tm.name.eq_ignore_ascii_case(target) {
                            tm.interval_seconds = val;
                            matched = true;
                        }
                    }
                })?;
                if matched {
                    bot.sync_config();
                }
                Ok(BotControlResponse {
                    result: matched,
                    ..Default::default()
                })
            }
            "pause_queue" => Ok(BotControlResponse {
                result: bot.pause_queue(target),
                ..Default::default()
            }),
            "resume_queue" => Ok(BotControlResponse {
                result: bot.resume_queue(target, req.clear),
                ..Default::default()
            }),
            "pause_all_queues" => {
                bot.pause_all_queues();
                Ok(BotControlResponse {
                    result: true,
                    ..Default::default()
                })
            }
            "resume_all_queues" => {
                bot.resume_all_queues(req.clear);
                Ok(BotControlResponse {
                    result: true,
                    ..Default::default()
                })
            }
            other => Err(format!("unsupported bot_control operation {other:?}")),
        }
    }

    pub fn set_notification_handler(&self, f: Option<NotificationHandlerFn>) {
        *self.inner.notify_handler.write() = f;
    }

    pub(crate) fn send_os_notification(&self, title: &str, body: &str) {
        if let Some(f) = self.inner.notify_handler.read().clone() {
            f(title, body);
        }
    }

    pub fn set_prompt_input_handler(&self, f: Option<PromptInputHandlerFn>) {
        *self.inner.prompt_handler.write() = f;
    }

    pub(crate) fn prompt_input(
        &self,
        title: &str,
        prompt: &str,
        default_val: &str,
    ) -> (String, bool) {
        match self.inner.prompt_handler.read().clone() {
            Some(f) => f(title, prompt, default_val),
            None => (default_val.to_string(), true),
        }
    }

    pub fn bot_data_dir(&self) -> &str {
        &self.inner.bot_data_dir
    }

    pub(crate) fn handle_plugin_query_event_logs(
        &self,
        req: &QueryEventLogsRequest,
    ) -> Result<QueryEventLogsResponse, String> {
        let elog = self
            .event_logger()
            .ok_or_else(|| "event log unavailable".to_string())?;
        let mut filter = QueryFilter {
            session_id: req.session_id,
            platform: req.platform.trim().to_string(),
            channel: req.channel.trim().to_string(),
            kind_filter: req.kind_filter.trim().to_string(),
            user_query: req.user_query.trim().to_string(),
            text_query: req.text_query.trim().to_string(),
            hide_bots: req.hide_bots,
            show_stt: req.show_stt,
            limit: req.limit as usize,
            offset: req.offset as usize,
            skip_summary: true,
            ..Default::default()
        };
        if req.from_unix_ms > 0 {
            filter.from = Utc.timestamp_millis_opt(req.from_unix_ms).single();
        }
        if req.to_unix_ms > 0 {
            filter.to = Utc.timestamp_millis_opt(req.to_unix_ms).single();
        }
        let res = elog.query(&filter).map_err(|e| e.to_string())?;
        let next_offset = (filter.offset + res.entries.len()) as u32;
        let has_more = !res.entries.is_empty() && (next_offset as usize) < res.total_count;
        let entries = res
            .entries
            .into_iter()
            .map(|e| EventLogEntry {
                id: e.id,
                session_id: e.session_id,
                created_at_unix_ms: e.created_at.map(|t| t.timestamp_millis()).unwrap_or(0),
                platform: e.platform,
                channel: e.channel,
                kind: e.kind,
                user_id: e.user_id,
                user_name: e.user_name,
                display_name: e.display_name,
                raw_text: e.raw_text,
                spoken_text: e.spoken_text,
                outcome: e.outcome.as_str().to_string(),
                spoken: e.spoken,
                is_paid_or_event: e.is_paid_or_event,
                emote_spans: e
                    .emotes
                    .into_iter()
                    .map(|sp| ProtoEmoteSpan {
                        start: sp.start as i32,
                        end: sp.end as i32,
                        id: sp.id,
                        name: sp.name,
                        url: sp.url,
                    })
                    .collect(),
            })
            .collect();
        Ok(QueryEventLogsResponse {
            total_count: res.total_count as i32,
            has_more,
            next_offset,
            entries,
        })
    }

    pub(crate) fn handle_plugin_get_chat_filter_config(
        &self,
    ) -> Result<GetChatFilterConfigResponse, String> {
        let cfg = self.config_snapshot();
        let add_unique = |seen: &mut HashSet<String>, dst: &mut Vec<String>, raw: &str| {
            let val = raw.trim();
            if val.is_empty() {
                return;
            }
            if seen.insert(val.to_lowercase()) {
                dst.push(val.to_string());
            }
        };
        let mut prefixes = Vec::new();
        let mut triggers = Vec::new();
        let mut bots = Vec::new();
        let mut broadcasters = Vec::new();
        let mut seen_p = HashSet::new();
        let mut seen_t = HashSet::new();
        let mut seen_b = HashSet::new();
        let mut seen_br = HashSet::new();

        for p in cfg.platforms.values() {
            if p.read_rules.ignore_prefixes {
                for pref in &p.read_rules.ignored_prefixes {
                    add_unique(&mut seen_p, &mut prefixes, pref);
                }
            }
            add_unique(&mut seen_p, &mut prefixes, &p.read_rules.prefix);
            add_unique(&mut seen_br, &mut broadcasters, &p.account_name);
        }
        for cmd in &cfg.bot.commands {
            add_unique(&mut seen_t, &mut triggers, &cmd.trigger);
            for al in &cmd.aliases {
                add_unique(&mut seen_t, &mut triggers, al);
            }
        }
        for b in &cfg.bots.custom_bots {
            add_unique(&mut seen_b, &mut bots, b);
        }
        let mut viewer_nicknames = std::collections::HashMap::new();
        for (k, vc) in &cfg.viewers {
            let nick = vc.nickname.trim();
            if !nick.is_empty() {
                viewer_nicknames.insert(k.clone(), nick.to_string());
            }
        }
        Ok(GetChatFilterConfigResponse {
            ignored_prefixes: prefixes,
            bot_command_triggers: triggers,
            custom_bots: bots,
            broadcaster_accounts: broadcasters,
            viewer_nicknames,
        })
    }

    pub(crate) fn handle_plugin_list_sessions(
        &self,
        req: &ListSessionsRequest,
    ) -> Result<ListSessionsResponse, String> {
        let elog = self
            .event_logger()
            .ok_or_else(|| "event log unavailable".to_string())?;
        let sessions = elog
            .list_sessions(req.limit as usize)
            .map_err(|e| e.to_string())?
            .into_iter()
            .map(|sess| StreamSessionInfo {
                id: sess.id,
                started_at_unix_ms: sess.started_at.timestamp_millis(),
                ended_at_unix_ms: sess.ended_at.map(|t| t.timestamp_millis()).unwrap_or(0),
                platforms: sess.platforms,
                channels: sess.channels,
            })
            .collect();
        Ok(ListSessionsResponse { sessions })
    }
}
