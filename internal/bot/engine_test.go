package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestEngineCommandsQueuesFlowAndSubActions(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.NoError(t, st.AddUserToGroup("VIPPlus", "twitch", "u1", "Alice"))

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("api-ok"))
	}))
	defer httpSrv.Close()

	var obsMu sync.Mutex
	var obsScene string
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
			if req.RequestType == "SetCurrentProgramScene" {
				obsMu.Lock()
				obsScene, _ = req.RequestData["sceneName"].(string)
				obsMu.Unlock()
			}
			_ = sendObsTestMsg(ws, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  map[string]any{},
			})
		}
	}))
	defer obsSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:                "cmd-greet",
			Name:              "VIP Greeting",
			Enabled:           true,
			Trigger:           "!greet",
			Aliases:           []string{"!hi"},
			ConsumeTTS:        true,
			GlobalCooldownSec: 60,
			AllowedGroups:     []string{"VIPPlus"},
			ActionID:          "act-greet",
		},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{
			ID:       "vc-scene",
			Name:     "Switch to BRB",
			Enabled:  true,
			Phrase:   "be right back",
			ActionID: "act-brb",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-greet",
			Name:    "Greet Flow",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "inc_var", Enabled: true, Scope: "global_persistent", Key: "greets", Delta: 1},
				{ID: "s2", Kind: "http_request", Enabled: true, Method: "GET", URL: httpSrv.URL, SaveVar: "apiRes"},
				{
					ID: "s3", Kind: "if_else", Enabled: true, LHS: "%global.greets%", Operator: "eq", RHS: "1",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "s3a", Kind: "plugin_action", Enabled: true, PluginUUID: "p1", PluginActionID: "enrich", Params: map[string]string{"who": "%user%"}},
						{ID: "s3b", Kind: "send_chat", Enabled: true, Text: "Hello %user% #%global.greets% (%global.apiRes% %plugOut%)!"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{ID: "s3c", Kind: "break", Enabled: true},
					},
				},
			},
		},
		{
			ID:      "act-brb",
			Name:    "BRB Scene",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{ID: "o1", Kind: "obs", Enabled: true, OBSOperation: "set_scene", OBSScene: "BRB"},
			},
		},
	}

	var mu sync.Mutex
	var chatSent []string
	chatCh := make(chan string, 2)

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			chatSent = append(chatSent, text)
			mu.Unlock()
			chatCh <- text
			return nil
		},
		RunPluginAction: func(_ context.Context, _, _ string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
			return true, &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{
				"plugOut": {Kind: &pluginv1.ActionValue_StringVal{StringVal: args.GetArgs()["who"].GetStringVal() + "-ok"}},
			}}, nil
		},
	})
	eng.SetHTTPClient(httpSrv.Client())
	defer func() { _ = eng.Close() }()

	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, eng.OBSClient().Connect(context.Background(), host, port, ""))

	// Unauthorized user does NOT match group gate
	consumed := eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u2", UserName: "Bob", Text: "!hi"})
	require.False(t, consumed)

	// Authorized group member triggers alias "!hi" and consumes TTS
	consumed = eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "Alice", Text: "!hi"})
	require.True(t, consumed)

	select {
	case msg := <-chatCh:
		require.Equal(t, "Hello Alice #1 (api-ok Alice-ok)!", msg)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chat sub-action")
	}

	// Second call hits global cooldown (0 extra chat messages)
	consumedAgain := eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "Alice", Text: "!greet"})
	require.False(t, consumedAgain)
	mu.Lock()
	require.Len(t, chatSent, 1)
	mu.Unlock()

	// Voice transcript triggers OBS scene switch
	eng.OnVoiceTranscript("Hey folks I will be right back in a minute")
	require.Eventually(t, func() bool {
		obsMu.Lock()
		defer obsMu.Unlock()
		return obsScene == "BRB"
	}, 2*time.Second, 20*time.Millisecond)
}

func TestTimerMinChatLinesAndLiveOnly(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	live := false
	var fired int
	var mu sync.Mutex

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Timers = []config.BotTimerDef{
		{
			ID:              "tm1",
			Name:            "Discord Link",
			Enabled:         true,
			IntervalSeconds: 1,
			LiveOnly:        true,
			MinChatLines:    2,
			ActionID:        "act-tm",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-tm",
			Name:    "Timer Chat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "c1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "Join Discord!"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig:    func() *config.Config { return cfg.Clone() },
		IsStreamLive: func() bool { return live },
		SendChat: func(_ context.Context, _, _, _ string, _ string, _ bool, _ string) error {
			mu.Lock()
			fired++
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	base := time.Now()
	eng.evaluateTimers(base)
	// Offline + 0 chat lines -> should not fire
	eng.evaluateTimers(base.Add(2 * time.Second))
	mu.Lock()
	require.Equal(t, 0, fired)
	mu.Unlock()

	// Going live anchors LiveOnly timer instead of firing immediately
	live = true
	eng.evaluateTimers(base.Add(3 * time.Second))
	mu.Lock()
	require.Equal(t, 0, fired)
	mu.Unlock()

	// 2 chat lines while live + IntervalSeconds (1s) elapsed -> fires!
	eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Text: "line 1"})
	eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Text: "line 2"})
	eng.evaluateTimers(base.Add(4 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return fired == 1
	}, 2*time.Second, 20*time.Millisecond)
}

func sendObsTestMsg(ws *websocket.Conn, op int, d any) error {
	rawD, _ := json.Marshal(d)
	env, _ := json.Marshal(map[string]any{"op": op, "d": json.RawMessage(rawD)})
	return websocket.Message.Send(ws, string(env))
}

func recvObsTestMsg(ws *websocket.Conn) (struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
}, error) {
	var raw string
	var out struct {
		Op int             `json:"op"`
		D  json.RawMessage `json:"d"`
	}
	if err := websocket.Message.Receive(ws, &raw); err != nil {
		return out, err
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out, nil
}

func TestEngineExpandedOBSSubActions(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var calls []string
	var lastText string
	var lastVisible *bool
	var lastFilterEnabled *bool
	var lastVolMul float64

	obsSrv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer func() { _ = ws.Close() }()
		_ = sendObsTestMsg(ws, 0, map[string]any{"obsWebSocketVersion": "5.4.2", "rpcVersion": 1})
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
			mu.Lock()
			calls = append(calls, req.RequestType)
			mu.Unlock()

			resp := map[string]any{}
			switch req.RequestType {
			case "GetVersion":
				resp = map[string]any{"obsVersion": "30.2.3", "obsWebSocketVersion": "5.4.2"}
			case "GetSceneList":
				resp = map[string]any{
					"currentProgramSceneName": "Main",
					"scenes":                  []any{map[string]any{"sceneName": "Main"}},
				}
			case "GetSceneItemId":
				resp = map[string]any{"sceneItemId": 12}
			case "GetSourceFilter":
				resp = map[string]any{"filterEnabled": false}
			case "SetSourceFilterEnabled":
				v, _ := req.RequestData["filterEnabled"].(bool)
				mu.Lock()
				lastFilterEnabled = &v
				mu.Unlock()
			case "GetSceneItemTransform":
				resp = map[string]any{
					"sceneItemTransform": map[string]any{
						"positionX": 100.0, "positionY": 100.0, "rotation": 0.0,
						"scaleX": 1.0, "scaleY": 1.0, "width": 800.0, "height": 450.0,
						"alignment": 5, "boundsType": "OBS_BOUNDS_NONE",
					},
				}
			case "SetInputSettings":
				if settings, ok := req.RequestData["inputSettings"].(map[string]any); ok {
					mu.Lock()
					lastText, _ = settings["text"].(string)
					mu.Unlock()
				}
			case "GetInputVolume":
				resp = map[string]any{"inputVolumeMul": 0.125}
			case "SetInputVolume":
				v, _ := req.RequestData["inputVolumeMul"].(float64)
				mu.Lock()
				lastVolMul = v
				mu.Unlock()
			case "SetSceneItemEnabled":
				v, _ := req.RequestData["sceneItemEnabled"].(bool)
				mu.Lock()
				lastVisible = &v
				mu.Unlock()
			case "CustomEcho":
				who, _ := req.RequestData["who"].(string)
				resp = map[string]any{"echoed": who}
			}
			_ = sendObsTestMsg(ws, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  resp,
			})
		}
	}))
	defer obsSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-enhance",
			Name:    "Enhance Bit",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "obs", Enabled: true, OBSOperation: "set_filter_enabled", OBSSource: "Camera", OBSFilter: "EnhanceMove"},
				{ID: "s2", Kind: "obs", Enabled: true, OBSOperation: "zoom_source", OBSScene: "Main", OBSSource: "Camera", OBSZoomFactor: 1.5},
				{ID: "s3", Kind: "obs", Enabled: true, OBSOperation: "reset_transform", OBSScene: "Main", OBSSource: "Camera"},
				{ID: "s4", Kind: "obs", Enabled: true, OBSOperation: "set_text", OBSInput: "BannerText", Text: "Enhance by %user%"},
				{ID: "s5", Kind: "obs", Enabled: true, OBSOperation: "set_volume", OBSInput: "Mic/Aux", OBSMode: "step", OBSVolumePct: 25},
				{ID: "s6", Kind: "obs", Enabled: true, OBSOperation: "custom_request", OBSRequestType: "CustomEcho", OBSRequestData: `{"who":"%user%"}`},
				{ID: "s7", Kind: "obs", Enabled: true, OBSOperation: "set_source_visible", OBSScene: "Main", OBSSource: "Camera", OBSVisible: false},
				{ID: "s8", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "resp=%obsResponse%"},
			},
		},
	}

	chatCh := make(chan string, 1)
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			chatCh <- text
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, eng.OBSClient().Connect(context.Background(), host, port, ""))

	require.NoError(t, eng.RunActionByID("act-enhance", map[string]string{"user": "Alice"}, false))

	select {
	case msg := <-chatCh:
		require.Equal(t, `resp={"echoed":"Alice"}`, msg)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for expanded OBS action chain")
	}

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, lastFilterEnabled)
	require.True(t, *lastFilterEnabled)
	require.Equal(t, "Enhance by Alice", lastText)
	require.InDelta(t, 0.421875, lastVolMul, 0.0001)
	require.NotNil(t, lastVisible)
	require.False(t, *lastVisible)
	require.Contains(t, calls, "SetSceneItemTransform")
}

