//! Historical STT transcript coalescing and compaction metadata.
//!
//! Ported from Go `internal/eventlog/stt_compact.go`.

use std::path::Path;

use rusqlite::OptionalExtension;
use serde::{Deserialize, Serialize};

use crate::error::{EventLogError, Result};
use crate::sqlite::{
    clean_db_file_path, create_backup_file, file_stem_or_base, get_user_version, is_memory_path,
    prune_old_backups, SqliteBackend, CURRENT_SCHEMA_VERSION, MAX_DB_BACKUPS,
};

const STT_COMPACT_COMPLETE_GAP_MS: i64 = 2500;
const STT_COMPACT_INCOMPLETE_GAP_MS: i64 = 4500;
const STT_COMPACT_MAX_AUDIO_MS: i64 = 28000;
const STT_COMPACT_MAX_RUNES: usize = 600;
const STT_COMPACT_MAX_DECODE_ADJ_MS: i64 = 1000;
const STT_COMPACT_META_KEY: &str = "stt_compacted";

/// Summary of a dry-run preview or completed historical STT coalescing pass.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct SttCompactResult {
    pub scanned_rows: usize,
    pub merged_groups: usize,
    pub rows_removed: usize,
    pub after_rows: usize,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub max_created_at_ms: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub backup_path: String,
}

fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

fn is_compact_cjk_rune(c: char) -> bool {
    let cp = c as u32;
    matches!(
        cp,
        // Hiragana & Katakana & extensions
        0x3040..=0x309F
            | 0x30A0..=0x30FF
            | 0x31F0..=0x31FF
            | 0xFF66..=0xFF9F
            // CJK Unified Ideographs & Compatibility & Extension A
            | 0x3400..=0x4DBF
            | 0x4E00..=0x9FFF
            | 0xF900..=0xFAFF
            // CJK Unified Ideographs Extensions B-F
            | 0x20000..=0x2CEAF
            // Hangul Jamo, Compatibility Jamo, Syllables
            | 0x1100..=0x11FF
            | 0x3130..=0x318F
            | 0xAC00..=0xD7AF
    )
}

fn is_compact_sentence_abbreviation(lower_word: &str) -> bool {
    matches!(
        lower_word,
        "mr."
            | "mrs."
            | "ms."
            | "dr."
            | "st."
            | "jr."
            | "sr."
            | "vs."
            | "etc."
            | "e.g."
            | "i.e."
            | "u.s."
            | "a.m."
            | "p.m."
    )
}

fn stt_compact_text_looks_complete(text: &str) -> bool {
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return false;
    }
    let Some(last_field) = trimmed.split_whitespace().last() else {
        return false;
    };
    let last_tok =
        last_field.trim_end_matches(['"', '\'', '”', '’', ')', ']', '}', '」', '』', '）']);
    if last_tok.is_empty() || last_tok.ends_with("..") || last_tok.ends_with('…') {
        return false;
    }
    let Some(last_c) = last_tok.chars().last() else {
        return false;
    };
    if !matches!(last_c, '.' | '!' | '?' | '。' | '！' | '？') {
        return false;
    }
    if last_c == '.' {
        let lower = last_tok.to_lowercase();
        let clean = lower.trim_start_matches(['"', '\'', '“', '‘', '(', '[', '{']);
        if clean.len() <= 2 || is_compact_sentence_abbreviation(clean) {
            return false;
        }
    }
    true
}

fn join_compact_stt_text(prev: &str, next: &str) -> String {
    let p = prev.trim();
    let mut n = next.trim();
    if p.is_empty() {
        return n.to_string();
    }
    if n.is_empty() {
        return p.to_string();
    }
    if p.ends_with("...") || p.ends_with('…') {
        if let Some(after) = n.strip_prefix("...") {
            n = after.trim();
        } else if let Some(after) = n.strip_prefix('…') {
            n = after.trim();
        }
        if n.is_empty() {
            return p.to_string();
        }
    }
    if let (Some(last_c), Some(first_c)) = (p.chars().last(), n.chars().next()) {
        if is_compact_cjk_rune(last_c) && is_compact_cjk_rune(first_c) {
            return format!("{p}{n}");
        }
    }
    format!("{p} {n}")
}

fn parse_compact_decode_ms(detail: &str) -> i64 {
    for part in detail.split('•') {
        let trimmed = part.trim();
        if let Some(before) = trimmed.strip_suffix("ms") {
            if let Ok(v) = before.trim().parse::<i64>() {
                if v >= 0 {
                    return v;
                }
            }
        }
    }
    0
}

