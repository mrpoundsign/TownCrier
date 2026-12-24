//! Tests ported from Go `pkg/config/config_test.go`.
//!
//! Go `Test*` checklist (40/40):
//! - [x] `TestDefaultConfig`
//! - [x] `TestAnimateEmotesPersistenceAndLegacyDefault`
//! - [x] `TestLoggingConfigLogSTTAndLiveLogPresetShowSTT`
//! - [x] `TestChatScalePersistenceAndClamping`
//! - [x] `TestTTSConfigEnabledRetention`
//! - [x] `TestSaveAndLoadAtomic`
//! - [x] `TestLoadNonExistent`
//! - [x] `TestLoadCorrupt`
//! - [x] `TestEffectiveChatRules`
//! - [x] `TestMigrateLegacyOverrideRulesToPerSettingModes`
//! - [x] `TestClone`
//! - [x] `TestLegacyMigration`
//! - [x] `TestLookupViewerCaseInsensitive`
//! - [x] `TestLookupViewerMultiPlatform`
//! - [x] `TestEffectiveMentionRules`
//! - [x] `TestTranslationConfigAndOverrides`
//! - [x] `TestEffectiveCoalesceSecondsAndOverrides`
//! - [x] `TestEffectiveNaturalizeNames`
//! - [x] `TestEffectiveStripEmotePrefixes`
//! - [x] `TestEffectiveAntiSpamRulesAndOverrides`
//! - [x] `TestVoiceSubtitlesConfigAndOverlayFeatureGating`
//! - [x] `TestPluginsConfigDefaultsCloneAndLegacyLoad`
//! - [x] `TestWindowGeometryDefaultsNormalizeAndRoundTrip`
//! - [x] `TestTrayConfigDefaultsCloneAndRoundTrip`
//! - [x] `TestVoiceDetectionMasterToggleAndGating`
//! - [x] `TestBotOBSSubActionCloneAndRoundTrip`
//! - [x] `TestBotVariableDeclarationsNormalizeCloneAndRoundTrip`
//! - [x] `TestNormalizeBotVariablesAutoPromotesJSONArrayList`
//! - [x] `TestBotActionTestArgsNormalizeCloneAndRoundTrip`
//! - [x] `TestPluginOverlayStylesCloneAndRoundTrip`
//! - [x] `TestBotTriggerAndRedemptionSubActionCloneAndRoundTrip`
//! - [x] `TestChatOverlayFadeSecondsNormalizationAndPersistence`
//! - [x] `TestOverlayAndLogLayoutNormalizersAndRoundTrip`
//! - [x] `TestTranslationIgnorePhrasesConfig`
//! - [x] `TestIgnoreBroadcasterPersistenceAndBackup`
//! - [x] `TestCustomVoiceBlendsNormalizeCloneAndMigrate`
//! - [x] `TestAutoBlendAndReservedVoiceConfigNormalization`
//! - [x] `TestAudioOutputsNormalizationLookupCloneAndBackup`
//! - [x] `TestNormalizeCustomVoiceBlendsCapsAt100`
//! - [x] `TestSpatialAudioConfigDefaultsNormalizationAndRoundTrip`

use crate::backup::restore_machine_specific_settings;
use crate::config::voice_family_from_id;
use crate::*;
use std::collections::BTreeMap;

#[test]
fn test_default_config() {
    let cfg = Config::default();
    assert_eq!(cfg.version, CURRENT_VERSION);
    assert!(cfg.global_chat_rules.speak_names);
    assert!(!cfg.global_chat_rules.speak_emotes);
    assert_eq!(cfg.global_chat_rules.default_voice, "supertonic:f1");
    assert_eq!(cfg.global_chat_rules.default_speed, 1.0);
    assert!(cfg.platforms["twitch"].ever_enabled);
    assert!(cfg.bots.ignore_known_bots);
    assert!(!cfg.bots.ignore_broadcaster);
    assert!(cfg.tts.enabled);
    assert_eq!(cfg.logging.chat_scale, 100);
    assert!(cfg.logging.animate_emotes);
}

#[test]
fn test_animate_emotes_persistence_and_legacy_default() {
    let dir = tempfile::tempdir().unwrap();
    let legacy_path = dir.path().join("legacy.json");
    std::fs::write(
        &legacy_path,
        r#"{"version": 1, "logging": {"enabled": true}}"#,
    )
    .unwrap();
    let legacy_loaded = load(&legacy_path).unwrap();
    assert!(legacy_loaded.logging.animate_emotes);

    let disabled_path = dir.path().join("disabled.json");
    let mut cfg = Config::default();
    cfg.logging.animate_emotes = false;
    save(&disabled_path, &cfg).unwrap();
    let disabled_loaded = load(&disabled_path).unwrap();
    assert!(!disabled_loaded.logging.animate_emotes);
}

#[test]
fn test_logging_config_log_stt_and_live_log_preset_show_stt() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");

    let mut cfg = Config::default();
    assert!(cfg.logging.effective_log_stt());
    assert!(!cfg.logging.log_stt_when_offline);
    cfg.logging.set_log_stt(false);
    cfg.logging.log_stt_when_offline = true;
    cfg.logging.live_logs = vec![
        LiveLogPreset {
            id: "stt-on".into(),
            name: "With STT".into(),
            show_stt: true,
            event_type: "All Types".into(),
            ..Default::default()
        },
        LiveLogPreset {
            id: "stt-off".into(),
            name: "Without STT".into(),
            show_stt: false,
            event_type: "Chat Only".into(),
            ..Default::default()
        },
    ];

    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert!(!loaded.logging.effective_log_stt());
    assert!(loaded.logging.log_stt_when_offline);
    assert_eq!(loaded.logging.live_logs.len(), 2);
    assert!(loaded.logging.live_logs[0].show_stt);
    assert!(!loaded.logging.live_logs[1].show_stt);
}

#[test]
fn test_chat_scale_persistence_and_clamping() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");

    let mut cfg = Config::default();
    cfg.logging.chat_scale = 145;
    cfg.logging.live_logs = vec![
        LiveLogPreset {
            id: "preset-inherit".into(),
            name: "Inherit".into(),
            chat_scale: 0,
            ..Default::default()
        },
        LiveLogPreset {
            id: "preset-custom".into(),
            name: "Custom 180".into(),
            chat_scale: 180,
            ..Default::default()
        },
        LiveLogPreset {
            id: "preset-low".into(),
            name: "Too Low".into(),
            chat_scale: 20,
            ..Default::default()
        },
        LiveLogPreset {
            id: "preset-high".into(),
            name: "Too High".into(),
            chat_scale: 500,
            ..Default::default()
        },
    ];

    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.logging.chat_scale, 145);
    assert_eq!(loaded.logging.live_logs.len(), 4);
    assert_eq!(loaded.logging.live_logs[0].chat_scale, 0);
    assert_eq!(loaded.logging.live_logs[1].chat_scale, 180);
    assert_eq!(loaded.logging.live_logs[2].chat_scale, 50);
    assert_eq!(loaded.logging.live_logs[3].chat_scale, 300);
}

#[test]
fn test_tts_config_enabled_retention() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");

    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.tts.use_gpu = true;
    cfg.tts.num_threads = 6;
    cfg.tts.model_family = "kokoro".into();
    cfg.tts.preset = "balanced".into();
    cfg.global_chat_rules.default_voice = "af_bella".into();

    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert!(!loaded.tts.enabled);
    assert!(loaded.tts.use_gpu);
    assert_eq!(loaded.tts.num_threads, 6);
    assert_eq!(loaded.tts.model_family, "kokoro");
    assert_eq!(loaded.tts.preset, "balanced");
    assert_eq!(loaded.global_chat_rules.default_voice, "af_bella");
}

#[test]
fn test_save_and_load_atomic() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("sub").join("config.json");

    let mut cfg = Config::default();
    cfg.audio.device_name = "Virtual Cable A".into();
    cfg.global_chat_rules.default_voice = "am_adam".into();
    cfg.global_chat_rules.default_speed = 1.15;

    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.audio.device_name, "Virtual Cable A");
    assert_eq!(loaded.global_chat_rules.default_voice, "am_adam");
    assert_eq!(loaded.global_chat_rules.default_speed, 1.15);
}

#[test]
fn test_load_non_existent() {
    let dir = tempfile::tempdir().unwrap();
    let cfg = load(&dir.path().join("missing.json")).unwrap();
    assert_eq!(cfg.version, CURRENT_VERSION);
}

#[test]
fn test_load_corrupt() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("corrupt.json");
    std::fs::write(&cfg_path, "invalid json {{").unwrap();
    assert!(load(&cfg_path).is_err());
}

