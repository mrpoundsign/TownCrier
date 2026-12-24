//! TikTok gift metadata catalog and combo-streak debouncer (D33).
//!
//! Ported from Go `pkg/platform/tiktok/gifts.go`.

use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, Utc};
use parking_lot::{Mutex, RwLock};
use tc_chat::{EmoteSpan, Event, EventKind};
use tokio::task::JoinHandle;

use crate::events::GiftInfo;

pub const DEFAULT_GIFT_DEBOUNCE_WINDOW: Duration = Duration::from_secs(2);

/// Known fallback gift IDs and CDN icon URLs when room `GiftInfo` is unavailable.
pub const DEFAULT_HEART_ME_GIFT_ID: i64 = 7934;
pub const DEFAULT_HEART_ME_ICON_URL: &str =
    "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/d56945782445b0b8c8658ed44f894c7b~tplv-obj.webp";
pub const DEFAULT_ROSE_GIFT_ID: i64 = 5655;
pub const DEFAULT_ROSE_ICON_URL: &str =
    "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/eba3a9bb85c33e017f3648eaf88d7189~tplv-obj.webp";

/// Metadata and icon URL for a TikTok gift.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct GiftCatalogEntry {
    pub id: i64,
    pub name: String,
    pub diamonds: i32,
    pub image_url: String,
}

#[derive(Default)]
struct GiftCatalogInner {
    by_id: HashMap<i64, GiftCatalogEntry>,
    by_name: HashMap<String, GiftCatalogEntry>,
}

/// Thread-safe cache of TikTok gift definitions indexed by ID and case-insensitive name.
#[derive(Clone)]
pub struct GiftCatalog {
    inner: Arc<RwLock<GiftCatalogInner>>,
}

impl Default for GiftCatalog {
    fn default() -> Self {
        Self::new()
    }
}

impl GiftCatalog {
    /// Creates a `GiftCatalog` pre-populated with fallback entries for Heart Me and Rose.
    pub fn new() -> Self {
        let cat = Self {
            inner: Arc::new(RwLock::new(GiftCatalogInner::default())),
        };
        cat.register(GiftCatalogEntry {
            id: DEFAULT_HEART_ME_GIFT_ID,
            name: "Heart Me".to_string(),
            diamonds: 1,
            image_url: DEFAULT_HEART_ME_ICON_URL.to_string(),
        });
        cat.register(GiftCatalogEntry {
            id: DEFAULT_ROSE_GIFT_ID,
            name: "Rose".to_string(),
            diamonds: 1,
            image_url: DEFAULT_ROSE_ICON_URL.to_string(),
        });
        cat
    }

    /// Adds or updates a gift entry in the catalog.
    pub fn register(&self, mut entry: GiftCatalogEntry) {
        entry.name = entry.name.trim().to_string();
        entry.image_url = entry.image_url.trim().to_string();
        let mut inner = self.inner.write();
        if entry.id > 0 {
            inner.by_id.insert(entry.id, entry.clone());
        }
        if !entry.name.is_empty() {
            inner.by_name.insert(entry.name.to_lowercase(), entry);
        }
    }

    /// Loads all gifts from a room `GiftInfo` response.
    pub fn populate_from_gift_info(&self, info: &GiftInfo) {
        for g in &info.gifts {
            let mut img_url = first_non_empty_url(&g.icon.url_list);
            if img_url.is_empty() {
                img_url = first_non_empty_url(&g.image.url_list);
            }
            if g.id <= 0 && g.name.is_empty() {
                continue;
            }
            self.register(GiftCatalogEntry {
                id: g.id,
                name: g.name.clone(),
                diamonds: g.diamond_count,
                image_url: img_url,
            });
        }
    }

    /// Resolves a gift by ID first, then by case-insensitive name.
    pub fn lookup(&self, id: i64, name: &str) -> Option<GiftCatalogEntry> {
        let inner = self.inner.read();
        if id > 0 {
            if let Some(entry) = inner.by_id.get(&id) {
                return Some(entry.clone());
            }
        }
        let clean_name = name.trim().to_lowercase();
        if !clean_name.is_empty() {
            if let Some(entry) = inner.by_name.get(&clean_name) {
                return Some(entry.clone());
            }
        }
        None
    }

