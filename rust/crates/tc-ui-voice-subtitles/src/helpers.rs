//! Shared formatting, parsing, and config persistence helpers for Speech Recognition
//! and Multi-Language Voice Subtitles views.

use tc_app::Session;
use tc_config::{
    clamp_pitch_semitones, normalize_mic_gate_mode, normalize_voice_subtitle_partial_mode, Config,
    DEFAULT_MIC_DUCK_LEVEL, DEFAULT_MIC_RELEASE_MS, DEFAULT_MIC_THRESHOLD_DB,
    DEFAULT_VOICE_SUBTITLE_FADE_SECONDS, DEFAULT_VOICE_SUBTITLE_MAX_LINES,
    DEFAULT_VOICE_SUBTITLE_MIN_SILENCE, DEFAULT_VOICE_SUBTITLE_SCALE, MIC_GATE_MODE_DUCK,
    MIC_GATE_MODE_OFF, MIC_GATE_MODE_PAUSE, SUBTITLE_PARTIAL_MODE_BLOCKS,
    SUBTITLE_PARTIAL_MODE_CONFIRMED, SUBTITLE_PARTIAL_MODE_GARBLED, SUBTITLE_PARTIAL_MODE_ITALIC,
    SUBTITLE_PARTIAL_MODE_OFF,
};
use tc_obs::InputInfo;
use tc_stt::{build_prompt, supported_spoken_languages, PromptBuildInput};
use tc_translate::TARGET_LANGUAGES;
use tc_ui_kit::UiContext;

/// Maximum number of recent voice transcripts retained in the live feed ring buffer.
pub const MAX_TRANSCRIPT_ENTRIES: usize = 50;

/// Selectable Silero VAD pause thresholds in milliseconds.
pub const SILENCE_MS_OPTIONS: &[&str] = &[
    "300 ms (Fast)",
    "450 ms (Default)",
    "650 ms (Relaxed)",
    "900 ms (Long Pause)",
];

/// Selectable Whisper helper/CPU thread limits.
pub const WHISPER_THREAD_OPTIONS: &[&str] = &[
    "Auto (Smart Cap — Recommended)",
    "1 Thread (Lowest CPU Impact)",
    "2 Threads (4-Core Laptop Friendly)",
    "4 Threads",
    "8 Threads",
];

/// Selectable OBS subtitle auto-fade durations.
pub const SUBTITLE_FADE_OPTIONS: &[&str] = &[
    "5 seconds",
    "8 seconds",
    "10 seconds (Default)",
    "15 seconds",
    "30 seconds",
    "Never Fade",
];

/// Selectable OBS subtitle font scales.
pub const SUBTITLE_SCALE_OPTIONS: &[&str] = &["75%", "100% (Default)", "125%", "150%", "200%"];

/// Selectable per-language visible line limits for the solo `/overlay/subtitles` card.
pub const SUBTITLE_MAX_LINES_OPTIONS: &[&str] = &[
    "1 line",
    "2 lines (Default)",
    "3 lines",
    "4 lines",
    "5 lines",
    "6 lines",
    "8 lines",
    "Unlimited",
];

/// Selectable provisional caption display modes.
pub const SUBTITLE_PARTIAL_MODE_OPTIONS: &[&str] = &[
    "Live Text (Italics)",
    "Blocks (Animated)",
    "Garbled (Animated)",
    "Confirmed Only (Hide Tail)",
    "Off (Final Only)",
];

/// Selectable microphone gate modes.
pub const MIC_GATE_MODE_OPTIONS: &[(&str, &str)] = &[
    (MIC_GATE_MODE_OFF, "Off (No Mic Gating)"),
    (MIC_GATE_MODE_DUCK, "Duck TTS While Speaking"),
    (MIC_GATE_MODE_PAUSE, "Pause TTS While Speaking"),
];

pub fn format_silence_option(ms: i32) -> &'static str {
    if ms <= 350 {
        SILENCE_MS_OPTIONS[0]
    } else if ms <= 520 {
        SILENCE_MS_OPTIONS[1]
    } else if ms <= 750 {
        SILENCE_MS_OPTIONS[2]
    } else {
        SILENCE_MS_OPTIONS[3]
    }
}

