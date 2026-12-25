package pluginsdk

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestFrameAndPreambleRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, WritePreamble(&buf, 1, 0, "secret-token-123"))
	maj, minMinor, tok, err := ReadPreamble(&buf)
	require.NoError(t, err)
	require.Equal(t, uint16(1), maj)
	require.Equal(t, uint16(0), minMinor)
	require.Equal(t, "secret-token-123", tok)

	in := &pluginv1.HostEnvelope{
		RequestId: 42,
		Payload:   &pluginv1.HostEnvelope_GetManifest{GetManifest: &pluginv1.GetManifestRequest{}},
	}
	require.NoError(t, WriteFrame(&buf, in))
	var out pluginv1.HostEnvelope
	require.NoError(t, ReadFrame(&buf, &out))
	require.Equal(t, uint64(42), out.GetRequestId())
	require.NotNil(t, out.GetGetManifest())
}

func TestAPIErrorRoundTrip(t *testing.T) {
	orig := &APIError{
		Code:              pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_CAPABILITY,
		Message:           "missing ui.v1",
		Detail:            "update host",
		RequiredMajor:     1,
		RequiredMinor:     1,
		MissingCapability: "ui.v1",
	}
	pb := ToProto(orig)
	got := FromProto(pb)
	var apiErr *APIError
	require.ErrorAs(t, got, &apiErr)
	require.Equal(t, orig.Code, apiErr.Code)
	require.Equal(t, orig.MissingCapability, apiErr.MissingCapability)
	require.Contains(t, apiErr.Error(), "missing ui.v1")
	require.Nil(t, FromProto(nil))
	require.NotNil(t, ToProto(errors.New("plain error")))
}

func TestSettingsMapHelpers(t *testing.T) {
	var m *pluginv1.SettingsMap
	m = SetSettingString(m, "name", "TownCrier")
	m = SetSettingNumber(m, "limit", 42)
	m = SetSettingBool(m, "enabled", true)
	m = SetSettingInfo(m, "status", "Connected", true)
	m = SetSettingLink(m, "auth", "https://example.com", "Authorize")
	m = SetSettingButton(m, "btn", "Click", false)

	require.Equal(t, "TownCrier", GetSettingString(m, "name", ""))
	require.Equal(t, float64(42), GetSettingNumber(m, "limit", 0))
	require.True(t, GetSettingBool(m, "enabled", false))
	require.Equal(t, "Connected", GetSettingString(m, "status", ""))
	require.Equal(t, "https://example.com", GetSettingString(m, "auth", ""))
}

type stubPlainPlugin struct {
	BasePlugin
}

func (stubPlainPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{Uuid: "com.example.plain", Name: "Plain"}
}

type stubOverlayStylePlugin struct {
	BasePlugin
	got *pluginv1.OnOverlayStyleChangedRequest
	err error
}

func (s *stubOverlayStylePlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{Uuid: "com.example.styled", Name: "Styled"}
}

func (s *stubOverlayStylePlugin) OnOverlayStyleChanged(req *pluginv1.OnOverlayStyleChangedRequest) error {
	s.got = req
	return s.err
}

func TestDispatchOnOverlayStyleChanged(t *testing.T) {
	// Plugin without OverlayStylePlugin returns ackOK so client-side JS widgets don't fail.
	respPlain := dispatchEnvelope(stubPlainPlugin{}, nil, &pluginv1.HostEnvelope{
		RequestId: 7,
		Payload: &pluginv1.HostEnvelope_OnOverlayStyleChanged{
			OnOverlayStyleChanged: &pluginv1.OnOverlayStyleChangedRequest{WidgetId: "now_playing"},
		},
	})
	require.True(t, respPlain.GetAck().GetOk())

	// Plugin implementing OverlayStylePlugin receives the request and propagates errors cleanly.
	styled := &stubOverlayStylePlugin{}
	req := &pluginv1.OnOverlayStyleChangedRequest{
		WidgetId:     "now_playing",
		Values:       SetSettingString(nil, "accent_color", "#38BDF8"),
		CustomCss:    ".card { opacity: 0.9; }",
		UseHostTheme: true,
	}
	respStyled := dispatchEnvelope(styled, nil, &pluginv1.HostEnvelope{
		RequestId: 8,
		Payload:   &pluginv1.HostEnvelope_OnOverlayStyleChanged{OnOverlayStyleChanged: req},
	})
	require.True(t, respStyled.GetAck().GetOk())
	require.NotNil(t, styled.got)
	require.Equal(t, "now_playing", styled.got.GetWidgetId())
	require.Equal(t, "#38BDF8", GetSettingString(styled.got.GetValues(), "accent_color", ""))
	require.True(t, styled.got.GetUseHostTheme())

	styled.err = &APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, Message: "bad css"}
	respErr := dispatchEnvelope(styled, nil, &pluginv1.HostEnvelope{
		RequestId: 9,
		Payload:   &pluginv1.HostEnvelope_OnOverlayStyleChanged{OnOverlayStyleChanged: req},
	})
	require.False(t, respErr.GetAck().GetOk())
	require.Equal(t, "bad css", respErr.GetAck().GetError().GetMessage())
}

