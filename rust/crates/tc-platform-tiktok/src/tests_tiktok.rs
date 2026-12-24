use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use async_trait::async_trait;
use flate2::write::GzEncoder;
use flate2::Compression;
use parking_lot::Mutex;
use prost::Message as ProstMessage;
use std::io::Write;
use tc_chat::{Event, EventKind};
use tokio::sync::mpsc;

use crate::client::{
    decode_push_frame, extract_sigi_live_room_user_info, parse_webcast_response, DecodedPushFrame,
    LiveClient,
};
use crate::connector::{
    extract_roles, is_offline_error, map_chat_event, map_like_event, map_user_event,
    normalize_username, summarize_poll_error, ConnectionStatus, Connector, EventStream,
    LiveTracker, StreamCloseFn,
};
use crate::error::TikTokError;
use crate::events::{
    BadgeAttributes, BarrageEvent, ChatEvent, ControlEvent, DisconnectEvent, Emote, EmoteChatEvent,
    GiftEvent, GiftInfo, GiftInfoIcon, GiftInfoItem, LikeEvent, ProfilePicture, SubNotifyEvent,
    TikTokEvent, User, UserBadge, UserEvent, UserEventType, UserIdentity,
};
use crate::gifts::{
    GiftCatalog, GiftCatalogEntry, GiftDebouncer, GiftInput, DEFAULT_HEART_ME_GIFT_ID,
};
use crate::proto::{
    BadgeStruct, CombineBadge, Common, GiftStruct, Image, NumberConfig, ProfileCardPanel,
    ProfileContent, ProtoUser, ProtoUserIdentity, StringBadge, Text, TextBadge, WebcastChatMessage,
    WebcastControlMessage, WebcastEmoteChatMessage, WebcastGiftMessage, WebcastLikeMessage,
    WebcastPushFrame, WebcastResponse, WebcastResponseMessage, WebcastRoomUserSeqMessage,
    WebcastSocialMessage, WebcastSubNotifyMessage,
};

struct FnTracker<FTrack, FCheck> {
    track: FTrack,
    check: FCheck,
}

#[async_trait]
impl<FTrack, FCheck> LiveTracker for FnTracker<FTrack, FCheck>
where
    FTrack: Fn(&str) -> Result<(EventStream, StreamCloseFn), TikTokError> + Send + Sync,
    FCheck: Fn(&str) -> Result<bool, TikTokError> + Send + Sync,
{
    async fn track_user(
        &self,
        username: &str,
    ) -> Result<(EventStream, StreamCloseFn), TikTokError> {
        (self.track)(username)
    }

    async fn check_live_user(&self, username: &str) -> Result<bool, TikTokError> {
        (self.check)(username)
    }
}

#[test]
fn normalize_username_cases() {
    let cases = [
        ("@creator123", "creator123"),
        ("  @creator_name  ", "creator_name"),
        ("https://www.tiktok.com/@creator123/live", "creator123"),
        (
            "https://tiktok.com/@creator123?is_from_webapp=1",
            "creator123",
        ),
        ("creator123", "creator123"),
        ("", ""),
        ("   ", ""),
    ];

    for (input, want) in cases {
        assert_eq!(
            normalize_username(input),
            want,
            "normalize_username({input:?})"
        );
    }
}

#[test]
fn gift_debouncer_streak_repeat_end() {
    let flushed: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let flushed_cb = Arc::clone(&flushed);

    let d = GiftDebouncer::new(
        Duration::from_millis(500),
        Arc::new(move |ev| {
            flushed_cb.lock().push(ev);
        }),
    );

    for i in 1..=3 {
        d.submit(GiftInput {
            user_id: "1001".to_string(),
            user_name: "viewer1".to_string(),
            display_name: "Viewer One".to_string(),
            gift_id: 101,
            gift_name: "Rose".to_string(),
            unit_diamonds: 1,
            repeat_count: i,
            repeat_end: i == 3,
            is_streakable: true,
            ..GiftInput::default()
        });
    }
    d.close();

    let got = flushed.lock();
    assert_eq!(got.len(), 1, "expected 1 flushed gift event on repeat_end");
    let ev = &got[0];
    assert_eq!(ev.kind, EventKind::Gift);
    assert_eq!(ev.text, "Rose");
    assert_eq!(ev.count, 3);
    assert_eq!(ev.amount, 3.0);
    assert_eq!(ev.currency, "Diamonds");
}

#[tokio::test]
async fn gift_debouncer_sliding_window_timeout() {
    let (tx, mut rx) = mpsc::channel(4);

    let d = GiftDebouncer::new(
        Duration::from_millis(60),
        Arc::new(move |ev| {
            let _ = tx.try_send(ev);
        }),
    );

    d.submit(GiftInput {
        user_id: "1002".to_string(),
        user_name: "viewer2".to_string(),
        display_name: "Viewer Two".to_string(),
        gift_id: 202,
        gift_name: "Finger Heart".to_string(),
        unit_diamonds: 5,
        repeat_count: 1,
        repeat_end: false,
        is_streakable: true,
        ..GiftInput::default()
    });
    tokio::time::sleep(Duration::from_millis(20)).await;
    d.submit(GiftInput {
        user_id: "1002".to_string(),
        user_name: "viewer2".to_string(),
        display_name: "Viewer Two".to_string(),
        gift_id: 202,
        gift_name: "Finger Heart".to_string(),
        unit_diamonds: 5,
        repeat_count: 4,
        repeat_end: false,
        is_streakable: true,
        ..GiftInput::default()
    });

    let ev = tokio::time::timeout(Duration::from_millis(500), rx.recv())
        .await
        .expect("timed out waiting for debounced gift flush")
        .expect("channel closed unexpectedly");
    assert_eq!(ev.count, 4);
    assert_eq!(ev.amount, 20.0);
    d.close();
}