func TestEngineOBSSceneConditionBranching(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	currentScene := "Main"
	zoomedCount := 0
	sceneSwitchCount := 0

	obsSrv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer func() { _ = ws.Close() }()
		_ = sendObsTestMsg(ws, 0, map[string]any{"obsWebSocketVersion": "5.4.2", "rpcVersion": 1})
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
			resp := map[string]any{}
			switch req.RequestType {
			case "GetVersion":
				resp = map[string]any{"obsVersion": "30.2.3", "obsWebSocketVersion": "5.4.2"}
			case "GetSceneList", "GetCurrentProgramScene":
				mu.Lock()
				resp = map[string]any{
					"currentProgramSceneName": currentScene,
					"scenes": []any{
						map[string]any{"sceneName": "Enhance"},
						map[string]any{"sceneName": "Main"},
					},
				}
				mu.Unlock()
			case "SetCurrentProgramScene":
				mu.Lock()
				currentScene, _ = req.RequestData["sceneName"].(string)
				sceneSwitchCount++
				mu.Unlock()
			case "GetSceneItemId":
				resp = map[string]any{"sceneItemId": 12}
			case "GetSceneItemTransform":
				resp = map[string]any{
					"sceneItemTransform": map[string]any{
						"positionX": 0.0, "positionY": 0.0,
						"scaleX": 1.0, "scaleY": 1.0,
						"width": 1920.0, "height": 1080.0,
						"alignment": 5, "boundsType": "OBS_BOUNDS_NONE",
					},
				}
			case "SetSceneItemTransform":
				mu.Lock()
				zoomedCount++
				mu.Unlock()
			}
			_ = sendObsTestMsg(ws, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  resp,
			})
		}
	}))
	defer obsSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-zoom",
			Name:    "Enhance Zoom",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "z1", Kind: "obs", Enabled: true, OBSOperation: "zoom_source", OBSScene: "Enhance", OBSSource: "Camera", OBSZoomFactor: 1.35},
			},
		},
		{
			ID:      "act-enhance",
			Name:    "Smart Enhance",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:       "c1",
					Kind:     "if_else",
					Enabled:  true,
					LHS:      "%obs.scene%",
					Operator: "eq",
					RHS:      "Enhance",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "t1", Kind: "run_action", Enabled: true, TargetActionID: "act-zoom"},
						{ID: "t2", Kind: "break", Enabled: true},
					},
				},
				{ID: "s1", Kind: "obs", Enabled: true, OBSOperation: "set_scene", OBSScene: "Enhance"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
	})
	defer func() { _ = eng.Close() }()

	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, eng.OBSClient().Connect(context.Background(), host, port, ""))

	// Run 1: OBS starts on "Main" -> condition false -> switches to "Enhance", does NOT zoom.
	require.NoError(t, eng.RunActionByID("act-enhance", nil, true))
	mu.Lock()
	require.Equal(t, "Enhance", currentScene)
	require.Equal(t, 1, sceneSwitchCount)
	require.Equal(t, 0, zoomedCount)
	mu.Unlock()

	// Run 2: OBS is now on "Enhance" -> condition true -> runs "Enhance Zoom" and breaks (no extra scene switch).
	require.NoError(t, eng.RunActionByID("act-enhance", nil, true))
	mu.Lock()
	require.Equal(t, 1, sceneSwitchCount)
	require.Equal(t, 1, zoomedCount)
	mu.Unlock()
}

func TestEngineDeclaredGlobalSessionAndPerActionVariables(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "lifetime", Scope: "global", Kind: "int", DefaultValue: "10"},
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-child",
			Name:    "Child Action",
			Enabled: true,
			Variables: []config.BotVariableDef{
				{Name: "tmp", Scope: "action", Kind: "string", DefaultValue: "child-def"},
			},
			SubActions: []config.BotSubActionDef{
				{ID: "ch1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "child=%action.tmp%"},
			},
		},
		{
			ID:      "act-main",
			Name:    "Main Action",
			Enabled: true,
			Variables: []config.BotVariableDef{
				{Name: "tmp", Scope: "action", Kind: "int", DefaultValue: "5"},
			},
			SubActions: []config.BotSubActionDef{
				{ID: "m1", Kind: "inc_var", Enabled: true, Scope: "global", Key: "lifetime", Delta: 1},
				{ID: "m2", Kind: "inc_var", Enabled: true, Scope: "session", Key: "deaths", Delta: 2},
				{ID: "m3", Kind: "inc_var", Enabled: true, Scope: "action", Key: "tmp", Delta: 3},
				{ID: "m4", Kind: "run_action", Enabled: true, TargetActionID: "act-child"},
				{ID: "m5", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "g=%global.lifetime% s=%session.deaths% a=%action.tmp%"},
			},
		},
	}

	var sent []string
	var mu sync.Mutex
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	eng.SyncConfig()
	gv, ok := st.GetGlobalVar("lifetime", false)
	require.True(t, ok)
	require.Equal(t, "10", gv.Value)
	sv, ok := st.GetGlobalVar("deaths", true)
	require.True(t, ok)
	require.Equal(t, "0", sv.Value)

	// Run 1: lifetime 10->11, deaths 0->2, per-action tmp 5->8 (child has its own tmp="child-def").
	require.NoError(t, eng.RunActionByID("act-main", nil, true))
	mu.Lock()
	require.Equal(t, []string{"child=child-def", "g=11 s=2 a=8"}, sent)
	sent = nil
	mu.Unlock()

	// Run 2: lifetime 11->12, deaths 2->4, per-action tmp resets to 5 -> 5+3 = 8!
	require.NoError(t, eng.RunActionByID("act-main", nil, true))
	mu.Lock()
	require.Equal(t, []string{"child=child-def", "g=12 s=4 a=8"}, sent)
	sent = nil
	mu.Unlock()

	// Re-syncing config must NOT overwrite live global/session values.
	eng.SyncConfig()
	gv, _ = st.GetGlobalVar("lifetime", false)
	require.Equal(t, "12", gv.Value)
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "4", sv.Value)

	// Stream session start resets Session vars back to default (0) while keeping Global vars (12).
	eng.OnStreamSessionStart()
	gv, _ = st.GetGlobalVar("lifetime", false)
	require.Equal(t, "12", gv.Value)
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)
}

func TestPlatformTriggersRangesFiltersCooldownsAndRedemptionStatus(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{
			ID:              "tr-exact-bits",
			Name:            "Exact 100 Bits",
			Enabled:         true,
			Source:          "platform_event",
			EventKind:       "cheer",
			Platform:        "twitch",
			MinAmount:       100,
			MaxAmount:       100,
			UserCooldownSec: 60,
			ConsumeTTS:      true,
			ActionID:        "act-record",
		},
		{
			ID:             "tr-powerup",
			Name:           "Celebration Power-Up",
			Enabled:        true,
			Source:         "platform_event",
			EventKind:      "cheer",
			Platform:       "twitch",
			RewardFilter:   "celebration",
			ItemFilterMode: "contains",
			ActionID:       "act-record",
		},
		{
			ID:             "tr-tiktok-gift",
			Name:           "TikTok Galaxy",
			Enabled:        true,
			Source:         "platform_event",
			EventKind:      "gift",
			Platform:       "tiktok",
			RewardFilter:   "^galaxy|universe$",
			ItemFilterMode: "regex",
			MinAmount:      500,
			MaxAmount:      2000,
			ActionID:       "act-record",
		},
		{
			ID:        "tr-any-paid",
			Name:      "Any Paid",
			Enabled:   true,
			Source:    "platform_event",
			EventKind: "any_paid",
			MinAmount: 10,
			ActionID:  "act-paid",
		},
		{
			ID:         "tr-redemp-fulfill",
			Name:       "Hydrate Redemption",
			Enabled:    true,
			Source:     "platform_event",
			EventKind:  "redemption",
			Platform:   "twitch",
			RewardFilter: "Hydrate",
			ConsumeTTS: true,
			ActionID:   "act-fulfill",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-record",
			Name:    "Record Event",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{ID: "r1", Kind: "set_var", Enabled: true, Scope: "global_ephemeral", Key: "last_hit", VarKind: "string", Value: "%kind%|%item%|%amount%|%currency%|%count%|%months%|%subTier%"},
			},
		},
		{
			ID:      "act-paid",
			Name:    "Record Paid",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "p1", Kind: "inc_var", Enabled: true, Scope: "global_ephemeral", Key: "paid_hits", Delta: 1},
			},
		},
		{
			ID:      "act-fulfill",
			Name:    "Fulfill Reward",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "f1", Kind: "redemption_status", Enabled: true, RedemptionStatus: "FULFILLED"},
			},
		},
	}

	var mu sync.Mutex
	var fulfillCalls []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		UpdateRedemptionStatus: func(_ context.Context, platform, rewardID, redemptionID, status string) error {
			mu.Lock()
			fulfillCalls = append(fulfillCalls, platform+":"+rewardID+":"+redemptionID+":"+status)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. Exact 100 bits matches & consumes TTS, second call from same user hits UserCooldownSec while a different user succeeds
	require.True(t, eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindCheer, UserID: "u1", UserName: "alice", Amount: 100, Count: 100, Currency: "bits"}))
	require.False(t, eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindCheer, UserID: "u1", UserName: "alice", Amount: 100, Count: 100, Currency: "bits"}))
	require.True(t, eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindCheer, UserID: "u2", UserName: "bob", Amount: 100, Count: 100, Currency: "bits"}))
	// 101 bits does NOT match exact 100..100 trigger (does not consume TTS), though it increments any_paid
	require.False(t, eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindCheer, UserID: "u3", UserName: "carol", Amount: 101, Count: 101, Currency: "bits"}))

	// 2. Power-Up cheer with ItemName="On-Screen Celebration" matches contains "celebration"
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindCheer, UserID: "u4", UserName: "dan", Amount: 500, Count: 500, Currency: "bits", ItemName: "On-Screen Celebration", RewardTitle: "On-Screen Celebration"})
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("last_hit", true)
		return ok && v.Value == "cheer|On-Screen Celebration|500|bits|500||"
	}, 2*time.Second, 20*time.Millisecond)

	// 3. TikTok regex + range filter
	eng.OnEvent(&chat.Event{Platform: "tiktok", Kind: chat.EventKindGift, UserID: "u5", UserName: "eve", ItemName: "Galaxy", RewardTitle: "Galaxy", Amount: 1000, Count: 1, Currency: "Diamonds"})
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("last_hit", true)
		return ok && v.Value == "gift|Galaxy|1000|Diamonds|1||"
	}, 2*time.Second, 20*time.Millisecond)

	// 4. Channel Point redemption triggers Fulfill sub-action with %rewardId% and %redemptionId% and consumes TTS
	consumed := eng.OnEvent(&chat.Event{
		ID:          "red-888",
		Platform:    "twitch",
		Kind:        chat.EventKindRedemption,
		UserID:      "u6",
		UserName:    "frank",
		RewardID:    "rew-hydrate",
		RewardTitle: "Hydrate",
		Amount:      500,
		Currency:    "points",
	})
	require.True(t, consumed)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(fulfillCalls) == 1 && fulfillCalls[0] == "twitch:rew-hydrate:red-888:FULFILLED"
	}, 2*time.Second, 20*time.Millisecond)

	// 5. any_paid fired for all 5 paid events above (100, 100, 100, 101, 500, 1000 = 6)
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("paid_hits", true)
		return ok && v.Value == "6"
	}, 2*time.Second, 20*time.Millisecond)

	// 6. TestTrigger synthesizes event and runs bound action
	require.NoError(t, eng.TestTrigger(cfg.Bot.Triggers[2]))
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("last_hit", true)
		return ok && v.Value == "gift|^galaxy|universe$|500|Diamonds|1||"
	}, 2*time.Second, 20*time.Millisecond)
	require.NoError(t, eng.TestTrigger(cfg.Bot.Triggers[1]))
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("last_hit", true)
		return ok && v.Value == "cheer|celebration|100|bits|100||"
	}, 2*time.Second, 20*time.Millisecond)
}

