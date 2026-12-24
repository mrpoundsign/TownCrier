//! Remote TownCrier worker translation provider (via `tc-remote`).
//!
//! Ported from Go `pkg/translate/remote.go`.

use std::time::Duration;

use reqwest::StatusCode;
use tc_remote::{normalize_endpoint, InfoResponse, TranslateRequest, TranslateResponse};

use crate::error::TranslateError;
use crate::translator::{Service, TranslateOptions, TranslationResult, PROVIDER_REMOTE};

impl Service {
    pub(crate) async fn translate_remote(
        &self,
        text: &str,
        opts: &TranslateOptions,
        timeout: Duration,
    ) -> Result<TranslationResult, TranslateError> {
        let endpoint = normalize_endpoint(&opts.endpoint_url)
            .map_err(|e| TranslateError::other(e.to_string()))?;

        let model = opts.model.trim().to_string();
        let req_payload = TranslateRequest {
            text: text.to_string(),
            source_lang: opts.source_lang.clone(),
            target_lang: opts.target_lang.clone(),
            target_langs: Vec::new(),
            model: model.clone(),
            force_translate: opts.force_translate,
        };

        let client = self.http_client();
        let deadline = opts.deadline.or_else(|| {
            if !timeout.is_zero() {
                Some(tokio::time::Instant::now() + timeout)
            } else {
                None
            }
        });

        let url = format!("{endpoint}/v1/translate");
        loop {
            let mut req = client
                .post(&url)
                .header("Content-Type", "application/json")
                .json(&req_payload);
            let tok = opts.api_key.trim();
            if !tok.is_empty() {
                req = req.header("Authorization", format!("Bearer {tok}"));
            }
            if let Some(dl) = deadline {
                let remaining = dl.saturating_duration_since(tokio::time::Instant::now());
                if remaining.is_zero() {
                    return Err(TranslateError::other("remote translate timed out"));
                }
                req = req.timeout(remaining);
            }

            let resp = req.send().await.map_err(|e| {
                TranslateError::other(format!("remote translate request failed: {e}"))
            })?;

            let status = resp.status();
            if status == StatusCode::UNAUTHORIZED {
                return Err(TranslateError::hard_quota_or_auth(
                    "remote translate unauthorized: check auth token",
                ));
            }

            if status == StatusCode::SERVICE_UNAVAILABLE {
                let info = resp.json::<InfoResponse>().await.unwrap_or_default();
                let retry_wait = Duration::from_millis(750);
                if let Some(dl) = deadline {
                    let remaining = dl.saturating_duration_since(tokio::time::Instant::now());
                    if remaining.is_zero() || remaining <= retry_wait {
                        if !remaining.is_zero() {
                            tokio::time::sleep(remaining).await;
                        }
                        let mut busy_model = info.translate_model.trim().to_string();
                        if busy_model.is_empty() {
                            busy_model = model.clone();
                        }
                        if busy_model.is_empty() {
                            busy_model = "server-configured".to_string();
                        }
                        return Err(TranslateError::other(format!(
                            "remote translate model {busy_model:?} busy ({}): deadline exceeded",
                            info.state
                        )));
                    }
                }
                tokio::time::sleep(retry_wait).await;
                continue;
            }

            let raw = resp
                .bytes()
                .await
                .map_err(|e| TranslateError::other(e.to_string()))?;
            let limited = &raw[..raw.len().min(2 << 20)];
            if status != StatusCode::OK {
                return Err(TranslateError::other(format!(
                    "remote translate HTTP {}: {}",
                    status.as_u16(),
                    String::from_utf8_lossy(limited).trim()
                )));
            }

            let out: TranslateResponse = serde_json::from_slice(limited).map_err(|e| {
                TranslateError::other(format!("decode remote translate response: {e}"))
            })?;
            return Ok(TranslationResult {
                translated_text: out.translated_text,
                source_lang: out.source_lang,
                provider: PROVIDER_REMOTE.to_string(),
                ..Default::default()
            });
        }
    }
}
