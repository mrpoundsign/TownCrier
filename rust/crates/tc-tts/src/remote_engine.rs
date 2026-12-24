//! Remote TTS engine delegating synthesis to a `tc_remote::Client`.
//!
//! Ported from Go `pkg/tts/remote_engine.go`.

use std::collections::BTreeSet;
use std::io::Cursor;
use std::time::Duration;

use async_trait::async_trait;
use bytes::Bytes;
use futures_util::StreamExt;
use parking_lot::RwLock;
use reqwest::StatusCode;
use tc_config::{normalize_custom_voice_blends, Config, CustomVoiceBlend};
use tc_remote::{
    blend_content_id, read_pcm_frame, Client, EnsureModelsRequest, InfoResponse, RemoteError,
    SynthesizeRequest, MODEL_KIND_TTS, STATE_READY,
};

use crate::blend::{
    canonical_blend_family, custom_voice_blend_by_id, custom_voice_blends,
    is_custom_blend_voice_id, set_custom_voice_blends,
};
use crate::engine::{AsyncEngine, KOKORO_VOICE_CATALOG};
use crate::error::{Result, TtsError};
use crate::presets::{model_spec_by_id, voice_family, MODEL_KOKORO, MODEL_KOKORO_INTL};

const DEFAULT_REMOTE_TTS_WAIT_TIMEOUT: Duration = Duration::from_secs(5 * 60);
const DEFAULT_REMOTE_TTS_SYNTH_TIMEOUT: Duration = Duration::from_secs(60);

/// Inspects enabled TTS models, custom blends, global rules, platform overrides, event voices,
/// and viewer overrides so a remote worker installs every model family needed by `cfg`.
pub fn collect_required_tts_models(cfg: &Config) -> Vec<String> {
    let mut out = Vec::new();
    let mut seen = BTreeSet::new();

    let mut add_fam = |raw: &str| {
        let mut fam = raw.trim().to_ascii_lowercase();
        if fam.is_empty() {
            return;
        }
        if fam == MODEL_KOKORO_INTL {
            fam = MODEL_KOKORO.to_string();
        }
        if model_spec_by_id(&fam).is_none() {
            return;
        }
        if seen.insert(fam.clone()) {
            out.push(fam);
        }
    };

    for fam in cfg.tts.effective_enabled_models() {
        add_fam(&fam);
    }
    for b in &cfg.tts.custom_blends {
        add_fam(&b.family);
    }
    let mut add_voice = |voice_id: &str| {
        let v = voice_id.trim();
        if !v.is_empty() {
            add_fam(voice_family(v));
        }
    };
    add_voice(&cfg.global_chat_rules.default_voice);
    for p in cfg.platforms.values() {
        add_voice(&p.overrides.default_voice);
        for notif in p.notifications.values() {
            add_voice(&notif.voice);
        }
    }
    for vw in cfg.viewers.values() {
        add_voice(&vw.voice);
    }

    if out.is_empty() {
        vec![MODEL_KOKORO.to_string()]
    } else {
        out
    }
}

pub(crate) fn normalize_desired_tts_models<S: AsRef<str>>(models: &[S]) -> Vec<String> {
    let mut out = Vec::with_capacity(models.len());
    let mut seen = BTreeSet::new();
    for m in models {
        let mut fam = m.as_ref().trim().to_ascii_lowercase();
        if fam == MODEL_KOKORO_INTL {
            fam = MODEL_KOKORO.to_string();
        }
        if fam.is_empty() {
            continue;
        }
        if seen.insert(fam.clone()) {
            out.push(fam);
        }
    }
    out
}

/// Async TTS engine delegating synthesis and blend previews to a [`tc_remote::Client`].
pub struct RemoteEngine {
    client: Client,
    state: RwLock<RemoteEngineState>,
}

struct RemoteEngineState {
    desired_models: Vec<String>,
    closed: bool,
}

impl RemoteEngine {
    /// Wraps an existing `tc_remote::Client` as a `RemoteEngine`.
    pub fn new<S: AsRef<str>>(client: Client, desired_models: &[S]) -> Result<Self> {
        Ok(Self {
            client,
            state: RwLock::new(RemoteEngineState {
                desired_models: normalize_desired_tts_models(desired_models),
                closed: false,
            }),
        })
    }

    /// Returns a reference to the underlying `tc_remote::Client`.
    pub fn client(&self) -> &Client {
        &self.client
    }

    /// Detaches the `RemoteEngine` without closing the shared `Client`.
    pub fn close(&self) -> Result<()> {
        self.state.write().closed = true;
        Ok(())
    }

    /// Updates the list of TTS model families advertised/synced by this engine.
    pub fn set_desired_models<S: AsRef<str>>(&self, models: &[S]) {
        self.state.write().desired_models = normalize_desired_tts_models(models);
    }

    /// Returns a copy of the configured TTS model families for this engine.
    pub fn desired_models(&self) -> Vec<String> {
        self.state.read().desired_models.clone()
    }

