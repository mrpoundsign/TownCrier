//! Cross-language differential parity helpers and benchmarks for TownCrier Go vs. Rust.
#![forbid(unsafe_code)]

use tc_config::Config;

/// Returns a deterministic fully-populated `Config` fixture used across parity tests & benches.
pub fn sample_parity_config() -> Config {
    let mut cfg = Config::default();
    cfg.global_chat_rules.speak_names = true;
    cfg.global_chat_rules.speak_emotes = false;
    cfg.global_chat_rules.default_voice = "af_heart".to_string();
    cfg.global_chat_rules.default_speed = 1.05;
    cfg.audio.volume = 0.85;
    cfg.queue.max_age_seconds = 30;
    cfg.queue.catchup_threshold = 5;
    cfg.queue.catchup_speed = 1.3;
    cfg.tts.model_family = "kokoro".to_string();
    cfg.translation.enabled = true;
    cfg.translation.target_lang = "en".to_string();
    cfg.websocket.enabled = true;
    cfg.websocket.port = 18080;
    cfg
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sample_config_round_trips_json() {
        let cfg = sample_parity_config();
        let json = serde_json::to_string(&cfg).expect("serialize");
        let parsed: Config = serde_json::from_str(&json).expect("deserialize");
        assert_eq!(parsed.global_chat_rules.default_voice, "af_heart");
        assert_eq!(parsed.websocket.port, 18080);
    }
}
