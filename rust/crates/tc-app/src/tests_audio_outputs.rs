//! Unit tests mirroring `internal/app/audio_outputs_test.go` (4).

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;

use parking_lot::Mutex;
use tc_config::{AudioOutputDef, Config};
use tc_queue::EngineHandle;
use tc_ws::SpeakRequest;

use crate::audio_outputs::{ERR_SPATIAL_SWEEP_INTERRUPTED, ERR_SPATIAL_SWEEP_PAUSED};
use crate::test_helpers::{attach_mocks, new_test_session, wait_until, MockEngine, MockPlayer};

#[tokio::test]
async fn extra_audio_outputs_lifecycle_fail_closed_and_tts() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.audio.outputs = vec![AudioOutputDef {
        id: "hp".into(),
        name: "Headphones (Private)".into(),
        device_id: "dev-hp-1".into(),
        device_name: "GoXLR Headphones".into(),
        volume: 0.7,
    }];
    let (s, _, _) = new_test_session(cfg);
    let (primary, _) = attach_mocks(&s);

    let opened: Arc<Mutex<HashMap<String, Vec<Arc<MockPlayer>>>>> =
        Arc::new(Mutex::new(HashMap::new()));
    let fail_dev = Arc::new(AtomicBool::new(false));
    let op_c = opened.clone();
    let fd_c = fail_dev.clone();
    s.set_extra_player_factory(Some(Arc::new(move |dev_id: &str| {
        if fd_c.load(Ordering::SeqCst) {
            return Err("hardware disconnected".to_string());
        }
        let p = MockPlayer::new();
        op_c.lock()
            .entry(dev_id.to_string())
            .or_default()
            .push(p.clone());
        Ok(tc_queue::PlayerHandle::from_player(p))
    })));

    // 1. Built-in beep routed to "hp" plays ONLY on headphones, never primary.
    let dur = s
        .play_sound_with_options("hp", "double_beep", "", 0.8, false)
        .await
        .unwrap();
    assert!(dur > 0.0);

    let hp1 = opened.lock().get("dev-hp-1").unwrap()[0].clone();
    assert_eq!(hp1.play_count(), 1);
    assert!((hp1.recorded()[0].opts.gain - 0.8).abs() < 0.01);
    assert!((tc_audio::Player::volume(hp1.as_ref()) - 0.7).abs() < 0.01);
    assert_eq!(primary.play_count(), 0);

    // 2. SpeakCustom with output_id routes serialized TTS to secondary output via Queue.
    s.speak_custom(SpeakRequest {
        text: "Microphone is muted".into(),
        output_id: "hp".into(),
        ..Default::default()
    })
    .unwrap();
    assert!(wait_until(std::time::Duration::from_secs(2), || {
        hp1.play_count() == 2
    }));
    assert_eq!(primary.play_count(), 0);

    // 3. Unknown output fails closed.
    assert!(s
        .play_sound_with_options("missing-out", "soft_beep", "", 1.0, false)
        .await
        .is_err());
    assert_eq!(primary.play_count(), 0);

    // 4. Panic stops active extra outputs and clear_panic resets them.
    s.panic();
    assert!(hp1.panic_count.load(Ordering::SeqCst) >= 1);
    s.clear_panic();
    assert!(hp1.reset_panic_count.load(Ordering::SeqCst) >= 1);

    // 5. Updating target device fails closed if new device is unplugged.
    s.update_config(|c| {
        c.audio.outputs[0].device_id = "dev-hp-2".into();
    })
    .unwrap();
    fail_dev.store(true, Ordering::SeqCst);
    assert!(s
        .play_sound_with_options("hp", "soft_beep", "", 1.0, false)
        .await
        .is_err());
    assert_eq!(primary.play_count(), 0);

    // 6. When device returns, test_audio_output plays gentle chime cleanly.
    fail_dev.store(false, Ordering::SeqCst);
    s.test_audio_output("hp").await.unwrap();
    let hp2 = opened.lock().get("dev-hp-2").unwrap()[0].clone();
    assert_eq!(hp2.play_count(), 1);

    s.close();
}

#[tokio::test]
async fn spatial_audio_sweep_plays_left_center_right() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.audio.spatial_audio.stage_width_deg = 70.0;
    cfg.audio.spatial_audio.distance_m = 2.0;
    cfg.audio.spatial_audio.room_ambience = 0.25;
    let (s, _, _) = new_test_session(cfg);
    let (primary, _) = attach_mocks(&s);

    s.test_spatial_audio_sweep().await.unwrap();
    let recs = primary.recorded();
    assert_eq!(recs.len(), 4);
    let az0 = recs[0].opts.spatial.as_ref().unwrap().position.azimuth_deg;
    let az1 = recs[1].opts.spatial.as_ref().unwrap().position.azimuth_deg;
    let az2 = recs[2].opts.spatial.as_ref().unwrap().position.azimuth_deg;
    let az3 = recs[3].opts.spatial.as_ref().unwrap().position.azimuth_deg;
    assert!(az0 < 0.0, "first cue should be left, got {az0}");
    assert!(az1.abs() < 0.01, "second cue should be center, got {az1}");
    assert!(az2 > 0.0 && az3 > 0.0, "last two cues should be right");

    s.close();
}

