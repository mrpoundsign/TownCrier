package streamerbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

type mockWSBackend struct {
	mu           sync.Mutex
	actions      []WSActionInfo
	calledID     string
	calledNm     string
	args         map[string]string
	globals      map[string]WSGlobalVar
	tempGlobals  map[string]WSGlobalVar
	userGlobals  []WSUserGlobalVar
	broadcaster  WSBroadcasterInfo
	commands     []WSCommandInfo
	codeTriggers []WSCodeTriggerInfo
	firedTrig    string
	firedTrigArg map[string]string
}

func (m *mockWSBackend) AppVersion() string { return "0.4.3-test" }
func (m *mockWSBackend) InstanceID() string { return "tc-test-instance" }

func (m *mockWSBackend) ListActions() []WSActionInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WSActionInfo, len(m.actions))
	copy(out, m.actions)
	return out
}

func (m *mockWSBackend) DoAction(actionID, actionName string, args map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calledID = actionID
	m.calledNm = actionName
	m.args = args
	return nil
}

func (m *mockWSBackend) ListGlobals(persisted bool) []WSGlobalVar {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.globals
	if !persisted {
		src = m.tempGlobals
	}
	out := make([]WSGlobalVar, 0, len(src))
	for _, v := range src {
		out = append(out, v)
	}
	return out
}

func (m *mockWSBackend) GetGlobal(name string, persisted bool) (WSGlobalVar, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.globals
	if !persisted {
		src = m.tempGlobals
	}
	v, ok := src[name]
	return v, ok
}

func (m *mockWSBackend) ListUserGlobals(platform, variable string) []WSUserGlobalVar {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []WSUserGlobalVar
	for _, u := range m.userGlobals {
		if platform != "" && !strings.EqualFold(u.Platform, platform) {
			continue
		}
		if variable != "" && u.Name != variable {
			continue
		}
		out = append(out, u)
	}
	return out
}

func (m *mockWSBackend) GetBroadcaster() WSBroadcasterInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.broadcaster
}

func (m *mockWSBackend) ListCommands() []WSCommandInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WSCommandInfo, len(m.commands))
	copy(out, m.commands)
	return out
}

func (m *mockWSBackend) ListCodeTriggers() []WSCodeTriggerInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WSCodeTriggerInfo, len(m.codeTriggers))
	copy(out, m.codeTriggers)
	return out
}

func (m *mockWSBackend) ExecuteCodeTrigger(triggerName string, args map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.firedTrig = triggerName
	m.firedTrigArg = args
	return nil
}

func dialTestWS(t *testing.T, wsURL string) *websocket.Conn {
	t.Helper()
	conn, err := websocket.Dial(wsURL, "", "http://127.0.0.1")
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func recvJSONMap(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var raw string
	require.NoError(t, websocket.Message.Receive(conn, &raw))
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &m))
	return m
}

func sendJSONMap(t *testing.T, conn *websocket.Conn, payload map[string]any) {
	t.Helper()
	b, err := json.Marshal(payload)
	require.NoError(t, err)
	require.NoError(t, websocket.Message.Send(conn, string(b)))
}

