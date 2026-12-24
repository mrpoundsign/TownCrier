//! Tests ported from Go `pkg/config/backup_test.go`.
//!
//! Go `Test*` checklist (6/6):
//! - [x] `TestExportAndParseBackupScrubsSecrets`
//! - [x] `TestParseRawConfigFileAsBackup`
//! - [x] `TestApplyBackupSelectiveMergeAndFullRestore`
//! - [x] `TestConfigSchemaPreMigrationBackupAndDowngradeDetection`
//! - [x] `TestProgressiveLegacyTranslationUpgradeAndBackupMerge`
//! - [x] `TestBackupTranslationIgnorePhrases`

use crate::*;

#[test]
fn test_export_and_parse_backup_scrubs_secrets() {
    let dir = tempfile::tempdir().unwrap();
    let loc = Locations::test(dir.path());
    let backup_path = loc
        .config_path()
        .unwrap()
        .parent()
        .unwrap()
        .join("backup.json");

    let mut cfg = Config::default();
    cfg.websocket.auth_token = "super-secret-ws-token".into();
    cfg.translation.api_key = "legacy-secret-key".into();
    for p in &mut cfg.translation.providers {
        p.api_key = format!("provider-secret-{}", p.provider);
    }
    cfg.viewers.insert(
        "twitch:alice".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "alice".into(),
            voice: "kokoro:af_heart".into(),
            speed: 1.15,
            ..Default::default()
        },
    );
    cfg.safety.blocked_words = vec!["badword1".into(), "badword2".into()];
    cfg.bots.custom_bots = vec!["mycustombot".into()];

    write_backup_file(&backup_path, &cfg, "0.0.9").unwrap();

    // Verify original cfg was not mutated
    assert_eq!(cfg.websocket.auth_token, "super-secret-ws-token");

    let raw_str = std::fs::read_to_string(&backup_path).unwrap();
    assert!(!raw_str.contains("super-secret-ws-token"));
    assert!(!raw_str.contains("legacy-secret-key"));
    assert!(!raw_str.contains("provider-secret-"));

    let bundle = read_backup_file(&backup_path).unwrap();
    assert_eq!(bundle.format, BACKUP_FORMAT);
    assert_eq!(bundle.app_version, "0.0.9");
    assert_eq!(bundle.schema_version, CURRENT_VERSION);

    let summary = summarize_backup(&bundle);
    assert_eq!(summary.viewer_count, 1);
    assert_eq!(summary.blocked_word_count, 2);
    assert_eq!(summary.custom_bot_count, 1);
}

#[test]
fn test_parse_raw_config_file_as_backup() {
    let dir = tempfile::tempdir().unwrap();
    let loc = Locations::test(dir.path());
    let mut cfg = Config::default();
    cfg.global_chat_rules.default_voice = "piper:0".into();
    cfg.bots.custom_bots = vec![" streamelements_custom ".into()];

    save(loc.config_path().unwrap(), &cfg).unwrap();

    let bundle = read_backup_file(loc.config_path().unwrap()).unwrap();
    assert_eq!(bundle.config.global_chat_rules.default_voice, "piper:0");
    assert!(bundle
        .config
        .tts
        .enabled_models
        .contains(&"piper".to_string()));
}