#[test]
fn gift_debouncer_non_streakable_immediate() {
    let flushed: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let flushed_cb = Arc::clone(&flushed);

    let d = GiftDebouncer::new(
        Duration::from_secs(5),
        Arc::new(move |ev| {
            flushed_cb.lock().push(ev);
        }),
    );

    d.submit(GiftInput {
        user_id: "9001".to_string(),
        user_name: "whale".to_string(),
        display_name: "Big Whale".to_string(),
        gift_id: 999,
        gift_name: "Universe".to_string(),
        unit_diamonds: 34999,
        repeat_count: 1,
        repeat_end: false,
        is_streakable: false,
        ..GiftInput::default()
    });
    d.close();

    let got = flushed.lock();
    assert_eq!(got.len(), 1);
    assert_eq!(got[0].amount, 34999.0);
}

#[tokio::test]
async fn connector_chat_follow_and_gift_events() {
    let (ev_tx, ev_rx) = mpsc::channel(10);
    let rx_slot = Arc::new(Mutex::new(Some(ev_rx)));
    let closed_flag = Arc::new(AtomicBool::new(false));

    let got_events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let statuses: Arc<Mutex<Vec<ConnectionStatus>>> = Arc::new(Mutex::new(Vec::new()));

    let ev_cb_store = Arc::clone(&got_events);
    let st_cb_store = Arc::clone(&statuses);

    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            ev_cb_store.lock().push(ev);
        })),
        Some(Arc::new(move |s, _| {
            st_cb_store.lock().push(s);
        })),
    );
    conn.set_wait_interval(Duration::from_millis(20));
    conn.set_debounce_window(Duration::from_millis(30));

    let rx_slot_t = Arc::clone(&rx_slot);
    let closed_t = Arc::clone(&closed_flag);
    conn.set_live_tracker(Some(Arc::new(FnTracker {
        track: move |username: &str| {
            if username != "testcreator" {
                return Err(TikTokError::Other("unexpected username".to_string()));
            }
            let rx = rx_slot_t.lock().take().ok_or(TikTokError::StreamNotLive)?;
            let closed_c = Arc::clone(&closed_t);
            let close_fn: StreamCloseFn = Box::new(move || {
                closed_c.store(true, Ordering::SeqCst);
            });
            Ok((rx, close_fn))
        },
        check: |username: &str| Ok(username == "testcreator"),
    })));

    conn.start("@testcreator").expect("start connector");

    ev_tx
        .send(TikTokEvent::Chat(ChatEvent {
            comment: "@otherviewer Hello TikTok!".to_string(),
            user: Some(User {
                id: 101,
                username: "chatter1".to_string(),
                nickname: "Chatter One".to_string(),
                ..User::default()
            }),
            ..ChatEvent::default()
        }))
        .await
        .expect("send chat");

    ev_tx
        .send(TikTokEvent::User(UserEvent {
            event: UserEventType::Follow,
            user: Some(User {
                id: 102,
                username: "follower1".to_string(),
                nickname: "Follower One".to_string(),
                ..User::default()
            }),
            ..UserEvent::default()
        }))
        .await
        .expect("send follow");

    ev_tx
        .send(TikTokEvent::Gift(GiftEvent {
            id: 1,
            name: "Rose".to_string(),
            diamonds: 1,
            gift_type: 1,
            repeat_count: 2,
            repeat_end: true,
            user: Some(User {
                id: 103,
                username: "gifter1".to_string(),
                nickname: "Gifter One".to_string(),
                ..User::default()
            }),
            ..GiftEvent::default()
        }))
        .await
        .expect("send gift");

    let deadline = Instant::now() + Duration::from_millis(800);
    while Instant::now() < deadline {
        if got_events.lock().len() >= 3 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }

    conn.stop().await;

    let got = got_events.lock();
    assert_eq!(got.len(), 3, "expected 3 events, got {}", got.len());
    assert_eq!(got[0].kind, EventKind::Message);
    assert_eq!(got[0].text, "@otherviewer Hello TikTok!");
    assert_eq!(got[0].mentions, vec!["otherviewer".to_string()]);
    assert_eq!(got[1].kind, EventKind::Follow);
    assert_eq!(got[1].display_name, "Follower One");
    assert_eq!(got[2].kind, EventKind::Gift);
    assert_eq!(got[2].count, 2);
    assert!(!statuses.lock().is_empty(), "expected status transitions");
}

