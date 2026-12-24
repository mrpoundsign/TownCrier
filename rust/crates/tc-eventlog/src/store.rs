//! Pluggable event log backend trait, Live Tail pub/sub, and `Manager`.
//!
//! Ported from Go `internal/eventlog/store.go`.

use std::collections::BTreeMap;
use std::io::Write;
use std::path::PathBuf;
use std::sync::Arc;
use std::thread::JoinHandle;
use std::time::Duration;

use chrono::{DateTime, Utc};
use parking_lot::{Condvar, Mutex, RwLock};
use serde::{Deserialize, Serialize};

use crate::error::{EventLogError, Result};
use crate::model::{
    ContentUpdate, Entry, OutcomeUpdate, QueryFilter, QueryResult, QuerySummary, RetentionPolicy,
    StreamSession,
};
use crate::sqlite::{DbBackupInfo, SqliteBackend, CURRENT_SCHEMA_VERSION};
use crate::stt_compact::SttCompactResult;

/// Pluggable contract for event log storage backends and forwarding sinks.
///
/// Stateless or append-only sinks only need to implement `name` and `append`;
/// all other methods have safe no-op defaults (mirroring Go's `BaseSink`).
pub trait Backend: Send + Sync {
    fn name(&self) -> &str;
    fn append(&self, entry: &Entry) -> Result<()>;

    fn update_outcome(&self, _id: &str, _update: &OutcomeUpdate) -> Result<()> {
        Ok(())
    }

    fn update_content(&self, _id: &str, _update: &ContentUpdate) -> Result<()> {
        Ok(())
    }

    fn query(&self, _filter: &QueryFilter) -> Result<QueryResult> {
        Ok(QueryResult::default())
    }

    fn summarize(&self, _filter: &QueryFilter) -> Result<QuerySummary> {
        Ok(QuerySummary::default())
    }

    fn start_session(
        &self,
        _started_at: Option<DateTime<Utc>>,
        _platform: &str,
        _channel: &str,
    ) -> Result<StreamSession> {
        Ok(StreamSession::default())
    }

    fn add_session_platform(
        &self,
        _session_id: i64,
        _platform: &str,
        _channel: &str,
    ) -> Result<()> {
        Ok(())
    }

    fn resume_session(&self, _session_id: i64, _platform: &str, _channel: &str) -> Result<()> {
        Ok(())
    }

    fn end_session(&self, _session_id: i64, _ended_at: Option<DateTime<Utc>>) -> Result<()> {
        Ok(())
    }

    fn list_sessions(&self, _limit: usize) -> Result<Vec<StreamSession>> {
        Ok(Vec::new())
    }

    fn latest_session_last_active(&self) -> Result<(Option<StreamSession>, Option<DateTime<Utc>>)> {
        Ok((None, None))
    }

    fn distinct_channels(&self, _platform: &str) -> Result<Vec<String>> {
        Ok(Vec::new())
    }

    fn prune(&self, _policy: RetentionPolicy) -> Result<i64> {
        Ok(0)
    }

    fn close(&self) -> Result<()> {
        Ok(())
    }

    /// Returns `Some(self)` if this backend is a `SqliteBackend`.
    fn as_sqlite(&self) -> Option<&SqliteBackend> {
        None
    }
}

/// Distinguishes between newly appended entries, outcome transitions, content updates, and resets.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LiveUpdateKind {
    Append,
    Outcome,
    Update,
    Reset,
}

/// Real-time event pushed to Live Tail subscribers.
#[derive(Debug, Clone, PartialEq)]
pub struct LiveUpdate {
    pub kind: LiveUpdateKind,
    pub entry: Option<Entry>,
    pub event_id: String,
    pub update: Option<OutcomeUpdate>,
    pub content: Option<ContentUpdate>,
}

/// Result of checking whether the active SQLite database has a higher `user_version`
/// than `CURRENT_SCHEMA_VERSION`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SchemaRegression {
    pub saved_version: i32,
    pub supported_version: i32,
    pub candidate: Option<DbBackupInfo>,
    pub regressed: bool,
}

/// Optional wrapper invoked around `restore_backup` and `restore_from_bytes` operations
/// (e.g. an STT coalescer's seal guard).
pub type ReplaceGuard = Arc<dyn Fn(&dyn Fn() -> Result<()>) -> Result<()> + Send + Sync>;

