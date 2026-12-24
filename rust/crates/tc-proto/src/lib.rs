//! Generated Protobuf bindings and ProtoJSON helpers for TownCrier wire protocols.
#![forbid(unsafe_code)]

pub mod control {
    pub mod v1 {
        include!(concat!(env!("OUT_DIR"), "/towncrier.control.v1.rs"));
    }
}

pub mod plugin {
    #[allow(clippy::large_enum_variant)]
    pub mod v1 {
        include!(concat!(env!("OUT_DIR"), "/towncrier.plugin.v1.rs"));
    }
}

pub mod protojson;

/// Host API version constants matching `proto/plugin/v1/version.proto`.
pub const HOST_API_MAJOR: u32 = 1;
pub const HOST_API_MINOR: u32 = 1;
pub const HOST_API_PATCH: u32 = 0;

pub use prost::Message;

#[cfg(test)]
mod tests {
    use super::control::v1::*;
    use super::plugin::v1::*;
    use super::protojson::*;
    use super::{HOST_API_MAJOR, HOST_API_MINOR, HOST_API_PATCH};
    use prost::Message;
    use serde_json::json;

    #[test]
    fn control_client_envelope_prost_roundtrip() {
        let cases = vec![
            ClientEnvelope {
                request_id: "req-1".into(),
                command: Some(client_envelope::Command::GetState(GetStateCommand {})),
            },
            ClientEnvelope {
                request_id: "req-2".into(),
                command: Some(client_envelope::Command::SetTtsMode(SetTtsModeCommand {
                    mode: TtsOutputMode::AutoIdle as i32,
                    idle_timeout_seconds: Some(120),
                })),
            },
            ClientEnvelope {
                request_id: "req-3".into(),
                command: Some(client_envelope::Command::CycleTtsMode(
                    CycleTtsModeCommand {},
                )),
            },
            ClientEnvelope {
                request_id: "req-4".into(),
                command: Some(client_envelope::Command::Speak(SpeakCommand {
                    text: "hello world".into(),
                    voice_id: "af_heart".into(),
                    speed: 1.15,
                    priority: 2,
                    username: "alice".into(),
                })),
            },
            ClientEnvelope {
                request_id: "req-5".into(),
                command: Some(client_envelope::Command::Panic(PanicCommand {
                    action: PanicAction::Toggle as i32,
                })),
            },
            ClientEnvelope {
                request_id: "req-6".into(),
                command: Some(client_envelope::Command::QueueAction(QueueActionCommand {
                    action: QueueAction::Skip as i32,
                })),
            },
            ClientEnvelope {
                request_id: "req-7".into(),
                command: Some(client_envelope::Command::SetVolume(SetVolumeCommand {
                    volume: Some(0.75),
                    delta: None,
                })),
            },
            ClientEnvelope {
                request_id: "req-8".into(),
                command: Some(client_envelope::Command::SetVolume(SetVolumeCommand {
                    volume: None,
                    delta: Some(-0.05),
                })),
            },
        ];

        for orig in cases {
            let enc = orig.encode_to_vec();
            let dec = ClientEnvelope::decode(enc.as_slice()).expect("decode client envelope");
            assert_eq!(dec, orig);

            let j = client_envelope_to_json_bytes(&orig).expect("protojson encode");
            let dec_j = client_envelope_from_json_bytes(&j).expect("protojson decode");
            assert_eq!(dec_j, orig);
        }
    }