#[test]
fn extract_roles_fan_club_and_super_fan() {
    // 1. Fan Club member (Level 18 via CombineBadge str field)
    let fan_user = User {
        id: 2001,
        username: "fan18".to_string(),
        nickname: "Fan Eighteen".to_string(),
        badge: Some(BadgeAttributes {
            badges: vec![UserBadge {
                badge_type: "BADGEDISPLAYTYPE_COMBINE".to_string(),
                name: r#"displayType:BADGEDISPLAYTYPE_COMBINE combine:{icon:{urlList:"https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/fans_badge_icon_lv18.png"} text:{key:"pm_mt_fans_club_name" defaultPattern:"Team Member"} str:"18"}"#.to_string(),
            }],
        }),
        ..User::default()
    };
    let ev = map_chat_event(&ChatEvent {
        comment: "hello from fan club".to_string(),
        user: Some(fan_user),
        ..ChatEvent::default()
    })
    .expect("mapped chat event");
    assert_eq!(ev.fan_club_level, 18);
    assert_eq!(
        ev.roles,
        vec!["fan_club".to_string()],
        "should not falsely match subscriber on 'Team Member'"
    );

    // 2. Fan Club member via NumberConfig number field
    let fan_num_user = User {
        id: 2002,
        username: "fan32".to_string(),
        badge: Some(BadgeAttributes {
            badges: vec![UserBadge {
                badge_type: "BADGEDISPLAYTYPE_COMBINE".to_string(),
                name: "combine:{icon:{uri:\"webcast-va/fansclub_badge\"} profileCardPanel:{profileContent:{numberConfig:{number: 32}}}}".to_string(),
            }],
        }),
        ..User::default()
    };
    let (roles, lvl) = extract_roles(Some(&fan_num_user), None);
    assert_eq!(lvl, 32);
    assert_eq!(roles, vec!["fan_club".to_string()]);

    // 3. Super Fan (paid LIVE subscriber via UserIdentity.is_subscriber + Level 12 Fan Club badge)
    let super_fan_user = User {
        id: 2003,
        username: "superfan1".to_string(),
        badge: Some(BadgeAttributes {
            badges: vec![
                UserBadge {
                    badge_type: "BADGEDISPLAYTYPE_COMBINE".to_string(),
                    name: r#"combine:{icon:{uri:"ttlive_superfan_badge"}}"#.to_string(),
                },
                UserBadge {
                    badge_type: "BADGEDISPLAYTYPE_COMBINE".to_string(),
                    name: r#"combine:{icon:{uri:"fans_badge_lv12"} str: "12"}"#.to_string(),
                },
            ],
        }),
        ..User::default()
    };
    let (sf_roles, sf_lvl) = extract_roles(
        Some(&super_fan_user),
        Some(&UserIdentity {
            is_subscriber: true,
            ..UserIdentity::default()
        }),
    );
    assert_eq!(sf_lvl, 12);
    assert_eq!(
        sf_roles,
        vec!["subscriber".to_string(), "fan_club".to_string()]
    );
}

#[test]
fn gift_catalog_and_heart_me_inline_image() {
    let cat = GiftCatalog::new();

    let hm_meta = cat
        .lookup(DEFAULT_HEART_ME_GIFT_ID, "Heart Me")
        .expect("default Heart Me icon URL in catalog");
    assert!(!hm_meta.image_url.is_empty());

    let got: Arc<Mutex<Option<Event>>> = Arc::new(Mutex::new(None));
    let got_cb = Arc::clone(&got);
    let d = GiftDebouncer::new(
        Duration::from_millis(50),
        Arc::new(move |ev| {
            *got_cb.lock() = Some(ev);
        }),
    );

    d.submit(GiftInput {
        user_id: "501".to_string(),
        user_name: "wifestreamviewer".to_string(),
        display_name: "Wife Stream Viewer".to_string(),
        gift_id: 7934,
        gift_name: "Heart Me".to_string(),
        image_url: hm_meta.image_url.clone(),
        unit_diamonds: 1,
        repeat_count: 1,
        repeat_end: true,
        is_streakable: false,
        ..GiftInput::default()
    });
    d.close();

    let ev = got
        .lock()
        .clone()
        .expect("Heart Me gift event should flush immediately");
    assert_eq!(ev.item_name, "Heart Me");
    assert_eq!(ev.unit_amount, 1.0);
    assert_eq!(ev.amount, 1.0);
    assert_eq!(ev.count, 1);
    assert_eq!(ev.emote_spans.len(), 1);
    assert_eq!(ev.emote_spans[0].url, hm_meta.image_url);
}

#[test]
fn handle_typed_events_barrage_emote_and_sub_notify() {
    let got: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let got_cb = Arc::clone(&got);
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            got_cb.lock().push(ev);
        })),
        None,
    );

    // 1. BarrageEvent (FANSLEVELUPGRADE -> Heart Me gift with inline image)
    conn.handle_raw_event(TikTokEvent::Barrage(BarrageEvent {
        message_id: 1001,
        barrage_type: "FANSLEVELUPGRADE".to_string(),
        content: "sent a Heart Me".to_string(),
        current_grade: 5,
        icon_urls: vec![
            "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/heart_me_custom.png"
                .to_string(),
        ],
        user: Some(User {
            id: 777,
            username: "heartfan".to_string(),
            nickname: "Heart Fan".to_string(),
            ..User::default()
        }),
        ..BarrageEvent::default()
    }));

    // 2. BarrageEvent (SUBSCRIBE)
    conn.handle_raw_event(TikTokEvent::Barrage(BarrageEvent {
        message_id: 1002,
        barrage_type: "SUBSCRIBE".to_string(),
        user: Some(User {
            id: 778,
            username: "newsub".to_string(),
            nickname: "New Sub".to_string(),
            ..User::default()
        }),
        ..BarrageEvent::default()
    }));

    // 3. BarrageEvent (SUBSCRIBEGIFT)
    conn.handle_raw_event(TikTokEvent::Barrage(BarrageEvent {
        message_id: 1003,
        barrage_type: "SUBSCRIBEGIFT".to_string(),
        gift_sub_count: 5,
        user: Some(User {
            id: 779,
            username: "subgifter".to_string(),
            nickname: "Sub Gifter".to_string(),
            ..User::default()
        }),
        ..BarrageEvent::default()
    }));

    // 4. EmoteChatEvent (subscriber custom emote)
    conn.handle_raw_event(TikTokEvent::EmoteChat(EmoteChatEvent {
        message_id: 1004,
        user: Some(User {
            id: 888,
            username: "subuser".to_string(),
            nickname: "Sub User".to_string(),
            ..User::default()
        }),
        user_identity: Some(UserIdentity {
            is_subscriber: true,
            ..UserIdentity::default()
        }),
        emotes: vec![Emote {
            id: "em_heart_1".to_string(),
            image_urls: vec!["https://p16-webcast.tiktokcdn.com/img/emote1.png".to_string()],
            ..Emote::default()
        }],
        ..EmoteChatEvent::default()
    }));

    // 5. SubNotifyEvent (resubscription 6 months)
    conn.handle_raw_event(TikTokEvent::SubNotify(SubNotifyEvent {
        message_id: 1005,
        user: Some(User {
            id: 999,
            username: "loyalsub".to_string(),
            nickname: "Loyal Sub".to_string(),
            ..User::default()
        }),
        sub_month: 6,
        ..SubNotifyEvent::default()
    }));

    let events = got.lock();
    assert_eq!(events.len(), 5, "expected 5 typed events");

    assert_eq!(events[0].kind, EventKind::Gift);
    assert_eq!(events[0].item_name, "Heart Me");
    assert_eq!(events[0].emote_spans.len(), 1);
    assert_eq!(
        events[0].emote_spans[0].url,
        "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/heart_me_custom.png"
    );
    assert_eq!(events[0].fan_club_level, 5);

    assert_eq!(events[1].kind, EventKind::Sub);
    assert_eq!(events[1].months, 1);
    assert_eq!(events[1].user_name, "newsub");

    assert_eq!(events[2].kind, EventKind::GiftSub);
    assert_eq!(events[2].count, 5);
    assert_eq!(events[2].user_name, "subgifter");

    assert_eq!(events[3].kind, EventKind::Message);
    assert_eq!(events[3].emote_spans.len(), 1);
    assert_eq!(
        events[3].emote_spans[0].url,
        "https://p16-webcast.tiktokcdn.com/img/emote1.png"
    );

    assert_eq!(events[4].kind, EventKind::Resub);
    assert_eq!(events[4].months, 6);
}

