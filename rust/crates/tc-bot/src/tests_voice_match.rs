use std::collections::HashMap;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::Duration;

use chrono::{TimeZone, Utc};
use parking_lot::{Mutex, RwLock};
use tc_chat::{Event, EventKind};
use tc_config::{
    default_config, BotActionDef, BotCommandDef, BotSubActionDef, BotVoiceCommandDef, Config,
};

use crate::engine::{Engine, HostBridge};
use crate::store::Store;
use crate::triggers::match_voice_phrase;
use crate::voice_match::strip_wake_word;

async fn wait_until<F: Fn() -> bool>(cond: F) {
    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    loop {
        if cond() {
            return;
        }
        if tokio::time::Instant::now() >= deadline {
            panic!("timed out waiting for condition");
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
}

fn new_voice_engine(cfg: Arc<RwLock<Config>>, hits: Arc<AtomicUsize>) -> Engine {
    let st = Store::open(":memory:").unwrap();
    let cfg_cb = Arc::clone(&cfg);
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.read().clone())),
            speak_tts: Some(Arc::new(move |_text, _voice, _speed, _prio, _user| {
                hits.fetch_add(1, Ordering::SeqCst);
                Ok(())
            })),
            ..Default::default()
        },
    );
    eng.start();
    eng
}

#[tokio::test]
async fn voice_command_punctuation_and_phonetic_matching() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-hello".into(),
        name: "Say Hello".into(),
        enabled: true,
        queue_id: "concurrent".into(),
        sub_actions: vec![BotSubActionDef {
            id: "s1".into(),
            kind: "speak_tts".into(),
            enabled: true,
            text: "Hello there".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-1".into(),
        name: "Octo Hello".into(),
        enabled: true,
        phrase: "octo say hello".into(),
        match_mode: "contains".into(),
        action_id: "act-hello".into(),
        ..Default::default()
    }];
    let cfg = Arc::new(RwLock::new(cfg));
    let hits = Arc::new(AtomicUsize::new(0));
    let eng = new_voice_engine(Arc::clone(&cfg), Arc::clone(&hits));

    let ev = eng.on_voice_transcript("Octo, say hello.");
    assert_eq!(ev.matches.len(), 1);
    assert!(ev.matches[0].fired);
    wait_until(|| hits.load(Ordering::SeqCst) == 1).await;

    cfg.write().bot.voice_commands[0].match_mode = "exact".into();
    let ev = eng.on_voice_transcript("Octo. Say hello!");
    assert_eq!(ev.matches.len(), 1);
    assert!(ev.matches[0].fired);
    wait_until(|| hits.load(Ordering::SeqCst) == 2).await;

    cfg.write().bot.voice_commands[0].match_mode = "phonetic".into();
    for sample in [
        "Auto, say hello.",
        "Otto say hello!",
        "Octa say hello",
        "Okto say hello",
        "Ock toe, say hello.",
    ] {
        let dry = eng.test_voice_transcript(sample, false);
        assert_eq!(
            dry.matches.len(),
            1,
            "expected match for {sample:?}: {}",
            dry.note
        );
        assert!(!dry.matches[0].fired);
    }
    for neg in ["about say hello", "potato say hello", "hello there friend"] {
        let dry = eng.test_voice_transcript(neg, false);
        assert!(dry.matches.is_empty(), "expected no match for {neg:?}");
    }
    eng.close().await.unwrap();
}

