//! Twitch Helix cheermote catalog parsing, global fallback resolution, and
//! IRC cheermote token extraction.
//!
//! Ported from Go `pkg/platform/twitch/cheermotes.go`.

use std::collections::HashMap;
use std::time::Duration;

use serde::Deserialize;
use tc_chat::EmoteSpan;
use tracing::warn;

use crate::connector::Connector;
use crate::eventsub::DEFAULT_HELIX_BASE_URL;
use crate::oauth::DEFAULT_TWITCH_PUBLIC_CLIENT_ID;
use crate::TwitchError;

/// Defines a single bit-threshold tier for a Twitch cheermote prefix.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CheermoteTier {
    pub min_bits: i32,
    pub id: String,
    pub color: String,
    pub animated_url: String,
    pub static_url: String,
}

/// Defines a cheermote prefix and its ascending bit tiers.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CheermoteAction {
    pub prefix: String,
    pub tiers: Vec<CheermoteTier>,
}

/// Stores Twitch global and channel-specific cheermote definitions keyed by lowercase prefix.
#[derive(Debug, Clone, Default)]
pub struct CheermoteCatalog {
    actions: HashMap<String, CheermoteAction>,
}

const STANDARD_TWITCH_CHEERMOTES: &[&str] = &[
    "cheer",
    "biblethump",
    "cheerwhal",
    "corgo",
    "uni",
    "showlove",
    "party",
    "seemsgood",
    "pride",
    "kappa",
    "frankerz",
    "heyguys",
    "dansgame",
    "elegiggle",
    "trihard",
    "kreygasm",
    "4head",
    "swiftrage",
    "notlikethis",
    "failfish",
    "vohiyo",
    "pjsalt",
    "mrdestructoid",
    "bday",
    "ripcheer",
    "shamrock",
    "bitboss",
    "streamlabs",
    "muxy",
    "holidaycheer",
    "goal",
    "anon",
];

#[derive(Deserialize)]
struct HelixCheermotesResponse {
    #[serde(default)]
    data: Vec<HelixCheermoteAction>,
}

#[derive(Deserialize)]
struct HelixCheermoteAction {
    #[serde(default)]
    prefix: String,
    #[serde(default)]
    tiers: Vec<HelixCheermoteTier>,
}

#[derive(Deserialize)]
struct HelixCheermoteTier {
    #[serde(default)]
    min_bits: i32,
    #[serde(default)]
    id: String,
    #[serde(default)]
    color: String,
    #[serde(default)]
    images: HelixCheermoteImages,
}

#[derive(Default, Deserialize)]
struct HelixCheermoteImages {
    #[serde(default)]
    dark: HelixCheermoteTheme,
}

#[derive(Default, Deserialize)]
struct HelixCheermoteTheme {
    #[serde(default)]
    animated: HashMap<String, String>,
    #[serde(default)]
    #[serde(rename = "static")]
    static_imgs: HashMap<String, String>,
}

fn pick_cheermote_image_scale(m: &HashMap<String, String>) -> String {
    if m.is_empty() {
        return String::new();
    }
    for scale in ["2", "1", "3", "4"] {
        if let Some(u) = m.get(scale) {
            let trimmed = u.trim();
            if !trimmed.is_empty() {
                return trimmed.to_string();
            }
        }
    }
    let mut keys: Vec<&String> = m.keys().collect();
    keys.sort();
    for k in keys {
        let trimmed = m[k].trim();
        if !trimmed.is_empty() {
            return trimmed.to_string();
        }
    }
    String::new()
}

