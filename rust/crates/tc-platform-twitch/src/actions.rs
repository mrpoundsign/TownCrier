//! Twitch Helix API actions: user/channel lookups with TTL caches, outbound chat,
//! announcements, shoutouts, whispers, warnings, rewards, clips, markers, commercials,
//! raids, polls, predictions, roles, teams, chatters, and blocked terms.
//!
//! Ported from Go `pkg/platform/twitch/actions.go`.

use std::time::Duration;

use chrono::{DateTime, Utc};
use reqwest::Method;
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use crate::connector::{
    ChannelInfo, ChannelInfoCacheEntry, Connector, UserInfo, UserLookupCacheEntry,
    DEFAULT_CHANNEL_INFO_CACHE_TTL, DEFAULT_CHANNEL_INFO_MISSING_TTL,
    DEFAULT_USER_LOOKUP_FOUND_TTL, DEFAULT_USER_LOOKUP_MISSING_TTL, MAX_CHANNEL_INFO_CACHE_ENTRIES,
    MAX_USER_LOOKUP_CACHE_ENTRIES,
};
use crate::eventsub::{DEFAULT_HELIX_BASE_URL, DEFAULT_TWITCH_GQL_URL};
use crate::moderation::{truncate_512, urlencode};
use crate::oauth::{OAuthManager, DEFAULT_TWITCH_CLIENT_ID, DEFAULT_TWITCH_PUBLIC_CLIENT_ID};
use crate::TwitchError;

#[derive(Clone)]
pub(crate) struct HelixContext {
    pub http_client: reqwest::Client,
    pub helix_base: String,
    pub client_id: String,
    pub token: String,
    pub actor_id: String,
    pub broadcaster_id: String,
    pub oauth: OAuthManager,
    pub used_bot: bool,
}

fn normalize_send_as(send_as: &str) -> &'static str {
    match send_as.trim().to_ascii_lowercase().as_str() {
        "bot" => "bot",
        "broadcaster" | "main" | "primary" => "broadcaster",
        _ => "auto",
    }
}

/// Executes a Helix HTTP request, refreshing the OAuth token once and retrying on HTTP 401.
pub(crate) async fn do_helix_request_with_retry<F>(
    _http_client: &reqwest::Client,
    oauth_mgr: Option<&OAuthManager>,
    token: &str,
    build_req: F,
) -> Result<(reqwest::Response, String), TwitchError>
where
    F: Fn(&str) -> reqwest::RequestBuilder,
{
    let resp = build_req(token).send().await?;
    if resp.status() == reqwest::StatusCode::UNAUTHORIZED {
        if let Some(oauth) = oauth_mgr {
            if let Ok(new_tok) = oauth.handle_unauthorized_token(token).await {
                if !new_tok.is_empty() {
                    let retry_resp = build_req(&new_tok).send().await?;
                    return Ok((retry_resp, new_tok));
                }
            }
        }
    }
    Ok((resp, token.to_string()))
}

/// Cooldown setting nested on [`CustomReward`].
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct GlobalCooldownSetting {
    #[serde(default)]
    pub is_enabled: bool,
    #[serde(default)]
    pub global_cooldown_seconds: i32,
}

/// Per-stream limit setting nested on [`CustomReward`].
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct MaxPerStreamSetting {
    #[serde(default)]
    pub is_enabled: bool,
    #[serde(default)]
    pub max_per_stream: i32,
}

/// Per-user-per-stream limit setting nested on [`CustomReward`].
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct MaxPerUserPerStreamSetting {
    #[serde(default)]
    pub is_enabled: bool,
    #[serde(default)]
    pub max_per_user_per_stream: i32,
}

/// Twitch Channel Points custom reward configured on the broadcaster's channel.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CustomReward {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub cost: i32,
    #[serde(default)]
    pub prompt: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub background_color: String,
    #[serde(default)]
    pub is_enabled: bool,
    #[serde(default)]
    pub is_paused: bool,
    #[serde(default)]
    pub is_user_input_required: bool,
    #[serde(default)]
    pub global_cooldown_setting: GlobalCooldownSetting,
    #[serde(default)]
    pub max_per_stream_setting: MaxPerStreamSetting,
    #[serde(default)]
    pub max_per_user_per_stream_setting: MaxPerUserPerStreamSetting,
}

/// Twitch clip returned by Helix `GET /clips`.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct ClipInfo {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub url: String,
    #[serde(default)]
    pub embed_url: String,
    #[serde(default)]
    pub broadcaster_id: String,
    #[serde(default)]
    pub broadcaster_name: String,
    #[serde(default)]
    pub creator_id: String,
    #[serde(default)]
    pub creator_name: String,
    #[serde(default)]
    pub video_id: String,
    #[serde(default)]
    pub game_id: String,
    #[serde(default)]
    pub language: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub view_count: i32,
    #[serde(default)]
    pub created_at: String,
    #[serde(default)]
    pub thumbnail_url: String,
    #[serde(default)]
    pub duration: f64,
    #[serde(default)]
    pub is_featured: bool,
}

/// Query filters for Helix `GET /clips`.
#[derive(Debug, Clone, Default)]
pub struct ClipQueryOptions {
    pub broadcaster_id: String,
    pub broadcaster_login: String,
    pub game_id: String,
    pub started_at: String,
    pub ended_at: String,
    pub first: usize,
    pub is_featured: Option<bool>,
}

/// Field updates for a Twitch Channel Points custom reward.
#[derive(Debug, Clone, Default)]
pub struct CustomRewardUpdate {
    pub title: Option<String>,
    pub prompt: Option<String>,
    pub cost: Option<i32>,
    pub cost_additive: bool,
    pub background_color: Option<String>,
    pub global_cooldown_sec: Option<i32>,
    pub cooldown_additive: bool,
    pub max_per_stream: Option<i32>,
    pub max_per_stream_additive: bool,
    pub max_per_user_per_stream: Option<i32>,
    pub max_per_user_additive: bool,
}

/// Connected Twitch broadcaster identity and channel metadata.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BroadcasterInfo {
    pub id: String,
    pub login: String,
    pub display_name: String,
    pub title: String,
    pub game: String,
}

/// Follow relationship details for a Twitch user against the broadcaster's channel.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct FollowAgeInfo {
    pub following: bool,
    pub user_id: String,
    pub user_login: String,
    pub user_name: String,
    pub followed_at: Option<DateTime<Utc>>,
}

/// Twitch stream team returned by Helix `GET /teams/channel`.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct TeamInfo {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub team_name: String,
    #[serde(default)]
    pub team_display_name: String,
}

impl Connector {
    /// Binds an optional secondary bot [`OAuthManager`] (`"twitch_bot_"`) for outbound chat.
    pub fn set_bot_oauth_manager(&self, oauth: Option<OAuthManager>) {
        self.inner.state.lock().bot_oauth = oauth;
    }

    /// Returns the bound secondary bot [`OAuthManager`], if any.
    pub fn bot_oauth_manager(&self) -> Option<OAuthManager> {
        self.inner.state.lock().bot_oauth.clone()
    }

    pub(crate) async fn resolve_write_context_as(
        &self,
        send_as: &str,
    ) -> Result<HelixContext, TwitchError> {
        let mode = normalize_send_as(send_as);
        let (primary, bot, http_client, helix_base, channel) = {
            let st = self.inner.state.lock();
            (
                st.oauth.clone(),
                st.bot_oauth.clone(),
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
                st.channel.clone(),
            )
        };
        if channel.is_empty() {
            return Err(TwitchError::InvalidInput(
                "no active Twitch channel configured".into(),
            ));
        }
        let helix_base = if helix_base.is_empty() {
            DEFAULT_HELIX_BASE_URL.to_string()
        } else {
            helix_base
        };

        let (active_oauth, used_bot) = match mode {
            "bot" => {
                let Some(b) = bot.filter(|o| o.has_token()) else {
                    return Err(TwitchError::InvalidInput(
                        "secondary Twitch bot OAuth account not connected".into(),
                    ));
                };
                (b, true)
            }
            "broadcaster" => {
                let Some(p) = primary.clone().filter(|o| o.has_token()) else {
                    return Err(TwitchError::InvalidInput(
                        "broadcaster Twitch OAuth not connected".into(),
                    ));
                };
                (p, false)
            }
            _ => {
                if let Some(b) = bot.filter(|o| o.has_token()) {
                    (b, true)
                } else if let Some(p) = primary.clone().filter(|o| o.has_token()) {
                    (p, false)
                } else {
                    return Err(TwitchError::InvalidInput(
                        "twitch OAuth not connected".into(),
                    ));
                }
            }
        };

        let token = active_oauth.get_valid_access_token().await?;
        let client_id = {
            let cid = active_oauth.client_id();
            if cid.is_empty() {
                DEFAULT_TWITCH_CLIENT_ID.to_string()
            } else {
                cid
            }
        };

        let sender_res = self.resolve_user_id_from_token(&active_oauth).await;
        let mut broadcaster_id = String::new();
        if let Some(p) = primary.filter(|o| o.has_token()) {
            if let Ok(p_tok) = p.get_valid_access_token().await {
                if !p_tok.is_empty() {
                    if let Ok((_, b_id, _)) =
                        self.resolve_event_sub_user_ids(&p_tok, &channel).await
                    {
                        broadcaster_id = b_id;
                    }
                }
            }
        }
        if broadcaster_id.is_empty() {
            if let Ok((_, b_id, _)) = self.resolve_event_sub_user_ids(&token, &channel).await {
                broadcaster_id = b_id;
            }
        }

        if let Ok((sender_id, _)) = sender_res {
            if !sender_id.is_empty() && !broadcaster_id.is_empty() {
                return Ok(HelixContext {
                    http_client,
                    helix_base,
                    client_id,
                    token,
                    actor_id: sender_id,
                    broadcaster_id,
                    oauth: active_oauth,
                    used_bot,
                });
            }
        }

        let (sender_id, b_id, updated_tok) =
            self.resolve_event_sub_user_ids(&token, &channel).await?;
        Ok(HelixContext {
            http_client,
            helix_base,
            client_id,
            token: updated_tok,
            actor_id: sender_id,
            broadcaster_id: b_id,
            oauth: active_oauth,
            used_bot,
        })
    }