#[test]
fn test_apply_backup_selective_merge_and_full_restore() {
    let store = MemoryStore::new(Some(Config::default()));
    let mut current = store.load().unwrap();

    current.audio.device_id = "local-wasapi-id".into();
    current.audio.device_name = "Local OBS Virtual Cable".into();
    current.tts.model_path = r"C:\LocalModels".into();
    current.tts.use_gpu = true;
    current.tts.num_threads = 8;
    current.tts.preset = "high_quality".into();
    current.tts.alert_sound_path = r"C:\LocalSounds\alert.wav".into();
    current.translation.chime_sound_path = r"C:\LocalSounds\chime.wav".into();
    current.logging.db_path = r"C:\LocalLogs\events.db".into();
    current.websocket.auth_token = "local-ws-secret".into();
    current.viewers.insert(
        "twitch:existing_user".into(),
        ViewerConfig {
            platform: "twitch".into(),
            user_id: "existing_user".into(),
            voice: "supertonic:m1".into(),
            speed: 1.0,
            ..Default::default()
        },
    );
    current.safety.blocked_words = vec!["SpamWord".into(), "SharedWord".into()];
    current.bots.custom_bots = vec!["localbot".into(), "sharedbot".into()];

    let mut incoming = Config::default();
    incoming.audio.device_id = "other-pc-id".into();
    incoming.audio.device_name = "Other PC Speakers".into();
    incoming.tts.model_path = r"D:\OtherModels".into();
    incoming.tts.use_gpu = false;
    incoming.tts.num_threads = 2;
    incoming.tts.preset = "fast_lean".into();
    incoming.tts.alert_sound_path = r"D:\OtherSounds\alert.wav".into();
    incoming.translation.chime_sound_path = r"D:\OtherSounds\chime.wav".into();
    incoming.logging.db_path = r"D:\OtherLogs\events.db".into();
    incoming.global_chat_rules.default_voice = "kitten_mini:expr-voice-2-f".into();
    incoming.global_chat_rules.default_speed = 1.25;
    incoming.viewers.insert(
        "youtube:new_viewer".into(),
        ViewerConfig {
            platform: "youtube".into(),
            user_id: "new_viewer".into(),
            voice: "kokoro:af_bella".into(),
            speed: 1.1,
            ..Default::default()
        },
    );
    incoming.safety.blocked_words = vec!["sharedword".into(), "NewBadWord".into()];
    incoming.bots.custom_bots = vec!["@SharedBot".into(), "@RemoteBot".into()];
    let mut presets = default_live_log_presets();
    presets.push(LiveLogPreset {
        id: "custom-vip-tab".into(),
        name: "VIP Chat".into(),
        ..Default::default()
    });
    incoming.logging.live_logs = presets;

    let exported = export_backup(&incoming, "0.0.9").unwrap();
    let bundle = parse_backup(&exported).unwrap();

    // 1. Selective Merge
    let merged = apply_backup(&current, &bundle, &ImportOptions::default()).unwrap();
    assert_eq!(merged.audio.device_id, "local-wasapi-id");
    assert_eq!(merged.audio.device_name, "Local OBS Virtual Cable");
    assert_eq!(merged.tts.model_path, r"C:\LocalModels");
    assert!(merged.tts.use_gpu);
    assert_eq!(merged.tts.num_threads, 8);
    assert_eq!(
        merged.translation.chime_sound_path,
        r"C:\LocalSounds\chime.wav"
    );
    assert_eq!(merged.websocket.auth_token, "local-ws-secret");
    assert!(merged.viewers.contains_key("twitch:existing_user"));
    assert!(merged.viewers.contains_key("youtube:new_viewer"));
    assert_eq!(merged.safety.blocked_words.len(), 3);
    assert_eq!(
        merged.bots.custom_bots,
        vec!["localbot", "sharedbot", "remotebot"]
    );
    assert!(merged
        .logging
        .live_logs
        .iter()
        .any(|p| p.id == "custom-vip-tab"));
    assert!(merged
        .tts
        .enabled_models
        .contains(&"kitten_mini".to_string()));
    assert!(merged.tts.enabled_models.contains(&"kokoro".to_string()));

    // 2. Full Restore (preserve_machine_paths = true)
    let full_opts = ImportOptions {
        mode: IMPORT_MODE_FULL_RESTORE.into(),
        preserve_machine_paths: true,
        ..ImportOptions::default()
    };
    let restored_keep = apply_backup(&current, &bundle, &full_opts).unwrap();
    assert!(!restored_keep.viewers.contains_key("twitch:existing_user"));
    assert_eq!(restored_keep.audio.device_name, "Local OBS Virtual Cable");

    // 3. Full Restore (preserve_machine_paths = false)
    let full_opts_overwrite = ImportOptions {
        preserve_machine_paths: false,
        ..full_opts
    };
    let restored_all = apply_backup(&current, &bundle, &full_opts_overwrite).unwrap();
    assert_eq!(restored_all.audio.device_name, "Other PC Speakers");
}

#[test]
fn test_config_schema_pre_migration_backup_and_downgrade_detection() {
    let dir = tempfile::tempdir().unwrap();
    let loc = Locations::test(dir.path());
    let config_path = loc.config_path().unwrap();

    // Write a v1 config directly to disk
    let mut v1_cfg = Config {
        version: 1,
        ..Default::default()
    };
    v1_cfg.global_chat_rules.default_voice = "supertonic:f2".into();
    let v1_data = serde_json::to_vec_pretty(&v1_cfg).unwrap();
    std::fs::write(config_path, v1_data).unwrap();

    let loaded = load(config_path).unwrap();
    assert_eq!(loaded.version, CURRENT_VERSION);

    let backups = list_config_backups(config_path).unwrap();
    assert_eq!(backups.len(), 1);
    assert_eq!(backups[0].schema_version, 1);

    // Simulate future schema version v99
    let mut future_cfg = Config {
        version: 99,
        ..Default::default()
    };
    future_cfg.global_chat_rules.default_voice = "kokoro:am_adam".into();
    let future_data = serde_json::to_vec_pretty(&future_cfg).unwrap();
    std::fs::write(config_path, future_data).unwrap();

    let regressed_cfg = load(config_path).unwrap();
    let (saved_ver, sup_ver, candidate, regressed) =
        check_config_schema_regression(Some(&regressed_cfg), config_path);
    assert!(regressed);
    assert_eq!(saved_ver, 99);
    assert_eq!(sup_ver, CURRENT_VERSION);
    let candidate = candidate.expect("expected candidate backup v1");
    assert_eq!(candidate.schema_version, 1);

    let restored = restore_config_backup(&candidate.path, config_path).unwrap();
    assert_eq!(restored.global_chat_rules.default_voice, "supertonic:f2");
    let (_, _, _, still_regressed) = check_config_schema_regression(Some(&restored), config_path);
    assert!(!still_regressed);
}

