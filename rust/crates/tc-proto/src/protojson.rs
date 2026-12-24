//! Canonical ProtoJSON helpers for `towncrier.control.v1`, matching Go's
//! `protojson.MarshalOptions{EmitUnpopulated: true}` and
//! `protojson.UnmarshalOptions{DiscardUnknown: true}`.

use serde_json::{json, Map, Value};
use thiserror::Error;

use crate::control::v1::{
    client_envelope, server_envelope, ClientEnvelope, CycleTtsModeCommand, GetStateCommand,
    PanicAction, PanicCommand, QueueAction, QueueActionCommand, ServerEnvelope, SetTtsModeCommand,
    SetVolumeCommand, SpeakCommand, SpeechEvent, StateSnapshot, TtsOutputMode,
};

#[derive(Debug, Error)]
pub enum ProtoJsonError {
    #[error("json error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("invalid field {field}: {message}")]
    InvalidField {
        field: &'static str,
        message: String,
    },
    #[error("multiple oneof fields set for {0}")]
    MultipleOneof(&'static str),
}

/// Convert `TtsOutputMode` to its canonical protobuf enum name.
pub fn tts_output_mode_to_str(mode: TtsOutputMode) -> &'static str {
    match mode {
        TtsOutputMode::Unspecified => "TTS_OUTPUT_MODE_UNSPECIFIED",
        TtsOutputMode::AlwaysOn => "TTS_OUTPUT_MODE_ALWAYS_ON",
        TtsOutputMode::AutoIdle => "TTS_OUTPUT_MODE_AUTO_IDLE",
        TtsOutputMode::AlwaysOff => "TTS_OUTPUT_MODE_ALWAYS_OFF",
    }
}

/// Parse `TtsOutputMode` from either enum string name or integer value.
pub fn tts_output_mode_from_json(val: &Value) -> Result<TtsOutputMode, ProtoJsonError> {
    match val {
        Value::String(s) => match s.as_str() {
            "TTS_OUTPUT_MODE_UNSPECIFIED" => Ok(TtsOutputMode::Unspecified),
            "TTS_OUTPUT_MODE_ALWAYS_ON" => Ok(TtsOutputMode::AlwaysOn),
            "TTS_OUTPUT_MODE_AUTO_IDLE" => Ok(TtsOutputMode::AutoIdle),
            "TTS_OUTPUT_MODE_ALWAYS_OFF" => Ok(TtsOutputMode::AlwaysOff),
            other => Err(ProtoJsonError::InvalidField {
                field: "mode",
                message: format!("unknown TTSOutputMode {other:?}"),
            }),
        },
        Value::Number(n) => {
            let v = n.as_i64().ok_or_else(|| ProtoJsonError::InvalidField {
                field: "mode",
                message: format!("non-integer TTSOutputMode {n}"),
            })?;
            TtsOutputMode::try_from(v as i32).map_err(|_| ProtoJsonError::InvalidField {
                field: "mode",
                message: format!("unknown TTSOutputMode number {v}"),
            })
        }
        other => Err(ProtoJsonError::InvalidField {
            field: "mode",
            message: format!("expected string or number, got {other}"),
        }),
    }
}

/// Convert `PanicAction` to its canonical protobuf enum name.
pub fn panic_action_to_str(action: PanicAction) -> &'static str {
    match action {
        PanicAction::Unspecified => "PANIC_ACTION_UNSPECIFIED",
        PanicAction::Toggle => "PANIC_ACTION_TOGGLE",
        PanicAction::Mute => "PANIC_ACTION_MUTE",
        PanicAction::Clear => "PANIC_ACTION_CLEAR",
    }
}

/// Parse `PanicAction` from either enum string name or integer value.
pub fn panic_action_from_json(val: &Value) -> Result<PanicAction, ProtoJsonError> {
    match val {
        Value::String(s) => match s.as_str() {
            "PANIC_ACTION_UNSPECIFIED" => Ok(PanicAction::Unspecified),
            "PANIC_ACTION_TOGGLE" => Ok(PanicAction::Toggle),
            "PANIC_ACTION_MUTE" => Ok(PanicAction::Mute),
            "PANIC_ACTION_CLEAR" => Ok(PanicAction::Clear),
            other => Err(ProtoJsonError::InvalidField {
                field: "action",
                message: format!("unknown PanicAction {other:?}"),
            }),
        },
        Value::Number(n) => {
            let v = n.as_i64().ok_or_else(|| ProtoJsonError::InvalidField {
                field: "action",
                message: format!("non-integer PanicAction {n}"),
            })?;
            PanicAction::try_from(v as i32).map_err(|_| ProtoJsonError::InvalidField {
                field: "action",
                message: format!("unknown PanicAction number {v}"),
            })
        }
        other => Err(ProtoJsonError::InvalidField {
            field: "action",
            message: format!("expected string or number, got {other}"),
        }),
    }
}

