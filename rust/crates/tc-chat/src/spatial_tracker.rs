//! Front-hemisphere audience seat geometry and session-aware chatter spatial seat tracker.
//!
//! Ported from Go `pkg/chat/spatial_tracker.go`.

use std::collections::HashMap;

use parking_lot::Mutex;

use crate::gender::{make_chatter_key, normalize_chatter_handle};
use crate::unicode_cat::fnv32a;

/// Maximum number of chatter spatial seat assignments retained via LRU eviction.
pub const MAX_TRACKED_CHATTER_SEATS: usize = 2048;

/// Virtual front-hemisphere audience seat for a chatter.
#[derive(Debug, Clone, Copy, Default, PartialEq)]
pub struct AudienceSeat {
    pub index: usize,
    /// `0` = front, `1` = middle, `2` = back.
    pub row: usize,
    /// `-1.0` (stage left) .. `0.0` (center) .. `+1.0` (stage right).
    pub azimuth_norm: f32,
    pub elevation_deg: f32,
    pub distance_m: f32,
}

impl AudienceSeat {
    /// Converts the normalized seat into concrete front-audience 3D coordinates scaled by
    /// `stage_width_deg` (clamped to `[30, 90]`, defaulting to `70` when `<= 0`).
    pub fn position(&self, stage_width_deg: f32) -> (f32, f32, f32) {
        let width = if stage_width_deg <= 0.0 {
            70.0
        } else {
            stage_width_deg.clamp(30.0, 90.0)
        };
        (
            self.azimuth_norm * width,
            self.elevation_deg,
            self.distance_m,
        )
    }

    /// Converts the normalized seat into 3D coordinates scaled by `stage_width_deg` and
    /// `base_distance_m` (clamped to `[1.0, 6.0]`, defaulting to `2.5` when `<= 0`).
    pub fn position_at_distance(
        &self,
        stage_width_deg: f32,
        base_distance_m: f32,
    ) -> (f32, f32, f32) {
        let (az, el, d) = self.position(stage_width_deg);
        let base = if base_distance_m <= 0.0 {
            2.5
        } else {
            base_distance_m.clamp(1.0, 6.0)
        };
        let scaled = (d * (base / 2.5)).clamp(0.8, 8.0);
        (az, el, scaled)
    }

    /// Maps the normalized seat into an audience sub-sector centered around `center_pan`
    /// (`-1..=+1`) with the specified `sector_half_width_deg`.
    pub fn position_in_sector(
        &self,
        center_pan: f32,
        sector_half_width_deg: f32,
    ) -> (f32, f32, f32) {
        let pan = center_pan.clamp(-1.0, 1.0);
        let half = if sector_half_width_deg <= 0.0 {
            35.0
        } else {
            sector_half_width_deg.min(90.0)
        };
        let az = (pan * 60.0 + self.azimuth_norm * half).clamp(-90.0, 90.0);
        (az, self.elevation_deg, self.distance_m)
    }
}

/// Returns 27 staggered front-facing seats across 3 audience rows.
pub fn default_audience_seats() -> Vec<AudienceSeat> {
    struct RowSpec {
        count: usize,
        max_norm: f32,
        elev_deg: f32,
        dist_m: f32,
    }
    let rows = [
        RowSpec {
            count: 7,
            max_norm: 0.85,
            elev_deg: -6.0,
            dist_m: 1.60,
        },
        RowSpec {
            count: 9,
            max_norm: 0.95,
            elev_deg: 4.0,
            dist_m: 2.50,
        },
        RowSpec {
            count: 11,
            max_norm: 1.00,
            elev_deg: 14.0,
            dist_m: 3.60,
        },
    ];

    let total: usize = rows.iter().map(|r| r.count).sum();
    let mut seats = Vec::with_capacity(total);
    let mut idx = 0usize;
    for (row_idx, r) in rows.iter().enumerate() {
        for col in 0..r.count {
            let norm = if r.count > 1 {
                let t = (col as f32) / ((r.count - 1) as f32) * 2.0 - 1.0;
                t * r.max_norm
            } else {
                0.0
            };
            seats.push(AudienceSeat {
                index: idx,
                row: row_idx,
                azimuth_norm: norm,
                elevation_deg: r.elev_deg,
                distance_m: r.dist_m,
            });
            idx += 1;
        }
    }
    seats
}

/// Configures session-aware chatter audience seat selection.
#[derive(Debug, Clone, Copy, Default)]
pub struct ChatterSpatialSelectOptions<'a> {
    pub platform: &'a str,
    pub user_name: &'a str,
    pub display_name: &'a str,
    pub commit: bool,
}

#[derive(Debug, Clone, Copy)]
struct ChatterSeatAssignment {
    seat_index: usize,
    last_used: u64,
}

struct SpatialState {
    seats: Vec<AudienceSeat>,
    seq: u64,
    assignments: HashMap<String, ChatterSeatAssignment>,
}

