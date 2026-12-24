use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use std::thread;

use chrono::{TimeZone, Utc};
use parking_lot::Mutex;
use tc_config::parse_bot_list;

use crate::store::{
    merge_stream_identities, normalize_stream_identity, stream_identity_matches,
    stream_identity_matches_any, GlobalVarChange, SessionMetaUpdate, Store, VarEntry,
};

#[test]
fn store_global_ephemeral_user_and_groups() {
    let st = Store::open(":memory:").expect("open in-memory store");

    // Global persistent
    st.set_global_var("death_count", "int", "3", false)
        .expect("set global");
    let v = st.get_global_var("death_count", false).expect("found");
    assert_eq!(v.value, "3");

    let next = st
        .increment_global_var("death_count", 2.0, false)
        .expect("inc");
    assert!((next - 5.0).abs() < 0.001);

    assert_eq!(st.list_global_vars(false).len(), 1);
    st.delete_global_var("death_count", false).expect("del");
    assert!(st.get_global_var("death_count", false).is_none());

    // Ephemeral
    st.set_global_var("round", "int", "1", true)
        .expect("set eph");
    let next_eph = st
        .increment_global_var("round", 4.0, true)
        .expect("inc eph");
    assert!((next_eph - 5.0).abs() < 0.001);
    assert_eq!(st.list_global_vars(true).len(), 1);
    st.delete_global_var("round", true).expect("del eph");
    assert!(st.list_global_vars(true).is_empty());

    // User vars
    st.set_user_var("Twitch", "u123", "points", "int", "100")
        .expect("set user var");
    let uv = st.get_user_var("twitch", "u123", "points").expect("found");
    assert_eq!(uv.value, "100");

    let next_user = st
        .increment_user_var("twitch", "u123", "points", 25.0)
        .expect("inc user");
    assert!((next_user - 125.0).abs() < 0.001);
    assert_eq!(st.list_user_vars("twitch", "u123").len(), 1);
    st.delete_user_var("twitch", "u123", "points")
        .expect("del user");
    assert!(st.get_user_var("twitch", "u123", "points").is_none());

    // Groups
    st.add_user_to_group("Regulars", "twitch", "u123", "Alice")
        .expect("add group");
    assert!(st.is_user_in_group("regulars", "twitch", "u123"));
    assert!(!st.is_user_in_group("vip", "twitch", "u123"));
    assert_eq!(st.user_groups("twitch", "u123"), vec!["Regulars"]);
    assert_eq!(st.list_groups(), vec!["Regulars"]);
    assert_eq!(st.list_group_members("Regulars").len(), 1);

    st.remove_user_from_group("Regulars", "twitch", "u123")
        .expect("remove group");
    assert!(!st.is_user_in_group("Regulars", "twitch", "u123"));

    st.close().expect("close");
}

#[test]
fn store_concurrent_increment() {
    let st = Store::open(":memory:").expect("open");
    let mut handles = Vec::new();
    for _ in 0..20 {
        let s = st.clone();
        handles.push(thread::spawn(move || {
            let _ = s.increment_global_var("hits", 1.0, true);
        }));
    }
    for h in handles {
        h.join().expect("join");
    }
    let v = st.get_global_var("hits", true).expect("hits");
    assert_eq!(v.value, "20");
}

