//! Outbound platform actions, moderation, OAuth permission scope checks,
//! broadcaster/channel lookup, and reward/gift catalog helpers for `Session`.
//!
//! Ported from Go `internal/app/session_platform_actions.go`.

use std::collections::HashMap;
use std::sync::Arc;
use std::time::Duration;

use rand::seq::SliceRandom;
use tc_bot::{ChannelInfo, PlatformActionRequest, PlatformActionResult};
use tc_config::Config;
use tc_platform_kick::{
    required_scopes_for_action as kick_required_scopes, CustomReward as KickCustomReward,
    BOT_WRITE_KICK_SCOPES,
};
use tc_platform_tiktok::GiftCatalogEntry;
use tc_platform_twitch::{
    required_scopes_for_action as twitch_required_scopes, ClipQueryOptions,
    CustomReward as TwitchCustomReward, CustomRewardUpdate, UserInfo as TwitchUserInfo,
    BOT_ACCOUNT_TWITCH_SCOPES, BOT_WRITE_TWITCH_SCOPES,
};

#[derive(serde::Serialize)]
struct SerializableUserInfo<'a> {
    id: &'a str,
    login: &'a str,
    display_name: &'a str,
    profile_image_url: &'a str,
    description: &'a str,
    broadcaster_type: &'a str,
    created_at: &'a str,
}

impl<'a> From<&'a TwitchUserInfo> for SerializableUserInfo<'a> {
    fn from(u: &'a TwitchUserInfo) -> Self {
        Self {
            id: &u.id,
            login: &u.login,
            display_name: &u.display_name,
            profile_image_url: &u.profile_image_url,
            description: &u.description,
            broadcaster_type: &u.broadcaster_type,
            created_at: &u.created_at,
        }
    }
}
use tc_proto::plugin::v1::{
    setting_value, ActionArgs, ActionValue, SettingField, SettingFieldType,
};
use tc_ws::{
    ExternalActionCatalog, ExternalActionSettingField, ExternalActionSettingOption,
    ExternalActionVisual, ExternalBotAction, ExternalPluginAction,
};

use crate::session::Session;

/// Describes a connected platform account whose stored OAuth token lacks newly added Bot Action scopes.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PlatformPermissionNotice {
    pub platform: String,
    pub display_name: String,
    pub missing_scopes: Vec<String>,
    pub summary: String,
}

impl Session {
    /// Enumerates exported Bot Actions (`expose_to_deck`) and running Plugin Actions.
    pub fn list_external_actions(&self) -> ExternalActionCatalog {
        let cfg = self.config_snapshot();
        let mut bot_actions: Vec<ExternalBotAction> = cfg
            .bot
            .actions
            .iter()
            .filter(|a| a.expose_to_deck)
            .map(|a| {
                let def_vis = tc_bot::default_bot_action_visual(a);
                ExternalBotAction {
                    id: a.id.clone(),
                    name: a.name.clone(),
                    group: a.group.trim().to_string(),
                    enabled: a.enabled,
                    queue_id: a.queue_id.clone(),
                    default_title: def_vis.title,
                    default_color: def_vis.color,
                    default_image: def_vis.image,
                    hide_title: true,
                    visual: None,
                }
            })
            .collect();

        if let Some(bot_eng) = self.bot_engine() {
            for ba in &mut bot_actions {
                if let Some(live) = bot_eng.action_visual(&ba.id) {
                    ba.visual = Some(ExternalActionVisual {
                        title: live.title,
                        subtitle: live.subtitle,
                        color: live.color,
                        background_color: live.background_color,
                        image: live.image,
                        state: live.state,
                        has_progress: live.has_progress,
                        progress_percent: live.progress_percent,
                        feedback_value: live.feedback_value,
                    });
                }
            }
        }

        let mut plugin_actions = Vec::new();
        if let Some(pm) = self.plugin_manager() {
            for p in pm.plugins() {
                if p.state != tc_pluginhost::RunState::Running {
                    continue;
                }
                for ad in &p.actions {
                    let visual = p.action_visuals.get(&ad.id).map(|av| ExternalActionVisual {
                        title: av.title.clone(),
                        subtitle: av.subtitle.clone(),
                        color: av.color.clone(),
                        background_color: av.background_color.clone(),
                        image: av.image_data_uri.clone(),
                        state: av.state,
                        has_progress: av.has_progress,
                        progress_percent: av.progress_percent,
                        feedback_value: av.feedback_value.clone(),
                    });
                    plugin_actions.push(ExternalPluginAction {
                        plugin_uuid: p.uuid.clone(),
                        plugin_name: p.name.clone(),
                        action_id: ad.id.clone(),
                        action_name: ad.name.clone(),
                        description: ad.description.clone(),
                        controllers: ad.controllers.clone(),
                        default_title: ad.default_title.clone(),
                        default_color: ad.default_color.clone(),
                        default_image: ad.default_image.clone(),
                        hide_title: ad.hide_title,
                        settings_schema: convert_plugin_params_schema(&ad.params_schema),
                        visual,
                    });
                }
            }
        }

        ExternalActionCatalog {
            bot_actions,
            plugin_actions,
        }
    }

