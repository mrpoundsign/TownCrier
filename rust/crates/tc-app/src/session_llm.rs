//! Plugin LLM chat RPC routing (remote worker first, then local Ollama fallback
//! with auth-scheme safety, cross-origin redirect rejection, and serialization semaphore).
//!
//! Ported from Go `internal/app/session_llm.go`.

use std::net::IpAddr;
use std::time::{Duration, Instant};

use reqwest::redirect::Policy;
use reqwest::Url;
use serde::{Deserialize, Serialize};
use tc_config::{
    normalize_translation_provider, TranslationConfig, DEFAULT_OLLAMA_MODEL,
    TRANSLATION_PROVIDER_OLLAMA,
};
use tc_proto::plugin::v1::{LlmChatRequest, LlmChatResponse, LlmPriority};
use tc_remote::{
    LlmChatMessage, LlmChatRequest as RemoteLlmChatRequest,
    LlmChatResponse as RemoteLlmChatResponse,
};

use crate::session::Session;

const ERR_OLLAMA_EMPTY_THINK_CONTENT: &str = "ollama exhausted context while thinking";

impl Session {
    pub async fn handle_plugin_llm_chat(
        &self,
        req: &LlmChatRequest,
    ) -> Result<LlmChatResponse, String> {
        if req.messages.is_empty() {
            return Err("llm_chat requires at least one message".to_string());
        }
        let msgs: Vec<LlmChatMessage> = req
            .messages
            .iter()
            .map(|m| LlmChatMessage {
                role: m.role.clone(),
                content: m.content.clone(),
            })
            .collect();

        let priority = if req.priority == LlmPriority::Normal as i32 {
            "normal".to_string()
        } else {
            "low".to_string()
        };

        let remote_req = RemoteLlmChatRequest {
            messages: msgs,
            num_ctx: req.num_ctx,
            temperature: req.has_temperature.then_some(req.temperature),
            think: req.think,
            format_json: req.format_json,
            format_schema: {
                let s = req.format_schema_json.trim();
                if s.is_empty() {
                    None
                } else {
                    serde_json::from_str(s).ok()
                }
            },
            priority,
        };

        if let Some(cli) = self.remote_client() {
            if cli.connected() && cli.info().capabilities.llm {
                let res = cli
                    .llm_chat(remote_req, Duration::from_secs(60))
                    .await
                    .map_err(|e| e.to_string())?;
                return Ok(LlmChatResponse {
                    content: res.content,
                    model: res.model,
                    provider: res.provider,
                    prompt_tokens: res.prompt_tokens as i32,
                    eval_tokens: res.eval_tokens as i32,
                    latency_ms: res.latency_ms,
                });
            }
        }

        let tr_cfg = self.config_snapshot().translation.clone();
        let (ollama_url, cfg_model) = resolve_local_ollama_config(&tr_cfg);
        if ollama_url.is_empty() {
            return Err(
                "no remote LLM worker connected and no enabled Ollama provider configured in Translation settings"
                    .to_string(),
            );
        }
        let model = if cfg_model.is_empty() {
            DEFAULT_OLLAMA_MODEL.to_string()
        } else {
            cfg_model
        };
        let api_key = self.translation_provider_api_key(TRANSLATION_PROVIDER_OLLAMA);

        let _permit = self
            .inner
            .plugin_llm_sem
            .acquire()
            .await
            .map_err(|e| e.to_string())?;

        let res = call_local_ollama_chat(&ollama_url, &model, &api_key, &remote_req).await?;
        Ok(LlmChatResponse {
            content: res.content,
            model: res.model,
            provider: res.provider,
            prompt_tokens: res.prompt_tokens as i32,
            eval_tokens: res.eval_tokens as i32,
            latency_ms: res.latency_ms,
        })
    }

    #[allow(dead_code)]
    pub(crate) async fn acquire_plugin_llm_slot_with_timeout(
        &self,
        timeout: Duration,
    ) -> Result<tokio::sync::OwnedSemaphorePermit, String> {
        tokio::time::timeout(timeout, self.inner.plugin_llm_sem.clone().acquire_owned())
            .await
            .map_err(|_| "context deadline exceeded".to_string())?
            .map_err(|e| e.to_string())
    }
}