#[test]
fn store_list_mutations_and_concurrency() {
    let st = Store::open(":memory:").expect("open");

    st.set_global_var("vip_shoutouts", "list", "GZClayground, FriendTwo", false)
        .expect("set list");
    let v = st.get_global_var("vip_shoutouts", false).expect("found");
    assert_eq!(v.kind, "list");
    assert_eq!(v.value, r#"["GZClayground","FriendTwo"]"#);

    let items = st
        .mutate_global_list_var(
            "vip_shoutouts",
            "list_add_unique",
            "gzclayground",
            true,
            false,
        )
        .expect("ci unique");
    assert_eq!(items, vec!["GZClayground", "FriendTwo"]);

    let items = st
        .mutate_global_list_var(
            "vip_shoutouts",
            "list_add_unique",
            "gzclayground",
            false,
            false,
        )
        .expect("cs unique");
    assert_eq!(items, vec!["GZClayground", "FriendTwo", "gzclayground"]);

    let items = st
        .mutate_global_list_var("vip_shoutouts", "list_remove", "GZCLAYGROUND", true, false)
        .expect("remove");
    assert_eq!(items, vec!["FriendTwo"]);

    let items = st
        .mutate_global_list_var("vip_shoutouts", "list_append", "FriendTwo", true, false)
        .expect("append");
    assert_eq!(items, vec!["FriendTwo", "FriendTwo"]);

    let items = st
        .mutate_global_list_var("vip_shoutouts", "list_clear", "", true, false)
        .expect("clear");
    assert!(items.is_empty());

    let items = st
        .mutate_user_list_var(
            "twitch",
            "u42",
            "badges",
            "list_add_unique",
            "Founder",
            true,
        )
        .expect("user add");
    assert_eq!(items, vec!["Founder"]);
    let items = st
        .mutate_user_list_var(
            "twitch",
            "u42",
            "badges",
            "list_add_unique",
            "founder",
            true,
        )
        .expect("user add dup");
    assert_eq!(items, vec!["Founder"]);

    let mut handles = Vec::new();
    for i in 0..25 {
        let s = st.clone();
        handles.push(thread::spawn(move || {
            s.mutate_global_list_var(
                "shouted_out",
                "list_add_unique",
                &format!("user_{}", i % 5),
                true,
                true,
            )
            .expect("concurrent add");
        }));
    }
    for h in handles {
        h.join().expect("join");
    }
    let sv = st.get_global_var("shouted_out", true).expect("shouted_out");
    assert_eq!(parse_bot_list(&sv.value).len(), 5);
}

#[test]
fn store_on_change_callback() {
    let st = Store::open(":memory:").expect("open");
    let calls = Arc::new(AtomicUsize::new(0));
    let last_val = Arc::new(Mutex::new(String::new()));

    let st_cb = st.clone();
    let calls_cb = Arc::clone(&calls);
    let last_cb = Arc::clone(&last_val);
    st.set_on_change(Arc::new(move || {
        // Verify callback runs outside Store lock so reading does not deadlock.
        let v = st_cb
            .get_global_var("shouted_out", true)
            .map(|e| e.value)
            .unwrap_or_default();
        calls_cb.fetch_add(1, Ordering::SeqCst);
        *last_cb.lock() = v;
    }));

    st.set_global_var("vip", "string", "ok", false).expect("1");
    st.mutate_global_list_var("shouted_out", "list_add_unique", "alice", true, true)
        .expect("2");
    st.increment_global_var("counter", 1.0, true).expect("3");
    st.set_user_var("twitch", "u1", "notes", "string", "hi")
        .expect("4");
    st.mutate_user_list_var("twitch", "u1", "tags", "list_add_unique", "vip", true)
        .expect("5");
    st.clear_ephemeral_vars();

    assert_eq!(calls.load(Ordering::SeqCst), 6);
    assert!(last_val.lock().is_empty());

    st.close().expect("close");
    st.clear_ephemeral_vars();
    assert_eq!(calls.load(Ordering::SeqCst), 6);
}

#[test]
fn store_group_lifecycle_and_bulk_user_vars() {
    let st = Store::open(":memory:").expect("open");

    assert!(!st.group_exists("VIPs"));
    st.add_group("VIPs").expect("add");
    assert!(st.group_exists("vips"));
    assert_eq!(st.list_groups(), vec!["VIPs"]);

    st.add_user_to_group("VIPs", "twitch", "u1", "Alice")
        .expect("u1");
    st.add_user_to_group("Mods", "twitch", "u2", "Bob")
        .expect("u2");
    assert!(st.is_user_in_group("vips", "twitch", "u1"));
    assert!(st.is_user_in_group_by_name("VIPs", "twitch", "alice"));
    assert_eq!(st.list_groups(), vec!["Mods", "VIPs"]);

    st.remove_user_from_group_by_name("vips", "twitch", "ALICE")
        .expect("rm");
    assert!(!st.is_user_in_group("VIPs", "twitch", "u1"));
    assert!(st.group_exists("VIPs"));

    st.add_user_to_group("VIPs", "twitch", "u3", "Charlie")
        .expect("u3");
    st.clear_group("vips").expect("clear");
    assert!(st.list_group_members("VIPs").is_empty());
    assert!(st.group_exists("VIPs"));

    st.delete_group("vips").expect("del");
    assert!(!st.group_exists("VIPs"));
    assert_eq!(st.list_groups(), vec!["Mods"]);

    st.set_user_var("twitch", "u1", "points", "int", "10")
        .expect("1");
    st.set_user_var("twitch", "u2", "points", "int", "25")
        .expect("2");
    st.set_user_var("youtube", "y1", "points", "int", "5")
        .expect("3");
    st.set_user_var("twitch", "u1", "other", "string", "keep")
        .expect("4");

    assert_eq!(st.list_user_vars_by_key("twitch", "points").len(), 2);
    assert_eq!(st.list_user_vars_by_key("", "points").len(), 3);

    st.delete_all_user_vars_by_key("twitch", "points")
        .expect("del bulk");
    assert!(st.list_user_vars_by_key("twitch", "points").is_empty());
    assert_eq!(st.list_user_vars_by_key("youtube", "points").len(), 1);
    let other = st.get_user_var("twitch", "u1", "other").expect("keep");
    assert_eq!(other.value, "keep");
}

#[test]
fn store_global_var_change_callback() {
    let st = Store::open(":memory:").expect("open");
    let changes: Arc<Mutex<Vec<GlobalVarChange>>> = Arc::new(Mutex::new(Vec::new()));

    let st_cb = st.clone();
    let changes_cb = Arc::clone(&changes);
    st.set_on_global_var_change(Arc::new(move |ch| {
        let _ = st_cb.list_global_vars(ch.ephemeral);
        changes_cb.lock().push(ch);
    }));

    st.set_global_var("score", "int", "10", false).expect("set");
    st.increment_global_var("score", 5.0, false).expect("inc");
    st.delete_global_var("score", false).expect("del");
    st.mutate_global_list_var("vips", "list_add_unique", "Alice", true, true)
        .expect("mut");

    let got = changes.lock().clone();
    assert_eq!(got.len(), 4);

    assert_eq!(got[0].key, "score");
    assert!(!got[0].has_old);
    assert_eq!(got[0].new_value, "10");

    assert!(got[1].has_old);
    assert_eq!(got[1].old_value, "10");
    assert_eq!(got[1].new_value, "15");

    assert!(got[2].deleted);
    assert_eq!(got[2].old_value, "15");

    assert_eq!(got[3].key, "vips");
    assert!(got[3].ephemeral);
    assert_eq!(got[3].new_value, r#"["Alice"]"#);
}

#[test]
fn store_quotes_counters_and_batch_user_var_increments() {
    let st = Store::open(":memory:").expect("open");

    assert_eq!(st.quote_count(), 0);
    assert!(st
        .add_quote("twitch", "u1", "Alice", "Chess", "   ")
        .is_err());

    let q1 = st
        .add_quote("twitch", "u1", "Alice", "Chess", "First quote")
        .expect("q1");
    let q2 = st
        .add_quote("twitch", "u2", "Bob", "Valorant", "Second quote")
        .expect("q2");
    assert_eq!(st.quote_count(), 2);

    let got = st.get_quote(q1).expect("get q1");
    assert_eq!(got.quote, "First quote");
    assert_eq!(got.user_name, "Alice");
    assert_eq!(got.game_name, "Chess");

    let rnd = st.get_random_quote().expect("random quote");
    assert!(rnd.id == q1 || rnd.id == q2);

    assert!(st.delete_quote(q1).expect("del q1"));
    assert_eq!(st.quote_count(), 1);
    assert!(st.get_quote(q1).is_none());

    st.increment_reward_user_counter("rw-1", "u1", "alice", "Alice")
        .expect("c1");
    st.increment_reward_user_counter("rw-1", "u1", "alice", "Alice")
        .expect("c2");
    st.increment_reward_user_counter("rw-1", "u2", "bob", "Bob")
        .expect("c3");
    let counters = st.get_reward_user_counters("rw-1");
    assert_eq!(counters.len(), 2);
    assert_eq!(counters[0].user_id, "u1");
    assert_eq!(counters[0].count, 2);
    assert_eq!(counters[1].count, 1);

    st.increment_users_var("twitch", &["u1", "u2"], "points", 5.0)
        .expect("batch inc");
    st.increment_all_users_var("twitch", "points", 2.0)
        .expect("all inc");
    assert_eq!(
        st.get_user_var("twitch", "u1", "points").expect("u1").value,
        "7"
    );
    assert_eq!(
        st.get_user_var("twitch", "u2", "points").expect("u2").value,
        "7"
    );
}

#[test]
fn store_session_vars_persist_across_reopen() {
    let dir = tempfile::tempdir().expect("tempdir");
    let db_path = dir.path().join("bot_state.db");
    let db_str = db_path.to_str().expect("utf8 path");

    let st = Store::open(db_str).expect("open");

    st.set_global_var_if_absent("deaths", "int", "0", true)
        .expect("seed");
    assert!(st.session_last_active().is_none());

    st.set_global_var("declared_str", "string", "boss1", true)
        .expect("str");
    st.increment_global_var("deaths", 3.0, true).expect("inc");
    st.mutate_global_list_var("shouted_out", "list_add_unique", "Alice", true, true)
        .expect("list");
    st.set_global_var("undeclared_flag", "bool", "true", true)
        .expect("undec");
    assert!(st.session_last_active().is_some());

    let live_at = Utc.with_ymd_and_hms(2026, 12, 11, 20, 0, 0).unwrap();
    let started_at = Utc.with_ymd_and_hms(2026, 12, 11, 19, 30, 0).unwrap();
    st.set_session_id(42).expect("sid");
    st.set_session_started_at(Some(started_at)).expect("sat");
    st.set_stream_last_live(Some(live_at)).expect("sll");
    st.close().expect("close");

    let reopened = Store::open(db_str).expect("reopen");
    assert_eq!(reopened.session_id(), 42);
    assert_eq!(reopened.session_started_at(), Some(started_at));
    assert_eq!(reopened.stream_last_live(), Some(live_at));
    assert!(reopened.session_last_active().is_some());

    assert_eq!(reopened.get_global_var("deaths", true).unwrap().value, "3");
    assert_eq!(
        reopened.get_global_var("declared_str", true).unwrap().value,
        "boss1"
    );
    assert_eq!(
        reopened.get_global_var("shouted_out", true).unwrap().value,
        r#"["Alice"]"#
    );
    assert_eq!(
        reopened
            .get_global_var("undeclared_flag", true)
            .unwrap()
            .value,
        "true"
    );

    let new_started = Utc.with_ymd_and_hms(2026, 12, 11, 21, 0, 0).unwrap();
    let new_live = Utc.with_ymd_and_hms(2026, 12, 11, 21, 5, 0).unwrap();
    reopened
        .reset_session_state(
            &[
                VarEntry {
                    key: "deaths".into(),
                    kind: "int".into(),
                    value: "0".into(),
                    updated_at: 0,
                },
                VarEntry {
                    key: "shouted_out".into(),
                    kind: "list".into(),
                    value: "[]".into(),
                    updated_at: 0,
                },
            ],
            Some(&SessionMetaUpdate {
                update_session_id: true,
                session_id: 99,
                update_session_started_at: true,
                session_started_at: Some(new_started),
                update_session_last_active: true,
                session_last_active: None,
                update_stream_last_live: true,
                stream_last_live: Some(new_live),
                update_stream_identity: false,
                stream_identity: String::new(),
            }),
        )
        .expect("reset");
    assert_eq!(reopened.session_id(), 99);
    assert_eq!(reopened.session_started_at(), Some(new_started));
    assert_eq!(reopened.stream_last_live(), Some(new_live));
    assert!(reopened.session_last_active().is_none());
    assert_eq!(reopened.list_global_vars(true).len(), 2);
    assert!(reopened.get_global_var("undeclared_flag", true).is_none());

    reopened.clear_ephemeral_vars();
    assert!(reopened.list_global_vars(true).is_empty());
    reopened.close().expect("close reopened");

    let notified = Arc::new(AtomicUsize::new(0));
    let n_cb = Arc::clone(&notified);
    reopened.set_on_change(Arc::new(move || {
        n_cb.fetch_add(1, Ordering::SeqCst);
    }));
    assert!(reopened.clear_ephemeral_vars_with_error().is_err());
    assert!(reopened
        .reset_session_state(
            &[VarEntry {
                key: "deaths".into(),
                kind: "int".into(),
                value: "0".into(),
                updated_at: 0,
            }],
            None,
        )
        .is_err());
    assert_eq!(notified.load(Ordering::SeqCst), 0);

    let reopened2 = Store::open(db_str).expect("reopen2");
    assert!(reopened2.list_global_vars(true).is_empty());
}

#[test]
fn store_stream_identity_youtube_canonicalization() {
    let uc_id = "UCAbCdEf1234567890abcd";
    let uc_other = "UCabcdef1234567890abcd";
    let want_handle = "youtube:@alice";
    for raw in [
        "@alice",
        "alice",
        "https://www.youtube.com/@alice",
        "https://m.youtube.com/@alice",
        "youtube.com/@alice",
        "https://youtube.com/@alice/live",
        "https://youtube.com/@alice/streams",
    ] {
        assert_eq!(
            normalize_stream_identity("youtube", raw),
            want_handle,
            "input={raw}"
        );
    }
    assert_eq!(
        normalize_stream_identity("youtube", "m.alice"),
        "youtube:@m.alice"
    );
    assert_eq!(
        normalize_stream_identity("youtube", "www.alice"),
        "youtube:@www.alice"
    );
    assert!(!stream_identity_matches(
        "youtube:@alice",
        "youtube",
        "m.alice"
    ));
    assert!(!stream_identity_matches(
        "youtube:@alice",
        "youtube",
        "www.alice"
    ));

    let want_uc = format!("youtube:channel/{uc_id}");
    assert_eq!(normalize_stream_identity("youtube", uc_id), want_uc);
    assert_eq!(
        normalize_stream_identity(
            "youtube",
            &format!("https://www.youtube.com/channel/{uc_id}")
        ),
        want_uc
    );
    assert_eq!(
        normalize_stream_identity(
            "youtube",
            &format!("https://www.youtube.com/channel/{uc_id}/live")
        ),
        want_uc
    );
    assert!(!stream_identity_matches(&want_uc, "youtube", uc_other));
    assert!(stream_identity_matches(
        &format!("youtube:{uc_id}"),
        "youtube",
        uc_id
    ));
    assert!(!stream_identity_matches(
        &format!("youtube:{uc_id}"),
        "youtube",
        uc_other
    ));

    let vid = "AbCdEf12345";
    let want_vid = format!("youtube:video:{vid}");
    for raw in [
        format!("https://www.youtube.com/watch?v={vid}"),
        format!("https://www.youtube.com/live/{vid}"),
        format!("https://youtu.be/{vid}"),
        format!("https://www.youtube.com/shorts/{vid}"),
    ] {
        assert_eq!(
            normalize_stream_identity("youtube", &raw),
            want_vid,
            "video={raw}"
        );
    }
    assert!(!stream_identity_matches(
        &want_vid,
        "youtube",
        "https://www.youtube.com/watch?v=abcdef12345"
    ));
    assert!(!stream_identity_matches(
        &want_vid,
        "youtube",
        &format!("@{vid}")
    ));
    assert!(!stream_identity_matches(&want_vid, "youtube", uc_id));

    let lower_handle = "uc1234567890abcdefghij";
    assert_eq!(
        normalize_stream_identity("youtube", lower_handle),
        format!("youtube:@{lower_handle}")
    );
    assert_eq!(
        normalize_stream_identity("youtube", &format!("@{lower_handle}")),
        format!("youtube:@{lower_handle}")
    );
    assert!(stream_identity_matches(
        &format!("youtube:@{lower_handle}"),
        "youtube",
        lower_handle
    ));

    let merged = merge_stream_identities(
        "",
        &[
            "twitch:Alice",
            "youtube:https://www.youtube.com/@alice/live",
            "youtube:@alice",
        ],
    );
    assert_eq!(merged, r#"["twitch:alice","youtube:@alice"]"#);

    assert!(stream_identity_matches(
        "youtube:https://www.youtube.com/@alice",
        "youtube",
        "@alice"
    ));
    assert!(stream_identity_matches(
        "youtube:https://www.youtube.com/@alice",
        "youtube",
        "alice"
    ));
    assert!(stream_identity_matches(
        &format!("youtube:channel/{uc_id}"),
        "youtube",
        uc_id
    ));
    assert!(!stream_identity_matches(
        "youtube:@alice",
        "youtube",
        "@bob"
    ));

    assert!(stream_identity_matches_any(
        "youtube:https://www.youtube.com/@alice",
        "youtube:@alice"
    ));
    assert!(!stream_identity_matches_any(
        "youtube:@alice",
        "youtube:@bob"
    ));

    for (raw_url, want) in [
        ("https://www.youtube.com/c/Alice", "youtube:c/alice"),
        ("https://www.youtube.com/c/Alice/live", "youtube:c/alice"),
        ("https://www.youtube.com/user/Alice", "youtube:user/alice"),
        (
            "https://www.youtube.com/CustomPath/live",
            "youtube:youtube.com/custompath",
        ),
    ] {
        let tok = normalize_stream_identity("youtube", raw_url);
        assert_eq!(tok, want, "url={raw_url}");
        assert_eq!(
            normalize_stream_identity("youtube", tok.strip_prefix("youtube:").unwrap()),
            want
        );
        let m = merge_stream_identities("", &[tok.as_str()]);
        assert_eq!(m, format!(r#"["{want}"]"#));
        assert!(stream_identity_matches(&m, "youtube", raw_url));
    }
}
