//! Binary `TCRP` preamble, bearer token framing, and length-prefixed Protobuf IPC.

use std::io::{Read, Write};

use prost::Message;
use thiserror::Error;

/// Plugin protocol major version implemented by this SDK.
pub const ABI_MAJOR: u32 = 1;
/// Plugin protocol minor version implemented by this SDK.
pub const ABI_MINOR: u32 = 0;
/// Plugin protocol patch version implemented by this SDK.
pub const ABI_PATCH: u32 = 0;

/// Maximum size of a single length-prefixed Protobuf frame across native TCP IPC (16 MiB).
pub const MAX_FRAME_BYTES: usize = 16 * 1024 * 1024;

/// Maximum allowed bearer token length in the `TCRP` preamble.
pub const MAX_PREAMBLE_TOKEN_BYTES: usize = 4096;

/// Environment variable holding the host loopback TCP address for native plugins.
pub const ENV_IPC_ADDR: &str = "TOWNCRIER_IPC_ADDR";
/// Environment variable holding the per-launch authentication token for native plugins.
pub const ENV_IPC_TOKEN: &str = "TOWNCRIER_IPC_TOKEN";

/// Magic bytes identifying the binary pre-Protobuf handshake header on native TCP connections.
pub const PREAMBLE_MAGIC: [u8; 4] = *b"TCRP";

/// Fixed byte length of the `TCRP` preamble header before the variable-length token.
pub const PREAMBLE_HEADER_LEN: usize = 12;

/// Parsed pre-Protobuf `TCRP` handshake header.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Preamble {
    pub major: u16,
    pub min_host_minor: u16,
    pub token: String,
}

