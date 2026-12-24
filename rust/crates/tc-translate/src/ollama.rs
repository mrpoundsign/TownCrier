//! Ollama OpenAI-compatible chat completions translation provider,
//! configurable prompt/few-shot loader, and 2-line `LANG:`/`OUT:` response parser.
//!
//! Ported from Go `pkg/translate/ollama.go`.

use std::io::Read;
use std::path::Path;
use std::time::Duration;

use serde::{Deserialize, Serialize};

use crate::detect::{language_name, normalize_lang_code};
use crate::error::TranslateError;
use crate::translator::{
    Service, TranslateOptions, TranslationResult, DEFAULT_OLLAMA_MODEL, DEFAULT_OLLAMA_URL,
};

const DEFAULT_AUTO_OLLAMA_SYSTEM_PROMPT: &str =
    "Filter and translate livestream chat into spoken {{target_name}} ({{target_lang}}). Output EXACTLY 2 lines:\n\
Line 1: LANG: <ISO2 source language code of any non-{{target_name}} language/script in the input; {{target_lang}} if only {{target_name}}/slang; none ONLY for gamertags/handles/URLs/numbers/gibberish>\n\
Line 2: OUT: SKIP (when LANG is {{target_lang}} or none) OR OUT: <faithful {{target_name}} translation>\n\
Rules:\n\
- Any message in Cyrillic, CJK, Kana, Hangul, or non-{{target_name}} words (even a single lowercase Cyrillic/CJK/Kana slang word, censored fragment, or laugh like 'www', '（笑）', 'ㅋㅋ', '草') is NEVER none — detect its source language and translate its actual meaning.\n\
- {{target_name}} sentences that only @mention a foreign display name are LANG: {{target_lang}} -> OUT: SKIP.\n\
- Replace foreign laughs ('jaja', 'kkk', 'mdr', 'wkwk', 'ㅋㅋ', '草', '（笑）') with natural spoken laughter ({{target_laugh}}); never echo raw 'kkk', 'mdr', 'wkwk', or 'jaja'.\n\
- NEVER invent laughter or filler praise when translating non-laugh messages.\n\
- Translate literally and completely: preserve every modifier, proper name, katakana loanword, and game term (e.g. PvE, Tarkov) accurately.\n\
- Language names in {{target_name}} (even with '?' or '*' like 'French*' or 'Spanish?') and {{target_name}}-only slang/corrections are LANG: {{target_lang}} -> OUT: SKIP.\n\
- NEVER output control tokens (/no_think, <think>), markdown bold, or meta-commentary.";

const DEFAULT_FORCE_OLLAMA_SYSTEM_PROMPT: &str =
    "You are a livestream chat translator. Translate the user's message into natural {{target_name}} ({{target_lang}}) for text-to-speech, preserving every modifier, proper name, katakana loanword, and game term accurately while converting internet slang and laugh expressions ('jaja', 'kkkk', 'ptdr', '草', '8888', 'mdr', 'wkwk', '（笑）') into natural spoken equivalents ({{target_laugh}}; never echo raw 'kkk', 'mdr', 'ptdr', 'wkwk', or 'jaja'). Output ONLY the translated text with no quotes, control tags (/no_think, <think>), or explanations.";

/// Defines a single user/assistant prompt pair for Ollama translation few-shotting.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct OllamaFewShotExample {
    pub user: String,
    pub assistant: String,
}

/// Configures custom Ollama system prompts, few-shot examples, sampling temperature,
/// and reasoning effort for worker-side or local translation tuning.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct OllamaPromptConfig {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub system_prompt: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub force_system_prompt: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub few_shot: Vec<OllamaFewShotExample>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub temperature: Option<f64>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub reasoning_effort: String,
}