#[tokio::test]
async fn voice_command_wake_word_same_utterance_window_and_ignore_flag() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.voice_detection.wake_word = "octo".into();
    cfg.voice_detection.wake_window_sec = 6;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-hello".into(),
            name: "Say Hello".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "s1".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "Hello".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-panic".into(),
            name: "Always Panic".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "s2".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "Emergency".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    cfg.bot.voice_commands = vec![
        BotVoiceCommandDef {
            id: "vc-hello".into(),
            name: "Hello".into(),
            enabled: true,
            phrase: "say hello".into(),
            match_mode: "contains".into(),
            action_id: "act-hello".into(),
            ..Default::default()
        },
        BotVoiceCommandDef {
            id: "vc-full".into(),
            name: "Legacy Octo Hello".into(),
            enabled: true,
            phrase: "octo say hello".into(),
            match_mode: "phonetic".into(),
            action_id: "act-hello".into(),
            ..Default::default()
        },
        BotVoiceCommandDef {
            id: "vc-always".into(),
            name: "Always".into(),
            enabled: true,
            phrase: "red alert".into(),
            match_mode: "contains".into(),
            ignore_wake_word: true,
            action_id: "act-panic".into(),
            ..Default::default()
        },
    ];
    let cfg = Arc::new(RwLock::new(cfg));
    let cur_time = Arc::new(Mutex::new(
        Utc.with_ymd_and_hms(2026, 11, 26, 0, 0, 0).unwrap(),
    ));
    let hits = Arc::new(AtomicUsize::new(0));
    let eng = new_voice_engine(Arc::clone(&cfg), Arc::clone(&hits));
    let t_cb = Arc::clone(&cur_time);
    eng.set_now_func(Arc::new(move || *t_cb.lock()));

    let ev = eng.on_voice_transcript("say hello");
    assert_eq!(ev.wake_state, "waiting");
    assert_eq!(ev.matches.len(), 1);
    assert!(!ev.matches[0].fired);
    assert!(ev.matches[0].skip_reason.contains("wake phrase"));

    let ev_always = eng.on_voice_transcript("red alert!");
    assert_eq!(ev_always.matches.len(), 1);
    assert!(ev_always.matches[0].fired);
    wait_until(|| hits.load(Ordering::SeqCst) == 1).await;

    let ev_same = eng.on_voice_transcript("Otto, say hello!");
    assert_eq!(ev_same.wake_state, "same_utterance");
    assert_eq!(ev_same.effective, "say hello");
    assert_eq!(ev_same.matches.len(), 2);
    wait_until(|| hits.load(Ordering::SeqCst) == 3).await;

    let ev_dry = eng.test_voice_transcript("Auto.", false);
    assert_eq!(ev_dry.wake_state, "armed");
    let ev_after_dry = eng.on_voice_transcript("say hello");
    assert_eq!(ev_after_dry.wake_state, "waiting");

    let ev_arm = eng.on_voice_transcript("Auto.");
    assert_eq!(ev_arm.wake_state, "armed");

    *cur_time.lock() += chrono::Duration::seconds(3);
    let ev_follow = eng.on_voice_transcript("say hello");
    assert_eq!(ev_follow.wake_state, "armed_window");
    wait_until(|| hits.load(Ordering::SeqCst) == 4).await;

    let ev_second = eng.on_voice_transcript("say hello");
    assert_eq!(ev_second.wake_state, "waiting");

    let _ = eng.on_voice_transcript("Octo");
    *cur_time.lock() += chrono::Duration::seconds(7);
    let ev_exp = eng.on_voice_transcript("say hello");
    assert_eq!(ev_exp.wake_state, "waiting");

    cfg.write().voice_detection.wake_word = "octothorpe, hey octo, dr thorpe".into();
    let ev_alias = eng.on_voice_transcript("Dr. Thorpe, say hello.");
    assert_eq!(ev_alias.wake_state, "same_utterance");
    assert_eq!(ev_alias.effective, "say hello");
    assert_eq!(ev_alias.matches.len(), 1);
    assert_eq!(ev_alias.matches[0].command_id, "vc-hello");
    wait_until(|| hits.load(Ordering::SeqCst) == 5).await;

    let ev_alias_arm = eng.on_voice_transcript("Hey, Octo.");
    assert_eq!(ev_alias_arm.wake_state, "armed");
    eng.close().await.unwrap();
}

