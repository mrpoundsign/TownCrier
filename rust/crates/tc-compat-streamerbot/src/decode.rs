//! Streamer.bot `.sb` / JSON export decoder and encoder (`SBAE`, `SBE1`, `NS4E`, Gzip, Base64, raw JSON).
//!
//! Ported from Go `internal/compat/streamerbot/decode.go`.

use std::fmt;
use std::io::Read;
use std::path::Path;

use base64::engine::general_purpose::{STANDARD, STANDARD_NO_PAD, URL_SAFE, URL_SAFE_NO_PAD};
use base64::Engine;
use flate2::read::GzDecoder;
use flate2::write::GzEncoder;
use flate2::Compression;
use serde::de::{self, Deserializer, Visitor};
use serde::{Deserialize, Serialize, Serializer};
use serde_json::{Map, Value};
use std::io::Write;
use thiserror::Error;

const SBAE_MAGIC: &[u8] = b"SBAE";
const SBE1_MAGIC: &[u8] = b"SBE1";
const NS4E_MAGIC: &[u8] = b"NS4E";
const MAX_DECOMPRESSED_SIZE: u64 = 16 << 20; // 16 MiB gzip bomb guard

/// Errors produced while reading, decoding, or encoding a Streamer.bot export package.
#[derive(Debug, Error)]
pub enum DecodeError {
    #[error("read Streamer.bot export file: {0}")]
    Io(#[from] std::io::Error),
    #[error("empty Streamer.bot export payload")]
    EmptyPayload,
    #[error("decoded Streamer.bot payload is empty")]
    DecodedEmpty,
    #[error("nil export package")]
    NilPackage,
    #[error("invalid Streamer.bot JSON payload: {0}")]
    InvalidJson(#[from] serde_json::Error),
    #[error("decoded JSON contains no Streamer.bot actions, commands, timers, or queues")]
    NoEntities,
    #[error("unrecognized Streamer.bot export format (expected SBAE/SBE1/NS4E/Base64, Gzip, or JSON): {0}")]
    UnrecognizedFormat(String),
    #[error("decoded payload does not contain valid SBAE, SBE1, NS4E, Gzip, or JSON data")]
    InvalidDecodedPayload,
    #[error("truncated {0} payload after header")]
    TruncatedHeader(&'static str),
    #[error("{0} header found, but compressed gzip or JSON payload is missing or corrupted")]
    CorruptHeaderPayload(&'static str),
    #[error("decompress Streamer.bot payload: {0}")]
    Decompress(String),
    #[error("decompressed Streamer.bot payload exceeds {0} MiB limit")]
    SizeLimitExceeded(u64),
    #[error("decompressed Streamer.bot payload is not a JSON object")]
    NotJsonObject,
    #[error("compress Streamer.bot export: {0}")]
    Compress(String),
}

/// Decodes JSON string, number, or boolean values into a string.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize)]
pub struct FlexString(pub String);

impl FlexString {
    pub fn as_str(&self) -> &str {
        &self.0
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
}

impl fmt::Display for FlexString {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

impl<'de> Deserialize<'de> for FlexString {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let v = Value::deserialize(deserializer)?;
        match v {
            Value::Null => Ok(Self(String::new())),
            Value::String(s) => Ok(Self(s)),
            Value::Number(n) => Ok(Self(n.to_string())),
            Value::Bool(b) => Ok(Self(b.to_string())),
            other => Err(de::Error::custom(format!(
                "invalid string/number value {other}"
            ))),
        }
    }
}

/// Captures Streamer.bot's `type` field, which may be an integer enum ID or a string identifier.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct FlexType {
    pub int: i64,
    pub has_int: bool,
    pub str_val: String,
}

impl FlexType {
    pub fn from_int(v: i64) -> Self {
        Self {
            int: v,
            has_int: true,
            str_val: v.to_string(),
        }
    }

    pub fn from_str_val(s: impl Into<String>) -> Self {
        let clean = s.into();
        let trimmed = clean.trim();
        if let Ok(parsed) = trimmed.parse::<i64>() {
            Self {
                int: parsed,
                has_int: true,
                str_val: trimmed.to_string(),
            }
        } else {
            Self {
                int: 0,
                has_int: false,
                str_val: clean,
            }
        }
    }

    /// Returns the canonical string representation of the type.
    pub fn as_string(&self) -> String {
        if !self.str_val.is_empty() {
            return self.str_val.clone();
        }
        if self.has_int {
            return self.int.to_string();
        }
        String::new()
    }
}

impl fmt::Display for FlexType {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if !self.str_val.is_empty() {
            f.write_str(&self.str_val)
        } else if self.has_int {
            write!(f, "{}", self.int)
        } else {
            Ok(())
        }
    }
}

impl Serialize for FlexType {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        if self.has_int && (self.str_val.is_empty() || self.str_val == self.int.to_string()) {
            serializer.serialize_i64(self.int)
        } else {
            serializer.serialize_str(&self.str_val)
        }
    }
}

impl<'de> Deserialize<'de> for FlexType {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        struct FlexTypeVisitor;
        impl<'de> Visitor<'de> for FlexTypeVisitor {
            type Value = FlexType;
            fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                f.write_str("integer, string, or null Streamer.bot type")
            }
            fn visit_unit<E: de::Error>(self) -> Result<Self::Value, E> {
                Ok(FlexType::default())
            }
            fn visit_none<E: de::Error>(self) -> Result<Self::Value, E> {
                Ok(FlexType::default())
            }
            fn visit_i64<E: de::Error>(self, v: i64) -> Result<Self::Value, E> {
                Ok(FlexType::from_int(v))
            }
            fn visit_u64<E: de::Error>(self, v: u64) -> Result<Self::Value, E> {
                i64::try_from(v)
                    .map(FlexType::from_int)
                    .map_err(|_| E::custom("type integer overflow"))
            }
            fn visit_str<E: de::Error>(self, v: &str) -> Result<Self::Value, E> {
                let clean = v.trim();
                if let Ok(parsed) = clean.parse::<i64>() {
                    Ok(FlexType::from_int(parsed))
                } else {
                    Ok(FlexType {
                        int: 0,
                        has_int: false,
                        str_val: clean.to_string(),
                    })
                }
            }
            fn visit_string<E: de::Error>(self, v: String) -> Result<Self::Value, E> {
                self.visit_str(&v)
            }
        }
        deserializer.deserialize_any(FlexTypeVisitor)
    }
}

