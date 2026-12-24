//! Speech Recognition, Voice Detection, and Multi-Language Voice Subtitles UI views
//! built on the TownCrier Obsidian Slate design system (`tc-ui-kit`).

#![forbid(unsafe_code)]

pub mod helpers;
pub mod speech_rec;
pub mod subtitles;

pub use helpers::{
    format_active_stt_provider_badge, format_mic_gate_mode_option, format_silence_option,
    format_stt_threads_option, format_subtitle_fade_option, format_subtitle_max_lines_option,
    format_subtitle_partial_mode_option, format_subtitle_scale_option,
    format_voice_response_summary, parse_mic_gate_mode_option, parse_silence_option,
    parse_stt_threads_option, parse_subtitle_fade_option, parse_subtitle_max_lines_option,
    parse_subtitle_partial_mode_option, parse_subtitle_scale_option, parse_vocab_terms_input,
    sorted_obs_input_names, MAX_TRANSCRIPT_ENTRIES, MIC_GATE_MODE_OPTIONS, SILENCE_MS_OPTIONS,
    SUBTITLE_FADE_OPTIONS, SUBTITLE_MAX_LINES_OPTIONS, SUBTITLE_PARTIAL_MODE_OPTIONS,
    SUBTITLE_SCALE_OPTIONS, WHISPER_THREAD_OPTIONS,
};
pub use speech_rec::SpeechRecTabView;
pub use subtitles::SubtitlesTabView;

#[cfg(test)]
mod tests;
