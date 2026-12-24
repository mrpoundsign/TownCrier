//! Plugin trait and `HostEnvelope` -> `PluginEnvelope` dispatcher.

use std::sync::Arc;

use tc_proto::plugin::v1 as pb;

use crate::errors::{to_proto, ApiError, SdkError};
use crate::host::Host;

/// Response returned from `Plugin::get_overlay_asset`.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct OverlayAsset {
    pub content_type: String,
    pub body: Vec<u8>,
    pub found: bool,
}

/// Outcome returned from `Plugin::run_action`.
#[derive(Debug)]
pub enum ActionOutcome {
    /// Plugin does not implement `run_action` (sets `continue_chain: true` + `UNSUPPORTED_CAPABILITY`).
    Unimplemented,
    /// Plugin handled the action.
    Handled(pb::RunActionResponse),
    /// Plugin returned an error (sets `continue_chain: false` + error details).
    Error(SdkError),
}

/// Lifecycle and event callbacks implemented by a TownCrier plugin.
///
/// Mirrors Go's `Plugin` interface together with all optional capability interfaces
/// (`UIPlugin`, `OverlayAssetPlugin`, `OverlayStylePlugin`, `BeforeTTSPlugin`,
/// `ActionPlugin`, `MicActivityPlugin`, `VoiceTranscriptPlugin`, `WSPlugin`).
pub trait Plugin: Send + Sync {
    fn manifest(&self) -> Option<pb::Manifest>;

    fn init(&self, _host: &Arc<Host>) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_event(&self, _ev: pb::StreamEvent) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_moderation(&self, _ev: pb::ModerationEvent) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_tts_lifecycle(&self, _ev: pb::TtsSpeechLifecycleEvent) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_timer(&self, _timer_id: &str, _ctx: &str) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_global_settings(&self, _settings: Option<pb::SettingsMap>) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_config_action(
        &self,
        _action_key: &str,
        _settings: Option<pb::SettingsMap>,
    ) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_http_result(
        &self,
        _async_id: &str,
        _resp: Option<pb::HttpResponse>,
    ) -> Result<(), SdkError> {
        Ok(())
    }

    fn shutdown(&self) -> Result<(), SdkError> {
        Ok(())
    }

    // Optional capabilities (safe ackOK defaults matching Go BasePlugin / type assertions):
    fn on_mic_activity(&self, _ev: pb::MicActivityEvent) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_voice_transcript(&self, _ev: pb::VoiceTranscriptEvent) -> Result<(), SdkError> {
        Ok(())
    }

    fn on_overlay_style_changed(
        &self,
        _req: pb::OnOverlayStyleChangedRequest,
    ) -> Result<(), SdkError> {
        Ok(())
    }

    fn before_tts(&self, _req: pb::BeforeTtsRequest) -> Result<pb::BeforeTtsResponse, SdkError> {
        Ok(pb::BeforeTtsResponse::default())
    }

    // Optional capabilities returning ERROR_CODE_UNSUPPORTED_CAPABILITY by default:
    fn render_view(&self, _view_id: &str) -> Result<pb::UiSnapshot, SdkError> {
        Err(ApiError::new(
            pb::ErrorCode::UnsupportedCapability,
            "plugin does not implement declarative UI views",
        )
        .into())
    }

    fn on_ui_event(&self, _ev: pb::UiEvent) -> Result<Option<pb::UiPatchBatch>, SdkError> {
        Err(ApiError::new(
            pb::ErrorCode::UnsupportedCapability,
            "plugin does not implement declarative UI views",
        )
        .into())
    }

    fn get_overlay_asset(&self, _asset_path: &str) -> Result<OverlayAsset, SdkError> {
        Err(ApiError::new(
            pb::ErrorCode::UnsupportedCapability,
            "plugin does not expose OBS overlay routes",
        )
        .into())
    }

    fn run_action(&self, _req: pb::RunActionRequest) -> ActionOutcome {
        ActionOutcome::Unimplemented
    }

    fn on_ws_event(&self, _ev: pb::WsEvent) -> Result<(), SdkError> {
        Err(ApiError::new(
            pb::ErrorCode::UnsupportedCapability,
            "plugin does not implement OnWSEvent",
        )
        .into())
    }
}