/// Decodes Streamer.bot command sources from either a string array or an integer bitmask.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize)]
pub struct FlexSources(pub Vec<String>);

impl<'de> Deserialize<'de> for FlexSources {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let v = Value::deserialize(deserializer)?;
        match v {
            Value::Null => Ok(Self(Vec::new())),
            Value::Array(arr) => {
                let mut out = Vec::with_capacity(arr.len());
                for item in arr {
                    match item {
                        Value::String(s) => out.push(s),
                        other => {
                            return Err(de::Error::custom(format!(
                                "invalid Streamer.bot source item {other}"
                            )));
                        }
                    }
                }
                Ok(Self(out))
            }
            Value::Number(n) => {
                let Some(mask) = n.as_i64() else {
                    return Err(de::Error::custom(format!(
                        "invalid Streamer.bot sources bitmask {n}"
                    )));
                };
                if mask <= 0 {
                    return Ok(Self(Vec::new()));
                }
                let mut out = Vec::new();
                if mask & (1 << 0) != 0 {
                    out.push("TwitchChat".to_string());
                }
                if mask & (1 << 1) != 0 {
                    out.push("TwitchWhisper".to_string());
                }
                if mask & (1 << 10) != 0 {
                    out.push("YouTubeMessage".to_string());
                }
                if mask & (1 << 21) != 0 {
                    out.push("KickChat".to_string());
                }
                Ok(Self(out))
            }
            other => Err(de::Error::custom(format!(
                "invalid Streamer.bot sources value {other}"
            ))),
        }
    }
}

/// Metadata from a Streamer.bot export package.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct ExportMeta {
    #[serde(skip_serializing_if = "FlexString::is_empty")]
    pub version: FlexString,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub export_version: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub author: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub description: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub exported_at: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub streamer_bot_version: String,
}

/// Exported entities inside a Streamer.bot package.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct ExportData {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub actions: Vec<SBAction>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub commands: Vec<SBCommand>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub timers: Vec<SBTimer>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub queues: Vec<SBQueue>,
}