func TestWSServerProtocolAndSubscriptions(t *testing.T) {
	backend := &mockWSBackend{
		actions: []WSActionInfo{
			{ID: "act-1", Name: "Greet Chatter", Enabled: true, Group: "Chat", SubActionCount: 2, TriggerCount: 1},
		},
	}
	srv := NewWSServer(backend)
	srv.SetEnabled(true)
	defer func() { _ = srv.Close() }()

	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/"

	conn := dialTestWS(t, wsURL)
	hello := recvJSONMap(t, conn)
	require.Equal(t, "Hello", hello["request"])
	info, _ := hello["info"].(map[string]any)
	require.Equal(t, "TownCrier", info["name"])
	require.Equal(t, "0.4.3-test", info["version"])

	// GetEvents
	sendJSONMap(t, conn, map[string]any{"request": "GetEvents", "id": "e1"})
	evResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", evResp["status"])
	require.NotNil(t, evResp["events"])

	// GetActions
	sendJSONMap(t, conn, map[string]any{"request": "GetActions", "id": "a1"})
	actResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", actResp["status"])
	require.Equal(t, float64(1), actResp["count"])

	// DoAction by name + args
	sendJSONMap(t, conn, map[string]any{
		"request": "DoAction",
		"id":      "d1",
		"action":  map[string]any{"name": "Greet Chatter"},
		"args":    map[string]any{"user": "alice", "amount": 50},
	})
	doResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", doResp["status"])
	backend.mu.Lock()
	require.Equal(t, "Greet Chatter", backend.calledNm)
	require.Equal(t, "alice", backend.args["user"])
	require.Equal(t, "50", backend.args["amount"])
	backend.mu.Unlock()

	// Subscribe to Twitch.ChatMessage and General.Custom
	sendJSONMap(t, conn, map[string]any{
		"request": "Subscribe",
		"id":      "s1",
		"events":  map[string]any{"Twitch": []string{"ChatMessage"}, "General": []string{"Custom"}},
	})
	subResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", subResp["status"])

	// Follow event should NOT be delivered (not subscribed); ChatMessage SHOULD be delivered.
	srv.BroadcastChatEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindFollow, UserName: "bob", DisplayName: "Bob"})
	srv.BroadcastChatEvent(&chat.Event{
		ID:          "m1",
		Platform:    "twitch",
		Channel:     "mrpoundsign",
		Kind:        chat.EventKindMessage,
		UserID:      "u-42",
		UserName:    "alice",
		DisplayName: "Alice",
		Roles:       []string{"subscriber"},
		Text:        "hello chat",
	})
	chatPush := recvJSONMap(t, conn)
	evMeta, _ := chatPush["event"].(map[string]any)
	require.Equal(t, "Twitch", evMeta["source"])
	require.Equal(t, "ChatMessage", evMeta["type"])
	data, _ := chatPush["data"].(map[string]any)
	msgObj, _ := data["message"].(map[string]any)
	require.Equal(t, "hello chat", msgObj["message"])

	// BroadcastCustomEvent -> General.Custom
	srv.BroadcastCustomEvent("shoutout_banner", `{"target":"bob"}`)
	custPush := recvJSONMap(t, conn)
	evMeta, _ = custPush["event"].(map[string]any)
	require.Equal(t, "General", evMeta["source"])
	require.Equal(t, "Custom", evMeta["type"])
	custData, _ := custPush["data"].(map[string]any)
	require.Equal(t, "shoutout_banner", custData["eventName"])
	require.Equal(t, "bob", custData["target"])

	// UnSubscribe from General.Custom
	sendJSONMap(t, conn, map[string]any{
		"request": "UnSubscribe",
		"id":      "u1",
		"events":  map[string]any{"General": []string{"Custom"}},
	})
	unsubResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", unsubResp["status"])

	// Disabled server returns 403
	srv.SetEnabled(false)
	resp, err := http.Get(ts.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestWSServerAuthenticationAndDedicatedListener(t *testing.T) {
	backend := &mockWSBackend{
		actions: []WSActionInfo{
			{ID: "act-99", Name: "Secret Action", Enabled: true, Group: "Core"},
		},
	}
	srv := NewWSServer(backend)
	srv.SetEnabled(true)
	srv.SetPassword("super-secret-pw")
	require.NoError(t, srv.StartDedicated("127.0.0.1", 0))
	defer func() { _ = srv.Close() }()

	require.True(t, srv.IsDedicatedRunning())
	addr := srv.DedicatedAddr()
	require.True(t, strings.HasPrefix(addr, "ws://127.0.0.1:"))

	// 1. Unauthenticated request must fail, bad password must fail and close.
	badConn := dialTestWS(t, addr)
	hello := recvJSONMap(t, badConn)
	require.Equal(t, "Hello", hello["request"])
	authObj, ok := hello["authentication"].(map[string]any)
	require.True(t, ok)
	require.NotEmpty(t, authObj["salt"])
	require.NotEmpty(t, authObj["challenge"])

	sendJSONMap(t, badConn, map[string]any{"request": "GetActions", "id": "x1"})
	unauthResp := recvJSONMap(t, badConn)
	require.Equal(t, "error", unauthResp["status"])

	sendJSONMap(t, badConn, map[string]any{
		"request":        "Authenticate",
		"id":             "auth-bad",
		"authentication": "wrong-hash",
	})
	badAuthResp := recvJSONMap(t, badAuthConn(badConn))
	require.Equal(t, "error", badAuthResp["status"])

	// 2. Connect WSBridge with valid password and test DoAction + event forwarding.
	eventCh := make(chan BridgeEvent, 4)
	bridge := NewWSBridge(func(ev BridgeEvent) {
		eventCh <- ev
	}, nil)
	defer func() { _ = bridge.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, bridge.Connect(ctx, "127.0.0.1", srv.DedicatedPort(), "/", "super-secret-pw", false, true))
	require.True(t, bridge.IsConnected())

	cached := bridge.CachedActions()
	require.Len(t, cached, 1)
	require.Equal(t, "act-99", cached[0].ID)

	require.NoError(t, bridge.DoAction(ctx, "Secret Action", map[string]string{"foo": "bar"}))
	backend.mu.Lock()
	require.Equal(t, "act-99", backend.calledID)
	require.Equal(t, "bar", backend.args["foo"])
	backend.mu.Unlock()

	srv.BroadcastCustomEvent("bridge_ping", `{"ok":true}`)
	select {
	case gotEv := <-eventCh:
		require.Equal(t, "General", gotEv.Source)
		require.Equal(t, "Custom", gotEv.Type)
		require.Equal(t, "bridge_ping", gotEv.Data["eventName"])
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for forwarded bridge event")
	}
}

func badAuthConn(c *websocket.Conn) *websocket.Conn {
	return c
}

func TestWSServerDedicatedOnlyMode(t *testing.T) {
	backend := &mockWSBackend{
		actions: []WSActionInfo{
			{ID: "act-ded", Name: "Dedicated Only Action", Enabled: true, Group: "Core"},
		},
	}
	srv := NewWSServer(backend)
	srv.SetSharedEnabled(false)
	require.NoError(t, srv.StartDedicated("127.0.0.1", 0))
	defer func() { _ = srv.Close() }()

	require.False(t, srv.IsSharedEnabled())
	require.True(t, srv.IsDedicatedRunning())
	require.True(t, srv.IsActive())

	// Shared /sb-ws handler must return 403 while dedicated listener works independently.
	sharedTS := httptest.NewServer(srv.HTTPHandler())
	defer sharedTS.Close()
	resp, err := http.Get(sharedTS.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	conn := dialTestWS(t, srv.DedicatedAddr())
	hello := recvJSONMap(t, conn)
	require.Equal(t, "Hello", hello["request"])

	sendJSONMap(t, conn, map[string]any{
		"request": "Subscribe",
		"id":      "sub-ded",
		"events":  map[string]any{"Twitch": []string{"ChatMessage"}, "General": []string{"Custom"}},
	})
	subResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", subResp["status"])

	srv.BroadcastChatEvent(&chat.Event{
		ID:          "m-ded",
		Platform:    "twitch",
		Channel:     "mrpoundsign",
		Kind:        chat.EventKindMessage,
		UserID:      "u-1",
		UserName:    "bob",
		DisplayName: "Bob",
		Text:        "dedicated only!",
	})
	push := recvJSONMap(t, conn)
	evMeta, _ := push["event"].(map[string]any)
	require.Equal(t, "Twitch", evMeta["source"])
	require.Equal(t, "ChatMessage", evMeta["type"])

	srv.BroadcastCustomEvent("ded_custom", `{"ok":true}`)
	cPush := recvJSONMap(t, conn)
	evMeta, _ = cPush["event"].(map[string]any)
	require.Equal(t, "General", evMeta["source"])
	require.Equal(t, "Custom", evMeta["type"])
}

func TestWSServerPhase3RequestsAndRichEvents(t *testing.T) {
	now := time.Now().UTC()
	backend := &mockWSBackend{
		actions: []WSActionInfo{
			{ID: "act-1", Name: "Phase3 Action", Enabled: true, Group: "Core"},
		},
		globals: map[string]WSGlobalVar{
			"counter": {Name: "counter", Value: int64(7), LastWrite: now},
		},
		tempGlobals: map[string]WSGlobalVar{
			"tempKey": {Name: "tempKey", Value: "abc", LastWrite: now},
		},
		userGlobals: []WSUserGlobalVar{
			{Platform: "twitch", UserID: "u1", UserLogin: "alice", UserName: "Alice", Name: "pts", Value: int64(50), LastWrite: now},
			{Platform: "youtube", UserID: "y1", UserLogin: "bob", UserName: "Bob", Name: "pts", Value: int64(12), LastWrite: now},
		},
		broadcaster: WSBroadcasterInfo{
			Platforms: map[string]WSBroadcasterPlatform{
				"twitch": {
					UserID:       "100",
					UserLogin:    "hostlogin",
					UserName:     "HostDisplay",
					BotUserID:    "101",
					BotUserLogin: "botlogin",
					BotUserName:  "BotDisplay",
					Connected:    true,
				},
			},
			Connected:    []string{"twitch"},
			Disconnected: []string{"youtube", "kick"},
		},
		commands: []WSCommandInfo{
			{ID: "cmd-1", Name: "Ping", Enabled: true, Commands: []string{"!ping"}, Sources: 1},
		},
		codeTriggers: []WSCodeTriggerInfo{
			{Name: "Boss Spawn", EventName: "boss_spawn", Category: "Game"},
		},
	}

	srv := NewWSServer(backend)
	srv.SetSharedEnabled(true)
	defer func() { _ = srv.Close() }()

	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/"

	conn := dialTestWS(t, wsURL)
	hello := recvJSONMap(t, conn)
	info, _ := hello["info"].(map[string]any)
	require.Equal(t, "normal", info["mode"])

	// GetGlobals & GetGlobal
	sendJSONMap(t, conn, map[string]any{"request": "GetGlobals", "id": "g1", "persisted": true})
	gResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", gResp["status"])
	gVars, _ := gResp["variables"].(map[string]any)
	counterObj, _ := gVars["counter"].(map[string]any)
	require.Equal(t, float64(7), counterObj["value"])

	sendJSONMap(t, conn, map[string]any{"request": "GetGlobal", "id": "g2", "variable": "tempKey", "persisted": false})
	oneResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", oneResp["status"])
	require.Equal(t, "abc", oneResp["value"])

	sendJSONMap(t, conn, map[string]any{"request": "GetGlobal", "id": "g3", "variable": "missing"})
	missResp := recvJSONMap(t, conn)
	require.Equal(t, "error", missResp["status"])

	// TwitchGetUserGlobals
	sendJSONMap(t, conn, map[string]any{"request": "TwitchGetUserGlobals", "id": "ug1", "variable": "pts"})
	ugResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", ugResp["status"])
	require.Equal(t, float64(1), ugResp["count"])

	// GetBroadcaster
	sendJSONMap(t, conn, map[string]any{"request": "GetBroadcaster", "id": "b1"})
	bResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", bResp["status"])
	plats, _ := bResp["platforms"].(map[string]any)
	tw, _ := plats["twitch"].(map[string]any)
	require.Equal(t, "HostDisplay", tw["broadcastUser"])
	require.Equal(t, "botlogin", tw["botUserName"])

	// GetCommands, GetCodeTriggers, ExecuteCodeTrigger
	sendJSONMap(t, conn, map[string]any{"request": "GetCommands", "id": "c1"})
	cResp := recvJSONMap(t, conn)
	require.Equal(t, float64(1), cResp["count"])

	sendJSONMap(t, conn, map[string]any{"request": "GetCodeTriggers", "id": "t1"})
	tResp := recvJSONMap(t, conn)
	require.Equal(t, float64(1), tResp["count"])

	sendJSONMap(t, conn, map[string]any{
		"request":     "ExecuteCodeTrigger",
		"id":          "et1",
		"triggerName": "boss_spawn",
		"args":        map[string]any{"boss": "Dragon"},
	})
	etResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", etResp["status"])
	backend.mu.Lock()
	require.Equal(t, "boss_spawn", backend.firedTrig)
	require.Equal(t, "Dragon", backend.firedTrigArg["boss"])
	backend.mu.Unlock()

	// Subscribe wildcard for all new events & verify payloads + GetActiveViewers
	sendJSONMap(t, conn, map[string]any{
		"request": "Subscribe",
		"id":      "sub-all",
		"events": map[string]any{
			"Twitch":  []string{"*"},
			"Command": []string{"Triggered"},
			"Misc":    []string{"GlobalVariableUpdated"},
			"Obs":     []string{"*"},
			"Raw":     []string{"*"},
		},
	})
	_ = recvJSONMap(t, conn)

	srv.BroadcastChatEvent(&chat.Event{
		ID:          "m-rich",
		Platform:    "twitch",
		Channel:     "hostlogin",
		Kind:        chat.EventKindMessage,
		UserID:      "u1",
		UserName:    "alice",
		DisplayName: "Alice",
		Roles:       []string{"moderator", "subscriber"},
		IsReply:     true,
		ReplyToUser: "bob",
		Text:        "/me waves!",
		EmoteSpans:  []chat.EmoteSpan{{ID: "e1", Name: "Wave", Start: 4, End: 8}},
	})
	msgEv := recvJSONMap(t, conn)
	evData, _ := msgEv["data"].(map[string]any)
	msgMap, _ := evData["message"].(map[string]any)
	require.Equal(t, true, msgMap["isAction"])
	require.Equal(t, true, msgMap["isReply"])
	require.Equal(t, true, msgMap["isModerator"])
	require.Equal(t, "bob", msgMap["replyToUser"])

	// GetActiveViewers should now include alice
	sendJSONMap(t, conn, map[string]any{"request": "GetActiveViewers", "id": "av1"})
	avResp := recvJSONMap(t, conn)
	require.Equal(t, "ok", avResp["status"])
	require.Equal(t, float64(1), avResp["count"])

	// Announcement, Command.Triggered, GlobalVariableUpdated, Obs, Raw.Action, Moderation
	srv.BroadcastChatEvent(&chat.Event{Platform: "twitch", Kind: chat.EventKindAnnouncement, UserID: "u1", UserName: "alice", Text: "Big news!"})
	annEv := recvJSONMap(t, conn)
	require.Equal(t, "Announcement", annEv["event"].(map[string]any)["type"])

	srv.BroadcastCommandTriggered("cmd-1", "Ping", "!ping", "twitch", "u1", "alice", "Alice", "now")
	cmdEv := recvJSONMap(t, conn)
	require.Equal(t, "Command", cmdEv["event"].(map[string]any)["source"])
	require.Equal(t, "Triggered", cmdEv["event"].(map[string]any)["type"])

	srv.BroadcastGlobalVariableUpdated("counter", 7, 8, true)
	gvEv := recvJSONMap(t, conn)
	require.Equal(t, "Misc", gvEv["event"].(map[string]any)["source"])
	require.Equal(t, "GlobalVariableUpdated", gvEv["event"].(map[string]any)["type"])
	require.Equal(t, float64(8), gvEv["data"].(map[string]any)["newValue"])

	srv.BroadcastOBSEvent("CurrentProgramSceneChanged", map[string]any{"sceneName": "Gaming"})
	obsEv := recvJSONMap(t, conn)
	require.Equal(t, "Obs", obsEv["event"].(map[string]any)["source"])
	require.Equal(t, "SceneChanged", obsEv["event"].(map[string]any)["type"])
	require.Equal(t, "Gaming", obsEv["data"].(map[string]any)["scene"])

	srv.BroadcastOBSConnectionState(true, "127.0.0.1:4455")
	obsConnEv := recvJSONMap(t, conn)
	require.Equal(t, "Connected", obsConnEv["event"].(map[string]any)["type"])

	srv.BroadcastActionLifecycle("act-1", "Phase3 Action", false)
	actEv := recvJSONMap(t, conn)
	require.Equal(t, "Raw", actEv["event"].(map[string]any)["source"])
	require.Equal(t, "Action", actEv["event"].(map[string]any)["type"])

	srv.BroadcastModerationEvent(&chat.ModerationEvent{Platform: "twitch", Action: chat.ModActionDeleteMessage, TargetMessageID: "m-rich"})
	modEv := recvJSONMap(t, conn)
	require.Equal(t, "ChatMessageDeleted", modEv["event"].(map[string]any)["type"])
}

func TestWSBridgePhase3Helpers(t *testing.T) {
	backend := &mockWSBackend{
		actions: []WSActionInfo{{ID: "a1", Name: "Act", Enabled: true}},
		globals: map[string]WSGlobalVar{"wins": {Name: "wins", Value: int64(3)}},
		broadcaster: WSBroadcasterInfo{
			Platforms: map[string]WSBroadcasterPlatform{
				"twitch": {UserID: "1", UserLogin: "streamer", UserName: "Streamer", Connected: true},
			},
			Connected: []string{"twitch"},
		},
		commands: []WSCommandInfo{{ID: "c1", Name: "Hello", Enabled: true, Commands: []string{"!hi"}}},
	}
	srv := NewWSServer(backend)
	require.NoError(t, srv.StartDedicated("127.0.0.1", 0))
	defer func() { _ = srv.Close() }()

	bridge := NewWSBridge(nil, nil)
	defer func() { _ = bridge.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, bridge.Connect(ctx, "127.0.0.1", srv.DedicatedPort(), "/", "", false, false))

	globals, err := bridge.GetGlobals(ctx, true)
	require.NoError(t, err)
	require.Contains(t, globals, "wins")

	val, found, err := bridge.GetGlobal(ctx, "wins", true)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, float64(3), val)

	_, found, err = bridge.GetGlobal(ctx, "nope", true)
	require.NoError(t, err)
	require.False(t, found)

	plats, err := bridge.GetBroadcaster(ctx)
	require.NoError(t, err)
	require.Contains(t, plats, "twitch")

	cmds, err := bridge.GetCommands(ctx)
	require.NoError(t, err)
	require.Len(t, cmds, 1)

	require.NoError(t, bridge.ExecuteCodeTrigger(ctx, "remote_trig", map[string]string{"x": "1"}))
	backend.mu.Lock()
	require.Equal(t, "remote_trig", backend.firedTrig)
	require.Equal(t, "1", backend.firedTrigArg["x"])
	backend.mu.Unlock()
}

func TestWSServerChatRDPayloadsAndDebugToggle(t *testing.T) {
	srv := NewWSServer(&mockWSBackend{})
	require.False(t, srv.IsDebug())
	srv.SetDebug(true)
	require.True(t, srv.IsDebug())

	// 1. Twitch.ChatMessage
	src, evType, data, ok := mapChatEventToSB(&chat.Event{
		ID:          "tw-msg-1",
		Platform:    "twitch",
		Channel:     "mrpoundsign",
		Kind:        chat.EventKindMessage,
		UserID:      "100",
		UserName:    "octothorpebot",
		DisplayName: "OctothorpeBot",
		UserColor:   "#38BDF8",
		Roles:       []string{"moderator", "subscriber"},
		Text:        "hello Kappa world",
		EmoteSpans:  []chat.EmoteSpan{{ID: "25", Name: "Kappa", Start: 6, End: 11}},
	})
	require.True(t, ok)
	require.Equal(t, "Twitch", src)
	require.Equal(t, "ChatMessage", evType)
	require.Equal(t, "tw-msg-1", data["messageId"])
	require.NotNil(t, data["meta"])
	u, _ := data["user"].(map[string]any)
	require.Equal(t, "OctothorpeBot", u["name"])
	require.Equal(t, 3, u["role"])
	badges, _ := u["badges"].([]map[string]any)
	require.Len(t, badges, 1)
	require.Equal(t, "moderator", badges[0]["name"])
	parts, _ := data["parts"].([]map[string]any)
	require.Len(t, parts, 3)
	require.Equal(t, "emote", parts[1]["type"])
	require.Equal(t, "Kappa", parts[1]["text"])
	require.Contains(t, parts[1]["imageUrl"], "emoticons/v2/25/")

	// 2. Kick.ChatMessage
	src, evType, data, ok = mapChatEventToSB(&chat.Event{
		ID:          "kick-msg-1",
		Platform:    "kick",
		Channel:     "mrpoundsign",
		Kind:        chat.EventKindMessage,
		UserID:      "200",
		UserName:    "mrpoundsign",
		DisplayName: "MrPoundSign",
		AvatarURL:   "https://example.com/avatar.png",
		Roles:       []string{"broadcaster", "subscriber"},
		Text:        "hi kick",
	})
	require.True(t, ok)
	require.Equal(t, "Kick", src)
	require.Equal(t, "ChatMessage", evType)
	require.Equal(t, "kick-msg-1", data["messageId"])
	ku, _ := data["user"].(map[string]any)
	require.Equal(t, 4, ku["role"])
	require.Equal(t, "https://example.com/avatar.png", ku["profilePicture"])
	kBadges, _ := ku["badges"].([]map[string]any)
	require.Len(t, kBadges, 2)
	require.Equal(t, "broadcaster", kBadges[0]["id"])
	require.NotNil(t, data["sender"])

	// 3. YouTube.Message (data.message must be string + broadcast object present)
	src, evType, data, ok = mapChatEventToSB(&chat.Event{
		ID:                "yt-msg-1",
		Platform:          "youtube",
		Channel:           "UC123",
		StreamID:          "vid-9",
		StreamOrientation: "vertical",
		Kind:              chat.EventKindMessage,
		UserID:            "UCuser",
		UserName:          "ytviewer",
		DisplayName:       "YTViewer",
		Roles:             []string{"subscriber"},
		Text:              "!hello :wave:",
	})
	require.True(t, ok)
	require.Equal(t, "YouTube", src)
	require.Equal(t, "Message", evType)
	require.Equal(t, "yt-msg-1", data["eventId"])
	msgStr, isStr := data["message"].(string)
	require.True(t, isStr)
	require.Equal(t, "!hello :wave:", msgStr)
	bc, _ := data["broadcast"].(map[string]any)
	require.Equal(t, "vid-9", bc["id"])
	require.Equal(t, "UC123", bc["channelId"])
	require.Equal(t, []string{"vertical"}, bc["tags"])
	yu, _ := data["user"].(map[string]any)
	require.Equal(t, true, yu["isSponsor"])
	require.Contains(t, yu["url"], "UCuser")
}

func TestWSServerOriginHardening(t *testing.T) {
	t.Parallel()
	srv := NewWSServer(&mockWSBackend{})
	srv.SetSharedEnabled(true)
	defer func() { _ = srv.Close() }()

	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. Non-local Origin HTTP request without password must be rejected with 403.
	reqEvil, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
	reqEvil.Header.Set("Origin", "https://evil.example.com")
	resEvil, err := client.Do(reqEvil)
	require.NoError(t, err)
	_ = resEvil.Body.Close()
	require.Equal(t, http.StatusForbidden, resEvil.StatusCode)
	require.Empty(t, resEvil.Header.Get("Access-Control-Allow-Origin"))

	// 2. Non-local Origin WebSocket handshake without password must fail.
	evilCfg, err := websocket.NewConfig(wsURL, "https://evil.example.com")
	require.NoError(t, err)
	if conn, dialErr := websocket.DialConfig(evilCfg); dialErr == nil {
		_ = conn.Close()
		t.Fatal("expected cross-origin /sb-ws handshake without password to fail")
	}

	// 3. Loopback Origin WebSocket handshake without password succeeds.
	localCfg, err := websocket.NewConfig(wsURL, "http://127.0.0.1:8080")
	require.NoError(t, err)
	connLocal, err := websocket.DialConfig(localCfg)
	require.NoError(t, err)
	_ = connLocal.Close()

	// 4. With password set, cross-origin handshake is allowed (protected by SB challenge auth).
	srv.SetPassword("sb-secret")
	passCfg, err := websocket.NewConfig(wsURL, "https://remote.example.com")
	require.NoError(t, err)
	connPass, err := websocket.DialConfig(passCfg)
	require.NoError(t, err)
	_ = connPass.Close()
}