    /// Returns a deduplicated snapshot of all cataloged gifts sorted alphabetically by name.
    pub fn list(&self) -> Vec<GiftCatalogEntry> {
        let inner = self.inner.read();
        let mut out = Vec::with_capacity(inner.by_id.len().max(inner.by_name.len()));
        let mut seen_names = HashSet::with_capacity(inner.by_name.len());

        for entry in inner.by_id.values() {
            out.push(entry.clone());
            if !entry.name.is_empty() {
                seen_names.insert(entry.name.to_lowercase());
            }
        }
        for (lower_name, entry) in &inner.by_name {
            if !seen_names.contains(lower_name) {
                out.push(entry.clone());
            }
        }
        drop(inner);

        out.sort_by(|a, b| {
            a.name
                .to_lowercase()
                .cmp(&b.name.to_lowercase())
                .then_with(|| a.diamonds.cmp(&b.diamonds))
                .then_with(|| a.id.cmp(&b.id))
        });
        out
    }
}

pub(crate) fn first_non_empty_url(urls: &[String]) -> String {
    for u in urls {
        let trimmed = u.trim();
        if !trimmed.is_empty() {
            return trimmed.to_string();
        }
    }
    String::new()
}

/// Raw TikTok gift frame fed into `GiftDebouncer`.
#[derive(Debug, Clone, Default)]
pub struct GiftInput {
    pub message_id: String,
    pub user_id: String,
    pub user_name: String,
    pub display_name: String,
    pub avatar_url: String,
    pub roles: Vec<String>,
    pub fan_club_level: i32,
    pub gift_id: i64,
    pub gift_name: String,
    pub unit_diamonds: i32,
    pub repeat_count: i32,
    pub repeat_end: bool,
    pub is_streakable: bool,
    pub image_url: String,
    pub timestamp: Option<DateTime<Utc>>,
}

struct PendingStreak {
    input: GiftInput,
    generation: u64,
    timer: Option<JoinHandle<()>>,
}

struct DebouncerState {
    closed: bool,
    pending: HashMap<String, PendingStreak>,
    next_gen: u64,
}

/// Coalesces rapid TikTok gift combo streaks into a single announcement (D33).
#[derive(Clone)]
pub struct GiftDebouncer {
    window: Duration,
    on_emit: Arc<dyn Fn(Event) + Send + Sync>,
    state: Arc<Mutex<DebouncerState>>,
}

impl GiftDebouncer {
    /// Creates a new `GiftDebouncer` with the given sliding window and emit callback.
    pub fn new(window: Duration, on_emit: Arc<dyn Fn(Event) + Send + Sync>) -> Self {
        let window = if window.is_zero() {
            DEFAULT_GIFT_DEBOUNCE_WINDOW
        } else {
            window
        };
        Self {
            window,
            on_emit,
            state: Arc::new(Mutex::new(DebouncerState {
                closed: false,
                pending: HashMap::new(),
                next_gen: 1,
            })),
        }
    }

