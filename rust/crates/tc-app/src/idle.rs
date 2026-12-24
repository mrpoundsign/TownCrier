//! System keyboard/mouse inactivity duration provider.
//!
//! Because `tc-app` enforces `#![forbid(unsafe_code)]`, this returns
//! `Duration::ZERO` by default; callers and tests override inactivity via
//! `Session::set_idle_provider`.

use std::time::Duration;

/// Returns the elapsed OS user idle duration (always `Duration::ZERO` in pure-safe builds).
pub fn system_idle_duration() -> Duration {
    Duration::ZERO
}
