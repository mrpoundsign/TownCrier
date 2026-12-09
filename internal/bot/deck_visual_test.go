package bot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"net"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func decodeDataURI(t *testing.T, uri string) string {
	t.Helper()
	const prefix = "data:image/svg+xml;base64,"
	require.True(t, strings.HasPrefix(uri, prefix), "expected svg data URI, got %q", uri)
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, prefix))
	require.NoError(t, err)
	return string(raw)
}

func TestDefaultBotActionVisualAndSVGRenderer(t *testing.T) {
	t.Parallel()

	def := DefaultBotActionVisual(config.BotActionDef{
		ID:   "act-1",
		Name: "Unified Mic",
	})
	require.Equal(t, "Unified Mic", def.Title)
	require.Equal(t, DefaultBotDeckColor, def.Color)
	require.Equal(t, DefaultBotDeckBg, def.BackgroundColor)
	require.Equal(t, DefaultBotDeckIcon, def.Icon)

	svg := decodeDataURI(t, def.Image)
	require.NoError(t, xml.Unmarshal([]byte(svg), new(any)))
	// Resting default tile on dark slate uses borderless TownCrier megaphone without an alert ring.
	require.NotContains(t, svg, `<rect x="4"`)
	require.Contains(t, svg, `<polygon points="45,56 87,22 101,58 52,70"`)

	// Custom background renders full bleed, all rects specify both rx and ry, and equal fg/bg auto-contrasts.
	custom := RenderBotDeckTileSVG("mic_off", "#EF4444", "#EF4444", "MIC", "MUTED", 1)
	customSVG := decodeDataURI(t, custom)
	require.NoError(t, xml.Unmarshal([]byte(customSVG), new(any)))
	require.Contains(t, customSVG, `<rect width="144" height="144" rx="14" ry="14" fill="#EF4444"/>`)
	require.Contains(t, customSVG, `fill="#F8FAFC">MUTED</text>`)
	require.NotContains(t, customSVG, `fill="#1E293B"`)

	rectRe := regexp.MustCompile(`<rect\b[^>]*>`)
	for _, m := range rectRe.FindAllString(customSVG, -1) {
		require.Contains(t, m, `rx=`, "rect missing rx: %s", m)
		require.Contains(t, m, `ry=`, "rect missing ry: %s", m)
	}
}

func TestDeckVisualSubActionAndOBSMutedCondition(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	micMuted := false
	obsSrv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer func() { _ = ws.Close() }()
		_ = sendObsTestMsg(ws, 0, map[string]any{"obsWebSocketVersion": "5.0.0", "rpcVersion": 1})
		_, _ = recvObsTestMsg(ws)
		_ = sendObsTestMsg(ws, 2, map[string]any{"negotiatedRpcVersion": 1})
		for {
			reqEnv, rErr := recvObsTestMsg(ws)
			if rErr != nil {
				return
			}
			var req struct {
				RequestType string         `json:"requestType"`
				RequestID   string         `json:"requestId"`
				RequestData map[string]any `json:"requestData"`
			}
			_ = json.Unmarshal(reqEnv.D, &req)
			respData := map[string]any{}
			switch req.RequestType {
			case "GetInputList":
				respData["inputs"] = []any{map[string]any{"inputName": "Mic/Aux"}}
			case "GetInputMute":
				respData["inputMuted"] = micMuted
			case "SetInputMute":
				if v, ok := req.RequestData["inputMuted"].(bool); ok {
					micMuted = v
				}
			}
			_ = sendObsTestMsg(ws, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  respData,
			})
		}
	}))
	defer obsSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-mic-btn",
			Name:    "Unified Mic",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "s-cond", Kind: "if_else", Enabled: true,
					LHS: "%obs.muted(Mic/Aux)%", Operator: "eq", RHS: "true",
					ThenSubActions: []config.BotSubActionDef{
						{
							ID: "s-red", Kind: "deck_visual", Enabled: true,
							DeckVisual: &config.BotDeckVisualDef{
								Title:    "MIC %global.tag%",
								Subtitle: "MUTED",
								Color:    "#EF4444",
								Icon:     "mic_off",
								State:    1,
							},
						},
					},
					ElseSubActions: []config.BotSubActionDef{
						{
							ID: "s-green", Kind: "deck_visual", Enabled: true,
							DeckVisual: &config.BotDeckVisualDef{
								Title:    "MIC",
								Subtitle: "LIVE",
								Color:    "#22C55E",
								Icon:     "mic",
								State:    0,
							},
						},
					},
				},
			},
		},
		{
			ID:      "act-reset",
			Name:    "Reset Mic Button",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "s-reset", Kind: "deck_visual", Enabled: true,
					TargetActionID: "act-mic-btn",
					DeckVisual:     &config.BotDeckVisualDef{Reset: true},
				},
			},
		},
	}

	require.NoError(t, st.SetGlobalVar("tag", "string", "CH1", false))

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
	})
	defer func() { _ = eng.Close() }()

	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, eng.OBSClient().Connect(context.Background(), host, port, ""))

	// Wait for discovery to cache Mic/Aux unmuted state.
	require.Eventually(t, func() bool {
		_, ok := eng.OBSClient().ResolveInputMute(context.Background(), "Mic/Aux")
		return ok
	}, 2*time.Second, 10*time.Millisecond)

	// Unmuted -> Else branch updates act-mic-btn green LIVE.
	require.NoError(t, eng.RunActionByID("act-mic-btn", nil, true))
	require.Eventually(t, func() bool {
		vis, ok := eng.ActionVisual("act-mic-btn")
		return ok && vis.Color == "#22C55E" && vis.Subtitle == "LIVE" && vis.Icon == "mic"
	}, 2*time.Second, 10*time.Millisecond)

	// Mute OBS Mic/Aux -> Then branch updates act-mic-btn red MUTED with interpolated var.
	require.NoError(t, eng.OBSClient().SetInputMute(context.Background(), "Mic/Aux", true))
	require.NoError(t, eng.RunActionByID("act-mic-btn", nil, true))
	require.Eventually(t, func() bool {
		vis, ok := eng.ActionVisual("act-mic-btn")
		return ok && vis.Color == "#EF4444" && vis.Title == "MIC CH1" && vis.Subtitle == "MUTED" && vis.State == 1
	}, 2*time.Second, 10*time.Millisecond)

	// Reset clears override back to default.
	require.NoError(t, eng.RunActionByID("act-reset", nil, true))
	require.Eventually(t, func() bool {
		_, ok := eng.ActionVisual("act-mic-btn")
		return !ok
	}, 2*time.Second, 10*time.Millisecond)
}

