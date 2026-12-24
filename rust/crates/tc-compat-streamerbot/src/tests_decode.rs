use std::io::Write;

use base64::engine::general_purpose::STANDARD;
use base64::Engine;
use flate2::write::GzEncoder;
use flate2::Compression;
use serde_json::json;

use crate::decode::*;

fn sample_raw_package() -> ExportPackage {
    let mut raw = serde_json::Map::new();
    raw.insert("message".to_string(), json!("Check out %targetUserName%!"));

    ExportPackage {
        meta: ExportMeta {
            version: FlexString("1.0.0".to_string()),
            name: "Unit Test Export".to_string(),
            author: "TownCrier".to_string(),
            streamer_bot_version: "0.2.8".to_string(),
            ..Default::default()
        },
        data: ExportData {
            actions: vec![SBAction {
                id: "act-so".to_string(),
                name: "Shoutout".to_string(),
                group: "Chat".to_string(),
                enabled: Some(true),
                sub_actions: vec![SBSubAction {
                    id: "sa-1".to_string(),
                    kind: FlexType::from_str_val("Twitch.Chat.SendMessage"),
                    name: "Send Chat".to_string(),
                    enabled: Some(true),
                    raw,
                    ..Default::default()
                }],
                triggers: vec![SBTrigger {
                    id: "trg-1".to_string(),
                    kind: FlexType::from_str_val("Core.Command"),
                    name: "!so".to_string(),
                    enabled: Some(true),
                    command_id: "cmd-so".to_string(),
                    ..Default::default()
                }],
                ..Default::default()
            }],
            commands: vec![SBCommand {
                id: "cmd-so".to_string(),
                name: "Shoutout Command".to_string(),
                enabled: Some(true),
                command: "!so".to_string(),
                commands: vec!["!shoutout".to_string()],
                global_cooldown: 10,
                ..Default::default()
            }],
            ..Default::default()
        },
        ..Default::default()
    }
}

fn gzip_bytes(input: &[u8]) -> Vec<u8> {
    let mut enc = GzEncoder::new(Vec::new(), Compression::default());
    enc.write_all(input).expect("gzip write");
    enc.finish().expect("gzip finish")
}

#[test]
fn decode_formats_round_trip() {
    let pkg = sample_raw_package();
    let raw_json = serde_json::to_vec(&pkg).expect("marshal pkg");

    // EncodeSBE1_RoundTrip
    {
        let encoded = encode_sbe1(&pkg).expect("encode_sbe1");
        assert!(encoded.starts_with("U0JFM"), "got {encoded}");

        let with_ws = format!(
            "{}\n  {}\r\n{}",
            &encoded[..12],
            &encoded[12..24],
            &encoded[24..]
        );
        let decoded = decode_string(&with_ws).expect("decode with whitespace");
        assert_eq!(decoded.meta.name, "Unit Test Export");
        assert_eq!(decoded.data.actions.len(), 1);
        assert_eq!(decoded.data.actions[0].name, "Shoutout");
        assert_eq!(decoded.data.commands.len(), 1);
    }

    // SBE1_With4ByteHeaderAndGzip
    {
        let mut buf = Vec::new();
        buf.extend_from_slice(b"SBE1");
        buf.extend_from_slice(&[0x01, 0x00, 0x00, 0x00]);
        buf.extend_from_slice(&gzip_bytes(&raw_json));

        let b64 = STANDARD.encode(&buf);
        let decoded = decode_string(&b64).expect("decode SBE1+4byte+gz");
        assert_eq!(decoded.data.actions.len(), 1);
    }

    // LiteralSBE1Prefix_Base64Gzip
    {
        let payload = format!("SBE1{}", STANDARD.encode(gzip_bytes(&raw_json)));
        let decoded = decode_string(&payload).expect("decode literal SBE1 prefix");
        assert_eq!(decoded.data.actions.len(), 1);
    }

    // RawBase64Gzip_H4sI
    {
        let b64 = STANDARD.encode(gzip_bytes(&raw_json));
        assert!(b64.starts_with("H4sI"), "got {b64}");
        let decoded = decode_string(&b64).expect("decode H4sI");
        assert_eq!(decoded.data.actions.len(), 1);
    }

    // RawGzipBytes
    {
        let gz = gzip_bytes(&raw_json);
        let decoded = decode(&gz).expect("decode raw gzip");
        assert_eq!(decoded.data.actions.len(), 1);
    }

    // RawJSON_WithBOM_AndFlatLayout
    {
        let flat = r#"{
            "version": 1,
            "name": "Flat Export",
            "actions": [
                {
                    "id": "a1",
                    "name": "Say Hi",
                    "subActions": [
                        {"id": "s1", "type": 1001, "data": {"message": "hello %userName%"}}
                    ]
                }
            ]
        }"#;
        let mut with_bom = vec![0xEF, 0xBB, 0xBF];
        with_bom.extend_from_slice(flat.as_bytes());
        let decoded = decode(&with_bom).expect("decode flat JSON with BOM");
        assert_eq!(decoded.meta.version.0, "1");
        assert_eq!(decoded.meta.name, "Flat Export");
        assert_eq!(decoded.data.actions.len(), 1);
        assert!(decoded.data.actions[0].sub_actions[0].kind.has_int);
        assert_eq!(decoded.data.actions[0].sub_actions[0].kind.int, 1001);
        assert_eq!(
            raw_string(&decoded.data.actions[0].sub_actions[0].raw, &["message"]),
            "hello %userName%"
        );
    }

    // DecodeFile
    {
        let encoded = encode_sbe1(&pkg).expect("encode_sbe1");
        let dir = tempfile::tempdir().expect("tempdir");
        let path = dir.path().join("test.sb");
        std::fs::write(&path, encoded.as_bytes()).expect("write test.sb");

        let decoded = decode_file(&path).expect("decode_file");
        assert_eq!(decoded.data.actions.len(), 1);
    }

    // SBAE_StreamerBot10x_Format
    {
        let sbae_json = r#"{
            "meta": {"name": "Unit Conversion", "author": "Rondhi", "version": "1.0.0"},
            "version": 24,
            "exportedFrom": "1.0.7",
            "minimumVersion": "1.0.0",
            "data": {
                "commands": [
                    {"id": "cmd-1", "name": "Convert", "enabled": false, "command": "!convert\n!conv", "sources": 2098177, "userCooldown": 10}
                ],
                "actions": [
                    {
                        "id": "act-1",
                        "name": "Convert Check",
                        "enabled": true,
                        "subActions": [
                            {"id": "grp-1", "type": 99900, "name": "Init", "weight": 0.0, "subActions": [
                                {"id": "sa-1", "type": 123, "weight": 0.0, "variableName": "sendAsBot", "value": true}
                            ]}
                        ],
                        "triggers": [{"id": "trg-1", "type": 401, "commandId": "cmd-1", "enabled": true}]
                    }
                ]
            }
        }"#;
        let mut buf = Vec::from(&b"SBAE"[..]);
        buf.extend_from_slice(&gzip_bytes(sbae_json.as_bytes()));
        let b64 = STANDARD.encode(&buf);
        assert!(b64.starts_with("U0JBR"), "got {b64}");

        let decoded = decode_string(&b64).expect("decode SBAE");
        assert_eq!(decoded.meta.streamer_bot_version, "1.0.7");
        assert_eq!(decoded.data.commands.len(), 1);
        assert_eq!(
            decoded.data.commands[0].sources.0,
            vec!["TwitchChat", "YouTubeMessage", "KickChat"]
        );
        assert_eq!(decoded.data.actions.len(), 1);
        assert_eq!(decoded.data.actions[0].sub_actions[0].weight, 0.0);
    }
}

