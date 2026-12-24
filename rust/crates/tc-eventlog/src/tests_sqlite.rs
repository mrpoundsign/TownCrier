use std::collections::HashSet;
use std::sync::Arc;

use chrono::{Duration, TimeZone, Utc};
use parking_lot::Mutex;
use rusqlite::Connection;
use tc_chat::EmoteSpan;

use crate::sqlite::{
    validate_sql_identifier, MAX_DB_BACKUPS, SQLITE_BASE_TABLES_SCHEMA, SQLITE_FTS_SCHEMA,
    SQLITE_INDEXES_SCHEMA,
};
use crate::{
    entry_matches_filter, list_backups, Backend, ContentUpdate, Entry, EventLogError, EventOutcome,
    LiveUpdate, LiveUpdateKind, Manager, OutcomeFilterMode, OutcomeUpdate, QueryFilter,
    RetentionPolicy, SqliteBackend, CURRENT_SCHEMA_VERSION,
};

struct MockWebhookSink {
    appended: Mutex<Vec<Entry>>,
}

impl MockWebhookSink {
    fn new() -> Self {
        Self {
            appended: Mutex::new(Vec::new()),
        }
    }

    fn count(&self) -> usize {
        self.appended.lock().len()
    }
}

impl Backend for MockWebhookSink {
    fn name(&self) -> &str {
        "mock_webhook"
    }

    fn append(&self, entry: &Entry) -> crate::Result<()> {
        self.appended.lock().push(entry.clone());
        Ok(())
    }
}

#[test]
fn sqlite_backend_and_manager_lifecycle() {
    let dir = tempfile::tempdir().unwrap();
    let db_file = dir.path().join("events.db");

    let sql_backend = Arc::new(SqliteBackend::new(db_file.to_str().unwrap()).unwrap());
    let base_time = Utc.with_ymd_and_hms(2026, 10, 18, 12, 0, 0).unwrap();

    let webhook = Arc::new(MockWebhookSink::new());
    let mgr = Manager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: Some(base_time + Duration::hours(1)),
        },
        vec![sql_backend],
    );
    mgr.add_backend(webhook.clone());

    let live_events: Arc<Mutex<Vec<LiveUpdate>>> = Arc::new(Mutex::new(Vec::new()));
    let live_events_cb = live_events.clone();
    let _unsub = mgr.subscribe(move |ev| {
        live_events_cb.lock().push(ev);
    });

    // 1. Append an event that passed filters and is queued (with EmoteSpans)
    let e1 = Entry {
        id: "msg-1".into(),
        created_at: Some(base_time),
        platform: "twitch".into(),
        channel: "mrpoundsign".into(),
        kind: "message".into(),
        is_paid_or_event: false,
        user_id: "10001".into(),
        user_name: "alice_tw".into(),
        display_name: "Alice".into(),
        roles: vec!["vip".into(), "subscriber".into()],
        raw_text: "Hello stream! Kappa".into(),
        emotes: vec![EmoteSpan {
            start: 14,
            end: 19,
            id: "25".into(),
            name: "Kappa".into(),
            url: "https://static-cdn.jtvnw.net/emoticons/v2/25/static/dark/1.0".into(),
            ..Default::default()
        }],
        spoken_text: "Alice says Hello stream!".into(),
        voice_id: "supertonic:f1".into(),
        speed: 1.0,
        passed_filters: true,
        spoken: false,
        outcome: EventOutcome::Queued,
        ..Default::default()
    };
    mgr.append(&e1).unwrap();

    // 2. Append an event that passed filters, then gets dropped in queue for 30s staleness
    let e2 = Entry {
        id: "msg-2".into(),
        created_at: Some(base_time + Duration::seconds(5)),
        platform: "youtube".into(),
        channel: "@mrpoundsign".into(),
        kind: "message".into(),
        is_paid_or_event: false,
        user_id: "UC_BOB_99".into(),
        user_name: "bob_yt".into(),
        display_name: "Bob".into(),
        raw_text: "Burst chat message".into(),
        spoken_text: "Bob says Burst chat message".into(),
        voice_id: "kokoro:am_adam".into(),
        speed: 1.0,
        passed_filters: true,
        spoken: false,
        outcome: EventOutcome::Queued,
        ..Default::default()
    };
    mgr.append(&e2).unwrap();

    // 3. Append a bot message rejected by pre-queue filter
    let e3 = Entry {
        id: "msg-3".into(),
        created_at: Some(base_time + Duration::seconds(10)),
        platform: "twitch".into(),
        channel: "mrpoundsign".into(),
        kind: "message".into(),
        is_paid_or_event: false,
        user_id: "99999".into(),
        user_name: "nightbot".into(),
        display_name: "Nightbot".into(),
        raw_text: "Follow the channel!".into(),
        passed_filters: false,
        spoken: false,
        outcome: EventOutcome::DroppedBot,
        outcome_detail: "Known bot ignored".into(),
        ..Default::default()
    };
    mgr.append(&e3).unwrap();

    // Transition e1 -> Spoken (with 1.3x catchup speed)
    mgr.update_outcome(
        "msg-1",
        &OutcomeUpdate {
            spoken: true,
            outcome: EventOutcome::Spoken,
            speed: 1.3,
            ..Default::default()
        },
    )
    .unwrap();

    // Transition e2 -> DroppedStale
    mgr.update_outcome(
        "msg-2",
        &OutcomeUpdate {
            spoken: false,
            outcome: EventOutcome::DroppedStale,
            outcome_detail: "Exceeded 30s queue max age".into(),
            ..Default::default()
        },
    )
    .unwrap();

    // Verify webhook sink received all 3 appends and no-op'd on query/prune
    assert_eq!(webhook.count(), 3);
    assert!(webhook.query(&QueryFilter::default()).is_ok());
    assert!(webhook
        .prune(RetentionPolicy {
            chat_retention_days: 7,
            ..Default::default()
        })
        .is_ok());

    // Verify Live Tail pub/sub received 3 appends + 2 outcome updates = 5 events
    assert_eq!(live_events.lock().len(), 5);

    // Query Spoken Only
    let spoken_res = mgr
        .query(&QueryFilter {
            outcome_mode: OutcomeFilterMode::SpokenOnly,
            retention: RetentionPolicy {
                now: Some(base_time + Duration::hours(1)),
                ..Default::default()
            },
            ..Default::default()
        })
        .unwrap();
    assert_eq!(spoken_res.total_count, 1);
    assert_eq!(spoken_res.entries.len(), 1);
    assert_eq!(spoken_res.entries[0].id, "msg-1");
    assert!(spoken_res.entries[0].spoken);
    assert!(spoken_res.entries[0].passed_filters);
    assert!((spoken_res.entries[0].speed - 1.3).abs() < 1e-6);
    assert_eq!(spoken_res.entries[0].emotes.len(), 1);
    assert_eq!(spoken_res.entries[0].emotes[0].name, "Kappa");
    assert_eq!(spoken_res.entries[0].emotes[0].id, "25");

    // Query PassedFilters
    let passed_res = mgr
        .query(&QueryFilter {
            outcome_mode: OutcomeFilterMode::PassedFilters,
            retention: RetentionPolicy {
                now: Some(base_time + Duration::hours(1)),
                ..Default::default()
            },
            ..Default::default()
        })
        .unwrap();
    assert_eq!(passed_res.total_count, 2);

    // Query DroppedQueue
    let dropped_res = mgr
        .query(&QueryFilter {
            outcome_mode: OutcomeFilterMode::DroppedQueue,
            retention: RetentionPolicy {
                now: Some(base_time + Duration::hours(1)),
                ..Default::default()
            },
            ..Default::default()
        })
        .unwrap();
    assert_eq!(dropped_res.total_count, 1);
    assert_eq!(dropped_res.entries[0].id, "msg-2");

    // Query by Unique UserID ("UC_BOB_99")
    let user_res = mgr
        .query(&QueryFilter {
            user_query: "UC_BOB_99".into(),
            retention: RetentionPolicy {
                now: Some(base_time + Duration::hours(1)),
                ..Default::default()
            },
            ..Default::default()
        })
        .unwrap();
    assert_eq!(user_res.total_count, 1);
    assert_eq!(user_res.entries[0].user_name, "bob_yt");

    // DistinctChannels
    let channels = mgr.distinct_channels("").unwrap();
    assert_eq!(channels.len(), 2);

    // Query by Platform (case/whitespace insensitive) and equal Chat/Event RetentionDays
    for plat_input in ["twitch", "Twitch", " TWITCH "] {
        let plat_res = mgr
            .query(&QueryFilter {
                platform: plat_input.into(),
                retention: RetentionPolicy {
                    chat_retention_days: 90,
                    event_retention_days: 90,
                    now: Some(base_time + Duration::hours(1)),
                },
                ..Default::default()
            })
            .unwrap();
        assert_eq!(plat_res.total_count, 2, "platform {plat_input:?}");
    }

    let all_plat_res = mgr
        .query(&QueryFilter {
            platform: "All Platforms".into(),
            retention: RetentionPolicy {
                now: Some(base_time + Duration::hours(1)),
                ..Default::default()
            },
            ..Default::default()
        })
        .unwrap();
    assert_eq!(all_plat_res.total_count, 3);

    mgr.close().unwrap();
}

