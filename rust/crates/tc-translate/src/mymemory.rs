//! MyMemory Free translation provider.
//!
//! Ported from Go `pkg/translate/mymemory.go`.

use std::time::Duration;

use serde::Deserialize;
use url::Url;

use crate::detect::{detect_source_lang, normalize_lang_code};
use crate::error::TranslateError;
use crate::google::sanitize_http_error_body;
use crate::html::html_unescape;
use crate::translator::{Service, TranslateOptions, TranslationResult};

pub(crate) const DEFAULT_MYMEMORY_ENDPOINT: &str = "https://api.mymemory.translated.net/get";

#[derive(Debug, Deserialize)]
struct MyMemoryResponse {
    #[serde(rename = "responseData", default)]
    response_data: MyMemoryResponseData,
    #[serde(rename = "quotaFinished", default)]
    quota_finished: bool,
    #[serde(rename = "responseDetails", default)]
    response_details: String,
    #[serde(rename = "responseStatus", default)]
    response_status: Option<serde_json::Value>,
}

#[derive(Debug, Default, Deserialize)]
struct MyMemoryResponseData {
    #[serde(rename = "translatedText", default)]
    translated_text: String,
}

impl Service {
    pub(crate) async fn translate_mymemory(
        &self,
        text: &str,
        opts: &TranslateOptions,
        timeout: Duration,
    ) -> Result<TranslationResult, TranslateError> {
        let (base_url, client) = self.mymemory_client();
        let base = if base_url.trim().is_empty() {
            DEFAULT_MYMEMORY_ENDPOINT.to_string()
        } else {
            base_url
        };

        let mut src_lang = normalize_lang_code(&opts.source_lang);
        if src_lang.is_empty() || src_lang == "auto" {
            src_lang = detect_source_lang(text, &opts.target_lang);
        }
        if src_lang.is_empty() || src_lang == opts.target_lang {
            return Ok(TranslationResult {
                translated_text: String::new(),
                source_lang: opts.target_lang.clone(),
                ..Default::default()
            });
        }

        let mut u = Url::parse(&base)
            .map_err(|e| TranslateError::other(format!("parse mymemory url: {e}")))?;
        {
            let mut pairs = u.query_pairs_mut();
            pairs.append_pair("q", text);
            pairs.append_pair("langpair", &format!("{src_lang}|{}", opts.target_lang));
            let email = opts.contact_email.trim();
            if !email.is_empty() {
                pairs.append_pair("de", email);
            }
            let key = opts.api_key.trim();
            if !key.is_empty() {
                pairs.append_pair("key", key);
            }
        }

        let mut req = client.get(u).header(
            "User-Agent",
            "TownCrier-TTS/1.0 (https://github.com/mrpoundsign/TownCrier)",
        );
        if !timeout.is_zero() {
            req = req.timeout(timeout);
        }

        let resp = req
            .send()
            .await
            .map_err(|e| TranslateError::other(format!("mymemory request failed: {e}")))?;

        let status = resp.status();
        if !status.is_success() {
            let body = resp.bytes().await.unwrap_or_default();
            let snippet = &body[..body.len().min(512)];
            return Err(TranslateError::other(format!(
                "mymemory HTTP {}: {}",
                status.as_u16(),
                sanitize_http_error_body(snippet)
            )));
        }

        let parsed: MyMemoryResponse = resp
            .json()
            .await
            .map_err(|e| TranslateError::other(format!("decode mymemory response: {e}")))?;

        if parsed.quota_finished {
            return Err(TranslateError::hard_quota_or_auth(
                "daily MyMemory free quota reached (enter your email in Settings -> Translation for 50,000 free chars/day, or configure a Google/DeepL/local provider)",
            ));
        }

        let details = parsed.response_details.trim();
        if !details.is_empty() && !details.eq_ignore_ascii_case("OK") {
            if let Some(status_num) = parsed.response_status.as_ref().and_then(|v| v.as_f64()) {
                let code = status_num as i64;
                if code != 200 {
                    return Err(TranslateError::other(format!(
                        "mymemory error ({code}): {details}"
                    )));
                }
            }
        }

        let translated = html_unescape(&parsed.response_data.translated_text)
            .trim()
            .to_string();
        if translated.is_empty() {
            return Err(TranslateError::other("mymemory returned empty translation"));
        }

        Ok(TranslationResult {
            translated_text: translated,
            source_lang: src_lang,
            ..Default::default()
        })
    }
}
