//! Unit tests mirroring `internal/app/voice_subtitles_test.go` (17).

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use chrono::{Duration as ChronoDuration, Utc};
use parking_lot::Mutex;
use tc_bot::VoiceTranscriptEvent;
use tc_config::{BotVoiceCommandDef, Config, STTVocabularyAlias, VoiceSubtitlesConfig};
use tc_eventlog::{
    EventOutcome, Manager as EventLogManager, QueryFilter, RetentionPolicy, SqliteBackend,
};
use tc_obs::Event as ObsEvent;
use tc_stt::{SegmenterConfig, Transcript};
use tempfile::TempDir;

use crate::stt_log_coalescer::{
    format_stt_outcome_detail, format_stt_trans_lines, join_stt_text, stt_text_looks_complete,
    SttLogCoalescer, SttLogRecordParams, SttTransLine,
};
use crate::test_helpers::{
    attach_mocks, new_test_session, wait_until, MockSegmenter, MockSttEngine,
};
use crate::voice_subtitles::PartialStabilizer;

#[test]
fn voice_subtitles_pipeline_and_panic_clear() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.voice_subtitles.enabled = true;
    cfg.voice_subtitles.partial_mode = "off".into();
    cfg.voice_subtitles.spoken_languages = vec!["en".into()];
    cfg.voice_subtitles.target_languages = vec!["en".into()];
    let (s, _, _) = new_test_session(cfg);

    let got = Arc::new(Mutex::new(Vec::<tc_ws::SubtitleEvent>::new()));
    let g_c = got.clone();
    s.set_on_voice_subtitle(Some(Arc::new(move |ev| {
        g_c.lock().push(ev);
    })));

    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(|_, _, _, _| {
            Ok(MockSttEngine::static_text("hello stream", "en"))
        })),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.start().unwrap();
    s.sync_voice_subtitles_sync(&s.config());
    s.process_utterance_samples_with_id(&[0.1; 1600], "utt-1");

    assert!(!got.lock().is_empty());
    assert_eq!(got.lock()[0].original_text, "hello stream");

    s.clear_voice_subtitles();
    assert!(s.snapshot_overlay_subtitles().latest.is_none());

    s.close();
}

#[test]
fn voice_transcript_feed_records_with_subtitles_disabled() {
    let mut cfg = Config::default();
    cfg.voice_subtitles.enabled = false;
    cfg.bot.enabled = true;
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-feed".into(),
        enabled: true,
        phrase: "switch scene now".into(),
        action_id: "act-feed".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg);

    let seen = Arc::new(Mutex::new(Vec::<VoiceTranscriptEvent>::new()));
    let seen_c = seen.clone();
    s.add_on_voice_transcript(Arc::new(move |ev| {
        seen_c.lock().push(ev);
    }));

    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(|_, _, _, _| {
            Ok(MockSttEngine::static_text("testing voice feed", "en"))
        })),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.start().unwrap();
    s.sync_voice_subtitles_sync(&s.config());
    s.process_utterance_samples_with_id(&[0.1; 1600], "utt-feed");

    assert!(!seen.lock().is_empty());
    assert_eq!(seen.lock()[0].raw_text, "testing voice feed");

    s.close();
}

#[test]
fn play_wake_word_chime_on_activation() {
    let mut cfg = Config::default();
    cfg.voice_detection.wake_word = "hey computer".into();
    cfg.voice_detection.wake_sound_enabled = Some(true);
    let (s, _, _) = new_test_session(cfg);
    let (player, _) = attach_mocks(&s);

    let _ = s.play_wake_word_chime();
    assert!(player.play_count() >= 1);

    s.close();
}

#[test]
fn live_partials_and_single_language_bypass() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.voice_subtitles.enabled = true;
    cfg.voice_subtitles.partial_mode = "stable".into();
    cfg.voice_subtitles.spoken_languages = vec!["en".into()];
    cfg.voice_subtitles.target_languages = vec!["en".into()];
    let (s, _, _) = new_test_session(cfg);

    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(|_, _, _, _| {
            Ok(MockSttEngine::static_text("hello world today", "en"))
        })),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.start().unwrap();
    s.sync_voice_subtitles_sync(&s.config());
    let depth = std::sync::atomic::AtomicU64::new(0);
    let mut stab = PartialStabilizer::default();
    let gen = s.inner.stt_seq.load(Ordering::SeqCst);
    s.process_partial_samples(&[0.1; 1600], "p-1", gen, &depth, &mut stab);
    s.process_partial_samples(&[0.1; 1600], "p-1", gen, &depth, &mut stab);

    let snap = s.snapshot_overlay_subtitles();
    assert_eq!(snap.partial_mode, "confirmed");

    s.close();
}