func TestOBSEventTriggersMuteFilteringAndVoiceSubtitlesSubAction(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = false // Initially disabled to verify OnOBSEvent still forwards to host bridge
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{
			ID:             "tr-mute-only",
			Name:           "Mic Muted",
			Enabled:        true,
			Source:         "obs_event",
			EventKind:      "InputMuteStateChanged",
			OBSInputFilter: "mic/aux", // case-insensitive
			OBSMuteState:   "muted",
			ActionID:       "act-mute",
		},
		{
			ID:             "tr-unmute-only",
			Name:           "Mic Unmuted",
			Enabled:        true,
			Source:         "obs_event",
			EventKind:      "InputMuteStateChanged",
			OBSInputFilter: "Mic/Aux",
			OBSMuteState:   "unmuted",
			ActionID:       "act-unmute",
		},
		{
			ID:             "tr-any-mute",
			Name:           "Any Mute",
			Enabled:        true,
			Source:         "obs_event",
			EventKind:      "InputMuteStateChanged",
			OBSInputFilter: "Desktop Audio",
			OBSMuteState:   "any",
			ActionID:       "act-record-obs",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-mute",
			Name:    "Pause CC",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "m1", Kind: "voice_subtitles", Enabled: true, Operation: "pause"},
				{ID: "m2", Kind: "set_var", Enabled: true, Scope: "session", Key: "obs_mute_hit", VarKind: "string", Value: "%inputName%|%inputMuted%|%muteState%|%cc.paused%"},
			},
		},
		{
			ID:      "act-unmute",
			Name:    "Resume CC",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "u1", Kind: "voice_subtitles", Enabled: true, Operation: "resume"},
				{ID: "u2", Kind: "set_var", Enabled: true, Scope: "session", Key: "obs_unmute_hit", VarKind: "string", Value: "%inputName%|%inputMuted%|%muteState%|%cc.paused%"},
			},
		},
		{
			ID:      "act-record-obs",
			Name:    "Record OBS Mute",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "r1", Kind: "voice_subtitles", Enabled: true, Operation: "toggle"},
				{ID: "r2", Kind: "voice_subtitles", Enabled: true, Operation: "clear"},
				{ID: "r3", Kind: "set_var", Enabled: true, Scope: "session", Key: "desktop_hit", VarKind: "string", Value: "%inputName%|%muteState%"},
			},
		},
	}

	var mu sync.Mutex
	var forwarded []obs.Event
	var ccOps []string
	var ccPaused bool

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config {
			mu.Lock()
			defer mu.Unlock()
			return cfg.Clone()
		},
		OnOBSEvent: func(ev obs.Event) {
			mu.Lock()
			forwarded = append(forwarded, ev)
			mu.Unlock()
		},
		ControlVoiceSubtitles: func(op string) error {
			mu.Lock()
			ccOps = append(ccOps, op)
			switch op {
			case "pause":
				ccPaused = true
			case "resume":
				ccPaused = false
			case "toggle":
				ccPaused = !ccPaused
			}
			mu.Unlock()
			return nil
		},
		IsVoiceSubtitlesPaused: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return ccPaused
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. Even with Bot.Enabled=false, OnOBSEvent forwards to HostBridge, while bot triggers do not fire.
	eng.onOBSEvent(obs.Event{
		Type: "InputMuteStateChanged",
		Data: map[string]any{"inputName": "Mic/Aux", "inputMuted": true},
	})
	mu.Lock()
	require.Len(t, forwarded, 1)
	require.Empty(t, ccOps)
	mu.Unlock()

	// 2. Enable Bot -> Mic/Aux muted matches tr-mute-only only, pauses CC, and resolves %cc.paused%.
	mu.Lock()
	cfg.Bot.Enabled = true
	mu.Unlock()

	eng.onOBSEvent(obs.Event{
		Type: "InputMuteStateChanged",
		Data: map[string]any{"inputName": "Mic/Aux", "inputMuted": true},
	})
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("obs_mute_hit", true)
		return ok && v.Value == "Mic/Aux|true|muted|true"
	}, 2*time.Second, 20*time.Millisecond)
	_, unmuteFired := st.GetGlobalVar("obs_unmute_hit", true)
	require.False(t, unmuteFired)

	// 3. Mic/Aux unmuted matches tr-unmute-only and resumes CC.
	eng.onOBSEvent(obs.Event{
		Type: "InputMuteStateChanged",
		Data: map[string]any{"inputName": "Mic/Aux", "inputMuted": false},
	})
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("obs_unmute_hit", true)
		return ok && v.Value == "Mic/Aux|false|unmuted|false"
	}, 2*time.Second, 20*time.Millisecond)

	// 4. Different source ("Other Mic") does NOT match Mic/Aux or Desktop Audio filters.
	eng.onOBSEvent(obs.Event{
		Type: "InputMuteStateChanged",
		Data: map[string]any{"inputName": "Other Mic", "inputMuted": true},
	})
	time.Sleep(40 * time.Millisecond)
	_, desktopHit := st.GetGlobalVar("desktop_hit", true)
	require.False(t, desktopHit)

	// 5. Desktop Audio with OBSMuteState="any" fires and invokes toggle + clear.
	eng.onOBSEvent(obs.Event{
		Type: "InputMuteStateChanged",
		Data: map[string]any{"inputName": "Desktop Audio", "inputMuted": true},
	})
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("desktop_hit", true)
		return ok && v.Value == "Desktop Audio|muted"
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"pause", "resume", "toggle", "clear"}, ccOps)
	mu.Unlock()

	// 6. TestTrigger synthesizes InputMuteStateChanged args cleanly.
	require.NoError(t, st.DeleteGlobalVar("obs_mute_hit", true))
	require.NoError(t, eng.TestTrigger(cfg.Bot.Triggers[0]))
	require.Eventually(t, func() bool {
		v, ok := st.GetGlobalVar("obs_mute_hit", true)
		return ok && v.Value == "mic/aux|true|muted|true"
	}, 2*time.Second, 20*time.Millisecond)
}

func TestEvalConditionCaseSensitivityAndNeqConsistency(t *testing.T) {
	// Default (caseInsensitive=true)
	require.True(t, evalCondition("GZClayground", "eq", "gzclayground", true))
	require.False(t, evalCondition("GZClayground", "neq", "gzclayground", true))
	require.True(t, evalCondition("Hello World", "contains", "world", true))
	require.False(t, evalCondition("Alice", "eq", "Bob", true))
	require.True(t, evalCondition("Alice", "neq", "Bob", true))

	// Explicit case-sensitive (caseInsensitive=false)
	require.False(t, evalCondition("GZClayground", "eq", "gzclayground", false))
	require.True(t, evalCondition("GZClayground", "neq", "gzclayground", false))
	require.True(t, evalCondition("GZClayground", "eq", "GZClayground", false))
	require.False(t, evalCondition("GZClayground", "neq", "GZClayground", false))
	require.False(t, evalCondition("Hello World", "contains", "world", false))
	require.True(t, evalCondition("Hello World", "contains", "World", false))

	// End-to-end execution honoring BotSubActionDef.CaseInsensitive nil (default true) vs false
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	f := false
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-cond",
			Name:    "Condition Case Test",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:             "c1",
					Kind:           "if_else",
					Enabled:        true,
					LHS:            "%arg0%",
					Operator:       "eq",
					RHS:            "GZClayground",
					ThenSubActions: []config.BotSubActionDef{{ID: "t1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "ci-match"}},
					ElseSubActions: []config.BotSubActionDef{{ID: "e1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "ci-miss"}},
				},
				{
					ID:              "c2",
					Kind:            "if_else",
					Enabled:         true,
					LHS:             "%arg0%",
					Operator:        "neq",
					RHS:             "GZClayground",
					CaseInsensitive: &f,
					ThenSubActions:  []config.BotSubActionDef{{ID: "t2", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "cs-neq"}},
					ElseSubActions:  []config.BotSubActionDef{{ID: "e2", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "cs-eq"}},
				},
			},
		},
	}

	var mu sync.Mutex
	var sent []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	require.NoError(t, eng.RunActionByID("act-cond", map[string]string{"arg0": "gzclayground"}, true))
	mu.Lock()
	require.Equal(t, []string{"ci-match", "cs-neq"}, sent)
	sent = nil
	mu.Unlock()

	require.NoError(t, eng.RunActionByID("act-cond", map[string]string{"arg0": "GZClayground"}, true))
	mu.Lock()
	require.Equal(t, []string{"ci-match", "cs-eq"}, sent)
	mu.Unlock()
}

func TestSetVarArgumentScopeAndRegexTransforms(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	f := false
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-normalize-user",
			Name:    "Normalize User Arg",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				// 1. Strip @ via regex_extract ($1)
				{
					ID:           "sv-1",
					Kind:         "set_var",
					Enabled:      true,
					Scope:        "arg",
					Key:          "arg0",
					Value:        "%arg0%",
					ValueMode:    "regex_extract",
					RegexPattern: `^@?([A-Za-z0-9_]+)$`,
					RegexOutput:  "$1",
				},
				// 2. Canonicalize known creator casing via regex_extract literal output (case-insensitive default)
				{
					ID:           "sv-2",
					Kind:         "set_var",
					Enabled:      true,
					Scope:        "arg",
					Key:          "arg0",
					Value:        "%arg0%",
					ValueMode:    "regex_extract",
					RegexPattern: `^gzclayground$`,
					RegexOutput:  "GZClayground",
				},
				// 3. Extract named capture into targetUser
				{
					ID:           "sv-3",
					Kind:         "set_var",
					Enabled:      true,
					Scope:        "arg",
					Key:          "targetUser",
					Value:        "%arg0%",
					ValueMode:    "regex_extract",
					RegexPattern: `^(?P<handle>[A-Za-z0-9_]+)$`,
					RegexOutput:  "${handle}",
				},
				// 4. Case-sensitive regex_replace only replaces lowercase prefix "other"
				{
					ID:              "sv-4",
					Kind:            "set_var",
					Enabled:         true,
					Scope:           "arg",
					Key:             "tag",
					Value:           "GZClayground",
					ValueMode:       "regex_replace",
					RegexPattern:    `gz`,
					RegexOutput:     "XX",
					CaseInsensitive: &f,
				},
				// 5. Invalid regex does not crash and leaves existing value intact
				{
					ID:           "sv-5",
					Kind:         "set_var",
					Enabled:      true,
					Scope:        "arg",
					Key:          "arg0",
					Value:        "%arg0%",
					ValueMode:    "regex_extract",
					RegexPattern: `[unclosed`,
					RegexOutput:  "broken",
				},
				// 6. Send chat sees updated %arg0%, %targetUser%, and %tag%
				{
					ID:       "sv-6",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "https://twitch.tv/%arg0% (%targetUser% | %tag%)",
				},
			},
		},
	}

	var mu sync.Mutex
	var sent []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	// @GZclayground -> GZClayground
	require.NoError(t, eng.RunActionByID("act-normalize-user", map[string]string{"arg0": "@GZclayground"}, true))
	// Non-matching user passes step 2 unchanged (step 1 still strips @)
	require.NoError(t, eng.RunActionByID("act-normalize-user", map[string]string{"arg0": "@SomeOtherDev"}, true))

	mu.Lock()
	require.Equal(t, []string{
		"https://twitch.tv/GZClayground (GZClayground | GZClayground)",
		"https://twitch.tv/SomeOtherDev (SomeOtherDev | GZClayground)",
	}, sent)
	mu.Unlock()
}