/// Decoded Streamer.bot `.sb` / JSON export payload.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct ExportPackage {
    pub meta: ExportMeta,
    pub data: ExportData,

    // Top-level fallback fields for flat or 1.0.x Streamer.bot JSON exports.
    #[serde(skip_serializing_if = "FlexString::is_empty")]
    pub version: FlexString,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub exported_from: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub minimum_version: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub author: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub description: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub actions: Vec<SBAction>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub commands: Vec<SBCommand>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub timers: Vec<SBTimer>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub queues: Vec<SBQueue>,
}

/// Exported Streamer.bot action queue.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct SBQueue {
    pub id: String,
    pub name: String,
    pub blocking: bool,
}

/// Streamer.bot action containing sub-actions and triggers.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SBAction {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub queue: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub queue_id: String,
    #[serde(skip_serializing_if = "is_false")]
    pub concurrent: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub sub_actions: Vec<SBSubAction>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub triggers: Vec<SBTrigger>,
}

impl SBAction {
    /// Reports whether the action is enabled (defaults to `true` when omitted).
    pub fn is_enabled(&self) -> bool {
        self.enabled.unwrap_or(true)
    }
}

impl<'de> Deserialize<'de> for SBAction {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        #[derive(Deserialize, Default)]
        #[serde(rename_all = "camelCase", default)]
        struct RawAction {
            id: String,
            name: String,
            group: String,
            enabled: Option<bool>,
            queue: String,
            queue_id: String,
            concurrent: bool,
            sub_actions: Vec<SBSubAction>,
            triggers: Vec<SBTrigger>,
            actions: Vec<SBSubAction>,
        }
        let parsed = RawAction::deserialize(deserializer)?;
        let sub_actions = if parsed.sub_actions.is_empty() && !parsed.actions.is_empty() {
            parsed.actions
        } else {
            parsed.sub_actions
        };
        Ok(Self {
            id: parsed.id,
            name: parsed.name,
            group: parsed.group,
            enabled: parsed.enabled,
            queue: parsed.queue,
            queue_id: parsed.queue_id,
            concurrent: parsed.concurrent,
            sub_actions,
            triggers: parsed.triggers,
        })
    }
}

/// Trigger attached to a Streamer.bot action.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SBTrigger {
    pub id: String,
    #[serde(rename = "type")]
    pub kind: FlexType,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub category: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command_id: String,
    #[serde(skip)]
    pub raw: Map<String, Value>,
}

impl SBTrigger {
    /// Reports whether the trigger is enabled (defaults to `true` when omitted).
    pub fn is_enabled(&self) -> bool {
        self.enabled.unwrap_or(true)
    }
}

impl<'de> Deserialize<'de> for SBTrigger {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        #[derive(Deserialize, Default)]
        #[serde(rename_all = "camelCase", default)]
        struct RawTrigger {
            id: String,
            #[serde(rename = "type")]
            kind: FlexType,
            name: String,
            enabled: Option<bool>,
            category: String,
            command_id: String,
        }
        let val = Value::deserialize(deserializer)?;
        let mut parsed: RawTrigger =
            serde_json::from_value(val.clone()).map_err(de::Error::custom)?;
        let raw = flatten_raw_map(val).map_err(de::Error::custom)?;
        if parsed.kind.as_string().is_empty() {
            let typ = raw_string(&raw, &["eventName", "triggerType", "typeName"]);
            if !typ.is_empty() {
                parsed.kind = FlexType {
                    int: 0,
                    has_int: false,
                    str_val: typ,
                };
            }
        }
        if parsed.command_id.is_empty() {
            parsed.command_id = raw_string(&raw, &["commandId", "command_id"]);
        }
        Ok(Self {
            id: parsed.id,
            kind: parsed.kind,
            name: parsed.name,
            enabled: parsed.enabled,
            category: parsed.category,
            command_id: parsed.command_id,
            raw,
        })
    }
}

/// Step inside a Streamer.bot action.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SBSubAction {
    pub id: String,
    #[serde(rename = "type")]
    pub kind: FlexType,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub index: i32,
    #[serde(skip_serializing_if = "is_zero_f64")]
    pub weight: f64,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub sub_actions: Vec<SBSubAction>,
    #[serde(skip)]
    pub raw: Map<String, Value>,
}