#[test]
fn test_effective_chat_rules() {
    let mut cfg = Config::default();
    cfg.global_chat_rules.speak_names = true;
    cfg.global_chat_rules.speak_emotes = false;
    cfg.global_chat_rules.deduplicate_emotes = true;
    cfg.global_chat_rules.max_duplicate_words = 2;
    cfg.global_chat_rules.default_voice = "af_bella".into();
    cfg.global_chat_rules.default_speed = 1.0;

    let r = cfg.effective_chat_rules("twitch");
    assert!(r.speak_names);
    assert!(!r.speak_emotes);
    assert!(r.deduplicate_emotes);
    assert_eq!(r.max_duplicate_words, 2);
    assert!(!r.speak_platform_name);
    assert_eq!(r.voice, "af_bella");
    assert_eq!(r.speed, 1.0);

    let p = cfg.platforms.get_mut("twitch").unwrap();
    p.overrides.override_rules = true;
    p.overrides.speak_names = false;
    p.overrides.speak_emotes = true;
    p.overrides.deduplicate_emotes = false;
    p.overrides.max_duplicate_words = 1;
    p.overrides.default_voice = "am_michael".into();
    p.overrides.default_speed = 1.25;

    let r = cfg.effective_chat_rules("twitch");
    assert!(!r.speak_names);
    assert!(r.speak_emotes);
    assert!(!r.deduplicate_emotes);
    assert_eq!(r.max_duplicate_words, 1);
    assert!(!r.speak_platform_name);
    assert_eq!(r.voice, "am_michael");
    assert_eq!(r.speed, 1.25);

    let yt = cfg.platforms.get_mut("youtube").unwrap();
    yt.overrides.speak_names_mode = OVERRIDE_MODE_OFF.into();
    yt.overrides.speak_platform_name_mode = OVERRIDE_MODE_ON.into();
    yt.overrides.max_duplicate_words_mode = "3".into();
    yt.overrides.voice_override_mode = OVERRIDE_MODE_CUSTOM.into();
    yt.overrides.default_voice = "bf_emma".into();
    yt.overrides.default_speed = 1.1;

    let r = cfg.effective_chat_rules("youtube");
    assert!(!r.speak_names);
    assert!(!r.speak_emotes);
    assert!(r.deduplicate_emotes);
    assert_eq!(r.max_duplicate_words, 3);
    assert!(r.speak_platform_name);
    assert_eq!(r.voice, "bf_emma");
    assert_eq!(r.speed, 1.1);
}

#[test]
fn test_migrate_legacy_override_rules_to_per_setting_modes() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");

    let mut cfg = Config::default();
    let tw = cfg.platforms.get_mut("twitch").unwrap();
    tw.overrides.override_rules = true;
    tw.overrides.speak_names = false;
    tw.overrides.speak_emotes = true;
    tw.overrides.deduplicate_emotes = false;
    tw.overrides.max_duplicate_words = -1;
    tw.overrides.speak_platform_name = true;
    tw.overrides.ignore_mentions_mode = IGNORE_MENTIONS_ALL.into();
    tw.overrides.allow_broadcaster_mentions = true;
    tw.overrides.play_alert_on_ignored_mention = true;
    tw.overrides.default_voice = "am_adam".into();
    tw.overrides.default_speed = 1.2;

    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();

    let ov = &loaded.platforms["twitch"].overrides;
    assert!(!ov.override_rules);
    assert_eq!(ov.speak_names_mode, OVERRIDE_MODE_OFF);
    assert_eq!(ov.speak_emotes_mode, OVERRIDE_MODE_ON);
    assert_eq!(ov.deduplicate_emotes_mode, OVERRIDE_MODE_OFF);
    assert_eq!(ov.max_duplicate_words_mode, OVERRIDE_MODE_OFF);
    assert_eq!(ov.speak_platform_name_mode, OVERRIDE_MODE_ON);
    assert_eq!(ov.ignore_mentions_override, IGNORE_MENTIONS_ALL);
    assert_eq!(ov.allow_broadcaster_mentions_mode, OVERRIDE_MODE_ON);
    assert_eq!(ov.play_alert_on_ignored_mention_mode, OVERRIDE_MODE_ON);
    assert_eq!(ov.voice_override_mode, OVERRIDE_MODE_CUSTOM);

    let yt_ov = &loaded.platforms["youtube"].overrides;
    assert_eq!(
        normalize_bool_override_mode(&yt_ov.speak_names_mode),
        OVERRIDE_MODE_GLOBAL
    );
    assert_eq!(
        normalize_voice_override_mode(&yt_ov.voice_override_mode),
        OVERRIDE_MODE_GLOBAL
    );
}

#[test]
fn test_clone() {
    let mut cfg = Config::default();
    cfg.audio.device_name = "Original".into();
    let mut cloned = cfg.clone();
    cloned.audio.device_name = "Modified".into();
    assert_eq!(cfg.audio.device_name, "Original");
}

#[test]
fn test_legacy_migration() {
    let dir = tempfile::tempdir().unwrap();
    let prev_xdg = std::env::var_os("XDG_CONFIG_HOME");
    let prev_appdata = std::env::var_os("APPDATA");
    std::env::set_var("XDG_CONFIG_HOME", dir.path());
    std::env::set_var("APPDATA", dir.path());

    let result = std::panic::catch_unwind(|| {
        let legacy_dir = dir.path().join("OctochorpeBot");
        std::fs::create_dir_all(&legacy_dir).unwrap();

        let mut legacy_cfg = Config::default();
        legacy_cfg.global_chat_rules.default_voice = "af_nicole".into();
        legacy_cfg.audio.device_name = "Migrated Device".into();
        save(&legacy_dir.join("config.json"), &legacy_cfg).unwrap();

        let new_path = dir
            .path()
            .join("com.github.mrpoundsign.towncrier")
            .join("config.json");
        let migrated = load(&new_path).unwrap();
        assert_eq!(migrated.global_chat_rules.default_voice, "af_nicole");
        assert_eq!(migrated.audio.device_name, "Migrated Device");
        assert!(new_path.exists());
    });

    match prev_xdg {
        Some(v) => std::env::set_var("XDG_CONFIG_HOME", v),
        None => std::env::remove_var("XDG_CONFIG_HOME"),
    }
    match prev_appdata {
        Some(v) => std::env::set_var("APPDATA", v),
        None => std::env::remove_var("APPDATA"),
    }
    if let Err(e) = result {
        std::panic::resume_unwind(e);
    }
}

#[test]
fn test_lookup_viewer_case_insensitive() {
    let viewers = BTreeMap::from([
        (
            "twitch:mrpoundsign".to_string(),
            ViewerConfig {
                platform: "twitch".into(),
                user_id: "MrPoundSign".into(),
                voice: "am_adam".into(),
                speed: 1.2,
                ..Default::default()
            },
        ),
        (
            "twitch:mixedcaseuser".to_string(),
            ViewerConfig {
                platform: "twitch".into(),
                user_id: "MixedCaseUser".into(),
                voice: "af_bella".into(),
                allowed: true,
                ..Default::default()
            },
        ),
        (
            "Twitch:OldLegacyUser".to_string(),
            ViewerConfig {
                platform: "Twitch".into(),
                user_id: "OldLegacyUser".into(),
                voice: "am_michael".into(),
                ignored: true,
                ..Default::default()
            },
        ),
    ]);

    let vc = lookup_viewer(&viewers, "twitch", "mrpoundsign", "mrpoundsign").unwrap();
    assert_eq!(vc.voice, "am_adam");

    let vc = lookup_viewer(&viewers, "TWITCH", "12345", "MRPOUNDSIGN").unwrap();
    assert_eq!(vc.voice, "am_adam");

    let vc = lookup_viewer(&viewers, "twitch", "", "mixedcaseuser").unwrap();
    assert!(vc.allowed);

    let vc = lookup_viewer(&viewers, "twitch", "oldlegacyuser", "oldlegacyuser").unwrap();
    assert!(vc.ignored);

    assert!(lookup_viewer(&viewers, "twitch", "unknown", "unknown").is_none());
}

#[test]
fn test_lookup_viewer_multi_platform() {
    let viewers = BTreeMap::from([(
        "twitch:mrpoundsign".to_string(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "mrpoundsign".into(),
            accounts: vec![
                ViewerAccount {
                    platform: "twitch".into(),
                    user_id: "mrpoundsign".into(),
                },
                ViewerAccount {
                    platform: "youtube".into(),
                    user_id: "@MrPoundSignYT".into(),
                },
                ViewerAccount {
                    platform: "tiktok".into(),
                    user_id: "poundsign_tt".into(),
                },
            ],
            voice: "am_adam".into(),
            speed: 1.25,
            nickname: "Pound".into(),
            ..Default::default()
        },
    )]);

    let vc = lookup_viewer(&viewers, "twitch", "mrpoundsign", "mrpoundsign").unwrap();
    assert_eq!(vc.nickname, "Pound");
    assert_eq!(vc.voice, "am_adam");

    let vc = lookup_viewer(&viewers, "youtube", "UC12345", "@mrpoundsignyt").unwrap();
    assert_eq!(vc.nickname, "Pound");
    assert_eq!(vc.speed, 1.25);

    let vc = lookup_viewer(&viewers, "youtube", "", "MrPoundSignYT").unwrap();
    assert_eq!(vc.nickname, "Pound");

    let (key, vc) =
        lookup_viewer_with_key(&viewers, "tiktok", "poundsign_tt", "poundsign_tt").unwrap();
    assert_eq!(key, "twitch:mrpoundsign");
    assert_eq!(vc.voice, "am_adam");
}

