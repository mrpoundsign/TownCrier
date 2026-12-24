use std::sync::Arc;

use tc_audio::{DeviceInfo, MockDeviceEnumerator};
use tc_config::{
    IMPORT_MODE_FULL_RESTORE, IMPORT_MODE_SELECTIVE_MERGE, TRANSLATION_PROVIDER_DEEPL,
    TRANSLATION_PROVIDER_OLLAMA,
};
use tc_remote::{Capabilities, GpuInfo, InfoResponse, ModelState};
use tc_streamdeck::install_plugin;
use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness, UiEvent};

use crate::{
    format_bytes_human, sanitize_release_notes, AboutSettingsView, AudioSettingsView,
    GeneralSettingsView, LogsBackupsSettingsView, ModelDownloadModal, RemoteSettingsView,
    RulesSafetySettingsView, TranslationSettingsView, TtsSettingsView, UpdateDialog,
};

#[test]
fn general_view_renders_and_validates_hotkeys_and_streamdeck() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = GeneralSettingsView::new(Arc::clone(&session));
    let dir = tempfile::tempdir().expect("tempdir");
    view.set_streamdeck_plugins_dir(Some(dir.path().to_path_buf()));

    // Invalid hotkey rejected
    view.set_panic_hotkey_draft("NotAKey+Bogus");
    assert!(view.panic_hotkey_error().is_some());

    // Valid hotkey accepted
    view.set_panic_hotkey_draft("Ctrl+Alt+F9");
    assert!(view.panic_hotkey_error().is_none());

    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 2000.0));
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Features & Subsystems");
    harness.assert_contains_text("Display & UI Scale");
    harness.assert_contains_text("System Tray");
    harness.assert_contains_text("Global Hotkeys");
    harness.assert_contains_text("Elgato Stream Deck Plugin");
    harness.assert_contains_text("Not Installed");

    // Installing bundle into tempdir flips status pill to Installed
    install_plugin(Some(dir.path())).expect("install streamdeck plugin");
    view.refresh_streamdeck_status();
    harness.run_frame(|ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Installed v");
}

#[test]
fn tts_view_renders_and_persists_universal_pitch() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = TtsSettingsView::new(Arc::clone(&session));
    assert_eq!(view.default_pitch(), 0.0);

    // Clamping & persistence
    view.set_default_pitch(18.5, &mut ui_ctx);
    assert_eq!(view.default_pitch(), 12.0);
    assert_eq!(session.config().global_chat_rules.default_pitch, 12.0);

    view.set_default_pitch(-3.5, &mut ui_ctx);
    assert_eq!(view.default_pitch(), -3.5);
    assert_eq!(session.config().global_chat_rules.default_pitch, -3.5);

    view.set_default_pitch(f32::NAN, &mut ui_ctx);
    assert_eq!(view.default_pitch(), 0.0);

    // Sync from external ConfigChanged event
    session
        .update_config(|c| c.global_chat_rules.default_pitch = 4.5)
        .unwrap();
    view.handle_event(&UiEvent::ConfigChanged);
    assert_eq!(view.default_pitch(), 4.5);

    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 2600.0));
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("TTS Output Mode");
    harness.assert_contains_text("Global Default Voice, Speed & Pitch");
    harness.assert_contains_text("Pitch Shift (st):");
    harness.assert_contains_text("Hardware Preset & Voice Model Packs");
    harness.assert_contains_text("Custom Voice Blends");
    harness.assert_contains_text("Queue Catchup & Staleness Protection");
}

#[test]
fn model_download_modal_lifecycle_and_rendering() {
    let mut modal = ModelDownloadModal::new();
    assert!(!modal.is_open());

    modal.open("Kokoro-82M", 408, 2);
    assert!(modal.is_open());
    assert!(!modal.is_cancelling());

    modal.update_progress(204 * 1024 * 1024, 408 * 1024 * 1024);
    assert!((modal.progress_fraction() - 0.5).abs() < 0.01);

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        modal.ui(ui.ctx());
    });
    harness.assert_contains_text("Downloading Voice Model Files");
    harness.assert_contains_text("Model 1 of 2");
    harness.assert_contains_text("50%");

    modal.set_step(2, 2, "Supertonic INT8", 81);
    assert_eq!(modal.progress_fraction(), 0.0);

    modal.request_cancel();
    assert!(modal.is_cancelling());
    assert!(modal
        .cancel_flag()
        .load(std::sync::atomic::Ordering::SeqCst));

    // Step/progress ignored while cancelling
    modal.update_progress(100, 100);
    assert_eq!(modal.progress_fraction(), 0.0);

    modal.dismiss();
    assert!(!modal.is_open());
}