impl SBSubAction {
    /// Reports whether the sub-action is enabled (defaults to `true` when omitted).
    pub fn is_enabled(&self) -> bool {
        self.enabled.unwrap_or(true)
    }
}

impl<'de> Deserialize<'de> for SBSubAction {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        #[derive(Deserialize, Default)]
        #[serde(rename_all = "camelCase", default)]
        struct RawSubAction {
            id: String,
            #[serde(rename = "type")]
            kind: FlexType,
            name: String,
            enabled: Option<bool>,
            index: i32,
            weight: f64,
            sub_actions: Vec<SBSubAction>,
            actions: Vec<SBSubAction>,
        }
        let val = Value::deserialize(deserializer)?;
        let mut parsed: RawSubAction =
            serde_json::from_value(val.clone()).map_err(de::Error::custom)?;
        let raw = flatten_raw_map(val).map_err(de::Error::custom)?;
        let sub_actions = if parsed.sub_actions.is_empty() && !parsed.actions.is_empty() {
            parsed.actions
        } else {
            parsed.sub_actions
        };
        if parsed.kind.as_string().is_empty() {
            let typ = raw_string(&raw, &["actionType", "subActionType", "typeName", "kind"]);
            if !typ.is_empty() {
                parsed.kind = FlexType {
                    int: 0,
                    has_int: false,
                    str_val: typ,
                };
            }
        }
        Ok(Self {
            id: parsed.id,
            kind: parsed.kind,
            name: parsed.name,
            enabled: parsed.enabled,
            index: parsed.index,
            weight: parsed.weight,
            sub_actions,
            raw,
        })
    }
}

/// Streamer.bot chat command definition.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SBCommand {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub commands: Vec<String>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub location: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub mode: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub case_sensitive: bool,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub global_cooldown: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub user_cooldown: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub group: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub permitted_groups: Vec<String>,
    #[serde(skip_serializing_if = "is_empty_sources")]
    pub sources: FlexSources,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub grant_type: i32,
    #[serde(skip)]
    pub raw: Map<String, Value>,
}

impl SBCommand {
    /// Reports whether the command is enabled (defaults to `true` when omitted).
    pub fn is_enabled(&self) -> bool {
        self.enabled.unwrap_or(true)
    }
}

impl<'de> Deserialize<'de> for SBCommand {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        #[derive(Deserialize, Default)]
        #[serde(rename_all = "camelCase", default)]
        struct RawCommand {
            id: String,
            name: String,
            enabled: Option<bool>,
            command: String,
            commands: Vec<String>,
            location: i32,
            mode: i32,
            case_sensitive: bool,
            global_cooldown: i32,
            user_cooldown: i32,
            group: String,
            permitted_groups: Vec<String>,
            sources: FlexSources,
            grant_type: i32,
        }
        let val = Value::deserialize(deserializer)?;
        let parsed: RawCommand = serde_json::from_value(val.clone()).map_err(de::Error::custom)?;
        let raw = flatten_raw_map(val).map_err(de::Error::custom)?;
        Ok(Self {
            id: parsed.id,
            name: parsed.name,
            enabled: parsed.enabled,
            command: parsed.command,
            commands: parsed.commands,
            location: parsed.location,
            mode: parsed.mode,
            case_sensitive: parsed.case_sensitive,
            global_cooldown: parsed.global_cooldown,
            user_cooldown: parsed.user_cooldown,
            group: parsed.group,
            permitted_groups: parsed.permitted_groups,
            sources: parsed.sources,
            grant_type: parsed.grant_type,
            raw,
        })
    }
}

/// Streamer.bot timed action definition.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct SBTimer {
    pub id: String,
    pub name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub interval: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub lines: i32,
    #[serde(skip_serializing_if = "is_false")]
    pub online_only: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub live_only: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub action_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub action_name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub repeat: Option<bool>,
}

impl SBTimer {
    /// Reports whether the timer is enabled (defaults to `true` when omitted).
    pub fn is_enabled(&self) -> bool {
        self.enabled.unwrap_or(true)
    }
}

fn is_false(b: &bool) -> bool {
    !*b
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}

fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

fn is_empty_sources(s: &FlexSources) -> bool {
    s.0.is_empty()
}

