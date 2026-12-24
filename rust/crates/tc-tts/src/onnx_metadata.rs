//! Pure-Rust streaming ONNX `ModelProto` metadata reader.
//!
//! Seeks directly past graph initializers/weights so only field 14 (`metadata_props`)
//! is read into RAM (zero weight allocation).
//!
//! Ported from Go `pkg/tts/onnx_metadata.go`.

use std::collections::BTreeMap;
use std::fs::File;
use std::io::{self, Read, Seek, SeekFrom};
use std::path::Path;

use crate::engine::{resolve_speaker_id_for_model, voice_id_from_label};
use crate::error::{Result, TtsError};

const MAX_ONNX_METADATA_ENTRY_BYTES: u64 = 4 << 20;

/// Reads top-level `metadata_props` entries from an ONNX `ModelProto` file
/// without loading graph weights into memory.
pub fn read_onnx_metadata(model_path: &Path) -> Result<BTreeMap<String, String>> {
    if model_path.as_os_str().is_empty() {
        return Err(TtsError::Invalid("empty ONNX model path".to_string()));
    }
    let file = File::open(model_path)?;
    read_onnx_metadata_reader(file)
}

/// Reads top-level `metadata_props` entries from any `Read + Seek` ONNX stream.
pub fn read_onnx_metadata_reader<R: Read + Seek>(mut r: R) -> Result<BTreeMap<String, String>> {
    let total_size = r
        .seek(SeekFrom::End(0))
        .map_err(|e| TtsError::Invalid(format!("seek ONNX end: {e}")))?;
    r.seek(SeekFrom::Start(0))
        .map_err(|e| TtsError::Invalid(format!("seek ONNX start: {e}")))?;

    let mut meta = BTreeMap::new();
    loop {
        let tag = match read_varint(&mut r)? {
            Some(t) => t,
            None => break,
        };
        let field_num = tag >> 3;
        let wire_type = tag & 0x7;
        if field_num == 0 {
            return Err(TtsError::Invalid(
                "invalid ONNX protobuf field number 0".to_string(),
            ));
        }

        match wire_type {
            0 => {
                // Varint
                if read_varint(&mut r)?.is_none() {
                    return Err(TtsError::Invalid(format!(
                        "unexpected EOF reading ONNX varint field {field_num}"
                    )));
                }
            }
            1 => {
                // 64-bit fixed
                skip_onnx_bytes(&mut r, 8, total_size).map_err(|e| {
                    TtsError::Invalid(format!("skip ONNX 64-bit field {field_num}: {e}"))
                })?;
            }
            5 => {
                // 32-bit fixed
                skip_onnx_bytes(&mut r, 4, total_size).map_err(|e| {
                    TtsError::Invalid(format!("skip ONNX 32-bit field {field_num}: {e}"))
                })?;
            }
            2 => {
                // Length-delimited
                let length = read_varint(&mut r)?.ok_or_else(|| {
                    TtsError::Invalid(format!(
                        "unexpected EOF reading ONNX length for field {field_num}"
                    ))
                })?;
                let cur_pos = r.stream_position().map_err(|e| {
                    TtsError::Invalid(format!("query ONNX offset for field {field_num}: {e}"))
                })?;
                if cur_pos > total_size || length > total_size - cur_pos {
                    return Err(TtsError::Invalid(format!(
                        "ONNX field {field_num} length {length} exceeds remaining bytes"
                    )));
                }

                // Field 14 on onnx.ModelProto is repeated StringStringEntryProto metadata_props.
                if field_num == 14 && length <= MAX_ONNX_METADATA_ENTRY_BYTES {
                    let mut buf = vec![0u8; length as usize];
                    r.read_exact(&mut buf).map_err(|e| {
                        TtsError::Invalid(format!("read ONNX metadata_props entry: {e}"))
                    })?;
                    let (k, v) = parse_onnx_string_entry(&buf).map_err(|e| {
                        TtsError::Invalid(format!("parse ONNX metadata_props entry: {e}"))
                    })?;
                    if !k.is_empty() {
                        meta.insert(k, v);
                    }
                    continue;
                }

                let skip = i64::try_from(length).map_err(|_| {
                    TtsError::Invalid(format!("ONNX field {field_num} length overflows i64"))
                })?;
                r.seek(SeekFrom::Current(skip))
                    .map_err(|e| TtsError::Invalid(format!("skip ONNX field {field_num}: {e}")))?;
            }
            _ => {
                return Err(TtsError::Invalid(format!(
                    "invalid ONNX protobuf wire type {wire_type}"
                )));
            }
        }
    }

    Ok(meta)
}

