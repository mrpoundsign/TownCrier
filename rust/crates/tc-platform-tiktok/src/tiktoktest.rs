//! Local in-memory `LiveTracker` test harness for testing TikTok connectors without
//! dialing live TikTok or EulerStream endpoints.
//!
//! Ported from Go `pkg/platform/tiktok/tiktoktest`.

use std::collections::{HashMap, HashSet};
use std::sync::Arc;

use async_trait::async_trait;
use parking_lot::Mutex;
use tokio::sync::mpsc;

use crate::connector::{normalize_username, Connector, EventStream, LiveTracker, StreamCloseFn};
use crate::error::TikTokError;
use crate::events::TikTokEvent;

struct MockStream {
    tx: Mutex<Option<mpsc::Sender<TikTokEvent>>>,
}

impl MockStream {
    fn send(&self, ev: TikTokEvent) -> bool {
        let guard = self.tx.lock();
        guard.as_ref().is_some_and(|tx| tx.try_send(ev).is_ok())
    }

    fn close(&self) {
        // Dropping the sender closes the corresponding receiver immediately.
        let _ = self.tx.lock().take();
    }
}

#[derive(Default)]
struct ServerState {
    closed: bool,
    live_users: HashSet<String>,
    streams: HashMap<String, Vec<Arc<MockStream>>>,
}

/// Local in-memory TikTok `LiveTracker` test server with deterministic live/offline state
/// and synthetic event injection.
#[derive(Clone, Default)]
pub struct Server {
    state: Arc<Mutex<ServerState>>,
}

impl Server {
    /// Creates a new local TikTok test server with all users initially offline.
    pub fn new() -> Self {
        Self::default()
    }

    /// Closes all active event streams created by this test server.
    pub fn close(&self) {
        let to_close: Vec<Arc<MockStream>> = {
            let mut st = self.state.lock();
            if st.closed {
                return;
            }
            st.closed = true;
            st.streams
                .drain()
                .flat_map(|(_, list)| list.into_iter())
                .collect()
        };
        for stream in to_close {
            stream.close();
        }
    }

    /// Wires a `Connector` to use this local test server.
    pub fn bind(&self, conn: &Connector) {
        conn.set_live_tracker(Some(Arc::new(self.clone())));
    }

    /// Marks `username` as live or offline for `check_live_user` and `track_user` calls.
    pub fn set_live(&self, username: &str, live: bool) {
        let clean = normalize_username(username);
        if clean.is_empty() {
            return;
        }
        let to_close = {
            let mut st = self.state.lock();
            if live {
                st.live_users.insert(clean);
                Vec::new()
            } else {
                st.live_users.remove(&clean);
                st.streams.remove(&clean).unwrap_or_default()
            }
        };
        for stream in to_close {
            stream.close();
        }
    }

    /// Reports whether `username` is currently marked live on this test server.
    pub fn is_live(&self, username: &str) -> bool {
        let clean = normalize_username(username);
        self.state.lock().live_users.contains(&clean)
    }

    /// Delivers `ev` to all active tracked streams for `username`, returning `true` if at
    /// least one stream received it.
    pub fn send_event(&self, username: &str, ev: TikTokEvent) -> bool {
        let clean = normalize_username(username);
        let list: Vec<Arc<MockStream>> = self
            .state
            .lock()
            .streams
            .get(&clean)
            .cloned()
            .unwrap_or_default();

        let mut delivered = false;
        for stream in list {
            if stream.send(ev.clone()) {
                delivered = true;
            }
        }
        delivered
    }
}

#[async_trait]
impl LiveTracker for Server {
    async fn check_live_user(&self, username: &str) -> Result<bool, TikTokError> {
        Ok(self.is_live(username))
    }

    async fn track_user(
        &self,
        username: &str,
    ) -> Result<(EventStream, StreamCloseFn), TikTokError> {
        let clean = normalize_username(username);
        let mut st = self.state.lock();
        if st.closed || !st.live_users.contains(&clean) {
            return Err(TikTokError::StreamNotLive);
        }
        let (tx, rx) = mpsc::channel(32);
        let stream = Arc::new(MockStream {
            tx: Mutex::new(Some(tx)),
        });
        st.streams
            .entry(clean)
            .or_default()
            .push(Arc::clone(&stream));
        let close_fn: StreamCloseFn = Box::new(move || {
            stream.close();
        });
        Ok((rx, close_fn))
    }
}