/// Dispatches an inbound `HostEnvelope` to `plugin` and produces the corresponding `PluginEnvelope`.
pub fn dispatch_envelope(
    plugin: Option<&dyn Plugin>,
    host: Option<&Arc<Host>>,
    env: Option<pb::HostEnvelope>,
) -> pb::PluginEnvelope {
    let Some(env) = env else {
        return ack_error(
            0,
            &ApiError::new(pb::ErrorCode::InvalidArgument, "nil host envelope").into(),
        );
    };
    let req_id = env.request_id;
    let Some(p) = plugin else {
        return ack_error(
            req_id,
            &ApiError::new(
                pb::ErrorCode::HostNotReady,
                "no plugin registered via pluginsdk",
            )
            .into(),
        );
    };

    match env.payload {
        Some(pb::host_envelope::Payload::GetManifest(_)) => match p.manifest() {
            Some(manifest) => pb::PluginEnvelope {
                request_id: req_id,
                payload: Some(pb::plugin_envelope::Payload::Manifest(
                    pb::ManifestResponse {
                        manifest: Some(manifest),
                        error: None,
                    },
                )),
            },
            None => pb::PluginEnvelope {
                request_id: req_id,
                payload: Some(pb::plugin_envelope::Payload::Manifest(
                    pb::ManifestResponse {
                        manifest: None,
                        error: Some(pb::ApiError {
                            code: pb::ErrorCode::Internal as i32,
                            message: "plugin returned nil manifest".into(),
                            ..Default::default()
                        }),
                    },
                )),
            },
        },

        Some(pb::host_envelope::Payload::Init(init_req)) => {
            let owned_fallback;
            let host_ref = match host {
                Some(h) => {
                    h.set_host_location(&init_req.host_tz_name, init_req.host_utc_offset_seconds);
                    h
                }
                None => {
                    owned_fallback = Arc::new(Host::disconnected());
                    owned_fallback.set_host_location(
                        &init_req.host_tz_name,
                        init_req.host_utc_offset_seconds,
                    );
                    &owned_fallback
                }
            };
            match p.init(host_ref) {
                Ok(()) => ack_ok(req_id),
                Err(err) => ack_error(req_id, &err),
            }
        }

        Some(pb::host_envelope::Payload::Shutdown(_)) => match p.shutdown() {
            Ok(()) => ack_ok(req_id),
            Err(err) => ack_error(req_id, &err),
        },

        Some(pb::host_envelope::Payload::OnEvent(on_ev)) => {
            let res = match on_ev.event {
                Some(pb::on_event_request::Event::StreamEvent(ev)) => p.on_event(ev),
                Some(pb::on_event_request::Event::ModerationEvent(ev)) => p.on_moderation(ev),
                Some(pb::on_event_request::Event::TtsLifecycle(ev)) => p.on_tts_lifecycle(ev),
                Some(pb::on_event_request::Event::MicActivity(ev)) => p.on_mic_activity(ev),
                Some(pb::on_event_request::Event::VoiceTranscript(ev)) => p.on_voice_transcript(ev),
                None => Ok(()),
            };
            match res {
                Ok(()) => ack_ok(req_id),
                Err(err) => ack_error(req_id, &err),
            }
        }

        Some(pb::host_envelope::Payload::OnTimer(t)) => match p.on_timer(&t.timer_id, &t.context) {
            Ok(()) => ack_ok(req_id),
            Err(err) => ack_error(req_id, &err),
        },

        Some(pb::host_envelope::Payload::OnGlobalSettings(gs)) => {
            match p.on_global_settings(gs.settings) {
                Ok(()) => ack_ok(req_id),
                Err(err) => ack_error(req_id, &err),
            }
        }

        Some(pb::host_envelope::Payload::OnConfigAction(ca)) => {
            match p.on_config_action(&ca.action_key, ca.settings) {
                Ok(()) => ack_ok(req_id),
                Err(err) => ack_error(req_id, &err),
            }
        }

        Some(pb::host_envelope::Payload::OnHttpResult(hr)) => {
            match p.on_http_result(&hr.async_id, hr.response) {
                Ok(()) => ack_ok(req_id),
                Err(err) => ack_error(req_id, &err),
            }
        }

        Some(pb::host_envelope::Payload::RenderView(rv)) => match p.render_view(&rv.view_id) {
            Ok(mut snap) => {
                if snap.view_id.is_empty() {
                    snap.view_id = rv.view_id;
                }
                pb::PluginEnvelope {
                    request_id: req_id,
                    payload: Some(pb::plugin_envelope::Payload::UiSnapshot(snap)),
                }
            }
            Err(err) => ack_error(req_id, &err),
        },

        Some(pb::host_envelope::Payload::OnUiEvent(ev)) => match p.on_ui_event(ev) {
            Ok(Some(batch)) => pb::PluginEnvelope {
                request_id: req_id,
                payload: Some(pb::plugin_envelope::Payload::UiPatch(batch)),
            },
            Ok(None) => ack_ok(req_id),
            Err(err) => ack_error(req_id, &err),
        },

        Some(pb::host_envelope::Payload::GetOverlayAsset(req)) => {
            match p.get_overlay_asset(&req.path) {
                Ok(asset) => pb::PluginEnvelope {
                    request_id: req_id,
                    payload: Some(pb::plugin_envelope::Payload::GetOverlayAssetResponse(
                        pb::GetOverlayAssetResponse {
                            found: asset.found,
                            content_type: asset.content_type,
                            body: asset.body,
                            error: None,
                        },
                    )),
                },
                Err(err) => pb::PluginEnvelope {
                    request_id: req_id,
                    payload: Some(pb::plugin_envelope::Payload::GetOverlayAssetResponse(
                        pb::GetOverlayAssetResponse {
                            found: false,
                            content_type: String::new(),
                            body: Vec::new(),
                            error: Some(to_proto(&err)),
                        },
                    )),
                },
            }
        }

        Some(pb::host_envelope::Payload::OnOverlayStyleChanged(req)) => {
            match p.on_overlay_style_changed(req) {
                Ok(()) => ack_ok(req_id),
                Err(err) => ack_error(req_id, &err),
            }
        }

        Some(pb::host_envelope::Payload::BeforeTts(req)) => match p.before_tts(req) {
            Ok(resp) => pb::PluginEnvelope {
                request_id: req_id,
                payload: Some(pb::plugin_envelope::Payload::BeforeTtsResponse(resp)),
            },
            Err(err) => ack_error(req_id, &err),
        },

        Some(pb::host_envelope::Payload::RunAction(req)) => {
            let resp = match p.run_action(req) {
                ActionOutcome::Unimplemented => pb::RunActionResponse {
                    continue_chain: true,
                    updated_args: None,
                    error: Some(pb::ApiError {
                        code: pb::ErrorCode::UnsupportedCapability as i32,
                        message: "plugin does not implement RunAction".into(),
                        ..Default::default()
                    }),
                },
                ActionOutcome::Handled(r) => r,
                ActionOutcome::Error(err) => pb::RunActionResponse {
                    continue_chain: false,
                    updated_args: None,
                    error: Some(to_proto(&err)),
                },
            };
            pb::PluginEnvelope {
                request_id: req_id,
                payload: Some(pb::plugin_envelope::Payload::RunActionResponse(resp)),
            }
        }

        Some(pb::host_envelope::Payload::OnWsEvent(req)) => {
            let ev = req.event.unwrap_or_default();
            match p.on_ws_event(ev) {
                Ok(()) => ack_ok(req_id),
                Err(err) => ack_error(req_id, &err),
            }
        }

        other => ack_error(
            req_id,
            &ApiError::new(
                pb::ErrorCode::UnsupportedCapability,
                format!("plugin does not handle envelope payload {other:?}"),
            )
            .into(),
        ),
    }
}