fn skip_onnx_bytes<R: Seek>(r: &mut R, n: u64, total_size: u64) -> io::Result<()> {
    let cur_pos = r.stream_position()?;
    if cur_pos > total_size || n > total_size - cur_pos {
        return Err(io::Error::new(
            io::ErrorKind::UnexpectedEof,
            "unexpected EOF",
        ));
    }
    r.seek(SeekFrom::Current(n as i64))?;
    Ok(())
}

pub(crate) fn read_varint<R: Read>(r: &mut R) -> Result<Option<u64>> {
    let mut val = 0u64;
    let mut shift = 0u32;
    let mut buf = [0u8; 1];
    for i in 0..10 {
        match r.read(&mut buf)? {
            0 => {
                if i == 0 {
                    return Ok(None);
                }
                return Err(TtsError::Io(io::Error::new(
                    io::ErrorKind::UnexpectedEof,
                    "truncated ONNX varint",
                )));
            }
            _ => {
                let b = buf[0];
                if i == 9 && b > 1 {
                    return Err(TtsError::Invalid("ONNX varint overflow".to_string()));
                }
                val |= u64::from(b & 0x7f) << shift;
                if b & 0x80 == 0 {
                    return Ok(Some(val));
                }
                shift += 7;
            }
        }
    }
    Err(TtsError::Invalid("ONNX varint overflow".to_string()))
}

pub(crate) fn decode_uvarint_slice(buf: &[u8]) -> Option<(u64, usize)> {
    let mut val = 0u64;
    let mut shift = 0u32;
    for (i, &b) in buf.iter().take(10).enumerate() {
        if i == 9 && b > 1 {
            return None;
        }
        val |= u64::from(b & 0x7f) << shift;
        if b & 0x80 == 0 {
            return Some((val, i + 1));
        }
        shift += 7;
    }
    None
}

pub(crate) fn read_varint_at<R: Read + Seek>(r: &mut R, offset: u64) -> Result<(u64, usize)> {
    r.seek(SeekFrom::Start(offset))?;
    let mut buf = [0u8; 10];
    let mut filled = 0usize;
    while filled < buf.len() {
        match r.read(&mut buf[filled..])? {
            0 => break,
            n => {
                let end = filled + n;
                if buf[filled..end].iter().any(|&b| b & 0x80 == 0) {
                    filled = end;
                    break;
                }
                filled = end;
            }
        }
    }
    if filled == 0 {
        return Err(TtsError::Io(io::Error::new(
            io::ErrorKind::UnexpectedEof,
            "EOF reading varint",
        )));
    }
    decode_uvarint_slice(&buf[..filled])
        .ok_or_else(|| TtsError::Invalid("invalid ONNX varint".to_string()))
}

pub(crate) fn encode_uvarint(dst: &mut Vec<u8>, mut v: u64) {
    loop {
        let b = (v & 0x7f) as u8;
        v >>= 7;
        if v != 0 {
            dst.push(b | 0x80);
        } else {
            dst.push(b);
            break;
        }
    }
}

pub(crate) fn encode_onnx_string_entry(k: &str, v: &str) -> Vec<u8> {
    let mut out = Vec::with_capacity(k.len() + v.len() + 16);
    for (fn_num, s) in [(1u64, k), (2u64, v)] {
        encode_uvarint(&mut out, (fn_num << 3) | 2);
        encode_uvarint(&mut out, s.len() as u64);
        out.extend_from_slice(s.as_bytes());
    }
    out
}

pub(crate) fn parse_onnx_string_entry(mut buf: &[u8]) -> Result<(String, String)> {
    let mut key = String::new();
    let mut value = String::new();
    while !buf.is_empty() {
        let (tag, n) = decode_uvarint_slice(buf)
            .ok_or_else(|| TtsError::Invalid("invalid entry field tag".to_string()))?;
        buf = &buf[n..];

        let field_num = tag >> 3;
        let wire_type = tag & 0x7;
        if field_num == 0 {
            return Err(TtsError::Invalid(
                "invalid entry field number 0".to_string(),
            ));
        }

        match wire_type {
            0 => {
                let (_, vn) = decode_uvarint_slice(buf)
                    .ok_or_else(|| TtsError::Invalid("invalid entry varint".to_string()))?;
                buf = &buf[vn..];
            }
            1 => {
                if buf.len() < 8 {
                    return Err(TtsError::Io(io::Error::new(
                        io::ErrorKind::UnexpectedEof,
                        "truncated 64-bit entry field",
                    )));
                }
                buf = &buf[8..];
            }
            5 => {
                if buf.len() < 4 {
                    return Err(TtsError::Io(io::Error::new(
                        io::ErrorKind::UnexpectedEof,
                        "truncated 32-bit entry field",
                    )));
                }
                buf = &buf[4..];
            }
            2 => {
                let (length, ln) = decode_uvarint_slice(buf)
                    .ok_or_else(|| TtsError::Invalid("invalid entry length".to_string()))?;
                buf = &buf[ln..];
                if length > buf.len() as u64 {
                    return Err(TtsError::Io(io::Error::new(
                        io::ErrorKind::UnexpectedEof,
                        "truncated entry string",
                    )));
                }
                let len = length as usize;
                let s = String::from_utf8_lossy(&buf[..len]).into_owned();
                buf = &buf[len..];
                match field_num {
                    1 => key = s,
                    2 => value = s,
                    _ => {}
                }
            }
            _ => {
                return Err(TtsError::Invalid(format!(
                    "invalid entry wire type {wire_type}"
                )));
            }
        }
    }
    Ok((key, value))
}

