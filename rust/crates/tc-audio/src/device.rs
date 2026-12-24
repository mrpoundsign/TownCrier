//! Audio device descriptors, ID formatting/matching (including legacy double-hex),
//! and hardware-independent device enumeration traits.

use std::fmt;

use crate::error::AudioError;

/// Byte length of a raw miniaudio/WASAPI device ID buffer.
pub const DEVICE_ID_LEN: usize = 256;

/// Raw 256-byte audio device identifier matching `malgo.DeviceID`.
#[derive(Clone, Copy, PartialEq, Eq)]
pub struct DeviceId(pub [u8; DEVICE_ID_LEN]);

impl Default for DeviceId {
    fn default() -> Self {
        Self([0u8; DEVICE_ID_LEN])
    }
}

impl fmt::Debug for DeviceId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "DeviceId({})", format_device_id(self))
    }
}

impl fmt::Display for DeviceId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        // Matches malgo.DeviceID.String(): lowercase hex with trailing zero bytes trimmed.
        let end = self.0.iter().rposition(|&b| b != 0).map_or(0, |i| i + 1);
        f.write_str(&encode_hex(&self.0[..end]))
    }
}

/// Represents an enumerated audio playback or capture device.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DeviceInfo {
    pub id: String,
    pub name: String,
    pub is_default: bool,
}

/// Lowercase hexadecimal encoder avoiding extra crate dependencies.
pub fn encode_hex(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(HEX[(b >> 4) as usize] as char);
        out.push(HEX[(b & 0x0f) as usize] as char);
    }
    out
}

/// Decodes a hexadecimal string into raw bytes.
pub fn decode_hex(s: &str) -> Option<Vec<u8>> {
    let bytes = s.as_bytes();
    if !bytes.len().is_multiple_of(2) {
        return None;
    }
    let mut out = Vec::with_capacity(bytes.len() / 2);
    for pair in bytes.as_chunks::<2>().0 {
        let hi = hex_nibble(pair[0])?;
        let lo = hex_nibble(pair[1])?;
        out.push((hi << 4) | lo);
    }
    Some(out)
}

fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

/// Returns the canonical lowercase hexadecimal string for a `DeviceId` (trailing zero bytes trimmed).
pub fn format_device_id(id: &DeviceId) -> String {
    id.to_string()
}

/// Reports whether a `DeviceId` matches `target_id_hex`.
///
/// Supports canonical trimmed single-hex, full 256-byte single-hex, and legacy double-hex strings
/// produced by Go's `fmt.Sprintf("%x", id)` in older config files.
pub fn match_device_id(id: &DeviceId, target_id_hex: &str) -> bool {
    let target = target_id_hex.trim().to_ascii_lowercase();
    if target.is_empty() {
        return false;
    }
    let canonical = format_device_id(id);
    let full_hex = encode_hex(&id.0);

    if match_single_hex_device_id(&canonical, &full_hex, &target) {
        return true;
    }

    if let Some(decoded) = decode_hex(&target) {
        if !decoded.is_empty() {
            if let Ok(decoded_str) = std::str::from_utf8(&decoded) {
                if match_single_hex_device_id(
                    &canonical,
                    &full_hex,
                    &decoded_str.to_ascii_lowercase(),
                ) {
                    return true;
                }
            }
        }
    }
    false
}

/// Reports whether an enumerated device ID string (`canonical_hex`) matches `target_id_hex`,
/// supporting both canonical single-hex and legacy double-hex IDs.
pub fn match_hex_device_id_strings(canonical_hex: &str, target_id_hex: &str) -> bool {
    let c = canonical_hex.trim().to_ascii_lowercase();
    let t = target_id_hex.trim().to_ascii_lowercase();
    if c.is_empty() || t.is_empty() {
        return false;
    }
    if c == t {
        return true;
    }
    if let Some(decoded) = decode_hex(&t) {
        if !decoded.is_empty() {
            if let Ok(decoded_str) = std::str::from_utf8(&decoded) {
                if decoded_str.to_ascii_lowercase() == c {
                    return true;
                }
            }
        }
    }
    false
}

fn match_single_hex_device_id(canonical: &str, full_hex: &str, candidate: &str) -> bool {
    if candidate.is_empty() {
        return false;
    }
    if candidate == canonical || candidate == full_hex {
        return true;
    }
    if let Some(rest) = full_hex.strip_prefix(candidate) {
        if rest.bytes().all(|b| b == b'0') {
            return true;
        }
    }
    false
}

/// Hardware-independent trait for enumerating audio playback and capture devices.
pub trait DeviceEnumerator: Send + Sync {
    fn playback_devices(&self) -> Result<Vec<DeviceInfo>, AudioError>;
    fn capture_devices(&self) -> Result<Vec<DeviceInfo>, AudioError>;
}

/// No-op device enumerator returning empty lists without opening any OS audio backend.
#[derive(Debug, Default, Clone, Copy)]
pub struct NullDeviceEnumerator;

impl DeviceEnumerator for NullDeviceEnumerator {
    fn playback_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        Ok(Vec::new())
    }

    fn capture_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        Ok(Vec::new())
    }
}

/// Configurable mock device enumerator for headless tests and downstream crates.
#[derive(Debug, Default, Clone)]
pub struct MockDeviceEnumerator {
    playback: Vec<DeviceInfo>,
    capture: Vec<DeviceInfo>,
}

impl MockDeviceEnumerator {
    pub fn new(playback: Vec<DeviceInfo>, capture: Vec<DeviceInfo>) -> Self {
        Self { playback, capture }
    }
}

impl DeviceEnumerator for MockDeviceEnumerator {
    fn playback_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        Ok(self.playback.clone())
    }

    fn capture_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        Ok(self.capture.clone())
    }
}
