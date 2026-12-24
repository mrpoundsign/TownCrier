//! YouTube Data API v3 moderation, broadcast discovery, Data API live chat polling,
//! and Protobuf liveChatMessage ID normalization.
//!
//! Ported from Go `pkg/platform/youtube/moderation.go`.

use std::collections::HashSet;

use serde::{Deserialize, Serialize};
use url::Url;

use crate::connector::Connector;
use crate::error::YouTubeError;
use crate::oauth::OAuthManager;
use crate::parser::{parse_data_api_live_chat_response, ParsedChatBatch, StreamInfo};

/// Default base URL for YouTube Data API v3 requests.
pub const DEFAULT_YOUTUBE_API_BASE_URL: &str = "https://www.googleapis.com/youtube/v3";

const B64_URL_ALPHABET: &[u8; 64] =
    b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

/// Encodes `input` using RFC 4648 base64url without padding (`RawURLEncoding`).
pub(crate) fn base64_url_encode_no_pad(input: &[u8]) -> String {
    let mut out = String::with_capacity(input.len().div_ceil(3) * 4);
    let mut i = 0usize;
    while i < input.len() {
        let b0 = input[i] as u32;
        let b1 = if i + 1 < input.len() {
            input[i + 1] as u32
        } else {
            0
        };
        let b2 = if i + 2 < input.len() {
            input[i + 2] as u32
        } else {
            0
        };
        let n = (b0 << 16) | (b1 << 8) | b2;
        out.push(B64_URL_ALPHABET[((n >> 18) & 0x3f) as usize] as char);
        out.push(B64_URL_ALPHABET[((n >> 12) & 0x3f) as usize] as char);
        if i + 1 < input.len() {
            out.push(B64_URL_ALPHABET[((n >> 6) & 0x3f) as usize] as char);
        }
        if i + 2 < input.len() {
            out.push(B64_URL_ALPHABET[(n & 0x3f) as usize] as char);
        }
        i += 3;
    }
    out
}

fn decode_b64_char(c: u8, url_safe: bool) -> Option<u8> {
    match c {
        b'A'..=b'Z' => Some(c - b'A'),
        b'a'..=b'z' => Some(c - b'a' + 26),
        b'0'..=b'9' => Some(c - b'0' + 52),
        b'-' if url_safe => Some(62),
        b'_' if url_safe => Some(63),
        b'+' if !url_safe => Some(62),
        b'/' if !url_safe => Some(63),
        _ => None,
    }
}

fn decode_base64_variant(s: &str, url_safe: bool) -> Option<Vec<u8>> {
    let trimmed = s.trim_end_matches('=');
    let bytes = trimmed.as_bytes();
    if bytes.is_empty() || bytes.len() % 4 == 1 {
        return None;
    }
    let mut out = Vec::with_capacity((bytes.len() * 3) / 4);
    let mut i = 0usize;
    while i < bytes.len() {
        let v0 = decode_b64_char(bytes[i], url_safe)?;
        let v1 = decode_b64_char(bytes[i + 1], url_safe)?;
        out.push((v0 << 2) | (v1 >> 4));
        if i + 2 < bytes.len() {
            let v2 = decode_b64_char(bytes[i + 2], url_safe)?;
            out.push((v1 << 4) | (v2 >> 2));
            if i + 3 < bytes.len() {
                let v3 = decode_b64_char(bytes[i + 3], url_safe)?;
                out.push((v2 << 6) | v3);
            }
        }
        i += 4;
    }
    if out.is_empty() {
        None
    } else {
        Some(out)
    }
}

fn decode_youtube_base64(s: &str) -> Option<Vec<u8>> {
    let s = s.trim();
    if s.is_empty() {
        return None;
    }
    decode_base64_variant(s, true).or_else(|| decode_base64_variant(s, false))
}

fn encode_uvarint(mut x: u64, buf: &mut Vec<u8>) {
    while x >= 0x80 {
        buf.push(((x as u8) & 0x7f) | 0x80);
        x >>= 7;
    }
    buf.push(x as u8);
}