/// Extracts a lowercase voice-name -> speaker-ID mapping from ONNX `metadata_props`.
/// Checks `"speaker2id"`, then `"id2speaker"`, then `"speaker_names"`.
pub fn parse_onnx_speaker_map(meta: &BTreeMap<String, String>) -> Option<BTreeMap<String, i32>> {
    if meta.is_empty() {
        return None;
    }

    if let Some(raw) = meta
        .get("speaker2id")
        .map(|s| s.trim())
        .filter(|s| !s.is_empty())
    {
        let mut out = BTreeMap::new();
        for entry in raw.split(',') {
            if let Some((name, id_str)) = entry.split_once("->") {
                let clean = name.trim().to_ascii_lowercase();
                if let Ok(id) = id_str.trim().parse::<i32>() {
                    if !clean.is_empty() && id >= 0 {
                        out.insert(clean, id);
                    }
                }
            }
        }
        if !out.is_empty() {
            return Some(out);
        }
    }

    if let Some(raw) = meta
        .get("id2speaker")
        .map(|s| s.trim())
        .filter(|s| !s.is_empty())
    {
        let mut out = BTreeMap::new();
        for entry in raw.split(',') {
            if let Some((id_str, name)) = entry.split_once("->") {
                let clean = name.trim().to_ascii_lowercase();
                if let Ok(id) = id_str.trim().parse::<i32>() {
                    if !clean.is_empty() && id >= 0 {
                        out.insert(clean, id);
                    }
                }
            }
        }
        if !out.is_empty() {
            return Some(out);
        }
    }

    if let Some(raw) = meta
        .get("speaker_names")
        .map(|s| s.trim())
        .filter(|s| !s.is_empty())
    {
        let mut out = BTreeMap::new();
        let mut idx = 0i32;
        for entry in raw.split(',') {
            let clean = entry.trim().to_ascii_lowercase();
            if !clean.is_empty() {
                out.insert(clean, idx);
                idx += 1;
            }
        }
        if !out.is_empty() {
            return Some(out);
        }
    }

    None
}

/// Reads the embedded speaker-name -> speaker-ID map from an ONNX model file.
pub fn read_onnx_speaker_map(model_path: &Path) -> Result<Option<BTreeMap<String, i32>>> {
    let meta = read_onnx_metadata(model_path)?;
    Ok(parse_onnx_speaker_map(&meta))
}

/// Resolves a Kokoro voice ID or label using the loaded model's embedded speaker map first,
/// falling back to [`resolve_speaker_id_for_model`] when metadata is unavailable.
pub fn resolve_kokoro_speaker_id(
    voice_id: &str,
    num_speakers: i32,
    model_speakers: Option<&BTreeMap<String, i32>>,
) -> i32 {
    let mut v = voice_id_from_label(voice_id);
    if let Some(rest) = v.strip_prefix("kokoro:") {
        v = rest.to_string();
    }
    if let Some(rest) = v.strip_prefix("kokoro_intl:") {
        v = rest.to_string();
    }

    let in_range = |id: i32| id >= 0 && (num_speakers <= 0 || id < num_speakers);

    if let Some(map) = model_speakers.filter(|m| !m.is_empty()) {
        if let Some(&id) = map.get(&v) {
            if in_range(id) {
                return id;
            }
        }
        if v == "af" {
            for alias in ["af_heart", "af_bella"] {
                if let Some(&id) = map.get(alias) {
                    if in_range(id) {
                        return id;
                    }
                }
            }
        }
        if v == "em_santa" {
            if let Some(&id) = map.get("em_alex") {
                if in_range(id) {
                    return id;
                }
            }
        }
    }

    resolve_speaker_id_for_model(voice_id, num_speakers)
}