pub(crate) fn resolve_local_ollama_config(tr_cfg: &TranslationConfig) -> (String, String) {
    for entry in &tr_cfg.providers {
        if !entry.enabled
            || normalize_translation_provider(&entry.provider) != TRANSLATION_PROVIDER_OLLAMA
        {
            continue;
        }
        let u = entry.endpoint_url.trim().trim_end_matches('/');
        if !u.is_empty() {
            return (u.to_string(), entry.model.trim().to_string());
        }
    }
    if tr_cfg.providers.is_empty()
        && tr_cfg.enabled
        && normalize_translation_provider(&tr_cfg.provider) == TRANSLATION_PROVIDER_OLLAMA
    {
        let u = tr_cfg.endpoint_url.trim().trim_end_matches('/');
        if !u.is_empty() {
            return (u.to_string(), tr_cfg.model.trim().to_string());
        }
    }
    (String::new(), String::new())
}

/// Normalizes an Ollama base URL or OpenAI-compatible chat URL to the native `/api/chat` endpoint.
pub fn resolve_ollama_native_chat_url(raw_url: &str) -> Result<String, String> {
    let trimmed = raw_url.trim();
    if trimmed.is_empty() {
        return Err("empty Ollama URL".to_string());
    }
    let mut parsed = Url::parse(trimmed).map_err(|_| format!("invalid Ollama URL {raw_url:?}"))?;
    let scheme = parsed.scheme();
    if (scheme != "http" && scheme != "https") || parsed.host_str().is_none_or(|h| h.is_empty()) {
        return Err(format!("invalid Ollama URL {raw_url:?}"));
    }
    let p = parsed.path().trim_end_matches('/');
    let new_path = if p.ends_with("/api/chat") {
        p.to_string()
    } else if let Some(prefix) = p.strip_suffix("/v1/chat/completions") {
        format!("{prefix}/api/chat")
    } else if let Some(prefix) = p.strip_suffix("/v1") {
        format!("{prefix}/api/chat")
    } else {
        format!("{p}/api/chat")
    };
    parsed.set_path(&new_path);
    Ok(parsed.to_string())
}

pub(crate) fn is_loopback_hostname(host: &str) -> bool {
    if host.eq_ignore_ascii_case("localhost") {
        return true;
    }
    let trimmed = host.trim_matches(['[', ']']);
    trimmed.parse::<IpAddr>().is_ok_and(|ip| ip.is_loopback())
}

pub(crate) async fn call_local_ollama_chat(
    ollama_url: &str,
    model: &str,
    api_key: &str,
    req: &RemoteLlmChatRequest,
) -> Result<RemoteLlmChatResponse, String> {
    let chat_url = resolve_ollama_native_chat_url(ollama_url)?;
    let parsed_url = Url::parse(&chat_url).map_err(|e| e.to_string())?;
    let host = parsed_url.host_str().unwrap_or("");
    if !api_key.is_empty() && parsed_url.scheme() != "https" && !is_loopback_hostname(host) {
        return Err(
            "refusing to send Ollama Bearer credential over non-loopback insecure http:// URL"
                .to_string(),
        );
    }

    let num_ctx = if req.num_ctx == 0 {
        4096
    } else {
        req.num_ctx.clamp(512, 16384)
    };
    let temp = req.temperature.unwrap_or(0.35);
    let format = if let Some(ref schema) = req.format_schema {
        Some(schema.clone())
    } else if req.format_json {
        Some(serde_json::Value::String("json".to_string()))
    } else {
        None
    };

    let res = call_local_ollama_once(
        &chat_url,
        &parsed_url,
        model,
        api_key,
        &req.messages,
        temp,
        num_ctx,
        req.think,
        format.as_ref(),
    )
    .await;

    if let Err(ref e) = res {
        if req.think && e == ERR_OLLAMA_EMPTY_THINK_CONTENT {
            return call_local_ollama_once(
                &chat_url,
                &parsed_url,
                model,
                api_key,
                &req.messages,
                temp,
                num_ctx,
                false,
                format.as_ref(),
            )
            .await;
        }
    }
    res
}

#[derive(Serialize)]
struct OllamaChatOptions {
    num_ctx: i32,
    temperature: f64,
}