pub(crate) fn ack_ok(req_id: u64) -> pb::PluginEnvelope {
    pb::PluginEnvelope {
        request_id: req_id,
        payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
            ok: true,
            error: None,
        })),
    }
}

pub(crate) fn ack_error(req_id: u64, err: &SdkError) -> pb::PluginEnvelope {
    pb::PluginEnvelope {
        request_id: req_id,
        payload: Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
            ok: false,
            error: Some(to_proto(err)),
        })),
    }
}

#[cfg(test)]
mod tests {
    use std::collections::HashMap;
    use std::sync::Arc;

    use parking_lot::Mutex;

    use super::*;
    use crate::host::{get_setting_string, set_setting_string, HostTransport};

    struct PlainPlugin;
    impl Plugin for PlainPlugin {
        fn manifest(&self) -> Option<pb::Manifest> {
            Some(pb::Manifest {
                uuid: "com.example.plain".into(),
                name: "Plain".into(),
                ..Default::default()
            })
        }
    }

    struct OverlayStylePlugin {
        got: Mutex<Option<pb::OnOverlayStyleChangedRequest>>,
        err: Option<ApiError>,
    }
    impl Plugin for OverlayStylePlugin {
        fn manifest(&self) -> Option<pb::Manifest> {
            Some(pb::Manifest {
                uuid: "com.example.styled".into(),
                name: "Styled".into(),
                ..Default::default()
            })
        }
        fn on_overlay_style_changed(
            &self,
            req: pb::OnOverlayStyleChangedRequest,
        ) -> Result<(), SdkError> {
            *self.got.lock() = Some(req);
            match &self.err {
                Some(e) => Err(SdkError::Api(e.clone())),
                None => Ok(()),
            }
        }
    }

