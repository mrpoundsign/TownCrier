//! Live TikTok stream like counter & per-viewer burst coalescer.
//!
//! Ported from Go `internal/app/tiktok_likes.go`.

use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::Utc;
use parking_lot::Mutex;
use tc_chat::{normalize_hex_color, Event, EventKind};
use tc_eventlog::Entry;

pub const DEFAULT_TIKTOK_LIKE_DEBOUNCE: Duration = Duration::from_secs(4);
pub const DEFAULT_TIKTOK_LIKE_MAX_HOLD: Duration = Duration::from_secs(8);

pub type TotalChangedFn = Arc<dyn Fn(&str, i32) + Send + Sync>;
pub type FeedEntryFn = Arc<dyn Fn(Entry) + Send + Sync>;

struct PendingLikeBurst {
    channel: String,
    user_id: String,
    user_name: String,
    display_name: String,
    avatar_url: String,
    user_color: String,
    roles: Vec<String>,
    count: i32,
    total_likes: i32,
    first_at: Instant,
    generation: u64,
}

struct TrackerState {
    channel: String,
    total_likes: i32,
    closed: bool,
    pending: HashMap<String, PendingLikeBurst>,
    next_gen: u64,
}

/// Formats the display text for a coalesced TikTok like burst.
pub fn format_tiktok_like_text(count: i32) -> String {
    if count <= 1 {
        "Liked the stream".to_string()
    } else {
        format!("Liked the stream (×{count})")
    }
}

/// Maintains live TikTok stream total likes and coalesces rapid per-viewer tap bursts
/// into debounced ephemeral overlay entries without writing to SQLite or triggering TTS.
#[derive(Clone)]
pub struct TikTokLikeTracker {
    inner: Arc<TrackerInner>,
}

struct TrackerInner {
    debounce_ms: AtomicU64,
    max_hold_ms: AtomicU64,
    state: Mutex<TrackerState>,
    seq: AtomicU64,
    on_total_changed: Option<TotalChangedFn>,
    on_feed_entry: Option<FeedEntryFn>,
}

impl TikTokLikeTracker {
    pub fn new(
        debounce_window: Duration,
        max_hold_window: Duration,
        on_total_changed: Option<TotalChangedFn>,
        on_feed_entry: Option<FeedEntryFn>,
    ) -> Self {
        let deb = if debounce_window.is_zero() {
            DEFAULT_TIKTOK_LIKE_DEBOUNCE
        } else {
            debounce_window
        };
        let hold = if max_hold_window < deb {
            DEFAULT_TIKTOK_LIKE_MAX_HOLD.max(deb)
        } else {
            max_hold_window
        };
        Self {
            inner: Arc::new(TrackerInner {
                debounce_ms: AtomicU64::new(deb.as_millis().max(1) as u64),
                max_hold_ms: AtomicU64::new(hold.as_millis().max(1) as u64),
                state: Mutex::new(TrackerState {
                    channel: String::new(),
                    total_likes: 0,
                    closed: false,
                    pending: HashMap::new(),
                    next_gen: 0,
                }),
                seq: AtomicU64::new(0),
                on_total_changed,
                on_feed_entry,
            }),
        }
    }

    /// Initializes or refreshes the live room total like count on TikTok WebCast handshake.
    pub fn seed_room_likes(&self, channel: &str, total_likes: i32) {
        let clean_chan = channel.trim().trim_start_matches('@').to_string();
        let clean_total = total_likes.max(0);

        let (out_chan, out_total) = {
            let mut st = self.inner.state.lock();
            if st.closed {
                return;
            }
            if !st.channel.eq_ignore_ascii_case(&clean_chan) || clean_total < st.total_likes {
                st.pending.clear();
                st.channel = clean_chan;
                st.total_likes = clean_total;
            } else if clean_total > st.total_likes {
                st.total_likes = clean_total;
            }
            (st.channel.clone(), st.total_likes)
        };

        if let Some(cb) = &self.inner.on_total_changed {
            cb(&out_chan, out_total);
        }
    }

