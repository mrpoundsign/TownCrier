use std::collections::HashMap;
use std::sync::Arc;

use chrono::{Duration, Utc};
use parking_lot::Mutex;
use tc_chat::{Event, EventKind, ModerationAction, ModerationEvent};

use crate::connector::{clean_channel_name, extract_roles, map_emotes, Connector, UserInfo};
use crate::irc::{
    ClearChatMessage, ClearMessage, IrcEmote, IrcEmotePosition, IrcReply, IrcUser, PrivateMessage,
    UserNoticeMessage,
};

#[test]
fn clean_channel_name_cases() {
    for (input, expected) in [
        ("#mrpoundsign", "mrpoundsign"),
        ("mrpoundsign", "mrpoundsign"),
        ("  #MRPOUNDSIGN  ", "mrpoundsign"),
        ("", ""),
        ("   ", ""),
    ] {
        assert_eq!(clean_channel_name(input), expected, "input={input:?}");
    }
}

#[test]
fn extract_roles_cases() {
    let badges = HashMap::from([
        ("broadcaster".to_string(), 1),
        ("moderator".to_string(), 1),
        ("vip".to_string(), 1),
        ("subscriber".to_string(), 12),
        ("partner".to_string(), 1),
    ]);

    let roles = extract_roles(&badges);
    assert_eq!(roles.len(), 4, "got {roles:?}");
    for expected in ["broadcaster", "mod", "vip", "subscriber"] {
        assert!(roles.contains(&expected.to_string()), "missing {expected}");
    }
}

#[test]
fn map_emotes_cases() {
    let emotes = vec![
        IrcEmote {
            name: "Kappa".into(),
            id: "25".into(),
            positions: vec![IrcEmotePosition { start: 0, end: 4 }],
        },
        IrcEmote {
            name: "PogChamp".into(),
            id: "88".into(),
            positions: vec![IrcEmotePosition { start: 6, end: 13 }],
        },
    ];
    let spans = map_emotes(&emotes);
    assert_eq!(spans.len(), 2);
    assert_eq!(spans[0].name, "Kappa");
    assert_eq!(spans[0].start, 0);
    assert_eq!(spans[0].end, 5);
    assert_eq!(spans[1].name, "PogChamp");
    assert_eq!(spans[1].start, 6);
    assert_eq!(spans[1].end, 14);
}

#[test]
fn connector_private_message_handling() {
    let dispatched: Arc<Mutex<Option<Event>>> = Arc::new(Mutex::new(None));
    let cap = dispatched.clone();
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            *cap.lock() = Some(ev);
        })),
        None,
        None,
    );

    let now = Utc::now();
    conn.handle_private_message(PrivateMessage {
        id: "msg-123".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "1001".into(),
            name: "viewer1".into(),
            display_name: "ViewerOne".into(),
            badges: HashMap::from([("vip".into(), 1)]),
            ..Default::default()
        },
        message: "Hello streamer! Kappa".into(),
        time: now,
        bits: 100,
        emotes: vec![IrcEmote {
            name: "Kappa".into(),
            id: "25".into(),
            positions: vec![IrcEmotePosition { start: 16, end: 20 }],
        }],
        ..Default::default()
    });

    let ev = dispatched.lock().clone().expect("event");
    assert_eq!(ev.id, "msg-123");
    assert_eq!(ev.platform, "twitch");
    assert_eq!(ev.kind, EventKind::Cheer);
    assert_eq!(ev.amount, 100.0);
    assert_eq!(ev.display_name, "ViewerOne");
    assert_eq!(ev.roles, vec!["vip"]);
    assert_eq!(ev.emote_spans.len(), 1);
    assert_eq!(ev.emote_spans[0].name, "Kappa");

    conn.handle_private_message(PrivateMessage {
        id: "msg-reply-1".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "1002".into(),
            name: "viewer2".into(),
            display_name: "ViewerTwo".into(),
            ..Default::default()
        },
        message: "@ViewerOne totally agree with @mrpoundsign!".into(),
        time: now,
        reply: Some(IrcReply {
            parent_msg_id: "msg-123".into(),
            parent_user_id: "1001".into(),
            parent_user_login: "viewer1".into(),
            parent_display_name: "ViewerOne".into(),
            parent_msg_body: "Hello streamer! Kappa".into(),
        }),
        ..Default::default()
    });

    let ev = dispatched.lock().clone().expect("reply event");
    assert!(ev.is_reply);
    assert_eq!(ev.reply_to_user, "viewer1");
    assert_eq!(ev.mentions, vec!["ViewerOne", "mrpoundsign"]);
}