#[test]
fn map_user_event_share() {
    let ev = map_user_event(&UserEvent {
        event: UserEventType::Share,
        user: Some(User {
            id: 404,
            username: "sharer1".to_string(),
            nickname: "Sharer One".to_string(),
            ..User::default()
        }),
        ..UserEvent::default()
    })
    .expect("non-nil share event");
    assert_eq!(ev.kind, EventKind::Share);
    assert_eq!(ev.user_name, "sharer1");
    assert_eq!(ev.display_name, "Sharer One");
}

#[test]
fn is_offline_error_and_summarize_poll_error() {
    let offline_errs = [
        TikTokError::StreamNotLive,
        TikTokError::UserOffline,
        TikTokError::LiveHasEnded,
        TikTokError::UserNotFound,
    ];
    for err in &offline_errs {
        assert!(is_offline_error(err), "expected offline for {err:?}");
    }

    let real_errs = [
        (TikTokError::RateLimitExceeded, "Rate limit exceeded"),
        (TikTokError::IpBlockedOrBanned, "Blocked or CAPTCHA"),
        (
            TikTokError::HttpUserNotFound("ghost".to_string()),
            "TikTok user not found",
        ),
        (
            TikTokError::Other("dial tcp timeout".to_string()),
            "Connection error",
        ),
    ];
    for (err, want_sub) in &real_errs {
        assert!(!is_offline_error(err), "expected non-offline for {err:?}");
        let got = summarize_poll_error(err);
        assert!(
            got.contains(want_sub),
            "summarize_poll_error({err:?}) = {got:?}, want substring {want_sub:?}"
        );
    }
}

#[test]
fn handle_raw_event_disconnect_event() {
    let conn = Connector::new(None, None);
    assert!(conn.handle_raw_event(TikTokEvent::Disconnect(DisconnectEvent::now())));
    // ControlEvent action == 3 ends stream too
    assert!(conn.handle_raw_event(TikTokEvent::Control(ControlEvent {
        action: 3,
        description: "STREAM_ENDED".to_string(),
        ..ControlEvent::default()
    })));
    assert!(!conn.handle_raw_event(TikTokEvent::Control(ControlEvent {
        action: 1,
        description: "STREAM_PAUSED".to_string(),
        ..ControlEvent::default()
    })));
}

#[tokio::test]
async fn connector_idle_watchdog_forces_reconnect() {
    let connect_attempts = Arc::new(AtomicI32::new(0));
    let close_calls = Arc::new(AtomicI32::new(0));
    let holders: Arc<Mutex<Vec<mpsc::Sender<TikTokEvent>>>> = Arc::new(Mutex::new(Vec::new()));

    let conn = Connector::new(None, None);
    conn.set_wait_interval(Duration::from_millis(15));
    conn.set_stream_idle_timeout(Duration::from_millis(40));
    conn.set_heartbeat_interval(Duration::from_millis(25));

    let attempts_t = Arc::clone(&connect_attempts);
    let close_t = Arc::clone(&close_calls);
    let holders_t = Arc::clone(&holders);

    conn.set_live_tracker(Some(Arc::new(FnTracker {
        track: move |_: &str| {
            attempts_t.fetch_add(1, Ordering::SeqCst);
            let (tx, rx) = mpsc::channel(4);
            holders_t.lock().push(tx); // keep sender alive so stream stays stalled
            let close_c = Arc::clone(&close_t);
            let once = Arc::new(AtomicBool::new(false));
            let close_fn: StreamCloseFn = Box::new(move || {
                if !once.swap(true, Ordering::SeqCst) {
                    close_c.fetch_add(1, Ordering::SeqCst);
                }
            });
            Ok((rx, close_fn))
        },
        check: |_: &str| Ok(true),
    })));

    conn.start("@stalledstream").expect("start");

    let deadline = Instant::now() + Duration::from_millis(700);
    while Instant::now() < deadline {
        if connect_attempts.load(Ordering::SeqCst) >= 2 && close_calls.load(Ordering::SeqCst) >= 1 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }

    conn.stop().await;

    assert!(
        connect_attempts.load(Ordering::SeqCst) >= 2,
        "expected watchdog to force >= 2 attempts, got {}",
        connect_attempts.load(Ordering::SeqCst)
    );
    assert!(
        close_calls.load(Ordering::SeqCst) >= 1,
        "expected close_fn to be called on stalled stream"
    );
}