    // Mirrors Go: TestDispatchOnOverlayStyleChanged
    #[test]
    fn dispatch_on_overlay_style_changed() {
        let plain = PlainPlugin;
        let resp_plain = dispatch_envelope(
            Some(&plain),
            None,
            Some(pb::HostEnvelope {
                request_id: 7,
                payload: Some(pb::host_envelope::Payload::OnOverlayStyleChanged(
                    pb::OnOverlayStyleChangedRequest {
                        widget_id: "now_playing".into(),
                        ..Default::default()
                    },
                )),
            }),
        );
        assert!(matches!(
            resp_plain.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));

        let mut values = pb::SettingsMap::default();
        set_setting_string(&mut values, "accent_color", "#38BDF8");
        let req = pb::OnOverlayStyleChangedRequest {
            widget_id: "now_playing".into(),
            values: Some(values),
            custom_css: ".card { opacity: 0.9; }".into(),
            use_host_theme: true,
        };

        let styled = OverlayStylePlugin {
            got: Mutex::new(None),
            err: None,
        };
        let resp_styled = dispatch_envelope(
            Some(&styled),
            None,
            Some(pb::HostEnvelope {
                request_id: 8,
                payload: Some(pb::host_envelope::Payload::OnOverlayStyleChanged(
                    req.clone(),
                )),
            }),
        );
        assert!(matches!(
            resp_styled.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));
        let got = styled.got.lock().clone().expect("captured request");
        assert_eq!(got.widget_id, "now_playing");
        assert_eq!(
            get_setting_string(got.values.as_ref(), "accent_color", ""),
            "#38BDF8"
        );
        assert!(got.use_host_theme);

        let styled_err = OverlayStylePlugin {
            got: Mutex::new(None),
            err: Some(ApiError::new(pb::ErrorCode::InvalidArgument, "bad css")),
        };
        let resp_err = dispatch_envelope(
            Some(&styled_err),
            None,
            Some(pb::HostEnvelope {
                request_id: 9,
                payload: Some(pb::host_envelope::Payload::OnOverlayStyleChanged(req)),
            }),
        );
        match resp_err.payload {
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                assert!(!ack.ok);
                assert_eq!(ack.error.unwrap().message, "bad css");
            }
            other => panic!("unexpected payload: {other:?}"),
        }
    }

    struct MicPlugin {
        events: Mutex<Vec<pb::MicActivityEvent>>,
        err: Option<ApiError>,
    }
    impl Plugin for MicPlugin {
        fn manifest(&self) -> Option<pb::Manifest> {
            Some(pb::Manifest {
                uuid: "com.example.mic".into(),
                name: "MicPlugin".into(),
                ..Default::default()
            })
        }
        fn on_mic_activity(&self, ev: pb::MicActivityEvent) -> Result<(), SdkError> {
            self.events.lock().push(ev);
            match &self.err {
                Some(e) => Err(SdkError::Api(e.clone())),
                None => Ok(()),
            }
        }
    }

    // Mirrors Go: TestDispatchOnMicActivity
    #[test]
    fn dispatch_on_mic_activity() {
        let plain = PlainPlugin;
        let resp_plain = dispatch_envelope(
            Some(&plain),
            None,
            Some(pb::HostEnvelope {
                request_id: 10,
                payload: Some(pb::host_envelope::Payload::OnEvent(pb::OnEventRequest {
                    event: Some(pb::on_event_request::Event::MicActivity(
                        pb::MicActivityEvent {
                            active: true,
                            level_db: -22.5,
                            timestamp_unix_ms: 12345,
                        },
                    )),
                })),
            }),
        );
        assert!(matches!(
            resp_plain.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));

        let mic = MicPlugin {
            events: Mutex::new(Vec::new()),
            err: None,
        };
        let resp_mic = dispatch_envelope(
            Some(&mic),
            None,
            Some(pb::HostEnvelope {
                request_id: 11,
                payload: Some(pb::host_envelope::Payload::OnEvent(pb::OnEventRequest {
                    event: Some(pb::on_event_request::Event::MicActivity(
                        pb::MicActivityEvent {
                            active: true,
                            level_db: -18.0,
                            timestamp_unix_ms: 999,
                        },
                    )),
                })),
            }),
        );
        assert!(matches!(
            resp_mic.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));
        let evs = mic.events.lock();
        assert_eq!(evs.len(), 1);
        assert!(evs[0].active);
        assert!((evs[0].level_db - (-18.0)).abs() < 0.01);
        assert_eq!(evs[0].timestamp_unix_ms, 999);
        drop(evs);

        let mic_err = MicPlugin {
            events: Mutex::new(Vec::new()),
            err: Some(ApiError::new(pb::ErrorCode::Internal, "mic fail")),
        };
        let resp_err = dispatch_envelope(
            Some(&mic_err),
            None,
            Some(pb::HostEnvelope {
                request_id: 12,
                payload: Some(pb::host_envelope::Payload::OnEvent(pb::OnEventRequest {
                    event: Some(pb::on_event_request::Event::MicActivity(
                        pb::MicActivityEvent::default(),
                    )),
                })),
            }),
        );
        match resp_err.payload {
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                assert!(!ack.ok);
                assert_eq!(ack.error.unwrap().message, "mic fail");
            }
            other => panic!("unexpected payload: {other:?}"),
        }
    }

    struct WsPlugin {
        events: Mutex<Vec<pb::WsEvent>>,
        err: Option<ApiError>,
    }
    impl Plugin for WsPlugin {
        fn manifest(&self) -> Option<pb::Manifest> {
            Some(pb::Manifest {
                uuid: "com.example.ws".into(),
                name: "WSPlugin".into(),
                ..Default::default()
            })
        }
        fn on_ws_event(&self, ev: pb::WsEvent) -> Result<(), SdkError> {
            self.events.lock().push(ev);
            match &self.err {
                Some(e) => Err(SdkError::Api(e.clone())),
                None => Ok(()),
            }
        }
    }

    struct StubTransport {
        sent: Mutex<Vec<pb::PluginEnvelope>>,
    }
    impl HostTransport for StubTransport {
        fn call(&self, req: pb::PluginEnvelope) -> Result<pb::HostCallResponse, SdkError> {
            self.sent.lock().push(req);
            Ok(pb::HostCallResponse {
                ok: true,
                ..Default::default()
            })
        }
    }

    // Mirrors Go: TestDispatchOnWSEventAndHostWSHelpers
    #[test]
    fn dispatch_on_ws_event_and_host_ws_helpers() {
        let plain = PlainPlugin;
        let resp_plain = dispatch_envelope(
            Some(&plain),
            None,
            Some(pb::HostEnvelope {
                request_id: 20,
                payload: Some(pb::host_envelope::Payload::OnWsEvent(
                    pb::OnWsEventRequest {
                        event: Some(pb::WsEvent {
                            conn_id: "main".into(),
                            kind: pb::WsEventKind::Open as i32,
                            ..Default::default()
                        }),
                    },
                )),
            }),
        );
        match resp_plain.payload {
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                assert!(!ack.ok);
                assert_eq!(
                    ack.error.unwrap().code,
                    pb::ErrorCode::UnsupportedCapability as i32
                );
            }
            other => panic!("unexpected payload: {other:?}"),
        }

        let ws = WsPlugin {
            events: Mutex::new(Vec::new()),
            err: None,
        };
        let resp_ok = dispatch_envelope(
            Some(&ws),
            None,
            Some(pb::HostEnvelope {
                request_id: 21,
                payload: Some(pb::host_envelope::Payload::OnWsEvent(
                    pb::OnWsEventRequest {
                        event: Some(pb::WsEvent {
                            conn_id: "goxlr".into(),
                            kind: pb::WsEventKind::Message as i32,
                            text: r#"{"Ok":true}"#.into(),
                            ..Default::default()
                        }),
                    },
                )),
            }),
        );
        assert!(matches!(
            resp_ok.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));
        {
            let evs = ws.events.lock();
            assert_eq!(evs.len(), 1);
            assert_eq!(evs[0].conn_id, "goxlr");
            assert_eq!(evs[0].text, r#"{"Ok":true}"#);
        }

        let ws_err = WsPlugin {
            events: Mutex::new(Vec::new()),
            err: Some(ApiError::new(pb::ErrorCode::Internal, "ws fail")),
        };
        let resp_err = dispatch_envelope(
            Some(&ws_err),
            None,
            Some(pb::HostEnvelope {
                request_id: 22,
                payload: Some(pb::host_envelope::Payload::OnWsEvent(
                    pb::OnWsEventRequest {
                        event: Some(pb::WsEvent {
                            conn_id: "goxlr".into(),
                            kind: pb::WsEventKind::Error as i32,
                            error: "boom".into(),
                            ..Default::default()
                        }),
                    },
                )),
            }),
        );
        match resp_err.payload {
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                assert!(!ack.ok);
                assert_eq!(ack.error.unwrap().message, "ws fail");
            }
            other => panic!("unexpected payload: {other:?}"),
        }

        let tr = Arc::new(StubTransport {
            sent: Mutex::new(Vec::new()),
        });
        let h = Host::new(tr.clone());
        let mut headers = HashMap::new();
        headers.insert("X-Test".into(), "1".into());
        h.ws_connect(
            "goxlr",
            "ws://127.0.0.1:14564/api/websocket",
            headers,
            vec!["json".into()],
        )
        .unwrap();
        h.ws_send_text("goxlr", "GetStatus").unwrap();
        h.ws_send_binary("goxlr", vec![1, 2, 3]).unwrap();
        h.ws_close("goxlr", 1000, "done").unwrap();

        let sent = tr.sent.lock();
        assert_eq!(sent.len(), 4);
        match &sent[0].payload {
            Some(pb::plugin_envelope::Payload::WsConnect(c)) => {
                assert_eq!(c.url, "ws://127.0.0.1:14564/api/websocket");
                assert_eq!(c.subprotocols, vec!["json"]);
            }
            other => panic!("unexpected: {other:?}"),
        }
        match &sent[1].payload {
            Some(pb::plugin_envelope::Payload::WsSend(s)) => {
                assert_eq!(s.text, "GetStatus");
                assert!(!s.is_binary);
            }
            other => panic!("unexpected: {other:?}"),
        }
        match &sent[2].payload {
            Some(pb::plugin_envelope::Payload::WsSend(s)) => {
                assert_eq!(s.binary, vec![1, 2, 3]);
                assert!(s.is_binary);
            }
            other => panic!("unexpected: {other:?}"),
        }
        match &sent[3].payload {
            Some(pb::plugin_envelope::Payload::WsClose(c)) => {
                assert_eq!(c.code, 1000);
            }
            other => panic!("unexpected: {other:?}"),
        }
    }

    struct SttPlugin {
        events: Mutex<Vec<pb::VoiceTranscriptEvent>>,
        err: Option<ApiError>,
    }
    impl Plugin for SttPlugin {
        fn manifest(&self) -> Option<pb::Manifest> {
            Some(pb::Manifest {
                uuid: "com.example.stt".into(),
                name: "STTPlugin".into(),
                ..Default::default()
            })
        }
        fn on_voice_transcript(&self, ev: pb::VoiceTranscriptEvent) -> Result<(), SdkError> {
            self.events.lock().push(ev);
            match &self.err {
                Some(e) => Err(SdkError::Api(e.clone())),
                None => Ok(()),
            }
        }
    }

    // Mirrors Go: TestDispatchOnVoiceTranscript
    #[test]
    fn dispatch_on_voice_transcript() {
        let plain = PlainPlugin;
        let resp_plain = dispatch_envelope(
            Some(&plain),
            None,
            Some(pb::HostEnvelope {
                request_id: 30,
                payload: Some(pb::host_envelope::Payload::OnEvent(pb::OnEventRequest {
                    event: Some(pb::on_event_request::Event::VoiceTranscript(
                        pb::VoiceTranscriptEvent {
                            id: "stt-1".into(),
                            text: "hello world".into(),
                            ..Default::default()
                        },
                    )),
                })),
            }),
        );
        assert!(matches!(
            resp_plain.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));

        let stt = SttPlugin {
            events: Mutex::new(Vec::new()),
            err: None,
        };
        let resp_ok = dispatch_envelope(
            Some(&stt),
            None,
            Some(pb::HostEnvelope {
                request_id: 31,
                payload: Some(pb::host_envelope::Payload::OnEvent(pb::OnEventRequest {
                    event: Some(pb::on_event_request::Event::VoiceTranscript(
                        pb::VoiceTranscriptEvent {
                            id: "stt-2".into(),
                            text: "Hello stream!".into(),
                            normalized_text: "hello stream".into(),
                            detected_lang: "en".into(),
                            decode_ms: 42,
                            timestamp_unix_ms: 123456,
                            stream_session_id: 7,
                            ..Default::default()
                        },
                    )),
                })),
            }),
        );
        assert!(matches!(
            resp_ok.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));
        {
            let evs = stt.events.lock();
            assert_eq!(evs.len(), 1);
            assert_eq!(evs[0].id, "stt-2");
            assert_eq!(evs[0].text, "Hello stream!");
            assert_eq!(evs[0].stream_session_id, 7);
        }

        let stt_err = SttPlugin {
            events: Mutex::new(Vec::new()),
            err: Some(ApiError::new(pb::ErrorCode::Internal, "stt fail")),
        };
        let resp_err = dispatch_envelope(
            Some(&stt_err),
            None,
            Some(pb::HostEnvelope {
                request_id: 32,
                payload: Some(pb::host_envelope::Payload::OnEvent(pb::OnEventRequest {
                    event: Some(pb::on_event_request::Event::VoiceTranscript(
                        pb::VoiceTranscriptEvent {
                            id: "stt-3".into(),
                            text: "boom".into(),
                            ..Default::default()
                        },
                    )),
                })),
            }),
        );
        match resp_err.payload {
            Some(pb::plugin_envelope::Payload::Ack(ack)) => {
                assert!(!ack.ok);
                assert_eq!(ack.error.unwrap().message, "stt fail");
            }
            other => panic!("unexpected payload: {other:?}"),
        }
    }

    #[test]
    fn dispatch_run_action_unimplemented_continues_chain() {
        let plain = PlainPlugin;
        let resp = dispatch_envelope(
            Some(&plain),
            None,
            Some(pb::HostEnvelope {
                request_id: 40,
                payload: Some(pb::host_envelope::Payload::RunAction(
                    pb::RunActionRequest {
                        action_id: "do_thing".into(),
                        ..Default::default()
                    },
                )),
            }),
        );
        match resp.payload {
            Some(pb::plugin_envelope::Payload::RunActionResponse(r)) => {
                assert!(r.continue_chain);
                assert_eq!(
                    r.error.unwrap().code,
                    pb::ErrorCode::UnsupportedCapability as i32
                );
            }
            other => panic!("unexpected payload: {other:?}"),
        }
    }
}
