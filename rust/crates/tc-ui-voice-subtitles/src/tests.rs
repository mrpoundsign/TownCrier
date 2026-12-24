//! Headless UI unit tests for `tc-ui-voice-subtitles`.
//!
//! Strictly isolated: uses `tc_ui_kit::create_isolated_test_ui_context()`,
//! `MockDeviceEnumerator`, and `tempfile::TempDir` — never touches `%APPDATA%`
//! or `~/.config`.

use std::fs;
use std::sync::Arc;

use chrono::Utc;
use tc_audio::{DeviceInfo, MockDeviceEnumerator};
use tc_bot::VoiceTranscriptEvent;
use tc_config::{
    AudioOutputDef, STTVocabularyAlias, SUBTITLE_PARTIAL_MODE_GARBLED, SUBTITLE_PARTIAL_MODE_OFF,
};
use tc_obs::InputInfo;
use tc_stt::{ggml_model_path, vad_model_path, GpuDevice, MODEL_WHISPER_TURBO};
use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness, UiEvent};
use tc_ws::{parse_subtitles_overlay_style, SubtitleEvent, SubtitleLine, SubtitlesOverlayStyle};

use crate::{
    format_mic_gate_mode_option, format_silence_option, format_stt_threads_option,
    format_subtitle_fade_option, format_subtitle_max_lines_option,
    format_subtitle_partial_mode_option, format_subtitle_scale_option,
    format_voice_response_summary, parse_mic_gate_mode_option, parse_silence_option,
    parse_stt_threads_option, parse_subtitle_fade_option, parse_subtitle_max_lines_option,
    parse_subtitle_partial_mode_option, parse_subtitle_scale_option, parse_vocab_terms_input,
    sorted_obs_input_names, SpeechRecTabView, SubtitlesTabView, MAX_TRANSCRIPT_ENTRIES,
};

fn mock_mic_enumerator() -> Arc<MockDeviceEnumerator> {
    Arc::new(MockDeviceEnumerator::new(
        vec![DeviceInfo {
            id: "spk-1".into(),
            name: "Mock Speakers".into(),
            is_default: true,
        }],
        vec![
            DeviceInfo {
                id: "mic-1".into(),
                name: "Shure MV7".into(),
                is_default: true,
            },
            DeviceInfo {
                id: "mic-2".into(),
                name: "Wave:3".into(),
                is_default: false,
            },
        ],
    ))
}

#[test]
fn helpers_format_and_parse_roundtrips() {
    for th in [0, 1, 2, 4, 8] {
        assert_eq!(parse_stt_threads_option(format_stt_threads_option(th)), th);
    }
    for ms in [300, 450, 650, 900] {
        assert_eq!(parse_silence_option(format_silence_option(ms)), ms);
    }
    for sec in [5, 8, 10, 15, 30, -1] {
        assert_eq!(
            parse_subtitle_fade_option(format_subtitle_fade_option(sec)),
            sec
        );
    }
    for pct in [75, 100, 125, 150, 200] {
        assert_eq!(
            parse_subtitle_scale_option(format_subtitle_scale_option(pct)),
            pct
        );
    }
    for lines in [1, 2, 3, 4, 5, 6, 8, -1] {
        assert_eq!(
            parse_subtitle_max_lines_option(&format_subtitle_max_lines_option(lines)),
            lines
        );
    }
    for mode in ["italic", "blocks", "garbled", "confirmed", "off"] {
        assert_eq!(
            parse_subtitle_partial_mode_option(format_subtitle_partial_mode_option(mode)),
            mode
        );
    }
    for mode in ["off", "duck", "pause"] {
        assert_eq!(
            parse_mic_gate_mode_option(format_mic_gate_mode_option(mode)),
            mode
        );
    }
    assert_eq!(
        parse_vocab_terms_input("MrPoundsign, Proxmox\nCrowdDJ,  \r\n  Town Crier "),
        vec!["MrPoundsign", "Proxmox", "CrowdDJ", "Town Crier"]
    );
    assert_eq!(
        format_voice_response_summary("", 0.0, 0.0),
        "Global Default TTS Voice"
    );
    assert_eq!(
        format_voice_response_summary("bm_lewis", 1.25, -2.5),
        "bm_lewis (1.25x) • -2.5 st"
    );
    assert_eq!(
        format_voice_response_summary("af_heart", 1.0, 3.0),
        "af_heart • +3.0 st"
    );

    let sorted = sorted_obs_input_names(
        &[
            InputInfo {
                name: "Webcam".into(),
                kind: "dshow_input".into(),
            },
            InputInfo {
                name: "Mic/Aux".into(),
                kind: "wasapi_input_capture".into(),
            },
            InputInfo {
                name: "Desktop Audio".into(),
                kind: "wasapi_output_capture".into(),
            },
        ],
        true,
    );
    assert_eq!(sorted, vec!["Desktop Audio", "Mic/Aux", "Webcam"]);
}