#[tokio::test]
async fn connector_surfaces_poll_error_and_recovers() {
    let details: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));
    let details_cb = Arc::clone(&details);
    let holders: Arc<Mutex<Vec<mpsc::Sender<TikTokEvent>>>> = Arc::new(Mutex::new(Vec::new()));

    let conn = Connector::new(
        None,
        Some(Arc::new(move |_, detail| {
            details_cb.lock().push(detail);
        })),
    );
    conn.set_wait_interval(Duration::from_millis(15));

    let calls = Arc::new(AtomicI32::new(0));
    let calls_t = Arc::clone(&calls);
    let holders_t = Arc::clone(&holders);

    conn.set_live_tracker(Some(Arc::new(FnTracker {
        track: move |_: &str| {
            let n = calls_t.fetch_add(1, Ordering::SeqCst) + 1;
            if n == 1 {
                return Err(TikTokError::RateLimitExceeded);
            }
            let (tx, rx) = mpsc::channel(1);
            holders_t.lock().push(tx);
            let close_fn: StreamCloseFn = Box::new(|| {});
            Ok((rx, close_fn))
        },
        check: |_: &str| Ok(true),
    })));

    conn.start("@recoveruser").expect("start");

    let deadline = Instant::now() + Duration::from_millis(600);
    while Instant::now() < deadline {
        if conn.status() == ConnectionStatus::Connected {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }

    assert_eq!(conn.status(), ConnectionStatus::Connected);
    conn.stop().await;

    let got_details = details.lock();
    assert!(
        got_details
            .iter()
            .any(|d| d.contains("Rate limit exceeded")),
        "expected status detail to surface rate limit error, got {got_details:?}"
    );
}

#[tokio::test]
async fn connector_check_live_user() {
    let conn = Connector::new(None, None);
    conn.set_live_tracker(Some(Arc::new(FnTracker {
        track: |_: &str| Err(TikTokError::StreamNotLive),
        check: |username: &str| Ok(username == "livestreamer"),
    })));

    assert!(conn
        .check_live_user("https://www.tiktok.com/@livestreamer/live")
        .await
        .expect("check live"));
    assert!(!conn
        .check_live_user("@offlinestreamer")
        .await
        .expect("check offline"));
}

#[test]
fn gift_catalog_list_and_like_event_emission() {
    let cat = GiftCatalog::new();
    cat.register(GiftCatalogEntry {
        id: 500,
        name: "Galaxy".to_string(),
        diamonds: 1000,
        image_url: String::new(),
    });
    cat.register(GiftCatalogEntry {
        id: 600,
        name: "Alpha Gift".to_string(),
        diamonds: 10,
        image_url: String::new(),
    });

    // Also verify populate_from_gift_info
    cat.populate_from_gift_info(&GiftInfo {
        gifts: vec![GiftInfoItem {
            id: 700,
            name: "Crown".to_string(),
            diamond_count: 99,
            icon: GiftInfoIcon {
                url_list: vec!["https://cdn.example/crown.webp".to_string()],
            },
            image: GiftInfoIcon::default(),
        }],
    });
    assert_eq!(
        cat.lookup(700, "crown").unwrap().image_url,
        "https://cdn.example/crown.webp"
    );

    let list = cat.list();
    assert!(list.len() >= 5);
    assert_eq!(list[0].name, "Alpha Gift");

    let got: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let got_cb = Arc::clone(&got);
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            got_cb.lock().push(ev);
        })),
        None,
    );
    conn.set_username_for_test("creator");

    let like_user = User {
        id: 42,
        username: "liker".to_string(),
        nickname: "Liker".to_string(),
        ..User::default()
    };
    conn.handle_raw_event(TikTokEvent::Like(LikeEvent {
        message_id: 777,
        likes: 15,
        total_likes: 1200,
        user: Some(like_user.clone()),
        ..LikeEvent::default()
    }));
    conn.handle_raw_event(TikTokEvent::Like(LikeEvent {
        message_id: 778,
        likes: 0,
        user: Some(like_user),
        ..LikeEvent::default()
    }));

    let events = got.lock();
    assert_eq!(events.len(), 1);
    let ev = &events[0];
    assert_eq!(ev.kind, EventKind::Like);
    assert_eq!(ev.platform, "tiktok");
    assert_eq!(ev.count, 15);
    assert_eq!(ev.amount, 15.0);
    assert_eq!(ev.unit_amount, 1200.0);
    assert_eq!(ev.currency, "likes");
    assert!(!ev.is_paid_or_event());
}

#[test]
fn map_chat_event_preserves_separate_user_fields() {
    let ev = map_chat_event(&ChatEvent {
        message_id: 42,
        comment: "hello chat".to_string(),
        user: Some(User {
            id: 7_001_234_567_890,
            username: "real.viewer_99".to_string(),
            nickname: "Sarah ✨".to_string(),
            ..User::default()
        }),
        ..ChatEvent::default()
    })
    .expect("mapped chat event");
    assert_eq!(ev.user_id, "7001234567890");
    assert_eq!(ev.user_name, "real.viewer_99");
    assert_eq!(ev.display_name, "Sarah ✨");
}

#[test]
fn map_chat_event_invisible_nickname_falls_back_to_username() {
    let ev = map_chat_event(&ChatEvent {
        message_id: 99,
        comment: "Oh".to_string(),
        user: Some(User {
            id: 700_999,
            username: "neukenleven".to_string(),
            nickname: "\u{FE0F}".to_string(),
            ..User::default()
        }),
        ..ChatEvent::default()
    })
    .expect("mapped chat event");
    assert_eq!(ev.user_name, "neukenleven");
    assert_eq!(ev.display_name, "neukenleven");
}