pub fn parse_silence_option(label: &str) -> i32 {
    parse_leading_int(label)
        .filter(|&ms| ms >= 150)
        .unwrap_or(DEFAULT_VOICE_SUBTITLE_MIN_SILENCE)
}

pub fn format_stt_threads_option(threads: i32) -> &'static str {
    match threads {
        1 => WHISPER_THREAD_OPTIONS[1],
        2 => WHISPER_THREAD_OPTIONS[2],
        4 => WHISPER_THREAD_OPTIONS[3],
        8 => WHISPER_THREAD_OPTIONS[4],
        _ => WHISPER_THREAD_OPTIONS[0],
    }
}

pub fn parse_stt_threads_option(label: &str) -> i32 {
    parse_leading_int(label)
        .filter(|&n| (1..=16).contains(&n))
        .unwrap_or(0)
}

pub fn format_subtitle_fade_option(sec: i32) -> &'static str {
    if sec < 0 {
        return "Never Fade";
    }
    match sec {
        5 => "5 seconds",
        8 => "8 seconds",
        15 => "15 seconds",
        30 => "30 seconds",
        _ => "10 seconds (Default)",
    }
}

pub fn parse_subtitle_fade_option(label: &str) -> i32 {
    if label.trim().eq_ignore_ascii_case("Never Fade") {
        return -1;
    }
    parse_leading_int(label)
        .filter(|&sec| sec > 0)
        .unwrap_or(DEFAULT_VOICE_SUBTITLE_FADE_SECONDS)
}

pub fn format_subtitle_scale_option(pct: i32) -> &'static str {
    match pct {
        75 => "75%",
        125 => "125%",
        150 => "150%",
        200 => "200%",
        _ => "100% (Default)",
    }
}

pub fn parse_subtitle_scale_option(label: &str) -> i32 {
    let clean = label.trim();
    if let Some((prefix, _)) = clean.split_once('%') {
        if let Ok(v) = prefix.trim().parse::<i32>() {
            if (50..=300).contains(&v) {
                return v;
            }
        }
    }
    DEFAULT_VOICE_SUBTITLE_SCALE
}

pub fn format_subtitle_max_lines_option(lines: i32) -> String {
    if lines < 0 {
        return "Unlimited".to_string();
    }
    match lines {
        1 => "1 line".to_string(),
        0 | 2 => "2 lines (Default)".to_string(),
        3..=12 => format!("{lines} lines"),
        _ => "2 lines (Default)".to_string(),
    }
}

pub fn parse_subtitle_max_lines_option(label: &str) -> i32 {
    let clean = label.trim();
    if clean.eq_ignore_ascii_case("Unlimited") {
        return -1;
    }
    parse_leading_int(clean)
        .filter(|&n| (1..=12).contains(&n))
        .unwrap_or(DEFAULT_VOICE_SUBTITLE_MAX_LINES)
}

pub fn format_subtitle_partial_mode_option(mode: &str) -> &'static str {
    match normalize_voice_subtitle_partial_mode(mode) {
        SUBTITLE_PARTIAL_MODE_BLOCKS => "Blocks (Animated)",
        SUBTITLE_PARTIAL_MODE_GARBLED => "Garbled (Animated)",
        SUBTITLE_PARTIAL_MODE_CONFIRMED => "Confirmed Only (Hide Tail)",
        SUBTITLE_PARTIAL_MODE_OFF => "Off (Final Only)",
        _ => "Live Text (Italics)",
    }
}

pub fn parse_subtitle_partial_mode_option(label: &str) -> &'static str {
    match label.trim() {
        "Blocks (Animated)" => SUBTITLE_PARTIAL_MODE_BLOCKS,
        "Garbled (Animated)" => SUBTITLE_PARTIAL_MODE_GARBLED,
        "Confirmed Only (Hide Tail)" => SUBTITLE_PARTIAL_MODE_CONFIRMED,
        "Off (Final Only)" => SUBTITLE_PARTIAL_MODE_OFF,
        _ => SUBTITLE_PARTIAL_MODE_ITALIC,
    }
}

