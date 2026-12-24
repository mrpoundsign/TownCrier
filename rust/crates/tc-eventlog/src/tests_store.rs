use std::sync::Arc;

use chrono::{TimeZone, Utc};

use crate::{Entry, EventOutcome, Manager, QueryFilter, RetentionPolicy, SqliteBackend};

#[test]
fn manager_enabled_toggle() {
    let sql_store = Arc::new(SqliteBackend::new(":memory:").expect("SqliteBackend::new"));
    let mgr = Manager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: None,
        },
        vec![sql_store],
    );

    assert!(mgr.is_enabled(), "expected manager enabled by default");

    // 1. Disable logging
    mgr.set_enabled(false);
    assert!(!mgr.is_enabled());

    // Append when disabled should be a no-op
    let entry1 = Entry {
        id: "msg-disabled-1".into(),
        kind: "message".into(),
        platform: "twitch".into(),
        user_name: "alice".into(),
        raw_text: "hello".into(),
        created_at: Some(Utc::now()),
        ..Default::default()
    };
    mgr.append(&entry1)
        .expect("append while disabled should succeed");

    // Sessions when disabled should be a no-op
    let sess = mgr
        .start_session(Some(Utc::now()), "twitch", "testchan")
        .expect("start_session while disabled");
    assert_eq!(sess.id, 0);
    mgr.add_session_platform(123, "youtube", "testchan2")
        .expect("add_session_platform while disabled");
    mgr.end_session(123, Some(Utc::now()))
        .expect("end_session while disabled");

    // Query should be empty
    let res = mgr.query(&QueryFilter::default()).expect("query");
    assert!(res.entries.is_empty());

    // 2. Re-enable logging
    mgr.set_enabled(true);
    assert!(mgr.is_enabled());

    let entry2 = Entry {
        id: "msg-enabled-1".into(),
        kind: "message".into(),
        platform: "twitch".into(),
        user_name: "bob".into(),
        raw_text: "world".into(),
        created_at: Some(Utc::now()),
        ..Default::default()
    };
    mgr.append(&entry2).expect("append after re-enable");

    let res = mgr.query(&QueryFilter::default()).expect("query");
    assert_eq!(res.entries.len(), 1);
    assert_eq!(res.entries[0].id, "msg-enabled-1");

    mgr.close().expect("close");
}

#[test]
fn outcome_tts_disabled_model() {
    assert_eq!(EventOutcome::TtsDisabled.display_label(), "🔇 TTS Disabled");
}

#[test]
fn set_retention_policy_preserves_now() {
    let sql_store = Arc::new(SqliteBackend::new(":memory:").expect("SqliteBackend::new"));
    let pinned_now = Utc.with_ymd_and_hms(2026, 3, 15, 14, 42, 0).unwrap();
    let mgr = Manager::new(
        RetentionPolicy {
            chat_retention_days: 30,
            event_retention_days: 90,
            now: Some(pinned_now),
        },
        vec![sql_store],
    );

    // None `now` should preserve existing pinned `now` while updating retention days.
    mgr.set_retention_policy(RetentionPolicy {
        chat_retention_days: 14,
        event_retention_days: 60,
        now: None,
    });
    let got_policy = mgr.retention_policy();
    assert_eq!(got_policy.now, Some(pinned_now));
    assert_eq!(got_policy.chat_retention_days, 14);
    assert_eq!(got_policy.event_retention_days, 60);

    // Some `now` should override the existing `now`.
    let next_now = Utc.with_ymd_and_hms(2026, 4, 1, 9, 0, 0).unwrap();
    mgr.set_retention_policy(RetentionPolicy {
        chat_retention_days: 7,
        event_retention_days: 30,
        now: Some(next_now),
    });
    let got_policy = mgr.retention_policy();
    assert_eq!(got_policy.now, Some(next_now));

    mgr.close().expect("close");
}