#[test]
fn test_effective_mention_rules() {
    let mut cfg = Config::default();
    assert_eq!(
        cfg.effective_mention_rules("twitch"),
        (IGNORE_MENTIONS_OFF, false, false)
    );

    cfg.global_chat_rules.ignore_mentions_mode = IGNORE_MENTIONS_REPLIES_AND_LEADING.into();
    cfg.global_chat_rules.allow_broadcaster_mentions = true;
    cfg.global_chat_rules.play_alert_on_ignored_mention = true;
    assert_eq!(
        cfg.effective_mention_rules("twitch"),
        (IGNORE_MENTIONS_REPLIES_AND_LEADING, true, true)
    );

    let p = cfg.platforms.get_mut("twitch").unwrap();
    p.overrides.override_rules = true;
    p.overrides.ignore_mentions_mode = IGNORE_MENTIONS_ALL.into();
    p.overrides.allow_broadcaster_mentions = false;
    p.overrides.play_alert_on_ignored_mention = false;
    assert_eq!(
        cfg.effective_mention_rules("twitch"),
        (IGNORE_MENTIONS_ALL, false, false)
    );
    assert_eq!(
        cfg.effective_mention_rules("youtube"),
        (IGNORE_MENTIONS_REPLIES_AND_LEADING, true, true)
    );
}

#[test]
fn test_translation_config_and_overrides() {
    let store = MemoryStore::new(None);
    let mut cfg = store.load().unwrap();
    assert!(!cfg.translation.enabled);
    assert_eq!(cfg.translation.provider, TRANSLATION_PROVIDER_MYMEMORY);
    assert_eq!(cfg.translation.target_lang, DEFAULT_TRANSLATION_TARGET_LANG);
    assert_eq!(normalize_translation_target_lang("tl"), "tl");
    assert_eq!(
        normalize_translation_provider("deepl"),
        TRANSLATION_PROVIDER_DEEPL
    );
    assert_eq!(
        normalize_translation_provider("google"),
        TRANSLATION_PROVIDER_GOOGLE
    );
    assert_eq!(
        normalize_translation_routing_mode("round_robin"),
        TRANSLATION_ROUTING_ROUND_ROBIN
    );
    assert_eq!(
        normalize_translation_routing_mode("invalid"),
        TRANSLATION_ROUTING_PRIORITY
    );
    assert!(cfg.translation.play_chime_before_speak);
    assert_eq!(
        cfg.translation.providers.len(),
        ALL_TRANSLATION_PROVIDERS.len()
    );
    assert_eq!(
        cfg.translation.providers[0].provider,
        TRANSLATION_PROVIDER_MYMEMORY
    );
    assert!(cfg.translation.providers[0].enabled);

    let mut legacy = TranslationConfig {
        enabled: true,
        provider: TRANSLATION_PROVIDER_OLLAMA.into(),
        endpoint_url: "http://127.0.0.1:11434".into(),
        model: "llama3.2".into(),
        contact_email: "test@example.com".into(),
        ..Default::default()
    };
    normalize_translation_providers(&mut legacy);
    assert_eq!(legacy.providers.len(), ALL_TRANSLATION_PROVIDERS.len());
    assert_eq!(legacy.providers[0].provider, TRANSLATION_PROVIDER_OLLAMA);
    assert!(legacy.providers[0].enabled);
    assert_eq!(legacy.providers[0].model, "llama3.2");
    assert_eq!(legacy.providers[1].provider, TRANSLATION_PROVIDER_MYMEMORY);
    assert!(legacy.providers[1].enabled);
    assert_eq!(legacy.providers[1].contact_email, "test@example.com");

    assert!(!cfg.effective_translation_enabled("twitch"));
    cfg.translation.enabled = true;
    assert!(cfg.effective_translation_enabled("twitch"));

    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .translate_mode = OVERRIDE_MODE_OFF.into();
    cfg.platforms
        .get_mut("youtube")
        .unwrap()
        .overrides
        .translate_mode = OVERRIDE_MODE_ON.into();
    assert!(!cfg.effective_translation_enabled("twitch"));
    cfg.translation.enabled = false;
    assert!(cfg.effective_translation_enabled("youtube"));
    store.save(&cfg).unwrap();
}

#[test]
fn test_effective_coalesce_seconds_and_overrides() {
    let store = MemoryStore::new(None);
    let mut cfg = store.load().unwrap();
    assert_eq!(
        cfg.global_chat_rules.coalesce_consecutive_seconds,
        DEFAULT_COALESCE_CONSECUTIVE_SECONDS
    );
    assert_eq!(cfg.effective_coalesce_seconds("twitch"), 20);

    cfg.global_chat_rules.coalesce_consecutive_seconds = -1;
    assert_eq!(cfg.effective_coalesce_seconds("twitch"), 0);

    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .coalesce_consecutive_mode = "30".into();
    assert_eq!(cfg.effective_coalesce_seconds("twitch"), 30);

    cfg.global_chat_rules.coalesce_consecutive_seconds = 15;
    cfg.platforms
        .get_mut("youtube")
        .unwrap()
        .overrides
        .coalesce_consecutive_mode = OVERRIDE_MODE_OFF.into();
    assert_eq!(cfg.effective_coalesce_seconds("youtube"), 0);
    assert_eq!(cfg.effective_coalesce_seconds("kick"), 15);

    cfg.platforms
        .get_mut("kick")
        .unwrap()
        .overrides
        .speak_names_mode = OVERRIDE_MODE_OFF.into();
    assert_eq!(cfg.effective_coalesce_seconds("kick"), 0);
}

#[test]
fn test_effective_naturalize_names() {
    let mut cfg = Config::default();
    assert!(cfg.effective_naturalize_names("twitch"));

    cfg.global_chat_rules.naturalize_names = false;
    assert!(!cfg.effective_naturalize_names("twitch"));

    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .naturalize_names_mode = OVERRIDE_MODE_ON.into();
    assert!(cfg.effective_naturalize_names("twitch"));

    cfg.global_chat_rules.naturalize_names = true;
    cfg.platforms
        .get_mut("youtube")
        .unwrap()
        .overrides
        .naturalize_names_mode = OVERRIDE_MODE_OFF.into();
    assert!(!cfg.effective_naturalize_names("youtube"));
}

#[test]
fn test_effective_strip_emote_prefixes() {
    let mut cfg = Config::default();
    assert!(cfg.effective_strip_emote_prefixes("twitch"));

    cfg.global_chat_rules.strip_emote_prefixes = false;
    assert!(!cfg.effective_strip_emote_prefixes("twitch"));

    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .strip_emote_prefixes_mode = OVERRIDE_MODE_ON.into();
    assert!(cfg.effective_strip_emote_prefixes("twitch"));

    cfg.global_chat_rules.strip_emote_prefixes = true;
    cfg.platforms
        .get_mut("twitch")
        .unwrap()
        .overrides
        .strip_emote_prefixes_mode = OVERRIDE_MODE_OFF.into();
    assert!(!cfg.effective_strip_emote_prefixes("twitch"));

    let dir = tempfile::tempdir().unwrap();
    let legacy_path = dir.path().join("legacy_override.json");
    let legacy_json = r#"{
        "platforms": {
            "twitch": {
                "overrides": {
                    "override_rules": true,
                    "speak_emotes": true
                }
            }
        }
    }"#;
    std::fs::write(&legacy_path, legacy_json).unwrap();
    let loaded = load(&legacy_path).unwrap();
    assert_eq!(
        normalize_bool_override_mode(
            &loaded.platforms["twitch"]
                .overrides
                .strip_emote_prefixes_mode
        ),
        OVERRIDE_MODE_GLOBAL
    );
    assert!(loaded.effective_strip_emote_prefixes("twitch"));
}

#[test]
fn test_effective_anti_spam_rules_and_overrides() {
    let mut cfg = Config::default();
    assert_eq!(
        cfg.effective_anti_spam_rules("twitch"),
        (true, true, DEFAULT_COPYPASTA_WINDOW_SECONDS)
    );

    let tw = cfg.platforms.get_mut("twitch").unwrap();
    tw.overrides.strip_zalgo_mode = OVERRIDE_MODE_OFF.into();
    tw.overrides.deduplicate_copypasta_mode = OVERRIDE_MODE_OFF.into();
    assert_eq!(cfg.effective_anti_spam_rules("twitch"), (false, true, 0));

    cfg.platforms
        .get_mut("youtube")
        .unwrap()
        .overrides
        .deduplicate_copypasta_mode = "60".into();
    assert_eq!(cfg.effective_anti_spam_rules("youtube").2, 60);
}