    /// Returns the TTS model families loaded on the remote server, or desired models if still connecting.
    pub fn loaded_families(&self) -> Vec<String> {
        let info = self.client.info();
        if !info.loaded_families.is_empty() {
            info.loaded_families
        } else {
            self.desired_models()
        }
    }

    /// Updates the global blend registry and pushes updated blends to the remote server.
    pub async fn sync_custom_blends(&self, blends: &[CustomVoiceBlend]) -> Result<()> {
        set_custom_voice_blends(blends);
        self.push_custom_blends(&custom_voice_blends()).await
    }

    /// Sends custom voice blends to the remote server without modifying the local global blend
    /// registry (preserving `ensure_stt` and `ensure_translate`).
    pub async fn push_custom_blends(&self, blends: &[CustomVoiceBlend]) -> Result<()> {
        if !self.client.connected() {
            return Ok(());
        }
        let desired = self.client.desired_models();
        let req = EnsureModelsRequest {
            tts_models: self.desired_models(),
            ensure_stt: desired.ensure_stt,
            stt_models: desired.stt_models,
            ensure_translate: desired.ensure_translate,
            translate_models: desired.translate_models,
            custom_blends: normalize_custom_voice_blends(blends),
        };
        tokio::time::timeout(Duration::from_secs(5), self.client.ensure_models(req))
            .await
            .map_err(|_| TtsError::Remote(RemoteError::Timeout))??;
        Ok(())
    }

    /// Synthesizes a transient unsaved custom blend preview on the remote worker.
    pub async fn synthesize_blend_preview(
        &self,
        draft: &CustomVoiceBlend,
        text: &str,
        speed: f32,
    ) -> Result<(Vec<f32>, u32)> {
        if self.state.read().closed {
            return Err(TtsError::EngineClosed);
        }
        let mut cp = draft.clone();
        let fam = {
            let cf = canonical_blend_family(&cp.family);
            if cf.is_empty() {
                cp.family = MODEL_KOKORO.to_string();
                MODEL_KOKORO.to_string()
            } else {
                cf.to_string()
            }
        };
        let req_payload = SynthesizeRequest {
            text: text.to_string(),
            voice_id: blend_content_id(&cp),
            speed,
            stream: false,
            blend: Some(cp),
        };
        let resp = self.open_synthesize(&req_payload, &fam).await?;
        let body = resp.bytes().await?;
        match read_pcm_frame(&mut body.as_ref()) {
            Ok(Some((samples, sr))) => Ok((samples, sr)),
            Ok(None) => Err(TtsError::SynthesisFailed),
            Err(e) => Err(TtsError::Remote(e)),
        }
    }

    fn build_request(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        stream: bool,
    ) -> (SynthesizeRequest, String) {
        let mut req = SynthesizeRequest {
            text: text.to_string(),
            voice_id: voice_id.to_string(),
            speed,
            stream,
            blend: None,
        };
        let mut fam = voice_family(voice_id).to_string();
        if fam == MODEL_KOKORO_INTL {
            fam = MODEL_KOKORO.to_string();
        }
        if is_custom_blend_voice_id(voice_id) {
            if let Some(b) = custom_voice_blend_by_id(voice_id) {
                req.voice_id = blend_content_id(&b);
                fam = canonical_blend_family(&b.family).to_string();
                req.blend = Some(b);
            }
        }
        (req, fam)
    }

    async fn open_synthesize(
        &self,
        req_payload: &SynthesizeRequest,
        family: &str,
    ) -> Result<reqwest::Response> {
        let body_bytes = Bytes::from(serde_json::to_vec(req_payload)?);
        let total_timeout = DEFAULT_REMOTE_TTS_SYNTH_TIMEOUT + DEFAULT_REMOTE_TTS_WAIT_TIMEOUT;

        for attempt in 0..2 {
            let resp = tokio::time::timeout(
                total_timeout,
                self.client.do_stream_request(
                    reqwest::Method::POST,
                    "/v1/tts/synthesize",
                    Some(body_bytes.clone()),
                    Some("application/json"),
                    &[],
                ),
            )
            .await
            .map_err(|_| TtsError::Remote(RemoteError::Timeout))??;

            let status = resp.status();
            if status == StatusCode::SERVICE_UNAVAILABLE {
                let raw = resp.bytes().await.unwrap_or_default();
                let info: InfoResponse =
                    serde_json::from_slice(&raw[..raw.len().min(4 << 20)]).unwrap_or_default();
                if !info.state.is_empty() {
                    self.client.update_info_from_response(info.clone());
                }
                if attempt == 0 {
                    self.client
                        .wait_for_model(MODEL_KIND_TTS, family, DEFAULT_REMOTE_TTS_WAIT_TIMEOUT)
                        .await?;
                    continue;
                }
                return Err(TtsError::Remote(RemoteError::ModelNotReady));
            }

            if !status.is_success() {
                let raw = resp.bytes().await.unwrap_or_default();
                let body = String::from_utf8_lossy(&raw[..raw.len().min(4096)])
                    .trim()
                    .to_string();
                return Err(TtsError::RemoteHttp {
                    status: status.as_u16(),
                    body,
                });
            }

            return Ok(resp);
        }

        Err(TtsError::Invalid(
            "remote TTS synthesis failed after waiting for model".to_string(),
        ))
    }
}