func TestPlatformActionValidationAndStopOnError(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-so",
			Name:    "Twitch Shoutout",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:        "pa-so",
					Kind:      "platform_action",
					Enabled:   true,
					Platform:  "twitch",
					Operation: "shoutout",
					SendAs:    "auto",
				},
				{
					ID:       "pa-chat",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "Go follow %shoutoutUser% (%shoutoutUserId%)!",
				},
			},
		},
		{
			ID:      "act-clip",
			Name:    "Clip & Post",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:        "pa-clip",
					Kind:      "platform_action",
					Enabled:   true,
					Platform:  "twitch",
					Operation: "create_clip",
					SaveVar:   "last_clip",
				},
				{
					ID:       "pa-clip-chat",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "Clipped: %clipUrl% | saved=%session.last_clip%",
				},
			},
		},
		{
			ID:      "act-bad-chan",
			Name:    "Bad Channel Update",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:        "pa-chan",
					Kind:      "platform_action",
					Enabled:   true,
					Platform:  "twitch",
					Operation: "update_channel_info",
				},
				{
					ID:       "pa-chan-chat",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "Should never send",
				},
			},
		},
	}

	var mu sync.Mutex
	var sent []string
	var reqs []PlatformActionRequest
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
		PlatformAction: func(_ context.Context, req PlatformActionRequest) (PlatformActionResult, error) {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			switch req.Operation {
			case "shoutout":
				if req.Target == "missinguser" {
					return PlatformActionResult{}, context.DeadlineExceeded
				}
				return PlatformActionResult{ResolvedUser: "GZClayground", ResolvedID: "4242"}, nil
			case "create_clip":
				return PlatformActionResult{ClipURL: "https://clips.twitch.tv/ClipXYZ"}, nil
			default:
				return PlatformActionResult{}, nil
			}
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. Valid shoutout strips @ from targetUser/arg0, executes, and runs downstream send_chat.
	require.NoError(t, eng.RunActionByID("act-so", map[string]string{"targetUser": "@GZClayground"}, true))
	mu.Lock()
	require.Equal(t, []string{"Go follow GZClayground (4242)!"}, sent)
	require.Len(t, reqs, 1)
	require.Equal(t, "GZClayground", reqs[0].Target)
	sent = nil
	reqs = nil
	mu.Unlock()

	// 2. Empty target fails pre-validation before bridge and stops action (send_chat skipped).
	require.NoError(t, eng.RunActionByID("act-so", map[string]string{"arg0": "   @   "}, true))
	mu.Lock()
	require.Empty(t, reqs)
	require.Empty(t, sent)
	mu.Unlock()

	// 3. Bridge/API error (e.g. nonexistent user) stops action (send_chat skipped).
	require.NoError(t, eng.RunActionByID("act-so", map[string]string{"arg0": "@missinguser"}, true))
	mu.Lock()
	require.Len(t, reqs, 1)
	require.Empty(t, sent)
	reqs = nil
	mu.Unlock()

	// 4. Create Clip sets %clipUrl% and SaveVar (%session.last_clip%) for downstream send_chat.
	require.NoError(t, eng.RunActionByID("act-clip", nil, true))
	mu.Lock()
	require.Equal(t, []string{"Clipped: https://clips.twitch.tv/ClipXYZ | saved=https://clips.twitch.tv/ClipXYZ"}, sent)
	sent = nil
	reqs = nil
	mu.Unlock()

	// 5. Empty update_channel_info fails validation and halts before send_chat.
	require.NoError(t, eng.RunActionByID("act-bad-chan", nil, true))
	mu.Lock()
	require.Empty(t, reqs)
	require.Empty(t, sent)
	mu.Unlock()
}

func TestListVariablesFirstTimeChatterAutoShoutoutWorkflow(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "vip_shoutouts", Scope: "global", Kind: "list", DefaultValue: "GZClayground, FriendTwo"},
		{Name: "shouted_out", Scope: "session", Kind: "list", DefaultValue: ""},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{
			ID:        "tr-chat",
			Name:      "Auto Shoutout VIPs",
			Enabled:   true,
			Source:    "platform_event",
			EventKind: "message",
			Platform:  "twitch",
			ActionID:  "act-vip-so",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-vip-so",
			Name:    "VIP First-Time Chatter Shoutout",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "s1",
					Kind:           "if_else",
					Enabled:        true,
					LHS:            "%global.vip_shoutouts%",
					Operator:       "list_not_contains",
					RHS:            "%user%",
					ThenSubActions: []config.BotSubActionDef{{ID: "b1", Kind: "break", Enabled: true}},
				},
				{
					ID:             "s2",
					Kind:           "if_else",
					Enabled:        true,
					LHS:            "%session.shouted_out%",
					Operator:       "list_contains",
					RHS:            "%user%",
					ThenSubActions: []config.BotSubActionDef{{ID: "b2", Kind: "break", Enabled: true}},
				},
				{
					ID:        "s3",
					Kind:      "platform_action",
					Enabled:   true,
					Platform:  "twitch",
					Operation: "shoutout",
					Target:    "%user%",
				},
				{
					ID:        "s4",
					Kind:      "set_var",
					Enabled:   true,
					Scope:     "session",
					Key:       "shouted_out",
					VarKind:   "list",
					ValueMode: "list_add_unique",
					Value:     "%user%",
				},
				{
					ID:       "s5",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "Welcome %shoutoutUser%! Shouted out %session.shouted_out.count%: %session.shouted_out.join%",
				},
			},
		},
		{
			ID:      "act-list-ops",
			Name:    "List Remove & Clear",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{ID: "r1", Kind: "set_var", Enabled: true, Scope: "global", Key: "vip_shoutouts", VarKind: "list", ValueMode: "list_remove", Value: "friendtwo"},
				{ID: "c1", Kind: "set_var", Enabled: true, Scope: "session", Key: "shouted_out", VarKind: "list", ValueMode: "list_clear"},
			},
		},
	}

	var mu sync.Mutex
	var shoutouts []string
	var chats []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		PlatformAction: func(_ context.Context, req PlatformActionRequest) (PlatformActionResult, error) {
			mu.Lock()
			shoutouts = append(shoutouts, req.Target)
			mu.Unlock()
			return PlatformActionResult{ResolvedUser: req.Target, ResolvedID: "777"}, nil
		},
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			chats = append(chats, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()
	eng.SyncConfig()

	// Substring non-match safety: "Clay" is NOT an item in ["GZClayground","FriendTwo"]
	require.False(t, evalCondition(`["GZClayground","FriendTwo"]`, "list_contains", "Clay", true))

	// 1. Non-VIP user chats -> ignored
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u9", UserName: "randomviewer", Text: "hello"})
	// 2. Substring user "clay" chats -> ignored (no partial match!)
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u8", UserName: "clay", Text: "hi"})
	// 3. VIP "gzclayground" chats twice (case-insensitive match!) -> shouted out ONLY ONCE
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "gzclayground", Text: "hey!"})
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "gzclayground", Text: "second msg"})

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 1
	}, 2*time.Second, 20*time.Millisecond)
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	require.Equal(t, []string{"gzclayground"}, shoutouts)
	require.Equal(t, []string{"Welcome gzclayground! Shouted out 1: gzclayground"}, chats)
	shoutouts = nil
	chats = nil
	mu.Unlock()

	// 4. New stream session resets session list -> VIP chats again and gets shouted out!
	eng.OnStreamSessionStart()
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "GZClayground", Text: "new stream!"})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 1
	}, 2*time.Second, 20*time.Millisecond)

	mu.Lock()
	require.Equal(t, []string{"GZClayground"}, shoutouts)
	mu.Unlock()

	// 5. list_remove & list_clear sub-actions
	require.NoError(t, eng.RunActionByID("act-list-ops", nil, true))
	gv, ok := st.GetGlobalVar("vip_shoutouts", false)
	require.True(t, ok)
	require.Equal(t, `["GZClayground"]`, gv.Value)
	sv, ok := st.GetGlobalVar("shouted_out", true)
	require.True(t, ok)
	require.Equal(t, "[]", sv.Value)
}

func TestForEachSubActionLoopContinueStopDelayAndCap(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.SetGlobalVar("vip_list", "list", `["Alpha","BadUser","Gamma"]`, true))

	huge := make([]string, 260)
	for i := range huge {
		huge[i] = "User" + strconv.Itoa(i)
	}
	require.NoError(t, st.SetGlobalVar("huge_list", "list", config.FormatBotList(huge), true))

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "vip_list", Scope: "session", Kind: "list"},
		{Name: "huge_list", Scope: "session", Kind: "list"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-target",
			Name:    "Shoutout Item",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "chk-bad",
					Kind:           "if_else",
					Enabled:        true,
					LHS:            "%arg0%",
					Operator:       "eq",
					RHS:            "BadUser",
					ThenSubActions: []config.BotSubActionDef{{ID: "brk", Kind: "break", Enabled: true}},
				},
				{
					ID:       "say",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "Shoutout %arg0% (%loopIndex%/%loopCount%)",
				},
			},
		},
		{
			ID:      "act-loop-continue",
			Name:    "Loop Continue",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "fe-cont",
					Kind:           "foreach",
					Enabled:        true,
					ListSource:     "%session.vip_list%",
					TargetActionID: "act-target",
					ItemVar:        "arg0",
					StopOnBreak:    false,
				},
				{ID: "after-cont", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "DONE-CONT"},
			},
		},
		{
			ID:      "act-loop-stop",
			Name:    "Loop StopOnBreak",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "fe-stop",
					Kind:           "foreach",
					Enabled:        true,
					ListSource:     "%session.vip_list%",
					TargetActionID: "act-target",
					ItemVar:        "arg0",
					StopOnBreak:    true,
				},
				{ID: "after-stop", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "DONE-STOP"},
			},
		},
		{
			ID:      "act-loop-empty",
			Name:    "Loop Empty",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "fe-empty",
					Kind:           "foreach",
					Enabled:        true,
					ListSource:     "",
					TargetActionID: "act-target",
				},
			},
		},
		{
			ID:      "act-count-target",
			Name:    "Count Target",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{ID: "cnt", Kind: "inc_var", Enabled: true, Scope: "session", Key: "cap_hits", Delta: 1},
			},
		},
		{
			ID:      "act-loop-cap",
			Name:    "Loop Cap",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "fe-cap",
					Kind:           "foreach",
					Enabled:        true,
					ListSource:     "%session.huge_list%",
					TargetActionID: "act-count-target",
				},
			},
		},
		{
			ID:      "act-self-loop",
			Name:    "Self Loop",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "fe-self",
					Kind:           "foreach",
					Enabled:        true,
					ListSource:     "one",
					TargetActionID: "act-self-loop",
				},
			},
		},
	}

	var mu sync.Mutex
	var chats []string
	var logs []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			chats = append(chats, text)
			mu.Unlock()
			return nil
		},
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, format)
			mu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()
	eng.SyncConfig()

	// A. StopOnBreak=false skips BadUser ("continue") and completes Gamma + post-loop step.
	require.NoError(t, eng.RunActionByID("act-loop-continue", nil, true))
	mu.Lock()
	require.Equal(t, []string{
		"Shoutout Alpha (0/3)",
		"Shoutout Gamma (2/3)",
		"DONE-CONT",
	}, chats)
	chats = nil
	mu.Unlock()

	// B. StopOnBreak=true aborts loop at BadUser, while parent action continues after foreach.
	require.NoError(t, eng.RunActionByID("act-loop-stop", nil, true))
	mu.Lock()
	require.Equal(t, []string{
		"Shoutout Alpha (0/3)",
		"DONE-STOP",
	}, chats)
	chats = nil
	mu.Unlock()

	// C. Empty list is a clean no-op.
	require.NoError(t, eng.RunActionByID("act-loop-empty", nil, true))
	mu.Lock()
	require.Empty(t, chats)
	mu.Unlock()

	// D. DelayMs + cancelled context aborts promptly without running remaining items.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	eng.executeAction(ctx, cfg.Bot, config.BotActionDef{
		ID:      "act-delay-loop",
		Enabled: true,
		SubActions: []config.BotSubActionDef{
			{
				ID:             "fe-delay",
				Kind:           "foreach",
				Enabled:        true,
				ListSource:     "one, two, three",
				TargetActionID: "act-target",
				ItemVar:        "arg0",
				DelayMs:        250,
			},
		},
	}, &execState{})
	require.Less(t, time.Since(start), 200*time.Millisecond)
	mu.Lock()
	require.Len(t, chats, 1)
	require.Equal(t, "Shoutout one (0/3)", chats[0])
	chats = nil
	mu.Unlock()

	// E. Cap at maxForEachIterations (250) and log truncation.
	require.NoError(t, eng.RunActionByID("act-loop-cap", nil, true))
	capVar, ok := st.GetGlobalVar("cap_hits", true)
	require.True(t, ok)
	require.Equal(t, strconv.Itoa(maxForEachIterations), capVar.Value)
	mu.Lock()
	require.Contains(t, logs, "For Each capped at %d items (list had %d items)")
	mu.Unlock()

	// F. Self-recursion terminates safely at maxActionDepth without panicking or hanging.
	require.NoError(t, eng.RunActionByID("act-self-loop", nil, true))
}