#[test]
fn speech_rec_renders_all_sections_and_syncs_config() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.set_voice_detection_enabled(true);
            c.voice_subtitles.vocabulary_terms = vec!["MrPoundsign".into(), "CrowdDJ".into()];
            c.voice_subtitles.vocabulary_aliases = vec![STTVocabularyAlias {
                spoken: "town cryer".into(),
                canonical: "TownCrier".into(),
            }];
            c.voice_detection.wake_word = "octothorpe".into();
            c.voice_detection.wake_window_sec = 10;
            c.voice_detection.response_voice_id = "bm_lewis".into();
            c.voice_detection.response_speed = 1.15;
            c.voice_detection.response_pitch = 2.5;
            c.voice_detection.response_output_id = "hp".into();
            c.audio.outputs = vec![AudioOutputDef {
                id: "hp".into(),
                name: "Headphones (Private)".into(),
                device_id: "dev-hp".into(),
                device_name: "GoXLR Phones".into(),
                volume: 0.8,
            }];
            c.audio.mic_device_id = "mic-1".into();
            c.audio.mic_device_name = "Shure MV7".into();
            c.audio.mic_gate_mode = "duck".into();
            c.audio.mic_threshold_db = -32.0;
            c.audio.mic_duck_level = 0.25;
            c.audio.mic_release_ms = 750;
            c.audio.obs_mic_mute_sync_enabled = true;
            c.audio.obs_mic_mute_sync_input = "Mic/Aux".into();
        })
        .expect("update_config");

    let mut view = SpeechRecTabView::new(Arc::clone(&session));
    view.set_device_enumerator(mock_mic_enumerator());
    view.sync_from_config();

    let mut harness = TestUiHarness::new(egui::vec2(1280.0, 2600.0));
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });

    harness.assert_contains_text("Speech Recognition & Voice Detection");
    harness.assert_contains_text("Microphone Input & Gating");
    harness.assert_contains_text("OBS Mic Mute Sync");
    harness.assert_contains_text("Wake Phrase & Voice Command Response");
    harness.assert_contains_text("Spoken Languages & Vocabulary Accuracy");
    harness.assert_contains_text("Live Transcript Feed");
    harness.assert_contains_text("Shure MV7");
    harness.assert_contains_text("Headphones (Private)");
    harness.assert_contains_text("bm_lewis (1.15x) • +2.5 st");
    harness.assert_contains_text("town cryer");
    harness.assert_contains_text("TownCrier");
}

#[test]
fn speech_rec_handles_mic_level_stt_status_and_transcript_ring_buffer() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| c.set_voice_detection_enabled(true))
        .expect("update_config");

    let mut view = SpeechRecTabView::new(Arc::clone(&session));
    view.handle_event(&UiEvent::MicLevel {
        db: -18.5,
        speaking: true,
    });
    assert_eq!(view.mic_level(), (-18.5, true));

    view.handle_event(&UiEvent::SttStatus {
        speaking: true,
        transcribing: false,
        err: String::new(),
    });
    assert_eq!(view.stt_status_label(), "Speaking detected...");

    view.handle_event(&UiEvent::SttStatus {
        speaking: false,
        transcribing: true,
        err: String::new(),
    });
    assert_eq!(view.stt_status_label(), "Transcribing & translating...");

    view.handle_event(&UiEvent::SttStatus {
        speaking: false,
        transcribing: false,
        err: "Vulkan init failed".into(),
    });
    assert_eq!(view.stt_status_label(), "Vulkan init failed");

    view.handle_event(&UiEvent::SttStatus {
        speaking: false,
        transcribing: false,
        err: String::new(),
    });

    for i in 0..(MAX_TRANSCRIPT_ENTRIES + 12) {
        view.handle_event(&UiEvent::VoiceTranscript(VoiceTranscriptEvent {
            timestamp: Utc::now(),
            raw_text: format!("Utterance #{i}"),
            normalized: format!("utterance {i}"),
            detected_lang: "en".into(),
            decode_ms: 140,
            wake_word: String::new(),
            wake_state: if i % 2 == 0 {
                "armed".into()
            } else {
                String::new()
            },
            effective: format!("utterance {i}"),
            matches: Vec::new(),
            note: "ok".into(),
        }));
    }
    assert_eq!(view.transcript_feed().len(), MAX_TRANSCRIPT_ENTRIES);
    assert_eq!(
        view.transcript_feed().front().unwrap().raw_text,
        "Utterance #12"
    );
    assert_eq!(
        view.transcript_feed().back().unwrap().raw_text,
        format!("Utterance #{}", MAX_TRANSCRIPT_ENTRIES + 11)
    );

    let mut harness = TestUiHarness::new(egui::vec2(1280.0, 2600.0));
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("-18.5 dBFS");
    harness.assert_contains_text("Utterance #61");

    view.clear_transcript_feed();
    assert!(view.transcript_feed().is_empty());
}

