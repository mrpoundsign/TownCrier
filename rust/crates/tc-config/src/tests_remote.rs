//! Tests ported from Go `pkg/config/remote_config_test.go`.
//!
//! Go `Test*` checklist (4/4):
//! - [x] `TestRemoteConfigDefaultsAndNormalization`
//! - [x] `TestScrubSecretsClearsRemoteAuthToken`
//! - [x] `TestNormalizeTranslationProviderRemote`
//! - [x] `TestPerModelRemoteTTSRoutingAndClone`

use crate::*;

#[test]
fn test_remote_config_defaults_and_normalization() {
    let mut cfg = Config::default();
    assert!(!cfg.remote.enabled);
    assert!(cfg.remote.offload_tts);
    assert!(cfg.remote.offload_stt);
    assert!(cfg.remote.offload_translate);
    assert_eq!(cfg.remote.tts_models, vec!["kokoro".to_string()]);
    assert!(cfg.remote.fallback_to_local);
    assert_eq!(cfg.remote.translate_model, DEFAULT_OLLAMA_MODEL);

    // Legacy zero-value struct upgrades cleanly to defaults
    let mut legacy = RemoteConfig {
        enabled: false,
        endpoint_url: String::new(),
        auth_token: String::new(),
        offload_tts: false,
        tts_models: Vec::new(),
        offload_stt: false,
        offload_translate: false,
        fallback_to_local: false,
        translate_model: String::new(),
    };
    normalize_remote_config(&mut legacy);
    assert!(legacy.offload_tts);
    assert!(legacy.fallback_to_local);
    assert_eq!(legacy.translate_model, DEFAULT_OLLAMA_MODEL);

    // Explicit false flags remain false once configured
    let mut configured = RemoteConfig {
        enabled: true,
        endpoint_url: "  http://192.168.86.50:8770/  ".to_string(),
        auth_token: "  secret-token ".to_string(),
        offload_tts: true,
        tts_models: Vec::new(),
        offload_stt: false,
        offload_translate: false,
        fallback_to_local: false,
        translate_model: String::new(),
    };
    normalize_remote_config(&mut configured);
    assert!(!configured.offload_stt);
    assert!(!configured.offload_translate);
    assert!(!configured.fallback_to_local);
    assert_eq!(configured.endpoint_url, "http://192.168.86.50:8770/");
    assert_eq!(configured.auth_token, "secret-token");
    assert_eq!(configured.translate_model, DEFAULT_OLLAMA_MODEL);

    cfg.remote = configured;
    assert!(cfg.effective_remote_tts_enabled());
    assert!(!cfg.effective_remote_stt_enabled());
    assert!(!cfg.effective_remote_translate_enabled());

    // Empty endpoint disables effective remote even if enabled = true
    cfg.remote.endpoint_url = "  ".to_string();
    assert!(!cfg.effective_remote_enabled());
    assert!(!cfg.effective_remote_tts_enabled());
}

#[test]
fn test_scrub_secrets_clears_remote_auth_token() {
    let mut cfg = Config::default();
    cfg.remote.enabled = true;
    cfg.remote.endpoint_url = "http://192.168.86.50:8770".to_string();
    cfg.remote.auth_token = "super-secret-remote-token".to_string();

    let scrubbed = scrub_secrets(&cfg);
    assert_eq!(scrubbed.remote.auth_token, "");
    assert_eq!(cfg.remote.auth_token, "super-secret-remote-token");
}

#[test]
fn test_normalize_translation_provider_remote() {
    assert_eq!(
        normalize_translation_provider("REMOTE"),
        TRANSLATION_PROVIDER_REMOTE
    );
}

#[test]
fn test_per_model_remote_tts_routing_and_clone() {
    let mut cfg = Config::default();
    cfg.remote.enabled = true;
    cfg.remote.endpoint_url = "http://192.168.86.50:8770".to_string();
    cfg.remote.offload_tts = true;

    let req = &["kokoro", "kokoro_intl", "supertonic", "piper"];
    assert_eq!(cfg.effective_remote_tts_models(req), vec!["kokoro"]);
    assert_eq!(
        cfg.effective_local_tts_models(req),
        vec!["supertonic", "piper"]
    );
    assert!(cfg.is_tts_model_offloaded("kokoro_intl"));
    assert!(!cfg.is_tts_model_offloaded("supertonic"));

    cfg.remote.tts_models =
        normalize_remote_tts_models(&["KOKORO_INTL", "piper", "unknown_model", "piper"]);
    assert_eq!(
        cfg.effective_remote_tts_models(req),
        vec!["kokoro", "piper"]
    );
    assert_eq!(cfg.effective_local_tts_models(req), vec!["supertonic"]);

    let mut cloned = cfg.clone();
    cloned.remote.tts_models[0] = "kitten_nano".to_string();
    assert_eq!(cfg.remote.tts_models[0], "kokoro");
}