    async fn resolve_user_id_from_token(
        &self,
        oauth: &OAuthManager,
    ) -> Result<(String, String), TwitchError> {
        let (uid, login, _) = oauth.stored_user();
        if !uid.is_empty() {
            return Ok((uid, login));
        }
        let (uid, login, _) = oauth.fetch_authenticated_user().await?;
        Ok((uid, login))
    }

    pub(crate) async fn resolve_twitch_user_id(
        &self,
        hctx: &HelixContext,
        user_id: &str,
        login: &str,
    ) -> Result<(String, String), TwitchError> {
        let (id, _, updated_tok) = self.resolve_twitch_user(hctx, user_id, login).await?;
        Ok((id, updated_tok))
    }

    async fn resolve_twitch_user(
        &self,
        hctx: &HelixContext,
        user_id: &str,
        login: &str,
    ) -> Result<(String, String, String), TwitchError> {
        let clean_id = user_id.trim();
        let clean_login = login
            .trim()
            .trim_start_matches('@')
            .trim()
            .to_ascii_lowercase();
        if !clean_id.is_empty() {
            return Ok((clean_id.to_string(), clean_login, hctx.token.clone()));
        }
        if clean_login.is_empty() {
            return Err(TwitchError::InvalidInput(
                "target user ID or username is required".into(),
            ));
        }
        let u_url = format!(
            "{}/users?login={}",
            hctx.helix_base,
            urlencode(&clean_login)
        );
        let (resp, updated_tok) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                hctx.http_client
                    .get(&u_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id)
            })
            .await?;
        let status = resp.status();
        #[derive(Default, Deserialize)]
        struct URow {
            #[serde(default)]
            id: String,
            #[serde(default)]
            login: String,
            #[serde(default)]
            display_name: String,
        }
        #[derive(Default, Deserialize)]
        struct UResp {
            #[serde(default)]
            data: Vec<URow>,
        }
        let parsed: UResp = resp.json().await.unwrap_or_default();
        if status == reqwest::StatusCode::OK {
            if let Some(first) = parsed.data.first() {
                let id = first.id.trim();
                if !id.is_empty() {
                    let res_login = if !first.display_name.trim().is_empty() {
                        first.display_name.trim().to_string()
                    } else if !first.login.trim().is_empty() {
                        first.login.trim().to_string()
                    } else {
                        clean_login
                    };
                    return Ok((id.to_string(), res_login, updated_tok));
                }
            }
            return Err(TwitchError::Other(format!(
                "twitch user {clean_login:?} not found"
            )));
        }
        Err(TwitchError::ApiStatus {
            context: format!("could not resolve Twitch user ID for {clean_login:?}"),
            status: status.as_u16(),
            body: String::new(),
        })
    }

    async fn resolve_read_helix_context(&self) -> Result<HelixContext, TwitchError> {
        let (primary, bot, http_client, helix_base) = {
            let st = self.inner.state.lock();
            (
                st.oauth.clone(),
                st.bot_oauth.clone(),
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
            )
        };
        let helix_base = if helix_base.is_empty() {
            DEFAULT_HELIX_BASE_URL.to_string()
        } else {
            helix_base
        };
        let active_oauth = if let Some(p) = primary.filter(|o| o.has_token()) {
            p
        } else if let Some(b) = bot.filter(|o| o.has_token()) {
            b
        } else {
            return Err(TwitchError::InvalidInput(
                "twitch OAuth not connected".into(),
            ));
        };
        let token = active_oauth.get_valid_access_token().await?;
        let client_id = {
            let cid = active_oauth.client_id();
            if cid.is_empty() {
                DEFAULT_TWITCH_CLIENT_ID.to_string()
            } else {
                cid
            }
        };
        Ok(HelixContext {
            http_client,
            helix_base,
            client_id,
            token,
            actor_id: String::new(),
            broadcaster_id: String::new(),
            oauth: active_oauth,
            used_bot: false,
        })
    }

    pub(crate) fn store_user_lookup_cache(
        &self,
        key: &str,
        info: UserInfo,
        exists: bool,
        expires_at: DateTime<Utc>,
    ) {
        let mut st = self.inner.state.lock();
        let now = Utc::now();
        if st.user_lookup_cache.len() >= MAX_USER_LOOKUP_CACHE_ENTRIES {
            st.user_lookup_cache.retain(|_, v| now < v.expires_at);
            if st.user_lookup_cache.len() >= MAX_USER_LOOKUP_CACHE_ENTRIES {
                if let Some(oldest) = st
                    .user_lookup_cache
                    .iter()
                    .min_by_key(|(_, v)| v.expires_at)
                    .map(|(k, _)| k.clone())
                {
                    st.user_lookup_cache.remove(&oldest);
                }
            }
        }
        st.user_lookup_cache.insert(
            key.to_string(),
            UserLookupCacheEntry {
                info,
                exists,
                expires_at,
            },
        );
    }

    /// Queries Helix `GET /users?login=...` with an in-memory TTL cache.
    pub async fn lookup_user(&self, login: &str) -> Result<(UserInfo, bool), TwitchError> {
        let clean = login
            .trim()
            .trim_start_matches('@')
            .trim()
            .to_ascii_lowercase();
        if clean.is_empty() {
            return Ok((UserInfo::default(), false));
        }
        self.lookup_user_inner("login", &clean, &clean).await
    }

    /// Queries Helix `GET /users?id=...` with an in-memory TTL cache.
    pub async fn lookup_user_by_id(&self, user_id: &str) -> Result<(UserInfo, bool), TwitchError> {
        let clean = user_id.trim();
        if clean.is_empty() {
            return Ok((UserInfo::default(), false));
        }
        self.lookup_user_inner("id", clean, &format!("id:{clean}"))
            .await
    }

    async fn lookup_user_inner(
        &self,
        param_name: &str,
        param_val: &str,
        cache_key: &str,
    ) -> Result<(UserInfo, bool), TwitchError> {
        let (found_ttl, missing_ttl) = {
            let st = self.inner.state.lock();
            if let Some(entry) = st.user_lookup_cache.get(cache_key) {
                if Utc::now() < entry.expires_at {
                    return Ok((entry.info.clone(), entry.exists));
                }
            }
            let ft = if st.user_lookup_found_ttl.is_zero() {
                DEFAULT_USER_LOOKUP_FOUND_TTL
            } else {
                st.user_lookup_found_ttl
            };
            let mt = if st.user_lookup_missing_ttl.is_zero() {
                DEFAULT_USER_LOOKUP_MISSING_TTL
            } else {
                st.user_lookup_missing_ttl
            };
            (ft, mt)
        };

        let hctx = self.resolve_read_helix_context().await?;
        let u_url = format!(
            "{}/users?{}={}",
            hctx.helix_base,
            param_name,
            urlencode(param_val)
        );
        let (resp, _) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                hctx.http_client
                    .get(&u_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id)
            })
            .await?;

        let status = resp.status();
        let miss_exp = Utc::now()
            + chrono::Duration::from_std(missing_ttl).unwrap_or(chrono::Duration::zero());
        if status == reqwest::StatusCode::BAD_REQUEST {
            self.store_user_lookup_cache(cache_key, UserInfo::default(), false, miss_exp);
            return Ok((UserInfo::default(), false));
        }
        if status != reqwest::StatusCode::OK {
            let body = resp.text().await.unwrap_or_default();
            return Err(TwitchError::ApiStatus {
                context: format!("twitch user lookup for {param_val:?} failed"),
                status: status.as_u16(),
                body: truncate_512(&body),
            });
        }

        #[derive(Deserialize)]
        struct URow {
            #[serde(default)]
            id: String,
            #[serde(default)]
            login: String,
            #[serde(default)]
            display_name: String,
            #[serde(default)]
            profile_image_url: String,
            #[serde(default)]
            description: String,
            #[serde(default)]
            broadcaster_type: String,
            #[serde(default)]
            created_at: String,
        }
        #[derive(Deserialize)]
        struct UResp {
            #[serde(default)]
            data: Vec<URow>,
        }
        let parsed: UResp = resp.json().await?;
        let Some(first) = parsed
            .data
            .into_iter()
            .next()
            .filter(|r| !r.id.trim().is_empty())
        else {
            self.store_user_lookup_cache(cache_key, UserInfo::default(), false, miss_exp);
            return Ok((UserInfo::default(), false));
        };

        let mut res_login = first.login.trim().to_string();
        if res_login.is_empty() && param_name == "login" {
            res_login = param_val.to_string();
        }
        let res_display = {
            let d = first.display_name.trim();
            if d.is_empty() {
                res_login.clone()
            } else {
                d.to_string()
            }
        };
        let info = UserInfo {
            id: first.id.trim().to_string(),
            login: res_login,
            display_name: res_display,
            profile_image_url: first.profile_image_url.trim().to_string(),
            description: first.description.trim().to_string(),
            broadcaster_type: first.broadcaster_type.trim().to_string(),
            created_at: first.created_at.trim().to_string(),
        };
        let found_exp =
            Utc::now() + chrono::Duration::from_std(found_ttl).unwrap_or(chrono::Duration::zero());
        self.store_user_lookup_cache(cache_key, info.clone(), true, found_exp);
        Ok((info, true))
    }

    /// Resolves and caches a Twitch user's profile avatar URL via Helix (if authenticated)
    /// or Twitch's public GQL endpoint when running anonymously.
    pub async fn lookup_avatar_url(&self, login: &str) -> String {
        let clean = login
            .trim()
            .trim_start_matches('@')
            .trim()
            .to_ascii_lowercase();
        if clean.is_empty() {
            return String::new();
        }

        let (found_ttl, missing_ttl, http_client, gql_url, has_oauth) = {
            let st = self.inner.state.lock();
            if let Some(entry) = st.user_lookup_cache.get(&clean) {
                if Utc::now() < entry.expires_at {
                    return if entry.exists {
                        entry.info.profile_image_url.clone()
                    } else {
                        String::new()
                    };
                }
            }
            let ft = if st.user_lookup_found_ttl.is_zero() {
                DEFAULT_USER_LOOKUP_FOUND_TTL
            } else {
                st.user_lookup_found_ttl
            };
            let mt = if st.user_lookup_missing_ttl.is_zero() {
                DEFAULT_USER_LOOKUP_MISSING_TTL
            } else {
                st.user_lookup_missing_ttl
            };
            let has_o = st.oauth.as_ref().is_some_and(|o| o.has_token())
                || st.bot_oauth.as_ref().is_some_and(|o| o.has_token());
            (ft, mt, st.http_client.clone(), st.gql_url.clone(), has_o)
        };

        if has_oauth {
            if let Ok((info, ok)) = self.lookup_user(&clean).await {
                return if ok {
                    info.profile_image_url
                } else {
                    String::new()
                };
            }
        }

        let gql_url = if gql_url.is_empty() {
            DEFAULT_TWITCH_GQL_URL.to_string()
        } else {
            gql_url
        };
        let body = json!({
            "query": "query($login:String!){user(login:$login){id,login,displayName,profileImageURL(width:70)}}",
            "variables": { "login": clean },
        });
        let resp = match http_client
            .post(&gql_url)
            .header("Client-ID", DEFAULT_TWITCH_PUBLIC_CLIENT_ID)
            .json(&body)
            .timeout(Duration::from_secs(5))
            .send()
            .await
        {
            Ok(r) => r,
            Err(_) => return String::new(),
        };
        let miss_exp = Utc::now()
            + chrono::Duration::from_std(missing_ttl).unwrap_or(chrono::Duration::zero());
        if resp.status() != reqwest::StatusCode::OK {
            self.store_user_lookup_cache(&clean, UserInfo::default(), false, miss_exp);
            return String::new();
        }
        #[derive(Deserialize)]
        struct GqlUser {
            #[serde(default)]
            id: String,
            #[serde(default, rename = "displayName")]
            display_name: String,
            #[serde(default, rename = "profileImageURL")]
            profile_image_url: String,
        }
        #[derive(Default, Deserialize)]
        struct GqlData {
            #[serde(default)]
            user: Option<GqlUser>,
        }
        #[derive(Deserialize)]
        struct GqlResp {
            #[serde(default)]
            data: GqlData,
        }
        let Ok(parsed) = resp.json::<GqlResp>().await else {
            return String::new();
        };
        let Some(u) = parsed
            .data
            .user
            .filter(|u| !u.profile_image_url.trim().is_empty())
        else {
            self.store_user_lookup_cache(&clean, UserInfo::default(), false, miss_exp);
            return String::new();
        };
        let avatar_url = u.profile_image_url.trim().to_string();
        let found_exp =
            Utc::now() + chrono::Duration::from_std(found_ttl).unwrap_or(chrono::Duration::zero());
        self.store_user_lookup_cache(
            &clean,
            UserInfo {
                id: u.id.trim().to_string(),
                login: clean.clone(),
                display_name: u.display_name.trim().to_string(),
                profile_image_url: avatar_url.clone(),
                ..Default::default()
            },
            true,
            found_exp,
        );
        avatar_url
    }

    fn store_channel_info_cache(
        &self,
        key: &str,
        info: ChannelInfo,
        found: bool,
        expires_at: DateTime<Utc>,
    ) {
        let mut st = self.inner.state.lock();
        let now = Utc::now();
        if st.channel_info_cache.len() >= MAX_CHANNEL_INFO_CACHE_ENTRIES {
            st.channel_info_cache.retain(|_, v| now < v.expires_at);
            if st.channel_info_cache.len() >= MAX_CHANNEL_INFO_CACHE_ENTRIES {
                if let Some(oldest) = st
                    .channel_info_cache
                    .iter()
                    .min_by_key(|(_, v)| v.expires_at)
                    .map(|(k, _)| k.clone())
                {
                    st.channel_info_cache.remove(&oldest);
                }
            }
        }
        st.channel_info_cache.insert(
            key.to_string(),
            ChannelInfoCacheEntry {
                info,
                found,
                expires_at,
            },
        );
    }

    /// Queries Helix `GET /channels?broadcaster_id=...` with an in-memory TTL cache.
    pub async fn get_channel_info(
        &self,
        user_id: &str,
        login: &str,
    ) -> Result<(ChannelInfo, bool), TwitchError> {
        let mut clean_id = user_id.trim().to_string();
        let clean_login = login
            .trim()
            .trim_start_matches('@')
            .trim()
            .to_ascii_lowercase();
        if clean_id.is_empty() && clean_login.is_empty() {
            return Ok((ChannelInfo::default(), false));
        }
        if clean_id.is_empty() {
            let (u_info, exists) = self.lookup_user(&clean_login).await?;
            if !exists || u_info.id.trim().is_empty() {
                return Ok((ChannelInfo::default(), false));
            }
            clean_id = u_info.id.trim().to_string();
        }

        let (found_ttl, missing_ttl) = {
            let st = self.inner.state.lock();
            if let Some(entry) = st.channel_info_cache.get(&clean_id) {
                if Utc::now() < entry.expires_at {
                    return Ok((entry.info.clone(), entry.found));
                }
            }
            let ft = if st.channel_info_cache_ttl.is_zero() {
                DEFAULT_CHANNEL_INFO_CACHE_TTL
            } else {
                st.channel_info_cache_ttl
            };
            let mt = if st.channel_info_missing_ttl.is_zero() {
                DEFAULT_CHANNEL_INFO_MISSING_TTL
            } else {
                st.channel_info_missing_ttl
            };
            (ft, mt)
        };

        let hctx = self.resolve_read_helix_context().await?;
        let ch_url = format!(
            "{}/channels?broadcaster_id={}",
            hctx.helix_base,
            urlencode(&clean_id)
        );
        let (resp, _) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                hctx.http_client
                    .get(&ch_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id)
            })
            .await?;

        let status = resp.status();
        let miss_exp = Utc::now()
            + chrono::Duration::from_std(missing_ttl).unwrap_or(chrono::Duration::zero());
        if status == reqwest::StatusCode::BAD_REQUEST {
            self.store_channel_info_cache(&clean_id, ChannelInfo::default(), false, miss_exp);
            return Ok((ChannelInfo::default(), false));
        }
        if status != reqwest::StatusCode::OK {
            let body = resp.text().await.unwrap_or_default();
            return Err(TwitchError::ApiStatus {
                context: format!("twitch channel info lookup for {clean_id:?} failed"),
                status: status.as_u16(),
                body: truncate_512(&body),
            });
        }
        #[derive(Deserialize)]
        struct ChRow {
            #[serde(default)]
            broadcaster_id: String,
            #[serde(default)]
            broadcaster_login: String,
            #[serde(default)]
            broadcaster_name: String,
            #[serde(default)]
            broadcaster_language: String,
            #[serde(default)]
            game_id: String,
            #[serde(default)]
            game_name: String,
            #[serde(default)]
            title: String,
            #[serde(default)]
            tags: Vec<String>,
        }
        #[derive(Deserialize)]
        struct ChResp {
            #[serde(default)]
            data: Vec<ChRow>,
        }
        let parsed: ChResp = resp.json().await?;
        let Some(d) = parsed.data.into_iter().next() else {
            self.store_channel_info_cache(&clean_id, ChannelInfo::default(), false, miss_exp);
            return Ok((ChannelInfo::default(), false));
        };
        let b_id = if d.broadcaster_id.trim().is_empty() {
            clean_id.clone()
        } else {
            d.broadcaster_id.trim().to_string()
        };
        let info = ChannelInfo {
            broadcaster_id: b_id,
            broadcaster_login: d.broadcaster_login.trim().to_string(),
            broadcaster_name: d.broadcaster_name.trim().to_string(),
            title: d.title.trim().to_string(),
            category: d.game_name.trim().to_string(),
            category_id: d.game_id.trim().to_string(),
            language: d.broadcaster_language.trim().to_string(),
            tags: d.tags,
        };
        let found_exp =
            Utc::now() + chrono::Duration::from_std(found_ttl).unwrap_or(chrono::Duration::zero());
        self.store_channel_info_cache(&clean_id, info.clone(), true, found_exp);
        Ok((info, true))
    }

    /// Sends a Twitch chat message via Helix `POST /chat/messages` (preferring bot account).
    pub async fn send_chat_message(&self, text: &str) -> Result<(), TwitchError> {
        self.send_chat_message_as(text, "", "").await
    }

    /// Sends a Twitch chat reply via Helix `POST /chat/messages`.
    pub async fn reply_chat_message(
        &self,
        text: &str,
        reply_parent_message_id: &str,
    ) -> Result<(), TwitchError> {
        self.send_chat_message_as(text, reply_parent_message_id, "")
            .await
    }

    /// Sends a Twitch chat message (or reply) using `send_as` (`"auto"`, `"bot"`, or `"broadcaster"`).
    pub async fn send_chat_message_as(
        &self,
        text: &str,
        reply_parent_message_id: &str,
        send_as: &str,
    ) -> Result<(), TwitchError> {
        let msg = text.trim();
        if msg.is_empty() {
            return Err(TwitchError::InvalidInput("empty chat message".into()));
        }
        let hctx = self.resolve_write_context_as(send_as).await?;
        let mut payload = serde_json::Map::new();
        payload.insert("broadcaster_id".into(), json!(hctx.broadcaster_id));
        payload.insert("sender_id".into(), json!(hctx.actor_id));
        payload.insert("message".into(), json!(msg));
        let rp = reply_parent_message_id.trim();
        if !rp.is_empty() {
            payload.insert("reply_parent_message_id".into(), json!(rp));
        }
        let url = format!("{}/chat/messages", hctx.helix_base);
        self.do_helix_json_raw(&hctx, Method::POST, &url, Some(&Value::Object(payload)))
            .await
            .map(|_| ())
    }

    /// Sends a Twitch chat announcement (preferring bot account, with broadcaster fallback on 401/403).
    pub async fn send_announcement(&self, text: &str, color: &str) -> Result<(), TwitchError> {
        self.send_announcement_as(text, color, "").await
    }

    /// Sends a Twitch chat announcement using `send_as` (`"auto"`, `"bot"`, or `"broadcaster"`).
    pub async fn send_announcement_as(
        &self,
        text: &str,
        color: &str,
        send_as: &str,
    ) -> Result<(), TwitchError> {
        let msg = text.trim();
        if msg.is_empty() {
            return Err(TwitchError::InvalidInput("empty announcement text".into()));
        }
        let mode = normalize_send_as(send_as);
        let send_with = |target_mode: &'static str| {
            let msg = msg.to_string();
            let color = color.trim().to_ascii_lowercase();
            let this = self.clone();
            async move {
                let hctx = match this.resolve_write_context_as(target_mode).await {
                    Ok(c) => c,
                    Err(e) => return (0u16, false, Err(e)),
                };
                let mut payload = serde_json::Map::new();
                payload.insert("message".into(), json!(msg));
                if !color.is_empty() {
                    payload.insert("color".into(), json!(color));
                }
                let url = format!(
                    "{}/chat/announcements?broadcaster_id={}&moderator_id={}",
                    hctx.helix_base,
                    urlencode(&hctx.broadcaster_id),
                    urlencode(&hctx.actor_id)
                );
                let res = this
                    .do_helix_json_raw(&hctx, Method::POST, &url, Some(&Value::Object(payload)))
                    .await;
                match res {
                    Ok(status) => (status, hctx.used_bot, Ok(())),
                    Err(e) => {
                        let code = match &e {
                            TwitchError::ApiStatus { status, .. } => *status,
                            _ => 0,
                        };
                        (code, hctx.used_bot, Err(e))
                    }
                }
            }
        };

        let (status, used_bot, mut err) = send_with(mode).await;
        if err.is_err() && mode == "auto" && used_bot && (status == 401 || status == 403) {
            let has_primary = self
                .inner
                .state
                .lock()
                .oauth
                .as_ref()
                .is_some_and(|o| o.has_token());
            if has_primary {
                (_, _, err) = send_with("broadcaster").await;
            }
        }
        err
    }

    /// Sends a Twitch shoutout (preferring bot account, with broadcaster fallback on 401/403).
    pub async fn send_shoutout(
        &self,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(), TwitchError> {
        self.send_shoutout_as(target_user_id, target_login, "")
            .await
            .map(|_| ())
    }

    /// Validates the target Twitch user exists via `GET /users` and sends a shoutout via `POST /chat/shoutouts`.
    pub async fn send_shoutout_as(
        &self,
        target_user_id: &str,
        target_login: &str,
        send_as: &str,
    ) -> Result<(String, String), TwitchError> {
        let clean_id = target_user_id.trim();
        let clean_login = target_login.trim().trim_start_matches('@').trim();
        if clean_id.is_empty() && clean_login.is_empty() {
            return Err(TwitchError::InvalidInput(
                "target user ID or username is required for shoutout".into(),
            ));
        }
        let mode = normalize_send_as(send_as);
        let send_with = |target_mode: &'static str| {
            let clean_id = clean_id.to_string();
            let clean_login = clean_login.to_string();
            let this = self.clone();
            async move {
                let mut hctx = match this.resolve_write_context_as(target_mode).await {
                    Ok(c) => c,
                    Err(e) => return (0u16, false, Err(e)),
                };
                let (to_id, res_login, updated_tok) = match this
                    .resolve_twitch_user(&hctx, &clean_id, &clean_login)
                    .await
                {
                    Ok(t) => t,
                    Err(e) => return (0u16, hctx.used_bot, Err(e)),
                };
                hctx.token = updated_tok;
                let url = format!(
                    "{}/chat/shoutouts?from_broadcaster_id={}&to_broadcaster_id={}&moderator_id={}",
                    hctx.helix_base,
                    urlencode(&hctx.broadcaster_id),
                    urlencode(&to_id),
                    urlencode(&hctx.actor_id)
                );
                match this
                    .do_helix_json_raw(&hctx, Method::POST, &url, None)
                    .await
                {
                    Ok(status) => (status, hctx.used_bot, Ok((res_login, to_id))),
                    Err(e) => {
                        let code = match &e {
                            TwitchError::ApiStatus { status, .. } => *status,
                            _ => 0,
                        };
                        (code, hctx.used_bot, Err(e))
                    }
                }
            }
        };

        let (status, used_bot, mut res) = send_with(mode).await;
        if res.is_err() && mode == "auto" && used_bot && (status == 401 || status == 403) {
            let has_primary = self
                .inner
                .state
                .lock()
                .oauth
                .as_ref()
                .is_some_and(|o| o.has_token());
            if has_primary {
                (_, _, res) = send_with("broadcaster").await;
            }
        }
        res
    }

    /// Resolves a Twitch category/game name or numeric ID to its canonical Twitch game ID.
    pub async fn resolve_game_id(&self, category_or_id: &str) -> Result<String, TwitchError> {
        let clean = category_or_id.trim();
        if clean.is_empty() {
            return Err(TwitchError::InvalidInput(
                "twitch category name or ID is required".into(),
            ));
        }
        if clean.bytes().all(|b| b.is_ascii_digit()) {
            return Ok(clean.to_string());
        }
        let hctx = self.resolve_mod_context().await?;
        let url = format!("{}/games?name={}", hctx.helix_base, urlencode(clean));
        #[derive(Deserialize)]
        struct GRow {
            #[serde(default)]
            id: String,
        }
        #[derive(Deserialize)]
        struct GResp {
            #[serde(default)]
            data: Vec<GRow>,
        }
        let parsed: GResp = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
        parsed
            .data
            .into_iter()
            .next()
            .map(|r| r.id.trim().to_string())
            .filter(|id| !id.is_empty())
            .ok_or_else(|| TwitchError::Other(format!("twitch category {clean:?} not found")))
    }

    /// Fetches the broadcaster's Channel Points custom rewards.
    pub async fn list_custom_rewards(&self) -> Result<Vec<CustomReward>, TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/channel_points/custom_rewards?broadcaster_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id)
        );
        #[derive(Deserialize)]
        struct Resp {
            #[serde(default)]
            data: Vec<CustomReward>,
        }
        let parsed: Resp = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
        Ok(parsed.data)
    }

    /// Marks a Channel Points redemption as `FULFILLED` or `CANCELED`.
    pub async fn update_redemption_status(
        &self,
        reward_id: &str,
        redemption_id: &str,
        status: &str,
    ) -> Result<(), TwitchError> {
        let clean_reward = reward_id.trim();
        let clean_redemption = redemption_id.trim();
        let clean_status = status.trim().to_ascii_uppercase();
        if clean_reward.is_empty() || clean_redemption.is_empty() {
            return Err(TwitchError::InvalidInput(
                "reward_id and redemption_id are required".into(),
            ));
        }
        if clean_status != "FULFILLED" && clean_status != "CANCELED" {
            return Err(TwitchError::InvalidInput(format!(
                "invalid redemption status {status:?} (must be FULFILLED or CANCELED)"
            )));
        }
        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/channel_points/custom_rewards/redemptions?broadcaster_id={}&reward_id={}&id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(clean_reward),
            urlencode(clean_redemption)
        );
        self.do_helix_json_raw(
            &hctx,
            Method::PATCH,
            &url,
            Some(&json!({ "status": clean_status })),
        )
        .await
        .map(|_| ())
    }

    /// Creates a clip of the active Twitch broadcast and returns its edit URL.
    pub async fn create_clip(&self) -> Result<String, TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/clips?broadcaster_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id)
        );
        #[derive(Deserialize)]
        struct ClipRow {
            #[serde(default)]
            id: String,
            #[serde(default)]
            edit_url: String,
        }
        #[derive(Deserialize)]
        struct Resp {
            #[serde(default)]
            data: Vec<ClipRow>,
        }
        let parsed: Resp = self.do_helix_json(&hctx, Method::POST, &url, None).await?;
        let Some(first) = parsed.data.into_iter().next() else {
            return Err(TwitchError::Other(
                "twitch create clip returned empty data".into(),
            ));
        };
        if !first.edit_url.trim().is_empty() {
            return Ok(first.edit_url.trim().to_string());
        }
        if !first.id.trim().is_empty() {
            return Ok(format!("https://clips.twitch.tv/{}", first.id.trim()));
        }
        Ok(String::new())
    }

    /// Creates a Twitch stream marker with an optional description.
    pub async fn create_stream_marker(&self, description: &str) -> Result<(), TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let mut payload = serde_json::Map::new();
        payload.insert("user_id".into(), json!(hctx.broadcaster_id));
        let d = description.trim();
        if !d.is_empty() {
            payload.insert("description".into(), json!(d));
        }
        let url = format!("{}/streams/markers", hctx.helix_base);
        self.do_helix_json_raw(&hctx, Method::POST, &url, Some(&Value::Object(payload)))
            .await
            .map(|_| ())
    }

    /// Updates Twitch channel title, category (`game_id`), or tags via Helix `PATCH /channels`.
    pub async fn modify_channel_info(
        &self,
        title: &str,
        category_id: &str,
        tags: &[String],
    ) -> Result<(), TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let mut payload = serde_json::Map::new();
        if !title.trim().is_empty() {
            payload.insert("title".into(), json!(title.trim()));
        }
        if !category_id.trim().is_empty() {
            payload.insert("game_id".into(), json!(category_id.trim()));
        }
        if !tags.is_empty() {
            payload.insert("tags".into(), json!(tags));
        }
        if payload.is_empty() {
            return Err(TwitchError::InvalidInput(
                "no channel modifications specified".into(),
            ));
        }
        let url = format!(
            "{}/channels?broadcaster_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id)
        );
        self.do_helix_json_raw(&hctx, Method::PATCH, &url, Some(&Value::Object(payload)))
            .await
            .map(|_| ())
    }

    /// Removes a ban or timeout for a Twitch user via Helix `DELETE /moderation/bans`.
    pub async fn unban_user(
        &self,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(), TwitchError> {
        let mut hctx = self.resolve_mod_context().await?;
        let (target_id, updated_tok) = self
            .resolve_twitch_user_id(&hctx, target_user_id, target_login)
            .await?;
        hctx.token = updated_tok;
        let url = format!(
            "{}/moderation/bans?broadcaster_id={}&moderator_id={}&user_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&hctx.actor_id),
            urlencode(&target_id)
        );
        self.do_helix_json_raw(&hctx, Method::DELETE, &url, None)
            .await
            .map(|_| ())
    }

    /// Enables, disables, pauses, or unpauses a Channel Points custom reward.
    pub async fn update_custom_reward_state(
        &self,
        reward_id_or_title: &str,
        mode: &str,
    ) -> Result<String, TwitchError> {
        let clean = reward_id_or_title.trim();
        if clean.is_empty() {
            return Err(TwitchError::InvalidInput(
                "reward ID or title is required".into(),
            ));
        }
        let patch_body = match mode.trim().to_ascii_lowercase().as_str() {
            "enable" => json!({ "is_enabled": true }),
            "disable" => json!({ "is_enabled": false }),
            "pause" => json!({ "is_paused": true }),
            "unpause" => json!({ "is_paused": false }),
            other => {
                return Err(TwitchError::InvalidInput(format!(
                    "unsupported reward toggle mode {other:?}"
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
                return Err(TwitchError::Other(format!(
                    "twitch custom reward {clean:?} not found"
                )));
            }
        }

        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/channel_points/custom_rewards?broadcaster_id={}&id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&reward_id)
        );
        self.do_helix_json_raw(&hctx, Method::PATCH, &url, Some(&patch_body))
            .await?;
        Ok(resolved_title)
    }

    /// Clears all messages from the broadcaster's Twitch chat via Helix `DELETE /moderation/chat`.
    pub async fn clear_chat_as(&self, send_as: &str) -> Result<(), TwitchError> {
        let hctx = self.resolve_write_context_as(send_as).await?;
        let url = format!(
            "{}/moderation/chat?broadcaster_id={}&moderator_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&hctx.actor_id)
        );
        self.do_helix_json_raw(&hctx, Method::DELETE, &url, None)
            .await
            .map(|_| ())
    }

    /// Updates Twitch room chat modes via Helix `PATCH /chat/settings`.
    pub async fn update_chat_settings_as(
        &self,
        mode: &str,
        duration: i32,
        send_as: &str,
    ) -> Result<(), TwitchError> {
        let mut payload = serde_json::Map::new();
        match mode.trim().to_ascii_lowercase().as_str() {
            "slow_on" => {
                let wait = if duration <= 0 { 30 } else { duration }.clamp(3, 120);
                payload.insert("slow_mode".into(), json!(true));
                payload.insert("slow_mode_wait_time".into(), json!(wait));
            }
            "slow_off" => {
                payload.insert("slow_mode".into(), json!(false));
            }
            "emote_on" => {
                payload.insert("emote_mode".into(), json!(true));
            }
            "emote_off" => {
                payload.insert("emote_mode".into(), json!(false));
            }
            "follower_on" => {
                let mins = duration.clamp(0, 129600);
                payload.insert("follower_mode".into(), json!(true));
                payload.insert("follower_mode_duration".into(), json!(mins));
            }
            "follower_off" => {
                payload.insert("follower_mode".into(), json!(false));
            }
            "subscriber_on" | "sub_on" => {
                payload.insert("subscriber_mode".into(), json!(true));
            }
            "subscriber_off" | "sub_off" => {
                payload.insert("subscriber_mode".into(), json!(false));
            }
            "unique_on" => {
                payload.insert("unique_chat_mode".into(), json!(true));
            }
            "unique_off" => {
                payload.insert("unique_chat_mode".into(), json!(false));
            }
            other => {
                return Err(TwitchError::InvalidInput(format!(
                    "unsupported twitch chat mode {other:?}"
                )))
            }
        }
        let hctx = self.resolve_write_context_as(send_as).await?;
        let url = format!(
            "{}/chat/settings?broadcaster_id={}&moderator_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&hctx.actor_id)
        );
        self.do_helix_json_raw(&hctx, Method::PATCH, &url, Some(&Value::Object(payload)))
            .await
            .map(|_| ())
    }

    /// Activates or deactivates Twitch Shield Mode via Helix `PUT /moderation/shield_mode`.
    pub async fn set_shield_mode_as(&self, active: bool, send_as: &str) -> Result<(), TwitchError> {
        let hctx = self.resolve_write_context_as(send_as).await?;
        let url = format!(
            "{}/moderation/shield_mode?broadcaster_id={}&moderator_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&hctx.actor_id)
        );
        self.do_helix_json_raw(
            &hctx,
            Method::PUT,
            &url,
            Some(&json!({ "is_active": active })),
        )
        .await
        .map(|_| ())
    }

    /// Triggers a commercial ad break via Helix `POST /channels/commercial`.
    pub async fn start_commercial(&self, length_sec: i32) -> Result<(), TwitchError> {
        let snapped = if length_sec <= 30 {
            30
        } else if length_sec <= 60 {
            60
        } else if length_sec <= 90 {
            90
        } else if length_sec <= 120 {
            120
        } else if length_sec <= 150 {
            150
        } else {
            180
        };
        let hctx = self.resolve_mod_context().await?;
        let url = format!("{}/channels/commercial", hctx.helix_base);
        self.do_helix_json_raw(
            &hctx,
            Method::POST,
            &url,
            Some(&json!({ "broadcaster_id": hctx.broadcaster_id, "length": snapped })),
        )
        .await
        .map(|_| ())
    }

    /// Starts an outgoing raid to the target channel via Helix `POST /raids`.
    pub async fn start_raid(
        &self,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(String, String), TwitchError> {
        let mut hctx = self.resolve_mod_context().await?;
        let (target_id, resolved_login, updated_tok) = self
            .resolve_twitch_user(&hctx, target_user_id, target_login)
            .await?;
        hctx.token = updated_tok;
        let url = format!(
            "{}/raids?from_broadcaster_id={}&to_broadcaster_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&target_id)
        );
        self.do_helix_json_raw(&hctx, Method::POST, &url, None)
            .await?;
        Ok((resolved_login, target_id))
    }

    /// Cancels a pending outgoing raid via Helix `DELETE /raids`.
    pub async fn cancel_raid(&self) -> Result<(), TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/raids?broadcaster_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id)
        );
        self.do_helix_json_raw(&hctx, Method::DELETE, &url, None)
            .await
            .map(|_| ())
    }

    /// Resolves the connected Twitch broadcaster's profile and current stream title/category.
    pub async fn get_broadcaster_info(&self) -> Result<BroadcasterInfo, TwitchError> {
        let hctx = match self.resolve_write_context_as("broadcaster").await {
            Ok(c) => c,
            Err(orig_err) => self
                .resolve_read_helix_context()
                .await
                .map_err(|_| orig_err)?,
        };
        let mut out = BroadcasterInfo::default();
        if !hctx.broadcaster_id.is_empty() {
            let u_url = format!(
                "{}/users?id={}",
                hctx.helix_base,
                urlencode(&hctx.broadcaster_id)
            );
            #[derive(Deserialize)]
            struct URow {
                #[serde(default)]
                id: String,
                #[serde(default)]
                login: String,
                #[serde(default)]
                display_name: String,
            }
            #[derive(Deserialize)]
            struct UResp {
                #[serde(default)]
                data: Vec<URow>,
            }
            let parsed: UResp = self.do_helix_json(&hctx, Method::GET, &u_url, None).await?;
            if let Some(first) = parsed.data.into_iter().next() {
                out.id = first.id.trim().to_string();
                out.login = first.login.trim().to_string();
                out.display_name = first.display_name.trim().to_string();
            }
        }
        if out.login.is_empty() {
            let ch = self.channel();
            if !ch.is_empty() {
                if let Ok((u_info, true)) = self.lookup_user(&ch).await {
                    if out.id.is_empty() {
                        out.id = u_info.id;
                    }
                    out.login = u_info.login;
                    if out.display_name.is_empty() {
                        out.display_name = u_info.display_name;
                    }
                }
            }
        }
        if out.id.is_empty() && out.login.is_empty() {
            return Err(TwitchError::Other(
                "could not resolve connected Twitch broadcaster".into(),
            ));
        }
        if out.display_name.is_empty() {
            out.display_name = out.login.clone();
        }
        if let Ok((ch_info, true)) = self.get_channel_info(&out.id, &out.login).await {
            out.title = ch_info.title;
            out.game = ch_info.category;
        }
        Ok(out)
    }

    /// Queries Helix `GET /channels/followers` for `target` against the broadcaster's channel.
    pub async fn get_follow_age(&self, target: &str) -> Result<FollowAgeInfo, TwitchError> {
        let clean = target
            .trim()
            .trim_start_matches('@')
            .trim()
            .to_ascii_lowercase();
        if clean.is_empty() {
            return Ok(FollowAgeInfo::default());
        }
        let hctx = self.resolve_write_context_as("broadcaster").await?;
        if hctx.broadcaster_id.trim().is_empty() {
            return Err(TwitchError::Other(
                "twitch broadcaster ID unavailable".into(),
            ));
        }
        let (u_info, exists) = self.lookup_user(&clean).await?;
        if !exists || u_info.id.trim().is_empty() {
            return Ok(FollowAgeInfo::default());
        }
        if u_info.id == hctx.broadcaster_id {
            return Ok(FollowAgeInfo {
                following: false,
                user_id: u_info.id,
                user_login: u_info.login,
                user_name: u_info.display_name,
                followed_at: None,
            });
        }
        let url = format!(
            "{}/channels/followers?broadcaster_id={}&user_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&u_info.id)
        );
        #[derive(Deserialize)]
        struct FRow {
            #[serde(default)]
            user_id: String,
            #[serde(default)]
            user_login: String,
            #[serde(default)]
            user_name: String,
            #[serde(default)]
            followed_at: String,
        }
        #[derive(Deserialize)]
        struct FResp {
            #[serde(default)]
            data: Vec<FRow>,
        }
        let page: FResp = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
        let Some(row) = page.data.into_iter().next() else {
            return Ok(FollowAgeInfo {
                following: false,
                user_id: u_info.id,
                user_login: u_info.login,
                user_name: u_info.display_name,
                followed_at: None,
            });
        };
        let followed_at = DateTime::parse_from_rfc3339(row.followed_at.trim())
            .ok()
            .map(|dt| dt.with_timezone(&Utc));
        Ok(FollowAgeInfo {
            following: true,
            user_id: if row.user_id.trim().is_empty() {
                u_info.id
            } else {
                row.user_id.trim().to_string()
            },
            user_login: if row.user_login.trim().is_empty() {
                u_info.login
            } else {
                row.user_login.trim().to_string()
            },
            user_name: if row.user_name.trim().is_empty() {
                u_info.display_name
            } else {
                row.user_name.trim().to_string()
            },
            followed_at,
        })
    }

    async fn do_helix_json_raw(
        &self,
        hctx: &HelixContext,
        method: Method,
        full_url: &str,
        payload: Option<&Value>,
    ) -> Result<u16, TwitchError> {
        let (resp, _) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                let mut rb = hctx
                    .http_client
                    .request(method.clone(), full_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id);
                if let Some(p) = payload {
                    rb = rb.json(p);
                }
                rb
            })
            .await?;
        let status = resp.status();
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            return Err(TwitchError::ApiStatus {
                context: format!("twitch helix {method} {full_url}"),
                status: status.as_u16(),
                body: truncate_512(&body),
            });
        }
        Ok(status.as_u16())
    }

    async fn do_helix_json<T: DeserializeOwned>(
        &self,
        hctx: &HelixContext,
        method: Method,
        full_url: &str,
        payload: Option<&Value>,
    ) -> Result<T, TwitchError> {
        let (resp, _) =
            do_helix_request_with_retry(&hctx.http_client, Some(&hctx.oauth), &hctx.token, |tok| {
                let mut rb = hctx
                    .http_client
                    .request(method.clone(), full_url)
                    .bearer_auth(tok)
                    .header("Client-Id", &hctx.client_id);
                if let Some(p) = payload {
                    rb = rb.json(p);
                }
                rb
            })
            .await?;
        let status = resp.status();
        if !status.is_success() {
            let body = resp.text().await.unwrap_or_default();
            return Err(TwitchError::ApiStatus {
                context: format!("twitch helix {method} {full_url}"),
                status: status.as_u16(),
                body: truncate_512(&body),
            });
        }
        Ok(resp.json::<T>().await?)
    }

    /// Creates a Twitch poll via Helix `POST /polls` and returns the poll ID.
    pub async fn create_poll(
        &self,
        title: &str,
        choices: &[String],
        duration_sec: i32,
        channel_points_per_vote: i32,
    ) -> Result<String, TwitchError> {
        let clean_title = title.trim();
        if clean_title.is_empty() {
            return Err(TwitchError::InvalidInput("poll title is required".into()));
        }
        let clean_choices: Vec<Value> = choices
            .iter()
            .filter_map(|c| {
                let t = c.trim();
                (!t.is_empty()).then(|| json!({ "title": t }))
            })
            .collect();
        if clean_choices.len() < 2 || clean_choices.len() > 5 {
            return Err(TwitchError::InvalidInput(format!(
                "twitch polls require 2..5 choices (got {})",
                clean_choices.len()
            )));
        }
        let dur = duration_sec.clamp(15, 1800);
        let hctx = self.resolve_mod_context().await?;
        let mut payload = serde_json::Map::new();
        payload.insert("broadcaster_id".into(), json!(hctx.broadcaster_id));
        payload.insert("title".into(), json!(clean_title));
        payload.insert("choices".into(), Value::Array(clean_choices));
        payload.insert("duration".into(), json!(dur));
        if channel_points_per_vote > 0 {
            payload.insert("channel_points_voting_enabled".into(), json!(true));
            payload.insert(
                "channel_points_per_vote".into(),
                json!(channel_points_per_vote),
            );
        }
        #[derive(Deserialize)]
        struct IdRow {
            #[serde(default)]
            id: String,
        }
        #[derive(Deserialize)]
        struct Resp {
            #[serde(default)]
            data: Vec<IdRow>,
        }
        let url = format!("{}/polls", hctx.helix_base);
        let parsed: Resp = self
            .do_helix_json(&hctx, Method::POST, &url, Some(&Value::Object(payload)))
            .await?;
        parsed
            .data
            .into_iter()
            .next()
            .map(|r| r.id.trim().to_string())
            .ok_or_else(|| TwitchError::Other("twitch create poll returned empty data".into()))
    }

    /// Terminates or archives a Twitch poll via Helix `PATCH /polls`.
    pub async fn end_poll(&self, poll_id: &str, status: &str) -> Result<(), TwitchError> {
        let clean_id = poll_id.trim();
        if clean_id.is_empty() {
            return Err(TwitchError::InvalidInput("poll ID is required".into()));
        }
        let norm_status = if status.trim().eq_ignore_ascii_case("ARCHIVED") {
            "ARCHIVED"
        } else {
            "TERMINATED"
        };
        let hctx = self.resolve_mod_context().await?;
        let url = format!("{}/polls", hctx.helix_base);
        self.do_helix_json_raw(
            &hctx,
            Method::PATCH,
            &url,
            Some(&json!({
                "broadcaster_id": hctx.broadcaster_id,
                "id": clean_id,
                "status": norm_status,
            })),
        )
        .await
        .map(|_| ())
    }

    /// Creates a Twitch prediction via Helix `POST /predictions` and returns its ID.
    pub async fn create_prediction(
        &self,
        title: &str,
        outcomes: &[String],
        prediction_window_sec: i32,
    ) -> Result<String, TwitchError> {
        let clean_title = title.trim();
        if clean_title.is_empty() {
            return Err(TwitchError::InvalidInput(
                "prediction title is required".into(),
            ));
        }
        let clean_outcomes: Vec<Value> = outcomes
            .iter()
            .filter_map(|o| {
                let t = o.trim();
                (!t.is_empty()).then(|| json!({ "title": t }))
            })
            .collect();
        if clean_outcomes.len() < 2 || clean_outcomes.len() > 10 {
            return Err(TwitchError::InvalidInput(format!(
                "twitch predictions require 2..10 outcomes (got {})",
                clean_outcomes.len()
            )));
        }
        let win_sec = prediction_window_sec.clamp(30, 1800);
        let hctx = self.resolve_mod_context().await?;
        let payload = json!({
            "broadcaster_id": hctx.broadcaster_id,
            "title": clean_title,
            "outcomes": clean_outcomes,
            "prediction_window": win_sec,
        });
        #[derive(Deserialize)]
        struct IdRow {
            #[serde(default)]
            id: String,
        }
        #[derive(Deserialize)]
        struct Resp {
            #[serde(default)]
            data: Vec<IdRow>,
        }
        let url = format!("{}/predictions", hctx.helix_base);
        let parsed: Resp = self
            .do_helix_json(&hctx, Method::POST, &url, Some(&payload))
            .await?;
        parsed
            .data
            .into_iter()
            .next()
            .map(|r| r.id.trim().to_string())
            .ok_or_else(|| {
                TwitchError::Other("twitch create prediction returned empty data".into())
            })
    }

    /// Locks, cancels, or resolves a Twitch prediction via Helix `PATCH /predictions`.
    pub async fn end_prediction(
        &self,
        prediction_id: &str,
        status: &str,
        winning_outcome_id: &str,
    ) -> Result<(), TwitchError> {
        let clean_id = prediction_id.trim();
        if clean_id.is_empty() {
            return Err(TwitchError::InvalidInput(
                "prediction ID is required".into(),
            ));
        }
        let norm_status = status.trim().to_ascii_uppercase();
        if !matches!(norm_status.as_str(), "RESOLVED" | "CANCELED" | "LOCKED") {
            return Err(TwitchError::InvalidInput(format!(
                "unsupported twitch prediction status {status:?}"
            )));
        }
        let hctx = self.resolve_mod_context().await?;
        let mut payload = serde_json::Map::new();
        payload.insert("broadcaster_id".into(), json!(hctx.broadcaster_id));
        payload.insert("id".into(), json!(clean_id));
        payload.insert("status".into(), json!(norm_status));
        if norm_status == "RESOLVED" {
            let win_id = winning_outcome_id.trim();
            if win_id.is_empty() {
                return Err(TwitchError::InvalidInput(
                    "winning outcome ID is required when resolving a prediction".into(),
                ));
            }
            payload.insert("winning_outcome_id".into(), json!(win_id));
        }
        let url = format!("{}/predictions", hctx.helix_base);
        self.do_helix_json_raw(&hctx, Method::PATCH, &url, Some(&Value::Object(payload)))
            .await
            .map(|_| ())
    }

    /// Sends a Twitch whisper via Helix `POST /whispers`.
    pub async fn send_whisper_as(
        &self,
        target_user_id: &str,
        target_login: &str,
        message: &str,
        send_as: &str,
    ) -> Result<(), TwitchError> {
        let msg = message.trim();
        if msg.is_empty() {
            return Err(TwitchError::InvalidInput("empty whisper message".into()));
        }
        let mode = normalize_send_as(send_as);
        let send_with = |target_mode: &'static str| {
            let uid = target_user_id.to_string();
            let login = target_login.to_string();
            let msg = msg.to_string();
            let this = self.clone();
            async move {
                let mut hctx = match this.resolve_write_context_as(target_mode).await {
                    Ok(c) => c,
                    Err(e) => return (0u16, false, Err(e)),
                };
                let (to_id, updated_tok) =
                    match this.resolve_twitch_user_id(&hctx, &uid, &login).await {
                        Ok(t) => t,
                        Err(e) => return (0u16, hctx.used_bot, Err(e)),
                    };
                hctx.token = updated_tok;
                let url = format!(
                    "{}/whispers?from_user_id={}&to_user_id={}",
                    hctx.helix_base,
                    urlencode(&hctx.actor_id),
                    urlencode(&to_id)
                );
                match this
                    .do_helix_json_raw(&hctx, Method::POST, &url, Some(&json!({ "message": msg })))
                    .await
                {
                    Ok(s) => (s, hctx.used_bot, Ok(())),
                    Err(e) => {
                        let c = match &e {
                            TwitchError::ApiStatus { status, .. } => *status,
                            _ => 0,
                        };
                        (c, hctx.used_bot, Err(e))
                    }
                }
            }
        };
        let (status, used_bot, mut err) = send_with(mode).await;
        if err.is_err() && mode == "auto" && used_bot && (status == 401 || status == 403) {
            let has_primary = self
                .inner
                .state
                .lock()
                .oauth
                .as_ref()
                .is_some_and(|o| o.has_token());
            if has_primary {
                (_, _, err) = send_with("broadcaster").await;
            }
        }
        err
    }

    /// Sends an official Twitch moderation warning via Helix `POST /moderation/warnings`.
    pub async fn warn_user_as(
        &self,
        target_user_id: &str,
        target_login: &str,
        reason: &str,
        send_as: &str,
    ) -> Result<(), TwitchError> {
        let clean_reason = reason.trim();
        if clean_reason.is_empty() {
            return Err(TwitchError::InvalidInput(
                "warning reason is required".into(),
            ));
        }
        let mode = normalize_send_as(send_as);
        let send_with = |target_mode: &'static str| {
            let uid = target_user_id.to_string();
            let login = target_login.to_string();
            let reason = clean_reason.to_string();
            let this = self.clone();
            async move {
                let mut hctx = match this.resolve_write_context_as(target_mode).await {
                    Ok(c) => c,
                    Err(e) => return (0u16, false, Err(e)),
                };
                let (to_id, updated_tok) =
                    match this.resolve_twitch_user_id(&hctx, &uid, &login).await {
                        Ok(t) => t,
                        Err(e) => return (0u16, hctx.used_bot, Err(e)),
                    };
                hctx.token = updated_tok;
                let url = format!(
                    "{}/moderation/warnings?broadcaster_id={}&moderator_id={}",
                    hctx.helix_base,
                    urlencode(&hctx.broadcaster_id),
                    urlencode(&hctx.actor_id)
                );
                let payload = json!({
                    "data": { "user_id": to_id, "reason": reason }
                });
                match this
                    .do_helix_json_raw(&hctx, Method::POST, &url, Some(&payload))
                    .await
                {
                    Ok(s) => (s, hctx.used_bot, Ok(())),
                    Err(e) => {
                        let c = match &e {
                            TwitchError::ApiStatus { status, .. } => *status,
                            _ => 0,
                        };
                        (c, hctx.used_bot, Err(e))
                    }
                }
            }
        };
        let (status, used_bot, mut err) = send_with(mode).await;
        if err.is_err() && mode == "auto" && used_bot && (status == 401 || status == 403) {
            let has_primary = self
                .inner
                .state
                .lock()
                .oauth
                .as_ref()
                .is_some_and(|o| o.has_token());
            if has_primary {
                (_, _, err) = send_with("broadcaster").await;
            }
        }
        err
    }

    async fn mutate_channel_role(
        &self,
        path: &str,
        method: Method,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(), TwitchError> {
        let mut hctx = self.resolve_mod_context().await?;
        let (target_id, updated_tok) = self
            .resolve_twitch_user_id(&hctx, target_user_id, target_login)
            .await?;
        hctx.token = updated_tok;
        let url = format!(
            "{}{path}?broadcaster_id={}&user_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&target_id)
        );
        self.do_helix_json_raw(&hctx, method, &url, None)
            .await
            .map(|_| ())
    }

    /// Grants Twitch moderator status via Helix `POST /moderation/moderators`.
    pub async fn add_moderator(
        &self,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(), TwitchError> {
        self.mutate_channel_role(
            "/moderation/moderators",
            Method::POST,
            target_user_id,
            target_login,
        )
        .await
    }

    /// Revokes Twitch moderator status via Helix `DELETE /moderation/moderators`.
    pub async fn remove_moderator(
        &self,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(), TwitchError> {
        self.mutate_channel_role(
            "/moderation/moderators",
            Method::DELETE,
            target_user_id,
            target_login,
        )
        .await
    }

    /// Grants Twitch VIP status via Helix `POST /channels/vips`.
    pub async fn add_vip(
        &self,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(), TwitchError> {
        self.mutate_channel_role("/channels/vips", Method::POST, target_user_id, target_login)
            .await
    }

    /// Revokes Twitch VIP status via Helix `DELETE /channels/vips`.
    pub async fn remove_vip(
        &self,
        target_user_id: &str,
        target_login: &str,
    ) -> Result<(), TwitchError> {
        self.mutate_channel_role(
            "/channels/vips",
            Method::DELETE,
            target_user_id,
            target_login,
        )
        .await
    }

    /// Returns all VIP users on the broadcaster's channel via Helix `GET /channels/vips`.
    pub async fn list_vips(&self) -> Result<Vec<UserInfo>, TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let mut out = Vec::new();
        let mut cursor = String::new();
        loop {
            let mut url = format!(
                "{}/channels/vips?broadcaster_id={}&first=100",
                hctx.helix_base,
                urlencode(&hctx.broadcaster_id)
            );
            if !cursor.is_empty() {
                url.push_str(&format!("&after={}", urlencode(&cursor)));
            }
            #[derive(Deserialize)]
            struct Row {
                #[serde(default)]
                user_id: String,
                #[serde(default)]
                user_name: String,
                #[serde(default)]
                user_login: String,
            }
            #[derive(Default, Deserialize)]
            struct Pagination {
                #[serde(default)]
                cursor: String,
            }
            #[derive(Deserialize)]
            struct Page {
                #[serde(default)]
                data: Vec<Row>,
                #[serde(default)]
                pagination: Pagination,
            }
            let page: Page = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
            let count = page.data.len();
            for row in page.data {
                out.push(UserInfo {
                    id: row.user_id.trim().to_string(),
                    login: row.user_login.trim().to_string(),
                    display_name: row.user_name.trim().to_string(),
                    ..Default::default()
                });
            }
            cursor = page.pagination.cursor.trim().to_string();
            if cursor.is_empty() || count == 0 {
                break;
            }
        }
        Ok(out)
    }

    /// Queries Twitch clips via Helix `GET /clips` by broadcaster ID/login or game ID.
    pub async fn get_clips(&self, opts: ClipQueryOptions) -> Result<Vec<ClipInfo>, TwitchError> {
        let mut hctx = self.resolve_mod_context().await?;
        let mut b_id = opts.broadcaster_id.trim().to_string();
        let g_id = opts.game_id.trim().to_string();
        if b_id.is_empty() && !opts.broadcaster_login.trim().is_empty() {
            let (resolved_id, updated_tok) = self
                .resolve_twitch_user_id(&hctx, "", &opts.broadcaster_login)
                .await?;
            hctx.token = updated_tok;
            b_id = resolved_id;
        }
        if b_id.is_empty() && g_id.is_empty() {
            b_id = hctx.broadcaster_id.clone();
        }
        if b_id.is_empty() && g_id.is_empty() {
            return Err(TwitchError::InvalidInput(
                "twitch get_clips requires broadcaster_id or game_id".into(),
            ));
        }

        let mut remaining = opts.first;
        let mut out = Vec::new();
        let mut cursor = String::new();
        loop {
            let page_size = if opts.first > 0 && remaining < 100 {
                remaining
            } else {
                100
            };
            let mut params = vec![("first", page_size.to_string())];
            if !b_id.is_empty() {
                params.push(("broadcaster_id", b_id.clone()));
            } else {
                params.push(("game_id", g_id.clone()));
            }
            if !opts.started_at.is_empty() {
                params.push(("started_at", opts.started_at.clone()));
            }
            if !opts.ended_at.is_empty() {
                params.push(("ended_at", opts.ended_at.clone()));
            }
            if let Some(feat) = opts.is_featured {
                params.push(("is_featured", feat.to_string()));
            }
            if !cursor.is_empty() {
                params.push(("after", cursor.clone()));
            }
            let qs: String = url::form_urlencoded::Serializer::new(String::new())
                .extend_pairs(params.iter().map(|(k, v)| (*k, v.as_str())))
                .finish();
            let url = format!("{}/clips?{qs}", hctx.helix_base);

            #[derive(Default, Deserialize)]
            struct Pagination {
                #[serde(default)]
                cursor: String,
            }
            #[derive(Deserialize)]
            struct Page {
                #[serde(default)]
                data: Vec<ClipInfo>,
                #[serde(default)]
                pagination: Pagination,
            }
            let page: Page = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
            let count = page.data.len();
            for clip in page.data {
                if let Some(feat) = opts.is_featured {
                    if clip.is_featured != feat {
                        continue;
                    }
                }
                out.push(clip);
                if opts.first > 0 && out.len() >= opts.first {
                    return Ok(out);
                }
            }
            if opts.first > 0 {
                remaining = opts.first.saturating_sub(out.len());
            }
            cursor = page.pagination.cursor.trim().to_string();
            if cursor.is_empty() || count == 0 {
                break;
            }
        }
        Ok(out)
    }

    /// Updates title, prompt, cost, background color, cooldown, or caps on a custom reward.
    pub async fn update_custom_reward(
        &self,
        reward_id_or_title: &str,
        upd: CustomRewardUpdate,
    ) -> Result<(), TwitchError> {
        let clean = reward_id_or_title.trim();
        if clean.is_empty() {
            return Err(TwitchError::InvalidInput(
                "reward ID or title is required".into(),
            ));
        }

        let needs_list = upd.cost_additive
            || upd.cooldown_additive
            || upd.max_per_stream_additive
            || upd.max_per_user_additive
            || clean.contains(' ');
        let matched = match self.list_custom_rewards().await {
            Ok(rewards) => rewards.into_iter().find(|r| {
                r.id.trim().eq_ignore_ascii_case(clean)
                    || r.title.trim().eq_ignore_ascii_case(clean)
            }),
            Err(e) if needs_list => return Err(e),
            Err(_) => None,
        };
        let reward_id = matched
            .as_ref()
            .map(|r| r.id.trim())
            .filter(|id| !id.is_empty())
            .unwrap_or(clean)
            .to_string();

        let mut patch = serde_json::Map::new();
        if let Some(ref t) = upd.title {
            patch.insert("title".into(), json!(t));
        }
        if let Some(ref p) = upd.prompt {
            patch.insert("prompt".into(), json!(p));
        }
        if let Some(ref bg) = upd.background_color {
            patch.insert("background_color".into(), json!(bg));
        }
        if let Some(cost) = upd.cost {
            let mut val = cost;
            if upd.cost_additive {
                if let Some(ref m) = matched {
                    val += m.cost;
                }
            }
            patch.insert("cost".into(), json!(val.max(1)));
        }
        if let Some(cd) = upd.global_cooldown_sec {
            let mut val = cd;
            if upd.cooldown_additive {
                if let Some(ref m) = matched {
                    val += m.global_cooldown_setting.global_cooldown_seconds;
                }
            }
            val = val.max(0);
            patch.insert("is_global_cooldown_enabled".into(), json!(val > 0));
            if val > 0 {
                patch.insert("global_cooldown_seconds".into(), json!(val));
            }
        }
        if let Some(mps) = upd.max_per_stream {
            let mut val = mps;
            if upd.max_per_stream_additive {
                if let Some(ref m) = matched {
                    val += m.max_per_stream_setting.max_per_stream;
                }
            }
            val = val.max(0);
            patch.insert("is_max_per_stream_enabled".into(), json!(val > 0));
            if val > 0 {
                patch.insert("max_per_stream".into(), json!(val));
            }
        }
        if let Some(mpu) = upd.max_per_user_per_stream {
            let mut val = mpu;
            if upd.max_per_user_additive {
                if let Some(ref m) = matched {
                    val += m.max_per_user_per_stream_setting.max_per_user_per_stream;
                }
            }
            val = val.max(0);
            patch.insert("is_max_per_user_per_stream_enabled".into(), json!(val > 0));
            if val > 0 {
                patch.insert("max_per_user_per_stream".into(), json!(val));
            }
        }
        if patch.is_empty() {
            return Err(TwitchError::InvalidInput(
                "no custom reward updates specified".into(),
            ));
        }

        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/channel_points/custom_rewards?broadcaster_id={}&id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&reward_id)
        );
        self.do_helix_json_raw(&hctx, Method::PATCH, &url, Some(&Value::Object(patch)))
            .await
            .map(|_| ())
    }

    /// Fetches Twitch team memberships for `target_login_or_id` (or the broadcaster when empty).
    pub async fn get_channel_teams(
        &self,
        target_login_or_id: &str,
    ) -> Result<Vec<TeamInfo>, TwitchError> {
        let mut hctx = self.resolve_mod_context().await?;
        let mut b_id = hctx.broadcaster_id.clone();
        let target = target_login_or_id.trim().trim_start_matches('@').trim();
        if !target.is_empty() {
            if target.bytes().all(|b| b.is_ascii_digit()) {
                b_id = target.to_string();
            } else {
                let (resolved_id, updated_tok) =
                    self.resolve_twitch_user_id(&hctx, "", target).await?;
                hctx.token = updated_tok;
                b_id = resolved_id;
            }
        }
        let url = format!(
            "{}/teams/channel?broadcaster_id={}",
            hctx.helix_base,
            urlencode(&b_id)
        );
        #[derive(Deserialize)]
        struct Resp {
            #[serde(default)]
            data: Vec<TeamInfo>,
        }
        let parsed: Resp = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
        Ok(parsed
            .data
            .into_iter()
            .map(|item| TeamInfo {
                id: item.id.trim().to_string(),
                team_name: item.team_name.trim().to_string(),
                team_display_name: item.team_display_name.trim().to_string(),
            })
            .collect())
    }

    /// Queries the broadcaster's live viewer count via Helix `GET /streams`.
    pub async fn get_stream_viewer_count(&self) -> Result<(i32, bool), TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/streams?user_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id)
        );
        #[derive(Deserialize)]
        struct Row {
            #[serde(default)]
            viewer_count: i32,
        }
        #[derive(Deserialize)]
        struct Resp {
            #[serde(default)]
            data: Vec<Row>,
        }
        let parsed: Resp = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
        match parsed.data.first() {
            Some(row) => Ok((row.viewer_count, true)),
            None => Ok((0, false)),
        }
    }

    /// Queries the broadcaster's total follower count via Helix `GET /channels/followers`.
    pub async fn get_follower_count(&self) -> Result<i32, TwitchError> {
        let hctx = self.resolve_mod_context().await?;
        let url = format!(
            "{}/channels/followers?broadcaster_id={}&first=1",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id)
        );
        #[derive(Deserialize)]
        struct Resp {
            #[serde(default)]
            total: i32,
        }
        let parsed: Resp = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
        Ok(parsed.total)
    }

    /// Lists users currently connected to the broadcaster's chat via Helix `GET /chat/chatters`.
    pub async fn get_chatters(&self, max_count: usize) -> Result<Vec<UserInfo>, TwitchError> {
        let hctx = self.resolve_write_context_as("auto").await?;
        let limit = if max_count == 0 { 100 } else { max_count };
        let mut out = Vec::new();
        let mut cursor = String::new();
        loop {
            let page_size = 100usize.min(limit.saturating_sub(out.len()));
            if page_size == 0 {
                break;
            }
            let mut url = format!(
                "{}/chat/chatters?broadcaster_id={}&moderator_id={}&first={page_size}",
                hctx.helix_base,
                urlencode(&hctx.broadcaster_id),
                urlencode(&hctx.actor_id)
            );
            if !cursor.is_empty() {
                url.push_str(&format!("&after={}", urlencode(&cursor)));
            }
            #[derive(Deserialize)]
            struct Row {
                #[serde(default)]
                user_id: String,
                #[serde(default)]
                user_login: String,
                #[serde(default)]
                user_name: String,
            }
            #[derive(Default, Deserialize)]
            struct Pagination {
                #[serde(default)]
                cursor: String,
            }
            #[derive(Deserialize)]
            struct Page {
                #[serde(default)]
                data: Vec<Row>,
                #[serde(default)]
                pagination: Pagination,
            }
            let page: Page = self.do_helix_json(&hctx, Method::GET, &url, None).await?;
            let count = page.data.len();
            for row in page.data {
                out.push(UserInfo {
                    id: row.user_id.trim().to_string(),
                    login: row.user_login.trim().to_string(),
                    display_name: row.user_name.trim().to_string(),
                    ..Default::default()
                });
                if out.len() >= limit {
                    return Ok(out);
                }
            }
            cursor = page.pagination.cursor.trim().to_string();
            if cursor.is_empty() || count == 0 {
                break;
            }
        }
        Ok(out)
    }

    /// Adds a blocked AutoMod term via Helix `POST /moderation/blocked_terms`.
    pub async fn add_blocked_term(&self, term: &str) -> Result<(), TwitchError> {
        let clean = term.trim();
        if clean.is_empty() {
            return Err(TwitchError::InvalidInput(
                "blocked term text is required".into(),
            ));
        }
        let hctx = self.resolve_write_context_as("auto").await?;
        let url = format!(
            "{}/moderation/blocked_terms?broadcaster_id={}&moderator_id={}",
            hctx.helix_base,
            urlencode(&hctx.broadcaster_id),
            urlencode(&hctx.actor_id)
        );
        self.do_helix_json_raw(&hctx, Method::POST, &url, Some(&json!({ "text": clean })))
            .await
            .map(|_| ())
    }

    /// Adds `tag` to the broadcaster's Twitch channel tags (case-insensitive dedupe, max 10 tags).
    pub async fn add_channel_tag(&self, tag: &str) -> Result<(), TwitchError> {
        let clean = tag.trim();
        if clean.is_empty() {
            return Err(TwitchError::InvalidInput("channel tag is required".into()));
        }
        let hctx = self.resolve_mod_context().await?;
        let (ch_info, found) = self.get_channel_info(&hctx.broadcaster_id, "").await?;
        let mut tags = if found { ch_info.tags } else { Vec::new() };
        if tags.iter().any(|e| e.trim().eq_ignore_ascii_case(clean)) {
            return Ok(());
        }
        if tags.len() >= 10 {
            return Err(TwitchError::InvalidInput(
                "twitch allows at most 10 channel tags".into(),
            ));
        }
        tags.push(clean.to_string());
        self.modify_channel_info("", "", &tags).await
    }

    /// Removes `tag` (case-insensitive) from the broadcaster's Twitch channel tags.
    pub async fn remove_channel_tag(&self, tag: &str) -> Result<(), TwitchError> {
        let clean = tag.trim();
        if clean.is_empty() {
            return Err(TwitchError::InvalidInput("channel tag is required".into()));
        }
        let hctx = self.resolve_mod_context().await?;
        let (ch_info, found) = self.get_channel_info(&hctx.broadcaster_id, "").await?;
        if !found || ch_info.tags.is_empty() {
            return Ok(());
        }
        let before = ch_info.tags.len();
        let updated: Vec<String> = ch_info
            .tags
            .into_iter()
            .filter(|e| !e.trim().eq_ignore_ascii_case(clean))
            .collect();
        if updated.len() == before {
            return Ok(());
        }
        if updated.is_empty() {
            let url = format!(
                "{}/channels?broadcaster_id={}",
                hctx.helix_base,
                urlencode(&hctx.broadcaster_id)
            );
            return self
                .do_helix_json_raw(&hctx, Method::PATCH, &url, Some(&json!({ "tags": [] })))
                .await
                .map(|_| ());
        }
        self.modify_channel_info("", "", &updated).await
    }
}