pub fn format_mic_gate_mode_option(mode: &str) -> &'static str {
    match normalize_mic_gate_mode(mode) {
        MIC_GATE_MODE_DUCK => "Duck TTS While Speaking",
        MIC_GATE_MODE_PAUSE => "Pause TTS While Speaking",
        _ => "Off (No Mic Gating)",
    }
}

pub fn parse_mic_gate_mode_option(label: &str) -> &'static str {
    match label.trim() {
        "Duck TTS While Speaking" | "duck" => MIC_GATE_MODE_DUCK,
        "Pause TTS While Speaking" | "pause" => MIC_GATE_MODE_PAUSE,
        _ => MIC_GATE_MODE_OFF,
    }
}

pub fn format_active_stt_provider_badge(provider: &str) -> String {
    let trimmed = provider.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    if let Some(rest) = trimmed
        .strip_prefix("vulkan:")
        .or_else(|| trimmed.strip_prefix("Vulkan:"))
    {
        return rest.trim().to_string();
    }
    trimmed.to_string()
}

/// Formats a compact summary of the voice command response voice, speed, and pitch.
pub fn format_voice_response_summary(voice_id: &str, speed: f32, pitch: f32) -> String {
    let vid = voice_id.trim();
    let base = if vid.is_empty() {
        "Global Default TTS Voice".to_string()
    } else if speed > 0.0 && (speed - 1.0).abs() >= 0.01 {
        format!("{vid} ({speed:.2}x)")
    } else {
        vid.to_string()
    };
    let clamped = clamp_pitch_semitones(pitch);
    if clamped == 0.0 {
        base
    } else if clamped > 0.0 {
        format!("{base} • +{clamped:.1} st")
    } else {
        format!("{base} • {clamped:.1} st")
    }
}

/// Splits comma- or newline-delimited vocabulary terms into trimmed, whitespace-collapsed entries.
pub fn parse_vocab_terms_input(raw: &str) -> Vec<String> {
    raw.split([',', '\n', '\r'])
        .filter_map(|part| {
            let collapsed = part.split_whitespace().collect::<Vec<_>>().join(" ");
            (!collapsed.is_empty()).then_some(collapsed)
        })
        .collect()
}

/// Builds `(code, "Name (code)")` pairs for all supported Whisper spoken languages.
pub fn build_spoken_language_options() -> Vec<(String, String)> {
    supported_spoken_languages()
        .iter()
        .map(|l| (l.code.to_string(), format!("{} ({})", l.name, l.code)))
        .collect()
}

/// Builds `(code, "Name — code")` pairs for all supported translation target languages.
pub fn build_target_language_options() -> Vec<(String, String)> {
    TARGET_LANGUAGES
        .iter()
        .map(|l| (l.code.to_string(), format!("{} — {}", l.name, l.code)))
        .collect()
}

/// Returns `(output_id, display_label)` options starting with Global Default Output.
pub fn build_audio_output_options(cfg: &Config, saved_id: &str) -> Vec<(String, String)> {
    let mut out = vec![(String::new(), "Global Default Output".to_string())];
    for def in &cfg.audio.outputs {
        let id = def.id.trim();
        if id.is_empty() {
            continue;
        }
        let label = if def.name.trim().is_empty() {
            id.to_string()
        } else {
            def.name.trim().to_string()
        };
        out.push((id.to_string(), label));
    }
    let trimmed = saved_id.trim();
    if !trimmed.is_empty() && !out.iter().any(|(id, _)| id.eq_ignore_ascii_case(trimmed)) {
        out.push((trimmed.to_string(), format!("{trimmed} (Missing Output)")));
    }
    out
}

/// Returns `true` when an OBS input kind represents an audio capture/output source.
pub fn is_obs_audio_input_kind(kind: &str) -> bool {
    let k = kind.trim().to_ascii_lowercase();
    k.contains("wasapi")
        || k.contains("audio")
        || k.contains("pulse")
        || k.contains("coreaudio")
        || k.contains("alsa")
        || k.contains("jack")
}