#[async_trait]
impl AsyncEngine for RemoteEngine {
    async fn synthesize(&self, text: &str, voice_id: &str, speed: f32) -> Result<(Vec<f32>, u32)> {
        if self.state.read().closed {
            return Err(TtsError::EngineClosed);
        }
        let (req_payload, fam) = self.build_request(text, voice_id, speed, false);
        let resp = self.open_synthesize(&req_payload, &fam).await?;
        let body = resp.bytes().await?;
        match read_pcm_frame(&mut body.as_ref()) {
            Ok(Some((samples, sr))) => Ok((samples, sr)),
            Ok(None) => Err(TtsError::SynthesisFailed),
            Err(e) => Err(TtsError::Remote(e)),
        }
    }

    async fn synthesize_stream(
        &self,
        text: &str,
        voice_id: &str,
        speed: f32,
        on_chunk: &mut (dyn for<'a> FnMut(&'a [f32], u32) -> bool + Send),
    ) -> Result<()> {
        if self.state.read().closed {
            return Err(TtsError::EngineClosed);
        }
        let (req_payload, fam) = self.build_request(text, voice_id, speed, true);
        let resp = self.open_synthesize(&req_payload, &fam).await?;

        let mut stream = resp.bytes_stream();
        let mut buf: Vec<u8> = Vec::new();
        while let Some(chunk_res) = stream.next().await {
            let chunk = chunk_res?;
            buf.extend_from_slice(&chunk);

            // Try draining complete length-prefixed PCM frames as they arrive.
            // Wire format: [4B u32LE sampleRate][4B u32LE numSamples][f32LE * numSamples bytes].
            loop {
                if buf.len() < 8 {
                    break;
                }
                let num_samples = u32::from_le_bytes(buf[4..8].try_into().unwrap()) as usize;
                if num_samples > tc_remote::MAX_PCM_FRAME_SAMPLES {
                    return Err(TtsError::Remote(RemoteError::InvalidFrame(format!(
                        "invalid pcm frame sample count: {num_samples}"
                    ))));
                }
                let byte_len = num_samples.checked_mul(4).ok_or_else(|| {
                    TtsError::Remote(RemoteError::InvalidFrame("pcm frame size overflow".into()))
                })?;
                let frame_len = 8 + byte_len;
                if buf.len() < frame_len {
                    break;
                }
                let mut cursor = Cursor::new(&buf[..frame_len]);
                let parsed = read_pcm_frame(&mut cursor)?;
                buf.drain(..frame_len);
                if let Some((samples, sr)) = parsed {
                    if !samples.is_empty() && !on_chunk(&samples, sr) {
                        return Ok(());
                    }
                }
            }
        }
        if !buf.is_empty() {
            if let Some((samples, sr)) = read_pcm_frame(&mut buf.as_slice())? {
                if !samples.is_empty() {
                    let _ = on_chunk(&samples, sr);
                }
            }
        }
        Ok(())
    }

    fn voices(&self) -> Vec<String> {
        let mut seen = BTreeSet::new();
        let mut out = Vec::new();

        let info = self.client.info();
        for v in info.voices {
            if !v.is_empty() && seen.insert(v.clone()) {
                out.push(v);
            }
        }
        for fam in self.desired_models() {
            if let Some(spec) = model_spec_by_id(&fam) {
                for v in spec.voices {
                    let id = v.id.to_string();
                    if !id.is_empty() && seen.insert(id.clone()) {
                        out.push(id);
                    }
                }
            }
        }
        for b in custom_voice_blends() {
            if !b.id.is_empty() && seen.insert(b.id.clone()) {
                out.push(b.id);
            }
        }
        if out.is_empty() {
            for v in KOKORO_VOICE_CATALOG {
                let id = v.id.to_string();
                if !id.is_empty() && seen.insert(id.clone()) {
                    out.push(id);
                }
            }
        }
        out
    }

    fn num_speakers(&self) -> usize {
        let n = self.client.info().num_speakers;
        if n > 0 {
            n as usize
        } else {
            54
        }
    }

    fn provider(&self) -> String {
        let ep = self.client.endpoint();
        let host = ep
            .strip_prefix("http://")
            .or_else(|| ep.strip_prefix("https://"))
            .unwrap_or(ep);
        let (conn, info, _) = self.client.status();
        if !conn {
            return format!("Remote ({host} — Offline)");
        }
        if info.state != STATE_READY {
            return format!("Remote ({host} — {})", info.state);
        }
        if !info.provider.is_empty() {
            return format!("Remote ({host} — {})", info.provider);
        }
        format!("Remote ({host})")
    }

    fn close(&self) -> Result<()> {
        self.state.write().closed = true;
        Ok(())
    }
}