#[test]
fn connector_moderation_handling() {
    let mod_events: Arc<Mutex<Vec<ModerationEvent>>> = Arc::new(Mutex::new(Vec::new()));
    let cap = mod_events.clone();
    let conn = Connector::new(
        None,
        Some(Arc::new(move |m| {
            cap.lock().push(m);
        })),
        None,
    );

    conn.handle_clear_message(ClearMessage {
        channel: String::new(),
        target_msg_id: "bad-msg-456".into(),
    });
    conn.handle_clear_chat(ClearChatMessage {
        channel: String::new(),
        target_username: "troll_user".into(),
        target_user_id: String::new(),
    });
    conn.handle_clear_chat(ClearChatMessage {
        channel: String::new(),
        target_username: String::new(),
        target_user_id: String::new(),
    });

    let list = mod_events.lock();
    assert_eq!(list.len(), 3);
    assert_eq!(list[0].action, ModerationAction::DeleteMessage);
    assert_eq!(list[0].target_message_id, "bad-msg-456");
    assert_eq!(list[1].action, ModerationAction::BanUser);
    assert_eq!(list[1].target_user_id, "troll_user");
    assert_eq!(list[2].action, ModerationAction::ClearChat);
}

#[test]
fn connector_user_notice_handling() {
    let dispatched: Arc<Mutex<Option<Event>>> = Arc::new(Mutex::new(None));
    let cap = dispatched.clone();
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            *cap.lock() = Some(ev);
        })),
        None,
        None,
    );

    conn.handle_user_notice(UserNoticeMessage {
        id: "sub-1".into(),
        msg_id: "resub".into(),
        message: "Loving the stream!".into(),
        time: Utc::now(),
        user: IrcUser {
            name: "subscriber1".into(),
            display_name: "SubOne".into(),
            ..Default::default()
        },
        msg_params: HashMap::from([("msg-param-cumulative-months".into(), "5".into())]),
        ..Default::default()
    });

    let ev = dispatched.lock().clone().expect("event");
    assert_eq!(ev.kind, EventKind::Resub);
    assert_eq!(ev.months, 5);
    assert_eq!(ev.text, "Loving the stream!");
}

