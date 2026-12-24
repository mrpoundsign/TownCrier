//! LibreTranslate self-hosted/HTTP translation provider.
//!
//! Ported from Go `pkg/translate/libretranslate.go`.

use std::time::Duration;

use serde::{Deserialize, Serialize};

use crate::detect::normalize_lang_code;
use crate::error::TranslateError;
use crate::translator::{Service, TranslateOptions, TranslationResult, DEFAULT_LIBRETRANSLATE_URL};

/// Request payload sent to LibreTranslate `/translate`.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct LibreTranslateRequest {
    pub q: String,
    pub source: String,
    pub target: String,
    pub format: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub api_key: String,
}

#[derive(Debug, Default, Deserialize)]
struct LibreTranslateResponse {
    #[serde(rename = "translatedText", default)]
    translated_text: String,
    #[serde(rename = "detectedLanguage", default)]
    detected_language: Option<LibreDetectedLanguage>,
    #[serde(default)]
    error: String,
}

#[derive(Debug, Default, Deserialize)]
struct LibreDetectedLanguage {
    #[serde(default)]
    language: String,
}

impl Service {
    pub(crate) async fn translate_libretranslate(
        &self,
        text: &str,
        opts: &TranslateOptions,
        timeout: Duration,
    ) -> Result<TranslationResult, TranslateError> {
        let client = self.http_client();

        let mut endpoint = opts.endpoint_url.trim().to_string();
        if endpoint.is_empty() {
            endpoint = DEFAULT_LIBRETRANSLATE_URL.to_string();
        }
        while endpoint.ends_with('/') {
            endpoint.pop();
        }
        if !endpoint.ends_with("/translate") {
            endpoint.push_str("/translate");
        }

        let payload = LibreTranslateRequest {
            q: text.to_string(),
            source: "auto".to_string(),
            target: opts.target_lang.clone(),
            format: "text".to_string(),
            api_key: opts.api_key.trim().to_string(),
        };

        let mut req = client
            .post(endpoint)
            .header("Content-Type", "application/json")
            .json(&payload);
        if !timeout.is_zero() {
            req = req.timeout(timeout);
        }

        let resp = req
            .send()
            .await
            .map_err(|e| TranslateError::other(format!("libretranslate request failed: {e}")))?;

        let status = resp.status();
        let parsed: LibreTranslateResponse = resp.json().await.map_err(|e| {
            TranslateError::other(format!(
                "decode libretranslate response (HTTP {}): {e}",
                status.as_u16()
            ))
        })?;

        if !parsed.error.is_empty() {
            return Err(TranslateError::other(format!(
                "libretranslate error: {}",
                parsed.error
            )));
        }
        if !status.is_success() {
            return Err(TranslateError::other(format!(
                "libretranslate HTTP {}",
                status.as_u16()
            )));
        }
        let translated = parsed.translated_text.trim().to_string();
        if translated.is_empty() {
            return Err(TranslateError::other(
                "libretranslate returned empty translation",
            ));
        }

        let mut src_lang = opts.source_lang.clone();
        if let Some(det) = parsed.detected_language {
            if !det.language.is_empty() {
                src_lang = normalize_lang_code(&det.language);
            }
        }

        Ok(TranslationResult {
            translated_text: translated,
            source_lang: src_lang,
            ..Default::default()
        })
    }
}