    pub fn run_external_bot_action(
        &self,
        action_id_or_name: &str,
        args: HashMap<String, String>,
        run_immediately: bool,
    ) -> Result<(), String> {
        let bot = self
            .bot_engine()
            .ok_or_else(|| "bot engine unavailable".to_string())?;
        bot.run_action_async(action_id_or_name, Some(args), run_immediately)
            .map_err(|e| e.to_string())
    }

    pub fn run_external_plugin_action(
        &self,
        plugin_uuid: &str,
        action_id: &str,
        args: HashMap<String, String>,
    ) -> Result<(), String> {
        let pm = self
            .plugin_manager()
            .ok_or_else(|| "plugin manager unavailable".to_string())?;
        let pb_args = (!args.is_empty()).then(|| ActionArgs {
            args: args
                .into_iter()
                .map(|(k, v)| {
                    (
                        k,
                        ActionValue {
                            kind: Some(tc_proto::plugin::v1::action_value::Kind::StringVal(v)),
                        },
                    )
                })
                .collect(),
        });
        pm.run_plugin_action(
            &tc_pluginhost::CancelToken::new().with_timeout(Duration::from_secs(10)),
            plugin_uuid,
            action_id,
            pb_args,
        )
        .map(|_| ())
        .map_err(|e| e.to_string())
    }

    #[allow(clippy::too_many_arguments)]
    pub async fn moderate_platform_user(
        &self,
        platform: &str,
        action: &str,
        user_id: &str,
        user_name: &str,
        message_id: &str,
        duration_sec: i32,
        reason: &str,
    ) -> Result<(), String> {
        let act = action.trim().to_lowercase();
        match platform.trim().to_lowercase().as_str() {
            "twitch" => match act.as_str() {
                "delete" | "delete_message" => self
                    .inner
                    .twitch_connector
                    .delete_chat_message(message_id)
                    .await
                    .map_err(|e| e.to_string()),
                "timeout" => {
                    let dur = if duration_sec <= 0 { 600 } else { duration_sec };
                    self.inner
                        .twitch_connector
                        .ban_or_timeout_user(user_id, user_name, dur, reason)
                        .await
                        .map_err(|e| e.to_string())
                }
                "ban" => self
                    .inner
                    .twitch_connector
                    .ban_or_timeout_user(user_id, user_name, 0, reason)
                    .await
                    .map_err(|e| e.to_string()),
                "unban" | "untimeout" => self
                    .inner
                    .twitch_connector
                    .unban_user(user_id, user_name)
                    .await
                    .map_err(|e| e.to_string()),
                _ => Err(format!("unsupported twitch moderation action {action:?}")),
            },
            "youtube" => match act.as_str() {
                "delete" | "delete_message" => self
                    .inner
                    .youtube_connector
                    .delete_chat_message(message_id)
                    .await
                    .map_err(|e| e.to_string()),
                "timeout" => {
                    let dur = if duration_sec <= 0 { 300 } else { duration_sec };
                    self.inner
                        .youtube_connector
                        .ban_or_timeout_user(user_id, dur)
                        .await
                        .map_err(|e| e.to_string())
                }
                "ban" => self
                    .inner
                    .youtube_connector
                    .ban_or_timeout_user(user_id, 0)
                    .await
                    .map_err(|e| e.to_string()),
                _ => Err(format!("unsupported youtube moderation action {action:?}")),
            },
            "kick" => {
                let mut target_id = user_id.trim().to_string();
                if target_id.is_empty()
                    && !user_name.trim().is_empty()
                    && matches!(act.as_str(), "timeout" | "ban" | "unban" | "untimeout")
                {
                    if let Ok(Some(ch_info)) =
                        self.inner.kick_connector.lookup_channel(user_name).await
                    {
                        if ch_info.broadcaster_user_id > 0 {
                            target_id = ch_info.broadcaster_user_id.to_string();
                        }
                    }
                }
                match act.as_str() {
                    "delete" | "delete_message" => self
                        .inner
                        .kick_connector
                        .delete_chat_message(message_id)
                        .await
                        .map_err(|e| e.to_string()),
                    "timeout" => {
                        let dur = if duration_sec <= 0 { 600 } else { duration_sec };
                        self.inner
                            .kick_connector
                            .ban_or_timeout_user(&target_id, dur, reason)
                            .await
                            .map_err(|e| e.to_string())
                    }
                    "ban" => self
                        .inner
                        .kick_connector
                        .ban_or_timeout_user(&target_id, 0, reason)
                        .await
                        .map_err(|e| e.to_string()),
                    "unban" | "untimeout" => self
                        .inner
                        .kick_connector
                        .unban_user(&target_id)
                        .await
                        .map_err(|e| e.to_string()),
                    _ => Err(format!("unsupported kick moderation action {action:?}")),
                }
            }
            _ => Err(format!("unsupported moderation platform {platform:?}")),
        }
    }

