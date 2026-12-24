//! Bounded, thread-safe circular log ring buffer for the worker UI.
//!
//! Ported from Go `internal/worker/logring.go`.

use std::collections::VecDeque;
use std::io::{self, Write};

use parking_lot::Mutex;

const DEFAULT_LOG_RING_CAP: usize = 250;

struct RingInner {
    max_lines: usize,
    lines: VecDeque<String>,
    partial: String,
}

impl RingInner {
    fn append_lines(&mut self, items: &[&str], skip_empty: bool) {
        let multi = items.len() > 1;
        for &item in items {
            let trimmed = item.trim_end_matches(['\r', '\n']);
            if skip_empty && trimmed.trim().is_empty() {
                continue;
            }
            if !skip_empty && trimmed.trim().is_empty() && multi {
                continue;
            }
            if trimmed.is_empty() {
                continue;
            }
            self.lines.push_back(trimmed.to_string());
        }
        while self.lines.len() > self.max_lines {
            self.lines.pop_front();
        }
    }
}

/// Maintains a bounded, thread-safe circular log buffer.
pub struct LogRing {
    inner: Mutex<RingInner>,
}

/// Guard implementing [`Write`] against a [`LogRing`].
pub struct LogRingWriter<'a> {
    ring: &'a LogRing,
}

impl Write for LogRingWriter<'_> {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        self.ring.write_bytes(buf);
        Ok(buf.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

impl Default for LogRing {
    fn default() -> Self {
        Self::new(DEFAULT_LOG_RING_CAP)
    }
}

impl LogRing {
    /// Creates a [`LogRing`] retaining at most `max_lines` lines (defaults to 250 when 0).
    pub fn new(max_lines: usize) -> Self {
        let cap = if max_lines == 0 {
            DEFAULT_LOG_RING_CAP
        } else {
            max_lines
        };
        Self {
            inner: Mutex::new(RingInner {
                max_lines: cap,
                lines: VecDeque::with_capacity(cap.min(64)),
                partial: String::new(),
            }),
        }
    }

    /// Returns a [`Write`] adapter backed by this ring buffer.
    pub fn writer(&self) -> LogRingWriter<'_> {
        LogRingWriter { ring: self }
    }

    /// Appends one or more lines (splitting on newlines) and trims older entries past capacity.
    pub fn append(&self, line: &str) {
        let normalized = line.replace("\r\n", "\n");
        let items: Vec<&str> = normalized.split('\n').collect();
        self.inner.lock().append_lines(&items, false);
    }

    /// Writes raw bytes into the ring buffer, preserving partial trailing lines until `\n`.
    pub fn write_bytes(&self, p: &[u8]) {
        if p.is_empty() {
            return;
        }
        let mut inner = self.inner.lock();
        let text = String::from_utf8_lossy(p).replace("\r\n", "\n");
        let chunk = format!("{}{text}", inner.partial);
        let mut parts: Vec<&str> = chunk.split('\n').collect();
        inner.partial = parts.pop().unwrap_or_default().to_string();
        inner.append_lines(&parts, true);
    }

    /// Returns a snapshot copy of all retained log lines.
    pub fn lines(&self) -> Vec<String> {
        self.inner.lock().lines.iter().cloned().collect()
    }

    /// Joins all retained log lines with newlines (including any unflushed partial line).
    pub fn text(&self) -> String {
        let inner = self.inner.lock();
        let mut joined = inner.lines.iter().cloned().collect::<Vec<_>>().join("\n");
        if !inner.partial.is_empty() {
            if !joined.is_empty() {
                joined.push('\n');
            }
            joined.push_str(&inner.partial);
        }
        joined
    }

    /// Removes all buffered log lines and any partial line.
    pub fn clear(&self) {
        let mut inner = self.inner.lock();
        inner.lines.clear();
        inner.partial.clear();
    }
}