#[test]
fn tiktok_avatar_extraction_and_room_likes_callback() {
    let ev = map_chat_event(&ChatEvent {
        message_id: 101,
        comment: "nice!".to_string(),
        user: Some(User {
            id: 555,
            username: "avatar_user".to_string(),
            nickname: "Avatar User".to_string(),
            profile_picture: Some(ProfilePicture {
                urls: vec![
                    String::new(),
                    "https://p16-sign.tiktokcdn-us.com/avatar.webp".to_string(),
                ],
            }),
            ..User::default()
        }),
        ..ChatEvent::default()
    })
    .expect("chat event");
    assert_eq!(
        ev.avatar_url,
        "https://p16-sign.tiktokcdn-us.com/avatar.webp"
    );

    let like_ev = map_like_event(&LikeEvent {
        message_id: 102,
        likes: 5,
        total_likes: 500,
        user: Some(User {
            id: 556,
            username: "like_user".to_string(),
            nickname: "Like User".to_string(),
            profile_picture: Some(ProfilePicture {
                urls: vec!["https://p16-sign.tiktokcdn-us.com/liker.webp".to_string()],
            }),
            ..User::default()
        }),
        ..LikeEvent::default()
    })
    .expect("like event");
    assert_eq!(
        like_ev.avatar_url,
        "https://p16-sign.tiktokcdn-us.com/liker.webp"
    );

    let got = Arc::new(Mutex::new((String::new(), 0)));
    let got_cb = Arc::clone(&got);
    let conn = Connector::new(None, None);
    conn.set_on_room_likes(Some(Arc::new(move |ch, total| {
        *got_cb.lock() = (ch, total);
    })));
    conn.emit_room_likes("creator", 4200);
    assert_eq!(*got.lock(), ("creator".to_string(), 4200));
}

#[tokio::test]
async fn connector_outbound_chat_sender() {
    let conn = Connector::new(None, None);
    assert!(!conn.can_send_chat());
    assert!(conn.send_chat_message("hello").await.is_err());

    let sent = Arc::new(Mutex::new(String::new()));
    let sent_cb = Arc::clone(&sent);
    conn.set_outbound_chat_sender(Some(Arc::new(move |text| {
        let sent_inner = Arc::clone(&sent_cb);
        Box::pin(async move {
            *sent_inner.lock() = text;
            Ok(())
        })
    })));

    assert!(conn.can_send_chat());
    assert!(conn.send_chat_message("   ").await.is_err());
    conn.send_chat_message("  Hello TikTok!  ")
        .await
        .expect("send chat message");
    assert_eq!(*sent.lock(), "Hello TikTok!");
}

// --- Additional pure-Rust WebCast protobuf + gzip framing tests ---