type stubMicActivityPlugin struct {
	BasePlugin
	events []*pluginv1.MicActivityEvent
	err    error
}

func (s *stubMicActivityPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{Uuid: "com.example.mic", Name: "MicPlugin"}
}

func (s *stubMicActivityPlugin) OnMicActivity(ev *pluginv1.MicActivityEvent) error {
	s.events = append(s.events, ev)
	return s.err
}

func TestDispatchOnMicActivity(t *testing.T) {
	// Plugin without MicActivityPlugin returns ackOK safely.
	respPlain := dispatchEnvelope(stubPlainPlugin{}, nil, &pluginv1.HostEnvelope{
		RequestId: 10,
		Payload: &pluginv1.HostEnvelope_OnEvent{
			OnEvent: &pluginv1.OnEventRequest{
				Event: &pluginv1.OnEventRequest_MicActivity{
					MicActivity: &pluginv1.MicActivityEvent{Active: true, LevelDb: -22.5, TimestampUnixMs: 12345},
				},
			},
		},
	})
	require.True(t, respPlain.GetAck().GetOk())

	// Plugin implementing MicActivityPlugin receives MicActivityEvent and propagates errors.
	micPlug := &stubMicActivityPlugin{}
	respMic := dispatchEnvelope(micPlug, nil, &pluginv1.HostEnvelope{
		RequestId: 11,
		Payload: &pluginv1.HostEnvelope_OnEvent{
			OnEvent: &pluginv1.OnEventRequest{
				Event: &pluginv1.OnEventRequest_MicActivity{
					MicActivity: &pluginv1.MicActivityEvent{Active: true, LevelDb: -18.0, TimestampUnixMs: 999},
				},
			},
		},
	})
	require.True(t, respMic.GetAck().GetOk())
	require.Len(t, micPlug.events, 1)
	require.True(t, micPlug.events[0].GetActive())
	require.InDelta(t, -18.0, float64(micPlug.events[0].GetLevelDb()), 0.01)
	require.Equal(t, int64(999), micPlug.events[0].GetTimestampUnixMs())

	micPlug.err = &APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INTERNAL, Message: "mic fail"}
	respErr := dispatchEnvelope(micPlug, nil, &pluginv1.HostEnvelope{
		RequestId: 12,
		Payload: &pluginv1.HostEnvelope_OnEvent{
			OnEvent: &pluginv1.OnEventRequest{
				Event: &pluginv1.OnEventRequest_MicActivity{
					MicActivity: &pluginv1.MicActivityEvent{Active: false},
				},
			},
		},
	})
	require.False(t, respErr.GetAck().GetOk())
	require.Equal(t, "mic fail", respErr.GetAck().GetError().GetMessage())
}

type stubWSPlugin struct {
	BasePlugin
	events []*pluginv1.WSEvent
	err    error
}

func (s *stubWSPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{Uuid: "com.example.ws", Name: "WSPlugin"}
}

func (s *stubWSPlugin) OnWSEvent(ev *pluginv1.WSEvent) error {
	s.events = append(s.events, ev)
	return s.err
}

type stubHostTransport struct {
	sent []*pluginv1.PluginEnvelope
}

func (t *stubHostTransport) Call(req *pluginv1.PluginEnvelope) (*pluginv1.HostCallResponse, error) {
	t.sent = append(t.sent, req)
	return &pluginv1.HostCallResponse{Ok: true}, nil
}