type LiveUpdateCallback = Arc<dyn Fn(LiveUpdate) + Send + Sync>;

/// Returns the standard on-disk SQLite event log path in the user's config directory.
pub fn default_db_path() -> Result<PathBuf> {
    let cfg_path = tc_config::config_path()
        .map_err(|e| EventLogError::Other(format!("user config dir: {e}")))?;
    let base = cfg_path
        .parent()
        .ok_or_else(|| EventLogError::Other("user config dir: missing parent".to_string()))?;
    Ok(base.join("logs").join("events.db"))
}

struct ManagerState {
    backends: Vec<Arc<dyn Backend>>,
    enabled: bool,
    policy: RetentionPolicy,
    closed: bool,
    sub_next_id: u64,
    subs: BTreeMap<u64, LiveUpdateCallback>,
    replace_guard: Option<ReplaceGuard>,
}

struct AutoPruneHandle {
    stop: Arc<(Mutex<bool>, Condvar)>,
    join: Option<JoinHandle<()>>,
}

impl AutoPruneHandle {
    fn shutdown(&mut self) {
        let (lock, cvar) = &*self.stop;
        {
            let mut stopped = lock.lock();
            *stopped = true;
            cvar.notify_all();
        }
        if let Some(handle) = self.join.take() {
            let _ = handle.join();
        }
    }
}

/// RAII handle for a Live Tail subscription. Automatically unsubscribes on drop.
#[must_use = "dropping a Subscription immediately unsubscribes the callback"]
pub struct Subscription {
    state: Arc<RwLock<ManagerState>>,
    id: u64,
    active: bool,
}

impl Subscription {
    /// Explicitly removes this subscriber callback.
    pub fn unsubscribe(mut self) {
        if self.active {
            self.active = false;
            self.state.write().subs.remove(&self.id);
        }
    }
}

impl Drop for Subscription {
    fn drop(&mut self) {
        if self.active {
            self.active = false;
            self.state.write().subs.remove(&self.id);
        }
    }
}

/// Coordinates one or more pluggable `Backend`s, handles Live Tail pub/sub notifications,
/// and executes periodic dynamic retention pruning.
pub struct Manager {
    state: Arc<RwLock<ManagerState>>,
    auto_prune: Mutex<Option<AutoPruneHandle>>,
}

impl Manager {
    /// Creates a `Manager` wrapping the provided backends.
    /// The first backend in the list is treated as the primary queryable store.
    pub fn new(policy: RetentionPolicy, backends: Vec<Arc<dyn Backend>>) -> Self {
        Self {
            state: Arc::new(RwLock::new(ManagerState {
                backends,
                enabled: true,
                policy,
                closed: false,
                sub_next_id: 0,
                subs: BTreeMap::new(),
                replace_guard: None,
            })),
            auto_prune: Mutex::new(None),
        }
    }

    /// Registers an optional wrapper invoked around `restore_backup` and `restore_from_bytes`.
    pub fn set_replace_guard(&self, guard: Option<ReplaceGuard>) {
        self.state.write().replace_guard = guard;
    }

    /// Enables or disables recording of new events.
    pub fn set_enabled(&self, enabled: bool) {
        self.state.write().enabled = enabled;
    }

    /// Reports whether event logging is currently enabled.
    pub fn is_enabled(&self) -> bool {
        self.state.read().enabled
    }

    /// Updates the active dynamic retention policy, preserving the existing pinned `now`
    /// if the incoming policy has `now: None`.
    pub fn set_retention_policy(&self, mut policy: RetentionPolicy) {
        let mut st = self.state.write();
        if policy.now.is_none() && st.policy.now.is_some() {
            policy.now = st.policy.now;
        }
        st.policy = policy;
    }

    /// Returns the currently active retention policy.
    pub fn retention_policy(&self) -> RetentionPolicy {
        self.state.read().policy
    }

    /// Registers an additional `Backend` (e.g. a webhook sink) at runtime.
    pub fn add_backend(&self, backend: Arc<dyn Backend>) {
        let mut st = self.state.write();
        if st.closed {
            return;
        }
        st.backends.push(backend);
    }

