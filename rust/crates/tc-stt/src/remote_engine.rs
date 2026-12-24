//! Remote STT engine delegating transcription to a `tc_remote::Client`.
//!
//! Ported from Go `pkg/stt/remote_engine.go`.

use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use async_trait::async_trait;
use bytes::Bytes;
use reqwest::{Method, StatusCode};
use tc_remote::{
    encode_pcm16le, model_key, Client, InfoResponse, RemoteError, SttTranscribeResponse,
    MODEL_KIND_STT, MODEL_STATUS_READY,
};

use crate::engine::{
    normalize_model_family, normalize_spoken_lang, Engine, TranscribeOptions, Transcript,
    DEFAULT_SAMPLE_RATE,
};
use crate::error::{Result, SttError};
use crate::prompt::sanitize_prompt;

const DEFAULT_REMOTE_STT_WAIT_TIMEOUT: Duration = Duration::from_secs(5 * 60);
const DEFAULT_REMOTE_STT_DECODE_TIMEOUT: Duration = Duration::from_secs(45);

fn base64_encode_std(input: &[u8]) -> String {
    const TABLE: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(input.len().div_ceil(3) * 4);
    for chunk in input.chunks(3) {
        let b0 = chunk[0] as u32;
        let b1 = if chunk.len() > 1 { chunk[1] as u32 } else { 0 };
        let b2 = if chunk.len() > 2 { chunk[2] as u32 } else { 0 };
        let triple = (b0 << 16) | (b1 << 8) | b2;
        out.push(TABLE[((triple >> 18) & 0x3F) as usize] as char);
        out.push(TABLE[((triple >> 12) & 0x3F) as usize] as char);
        if chunk.len() > 1 {
            out.push(TABLE[((triple >> 6) & 0x3F) as usize] as char);
        } else {
            out.push('=');
        }
        if chunk.len() > 2 {
            out.push(TABLE[(triple & 0x3F) as usize] as char);
        } else {
            out.push('=');
        }
    }
    out
}

/// Implements [`Engine`] by sending Silero-VAD-segmented PCM16LE audio to a
/// `tc_remote::Client` (`POST /v1/stt/transcribe`).
pub struct RemoteEngine {
    client: Client,
    family: String,
    closed: AtomicBool,
}

impl RemoteEngine {
    /// Creates a remote STT engine targeting the specified Whisper model family.
    pub fn new(client: Client, family: &str) -> Result<Self> {
        Ok(Self {
            client,
            family: normalize_model_family(family).to_string(),
            closed: AtomicBool::new(false),
        })
    }

    /// Returns a reference to the underlying `tc_remote::Client`.
    pub fn client(&self) -> &Client {
        &self.client
    }

    fn effective_family(&self, info: &InfoResponse) -> String {
        let srv_model = info.stt_model.trim();
        if !srv_model.is_empty() {
            normalize_model_family(srv_model).to_string()
        } else {
            self.family.clone()
        }
    }
}

#[async_trait]
impl Engine for RemoteEngine {
    async fn transcribe(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
    ) -> Result<Transcript> {
        self.transcribe_with_options(
            samples,
            sample_rate,
            spoken_langs,
            &TranscribeOptions::default(),
        )
        .await
    }