#[test]
fn connector_watch_streak_and_extended_user_notices() {
    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let cap = events.clone();
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            cap.lock().push(ev);
        })),
        None,
        None,
    );

    conn.handle_user_notice(UserNoticeMessage {
        id: "streak-1".into(),
        msg_id: "viewermilestone".into(),
        message: "5 streams in a row!".into(),
        time: Utc::now(),
        user: IrcUser {
            id: "u-streak".into(),
            name: "streakviewer".into(),
            display_name: "StreakViewer".into(),
            ..Default::default()
        },
        msg_params: HashMap::from([
            ("msg-param-category".into(), "watch-streak".into()),
            ("msg-param-value".into(), "5".into()),
            ("msg-param-copoReward".into(), "450".into()),
        ]),
        ..Default::default()
    });

    conn.handle_user_notice(UserNoticeMessage {
        id: "upgrade-1".into(),
        msg_id: "primepaidupgrade".into(),
        time: Utc::now(),
        user: IrcUser {
            id: "u-up".into(),
            name: "upgrader".into(),
            display_name: "Upgrader".into(),
            ..Default::default()
        },
        msg_params: HashMap::from([("msg-param-sub-plan".into(), "1000".into())]),
        ..Default::default()
    });

    conn.handle_user_notice(UserNoticeMessage {
        id: "bits-tier-1".into(),
        msg_id: "bitsbadgetier".into(),
        message: "1k badge hype!".into(),
        time: Utc::now(),
        user: IrcUser {
            id: "u-bits".into(),
            name: "bitfan".into(),
            display_name: "BitFan".into(),
            ..Default::default()
        },
        msg_params: HashMap::from([("msg-param-threshold".into(), "1000".into())]),
        ..Default::default()
    });

    conn.handle_user_notice(UserNoticeMessage {
        id: "ann-1".into(),
        msg_id: "announcement".into(),
        message: "Welcome to the tournament!".into(),
        time: Utc::now(),
        user: IrcUser {
            id: "u-mod".into(),
            name: "moduser".into(),
            display_name: "ModUser".into(),
            ..Default::default()
        },
        ..Default::default()
    });

    conn.handle_user_notice(UserNoticeMessage {
        id: "charity-1".into(),
        msg_id: "charitydonation".into(),
        message: "For the kids!".into(),
        time: Utc::now(),
        user: IrcUser {
            id: "u-donor".into(),
            name: "generous".into(),
            display_name: "Generous".into(),
            ..Default::default()
        },
        msg_params: HashMap::from([
            ("msg-param-donation-amount".into(), "2500".into()),
            ("msg-param-donation-currency".into(), "USD".into()),
            ("msg-param-exponent".into(), "2".into()),
            ("msg-param-charity-name".into(), "St. Jude".into()),
        ]),
        ..Default::default()
    });

    conn.handle_private_message(PrivateMessage {
        id: "hl-1".into(),
        message: "Look at my highlighted message!".into(),
        time: Utc::now(),
        user: IrcUser {
            id: "u-hl".into(),
            name: "highlighter".into(),
            display_name: "Highlighter".into(),
            ..Default::default()
        },
        tags: HashMap::from([("msg-id".into(), "highlighted-message".into())]),
        ..Default::default()
    });

    // Duplicate ID ignored
    conn.handle_user_notice(UserNoticeMessage {
        id: "streak-1".into(),
        msg_id: "viewermilestone".into(),
        message: "5 streams in a row!".into(),
        time: Utc::now(),
        user: IrcUser {
            id: "u-streak".into(),
            name: "streakviewer".into(),
            display_name: "StreakViewer".into(),
            ..Default::default()
        },
        msg_params: HashMap::from([
            ("msg-param-category".into(), "watch-streak".into()),
            ("msg-param-value".into(), "5".into()),
        ]),
        ..Default::default()
    });

    let list = events.lock();
    assert_eq!(list.len(), 6);
    assert_eq!(list[0].kind, EventKind::WatchStreak);
    assert_eq!(list[0].count, 5);
    assert_eq!(list[0].amount, 450.0);
    assert_eq!(list[0].text, "5 streams in a row!");

    assert_eq!(list[1].kind, EventKind::SubUpgrade);
    assert_eq!(list[1].sub_tier, "Tier 1");

    assert_eq!(list[2].kind, EventKind::BitsBadgeTier);
    assert_eq!(list[2].amount, 1000.0);
    assert_eq!(list[2].text, "1k badge hype!");

    assert_eq!(list[3].kind, EventKind::Announcement);
    assert_eq!(list[3].text, "Welcome to the tournament!");

    assert_eq!(list[4].kind, EventKind::CharityDonation);
    assert_eq!(list[4].amount, 25.0);
    assert_eq!(list[4].currency, "USD");
    assert_eq!(list[4].reward_title, "St. Jude");

    assert_eq!(list[5].kind, EventKind::Redemption);
    assert_eq!(list[5].reward_title, "Highlight My Message");
}