/// Reads and validates a JSON [`OllamaPromptConfig`] file (up to 1 MiB).
pub fn load_ollama_prompt_config(
    path: impl AsRef<Path>,
) -> Result<OllamaPromptConfig, TranslateError> {
    let path_ref = path.as_ref();
    if path_ref.as_os_str().is_empty() || path_ref.to_string_lossy().trim().is_empty() {
        return Err(TranslateError::other("ollama prompt config path is empty"));
    }
    let f = std::fs::File::open(path_ref)
        .map_err(|e| TranslateError::other(format!("open ollama prompt config: {e}")))?;
    let mut raw = Vec::new();
    f.take(1 << 20)
        .read_to_end(&mut raw)
        .map_err(|e| TranslateError::other(format!("read ollama prompt config: {e}")))?;
    if raw.iter().all(|b| b.is_ascii_whitespace()) {
        return Err(TranslateError::other(format!(
            "ollama prompt config {} is empty",
            path_ref.display()
        )));
    }
    serde_json::from_slice::<OllamaPromptConfig>(&raw)
        .map_err(|e| TranslateError::other(format!("decode ollama prompt config: {e}")))
}

#[derive(Debug, Serialize)]
struct OpenAIChatRequest {
    model: String,
    messages: Vec<OpenAIChatMessage>,
    temperature: f64,
    stream: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    reasoning_effort: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub(crate) struct OpenAIChatMessage {
    pub(crate) role: String,
    pub(crate) content: String,
}

#[derive(Debug, Default, Deserialize)]
struct OpenAIChatResponse {
    #[serde(default)]
    choices: Vec<OpenAIChoice>,
    #[serde(default)]
    error: Option<OpenAIError>,
}

#[derive(Debug, Default, Deserialize)]
struct OpenAIChoice {
    #[serde(default)]
    message: Option<OpenAIChatMessage>,
}

#[derive(Debug, Deserialize)]
struct OpenAIError {
    message: String,
}

fn default_target_laugh_examples(target_code: &str) -> &'static str {
    if target_code == "es" {
        "'jaja'/'jajaja'"
    } else {
        "'haha'/'hahaha'"
    }
}

pub(crate) fn default_ollama_few_shot(target_lang: &str) -> Vec<OllamaFewShotExample> {
    let pair = |u: &str, a: &str| OllamaFewShotExample {
        user: u.to_string(),
        assistant: a.to_string(),
    };
    match normalize_lang_code(target_lang).as_str() {
        "en" => vec![
            pair("bruh lol nice clutch", "LANG: en\nOUT: SKIP"),
            pair("PixelKnight77", "LANG: none\nOUT: SKIP"),
            pair("Korean*", "LANG: en\nOUT: SKIP"),
            pair("ptdr quel move", "LANG: fr\nOUT: Hahaha, what a play!"),
            pair("まじでそれな", "LANG: ja\nOUT: Seriously, right?"),
            pair("Привет", "LANG: ru\nOUT: Hi!"),
            pair("жиза", "LANG: ru\nOUT: So relatable."),
            pair(
                "スーパー・ブラック・ドラゴン",
                "LANG: ja\nOUT: Super Black Dragon",
            ),
            pair(
                "¿Qué tal todo hoy?",
                "LANG: es\nOUT: How is everything today?",
            ),
        ],
        "es" => vec![
            pair("buena esa amigo", "LANG: es\nOUT: SKIP"),
            pair("PixelKnight77", "LANG: none\nOUT: SKIP"),
            pair("Inglés*", "LANG: es\nOUT: SKIP"),
            pair("ptdr quel move", "LANG: fr\nOUT: ¡Jajaja, qué jugada!"),
            pair("まじでそれな", "LANG: ja\nOUT: En serio, ¿verdad?"),
            pair("Привет", "LANG: ru\nOUT: ¡Hola!"),
            pair("жиза", "LANG: ru\nOUT: Qué real."),
            pair(
                "スーパー・ブラック・ドラゴン",
                "LANG: ja\nOUT: Súper Dragón Negro",
            ),
            pair(
                "How is everything today?",
                "LANG: en\nOUT: ¿Cómo está todo hoy?",
            ),
        ],
        "fr" => vec![
            pair("bien joué mec", "LANG: fr\nOUT: SKIP"),
            pair("PixelKnight77", "LANG: none\nOUT: SKIP"),
            pair("Anglais*", "LANG: fr\nOUT: SKIP"),
            pair("まじでそれな", "LANG: ja\nOUT: Sérieux, carrément."),
            pair("Привет", "LANG: ru\nOUT: Salut !"),
            pair(
                "How is everything today?",
                "LANG: en\nOUT: Comment ça va aujourd'hui ?",
            ),
        ],
        _ => vec![
            pair("PixelKnight77", "LANG: none\nOUT: SKIP"),
            pair("asdfghjkl", "LANG: none\nOUT: SKIP"),
        ],
    }
}