fn estimate_compact_audio_ms(text: &str) -> i64 {
    let words = text.split_whitespace().count() as i64;
    let cjk = text.chars().filter(|&c| is_compact_cjk_rune(c)).count() as i64;
    let units = words.max((cjk + 2) / 3);
    let est = units * 385 + 550;
    est.clamp(600, 12000)
}

#[derive(Clone)]
struct CompactTransLine {
    lang: String,
    text: String,
}

fn parse_compact_translated_lines(raw: &str) -> Vec<CompactTransLine> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::new();
    let mut all_tagged = true;
    for p in trimmed.split(" • ") {
        let p_trim = p.trim();
        if let Some(rest) = p_trim.strip_prefix('[') {
            if let Some(close_idx) = rest.find(']') {
                if close_idx > 0 {
                    let lang = rest[..close_idx].trim().to_ascii_uppercase();
                    let txt = rest[close_idx + 1..].trim();
                    if !lang.is_empty() && !txt.is_empty() {
                        out.push(CompactTransLine {
                            lang,
                            text: txt.to_string(),
                        });
                        continue;
                    }
                }
            }
        }
        all_tagged = false;
        break;
    }
    if all_tagged && !out.is_empty() {
        return out;
    }
    vec![CompactTransLine {
        lang: String::new(),
        text: trimmed.to_string(),
    }]
}

fn merge_compact_translated_text(prev: &str, next: &str) -> String {
    let prev_lines = parse_compact_translated_lines(prev);
    let next_lines = parse_compact_translated_lines(next);
    if prev_lines.is_empty() {
        return next.trim().to_string();
    }
    if next_lines.is_empty() {
        return prev.trim().to_string();
    }
    if prev_lines.len() == 1
        && next_lines.len() == 1
        && prev_lines[0].lang.is_empty()
        && next_lines[0].lang.is_empty()
    {
        return join_compact_stt_text(&prev_lines[0].text, &next_lines[0].text);
    }

    let mut out = prev_lines;
    for add in next_lines {
        if let Some(existing) = out.iter_mut().find(|l| l.lang == add.lang) {
            existing.text = join_compact_stt_text(&existing.text, &add.text);
        } else {
            out.push(add);
        }
    }
    if out.len() == 1 && out[0].lang.is_empty() {
        return out[0].text.clone();
    }
    out.into_iter()
        .map(|tl| {
            if tl.lang.is_empty() {
                tl.text
            } else {
                format!("[{}] {}", tl.lang, tl.text)
            }
        })
        .collect::<Vec<_>>()
        .join(" • ")
}

fn format_compact_outcome_detail(
    source_lang: &str,
    total_decode_ms: i64,
    part_count: usize,
) -> String {
    let mut parts = Vec::new();
    let clean_lang = source_lang.trim();
    if !clean_lang.is_empty() {
        parts.push(clean_lang.to_string());
    }
    if total_decode_ms > 0 {
        parts.push(format!("{total_decode_ms}ms"));
    }
    if part_count > 1 {
        parts.push(format!("{part_count} parts"));
        parts.push("coalesced".to_string());
    }
    parts.join(" • ")
}

fn is_already_coalesced_or_command_detail(detail: &str) -> bool {
    detail.contains("Fired:")
        || detail.contains("parts")
        || detail.contains("refined")
        || detail.contains("coalesced")
}

impl SqliteBackend {
    /// Reports whether historical STT compaction has already completed on this database.
    pub fn is_stt_compacted(&self) -> Result<bool> {
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;
        let res = conn
            .query_row(
                "SELECT value FROM eventlog_meta WHERE key = ?1;",
                [STT_COMPACT_META_KEY],
                |r| r.get::<_, String>(0),
            )
            .optional();
        match res {
            Ok(Some(val)) => Ok(val.trim() == "1"),
            Ok(None) => Ok(false),
            Err(err) => {
                let msg = err.to_string();
                if msg.contains("no such table") || msg.contains("no rows") {
                    Ok(false)
                } else {
                    Err(EventLogError::Sqlite(err))
                }
            }
        }
    }

    /// Records in `eventlog_meta` that historical STT compaction has completed for this database.
    pub fn mark_stt_compacted(&self) -> Result<()> {
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;
        conn.execute(
            "INSERT OR REPLACE INTO eventlog_meta (key, value) VALUES (?1, '1');",
            [STT_COMPACT_META_KEY],
        )?;
        Ok(())
    }

    /// Scans historical STT rows in chronological order and merges adjacent fragments
    /// belonging to the same thought. When `dry_run` is false and rows will be removed,
    /// creates a self-contained backup first and executes updates/deletes atomically.
    pub fn compact_historical_stt(&self, dry_run: bool) -> Result<SttCompactResult> {
        self.compact_historical_stt_up_to(dry_run, 0)
    }

