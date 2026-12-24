//! DeepL API Free/Pro v2 translation provider.
//!
//! Ported from Go `pkg/translate/deepl.go`.

use std::time::Duration;

use serde::{Deserialize, Serialize};

use crate::detect::normalize_lang_code;
use crate::error::TranslateError;
use crate::google::sanitize_http_error_body;
use crate::translator::{Service, TranslateOptions, TranslationResult};

const DEFAULT_DEEPL_FREE_ENDPOINT: &str = "https://api-free.deepl.com/v2/translate";
const DEFAULT_DEEPL_PRO_ENDPOINT: &str = "https://api.deepl.com/v2/translate";

/// Request payload sent to DeepL v2 `/translate`.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DeepLRequest {
    pub text: Vec<String>,
    pub target_lang: String,
}

#[derive(Debug, Default, Deserialize)]
struct DeepLResponse {
    #[serde(default)]
    translations: Vec<DeepLTranslation>,
    #[serde(default)]
    message: String,
}

#[derive(Debug, Default, Deserialize)]
struct DeepLTranslation {
    #[serde(default)]
    detected_source_language: String,
    #[serde(default)]
    text: String,
}

impl Service {
    pub(crate) async fn translate_deepl(
        &self,
        text: &str,
        opts: &TranslateOptions,
        timeout: Duration,
    ) -> Result<TranslationResult, TranslateError> {
        let api_key = opts.api_key.trim();
        if api_key.is_empty() {
            return Err(TranslateError::hard_quota_or_auth(
                "missing DeepL API key (get a free 500,000 chars/month key at deepl.com/pro-api, or switch Provider to MyMemory Free)",
            ));
        }

        let (base_url, client) = self.deepl_client();
        let base = if base_url.trim().is_empty() {
            if api_key.to_lowercase().ends_with(":fx") {
                DEFAULT_DEEPL_FREE_ENDPOINT.to_string()
            } else {
                DEFAULT_DEEPL_PRO_ENDPOINT.to_string()
            }
        } else {
            base_url
        };

        let payload = DeepLRequest {
            text: vec![text.to_string()],
            target_lang: opts.target_lang.trim().to_uppercase(),
        };

        let mut req = client
            .post(base)
            .header("Content-Type", "application/json")
            .header("Authorization", format!("DeepL-Auth-Key {api_key}"))
            .json(&payload);
        if !timeout.is_zero() {
            req = req.timeout(timeout);
        }

        let resp = req
            .send()
            .await
            .map_err(|e| TranslateError::other(format!("deepl request failed: {e}")))?;

        let status = resp.status();
        if !status.is_success() {
            let body = resp.bytes().await.unwrap_or_default();
            let snippet = &body[..body.len().min(512)];
            let api_err = match serde_json::from_slice::<DeepLResponse>(snippet) {
                Ok(parsed) if !parsed.message.trim().is_empty() => format!(
                    "deepl API error (HTTP {}): {}",
                    status.as_u16(),
                    parsed.message.trim()
                ),
                _ => format!(
                    "deepl HTTP {}: {}",
                    status.as_u16(),
                    sanitize_http_error_body(snippet)
                ),
            };
            let code = status.as_u16();
            if code == 401 || code == 403 || code == 456 {
                return Err(TranslateError::hard_quota_or_auth(api_err));
            }
            return Err(TranslateError::other(api_err));
        }

        let parsed: DeepLResponse = resp
            .json()
            .await
            .map_err(|e| TranslateError::other(format!("decode deepl response: {e}")))?;

        let Some(first) = parsed.translations.first() else {
            return Err(TranslateError::other("deepl returned empty translation"));
        };
        let translated = first.text.trim().to_string();
        if translated.is_empty() {
            return Err(TranslateError::other("deepl returned empty translation"));
        }

        Ok(TranslationResult {
            translated_text: translated,
            source_lang: normalize_lang_code(&first.detected_source_language),
            ..Default::default()
        })
    }
}
