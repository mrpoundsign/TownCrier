//! Cross-language differential parity tests verifying TownCrier Go <-> Rust equivalence.

use std::path::Path;
use std::process::Command;
use std::sync::Arc;

use prost::Message;
use serde::Deserialize;
use tc_audio::{
    default_chime_samples, default_translation_chime_samples, pan_mono_to_stereo,
    spatialize_mono_to_stereo, SpatialOptions, SpatialPosition,
};
use tc_chat::{SanitizeOptions, Sanitizer};
use tc_config::Config;
use tc_eventlog::{Entry, EventOutcome, Manager, QueryFilter, RetentionPolicy, SqliteBackend};
use tc_proto::control::v1::{server_envelope, ServerEnvelope, StateSnapshot, TtsOutputMode};
use tc_proto::protojson::{server_envelope_from_json_bytes, server_envelope_to_json_bytes};
use tc_tts::split_into_sentences;

mod base64_mini {
    pub fn decode_b64(input: &str) -> Vec<u8> {
        let mut out = Vec::with_capacity(input.len() * 3 / 4);
        let mut buf: u32 = 0;
        let mut bits: u32 = 0;
        for b in input.bytes() {
            let val = match b {
                b'A'..=b'Z' => (b - b'A') as u32,
                b'a'..=b'z' => (b - b'a' + 26) as u32,
                b'0'..=b'9' => (b - b'0' + 52) as u32,
                b'+' => 62,
                b'/' => 63,
                b'=' | b'\n' | b'\r' | b' ' => continue,
                _ => panic!("invalid base64 byte {b}"),
            };
            buf = (buf << 6) | val;
            bits += 6;
            if bits >= 8 {
                bits -= 8;
                out.push((buf >> bits) as u8);
            }
        }
        out
    }

    pub fn encode_b64(bytes: &[u8]) -> String {
        const LUT: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
        let mut out = String::with_capacity(bytes.len().div_ceil(3) * 4);
        for chunk in bytes.chunks(3) {
            let b0 = chunk[0] as u32;
            let b1 = if chunk.len() > 1 { chunk[1] as u32 } else { 0 };
            let b2 = if chunk.len() > 2 { chunk[2] as u32 } else { 0 };
            let n = (b0 << 16) | (b1 << 8) | b2;
            out.push(LUT[((n >> 18) & 63) as usize] as char);
            out.push(LUT[((n >> 12) & 63) as usize] as char);
            if chunk.len() > 1 {
                out.push(LUT[((n >> 6) & 63) as usize] as char);
            } else {
                out.push('=');
            }
            if chunk.len() > 2 {
                out.push(LUT[(n & 63) as usize] as char);
            } else {
                out.push('=');
            }
        }
        out
    }
}

#[derive(Deserialize)]
struct ParityFixture {
    config_json: String,
    chime_b64: String,
    trans_chime_b64: String,
    pan_b64: String,
    spatial_b64: String,
    chat_cases: Vec<ChatParityCase>,
    chunk_cases: Vec<ChunkParityCase>,
    control_proto_b64: String,
    control_json: String,
    eventlog_db_path: String,
    eventlog_fts_count: usize,
    eventlog_first_id: String,
    sample_config_voice: String,
}

#[derive(Deserialize)]
struct ChatParityCase {
    input: String,
    #[serde(default)]
    blocked_words: Option<Vec<String>>,
    expected_clean: String,
}

#[derive(Deserialize)]
struct ChunkParityCase {
    input: String,
    expected: Vec<String>,
}

fn b64_to_f32(s: &str) -> Vec<f32> {
    let raw = base64_mini::decode_b64(s);
    assert_eq!(raw.len() % 4, 0);
    raw.as_chunks::<4>()
        .0
        .iter()
        .map(|c| f32::from_le_bytes(*c))
        .collect()
}

fn max_abs_diff(a: &[f32], b: &[f32]) -> f32 {
    assert_eq!(
        a.len(),
        b.len(),
        "slice length mismatch: {} vs {}",
        a.len(),
        b.len()
    );
    a.iter()
        .zip(b.iter())
        .map(|(x, y)| (x - y).abs())
        .fold(0.0f32, f32::max)
}

fn find_parity_go() -> Option<std::path::PathBuf> {
    let home = std::env::var_os("HOME")?;
    let p = Path::new(&home).join(".cache/towncrier-rust-fixtures/parity_go");
    p.exists().then_some(p)
}