#[test]
fn webcast_push_frame_gzip_and_protobuf_decode() {
    let chat = WebcastChatMessage {
        common: Some(Common {
            method: "WebcastChatMessage".to_string(),
            msg_id: 5001,
            create_time: 1_700_000_000_000,
            ..Common::default()
        }),
        user: Some(ProtoUser {
            id: 42,
            nickname: "Alice".to_string(),
            display_id: "alice_tt".to_string(),
            badge_list: vec![BadgeStruct {
                display_type: 4,
                combine: Some(CombineBadge {
                    text: Some(TextBadge {
                        default_pattern: "Team Member".to_string(),
                    }),
                    str_value: "15".to_string(),
                    profile_card_panel: Some(ProfileCardPanel {
                        profile_content: Some(ProfileContent {
                            number_config: Some(NumberConfig { number: 15 }),
                        }),
                    }),
                    icon: Some(Image {
                        url_list: vec!["https://cdn.example/fans_badge_lv15.png".to_string()],
                    }),
                }),
                str_badge: Some(StringBadge {
                    str_value: String::new(),
                }),
                ..BadgeStruct::default()
            }],
            avatar_large: Some(Image {
                url_list: vec!["https://cdn.example/alice.webp".to_string()],
            }),
            ..ProtoUser::default()
        }),
        content: "hello from protobuf".to_string(),
        user_identity: Some(ProtoUserIdentity {
            is_subscriber_of_anchor: true,
            ..ProtoUserIdentity::default()
        }),
    };

    let gift = WebcastGiftMessage {
        common: Some(Common {
            msg_id: 5002,
            create_time: 1_700_000_001_000,
            ..Common::default()
        }),
        gift_id: 5655,
        repeat_count: 3,
        repeat_end: 1,
        group_id: 99,
        user: Some(ProtoUser {
            id: 7,
            display_id: "gifter".to_string(),
            nickname: "Gifter".to_string(),
            ..ProtoUser::default()
        }),
        gift: Some(GiftStruct {
            id: 5655,
            name: "Rose".to_string(),
            diamond_count: 1,
            gift_type: 1,
            ..GiftStruct::default()
        }),
        ..WebcastGiftMessage::default()
    };

    let follow = WebcastSocialMessage {
        common: Some(Common {
            msg_id: 5003,
            display_text: Some(Text {
                key: "pm_main_follow_message_viewer_2".to_string(),
                ..Text::default()
            }),
            ..Common::default()
        }),
        user: Some(ProtoUser {
            id: 8,
            display_id: "newfollower".to_string(),
            nickname: "New Follower".to_string(),
            ..ProtoUser::default()
        }),
        ..WebcastSocialMessage::default()
    };

    let like = WebcastLikeMessage {
        common: Some(Common {
            msg_id: 5004,
            ..Common::default()
        }),
        count: 10,
        total: 200,
        user: Some(ProtoUser {
            id: 9,
            display_id: "liker".to_string(),
            nickname: "Liker".to_string(),
            ..ProtoUser::default()
        }),
    };

    let viewers = WebcastRoomUserSeqMessage {
        common: Some(Common {
            msg_id: 5005,
            ..Common::default()
        }),
        total: 123,
    };

    let control = WebcastControlMessage {
        common: Some(Common {
            msg_id: 5006,
            ..Common::default()
        }),
        action: 3,
        tips: "ended".to_string(),
    };

    let emote = WebcastEmoteChatMessage {
        common: Some(Common {
            msg_id: 5007,
            ..Common::default()
        }),
        user: Some(ProtoUser {
            id: 10,
            display_id: "emoter".to_string(),
            ..ProtoUser::default()
        }),
        emote_list: vec![crate::proto::ProtoEmote {
            emote_id: "e1".to_string(),
            uuid: "u1".to_string(),
            image: Some(Image {
                url_list: vec!["https://cdn.example/e1.png".to_string()],
            }),
        }],
        user_identity: None,
    };

    let sub_notify = WebcastSubNotifyMessage {
        common: Some(Common {
            msg_id: 5008,
            ..Common::default()
        }),
        user: Some(ProtoUser {
            id: 11,
            display_id: "resubber".to_string(),
            ..ProtoUser::default()
        }),
        sub_month: 4,
        ..WebcastSubNotifyMessage::default()
    };

    let resp = WebcastResponse {
        messages: vec![
            WebcastResponseMessage {
                method: "WebcastChatMessage".to_string(),
                payload: chat.encode_to_vec(),
                msg_id: 5001,
                is_history: false,
                ..WebcastResponseMessage::default()
            },
            WebcastResponseMessage {
                method: "WebcastGiftMessage".to_string(),
                payload: gift.encode_to_vec(),
                msg_id: 5002,
                ..WebcastResponseMessage::default()
            },
            WebcastResponseMessage {
                method: "WebcastSocialMessage".to_string(),
                payload: follow.encode_to_vec(),
                msg_id: 5003,
                ..WebcastResponseMessage::default()
            },
            WebcastResponseMessage {
                method: "WebcastLikeMessage".to_string(),
                payload: like.encode_to_vec(),
                msg_id: 5004,
                ..WebcastResponseMessage::default()
            },
            WebcastResponseMessage {
                method: "WebcastRoomUserSeqMessage".to_string(),
                payload: viewers.encode_to_vec(),
                msg_id: 5005,
                ..WebcastResponseMessage::default()
            },
            WebcastResponseMessage {
                method: "WebcastControlMessage".to_string(),
                payload: control.encode_to_vec(),
                msg_id: 5006,
                ..WebcastResponseMessage::default()
            },
            WebcastResponseMessage {
                method: "WebcastEmoteChatMessage".to_string(),
                payload: emote.encode_to_vec(),
                msg_id: 5007,
                ..WebcastResponseMessage::default()
            },
            WebcastResponseMessage {
                method: "WebcastSubNotifyMessage".to_string(),
                payload: sub_notify.encode_to_vec(),
                msg_id: 5008,
                ..WebcastResponseMessage::default()
            },
        ],
        cursor: "c_1".to_string(),
        needs_ack: true,
        internal_ext: b"ext1".to_vec(),
        ..WebcastResponse::default()
    };

    // Gzip-compress payload inside WebcastPushFrame
    let mut encoder = GzEncoder::new(Vec::new(), Compression::default());
    encoder.write_all(&resp.encode_to_vec()).unwrap();
    let gz = encoder.finish().unwrap();

    let frame = WebcastPushFrame {
        log_id: 987,
        payload_encoding: "gzip".to_string(),
        payload_type: "msg".to_string(),
        payload: gz,
        ..WebcastPushFrame::default()
    };

    let DecodedPushFrame::Message {
        log_id, response, ..
    } = decode_push_frame(&frame.encode_to_vec()).expect("decode push frame")
    else {
        panic!("expected Message push frame");
    };
    assert_eq!(log_id, 987);
    assert!(response.needs_ack);
    assert_eq!(response.cursor, "c_1");

    let events = parse_webcast_response(&response);
    assert_eq!(events.len(), 8);

    match &events[0] {
        TikTokEvent::Chat(c) => {
            assert_eq!(c.comment, "hello from protobuf");
            let u = c.user.as_ref().unwrap();
            assert_eq!(u.username, "alice_tt");
            let (roles, lvl) = extract_roles(Some(u), c.user_identity.as_ref());
            assert_eq!(lvl, 15);
            assert!(roles.contains(&"subscriber".to_string()));
            assert!(roles.contains(&"fan_club".to_string()));
        }
        other => panic!("expected Chat, got {other:?}"),
    }
    match &events[1] {
        TikTokEvent::Gift(g) => {
            assert_eq!(g.name, "Rose");
            assert_eq!(g.repeat_count, 3);
            assert!(g.repeat_end);
            assert!(g.is_combo_gift);
        }
        other => panic!("expected Gift, got {other:?}"),
    }
    assert!(matches!(
        &events[2],
        TikTokEvent::User(u) if u.event == UserEventType::Follow
    ));
    assert!(matches!(&events[3], TikTokEvent::Like(l) if l.likes == 10 && l.total_likes == 200));
    assert!(matches!(&events[4], TikTokEvent::Viewers(v) if v.viewers == 123));
    assert!(matches!(&events[5], TikTokEvent::Control(c) if c.action == 3));
    assert!(matches!(&events[6], TikTokEvent::EmoteChat(e) if e.emotes.len() == 1));
    assert!(matches!(&events[7], TikTokEvent::SubNotify(s) if s.sub_month == 4));
}

#[test]
fn sigi_state_extraction_and_client_loopback_check() {
    let html = r#"<html><head><script id="SIGI_STATE" type="application/json">{"liveRoom":{"liveRoomUserInfo":{"user":{"id":"1","uniqueId":"demo","roomId":"99999","status":2},"liveRoom":{"status":2,"title":"Live!"}}}}</script></head></html>"#;
    let info = extract_sigi_live_room_user_info(html).expect("extract SIGI_STATE");
    assert_eq!(info.live_room_user.as_ref().unwrap().room_id, "99999");
    assert_eq!(info.live_room.as_ref().unwrap().status, 2);

    // Ensure LiveClient initializes cleanly with a loopback base URL
    let _client = LiveClient::with_urls("http://127.0.0.1:0/", "http://127.0.0.1:0/webcast/");
}