fn replace_prompt_vars(
    template: &str,
    target_name: &str,
    target_code: &str,
    target_laugh: &str,
) -> String {
    template
        .replace("{{target_name}}", target_name)
        .replace("{{target_lang}}", target_code)
        .replace("{{target_laugh}}", target_laugh)
}

pub(crate) fn build_ollama_prompt_messages(
    text: &str,
    opts: &TranslateOptions,
) -> (Vec<OpenAIChatMessage>, f64, String) {
    let mut target_code = normalize_lang_code(&opts.target_lang);
    if target_code.is_empty() {
        target_code = opts.target_lang.clone();
    }
    let target_name = language_name(&opts.target_lang);
    let target_laugh = default_target_laugh_examples(&target_code);

    let mut temp = 0.0f64;
    let mut reasoning_effort = "none".to_string();
    let mut custom_sys = String::new();
    let mut custom_force_sys = String::new();
    let mut custom_few: Vec<OllamaFewShotExample> = Vec::new();

    if let Some(cfg) = &opts.ollama_prompt {
        if let Some(t) = cfg.temperature {
            temp = t;
        }
        let re = cfg.reasoning_effort.trim();
        if !re.is_empty() {
            if re.eq_ignore_ascii_case("default") || re.eq_ignore_ascii_case("auto") {
                reasoning_effort.clear();
            } else {
                reasoning_effort = re.to_string();
            }
        }
        custom_sys = cfg.system_prompt.trim().to_string();
        custom_force_sys = cfg.force_system_prompt.trim().to_string();
        custom_few = cfg.few_shot.clone();
    }

    let (sys_prompt, few_shot) = if opts.force_translate {
        let sp = if !custom_force_sys.is_empty() {
            replace_prompt_vars(&custom_force_sys, &target_name, &target_code, target_laugh)
        } else {
            replace_prompt_vars(
                DEFAULT_FORCE_OLLAMA_SYSTEM_PROMPT,
                &target_name,
                &target_code,
                target_laugh,
            )
        };
        (sp, Vec::new())
    } else {
        let sp = if !custom_sys.is_empty() {
            replace_prompt_vars(&custom_sys, &target_name, &target_code, target_laugh)
        } else {
            replace_prompt_vars(
                DEFAULT_AUTO_OLLAMA_SYSTEM_PROMPT,
                &target_name,
                &target_code,
                target_laugh,
            )
        };
        let fs = if !custom_few.is_empty() {
            custom_few
        } else if custom_sys.is_empty() {
            default_ollama_few_shot(&target_code)
        } else {
            Vec::new()
        };
        (sp, fs)
    };

    let mut msgs = Vec::with_capacity(2 + few_shot.len() * 2);
    msgs.push(OpenAIChatMessage {
        role: "system".to_string(),
        content: sys_prompt,
    });
    for ex in few_shot {
        let u = replace_prompt_vars(&ex.user, &target_name, &target_code, target_laugh)
            .trim()
            .to_string();
        let a = replace_prompt_vars(&ex.assistant, &target_name, &target_code, target_laugh)
            .trim()
            .to_string();
        if u.is_empty() || a.is_empty() {
            continue;
        }
        msgs.push(OpenAIChatMessage {
            role: "user".to_string(),
            content: u,
        });
        msgs.push(OpenAIChatMessage {
            role: "assistant".to_string(),
            content: a,
        });
    }
    msgs.push(OpenAIChatMessage {
        role: "user".to_string(),
        content: text.to_string(),
    });
    (msgs, temp, reasoning_effort)
}

fn strip_surrounding_quotes(s: &str) -> String {
    s.trim()
        .trim_matches(|c| matches!(c, '"' | '“' | '”' | '\''))
        .to_string()
}