/// Reads and decodes a Streamer.bot `.sb` or `.json` file from disk.
pub fn decode_file(path: impl AsRef<Path>) -> Result<ExportPackage, DecodeError> {
    let raw = std::fs::read(path)?;
    decode(&raw)
}

/// Decodes a pasted Streamer.bot export string (`SBE1...`, `U0JFMS...`, `H4sI...`, or raw JSON).
pub fn decode_string(raw: &str) -> Result<ExportPackage, DecodeError> {
    decode(raw.as_bytes())
}

/// Parses raw bytes from a Streamer.bot `.sb` file or pasted export string into an `ExportPackage`.
pub fn decode(raw: &[u8]) -> Result<ExportPackage, DecodeError> {
    let cleaned = trim_ascii_ws(raw.strip_prefix(&[0xEF, 0xBB, 0xBF]).unwrap_or(raw));
    if cleaned.is_empty() {
        return Err(DecodeError::EmptyPayload);
    }

    let json_bytes = unwrap_payload_to_json(cleaned)?;
    let mut pkg: ExportPackage = serde_json::from_slice(&json_bytes)?;
    merge_package_fallbacks(&mut pkg);

    if pkg.data.actions.is_empty()
        && pkg.data.commands.is_empty()
        && pkg.data.timers.is_empty()
        && pkg.data.queues.is_empty()
    {
        return Err(DecodeError::NoEntities);
    }

    Ok(pkg)
}

/// Serializes `pkg` as a canonical Base64-encoded `SBE1`+Gzip export string (`U0JFM...`).
pub fn encode_sbe1(pkg: &ExportPackage) -> Result<String, DecodeError> {
    encode_with_magic(pkg, SBE1_MAGIC)
}

/// Serializes `pkg` as a legacy Base64-encoded `NS4E`+Gzip export string (`TlM0...`).
pub fn encode_ns4e(pkg: &ExportPackage) -> Result<String, DecodeError> {
    encode_with_magic(pkg, NS4E_MAGIC)
}

fn encode_with_magic(pkg: &ExportPackage, magic: &[u8]) -> Result<String, DecodeError> {
    let raw_json = serde_json::to_vec(pkg)?;
    let mut buf = Vec::with_capacity(magic.len() + raw_json.len() / 2);
    buf.extend_from_slice(magic);
    let mut zw = GzEncoder::new(&mut buf, Compression::default());
    zw.write_all(&raw_json)
        .map_err(|e| DecodeError::Compress(e.to_string()))?;
    zw.finish()
        .map_err(|e| DecodeError::Compress(e.to_string()))?;
    Ok(STANDARD.encode(&buf))
}

fn unwrap_payload_to_json(cleaned: &[u8]) -> Result<Vec<u8>, DecodeError> {
    if cleaned[0] == b'{' {
        return Ok(cleaned.to_vec());
    }
    if is_gzip_header(cleaned) {
        return gunzip_bounded(cleaned);
    }
    if let Some(magic) = match_magic_header(cleaned) {
        return unwrap_sb_header_bytes(cleaned, magic);
    }

    let compact = strip_whitespace(cleaned);
    let decoded = decode_base64_flexible(&compact)
        .map_err(|e| DecodeError::UnrecognizedFormat(e.to_string()))?;
    let decoded = trim_ascii_ws(&decoded);
    if decoded.is_empty() {
        return Err(DecodeError::DecodedEmpty);
    }
    if let Some(magic) = match_magic_header(decoded) {
        return unwrap_sb_header_bytes(decoded, magic);
    }
    if is_gzip_header(decoded) {
        return gunzip_bounded(decoded);
    }
    if decoded[0] == b'{' {
        return Ok(decoded.to_vec());
    }
    Err(DecodeError::InvalidDecodedPayload)
}

fn match_magic_header(b: &[u8]) -> Option<&'static str> {
    if b.starts_with(SBAE_MAGIC) {
        Some("SBAE")
    } else if b.starts_with(SBE1_MAGIC) {
        Some("SBE1")
    } else if b.starts_with(NS4E_MAGIC) {
        Some("NS4E")
    } else {
        None
    }
}