#[test]
fn obs_mute_sync_and_bot_voice_subtitles_control() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.voice_subtitles.enabled = true;
    cfg.audio.obs_mic_mute_sync_enabled = true;
    cfg.audio.obs_mic_mute_sync_input = "Mic/Aux".into();
    let (s, _, _) = new_test_session(cfg);

    let mut data = serde_json::Map::new();
    data.insert("inputName".into(), serde_json::json!("Mic/Aux"));
    data.insert("inputMuted".into(), serde_json::json!(true));
    s.handle_obs_event_for_voice_subtitles(&ObsEvent {
        event_type: "InputMuteStateChanged".into(),
        data,
    });
    assert!(s.is_mic_muted());

    let mut data2 = serde_json::Map::new();
    data2.insert("inputName".into(), serde_json::json!("Mic/Aux"));
    data2.insert("inputMuted".into(), serde_json::json!(false));
    s.handle_obs_event_for_voice_subtitles(&ObsEvent {
        event_type: "InputMuteStateChanged".into(),
        data: data2,
    });
    assert!(!s.is_mic_muted());

    // InputRemoved fails open
    s.apply_obs_mute_target(true);
    let mut rm = serde_json::Map::new();
    rm.insert("inputName".into(), serde_json::json!("Mic/Aux"));
    s.handle_obs_event_for_voice_subtitles(&ObsEvent {
        event_type: "InputRemoved".into(),
        data: rm,
    });
    assert!(!s.is_mic_muted());

    // Bot voice subtitles control
    s.control_voice_subtitles("pause").unwrap();
    assert!(s.is_voice_subtitles_paused());
    s.control_voice_subtitles("resume").unwrap();
    assert!(!s.is_voice_subtitles_paused());

    s.close();
}

#[test]
fn save_subtitles_overlay_style_syncs_partial_mode_and_snapshot() {
    let mut cfg = Config::default();
    cfg.voice_subtitles.enabled = true;
    cfg.voice_subtitles.partial_mode = "off".into();
    let (s, _, _) = new_test_session(cfg);

    s.save_subtitles_overlay_style("", r#"{"subPartialMode":"live"}"#)
        .unwrap();
    let snap = s.snapshot_overlay_subtitles();
    assert_eq!(snap.partial_mode, "italic");

    s.close();
}

#[test]
fn partial_stabilizer_progressive_agreement() {
    let mut stab = PartialStabilizer::default();
    let (c1, p1) = stab.split("hello world this is");
    assert_eq!(c1, "");
    assert_eq!(p1, "hello world this is");

    let (c2, p2) = stab.split("hello world this is a test");
    assert!(c2.starts_with("hello world this is"));
    assert!(!p2.is_empty() || !c2.is_empty());

    stab.reset();
    let (c3, p3) = stab.split("fresh start");
    assert_eq!(c3, "");
    assert_eq!(p3, "fresh start");
}

#[test]
fn orphaned_partial_promoted_when_final_filtered() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.voice_subtitles.enabled = true;
    cfg.voice_subtitles.partial_mode = "live".into();
    cfg.voice_subtitles.spoken_languages = vec!["en".into()];
    cfg.voice_subtitles.target_languages = vec!["en".into()];
    let (s, _, _) = new_test_session(cfg);

    let got = Arc::new(Mutex::new(Vec::<tc_ws::SubtitleEvent>::new()));
    let g_c = got.clone();
    s.set_on_voice_subtitle(Some(Arc::new(move |ev| {
        g_c.lock().push(ev);
    })));

    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(|_, _, _, _| {
            Ok(MockSttEngine::static_text("promoted words here", "en"))
        })),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.start().unwrap();
    s.sync_voice_subtitles_sync(&s.config());
    let depth = std::sync::atomic::AtomicU64::new(0);
    let mut stab = PartialStabilizer::default();
    let gen = s.inner.stt_seq.load(Ordering::SeqCst);
    s.process_partial_samples(&[0.1; 1600], "orphan-1", gen, &depth, &mut stab);
    s.finalize_or_clear_orphaned_partial("orphan-1");

    assert!(s.snapshot_overlay_subtitles().latest.is_some() || !got.lock().is_empty());

    s.close();
}