fn parse_ollama_response(
    raw: &str,
    target_lang: &str,
    fallback_source: &str,
    force_translate: bool,
) -> (String, String, bool) {
    let trimmed_raw = raw.trim();
    if trimmed_raw.is_empty() {
        return (String::new(), fallback_source.to_string(), false);
    }

    let mut lang_code = String::new();
    let mut out_line = String::new();
    let mut has_out = false;

    for line in trimmed_raw.split('\n') {
        let ls = line.trim();
        let upper = ls.to_uppercase();
        if upper.starts_with("LANG:") {
            let val = ls["LANG:".len()..].trim();
            lang_code = strip_surrounding_quotes(val).to_lowercase();
        } else if upper.starts_with("OUT:") {
            out_line = ls["OUT:".len()..].trim().to_string();
            has_out = true;
        }
    }

    let mut out_text = if has_out {
        out_line
    } else {
        trimmed_raw.to_string()
    };
    out_text = strip_surrounding_quotes(&out_text);

    let norm_target = normalize_lang_code(target_lang);
    let norm_detected = normalize_lang_code(&lang_code);
    if !force_translate
        && (out_text
            .trim_end_matches(['.', '!'])
            .eq_ignore_ascii_case("SKIP")
            || lang_code == "none"
            || (!norm_detected.is_empty()
                && !norm_target.is_empty()
                && norm_detected == norm_target))
    {
        return (String::new(), target_lang.to_string(), true);
    }

    let resolved_source = if !norm_detected.is_empty() && lang_code != "none" {
        norm_detected
    } else {
        fallback_source.to_string()
    };
    (out_text, resolved_source, false)
}

impl Service {
    pub(crate) async fn translate_ollama(
        &self,
        text: &str,
        opts: &TranslateOptions,
        timeout: Duration,
    ) -> Result<TranslationResult, TranslateError> {
        let client = self.http_client();

        let mut endpoint = opts.endpoint_url.trim().to_string();
        if endpoint.is_empty() {
            endpoint = DEFAULT_OLLAMA_URL.to_string();
        }
        while endpoint.ends_with('/') {
            endpoint.pop();
        }
        if endpoint.ends_with("/v1/chat/completions") {
            // already complete
        } else if endpoint.ends_with("/v1") {
            endpoint.push_str("/chat/completions");
        } else {
            endpoint.push_str("/v1/chat/completions");
        }

        let model = {
            let m = opts.model.trim();
            if m.is_empty() {
                DEFAULT_OLLAMA_MODEL.to_string()
            } else {
                m.to_string()
            }
        };

        let (messages, temperature, reasoning_effort) = build_ollama_prompt_messages(text, opts);
        let payload = OpenAIChatRequest {
            model,
            messages,
            temperature,
            stream: false,
            reasoning_effort,
        };

        let mut req = client
            .post(endpoint)
            .header("Content-Type", "application/json")
            .json(&payload);
        let api_key = opts.api_key.trim();
        if !api_key.is_empty() {
            req = req.header("Authorization", format!("Bearer {api_key}"));
        }
        if !timeout.is_zero() {
            req = req.timeout(timeout);
        }

        let resp = req
            .send()
            .await
            .map_err(|e| TranslateError::other(format!("ollama request failed: {e}")))?;

        let status = resp.status();
        if !status.is_success() {
            let body = resp.bytes().await.unwrap_or_default();
            let snippet = String::from_utf8_lossy(&body[..body.len().min(512)]);
            return Err(TranslateError::other(format!(
                "ollama HTTP {}: {}",
                status.as_u16(),
                snippet.trim()
            )));
        }

        let parsed: OpenAIChatResponse = resp
            .json()
            .await
            .map_err(|e| TranslateError::other(format!("decode ollama response: {e}")))?;
        if let Some(err) = parsed.error {
            if !err.message.is_empty() {
                return Err(TranslateError::other(format!(
                    "ollama API error: {}",
                    err.message
                )));
            }
        }
        let Some(first) = parsed.choices.first() else {
            return Err(TranslateError::other("ollama returned no choices"));
        };
        let content = first
            .message
            .as_ref()
            .map(|m| m.content.as_str())
            .unwrap_or("");

        let (out, source_lang, skipped) = parse_ollama_response(
            content,
            &opts.target_lang,
            &opts.source_lang,
            opts.force_translate,
        );
        if skipped {
            return Ok(TranslationResult {
                translated_text: String::new(),
                source_lang: opts.target_lang.clone(),
                ..Default::default()
            });
        }
        if out.is_empty() {
            return Err(TranslateError::other("ollama returned empty translation"));
        }

        Ok(TranslationResult {
            translated_text: out,
            source_lang,
            ..Default::default()
        })
    }
}
