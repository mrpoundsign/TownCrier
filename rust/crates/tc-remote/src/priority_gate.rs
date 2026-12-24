//! Coordinates GPU/Ollama access between high-priority real-time requests
//! (TTS, STT, live chat translation) and low-priority background LLM requests.
//!
//! Ported from Go `pkg/remote/priority_gate.go`.

use std::sync::Arc;

use parking_lot::Mutex;
use tokio::sync::{watch, Notify};

use crate::RemoteError;

struct GateState {
    high_active: usize,
    low_active: bool,
}

/// Priority gate where high-priority callers never block and low-priority callers
/// wait until zero high-priority requests are active, running strictly one-at-a-time.
#[derive(Clone)]
pub struct PriorityGate {
    state: Arc<Mutex<GateState>>,
    notify: Arc<Notify>,
}

impl Default for PriorityGate {
    fn default() -> Self {
        Self::new()
    }
}

impl PriorityGate {
    /// Creates a new idle [`PriorityGate`].
    pub fn new() -> Self {
        Self {
            state: Arc::new(Mutex::new(GateState {
                high_active: 0,
                low_active: false,
            })),
            notify: Arc::new(Notify::new()),
        }
    }

    /// Registers an active high-priority request immediately without blocking.
    /// Dropping the returned [`HighPermit`] releases the slot idempotently.
    pub fn acquire_high(&self) -> HighPermit {
        self.state.lock().high_active += 1;
        HighPermit {
            gate: self.clone(),
            released: false,
        }
    }

    /// Waits until no high-priority or other low-priority request is running,
    /// or until `cancel` transitions to `true` (or its sender is dropped).
    pub async fn acquire_low(
        &self,
        mut cancel: watch::Receiver<bool>,
    ) -> Result<LowPermit, RemoteError> {
        loop {
            if *cancel.borrow() {
                return Err(RemoteError::Canceled);
            }
            let notified = self.notify.notified();
            {
                let mut st = self.state.lock();
                if st.high_active == 0 && !st.low_active {
                    st.low_active = true;
                    return Ok(LowPermit {
                        gate: self.clone(),
                        released: false,
                    });
                }
            }
            tokio::select! {
                _ = notified => {}
                res = cancel.changed() => {
                    if res.is_err() || *cancel.borrow() {
                        return Err(RemoteError::Canceled);
                    }
                }
            }
        }
    }

    /// Waits unconditionally until no high-priority or other low-priority request is running.
    pub async fn acquire_low_unbounded(&self) -> LowPermit {
        loop {
            let notified = self.notify.notified();
            {
                let mut st = self.state.lock();
                if st.high_active == 0 && !st.low_active {
                    st.low_active = true;
                    return LowPermit {
                        gate: self.clone(),
                        released: false,
                    };
                }
            }
            notified.await;
        }
    }
}

/// RAII permit representing an active high-priority request.
pub struct HighPermit {
    gate: PriorityGate,
    released: bool,
}

impl std::fmt::Debug for HighPermit {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("HighPermit")
            .field("released", &self.released)
            .finish()
    }
}

impl Drop for HighPermit {
    fn drop(&mut self) {
        if self.released {
            return;
        }
        self.released = true;
        let should_notify = {
            let mut st = self.gate.state.lock();
            if st.high_active > 0 {
                st.high_active -= 1;
            }
            st.high_active == 0
        };
        if should_notify {
            self.gate.notify.notify_waiters();
        }
    }
}

/// RAII permit representing an active low-priority request.
pub struct LowPermit {
    gate: PriorityGate,
    released: bool,
}

impl std::fmt::Debug for LowPermit {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("LowPermit")
            .field("released", &self.released)
            .finish()
    }
}

impl Drop for LowPermit {
    fn drop(&mut self) {
        if self.released {
            return;
        }
        self.released = true;
        {
            let mut st = self.gate.state.lock();
            st.low_active = false;
        }
        self.gate.notify.notify_waiters();
    }
}
