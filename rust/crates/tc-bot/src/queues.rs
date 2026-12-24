//! Named execution queues supporting blocking (sequential) and concurrent workers,
//! pause/resume, generation-guarded clearing, and live queue statistics.
//!
//! Ported from Go `internal/bot/queues.go`.

use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::atomic::{AtomicI32, AtomicUsize, Ordering};
use std::sync::Arc;

use parking_lot::{Mutex, RwLock};
use serde::{Deserialize, Serialize};
use tc_config::BotQueueDef;
use tokio::sync::{mpsc, watch, Notify};

/// Summarizes runtime activity for a named bot execution queue.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct QueueStat {
    pub id: String,
    pub name: String,
    pub blocking: bool,
    pub pending: usize,
    pub running: i32,
}

pub(crate) type QueueJobFuture = Pin<Box<dyn Future<Output = ()> + Send + 'static>>;
pub(crate) type QueueJobFn =
    Box<dyn FnOnce(watch::Receiver<bool>) -> QueueJobFuture + Send + 'static>;

struct ExecQueueState {
    name: String,
    max_pending: usize,
    gen: u64,
    paused: bool,
    cancel_tx: watch::Sender<bool>,
    closed: bool,
}

struct ExecQueue {
    id: String,
    blocking: bool,
    state: Mutex<ExecQueueState>,
    tx: mpsc::Sender<QueueJobFn>,
    pending: AtomicUsize,
    running: AtomicI32,
    unpause: Notify,
    stop_tx: watch::Sender<bool>,
}

impl ExecQueue {
    fn start(def: BotQueueDef) -> Arc<Self> {
        let cap = if def.max_pending <= 0 {
            64
        } else {
            def.max_pending as usize
        };
        let (tx, rx) = mpsc::channel(cap);
        let (cancel_tx, _) = watch::channel(false);
        let (stop_tx, stop_rx) = watch::channel(false);
        let q = Arc::new(Self {
            id: def.id,
            blocking: def.blocking,
            state: Mutex::new(ExecQueueState {
                name: def.name,
                max_pending: cap,
                gen: 0,
                paused: false,
                cancel_tx,
                closed: false,
            }),
            tx,
            pending: AtomicUsize::new(0),
            running: AtomicI32::new(0),
            unpause: Notify::new(),
            stop_tx,
        });

        let worker = Arc::clone(&q);
        tokio::spawn(async move {
            worker.run_loop(rx, stop_rx).await;
        });
        q
    }

    async fn wait_unpaused(
        &self,
        mut stop_rx: watch::Receiver<bool>,
        expected_gen: Option<u64>,
    ) -> bool {
        loop {
            let (paused, cur_gen, closed) = {
                let st = self.state.lock();
                (st.paused, st.gen, st.closed)
            };
            if closed || *stop_rx.borrow() {
                return false;
            }
            if let Some(g) = expected_gen {
                if cur_gen != g {
                    return false;
                }
            }
            if !paused {
                return true;
            }
            let notified = self.unpause.notified();
            tokio::select! {
                _ = notified => {}
                _ = stop_rx.changed() => {
                    if *stop_rx.borrow() {
                        return false;
                    }
                }
            }
        }
    }

