use tc_config::{
    ReadRules, IGNORE_MENTIONS_ALL, IGNORE_MENTIONS_OFF, IGNORE_MENTIONS_REPLIES_AND_LEADING,
};

use crate::event::{Event, EventKind};
use crate::rules::{
    evaluate_read_rules, extract_leading_mention, extract_mentions, normalize_broadcaster_handle,
    should_ignore_mention_or_reply,
};

#[test]
fn evaluate_read_rules_all_chat() {
    let rules = ReadRules {
        all_chat: true,
        ..Default::default()
    };
    let ev = Event {
        kind: EventKind::Message,
        text: "hello world".into(),
        roles: vec!["broadcaster".into()],
        ..Default::default()
    };
    let (speak, text) = evaluate_read_rules(Some(&ev), &rules);
    assert!(speak);
    assert_eq!(text, "");
}

#[test]
fn evaluate_read_rules_role_gating() {
    let rules = ReadRules {
        all_chat: true,
        role_gated: true,
        roles: vec!["mod".into(), "broadcaster".into()],
        ..Default::default()
    };
    let broadcaster_ev = Event {
        kind: EventKind::Message,
        text: "streamer message".into(),
        roles: vec!["broadcaster".into()],
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&broadcaster_ev), &rules).0);

    let viewer_ev = Event {
        kind: EventKind::Message,
        text: "viewer message".into(),
        roles: vec![],
        ..Default::default()
    };
    assert!(!evaluate_read_rules(Some(&viewer_ev), &rules).0);
}

#[test]
fn evaluate_read_rules_prefix_only() {
    let rules = ReadRules {
        all_chat: false,
        prefix_only: true,
        prefix: "!tts".into(),
        ..Default::default()
    };
    let normal_ev = Event {
        kind: EventKind::Message,
        text: "just chatting".into(),
        ..Default::default()
    };
    assert!(!evaluate_read_rules(Some(&normal_ev), &rules).0);

    let prefix_ev = Event {
        kind: EventKind::Message,
        text: "!tts please speak this".into(),
        ..Default::default()
    };
    let (speak, stripped) = evaluate_read_rules(Some(&prefix_ev), &rules);
    assert!(speak);
    assert_eq!(stripped, "please speak this");
}

#[test]
fn evaluate_read_rules_paid_only() {
    let rules = ReadRules {
        all_chat: false,
        paid_only: true,
        ..Default::default()
    };
    let normal_ev = Event {
        kind: EventKind::Message,
        text: "free chat".into(),
        ..Default::default()
    };
    assert!(!evaluate_read_rules(Some(&normal_ev), &rules).0);

    let cheer_ev = Event {
        kind: EventKind::Cheer,
        text: "cheer100 woohoo!".into(),
        amount: 100.0,
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&cheer_ev), &rules).0);
}

#[test]
fn evaluate_read_rules_ignored_prefixes() {
    let rules = ReadRules {
        all_chat: true,
        ignore_prefixes: true,
        ignored_prefixes: vec!["!".into(), "?".into(), "$".into()],
        ..Default::default()
    };

    let bot_cmd = Event {
        kind: EventKind::Message,
        text: "!discord".into(),
        ..Default::default()
    };
    assert!(!evaluate_read_rules(Some(&bot_cmd), &rules).0);

    let q_cmd = Event {
        kind: EventKind::Message,
        text: "?points".into(),
        ..Default::default()
    };
    assert!(!evaluate_read_rules(Some(&q_cmd), &rules).0);

    let normal = Event {
        kind: EventKind::Message,
        text: "hello world".into(),
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&normal), &rules).0);

    let mid_excl = Event {
        kind: EventKind::Message,
        text: "great stream!".into(),
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&mid_excl), &rules).0);

    let mut rules_disabled = rules.clone();
    rules_disabled.ignore_prefixes = false;
    assert!(evaluate_read_rules(Some(&bot_cmd), &rules_disabled).0);

    let rules_prefix = ReadRules {
        all_chat: true,
        prefix_only: true,
        prefix: "!tts".into(),
        ignore_prefixes: true,
        ignored_prefixes: vec!["!".into()],
        ..Default::default()
    };
    let tts_ev = Event {
        kind: EventKind::Message,
        text: "!tts speak this aloud".into(),
        ..Default::default()
    };
    let (speak, stripped) = evaluate_read_rules(Some(&tts_ev), &rules_prefix);
    assert!(speak);
    assert_eq!(stripped, "speak this aloud");

    let song_ev = Event {
        kind: EventKind::Message,
        text: "!song".into(),
        ..Default::default()
    };
    assert!(!evaluate_read_rules(Some(&song_ev), &rules_prefix).0);
}

#[test]
fn evaluate_read_rules_fan_club_level() {
    let rules = ReadRules {
        all_chat: true,
        role_gated: true,
        roles: vec!["mod".into(), "subscriber".into(), "fan_club".into()],
        min_fan_club_level: 10,
        ..Default::default()
    };

    let low = Event {
        kind: EventKind::Message,
        text: "level 5 fan".into(),
        roles: vec!["fan_club".into()],
        fan_club_level: 5,
        ..Default::default()
    };
    assert!(!evaluate_read_rules(Some(&low), &rules).0);

    let exact = Event {
        kind: EventKind::Message,
        text: "level 10 fan".into(),
        roles: vec!["fan_club".into()],
        fan_club_level: 10,
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&exact), &rules).0);

    let high = Event {
        kind: EventKind::Message,
        text: "level 25 fan".into(),
        roles: vec!["fan_club".into()],
        fan_club_level: 25,
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&high), &rules).0);

    let mod_low = Event {
        kind: EventKind::Message,
        text: "mod message".into(),
        roles: vec!["mod".into(), "fan_club".into()],
        fan_club_level: 2,
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&mod_low), &rules).0);

    let superfan = Event {
        kind: EventKind::Message,
        text: "superfan message".into(),
        roles: vec!["subscriber".into()],
        fan_club_level: 0,
        ..Default::default()
    };
    assert!(evaluate_read_rules(Some(&superfan), &rules).0);
}

