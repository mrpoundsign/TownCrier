//! Session-aware chatter voice tracker with collision avoidance and soft reservation.
//!
//! Ported from Go `pkg/chat/voice_tracker.go`.

use std::collections::{HashMap, HashSet};

use parking_lot::Mutex;

use crate::gender::{
    canonical_voice_pool_key, make_chatter_key, normalize_chatter_handle,
    resolve_target_chatter_pool,
};
use crate::pronouns::PronounCache;

/// Configures session-aware chatter voice selection.
#[derive(Clone, Copy)]
pub struct ChatterVoiceSelectOptions<'a> {
    pub platform: &'a str,
    pub user_name: &'a str,
    pub display_name: &'a str,
    pub available_voices: &'a [&'a str],
    pub default_voice: &'a str,
    pub smart_gender: bool,
    pub unknown_policy: &'a str,
    pub pronouns: Option<&'a PronounCache>,
    pub reserved_voices: &'a [&'a str],
    pub commit: bool,
}

#[derive(Debug, Clone)]
struct ChatterVoiceAssignment {
    voice_id: String,
    last_used: u64,
}

#[derive(Default)]
struct VoiceTrackerState {
    seq: u64,
    assignments: HashMap<String, ChatterVoiceAssignment>,
}

/// Tracks active chatter-to-voice assignments within a streaming/listening session to avoid
/// assigning colliding voices to different active chatters while using each chatter's
/// deterministic FNV-1a hash as their preferred home slot.
#[derive(Default)]
pub struct ChatterVoiceTracker {
    state: Mutex<VoiceTrackerState>,
}

impl std::fmt::Debug for ChatterVoiceTracker {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ChatterVoiceTracker").finish()
    }
}

impl ChatterVoiceTracker {
    /// Creates a new session chatter voice tracker.
    pub fn new() -> Self {
        Self::default()
    }

    /// Clears all active session chatter voice assignments.
    pub fn reset(&self) {
        let mut st = self.state.lock();
        st.assignments.clear();
        st.seq = 0;
    }

    /// Pins `handle` on `platform` to `voice_id` for the active session.
    pub fn commit(&self, platform: &str, handle: &str, voice_id: &str) {
        let norm_handle = normalize_chatter_handle(handle, "");
        let voice = voice_id.trim();
        if norm_handle.is_empty() || voice.is_empty() {
            return;
        }
        let key = make_chatter_key(platform, &norm_handle);
        if key.is_empty() {
            return;
        }
        let mut st = self.state.lock();
        st.seq += 1;
        let seq = st.seq;
        st.assignments.insert(
            key,
            ChatterVoiceAssignment {
                voice_id: voice.to_string(),
                last_used: seq,
            },
        );
    }

    /// Resolves a chatter's voice using their deterministic FNV-1a hash as their preferred home
    /// slot, probing forward in the same gender pool when another active chatter has already
    /// claimed that voice (or when soft-reserving default/override voices). If the entire pool
    /// is saturated, selects the least-used / non-reserved / least-recently-used voice.
    pub fn select(&self, opts: &ChatterVoiceSelectOptions<'_>) -> String {
        let (chatter_key, pool, start_idx, fallback_voice) = resolve_target_chatter_pool(
            opts.platform,
            opts.user_name,
            opts.display_name,
            opts.available_voices,
            opts.default_voice,
            opts.smart_gender,
            opts.unknown_policy,
            opts.pronouns,
        );
        if pool.is_empty() {
            return fallback_voice;
        }
        if chatter_key.is_empty() {
            return pool[start_idx].clone();
        }

        let mut pool_by_canon: HashMap<String, String> = HashMap::with_capacity(pool.len());
        for v in &pool {
            let ck = canonical_voice_pool_key(v);
            if !ck.is_empty() {
                pool_by_canon.insert(ck, v.clone());
            }
        }

        let mut reserved_set: HashSet<String> = HashSet::with_capacity(opts.reserved_voices.len());
        for rv in opts.reserved_voices {
            let ck = canonical_voice_pool_key(rv);
            if !ck.is_empty() {
                reserved_set.insert(ck);
            }
        }

        let mut st = self.state.lock();

        // Keep existing pinned assignment if still valid in current target pool.
        if let Some(existing) = st.assignments.get(&chatter_key) {
            let ck = canonical_voice_pool_key(&existing.voice_id);
            if let Some(matched) = pool_by_canon.get(&ck).cloned() {
                if opts.commit {
                    st.seq += 1;
                    let seq = st.seq;
                    st.assignments.insert(
                        chatter_key,
                        ChatterVoiceAssignment {
                            voice_id: matched.clone(),
                            last_used: seq,
                        },
                    );
                }
                return matched;
            }
        }

        let mut active_counts: HashMap<String, usize> =
            HashMap::with_capacity(st.assignments.len());
        let mut active_last_used: HashMap<String, u64> =
            HashMap::with_capacity(st.assignments.len());
        for (k, a) in &st.assignments {
            if k == &chatter_key {
                continue;
            }
            let ck = canonical_voice_pool_key(&a.voice_id);
            if ck.is_empty() {
                continue;
            }
            *active_counts.entry(ck.clone()).or_insert(0) += 1;
            let entry = active_last_used.entry(ck).or_insert(0);
            if a.last_used > *entry {
                *entry = a.last_used;
            }
        }

        let n = pool.len();
        let mut chosen: Option<String> = None;

        // Pass 1: unclaimed and not soft-reserved.
        for step in 0..n {
            let cand = &pool[(start_idx + step) % n];
            let ck = canonical_voice_pool_key(cand);
            if active_counts.get(&ck).copied().unwrap_or(0) == 0 && !reserved_set.contains(&ck) {
                chosen = Some(cand.clone());
                break;
            }
        }

        // Pass 2: unclaimed (even if soft-reserved).
        if chosen.is_none() {
            for step in 0..n {
                let cand = &pool[(start_idx + step) % n];
                let ck = canonical_voice_pool_key(cand);
                if active_counts.get(&ck).copied().unwrap_or(0) == 0 {
                    chosen = Some(cand.clone());
                    break;
                }
            }
        }

        // Pass 3: pool saturated — pick least-used, preferring non-reserved, then LRU.
        let chosen = chosen.unwrap_or_else(|| {
            let start_ck = canonical_voice_pool_key(&pool[start_idx]);
            let mut best_idx = start_idx;
            let mut best_count = active_counts.get(&start_ck).copied().unwrap_or(0);
            let mut best_reserved = reserved_set.contains(&start_ck);
            let mut best_last_used = active_last_used.get(&start_ck).copied().unwrap_or(0);

            for step in 1..n {
                let idx = (start_idx + step) % n;
                let ck = canonical_voice_pool_key(&pool[idx]);
                let cnt = active_counts.get(&ck).copied().unwrap_or(0);
                let res = reserved_set.contains(&ck);
                let lu = active_last_used.get(&ck).copied().unwrap_or(0);

                let better = if cnt != best_count {
                    cnt < best_count
                } else if res != best_reserved {
                    !res
                } else {
                    lu < best_last_used
                };
                if better {
                    best_idx = idx;
                    best_count = cnt;
                    best_reserved = res;
                    best_last_used = lu;
                }
            }
            pool[best_idx].clone()
        });

        if opts.commit {
            st.seq += 1;
            let seq = st.seq;
            st.assignments.insert(
                chatter_key,
                ChatterVoiceAssignment {
                    voice_id: chosen.clone(),
                    last_used: seq,
                },
            );
        }
        chosen
    }
}