func TestBotLookupUserBranching(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-adduser",
			Name:    "Add User",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:        "pa-lookup",
					Kind:      "platform_action",
					Enabled:   true,
					Platform:  "twitch",
					Operation: "lookup_user",
					Target:    "%targetUser%",
				},
				{
					ID:       "cond-exists",
					Kind:     "if_else",
					Enabled:  true,
					LHS:      "%lookupExists%",
					Operator: "eq",
					RHS:      "false",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "not-found", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "MISSING:%arg0%"},
						{ID: "brk", Kind: "break", Enabled: true},
					},
				},
				{
					ID:      "found-chat",
					Kind:    "send_chat",
					Enabled: true,
					Platform: "twitch",
					Text:    "FOUND:%lookupUser%:%lookupDisplayName%:%lookupUserId%",
				},
			},
		},
	}

	var mu sync.Mutex
	var chats []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		PlatformAction: func(_ context.Context, req PlatformActionRequest) (PlatformActionResult, error) {
			if req.Operation != "lookup_user" {
				return PlatformActionResult{}, nil
			}
			if strings.EqualFold(req.Target, "KarenChauDesigns") {
				exists := true
				return PlatformActionResult{
					ResolvedUser:    "karenchaudesigns",
					ResolvedDisplay: "KarenChauDesigns",
					ResolvedID:      "777",
					UserExists:      &exists,
				}, nil
			}
			exists := false
			return PlatformActionResult{UserExists: &exists}, nil
		},
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			chats = append(chats, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()
	eng.SyncConfig()

	require.NoError(t, eng.RunActionByID("act-adduser", map[string]string{
		"arg0":       "@KarenChauDesigns",
		"targetUser": "KarenChauDesigns",
	}, true))
	require.NoError(t, eng.RunActionByID("act-adduser", map[string]string{
		"arg0":       "@ghost_nobody",
		"targetUser": "ghost_nobody",
	}, true))

	mu.Lock()
	require.Equal(t, []string{
		"FOUND:karenchaudesigns:KarenChauDesigns:777",
		"MISSING:@ghost_nobody",
	}, chats)
	mu.Unlock()
}

func TestEngineRunActionAsyncDoesNotBlockAndBypassesBlockingQueue(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-slow",
			Name:    "Slow Action",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "speak_tts", Enabled: true, Text: "slow-start"},
				{ID: "s2", Kind: "delay", Enabled: true, DelayMs: 5000},
				{ID: "s3", Kind: "speak_tts", Enabled: true, Text: "slow-end"},
			},
		},
		{
			ID:      "act-fast",
			Name:    "Fast Action",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{ID: "f1", Kind: "speak_tts", Enabled: true, Text: "fast-ran"},
			},
		},
	}

	slowStarted := make(chan struct{}, 1)
	slowEnded := make(chan struct{}, 1)
	fastRan := make(chan struct{}, 1)

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SpeakTTS: func(text, _ string, _ float32, _ int, _ string) error {
			switch text {
			case "slow-start":
				select {
				case slowStarted <- struct{}{}:
				default:
				}
			case "slow-end":
				select {
				case slowEnded <- struct{}{}:
				default:
				}
			case "fast-ran":
				select {
				case fastRan <- struct{}{}:
				default:
				}
			}
			return nil
		},
	})
	defer func() { _ = eng.Close() }()
	eng.SyncConfig()

	require.Error(t, eng.RunActionAsync("", nil, false))
	require.Error(t, eng.RunActionAsync("missing", nil, true))

	start := time.Now()
	require.NoError(t, eng.RunActionAsync("act-slow", nil, false))
	require.Less(t, time.Since(start), 500*time.Millisecond)

	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow action to start")
	}

	// While act-slow is blocked in its 5s delay on "default", bypassQueue=true should run act-fast immediately on "concurrent".
	fastStart := time.Now()
	require.NoError(t, eng.RunActionAsync("act-fast", nil, true))
	require.Less(t, time.Since(fastStart), 500*time.Millisecond)

	select {
	case <-fastRan:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for bypassed fast action to run while default queue was busy")
	}

	// ClearQueues must cancel the in-flight delay so slow-end does not execute.
	eng.ClearQueues()
	select {
	case <-slowEnded:
		t.Fatal("expected ClearQueues to cancel in-flight delay before slow-end")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestEngineOBSSubActionLogsWhenDisconnected(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-obs",
			Name:    "OBS Action",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "o1", Kind: "obs", Enabled: true, OBSOperation: "set_scene", OBSScene: "Main"},
			},
		},
	}

	var mu sync.Mutex
	var logs []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()

	require.NoError(t, eng.RunActionByID("act-obs", nil, true))

	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, logs, `OBS sub-action "set_scene" skipped: OBS is not connected`)
}

func TestRaidEventTargetUserAndLazyChannelInfo(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{
			ID:        "tr-raid-plain",
			Name:      "Raid Plain",
			Enabled:   true,
			Source:    "platform_event",
			Platform:  "twitch",
			EventKind: "raid",
			ActionID:  "act-raid-plain",
		},
		{
			ID:        "tr-raid-info",
			Name:      "Raid Info",
			Enabled:   true,
			Source:    "platform_event",
			Platform:  "twitch",
			EventKind: "raid",
			ActionID:  "act-raid-info",
		},
		{
			ID:        "tr-giftsub",
			Name:      "Gift Sub",
			Enabled:   true,
			Source:    "platform_event",
			Platform:  "twitch",
			EventKind: "gift_sub",
			ActionID:  "act-giftsub",
		},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:       "cmd-so",
			Enabled:  true,
			Trigger:  "!so",
			ActionID: "act-so-info",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-raid-plain",
			Name:    "Raid Plain",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "rp1", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "shoutout"},
				{ID: "rp2", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "PLAIN:target=%targetUser%|arg0=%arg0%|user=%user%"},
			},
		},
		{
			ID:      "act-raid-info",
			Name:    "Raid Info",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "ri1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "INFO:%displayName% (%count%): %user.category% - %user.streamTitle% [tcat=%targetUser.category%]"},
			},
		},
		{
			ID:      "act-giftsub",
			Name:    "Gift Sub Check",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "gs1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "GIFT:target=%targetUser%|arg0=%arg0%"},
			},
		},
		{
			ID:      "act-so-info",
			Name:    "SO Info",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "so1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "SO:%targetUser% -> %targetUser.category% | %targetUser.streamTitle%"},
			},
		},
	}

	var mu sync.Mutex
	var chats []string
	var shoutouts []string
	var lookupCalls []string

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		PlatformAction: func(_ context.Context, req PlatformActionRequest) (PlatformActionResult, error) {
			if req.Operation == "shoutout" {
				mu.Lock()
				shoutouts = append(shoutouts, req.Target)
				mu.Unlock()
				return PlatformActionResult{ResolvedUser: req.Target, ResolvedID: "9001"}, nil
			}
			return PlatformActionResult{}, nil
		},
		LookupChannelInfo: func(_ context.Context, platform, userID, userLogin string) (ChannelInfo, error) {
			mu.Lock()
			lookupCalls = append(lookupCalls, platform+":"+userID+":"+userLogin)
			mu.Unlock()
			return ChannelInfo{
				Title:    "Late Night Co-Working!",
				Category: "Just Chatting",
			}, nil
		},
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			chats = append(chats, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. Live Twitch raid triggers both act-raid-plain and act-raid-info:
	//    - act-raid-plain makes 0 LookupChannelInfo calls and shouts out "raiderchan" (not "raided")
	//    - act-raid-info uses user.category, user.streamTitle, and targetUser.category, calling LookupChannelInfo ONCE.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Channel:     "mychannel",
		Kind:        chat.EventKindRaid,
		UserID:      "9001",
		UserName:    "raiderchan",
		DisplayName: "RaiderChan",
		Text:        "raided with 42 viewers!",
		Count:       42,
	})

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 2 && len(shoutouts) == 1
	}, 2*time.Second, 20*time.Millisecond)

	mu.Lock()
	require.Equal(t, []string{"raiderchan"}, shoutouts)
	require.Contains(t, chats, "PLAIN:target=raiderchan|arg0=%arg0%|user=raiderchan")
	require.Contains(t, chats, "INFO:RaiderChan (42): Just Chatting - Late Night Co-Working! [tcat=Just Chatting]")
	require.Equal(t, []string{"twitch:9001:raiderchan"}, lookupCalls)
	chats = nil
	lookupCalls = nil
	mu.Unlock()

	// 2. GiftSub event preserves Recipient in %targetUser% and leaves %arg0% unset.
	eng.OnEvent(&chat.Event{
		Platform:  "twitch",
		Channel:   "mychannel",
		Kind:      chat.EventKindGiftSub,
		UserID:    "500",
		UserName:  "kindgifter",
		Recipient: "LuckyViewer",
		Text:      "gifted a subscription to LuckyViewer",
		Count:     1,
	})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 1
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"GIFT:target=LuckyViewer|arg0=%arg0%"}, chats)
	require.Empty(t, lookupCalls)
	chats = nil
	mu.Unlock()

	// 3. Chat command !so @friendchan looks up targetUser ("friendchan"), NOT chatter ("mod_alex").
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Channel:     "mychannel",
		Kind:        chat.EventKindMessage,
		UserID:      "77",
		UserName:    "mod_alex",
		DisplayName: "Mod_Alex",
		Text:        "!so @friendchan",
	})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 1
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"SO:friendchan -> Just Chatting | Late Night Co-Working!"}, chats)
	require.Equal(t, []string{"twitch::friendchan"}, lookupCalls)
	chats = nil
	lookupCalls = nil
	mu.Unlock()

	// 4. TestTrigger on a Raid trigger returns sample values without invoking LookupChannelInfo.
	require.NoError(t, eng.TestTrigger(cfg.Bot.Triggers[1]))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 1
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"INFO:Tester (25): Just Chatting - Test Stream Title [tcat=Just Chatting]"}, chats)
	require.Empty(t, lookupCalls)
	mu.Unlock()
}