    async fn run_loop(
        self: Arc<Self>,
        mut rx: mpsc::Receiver<QueueJobFn>,
        mut stop_rx: watch::Receiver<bool>,
    ) {
        loop {
            if !self.wait_unpaused(stop_rx.clone(), None).await {
                return;
            }

            let job = tokio::select! {
                biased;
                _ = stop_rx.changed() => {
                    if *stop_rx.borrow() {
                        return;
                    }
                    continue;
                }
                maybe_job = rx.recv() => {
                    match maybe_job {
                        Some(j) => j,
                        None => return,
                    }
                }
            };
            self.pending.fetch_sub(1, Ordering::SeqCst);

            let (dequeued_gen, cancel_rx) = {
                let st = self.state.lock();
                (st.gen, st.cancel_tx.subscribe())
            };

            if !self
                .wait_unpaused(stop_rx.clone(), Some(dequeued_gen))
                .await
            {
                // Either stopped or cleared while paused.
                if *stop_rx.borrow() || self.state.lock().closed {
                    return;
                }
                continue;
            }

            let (aborted, active_cancel_rx) = {
                let st = self.state.lock();
                (
                    st.gen != dequeued_gen || st.closed,
                    st.cancel_tx.subscribe(),
                )
            };
            if aborted || *cancel_rx.borrow() || *active_cancel_rx.borrow() {
                continue;
            }

            let fut = job(active_cancel_rx);
            if self.blocking {
                self.running.fetch_add(1, Ordering::SeqCst);
                fut.await;
                self.running.fetch_sub(1, Ordering::SeqCst);
            } else {
                let q = Arc::clone(&self);
                q.running.fetch_add(1, Ordering::SeqCst);
                tokio::spawn(async move {
                    fut.await;
                    q.running.fetch_sub(1, Ordering::SeqCst);
                });
            }
        }
    }

    fn enqueue(&self, job: QueueJobFn) -> bool {
        {
            let st = self.state.lock();
            if st.closed {
                return false;
            }
        }
        if self.tx.try_send(job).is_ok() {
            self.pending.fetch_add(1, Ordering::SeqCst);
            true
        } else {
            false
        }
    }

    fn clear(&self) {
        let mut st = self.state.lock();
        let _ = st.cancel_tx.send(true);
        st.gen = st.gen.wrapping_add(1);
        let (new_tx, _) = watch::channel(false);
        st.cancel_tx = new_tx;
        // Wake worker so it can drop any paused job matching the old generation.
        self.unpause.notify_waiters();
    }

    fn pause(&self) {
        let mut st = self.state.lock();
        st.paused = true;
    }

    fn resume(&self, clear: bool) {
        if clear {
            self.clear();
        }
        let mut st = self.state.lock();
        if st.paused {
            st.paused = false;
            self.unpause.notify_waiters();
        }
    }

    fn close_queue(&self) {
        {
            let mut st = self.state.lock();
            st.closed = true;
            st.paused = false;
            let _ = st.cancel_tx.send(true);
        }
        let _ = self.stop_tx.send(true);
        self.unpause.notify_waiters();
    }

    fn stat(&self) -> QueueStat {
        let st = self.state.lock();
        QueueStat {
            id: self.id.clone(),
            name: st.name.clone(),
            blocking: self.blocking,
            pending: self.pending.load(Ordering::SeqCst),
            running: self.running.load(Ordering::SeqCst),
        }
    }
}

struct QueueManagerInner {
    queues: HashMap<String, Arc<ExecQueue>>,
    closed: bool,
}

pub(crate) struct QueueManager {
    inner: RwLock<QueueManagerInner>,
}

impl QueueManager {
    pub(crate) fn new(defs: &[BotQueueDef]) -> Self {
        let qm = Self {
            inner: RwLock::new(QueueManagerInner {
                queues: HashMap::new(),
                closed: false,
            }),
        };
        qm.sync(defs);
        qm
    }