/// Parses a Twitch Helix `GET /bits/cheermotes` JSON payload into a [`CheermoteCatalog`].
pub fn parse_helix_cheermotes(data: &[u8]) -> Result<CheermoteCatalog, TwitchError> {
    let resp: HelixCheermotesResponse = serde_json::from_slice(data)?;
    let mut actions = HashMap::with_capacity(resp.data.len());
    for item in resp.data {
        let prefix = item.prefix.trim().to_string();
        let lower = prefix.to_ascii_lowercase();
        if lower.is_empty() || item.tiers.is_empty() {
            continue;
        }
        let mut tiers: Vec<CheermoteTier> = item
            .tiers
            .into_iter()
            .map(|t| CheermoteTier {
                min_bits: t.min_bits,
                id: t.id.trim().to_string(),
                color: t.color.trim().to_string(),
                animated_url: pick_cheermote_image_scale(&t.images.dark.animated),
                static_url: pick_cheermote_image_scale(&t.images.dark.static_imgs),
            })
            .collect();
        tiers.sort_by_key(|t| t.min_bits);
        actions.insert(lower, CheermoteAction { prefix, tiers });
    }
    Ok(CheermoteCatalog { actions })
}

pub(crate) fn default_cheermote_tier_and_color(bits: i32) -> (&'static str, &'static str) {
    if bits >= 10000 {
        ("10000", "#f43021")
    } else if bits >= 5000 {
        ("5000", "#0099fe")
    } else if bits >= 1000 {
        ("1000", "#1db2a5")
    } else if bits >= 100 {
        ("100", "#9c3ee8")
    } else {
        ("1", "#979797")
    }
}

impl CheermoteCatalog {
    /// Looks up the animated/static image URL and tier color for a cheermote prefix and bit amount.
    /// Falls back to standard global Twitch cheermote prefixes when missing.
    pub fn resolve(&self, prefix: &str, bits: i32) -> Option<(String, String)> {
        resolve_cheermote(Some(self), prefix, bits)
    }
}

/// Resolves a cheermote URL and hex color from an optional [`CheermoteCatalog`],
/// falling back to Twitch's standard global cheermotes when `catalog` is `None` or lacks the prefix.
pub fn resolve_cheermote(
    catalog: Option<&CheermoteCatalog>,
    prefix: &str,
    bits: i32,
) -> Option<(String, String)> {
    let lower = prefix.trim().to_ascii_lowercase();
    if lower.is_empty() || bits <= 0 {
        return None;
    }

    if let Some(cat) = catalog {
        if let Some(act) = cat.actions.get(&lower) {
            if !act.tiers.is_empty() {
                let mut chosen = &act.tiers[0];
                for t in &act.tiers {
                    if t.min_bits <= bits {
                        chosen = t;
                    } else {
                        break;
                    }
                }
                let u = if !chosen.animated_url.is_empty() {
                    &chosen.animated_url
                } else {
                    &chosen.static_url
                };
                let col = if chosen.color.is_empty() {
                    default_cheermote_tier_and_color(bits).1
                } else {
                    chosen.color.as_str()
                };
                if !u.is_empty() {
                    return Some((u.to_string(), col.to_string()));
                }
            }
        }
    }

    if STANDARD_TWITCH_CHEERMOTES.contains(&lower.as_str()) {
        let (tier_id, col) = default_cheermote_tier_and_color(bits);
        return Some((
            format!("https://d3aqoihi2n8ty8.cloudfront.net/actions/{lower}/dark/animated/{tier_id}/2.gif"),
            col.to_string(),
        ));
    }

    None
}

pub(crate) fn split_cheermote_token(tok: &str) -> Option<(&str, i32)> {
    let bytes = tok.as_bytes();
    if bytes.len() < 2 {
        return None;
    }
    let mut digit_start = bytes.len();
    while digit_start > 0 && bytes[digit_start - 1].is_ascii_digit() {
        digit_start -= 1;
    }
    if digit_start == 0 || digit_start == bytes.len() {
        return None;
    }
    let prefix = &tok[..digit_start];
    let mut has_letter = false;
    for b in prefix.bytes() {
        if b.is_ascii_alphabetic() {
            has_letter = true;
        } else if !b.is_ascii_digit() && b != b'_' {
            return None;
        }
    }
    if !has_letter {
        return None;
    }
    let bits = tok[digit_start..].parse::<i32>().ok()?;
    if bits <= 0 {
        return None;
    }
    Some((prefix, bits))
}

fn overlaps_any_span(start: usize, end: usize, spans: &[EmoteSpan]) -> bool {
    spans.iter().any(|sp| start < sp.end && end > sp.start)
}