    /// Registers a callback for real-time Live Tail updates and returns a `Subscription` guard.
    pub fn subscribe<F>(&self, f: F) -> Subscription
    where
        F: Fn(LiveUpdate) + Send + Sync + 'static,
    {
        let mut st = self.state.write();
        st.sub_next_id += 1;
        let id = st.sub_next_id;
        st.subs.insert(id, Arc::new(f));
        drop(st);
        Subscription {
            state: self.state.clone(),
            id,
            active: true,
        }
    }

    /// Launches a background thread that runs `prune_now` immediately and at `interval`.
    pub fn start_auto_prune(&self, interval: Duration) {
        let interval = if interval.is_zero() {
            Duration::from_secs(15 * 60)
        } else {
            interval
        };

        if self.state.read().closed {
            return;
        }

        let mut ap = self.auto_prune.lock();
        if ap.is_some() {
            return;
        }

        let stop = Arc::new((Mutex::new(false), Condvar::new()));
        let stop_bg = stop.clone();
        let state_bg = self.state.clone();

        let join = std::thread::Builder::new()
            .name("tc-eventlog-autoprune".to_string())
            .spawn(move || {
                let _ = prune_with_state(&state_bg);
                let (lock, cvar) = &*stop_bg;
                let mut stopped = lock.lock();
                while !*stopped {
                    let _ = cvar.wait_for(&mut stopped, interval);
                    if *stopped {
                        break;
                    }
                    drop(stopped);
                    let _ = prune_with_state(&state_bg);
                    stopped = lock.lock();
                }
            })
            .ok();

        if let Some(handle) = join {
            *ap = Some(AutoPruneHandle {
                stop,
                join: Some(handle),
            });
        }
    }

    /// Records a new `Entry` across all configured backends and notifies Live Tail subscribers.
    pub fn append(&self, entry: &Entry) -> Result<()> {
        let (backends, subs) = {
            let st = self.state.read();
            if st.closed || !st.enabled {
                return Ok(());
            }
            (
                st.backends.clone(),
                st.subs.values().cloned().collect::<Vec<_>>(),
            )
        };

        let mut owned = entry.clone();
        let now = Utc::now();
        if owned.created_at.is_none() {
            owned.created_at = Some(now);
        }
        if owned.updated_at.is_none() {
            owned.updated_at = owned.created_at;
        }

        let mut first_err: Option<EventLogError> = None;
        for b in &backends {
            if let Err(err) = b.append(&owned) {
                if first_err.is_none() {
                    first_err = Some(err);
                }
            }
        }

        if !subs.is_empty() {
            let ev = LiveUpdate {
                kind: LiveUpdateKind::Append,
                event_id: owned.id.clone(),
                entry: Some(owned),
                update: None,
                content: None,
            };
            for cb in subs {
                cb(ev.clone());
            }
        }

        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    /// Updates the playback/queue outcome of an existing `Entry` across all backends
    /// and broadcasts the transition to Live Tail subscribers.
    pub fn update_outcome(&self, id: &str, update: &OutcomeUpdate) -> Result<()> {
        if id.is_empty() {
            return Ok(());
        }

        let (backends, subs) = {
            let st = self.state.read();
            if st.closed || !st.enabled {
                return Ok(());
            }
            (
                st.backends.clone(),
                st.subs.values().cloned().collect::<Vec<_>>(),
            )
        };

        let mut owned = update.clone();
        if owned.updated_at.is_none() {
            owned.updated_at = Some(Utc::now());
        }

        let mut first_err: Option<EventLogError> = None;
        for b in &backends {
            if let Err(err) = b.update_outcome(id, &owned) {
                if first_err.is_none() {
                    first_err = Some(err);
                }
            }
        }

        if !subs.is_empty() {
            let ev = LiveUpdate {
                kind: LiveUpdateKind::Outcome,
                event_id: id.to_string(),
                entry: None,
                update: Some(owned),
                content: None,
            };
            for cb in subs {
                cb(ev.clone());
            }
        }

        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    /// Updates the raw text, translation, source language, and outcome detail of an existing `Entry`
    /// across all backends and broadcasts the update to Live Tail subscribers.
    pub fn update_content(&self, id: &str, update: &ContentUpdate) -> Result<()> {
        if id.is_empty() {
            return Ok(());
        }

        let (backends, subs) = {
            let st = self.state.read();
            if st.closed || !st.enabled {
                return Ok(());
            }
            (
                st.backends.clone(),
                st.subs.values().cloned().collect::<Vec<_>>(),
            )
        };

        if backends.is_empty() {
            return Ok(());
        }

        let mut owned = update.clone();
        if owned.updated_at.is_none() {
            owned.updated_at = Some(Utc::now());
        }

        backends[0].update_content(id, &owned)?;

        let mut secondary_err: Option<EventLogError> = None;
        for b in &backends[1..] {
            if let Err(err) = b.update_content(id, &owned) {
                if secondary_err.is_none() {
                    if matches!(err, EventLogError::EntryNotFound) {
                        secondary_err = Some(EventLogError::Other(format!(
                            "secondary backend update failed: {err}"
                        )));
                    } else {
                        secondary_err = Some(err);
                    }
                }
            }
        }

        if !subs.is_empty() {
            let entry_snap = backends[0].as_sqlite().and_then(|sq| sq.get_entry(id).ok());
            let ev = LiveUpdate {
                kind: LiveUpdateKind::Update,
                event_id: id.to_string(),
                entry: entry_snap,
                update: None,
                content: Some(owned),
            };
            for cb in subs {
                cb(ev.clone());
            }
        }

        match secondary_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }

    /// Executes a filtered search against the primary queryable backend, applying the active retention policy.
    pub fn query(&self, filter: &QueryFilter) -> Result<QueryResult> {
        let (primary, policy) = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Ok(QueryResult::default());
            }
            (st.backends[0].clone(), st.policy)
        };

        let mut effective = filter.clone();
        if effective.retention.chat_retention_days == 0
            && effective.retention.event_retention_days == 0
        {
            let custom_now = effective.retention.now;
            effective.retention = policy;
            if custom_now.is_some() {
                effective.retention.now = custom_now;
            }
        }

        primary.query(&effective)
    }