#[test]
fn test_voice_subtitles_config_and_overlay_feature_gating() {
    let mut cfg = Config::default();
    assert!(!cfg.voice_subtitles.enabled);
    assert_eq!(cfg.voice_subtitles.spoken_languages, vec!["en", "tl"]);
    assert_eq!(cfg.voice_subtitles.target_languages, vec!["en", "tl", "ja"]);
    assert_eq!(
        cfg.voice_subtitles.overlay_max_lines,
        DEFAULT_VOICE_SUBTITLE_MAX_LINES
    );

    cfg.tts.enabled = false;
    cfg.logging.enabled = false;
    cfg.websocket.enabled = false;
    cfg.websocket.subtitles_overlay_enabled = true;
    cfg.voice_subtitles.enabled = false;
    assert!(!cfg.effective_subtitles_overlay_enabled());
    assert!(!cfg.effective_websocket_features().3);

    cfg.voice_subtitles.enabled = true;
    assert!(cfg.effective_subtitles_overlay_enabled());
    assert!(cfg.effective_websocket_features().3);

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    cfg.voice_subtitles.spoken_languages = vec!["FIL".into(), "en".into(), "tl".into()];
    cfg.voice_subtitles.target_languages = vec!["tl".into(), "ja".into()];
    cfg.voice_subtitles.overlay_fade_seconds = -1;
    cfg.voice_subtitles.overlay_max_lines = -1;
    cfg.voice_subtitles.overlay_position = "TOP".into();
    cfg.voice_subtitles.overlay_align = "left".into();
    save(&cfg_path, &cfg).unwrap();

    let loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.voice_subtitles.spoken_languages, vec!["tl", "en"]);
    assert_eq!(loaded.voice_subtitles.target_languages, vec!["tl", "ja"]);
    assert_eq!(loaded.voice_subtitles.overlay_fade_seconds, -1);
    assert_eq!(loaded.voice_subtitles.overlay_max_lines, -1);
    assert_eq!(loaded.voice_subtitles.overlay_position, "top");
    assert_eq!(loaded.voice_subtitles.overlay_align, "left");

    let mut vs_norm = VoiceSubtitlesConfig {
        overlay_max_lines: 0,
        ..Default::default()
    };
    normalize_voice_subtitles_config(&mut vs_norm);
    assert_eq!(vs_norm.overlay_max_lines, DEFAULT_VOICE_SUBTITLE_MAX_LINES);
    vs_norm.overlay_max_lines = 99;
    normalize_voice_subtitles_config(&mut vs_norm);
    assert_eq!(vs_norm.overlay_max_lines, 12);

    cfg.voice_subtitles.overlay_max_lines = 4;
    save(&cfg_path, &cfg).unwrap();
    assert_eq!(
        load(&cfg_path).unwrap().voice_subtitles.overlay_max_lines,
        4
    );

    assert!(Config::default().voice_subtitles.effective_live_partials());
    cfg.voice_subtitles.set_live_partials(false);
    cfg.voice_subtitles.partial_interval_ms = 100;
    let mut cloned = cfg.clone();
    cloned.voice_subtitles.set_live_partials(true);
    assert!(!cfg.voice_subtitles.effective_live_partials());

    save(&cfg_path, &cfg).unwrap();
    let reloaded = load(&cfg_path).unwrap();
    assert!(!reloaded.voice_subtitles.effective_live_partials());
    assert_eq!(
        reloaded.voice_subtitles.effective_partial_mode(),
        SUBTITLE_PARTIAL_MODE_OFF
    );
    assert_eq!(reloaded.voice_subtitles.partial_interval_ms, 350);

    assert_eq!(
        normalize_voice_subtitle_partial_mode("GARBLED"),
        SUBTITLE_PARTIAL_MODE_GARBLED
    );
    assert_eq!(
        normalize_voice_subtitle_partial_mode("blocks"),
        SUBTITLE_PARTIAL_MODE_BLOCKS
    );
    assert_eq!(
        normalize_voice_subtitle_partial_mode("confirmed"),
        SUBTITLE_PARTIAL_MODE_CONFIRMED
    );
    assert_eq!(
        normalize_voice_subtitle_partial_mode("hidden"),
        SUBTITLE_PARTIAL_MODE_OFF
    );
    assert_eq!(
        normalize_voice_subtitle_partial_mode("italics"),
        SUBTITLE_PARTIAL_MODE_ITALIC
    );
    assert_eq!(normalize_voice_subtitle_partial_mode("unknown"), "");

    for mode in [
        SUBTITLE_PARTIAL_MODE_BLOCKS,
        SUBTITLE_PARTIAL_MODE_GARBLED,
        SUBTITLE_PARTIAL_MODE_CONFIRMED,
        SUBTITLE_PARTIAL_MODE_OFF,
        SUBTITLE_PARTIAL_MODE_ITALIC,
    ] {
        cfg.voice_subtitles.set_partial_mode(mode);
        save(&cfg_path, &cfg).unwrap();
        let got = load(&cfg_path).unwrap();
        assert_eq!(got.voice_subtitles.effective_partial_mode(), mode);
        assert_eq!(
            got.voice_subtitles.effective_live_partials(),
            mode != SUBTITLE_PARTIAL_MODE_OFF
        );
    }

    let legacy_off = VoiceSubtitlesConfig {
        live_partials: Some(false),
        ..Default::default()
    };
    assert_eq!(
        legacy_off.effective_partial_mode(),
        SUBTITLE_PARTIAL_MODE_OFF
    );
    assert!(!legacy_off.effective_live_partials());
}

#[test]
fn test_plugins_config_defaults_clone_and_legacy_load() {
    let mut cfg = Config::default();
    assert!(cfg.plugins.enabled);

    cfg.plugins.extra_paths = vec!["/tmp/extra".into()];
    cfg.plugins.disabled_plugins = vec!["com.example.off".into()];
    cfg.plugins.trusted_native.insert(
        "com.example.nat".into(),
        TrustedNativePlugin {
            sha256: "abc123".into(),
            ..Default::default()
        },
    );
    cfg.plugins.plugin_settings.insert(
        "com.example.nat".into(),
        BTreeMap::from([("k".into(), serde_json::json!("v"))]),
    );

    let mut cloned = cfg.clone();
    cloned.plugins.extra_paths[0] = "/tmp/mutated".into();
    cloned.plugins.disabled_plugins[0] = "mutated".into();
    cloned
        .plugins
        .trusted_native
        .get_mut("com.example.nat")
        .unwrap()
        .sha256 = "mutated".into();
    cloned
        .plugins
        .plugin_settings
        .get_mut("com.example.nat")
        .unwrap()
        .insert("k".into(), serde_json::json!("mutated"));

    assert_eq!(cfg.plugins.extra_paths[0], "/tmp/extra");
    assert_eq!(cfg.plugins.disabled_plugins[0], "com.example.off");
    assert_eq!(
        cfg.plugins.trusted_native["com.example.nat"].sha256,
        "abc123"
    );
    assert_eq!(cfg.plugins.plugin_settings["com.example.nat"]["k"], "v");

    let dir = tempfile::tempdir().unwrap();
    let legacy_path = dir.path().join("legacy_no_plugins.json");
    std::fs::write(&legacy_path, r#"{"version": 2}"#).unwrap();
    let loaded = load(&legacy_path).unwrap();
    assert!(loaded.plugins.enabled);
}

#[test]
fn test_window_geometry_defaults_normalize_and_round_trip() {
    let def = Config::default();
    assert_eq!(def.window_width, DEFAULT_WINDOW_WIDTH);
    assert_eq!(def.window_height, DEFAULT_WINDOW_HEIGHT);
    assert_eq!(def.window_width, 1200);
    assert_eq!(def.window_height, 820);
    assert!(!def.window_maximized);

    assert_eq!(
        normalize_window_size(0, -10),
        (DEFAULT_WINDOW_WIDTH, DEFAULT_WINDOW_HEIGHT)
    );
    assert_eq!(
        normalize_window_size(320, 240),
        (MIN_WINDOW_WIDTH, MIN_WINDOW_HEIGHT)
    );
    assert_eq!(
        normalize_window_size(99999, 99999),
        (MAX_WINDOW_WIDTH, MAX_WINDOW_HEIGHT)
    );

    let dir = tempfile::tempdir().unwrap();
    let store = FileStore::new(Locations::test(dir.path())).unwrap();
    let cfg = Config {
        window_width: 1440,
        window_height: 900,
        window_maximized: true,
        ..Default::default()
    };
    store.save(&cfg).unwrap();
    let loaded = store.load().unwrap();
    assert_eq!(loaded.window_width, 1440);
    assert_eq!(loaded.window_height, 900);
    assert!(loaded.window_maximized);
}

#[test]
fn test_tray_config_defaults_clone_and_round_trip() {
    let def = Config::default();
    assert!(def.tray.effective_keep_in_tray_on_close());
    assert!(!def.tray.start_minimized_to_tray);

    let zero = TrayConfig::default();
    assert!(zero.effective_keep_in_tray_on_close());

    let mut cloned = def.clone();
    cloned.tray.set_keep_in_tray_on_close(false);
    cloned.tray.start_minimized_to_tray = true;
    assert!(def.tray.effective_keep_in_tray_on_close());
    assert!(!def.tray.start_minimized_to_tray);

    let dir = tempfile::tempdir().unwrap();
    let store = FileStore::new(Locations::test(dir.path())).unwrap();
    store.save(&cloned).unwrap();
    let loaded = store.load().unwrap();
    assert!(!loaded.tray.effective_keep_in_tray_on_close());
    assert!(loaded.tray.start_minimized_to_tray);
}

#[test]
fn test_voice_detection_master_toggle_and_gating() {
    let mut cfg = Config::default();
    assert!(cfg.voice_detection.enabled.is_none());
    assert!(!cfg.effective_voice_detection_enabled());

    cfg.voice_subtitles.enabled = true;
    cfg.websocket.subtitles_overlay_enabled = true;
    assert!(cfg.effective_voice_detection_enabled());
    assert!(cfg.effective_voice_subtitles_enabled());
    assert!(cfg.effective_subtitles_overlay_enabled());

    cfg.voice_subtitles.enabled = false;
    cfg.bot.enabled = true;
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-1".into(),
        name: "Hi".into(),
        enabled: true,
        phrase: "hello world".into(),
        action_id: "act-1".into(),
        ..Default::default()
    }];
    assert!(cfg.effective_voice_detection_enabled());
    assert!(cfg.effective_voice_commands_enabled());

    cfg.websocket.enabled = false;
    cfg.voice_subtitles.enabled = true;
    cfg.set_voice_detection_enabled(false);
    assert!(!cfg.effective_voice_detection_enabled());
    assert!(!cfg.effective_voice_subtitles_enabled());
    assert!(!cfg.effective_subtitles_overlay_enabled());
    assert!(!cfg.effective_voice_commands_enabled());
    assert!(!cfg.effective_websocket_features().3);

    let mut cloned = cfg.clone();
    cloned.set_voice_detection_enabled(true);
    assert!(!cfg.effective_voice_detection_enabled());

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let mut loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.voice_detection.enabled, Some(false));
    assert!(loaded.voice_subtitles.enabled);
    assert!(loaded.bot.has_enabled_voice_commands());
    loaded.set_voice_detection_enabled(true);
    assert!(loaded.effective_voice_subtitles_enabled());
    assert!(loaded.effective_subtitles_overlay_enabled());
    assert!(loaded.effective_voice_commands_enabled());

    let mut vd = VoiceDetectionConfig {
        wake_word: "  octo  ".into(),
        wake_window_sec: 1,
        ..Default::default()
    };
    normalize_voice_detection_config(&mut vd);
    assert_eq!(vd.wake_word, "octo");
    assert_eq!(vd.wake_window_sec, 2);
    assert_eq!(vd.effective_wake_window_sec(), 2);
    assert_eq!(
        VoiceDetectionConfig::default().effective_wake_window_sec(),
        DEFAULT_VOICE_WAKE_WINDOW_SEC
    );
    assert!(VoiceDetectionConfig::default().effective_wake_sound_enabled());

    cfg.voice_detection.wake_word = "  octo  ".into();
    cfg.voice_detection.wake_window_sec = 10;
    cfg.voice_detection.set_wake_sound_enabled(false);
    cfg.voice_detection.response_voice_id = "  bm_lewis  ".into();
    cfg.voice_detection.response_speed = 3.5;
    cfg.bot.voice_commands[0].ignore_wake_word = true;

    let mut wake_clone = cfg.clone();
    assert!(!wake_clone.voice_detection.effective_wake_sound_enabled());
    wake_clone.voice_detection.set_wake_sound_enabled(true);
    assert!(!cfg.voice_detection.effective_wake_sound_enabled());

    save(&cfg_path, &cfg).unwrap();
    let loaded_wake = load(&cfg_path).unwrap();
    assert_eq!(loaded_wake.voice_detection.wake_word, "octo");
    assert_eq!(loaded_wake.voice_detection.wake_window_sec, 10);
    assert!(!loaded_wake.voice_detection.effective_wake_sound_enabled());
    assert_eq!(loaded_wake.voice_detection.response_voice_id, "bm_lewis");
    assert_eq!(loaded_wake.voice_detection.response_speed, 2.0);
    assert!(loaded_wake.bot.voice_commands[0].ignore_wake_word);

    let mut vd_neg = VoiceDetectionConfig {
        response_speed: -0.5,
        ..Default::default()
    };
    normalize_voice_detection_config(&mut vd_neg);
    assert_eq!(vd_neg.response_speed, 0.0);

    let mut vd_low = VoiceDetectionConfig {
        response_speed: 0.2,
        ..Default::default()
    };
    normalize_voice_detection_config(&mut vd_low);
    assert_eq!(vd_low.response_speed, 0.5);

    let mut vs_sync = VoiceSubtitlesConfig {
        obs_mute_sync_enabled: true,
        obs_mute_sync_input: "  Mic/Aux  ".into(),
        ..Default::default()
    };
    normalize_voice_subtitles_config(&mut vs_sync);
    assert!(vs_sync.obs_mute_sync_enabled);
    assert_eq!(vs_sync.obs_mute_sync_input, "Mic/Aux");

    cfg.voice_subtitles.obs_mute_sync_enabled = true;
    cfg.voice_subtitles.obs_mute_sync_input = "  Shure MV7  ".into();
    cfg.bot.triggers.push(BotTriggerDef {
        id: "tr-obs-mute".into(),
        name: "Mic Mute".into(),
        enabled: true,
        source: "obs_event".into(),
        event_kind: "InputMuteStateChanged".into(),
        obs_input_filter: "Mic/Aux".into(),
        obs_mute_state: "muted".into(),
        action_id: "act-1".into(),
        ..Default::default()
    });
    save(&cfg_path, &cfg).unwrap();
    let loaded_sync = load(&cfg_path).unwrap();
    assert!(loaded_sync.audio.obs_mic_mute_sync_enabled);
    assert_eq!(loaded_sync.audio.obs_mic_mute_sync_input, "Shure MV7");
    assert!(!loaded_sync.voice_subtitles.obs_mute_sync_enabled);
    assert_eq!(loaded_sync.voice_subtitles.obs_mute_sync_input, "");
    assert!(loaded_sync.effective_obs_mic_mute_sync_enabled());
    assert_eq!(loaded_sync.effective_obs_mic_mute_sync_input(), "Shure MV7");
    assert_eq!(loaded_sync.bot.triggers[0].obs_input_filter, "Mic/Aux");
    assert_eq!(loaded_sync.bot.triggers[0].obs_mute_state, "muted");
}