#[test]
fn go_rust_differential_parity() {
    let Some(parity_go) = find_parity_go() else {
        eprintln!("skipping: parity_go fixture binary not built");
        return;
    };

    let tmp = tempfile::tempdir().expect("tempdir");
    let status = Command::new(&parity_go)
        .arg("generate")
        .arg(tmp.path())
        .status()
        .expect("run parity_go generate");
    assert!(status.success(), "parity_go generate failed");

    let fix_raw = std::fs::read_to_string(tmp.path().join("fixture.json")).expect("read fixture");
    let fix: ParityFixture = serde_json::from_str(&fix_raw).expect("parse fixture");

    // 1. Config JSON round-trip: Go -> Rust -> Go
    let cfg: Config = serde_json::from_str(&fix.config_json).expect("rust parse go config");
    assert_eq!(cfg.global_chat_rules.default_voice, fix.sample_config_voice);
    assert_eq!(cfg.websocket.port, 18080);
    assert_eq!(cfg.audio.volume, 0.85);
    let rs_cfg_path = tmp.path().join("rs_config.json");
    std::fs::write(&rs_cfg_path, serde_json::to_vec(&cfg).expect("serialize")).expect("write");
    let st = Command::new(&parity_go)
        .arg("verify-config")
        .arg(&rs_cfg_path)
        .status()
        .expect("run verify-config");
    assert!(st.success(), "Go verify-config failed");

    // 2. Audio DSP parity
    let (chime, sr) = default_chime_samples();
    let (tchime, _) = default_translation_chime_samples();
    let chime_diff = max_abs_diff(chime, &b64_to_f32(&fix.chime_b64));
    let tchime_diff = max_abs_diff(tchime, &b64_to_f32(&fix.trans_chime_b64));
    assert!(chime_diff <= 1e-5, "chime max diff {chime_diff}");
    assert!(tchime_diff <= 1e-5, "trans_chime max diff {tchime_diff}");

    let tone: Vec<f32> = (0..2400)
        .map(|i| {
            (0.5 * (2.0 * std::f64::consts::PI * 440.0 * (i as f64) / (sr as f64)).sin()) as f32
        })
        .collect();
    let (_, _, pan) = pan_mono_to_stereo(&tone, 1.0, 0.35);
    let pan_diff = max_abs_diff(&pan, &b64_to_f32(&fix.pan_b64));
    assert!(pan_diff <= 1e-5, "pan max diff {pan_diff}");

    let spatial = spatialize_mono_to_stereo(
        &tone,
        sr,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: -35.0,
                elevation_deg: 10.0,
                distance_m: 1.5,
            },
            room_ambience: 0.25,
            gain: 1.0,
        },
    );
    let sp_diff = max_abs_diff(&spatial, &b64_to_f32(&fix.spatial_b64));
    assert!(sp_diff <= 1e-5, "spatial max diff {sp_diff} > 1e-5");
    eprintln!(
        "audio max diffs: chime={chime_diff:.3e} trans_chime={tchime_diff:.3e} pan={pan_diff:.3e} spatial={sp_diff:.3e}"
    );

    // 3. Chat filter parity
    let sanitizer = Sanitizer::new(300);
    for case in &fix.chat_cases {
        let got = sanitizer.sanitize_with_options(
            &case.input,
            &SanitizeOptions {
                speak_emotes: false,
                deduplicate_emotes: true,
                max_duplicate_words: 2,
                blocked_words: case.blocked_words.clone().unwrap_or_default(),
                strip_zalgo: true,
                strip_ascii_art: true,
                ..Default::default()
            },
        );
        assert_eq!(
            got, case.expected_clean,
            "chat mismatch for {:?}",
            case.input
        );
    }

    // 4. TTS chunker parity
    for case in &fix.chunk_cases {
        let got = split_into_sentences(&case.input);
        assert_eq!(got, case.expected, "chunk mismatch for {:?}", case.input);
    }

    // 5. control.v1 Protobuf binary + ProtoJSON interop (Go -> Rust AND Rust -> Go)
    let go_pb = base64_mini::decode_b64(&fix.control_proto_b64);
    let dec_pb = ServerEnvelope::decode(go_pb.as_slice()).expect("decode go protobuf");
    assert_eq!(dec_pb.request_id, "req-parity-1");
    let dec_pj =
        server_envelope_from_json_bytes(fix.control_json.as_bytes()).expect("decode go protojson");
    assert_eq!(dec_pj, dec_pb);

    let rs_env = ServerEnvelope {
        request_id: "rs-req-1".into(),
        ok: true,
        error: String::new(),
        payload: Some(server_envelope::Payload::State(StateSnapshot {
            tts_enabled: true,
            output_mode: TtsOutputMode::AutoIdle as i32,
            user_idle: true,
            idle_seconds: 99,
            idle_timeout_seconds: 120,
            speaking_active: false,
            paused: false,
            panicked: false,
            queue_depth: 1,
            volume: 0.5,
            current_voice: "am_adam".into(),
            currently_speaking: String::new(),
        })),
    };
    let rs_pb_b64 = base64_mini::encode_b64(&rs_env.encode_to_vec());
    let rs_pj_str =
        String::from_utf8(server_envelope_to_json_bytes(&rs_env).expect("rs json")).expect("utf8");
    let st = Command::new(&parity_go)
        .arg("verify-control")
        .arg(&rs_pb_b64)
        .arg(&rs_pj_str)
        .status()
        .expect("run verify-control");
    assert!(st.success(), "Go verify-control failed");

    // 6. SQLite EventLog + FTS5 interop (Go writes -> Rust queries & writes -> Go queries)
    let backend = Arc::new(SqliteBackend::new(&fix.eventlog_db_path).expect("open go sqlite db"));
    let mgr = Manager::new(RetentionPolicy::default(), vec![backend]);
    let fts_res = mgr
        .query(&QueryFilter {
            text_query: "quantum banana".into(),
            limit: 20,
            ..Default::default()
        })
        .expect("rust fts5 query on go db");
    assert_eq!(fts_res.entries.len(), fix.eventlog_fts_count);
    assert_eq!(fts_res.entries[0].id, fix.eventlog_first_id);

    let rs_entry = Entry {
        id: "rs-ev-001".into(),
        platform: "twitch".into(),
        channel: "mrpoundsign".into(),
        kind: "message".into(),
        user_id: "u-rs".into(),
        user_name: "rustacean".into(),
        display_name: "Rustacean".into(),
        raw_text: "Hello with rust_inserted_marker!".into(),
        spoken_text: "Hello with rust_inserted_marker!".into(),
        outcome: EventOutcome::Spoken,
        ..Default::default()
    };
    mgr.append(&rs_entry).expect("rust insert into go db");
    let _ = mgr.close();

    let st = Command::new(&parity_go)
        .arg("verify-db")
        .arg(&fix.eventlog_db_path)
        .status()
        .expect("run verify-db");
    assert!(st.success(), "Go verify-db failed");
}