/// Assigns each chatter a deterministic home seat in the front audience while probing away
/// from collisions among active session chatters.
pub struct ChatterSpatialTracker {
    state: Mutex<SpatialState>,
}

impl std::fmt::Debug for ChatterSpatialTracker {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ChatterSpatialTracker").finish()
    }
}

impl Default for ChatterSpatialTracker {
    fn default() -> Self {
        Self::new()
    }
}

impl ChatterSpatialTracker {
    /// Creates a new session chatter spatial seat tracker.
    pub fn new() -> Self {
        Self {
            state: Mutex::new(SpatialState {
                seats: default_audience_seats(),
                seq: 0,
                assignments: HashMap::new(),
            }),
        }
    }

    /// Clears all active session chatter seat assignments.
    pub fn reset(&self) {
        let mut st = self.state.lock();
        st.assignments.clear();
        st.seq = 0;
    }

    /// Pins `handle` on `platform` to `seat_index` for the active session.
    pub fn commit(&self, platform: &str, handle: &str, seat_index: usize) {
        let norm_handle = normalize_chatter_handle(handle, "");
        let key = make_chatter_key(platform, &norm_handle);
        if key.is_empty() {
            return;
        }
        let mut st = self.state.lock();
        if st.seats.is_empty() {
            st.seats = default_audience_seats();
        }
        if seat_index >= st.seats.len() {
            return;
        }
        set_assignment_locked(&mut st, key, seat_index);
    }

    /// Resolves a chatter's audience seat using a salted FNV-1a hash as their preferred home
    /// seat, probing forward for an unclaimed seat when occupied, or choosing the least-used
    /// / least-recently-used seat once all seats are occupied.
    pub fn select(&self, opts: &ChatterSpatialSelectOptions<'_>) -> AudienceSeat {
        let norm_handle = normalize_chatter_handle(opts.user_name, opts.display_name);
        let chatter_key = make_chatter_key(opts.platform, &norm_handle);

        let mut st = self.state.lock();
        if st.seats.is_empty() {
            st.seats = default_audience_seats();
        }
        let n = st.seats.len();
        if chatter_key.is_empty() {
            return st.seats[0];
        }

        if let Some(&existing) = st.assignments.get(&chatter_key) {
            if existing.seat_index < n {
                if opts.commit {
                    set_assignment_locked(&mut st, chatter_key, existing.seat_index);
                }
                return st.seats[existing.seat_index];
            }
        }

        let start_idx = (hash_spatial_key(&chatter_key) as usize) % n;

        let mut active_counts = vec![0usize; n];
        let mut active_last_used = vec![0u64; n];
        for (k, a) in &st.assignments {
            if k == &chatter_key || a.seat_index >= n {
                continue;
            }
            active_counts[a.seat_index] += 1;
            if a.last_used > active_last_used[a.seat_index] {
                active_last_used[a.seat_index] = a.last_used;
            }
        }

        let mut chosen_idx = None;
        for step in 0..n {
            let cand = (start_idx + step) % n;
            if active_counts[cand] == 0 {
                chosen_idx = Some(cand);
                break;
            }
        }

        let chosen_idx = chosen_idx.unwrap_or_else(|| {
            let mut best_idx = start_idx;
            let mut best_count = active_counts[start_idx];
            let mut best_last_used = active_last_used[start_idx];
            for step in 1..n {
                let cand = (start_idx + step) % n;
                let cnt = active_counts[cand];
                let lu = active_last_used[cand];
                if cnt < best_count || (cnt == best_count && lu < best_last_used) {
                    best_idx = cand;
                    best_count = cnt;
                    best_last_used = lu;
                }
            }
            best_idx
        });

        if opts.commit {
            set_assignment_locked(&mut st, chatter_key, chosen_idx);
        }
        st.seats[chosen_idx]
    }

    #[cfg(test)]
    pub(crate) fn debug_state(&self, oldest_key: &str, newest_key: &str) -> (usize, bool, bool) {
        let st = self.state.lock();
        (
            st.assignments.len(),
            st.assignments.contains_key(oldest_key),
            st.assignments.contains_key(newest_key),
        )
    }
}

fn set_assignment_locked(st: &mut SpatialState, key: String, seat_index: usize) {
    if !st.assignments.contains_key(&key) {
        while st.assignments.len() >= MAX_TRACKED_CHATTER_SEATS {
            if let Some(oldest_key) = st
                .assignments
                .iter()
                .min_by_key(|(_, a)| a.last_used)
                .map(|(k, _)| k.clone())
            {
                st.assignments.remove(&oldest_key);
            } else {
                break;
            }
        }
    }
    st.seq += 1;
    let seq = st.seq;
    st.assignments.insert(
        key,
        ChatterSeatAssignment {
            seat_index,
            last_used: seq,
        },
    );
}

fn hash_spatial_key(chatter_key: &str) -> u32 {
    let lower = chatter_key.trim().to_lowercase();
    fnv32a(&[b"spatial:", lower.as_bytes()])
}
