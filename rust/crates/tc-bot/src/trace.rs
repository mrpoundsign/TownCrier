//! Execution trace types for traced bot action test runs.
//!
//! Ported from Go `internal/bot/trace.go`.

use std::collections::HashMap;
use std::time::Duration;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

/// Redacts sensitive variable values in test traces and logs.
pub const SENSITIVE_VALUE_MASK: &str = "••••••••";

/// Outcome status of a single sub-action step during a traced test run.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum StepStatus {
    Ok,
    Skipped,
    Warning,
    Error,
    Break,
}

impl StepStatus {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Ok => "ok",
            Self::Skipped => "skipped",
            Self::Warning => "warning",
            Self::Error => "error",
            Self::Break => "break",
        }
    }
}

/// Captures the execution details and outcome of one sub-action step.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StepTrace {
    pub index: usize,
    pub depth: usize,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub action_name: String,
    pub kind: String,
    pub summary: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub detail: String,
    pub status: StepStatus,
    pub duration: Duration,
}

/// Records a variable created, updated, or deleted during a traced test run.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct VarChange {
    pub scope: String,
    pub key: String,
    pub kind: String,
    pub before: String,
    pub after: String,
    #[serde(default)]
    pub deleted: bool,
    #[serde(default)]
    pub sensitive: bool,
}

/// Captures the full step-by-step execution trace and variable mutations of a test run.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ActionRunResult {
    pub action_id: String,
    pub action_name: String,
    /// One of `"completed"`, `"stopped"`, `"disabled"`, `"error"`, `"canceled"`.
    pub status: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
    pub started_at: DateTime<Utc>,
    pub duration: Duration,
    #[serde(default, skip_serializing_if = "HashMap::is_empty")]
    pub input_args: HashMap<String, String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub steps: Vec<StepTrace>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub var_changes: Vec<VarChange>,
    #[serde(default, skip_serializing_if = "HashMap::is_empty")]
    pub final_action_vars: HashMap<String, String>,
    #[serde(default, skip_serializing_if = "HashMap::is_empty")]
    pub final_args: HashMap<String, String>,
}

/// Masks non-empty values when `sensitive` is true.
pub fn mask_sensitive_value(val: &str, sensitive: bool) -> String {
    if !sensitive {
        return val.to_string();
    }
    if val.trim().is_empty() {
        return String::new();
    }
    SENSITIVE_VALUE_MASK.to_string()
}

/// Truncates a trace detail string to at most `max_chars` Unicode scalar values.
pub fn truncate_trace_detail(s: &str, max_chars: usize) -> String {
    let clean = s.trim();
    if max_chars == 0 || clean.is_empty() {
        return clean.to_string();
    }
    if clean.chars().count() <= max_chars {
        return clean.to_string();
    }
    let prefix: String = clean.chars().take(max_chars).collect();
    format!("{prefix}…")
}

/// Returns a readable label for a bot action.
pub fn trace_action_label(name: &str, id: &str) -> String {
    let n = name.trim();
    if !n.is_empty() {
        return n.to_string();
    }
    if !id.is_empty() {
        return id.to_string();
    }
    "Untitled Action".to_string()
}

/// Normalizes a variable scope identifier for trace reporting.
pub fn trace_scope_label(scope: &str) -> &'static str {
    match scope.trim().to_ascii_lowercase().as_str() {
        "arg" | "argument" => "arg",
        "action" | "local" | "per_action" => "action",
        "user" | "user_persistent" => "user",
        "session" | "global_ephemeral" | "ephemeral" => "session",
        _ => "global",
    }
}
