//! Zero-dependency UTC timestamp formatting and parsing helpers.
//!
//! Uses Howard Hinnant's civil calendar algorithms (`days_from_civil` / `civil_from_days`).

use std::time::{Duration, SystemTime, UNIX_EPOCH};

/// Converts a UTC civil date `(year, month 1..=12, day 1..=31)` to days since 1970-01-01.
fn days_from_civil(year: i64, month: u32, day: u32) -> i64 {
    let y = if month <= 2 { year - 1 } else { year };
    let era = if y >= 0 { y } else { y - 399 } / 400;
    let yoe = (y - era * 400) as u64;
    let m = month as u64;
    let d = day as u64;
    let doy = (153 * (if m > 2 { m - 3 } else { m + 9 }) + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + doe as i64 - 719_468
}

/// Converts days since 1970-01-01 to UTC civil date `(year, month 1..=12, day 1..=31)`.
fn civil_from_days(z: i64) -> (i64, u32, u32) {
    let z = z + 719_468;
    let era = if z >= 0 { z } else { z - 146_096 } / 146_097;
    let doe = (z - era * 146_097) as u64;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let y = yoe as i64 + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = if m <= 2 { y + 1 } else { y };
    (y, m as u32, d as u32)
}

fn is_valid_civil_time(year: i64, month: u32, day: u32, hour: u32, min: u32, sec: u32) -> bool {
    if !(1..=12).contains(&month) || !(1..=31).contains(&day) {
        return false;
    }
    if hour > 23 || min > 59 || sec > 59 {
        return false;
    }
    let is_leap = (year % 4 == 0 && year % 100 != 0) || (year % 400 == 0);
    let max_day = match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 if is_leap => 29,
        2 => 28,
        _ => return false,
    };
    day <= max_day
}

fn system_time_to_parts(t: SystemTime) -> (i64, u32, u32, u32, u32, u32) {
    let total_secs = match t.duration_since(UNIX_EPOCH) {
        Ok(d) => d.as_secs() as i64,
        Err(e) => {
            let d = e.duration();
            let s = d.as_secs() as i64;
            if d.subsec_nanos() > 0 {
                -s - 1
            } else {
                -s
            }
        }
    };
    let days = total_secs.div_euclid(86_400);
    let sod = total_secs.rem_euclid(86_400) as u32;
    let (y, m, d) = civil_from_days(days);
    let hour = sod / 3600;
    let min = (sod % 3600) / 60;
    let sec = sod % 60;
    (y, m, d, hour, min, sec)
}

fn parts_to_system_time(
    year: i64,
    month: u32,
    day: u32,
    hour: u32,
    min: u32,
    sec: u32,
) -> Option<SystemTime> {
    if !is_valid_civil_time(year, month, day, hour, min, sec) {
        return None;
    }
    let days = days_from_civil(year, month, day);
    let total_secs = days
        .checked_mul(86_400)?
        .checked_add((hour * 3600 + min * 60 + sec) as i64)?;
    if total_secs >= 0 {
        UNIX_EPOCH.checked_add(Duration::from_secs(total_secs as u64))
    } else {
        UNIX_EPOCH.checked_sub(Duration::from_secs((-total_secs) as u64))
    }
}

/// Formats `SystemTime` as RFC3339 UTC truncated to whole seconds (`YYYY-MM-DDTHH:MM:SSZ`).
pub(crate) fn format_rfc3339_utc(t: SystemTime) -> String {
    let (y, m, d, hh, mm, ss) = system_time_to_parts(t);
    format!("{y:04}-{m:02}-{d:02}T{hh:02}:{mm:02}:{ss:02}Z")
}

/// Formats current UTC time as `YYYY-MM-DD-HHMMSS` for canonical backup filenames.
pub(crate) fn format_backup_timestamp_now() -> String {
    let (y, m, d, hh, mm, ss) = system_time_to_parts(SystemTime::now());
    format!("{y:04}-{m:02}-{d:02}-{hh:02}{mm:02}{ss:02}")
}

/// Parses `YYYY-MM-DD-HHMMSS` (17 bytes, UTC).
pub(crate) fn parse_canonical_backup_timestamp(s: &str) -> Option<SystemTime> {
    if s.len() < 17 {
        return None;
    }
    let bytes = s.as_bytes();
    if bytes[4] != b'-' || bytes[7] != b'-' || bytes[10] != b'-' {
        return None;
    }
    let year: i64 = s.get(0..4)?.parse().ok()?;
    let month: u32 = s.get(5..7)?.parse().ok()?;
    let day: u32 = s.get(8..10)?.parse().ok()?;
    let hour: u32 = s.get(11..13)?.parse().ok()?;
    let min: u32 = s.get(13..15)?.parse().ok()?;
    let sec: u32 = s.get(15..17)?.parse().ok()?;
    parts_to_system_time(year, month, day, hour, min, sec)
}

/// Parses `YYYYMMDD-HHMMSS` (15 bytes, UTC) used in legacy `.bak.json` filenames.
pub(crate) fn parse_legacy_backup_timestamp(
    date_part: &str,
    time_part: &str,
) -> Option<SystemTime> {
    if date_part.len() != 8 || time_part.len() < 6 {
        return None;
    }
    let year: i64 = date_part.get(0..4)?.parse().ok()?;
    let month: u32 = date_part.get(4..6)?.parse().ok()?;
    let day: u32 = date_part.get(6..8)?.parse().ok()?;
    let hour: u32 = time_part.get(0..2)?.parse().ok()?;
    let min: u32 = time_part.get(2..4)?.parse().ok()?;
    let sec: u32 = time_part.get(4..6)?.parse().ok()?;
    parts_to_system_time(year, month, day, hour, min, sec)
}