#[test]
fn extract_mentions_and_leading_mention() {
    let mentions = extract_mentions("@Alice hey have you seen @Bob_123's stream?");
    assert_eq!(mentions, vec!["Alice", "Bob_123"]);
    assert_eq!(
        extract_leading_mention("@Alice hey have you seen @Bob_123's stream?"),
        Some("Alice".to_string())
    );

    let mentions = extract_mentions("I totally agree with @charlie!");
    assert_eq!(mentions, vec!["charlie"]);
    assert_eq!(
        extract_leading_mention("I totally agree with @charlie!"),
        None
    );

    assert!(extract_mentions("Contact me at support@example.com or @ for info").is_empty());
    assert_eq!(extract_leading_mention("support@example.com hello"), None);
}

#[test]
fn normalize_broadcaster_handle_cases() {
    let cases = [
        ("@MrPoundSign", "mrpoundsign"),
        ("https://www.twitch.tv/MrPoundSign", "mrpoundsign"),
        ("https://www.youtube.com/@StreamerHandle", "streamerhandle"),
        (
            "https://www.tiktok.com/@tiktok_creator/live",
            "tiktok_creator",
        ),
        ("kickstreamer#12345:67890", "kickstreamer"),
    ];
    for (input, want) in cases {
        assert_eq!(normalize_broadcaster_handle(input), want, "input={input:?}");
    }
}

#[test]
fn should_ignore_mention_or_reply_cases() {
    const BROADCASTER: &str = "https://www.twitch.tv/streamer_jane";

    let leading_viewer = Event {
        kind: EventKind::Message,
        text: "@other_viewer how are you doing?".into(),
        ..Default::default()
    };
    let mid_viewer = Event {
        kind: EventKind::Message,
        text: "That was awesome @other_viewer!".into(),
        ..Default::default()
    };
    let leading_broadcaster = Event {
        kind: EventKind::Message,
        text: "@Streamer_Jane look behind you!".into(),
        ..Default::default()
    };
    let mid_broadcaster = Event {
        kind: EventKind::Message,
        text: "Great play @Streamer_Jane!".into(),
        ..Default::default()
    };
    let reply_viewer = Event {
        kind: EventKind::Message,
        is_reply: true,
        reply_to_user: "other_viewer".into(),
        text: "@other_viewer totally agree".into(),
        ..Default::default()
    };
    let reply_broadcaster = Event {
        kind: EventKind::Message,
        is_reply: true,
        reply_to_user: "streamer_jane".into(),
        text: "@Streamer_Jane I love this game".into(),
        ..Default::default()
    };
    let paid_mention = Event {
        kind: EventKind::Message,
        amount: 5.0,
        text: "@other_viewer hype!".into(),
        ..Default::default()
    };

    assert!(!should_ignore_mention_or_reply(
        Some(&leading_viewer),
        IGNORE_MENTIONS_OFF,
        false,
        BROADCASTER
    ));
    assert!(!should_ignore_mention_or_reply(
        Some(&reply_viewer),
        IGNORE_MENTIONS_OFF,
        false,
        BROADCASTER
    ));

    assert!(should_ignore_mention_or_reply(
        Some(&leading_viewer),
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        false,
        BROADCASTER
    ));
    assert!(should_ignore_mention_or_reply(
        Some(&reply_viewer),
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        false,
        BROADCASTER
    ));
    assert!(!should_ignore_mention_or_reply(
        Some(&mid_viewer),
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        false,
        BROADCASTER
    ));
    assert!(should_ignore_mention_or_reply(
        Some(&leading_broadcaster),
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        false,
        BROADCASTER
    ));

    assert!(!should_ignore_mention_or_reply(
        Some(&leading_broadcaster),
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        true,
        BROADCASTER
    ));
    assert!(!should_ignore_mention_or_reply(
        Some(&reply_broadcaster),
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        true,
        BROADCASTER
    ));
    assert!(should_ignore_mention_or_reply(
        Some(&reply_viewer),
        IGNORE_MENTIONS_REPLIES_AND_LEADING,
        true,
        BROADCASTER
    ));

    assert!(should_ignore_mention_or_reply(
        Some(&mid_viewer),
        IGNORE_MENTIONS_ALL,
        false,
        BROADCASTER
    ));
    assert!(should_ignore_mention_or_reply(
        Some(&mid_broadcaster),
        IGNORE_MENTIONS_ALL,
        false,
        BROADCASTER
    ));

    assert!(!should_ignore_mention_or_reply(
        Some(&mid_broadcaster),
        IGNORE_MENTIONS_ALL,
        true,
        BROADCASTER
    ));
    assert!(should_ignore_mention_or_reply(
        Some(&mid_viewer),
        IGNORE_MENTIONS_ALL,
        true,
        BROADCASTER
    ));

    assert!(!should_ignore_mention_or_reply(
        Some(&paid_mention),
        IGNORE_MENTIONS_ALL,
        false,
        BROADCASTER
    ));
}
