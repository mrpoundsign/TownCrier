//! Twitch EventSub AutoMod event parsing and Helix moderation endpoints.
//!
//! Ported from Go `pkg/platform/twitch/moderation.go`.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::json;

use crate::actions::{do_helix_request_with_retry, HelixContext};
use crate::connector::{clean_channel_name, Connector, OnAutoModHoldFn};
use crate::eventsub::DEFAULT_HELIX_BASE_URL;
use crate::oauth::DEFAULT_TWITCH_CLIENT_ID;
use crate::TwitchError;

/// Inbound Twitch EventSub `automod.message.hold` or `automod.message.update` (v2) event.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AutoModHoldEvent {
    pub message_id: String,
    pub broadcaster_user_id: String,
    pub broadcaster_user_login: String,
    pub channel: String,
    pub user_id: String,
    pub user_login: String,
    pub user_name: String,
    pub text: String,
    pub reason: String,
    pub held_at: DateTime<Utc>,
    pub status: String,
}

#[derive(Default, Deserialize)]
struct EventSubAutoModPayload {
    #[serde(default)]
    broadcaster_user_id: String,
    #[serde(default)]
    broadcaster_user_login: String,
    #[serde(default)]
    user_id: String,
    #[serde(default)]
    user_login: String,
    #[serde(default)]
    user_name: String,
    #[serde(default)]
    message_id: String,
    #[serde(default)]
    message: AutoModMessageBody,
    #[serde(default)]
    reason: String,
    #[serde(default)]
    automod: Option<AutoModDetail>,
    #[serde(default)]
    blocked_term: Option<BlockedTermDetail>,
    #[serde(default)]
    held_at: String,
    #[serde(default)]
    status: String,
}

#[derive(Default, Deserialize)]
struct AutoModMessageBody {
    #[serde(default)]
    text: String,
}

#[derive(Default, Deserialize)]
struct AutoModDetail {
    #[serde(default)]
    category: String,
    #[serde(default)]
    level: i32,
}

#[derive(Default, Deserialize)]
struct BlockedTermDetail {
    #[serde(default)]
    terms_found: Vec<BlockedTermEntry>,
}

#[derive(Default, Deserialize)]
struct BlockedTermEntry {
    #[serde(default)]
    boundary: BlockedTermBoundary,
}

#[derive(Default, Deserialize)]
struct BlockedTermBoundary {
    #[serde(default)]
    start_pos: isize,
    #[serde(default)]
    end_pos: isize,
}

/// Parses a Twitch EventSub `automod.message.hold` or `automod.message.update` (v2) event payload.
pub fn parse_automod_event(
    sub_type: &str,
    event_raw: &serde_json::Value,
    fallback_channel: &str,
) -> Result<Option<AutoModHoldEvent>, TwitchError> {
    let p: EventSubAutoModPayload = serde_json::from_value(event_raw.clone())
        .map_err(|e| TwitchError::Other(format!("unmarshal {sub_type} event: {e}")))?;

    let msg_id = p.message_id.trim().to_string();
    let user_login = p.user_login.trim().to_ascii_lowercase();
    let display_name = {
        let d = p.user_name.trim();
        if d.is_empty() {
            user_login.clone()
        } else {
            d.to_string()
        }
    };
    if msg_id.is_empty() || user_login.is_empty() {
        return Ok(None);
    }

    let ch = {
        let c = clean_channel_name(&p.broadcaster_user_login);
        if c.is_empty() {
            fallback_channel.to_string()
        } else {
            c
        }
    };

    let held_at = if !p.held_at.is_empty() {
        DateTime::parse_from_rfc3339(&p.held_at)
            .map(|dt| dt.with_timezone(&Utc))
            .unwrap_or_else(|_| Utc::now())
    } else {
        Utc::now()
    };

    let reason = format_automod_reason(&p);
    let status = {
        let s = p.status.trim().to_ascii_uppercase();
        if s.is_empty() {
            if sub_type == "automod.message.hold" {
                "PENDING".to_string()
            } else {
                "DENIED".to_string()
            }
        } else {
            s
        }
    };

    Ok(Some(AutoModHoldEvent {
        message_id: msg_id,
        broadcaster_user_id: p.broadcaster_user_id.trim().to_string(),
        broadcaster_user_login: ch.clone(),
        channel: ch,
        user_id: p.user_id.trim().to_string(),
        user_login,
        user_name: display_name,
        text: p.message.text.trim().to_string(),
        reason,
        held_at,
        status,
    }))
}

