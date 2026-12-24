//! Kick Public API v1 channel actions (rewards, chat send, channel lookup/update, ad breaks).
//!
//! Ported from Go `pkg/platform/kick/actions.go`.

use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};

use crate::connector::{encode_path_segment, Connector};
use crate::error::KickError;
use crate::moderation::do_kick_request_with_retry;
use crate::parser::{as_i32, as_string};

/// Kick channel reward returned by Kick Public API v1.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CustomReward {
    pub id: String,
    pub title: String,
    pub cost: i32,
    pub prompt: String,
    pub is_enabled: bool,
    pub is_paused: bool,
    pub is_user_input_required: bool,
}

/// Public channel metadata returned by Kick `GET /public/v1/channels`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ChannelLookupInfo {
    pub broadcaster_user_id: i64,
    pub slug: String,
    pub username: String,
    pub stream_title: String,
    pub category: String,
}

#[derive(Serialize)]
struct KickSendChatRequest {
    broadcaster_user_id: i64,
    content: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    reply_to_message_id: String,
    #[serde(rename = "type")]
    msg_type: &'static str,
}

impl Connector {
    /// Fetches Kick channel rewards via `GET /public/v1/channels/rewards`.
    /// Returns an empty vector without error on HTTP 204/404.
    pub async fn list_custom_rewards(&self) -> Result<Vec<CustomReward>, KickError> {
        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let endpoint = format!("{api_base}/channels/rewards");

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .get(&endpoint)
                .bearer_auth(tok)
                .header("Accept", "application/json")
        })
        .await?;

        let status = resp.status();
        if status == reqwest::StatusCode::NO_CONTENT || status == reqwest::StatusCode::NOT_FOUND {
            return Ok(Vec::new());
        }
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::Other(format!(
                "kick list custom rewards HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }

        let raw_resp: Value = resp.json().await?;
        let Some(items) = raw_resp.get("data").and_then(Value::as_array) else {
            return Ok(Vec::new());
        };

        let mut rewards = Vec::with_capacity(items.len());
        for item in items {
            let Some(m) = item.as_object() else { continue };
            let mut title = as_string(m.get("title")).trim().to_string();
            if title.is_empty() {
                title = as_string(m.get("name")).trim().to_string();
            }
            if title.is_empty() {
                continue;
            }
            let mut prompt = as_string(m.get("prompt")).trim().to_string();
            if prompt.is_empty() {
                prompt = as_string(m.get("description")).trim().to_string();
            }
            let is_enabled = m
                .get("is_enabled")
                .and_then(Value::as_bool)
                .or_else(|| m.get("enabled").and_then(Value::as_bool))
                .unwrap_or(true);
            let is_paused = m.get("is_paused").and_then(Value::as_bool).unwrap_or(false);
            let is_user_input_required = m
                .get("is_user_input_required")
                .and_then(Value::as_bool)
                .unwrap_or(false);
            let cost = as_i32(m.get("cost"));

            rewards.push(CustomReward {
                id: as_string(m.get("id")).trim().to_string(),
                title,
                cost,
                prompt,
                is_enabled,
                is_paused,
                is_user_input_required,
            });
        }
        Ok(rewards)
    }

    /// Posts a chat message (with optional reply parent ID) via `POST /public/v1/chat`.
    pub async fn send_chat_message(
        &self,
        text: &str,
        reply_to_message_id: &str,
    ) -> Result<(), KickError> {
        let msg = text.trim();
        if msg.is_empty() {
            return Err(KickError::Other("empty Kick chat message".to_string()));
        }

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let broadcaster_id = self.resolve_broadcaster_user_id(&oauth).await?;

        let payload = KickSendChatRequest {
            broadcaster_user_id: broadcaster_id,
            content: msg.to_string(),
            reply_to_message_id: reply_to_message_id.trim().to_string(),
            msg_type: "user",
        };
        let raw = serde_json::to_vec(&payload)?;
        let endpoint = format!("{api_base}/chat");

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
                "kick send chat HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }
        Ok(())
    }

    /// Queries Kick channel metadata for `slug` via `GET /public/v1/channels?slug=...`.
    pub async fn lookup_channel(&self, slug: &str) -> Result<Option<ChannelLookupInfo>, KickError> {
        let clean = slug.trim().trim_start_matches('@').trim().to_lowercase();
        if clean.is_empty() {
            return Err(KickError::Other(
                "kick target channel slug is required".to_string(),
            ));
        }

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let endpoint = format!("{api_base}/channels");

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .get(&endpoint)
                .query(&[("slug", clean.as_str())])
                .bearer_auth(tok)
                .header("Accept", "application/json")
        })
        .await?;

        let status = resp.status();
        if status == reqwest::StatusCode::NOT_FOUND || status == reqwest::StatusCode::NO_CONTENT {
            return Ok(None);
        }
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::Other(format!(
                "kick lookup channel HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }

        #[derive(Deserialize)]
        struct CategoryObj {
            #[serde(default)]
            name: String,
        }
        #[derive(Deserialize)]
        struct StreamObj {
            #[serde(default)]
            title: String,
        }
        #[derive(Deserialize)]
        struct ChannelItem {
            #[serde(default)]
            broadcaster_user_id: i64,
            #[serde(default)]
            slug: String,
            #[serde(default)]
            stream_title: String,
            category: Option<CategoryObj>,
            stream: Option<StreamObj>,
        }
        #[derive(Deserialize)]
        struct LookupResp {
            #[serde(default)]
            data: Vec<ChannelItem>,
        }

        let parsed: LookupResp = resp.json().await?;
        let Some(item) = parsed.data.into_iter().next() else {
            return Ok(None);
        };

        let resolved_slug = if item.slug.trim().is_empty() {
            clean
        } else {
            item.slug.trim().to_string()
        };
        let mut title = item.stream_title.trim().to_string();
        if title.is_empty() {
            if let Some(s) = item.stream {
                title = s.title.trim().to_string();
            }
        }
        let category = item
            .category
            .map(|c| c.name.trim().to_string())
            .unwrap_or_default();

        Ok(Some(ChannelLookupInfo {
            broadcaster_user_id: item.broadcaster_user_id,
            slug: resolved_slug.clone(),
            username: resolved_slug,
            stream_title: title,
            category,
        }))
    }

    /// Resolves a Kick category name (or numeric ID) via `GET /public/v1/categories`.
    pub async fn resolve_category_id(&self, category_or_id: &str) -> Result<i32, KickError> {
        let clean = category_or_id.trim();
        if clean.is_empty() {
            return Ok(0);
        }
        if let Ok(id) = clean.parse::<i32>() {
            if id > 0 {
                return Ok(id);
            }
        }

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let endpoint = format!("{api_base}/categories");

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .get(&endpoint)
                .query(&[("q", clean)])
                .bearer_auth(tok)
                .header("Accept", "application/json")
        })
        .await?;

        let status = resp.status();
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::Other(format!(
                "kick resolve category HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }

        #[derive(Deserialize)]
        struct CatItem {
            #[serde(default)]
            id: i32,
            #[serde(default)]
            name: String,
        }
        #[derive(Deserialize)]
        struct CatResp {
            #[serde(default)]
            data: Vec<CatItem>,
        }

        let parsed: CatResp = resp.json().await?;
        for cat in &parsed.data {
            if cat.name.trim().eq_ignore_ascii_case(clean) && cat.id > 0 {
                return Ok(cat.id);
            }
        }
        for cat in &parsed.data {
            if cat.id > 0 {
                return Ok(cat.id);
            }
        }
        Err(KickError::Other(format!(
            "kick category {clean:?} not found"
        )))
    }

    /// Updates Kick livestream title, category, and/or custom tags via `PATCH /public/v1/channels`.
    pub async fn update_channel_info(
        &self,
        title: &str,
        category_or_id: &str,
        tags: &[String],
    ) -> Result<(), KickError> {
        let clean_title = title.trim();
        let clean_cat = category_or_id.trim();
        let clean_tags: Vec<String> = tags
            .iter()
            .map(|t| t.trim())
            .filter(|t| !t.is_empty())
            .map(str::to_string)
            .collect();

        if clean_title.is_empty() && clean_cat.is_empty() && clean_tags.is_empty() {
            return Err(KickError::Other(
                "update Kick channel info requires a title, category, or at least one tag"
                    .to_string(),
            ));
        }

        let mut payload = Map::new();
        if !clean_title.is_empty() {
            payload.insert(
                "stream_title".to_string(),
                Value::String(clean_title.to_string()),
            );
        }
        if !clean_cat.is_empty() {
            let cat_id = self.resolve_category_id(clean_cat).await?;
            if cat_id > 0 {
                payload.insert("category_id".to_string(), json!(cat_id));
            }
        }
        if !clean_tags.is_empty() {
            payload.insert("custom_tags".to_string(), json!(clean_tags));
        }

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let raw = serde_json::to_vec(&payload)?;
        let endpoint = format!("{api_base}/channels");

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .patch(&endpoint)
                .bearer_auth(tok)
                .header("Content-Type", "application/json")
                .header("Accept", "application/json")
                .body(raw.clone())
        })
        .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::NO_CONTENT && status != reqwest::StatusCode::OK {
            let body = resp.text().await.unwrap_or_default();
            return Err(KickError::Other(format!(
                "kick update channel info HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }
        Ok(())
    }

    /// Enables, disables, pauses, or unpauses a Kick channel reward via `PATCH /public/v1/channels/rewards/{id}`.
    pub async fn update_custom_reward_state(
        &self,
        reward_id_or_title: &str,
        mode: &str,
    ) -> Result<String, KickError> {
        let clean = reward_id_or_title.trim();
        if clean.is_empty() {
            return Err(KickError::Other(
                "kick reward ID or title is required".to_string(),
            ));
        }
        let patch_body = match mode.trim().to_ascii_lowercase().as_str() {
            "enable" => json!({ "is_enabled": true }),
            "disable" => json!({ "is_enabled": false }),
            "pause" => json!({ "is_paused": true }),
            "unpause" => json!({ "is_paused": false }),
            _ => {
                return Err(KickError::Other(format!(
                    "unsupported reward toggle mode {mode:?}"
                )))
            }
        };

        let mut reward_id = clean.to_string();
        let mut resolved_title = clean.to_string();
        if let Ok(rewards) = self.list_custom_rewards().await {
            let mut matched = false;
            for r in rewards {
                if r.id.trim().eq_ignore_ascii_case(clean)
                    || r.title.trim().eq_ignore_ascii_case(clean)
                {
                    reward_id = r.id.trim().to_string();
                    if !r.title.trim().is_empty() {
                        resolved_title = r.title.trim().to_string();
                    }
                    matched = true;
                    break;
                }
            }
            if !matched && clean.contains(' ') {
                return Err(KickError::Other(format!(
                    "kick custom reward {clean:?} not found"
                )));
            }
        }

        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let raw = serde_json::to_vec(&patch_body)?;
        let endpoint = format!(
            "{api_base}/channels/rewards/{}",
            encode_path_segment(&reward_id)
        );

        let resp = do_kick_request_with_retry(&http_client, &oauth, &token, |tok| {
            http_client
                .patch(&endpoint)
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
                "kick update custom reward HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }
        Ok(resolved_title)
    }

    /// Triggers a commercial ad break on the broadcaster's Kick channel via `POST /public/v1/ads/ad-break`.
    pub async fn start_ad_break(&self, duration_sec: i32) -> Result<(), KickError> {
        let dur = if duration_sec <= 0 { 60 } else { duration_sec };
        let (http_client, api_base, token, oauth) = self.resolve_mod_context().await?;
        let broadcaster_id = self.resolve_broadcaster_user_id(&oauth).await?;

        let raw = serde_json::to_vec(&json!({
            "broadcaster_user_id": broadcaster_id,
            "duration": dur,
        }))?;
        let endpoint = format!("{api_base}/ads/ad-break");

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
                "kick ad break HTTP {}: {}",
                status.as_u16(),
                body.trim()
            )));
        }
        Ok(())
    }
}