#[test]
fn dynamic_created_at_retention_increase_and_prune() {
    let sql_backend = SqliteBackend::new(":memory:").unwrap();
    let now = Utc.with_ymd_and_hms(2026, 10, 18, 12, 0, 0).unwrap();

    let entries = [
        Entry {
            id: "chat-5d".into(),
            created_at: Some(now - Duration::days(5)),
            platform: "twitch".into(),
            channel: "chan1".into(),
            kind: "message".into(),
            is_paid_or_event: false,
            user_id: "u1".into(),
            user_name: "user1".into(),
            display_name: "User1".into(),
            raw_text: "5 days ago chat".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "chat-15d".into(),
            created_at: Some(now - Duration::days(15)),
            platform: "twitch".into(),
            channel: "chan1".into(),
            kind: "message".into(),
            is_paid_or_event: false,
            user_id: "u2".into(),
            user_name: "user2".into(),
            display_name: "User2".into(),
            raw_text: "15 days ago chat".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "chat-40d".into(),
            created_at: Some(now - Duration::days(40)),
            platform: "twitch".into(),
            channel: "chan1".into(),
            kind: "message".into(),
            is_paid_or_event: false,
            user_id: "u3".into(),
            user_name: "user3".into(),
            display_name: "User3".into(),
            raw_text: "40 days ago chat".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "sub-40d".into(),
            created_at: Some(now - Duration::days(40)),
            platform: "twitch".into(),
            channel: "chan1".into(),
            kind: "sub".into(),
            is_paid_or_event: true,
            user_id: "u4".into(),
            user_name: "user4".into(),
            display_name: "User4".into(),
            raw_text: "40 days ago subscription".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
    ];

    for e in &entries {
        sql_backend.append(e).unwrap();
    }

    // 7d chat / 90d event hides chat-15d and chat-40d
    let res_7d = sql_backend
        .query(&QueryFilter {
            retention: RetentionPolicy {
                chat_retention_days: 7,
                event_retention_days: 90,
                now: Some(now),
            },
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_7d.total_count, 2);

    // Increasing chat_retention_days to 30 immediately reveals chat-15d
    let policy_30d = RetentionPolicy {
        chat_retention_days: 30,
        event_retention_days: 90,
        now: Some(now),
    };
    let res_30d = sql_backend
        .query(&QueryFilter {
            retention: policy_30d,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_30d.total_count, 3);

    // Prune deletes only chat-40d; sub-40d is kept
    let deleted = sql_backend.prune(policy_30d).unwrap();
    assert_eq!(deleted, 1);

    let res_all = sql_backend.query(&QueryFilter::default()).unwrap();
    assert_eq!(res_all.total_count, 3);
}

#[test]
fn sqlite_kind_filter() {
    let sql_backend = SqliteBackend::new(":memory:").unwrap();
    let now = Utc::now();
    let kinds = [
        "message",
        "follow",
        "sub",
        "resub",
        "gift_sub",
        "cheer",
        "gift",
        "super_chat",
        "super_sticker",
        "raid",
        "redemption",
        "moderation",
    ];
    for (i, k) in kinds.iter().enumerate() {
        sql_backend
            .append(&Entry {
                id: format!("id-{i}-{k}"),
                created_at: Some(now + Duration::seconds(i as i64)),
                platform: "twitch".into(),
                channel: "mrpoundsign".into(),
                kind: (*k).into(),
                is_paid_or_event: *k != "message" && *k != "moderation",
                user_id: "u1".into(),
                user_name: "viewer".into(),
                display_name: "Viewer".into(),
                raw_text: format!("event {k}"),
                outcome: EventOutcome::Spoken,
                ..Default::default()
            })
            .unwrap();
    }

    let cases = [
        ("all", 12),
        ("chat", 1),
        ("alerts", 10),
        ("follow", 1),
        ("sub", 3),
        ("cheer", 4),
        ("raid", 1),
        ("redemption", 1),
        ("moderation", 1),
    ];
    for (kind_filter, want_count) in cases {
        let res = sql_backend
            .query(&QueryFilter {
                kind_filter: kind_filter.into(),
                ..Default::default()
            })
            .unwrap();
        assert_eq!(res.total_count, want_count, "kind_filter={kind_filter:?}");
    }
}

#[test]
fn sqlite_stt_filtering_and_summary_parity() {
    let sql_backend = SqliteBackend::new(":memory:").unwrap();
    let now = Utc::now();
    let entries = vec![
        Entry {
            id: "msg-twitch".into(),
            created_at: Some(now + Duration::seconds(1)),
            platform: "twitch".into(),
            channel: "streamer".into(),
            kind: "message".into(),
            user_id: "u1".into(),
            user_name: "alice".into(),
            display_name: "Alice".into(),
            raw_text: "hello stream".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "msg-youtube".into(),
            created_at: Some(now + Duration::seconds(2)),
            platform: "youtube".into(),
            channel: "streamer".into(),
            kind: "message".into(),
            user_id: "u2".into(),
            user_name: "bob".into(),
            display_name: "Bob".into(),
            raw_text: "hey from yt".into(),
            passed_filters: false,
            spoken: false,
            outcome: EventOutcome::DroppedReadRules,
            ..Default::default()
        },
        Entry {
            id: "sub-twitch".into(),
            created_at: Some(now + Duration::seconds(3)),
            platform: "twitch".into(),
            channel: "streamer".into(),
            kind: "sub".into(),
            is_paid_or_event: true,
            user_id: "u3".into(),
            user_name: "carol".into(),
            display_name: "Carol".into(),
            raw_text: "subscribed".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "stt-1".into(),
            created_at: Some(now + Duration::seconds(4)),
            platform: "stt".into(),
            kind: "stt".into(),
            is_paid_or_event: false,
            raw_text: "testing voice subtitles".into(),
            source_lang: "en".into(),
            passed_filters: false,
            spoken: false,
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 120ms".into(),
            ..Default::default()
        },
    ];
    for e in &entries {
        sql_backend.append(e).unwrap();
    }

    let assert_parity = |name: &str, f: QueryFilter, want_ids: &[&str]| {
        let res = sql_backend.query(&f).unwrap();
        let got_sql: Vec<&str> = res.entries.iter().map(|e| e.id.as_str()).collect();
        let got_mem: Vec<&str> = entries
            .iter()
            .rev()
            .filter(|e| entry_matches_filter(e, &f))
            .map(|e| e.id.as_str())
            .collect();
        assert_eq!(got_sql, want_ids, "{name}: SQL mismatch");
        assert_eq!(got_mem, got_sql, "{name}: SQL vs Mem parity mismatch");
    };

    assert_parity(
        "default excludes stt",
        QueryFilter::default(),
        &["sub-twitch", "msg-youtube", "msg-twitch"],
    );
    assert_parity(
        "show_stt all types",
        QueryFilter {
            show_stt: true,
            ..Default::default()
        },
        &["stt-1", "sub-twitch", "msg-youtube", "msg-twitch"],
    );
    assert_parity(
        "show_stt chat only",
        QueryFilter {
            show_stt: true,
            kind_filter: "chat".into(),
            ..Default::default()
        },
        &["stt-1", "msg-youtube", "msg-twitch"],
    );
    assert_parity(
        "show_stt with twitch platform",
        QueryFilter {
            show_stt: true,
            platform: "twitch".into(),
            ..Default::default()
        },
        &["stt-1", "sub-twitch", "msg-twitch"],
    );
    assert_parity(
        "show_stt=false with twitch platform",
        QueryFilter {
            show_stt: false,
            platform: "twitch".into(),
            ..Default::default()
        },
        &["sub-twitch", "msg-twitch"],
    );
    assert_parity(
        "kind=stt ignores show_stt=false and platform",
        QueryFilter {
            show_stt: false,
            platform: "twitch".into(),
            kind_filter: "stt".into(),
            ..Default::default()
        },
        &["stt-1"],
    );
    assert_parity(
        "alerts excludes stt even with show_stt",
        QueryFilter {
            show_stt: true,
            kind_filter: "alerts".into(),
            ..Default::default()
        },
        &["sub-twitch"],
    );
    assert_parity(
        "filtered_out excludes stt even with show_stt",
        QueryFilter {
            show_stt: true,
            outcome_mode: OutcomeFilterMode::FilteredOut,
            ..Default::default()
        },
        &["msg-youtube"],
    );
    assert_parity(
        "spoken_only excludes stt even with show_stt",
        QueryFilter {
            show_stt: true,
            outcome_mode: OutcomeFilterMode::SpokenOnly,
            ..Default::default()
        },
        &["sub-twitch", "msg-twitch"],
    );
    assert_parity(
        "passed_filters excludes stt even with show_stt",
        QueryFilter {
            show_stt: true,
            outcome_mode: OutcomeFilterMode::PassedFilters,
            ..Default::default()
        },
        &["sub-twitch", "msg-twitch"],
    );
    assert_parity(
        "dropped_queue excludes stt even with show_stt",
        QueryFilter {
            show_stt: true,
            outcome_mode: OutcomeFilterMode::DroppedQueue,
            ..Default::default()
        },
        &[],
    );
    assert_parity(
        "moderation excludes stt even with show_stt",
        QueryFilter {
            show_stt: true,
            outcome_mode: OutcomeFilterMode::Moderation,
            ..Default::default()
        },
        &[],
    );
    assert_parity(
        "text search matches stt when show_stt=true",
        QueryFilter {
            show_stt: true,
            text_query: "subtitles".into(),
            ..Default::default()
        },
        &["stt-1"],
    );

    let sum = sql_backend
        .summarize(&QueryFilter {
            show_stt: true,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(sum.total_subs, 1);

    let sum_stt = sql_backend
        .summarize(&QueryFilter {
            kind_filter: "stt".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(sum_stt.total_subs, 0);
}

#[test]
fn pre_migration_backup_and_rotation() {
    let dir = tempfile::tempdir().unwrap();
    let db_file = dir.path().join("events.db");
    let db_str = db_file.to_str().unwrap();

    // 1. Manually create a v0 legacy database without stream_sessions or new columns
    {
        let raw_db = Connection::open(&db_file).unwrap();
        let legacy_ddl = "
CREATE TABLE event_logs (
    id              TEXT PRIMARY KEY,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    platform        TEXT NOT NULL,
    channel         TEXT NOT NULL,
    kind            TEXT NOT NULL,
    is_paid_event   INTEGER NOT NULL DEFAULT 0,
    user_id         TEXT NOT NULL,
    user_name       TEXT NOT NULL,
    display_name    TEXT NOT NULL,
    roles_json      TEXT NOT NULL DEFAULT '[]',
    raw_text        TEXT NOT NULL DEFAULT '',
    spoken_text     TEXT NOT NULL DEFAULT '',
    voice_id        TEXT NOT NULL DEFAULT '',
    speed           REAL NOT NULL DEFAULT 1.0,
    amount          REAL NOT NULL DEFAULT 0,
    currency        TEXT NOT NULL DEFAULT '',
    months          INTEGER NOT NULL DEFAULT 0,
    count           INTEGER NOT NULL DEFAULT 0,
    passed_filters  INTEGER NOT NULL DEFAULT 0,
    spoken          INTEGER NOT NULL DEFAULT 0,
    outcome         TEXT NOT NULL,
    outcome_detail  TEXT NOT NULL DEFAULT ''
);
";
        raw_db.execute_batch(legacy_ddl).unwrap();

        let t1 = Utc.with_ymd_and_hms(2026, 10, 15, 18, 0, 0).unwrap();
        let t2 = t1 + Duration::minutes(20);
        let t3 = t1 + Duration::hours(5);

        let insert = "
INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, is_paid_event, user_id, user_name, display_name, raw_text, amount, currency, count, passed_filters, spoken, outcome)
VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, 'u1', 'alice', 'Alice', ?8, ?9, ?10, ?11, 1, 1, 'spoken');";

        raw_db
            .execute(
                insert,
                rusqlite::params![
                    "leg-1",
                    t1.timestamp_millis(),
                    t1.timestamp_millis(),
                    "twitch",
                    "mrpoundsign",
                    "chat",
                    0,
                    "hello world",
                    0.0,
                    "",
                    0
                ],
            )
            .unwrap();
        raw_db
            .execute(
                insert,
                rusqlite::params![
                    "leg-2",
                    t2.timestamp_millis(),
                    t2.timestamp_millis(),
                    "tiktok",
                    "mrpoundsign",
                    "gift",
                    1,
                    "Heart Me",
                    10.0,
                    "Diamonds",
                    2
                ],
            )
            .unwrap();
        raw_db
            .execute(
                insert,
                rusqlite::params![
                    "leg-3",
                    t3.timestamp_millis(),
                    t3.timestamp_millis(),
                    "youtube",
                    "@mrpoundsign",
                    "super_chat",
                    1,
                    "Great stream!",
                    5.0,
                    "USD",
                    1
                ],
            )
            .unwrap();
    }

    // 2. Open with SqliteBackend::new -> should create 1 backup file and migrate
    let backend = SqliteBackend::new(db_str).unwrap();
    let backups = list_backups(db_str).unwrap();
    assert_eq!(backups.len(), 1, "backups: {backups:?}");

    // Verify backup is a valid standalone SQLite database with the original 3 rows
    {
        let bak_db = Connection::open(&backups[0]).unwrap();
        let bak_count: i64 = bak_db
            .query_row("SELECT COUNT(*) FROM event_logs;", [], |r| r.get(0))
            .unwrap();
        assert_eq!(bak_count, 3);
    }

    // Verify backfilled sessions: (leg-1, leg-2) in session 1, (leg-3) in session 2
    let sessions = backend.list_sessions(10).unwrap();
    assert_eq!(sessions.len(), 2);

    // Verify migrated columns on leg-2 (gift)
    let res = backend.query(&QueryFilter::default()).unwrap();
    assert_eq!(res.total_count, 3);
    let mut found_chat = false;
    let mut found_gift = false;
    for e in &res.entries {
        match e.id.as_str() {
            "leg-1" => {
                found_chat = true;
                assert_eq!(e.kind, "message");
                assert!(e.session_id > 0);
            }
            "leg-2" => {
                found_gift = true;
                assert_eq!(e.item_name, "Heart Me");
                assert_eq!(e.unit_amount, 5.0);
            }
            _ => {}
        }
    }
    assert!(found_chat && found_gift);
    backend.close().unwrap();

    // 3. Re-opening an already-migrated DB should NOT create an extra backup
    let backend2 = SqliteBackend::new(db_str).unwrap();
    backend2.close().unwrap();
    assert_eq!(list_backups(db_str).unwrap().len(), 1);

    // 4. Simulate 6 more upgrades -> rotation must keep only MAX_DB_BACKUPS (5)
    for _ in 0..6 {
        {
            let r_db = Connection::open(&db_file).unwrap();
            r_db.execute_batch("PRAGMA user_version = 0;").unwrap();
        }
        let b = SqliteBackend::new(db_str).unwrap();
        b.close().unwrap();
    }

    let rotated = list_backups(db_str).unwrap();
    assert_eq!(rotated.len(), MAX_DB_BACKUPS, "rotated: {rotated:?}");
    assert_ne!(
        rotated[0], backups[0],
        "expected oldest backup to be pruned"
    );
}

#[test]
fn v2_to_v3_migration_historical_unassigned_sessions() {
    let dir = tempfile::tempdir().unwrap();
    let db_file = dir.path().join("events_v2.db");
    let db_str = db_file.to_str().unwrap();

    {
        let raw_db = Connection::open(&db_file).unwrap();
        raw_db.execute_batch(SQLITE_BASE_TABLES_SCHEMA).unwrap();
        raw_db.execute_batch(SQLITE_INDEXES_SCHEMA).unwrap();
        raw_db.execute_batch(SQLITE_FTS_SCHEMA).unwrap();
        raw_db.execute_batch("PRAGMA user_version = 2;").unwrap();

        let t_sess1_start = Utc.with_ymd_and_hms(2026, 10, 18, 12, 0, 0).unwrap();
        let t_sess1_end = t_sess1_start + Duration::hours(2);
        raw_db
            .execute(
                "INSERT INTO stream_sessions (id, started_at, ended_at, platforms_json, channels_json) VALUES (1, ?1, ?2, '[\"twitch\"]', '[\"mrpoundsign\"]');",
                rusqlite::params![t_sess1_start.timestamp_millis(), t_sess1_end.timestamp_millis()],
            )
            .unwrap();

        let insert_event = "
INSERT INTO event_logs (
    id, session_id, created_at, updated_at, platform, channel, kind, is_paid_event,
    user_id, user_name, display_name, roles_json, raw_text, emotes_json, spoken_text,
    voice_id, speed, amount, unit_amount, currency, item_name, sub_tier, recipient,
    reward_id, reward_title, months, count, passed_filters, spoken, outcome, outcome_detail
) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, 'uid', 'user', 'User', '[]', 'msg', '[]', 'spoken', '', 1.0, 0, 0, '', '', '', '', '', '', 0, 0, 1, 1, 'spoken', '');";

        let s1_ev = (t_sess1_start + Duration::minutes(10)).timestamp_millis();
        raw_db
            .execute(
                insert_event,
                rusqlite::params![
                    "sess1-ev",
                    1,
                    s1_ev,
                    s1_ev,
                    "twitch",
                    "mrpoundsign",
                    "message",
                    0
                ],
            )
            .unwrap();

        let t0 = Utc.with_ymd_and_hms(2026, 10, 19, 10, 0, 0).unwrap();
        let rows = [
            ("u-1", t0, "twitch", "mrpoundsign", "message", 0),
            (
                "u-2",
                t0 + Duration::hours(1),
                "twitch",
                "mrpoundsign",
                "message",
                0,
            ),
            (
                "u-3",
                t0 + Duration::hours(3),
                "tiktok",
                "@mrpoundsign",
                "gift",
                1,
            ),
            (
                "u-4",
                t0 + Duration::hours(8),
                "kick",
                "mrpoundsign",
                "message",
                0,
            ),
            (
                "u-5",
                t0 + Duration::hours(9),
                "kick",
                "mrpoundsign",
                "sub",
                1,
            ),
        ];
        for (id, ts, plat, ch, kind, paid) in rows {
            let ms = ts.timestamp_millis();
            raw_db
                .execute(
                    insert_event,
                    rusqlite::params![id, 0, ms, ms, plat, ch, kind, paid],
                )
                .unwrap();
        }
    }

    let backend = SqliteBackend::new(db_str).unwrap();

    // Verify pre-migration backup was created for v2
    let backups = list_backups(db_str).unwrap();
    assert_eq!(backups.len(), 1);
    assert!(
        backups[0].contains("-v2.db"),
        "expected v2 backup, got {:?}",
        backups[0]
    );

    // Verify user_version is now CURRENT_SCHEMA_VERSION (4)
    assert_eq!(backend.user_version_for_test(), CURRENT_SCHEMA_VERSION);

    // Verify sessions: 3 total (1 existing + 2 backfilled)
    let sessions = backend.list_sessions(10).unwrap();
    assert_eq!(sessions.len(), 3);

    // Verify events are correctly assigned
    let res = backend.query(&QueryFilter::default()).unwrap();
    assert_eq!(res.total_count, 6);
    let sess_map: std::collections::HashMap<_, _> = res
        .entries
        .iter()
        .map(|e| (e.id.as_str(), e.session_id))
        .collect();

    assert_eq!(sess_map["sess1-ev"], 1);
    let sess_a = sess_map["u-1"];
    assert!(sess_a > 1);
    assert_eq!(sess_map["u-2"], sess_a);
    assert_eq!(sess_map["u-3"], sess_a);

    let sess_b = sess_map["u-4"];
    assert!(sess_b > sess_a);
    assert_eq!(sess_map["u-5"], sess_b);

    backend.close().unwrap();
}

#[test]
fn recover_open_sessions_on_startup() {
    let dir = tempfile::tempdir().unwrap();
    let db_file = dir.path().join("events.db");
    let db_str = db_file.to_str().unwrap();

    let t_start = Utc.with_ymd_and_hms(2026, 10, 19, 10, 0, 0).unwrap();
    let t_event1 = t_start + Duration::minutes(15);
    let t_event2 = t_start + Duration::minutes(42);

    {
        let backend = SqliteBackend::new(db_str).unwrap();
        let sess1 = backend
            .start_session(Some(t_start), "twitch", "mrpoundsign")
            .unwrap();
        assert!(sess1.ended_at.is_none());

        for (i, ts) in [t_event1, t_event2].iter().enumerate() {
            backend
                .append(&Entry {
                    id: format!("ev-{}", i + 1),
                    session_id: sess1.id,
                    created_at: Some(*ts),
                    platform: "twitch".into(),
                    channel: "mrpoundsign".into(),
                    kind: "message".into(),
                    user_id: "u1".into(),
                    user_name: "chatter".into(),
                    raw_text: "msg".into(),
                    outcome: EventOutcome::Spoken,
                    ..Default::default()
                })
                .unwrap();
        }
        backend.close().unwrap();
    }

    let reopened = SqliteBackend::new(db_str).unwrap();
    let sessions = reopened.list_sessions(10).unwrap();
    assert_eq!(sessions.len(), 1);
    assert_eq!(sessions[0].ended_at, Some(t_event2));
    reopened.close().unwrap();
}

#[test]
fn stream_session_lifecycle_and_summarize() {
    let backend = Arc::new(SqliteBackend::new(":memory:").unwrap());
    let mgr = Manager::new(RetentionPolicy::default(), vec![backend]);

    let t_start = Utc.with_ymd_and_hms(2026, 10, 19, 14, 0, 0).unwrap();
    let sess = mgr
        .start_session(Some(t_start), "Twitch", "mrpoundsign")
        .unwrap();
    mgr.add_session_platform(sess.id, "TikTok", "@mrpoundsign")
        .unwrap();
    // Duplicate call should be idempotent
    mgr.add_session_platform(sess.id, "twitch", "mrpoundsign")
        .unwrap();

    let events = vec![
        Entry {
            id: "s-sub".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(1)),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "sub".into(),
            is_paid_or_event: true,
            user_id: "u1".into(),
            user_name: "subber1".into(),
            sub_tier: "Tier 1".into(),
            months: 1,
            count: 1,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-resub".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(2)),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "resub".into(),
            is_paid_or_event: true,
            user_id: "u2".into(),
            user_name: "subber2".into(),
            sub_tier: "Prime".into(),
            months: 6,
            count: 1,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-giftsub".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(3)),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "gift_sub".into(),
            is_paid_or_event: true,
            user_id: "u3".into(),
            user_name: "gifter".into(),
            count: 5,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-cheer".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(4)),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "cheer".into(),
            is_paid_or_event: true,
            user_id: "u4".into(),
            user_name: "cheerer".into(),
            amount: 500.0,
            currency: "bits".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-ttgift".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(5)),
            platform: "tiktok".into(),
            channel: "@mrpoundsign".into(),
            kind: "gift".into(),
            is_paid_or_event: true,
            user_id: "u5".into(),
            user_name: "ttfan".into(),
            item_name: "Heart Me".into(),
            unit_amount: 1.0,
            amount: 10.0,
            count: 10,
            currency: "Diamonds".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-kickgift".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(6)),
            platform: "kick".into(),
            channel: "mrpoundsign".into(),
            kind: "gift".into(),
            is_paid_or_event: true,
            user_id: "u6".into(),
            user_name: "kickfan".into(),
            item_name: "Kicks".into(),
            unit_amount: 1.0,
            amount: 250.0,
            count: 250,
            currency: "Kicks".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-superchat".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(7)),
            platform: "youtube".into(),
            channel: "@mrpoundsign".into(),
            kind: "super_chat".into(),
            is_paid_or_event: true,
            user_id: "u7".into(),
            user_name: "ytfan".into(),
            amount: 20.0,
            currency: "USD".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-supersticker".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(8)),
            platform: "youtube".into(),
            channel: "@mrpoundsign".into(),
            kind: "super_sticker".into(),
            is_paid_or_event: true,
            user_id: "u8".into(),
            user_name: "ytfan2".into(),
            amount: 5.0,
            currency: "USD".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-raid".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(9)),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "raid".into(),
            is_paid_or_event: true,
            user_id: "u9".into(),
            user_name: "raider".into(),
            count: 42,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-follow".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(10)),
            platform: "tiktok".into(),
            channel: "@mrpoundsign".into(),
            kind: "follow".into(),
            is_paid_or_event: true,
            user_id: "u10".into(),
            user_name: "follower1".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "s-redemption".into(),
            session_id: sess.id,
            created_at: Some(t_start + Duration::minutes(11)),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "redemption".into(),
            is_paid_or_event: true,
            user_id: "u11".into(),
            user_name: "redeemer".into(),
            reward_title: "Hydrate".into(),
            amount: 100.0,
            currency: "points".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
    ];
    for ev in &events {
        mgr.append(ev).unwrap();
    }

    let t_end = t_start + Duration::hours(2);
    mgr.end_session(sess.id, Some(t_end)).unwrap();

    let sessions = mgr.list_sessions(10).unwrap();
    assert_eq!(sessions.len(), 1);
    assert_eq!(sessions[0].platforms, vec!["twitch", "tiktok"]);
    assert_eq!(sessions[0].ended_at, Some(t_end));

    let res = mgr
        .query(&QueryFilter {
            session_id: sess.id,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.total_count, events.len());

    let sum = res.summary;
    assert_eq!(sum.total_subs, 2);
    assert_eq!(sum.total_gift_subs, 5);
    assert_eq!(sum.total_bits, 500.0);
    assert_eq!(sum.total_diamonds, 10.0);
    assert_eq!(sum.total_kicks, 250.0);
    assert_eq!(sum.super_chat_by_curr.get("USD").copied(), Some(25.0));
    assert_eq!(sum.total_raids, 1);
    assert_eq!(sum.total_raid_viewers, 42);
    assert_eq!(sum.total_follows, 1);
    assert_eq!(sum.total_redemptions, 1);

    mgr.close().unwrap();
}

#[test]
fn fts5_trigram_search_and_skip_summary() {
    let backend = SqliteBackend::new(":memory:").unwrap();
    let base_time = Utc.with_ymd_and_hms(2026, 10, 19, 12, 0, 0).unwrap();

    let mut entries = vec![
        Entry {
            id: "fts-1".into(),
            created_at: Some(base_time),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "message".into(),
            user_id: "uid_987654".into(),
            user_name: "xX_DragonSlayer_Xx".into(),
            display_name: "DragonSlayer".into(),
            raw_text: r#"Check out this "epic" speedrun strategy!"#.into(),
            spoken_text: r#"DragonSlayer says Check out this "epic" speedrun strategy!"#.into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "fts-2".into(),
            created_at: Some(base_time + Duration::seconds(1)),
            platform: "youtube".into(),
            channel: "@mrpoundsign".into(),
            kind: "super_chat".into(),
            is_paid_or_event: true,
            user_id: "UC_SUPER_42".into(),
            user_name: "generous_viewer".into(),
            display_name: "GenerousViewer".into(),
            raw_text: "Keep up the awesome coding stream!".into(),
            item_name: "Celebration Sticker".into(),
            reward_title: "Highlight My Message".into(),
            recipient: "lucky_winner_99".into(),
            amount: 25.0,
            currency: "USD".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
        Entry {
            id: "fts-3".into(),
            created_at: Some(base_time + Duration::seconds(2)),
            platform: "kick".into(),
            channel: "mrpoundsign".into(),
            kind: "message".into(),
            user_id: "k_77".into(),
            user_name: "ab".into(),
            display_name: "AB".into(),
            raw_text: "yo".into(),
            passed_filters: true,
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        },
    ];

    for e in &entries {
        backend.append(e).unwrap();
    }

    // 1. Mid-word substring search on username (>= 3 chars -> FTS5 trigram path)
    let res_user = backend
        .query(&QueryFilter {
            user_query: "gonslay".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_user.total_count, 1);
    assert_eq!(res_user.entries[0].id, "fts-1");

    // 2. Quote-containing substring search on message text
    let res_quote = backend
        .query(&QueryFilter {
            text_query: r#""epic" speed"#.into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_quote.total_count, 1);
    assert_eq!(res_quote.entries[0].id, "fts-1");

    // 3. Substring search across item_name, reward_title, and recipient
    for q in ["Celebration", "Highlight My", "winner_99"] {
        let res_meta = backend
            .query(&QueryFilter {
                text_query: q.into(),
                ..Default::default()
            })
            .unwrap();
        assert_eq!(res_meta.total_count, 1, "q={q:?}");
        assert_eq!(res_meta.entries[0].id, "fts-2", "q={q:?}");
    }

    // 4. Combined UserQuery + TextQuery
    let res_combined = backend
        .query(&QueryFilter {
            user_query: "generous".into(),
            text_query: "coding stream".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_combined.total_count, 1);
    assert_eq!(res_combined.entries[0].id, "fts-2");

    // 5. Short 1-2 rune query fallback (< 3 chars)
    let res_short = backend
        .query(&QueryFilter {
            user_query: "ab".into(),
            text_query: "yo".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_short.total_count, 1);
    assert_eq!(res_short.entries[0].id, "fts-3");

    // 6. SkipSummary omits summary computation
    let res_skip = backend
        .query(&QueryFilter {
            skip_summary: true,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_skip.total_count, 3);
    assert!(res_skip.summary.super_chat_by_curr.is_empty());

    // 7. FTS sync on upsert
    entries[2].spoken_text = "AB says unique_updated_phrase_xyz".into();
    backend.append(&entries[2]).unwrap();
    let res_updated = backend
        .query(&QueryFilter {
            text_query: "updated_phrase_xyz".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_updated.total_count, 1);
    assert_eq!(res_updated.entries[0].id, "fts-3");
}

#[test]
fn new_sqlite_backend_requires_path() {
    assert!(SqliteBackend::new("").is_err());
    assert!(SqliteBackend::new("   ").is_err());
}

#[test]
fn resume_session_and_latest_session_last_active() {
    let dir = tempfile::tempdir().unwrap();
    let db_path = dir.path().join("resume_test.db");
    let backend = SqliteBackend::new(db_path.to_str().unwrap()).unwrap();

    // 1. Empty DB
    let (latest, last_active) = backend.latest_session_last_active().unwrap();
    assert!(latest.is_none());
    assert!(last_active.is_none());

    // 2. Start session with no messages
    let t_start = Utc.with_ymd_and_hms(2026, 10, 25, 12, 0, 0).unwrap();
    let sess = backend
        .start_session(Some(t_start), "twitch", "streamer")
        .unwrap();

    let (latest, last_active) = backend.latest_session_last_active().unwrap();
    assert_eq!(latest.unwrap().id, sess.id);
    assert_eq!(last_active, Some(t_start));

    // 3. Append entry in session
    let t_msg = t_start + Duration::minutes(12);
    backend
        .append(&Entry {
            id: "msg-1".into(),
            session_id: sess.id,
            created_at: Some(t_msg),
            platform: "twitch".into(),
            channel: "streamer".into(),
            kind: "message".into(),
            user_id: "u1".into(),
            user_name: "user1".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        })
        .unwrap();

    let (latest, last_active) = backend.latest_session_last_active().unwrap();
    assert_eq!(latest.unwrap().id, sess.id);
    assert_eq!(last_active, Some(t_msg));

    // 4. End session
    let t_end = t_start + Duration::minutes(30);
    backend.end_session(sess.id, Some(t_end)).unwrap();
    let s_list = backend.list_sessions(1).unwrap();
    assert!(s_list[0].ended_at.is_some());

    // 5. Resume session
    backend
        .resume_session(sess.id, "kick", "kickstreamer")
        .unwrap();
    let s_list = backend.list_sessions(1).unwrap();
    assert!(s_list[0].ended_at.is_none());
    assert!(s_list[0].platforms.contains(&"kick".to_string()));
    assert!(s_list[0].channels.contains(&"kickstreamer".to_string()));

    backend.close().unwrap();
}

#[test]
fn translated_text_storage_and_fts5_search() {
    let backend = SqliteBackend::new(":memory:").unwrap();
    let now_ms = Utc::now().timestamp_millis();
    let now = Utc.timestamp_millis_opt(now_ms).unwrap();

    let entry = Entry {
        id: "trans-1".into(),
        session_id: 1,
        created_at: Some(now),
        platform: "twitch".into(),
        channel: "streamer".into(),
        kind: "message".into(),
        user_id: "u-es".into(),
        user_name: "carlos_es".into(),
        display_name: "CarlosES".into(),
        raw_text: "Hola amigos, este directo está increíble!".into(),
        translated_text: "Hello friends, this stream is incredible!".into(),
        source_lang: "es".into(),
        spoken_text: "CarlosES said: Hello friends, this stream is incredible!".into(),
        passed_filters: true,
        spoken: true,
        outcome: EventOutcome::Spoken,
        ..Default::default()
    };
    backend.append(&entry).unwrap();

    let res = backend
        .query(&QueryFilter {
            text_query: "incredible".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries.len(), 1);
    assert_eq!(res.entries[0].translated_text, entry.translated_text);
    assert_eq!(res.entries[0].source_lang, "es");
    assert_eq!(res.entries[0].raw_text, entry.raw_text);

    let res_orig = backend
        .query(&QueryFilter {
            text_query: "increíble".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_orig.entries.len(), 1);
}

#[test]
fn db_schema_downgrade_regression_and_restore() {
    let dir = tempfile::tempdir().unwrap();
    let db_file = dir.path().join("events.db");
    let db_str = db_file.to_str().unwrap();

    // 1. Create a v2 schema database with an event
    {
        let raw_db = Connection::open(&db_file).unwrap();
        raw_db.execute_batch(SQLITE_BASE_TABLES_SCHEMA).unwrap();
        raw_db.execute_batch("PRAGMA user_version = 2;").unwrap();
        raw_db
            .execute_batch(
                "INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, user_id, user_name, display_name, raw_text, outcome)
                 VALUES ('orig-v2', 1700000000000, 1700000000000, 'twitch', 'streamer', 'message', 'u1', 'alice', 'Alice', 'hello from v2', 'spoken');",
            )
            .unwrap();
    }

    // 2. Open with SqliteBackend::new (migrates to CURRENT_SCHEMA_VERSION and creates v2 backup)
    {
        let b = SqliteBackend::new(db_str).unwrap();
        b.close().unwrap();
    }

    // 3. Simulate a newer version upgrading user_version to 99
    {
        let raw_db2 = Connection::open(&db_file).unwrap();
        raw_db2.execute_batch("PRAGMA user_version = 99;").unwrap();
        raw_db2
            .execute_batch(
                "INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, user_id, user_name, display_name, raw_text, outcome)
                 VALUES ('future-v99', 1700000005000, 1700000005000, 'twitch', 'streamer', 'message', 'u2', 'bob', 'Bob', 'from future v99', 'spoken');",
            )
            .unwrap();
    }

    // 4. Re-open and check regression
    let reopened = Arc::new(SqliteBackend::new(db_str).unwrap());
    let mgr = Manager::new(RetentionPolicy::default(), vec![reopened]);

    let reg = mgr.check_schema_regression();
    assert!(reg.regressed);
    assert_eq!(reg.saved_version, 99);
    assert_eq!(reg.supported_version, CURRENT_SCHEMA_VERSION);
    let candidate = reg.candidate.expect("expected compatible candidate backup");
    assert_eq!(candidate.schema_version, 2);

    // 5. Restore the backup via Manager::restore_backup
    mgr.restore_backup(&candidate.path).unwrap();
    assert!(!mgr.check_schema_regression().regressed);

    let q_res = mgr.query(&QueryFilter::default()).unwrap();
    assert_eq!(q_res.total_count, 1);
    assert_eq!(q_res.entries[0].id, "orig-v2");

    mgr.close().unwrap();
}

#[test]
fn sqlite_avatar_url_and_user_color_round_trip_and_migration() {
    let dir = tempfile::tempdir().unwrap();
    let db_file = dir.path().join("legacy-no-avatar.db");

    {
        let raw_db = Connection::open(&db_file).unwrap();
        raw_db
            .execute_batch(
                "CREATE TABLE event_logs (
                    id TEXT PRIMARY KEY,
                    created_at INTEGER NOT NULL,
                    updated_at INTEGER NOT NULL,
                    platform TEXT NOT NULL,
                    channel TEXT NOT NULL,
                    kind TEXT NOT NULL,
                    user_id TEXT NOT NULL,
                    user_name TEXT NOT NULL,
                    display_name TEXT NOT NULL,
                    roles_json TEXT NOT NULL DEFAULT '[]',
                    raw_text TEXT NOT NULL DEFAULT '',
                    spoken_text TEXT NOT NULL DEFAULT '',
                    voice_id TEXT NOT NULL DEFAULT '',
                    speed REAL NOT NULL DEFAULT 1.0,
                    passed_filters INTEGER NOT NULL DEFAULT 0,
                    spoken INTEGER NOT NULL DEFAULT 0,
                    outcome TEXT NOT NULL,
                    outcome_detail TEXT NOT NULL DEFAULT ''
                );
                INSERT INTO event_logs (id, created_at, updated_at, platform, channel, kind, user_id, user_name, display_name, raw_text, outcome)
                VALUES ('legacy-1', 1700000000000, 1700000000000, 'twitch', 'chan', 'message', 'u1', 'olduser', 'OldUser', 'hello', 'spoken');",
            )
            .unwrap();
    }

    let backend = SqliteBackend::new(db_file.to_str().unwrap()).unwrap();
    let now = Utc::now();

    backend
        .append(&Entry {
            id: "new-1".into(),
            session_id: 1,
            created_at: Some(now),
            updated_at: Some(now),
            platform: "kick".into(),
            channel: "streamer".into(),
            kind: "message".into(),
            user_id: "987654".into(),
            user_name: "KickViewer_01".into(),
            display_name: "KickViewer_01".into(),
            avatar_url: "https://example.com/avatar.png".into(),
            user_color: "#53fc18".into(),
            raw_text: "hi there".into(),
            outcome: EventOutcome::Queued,
            ..Default::default()
        })
        .unwrap();

    // Upsert with empty avatar_url/user_color preserves existing non-empty values
    backend
        .append(&Entry {
            id: "new-1".into(),
            session_id: 1,
            created_at: Some(now),
            updated_at: Some(now),
            platform: "kick".into(),
            channel: "streamer".into(),
            kind: "message".into(),
            user_id: "987654".into(),
            user_name: "KickViewer_01".into(),
            display_name: "KickViewer_01".into(),
            raw_text: "hi there".into(),
            spoken: true,
            outcome: EventOutcome::Spoken,
            ..Default::default()
        })
        .unwrap();

    let res = backend
        .query(&QueryFilter {
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries.len(), 2);
    let got_new = res.entries.iter().find(|e| e.id == "new-1").unwrap();
    assert_eq!(got_new.avatar_url, "https://example.com/avatar.png");
    assert_eq!(got_new.user_color, "#53fc18");

    backend.close().unwrap();
}

#[test]
fn sqlite_short_like_escaping_and_identifier_validation() {
    let backend = SqliteBackend::new(":memory:").unwrap();
    let base = Utc.with_ymd_and_hms(2026, 12, 1, 12, 0, 0).unwrap();

    backend
        .append(&Entry {
            id: "like-1".into(),
            created_at: Some(base),
            platform: "twitch".into(),
            channel: "chan".into(),
            kind: "message".into(),
            user_id: "u1".into(),
            user_name: "user_a".into(),
            display_name: "User A".into(),
            raw_text: "100% legit".into(),
            outcome: EventOutcome::Queued,
            ..Default::default()
        })
        .unwrap();
    backend
        .append(&Entry {
            id: "like-2".into(),
            created_at: Some(base + Duration::seconds(1)),
            platform: "twitch".into(),
            channel: "chan".into(),
            kind: "message".into(),
            user_id: "u2".into(),
            user_name: "plainname".into(),
            display_name: "Plain Name".into(),
            raw_text: "hello world".into(),
            outcome: EventOutcome::Queued,
            ..Default::default()
        })
        .unwrap();

    let res_pct = backend
        .query(&QueryFilter {
            text_query: "%".into(),
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_pct.entries.len(), 1);
    assert_eq!(res_pct.entries[0].id, "like-1");

    let res_under = backend
        .query(&QueryFilter {
            user_query: "_".into(),
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_under.entries.len(), 1);
    assert_eq!(res_under.entries[0].id, "like-1");

    for valid in ["event_logs", "stream_sessions", "a", "_col1"] {
        assert!(validate_sql_identifier(valid).is_ok(), "valid={valid:?}");
    }
    for invalid in [
        "",
        "1bad",
        "bad;DROP TABLE event_logs",
        "bad name",
        "Upper",
        "col-name",
    ] {
        assert!(
            validate_sql_identifier(invalid).is_err(),
            "invalid={invalid:?}"
        );
    }
}

#[test]
fn sqlite_is_action_round_trip() {
    let backend = SqliteBackend::new(":memory:").unwrap();
    let now = Utc::now();

    backend
        .append(&Entry {
            id: "action-1".into(),
            created_at: Some(now),
            updated_at: Some(now),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "message".into(),
            is_action: true,
            user_name: "octothorpebot".into(),
            raw_text: r#"says "Hello everyone!""#.into(),
            outcome: EventOutcome::DroppedBot,
            ..Default::default()
        })
        .unwrap();
    backend
        .append(&Entry {
            id: "normal-1".into(),
            created_at: Some(now + Duration::seconds(1)),
            updated_at: Some(now + Duration::seconds(1)),
            platform: "twitch".into(),
            channel: "mrpoundsign".into(),
            kind: "message".into(),
            is_action: false,
            user_name: "viewer".into(),
            raw_text: "hello".into(),
            outcome: EventOutcome::Spoken,
            ..Default::default()
        })
        .unwrap();

    let res = backend
        .query(&QueryFilter {
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.entries.len(), 2);
    assert_eq!(res.entries[0].id, "normal-1");
    assert!(!res.entries[0].is_action);
    assert_eq!(res.entries[1].id, "action-1");
    assert!(res.entries[1].is_action);
}

#[test]
fn query_excluded_users_platform_aware() {
    let dir = tempfile::tempdir().unwrap();
    let db_path = dir.path().join("test.db");
    let backend = SqliteBackend::new(db_path.to_str().unwrap()).unwrap();
    let now = Utc::now();

    for (id, off, plat, user) in [
        ("tw-sery", 0, "twitch", "sery_bot"),
        ("yt-sery", 1, "youtube", "sery_bot"),
        ("kk-glob", 2, "kick", "globalbot"),
        ("tw-ok", 3, "twitch", "alice"),
    ] {
        backend
            .append(&Entry {
                id: id.into(),
                created_at: Some(now + Duration::seconds(off)),
                platform: plat.into(),
                kind: "message".into(),
                user_name: user.into(),
                outcome: EventOutcome::Spoken,
                ..Default::default()
            })
            .unwrap();
    }

    let res = backend
        .query(&QueryFilter {
            hide_bots: true,
            excluded_users: vec!["twitch:sery_bot".into(), "globalbot".into()],
            limit: 10,
            ..Default::default()
        })
        .unwrap();
    let ids: HashSet<&str> = res.entries.iter().map(|e| e.id.as_str()).collect();
    assert_eq!(ids.len(), 2);
    assert!(ids.contains("yt-sery"));
    assert!(ids.contains("tw-ok"));

    backend.close().unwrap();
}

#[test]
fn manager_update_content_updates_fts_and_subscribers() {
    let backend = Arc::new(SqliteBackend::new(":memory:").unwrap());
    let mgr = Manager::new(RetentionPolicy::default(), vec![backend]);

    let updates: Arc<Mutex<Vec<LiveUpdate>>> = Arc::new(Mutex::new(Vec::new()));
    let updates_cb = updates.clone();
    let _unsub = mgr.subscribe(move |ev| {
        updates_cb.lock().push(ev);
    });

    let created_ms = (Utc::now() - Duration::seconds(5)).timestamp_millis();
    let created = Utc.timestamp_millis_opt(created_ms).unwrap();
    mgr.append(&Entry {
        id: "stt-update-1".into(),
        session_id: 7,
        created_at: Some(created),
        updated_at: Some(created),
        platform: "stt".into(),
        kind: "stt".into(),
        raw_text: "initial fragment alpha".into(),
        translated_text: "unang bahagi".into(),
        source_lang: "en".into(),
        outcome: EventOutcome::Stt,
        outcome_detail: "en • 40ms".into(),
        ..Default::default()
    })
    .unwrap();

    let upd_at = created + Duration::seconds(2);
    mgr.update_content(
        "stt-update-1",
        &ContentUpdate {
            raw_text: "combined sentence omega".into(),
            translated_text: "pinagsamang pangungusap".into(),
            source_lang: "tl".into(),
            outcome_detail: "tl • 95ms • 2 parts • refined".into(),
            updated_at: Some(upd_at),
        },
    )
    .unwrap();

    let res_all = mgr
        .query(&QueryFilter {
            show_stt: true,
            kind_filter: "stt".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_all.total_count, 1);
    let got = &res_all.entries[0];
    assert_eq!(got.raw_text, "combined sentence omega");
    assert_eq!(got.translated_text, "pinagsamang pangungusap");
    assert_eq!(got.source_lang, "tl");
    assert_eq!(got.outcome_detail, "tl • 95ms • 2 parts • refined");
    assert_eq!(got.created_at, Some(created));
    assert_eq!(got.updated_at, Some(upd_at));

    let res_new = mgr
        .query(&QueryFilter {
            show_stt: true,
            text_query: "omega".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_new.total_count, 1);

    let res_old = mgr
        .query(&QueryFilter {
            show_stt: true,
            text_query: "alpha".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res_old.total_count, 0);

    let guard = updates.lock();
    assert_eq!(guard.len(), 2);
    assert_eq!(guard[1].kind, LiveUpdateKind::Update);
    assert_eq!(guard[1].event_id, "stt-update-1");
    assert_eq!(
        guard[1].content.as_ref().unwrap().raw_text,
        "combined sentence omega"
    );
    drop(guard);

    // Ensure ErrEntryNotFound variant exists and is matched cleanly
    let err = mgr.update_content(
        "does-not-exist",
        &ContentUpdate {
            raw_text: "x".into(),
            ..Default::default()
        },
    );
    assert!(matches!(err, Err(EventLogError::EntryNotFound)));

    mgr.close().unwrap();
}