#[test]
fn test_bot_obs_sub_action_clone_and_round_trip() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-obs".into(),
        name: "Enhance".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "sa-obs-1".into(),
            kind: "obs".into(),
            enabled: true,
            obs_operation: "set_transform".into(),
            obs_mode: "show".into(),
            obs_scene: "Main".into(),
            obs_source: "Camera".into(),
            obs_filter: "ColorGrade".into(),
            obs_input: "Mic/Aux".into(),
            obs_volume_pct: 65.5,
            obs_transition: "Fade".into(),
            obs_duration_ms: 450,
            obs_zoom_factor: 1.5,
            obs_request_type: "TriggerHotkeyByName".into(),
            obs_request_data: r#"{"hotkeyName":"OBSBasic.Screenshot"}"#.into(),
            obs_transform: Some(BotOBSTransform {
                position_x: Some(120.5),
                scale_x: Some(1.75),
                crop_top: Some(12.0),
                ..Default::default()
            }),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let mut cloned = cfg.clone();
    cloned.bot.actions[0].sub_actions[0]
        .obs_transform
        .as_mut()
        .unwrap()
        .position_x = Some(999.0);
    assert_eq!(
        cfg.bot.actions[0].sub_actions[0]
            .obs_transform
            .as_ref()
            .unwrap()
            .position_x,
        Some(120.5)
    );

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    let sa = &loaded.bot.actions[0].sub_actions[0];
    assert_eq!(sa.obs_operation, "set_transform");
    assert_eq!(sa.obs_mode, "show");
    assert_eq!(sa.obs_scene, "Main");
    assert_eq!(sa.obs_source, "Camera");
    assert_eq!(sa.obs_filter, "ColorGrade");
    assert_eq!(sa.obs_input, "Mic/Aux");
    assert_eq!(sa.obs_volume_pct, 65.5);
    assert_eq!(sa.obs_transition, "Fade");
    assert_eq!(sa.obs_duration_ms, 450);
    assert_eq!(sa.obs_zoom_factor, 1.5);
    assert_eq!(sa.obs_request_type, "TriggerHotkeyByName");
    assert_eq!(
        sa.obs_request_data,
        r#"{"hotkeyName":"OBSBasic.Screenshot"}"#
    );
    let tf = sa.obs_transform.as_ref().unwrap();
    assert_eq!(tf.position_x, Some(120.5));
    assert_eq!(tf.scale_x, Some(1.75));
    assert_eq!(tf.crop_top, Some(12.0));
    assert_eq!(tf.position_y, None);
}

#[test]
fn test_bot_variable_declarations_normalize_clone_and_round_trip() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "  ".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "string".into(),
            default_value: "ignored".into(),
            sensitive: false,
        },
        BotVariableDef {
            name: " totalHugs ".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "integer".into(),
            default_value: "10".into(),
            sensitive: false,
        },
        BotVariableDef {
            name: "streamDeaths".into(),
            group: String::new(),
            scope: "global_ephemeral".into(),
            kind: "int".into(),
            default_value: "0".into(),
            sensitive: false,
        },
        BotVariableDef {
            name: "streamDeaths".into(),
            group: String::new(),
            scope: "session".into(),
            kind: "int".into(),
            default_value: "5".into(),
            sensitive: false,
        },
    ];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-vars".into(),
        name: "Local Test".into(),
        enabled: true,
        variables: vec![
            BotVariableDef {
                name: " localStep ".into(),
                group: String::new(),
                scope: "global".into(),
                kind: "float".into(),
                default_value: "1.5".into(),
                sensitive: false,
            },
            BotVariableDef {
                name: String::new(),
                group: String::new(),
                scope: "action".into(),
                kind: "string".into(),
                default_value: "skip".into(),
                sensitive: false,
            },
        ],
        ..Default::default()
    }];

    normalize_bot_automation_config(&mut cfg.bot);
    assert_eq!(cfg.bot.variables.len(), 2);
    assert_eq!(cfg.bot.variables[0].name, "totalHugs");
    assert_eq!(cfg.bot.variables[0].scope, "global");
    assert_eq!(cfg.bot.variables[0].kind, "int");
    assert_eq!(cfg.bot.variables[1].name, "streamDeaths");
    assert_eq!(cfg.bot.variables[1].scope, "session");
    assert_eq!(cfg.bot.variables[1].default_value, "5");
    assert_eq!(cfg.bot.actions[0].variables.len(), 1);
    assert_eq!(cfg.bot.actions[0].variables[0].scope, "action");
    assert_eq!(cfg.bot.actions[0].variables[0].name, "localStep");

    let mut cloned = cfg.clone();
    cloned.bot.variables[0].default_value = "999".into();
    cloned.bot.actions[0].variables[0].default_value = "9.9".into();
    assert_eq!(cfg.bot.variables[0].default_value, "10");
    assert_eq!(cfg.bot.actions[0].variables[0].default_value, "1.5");

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.bot.variables.len(), 2);
    assert_eq!(loaded.bot.actions[0].variables.len(), 1);
}