fn unwrap_sb_header_bytes(data: &[u8], magic: &'static str) -> Result<Vec<u8>, DecodeError> {
    let rest = &data[magic.len()..];
    if rest.is_empty() {
        return Err(DecodeError::TruncatedHeader(magic));
    }
    let search_window = rest.len().min(16);
    if let Some(idx) = rest[..search_window]
        .windows(2)
        .position(|w| w == [0x1F, 0x8B])
    {
        return gunzip_bounded(&rest[idx..]);
    }
    let trimmed = trim_ascii_ws(rest);
    if !trimmed.is_empty() && trimmed[0] == b'{' {
        return Ok(trimmed.to_vec());
    }
    let compact = strip_whitespace(rest);
    if let Ok(decoded) = decode_base64_flexible(&compact) {
        let decoded = trim_ascii_ws(&decoded);
        if is_gzip_header(decoded) {
            return gunzip_bounded(decoded);
        }
        if !decoded.is_empty() && decoded[0] == b'{' {
            return Ok(decoded.to_vec());
        }
    }
    Err(DecodeError::CorruptHeaderPayload(magic))
}

fn gunzip_bounded(gz: &[u8]) -> Result<Vec<u8>, DecodeError> {
    let decoder = GzDecoder::new(gz);
    let mut out = Vec::new();
    decoder
        .take(MAX_DECOMPRESSED_SIZE + 1)
        .read_to_end(&mut out)
        .map_err(|e| DecodeError::Decompress(e.to_string()))?;
    if out.len() as u64 > MAX_DECOMPRESSED_SIZE {
        return Err(DecodeError::SizeLimitExceeded(
            MAX_DECOMPRESSED_SIZE / (1 << 20),
        ));
    }
    let trimmed = trim_ascii_ws(out.strip_prefix(&[0xEF, 0xBB, 0xBF]).unwrap_or(&out));
    if trimmed.is_empty() || trimmed[0] != b'{' {
        return Err(DecodeError::NotJsonObject);
    }
    Ok(trimmed.to_vec())
}

fn is_gzip_header(b: &[u8]) -> bool {
    b.len() >= 2 && b[0] == 0x1F && b[1] == 0x8B
}

fn trim_ascii_ws(mut b: &[u8]) -> &[u8] {
    while let Some((first, rest)) = b.split_first() {
        if first.is_ascii_whitespace() {
            b = rest;
        } else {
            break;
        }
    }
    while let Some((last, rest)) = b.split_last() {
        if last.is_ascii_whitespace() {
            b = rest;
        } else {
            break;
        }
    }
    b
}

pub(crate) fn strip_whitespace(input: &[u8]) -> Vec<u8> {
    input
        .iter()
        .copied()
        .filter(|b| !matches!(b, b' ' | b'\t' | b'\r' | b'\n'))
        .collect()
}

pub(crate) fn decode_base64_flexible(b64: &[u8]) -> Result<Vec<u8>, String> {
    if b64.is_empty() {
        return Err("empty base64 input".to_string());
    }
    let mut last_err = String::new();
    for enc in [&STANDARD, &STANDARD_NO_PAD, &URL_SAFE, &URL_SAFE_NO_PAD] {
        match enc.decode(b64) {
            Ok(out) => return Ok(out),
            Err(e) => last_err = e.to_string(),
        }
    }
    Err(last_err)
}

fn merge_package_fallbacks(pkg: &mut ExportPackage) {
    if pkg.meta.version.is_empty() && !pkg.version.is_empty() {
        pkg.meta.version = pkg.version.clone();
    }
    if pkg.meta.streamer_bot_version.is_empty() && !pkg.exported_from.is_empty() {
        pkg.meta.streamer_bot_version = pkg.exported_from.clone();
    }
    if pkg.meta.name.is_empty() {
        pkg.meta.name = pkg.name.clone();
    }
    if pkg.meta.author.is_empty() {
        pkg.meta.author = pkg.author.clone();
    }
    if pkg.meta.description.is_empty() {
        pkg.meta.description = pkg.description.clone();
    }
    if pkg.data.actions.is_empty() && !pkg.actions.is_empty() {
        pkg.data.actions = pkg.actions.clone();
    }
    if pkg.data.commands.is_empty() && !pkg.commands.is_empty() {
        pkg.data.commands = pkg.commands.clone();
    }
    if pkg.data.timers.is_empty() && !pkg.timers.is_empty() {
        pkg.data.timers = pkg.timers.clone();
    }
    if pkg.data.queues.is_empty() && !pkg.queues.is_empty() {
        pkg.data.queues = pkg.queues.clone();
    }
}