    #[test]
    fn control_server_envelope_protojson_matches_go_emit_unpopulated() {
        let env = ServerEnvelope {
            request_id: "abc".into(),
            ok: true,
            error: String::new(),
            payload: Some(server_envelope::Payload::State(StateSnapshot {
                tts_enabled: true,
                output_mode: TtsOutputMode::AlwaysOn as i32,
                user_idle: false,
                idle_seconds: 42,
                idle_timeout_seconds: 300,
                speaking_active: false,
                paused: false,
                panicked: false,
                queue_depth: 3,
                volume: 0.5,
                current_voice: "af_heart".into(),
                currently_speaking: String::new(),
            })),
        };

        let val = server_envelope_to_json(&env);
        assert_eq!(
            val,
            json!({
                "requestId": "abc",
                "ok": true,
                "error": "",
                "state": {
                    "ttsEnabled": true,
                    "outputMode": "TTS_OUTPUT_MODE_ALWAYS_ON",
                    "userIdle": false,
                    "idleSeconds": "42",
                    "idleTimeoutSeconds": 300,
                    "speakingActive": false,
                    "paused": false,
                    "panicked": false,
                    "queueDepth": 3,
                    "volume": 0.5,
                    "currentVoice": "af_heart",
                    "currentlySpeaking": ""
                }
            })
        );

        let bytes = env.encode_to_vec();
        let dec = ServerEnvelope::decode(bytes.as_slice()).expect("decode server envelope");
        assert_eq!(dec, env);

        let j = server_envelope_to_json_bytes(&env).expect("encode json");
        let dec_j = server_envelope_from_json_bytes(&j).expect("decode json");
        assert_eq!(dec_j, env);
    }

    #[test]
    fn control_protojson_discards_unknown_fields_and_accepts_speech_event() {
        let raw = br#"{"requestId":"s1","ok":true,"unknownField":123,"speechEvent":{"id":"u1","text":"hi","voiceId":"v1","username":"bob","platform":"twitch","finished":true,"extra":"ignored"}}"#;
        let dec = server_envelope_from_json_bytes(raw).expect("decode with unknown fields");
        assert_eq!(dec.request_id, "s1");
        assert!(dec.ok);
        match dec.payload {
            Some(server_envelope::Payload::SpeechEvent(ev)) => {
                assert_eq!(ev.id, "u1");
                assert_eq!(ev.voice_id, "v1");
                assert!(ev.finished);
            }
            other => panic!("unexpected payload: {other:?}"),
        }
    }

    #[test]
    fn control_protojson_rejects_multiple_oneof_and_unknown_enum() {
        let multi = br#"{"requestId":"x","getState":{},"cycleTtsMode":{}}"#;
        assert!(client_envelope_from_json_bytes(multi).is_err());

        let bad_enum = br#"{"requestId":"y","panic":{"action":"PANIC_ACTION_INVALID"}}"#;
        assert!(client_envelope_from_json_bytes(bad_enum).is_err());
    }

    #[test]
    fn plugin_envelopes_and_handshake_roundtrip() {
        let hs = HandshakeResponse {
            ok: true,
            error: None,
            host_major: HOST_API_MAJOR,
            host_minor: HOST_API_MINOR,
            host_patch: HOST_API_PATCH,
            supported_capabilities: vec!["ui.views.v1".into(), "overlay.routes.v1".into()],
        };
        let dec_hs =
            HandshakeResponse::decode(hs.encode_to_vec().as_slice()).expect("decode handshake");
        assert_eq!(dec_hs, hs);

        let host_env = HostEnvelope {
            request_id: 99,
            payload: Some(host_envelope::Payload::Init(InitRequest {
                host_api_version: Some(ProtocolVersion {
                    major: HOST_API_MAJOR,
                    minor: HOST_API_MINOR,
                    patch: HOST_API_PATCH,
                    min_host_minor: 0,
                }),
                host_app_version: "0.4.1".into(),
                supported_capabilities: vec!["kv.v1".into()],
                global_settings: Some(SettingsMap::default()),
                host_utc_offset_seconds: -28800,
                host_tz_name: "PST".into(),
            })),
        };
        let dec_host =
            HostEnvelope::decode(host_env.encode_to_vec().as_slice()).expect("decode host env");
        assert_eq!(dec_host, host_env);

        let plugin_env = PluginEnvelope {
            request_id: 99,
            payload: Some(plugin_envelope::Payload::Manifest(ManifestResponse {
                manifest: Some(Manifest {
                    uuid: "com.example.test".into(),
                    name: "Test".into(),
                    version: "1.0.0".into(),
                    ..Default::default()
                }),
                error: None,
            })),
        };
        let dec_plugin = PluginEnvelope::decode(plugin_env.encode_to_vec().as_slice())
            .expect("decode plugin env");
        assert_eq!(dec_plugin, plugin_env);
    }
}