#[test]
fn test_normalize_bot_variables_auto_promotes_json_array_list() {
    let mut cfg = Config::default();
    cfg.bot.variables = vec![
        BotVariableDef {
            name: "streamers".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "string".into(),
            default_value: "[]".into(),
            sensitive: false,
        },
        BotVariableDef {
            name: "vips".into(),
            group: String::new(),
            scope: "session".into(),
            kind: "string".into(),
            default_value: r#"["Alice"]"#.into(),
            sensitive: false,
        },
        BotVariableDef {
            name: "tag".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "string".into(),
            default_value: "[VIP]".into(),
            sensitive: false,
        },
        BotVariableDef {
            name: "empty".into(),
            group: String::new(),
            scope: "global".into(),
            kind: "string".into(),
            default_value: String::new(),
            sensitive: false,
        },
    ];
    normalize_bot_automation_config(&mut cfg.bot);

    let got: BTreeMap<_, _> = cfg
        .bot
        .variables
        .iter()
        .map(|v| (v.name.as_str(), v.kind.as_str()))
        .collect();
    assert_eq!(got["streamers"], "list");
    assert_eq!(got["vips"], "list");
    assert_eq!(got["tag"], "string");
    assert_eq!(got["empty"], "string");
}

#[test]
fn test_bot_action_test_args_normalize_clone_and_round_trip() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-test".into(),
        name: "Lookup Test".into(),
        group: "  Shoutouts  ".into(),
        enabled: true,
        test_args: BTreeMap::from([
            (" %arg0% ".into(), "@KarenChauDesigns".into()),
            ("targetUser".into(), "KarenChauDesigns".into()),
            ("   ".into(), "ignored".into()),
            ("%%".into(), "ignored".into()),
        ]),
        ..Default::default()
    }];

    normalize_bot_automation_config(&mut cfg.bot);
    assert_eq!(cfg.bot.actions[0].group, "Shoutouts");
    let want = BTreeMap::from([
        ("arg0".to_string(), "@KarenChauDesigns".to_string()),
        ("targetUser".to_string(), "KarenChauDesigns".to_string()),
    ]);
    assert_eq!(cfg.bot.actions[0].test_args, want);

    let mut cloned = cfg.clone();
    cloned.bot.actions[0]
        .test_args
        .insert("arg0".into(), "@Other".into());
    assert_eq!(cfg.bot.actions[0].test_args["arg0"], "@KarenChauDesigns");

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.bot.actions[0].group, "Shoutouts");
    assert_eq!(loaded.bot.actions[0].test_args, want);
}

#[test]
fn test_plugin_overlay_styles_clone_and_round_trip() {
    let mut cfg = Config::default();
    let key = "com.example.dj:now_playing";
    cfg.websocket.plugin_overlay_styles.insert(
        key.into(),
        PluginOverlayStyle {
            values: BTreeMap::from([
                ("accent_color".into(), serde_json::json!("#38BDF8")),
                ("opacity".into(), serde_json::json!(90.0)),
                ("show_thumbnail".into(), serde_json::json!(true)),
            ]),
            custom_css: ".card { border-radius: 16px; }".into(),
            use_host_theme: true,
            hide_card_borders: false,
        },
    );

    let mut cloned = cfg.clone();
    let entry = cloned.websocket.plugin_overlay_styles.get_mut(key).unwrap();
    entry
        .values
        .insert("accent_color".into(), serde_json::json!("#FF0000"));
    entry.custom_css = ".card { opacity: 0; }".into();

    assert_eq!(
        cfg.websocket.plugin_overlay_styles[key].values["accent_color"],
        "#38BDF8"
    );
    assert_eq!(
        cfg.websocket.plugin_overlay_styles[key].custom_css,
        ".card { border-radius: 16px; }"
    );

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    let got = &loaded.websocket.plugin_overlay_styles[key];
    assert!(got.use_host_theme);
    assert_eq!(got.custom_css, ".card { border-radius: 16px; }");
    assert_eq!(got.values["accent_color"], "#38BDF8");
    assert_eq!(got.values["show_thumbnail"], true);
}