func TestDispatchOnWSEventAndHostWSHelpers(t *testing.T) {
	respPlain := dispatchEnvelope(stubPlainPlugin{}, nil, &pluginv1.HostEnvelope{
		RequestId: 20,
		Payload: &pluginv1.HostEnvelope_OnWsEvent{
			OnWsEvent: &pluginv1.OnWSEventRequest{
				Event: &pluginv1.WSEvent{ConnId: "main", Kind: pluginv1.WSEventKind_WS_EVENT_KIND_OPEN},
			},
		},
	})
	require.False(t, respPlain.GetAck().GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_CAPABILITY, respPlain.GetAck().GetError().GetCode())

	wsPlug := &stubWSPlugin{}
	respOpen := dispatchEnvelope(wsPlug, nil, &pluginv1.HostEnvelope{
		RequestId: 21,
		Payload: &pluginv1.HostEnvelope_OnWsEvent{
			OnWsEvent: &pluginv1.OnWSEventRequest{
				Event: &pluginv1.WSEvent{
					ConnId: "goxlr",
					Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_MESSAGE,
					Text:   `{"Ok":true}`,
				},
			},
		},
	})
	require.True(t, respOpen.GetAck().GetOk())
	require.Len(t, wsPlug.events, 1)
	require.Equal(t, "goxlr", wsPlug.events[0].GetConnId())
	require.Equal(t, `{"Ok":true}`, wsPlug.events[0].GetText())

	wsPlug.err = &APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INTERNAL, Message: "ws fail"}
	respErr := dispatchEnvelope(wsPlug, nil, &pluginv1.HostEnvelope{
		RequestId: 22,
		Payload: &pluginv1.HostEnvelope_OnWsEvent{
			OnWsEvent: &pluginv1.OnWSEventRequest{
				Event: &pluginv1.WSEvent{ConnId: "goxlr", Kind: pluginv1.WSEventKind_WS_EVENT_KIND_ERROR, Error: "boom"},
			},
		},
	})
	require.False(t, respErr.GetAck().GetOk())
	require.Equal(t, "ws fail", respErr.GetAck().GetError().GetMessage())

	tr := &stubHostTransport{}
	h := newHost(tr)
	require.NoError(t, h.WSConnect("goxlr", "ws://127.0.0.1:14564/api/websocket", map[string]string{"X-Test": "1"}, "json"))
	require.NoError(t, h.WSSendText("goxlr", "GetStatus"))
	require.NoError(t, h.WSSendBinary("goxlr", []byte{1, 2, 3}))
	require.NoError(t, h.WSClose("goxlr", 1000, "done"))

	require.Len(t, tr.sent, 4)
	require.Equal(t, "ws://127.0.0.1:14564/api/websocket", tr.sent[0].GetWsConnect().GetUrl())
	require.Equal(t, []string{"json"}, tr.sent[0].GetWsConnect().GetSubprotocols())
	require.Equal(t, "GetStatus", tr.sent[1].GetWsSend().GetText())
	require.False(t, tr.sent[1].GetWsSend().GetIsBinary())
	require.Equal(t, []byte{1, 2, 3}, tr.sent[2].GetWsSend().GetBinary())
	require.True(t, tr.sent[2].GetWsSend().GetIsBinary())
	require.Equal(t, int32(1000), tr.sent[3].GetWsClose().GetCode())
}

type stubVoiceTranscriptPlugin struct {
	BasePlugin
	events []*pluginv1.VoiceTranscriptEvent
	err    error
}

func (s *stubVoiceTranscriptPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{Uuid: "com.example.stt", Name: "STTPlugin"}
}

func (s *stubVoiceTranscriptPlugin) OnVoiceTranscript(ev *pluginv1.VoiceTranscriptEvent) error {
	s.events = append(s.events, ev)
	return s.err
}