/// Reports whether `msg_id` is an InnerTube-sourced `liveChatMessage` ID that omits
/// Protobuf Field 1 (`live_chat_id`) and only carries Field 2 (`item_key`, tag `0x12`)
/// or a raw inner `item_key` (tag `0x0a` without `LCC.` prefix).
pub(crate) fn is_inner_tube_short_message_id(msg_id: &str) -> bool {
    let trimmed = msg_id.trim();
    let has_lcc = trimmed.starts_with("LCC.");
    let b64_part = trimmed.strip_prefix("LCC.").unwrap_or(trimmed);
    let Some(raw) = decode_youtube_base64(b64_part) else {
        return false;
    };
    if raw.len() < 4 {
        return false;
    }
    if raw[0] == 0x12 && raw[2] == 0x0a {
        return true;
    }
    if !has_lcc && raw[0] == 0x0a && raw[2] == 0x0a && (raw[1] as usize) + 2 == raw.len() {
        return true;
    }
    false
}

/// Upgrades an InnerTube `liveChatMessage` ID (e.g. `"LCC.EhwKGk..."` or `"ChwKGk..."`)
/// into a full YouTube Data API v3 `liveChatMessage` ID (`"LCC.Cjg...EhwKGk..."`) by prepending
/// Protobuf Field 1 (the decoded `live_chat_id` bytes) ahead of Field 2 (the chat item key).
///
/// If `msg_id` is already a full Data API ID or cannot be decoded as an InnerTube protobuf ID,
/// `msg_id` is returned unchanged.
pub fn normalize_data_api_message_id(msg_id: &str, live_chat_id: &str) -> String {
    let trimmed_msg = msg_id.trim();
    let trimmed_chat = live_chat_id.trim();
    if trimmed_msg.is_empty() || trimmed_chat.is_empty() {
        return trimmed_msg.to_string();
    }

    let has_lcc = trimmed_msg.starts_with("LCC.");
    let b64_part = trimmed_msg.strip_prefix("LCC.").unwrap_or(trimmed_msg);
    let Some(mut msg_bytes) = decode_youtube_base64(b64_part) else {
        return trimmed_msg.to_string();
    };
    if msg_bytes.len() < 4 {
        return trimmed_msg.to_string();
    }

    // If raw ChwKGk... (no LCC. prefix, outer tag 0x0a), convert outer tag to Field 2 (0x12).
    if !has_lcc
        && msg_bytes[0] == 0x0a
        && msg_bytes[2] == 0x0a
        && (msg_bytes[1] as usize) + 2 == msg_bytes.len()
    {
        msg_bytes[0] = 0x12;
    }

    // Only prepend Field 1 (live_chat_id) if msg_bytes starts at Field 2 (0x12).
    if msg_bytes[0] != 0x12 {
        return trimmed_msg.to_string();
    }

    let Some(chat_bytes) = decode_youtube_base64(trimmed_chat) else {
        return trimmed_msg.to_string();
    };

    let mut full = Vec::with_capacity(1 + 10 + chat_bytes.len() + msg_bytes.len());
    full.push(0x0a); // Field 1 (live_chat_id), wire type 2 (length-delimited)
    encode_uvarint(chat_bytes.len() as u64, &mut full);
    full.extend_from_slice(&chat_bytes);
    full.extend_from_slice(&msg_bytes);

    format!("LCC.{}", base64_url_encode_no_pad(&full))
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct YouTubeLiveChatBanRequest {
    pub snippet: YouTubeLiveChatBanSnippet,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct YouTubeLiveChatBanSnippet {
    #[serde(rename = "liveChatId")]
    pub live_chat_id: String,
    #[serde(rename = "type")]
    pub ban_type: String,
    #[serde(
        rename = "banDurationSeconds",
        default,
        skip_serializing_if = "is_zero_i32"
    )]
    pub ban_duration_seconds: i32,
    #[serde(rename = "bannedUserDetails")]
    pub banned_user_details: YouTubeBannedUserDetail,
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct YouTubeBannedUserDetail {
    #[serde(rename = "channelId")]
    pub channel_id: String,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub(crate) struct LiveBroadcastItem {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub snippet: Option<LiveBroadcastSnippet>,
    #[serde(default)]
    pub status: Option<LiveBroadcastStatus>,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub(crate) struct LiveBroadcastSnippet {
    #[serde(default)]
    pub title: String,
    #[serde(rename = "liveChatId", default)]
    pub live_chat_id: String,
    #[serde(rename = "actualEndTime", default)]
    pub actual_end_time: String,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub(crate) struct LiveBroadcastStatus {
    #[serde(rename = "lifeCycleStatus", default)]
    pub life_cycle_status: String,
}

pub(crate) async fn do_youtube_request_with_retry<F>(
    oauth: Option<&OAuthManager>,
    token: &str,
    build_req: F,
) -> Result<(reqwest::Response, String), YouTubeError>
where
    F: Fn(&str) -> reqwest::RequestBuilder,
{
    let resp = build_req(token).send().await?;
    if resp.status() == reqwest::StatusCode::UNAUTHORIZED {
        if let Some(oauth_mgr) = oauth {
            if let Ok(new_tok) = oauth_mgr.handle_unauthorized_token(token).await {
                if !new_tok.is_empty() {
                    let retry_resp = build_req(&new_tok).send().await?;
                    return Ok((retry_resp, new_tok));
                }
            }
        }
    }
    Ok((resp, token.to_string()))
}

pub(crate) fn extract_video_id_from_target_url(target: &str) -> String {
    let s = target.trim();
    if s.is_empty() {
        return String::new();
    }
    if let Ok(u) = Url::parse(s) {
        if let Some((_, v)) = u.query_pairs().find(|(k, _)| k == "v") {
            let trimmed = v.trim();
            if !trimmed.is_empty() {
                return trimmed.to_string();
            }
        }
        if let Some(after) = u.path().strip_prefix("/live/") {
            if let Some(first) = after.split('/').next() {
                if !first.is_empty() {
                    return first.to_string();
                }
            }
        }
    }
    String::new()
}

pub(crate) async fn fetch_live_chat_id_by_video(
    http_client: &reqwest::Client,
    api_base: &str,
    token: &str,
    video_id: &str,
) -> Result<String, YouTubeError> {
    let mut url = Url::parse(&format!("{api_base}/videos"))?;
    url.query_pairs_mut()
        .append_pair("part", "liveStreamingDetails")
        .append_pair("id", video_id);

    let resp = http_client.get(url).bearer_auth(token).send().await?;

    let status = resp.status();
    if !status.is_success() {
        return Err(YouTubeError::ApiHttp {
            status: status.as_u16(),
            message: format!("youtube videos.list HTTP {}", status.as_u16()),
        });
    }

    #[derive(Deserialize)]
    struct VideosResp {
        #[serde(default)]
        items: Vec<VideoItem>,
    }
    #[derive(Deserialize)]
    struct VideoItem {
        #[serde(rename = "liveStreamingDetails")]
        live_streaming_details: Option<LiveStreamingDetails>,
    }
    #[derive(Deserialize)]
    struct LiveStreamingDetails {
        #[serde(rename = "activeLiveChatId", default)]
        active_live_chat_id: String,
    }

    let parsed: VideosResp = resp.json().await?;
    let chat_id = parsed
        .items
        .into_iter()
        .next()
        .and_then(|it| it.live_streaming_details)
        .map(|d| d.active_live_chat_id.trim().to_string())
        .unwrap_or_default();

    if chat_id.is_empty() {
        return Err(YouTubeError::NotFound(
            "no activeLiveChatId found on video".into(),
        ));
    }
    Ok(chat_id)
}

async fn query_live_broadcasts(
    http_client: &reqwest::Client,
    api_base: &str,
    token: &str,
    path_and_query: &str,
) -> Result<Vec<LiveBroadcastItem>, YouTubeError> {
    let endpoint = format!("{api_base}{path_and_query}");
    let resp = http_client.get(&endpoint).bearer_auth(token).send().await?;
    let status = resp.status();
    if !status.is_success() {
        let body = resp.text().await.unwrap_or_default();
        return Err(YouTubeError::ApiHttp {
            status: status.as_u16(),
            message: format!(
                "youtube liveBroadcasts.list HTTP {}: {}",
                status.as_u16(),
                body.trim()
            ),
        });
    }

    #[derive(Deserialize)]
    struct BroadcastsResp {
        #[serde(default)]
        items: Vec<LiveBroadcastItem>,
    }
    let parsed: BroadcastsResp = resp.json().await?;
    Ok(parsed.items)
}

pub(crate) async fn fetch_active_broadcasts(
    http_client: &reqwest::Client,
    api_base: &str,
    token: &str,
) -> Result<Vec<StreamInfo>, YouTubeError> {
    let items = query_live_broadcasts(
        http_client,
        api_base,
        token,
        "/liveBroadcasts?part=id,snippet,status&mine=true&broadcastType=all&maxResults=25",
    )
    .await?;
    let streams = select_active_broadcasts(&items);
    if !streams.is_empty() {
        return Ok(streams);
    }

    // Fallback for accounts/tests that only respond to broadcastStatus=active
    if let Ok(active_items) = query_live_broadcasts(
        http_client,
        api_base,
        token,
        "/liveBroadcasts?part=id,snippet,status&broadcastStatus=active&broadcastType=all",
    )
    .await
    {
        let streams = select_active_broadcasts(&active_items);
        if !streams.is_empty() {
            return Ok(streams);
        }
    }

    Err(YouTubeError::NotFound(
        "no active YouTube liveChatId found for stream".into(),
    ))
}

pub(crate) fn select_active_broadcasts(items: &[LiveBroadcastItem]) -> Vec<StreamInfo> {
    let collect = |predicate: &dyn Fn(&LiveBroadcastItem) -> bool| -> Vec<StreamInfo> {
        let mut out = Vec::new();
        let mut seen_vid = HashSet::new();
        let mut seen_chat = HashSet::new();
        for it in items {
            let Some(snippet) = &it.snippet else {
                continue;
            };
            let vid = it.id.trim();
            let chat_id = snippet.live_chat_id.trim();
            if vid.is_empty() || chat_id.is_empty() || !predicate(it) {
                continue;
            }
            if !seen_vid.insert(vid.to_string()) {
                continue;
            }
            // Avoid polling the same unified liveChatId twice (e.g. Dual-Format streams)
            if !seen_chat.insert(chat_id.to_string()) {
                continue;
            }
            out.push(StreamInfo {
                video_id: vid.to_string(),
                live_chat_id: chat_id.to_string(),
                title: snippet.title.trim().to_string(),
                orientation: crate::parser::StreamOrientation::Unknown,
            });
        }
        out
    };

    // Pass 1: explicitly "live" broadcasts
    let live = collect(&|it| {
        it.status
            .as_ref()
            .is_some_and(|s| s.life_cycle_status.trim().eq_ignore_ascii_case("live"))
    });
    if !live.is_empty() {
        return live;
    }

    // Pass 2: "testing", "liveStarting", or "testStarting" broadcasts
    let testing = collect(&|it| {
        it.status.as_ref().is_some_and(|s| {
            let lc = s.life_cycle_status.trim().to_ascii_lowercase();
            lc == "testing" || lc == "livestarting" || lc == "teststarting"
        })
    });
    if !testing.is_empty() {
        return testing;
    }

    // Pass 3: items with no actualEndTime and non-terminal/omitted status
    collect(&|it| {
        if it
            .snippet
            .as_ref()
            .is_some_and(|sn| !sn.actual_end_time.trim().is_empty())
        {
            return false;
        }
        if let Some(status) = &it.status {
            let lc = status.life_cycle_status.trim().to_ascii_lowercase();
            if lc == "complete" || lc == "revoked" || lc == "created" || lc == "ready" {
                return false;
            }
        }
        true
    })
}

impl Connector {
    /// Deletes a single chat message via YouTube Data API v3 `DELETE /liveChat/messages`.
    pub async fn delete_chat_message(&self, message_id: &str) -> Result<(), YouTubeError> {
        let msg_id = message_id.trim();
        if msg_id.is_empty() {
            return Err(YouTubeError::InvalidInput(
                "empty YouTube message ID".into(),
            ));
        }

        let (http_client, api_base, mut token) = self.resolve_mod_context().await?;

        let mut target_id = msg_id.to_string();
        let msg_video_id = self.lookup_message_video_id(msg_id);
        if is_inner_tube_short_message_id(msg_id) {
            if let Ok(live_chat_id) = self
                .resolve_live_chat_id_for_video(&http_client, &api_base, &token, &msg_video_id)
                .await
            {
                if !live_chat_id.is_empty() {
                    let full_id = normalize_data_api_message_id(msg_id, &live_chat_id);
                    if !full_id.is_empty() {
                        target_id = full_id;
                    }
                }
            }
        }

        let (mut status, mut body_str, updated_tok) = self
            .do_delete_chat_message(&http_client, &api_base, &token, &target_id)
            .await?;
        token = updated_tok;
        if status == 204 || status == 200 {
            return Ok(());
        }

        // If target_id was upgraded from an InnerTube short ID and returned 400/404,
        // invalidate any stale cached liveChatID, re-resolve once, or fall back to raw msg_id.
        if target_id != msg_id && (status == 404 || status == 400) {
            self.clear_cached_live_chat_id(&msg_video_id);
            if let Ok(live_chat_id) = self
                .resolve_live_chat_id_for_video(&http_client, &api_base, &token, &msg_video_id)
                .await
            {
                if !live_chat_id.is_empty() {
                    let retry_id = normalize_data_api_message_id(msg_id, &live_chat_id);
                    if !retry_id.is_empty() && retry_id != target_id {
                        if let Ok((r_status, r_body, _)) = self
                            .do_delete_chat_message(&http_client, &api_base, &token, &retry_id)
                            .await
                        {
                            if r_status == 204 || r_status == 200 {
                                return Ok(());
                            }
                            status = r_status;
                            body_str = r_body;
                        }
                    }
                }
            }
            if let Ok((f_status, _, _)) = self
                .do_delete_chat_message(&http_client, &api_base, &token, msg_id)
                .await
            {
                if f_status == 204 || f_status == 200 {
                    return Ok(());
                }
            }
        }

        Err(YouTubeError::ApiHttp {
            status,
            message: format!("youtube delete message HTTP {status}: {body_str}"),
        })
    }

    async fn do_delete_chat_message(
        &self,
        http_client: &reqwest::Client,
        api_base: &str,
        token: &str,
        id: &str,
    ) -> Result<(u16, String, String), YouTubeError> {
        let mut url = Url::parse(&format!("{api_base}/liveChat/messages"))?;
        url.query_pairs_mut().append_pair("id", id);

        let oauth = self.oauth_manager();
        let (resp, updated_tok) = do_youtube_request_with_retry(oauth.as_ref(), token, |tok| {
            http_client.delete(url.clone()).bearer_auth(tok)
        })
        .await?;

        let status = resp.status().as_u16();
        if status == 204 || status == 200 {
            return Ok((status, String::new(), updated_tok));
        }
        let body = resp.text().await.unwrap_or_default();
        Ok((status, body.trim().to_string(), updated_tok))
    }

    /// Bans (`duration_seconds <= 0`) or times out (`duration_seconds > 0`) a user in YouTube
    /// Live Chat via `POST /liveChat/bans?part=snippet`. Applies across all active live chats.
    pub async fn ban_or_timeout_user(
        &self,
        target_channel_id: &str,
        duration_seconds: i32,
    ) -> Result<(), YouTubeError> {
        let channel_id = target_channel_id.trim();
        if channel_id.is_empty() {
            return Err(YouTubeError::InvalidInput(
                "empty target YouTube channel ID".into(),
            ));
        }

        let (http_client, api_base, mut token) = self.resolve_mod_context().await?;
        let live_chat_ids = self
            .resolve_all_active_live_chat_ids(&http_client, &api_base, &token)
            .await?;

        let (ban_type, dur) = if duration_seconds > 0 {
            ("temporary", duration_seconds)
        } else {
            ("permanent", 0)
        };

        let oauth = self.oauth_manager();
        let endpoint = format!("{api_base}/liveChat/bans?part=snippet");
        let mut first_err: Option<YouTubeError> = None;
        let mut succeeded = 0usize;

        for live_chat_id in live_chat_ids {
            let payload = YouTubeLiveChatBanRequest {
                snippet: YouTubeLiveChatBanSnippet {
                    live_chat_id,
                    ban_type: ban_type.to_string(),
                    ban_duration_seconds: dur,
                    banned_user_details: YouTubeBannedUserDetail {
                        channel_id: channel_id.to_string(),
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
            if status == reqwest::StatusCode::NOT_FOUND {
                self.clear_cached_live_chat_id("");
            }
            let body = resp.text().await.unwrap_or_default();
            if first_err.is_none() {
                first_err = Some(YouTubeError::ApiHttp {
                    status: status.as_u16(),
                    message: format!(
                        "youtube ban/timeout HTTP {}: {}",
                        status.as_u16(),
                        body.trim()
                    ),
                });
            }
        }

        if succeeded == 0 {
            if let Some(err) = first_err {
                return Err(err);
            }
        }
        Ok(())
    }

    /// Queries the authenticated user's active YouTube broadcasts via
    /// `GET /liveBroadcasts?part=id,snippet,status&mine=true&broadcastType=all` (with fallback
    /// to `broadcastStatus=active`).
    pub async fn discover_authenticated_broadcasts(&self) -> Result<Vec<StreamInfo>, YouTubeError> {
        let (http_client, api_base, token) = self.resolve_mod_context().await?;
        match fetch_active_broadcasts(&http_client, &api_base, &token).await {
            Ok(streams) => Ok(streams),
            Err(YouTubeError::ApiHttp { status: 401, .. }) => {
                if let Some(oauth) = self.oauth_manager() {
                    if let Ok(new_tok) = oauth.handle_unauthorized_token(&token).await {
                        if !new_tok.is_empty() {
                            return fetch_active_broadcasts(&http_client, &api_base, &new_tok)
                                .await;
                        }
                    }
                }
                Err(YouTubeError::ApiHttp {
                    status: 401,
                    message: "youtube liveBroadcasts.list HTTP 401".into(),
                })
            }
            Err(e) => Err(e),
        }
    }

    /// Polls YouTube Data API v3 `GET /liveChat/messages` (used for Private or Testing broadcasts
    /// where unauthenticated InnerTube watch-page scraping is blocked by `LOGIN_REQUIRED`).
    pub(crate) async fn fetch_data_api_live_chat_page(
        &self,
        live_chat_id: &str,
        page_token: &str,
    ) -> Result<ParsedChatBatch, YouTubeError> {
        let (http_client, api_base, token) = self.resolve_mod_context().await?;

        let mut url = Url::parse(&format!("{api_base}/liveChat/messages"))?;
        {
            let mut qp = url.query_pairs_mut();
            qp.append_pair("liveChatId", live_chat_id)
                .append_pair("part", "id,snippet,authorDetails")
                .append_pair("maxResults", "200");
            if !page_token.is_empty() {
                qp.append_pair("pageToken", page_token);
            }
        }

        let oauth = self.oauth_manager();
        let (resp, _) = do_youtube_request_with_retry(oauth.as_ref(), &token, |tok| {
            http_client.get(url.clone()).bearer_auth(tok)
        })
        .await?;

        let status = resp.status();
        if status != reqwest::StatusCode::OK {
            if status == reqwest::StatusCode::NOT_FOUND {
                self.clear_cached_live_chat_id("");
            }
            let body = resp.text().await.unwrap_or_default();
            return Err(YouTubeError::ApiHttp {
                status: status.as_u16(),
                message: format!(
                    "youtube liveChat/messages HTTP {}: {}",
                    status.as_u16(),
                    body.trim()
                ),
            });
        }

        let data = resp.bytes().await?;
        parse_data_api_live_chat_response(&data)
    }
}
