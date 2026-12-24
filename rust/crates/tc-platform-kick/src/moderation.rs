//! Kick Public API v1 moderation methods and authenticated request retry helper.
//!
//! Ported from Go `pkg/platform/kick/moderation.go`.

use serde::{Deserialize, Serialize};

use crate::connector::{encode_path_segment, normalize_channel_info, Connector};
use crate::error::KickError;
use crate::oauth::OAuthManager;

#[derive(Serialize)]
struct KickBanRequest {
    broadcaster_user_id: i64,
    user_id: i64,
    #[serde(skip_serializing_if = "is_zero_i32")]
    duration: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    reason: String,
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

pub(crate) async fn do_kick_request_with_retry<F>(
    _http_client: &reqwest::Client,
    oauth: &OAuthManager,
    token: &str,
    build_req: F,
) -> Result<reqwest::Response, KickError>
where
    F: Fn(&str) -> reqwest::RequestBuilder,
{
    let resp = build_req(token).send().await?;
    if resp.status() == reqwest::StatusCode::UNAUTHORIZED {
        if let Ok(new_tok) = oauth.handle_unauthorized_token(token).await {
            if !new_tok.is_empty() {
                drop(resp);
                return Ok(build_req(&new_tok).send().await?);
            }
        }
    }
    Ok(resp)
}

impl Connector {
    pub(crate) async fn resolve_mod_context(
        &self,
    ) -> Result<(reqwest::Client, String, String, OAuthManager), KickError> {
        let (oauth, http_client, api_base) = self.mod_snapshot();
        let Some(oauth) = oauth else {
            return Err(KickError::Other("kick OAuth not connected".to_string()));
        };
        if !oauth.has_token() {
            return Err(KickError::Other("kick OAuth not connected".to_string()));
        }
        let token = oauth
            .get_valid_access_token()
            .await
            .map_err(|e| KickError::Other(format!("kick access token error: {e}")))?;
        if token.is_empty() {
            return Err(KickError::Other(
                "kick access token error: empty token".to_string(),
            ));
        }
        Ok((http_client, api_base, token, oauth))
    }

    pub(crate) async fn resolve_broadcaster_user_id(
        &self,
        oauth: &OAuthManager,
    ) -> Result<i64, KickError> {
        if let Ok(tok) = oauth.load_token() {
            if tok.broadcaster_user_id > 0 {
                return Ok(tok.broadcaster_user_id);
            }
        }
        let (b_id, _, _) = oauth.fetch_authenticated_channel().await?;
        if b_id <= 0 {
            return Err(KickError::Other(
                "authenticated Kick channel has no broadcaster_user_id".to_string(),
            ));
        }
        Ok(b_id)
    }