#[test]
fn test_backup_rotation_keeps_max_5_and_protects_latest_per_version() {
    let dir = tempfile::tempdir().unwrap();
    let cfg_path = dir.path().join("config.json");
    for i in 0..8 {
        let ver = if i == 0 { 1 } else { 2 };
        let data = format!(r#"{{"version":{ver},"i":{i}}}"#);
        create_config_backup_snapshot(&cfg_path, data.as_bytes(), ver).unwrap();
    }
    let backups = list_config_backups(&cfg_path).unwrap();
    assert_eq!(backups.len(), 5);
    assert!(backups.iter().any(|b| b.schema_version == 1));
    assert!(backups.iter().any(|b| b.schema_version == 2));
}

#[test]
fn test_progressive_legacy_translation_upgrade_and_backup_merge() {
    let dir = tempfile::tempdir().unwrap();
    let config_path = dir.path().join("config.json");

    let legacy_json = r#"{
  "version": 2,
  "translation": {
    "enabled": true,
    "routing_mode": "round_robin",
    "play_chime_before_speak": false,
    "chime_sound_path": "C:\\Sounds\\custom_chime.wav",
    "target_lang": "ja",
    "min_confidence": 0.80,
    "providers": [
      {"provider": "deepl", "enabled": true},
      {"provider": "ollama", "enabled": true, "endpoint_url": "http://127.0.0.1:11434", "model": "qwen2.5:7b"},
      {"provider": "mymemory", "enabled": false, "contact_email": "streamer@example.com"}
    ]
  }
}"#;
    std::fs::write(&config_path, legacy_json).unwrap();

    let mut upgraded = load(&config_path).unwrap();
    assert!(upgraded.translation.enabled);
    assert_eq!(
        upgraded.translation.routing_mode,
        TRANSLATION_ROUTING_ROUND_ROBIN
    );
    assert_eq!(upgraded.translation.target_lang, "ja");
    assert_eq!(upgraded.translation.min_confidence, 0.80);
    assert!(!upgraded.translation.play_chime_before_speak);
    assert_eq!(upgraded.translation.providers.len(), 5);
    assert_eq!(
        upgraded.translation.providers[0].provider,
        TRANSLATION_PROVIDER_DEEPL
    );
    assert_eq!(
        upgraded.translation.providers[1].provider,
        TRANSLATION_PROVIDER_OLLAMA
    );
    assert_eq!(upgraded.translation.providers[1].model, "qwen2.5:7b");

    assert!(!upgraded.voice_subtitles.enabled);
    assert_eq!(upgraded.voice_subtitles.spoken_languages, vec!["en", "tl"]);
    assert_eq!(
        upgraded.voice_subtitles.target_languages,
        vec!["en", "tl", "ja"]
    );

    upgraded.voice_subtitles.enabled = true;
    upgraded.voice_subtitles.target_languages = vec!["tl".into(), "ja".into()];
    upgraded.voice_subtitles.use_gpu = true;
    upgraded.voice_subtitles.num_threads = 12;
    upgraded.websocket.subtitles_overlay_enabled = true;

    let backup_bytes = export_backup(&upgraded, "0.0.14").unwrap();
    let bundle = parse_backup(&backup_bytes).unwrap();
    assert_eq!(
        bundle.config.voice_subtitles.target_languages,
        vec!["tl", "ja"]
    );

    let mut local_cfg = Config::default();
    local_cfg.voice_subtitles.use_gpu = false;
    local_cfg.voice_subtitles.num_threads = 4;

    let merged = apply_backup(&local_cfg, &bundle, &ImportOptions::default()).unwrap();
    assert!(merged.voice_subtitles.enabled);
    assert!(merged.websocket.subtitles_overlay_enabled);
    assert_eq!(merged.voice_subtitles.target_languages, vec!["tl", "ja"]);
    assert!(!merged.voice_subtitles.use_gpu);
    assert_eq!(merged.voice_subtitles.num_threads, 4);
}

#[test]
fn test_backup_translation_ignore_phrases() {
    let mut src = Config::default();
    src.translation.enabled = true;
    src.translation.ignore_phrases = vec!["(hi, hello) nana".into(), "nana".into()];

    let raw = export_backup(&src, "0.2.0").unwrap();
    let bundle = parse_backup(&raw).unwrap();

    let dst = Config::default();
    let mut merged = apply_backup(&dst, &bundle, &ImportOptions::default()).unwrap();
    assert_eq!(
        merged.translation.ignore_phrases,
        src.translation.ignore_phrases
    );

    merged.translation.ignore_phrases[0] = "changed".into();
    assert_eq!(
        bundle.config.translation.ignore_phrases[0],
        "(hi, hello) nana"
    );
}