#[test]
fn connector_bot_badge_signal() {
    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let cap = events.clone();
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            cap.lock().push(ev);
        })),
        None,
        None,
    );

    conn.handle_private_message(PrivateMessage {
        id: "msg-bot-badge".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "bot-1".into(),
            name: "verifiedbot".into(),
            display_name: "VerifiedBot".into(),
            badges: HashMap::from([("bot-badge".into(), 1), ("moderator".into(), 1)]),
            ..Default::default()
        },
        message: "Welcome!".into(),
        time: Utc::now(),
        ..Default::default()
    });
    conn.handle_private_message(PrivateMessage {
        id: "msg-human-mod".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "human-1".into(),
            name: "humanmod".into(),
            display_name: "HumanMod".into(),
            badges: HashMap::from([("moderator".into(), 1)]),
            ..Default::default()
        },
        message: "Hello!".into(),
        time: Utc::now(),
        ..Default::default()
    });

    let list = events.lock();
    assert_eq!(list.len(), 2);
    assert!(list[0].is_bot_signal);
    assert!(!list[1].is_bot_signal);
}

#[test]
fn connector_irc_user_color_and_cached_avatar() {
    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let cap = events.clone();
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            cap.lock().push(ev);
        })),
        None,
        None,
    );

    conn.store_user_lookup_cache(
        "coloruser",
        UserInfo {
            id: "42".into(),
            login: "coloruser".into(),
            display_name: "ColorUser".into(),
            profile_image_url: "https://static-cdn.jtvnw.net/jtv_user_pictures/coloruser-70x70.png"
                .into(),
            ..Default::default()
        },
        true,
        Utc::now() + Duration::minutes(1),
    );

    conn.handle_private_message(PrivateMessage {
        id: "msg-color-1".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "42".into(),
            name: "coloruser".into(),
            display_name: "ColorUser".into(),
            color: "#1E90FF".into(),
            ..Default::default()
        },
        message: "Colorful hello".into(),
        time: Utc::now(),
        ..Default::default()
    });
    conn.handle_private_message(PrivateMessage {
        id: "msg-color-2".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "43".into(),
            name: "tagcoloruser".into(),
            display_name: "TagColorUser".into(),
            ..Default::default()
        },
        tags: HashMap::from([("color".into(), "#FF69B4".into())]),
        message: "Tag color hello".into(),
        time: Utc::now(),
        ..Default::default()
    });

    let list = events.lock();
    assert_eq!(list.len(), 2);
    assert_eq!(list[0].user_color, "#1e90ff");
    assert_eq!(
        list[0].avatar_url,
        "https://static-cdn.jtvnw.net/jtv_user_pictures/coloruser-70x70.png"
    );
    assert_eq!(list[1].user_color, "#ff69b4");
}

#[test]
fn connector_irc_action_messages() {
    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let cap = events.clone();
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            cap.lock().push(ev);
        })),
        None,
        None,
    );

    conn.handle_private_message(PrivateMessage {
        id: "msg-action-irc-flag".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "1".into(),
            name: "octothorpebot".into(),
            display_name: "OctothorpeBot".into(),
            ..Default::default()
        },
        action: true,
        message: r#"says "Hello everyone!""#.into(),
        time: Utc::now(),
        ..Default::default()
    });

    conn.handle_private_message(PrivateMessage {
        id: "msg-action-ctcp".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "2".into(),
            name: "viewer".into(),
            display_name: "Viewer".into(),
            ..Default::default()
        },
        message: "\x01ACTION waves Kappa\x01".into(),
        emotes: vec![IrcEmote {
            id: "25".into(),
            name: "Kappa".into(),
            positions: vec![IrcEmotePosition { start: 14, end: 18 }],
        }],
        time: Utc::now(),
        ..Default::default()
    });

    let list = events.lock();
    assert_eq!(list.len(), 2);
    assert!(list[0].is_action);
    assert_eq!(list[0].text, r#"says "Hello everyone!""#);
    assert!(list[1].is_action);
    assert_eq!(list[1].text, "waves Kappa");
    assert_eq!(list[1].emote_spans.len(), 1);
    assert_eq!(list[1].emote_spans[0].start, 6);
    assert_eq!(list[1].emote_spans[0].end, 11);
}