fn format_automod_reason(p: &EventSubAutoModPayload) -> String {
    match p.reason.trim().to_ascii_lowercase().as_str() {
        "automod" => {
            if let Some(ref am) = p.automod {
                let cat = am.category.trim();
                if !cat.is_empty() {
                    if am.level > 0 {
                        return format!("AutoMod: {cat} (Lvl {})", am.level);
                    }
                    return format!("AutoMod: {cat}");
                }
            }
            "AutoMod".to_string()
        }
        "blocked_term" => {
            if let Some(ref bt) = p.blocked_term {
                if let Some(first) = bt.terms_found.first() {
                    let b = &first.boundary;
                    let runes: Vec<char> = p.message.text.chars().collect();
                    if b.start_pos >= 0
                        && b.end_pos >= b.start_pos
                        && (b.end_pos as usize) < runes.len()
                    {
                        let term: String = runes[b.start_pos as usize..=b.end_pos as usize]
                            .iter()
                            .collect();
                        let term = term.trim();
                        if !term.is_empty() {
                            return format!("Blocked Term: \"{term}\"");
                        }
                    }
                }
            }
            "Blocked Term".to_string()
        }
        _ => {
            if let Some(ref am) = p.automod {
                let cat = am.category.trim();
                if !cat.is_empty() {
                    if am.level > 0 {
                        return format!("AutoMod: {cat} (Lvl {})", am.level);
                    }
                    return format!("AutoMod: {cat}");
                }
            }
            let r = p.reason.trim();
            if !r.is_empty() {
                r.to_string()
            } else {
                "Held for Review".to_string()
            }
        }
    }
}

impl Connector {
    /// Registers the callback invoked on EventSub `automod.message.hold` or `automod.message.update`.
    pub fn set_on_auto_mod_hold(&self, cb: Option<OnAutoModHoldFn>) {
        self.inner.state.lock().on_auto_mod_hold = cb;
    }

    pub(crate) fn emit_auto_mod_hold(&self, ev: AutoModHoldEvent) {
        let cb = self.inner.state.lock().on_auto_mod_hold.clone();
        if let Some(cb) = cb {
            cb(ev);
        }
    }

    pub(crate) async fn resolve_mod_context(&self) -> Result<HelixContext, TwitchError> {
        let (oauth, http_client, helix_base, channel) = {
            let st = self.inner.state.lock();
            (
                st.oauth.clone(),
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
                st.channel.clone(),
            )
        };

        let Some(oauth) = oauth else {
            return Err(TwitchError::InvalidInput(
                "twitch OAuth not connected".into(),
            ));
        };
        if !oauth.has_token() {
            return Err(TwitchError::InvalidInput(
                "twitch OAuth not connected".into(),
            ));
        }
        if channel.is_empty() {
            return Err(TwitchError::InvalidInput(
                "no active Twitch channel configured".into(),
            ));
        }

        let token = oauth.get_valid_access_token().await?;
        let helix_base = if helix_base.is_empty() {
            DEFAULT_HELIX_BASE_URL.to_string()
        } else {
            helix_base
        };
        let client_id = {
            let cid = oauth.client_id();
            if cid.is_empty() {
                DEFAULT_TWITCH_CLIENT_ID.to_string()
            } else {
                cid
            }
        };

        let (moderator_id, broadcaster_id, updated_tok) =
            self.resolve_event_sub_user_ids(&token, &channel).await?;

        Ok(HelixContext {
            http_client,
            helix_base,
            client_id,
            token: updated_tok,
            actor_id: moderator_id,
            broadcaster_id,
            oauth,
            used_bot: false,
        })
    }