/// Convert `QueueAction` to its canonical protobuf enum name.
pub fn queue_action_to_str(action: QueueAction) -> &'static str {
    match action {
        QueueAction::Unspecified => "QUEUE_ACTION_UNSPECIFIED",
        QueueAction::Pause => "QUEUE_ACTION_PAUSE",
        QueueAction::Resume => "QUEUE_ACTION_RESUME",
        QueueAction::Skip => "QUEUE_ACTION_SKIP",
        QueueAction::Clear => "QUEUE_ACTION_CLEAR",
    }
}

/// Parse `QueueAction` from either enum string name or integer value.
pub fn queue_action_from_json(val: &Value) -> Result<QueueAction, ProtoJsonError> {
    match val {
        Value::String(s) => match s.as_str() {
            "QUEUE_ACTION_UNSPECIFIED" => Ok(QueueAction::Unspecified),
            "QUEUE_ACTION_PAUSE" => Ok(QueueAction::Pause),
            "QUEUE_ACTION_RESUME" => Ok(QueueAction::Resume),
            "QUEUE_ACTION_SKIP" => Ok(QueueAction::Skip),
            "QUEUE_ACTION_CLEAR" => Ok(QueueAction::Clear),
            other => Err(ProtoJsonError::InvalidField {
                field: "action",
                message: format!("unknown QueueAction {other:?}"),
            }),
        },
        Value::Number(n) => {
            let v = n.as_i64().ok_or_else(|| ProtoJsonError::InvalidField {
                field: "action",
                message: format!("non-integer QueueAction {n}"),
            })?;
            QueueAction::try_from(v as i32).map_err(|_| ProtoJsonError::InvalidField {
                field: "action",
                message: format!("unknown QueueAction number {v}"),
            })
        }
        other => Err(ProtoJsonError::InvalidField {
            field: "action",
            message: format!("expected string or number, got {other}"),
        }),
    }
}