#[test]
fn audio_view_uses_mock_enumerator_and_manages_extra_outputs() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = AudioSettingsView::new(Arc::clone(&session));
    let mock = Arc::new(MockDeviceEnumerator::new(
        vec![
            DeviceInfo {
                id: "dev-1".into(),
                name: "Headphones (Test)".into(),
                is_default: true,
            },
            DeviceInfo {
                id: "dev-2".into(),
                name: "OBS Virtual Cable".into(),
                is_default: false,
            },
        ],
        vec![],
    ));
    view.set_device_enumerator(mock);
    assert_eq!(view.devices().len(), 2);

    assert!(view.add_extra_output("Alerts Bus", &mut ui_ctx));
    assert_eq!(session.config().audio.outputs.len(), 1);
    assert_eq!(session.config().audio.outputs[0].name, "Alerts Bus");

    view.handle_event(&UiEvent::VolumeChanged(0.42));

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Primary Audio Output");
    harness.assert_contains_text("Extra Named Audio Outputs");
    harness.assert_contains_text("Alerts Bus");
    harness.assert_contains_text("3D Spatial Audio (HRTF Binaural)");
    harness.assert_contains_text("Sounds & Earcons");
}

#[test]
fn translation_view_chain_reorder_and_ignore_phrases() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .set_translation_provider_api_key(TRANSLATION_PROVIDER_DEEPL, "secret-key-xyz")
        .unwrap();

    let mut view = TranslationSettingsView::new(Arc::clone(&session));
    assert!(view.providers().len() >= 6);
    assert!(view
        .providers()
        .iter()
        .any(|p| p.provider == TRANSLATION_PROVIDER_OLLAMA));

    let first_before = view.providers()[0].provider.clone();
    let second_before = view.providers()[1].provider.clone();
    view.move_provider(1, true, &mut ui_ctx);
    assert_eq!(view.providers()[0].provider, second_before);
    assert_eq!(view.providers()[1].provider, first_before);

    assert!(view.add_ignore_phrase("poggers", &mut ui_ctx));
    assert!(!view.add_ignore_phrase("POGGERS", &mut ui_ctx));
    assert_eq!(session.config().translation.ignore_phrases, vec!["poggers"]);

    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 2200.0));
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Automatic Chat Translation");
    harness.assert_contains_text("Provider Chain");
    harness.assert_contains_text("Ignore Phrases");
    harness.assert_contains_text("poggers");
    harness.assert_contains_text("Test Translation");
}

#[test]
fn rules_safety_view_renders_and_persists_pronunciations() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = RulesSafetySettingsView::new(Arc::clone(&session));

    assert!(view.add_pronunciation("(brb, b r b)", "be right back", &mut ui_ctx));
    assert_eq!(view.pronunciations().len(), 1);

    // Reload from config confirms persistence in config.extra
    let mut reloaded = RulesSafetySettingsView::new(Arc::clone(&session));
    reloaded.sync_from_config();
    assert_eq!(reloaded.pronunciations().len(), 1);
    assert_eq!(reloaded.pronunciations()[0].replacement, "be right back");

    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 2400.0));
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Global Chat Rules");
    harness.assert_contains_text("Safety & Blocked Words");
    harness.assert_contains_text("Known Bots Manager");
    harness.assert_contains_text("Pronunciation & Phrase Replacements");
    harness.assert_contains_text("be right back");
}

#[test]
fn remote_view_handles_remote_status_event_and_vram_bar() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = RemoteSettingsView::new(Arc::clone(&session));
    assert!(!view.is_connected());

    let mut info = InfoResponse {
        state: "ready".into(),
        provider: "cuda".into(),
        capabilities: Capabilities {
            tts: true,
            stt: true,
            translate: true,
            llm: true,
        },
        gpu: Some(GpuInfo {
            name: "RTX 4090".into(),
            vram_used_mb: 8192,
            vram_total_mb: 24576,
        }),
        translate_model: "gemma4:12b".into(),
        active_clients: 2,
        ..Default::default()
    };
    info.models.insert(
        "tts:kokoro".into(),
        ModelState {
            kind: "tts".into(),
            id: "kokoro".into(),
            status: "ready".into(),
            provider: "cuda".into(),
            loaded: true,
            ..Default::default()
        },
    );

    view.handle_event(&UiEvent::RemoteStatus {
        connected: true,
        info,
        err: String::new(),
    });
    assert!(view.is_connected());
    assert_eq!(view.last_info().translate_model, "gemma4:12b");

    // Enable so header badge reflects Connected state
    session.update_config(|c| c.remote.enabled = true).unwrap();
    view.handle_event(&UiEvent::ConfigChanged);

    let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 2000.0));
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Connected (ready)");
    harness.assert_contains_text("Test & Save");
    harness.assert_contains_text("Sync Models Now");
    harness.assert_contains_text("RTX 4090");
    harness.assert_contains_text("gemma4:12b");
    harness.assert_contains_text("tts:kokoro");
    harness.assert_contains_text("LAN Worker Discovery");
}