    /// Deletes a single chat message via Kick Public API v1 `DELETE /public/v1/chat/{message_id}`.
    pub async fn delete_chat_message(&self, message_id: &str) -> Result<(), KickError> {
        let msg_id = message_id.trim();
        if msg_id.is_empty() {
            return Err(KickError::Other("empty Kick message ID".to_string()));
        }

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let endpoint = format!("{api_base}/chat/{}", encode_path_segment(msg_id));
        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .delete(&endpoint)
                .bearer_auth(tok)
                .header("Accept", "application/json")
        })
        .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::NO_CONTENT && status != reqwest::StatusCode::OK {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::Other(format!(
                "kick delete message HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }
        Ok(())
    }

    /// Bans (`duration_seconds <= 0`) or times out (`duration_seconds > 0`, converted to minutes `1..=10080`)
    /// a user in Kick chat via Kick Public API v1 `POST /public/v1/moderation/bans`.
    pub async fn ban_or_timeout_user(
        &self,
        target_user_id: &str,
        duration_seconds: i32,
        reason: &str,
    ) -> Result<(), KickError> {
        let uid_str = target_user_id.trim();
        if uid_str.is_empty() {
            return Err(KickError::Other("empty target Kick user ID".to_string()));
        }
        let uid: i64 =
            uid_str.parse().ok().filter(|&v| v > 0).ok_or_else(|| {
                KickError::Other(format!("invalid numeric Kick user ID {uid_str:?}"))
            })?;

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let broadcaster_id = self.resolve_broadcaster_user_id(&oauth).await?;
        if broadcaster_id <= 0 {
            return Err(KickError::Other(
                "resolve Kick broadcaster_user_id: missing id".to_string(),
            ));
        }

        let dur_min = if duration_seconds > 0 {
            ((duration_seconds + 59) / 60).clamp(1, 10080)
        } else {
            0
        };

        let payload = KickBanRequest {
            broadcaster_user_id: broadcaster_id,
            user_id: uid,
            duration: dur_min,
            reason: reason.trim().to_string(),
        };
        let raw = serde_json::to_vec(&payload)?;
        let endpoint = format!("{api_base}/moderation/bans");

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .post(&endpoint)
                .bearer_auth(tok)
                .header("Content-Type", "application/json")
                .header("Accept", "application/json")
                .body(raw.clone())
        })
        .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK
            && status != reqwest::StatusCode::CREATED
            && status != reqwest::StatusCode::NO_CONTENT
        {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::Other(format!(
                "kick ban/timeout HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }
        Ok(())
    }

    /// Removes an active ban or timeout for `target_user_id` via `DELETE /public/v1/moderation/bans`.
    pub async fn unban_user(&self, target_user_id: &str) -> Result<(), KickError> {
        let uid_str = target_user_id.trim();
        if uid_str.is_empty() {
            return Err(KickError::Other("empty target Kick user ID".to_string()));
        }
        let uid: i64 =
            uid_str.parse().ok().filter(|&v| v > 0).ok_or_else(|| {
                KickError::Other(format!("invalid numeric Kick user ID {uid_str:?}"))
            })?;

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let broadcaster_id = self.resolve_broadcaster_user_id(&oauth).await?;
        if broadcaster_id <= 0 {
            return Err(KickError::Other(
                "resolve Kick broadcaster_user_id: missing id".to_string(),
            ));
        }

        let payload = KickBanRequest {
            broadcaster_user_id: broadcaster_id,
            user_id: uid,
            duration: 0,
            reason: String::new(),
        };
        let raw = serde_json::to_vec(&payload)?;
        let endpoint = format!("{api_base}/moderation/bans");

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .delete(&endpoint)
                .bearer_auth(tok)
                .header("Content-Type", "application/json")
                .header("Accept", "application/json")
                .body(raw.clone())
        })
        .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK && status != reqwest::StatusCode::NO_CONTENT {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::Other(format!(
                "kick unban HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }
        Ok(())
    }

    pub(crate) async fn check_live_public_v1(&self, slug: &str) -> Result<bool, KickError> {
        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let (clean_slug, _) = normalize_channel_info(slug);
        let endpoint = format!("{api_base}/channels");

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            let req = http_client
                .get(&endpoint)
                .bearer_auth(tok)
                .header("Accept", "application/json");
            if !clean_slug.is_empty() {
                req.query(&[("slug", clean_slug.as_str())])
            } else {
                req
            }
        })
        .await?;

        let status = resp.status();
        if status == reqwest::StatusCode::UNAUTHORIZED {
            return Err(KickError::Other(
                "kick /public/v1/channels HTTP 401 unauthorized".to_string(),
            ));
        }
        if !status.is_success() {
            return Err(KickError::Other(format!(
                "kick /public/v1/channels HTTP {}",
                status.as_u16()
            )));
        }

        #[derive(Deserialize)]
        struct StreamObj {
            #[serde(default)]
            is_live: bool,
        }
        #[derive(Deserialize)]
        struct ChannelItem {
            stream: Option<StreamObj>,
        }
        #[derive(Deserialize)]
        struct ChannelsResp {
            #[serde(default)]
            data: Vec<ChannelItem>,
        }

        let parsed: ChannelsResp = resp.json().await?;
        Ok(parsed
            .data
            .first()
            .and_then(|c| c.stream.as_ref())
            .is_some_and(|s| s.is_live))
    }
}
