use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;

use chrono::{Duration, TimeZone, Utc};
use parking_lot::Mutex;
use rusqlite::Connection;

use crate::{
    ContentUpdate, Entry, EventLogError, EventOutcome, LiveUpdate, LiveUpdateKind, Manager,
    QueryFilter, RetentionPolicy, SqliteBackend,
};

#[test]
fn compact_historical_stt_dry_run_apply_backup_and_restore() {
    let dir = tempfile::tempdir().unwrap();
    let db_path = dir.path().join("events.db");
    let backend = Arc::new(SqliteBackend::new(db_path.to_str().unwrap()).unwrap());
    let mgr = Manager::new(RetentionPolicy::default(), vec![backend]);

    let reset_count = Arc::new(AtomicUsize::new(0));
    let reset_count_cb = reset_count.clone();
    let _unsub = mgr.subscribe(move |ev| {
        if ev.kind == LiveUpdateKind::Reset {
            reset_count_cb.fetch_add(1, Ordering::SeqCst);
        }
    });

    let base = Utc.with_ymd_and_hms(2026, 12, 11, 21, 40, 0).unwrap();
    let entries = vec![
        Entry {
            id: "stt-1".into(),
            session_id: 10,
            created_at: Some(base),
            updated_at: Some(base),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: "So I was thinking".into(),
            translated_text: "[TL] Kaya naisip ko • [JA] それで思っていたんだけど".into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 100ms".into(),
            ..Default::default()
        },
        Entry {
            id: "stt-2".into(),
            session_id: 10,
            created_at: Some(base + Duration::milliseconds(4500)),
            updated_at: Some(base + Duration::milliseconds(4500)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: "we should fix it.".into(),
            translated_text: "[TL] dapat ayusin natin ito. • [JA] 直すべきだ。".into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 120ms".into(),
            ..Default::default()
        },
        Entry {
            id: "stt-3".into(),
            session_id: 10,
            created_at: Some(base + Duration::seconds(12)),
            updated_at: Some(base + Duration::seconds(12)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: "Next topic.".into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 80ms".into(),
            ..Default::default()
        },
        Entry {
            id: "stt-cmd".into(),
            session_id: 10,
            created_at: Some(base + Duration::seconds(13)),
            updated_at: Some(base + Duration::seconds(13)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: "clip that".into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 75ms • Fired: Clip That".into(),
            ..Default::default()
        },
        Entry {
            id: "stt-other-sess".into(),
            session_id: 11,
            created_at: Some(base + Duration::seconds(14)),
            updated_at: Some(base + Duration::seconds(14)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: "hello stream".into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 90ms".into(),
            ..Default::default()
        },
    ];
    for e in &entries {
        mgr.append(e).unwrap();
    }

    // 1. Dry-run previews changes without modifying rows or creating backups
    let preview = mgr.compact_historical_stt(true).unwrap();
    assert_eq!(preview.scanned_rows, 5);
    assert_eq!(preview.merged_groups, 1);
    assert_eq!(preview.rows_removed, 1);
    assert_eq!(preview.after_rows, 4);
    assert!(preview.backup_path.is_empty());
    assert!(mgr.list_backup_infos().unwrap().is_empty());
    assert!(!mgr.is_stt_compacted());

    // 2. Apply compaction -> creates backup, marks DB compacted, emits LiveUpdateKind::Reset
    let applied = mgr.compact_historical_stt(false).unwrap();
    assert_eq!(applied.scanned_rows, 5);
    assert_eq!(applied.merged_groups, 1);
    assert_eq!(applied.rows_removed, 1);
    assert_eq!(applied.after_rows, 4);
    assert!(!applied.backup_path.is_empty());
    let meta = std::fs::metadata(&applied.backup_path).unwrap();
    assert!(meta.len() > 0);
    let infos = mgr.list_backup_infos().unwrap();
    assert_eq!(infos.len(), 1);
    assert_eq!(infos[0].path, applied.backup_path);
    assert!(mgr.is_stt_compacted());
    assert_eq!(reset_count.load(Ordering::SeqCst), 1);

    let res = mgr
        .query(&QueryFilter {
            show_stt: true,
            kind_filter: "stt".into(),
            limit: 20,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.total_count, 4);
    assert!(res.entries.iter().all(|e| e.id != "stt-2"));
    let merged = res.entries.iter().find(|e| e.id == "stt-1").unwrap();
    assert_eq!(merged.raw_text, "So I was thinking we should fix it.");
    assert_eq!(
        merged.translated_text,
        "[TL] Kaya naisip ko dapat ayusin natin ito. • [JA] それで思っていたんだけど直すべきだ。"
    );
    assert!(merged.outcome_detail.contains("2 parts"));
    assert!(merged.outcome_detail.contains("coalesced"));

    // FTS search across combined words matches stt-1
    let fts_res = mgr
        .query(&QueryFilter {
            show_stt: true,
            text_query: "thinking we should".into(),
            ..Default::default()
        })
        .unwrap();
    assert_eq!(fts_res.total_count, 1);
    assert_eq!(fts_res.entries[0].id, "stt-1");

    // 3. Idempotent second run
    let second = mgr.compact_historical_stt(false).unwrap();
    assert_eq!(second.rows_removed, 0);
    assert!(second.backup_path.is_empty());

    // 4. Backup restores cleanly back to original 5 rows
    mgr.restore_backup(&applied.backup_path).unwrap();
    let restored = mgr
        .query(&QueryFilter {
            show_stt: true,
            kind_filter: "stt".into(),
            limit: 20,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(restored.total_count, 5);
    assert!(!mgr.is_stt_compacted());
    assert_eq!(reset_count.load(Ordering::SeqCst), 2);

    mgr.close().unwrap();
}

#[test]
fn update_content_missing_row_and_reset_while_disabled() {
    let sql_store = Arc::new(SqliteBackend::new(":memory:").unwrap());
    let mgr = Manager::new(RetentionPolicy::default(), vec![sql_store]);

    let updates: Arc<Mutex<Vec<LiveUpdate>>> = Arc::new(Mutex::new(Vec::new()));
    let updates_cb = updates.clone();
    let _unsub = mgr.subscribe(move |ev| {
        updates_cb.lock().push(ev);
    });

    let err = mgr.update_content(
        "nonexistent-id",
        &ContentUpdate {
            raw_text: "should fail".into(),
            updated_at: Some(Utc::now()),
            ..Default::default()
        },
    );
    assert!(matches!(err, Err(EventLogError::EntryNotFound)));
    assert_eq!(updates.lock().len(), 0);

    // notify_reset must still deliver Reset when capture is disabled.
    mgr.set_enabled(false);
    mgr.notify_reset();
    let guard = updates.lock();
    assert_eq!(guard.len(), 1);
    assert_eq!(guard[0].kind, LiveUpdateKind::Reset);
    drop(guard);

    mgr.close().unwrap();
}

#[test]
fn compact_historical_stt_aborts_on_wal_checkpoint_busy() {
    let dir = tempfile::tempdir().unwrap();
    let db_path = dir.path().join("events.db");
    let backend = Arc::new(SqliteBackend::new(db_path.to_str().unwrap()).unwrap());
    let mgr = Manager::new(RetentionPolicy::default(), vec![backend]);

    let base = Utc.with_ymd_and_hms(2026, 12, 12, 9, 0, 0).unwrap();
    let append_stt = |id: &str, raw: &str, offset_ms: i64| {
        mgr.append(&Entry {
            id: id.into(),
            session_id: 1,
            created_at: Some(base + Duration::milliseconds(offset_ms)),
            updated_at: Some(base + Duration::milliseconds(offset_ms)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: raw.into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 30ms".into(),
            ..Default::default()
        })
        .unwrap();
    };

    append_stt("wal-1", "First fragment", 0);
    append_stt("wal-2", "second fragment.", 1200);

    // Hold an open read snapshot on a separate connection while writing a new WAL frame
    let reader = Connection::open(&db_path).unwrap();
    reader
        .busy_timeout(std::time::Duration::from_millis(100))
        .unwrap();
    reader.execute_batch("BEGIN;").unwrap();
    let _cnt: i64 = reader
        .query_row("SELECT COUNT(*) FROM event_logs;", [], |r| r.get(0))
        .unwrap();

    append_stt("wal-3", "third fragment.", 2400);

    assert!(mgr.compact_historical_stt(false).is_err());
    assert!(!mgr.is_stt_compacted());
    let res = mgr
        .query(&QueryFilter {
            show_stt: true,
            kind_filter: "stt".into(),
            limit: 20,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.total_count, 3);

    reader.execute_batch("ROLLBACK;").unwrap();
    drop(reader);

    // Once reader releases snapshot, compaction succeeds cleanly.
    let applied = mgr.compact_historical_stt(false).unwrap();
    assert_eq!(applied.rows_removed, 2);
    assert!(mgr.is_stt_compacted());

    mgr.close().unwrap();
}

#[test]
fn compact_historical_stt_up_to_respects_cutoff() {
    let sql_store = Arc::new(SqliteBackend::new(":memory:").unwrap());
    let mgr = Manager::new(RetentionPolicy::default(), vec![sql_store]);

    let base = Utc.with_ymd_and_hms(2026, 12, 12, 10, 0, 0).unwrap();
    for (id, raw, off_ms) in [
        ("old-1", "Old thought", 0),
        ("old-2", "finishes here.", 1400),
    ] {
        mgr.append(&Entry {
            id: id.into(),
            session_id: 1,
            created_at: Some(base + Duration::milliseconds(off_ms)),
            updated_at: Some(base + Duration::milliseconds(off_ms)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: raw.into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 30ms".into(),
            ..Default::default()
        })
        .unwrap();
    }

    let preview = mgr.compact_historical_stt_up_to(true, 0).unwrap();
    assert_eq!(preview.rows_removed, 1);
    assert!(preview.max_created_at_ms > 0);

    // Simulate newer live fragments logged between preview and apply.
    for (id, raw, off_ms) in [
        ("new-1", "New live", 30_000),
        ("new-2", "thought stays untouched.", 31_400),
    ] {
        mgr.append(&Entry {
            id: id.into(),
            session_id: 1,
            created_at: Some(base + Duration::milliseconds(off_ms)),
            updated_at: Some(base + Duration::milliseconds(off_ms)),
            platform: "stt".into(),
            kind: "stt".into(),
            raw_text: raw.into(),
            source_lang: "en".into(),
            outcome: EventOutcome::Stt,
            outcome_detail: "en • 30ms".into(),
            ..Default::default()
        })
        .unwrap();
    }

    let applied = mgr
        .compact_historical_stt_up_to(false, preview.max_created_at_ms)
        .unwrap();
    assert_eq!(applied.rows_removed, 1);

    let res = mgr
        .query(&QueryFilter {
            show_stt: true,
            kind_filter: "stt".into(),
            limit: 20,
            ..Default::default()
        })
        .unwrap();
    assert_eq!(res.total_count, 3);

    mgr.close().unwrap();
}