#[test]
fn test_bot_trigger_and_redemption_sub_action_clone_and_round_trip() {
    let mut cfg = Config::default();
    cfg.bot.enabled = true;
    cfg.bot.triggers = vec![BotTriggerDef {
        id: "tr-1".into(),
        name: "Hydrate".into(),
        enabled: true,
        source: "platform_event".into(),
        event_kind: "redemption".into(),
        platform: "twitch".into(),
        min_amount: 100.0,
        max_amount: 500.0,
        reward_filter: "Hydrate".into(),
        item_filter_mode: "contains".into(),
        cooldown_sec: 15,
        user_cooldown_sec: 60,
        consume_tts: true,
        action_id: "act-1".into(),
        ..Default::default()
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "act-1".into(),
        name: "Handle Redemption".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "sa-1".into(),
            kind: "redemption_status".into(),
            enabled: true,
            platform: "twitch".into(),
            redemption_status: "CANCELED".into(),
            reward_id: "rew-custom".into(),
            redemption_id: "%redemptionId%".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let mut cloned = cfg.clone();
    cloned.bot.triggers[0].max_amount = 999.0;
    cloned.bot.triggers[0].consume_tts = false;
    cloned.bot.actions[0].sub_actions[0].redemption_status = "FULFILLED".into();
    assert_eq!(cfg.bot.triggers[0].max_amount, 500.0);
    assert!(cfg.bot.triggers[0].consume_tts);
    assert_eq!(
        cfg.bot.actions[0].sub_actions[0].redemption_status,
        "CANCELED"
    );

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    let tr = &loaded.bot.triggers[0];
    assert_eq!(tr.min_amount, 100.0);
    assert_eq!(tr.max_amount, 500.0);
    assert_eq!(tr.item_filter_mode, "contains");
    assert_eq!(tr.user_cooldown_sec, 60);
    assert!(tr.consume_tts);
    let sa = &loaded.bot.actions[0].sub_actions[0];
    assert_eq!(sa.redemption_status, "CANCELED");
    assert_eq!(sa.reward_id, "rew-custom");
    assert_eq!(sa.redemption_id, "%redemptionId%");
}

#[test]
fn test_chat_overlay_fade_seconds_normalization_and_persistence() {
    assert_eq!(normalize_chat_overlay_fade_seconds(-10), 0);
    assert_eq!(normalize_chat_overlay_fade_seconds(0), 0);
    assert_eq!(normalize_chat_overlay_fade_seconds(45), 45);
    assert_eq!(normalize_chat_overlay_fade_seconds(9999), 3600);

    let mut cfg = Config::default();
    assert_eq!(cfg.websocket.chat_overlay_fade_seconds, 0);
    cfg.websocket.chat_overlay_fade_seconds = 120;
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    assert_eq!(
        load(&cfg_path).unwrap().websocket.chat_overlay_fade_seconds,
        120
    );

    cfg.websocket.chat_overlay_fade_seconds = 7200;
    save(&cfg_path, &cfg).unwrap();
    assert_eq!(
        load(&cfg_path).unwrap().websocket.chat_overlay_fade_seconds,
        3600
    );

    cfg.websocket.chat_overlay_show_tiktok_likes_counter = true;
    cfg.websocket.chat_overlay_show_tiktok_likes_feed = true;
    cfg.websocket.chat_overlay_summary_position = "TOP".into();
    cfg.websocket.chat_overlay_scroll_direction = "DOWN".into();
    save(&cfg_path, &cfg).unwrap();
    let loaded_likes = load(&cfg_path).unwrap();
    assert!(
        loaded_likes
            .websocket
            .chat_overlay_show_tiktok_likes_counter
    );
    assert!(loaded_likes.websocket.chat_overlay_show_tiktok_likes_feed);
    assert_eq!(
        loaded_likes.websocket.chat_overlay_summary_position,
        SUMMARY_POSITION_TOP
    );
    assert_eq!(
        loaded_likes.websocket.chat_overlay_scroll_direction,
        SCROLL_DIRECTION_DOWN
    );
}

#[test]
fn test_overlay_and_log_layout_normalizers_and_round_trip() {
    assert_eq!(
        normalize_chat_overlay_summary_position(""),
        SUMMARY_POSITION_BOTTOM
    );
    assert_eq!(
        normalize_chat_overlay_summary_position("TOP"),
        SUMMARY_POSITION_TOP
    );
    assert_eq!(
        normalize_chat_overlay_scroll_direction(""),
        SCROLL_DIRECTION_UP
    );
    assert_eq!(
        normalize_chat_overlay_scroll_direction("DOWN"),
        SCROLL_DIRECTION_DOWN
    );

    assert_eq!(normalize_log_scroll_direction(""), SCROLL_DIRECTION_DOWN);
    assert_eq!(normalize_log_scroll_direction("UP"), SCROLL_DIRECTION_UP);
    assert_eq!(normalize_log_summary_position(""), SUMMARY_POSITION_TOP);
    assert_eq!(
        normalize_log_summary_position("BOTTOM"),
        SUMMARY_POSITION_BOTTOM
    );

    assert_eq!(normalize_preset_scroll_direction("invalid"), "");
    assert_eq!(normalize_preset_scroll_direction("UP"), SCROLL_DIRECTION_UP);
    assert_eq!(normalize_preset_summary_position("invalid"), "");
    assert_eq!(
        normalize_preset_summary_position("BOTTOM"),
        SUMMARY_POSITION_BOTTOM
    );
    assert_eq!(normalize_preset_group_messages("invalid"), "");
    for raw in ["on", "ON", "true", "1", "yes"] {
        assert_eq!(normalize_preset_group_messages(raw), PRESET_TOGGLE_ON);
    }
    for raw in ["off", "OFF", "false", "0", "no"] {
        assert_eq!(normalize_preset_group_messages(raw), PRESET_TOGGLE_OFF);
    }

    let mut cfg = Config::default();
    assert!(!cfg.websocket.chat_overlay_group_messages);
    assert!(!cfg.logging.group_consecutive_messages);
    cfg.websocket.chat_overlay_summary_position = "bogus".into();
    cfg.websocket.chat_overlay_scroll_direction = "bogus".into();
    cfg.websocket.chat_overlay_group_messages = true;
    cfg.logging.chat_scroll_direction = "UP".into();
    cfg.logging.summary_position = "BOTTOM".into();
    cfg.logging.group_consecutive_messages = true;
    cfg.logging.live_logs = vec![
        LiveLogPreset {
            id: "p1".into(),
            name: "Preset 1".into(),
            session_mode: "latest".into(),
            scroll_direction: "DOWN".into(),
            summary_position: "TOP".into(),
            group_messages: "TRUE".into(),
            ..Default::default()
        },
        LiveLogPreset {
            id: "p2".into(),
            name: "Preset 2".into(),
            session_mode: "all".into(),
            scroll_direction: "weird".into(),
            summary_position: "weird".into(),
            group_messages: "weird".into(),
            ..Default::default()
        },
        LiveLogPreset {
            id: "p3".into(),
            name: "Preset 3".into(),
            session_mode: "all".into(),
            group_messages: "OFF".into(),
            ..Default::default()
        },
    ];

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();

    assert_eq!(
        loaded.websocket.chat_overlay_summary_position,
        SUMMARY_POSITION_BOTTOM
    );
    assert_eq!(
        loaded.websocket.chat_overlay_scroll_direction,
        SCROLL_DIRECTION_UP
    );
    assert!(loaded.websocket.chat_overlay_group_messages);
    assert_eq!(loaded.logging.chat_scroll_direction, SCROLL_DIRECTION_UP);
    assert_eq!(loaded.logging.summary_position, SUMMARY_POSITION_BOTTOM);
    assert!(loaded.logging.group_consecutive_messages);
    assert_eq!(loaded.logging.live_logs.len(), 3);
    assert_eq!(
        loaded.logging.live_logs[0].scroll_direction,
        SCROLL_DIRECTION_DOWN
    );
    assert_eq!(
        loaded.logging.live_logs[0].summary_position,
        SUMMARY_POSITION_TOP
    );
    assert_eq!(loaded.logging.live_logs[0].group_messages, PRESET_TOGGLE_ON);
    assert_eq!(loaded.logging.live_logs[1].scroll_direction, "");
    assert_eq!(loaded.logging.live_logs[1].summary_position, "");
    assert_eq!(loaded.logging.live_logs[1].group_messages, "");
    assert_eq!(
        loaded.logging.live_logs[2].group_messages,
        PRESET_TOGGLE_OFF
    );
}

#[test]
fn test_translation_ignore_phrases_config() {
    let mut cfg = Config::default();
    cfg.translation.ignore_phrases = vec![
        "  (hi, hello) nana ".into(),
        String::new(),
        "HI, HELLO) NANA".into(),
        "(HI, HELLO) NANA".into(),
        "nana".into(),
    ];
    normalize_translation_providers(&mut cfg.translation);

    let want = vec!["(hi, hello) nana", "HI, HELLO) NANA", "nana"];
    assert_eq!(cfg.translation.ignore_phrases, want);

    let mut cloned = cfg.clone();
    cloned.translation.ignore_phrases[0] = "mutated".into();
    assert_eq!(cfg.translation.ignore_phrases[0], "(hi, hello) nana");

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.translation.ignore_phrases, want);
}

#[test]
fn test_ignore_broadcaster_persistence_and_backup() {
    let mut cfg = Config::default();
    cfg.bots.ignore_broadcaster = true;

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert!(loaded.bots.ignore_broadcaster);

    let cur = Config::default();
    let bundle = BackupBundle {
        format: BACKUP_FORMAT.into(),
        bundle_version: CURRENT_BUNDLE_VERSION,
        app_version: String::new(),
        schema_version: CURRENT_VERSION,
        exported_at: String::new(),
        config: loaded,
    };
    let opts = ImportOptions {
        include_blocked_words_and_bots: true,
        ..Default::default()
    };
    let merged = apply_backup(&cur, &bundle, &opts).unwrap();
    assert!(merged.bots.ignore_broadcaster);
}

#[test]
fn test_custom_voice_blends_normalize_clone_and_migrate() {
    let raw = vec![
        CustomVoiceBlend {
            id: String::new(),
            name: "  Warm Narrator  ".into(),
            family: "kokoro_intl".into(),
            voice_a: "af_bella".into(),
            voice_b: "am_adam".into(),
            weight_b: 1.5,
            gender: "F".into(),
            pitch: 0.0,
        },
        CustomVoiceBlend {
            id: String::new(),
            name: "Warm Narrator".into(),
            family: "kokoro".into(),
            voice_a: "af_sarah".into(),
            voice_b: "am_michael".into(),
            weight_b: -0.2,
            gender: "invalid".into(),
            pitch: 0.0,
        },
        CustomVoiceBlend {
            id: "supertonic_blend:calm_host".into(),
            name: "Calm Host".into(),
            family: "supertonic".into(),
            voice_a: "supertonic:f1".into(),
            voice_b: "supertonic:m2".into(),
            weight_b: 0.35,
            gender: "n".into(),
            pitch: 0.0,
        },
        CustomVoiceBlend {
            id: String::new(),
            name: "Ignored Unsupported".into(),
            family: "piper".into(),
            voice_a: "piper:spk_0".into(),
            voice_b: "piper:spk_1".into(),
            weight_b: 0.5,
            gender: String::new(),
            pitch: 0.0,
        },
    ];

    let norm = normalize_custom_voice_blends(&raw);
    assert_eq!(norm.len(), 3);
    assert_eq!(norm[0].id, "kokoro_blend:warm_narrator");
    assert_eq!(norm[0].family, "kokoro");
    assert_eq!(norm[0].weight_b, 1.0);
    assert_eq!(norm[0].gender, "f");
    assert_eq!(norm[1].id, "kokoro_blend:warm_narrator_2");
    assert_eq!(norm[1].weight_b, 0.0);
    assert_eq!(norm[1].gender, "");
    assert_eq!(norm[2].id, "supertonic_blend:calm_host");
    assert_eq!(norm[2].family, "supertonic");
    assert_eq!(norm[2].gender, "n");

    assert_eq!(voice_family_from_id("kokoro_blend:warm_narrator"), "kokoro");
    assert_eq!(
        voice_family_from_id("supertonic_blend:calm_host"),
        "supertonic"
    );

    let mut cfg = Config::default();
    cfg.tts.enabled_models = vec!["supertonic".into()];
    cfg.tts.custom_blends = raw;
    cfg.global_chat_rules.default_voice = "kokoro_blend:warm_narrator".into();
    cfg.viewers.insert(
        "twitch:alice".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "alice".into(),
            voice: "supertonic_blend:calm_host".into(),
            ..Default::default()
        },
    );

    let mut cloned = cfg.clone();
    cloned.tts.custom_blends[0].name = "Mutated".into();
    assert_eq!(cfg.tts.custom_blends[0].name, "  Warm Narrator  ");

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(loaded.tts.custom_blends.len(), 3);
    assert!(loaded.tts.enabled_models.contains(&"kokoro".to_string()));
    assert!(loaded
        .tts
        .enabled_models
        .contains(&"supertonic".to_string()));
}

#[test]
fn test_auto_blend_and_reserved_voice_config_normalization() {
    assert_eq!(normalize_auto_blend_count(-5), 0);
    assert_eq!(normalize_auto_blend_count(40), 40);
    assert_eq!(normalize_auto_blend_count(250), MAX_AUTO_BLEND_COUNT);

    let mut cfg = Config::default();
    cfg.global_chat_rules.auto_blend_count = 150;
    cfg.global_chat_rules.avoid_reserved_chatter_voices = true;

    let cloned = cfg.clone();
    assert_eq!(cloned.global_chat_rules.auto_blend_count, 150);
    assert!(cloned.global_chat_rules.avoid_reserved_chatter_voices);

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(
        loaded.global_chat_rules.auto_blend_count,
        MAX_AUTO_BLEND_COUNT
    );
    assert!(loaded.global_chat_rules.avoid_reserved_chatter_voices);
}

