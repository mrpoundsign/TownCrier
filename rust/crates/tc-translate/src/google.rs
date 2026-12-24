//! Google Cloud Translation API v2 provider.
//!
//! Ported from Go `pkg/translate/google.go`.

use std::time::Duration;

use serde::{Deserialize, Serialize};

use crate::detect::normalize_lang_code;
use crate::error::TranslateError;
use crate::html::html_unescape;
use crate::translator::{Service, TranslateOptions, TranslationResult};

pub(crate) const DEFAULT_GOOGLE_CLOUD_ENDPOINT: &str =
    "https://translation.googleapis.com/language/translate/v2";

#[derive(Debug, Serialize)]
struct GoogleCloudRequest<'a> {
    q: &'a str,
    target: &'a str,
    format: &'a str,
}

#[derive(Debug, Default, Deserialize)]
struct GoogleCloudResponse {
    #[serde(default)]
    data: GoogleCloudData,
    #[serde(default)]
    error: Option<GoogleCloudError>,
}

#[derive(Debug, Default, Deserialize)]
struct GoogleCloudData {
    #[serde(default)]
    translations: Vec<GoogleCloudTranslation>,
}

#[derive(Debug, Default, Deserialize)]
struct GoogleCloudTranslation {
    #[serde(rename = "translatedText", default)]
    translated_text: String,
    #[serde(rename = "detectedSourceLanguage", default)]
    detected_source_language: String,
}

#[derive(Debug, Deserialize)]
struct GoogleCloudError {
    code: i32,
    message: String,
}

pub(crate) fn sanitize_http_error_body(body: &[u8]) -> String {
    let s = String::from_utf8_lossy(body);
    let trimmed = s.trim();
    if trimmed.is_empty() {
        return "empty response".to_string();
    }
    let lower = trimmed.to_lowercase();
    if lower.contains("<html") || lower.contains("<!doctype") {
        return "remote server returned an HTML error page".to_string();
    }
    if trimmed.len() > 160 {
        let mut end = 160;
        while !trimmed.is_char_boundary(end) {
            end -= 1;
        }
        format!("{}...", &trimmed[..end])
    } else {
        trimmed.to_string()
    }
}

impl Service {
    pub(crate) async fn translate_google(
        &self,
        text: &str,
        opts: &TranslateOptions,
        timeout: Duration,
    ) -> Result<TranslationResult, TranslateError> {
        let api_key = opts.api_key.trim();
        if api_key.is_empty() {
            return Err(TranslateError::hard_quota_or_auth(
                "missing Google Cloud Translation API key (enter a key or switch Provider to MyMemory Free for zero-setup translation)",
            ));
        }
        self.translate_google_cloud_v2(text, &opts.target_lang, api_key, timeout)
            .await
    }

    async fn translate_google_cloud_v2(
        &self,
        text: &str,
        target_lang: &str,
        api_key: &str,
        timeout: Duration,
    ) -> Result<TranslationResult, TranslateError> {
        let (base_url, client) = self.google_client();
        let base = if base_url.trim().is_empty() {
            DEFAULT_GOOGLE_CLOUD_ENDPOINT.to_string()
        } else {
            base_url
        };

        let payload = GoogleCloudRequest {
            q: text,
            target: target_lang,
            format: "text",
        };

        let mut req = client
            .post(base)
            .header("Content-Type", "application/json")
            .header("X-Goog-Api-Key", api_key)
            .json(&payload);
        if !timeout.is_zero() {
            req = req.timeout(timeout);
        }

        let resp = req
            .send()
            .await
            .map_err(|e| TranslateError::other(format!("google cloud request failed: {e}")))?;

        let status = resp.status();
        let body = resp
            .bytes()
            .await
            .map_err(|e| TranslateError::other(format!("read google cloud response: {e}")))?;
        let limited = &body[..body.len().min(8192)];

        let parsed: GoogleCloudResponse = serde_json::from_slice(limited).map_err(|_| {
            TranslateError::other(format!(
                "google cloud HTTP {}: {}",
                status.as_u16(),
                sanitize_http_error_body(limited)
            ))
        })?;

        if let Some(api_err) = parsed.error {
            let msg = format!(
                "google cloud API error {}: {}",
                api_err.code, api_err.message
            );
            if api_err.code == 401 || api_err.code == 403 {
                return Err(TranslateError::hard_quota_or_auth(msg));
            }
            return Err(TranslateError::other(msg));
        }

        if !status.is_success() {
            return Err(TranslateError::other(format!(
                "google cloud HTTP {}",
                status.as_u16()
            )));
        }

        let Some(first) = parsed.data.translations.first() else {
            return Err(TranslateError::other(
                "google cloud returned empty translation",
            ));
        };
        let translated = html_unescape(&first.translated_text).trim().to_string();
        if translated.is_empty() {
            return Err(TranslateError::other(
                "google cloud returned empty translation",
            ));
        }

        Ok(TranslationResult {
            translated_text: translated,
            source_lang: normalize_lang_code(&first.detected_source_language),
            ..Default::default()
        })
    }
}