#[tokio::test]
async fn live_client_loopback_http_and_websocket_roundtrip() {
    use axum::extract::ws::{Message as AxumWsMsg, WebSocketUpgrade};
    use axum::routing::get;
    use axum::Router;
    use futures_util::{SinkExt, StreamExt};

    let (ack_tx, mut ack_rx) = mpsc::channel::<Vec<u8>>(4);
    let ack_tx = Arc::new(ack_tx);

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind loopback");
    let addr = listener.local_addr().expect("local_addr");
    let base_url = format!("http://{addr}/");
    let api_url = format!("http://{addr}/webcast/");
    let ws_url = format!("ws://{addr}/ws");

    let app = Router::new()
        .route(
            "/@demouser/live/",
            get(|| async {
                r#"<html><script id="SIGI_STATE" type="application/json">{"liveRoom":{"liveRoomUserInfo":{"user":{"id":"1","uniqueId":"demouser","roomId":"555","status":2},"liveRoom":{"status":2,"title":"Loopback Live"}}}}</script></html>"#
            }),
        )
        .route(
            "/webcast/room/check_alive/",
            get(|| async {
                axum::Json(serde_json::json!({
                    "data": [{ "alive": true, "room_id_str": "555" }]
                }))
            }),
        )
        .route(
            "/webcast/room/info/",
            get(|| async {
                axum::Json(serde_json::json!({
                    "data": { "id": 555, "id_str": "555", "status": 2.0, "user_count": 42, "like_count": 100.0, "title": "Loopback Live" }
                }))
            }),
        )
        .route(
            "/webcast/gift/list/",
            get(|| async {
                axum::Json(serde_json::json!({
                    "data": { "gifts": [{ "id": 5655, "name": "Rose", "diamond_count": 1, "icon": { "url_list": ["https://cdn.example/rose.webp"] } }] }
                }))
            }),
        )
        .route(
            "/webcast/fetch/",
            get({
                let ws_url = ws_url.clone();
                move || {
                    let ws_url = ws_url.clone();
                    async move {
                        let resp = WebcastResponse {
                            push_server: ws_url,
                            route_params_map: [("wrss".to_string(), "1".to_string())]
                                .into_iter()
                                .collect(),
                            ..WebcastResponse::default()
                        };
                        resp.encode_to_vec()
                    }
                }
            }),
        )
        .route(
            "/ws",
            get({
                let ack_tx = Arc::clone(&ack_tx);
                move |ws: WebSocketUpgrade| {
                    let ack_tx = Arc::clone(&ack_tx);
                    async move {
                        ws.on_upgrade(move |socket| async move {
                            let (mut tx, mut rx) = socket.split();
                            let chat = WebcastChatMessage {
                                common: Some(Common {
                                    msg_id: 9001,
                                    ..Common::default()
                                }),
                                user: Some(ProtoUser {
                                    id: 12,
                                    display_id: "loopback_chatter".to_string(),
                                    nickname: "Loopback Chatter".to_string(),
                                    ..ProtoUser::default()
                                }),
                                content: "hi from loopback ws".to_string(),
                                user_identity: None,
                            };
                            let resp = WebcastResponse {
                                messages: vec![WebcastResponseMessage {
                                    method: "WebcastChatMessage".to_string(),
                                    payload: chat.encode_to_vec(),
                                    msg_id: 9001,
                                    ..WebcastResponseMessage::default()
                                }],
                                needs_ack: true,
                                internal_ext: b"ack_token".to_vec(),
                                ..WebcastResponse::default()
                            };
                            let mut enc = GzEncoder::new(Vec::new(), Compression::default());
                            enc.write_all(&resp.encode_to_vec()).unwrap();
                            let frame = WebcastPushFrame {
                                log_id: 444,
                                payload_encoding: "gzip".to_string(),
                                payload_type: "msg".to_string(),
                                payload: enc.finish().unwrap(),
                                ..WebcastPushFrame::default()
                            };
                            let _ = tx.send(AxumWsMsg::Binary(frame.encode_to_vec().into())).await;
                            if let Some(Ok(AxumWsMsg::Binary(bin))) = rx.next().await {
                                let _ = ack_tx.send(bin.to_vec()).await;
                            }
                        })
                    }
                }
            }),
        );

    let server_task = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let client =
        LiveClient::with_urls(&base_url, &api_url).with_signer_url(format!("http://{addr}"));
    assert!(client
        .check_live_user("demouser")
        .await
        .expect("check_live_user"));
    let gift_info = client.get_gift_info("555").await.expect("get_gift_info");
    assert_eq!(gift_info.gifts.len(), 1);
    assert_eq!(gift_info.gifts[0].name, "Rose");

    let (mut events_rx, close_fn) = client.track_user("demouser").await.expect("track_user");
    let ev = tokio::time::timeout(Duration::from_secs(2), events_rx.recv())
        .await
        .expect("timed out waiting for WS event")
        .expect("WS channel closed");
    match ev {
        TikTokEvent::Chat(c) => {
            assert_eq!(c.comment, "hi from loopback ws");
            assert_eq!(c.user.unwrap().username, "loopback_chatter");
        }
        other => panic!("expected Chat, got {other:?}"),
    }

    let ack_bytes = tokio::time::timeout(Duration::from_secs(2), ack_rx.recv())
        .await
        .expect("timed out waiting for ack")
        .expect("ack channel closed");
    let ack_frame = WebcastPushFrame::decode(ack_bytes.as_slice()).expect("decode ack");
    assert_eq!(ack_frame.payload_type, "ack");
    assert_eq!(ack_frame.log_id, 444);
    assert_eq!(ack_frame.payload, b"ack_token");

    close_fn();
    server_task.abort();
}