    pub async fn update_platform_redemption_status(
        &self,
        platform: &str,
        reward_id: &str,
        redemption_id: &str,
        status: &str,
    ) -> Result<(), String> {
        let plat = if platform.trim().is_empty() {
            "twitch".to_string()
        } else {
            platform.trim().to_lowercase()
        };
        if plat == "twitch" {
            self.inner
                .twitch_connector
                .update_redemption_status(reward_id, redemption_id, status)
                .await
                .map_err(|e| e.to_string())
        } else {
            Err(format!(
                "redemption status update is not supported on platform {platform:?}"
            ))
        }
    }

    pub fn missing_platform_action_scopes(&self, platform: &str, operation: &str) -> Vec<String> {
        let plat = if platform.trim().is_empty() {
            "twitch".to_string()
        } else {
            platform.trim().to_lowercase()
        };
        match plat.as_str() {
            "twitch" if self.inner.twitch_oauth.has_token() => self
                .inner
                .twitch_oauth
                .missing_scopes(twitch_required_scopes(operation)),
            "kick" if self.inner.kick_oauth.has_token() => self
                .inner
                .kick_oauth
                .missing_scopes(kick_required_scopes(operation)),
            _ => Vec::new(),
        }
    }

    pub fn pending_platform_permission_updates(&self) -> Vec<PlatformPermissionNotice> {
        let mut out = Vec::new();
        if self.inner.twitch_oauth.has_token() {
            let missing = self
                .inner
                .twitch_oauth
                .missing_scopes(BOT_WRITE_TWITCH_SCOPES);
            if !missing.is_empty() {
                out.push(PlatformPermissionNotice {
                    platform: "twitch".to_string(),
                    display_name: "Twitch".to_string(),
                    missing_scopes: missing,
                    summary: "New Twitch bot permissions available (Chat Modes, Shield Mode, Commercials, Raids, Announcements, Rewards).".to_string(),
                });
            }
        }
        if self.inner.twitch_bot_oauth.has_token() {
            let missing = self
                .inner
                .twitch_bot_oauth
                .missing_scopes(BOT_ACCOUNT_TWITCH_SCOPES);
            if !missing.is_empty() {
                out.push(PlatformPermissionNotice {
                    platform: "twitch".to_string(),
                    display_name: "Twitch Bot".to_string(),
                    missing_scopes: missing,
                    summary: "Secondary Twitch bot account is missing chat/moderation permissions (Chat Modes, Shield Mode, Clear Chat, Announcements, Shoutouts).".to_string(),
                });
            }
        }
        if self.inner.kick_oauth.has_token() {
            let missing = self.inner.kick_oauth.missing_scopes(BOT_WRITE_KICK_SCOPES);
            if !missing.is_empty() {
                out.push(PlatformPermissionNotice {
                    platform: "kick".to_string(),
                    display_name: "Kick".to_string(),
                    missing_scopes: missing,
                    summary: "New Kick bot permissions available (Update Stream Title/Category, Toggle Channel Rewards, Run Ad Break).".to_string(),
                });
            }
        }
        out
    }