    async fn transcribe_with_options(
        &self,
        samples: &[f32],
        sample_rate: u32,
        spoken_langs: &[String],
        opts: &TranscribeOptions,
    ) -> Result<Transcript> {
        if self.closed.load(Ordering::SeqCst) {
            return Err(SttError::EngineClosed);
        }
        if samples.is_empty() {
            return Ok(Transcript::default());
        }
        let sr = if sample_rate == 0 {
            DEFAULT_SAMPLE_RATE
        } else {
            sample_rate
        };

        let pcm_bytes = Bytes::from(encode_pcm16le(samples));
        let sr_str = sr.to_string();
        let langs_str = spoken_langs.join(",");
        let prompt_b64 = {
            let p = sanitize_prompt(&opts.prompt);
            if p.is_empty() {
                None
            } else {
                Some(base64_encode_std(p.as_bytes()))
            }
        };

        let mut headers: Vec<(&str, &str)> = vec![
            ("X-TownCrier-STT-Model", self.family.as_str()),
            ("X-TownCrier-Sample-Rate", sr_str.as_str()),
            ("X-TownCrier-Audio-Format", "pcm16le"),
        ];
        if !langs_str.is_empty() {
            headers.push(("X-TownCrier-Spoken-Langs", langs_str.as_str()));
        }
        if let Some(ref b64) = prompt_b64 {
            headers.push(("X-TownCrier-STT-Prompt-B64", b64.as_str()));
        }

        let total_timeout = DEFAULT_REMOTE_STT_DECODE_TIMEOUT + DEFAULT_REMOTE_STT_WAIT_TIMEOUT;
        let result = tokio::time::timeout(total_timeout, async {
            for attempt in 0..2 {
                let resp = self
                    .client
                    .do_stream_request(
                        Method::POST,
                        "/v1/stt/transcribe",
                        Some(pcm_bytes.clone()),
                        Some("application/octet-stream"),
                        &headers,
                    )
                    .await?;

                let status = resp.status();
                if status == StatusCode::SERVICE_UNAVAILABLE {
                    let body = resp.bytes().await.unwrap_or_default();
                    let info: InfoResponse = serde_json::from_slice(&body).unwrap_or_default();
                    if !info.state.is_empty() {
                        self.client.update_info_from_response(info.clone());
                    }
                    let target_fam = self.effective_family(&info);
                    if attempt == 0 {
                        self.client
                            .wait_for_model(
                                MODEL_KIND_STT,
                                &target_fam,
                                DEFAULT_REMOTE_STT_WAIT_TIMEOUT,
                            )
                            .await?;
                        continue;
                    }
                    return Err(SttError::Remote(RemoteError::ModelNotReady));
                }

                if !status.is_success() {
                    let err_bytes = resp.bytes().await.unwrap_or_default();
                    let err_str = String::from_utf8_lossy(&err_bytes[..err_bytes.len().min(4096)])
                        .trim()
                        .to_string();
                    return Err(SttError::Http(format!(
                        "remote STT HTTP {}: {err_str}",
                        status.as_u16()
                    )));
                }

                let body = resp
                    .bytes()
                    .await
                    .map_err(|e| SttError::Http(format!("read remote STT response: {e}")))?;
                let out: SttTranscribeResponse = serde_json::from_slice(&body)?;
                let audio_dur = if out.audio_duration_ms > 0 {
                    Duration::from_millis(out.audio_duration_ms as u64)
                } else {
                    Duration::from_secs_f64(samples.len() as f64 / sr as f64)
                };
                return Ok(Transcript {
                    text: out.text,
                    raw_text: out.raw_text,
                    detected_lang: normalize_spoken_lang(&out.detected_lang).to_string(),
                    audio_duration: audio_dur,
                    latency: Duration::from_millis(out.latency_ms.max(0) as u64),
                });
            }

            Err(SttError::TranscribeFailed(
                "remote STT retries exhausted".to_string(),
            ))
        })
        .await;

        match result {
            Ok(inner) => inner,
            Err(_) => Err(SttError::Remote(RemoteError::Timeout)),
        }
    }

    fn model_family(&self) -> &str {
        &self.family
    }

    fn provider(&self) -> String {
        let endpoint = self.client.endpoint();
        let host = endpoint
            .strip_prefix("http://")
            .or_else(|| endpoint.strip_prefix("https://"))
            .unwrap_or(endpoint);
        let (conn, info, _) = self.client.status();
        if !conn {
            return format!("Remote ({host} — Offline)");
        }
        let target_fam = self.effective_family(&info);
        if let Some(st) = info.models.get(&model_key(MODEL_KIND_STT, &target_fam)) {
            if st.status != MODEL_STATUS_READY {
                return format!("Remote ({host} — {} {}%)", st.status, st.progress_pct);
            }
            if !st.provider.is_empty() {
                return format!("Remote ({host} — {})", st.provider);
            }
        }
        format!("Remote ({host})")
    }

    fn set_idle_timeout(&self, _d: Duration) {}

    fn close(&self) -> Result<()> {
        self.closed.store(true, Ordering::SeqCst);
        Ok(())
    }
}