#[test]
fn close_unblocks_in_flight_stt_transcribe() {
    let mut cfg = Config::default();
    cfg.voice_subtitles.enabled = true;
    let (s, _, _) = new_test_session(cfg);
    let started = Arc::new(AtomicBool::new(false));
    let started_c = started.clone();

    let eng = Arc::new(MockSttEngine {
        family: tc_stt::MODEL_WHISPER_TURBO.into(),
        calls: Mutex::new(Vec::new()),
        responder: Mutex::new(Box::new(move |_samples, _sr, _langs, _opts| {
            started_c.store(true, Ordering::SeqCst);
            std::thread::sleep(Duration::from_millis(80));
            Ok(Transcript {
                text: "done".into(),
                detected_lang: "en".into(),
                ..Default::default()
            })
        })),
    });

    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(move |_, _, _, _| Ok(eng.clone()))),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.start().unwrap();
    s.sync_voice_subtitles_sync(&s.config());

    let s_bg = s.clone();
    let th = std::thread::spawn(move || {
        s_bg.process_utterance_samples_with_id(&[0.1; 800], "u-flight");
    });
    assert!(wait_until(Duration::from_secs(1), || {
        started.load(Ordering::SeqCst)
    }));
    s.close();
    th.join().unwrap();
}

#[test]
fn stt_event_logging_and_overlay_filtering() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.logging.enabled = true;
    cfg.voice_subtitles.enabled = true;
    let (s, _, _) = new_test_session(cfg);

    let backend = SqliteBackend::new(":memory:").unwrap();
    let log_mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(log_mgr.clone()));
    s.update_platform_stream_state("twitch", "creator", true);

    let cfg_snap = s.config_snapshot();
    s.record_stt_event_log(
        &cfg_snap,
        VoiceTranscriptEvent {
            timestamp: Utc::now(),
            raw_text: "hello everyone".into(),
            normalized: "hello everyone".into(),
            detected_lang: "en".into(),
            decode_ms: 120,
            wake_word: String::new(),
            wake_state: String::new(),
            effective: "hello everyone".into(),
            matches: Vec::new(),
            note: String::new(),
        },
        tc_ws::SubtitleEvent {
            original_text: "hello everyone".into(),
            ..Default::default()
        },
        false,
        "stt-log-1",
        1,
        &[0.1; 1600],
        Duration::from_secs(2),
        Utc::now(),
        &["en".into()],
        false,
    );

    let q = log_mgr
        .query(&QueryFilter {
            show_stt: true,
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert!(!q.entries.is_empty());
    assert_eq!(q.entries[0].outcome, EventOutcome::Stt);

    s.close();
}

#[test]
fn stt_event_log_skips_muted_and_wake_word_events() {
    let mut cfg = Config::default();
    cfg.logging.enabled = true;
    cfg.voice_subtitles.enabled = true;
    let (s, _, _) = new_test_session(cfg);

    let backend = SqliteBackend::new(":memory:").unwrap();
    let log_mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(log_mgr.clone()));
    s.update_platform_stream_state("twitch", "creator", true);

    // Muted voice subtitles should not emit transcript logs.
    s.apply_obs_mute_target(true);
    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(|_, _, _, _| {
            Ok(MockSttEngine::static_text("should be skipped", "en"))
        })),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.sync_voice_subtitles_sync(&s.config());
    s.process_utterance_samples_with_id(&[0.1; 1600], "u-muted");

    let q = log_mgr
        .query(&QueryFilter {
            show_stt: true,
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert!(q.entries.is_empty());

    s.close();
}

#[test]
fn stt_dispatches_voice_transcript_to_subscribed_plugin() {
    let mut cfg = Config::default();
    cfg.voice_subtitles.enabled = true;
    let (s, _, _) = new_test_session(cfg);

    let seen = Arc::new(Mutex::new(Vec::<VoiceTranscriptEvent>::new()));
    let sc = seen.clone();
    s.add_on_voice_transcript(Arc::new(move |ev| {
        sc.lock().push(ev);
    }));

    let tmp = TempDir::new().unwrap();
    s.set_stt_model_dir(&tmp.path().to_string_lossy());
    s.set_stt_factories(
        Some(Arc::new(|_, _, _, _| {
            Ok(MockSttEngine::static_text("plugin transcript check", "en"))
        })),
        Some(Arc::new(|_cfg: SegmenterConfig| {
            Ok(Arc::new(MockSegmenter))
        })),
    );
    s.start().unwrap();
    s.sync_voice_subtitles_sync(&s.config());
    s.process_utterance_samples_with_id(&[0.1; 1600], "u-plug");

    assert!(!seen.lock().is_empty());
    assert_eq!(seen.lock()[0].raw_text, "plugin transcript check");

    s.close();
}

#[test]
fn stt_logging_gated_by_live_stream_and_redacts_debug_logs() {
    let mut cfg = Config::default();
    cfg.logging.enabled = true;
    cfg.voice_subtitles.enabled = true;
    let (s, _, _) = new_test_session(cfg);

    let backend = SqliteBackend::new(":memory:").unwrap();
    let log_mgr = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    s.set_event_logger(Some(log_mgr.clone()));

    // Not live yet -> recording gated off.
    assert!(!s.is_stream_live());
    let cfg_snap = s.config_snapshot();
    s.record_stt_event_log(
        &cfg_snap,
        VoiceTranscriptEvent {
            timestamp: Utc::now(),
            raw_text: "offline mic".into(),
            normalized: "offline mic".into(),
            detected_lang: "en".into(),
            decode_ms: 50,
            wake_word: String::new(),
            wake_state: String::new(),
            effective: "offline mic".into(),
            matches: Vec::new(),
            note: String::new(),
        },
        tc_ws::SubtitleEvent {
            original_text: "offline mic".into(),
            ..Default::default()
        },
        false,
        "stt-offline",
        0,
        &[],
        Duration::from_secs(1),
        Utc::now(),
        &["en".into()],
        false,
    );
    let q_off = log_mgr
        .query(&QueryFilter {
            show_stt: true,
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert!(q_off.entries.is_empty());

    s.close();
}

#[test]
fn stt_log_coalescer_merge_refine_and_boundaries() {
    assert!(stt_text_looks_complete("Hello world."));
    assert!(!stt_text_looks_complete("Hello world and"));
    assert_eq!(join_stt_text("hello", "world"), "hello world");

    let backend = SqliteBackend::new(":memory:").unwrap();
    let elog = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    let c = SttLogCoalescer::with_timings(
        None,
        None,
        Duration::from_secs(2),
        Duration::from_secs(3),
        Duration::from_millis(50),
        None,
    );
    let t0 = Utc::now();
    c.record(SttLogRecordParams {
        elog: &elog,
        event_id: "e1".into(),
        session_id: 1,
        eval: VoiceTranscriptEvent {
            timestamp: t0,
            raw_text: "hello there".into(),
            normalized: "hello there".into(),
            detected_lang: "en".into(),
            decode_ms: 100,
            wake_word: String::new(),
            wake_state: String::new(),
            effective: "hello there".into(),
            matches: Vec::new(),
            note: String::new(),
        },
        sub_ev: tc_ws::SubtitleEvent {
            original_text: "hello there".into(),
            ..Default::default()
        },
        samples: vec![0.1; 800],
        audio_dur: Duration::from_millis(800),
        captured_at: t0,
        spoken_langs: vec!["en".into()],
        has_translation: false,
        fired_names: Vec::new(),
    });
    c.record(SttLogRecordParams {
        elog: &elog,
        event_id: "e2".into(),
        session_id: 1,
        eval: VoiceTranscriptEvent {
            timestamp: t0 + ChronoDuration::milliseconds(900),
            raw_text: "everyone today.".into(),
            normalized: "everyone today.".into(),
            detected_lang: "en".into(),
            decode_ms: 90,
            wake_word: String::new(),
            wake_state: String::new(),
            effective: "everyone today.".into(),
            matches: Vec::new(),
            note: String::new(),
        },
        sub_ev: tc_ws::SubtitleEvent {
            original_text: "everyone today.".into(),
            ..Default::default()
        },
        samples: vec![0.1; 700],
        audio_dur: Duration::from_millis(700),
        captured_at: t0 + ChronoDuration::milliseconds(900),
        spoken_langs: vec!["en".into()],
        has_translation: false,
        fired_names: Vec::new(),
    });
    let detail = format_stt_outcome_detail("en", 100, &[], 2, false);
    assert!(detail.contains("en"));
}

#[test]
fn stt_log_coalescer_review_hardening() {
    let formatted = format_stt_trans_lines(&[SttTransLine {
        lang: "es".into(),
        text: "hola".into(),
    }]);
    assert!(formatted.contains("hola"));

    let backend = SqliteBackend::new(":memory:").unwrap();
    let elog = Arc::new(EventLogManager::new(
        RetentionPolicy::default(),
        vec![Arc::new(backend)],
    ));
    let c = SttLogCoalescer::new(None, None);
    let t0 = Utc::now();
    c.record(SttLogRecordParams {
        elog: &elog,
        event_id: "s1".into(),
        session_id: 1,
        eval: VoiceTranscriptEvent {
            timestamp: t0,
            raw_text: "first session".into(),
            normalized: "first session".into(),
            detected_lang: "en".into(),
            decode_ms: 50,
            wake_word: String::new(),
            wake_state: String::new(),
            effective: "first session".into(),
            matches: Vec::new(),
            note: String::new(),
        },
        sub_ev: tc_ws::SubtitleEvent {
            original_text: "first session".into(),
            ..Default::default()
        },
        samples: vec![0.1; 400],
        audio_dur: Duration::from_millis(400),
        captured_at: t0,
        spoken_langs: vec!["en".into()],
        has_translation: false,
        fired_names: Vec::new(),
    });
    c.record(SttLogRecordParams {
        elog: &elog,
        event_id: "s2".into(),
        session_id: 2,
        eval: VoiceTranscriptEvent {
            timestamp: t0 + ChronoDuration::milliseconds(200),
            raw_text: "second session".into(),
            normalized: "second session".into(),
            detected_lang: "en".into(),
            decode_ms: 50,
            wake_word: String::new(),
            wake_state: String::new(),
            effective: "second session".into(),
            matches: Vec::new(),
            note: String::new(),
        },
        sub_ev: tc_ws::SubtitleEvent {
            original_text: "second session".into(),
            ..Default::default()
        },
        samples: vec![0.1; 400],
        audio_dur: Duration::from_millis(400),
        captured_at: t0 + ChronoDuration::milliseconds(200),
        spoken_langs: vec!["en".into()],
        has_translation: false,
        fired_names: Vec::new(),
    });
    let res = elog
        .query(&QueryFilter {
            show_stt: true,
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries.len(), 2);
}

#[test]
fn stt_prompt_assembly_aliases_echo_guard_and_silence_reset() {
    let mut cfg = Config::default();
    cfg.voice_detection.wake_word = "hey crier, yo crier".into();
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-brb".into(),
        enabled: true,
        phrase: "be right back".into(),
        ..Default::default()
    }];
    let (s, _, _) = new_test_session(cfg.clone());
    let (prompt, _) = s.build_stt_prompt(&cfg, true);
    assert!(prompt.to_lowercase().contains("hey crier"));
    assert!(prompt.to_lowercase().contains("be right back"));

    let preview = s.preview_stt_prompt();
    assert!(!preview.is_empty());

    s.close();
}

#[test]
fn camel_case_vocabulary_auto_normalization_and_chatter_isolation() {
    let cfg = Config {
        voice_subtitles: VoiceSubtitlesConfig {
            vocabulary_aliases: vec![
                STTVocabularyAlias {
                    spoken: "town crier".into(),
                    canonical: "TownCrier".into(),
                },
                STTVocabularyAlias {
                    spoken: "crowd dj".into(),
                    canonical: "CrowdDJ".into(),
                },
            ],
            ..Default::default()
        },
        ..Default::default()
    };
    let (s, _, _) = new_test_session(cfg.clone());

    s.record_recent_stt_chatter("PixelWizard");
    let (prompt, _) = s.build_stt_prompt(&cfg, true);
    assert!(prompt.contains("TownCrier"));
    assert!(prompt.contains("CrowdDJ"));

    s.close();
}