#[test]
fn decode_errors() {
    let cases: &[(&str, &[u8])] = &[
        ("empty", b"   \r\n "),
        ("invalid_base64", b"not-valid-base64!!!"),
        ("corrupt_gzip", &[0x1F, 0x8B, 0x08, 0x00, 0xFF, 0xFF]),
        ("truncated_sbe1", b"SBE1"),
        ("non_sb_json", br#"{"hello":"world"}"#),
        ("malformed_json", br#"{"actions":["#),
    ];

    for (name, raw) in cases {
        assert!(decode(raw).is_err(), "expected error for case {name}");
    }
}

#[test]
fn decode_ns4e_magic_and_legacy_actions_fallback() {
    let legacy_json = r#"{
        "version": 12,
        "actions": [
            {
                "id": "act-legacy",
                "name": "Legacy Action",
                "enabled": true,
                "actions": [
                    {
                        "id": "grp-legacy",
                        "type": 99900,
                        "name": "Legacy Group",
                        "actions": [
                            {"id": "sa-legacy", "type": 10, "message": "legacy %user%"}
                        ]
                    }
                ]
            }
        ]
    }"#;

    let mut buf = Vec::from(&b"NS4E"[..]);
    buf.extend_from_slice(&gzip_bytes(legacy_json.as_bytes()));
    let b64 = STANDARD.encode(&buf);
    assert!(b64.starts_with("TlM0"), "got {b64}");

    let decoded = decode_string(&b64).expect("decode NS4E");
    assert_eq!(decoded.data.actions.len(), 1);
    assert_eq!(decoded.data.actions[0].sub_actions.len(), 1);
    assert_eq!(decoded.data.actions[0].sub_actions[0].sub_actions.len(), 1);
    assert_eq!(
        decoded.data.actions[0].sub_actions[0].sub_actions[0]
            .kind
            .int,
        10
    );
    assert_eq!(
        raw_string(
            &decoded.data.actions[0].sub_actions[0].sub_actions[0].raw,
            &["message"]
        ),
        "legacy %user%"
    );

    let round_trip = encode_ns4e(&decoded).expect("encode_ns4e");
    let redecoded = decode_string(&round_trip).expect("redecode NS4E");
    assert_eq!(redecoded.data.actions.len(), 1);
}