func TestDispatchOnVoiceTranscript(t *testing.T) {
	// Plugin without VoiceTranscriptPlugin returns ackOK safely.
	respPlain := dispatchEnvelope(stubPlainPlugin{}, nil, &pluginv1.HostEnvelope{
		RequestId: 30,
		Payload: &pluginv1.HostEnvelope_OnEvent{
			OnEvent: &pluginv1.OnEventRequest{
				Event: &pluginv1.OnEventRequest_VoiceTranscript{
					VoiceTranscript: &pluginv1.VoiceTranscriptEvent{Id: "stt-1", Text: "hello world"},
				},
			},
		},
	})
	require.True(t, respPlain.GetAck().GetOk())

	// Plugin implementing VoiceTranscriptPlugin receives VoiceTranscriptEvent and propagates errors.
	sttPlug := &stubVoiceTranscriptPlugin{}
	respOK := dispatchEnvelope(sttPlug, nil, &pluginv1.HostEnvelope{
		RequestId: 31,
		Payload: &pluginv1.HostEnvelope_OnEvent{
			OnEvent: &pluginv1.OnEventRequest{
				Event: &pluginv1.OnEventRequest_VoiceTranscript{
					VoiceTranscript: &pluginv1.VoiceTranscriptEvent{
						Id:              "stt-2",
						Text:            "Hello stream!",
						NormalizedText:  "hello stream",
						DetectedLang:    "en",
						DecodeMs:        42,
						TimestampUnixMs: 123456,
						StreamSessionId: 7,
					},
				},
			},
		},
	})
	require.True(t, respOK.GetAck().GetOk())
	require.Len(t, sttPlug.events, 1)
	require.Equal(t, "stt-2", sttPlug.events[0].GetId())
	require.Equal(t, "Hello stream!", sttPlug.events[0].GetText())
	require.Equal(t, int64(7), sttPlug.events[0].GetStreamSessionId())

	sttPlug.err = &APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INTERNAL, Message: "stt fail"}
	respErr := dispatchEnvelope(sttPlug, nil, &pluginv1.HostEnvelope{
		RequestId: 32,
		Payload: &pluginv1.HostEnvelope_OnEvent{
			OnEvent: &pluginv1.OnEventRequest{
				Event: &pluginv1.OnEventRequest_VoiceTranscript{
					VoiceTranscript: &pluginv1.VoiceTranscriptEvent{Id: "stt-3", Text: "boom"},
				},
			},
		},
	})
	require.False(t, respErr.GetAck().GetOk())
	require.Equal(t, "stt fail", respErr.GetAck().GetError().GetMessage())
}

func TestHostCapabilityDiscoveryAndFallback(t *testing.T) {
	t.Parallel()

	// v1.7+ host populates both supported_capabilities and granted_capabilities.
	h := newHost(nil)
	resp := dispatchEnvelope(stubPlainPlugin{}, h, &pluginv1.HostEnvelope{
		RequestId: 40,
		Payload: &pluginv1.HostEnvelope_Init{
			Init: &pluginv1.InitRequest{
				HostApiVersion:        &pluginv1.ProtocolVersion{Major: 1, Minor: 7, Patch: 0},
				HostAppVersion:        "v0.5.0-beta2",
				SupportedCapabilities: []string{"core.v1", "eventlog.v1", " overlay.widgets.v2 ", "core.v1"},
				GrantedCapabilities:   []string{"core.v1", "overlay.widgets.v2"},
			},
		},
	})
	require.True(t, resp.GetAck().GetOk())
	require.Equal(t, "v0.5.0-beta2", h.HostAppVersion())
	require.Equal(t, uint32(7), h.HostAPIVersion().GetMinor())
	require.True(t, h.HasCapability("eventlog.v1"))
	require.True(t, h.HasCapability("overlay.widgets.v2"))
	require.False(t, h.HasCapability("missing.v1"))
	require.True(t, h.HasGrantedCapability("core.v1"))
	require.True(t, h.HasGrantedCapability("overlay.widgets.v2"))
	require.False(t, h.HasGrantedCapability("eventlog.v1"))
	require.Equal(t, []string{"core.v1", "eventlog.v1", "overlay.widgets.v2"}, h.SupportedCapabilities())
	require.Equal(t, []string{"core.v1", "overlay.widgets.v2"}, h.GrantedCapabilities())

	// Pre-v1.7 host without granted_capabilities falls back to supported_capabilities.
	legacyHost := newHost(nil)
	legacyHost.setInitInfo(&pluginv1.InitRequest{
		HostApiVersion:        &pluginv1.ProtocolVersion{Major: 1, Minor: 6, Patch: 0},
		SupportedCapabilities: []string{"core.v1", "eventlog.v1"},
	})
	require.True(t, legacyHost.HasGrantedCapability("eventlog.v1"))
	require.False(t, legacyHost.HasGrantedCapability("overlay.widgets.v2"))
	require.Empty(t, legacyHost.GrantedCapabilities())

	// v1.7+ host with an explicitly empty granted_capabilities list must be authoritative.
	v17Empty := newHost(nil)
	v17Empty.setInitInfo(&pluginv1.InitRequest{
		HostApiVersion:        &pluginv1.ProtocolVersion{Major: 1, Minor: 7, Patch: 0},
		SupportedCapabilities: []string{"core.v1", "eventlog.v1"},
		GrantedCapabilities:   nil,
	})
	require.True(t, v17Empty.HasCapability("eventlog.v1"))
	require.False(t, v17Empty.HasGrantedCapability("eventlog.v1"))
	require.Empty(t, v17Empty.GrantedCapabilities())
}