/// Sorts OBS input names case-insensitively, optionally prioritizing audio inputs first.
pub fn sorted_obs_input_names(inputs: &[InputInfo], audio_first: bool) -> Vec<String> {
    if !audio_first {
        let mut names: Vec<String> = inputs.iter().map(|i| i.name.clone()).collect();
        names.sort_by_key(|a| a.to_ascii_lowercase());
        return names;
    }
    let mut audio = Vec::new();
    let mut other = Vec::new();
    for inp in inputs {
        if is_obs_audio_input_kind(&inp.kind) {
            audio.push(inp.name.clone());
        } else {
            other.push(inp.name.clone());
        }
    }
    audio.sort_by_key(|a| a.to_ascii_lowercase());
    other.sort_by_key(|a| a.to_ascii_lowercase());
    audio.extend(other);
    audio
}

/// Returns the active Whisper `initial_prompt` preview using `Session` or local fallback.
pub fn compute_prompt_preview(session: &Session, cfg: &Config) -> String {
    let from_session = session.preview_stt_prompt();
    if !from_session.is_empty() {
        return from_session;
    }
    let mut vs = cfg.voice_subtitles.clone();
    tc_config::normalize_voice_subtitles_config(&mut vs);
    let canon: Vec<String> = vs
        .vocabulary_aliases
        .iter()
        .filter_map(|a| {
            let c = a.canonical.trim();
            (!c.is_empty()).then(|| c.to_string())
        })
        .collect();
    let mut voice_phrases = Vec::new();
    if vs.effective_auto_seed_voice_commands() {
        let wake = cfg.voice_detection.wake_word.trim();
        if !wake.is_empty() {
            voice_phrases.push(wake.to_string());
        }
        for vc in &cfg.bot.voice_commands {
            if vc.enabled && !vc.phrase.trim().is_empty() {
                voice_phrases.push(vc.phrase.trim().to_string());
            }
        }
    }
    build_prompt(&PromptBuildInput {
        custom_terms: vs.vocabulary_terms,
        canonical_aliases: canon,
        auto_seed_voice_phrases: voice_phrases,
        ..Default::default()
    })
    .0
}

/// Applies an atomic config update through `Session`, reporting errors via status + toast.
pub fn persist_config_update(
    session: &Session,
    ctx: &mut UiContext,
    update: impl FnOnce(&mut Config),
) -> bool {
    match session.update_config(update) {
        Ok(()) => true,
        Err(err) => {
            let msg = format!("Failed to save settings: {err}");
            ctx.set_status(msg.clone());
            ctx.toast_error(msg);
            false
        }
    }
}

/// Triggers a live reload across connected OBS subtitle overlay clients.
pub fn broadcast_subtitle_overlay_reload(session: &Session) {
    if let Some(ws) = session.ws_server() {
        ws.broadcast_overlay_reload();
    }
}

/// Sanitizes microphone threshold dBFS, falling back to default if unset or non-finite.
pub fn effective_mic_threshold_db(db: f32) -> f32 {
    if !db.is_finite() || db == 0.0 {
        DEFAULT_MIC_THRESHOLD_DB
    } else {
        db.clamp(-60.0, -5.0)
    }
}

/// Sanitizes microphone duck attenuation level `[0.0, 1.0]`.
pub fn effective_mic_duck_level(level: f32) -> f32 {
    if !level.is_finite() || level == 0.0 {
        DEFAULT_MIC_DUCK_LEVEL
    } else {
        level.clamp(0.0, 1.0)
    }
}

/// Sanitizes microphone release hold time in milliseconds.
pub fn effective_mic_release_ms(ms: i32) -> i32 {
    if ms <= 0 {
        DEFAULT_MIC_RELEASE_MS
    } else {
        ms.clamp(100, 3000)
    }
}

fn parse_leading_int(s: &str) -> Option<i32> {
    let trimmed = s.trim();
    let end = trimmed
        .find(|c: char| !c.is_ascii_digit() && c != '-')
        .unwrap_or(trimmed.len());
    if end == 0 {
        return None;
    }
    trimmed[..end].parse::<i32>().ok()
}