#[test]
fn test_audio_outputs_normalization_lookup_clone_and_backup() {
    let norm = normalize_audio_outputs(&[
        AudioOutputDef {
            id: String::new(),
            name: String::new(),
            device_id: String::new(),
            device_name: String::new(),
            volume: 0.0,
        },
        AudioOutputDef {
            id: " ".into(),
            name: "Headphones".into(),
            device_id: " dev-hp ".into(),
            device_name: " GoXLR Headphones ".into(),
            volume: 1.5,
        },
        AudioOutputDef {
            id: "hp".into(),
            name: "Stream Alerts".into(),
            device_id: String::new(),
            device_name: String::new(),
            volume: 0.5,
        },
        AudioOutputDef {
            id: "HP".into(),
            name: "Duplicate Ignored".into(),
            device_id: String::new(),
            device_name: String::new(),
            volume: 0.9,
        },
        AudioOutputDef {
            id: String::new(),
            name: String::new(),
            device_id: String::new(),
            device_name: "Empty Dropped".into(),
            volume: 0.0,
        },
    ]);
    assert_eq!(norm.len(), 2);
    assert_eq!(norm[0].id, "out-2");
    assert_eq!(norm[0].name, "Headphones");
    assert_eq!(norm[0].device_id, "dev-hp");
    assert_eq!(norm[0].volume, 1.0);
    assert_eq!(norm[1].id, "hp");
    assert_eq!(norm[1].name, "Stream Alerts");
    assert_eq!(norm[1].volume, 0.5);

    let mut cfg = Config::default();
    cfg.audio.outputs = vec![AudioOutputDef {
        id: "hp".into(),
        name: "Private Headphones".into(),
        device_id: "wasapi-hp".into(),
        device_name: "Headphones (GoXLR)".into(),
        volume: 0.75,
    }];
    cfg.bot.actions = vec![BotActionDef {
        id: "a1".into(),
        name: "Mute Reminder".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "s1".into(),
            kind: "play_sound".into(),
            enabled: true,
            sound_preset: "double_beep".into(),
            sound_volume: 0.85,
            audio_output_id: "hp".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let mut cloned = cfg.clone();
    cloned.audio.outputs[0].name = "Mutated".into();
    assert_eq!(cfg.audio.outputs[0].name, "Private Headphones");

    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    save(&cfg_path, &cfg).unwrap();
    let loaded = load(&cfg_path).unwrap();

    let found_id = loaded.audio.find_audio_output("HP").unwrap();
    assert_eq!(found_id.device_id, "wasapi-hp");
    assert_eq!(found_id.volume, 0.75);
    let found_name = loaded
        .audio
        .find_audio_output("private headphones")
        .unwrap();
    assert_eq!(found_name.id, "hp");
    let sa = &loaded.bot.actions[0].sub_actions[0];
    assert_eq!(sa.sound_preset, "double_beep");
    assert_eq!(sa.sound_volume, 0.85);
    assert_eq!(sa.audio_output_id, "hp");

    let mut cur = Config::default();
    cur.audio.outputs = vec![AudioOutputDef {
        id: "hp".into(),
        name: "Headphones".into(),
        device_id: "local-dev-id".into(),
        device_name: "Local GoXLR".into(),
        volume: 0.6,
    }];
    let mut incoming = Config::default();
    incoming.audio.outputs = vec![AudioOutputDef {
        id: "hp".into(),
        name: "Private Phones".into(),
        device_id: "remote-dev-id".into(),
        device_name: "Remote Audio".into(),
        volume: 0.9,
    }];
    restore_machine_specific_settings(&cur, &mut incoming);
    assert_eq!(incoming.audio.outputs[0].device_id, "local-dev-id");
    assert_eq!(incoming.audio.outputs[0].device_name, "Local GoXLR");
    assert_eq!(incoming.audio.outputs[0].volume, 0.9);
}

#[test]
fn test_normalize_custom_voice_blends_caps_at_100() {
    let many: Vec<CustomVoiceBlend> = (0..MAX_CUSTOM_VOICE_BLENDS + 15)
        .map(|i| CustomVoiceBlend {
            id: String::new(),
            name: format!("Blend {i:03}"),
            family: "kokoro".into(),
            voice_a: "af_bella".into(),
            voice_b: "am_adam".into(),
            weight_b: 0.5,
            gender: String::new(),
            pitch: 0.0,
        })
        .collect();
    let norm = normalize_custom_voice_blends(&many);
    assert_eq!(norm.len(), MAX_CUSTOM_VOICE_BLENDS);
    assert_eq!(norm[0].name, "Blend 000");
    assert_eq!(norm[MAX_CUSTOM_VOICE_BLENDS - 1].name, "Blend 099");
}

#[test]
fn test_spatial_audio_config_defaults_normalization_and_round_trip() {
    let def = Config::default();
    assert!(!def.audio.spatial_audio.enabled);
    assert_eq!(
        def.audio.spatial_audio.stage_width_deg,
        DEFAULT_SPATIAL_STAGE_WIDTH_DEG
    );
    assert_eq!(
        def.audio.spatial_audio.distance_m,
        DEFAULT_SPATIAL_DISTANCE_M
    );
    assert_eq!(
        def.audio.spatial_audio.room_ambience,
        DEFAULT_SPATIAL_ROOM_AMBIENCE
    );
    assert!(!def.audio.spatial_audio.spatialize_alerts);

    let clamped = normalize_spatial_audio_config(SpatialAudioConfig {
        enabled: true,
        stage_width_deg: 120.0,
        distance_m: 12.0,
        room_ambience: 1.8,
        spatialize_alerts: true,
    });
    assert_eq!(clamped.stage_width_deg, MAX_SPATIAL_STAGE_WIDTH_DEG);
    assert_eq!(clamped.distance_m, MAX_SPATIAL_DISTANCE_M);
    assert_eq!(clamped.room_ambience, 1.0);

    let clamped_low = normalize_spatial_audio_config(SpatialAudioConfig {
        enabled: false,
        stage_width_deg: 10.0,
        distance_m: 0.2,
        room_ambience: -0.5,
        spatialize_alerts: false,
    });
    assert_eq!(clamped_low.stage_width_deg, MIN_SPATIAL_STAGE_WIDTH_DEG);
    assert_eq!(clamped_low.distance_m, MIN_SPATIAL_DISTANCE_M);
    assert_eq!(clamped_low.room_ambience, 0.0);

    let dir = tempfile::tempdir().unwrap();
    let legacy_path = dir.path().join("legacy_spatial.json");
    std::fs::write(&legacy_path, r#"{"version": 1, "audio": {"volume": 0.9}}"#).unwrap();
    let legacy_loaded = load(&legacy_path).unwrap();
    assert_eq!(
        legacy_loaded.audio.spatial_audio.stage_width_deg,
        DEFAULT_SPATIAL_STAGE_WIDTH_DEG
    );
    assert_eq!(
        legacy_loaded.audio.spatial_audio.distance_m,
        DEFAULT_SPATIAL_DISTANCE_M
    );
    assert_eq!(
        legacy_loaded.audio.spatial_audio.room_ambience,
        DEFAULT_SPATIAL_ROOM_AMBIENCE
    );

    let dry_path = dir.path().join("dry_spatial.json");
    let mut cfg = Config::default();
    cfg.audio.spatial_audio = SpatialAudioConfig {
        enabled: true,
        stage_width_deg: 85.0,
        distance_m: 4.5,
        room_ambience: 0.0,
        spatialize_alerts: true,
    };
    save(&dry_path, &cfg).unwrap();
    let dry_loaded = load(&dry_path).unwrap();
    assert!(dry_loaded.audio.spatial_audio.enabled);
    assert_eq!(dry_loaded.audio.spatial_audio.stage_width_deg, 85.0);
    assert_eq!(dry_loaded.audio.spatial_audio.distance_m, 4.5);
    assert_eq!(dry_loaded.audio.spatial_audio.room_ambience, 0.0);
    assert!(dry_loaded.audio.spatial_audio.spatialize_alerts);
}

#[test]
fn test_unknown_top_level_fields_preserved_round_trip() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("future.json");
    std::fs::write(
        &cfg_path,
        r#"{"version": 2, "future_feature": {"enabled": true, "threshold": 42}}"#,
    )
    .unwrap();
    let loaded = load(&cfg_path).unwrap();
    assert_eq!(
        loaded.extra.get("future_feature"),
        Some(&serde_json::json!({"enabled": true, "threshold": 42}))
    );
    save(&cfg_path, &loaded).unwrap();
    let raw: serde_json::Value =
        serde_json::from_slice(&std::fs::read(&cfg_path).unwrap()).unwrap();
    assert_eq!(raw["future_feature"]["threshold"], 42);
}

#[test]
fn test_json_omitzero_and_schema_field_names() {
    let cfg = Config::default();
    let val = serde_json::to_value(&cfg).unwrap();
    assert_eq!(val["version"], 2);
    assert!(val.get("loaded_schema_version").is_none());
    assert!(val.get("voice_detection").is_none());
    assert_eq!(val["tray"]["keep_in_tray_on_close"], true);

    let cfg_no_tray = Config {
        tray: TrayConfig::default(),
        ..Default::default()
    };
    let val_no_tray = serde_json::to_value(&cfg_no_tray).unwrap();
    assert!(val_no_tray.get("tray").is_none());

    // Ensure snake_case fields match Go JSON tags exactly
    assert_eq!(val["global_chat_rules"]["default_voice"], "supertonic:f1");
    assert_eq!(val["global_chat_rules"]["coalesce_consecutive_seconds"], 20);
    assert_eq!(val["websocket"]["port"], 8765);
    assert_eq!(val["bot"]["obs"]["port"], 4455);
    assert_eq!(val["bot"]["streamerbot"]["server_port"], 8080);
    assert_eq!(val["remote"]["tts_models"][0], "kokoro");
}