func TestOBSStreamingAndRecordingTemplateTokens(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	streamActive := true
	recordActive := false
	obsSrv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer func() { _ = ws.Close() }()
		_ = sendObsTestMsg(ws, 0, map[string]any{"obsWebSocketVersion": "5.0.0", "rpcVersion": 1})
		_, _ = recvObsTestMsg(ws)
		_ = sendObsTestMsg(ws, 2, map[string]any{"negotiatedRpcVersion": 1})
		for {
			reqEnv, rErr := recvObsTestMsg(ws)
			if rErr != nil {
				return
			}
			var req struct {
				RequestType string `json:"requestType"`
				RequestID   string `json:"requestId"`
			}
			_ = json.Unmarshal(reqEnv.D, &req)
			respData := map[string]any{}
			switch req.RequestType {
			case "GetStreamStatus":
				respData["outputActive"] = streamActive
			case "GetRecordStatus":
				respData["outputActive"] = recordActive
			case "ToggleStream":
				streamActive = !streamActive
				respData["outputActive"] = streamActive
			case "ToggleRecord":
				recordActive = !recordActive
				respData["outputActive"] = recordActive
			}
			_ = sendObsTestMsg(ws, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  respData,
			})
		}
	}))
	defer obsSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-stream-check",
			Name:    "Check Stream Status",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "s1", Kind: "deck_visual", Enabled: true,
					DeckVisual: &config.BotDeckVisualDef{
						Title:    "LIVE:%obs.streaming%",
						Subtitle: "REC:%obs.recording%",
					},
				},
			},
		},
	}

	connectedCh := make(chan struct{}, 1)
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		OnOBSEvent: func(ev obs.Event) {
			if ev.Type == "Connected" {
				select {
				case connectedCh <- struct{}{}:
				default:
				}
			}
		},
	})
	defer func() { _ = eng.Close() }()

	// While disconnected, both tokens evaluate to false.
	require.NoError(t, eng.RunActionByID("act-stream-check", nil, true))
	require.Eventually(t, func() bool {
		vis, ok := eng.ActionVisual("act-stream-check")
		return ok && vis.Title == "LIVE:false" && vis.Subtitle == "REC:false"
	}, 2*time.Second, 10*time.Millisecond)

	// On OBS connect, discovery hydrates initial streaming=true, recording=false before Connected fires.
	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, eng.OBSClient().Connect(context.Background(), host, port, ""))

	select {
	case <-connectedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OBS Connected discovery event")
	}

	require.NoError(t, eng.RunActionByID("act-stream-check", nil, true))
	require.Eventually(t, func() bool {
		vis, ok := eng.ActionVisual("act-stream-check")
		return ok && vis.Title == "LIVE:true" && vis.Subtitle == "REC:false"
	}, 2*time.Second, 10*time.Millisecond)

	// Toggle stream off and recording on updates cached tokens immediately.
	require.NoError(t, eng.OBSClient().ToggleStream(context.Background()))
	require.NoError(t, eng.OBSClient().ToggleRecord(context.Background()))
	require.NoError(t, eng.RunActionByID("act-stream-check", nil, true))
	require.Eventually(t, func() bool {
		vis, ok := eng.ActionVisual("act-stream-check")
		return ok && vis.Title == "LIVE:false" && vis.Subtitle == "REC:true"
	}, 2*time.Second, 10*time.Millisecond)
}