    /// Processes an incoming TikTok gift frame, emitting immediately or debouncing a streak.
    pub fn submit(&self, mut input: GiftInput) {
        if input.repeat_count <= 0 {
            input.repeat_count = 1;
        }
        if input.gift_name.is_empty() {
            input.gift_name = "Gift".to_string();
        }
        if input.timestamp.is_none() {
            input.timestamp = Some(Utc::now());
        }

        if !input.is_streakable {
            let ev = build_gift_chat_event(&input);
            (self.on_emit)(ev);
            return;
        }

        let user_key = if input.user_id.is_empty() {
            input.user_name.as_str()
        } else {
            input.user_id.as_str()
        };
        let streak_key = format!("{user_key}:{}", input.gift_id);

        let mut immediate_emit: Option<Event> = None;
        let mut timer_to_spawn: Option<u64> = None;

        {
            let mut state = self.state.lock();
            if state.closed {
                return;
            }

            let next_generation = state.next_gen;
            if let Some(existing) = state.pending.get_mut(&streak_key) {
                if input.repeat_count >= existing.input.repeat_count {
                    existing.input = input.clone();
                } else {
                    existing.input.repeat_end = input.repeat_end;
                }
                if let Some(handle) = existing.timer.take() {
                    handle.abort();
                }
                if input.repeat_end {
                    let final_input = existing.input.clone();
                    state.pending.remove(&streak_key);
                    immediate_emit = Some(build_gift_chat_event(&final_input));
                } else {
                    existing.generation = next_generation;
                    state.next_gen += 1;
                    timer_to_spawn = Some(next_generation);
                }
            } else if input.repeat_end {
                immediate_emit = Some(build_gift_chat_event(&input));
            } else {
                state.next_gen += 1;
                state.pending.insert(
                    streak_key.clone(),
                    PendingStreak {
                        input,
                        generation: next_generation,
                        timer: None,
                    },
                );
                timer_to_spawn = Some(next_generation);
            }

            if let Some(generation) = timer_to_spawn {
                let state_weak = Arc::downgrade(&self.state);
                let on_emit = Arc::clone(&self.on_emit);
                let key = streak_key.clone();
                let window = self.window;
                if let Ok(rt) = tokio::runtime::Handle::try_current() {
                    let handle = rt.spawn(async move {
                        tokio::time::sleep(window).await;
                        let Some(state_arc) = state_weak.upgrade() else {
                            return;
                        };
                        let ev_to_emit = {
                            let mut st = state_arc.lock();
                            if st.closed {
                                return;
                            }
                            let matches_gen = st
                                .pending
                                .get(&key)
                                .is_some_and(|ps| ps.generation == generation);
                            if !matches_gen {
                                return;
                            }
                            st.pending
                                .remove(&key)
                                .map(|ps| build_gift_chat_event(&ps.input))
                        };
                        if let Some(ev) = ev_to_emit {
                            on_emit(ev);
                        }
                    });
                    if let Some(ps) = state.pending.get_mut(&streak_key) {
                        ps.timer = Some(handle);
                    }
                }
            }
        }

        if let Some(ev) = immediate_emit {
            (self.on_emit)(ev);
        }
    }

    /// Cancels all active debounce timers without emitting further events.
    pub fn close(&self) {
        let mut state = self.state.lock();
        state.closed = true;
        for (_, mut ps) in state.pending.drain() {
            if let Some(handle) = ps.timer.take() {
                handle.abort();
            }
        }
    }
}

pub(crate) fn build_gift_chat_event(input: &GiftInput) -> Event {
    let count = input.repeat_count.max(1);
    let total_diamonds = f64::from(input.unit_diamonds) * f64::from(count);
    let ts = input.timestamp.unwrap_or_else(Utc::now);
    let msg_id = if input.message_id.is_empty() {
        format!(
            "tt-gift-{}-{}-{}",
            input.user_id,
            input.gift_id,
            ts.timestamp_nanos_opt().unwrap_or(0)
        )
    } else {
        input.message_id.clone()
    };

    let trimmed_img = input.image_url.trim();
    let emote_spans = if trimmed_img.is_empty() {
        Vec::new()
    } else {
        vec![EmoteSpan {
            start: 0,
            end: input.gift_name.chars().count(),
            id: input.gift_id.to_string(),
            name: input.gift_name.clone(),
            owner_id: String::new(),
            url: trimmed_img.to_string(),
            bits: 0,
            color: String::new(),
        }]
    };

    Event {
        id: msg_id,
        platform: "tiktok".to_string(),
        kind: EventKind::Gift,
        timestamp: ts,
        user_id: input.user_id.clone(),
        user_name: input.user_name.clone(),
        display_name: input.display_name.clone(),
        avatar_url: input.avatar_url.clone(),
        roles: input.roles.clone(),
        fan_club_level: input.fan_club_level,
        text: input.gift_name.clone(),
        item_name: input.gift_name.clone(),
        reward_title: input.gift_name.clone(),
        emote_spans,
        count,
        unit_amount: f64::from(input.unit_diamonds),
        amount: total_diamonds,
        currency: "Diamonds".to_string(),
        ..Event::default()
    }
}