/// Scans a Twitch IRC chat message (when `bits > 0`) for cheermote tokens such as
/// `"Cheer100"` or `"Kappa500"`, returning rune-indexed [`EmoteSpan`]s that do not
/// overlap `existing` spans.
pub fn extract_irc_cheermote_spans(
    text: &str,
    existing: &[EmoteSpan],
    catalog: Option<&CheermoteCatalog>,
) -> Vec<EmoteSpan> {
    if text.trim().is_empty() {
        return Vec::new();
    }
    let runes: Vec<char> = text.chars().collect();
    let mut out = Vec::new();
    let mut i = 0;
    while i < runes.len() {
        while i < runes.len() && runes[i].is_whitespace() {
            i += 1;
        }
        if i >= runes.len() {
            break;
        }
        let start = i;
        while i < runes.len() && !runes[i].is_whitespace() {
            i += 1;
        }
        let mut trimmed_end = i;
        while trimmed_end > start && ".,!?;:\"'()[]{}".contains(runes[trimmed_end - 1]) {
            trimmed_end -= 1;
        }
        if trimmed_end <= start {
            continue;
        }
        let tok: String = runes[start..trimmed_end].iter().collect();
        let Some((prefix, bits)) = split_cheermote_token(&tok) else {
            continue;
        };
        if overlaps_any_span(start, trimmed_end, existing) {
            continue;
        }
        let Some((img_url, col)) = resolve_cheermote(catalog, prefix, bits) else {
            continue;
        };
        out.push(EmoteSpan {
            start,
            end: trimmed_end,
            id: format!("cheermote:{}", prefix.to_ascii_lowercase()),
            name: tok,
            owner_id: String::new(),
            url: img_url,
            bits,
            color: col,
        });
    }
    out
}

impl Connector {
    pub(crate) fn cheermote_catalog(&self) -> Option<std::sync::Arc<CheermoteCatalog>> {
        self.inner.state.lock().cheermotes.clone()
    }

    pub(crate) async fn fetch_cheermotes(&self, token: &str, broadcaster_id: &str) {
        let (http_client, helix_base, oauth, channel) = {
            let st = self.inner.state.lock();
            (
                st.http_client.clone(),
                st.helix_base_url.trim_end_matches('/').to_string(),
                st.oauth.clone(),
                st.channel.clone(),
            )
        };

        let Some(oauth) = oauth else {
            return;
        };
        if token.is_empty() {
            return;
        }
        let helix_base = if helix_base.is_empty() {
            DEFAULT_HELIX_BASE_URL.to_string()
        } else {
            helix_base
        };
        let client_id = {
            let cid = oauth.client_id();
            if cid.is_empty() {
                DEFAULT_TWITCH_PUBLIC_CLIENT_ID.to_string()
            } else {
                cid
            }
        };

        let mut req_url = format!("{helix_base}/bits/cheermotes");
        if !broadcaster_id.is_empty() {
            let encoded: String =
                url::form_urlencoded::byte_serialize(broadcaster_id.as_bytes()).collect();
            req_url.push_str(&format!("?broadcaster_id={encoded}"));
        }

        let resp = http_client
            .get(&req_url)
            .bearer_auth(token)
            .header("Client-Id", client_id)
            .timeout(Duration::from_secs(10))
            .send()
            .await;

        let Ok(resp) = resp else {
            return;
        };
        if resp.status() != reqwest::StatusCode::OK {
            return;
        }
        let Ok(bytes) = resp.bytes().await else {
            return;
        };
        const MAX_CHEERMOTE_BYTES: usize = 2 << 20;
        let slice = if bytes.len() > MAX_CHEERMOTE_BYTES {
            &bytes[..MAX_CHEERMOTE_BYTES]
        } else {
            &bytes[..]
        };

        match parse_helix_cheermotes(slice) {
            Ok(cat) => {
                let mut st = self.inner.state.lock();
                if st.channel == channel {
                    st.cheermotes = Some(std::sync::Arc::new(cat));
                }
            }
            Err(e) => {
                warn!("[Twitch] Failed to parse Helix cheermotes: {e}");
            }
        }
    }
}
