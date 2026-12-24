//! Outbound YouTube Live actions: sending chat messages, updating broadcast metadata,
//! and inserting ad-break cuepoints via YouTube Data API v3.
//!
//! Ported from Go `pkg/platform/youtube/actions.go`.

use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use url::Url;

use crate::connector::Connector;
use crate::error::YouTubeError;
use crate::moderation::do_youtube_request_with_retry;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct YouTubeLiveChatMessageInsertRequest {
    pub snippet: YouTubeLiveChatMessageInsertSnippet,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct YouTubeLiveChatMessageInsertSnippet {
    #[serde(rename = "liveChatId")]
    pub live_chat_id: String,
    #[serde(rename = "type")]
    pub msg_type: String,
    #[serde(rename = "textMessageDetails")]
    pub text_message_details: YouTubeTextMessageDetailsBody,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct YouTubeTextMessageDetailsBody {
    #[serde(rename = "messageText")]
    pub message_text: String,
}

impl Connector {
    /// Posts a chat message to the currently active YouTube live chat broadcast(s)
    /// via YouTube Data API v3 `POST /liveChat/messages?part=snippet`.
    pub async fn send_chat_message(&self, text: &str) -> Result<(), YouTubeError> {
        let msg = text.trim();
        if msg.is_empty() {
            return Err(YouTubeError::InvalidInput(
                "empty YouTube chat message".into(),
            ));
        }

        let (http_client, api_base, mut token) = self.resolve_mod_context().await?;
        let live_chat_ids = self
            .resolve_all_active_live_chat_ids(&http_client, &api_base, &token)
            .await?;

        let oauth = self.oauth_manager();
        let endpoint = format!("{api_base}/liveChat/messages?part=snippet");
        let mut first_err: Option<YouTubeError> = None;
        let mut succeeded = 0usize;

        for live_chat_id in live_chat_ids {
            let payload = YouTubeLiveChatMessageInsertRequest {
                snippet: YouTubeLiveChatMessageInsertSnippet {
                    live_chat_id,
                    msg_type: "textMessageEvent".to_string(),
                    text_message_details: YouTubeTextMessageDetailsBody {
                        message_text: msg.to_string(),
                    },
                },
            };

            let (resp, updated_tok) =
                match do_youtube_request_with_retry(oauth.as_ref(), &token, |tok| {
                    http_client.post(&endpoint).bearer_auth(tok).json(&payload)
                })
                .await
                {
                    Ok(res) => res,
                    Err(e) => {
                        if first_err.is_none() {
                            first_err = Some(e);
                        }
                        continue;
                    }
                };
            token = updated_tok;

            let status = resp.status();
            if status == reqwest::StatusCode::OK || status == reqwest::StatusCode::CREATED {
                succeeded += 1;
                continue;
            }
            let body = resp.text().await.unwrap_or_default();
            if first_err.is_none() {
                first_err = Some(YouTubeError::ApiHttp {
                    status: status.as_u16(),
                    message: format!(
                        "youtube send chat HTTP {}: {}",
                        status.as_u16(),
                        body.trim()
                    ),
                });
            }
        }

        if succeeded > 0 {
            return Ok(());
        }
        if let Some(err) = first_err {
            return Err(err);
        }
        Err(YouTubeError::NotFound(
            "no active YouTube liveChatId available".into(),
        ))
    }

    /// Updates the title and/or description of the currently active YouTube broadcast(s)
    /// via YouTube Data API v3 `GET + PUT /liveBroadcasts?part=snippet`.
    pub async fn update_broadcast_metadata(
        &self,
        title: &str,
        description: &str,
    ) -> Result<(), YouTubeError> {
        let clean_title = title.trim();
        let clean_desc = description.trim();
        if clean_title.is_empty() && clean_desc.is_empty() {
            return Err(YouTubeError::InvalidInput(
                "broadcast title or description is required".into(),
            ));
        }

        let (http_client, api_base, token) = self.resolve_mod_context().await?;
        let (broadcast_ids, mut token) = self
            .resolve_active_broadcast_ids(&http_client, &api_base, &token)
            .await?;

        let oauth = self.oauth_manager();
        let put_url = format!("{api_base}/liveBroadcasts?part=snippet");
        let mut first_err: Option<YouTubeError> = None;
        let mut succeeded = 0usize;

        for b_id in broadcast_ids {
            let mut get_url = match Url::parse(&format!("{api_base}/liveBroadcasts")) {
                Ok(u) => u,
                Err(e) => {
                    if first_err.is_none() {
                        first_err = Some(e.into());
                    }
                    continue;
                }
            };
            get_url
                .query_pairs_mut()
                .append_pair("part", "snippet")
                .append_pair("id", &b_id);

            let (get_resp, updated_tok) =
                match do_youtube_request_with_retry(oauth.as_ref(), &token, |tok| {
                    http_client.get(get_url.clone()).bearer_auth(tok)
                })
                .await
                {
                    Ok(res) => res,
                    Err(e) => {
                        if first_err.is_none() {
                            first_err = Some(e);
                        }
                        continue;
                    }
                };
            token = updated_tok;

            let get_status = get_resp.status();
            if get_status != reqwest::StatusCode::OK {
                let body = get_resp.text().await.unwrap_or_default();
                if first_err.is_none() {
                    first_err = Some(YouTubeError::ApiHttp {
                        status: get_status.as_u16(),
                        message: format!(
                            "youtube liveBroadcasts.list HTTP {}: {}",
                            get_status.as_u16(),
                            body.trim()
                        ),
                    });
                }
                continue;
            }

            let list_parsed: Value = match get_resp.json().await {
                Ok(v) => v,
                Err(e) => {
                    if first_err.is_none() {
                        first_err = Some(e.into());
                    }
                    continue;
                }
            };

            let Some(mut snippet) = list_parsed
                .get("items")
                .and_then(Value::as_array)
                .and_then(|arr| arr.first())
                .and_then(|item| item.get("snippet"))
                .and_then(Value::as_object)
                .cloned()
            else {
                if first_err.is_none() {
                    first_err = Some(YouTubeError::NotFound(format!(
                        "youtube broadcast {b_id:?} snippet not found"
                    )));
                }
                continue;
            };

            if !clean_title.is_empty() {
                snippet.insert("title".into(), Value::String(clean_title.to_string()));
            }
            if !clean_desc.is_empty() {
                snippet.insert("description".into(), Value::String(clean_desc.to_string()));
            }

            let put_body = json!({
                "id": b_id,
                "snippet": snippet,
            });

            let (put_resp, updated_tok2) =
                match do_youtube_request_with_retry(oauth.as_ref(), &token, |tok| {
                    http_client.put(&put_url).bearer_auth(tok).json(&put_body)
                })
                .await
                {
                    Ok(res) => res,
                    Err(e) => {
                        if first_err.is_none() {
                            first_err = Some(e);
                        }
                        continue;
                    }
                };
            token = updated_tok2;

            let put_status = put_resp.status();
            if put_status == reqwest::StatusCode::OK
                || put_status == reqwest::StatusCode::NO_CONTENT
            {
                succeeded += 1;
                continue;
            }
            let body = put_resp.text().await.unwrap_or_default();
            if first_err.is_none() {
                first_err = Some(YouTubeError::ApiHttp {
                    status: put_status.as_u16(),
                    message: format!(
                        "youtube liveBroadcasts.update HTTP {}: {}",
                        put_status.as_u16(),
                        body.trim()
                    ),
                });
            }
        }

        if succeeded > 0 {
            return Ok(());
        }
        if let Some(err) = first_err {
            return Err(err);
        }
        Err(YouTubeError::Other(
            "failed to update YouTube broadcast metadata".into(),
        ))
    }

    /// Inserts an immediate ad-break cuepoint on active YouTube broadcast(s)
    /// via YouTube Data API v3 `POST /liveBroadcasts/cuepoint`.
    pub async fn insert_cuepoint(&self, duration_sec: i32) -> Result<(), YouTubeError> {
        let dur = if duration_sec <= 0 { 30 } else { duration_sec };
        let (http_client, api_base, token) = self.resolve_mod_context().await?;
        let (broadcast_ids, mut token) = self
            .resolve_active_broadcast_ids(&http_client, &api_base, &token)
            .await?;

        let payload = json!({
            "cueType": "cueTypeAd",
            "durationSecs": dur,
            "insertionOffsetTimeMs": 0,
        });

        let oauth = self.oauth_manager();
        let mut first_err: Option<YouTubeError> = None;
        let mut succeeded = 0usize;

        for b_id in broadcast_ids {
            let mut url = match Url::parse(&format!("{api_base}/liveBroadcasts/cuepoint")) {
                Ok(u) => u,
                Err(e) => {
                    if first_err.is_none() {
                        first_err = Some(e.into());
                    }
                    continue;
                }
            };
            url.query_pairs_mut().append_pair("id", &b_id);

            let (resp, updated_tok) =
                match do_youtube_request_with_retry(oauth.as_ref(), &token, |tok| {
                    http_client
                        .post(url.clone())
                        .bearer_auth(tok)
                        .json(&payload)
                })
                .await
                {
                    Ok(res) => res,
                    Err(e) => {
                        if first_err.is_none() {
                            first_err = Some(e);
                        }
                        continue;
                    }
                };
            token = updated_tok;

            let status = resp.status();
            if status == reqwest::StatusCode::OK
                || status == reqwest::StatusCode::NO_CONTENT
                || status == reqwest::StatusCode::CREATED
            {
                succeeded += 1;
                continue;
            }
            let body = resp.text().await.unwrap_or_default();
            if first_err.is_none() {
                first_err = Some(YouTubeError::ApiHttp {
                    status: status.as_u16(),
                    message: format!("youtube cuepoint HTTP {}: {}", status.as_u16(), body.trim()),
                });
            }
        }

        if succeeded > 0 {
            return Ok(());
        }
        if let Some(err) = first_err {
            return Err(err);
        }
        Err(YouTubeError::Other(
            "failed to insert YouTube ad break cuepoint".into(),
        ))
    }
}