#[tokio::test]
async fn voice_command_response_voice_precedence() {
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.voice_detection.response_voice_id = "bm_lewis".into();
    cfg.voice_detection.response_speed = 1.25;
    cfg.bot.actions = vec![
        BotActionDef {
            id: "act-default-voice".into(),
            name: "Say Hello Default Step".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "s1".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "Hello from bot".into(),
                ..Default::default()
            }],
            ..Default::default()
        },
        BotActionDef {
            id: "act-override-voice".into(),
            name: "Say Hello Explicit Step".into(),
            enabled: true,
            queue_id: "concurrent".into(),
            sub_actions: vec![BotSubActionDef {
                id: "s2".into(),
                kind: "speak_tts".into(),
                enabled: true,
                text: "Override voice".into(),
                voice_id: "af_bella".into(),
                speed: 0.90,
                ..Default::default()
            }],
            ..Default::default()
        },
    ];
    cfg.bot.commands = vec![BotCommandDef {
        id: "cmd-1".into(),
        name: "Chat Hello".into(),
        enabled: true,
        trigger: "!hello".into(),
        match_mode: "exact".into(),
        action_id: "act-default-voice".into(),
        ..Default::default()
    }];
    cfg.bot.voice_commands = vec![
        BotVoiceCommandDef {
            id: "vc-default".into(),
            name: "Voice Default".into(),
            enabled: true,
            phrase: "say hello".into(),
            match_mode: "contains".into(),
            action_id: "act-default-voice".into(),
            ..Default::default()
        },
        BotVoiceCommandDef {
            id: "vc-override".into(),
            name: "Voice Override".into(),
            enabled: true,
            phrase: "use bella".into(),
            match_mode: "contains".into(),
            action_id: "act-override-voice".into(),
            ..Default::default()
        },
    ];

    let st = Store::open(":memory:").unwrap();
    let calls: Arc<Mutex<Vec<(String, String, f32)>>> = Arc::new(Mutex::new(Vec::new()));
    let c_cb = Arc::clone(&calls);
    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            speak_tts: Some(Arc::new(move |text, voice_id, speed, _prio, _user| {
                c_cb.lock().push((text, voice_id, speed));
                Ok(())
            })),
            ..Default::default()
        },
    );
    eng.start();

    eng.on_voice_transcript("say hello");
    wait_until(|| calls.lock().len() == 1).await;
    assert_eq!(
        calls.lock()[0],
        ("Hello from bot".into(), "bm_lewis".into(), 1.25)
    );

    eng.on_voice_transcript("use bella");
    wait_until(|| calls.lock().len() == 2).await;
    assert_eq!(
        calls.lock()[1],
        ("Override voice".into(), "af_bella".into(), 0.90)
    );

    eng.on_event(&Event {
        id: "msg-1".into(),
        platform: "twitch".into(),
        kind: EventKind::Message,
        user_name: "alice".into(),
        text: "!hello".into(),
        ..Default::default()
    });
    wait_until(|| calls.lock().len() == 3).await;
    assert_eq!(
        calls.lock()[2],
        ("Hello from bot".into(), String::new(), 0.0)
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn voice_command_phrase_choice_group_expansion() {
    let vc = BotVoiceCommandDef {
        phrase: "(activate, switch to) desktop".into(),
        match_mode: "contains".into(),
        ..Default::default()
    };
    assert!(match_voice_phrase(&vc, "please activate desktop now").is_some());
    assert!(match_voice_phrase(&vc, "could you switch to desktop").is_some());
    assert!(match_voice_phrase(&vc, "activate laptop").is_none());

    let vc_exact = BotVoiceCommandDef {
        phrase: "(activate, switch to) desktop".into(),
        match_mode: "exact".into(),
        ..Default::default()
    };
    assert!(match_voice_phrase(&vc_exact, "Switch to desktop!").is_some());
    assert!(match_voice_phrase(&vc_exact, "please switch to desktop").is_none());

    let vc_ph = BotVoiceCommandDef {
        phrase: "(activate, switch to) desktop".into(),
        match_mode: "phonetic".into(),
        ..Default::default()
    };
    assert!(match_voice_phrase(&vc_ph, "switch to desk top").is_some());
    assert!(match_voice_phrase(&vc_ph, "switch to laptop").is_none());

    let vc_nested = BotVoiceCommandDef {
        phrase: "(turn, switch) (on, off) the lights".into(),
        match_mode: "contains".into(),
        ..Default::default()
    };
    assert!(match_voice_phrase(&vc_nested, "turn on the lights").is_some());
    assert!(match_voice_phrase(&vc_nested, "switch off the lights please").is_some());

    let mut vc_re = BotVoiceCommandDef {
        phrase: "(activate, switch to) desktop".into(),
        match_mode: "regex".into(),
        ..Default::default()
    };
    assert!(match_voice_phrase(&vc_re, "activate desktop").is_none());
    vc_re.phrase = "(activate|switch) desktop".into();
    assert!(match_voice_phrase(&vc_re, "switch desktop").is_some());

    let vc_unb = BotVoiceCommandDef {
        phrase: "(activate desktop".into(),
        match_mode: "contains".into(),
        ..Default::default()
    };
    assert!(match_voice_phrase(&vc_unb, "activate desktop").is_some());

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-hello".into(),
        name: "Say Hello".into(),
        enabled: true,
        queue_id: "concurrent".into(),
        sub_actions: vec![BotSubActionDef {
            id: "s1".into(),
            kind: "speak_tts".into(),
            enabled: true,
            text: "Hello there".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-1".into(),
        name: "Greet".into(),
        enabled: true,
        phrase: "(say, shout) hello".into(),
        match_mode: "contains".into(),
        action_id: "act-hello".into(),
        ..Default::default()
    }];
    let hits = Arc::new(AtomicUsize::new(0));
    let eng = new_voice_engine(Arc::new(RwLock::new(cfg)), Arc::clone(&hits));
    let ev = eng.on_voice_transcript("shout hello");
    assert_eq!(ev.matches.len(), 1);
    assert!(ev.matches[0].fired);
    wait_until(|| hits.load(Ordering::SeqCst) == 1).await;
    eng.close().await.unwrap();
}

#[tokio::test]
async fn wake_word_choice_group_expansion() {
    assert_eq!(
        strip_wake_word("hey buddy say hello", "octo, (hey, ok) buddy"),
        Some("say hello".into())
    );
    assert_eq!(
        strip_wake_word("ok buddy say hello", "octo, (hey, ok) buddy"),
        Some("say hello".into())
    );
    assert_eq!(
        strip_wake_word("hey pal say hello", "octo, (hey, ok) buddy"),
        None
    );
    assert_eq!(
        strip_wake_word("ok thingy say hello", "(hey,ok (thing,thingy)), computer"),
        Some("say hello".into())
    );
    assert_eq!(
        strip_wake_word("computer say hello", "(hey,ok (thing,thingy)), computer"),
        Some("say hello".into())
    );
    assert_eq!(
        strip_wake_word("Dr. Thorpe, say hello.", "octothorpe, hey octo, dr thorpe"),
        Some("say hello".into())
    );

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.voice_detection.wake_word = "(hey, ok) computer".into();
    cfg.voice_detection.wake_window_sec = 6;
    cfg.bot.actions = vec![BotActionDef {
        id: "act-hello".into(),
        name: "Say Hello".into(),
        enabled: true,
        queue_id: "concurrent".into(),
        sub_actions: vec![BotSubActionDef {
            id: "s1".into(),
            kind: "speak_tts".into(),
            enabled: true,
            text: "Hello".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];
    cfg.bot.voice_commands = vec![BotVoiceCommandDef {
        id: "vc-hello".into(),
        name: "Hello".into(),
        enabled: true,
        phrase: "say hello".into(),
        match_mode: "contains".into(),
        action_id: "act-hello".into(),
        ..Default::default()
    }];
    let hits = Arc::new(AtomicUsize::new(0));
    let eng = new_voice_engine(Arc::new(RwLock::new(cfg)), Arc::clone(&hits));
    let ev = eng.on_voice_transcript("Ok, computer, say hello!");
    assert_eq!(ev.wake_state, "same_utterance");
    assert_eq!(ev.matches.len(), 1);
    assert!(ev.matches[0].fired);
    let _ = HashMap::<String, String>::new();
    eng.close().await.unwrap();
}