/// Errors produced while reading or writing `TCRP` preambles or Protobuf frames.
#[derive(Debug, Error)]
pub enum FramingError {
    #[error("I/O error: {0}")]
    Io(#[from] std::io::Error),
    #[error("frame size {size} exceeds maximum {max} bytes")]
    FrameTooLarge { size: usize, max: usize },
    #[error("invalid preamble magic {0:?} (expected TCRP)")]
    InvalidMagic([u8; 4]),
    #[error("preamble token too long: {0} bytes")]
    TokenTooLong(usize),
    #[error("invalid UTF-8 in preamble token: {0}")]
    InvalidTokenUtf8(#[from] std::string::FromUtf8Error),
    #[error("unmarshal frame: {0}")]
    Decode(#[from] prost::DecodeError),
}

/// Packs `(major, min_host_minor)` into the 64-bit integer returned by `tc_abi_version`.
pub const fn pack_abi_version(major: u32, min_host_minor: u32) -> u64 {
    ((major as u64) << 32) | (min_host_minor as u64)
}

/// Extracts `(major, min_host_minor)` from a packed `tc_abi_version` return value.
pub const fn unpack_abi_version(packed: u64) -> (u32, u32) {
    ((packed >> 32) as u32, (packed & 0xffff_ffff) as u32)
}

/// Writes a 4-byte big-endian length-prefixed Protobuf message to `w`.
pub fn write_frame<W: Write, M: Message>(w: &mut W, msg: &M) -> Result<(), FramingError> {
    let payload = msg.encode_to_vec();
    if payload.len() > MAX_FRAME_BYTES {
        return Err(FramingError::FrameTooLarge {
            size: payload.len(),
            max: MAX_FRAME_BYTES,
        });
    }
    let len_buf = (payload.len() as u32).to_be_bytes();
    w.write_all(&len_buf)?;
    if !payload.is_empty() {
        w.write_all(&payload)?;
    }
    Ok(())
}

/// Reads a 4-byte big-endian length-prefixed Protobuf message from `r`.
pub fn read_frame<R: Read, M: Message + Default>(r: &mut R) -> Result<M, FramingError> {
    let mut len_buf = [0u8; 4];
    r.read_exact(&mut len_buf)?;
    let size = u32::from_be_bytes(len_buf) as usize;
    if size > MAX_FRAME_BYTES {
        return Err(FramingError::FrameTooLarge {
            size,
            max: MAX_FRAME_BYTES,
        });
    }
    let mut payload = vec![0u8; size];
    if size > 0 {
        r.read_exact(&mut payload)?;
    }
    Ok(M::decode(payload.as_slice())?)
}

/// Writes the pre-Protobuf `TCRP` handshake header:
/// `['T','C','R','P'][uint16 BE major][uint16 BE min_host_minor][uint32 BE token_len][token_bytes]`.
pub fn write_preamble<W: Write>(
    w: &mut W,
    major: u16,
    min_host_minor: u16,
    token: &str,
) -> Result<(), FramingError> {
    let token_bytes = token.as_bytes();
    if token_bytes.len() > MAX_PREAMBLE_TOKEN_BYTES {
        return Err(FramingError::TokenTooLong(token_bytes.len()));
    }
    let mut buf = Vec::with_capacity(PREAMBLE_HEADER_LEN + token_bytes.len());
    buf.extend_from_slice(&PREAMBLE_MAGIC);
    buf.extend_from_slice(&major.to_be_bytes());
    buf.extend_from_slice(&min_host_minor.to_be_bytes());
    buf.extend_from_slice(&(token_bytes.len() as u32).to_be_bytes());
    buf.extend_from_slice(token_bytes);
    w.write_all(&buf)?;
    Ok(())
}

/// Reads and validates the pre-Protobuf `TCRP` handshake header from `r`.
pub fn read_preamble<R: Read>(r: &mut R) -> Result<Preamble, FramingError> {
    let mut hdr = [0u8; PREAMBLE_HEADER_LEN];
    r.read_exact(&mut hdr)?;
    let magic: [u8; 4] = [hdr[0], hdr[1], hdr[2], hdr[3]];
    if magic != PREAMBLE_MAGIC {
        return Err(FramingError::InvalidMagic(magic));
    }
    let major = u16::from_be_bytes([hdr[4], hdr[5]]);
    let min_host_minor = u16::from_be_bytes([hdr[6], hdr[7]]);
    let token_len = u32::from_be_bytes([hdr[8], hdr[9], hdr[10], hdr[11]]) as usize;
    if token_len > MAX_PREAMBLE_TOKEN_BYTES {
        return Err(FramingError::TokenTooLong(token_len));
    }
    let mut token_bytes = vec![0u8; token_len];
    if token_len > 0 {
        r.read_exact(&mut token_bytes)?;
    }
    let token = String::from_utf8(token_bytes)?;
    Ok(Preamble {
        major,
        min_host_minor,
        token,
    })
}

#[cfg(test)]
mod tests {
    use std::io::Cursor;

    use tc_proto::plugin::v1 as pb;

    use super::*;

    // Mirrors Go: TestFrameAndPreambleRoundTrip
    #[test]
    fn frame_and_preamble_round_trip() {
        let mut buf = Vec::new();
        write_preamble(&mut buf, 1, 0, "secret-token-123").expect("write preamble");

        // Verify exact wire bytes match Go's TCRP header specification.
        assert_eq!(&buf[0..4], b"TCRP");
        assert_eq!(&buf[4..6], &1u16.to_be_bytes());
        assert_eq!(&buf[6..8], &0u16.to_be_bytes());
        assert_eq!(&buf[8..12], &(16u32).to_be_bytes());
        assert_eq!(&buf[12..], b"secret-token-123");

        let input = pb::HostEnvelope {
            request_id: 42,
            payload: Some(pb::host_envelope::Payload::GetManifest(
                pb::GetManifestRequest {},
            )),
        };
        write_frame(&mut buf, &input).expect("write frame");

        let mut cursor = Cursor::new(buf.as_slice());
        let pre = read_preamble(&mut cursor).expect("read preamble");
        assert_eq!(pre.major, 1);
        assert_eq!(pre.min_host_minor, 0);
        assert_eq!(pre.token, "secret-token-123");

        let out: pb::HostEnvelope = read_frame(&mut cursor).expect("read frame");
        assert_eq!(out.request_id, 42);
        assert!(matches!(
            out.payload,
            Some(pb::host_envelope::Payload::GetManifest(_))
        ));
    }

    #[test]
    fn abi_version_pack_unpack_round_trip() {
        let packed = pack_abi_version(ABI_MAJOR, 3);
        assert_eq!(packed, (1u64 << 32) | 3u64);
        assert_eq!(unpack_abi_version(packed), (1, 3));
        assert_eq!(unpack_abi_version(pack_abi_version(2, 15)), (2, 15));
    }

    #[test]
    fn preamble_rejects_bad_magic_and_oversized_token() {
        let bad = b"NOPE\x00\x01\x00\x00\x00\x00\x00\x00";
        let err = read_preamble(&mut Cursor::new(bad.as_slice())).unwrap_err();
        assert!(matches!(err, FramingError::InvalidMagic(m) if &m == b"NOPE"));

        let long_tok = "a".repeat(MAX_PREAMBLE_TOKEN_BYTES + 1);
        let err = write_preamble(&mut Vec::new(), 1, 0, &long_tok).unwrap_err();
        assert!(matches!(err, FramingError::TokenTooLong(4097)));

        let mut bad_len_hdr = Vec::new();
        bad_len_hdr.extend_from_slice(b"TCRP");
        bad_len_hdr.extend_from_slice(&1u16.to_be_bytes());
        bad_len_hdr.extend_from_slice(&0u16.to_be_bytes());
        bad_len_hdr.extend_from_slice(&((MAX_PREAMBLE_TOKEN_BYTES as u32) + 1).to_be_bytes());
        let err = read_preamble(&mut Cursor::new(bad_len_hdr.as_slice())).unwrap_err();
        assert!(matches!(err, FramingError::TokenTooLong(4097)));
    }

    #[test]
    fn read_frame_rejects_oversized_frame() {
        let too_big = ((MAX_FRAME_BYTES as u32) + 1).to_be_bytes();
        let err: FramingError =
            read_frame::<_, pb::HostEnvelope>(&mut Cursor::new(too_big.as_slice())).unwrap_err();
        assert!(matches!(err, FramingError::FrameTooLarge { .. }));
    }

    #[test]
    fn constants_match_go_sdk() {
        assert_eq!(ABI_MAJOR, 1);
        assert_eq!(ABI_MINOR, 0);
        assert_eq!(ABI_PATCH, 0);
        assert_eq!(MAX_FRAME_BYTES, 16 * 1024 * 1024);
        assert_eq!(ENV_IPC_ADDR, "TOWNCRIER_IPC_ADDR");
        assert_eq!(ENV_IPC_TOKEN, "TOWNCRIER_IPC_TOKEN");
        assert_eq!(&PREAMBLE_MAGIC, b"TCRP");
    }
}