func TestEngineTestActionByID_TraceAndStatuses(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.NoError(t, st.SetGlobalVar("vip_list", "list", `["Alice"]`, true))

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pong"))
	}))
	defer httpSrv.Close()

	var (
		mu       sync.Mutex
		chats    []string
		speeches []string
		chatErr  error
	)
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "vip_list", Scope: "session", Kind: "list", DefaultValue: "[]"},
		{Name: "runs", Scope: "global", Kind: "int", DefaultValue: "0"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-main",
			Name:    "Traced Main",
			Enabled: true,
			Variables: []config.BotVariableDef{
				{Name: "local_note", Scope: "action", Kind: "string", DefaultValue: "init"},
			},
			SubActions: []config.BotSubActionDef{
				{
					ID: "s1", Kind: "set_var", Enabled: true,
					Scope: "session", Key: "vip_list", VarKind: "list",
					ValueMode: "list_add_unique", Value: "%arg0%",
				},
				{
					ID: "s2", Kind: "inc_var", Enabled: true,
					Scope: "global_persistent", Key: "runs", Delta: 2,
				},
				{
					ID: "s3", Kind: "set_var", Enabled: true,
					Scope: "action", Key: "local_note", VarKind: "string",
					Value: "cat=%user.category%",
				},
				{
					ID: "s4", Kind: "if_else", Enabled: true,
					LHS: "%session.vip_list%", Operator: "list_contains", RHS: "Bob",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "s4a", Kind: "send_chat", Enabled: true, Text: "Added Bob (%action.local_note%)"},
						{ID: "s4b", Kind: "speak_tts", Enabled: false, Text: "Disabled step"},
					},
				},
				{
					ID: "s5", Kind: "http_request", Enabled: true,
					Method: "GET", URL: httpSrv.URL, SaveVar: "last_http",
				},
			},
		},
		{
			ID:      "act-disabled",
			Name:    "Disabled Action",
			Enabled: false,
		},
		{
			ID:      "act-break",
			Name:    "Break Action",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "b1", Kind: "break", Enabled: true},
				{ID: "b2", Kind: "send_chat", Enabled: true, Text: "never"},
			},
		},
		{
			ID:      "act-delay",
			Name:    "Delay Action",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "d1", Kind: "delay", Enabled: true, DelayMs: 500},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SendChat: func(ctx context.Context, platform, channel, text, replyToMsgID string, asAnnouncement bool, sendAs string) error {
			mu.Lock()
			defer mu.Unlock()
			if chatErr != nil {
				return chatErr
			}
			chats = append(chats, text)
			return nil
		},
		SpeakTTS: func(text, voiceID string, speed float32, priority int, username string) error {
			mu.Lock()
			speeches = append(speeches, text)
			mu.Unlock()
			return nil
		},
	})

	// 1. Normal multi-step trace with isTest mock channel info + VarChanges.
	res, err := eng.TestActionByID(context.Background(), "act-main", map[string]string{
		"platform": "twitch",
		"user":     "tester",
		"userId":   "test-user-1",
		"arg0":     "Bob",
	})
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	require.Equal(t, "Traced Main", res.ActionName)
	require.Len(t, res.Steps, 7) // s1, s2, s3, s4, s4a(depth=1), s4b(depth=1, skipped), s5
	require.Equal(t, 0, res.Steps[3].Depth)
	require.Equal(t, 1, res.Steps[4].Depth)
	require.Equal(t, StepStatusOK, res.Steps[4].Status)
	require.Contains(t, res.Steps[4].Detail, "Added Bob (cat=Just Chatting)")
	require.Equal(t, 1, res.Steps[5].Depth)
	require.Equal(t, StepStatusSkipped, res.Steps[5].Status)
	require.Equal(t, StepStatusOK, res.Steps[6].Status)
	require.Contains(t, res.Steps[6].Detail, "HTTP 200")

	require.Len(t, res.VarChanges, 4) // vip_list, runs, local_note, last_http
	require.Equal(t, "session", res.VarChanges[0].Scope)
	require.Equal(t, `["Alice"]`, res.VarChanges[0].Before)
	require.Equal(t, `["Alice","Bob"]`, res.VarChanges[0].After)
	require.Equal(t, "global", res.VarChanges[1].Scope)
	require.Equal(t, "2", res.VarChanges[1].After)
	require.Equal(t, "action", res.VarChanges[2].Scope)
	require.Equal(t, "cat=Just Chatting", res.VarChanges[2].After)
	require.Equal(t, "last_http", res.VarChanges[3].Key)
	require.Equal(t, "pong", res.VarChanges[3].After)
	require.Empty(t, speeches)

	// 2. Disabled action returns status="disabled".
	disRes, err := eng.TestActionByID(context.Background(), "act-disabled", nil)
	require.NoError(t, err)
	require.Equal(t, "disabled", disRes.Status)
	require.Empty(t, disRes.Steps)

	// 3. Break action returns status="stopped" and halts before b2.
	brkRes, err := eng.TestActionByID(context.Background(), "act-break", map[string]string{"platform": "twitch"})
	require.NoError(t, err)
	require.Equal(t, "stopped", brkRes.Status)
	require.Len(t, brkRes.Steps, 1)
	require.Equal(t, StepStatusBreak, brkRes.Steps[0].Status)

	// 4. Bridge error surfaces as status="error".
	mu.Lock()
	chatErr = errors.New("chat rate limited")
	mu.Unlock()
	errRes, err := eng.TestActionByID(context.Background(), "act-main", map[string]string{"platform": "twitch", "arg0": "Bob"})
	require.NoError(t, err)
	require.Equal(t, "error", errRes.Status)
	require.Contains(t, errRes.Error, "chat rate limited")

	// 5. Context cancellation during delay returns status="canceled".
	cancelCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	canRes, err := eng.TestActionByID(cancelCtx, "act-delay", nil)
	require.NoError(t, err)
	require.Equal(t, "canceled", canRes.Status)
}

func TestBuildEventArgsAndMetadataInjection(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cheerArgs := buildEventArgs(&chat.Event{
		ID:          "m-1",
		Platform:    "twitch",
		Channel:     "streamer",
		Kind:        chat.EventKindCheer,
		UserID:      "u1",
		UserName:    "Alice",
		DisplayName: "AliceDisplay",
		UserColor:   "#FF00AA",
		Roles:       []string{"moderator", "subscriber"},
		IsReply:     true,
		ReplyToUser: "bob",
		Text:        "Cheer100 \"hi\"\nworld",
		Amount:      100,
	}, "\"hi\"\nworld", []string{"hello world", "two"})

	require.Equal(t, "alice", cheerArgs["userName"])
	require.Equal(t, "twitch", cheerArgs["userType"])
	require.Equal(t, "m-1", cheerArgs["msgId"])
	require.Equal(t, "#FF00AA", cheerArgs["color"])
	require.Equal(t, "true", cheerArgs["isModerator"])
	require.Equal(t, "true", cheerArgs["isSubscribed"])
	require.Equal(t, "false", cheerArgs["isVip"])
	require.Equal(t, "false", cheerArgs["isBroadcaster"])
	require.Equal(t, "3", cheerArgs["role"])
	require.Equal(t, "true", cheerArgs["isReply"])
	require.Equal(t, "bob", cheerArgs["replyUser"])
	require.Equal(t, `\"hi\"\nworld`, cheerArgs["rawInputEscaped"])
	require.Equal(t, "%22hi%22%0Aworld", cheerArgs["rawInputUrlEncoded"])
	require.Equal(t, "hello world", cheerArgs["input0"])
	require.Equal(t, "hello+world", cheerArgs["inputUrlEncoded0"])
	require.Equal(t, "100", cheerArgs["bits"])

	raidArgs := buildEventArgs(&chat.Event{Kind: chat.EventKindRaid, Count: 42, UserName: "raider"}, "", nil)
	require.Equal(t, "42", raidArgs["viewers"])

	subArgs := buildEventArgs(&chat.Event{Kind: chat.EventKindGiftSub, SubTier: "Tier 1", Months: 6, Count: 5, Recipient: "Lucky"}, "", nil)
	require.Equal(t, "Tier 1", subArgs["tier"])
	require.Equal(t, "6", subArgs["cumulativeMonths"])
	require.Equal(t, "6", subArgs["monthsSubscribed"])
	require.Equal(t, "Lucky", subArgs["recipientUser"])
	require.Equal(t, "lucky", subArgs["recipientUserName"])
	require.Equal(t, "5", subArgs["gifts"])

	redArgs := buildEventArgs(&chat.Event{Kind: chat.EventKindRedemption, RewardTitle: "Hydrate", Amount: 500, Text: "drink water"}, "", nil)
	require.Equal(t, "Hydrate", redArgs["rewardName"])
	require.Equal(t, "500", redArgs["rewardCost"])
	require.Equal(t, "drink water", redArgs["input"])

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-1", Name: "Echo Name", Enabled: true, Trigger: "!echo", ActionID: "act-1"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-1",
			Name:    "Action One",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "sa-1", Kind: "send_chat", Enabled: true, Text: "%actionId%|%actionName%|%commandId%|%commandName%|%broadcastUser%|%broadcastUserName%|%broadcastUserId%"},
			},
		},
	}

	var sentCh = make(chan string, 1)
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		LookupBroadcasterInfo: func(platform string) (string, string, string) {
			return "999", "mychan", "MyChan"
		},
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			sentCh <- text
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "alice", Text: "!echo hi"})
	select {
	case got := <-sentCh:
		require.Equal(t, "act-1|Action One|cmd-1|Echo Name|MyChan|mychan|999", got)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for command send_chat")
	}
}