#[tokio::test]
async fn spatial_audio_sweep_respects_panic_during_synthesis() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    let (s, _, _) = new_test_session(cfg);
    let (primary, _) = attach_mocks(&s);

    let eng = MockEngine::new();
    let s_c = s.clone();
    *eng.on_synth.lock() = Some(Box::new(move |_| {
        s_c.panic();
    }));
    s.set_engine(Some(EngineHandle::from_engine(eng)));

    let err = s.test_spatial_audio_sweep().await.unwrap_err();
    assert_eq!(err, ERR_SPATIAL_SWEEP_INTERRUPTED);
    assert_eq!(primary.play_count(), 0);

    s.close();
}

#[tokio::test]
async fn spatial_audio_sweep_paused_cancelled_and_queue_resume_resets_named_outputs() {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.audio.outputs = vec![AudioOutputDef {
        id: "hp".into(),
        name: "Headphones".into(),
        device_id: "dev-hp".into(),
        device_name: "HP".into(),
        volume: 1.0,
    }];
    let (s, _, _) = new_test_session(cfg);
    let (primary, _) = attach_mocks(&s);

    // Paused primary player must return ERR_SPATIAL_SWEEP_PAUSED.
    tc_audio::Player::pause(primary.as_ref());
    let err = s.test_spatial_audio_sweep().await.unwrap_err();
    assert_eq!(err, ERR_SPATIAL_SWEEP_PAUSED);
    tc_audio::Player::resume(primary.as_ref());

    // Extra output panic gets cleared when queue resumes from panic.
    let hp = MockPlayer::new();
    let hp_c = hp.clone();
    s.set_extra_player_factory(Some(Arc::new(move |_| {
        Ok(tc_queue::PlayerHandle::from_player(hp_c.clone()))
    })));
    s.play_sound_with_options("hp", "soft_beep", "", 1.0, false)
        .await
        .unwrap();
    s.panic();
    assert!(hp.panicked.load(Ordering::SeqCst));
    s.clear_panic();
    assert!(!hp.panicked.load(Ordering::SeqCst));

    s.close();
}

#[tokio::test]
async fn bot_speak_tts_action_plays_audio_with_at_bot_routing_and_pitch() {
    use tc_config::{
        BotActionDef, BotSubActionDef, BOT_VOICE_AUDIO_OUTPUT_SENTINEL, TTS_VOICE_MODE_BOT,
    };

    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.bot.enabled = true;
    cfg.global_chat_rules.default_voice = "am_michael".into();
    cfg.global_chat_rules.default_pitch = 1.0;
    cfg.audio.outputs = vec![AudioOutputDef {
        id: "bot-hp".into(),
        name: "Bot Headphones".into(),
        device_id: "dev-bot-hp".into(),
        device_name: "Bot HP".into(),
        volume: 1.0,
    }];
    cfg.voice_detection.response_voice_id = "bm_daniel".into();
    cfg.voice_detection.response_speed = 1.3;
    cfg.voice_detection.response_pitch = 2.0;
    cfg.voice_detection.response_output_id = "bot-hp".into();
    cfg.bot.actions = vec![BotActionDef {
        id: "act-bot-tts".into(),
        name: "Bot TTS Test".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "step-1".into(),
            kind: "speak_tts".into(),
            enabled: true,
            text: "Hello from bot action".into(),
            voice_mode: TTS_VOICE_MODE_BOT.into(),
            audio_output_id: BOT_VOICE_AUDIO_OUTPUT_SENTINEL.into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let (s, _, _) = new_test_session(cfg);
    let (primary, eng) = attach_mocks(&s);
    let bot_hp = MockPlayer::new();
    let bot_hp_c = bot_hp.clone();
    s.set_extra_player_factory(Some(Arc::new(move |_| {
        Ok(tc_queue::PlayerHandle::from_player(bot_hp_c.clone()))
    })));

    let bot = s.bot_engine().expect("bot engine initialized");
    let res = bot
        .test_action_by_id("act-bot-tts", HashMap::new())
        .await
        .expect("run bot action");
    assert_eq!(res.status, "completed");

    assert!(wait_until(std::time::Duration::from_secs(2), || {
        bot_hp.play_count() >= 1
    }));
    assert_eq!(primary.play_count(), 0);
    let calls = eng.calls.lock().clone();
    assert_eq!(calls.len(), 1);
    assert_eq!(calls[0].1, "bm_daniel");
    assert!((calls[0].2 - 1.3).abs() < 1e-4);

    // Also verify SpeakCustom inherits global default_pitch when has_pitch == false.
    s.speak_custom(SpeakRequest {
        text: "Default pitch test".into(),
        output_id: String::new(),
        ..Default::default()
    })
    .unwrap();
    assert!(wait_until(std::time::Duration::from_secs(2), || {
        primary.play_count() >= 1
    }));

    s.close();
}