    /// Computes aggregated stream event and monetization metrics across all rows matching `filter`.
    pub fn summarize(&self, filter: &QueryFilter) -> Result<QuerySummary> {
        let (primary, policy) = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Ok(QuerySummary::default());
            }
            (st.backends[0].clone(), st.policy)
        };

        let mut effective = filter.clone();
        if effective.retention.chat_retention_days == 0
            && effective.retention.event_retention_days == 0
        {
            let custom_now = effective.retention.now;
            effective.retention = policy;
            if custom_now.is_some() {
                effective.retention.now = custom_now;
            }
        }

        primary.summarize(&effective)
    }

    /// Starts a new `StreamSession` in the primary backend.
    pub fn start_session(
        &self,
        started_at: Option<DateTime<Utc>>,
        platform: &str,
        channel: &str,
    ) -> Result<StreamSession> {
        let primary = {
            let st = self.state.read();
            if st.closed || !st.enabled || st.backends.is_empty() {
                return Ok(StreamSession::default());
            }
            st.backends[0].clone()
        };
        primary.start_session(started_at, platform, channel)
    }

    /// Merges an active platform and channel into an open `StreamSession`.
    pub fn add_session_platform(
        &self,
        session_id: i64,
        platform: &str,
        channel: &str,
    ) -> Result<()> {
        let primary = {
            let st = self.state.read();
            if st.closed || !st.enabled || st.backends.is_empty() {
                return Ok(());
            }
            st.backends[0].clone()
        };
        primary.add_session_platform(session_id, platform, channel)
    }

    /// Clears `ended_at` on an existing `StreamSession` and merges platform and channel.
    pub fn resume_session(&self, session_id: i64, platform: &str, channel: &str) -> Result<()> {
        let primary = {
            let st = self.state.read();
            if st.closed || !st.enabled || st.backends.is_empty() {
                return Ok(());
            }
            st.backends[0].clone()
        };
        primary.resume_session(session_id, platform, channel)
    }

    /// Marks a `StreamSession` as ended at `ended_at`.
    pub fn end_session(&self, session_id: i64, ended_at: Option<DateTime<Utc>>) -> Result<()> {
        let primary = {
            let st = self.state.read();
            if st.closed || !st.enabled || st.backends.is_empty() {
                return Ok(());
            }
            st.backends[0].clone()
        };
        primary.end_session(session_id, ended_at)
    }

    /// Returns the most recent stream sessions ordered newest-first.
    pub fn list_sessions(&self, limit: usize) -> Result<Vec<StreamSession>> {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Ok(Vec::new());
            }
            st.backends[0].clone()
        };
        primary.list_sessions(limit)
    }

    /// Queries the primary backend for the most recent session and the timestamp of its last activity.
    pub fn latest_session_last_active(
        &self,
    ) -> Result<(Option<StreamSession>, Option<DateTime<Utc>>)> {
        let primary = {
            let st = self.state.read();
            if st.closed || !st.enabled || st.backends.is_empty() {
                return Ok((None, None));
            }
            st.backends[0].clone()
        };
        primary.latest_session_last_active()
    }

    /// Returns the sorted list of distinct channel names recorded in the primary backend.
    pub fn distinct_channels(&self, platform: &str) -> Result<Vec<String>> {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Ok(Vec::new());
            }
            st.backends[0].clone()
        };
        primary.distinct_channels(platform)
    }

    /// Inspects the primary SQLite backend for a schema downgrade (`user_version > CURRENT_SCHEMA_VERSION`).
    pub fn check_schema_regression(&self) -> SchemaRegression {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return SchemaRegression {
                    saved_version: 0,
                    supported_version: CURRENT_SCHEMA_VERSION,
                    candidate: None,
                    regressed: false,
                };
            }
            st.backends[0].clone()
        };

        if let Some(sq) = primary.as_sqlite() {
            sq.check_schema_regression()
        } else {
            SchemaRegression {
                saved_version: 0,
                supported_version: CURRENT_SCHEMA_VERSION,
                candidate: None,
                regressed: false,
            }
        }
    }

    /// Returns all versioned schema backups from the primary SQLite backend, sorted newest-first.
    pub fn list_backup_infos(&self) -> Result<Vec<DbBackupInfo>> {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Ok(Vec::new());
            }
            st.backends[0].clone()
        };
        if let Some(sq) = primary.as_sqlite() {
            sq.list_backup_infos()
        } else {
            Ok(Vec::new())
        }
    }

    /// Restores a versioned schema backup on the primary SQLite backend in place.
    pub fn restore_backup(&self, backup_path: &str) -> Result<()> {
        let (primary, guard) = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Err(EventLogError::Other("no active event log backend".into()));
            }
            (st.backends[0].clone(), st.replace_guard.clone())
        };

        let Some(sq) = primary.as_sqlite() else {
            return Err(EventLogError::Other(
                "primary backend does not support file backup restore".into(),
            ));
        };

        let run = || sq.restore_backup(backup_path);
        match guard {
            Some(g) => g(&run)?,
            None => run()?,
        }
        self.notify_reset();
        Ok(())
    }

    /// Snapshots the current database and replaces it with `db_bytes` on the primary SQLite backend.
    pub fn restore_from_bytes(&self, db_bytes: &[u8]) -> Result<()> {
        let (primary, guard) = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Err(EventLogError::Other("no active event log backend".into()));
            }
            (st.backends[0].clone(), st.replace_guard.clone())
        };

        let Some(sq) = primary.as_sqlite() else {
            return Err(EventLogError::Other(
                "primary backend does not support database byte restore".into(),
            ));
        };

        let run = || sq.restore_from_bytes(db_bytes);
        match guard {
            Some(g) => g(&run)?,
            None => run()?,
        }
        self.notify_reset();
        Ok(())
    }

    /// Returns the on-disk size in bytes of the primary SQLite database (or 0 if unavailable).
    pub fn db_file_size(&self) -> u64 {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return 0;
            }
            st.backends[0].clone()
        };
        primary.as_sqlite().map_or(0, SqliteBackend::db_file_size)
    }

    /// Checkpoints WAL frames and writes a consistent copy of the primary SQLite database into `w`.
    pub fn write_snapshot(&self, w: &mut dyn Write) -> Result<()> {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Err(EventLogError::Other("no active event log backend".into()));
            }
            st.backends[0].clone()
        };
        let Some(sq) = primary.as_sqlite() else {
            return Err(EventLogError::Other(
                "primary backend does not support database snapshots".into(),
            ));
        };
        sq.write_snapshot(w)
    }

    /// Coalesces fragmented historical STT rows on the primary SQLite backend,
    /// creating a self-contained backup first when `dry_run` is false and rows will be removed.
    pub fn compact_historical_stt(&self, dry_run: bool) -> Result<SttCompactResult> {
        self.compact_historical_stt_up_to(dry_run, 0)
    }

    /// Coalesces fragmented historical STT rows up to `max_created_at_ms` (> 0)
    /// on the primary SQLite backend.
    pub fn compact_historical_stt_up_to(
        &self,
        dry_run: bool,
        max_created_at_ms: i64,
    ) -> Result<SttCompactResult> {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Err(EventLogError::Other("no active event log backend".into()));
            }
            st.backends[0].clone()
        };

        let Some(sq) = primary.as_sqlite() else {
            return Err(EventLogError::Other(
                "primary backend does not support historical STT compaction".into(),
            ));
        };

        let res = sq.compact_historical_stt_up_to(dry_run, max_created_at_ms)?;
        if !dry_run && res.rows_removed > 0 {
            self.notify_reset();
        }
        Ok(res)
    }

    /// Reports whether historical STT compaction has completed on the primary SQLite backend.
    pub fn is_stt_compacted(&self) -> bool {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return false;
            }
            st.backends[0].clone()
        };
        primary
            .as_sqlite()
            .and_then(|sq| sq.is_stt_compacted().ok())
            .unwrap_or(false)
    }

    /// Marks historical STT compaction as completed in the primary SQLite backend's metadata.
    pub fn mark_stt_compacted(&self) -> Result<()> {
        let primary = {
            let st = self.state.read();
            if st.closed || st.backends.is_empty() {
                return Err(EventLogError::Other("no active event log backend".into()));
            }
            st.backends[0].clone()
        };
        if let Some(sq) = primary.as_sqlite() {
            sq.mark_stt_compacted()
        } else {
            Ok(())
        }
    }

    /// Broadcasts `LiveUpdateKind::Reset` to all subscribers even when capture is disabled.
    pub fn notify_reset(&self) {
        let subs = {
            let st = self.state.read();
            if st.closed {
                return;
            }
            st.subs.values().cloned().collect::<Vec<_>>()
        };
        if subs.is_empty() {
            return;
        }
        let ev = LiveUpdate {
            kind: LiveUpdateKind::Reset,
            entry: None,
            event_id: String::new(),
            update: None,
            content: None,
        };
        for cb in subs {
            cb(ev.clone());
        }
    }

    /// Executes retention pruning across all backends using the current `RetentionPolicy`.
    pub fn prune_now(&self) -> Result<i64> {
        prune_with_state(&self.state)
    }

    /// Stops background pruning and closes all registered backends.
    pub fn close(&self) -> Result<()> {
        let backends = {
            let mut st = self.state.write();
            if st.closed {
                return Ok(());
            }
            st.closed = true;
            st.subs.clear();
            std::mem::take(&mut st.backends)
        };

        if let Some(mut ap) = self.auto_prune.lock().take() {
            ap.shutdown();
        }

        let mut first_err: Option<EventLogError> = None;
        for b in &backends {
            if let Err(err) = b.close() {
                if first_err.is_none() {
                    first_err = Some(err);
                }
            }
        }
        match first_err {
            Some(e) => Err(e),
            None => Ok(()),
        }
    }
}

impl Drop for Manager {
    fn drop(&mut self) {
        if let Some(mut ap) = self.auto_prune.get_mut().take() {
            ap.shutdown();
        }
    }
}

fn prune_with_state(state: &Arc<RwLock<ManagerState>>) -> Result<i64> {
    let (backends, policy) = {
        let st = state.read();
        if st.closed {
            return Ok(0);
        }
        (st.backends.clone(), st.policy)
    };

    let mut total_deleted: i64 = 0;
    let mut first_err: Option<EventLogError> = None;
    for b in &backends {
        match b.prune(policy) {
            Ok(n) => total_deleted += n,
            Err(err) => {
                if first_err.is_none() {
                    first_err = Some(err);
                }
            }
        }
    }
    match first_err {
        Some(e) => Err(e),
        None => Ok(total_deleted),
    }
}