    pub async fn execute_platform_action(
        &self,
        req: PlatformActionRequest,
    ) -> Result<PlatformActionResult, String> {
        let plat = if req.platform.trim().is_empty() {
            "twitch".to_string()
        } else {
            req.platform.trim().to_lowercase()
        };
        let op = req.operation.trim().to_lowercase();

        let missing = self.missing_platform_action_scopes(&plat, &op);
        if !missing.is_empty() {
            let disp = match plat.as_str() {
                "kick" => "Kick",
                "youtube" => "YouTube",
                _ => "Twitch",
            };
            return Err(format!(
                "missing {disp} OAuth permission ({}) — reconnect in Settings → Platforms → {disp}",
                missing.join(", ")
            ));
        }

        match plat.as_str() {
            "twitch" => self.execute_twitch_platform_action(&op, &req).await,
            "youtube" => self.execute_youtube_platform_action(&op, &req).await,
            "kick" => self.execute_kick_platform_action(&op, &req).await,
            _ => Err(format!("platform actions are not supported on {plat:?}")),
        }
    }

    async fn execute_twitch_platform_action(
        &self,
        op: &str,
        req: &PlatformActionRequest,
    ) -> Result<PlatformActionResult, String> {
        let tw = &self.inner.twitch_connector;
        match op {
            "lookup_user" | "lookup_user_by_id" => {
                let target = req.target.trim().trim_start_matches('@');
                let (info, exists) =
                    if op == "lookup_user_by_id" || req.mode.trim().eq_ignore_ascii_case("by_id") {
                        tw.lookup_user_by_id(target).await
                    } else {
                        tw.lookup_user(target).await
                    }
                    .map_err(|e| e.to_string())?;
                let mut res = PlatformActionResult {
                    resolved_user: info.login.clone(),
                    resolved_display: info.display_name.clone(),
                    resolved_id: info.id.clone(),
                    profile_image_url: info.profile_image_url.clone(),
                    description: info.description.clone(),
                    broadcaster_type: info.broadcaster_type.clone(),
                    created_at: info.created_at.clone(),
                    user_exists: Some(exists),
                    ..Default::default()
                };
                if exists && !info.id.is_empty() {
                    if let Ok((ch_info, true)) = tw.get_channel_info(&info.id, &info.login).await {
                        res.stream_title = ch_info.title;
                        res.category = ch_info.category;
                        res.category_id = ch_info.category_id;
                        res.tags = ch_info.tags;
                    }
                }
                Ok(res)
            }
            "broadcaster_info" => {
                let info = tw.get_broadcaster_info().await.map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_user: info.login,
                    resolved_display: info.display_name,
                    resolved_id: info.id,
                    stream_title: info.title,
                    category: info.game,
                    ..Default::default()
                })
            }
            "follow_age" => {
                let info = tw
                    .get_follow_age(&req.target)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_user: info.user_login,
                    resolved_display: info.user_name,
                    resolved_id: info.user_id,
                    is_following: Some(info.following),
                    followed_at: info.followed_at,
                    ..Default::default()
                })
            }
            "shoutout" => {
                let target = req.target.trim().trim_start_matches('@');
                if target.is_empty() {
                    return Err("shoutout target username or id is required".to_string());
                }
                let (tid, tlogin) = if req.mode.trim().eq_ignore_ascii_case("by_id") {
                    (target, "")
                } else {
                    ("", target)
                };
                let (ru, rid) = tw
                    .send_shoutout_as(tid, tlogin, &req.send_as)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_user: ru,
                    resolved_id: rid,
                    ..Default::default()
                })
            }
            "announcement" => {
                let msg = req.text.trim();
                if msg.is_empty() {
                    return Err("announcement message text is required".to_string());
                }
                tw.send_announcement_as(msg, &req.color, &req.send_as)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "toggle_reward" => {
                let key = if !req.reward_id.trim().is_empty() {
                    req.reward_id.trim()
                } else {
                    req.target.trim()
                };
                let title = tw
                    .update_custom_reward_state(key, &req.mode)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_title: title,
                    ..Default::default()
                })
            }
            "clear_chat" => {
                tw.clear_chat_as(&req.send_as)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "chat_mode" => {
                tw.update_chat_settings_as(&req.mode, req.duration, &req.send_as)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "shield_mode" => {
                let active = !req.mode.trim().eq_ignore_ascii_case("off");
                tw.set_shield_mode_as(active, &req.send_as)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "commercial" => {
                tw.start_commercial(req.duration)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "raid" => {
                if req.mode.trim().eq_ignore_ascii_case("cancel") {
                    tw.cancel_raid().await.map_err(|e| e.to_string())?;
                    return Ok(PlatformActionResult::default());
                }
                let target = req.target.trim().trim_start_matches('@');
                let (tid, tlogin) = if req.mode.trim().eq_ignore_ascii_case("by_id") {
                    (target, "")
                } else {
                    ("", target)
                };
                let (ru, rid) = tw
                    .start_raid(tid, tlogin)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_user: ru,
                    resolved_id: rid,
                    ..Default::default()
                })
            }
            "create_clip" => {
                let url = tw.create_clip().await.map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    clip_url: url,
                    ..Default::default()
                })
            }
            "stream_marker" => {
                let desc = req.text.trim();
                let len = desc.chars().count();
                if len > 140 {
                    return Err(format!(
                        "twitch stream marker description exceeds 140 characters ({len})"
                    ));
                }
                tw.create_stream_marker(desc)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "update_channel_info" => {
                let title = req.text.trim();
                let cat_in = req.category.trim();
                let tags: Vec<String> = req
                    .tags
                    .iter()
                    .map(|t| t.trim().to_string())
                    .filter(|t| !t.is_empty())
                    .collect();
                if title.is_empty() && cat_in.is_empty() && tags.is_empty() {
                    return Err(
                        "update channel info requires a title, category, or tag".to_string()
                    );
                }
                let cat_id = if !cat_in.is_empty() {
                    if req.mode.trim().eq_ignore_ascii_case("game_id") {
                        cat_in.to_string()
                    } else {
                        tw.resolve_game_id(cat_in)
                            .await
                            .map_err(|e| e.to_string())?
                    }
                } else {
                    String::new()
                };
                tw.modify_channel_info(title, &cat_id, &tags)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "create_poll" => {
                let id = tw
                    .create_poll(&req.text, &req.choices, req.duration, req.cost)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_id: id,
                    ..Default::default()
                })
            }
            "end_poll" => {
                let pid = if !req.extra_id.trim().is_empty() {
                    req.extra_id.trim()
                } else {
                    req.target.trim()
                };
                tw.end_poll(pid, &req.mode)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "create_prediction" => {
                let id = tw
                    .create_prediction(&req.text, &req.choices, req.duration)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_id: id,
                    ..Default::default()
                })
            }
            "end_prediction" => {
                let pid = if !req.extra_id.trim().is_empty() {
                    req.extra_id.trim()
                } else {
                    req.target.trim()
                };
                tw.end_prediction(pid, &req.mode, &req.prompt)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "whisper" => {
                tw.send_whisper_as("", &req.target, &req.text, &req.send_as)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "warn_user" => {
                let reason = if !req.description.trim().is_empty() {
                    req.description.trim()
                } else {
                    req.text.trim()
                };
                tw.warn_user_as("", &req.target, reason, &req.send_as)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "add_moderator" => {
                tw.add_moderator("", &req.target)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "remove_moderator" => {
                tw.remove_moderator("", &req.target)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "add_vip" => {
                tw.add_vip("", &req.target)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "remove_vip" => {
                tw.remove_vip("", &req.target)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "list_vips" => {
                let vips = tw.list_vips().await.map_err(|e| e.to_string())?;
                let ser_vips: Vec<SerializableUserInfo<'_>> =
                    vips.iter().map(SerializableUserInfo::from).collect();
                let json = serde_json::to_string(&ser_vips).map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    json_result: json,
                    ..Default::default()
                })
            }
            "get_clips" => {
                let mut opts = ClipQueryOptions {
                    started_at: req.description.trim().to_string(),
                    ended_at: req.color.trim().to_string(),
                    first: (if req.cost > 0 { req.cost } else { req.duration }).max(0) as usize,
                    ..Default::default()
                };
                match req.mode.trim().to_lowercase().as_str() {
                    "game" => {
                        opts.game_id = if !req.extra_id.trim().is_empty() {
                            req.extra_id.trim().to_string()
                        } else {
                            req.target.trim().to_string()
                        };
                    }
                    "user" => opts.broadcaster_login = req.target.trim().to_string(),
                    "user_id" => opts.broadcaster_id = req.target.trim().to_string(),
                    _ => {}
                }
                match req.extra_id.trim().to_lowercase().as_str() {
                    "featured_true" => opts.is_featured = Some(true),
                    "featured_false" => opts.is_featured = Some(false),
                    _ => {}
                }
                let clips = tw.get_clips(opts).await.map_err(|e| e.to_string())?;
                let json = serde_json::to_string(&clips).map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    json_result: json,
                    ..Default::default()
                })
            }
            "update_reward" => {
                let key = if !req.reward_id.trim().is_empty() {
                    req.reward_id.trim()
                } else {
                    req.target.trim()
                };
                let val_int = if req.cost != 0 {
                    req.cost
                } else {
                    req.duration
                };
                let prompt_val = if !req.prompt.is_empty() {
                    &req.prompt
                } else {
                    &req.description
                };
                let mut upd = CustomRewardUpdate::default();
                match req.mode.trim().to_lowercase().as_str() {
                    "title" => upd.title = Some(req.text.clone()),
                    "prompt" => upd.prompt = Some(prompt_val.clone()),
                    "color" => upd.background_color = Some(req.color.trim().to_string()),
                    "cost" => {
                        upd.cost = Some(val_int);
                        upd.cost_additive = req.additive;
                    }
                    "cooldown" => {
                        upd.global_cooldown_sec = Some(val_int);
                        upd.cooldown_additive = req.additive;
                    }
                    "max_per_stream" => {
                        upd.max_per_stream = Some(val_int);
                        upd.max_per_stream_additive = req.additive;
                    }
                    "max_per_user_per_stream" => {
                        upd.max_per_user_per_stream = Some(val_int);
                        upd.max_per_user_additive = req.additive;
                    }
                    _ => {
                        if !req.text.is_empty() {
                            upd.title = Some(req.text.clone());
                        }
                        if !prompt_val.is_empty() {
                            upd.prompt = Some(prompt_val.clone());
                        }
                        if !req.color.trim().is_empty() {
                            upd.background_color = Some(req.color.trim().to_string());
                        }
                        if val_int > 0 {
                            upd.cost = Some(val_int);
                        }
                    }
                }
                tw.update_custom_reward(key, upd)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "automod_resolve" => {
                let msg_id = req.target.trim();
                if msg_id.is_empty() {
                    return Err("held message id is required".to_string());
                }
                let action = if req.mode.trim().is_empty() {
                    "ALLOW".to_string()
                } else {
                    req.mode.trim().to_uppercase()
                };
                tw.resolve_automod_message(msg_id, &action)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "viewer_count" => {
                let (cnt, live) = tw
                    .get_stream_viewer_count()
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    int_result: cnt,
                    bool_result: Some(live),
                    ..Default::default()
                })
            }
            "follower_count" => {
                let cnt = tw.get_follower_count().await.map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    int_result: cnt,
                    ..Default::default()
                })
            }
            "team_info" => {
                let teams = tw
                    .get_channel_teams(&req.target)
                    .await
                    .map_err(|e| e.to_string())?;
                let json = serde_json::to_string(&teams).map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    json_result: json,
                    ..Default::default()
                })
            }
            "random_users" => {
                let mut chatters = tw.get_chatters(100).await.map_err(|e| e.to_string())?;
                let want = req.count.max(1) as usize;
                let mut rng = rand::thread_rng();
                chatters.shuffle(&mut rng);
                chatters.truncate(want);
                let ser: Vec<SerializableUserInfo<'_>> =
                    chatters.iter().map(SerializableUserInfo::from).collect();
                let json = serde_json::to_string(&ser).map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    json_result: json,
                    ..Default::default()
                })
            }
            "present_user" => {
                let chatters = tw.get_chatters(100).await.map_err(|e| e.to_string())?;
                let idx = if req.count >= 0 && (req.count as usize) < chatters.len() {
                    req.count as usize
                } else {
                    0
                };
                let user = chatters.get(idx).map(SerializableUserInfo::from);
                let json = serde_json::json!({
                    "total": chatters.len(),
                    "user": user,
                })
                .to_string();
                Ok(PlatformActionResult {
                    json_result: json,
                    ..Default::default()
                })
            }
            "toggle_reward_group" => {
                let group = req.target.trim();
                if group.is_empty() {
                    return Err("reward group name is required".to_string());
                }
                let rewards = tw.list_custom_rewards().await.map_err(|e| e.to_string())?;
                let low_group = group.to_lowercase();
                let prefix = format!("[{low_group}]");
                let mut matched: Vec<_> = rewards
                    .iter()
                    .filter(|r| {
                        let t = r.title.trim();
                        t.eq_ignore_ascii_case(group) || t.to_lowercase().starts_with(&prefix)
                    })
                    .collect();
                if matched.is_empty() {
                    matched = rewards
                        .iter()
                        .filter(|r| r.title.to_lowercase().contains(&low_group))
                        .collect();
                }
                for r in &matched {
                    tw.update_custom_reward_state(&r.id, &req.mode)
                        .await
                        .map_err(|e| e.to_string())?;
                }
                Ok(PlatformActionResult {
                    int_result: matched.len() as i32,
                    ..Default::default()
                })
            }
            "add_channel_tag" => {
                tw.add_channel_tag(&req.text)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "remove_channel_tag" => {
                tw.remove_channel_tag(&req.text)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "add_blocked_term" => {
                tw.add_blocked_term(&req.text)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            _ => Err(format!(
                "unsupported twitch platform action {:?}",
                req.operation
            )),
        }
    }

    async fn execute_youtube_platform_action(
        &self,
        op: &str,
        req: &PlatformActionRequest,
    ) -> Result<PlatformActionResult, String> {
        match op {
            "update_broadcast" => {
                self.inner
                    .youtube_connector
                    .update_broadcast_metadata(&req.text, &req.description)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "ad_break" => {
                self.inner
                    .youtube_connector
                    .insert_cuepoint(req.duration)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            _ => Err(format!(
                "unsupported youtube platform action {:?}",
                req.operation
            )),
        }
    }

    async fn execute_kick_platform_action(
        &self,
        op: &str,
        req: &PlatformActionRequest,
    ) -> Result<PlatformActionResult, String> {
        let kk = &self.inner.kick_connector;
        match op {
            "lookup_user" => {
                let target = req.target.trim().trim_start_matches('@');
                let info_opt = kk.lookup_channel(target).await.map_err(|e| e.to_string())?;
                let exists = info_opt.is_some();
                let info = info_opt.unwrap_or_default();
                let id_str = if info.broadcaster_user_id > 0 {
                    info.broadcaster_user_id.to_string()
                } else {
                    String::new()
                };
                Ok(PlatformActionResult {
                    resolved_user: info.slug,
                    resolved_display: info.username,
                    resolved_id: id_str,
                    stream_title: info.stream_title,
                    category: info.category,
                    user_exists: Some(exists),
                    ..Default::default()
                })
            }
            "update_channel_info" => {
                kk.update_channel_info(&req.text, &req.category, &req.tags)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            "toggle_reward" => {
                let key = if !req.reward_id.trim().is_empty() {
                    req.reward_id.trim()
                } else {
                    req.target.trim()
                };
                let title = kk
                    .update_custom_reward_state(key, &req.mode)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult {
                    resolved_title: title,
                    ..Default::default()
                })
            }
            "ad_break" => {
                kk.start_ad_break(req.duration)
                    .await
                    .map_err(|e| e.to_string())?;
                Ok(PlatformActionResult::default())
            }
            _ => Err(format!(
                "unsupported kick platform action {:?}",
                req.operation
            )),
        }
    }

    pub fn lookup_bot_broadcaster_info(&self, platform: &str) -> (String, String, String) {
        let plat = if platform.trim().is_empty() {
            "twitch".to_string()
        } else {
            platform.trim().to_lowercase()
        };
        match plat.as_str() {
            "twitch" => {
                if self.inner.twitch_oauth.has_token() {
                    let (uid, login, disp) = self.inner.twitch_oauth.stored_user();
                    if !uid.is_empty() || !login.is_empty() || !disp.is_empty() {
                        return (uid, login, disp);
                    }
                }
                let ch = self.inner.twitch_connector.channel();
                if !ch.trim().is_empty() {
                    return (
                        String::new(),
                        ch.trim().to_lowercase(),
                        ch.trim().to_string(),
                    );
                }
            }
            "kick" => {
                if self.inner.kick_oauth.has_token() {
                    if let Ok(tok) = self.inner.kick_oauth.load_token() {
                        let id_str = if tok.broadcaster_user_id > 0 {
                            tok.broadcaster_user_id.to_string()
                        } else {
                            String::new()
                        };
                        let slug = tok.slug.trim().to_string();
                        let disp = if tok.username.trim().is_empty() {
                            slug.clone()
                        } else {
                            tok.username.trim().to_string()
                        };
                        if !id_str.is_empty() || !slug.is_empty() || !disp.is_empty() {
                            return (id_str, slug, disp);
                        }
                    }
                }
                let ch = self.inner.kick_connector.channel();
                if !ch.trim().is_empty() {
                    return (
                        String::new(),
                        ch.trim().to_lowercase(),
                        ch.trim().to_string(),
                    );
                }
            }
            "youtube" => {
                if let Some(p_cfg) = self.config_snapshot().platforms.get("youtube") {
                    let ch = p_cfg.account_name.trim();
                    if !ch.is_empty() {
                        return (String::new(), ch.to_string(), ch.to_string());
                    }
                }
            }
            _ => {}
        }
        (String::new(), String::new(), String::new())
    }

    pub async fn lookup_bot_channel_info(
        &self,
        platform: &str,
        user_id: &str,
        user_login: &str,
    ) -> Result<ChannelInfo, String> {
        let plat = if platform.trim().is_empty() {
            "twitch".to_string()
        } else {
            platform.trim().to_lowercase()
        };
        if plat != "twitch" {
            return Ok(ChannelInfo::default());
        }
        let (info, found) = self
            .inner
            .twitch_connector
            .get_channel_info(user_id, user_login)
            .await
            .map_err(|e| e.to_string())?;
        if !found {
            return Ok(ChannelInfo::default());
        }
        Ok(ChannelInfo {
            title: info.title,
            category: info.category,
        })
    }

    pub async fn list_twitch_custom_rewards(&self) -> Result<Vec<TwitchCustomReward>, String> {
        self.inner
            .twitch_connector
            .list_custom_rewards()
            .await
            .map_err(|e| e.to_string())
    }

    pub async fn list_kick_custom_rewards(&self) -> Result<Vec<KickCustomReward>, String> {
        self.inner
            .kick_connector
            .list_custom_rewards()
            .await
            .map_err(|e| e.to_string())
    }

    pub fn list_tiktok_gifts(&self) -> Vec<GiftCatalogEntry> {
        self.inner.tiktok_connector.catalog().list()
    }
}

pub(crate) fn convert_plugin_params_schema(
    fields: &[SettingField],
) -> Vec<ExternalActionSettingField> {
    let mut out = Vec::new();
    for sf in fields {
        if sf.key.trim().is_empty() {
            continue;
        }
        let field_type = match SettingFieldType::try_from(sf.r#type).ok() {
            Some(SettingFieldType::Select) => "select",
            Some(SettingFieldType::Number) => "number",
            Some(SettingFieldType::Bool) => "bool",
            Some(SettingFieldType::Multiline) => "multiline",
            Some(SettingFieldType::Color) => "color",
            Some(SettingFieldType::File) => "file",
            Some(SettingFieldType::Password) => "password",
            Some(SettingFieldType::Info)
            | Some(SettingFieldType::Link)
            | Some(SettingFieldType::Button) => continue,
            _ => "text",
        };
        let default_val = sf
            .default_value
            .as_ref()
            .and_then(|dv| match dv.kind.as_ref()? {
                setting_value::Kind::StringVal(s) => Some(serde_json::json!(s)),
                setting_value::Kind::NumberVal(n) => Some(serde_json::json!(n)),
                setting_value::Kind::BoolVal(b) => Some(serde_json::json!(b)),
                _ => None,
            });
        let options = sf
            .options
            .iter()
            .map(|o| ExternalActionSettingOption {
                label: o.label.clone(),
                value: o.value.clone(),
            })
            .collect();
        out.push(ExternalActionSettingField {
            key: sf.key.clone(),
            label: sf.label.clone(),
            field_type: field_type.to_string(),
            section: sf.section.clone(),
            default: default_val,
            placeholder: sf.placeholder.clone(),
            help: sf.help.clone(),
            options,
            file_extensions: sf.file_extensions.clone(),
            required: sf.required,
        });
    }
    out
}

#[allow(dead_code)]
fn _unused(_: Arc<Config>) {}