func TestEngineQueuePauseResumeAndCommandCooldownControls(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Queues = []config.BotQueueDef{
		{ID: "q1", Name: "WorkQueue", Blocking: true, MaxPending: 16},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:                "cmd-cd",
			Name:              "CooldownCmd",
			Enabled:           true,
			Trigger:           "!cd",
			GlobalCooldownSec: 60,
			UserCooldownSec:   60,
			ActionID:          "act-cd",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-cd",
			Name:    "Cooldown Action",
			Enabled: true,
			QueueID: "q1",
			SubActions: []config.BotSubActionDef{
				{ID: "sa-cd", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "ran:%rawInput%"},
			},
		},
	}

	var mu sync.Mutex
	var chats []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			chats = append(chats, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	// Pause queue -> action queued but does not run until resumed
	require.True(t, eng.PauseQueue("WorkQueue"))
	require.NoError(t, eng.RunActionByID("act-cd", map[string]string{"rawInput": "one"}, false))
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	require.Empty(t, chats)
	mu.Unlock()

	// Resume without clear -> executes pending job
	require.True(t, eng.ResumeQueue("q1", false))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 1
	}, 2*time.Second, 15*time.Millisecond)
	require.Equal(t, "ran:one", chats[0])

	// Pause all -> enqueue -> resume with clear discards pending job
	eng.PauseAllQueues()
	require.NoError(t, eng.RunActionByID("act-cd", map[string]string{"rawInput": "dropped"}, false))
	time.Sleep(40 * time.Millisecond)
	eng.ResumeAllQueues(true)
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	require.Len(t, chats, 1)
	mu.Unlock()

	// Command cooldown programmatic controls
	fixedNow := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	eng.nowFunc = func() time.Time { return fixedNow }

	// Add user cooldown for alice -> blocked on OnEvent until reset
	require.True(t, eng.AddCommandUserCooldown("cmd-cd", "twitch", "u1", 120))
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "alice", Text: "!cd blocked"})
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	require.Len(t, chats, 1)
	mu.Unlock()

	require.True(t, eng.ResetCommandUserCooldown("cmd-cd", "twitch", "u1"))
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "alice", Text: "!cd ok1"})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 2
	}, 2*time.Second, 15*time.Millisecond)
	require.Equal(t, "ran:ok1", chats[1])

	// Global cooldown blocks bob until ResetCommandGlobalCooldown, then alice still blocked until ResetCommandAllUserCooldowns
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u2", UserName: "bob", Text: "!cd blocked2"})
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	require.Len(t, chats, 2)
	mu.Unlock()

	require.True(t, eng.ResetCommandGlobalCooldown("cmd-cd"))
	require.True(t, eng.AddCommandGlobalCooldown("cmd-cd", 0))
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u2", UserName: "bob", Text: "!cd bobok"})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 3
	}, 2*time.Second, 15*time.Millisecond)
	require.Equal(t, "ran:bobok", chats[2])

	require.True(t, eng.ResetCommandGlobalCooldown("cmd-cd"))
	require.True(t, eng.ResetCommandAllUserCooldowns("cmd-cd"))
	eng.OnEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserID: "u1", UserName: "alice", Text: "!cd aliceok"})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(chats) == 4
	}, 2*time.Second, 15*time.Millisecond)
	require.Equal(t, "ran:aliceok", chats[3])
}

func TestBotAudioOutputRoutingForPlaySoundAndSpeakTTS(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var soundCalls []string
	var soundVol float32
	var ttsOutputID string
	var ttsText string

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-audio-route",
			Name:    "Mic Muted Beep + Private Cue",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:            "s1",
					Kind:          "play_sound",
					Enabled:       true,
					SoundPreset:   "double_beep",
					SoundVolume:   0.65,
					AudioOutputID: "hp",
				},
				{
					ID:            "s2",
					Kind:          "speak_tts",
					Enabled:       true,
					Text:          "Mic is still muted",
					AudioOutputID: "hp",
				},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		PlaySoundWithOptions: func(_ context.Context, outputID, presetID, path string, volume float32) error {
			mu.Lock()
			soundCalls = append(soundCalls, outputID+":"+presetID+":"+path)
			soundVol = volume
			mu.Unlock()
			return nil
		},
		SpeakTTSOnOutput: func(text, _ string, _ float32, _ int, _ string, outputID string) error {
			mu.Lock()
			ttsText = text
			ttsOutputID = outputID
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	res, runErr := eng.TestActionByID(context.Background(), "act-audio-route", nil)
	require.NoError(t, runErr)
	require.NotNil(t, res)
	require.Len(t, res.Steps, 2)
	require.Equal(t, StepStatusOK, res.Steps[0].Status)
	require.Equal(t, StepStatusOK, res.Steps[1].Status)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"hp:double_beep:"}, soundCalls)
	require.InDelta(t, 0.65, float64(soundVol), 0.001)
	require.Equal(t, "Mic is still muted", ttsText)
	require.Equal(t, "hp", ttsOutputID)
}

func TestBotRepeatSubAction(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.SetGlobalVar("dyn_count", "int", "2", false))

	var mu sync.Mutex
	var chats []string
	var logs []string

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-step",
			Name:    "Beep Step",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "step idx=%loopIndex% iter=%loopIteration% count=%loopCount%"},
				{
					ID: "s2", Kind: "if_else", Enabled: true,
					LHS: "%breakOnSecond%", Operator: "eq", RHS: "true",
					ThenSubActions: []config.BotSubActionDef{
						{
							ID: "s2b", Kind: "if_else", Enabled: true,
							LHS: "%loopIteration%", Operator: "eq", RHS: "2",
							ThenSubActions: []config.BotSubActionDef{{ID: "sb", Kind: "break", Enabled: true}},
						},
					},
				},
			},
		},
		{
			ID:      "act-disabled",
			Name:    "Disabled Action",
			Enabled: false,
			SubActions: []config.BotSubActionDef{
				{ID: "sd1", Kind: "send_chat", Enabled: true, Text: "should not run"},
			},
		},
		{
			ID:      "act-count-hit",
			Name:    "Cap Hit",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "ch1", Kind: "inc_var", Enabled: true, Scope: "session", Key: "cap_hits", Delta: 1},
			},
		},
		{
			ID:      "act-lit",
			Name:    "Literal Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "r1", Kind: "repeat", Enabled: true, RepeatCount: "3", TargetActionID: "act-step"},
				{ID: "r2", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "after-repeat"},
			},
		},
		{
			ID:      "act-var",
			Name:    "Variable Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "rv1", Kind: "repeat", Enabled: true, RepeatCount: "%global.dyn_count%", TargetActionID: "Beep Step"},
			},
		},
		{
			ID:      "act-stop-break",
			Name:    "Stop On Break Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "rsb1", Kind: "repeat", Enabled: true, RepeatCount: "4", TargetActionID: "act-step", StopOnBreak: true},
				{ID: "rsb2", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "still-runs-parent"},
			},
		},
		{
			ID:      "act-ignore-break",
			Name:    "Continue On Child Break Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "rib1", Kind: "repeat", Enabled: true, RepeatCount: "3", TargetActionID: "act-step", StopOnBreak: false},
			},
		},
		{
			ID:      "act-zero-invalid",
			Name:    "Zero and Invalid Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "rz1", Kind: "repeat", Enabled: true, RepeatCount: "0", TargetActionID: "act-step"},
				{ID: "rz2", Kind: "repeat", Enabled: true, RepeatCount: "-5", TargetActionID: "act-step"},
				{ID: "rz3", Kind: "repeat", Enabled: true, RepeatCount: "not-a-number", TargetActionID: "act-step"},
				{ID: "rz4", Kind: "repeat", Enabled: true, RepeatCount: "2", TargetActionID: "act-disabled"},
			},
		},
		{
			ID:      "act-cap",
			Name:    "Capped Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "rc1", Kind: "repeat", Enabled: true, RepeatCount: "400", TargetActionID: "act-count-hit"},
			},
		},
		{
			ID:      "act-self-repeat",
			Name:    "Self Recursion Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "rself", Kind: "repeat", Enabled: true, RepeatCount: "1", TargetActionID: "act-self-repeat"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(ctx context.Context, platform, channel, text, replyToMsgID string, asAnnouncement bool, sendAs string) error {
			mu.Lock()
			chats = append(chats, text)
			mu.Unlock()
			return nil
		},
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. Literal count = 3 with loop tokens + following step.
	require.NoError(t, eng.RunActionByID("act-lit", nil, true))
	mu.Lock()
	require.Equal(t, []string{
		"step idx=0 iter=1 count=3",
		"step idx=1 iter=2 count=3",
		"step idx=2 iter=3 count=3",
		"after-repeat",
	}, chats)
	chats = nil
	mu.Unlock()

	// 2. Interpolated %global.dyn_count% (= 2) and target by Name.
	require.NoError(t, eng.RunActionByID("act-var", nil, true))
	mu.Lock()
	require.Equal(t, []string{
		"step idx=0 iter=1 count=2",
		"step idx=1 iter=2 count=2",
	}, chats)
	chats = nil
	mu.Unlock()

	// 3. StopOnBreak stops remaining iterations once child hits break, while parent continues.
	require.NoError(t, eng.RunActionByID("act-stop-break", map[string]string{"breakOnSecond": "true"}, true))
	mu.Lock()
	require.Equal(t, []string{
		"step idx=0 iter=1 count=4",
		"step idx=1 iter=2 count=4",
		"still-runs-parent",
	}, chats)
	chats = nil
	mu.Unlock()

	// 4. StopOnBreak=false breaks only the broken child iteration and keeps running remaining iterations.
	require.NoError(t, eng.RunActionByID("act-ignore-break", map[string]string{"breakOnSecond": "true"}, true))
	mu.Lock()
	require.Equal(t, []string{
		"step idx=0 iter=1 count=3",
		"step idx=1 iter=2 count=3",
		"step idx=2 iter=3 count=3",
	}, chats)
	chats = nil
	mu.Unlock()

	// 5. 0, negative, invalid string, and disabled target skip safely and record trace warnings/OK as expected.
	resZero, runErr := eng.TestActionByID(context.Background(), "act-zero-invalid", nil)
	require.NoError(t, runErr)
	require.Len(t, resZero.Steps, 4)
	require.Equal(t, StepStatusOK, resZero.Steps[0].Status)
	require.Equal(t, StepStatusOK, resZero.Steps[1].Status)
	require.Equal(t, StepStatusWarning, resZero.Steps[2].Status)
	require.Equal(t, StepStatusWarning, resZero.Steps[3].Status)
	mu.Lock()
	require.Empty(t, chats)
	mu.Unlock()

	// 6. DelayMs respects context cancellation promptly.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	eng.executeAction(ctx, cfg.Bot, config.BotActionDef{
		ID:      "act-delay-repeat",
		Enabled: true,
		SubActions: []config.BotSubActionDef{
			{
				ID:             "rep-delay",
				Kind:           "repeat",
				Enabled:        true,
				RepeatCount:    "3",
				TargetActionID: "act-step",
				DelayMs:        250,
			},
		},
	}, &execState{})
	require.Less(t, time.Since(start), 200*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"step idx=0 iter=1 count=3"}, chats)
	chats = nil
	mu.Unlock()

	// 7. Cap at maxRepeatIterations (250) and log cap warning.
	require.NoError(t, eng.RunActionByID("act-cap", nil, true))
	capVar, ok := st.GetGlobalVar("cap_hits", true)
	require.True(t, ok)
	require.Equal(t, strconv.Itoa(maxRepeatIterations), capVar.Value)
	mu.Lock()
	require.Contains(t, logs, fmt.Sprintf("Repeat capped at %d runs (requested 400)", maxRepeatIterations))
	mu.Unlock()

	// 8. Self-recursion terminates safely at maxActionDepth.
	require.NoError(t, eng.RunActionByID("act-self-repeat", nil, true))
}