fn flatten_raw_map(val: Value) -> Result<Map<String, Value>, String> {
    let mut raw = match val {
        Value::Object(m) => m,
        other => return Err(format!("expected JSON object, got {other}")),
    };
    if let Some(Value::Object(nested)) = raw.get("data").cloned() {
        for (k, v) in nested {
            raw.entry(k).or_insert(v);
        }
    }
    Ok(raw)
}

pub(crate) fn lookup_raw_fold<'a>(raw: &'a Map<String, Value>, keys: &[&str]) -> Option<&'a Value> {
    if raw.is_empty() {
        return None;
    }
    for &k in keys {
        if let Some(v) = raw.get(k) {
            if !v.is_null() {
                return Some(v);
            }
        }
    }
    for &k in keys {
        for (rk, rv) in raw {
            if rk.eq_ignore_ascii_case(k) && !rv.is_null() {
                return Some(rv);
            }
        }
    }
    None
}

pub(crate) fn raw_string(raw: &Map<String, Value>, keys: &[&str]) -> String {
    let Some(v) = lookup_raw_fold(raw, keys) else {
        return String::new();
    };
    match v {
        Value::String(s) => s.clone(),
        Value::Number(n) => format_json_number(n),
        Value::Bool(b) => b.to_string(),
        _ => String::new(),
    }
}

pub(crate) fn raw_int(raw: &Map<String, Value>, keys: &[&str]) -> Option<i64> {
    let v = lookup_raw_fold(raw, keys)?;
    match v {
        Value::Number(n) => n.as_i64().or_else(|| n.as_f64().map(|f| f as i64)),
        Value::String(s) => s.trim().parse::<i64>().ok(),
        _ => None,
    }
}

pub(crate) fn raw_float(raw: &Map<String, Value>, keys: &[&str]) -> Option<f64> {
    let v = lookup_raw_fold(raw, keys)?;
    match v {
        Value::Number(n) => n.as_f64(),
        Value::String(s) => s.trim().parse::<f64>().ok(),
        _ => None,
    }
}

pub(crate) fn raw_bool(raw: &Map<String, Value>, keys: &[&str]) -> Option<bool> {
    let v = lookup_raw_fold(raw, keys)?;
    match v {
        Value::Bool(b) => Some(*b),
        Value::Number(n) => n.as_f64().map(|f| f != 0.0),
        Value::String(s) => match s.trim().to_ascii_lowercase().as_str() {
            "1" | "t" | "true" => Some(true),
            "0" | "f" | "false" => Some(false),
            _ => None,
        },
        _ => None,
    }
}

pub(crate) fn raw_string_slice(raw: &Map<String, Value>, keys: &[&str]) -> Vec<String> {
    let Some(v) = lookup_raw_fold(raw, keys) else {
        return Vec::new();
    };
    match v {
        Value::Array(items) => items
            .iter()
            .filter_map(|it| it.as_str())
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
            .collect(),
        Value::String(s) => s
            .split(',')
            .map(str::trim)
            .filter(|p| !p.is_empty())
            .map(str::to_string)
            .collect(),
        _ => Vec::new(),
    }
}

pub(crate) fn raw_string_map(
    raw: &Map<String, Value>,
    keys: &[&str],
) -> std::collections::BTreeMap<String, String> {
    let mut out = std::collections::BTreeMap::new();
    let Some(Value::Object(m)) = lookup_raw_fold(raw, keys) else {
        return out;
    };
    for (k, rv) in m {
        if rv.is_null() {
            continue;
        }
        let s = match rv {
            Value::String(s) => s.clone(),
            Value::Number(n) => format_json_number(n),
            Value::Bool(b) => b.to_string(),
            other => other.to_string(),
        };
        out.insert(k.clone(), s);
    }
    out
}

pub(crate) fn format_json_number(n: &serde_json::Number) -> String {
    if let Some(i) = n.as_i64() {
        return i.to_string();
    }
    if let Some(u) = n.as_u64() {
        return u.to_string();
    }
    if let Some(f) = n.as_f64() {
        // Match Go strconv.FormatFloat(val, 'f', -1, 64) for integral floats.
        if f.fract() == 0.0 && f.is_finite() && f.abs() < 1e15 {
            return format!("{}", f as i64);
        }
        return format!("{f}");
    }
    n.to_string()
}