#[derive(Serialize)]
struct OllamaChatPayload<'a> {
    model: &'a str,
    messages: &'a [LlmChatMessage],
    stream: bool,
    think: bool,
    keep_alive: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    format: Option<&'a serde_json::Value>,
    options: OllamaChatOptions,
}

#[derive(Deserialize)]
struct OllamaRespMessage {
    #[serde(default)]
    content: String,
    #[serde(default)]
    thinking: String,
}

#[derive(Deserialize)]
struct OllamaChatResp {
    #[serde(default = "default_ollama_msg")]
    message: OllamaRespMessage,
    #[serde(default)]
    done_reason: String,
    #[serde(default)]
    prompt_eval_count: i64,
    #[serde(default)]
    eval_count: i64,
    #[serde(default)]
    error: String,
}

fn default_ollama_msg() -> OllamaRespMessage {
    OllamaRespMessage {
        content: String::new(),
        thinking: String::new(),
    }
}

#[allow(clippy::too_many_arguments)]
async fn call_local_ollama_once(
    chat_url: &str,
    parsed_origin: &Url,
    model: &str,
    api_key: &str,
    messages: &[LlmChatMessage],
    temp: f64,
    num_ctx: i32,
    think: bool,
    format: Option<&serde_json::Value>,
) -> Result<RemoteLlmChatResponse, String> {
    let origin_scheme = parsed_origin.scheme().to_string();
    let origin_host = parsed_origin.host_str().unwrap_or("").to_string();
    let origin_port = parsed_origin.port_or_known_default();
    let cross_origin_rejected = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
    let cor_c = std::sync::Arc::clone(&cross_origin_rejected);

    let client = reqwest::Client::builder()
        .timeout(Duration::from_secs(60))
        .redirect(Policy::custom(move |attempt| {
            if attempt.previous().len() >= 10 {
                return attempt.error("stopped after 10 redirects");
            }
            let same_scheme = attempt.url().scheme().eq_ignore_ascii_case(&origin_scheme);
            let same_host = attempt
                .url()
                .host_str()
                .is_some_and(|h| h.eq_ignore_ascii_case(&origin_host));
            let same_port = attempt.url().port_or_known_default() == origin_port;
            if !same_scheme || !same_host || !same_port {
                cor_c.store(true, std::sync::atomic::Ordering::SeqCst);
                return attempt.error("cross-origin redirect rejected for Ollama chat");
            }
            attempt.follow()
        }))
        .build()
        .map_err(|e| e.to_string())?;

    let payload = OllamaChatPayload {
        model,
        messages,
        stream: false,
        think,
        keep_alive: "30m",
        format,
        options: OllamaChatOptions {
            num_ctx,
            temperature: temp,
        },
    };

    let mut req = client.post(chat_url).json(&payload);
    if !api_key.is_empty() {
        req = req.header("Authorization", format!("Bearer {api_key}"));
    }

    let start = Instant::now();
    let resp = req.send().await.map_err(|e| {
        if cross_origin_rejected.load(std::sync::atomic::Ordering::SeqCst) {
            "cross-origin redirect rejected for Ollama chat".to_string()
        } else {
            format!("ollama chat failed: {e}")
        }
    })?;
    let status = resp.status();
    if !status.is_success() {
        let body = resp.text().await.unwrap_or_default();
        let truncated: String = body.chars().take(512).collect();
        return Err(format!(
            "ollama chat HTTP {}: {}",
            status.as_u16(),
            truncated.trim()
        ));
    }

    let parsed: OllamaChatResp = resp
        .json()
        .await
        .map_err(|e| format!("decode ollama chat response: {e}"))?;
    if !parsed.error.is_empty() {
        return Err(format!("ollama chat error: {}", parsed.error));
    }

    let content = parsed.message.content.trim().to_string();
    if content.is_empty() {
        if think && (!parsed.message.thinking.trim().is_empty() || parsed.done_reason == "length") {
            return Err(ERR_OLLAMA_EMPTY_THINK_CONTENT.to_string());
        }
        return Err("ollama chat returned empty content".to_string());
    }

    Ok(RemoteLlmChatResponse {
        content,
        model: model.to_string(),
        provider: format!("Ollama ({model})"),
        prompt_tokens: parsed.prompt_eval_count as i32,
        eval_tokens: parsed.eval_count as i32,
        latency_ms: start.elapsed().as_millis() as i64,
    })
}