#[test]
fn speech_rec_response_pitch_and_output_sync_from_config() {
    let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SpeechRecTabView::new(Arc::clone(&session));
    assert_eq!(view.response_pitch(), 0.0);
    assert_eq!(view.response_output_id(), "");

    session
        .update_config(|c| {
            c.voice_detection.response_pitch = -4.5;
            c.voice_detection.response_output_id = "obs".into();
            c.audio.outputs = vec![AudioOutputDef {
                id: "obs".into(),
                name: "OBS Stream Mix".into(),
                device_id: "dev-obs".into(),
                device_name: "Virtual Cable".into(),
                volume: 1.0,
            }];
        })
        .expect("update_config");

    view.handle_event(&UiEvent::ConfigChanged);
    assert_eq!(view.response_pitch(), -4.5);
    assert_eq!(view.response_output_id(), "obs");
}

#[test]
fn speech_rec_gpu_lock_and_unlock_with_temp_model_dir() {
    let tmp = tempfile::TempDir::new().expect("temp dir");
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.set_voice_detection_enabled(true);
            c.voice_subtitles.model_family = MODEL_WHISPER_TURBO.into();
        })
        .expect("update_config");

    let mut view = SpeechRecTabView::new(Arc::clone(&session));
    view.set_stt_model_dir(tmp.path().to_path_buf());
    view.set_gpu_device_enumerator(Some(Arc::new(|| {
        Ok(vec![
            GpuDevice {
                gpu_index: 0,
                vk_index: 0,
                name: "Vulkan0".into(),
                description: "Intel(R) HD Graphics 630".into(),
                device_type: "igpu".into(),
                memory_total_mb: 4096,
                ..Default::default()
            },
            GpuDevice {
                gpu_index: 1,
                vk_index: 1,
                name: "Vulkan1".into(),
                description: "NVIDIA GeForce GTX 1060".into(),
                device_type: "dgpu".into(),
                memory_total_mb: 6144,
                ..Default::default()
            },
        ])
    })));

    let mut harness = TestUiHarness::default();
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Model not installed");
    harness.assert_contains_text("Locked");

    // Simulate installed Silero VAD + GGML Whisper Turbo model inside TempDir.
    let vad_path = vad_model_path(tmp.path());
    fs::write(&vad_path, b"vad").expect("write vad");
    let ggml_path = ggml_model_path(tmp.path(), MODEL_WHISPER_TURBO).expect("ggml path");
    fs::create_dir_all(ggml_path.parent().unwrap()).expect("mkdir model");
    fs::write(&ggml_path, b"ggml").expect("write ggml");

    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("SHA-256 verified");
    assert_eq!(view.stt_status_label(), "Ready");
}

#[test]
fn speech_rec_obs_mute_status_and_manual_mute() {
    let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SpeechRecTabView::new(Arc::clone(&session));
    assert!(view.obs_mute_status_text().contains("Disabled"));

    session
        .update_config(|c| {
            c.audio.obs_mic_mute_sync_enabled = true;
        })
        .expect("update_config");
    view.sync_from_config();
    assert!(view.obs_mute_status_text().contains("enter or select"));

    session
        .update_config(|c| {
            c.audio.obs_mic_mute_sync_input = "Mic/Aux".into();
        })
        .expect("update_config");
    view.sync_from_config();
    assert!(view.obs_mute_status_text().contains("disconnected"));

    assert!(session.toggle_mic_muted());
    assert!(session.is_mic_muted());
    assert!(!session.toggle_mic_muted());
    assert!(!session.is_mic_muted());
}