    /// Like `compact_historical_stt`, optionally bounding inspected rows to `created_at <= max_created_at_ms`.
    pub fn compact_historical_stt_up_to(
        &self,
        dry_run: bool,
        max_created_at_ms: i64,
    ) -> Result<SttCompactResult> {
        let inner = self.inner.lock();
        let conn = inner.conn.as_ref().ok_or(EventLogError::BackendClosed)?;

        struct SttRow {
            id: String,
            session_id: i64,
            created_at_ms: i64,
            updated_at_ms: i64,
            raw_text: String,
            translated_text: String,
            source_lang: String,
            outcome_detail: String,
        }

        let map_row = |r: &rusqlite::Row<'_>| -> rusqlite::Result<SttRow> {
            Ok(SttRow {
                id: r.get(0)?,
                session_id: r.get(1)?,
                created_at_ms: r.get(2)?,
                updated_at_ms: r.get(3)?,
                raw_text: r.get(4)?,
                translated_text: r.get(5)?,
                source_lang: r.get(6)?,
                outcome_detail: r.get(7)?,
            })
        };

        let rows: Vec<SttRow> = if max_created_at_ms > 0 {
            let mut stmt = conn.prepare(
                "SELECT id, session_id, created_at, updated_at, raw_text, translated_text, source_lang, outcome_detail
                 FROM event_logs
                 WHERE (LOWER(TRIM(kind)) = 'stt' OR LOWER(TRIM(outcome)) = 'stt')
                   AND created_at <= ?1
                 ORDER BY created_at ASC, id ASC;",
            )?;
            let iter = stmt.query_map([max_created_at_ms], map_row)?;
            let mut out = Vec::new();
            for row in iter {
                out.push(row?);
            }
            out
        } else {
            let mut stmt = conn.prepare(
                "SELECT id, session_id, created_at, updated_at, raw_text, translated_text, source_lang, outcome_detail
                 FROM event_logs
                 WHERE LOWER(TRIM(kind)) = 'stt' OR LOWER(TRIM(outcome)) = 'stt'
                 ORDER BY created_at ASC, id ASC;",
            )?;
            let iter = stmt.query_map([], map_row)?;
            let mut out = Vec::new();
            for row in iter {
                out.push(row?);
            }
            out
        };

        let max_seen_created_ms = rows.iter().map(|r| r.created_at_ms).max().unwrap_or(0);
        let mut res = SttCompactResult {
            scanned_rows: rows.len(),
            after_rows: rows.len(),
            max_created_at_ms: max_seen_created_ms,
            ..Default::default()
        };

        if rows.len() < 2 {
            if !dry_run {
                conn.execute(
                    "INSERT OR REPLACE INTO eventlog_meta (key, value) VALUES (?1, '1');",
                    [STT_COMPACT_META_KEY],
                )?;
            }
            return Ok(res);
        }

        struct MergeGroup {
            keep_id: String,
            session_id: i64,
            raw_text: String,
            translated_text: String,
            source_lang: String,
            total_decode_ms: i64,
            part_count: usize,
            est_audio_ms: i64,
            last_captured_ms: i64,
            updated_at_ms: i64,
            absorbed_ids: Vec<String>,
        }

        let mut groups: Vec<MergeGroup> = Vec::new();
        let mut active: Option<MergeGroup> = None;

        let flush_active = |active: &mut Option<MergeGroup>, groups: &mut Vec<MergeGroup>| {
            if let Some(g) = active.take() {
                if !g.absorbed_ids.is_empty() {
                    groups.push(g);
                }
            }
        };