#[test]
fn logs_backups_view_export_import_and_secret_scrubbing() {
    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    session
        .update_config(|c| {
            c.websocket.auth_token = "super-secret-ws-token".into();
            c.remote.auth_token = "super-secret-remote-token".into();
            c.safety.blocked_words = vec!["badword1".into()];
            c.bots.custom_bots = vec!["twitch:mybot".into()];
        })
        .unwrap();

    let mut view = LogsBackupsSettingsView::new(Arc::clone(&session));
    let dir = tempfile::tempdir().expect("tempdir");
    let json_path = dir.path().join("backup.json");
    let zip_path = dir.path().join("backup.zip");

    // Export JSON and verify secrets are scrubbed
    view.export_json_to(&json_path).expect("export json");
    let raw_json = std::fs::read_to_string(&json_path).unwrap();
    assert!(!raw_json.contains("super-secret-ws-token"));
    assert!(!raw_json.contains("super-secret-remote-token"));
    assert!(raw_json.contains("badword1"));

    // Export ZIP
    let included = view.export_zip_to(&zip_path).expect("export zip");
    assert!(included.contains(&"config-backup.json".to_string()));
    assert!(included.contains(&"support-manifest.json".to_string()));

    // Clear blocked words in session, then import ZIP via selective merge
    session
        .update_config(|c| {
            c.safety.blocked_words.clear();
            c.bots.custom_bots.clear();
        })
        .unwrap();
    view.load_backup_for_import(&zip_path).expect("load zip");
    assert!(view.import_dialog.is_open());

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("Event & Chat Logging");
    harness.assert_contains_text("STT Transcript Privacy");
    harness.assert_contains_text("Backup & Restore Wizard");
    harness.assert_contains_text("Import TownCrier Backup");
    harness.assert_contains_text("Secret Scrubbing Active");

    view.import_dialog.set_mode(IMPORT_MODE_SELECTIVE_MERGE);
    let msg = view
        .import_dialog
        .apply_to_session(&session)
        .expect("apply selective merge");
    assert!(msg.contains("Imported configuration"));
    assert_eq!(session.config().safety.blocked_words, vec!["badword1"]);
    assert_eq!(session.config().bots.custom_bots, vec!["twitch:mybot"]);

    // Full restore path
    view.import_dialog.set_mode(IMPORT_MODE_FULL_RESTORE);
    view.import_dialog
        .apply_to_session(&session)
        .expect("apply full restore");
    view.import_dialog.close();
    assert!(!view.import_dialog.is_open());

    assert_eq!(format_bytes_human(512), "512 B");
    assert_eq!(format_bytes_human(2048), "2.0 KB");
    assert_eq!(format_bytes_human(5 * 1024 * 1024), "5.0 MB");
}

#[test]
fn about_view_and_update_dialog_sanitize_notes() {
    let dirty_md = "## What's New\n\n![banner](https://example.com/b.png)\n<img src='x.png' />\n| Col |\n| --- |\n| ![pic](a.png) |\n\n- Added pitch slider\n";
    let clean = sanitize_release_notes(dirty_md);
    assert!(!clean.contains("!["));
    assert!(!clean.contains("<img"));
    assert!(clean.contains("Added pitch slider"));

    let mut dlg = UpdateDialog::new();
    assert!(!dlg.is_open());
    dlg.open(
        "v0.6.0",
        dirty_md,
        "https://github.com/mrpoundsign/TownCrier/releases/tag/v0.6.0",
    );
    assert!(dlg.is_open());
    assert_eq!(dlg.tag(), "v0.6.0");
    assert!(dlg.body().contains("Added pitch slider"));
    assert!(!dlg.body().contains("![banner]"));

    let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
    let mut view = AboutSettingsView::new(Arc::clone(&session));
    view.handle_event(&UiEvent::UpdateAvailable {
        tag: "v0.6.1".into(),
        body: "Bug fixes ![img](https://example.com/a.png)".into(),
        url: "https://github.com/mrpoundsign/TownCrier/releases".into(),
    });
    assert!(view.update_dialog.is_open());

    let mut harness = TestUiHarness::default();
    harness.run_frames(2, |ui| {
        view.ui(ui, &mut ui_ctx);
    });
    harness.assert_contains_text("TownCrier");
    harness.assert_contains_text("AGPL-3.0");
    harness.assert_contains_text("Diagnostic Paths");
    harness.assert_contains_text("Update Available — v0.6.1");
    harness.assert_contains_text("Bug fixes");
}