#[test]
fn subtitles_renders_all_sections_and_handles_subtitle_events() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.set_voice_detection_enabled(true);
            c.voice_subtitles.enabled = true;
            c.websocket.subtitles_overlay_enabled = true;
            c.voice_subtitles.target_languages = vec!["en".into(), "tl".into(), "ja".into()];
            c.voice_subtitles.overlay_position = "top".into();
            c.voice_subtitles.overlay_align = "left".into();
            c.voice_subtitles.overlay_fade_seconds = 15;
            c.voice_subtitles.overlay_max_lines = 4;
            c.voice_subtitles
                .set_partial_mode(SUBTITLE_PARTIAL_MODE_GARBLED);
            let st = SubtitlesOverlayStyle {
                sub_font_scale: 125.0,
                sub_text_color: "#38bdf8".into(),
                sub_orig_text_color: "#f8fafc".into(),
                ..Default::default()
            };
            c.voice_subtitles.overlay_style_json = st.marshal_json_string();
        })
        .expect("update_config");

    let mut view = SubtitlesTabView::new(Arc::clone(&session));
    assert!(view.obs_overlay_url().ends_with("/overlay/subtitles"));

    // 1. Empty state
    let mut harness = TestUiHarness::new(egui::vec2(1280.0, 2200.0));
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Multi-Language Voice Subtitles");
    harness.assert_contains_text("Source & Target Display Languages");
    harness.assert_contains_text("Caption Layout, Stabilization & Style");
    harness.assert_contains_text("Live Subtitle Test & Preview");
    harness.assert_contains_text("No active subtitle");

    // 2. Partial subtitle event with confirmed + provisional tail
    view.handle_event(&UiEvent::VoiceSubtitle(SubtitleEvent {
        kind: "subtitle".into(),
        is_partial: true,
        source_lang: "en".into(),
        original_text: "Hello everyone welcome".into(),
        lines: vec![
            SubtitleLine {
                lang: "en".into(),
                label: "EN".into(),
                text: "Hello everyone welcome".into(),
                confirmed_text: "Hello everyone ".into(),
                provisional_text: "welcome".into(),
                is_original: true,
            },
            SubtitleLine {
                lang: "ja".into(),
                label: "JA".into(),
                text: "皆さんこんにちは".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }));
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Hello everyone ");
    harness.assert_contains_text("welcome…");
    harness.assert_contains_text("皆さんこんにちは");

    // 3. Clear event
    view.handle_event(&UiEvent::VoiceSubtitle(SubtitleEvent {
        kind: "clear".into(),
        ..Default::default()
    }));
    assert!(view.latest_subtitle().is_none());
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Cleared active subtitle card.");
}

#[test]
fn subtitles_config_sync_preserves_style_and_partial_mode() {
    let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = SubtitlesTabView::new(Arc::clone(&session));

    let style = SubtitlesOverlayStyle {
        sub_font_scale: 150.0,
        sub_text_color: "#fcd34d".into(),
        sub_bg_color: "#111827".into(),
        sub_border_color: "#22c55e".into(),
        ..Default::default()
    };

    session
        .update_config(|c| {
            c.voice_subtitles.overlay_style_json = style.marshal_json_string();
            c.voice_subtitles.overlay_scale = 150;
            c.voice_subtitles.overlay_max_lines = -1;
            c.voice_subtitles.overlay_fade_seconds = -1;
            c.voice_subtitles
                .set_partial_mode(SUBTITLE_PARTIAL_MODE_OFF);
        })
        .expect("update_config");

    view.handle_event(&UiEvent::ConfigChanged);
    let saved = parse_subtitles_overlay_style(&session.config().voice_subtitles.overlay_style_json);
    assert_eq!(saved.sub_font_scale, 150.0);
    assert_eq!(saved.sub_text_color, "#fcd34d");
    assert_eq!(session.config().voice_subtitles.overlay_max_lines, -1);
    assert_eq!(session.config().voice_subtitles.overlay_fade_seconds, -1);
    assert!(!session.config().voice_subtitles.effective_live_partials());
}

#[test]
fn speech_rec_remote_stt_banner_and_status() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.set_voice_detection_enabled(true);
            c.remote.enabled = true;
            c.remote.offload_stt = true;
            c.remote.endpoint_url = "http://192.168.86.125:9090".into();
        })
        .expect("update_config");

    let mut view = SpeechRecTabView::new(Arc::clone(&session));
    let mut harness = TestUiHarness::new(egui::vec2(1280.0, 2600.0));
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Remote");
    harness.assert_contains_text("192.168.86.125:9090");
    harness.assert_contains_text("Managed by Remote Server");
}