        for r in rows {
            let raw_text = r.raw_text.trim();
            if raw_text.is_empty() || is_already_coalesced_or_command_detail(&r.outcome_detail) {
                flush_active(&mut active, &mut groups);
                continue;
            }

            let decode_ms = parse_compact_decode_ms(&r.outcome_detail);
            let adj_decode_ms = decode_ms.min(STT_COMPACT_MAX_DECODE_ADJ_MS);
            let est_audio_ms = estimate_compact_audio_ms(raw_text);
            let captured_ms = r.created_at_ms - adj_decode_ms;
            let seg_start_ms = captured_ms - est_audio_ms;

            let mut merged = false;
            if let Some(g) = active.as_mut() {
                if g.session_id == r.session_id {
                    let silence_gap_ms = (seg_start_ms - g.last_captured_ms).max(0);
                    let gap_limit_ms = if stt_compact_text_looks_complete(&g.raw_text) {
                        STT_COMPACT_COMPLETE_GAP_MS
                    } else {
                        STT_COMPACT_INCOMPLETE_GAP_MS
                    };
                    let combined_text = join_compact_stt_text(&g.raw_text, raw_text);
                    if silence_gap_ms <= gap_limit_ms
                        && combined_text.chars().count() <= STT_COMPACT_MAX_RUNES
                        && g.est_audio_ms + est_audio_ms <= STT_COMPACT_MAX_AUDIO_MS
                    {
                        g.raw_text = combined_text;
                        g.translated_text =
                            merge_compact_translated_text(&g.translated_text, &r.translated_text);
                        let lang = r.source_lang.trim();
                        if !lang.is_empty() {
                            g.source_lang = lang.to_string();
                        }
                        g.total_decode_ms += decode_ms;
                        g.part_count += 1;
                        g.est_audio_ms += est_audio_ms;
                        g.last_captured_ms = captured_ms;
                        g.updated_at_ms = g.updated_at_ms.max(r.updated_at_ms).max(r.created_at_ms);
                        g.absorbed_ids.push(r.id.clone());
                        merged = true;
                    }
                }
            }

            if !merged {
                flush_active(&mut active, &mut groups);
                active = Some(MergeGroup {
                    keep_id: r.id,
                    session_id: r.session_id,
                    raw_text: raw_text.to_string(),
                    translated_text: r.translated_text.trim().to_string(),
                    source_lang: r.source_lang.trim().to_string(),
                    total_decode_ms: decode_ms,
                    part_count: 1,
                    est_audio_ms,
                    last_captured_ms: captured_ms,
                    updated_at_ms: r.updated_at_ms.max(r.created_at_ms),
                    absorbed_ids: Vec::new(),
                });
            }
        }
        flush_active(&mut active, &mut groups);

        res.rows_removed = groups.iter().map(|g| g.absorbed_ids.len()).sum();
        res.merged_groups = groups.len();
        res.after_rows = res.scanned_rows - res.rows_removed;

        if dry_run {
            return Ok(res);
        }
        if res.rows_removed == 0 {
            conn.execute(
                "INSERT OR REPLACE INTO eventlog_meta (key, value) VALUES (?1, '1');",
                [STT_COMPACT_META_KEY],
            )?;
            return Ok(res);
        }

        let clean_file = clean_db_file_path(&inner.db_path);
        if !is_memory_path(&inner.db_path) && !inner.db_path.trim().is_empty() {
            let mut cur_ver = inner.loaded_schema_version;
            if cur_ver <= 0 {
                cur_ver = get_user_version(conn);
            }
            if cur_ver <= 0 {
                cur_ver = CURRENT_SCHEMA_VERSION;
            }
            let backup_path =
                create_backup_file(conn, &clean_file, cur_ver, false).map_err(|e| {
                    EventLogError::Other(format!("backup database before STT coalescing: {e}"))
                })?;
            if backup_path.trim().is_empty() {
                return Err(EventLogError::Other(
                    "backup database before STT coalescing: backup file was not created".into(),
                ));
            }
            res.backup_path = backup_path;
        }

        let tx = conn.unchecked_transaction()?;
        {
            let mut upd_stmt = tx.prepare(
                "UPDATE event_logs
                 SET raw_text = ?1, translated_text = ?2, source_lang = ?3, outcome_detail = ?4, updated_at = ?5
                 WHERE id = ?6;",
            )?;
            let mut del_stmt = tx.prepare("DELETE FROM event_logs WHERE id = ?1;")?;

            for g in &groups {
                let detail =
                    format_compact_outcome_detail(&g.source_lang, g.total_decode_ms, g.part_count);
                upd_stmt.execute(rusqlite::params![
                    g.raw_text,
                    g.translated_text,
                    g.source_lang,
                    detail,
                    g.updated_at_ms,
                    g.keep_id,
                ])?;
                for del_id in &g.absorbed_ids {
                    del_stmt.execute([del_id])?;
                }
            }
        }
        tx.execute(
            "INSERT OR REPLACE INTO eventlog_meta (key, value) VALUES (?1, '1');",
            [STT_COMPACT_META_KEY],
        )?;
        tx.commit()?;

        if !res.backup_path.is_empty() {
            let path = Path::new(&clean_file);
            let dir = path.parent().unwrap_or_else(|| Path::new("."));
            let stem = file_stem_or_base(path);
            let _ = prune_old_backups(dir, &stem, MAX_DB_BACKUPS);
        }

        let _ = conn.execute_batch("PRAGMA incremental_vacuum;");
        Ok(res)
    }
}