func TestEngineSessionVarLifecycleAndReconciliation(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
		{Name: "lifetime", Scope: "global", Kind: "int", DefaultValue: "100"},
	}

	now := time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)
	startedA := now.Add(-15 * time.Minute)
	startedB := now.Add(-5 * time.Minute)
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
	})
	eng.nowFunc = func() time.Time { return now }
	defer func() { _ = eng.Close() }()

	eng.SyncConfig()

	// 1. OnStreamSessionStarted binds sessionID + startedAt + streamIdentity and resets session vars while leaving global vars untouched.
	require.NoError(t, st.SetGlobalVar("lifetime", "int", "105", false))
	require.NoError(t, st.SetGlobalVar("deaths", "int", "7", true))
	require.NoError(t, eng.OnStreamSessionStarted(10, startedA, "twitch:alice"))
	require.Equal(t, int64(10), st.SessionID())
	require.Equal(t, startedA, st.SessionStartedAt())
	require.Equal(t, now, st.StreamLastLive())
	require.True(t, st.SessionLastActive().IsZero())
	require.True(t, StreamIdentityMatches(st.StreamIdentity(), "twitch", "alice"))
	sv, ok := st.GetGlobalVar("deaths", true)
	require.True(t, ok)
	require.Equal(t, "0", sv.Value)
	gv, ok := st.GetGlobalVar("lifetime", false)
	require.True(t, ok)
	require.Equal(t, "105", gv.Value)

	// 2. OnStreamSessionResumed preserves vars when sessionID + startedAt match and resets on ID or startedAt mismatch.
	require.NoError(t, st.SetGlobalVar("deaths", "int", "4", true))
	require.NoError(t, st.SetGlobalVar("runtime_note", "string", "boss", true))
	now = now.Add(10 * time.Minute)
	require.NoError(t, eng.OnStreamSessionResumed(10, startedA, "twitch:alice"))
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "4", sv.Value)
	rn, ok := st.GetGlobalVar("runtime_note", true)
	require.True(t, ok)
	require.Equal(t, "boss", rn.Value)

	// Same numeric ID (10) from a different event-log DB (different startedAt) must reset.
	require.NoError(t, eng.OnStreamSessionResumed(10, startedB, "twitch:alice"))
	require.Equal(t, int64(10), st.SessionID())
	require.Equal(t, startedB, st.SessionStartedAt())
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)
	_, ok = st.GetGlobalVar("runtime_note", true)
	require.False(t, ok)

	require.NoError(t, st.SetGlobalVar("deaths", "int", "8", true))
	require.NoError(t, eng.OnStreamSessionResumed(11, startedB, "twitch:alice"))
	require.Equal(t, int64(11), st.SessionID())
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)

	// 3. ReconcileSessionVars with eventlog: within window preserves; mismatched ID/startedAt resets; outside window resets.
	require.NoError(t, st.SetGlobalVar("deaths", "int", "9", true))
	require.NoError(t, st.SetGlobalVar("runtime_note", "string", "kept", true))
	eng.ReconcileSessionVars(true, 11, startedB, now.Add(-5*time.Minute), 60*time.Minute)
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "9", sv.Value)
	_, ok = st.GetGlobalVar("runtime_note", true)
	require.True(t, ok)

	// Quiet stream with matching binding & recent StreamLastLive heartbeat preserves even when latestLastActive is >60m ago.
	require.NoError(t, st.SetStreamLastLive(now.Add(-2*time.Minute)))
	eng.ReconcileSessionVars(true, 11, startedB, now.Add(-75*time.Minute), 60*time.Minute)
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "9", sv.Value)

	// Same session ID 11 but different startedAt resets (unrelated heartbeat cannot keep it alive).
	eng.ReconcileSessionVars(true, 11, startedA, now.Add(-5*time.Minute), 60*time.Minute)
	require.Equal(t, startedA, st.SessionStartedAt())
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)
	_, ok = st.GetGlobalVar("runtime_note", true)
	require.False(t, ok)

	require.NoError(t, st.SetGlobalVar("deaths", "int", "6", true))
	require.NoError(t, st.SetGlobalVar("runtime_note", "string", "stale", true))
	// Clear StreamLastLive so the matching heartbeat doesn't keep session 11 alive across the 90m gap.
	require.NoError(t, st.SetStreamLastLive(now.Add(-90*time.Minute)))
	eng.ReconcileSessionVars(true, 11, startedA, now.Add(-90*time.Minute), 60*time.Minute)
	require.Equal(t, int64(0), st.SessionID())
	require.True(t, st.SessionStartedAt().IsZero())
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)
	_, ok = st.GetGlobalVar("runtime_note", true)
	require.False(t, ok)

	// Unbound state from a logging-disabled run must not be adopted by an existing event-log session.
	require.NoError(t, st.SetGlobalVar("deaths", "int", "12", true))
	require.NoError(t, st.SetStreamLastLive(now.Add(-3*time.Minute)))
	eng.ReconcileSessionVars(true, 15, startedB, now.Add(-5*time.Minute), 60*time.Minute)
	require.Equal(t, int64(15), st.SessionID())
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)

	// 4. ReconcileSessionVars without eventlog: preserves within window, resets after expiry.
	require.NoError(t, st.SetGlobalVar("deaths", "int", "3", true))
	require.NoError(t, st.SetStreamLastLive(now.Add(-20*time.Minute)))
	eng.ReconcileSessionVars(false, 0, time.Time{}, time.Time{}, 60*time.Minute)
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "3", sv.Value)

	// No-logger resume with mismatched stream identity resets.
	require.NoError(t, st.SetStreamIdentity("twitch:alice"))
	require.NoError(t, eng.OnStreamSessionResumed(0, time.Time{}, "twitch:bob"))
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)

	// BindStreamSession preserves modified vars when attaching logger to an already-live run.
	require.NoError(t, st.SetSessionID(0))
	require.NoError(t, st.SetGlobalVar("deaths", "int", "5", true))
	require.NoError(t, eng.BindStreamSession(22, startedB, "twitch:bob"))
	require.Equal(t, int64(22), st.SessionID())
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "5", sv.Value)

	require.NoError(t, st.SetStreamLastLive(now.Add(-90*time.Minute)))
	require.NoError(t, st.SetSessionLastActive(now.Add(-90*time.Minute)))
	eng.ReconcileSessionVars(false, 0, time.Time{}, time.Time{}, 60*time.Minute)
	sv, _ = st.GetGlobalVar("deaths", true)
	require.Equal(t, "0", sv.Value)
	require.True(t, st.StreamLastLive().IsZero())
	require.True(t, st.SessionLastActive().IsZero())

	// 5. ResetSessionVarsWithError and TouchStreamActivity report underlying store errors.
	require.NoError(t, st.Close())
	require.Error(t, eng.ResetSessionVarsWithError())
	require.Error(t, eng.TouchStreamActivity(now))
}

func TestOnPluginTriggerCooldownsReplyIDAndTestSamples(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-song",
			Name:    "Announce Song",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{
					ID:               "sa-chat",
					Kind:             "send_chat",
					Enabled:          true,
					Text:             "@%displayName% added %songTitle% by %songArtist% (#%queuePosition%)",
					ReplyToMessageID: "%msgId%",
				},
			},
		},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{
			ID:              "trig-song",
			Name:            "CrowdDJ Song Added",
			Enabled:         true,
			Source:          "plugin_trigger",
			EventKind:       "crowddj.song_requested",
			UserCooldownSec: 60,
			ActionID:        "act-song",
		},
	}

	type sentMsg struct {
		platform string
		channel  string
		text     string
		replyTo  string
	}
	var mu sync.Mutex
	var sent []sentMsg
	sentCh := make(chan sentMsg, 8)

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SendChat: func(_ context.Context, platform, channel, text, replyToMsgID string, _ bool, _ string) error {
			msg := sentMsg{platform: platform, channel: channel, text: text, replyTo: replyToMsgID}
			mu.Lock()
			sent = append(sent, msg)
			mu.Unlock()
			sentCh <- msg
			return nil
		},
		LookupPluginTriggerSamples: func(triggerID string) map[string]string {
			if triggerID != "crowddj.song_requested" {
				return nil
			}
			return map[string]string{
				"platform":      "twitch",
				"channel":       "sample_channel",
				"messageId":     "sample-msg-99",
				"msgId":         "sample-msg-99",
				"songTitle":     "Sample Synthwave",
				"songArtist":    "Sample Artist",
				"queuePosition": "2",
			}
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. OnPluginTrigger forwards replyID, auto-routes platform/channel, and enforces per-user cooldowns.
	eng.OnPluginTrigger("crowddj.song_requested", map[string]string{
		"platform":      "twitch",
		"channel":       "mrpoundsign",
		"user":          "alice",
		"displayName":   "Alice",
		"userId":        "u-alice",
		"messageId":     "msg-alice-1",
		"msgId":         "msg-alice-1",
		"songTitle":     "Resonance",
		"songArtist":    "HOME",
		"queuePosition": "1",
	})
	select {
	case m := <-sentCh:
		require.Equal(t, "twitch", m.platform)
		require.Equal(t, "mrpoundsign", m.channel)
		require.Equal(t, "msg-alice-1", m.replyTo)
		require.Equal(t, "@Alice added Resonance by HOME (#1)", m.text)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first OnPluginTrigger send_chat")
	}

	// Same user within UserCooldownSec is blocked.
	eng.OnPluginTrigger("crowddj.song_requested", map[string]string{
		"platform":      "twitch",
		"channel":       "mrpoundsign",
		"user":          "alice",
		"displayName":   "Alice",
		"userId":        "u-alice",
		"messageId":     "msg-alice-2",
		"msgId":         "msg-alice-2",
		"songTitle":     "Blocked Song",
		"songArtist":    "Blocked",
		"queuePosition": "2",
	})

	// Different user is allowed immediately.
	eng.OnPluginTrigger("crowddj.song_requested", map[string]string{
		"platform":      "youtube",
		"channel":       "yt-chan",
		"user":          "bob",
		"displayName":   "Bob",
		"userId":        "u-bob",
		"msgId":         "msg-bob-1",
		"songTitle":     "Nightcall",
		"songArtist":    "Kavinsky",
		"queuePosition": "2",
	})
	select {
	case m := <-sentCh:
		require.Equal(t, "youtube", m.platform)
		require.Equal(t, "yt-chan", m.channel)
		require.Equal(t, "msg-bob-1", m.replyTo)
		require.Equal(t, "@Bob added Nightcall by Kavinsky (#2)", m.text)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second user OnPluginTrigger send_chat")
	}

	// 2. TestTrigger overlays LookupPluginTriggerSamples onto baseline test args.
	require.NoError(t, eng.TestTrigger(cfg.Bot.Triggers[0]))
	select {
	case m := <-sentCh:
		require.Equal(t, "twitch", m.platform)
		require.Equal(t, "sample_channel", m.channel)
		require.Equal(t, "sample-msg-99", m.replyTo)
		require.Equal(t, "@Tester added Sample Synthwave by Sample Artist (#2)", m.text)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TestTrigger send_chat")
	}

	mu.Lock()
	require.Len(t, sent, 3)
	mu.Unlock()
}