    /// Deletes a specific chat message on Twitch via Helix `DELETE /moderation/chat`.
    pub async fn delete_chat_message(&self, message_id: &str) -> Result<(), TwitchError> {
        let msg_id = message_id.trim();
        if msg_id.is_empty() {
            return Err(TwitchError::InvalidInput("empty message ID".into()));
        }
        let hctx = self.resolve_mod_context().await?;
        let req_url = format!(
            "{}/moderation/chat?broadcaster_id={}&moderator_id={}&message_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&hctx.actor_id),
            urlencode(msg_id),
        );
        let (resp, _) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                hctx.http_client
                    .delete(&req_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id)
            })
            .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::NO_CONTENT && status != reqwest::StatusCode::OK {
            let body = resp.text().await.unwrap_or_default();
            return Err(TwitchError::ApiStatus {
                context: "twitch delete message".into(),
                status: status.as_u16(),
                body: truncate_512(&body),
            });
        }
        Ok(())
    }

    /// Bans (`duration_seconds <= 0`) or times out (`duration_seconds > 0`) a Twitch user
    /// via Helix `POST /moderation/bans`.
    pub async fn ban_or_timeout_user(
        &self,
        target_user_id: &str,
        target_login: &str,
        duration_seconds: i32,
        reason: &str,
    ) -> Result<(), TwitchError> {
        let mut clean_id = target_user_id.trim().to_string();
        let clean_login = target_login
            .trim()
            .trim_start_matches('@')
            .trim()
            .to_ascii_lowercase();
        if clean_id.is_empty() && clean_login.is_empty() {
            return Err(TwitchError::InvalidInput(
                "target user ID or username is required".into(),
            ));
        }

        let mut hctx = self.resolve_mod_context().await?;
        if clean_id.is_empty() {
            let (resolved_id, updated_tok) = self
                .resolve_twitch_user_id(&hctx, "", &clean_login)
                .await
                .map_err(|e| {
                    TwitchError::Other(format!(
                        "could not resolve Twitch user ID for {target_login:?}: {e}"
                    ))
                })?;
            clean_id = resolved_id;
            hctx.token = updated_tok;
        }

        let mut data_obj = serde_json::Map::new();
        data_obj.insert("user_id".into(), json!(clean_id));
        if duration_seconds > 0 {
            data_obj.insert("duration".into(), json!(duration_seconds));
        }
        let r = reason.trim();
        if !r.is_empty() {
            data_obj.insert("reason".into(), json!(r));
        }
        let raw_body = json!({ "data": data_obj });
        let req_url = format!(
            "{}/moderation/bans?broadcaster_id={}&moderator_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&hctx.actor_id),
        );

        let (resp, _) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                hctx.http_client
                    .post(&req_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id)
                    .json(&raw_body)
            })
            .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK && status != reqwest::StatusCode::NO_CONTENT {
            let body = resp.text().await.unwrap_or_default();
            return Err(TwitchError::ApiStatus {
                context: "twitch ban/timeout".into(),
                status: status.as_u16(),
                body: truncate_512(&body),
            });
        }
        Ok(())
    }

    /// Approves (`"ALLOW"`) or denies (`"DENY"`) a held AutoMod message via
    /// Helix `POST /moderation/automod/message`.
    pub async fn resolve_automod_message(
        &self,
        msg_id: &str,
        action: &str,
    ) -> Result<(), TwitchError> {
        let clean_msg_id = msg_id.trim();
        let clean_action = action.trim().to_ascii_uppercase();
        if clean_msg_id.is_empty() {
            return Err(TwitchError::InvalidInput("empty held message ID".into()));
        }
        if clean_action != "ALLOW" && clean_action != "DENY" {
            return Err(TwitchError::InvalidInput(format!(
                "invalid automod action {action:?} (must be ALLOW or DENY)"
            )));
        }

        let hctx = self.resolve_mod_context().await?;
        let raw_body = json!({
            "user_id": hctx.actor_id,
            "msg_id": clean_msg_id,
            "action": clean_action,
        });
        let req_url = format!("{}/moderation/automod/message", hctx.helix_base);

        let (resp, _) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                hctx.http_client
                    .post(&req_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id)
                    .json(&raw_body)
            })
            .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::NO_CONTENT && status != reqwest::StatusCode::OK {
            if status == reqwest::StatusCode::NOT_FOUND {
                return Err(TwitchError::AutoModMessageNotFound);
            }
            let body = resp.text().await.unwrap_or_default();
            return Err(TwitchError::ApiStatus {
                context: "twitch automod resolve".into(),
                status: status.as_u16(),
                body: truncate_512(&body),
            });
        }
        Ok(())
    }
}

pub(crate) fn urlencode(s: &str) -> String {
    url::form_urlencoded::byte_serialize(s.as_bytes()).collect()
}

pub(crate) fn truncate_512(s: &str) -> String {
    let trimmed = s.trim();
    if trimmed.len() <= 512 {
        trimmed.to_string()
    } else {
        trimmed.chars().take(512).collect()
    }
}