    pub(crate) fn sync(&self, defs: &[BotQueueDef]) {
        let mut inner = self.inner.write();
        if inner.closed {
            return;
        }
        let mut desired: HashMap<String, BotQueueDef> = HashMap::with_capacity(defs.len() + 2);
        for d in defs {
            let mut id = d.id.trim().to_ascii_lowercase();
            if id.is_empty() {
                id = d.name.trim().to_ascii_lowercase();
            }
            if id.is_empty() {
                continue;
            }
            let mut copy = d.clone();
            copy.id = id.clone();
            if copy.max_pending <= 0 {
                copy.max_pending = 64;
            }
            desired.insert(id, copy);
        }
        desired
            .entry("default".to_string())
            .or_insert_with(|| BotQueueDef {
                id: "default".into(),
                name: "Default (Blocking)".into(),
                blocking: true,
                max_pending: 64,
            });
        desired
            .entry("concurrent".to_string())
            .or_insert_with(|| BotQueueDef {
                id: "concurrent".into(),
                name: "Concurrent (Instant)".into(),
                blocking: false,
                max_pending: 128,
            });

        let to_remove: Vec<String> = inner
            .queues
            .iter()
            .filter(|(id, q)| match desired.get(*id) {
                None => true,
                Some(want) => q.blocking != want.blocking,
            })
            .map(|(id, _)| id.clone())
            .collect();
        for id in to_remove {
            if let Some(q) = inner.queues.remove(&id) {
                q.close_queue();
            }
        }

        for (id, want) in desired {
            if let Some(q) = inner.queues.get(&id) {
                let mut st = q.state.lock();
                st.name = want.name;
                st.max_pending = want.max_pending.max(1) as usize;
                continue;
            }
            inner.queues.insert(id, ExecQueue::start(want));
        }
    }

    pub(crate) fn enqueue(&self, queue_id: &str, job: QueueJobFn) -> bool {
        let target = {
            let s = queue_id.trim().to_ascii_lowercase();
            if s.is_empty() {
                "default".to_string()
            } else {
                s
            }
        };
        let q = {
            let inner = self.inner.read();
            if inner.closed {
                return false;
            }
            inner
                .queues
                .get(&target)
                .or_else(|| inner.queues.get("default"))
                .cloned()
        };
        match q {
            Some(queue) => queue.enqueue(job),
            None => false,
        }
    }

    pub(crate) fn clear_queues(&self) {
        let queues: Vec<Arc<ExecQueue>> = self.inner.read().queues.values().cloned().collect();
        for q in queues {
            q.clear();
        }
    }

    fn find_queue(&self, name_or_id: &str) -> Option<Arc<ExecQueue>> {
        let target = {
            let s = name_or_id.trim().to_ascii_lowercase();
            if s.is_empty() {
                "default".to_string()
            } else {
                s
            }
        };
        let inner = self.inner.read();
        if inner.closed {
            return None;
        }
        if let Some(q) = inner.queues.get(&target) {
            return Some(Arc::clone(q));
        }
        for q in inner.queues.values() {
            let name_match = q.state.lock().name.trim().eq_ignore_ascii_case(&target);
            if name_match {
                return Some(Arc::clone(q));
            }
        }
        None
    }

    pub(crate) fn pause_queue(&self, name_or_id: &str) -> bool {
        match self.find_queue(name_or_id) {
            Some(q) => {
                q.pause();
                true
            }
            None => false,
        }
    }

    pub(crate) fn resume_queue(&self, name_or_id: &str, clear: bool) -> bool {
        match self.find_queue(name_or_id) {
            Some(q) => {
                q.resume(clear);
                true
            }
            None => false,
        }
    }

    pub(crate) fn pause_all_queues(&self) {
        let queues: Vec<Arc<ExecQueue>> = self.inner.read().queues.values().cloned().collect();
        for q in queues {
            q.pause();
        }
    }

    pub(crate) fn resume_all_queues(&self, clear: bool) {
        let queues: Vec<Arc<ExecQueue>> = self.inner.read().queues.values().cloned().collect();
        for q in queues {
            q.resume(clear);
        }
    }

    pub(crate) fn stats(&self) -> Vec<QueueStat> {
        self.inner
            .read()
            .queues
            .values()
            .map(|q| q.stat())
            .collect()
    }

    pub(crate) fn close(&self) {
        let queues = {
            let mut inner = self.inner.write();
            if inner.closed {
                return;
            }
            inner.closed = true;
            std::mem::take(&mut inner.queues)
        };
        for q in queues.into_values() {
            q.close_queue();
        }
    }
}