    /// Clears live TikTok likes state when the stream disconnects or goes offline.
    pub fn reset(&self) {
        let had_state = {
            let mut st = self.inner.state.lock();
            let had = !st.channel.is_empty() || st.total_likes != 0 || !st.pending.is_empty();
            st.pending.clear();
            st.channel.clear();
            st.total_likes = 0;
            had
        };
        if had_state {
            if let Some(cb) = &self.inner.on_total_changed {
                cb("", 0);
            }
        }
    }

    /// Returns the current active TikTok channel and live total like count.
    #[cfg(test)]
    pub(crate) fn set_windows(&self, debounce: Duration, max_hold: Duration) {
        let deb_ms = debounce.as_millis().max(1) as u64;
        let hold_ms = max_hold.max(debounce).as_millis().max(1) as u64;
        self.inner.debounce_ms.store(deb_ms, Ordering::SeqCst);
        self.inner.max_hold_ms.store(hold_ms, Ordering::SeqCst);
    }

    pub fn snapshot(&self) -> (String, i32) {
        let st = self.inner.state.lock();
        (st.channel.clone(), st.total_likes)
    }

    /// Updates the live total like count and, when `emit_feed` is true, debounces per-viewer bursts.
    pub fn record_like(&self, ev: &Event, emit_feed: bool) {
        let mut total_increased = false;
        let mut out_chan = String::new();
        let mut out_total = 0i32;
        let mut flushed_burst: Option<PendingLikeBurst> = None;
        let mut schedule_timer: Option<(String, u64, Duration)> = None;

        {
            let mut st = self.inner.state.lock();
            if st.closed {
                return;
            }
            let prev_chan = st.channel.clone();
            let prev_total = st.total_likes;
            let ev_chan = ev.channel.trim().trim_start_matches('@');
            if !ev_chan.is_empty() && st.channel.is_empty() {
                st.channel = ev_chan.to_string();
            }

            if (ev.unit_amount as i32) > st.total_likes {
                st.total_likes = ev.unit_amount as i32;
            } else if ev.count > 0 {
                st.total_likes = st.total_likes.saturating_add(ev.count);
            }

            if st.total_likes > prev_total || (st.channel != prev_chan && st.total_likes > 0) {
                total_increased = true;
                out_chan = st.channel.clone();
                out_total = st.total_likes;
            }

            if emit_feed && ev.count > 0 {
                let mut user_key = ev.user_id.trim().to_lowercase();
                if user_key.is_empty() {
                    user_key = ev.user_name.trim().to_lowercase();
                }
                if user_key.is_empty() {
                    user_key = ev.display_name.trim().to_lowercase();
                }
                if user_key.is_empty() {
                    user_key = "viewer".to_string();
                }

                let mut display_name = ev.display_name.trim().to_string();
                if display_name.is_empty() {
                    display_name = ev.user_name.trim().to_string();
                }
                if display_name.is_empty() {
                    display_name = "Viewer".to_string();
                }
                let mut user_name = ev.user_name.trim().to_string();
                if user_name.is_empty() {
                    user_name = display_name.clone();
                }

                let now = Instant::now();
                st.next_gen = st.next_gen.wrapping_add(1);
                let new_gen = st.next_gen;
                let total_likes_now = st.total_likes;
                let fallback_chan = st.channel.clone();

                if let Some(existing) = st.pending.get_mut(&user_key) {
                    existing.count = existing.count.saturating_add(ev.count);
                    existing.total_likes = total_likes_now;
                    if !ev_chan.is_empty() {
                        existing.channel = ev_chan.to_string();
                    }
                    if !user_name.is_empty() {
                        existing.user_name = user_name;
                    }
                    if !display_name.is_empty() {
                        existing.display_name = display_name;
                    }
                    if !ev.avatar_url.is_empty() {
                        existing.avatar_url = ev.avatar_url.clone();
                    }
                    if !ev.user_color.is_empty() {
                        existing.user_color = ev.user_color.clone();
                    }
                    if !ev.roles.is_empty() {
                        existing.roles = ev.roles.clone();
                    }
                    let elapsed = now.saturating_duration_since(existing.first_at);
                    let deb = Duration::from_millis(self.inner.debounce_ms.load(Ordering::Relaxed));
                    let hold =
                        Duration::from_millis(self.inner.max_hold_ms.load(Ordering::Relaxed));
                    if elapsed >= hold {
                        flushed_burst = st.pending.remove(&user_key);
                    } else {
                        let remaining = hold - elapsed;
                        let delay = deb.min(remaining);
                        existing.generation = new_gen;
                        schedule_timer = Some((user_key, new_gen, delay));
                    }
                } else {
                    let deb = Duration::from_millis(self.inner.debounce_ms.load(Ordering::Relaxed));
                    let hold =
                        Duration::from_millis(self.inner.max_hold_ms.load(Ordering::Relaxed));
                    let delay = deb.min(hold);
                    let burst = PendingLikeBurst {
                        channel: if ev_chan.is_empty() {
                            fallback_chan
                        } else {
                            ev_chan.to_string()
                        },
                        user_id: ev.user_id.trim().to_string(),
                        user_name,
                        display_name,
                        avatar_url: ev.avatar_url.trim().to_string(),
                        user_color: normalize_hex_color(&ev.user_color),
                        roles: ev.roles.clone(),
                        count: ev.count,
                        total_likes: total_likes_now,
                        first_at: now,
                        generation: new_gen,
                    };
                    st.pending.insert(user_key.clone(), burst);
                    schedule_timer = Some((user_key, new_gen, delay));
                }
            }
        }

        if total_increased {
            if let Some(cb) = &self.inner.on_total_changed {
                cb(&out_chan, out_total);
            }
        }
        if let Some(burst) = flushed_burst {
            if let Some(cb) = &self.inner.on_feed_entry {
                cb(self.build_entry(&burst));
            }
        }
        if let Some((user_key, target_gen, delay)) = schedule_timer {
            let weak = Arc::downgrade(&self.inner);
            std::thread::spawn(move || {
                std::thread::sleep(delay);
                let Some(inner) = weak.upgrade() else {
                    return;
                };
                let flushed = {
                    let mut st = inner.state.lock();
                    if st.closed {
                        return;
                    }
                    match st.pending.get(&user_key) {
                        Some(b) if b.generation == target_gen => st.pending.remove(&user_key),
                        _ => None,
                    }
                };
                if let Some(burst) = flushed {
                    let cb = inner.on_feed_entry.clone();
                    if let Some(cb) = cb {
                        let tracker = TikTokLikeTracker { inner };
                        cb(tracker.build_entry(&burst));
                    }
                }
            });
        }
    }

    fn build_entry(&self, b: &PendingLikeBurst) -> Entry {
        let now = Utc::now();
        let seq = self.inner.seq.fetch_add(1, Ordering::Relaxed) + 1;
        Entry {
            id: format!(
                "tt-like-feed-{}-{seq}",
                now.timestamp_nanos_opt().unwrap_or(0)
            ),
            created_at: Some(now),
            updated_at: Some(now),
            platform: "tiktok".to_string(),
            channel: b.channel.clone(),
            kind: EventKind::Like.as_str().to_string(),
            is_paid_or_event: false,
            user_id: b.user_id.clone(),
            user_name: b.user_name.clone(),
            display_name: b.display_name.clone(),
            avatar_url: b.avatar_url.clone(),
            user_color: b.user_color.clone(),
            roles: b.roles.clone(),
            raw_text: format_tiktok_like_text(b.count),
            amount: b.count as f64,
            unit_amount: b.total_likes as f64,
            currency: "likes".to_string(),
            count: b.count,
            ..Default::default()
        }
    }

    /// Cancels all pending debounce timers without emitting further entries.
    pub fn close(&self) {
        let mut st = self.inner.state.lock();
        st.closed = true;
        st.pending.clear();
    }
}