fn get_str(map: &Map<String, Value>, camel: &str, snake: &str) -> String {
    map.get(camel)
        .or_else(|| map.get(snake))
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

fn get_bool(map: &Map<String, Value>, camel: &str, snake: &str) -> bool {
    map.get(camel)
        .or_else(|| map.get(snake))
        .and_then(Value::as_bool)
        .unwrap_or(false)
}

fn get_i32(
    map: &Map<String, Value>,
    camel: &str,
    snake: &str,
) -> Result<Option<i32>, ProtoJsonError> {
    let Some(v) = map.get(camel).or_else(|| map.get(snake)) else {
        return Ok(None);
    };
    if v.is_null() {
        return Ok(None);
    }
    if let Some(i) = v.as_i64() {
        return Ok(Some(i as i32));
    }
    if let Some(s) = v.as_str() {
        let parsed = s.parse::<i32>().map_err(|e| ProtoJsonError::InvalidField {
            field: "int32",
            message: e.to_string(),
        })?;
        return Ok(Some(parsed));
    }
    Err(ProtoJsonError::InvalidField {
        field: "int32",
        message: format!("expected integer, got {v}"),
    })
}

fn get_i64(
    map: &Map<String, Value>,
    camel: &str,
    snake: &str,
) -> Result<Option<i64>, ProtoJsonError> {
    let Some(v) = map.get(camel).or_else(|| map.get(snake)) else {
        return Ok(None);
    };
    if v.is_null() {
        return Ok(None);
    }
    if let Some(i) = v.as_i64() {
        return Ok(Some(i));
    }
    if let Some(s) = v.as_str() {
        let parsed = s.parse::<i64>().map_err(|e| ProtoJsonError::InvalidField {
            field: "int64",
            message: e.to_string(),
        })?;
        return Ok(Some(parsed));
    }
    Err(ProtoJsonError::InvalidField {
        field: "int64",
        message: format!("expected int64, got {v}"),
    })
}

fn get_f32(
    map: &Map<String, Value>,
    camel: &str,
    snake: &str,
) -> Result<Option<f32>, ProtoJsonError> {
    let Some(v) = map.get(camel).or_else(|| map.get(snake)) else {
        return Ok(None);
    };
    if v.is_null() {
        return Ok(None);
    }
    if let Some(f) = v.as_f64() {
        return Ok(Some(f as f32));
    }
    if let Some(s) = v.as_str() {
        let parsed = s.parse::<f32>().map_err(|e| ProtoJsonError::InvalidField {
            field: "float",
            message: e.to_string(),
        })?;
        return Ok(Some(parsed));
    }
    Err(ProtoJsonError::InvalidField {
        field: "float",
        message: format!("expected number, got {v}"),
    })
}

/// Encode `ServerEnvelope` as canonical ProtoJSON with `EmitUnpopulated: true`.
/// Note: protobuf JSON encodes `int64` fields (like `idleSeconds`) as decimal strings.
pub fn server_envelope_to_json(env: &ServerEnvelope) -> Value {
    let mut map = Map::new();
    map.insert("requestId".to_string(), json!(env.request_id));
    map.insert("ok".to_string(), json!(env.ok));
    map.insert("error".to_string(), json!(env.error));
    match &env.payload {
        Some(server_envelope::Payload::State(st)) => {
            map.insert("state".to_string(), state_snapshot_to_json(st));
        }
        Some(server_envelope::Payload::SpeechEvent(ev)) => {
            map.insert("speechEvent".to_string(), speech_event_to_json(ev));
        }
        None => {}
    }
    Value::Object(map)
}

pub fn server_envelope_to_json_bytes(env: &ServerEnvelope) -> Result<Vec<u8>, ProtoJsonError> {
    Ok(serde_json::to_vec(&server_envelope_to_json(env))?)
}

pub fn state_snapshot_to_json(st: &StateSnapshot) -> Value {
    let mode = TtsOutputMode::try_from(st.output_mode).unwrap_or(TtsOutputMode::Unspecified);
    json!({
        "ttsEnabled": st.tts_enabled,
        "outputMode": tts_output_mode_to_str(mode),
        "userIdle": st.user_idle,
        "idleSeconds": st.idle_seconds.to_string(),
        "idleTimeoutSeconds": st.idle_timeout_seconds,
        "speakingActive": st.speaking_active,
        "paused": st.paused,
        "panicked": st.panicked,
        "queueDepth": st.queue_depth,
        "volume": st.volume,
        "currentVoice": st.current_voice,
        "currentlySpeaking": st.currently_speaking,
    })
}

pub fn speech_event_to_json(ev: &SpeechEvent) -> Value {
    json!({
        "id": ev.id,
        "text": ev.text,
        "voiceId": ev.voice_id,
        "username": ev.username,
        "platform": ev.platform,
        "finished": ev.finished,
    })
}

/// Decode `ServerEnvelope` from canonical ProtoJSON (discarding unknown fields).
pub fn server_envelope_from_json_bytes(bytes: &[u8]) -> Result<ServerEnvelope, ProtoJsonError> {
    let val: Value = serde_json::from_slice(bytes)?;
    let map = val
        .as_object()
        .ok_or_else(|| ProtoJsonError::InvalidField {
            field: "ServerEnvelope",
            message: "expected JSON object".to_string(),
        })?;
    let request_id = get_str(map, "requestId", "request_id");
    let ok = get_bool(map, "ok", "ok");
    let error = get_str(map, "error", "error");

    let mut payload = None;
    if let Some(st_val) = map.get("state").filter(|v| !v.is_null()) {
        payload = Some(server_envelope::Payload::State(state_snapshot_from_json(
            st_val,
        )?));
    }
    if let Some(ev_val) = map
        .get("speechEvent")
        .or_else(|| map.get("speech_event"))
        .filter(|v| !v.is_null())
    {
        if payload.is_some() {
            return Err(ProtoJsonError::MultipleOneof("ServerEnvelope.payload"));
        }
        payload = Some(server_envelope::Payload::SpeechEvent(
            speech_event_from_json(ev_val)?,
        ));
    }

    Ok(ServerEnvelope {
        request_id,
        ok,
        error,
        payload,
    })
}

fn state_snapshot_from_json(val: &Value) -> Result<StateSnapshot, ProtoJsonError> {
    let map = val
        .as_object()
        .ok_or_else(|| ProtoJsonError::InvalidField {
            field: "state",
            message: "expected JSON object".to_string(),
        })?;
    let output_mode = match map.get("outputMode").or_else(|| map.get("output_mode")) {
        Some(v) if !v.is_null() => tts_output_mode_from_json(v)? as i32,
        _ => TtsOutputMode::Unspecified as i32,
    };
    Ok(StateSnapshot {
        tts_enabled: get_bool(map, "ttsEnabled", "tts_enabled"),
        output_mode,
        user_idle: get_bool(map, "userIdle", "user_idle"),
        idle_seconds: get_i64(map, "idleSeconds", "idle_seconds")?.unwrap_or(0),
        idle_timeout_seconds: get_i32(map, "idleTimeoutSeconds", "idle_timeout_seconds")?
            .unwrap_or(0),
        speaking_active: get_bool(map, "speakingActive", "speaking_active"),
        paused: get_bool(map, "paused", "paused"),
        panicked: get_bool(map, "panicked", "panicked"),
        queue_depth: get_i32(map, "queueDepth", "queue_depth")?.unwrap_or(0),
        volume: get_f32(map, "volume", "volume")?.unwrap_or(0.0),
        current_voice: get_str(map, "currentVoice", "current_voice"),
        currently_speaking: get_str(map, "currentlySpeaking", "currently_speaking"),
    })
}

fn speech_event_from_json(val: &Value) -> Result<SpeechEvent, ProtoJsonError> {
    let map = val
        .as_object()
        .ok_or_else(|| ProtoJsonError::InvalidField {
            field: "speechEvent",
            message: "expected JSON object".to_string(),
        })?;
    Ok(SpeechEvent {
        id: get_str(map, "id", "id"),
        text: get_str(map, "text", "text"),
        voice_id: get_str(map, "voiceId", "voice_id"),
        username: get_str(map, "username", "username"),
        platform: get_str(map, "platform", "platform"),
        finished: get_bool(map, "finished", "finished"),
    })
}

/// Encode `ClientEnvelope` as canonical ProtoJSON with `EmitUnpopulated: true`.
pub fn client_envelope_to_json(env: &ClientEnvelope) -> Value {
    let mut map = Map::new();
    map.insert("requestId".to_string(), json!(env.request_id));
    match &env.command {
        Some(client_envelope::Command::GetState(_)) => {
            map.insert("getState".to_string(), json!({}));
        }
        Some(client_envelope::Command::SetTtsMode(cmd)) => {
            let mode = TtsOutputMode::try_from(cmd.mode).unwrap_or(TtsOutputMode::Unspecified);
            let mut inner = Map::new();
            inner.insert("mode".to_string(), json!(tts_output_mode_to_str(mode)));
            if let Some(secs) = cmd.idle_timeout_seconds {
                inner.insert("idleTimeoutSeconds".to_string(), json!(secs));
            }
            map.insert("setTtsMode".to_string(), Value::Object(inner));
        }
        Some(client_envelope::Command::CycleTtsMode(_)) => {
            map.insert("cycleTtsMode".to_string(), json!({}));
        }
        Some(client_envelope::Command::Speak(cmd)) => {
            map.insert("speak".to_string(), speak_command_to_json(cmd));
        }
        Some(client_envelope::Command::Panic(cmd)) => {
            let action = PanicAction::try_from(cmd.action).unwrap_or(PanicAction::Unspecified);
            map.insert(
                "panic".to_string(),
                json!({ "action": panic_action_to_str(action) }),
            );
        }
        Some(client_envelope::Command::QueueAction(cmd)) => {
            let action = QueueAction::try_from(cmd.action).unwrap_or(QueueAction::Unspecified);
            map.insert(
                "queueAction".to_string(),
                json!({ "action": queue_action_to_str(action) }),
            );
        }
        Some(client_envelope::Command::SetVolume(cmd)) => {
            let mut inner = Map::new();
            if let Some(v) = cmd.volume {
                inner.insert("volume".to_string(), json!(v));
            }
            if let Some(d) = cmd.delta {
                inner.insert("delta".to_string(), json!(d));
            }
            map.insert("setVolume".to_string(), Value::Object(inner));
        }
        None => {}
    }
    Value::Object(map)
}

pub fn client_envelope_to_json_bytes(env: &ClientEnvelope) -> Result<Vec<u8>, ProtoJsonError> {
    Ok(serde_json::to_vec(&client_envelope_to_json(env))?)
}

pub fn speak_command_to_json(cmd: &SpeakCommand) -> Value {
    json!({
        "text": cmd.text,
        "voiceId": cmd.voice_id,
        "speed": cmd.speed,
        "priority": cmd.priority,
        "username": cmd.username,
    })
}

/// Decode `SpeakCommand` from canonical ProtoJSON (discarding unknown fields).
pub fn speak_command_from_json_bytes(bytes: &[u8]) -> Result<SpeakCommand, ProtoJsonError> {
    let val: Value = serde_json::from_slice(bytes)?;
    speak_command_from_json(&val)
}

fn speak_command_from_json(val: &Value) -> Result<SpeakCommand, ProtoJsonError> {
    let map = val
        .as_object()
        .ok_or_else(|| ProtoJsonError::InvalidField {
            field: "speak",
            message: "expected JSON object".to_string(),
        })?;
    Ok(SpeakCommand {
        text: get_str(map, "text", "text"),
        voice_id: get_str(map, "voiceId", "voice_id"),
        speed: get_f32(map, "speed", "speed")?.unwrap_or(0.0),
        priority: get_i32(map, "priority", "priority")?.unwrap_or(0),
        username: get_str(map, "username", "username"),
    })
}

/// Decode `ClientEnvelope` from canonical ProtoJSON (discarding unknown fields).
pub fn client_envelope_from_json_bytes(bytes: &[u8]) -> Result<ClientEnvelope, ProtoJsonError> {
    let val: Value = serde_json::from_slice(bytes)?;
    let map = val
        .as_object()
        .ok_or_else(|| ProtoJsonError::InvalidField {
            field: "ClientEnvelope",
            message: "expected JSON object".to_string(),
        })?;
    let request_id = get_str(map, "requestId", "request_id");
    let mut command = None;

    macro_rules! set_cmd {
        ($variant:expr) => {
            if command.is_some() {
                return Err(ProtoJsonError::MultipleOneof("ClientEnvelope.command"));
            }
            command = Some($variant);
        };
    }

    if map
        .get("getState")
        .or_else(|| map.get("get_state"))
        .is_some_and(|v| !v.is_null())
    {
        set_cmd!(client_envelope::Command::GetState(GetStateCommand {}));
    }
    if let Some(v) = map
        .get("setTtsMode")
        .or_else(|| map.get("set_tts_mode"))
        .filter(|v| !v.is_null())
    {
        let inner = v.as_object().ok_or_else(|| ProtoJsonError::InvalidField {
            field: "setTtsMode",
            message: "expected JSON object".to_string(),
        })?;
        let mode = match inner.get("mode") {
            Some(mv) if !mv.is_null() => tts_output_mode_from_json(mv)? as i32,
            _ => TtsOutputMode::Unspecified as i32,
        };
        let idle_timeout_seconds = get_i32(inner, "idleTimeoutSeconds", "idle_timeout_seconds")?;
        set_cmd!(client_envelope::Command::SetTtsMode(SetTtsModeCommand {
            mode,
            idle_timeout_seconds,
        }));
    }
    if map
        .get("cycleTtsMode")
        .or_else(|| map.get("cycle_tts_mode"))
        .is_some_and(|v| !v.is_null())
    {
        set_cmd!(client_envelope::Command::CycleTtsMode(
            CycleTtsModeCommand {}
        ));
    }
    if let Some(v) = map.get("speak").filter(|v| !v.is_null()) {
        set_cmd!(client_envelope::Command::Speak(speak_command_from_json(v)?));
    }
    if let Some(v) = map.get("panic").filter(|v| !v.is_null()) {
        let inner = v.as_object().ok_or_else(|| ProtoJsonError::InvalidField {
            field: "panic",
            message: "expected JSON object".to_string(),
        })?;
        let action = match inner.get("action") {
            Some(av) if !av.is_null() => panic_action_from_json(av)? as i32,
            _ => PanicAction::Unspecified as i32,
        };
        set_cmd!(client_envelope::Command::Panic(PanicCommand { action }));
    }
    if let Some(v) = map
        .get("queueAction")
        .or_else(|| map.get("queue_action"))
        .filter(|v| !v.is_null())
    {
        let inner = v.as_object().ok_or_else(|| ProtoJsonError::InvalidField {
            field: "queueAction",
            message: "expected JSON object".to_string(),
        })?;
        let action = match inner.get("action") {
            Some(av) if !av.is_null() => queue_action_from_json(av)? as i32,
            _ => QueueAction::Unspecified as i32,
        };
        set_cmd!(client_envelope::Command::QueueAction(QueueActionCommand {
            action
        }));
    }
    if let Some(v) = map
        .get("setVolume")
        .or_else(|| map.get("set_volume"))
        .filter(|v| !v.is_null())
    {
        let inner = v.as_object().ok_or_else(|| ProtoJsonError::InvalidField {
            field: "setVolume",
            message: "expected JSON object".to_string(),
        })?;
        let volume = get_f32(inner, "volume", "volume")?;
        let delta = get_f32(inner, "delta", "delta")?;
        set_cmd!(client_envelope::Command::SetVolume(SetVolumeCommand {
            volume,
            delta,
        }));
    }

    Ok(ClientEnvelope {
        request_id,
        command,
    })
}
