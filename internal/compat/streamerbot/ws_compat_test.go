package streamerbot

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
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

	// 5. Clearing password rejects Origin: null and file:// origins on both HTTP and WS upgrade requests.
	srv.SetPassword("")
	for _, blockedOrigin := range []string{"null", "NULL", "file:///C:/overlay.html"} {
		reqBlocked, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		reqBlocked.Header.Set("Origin", blockedOrigin)
		resBlocked, reqErr := client.Do(reqBlocked)
		require.NoError(t, reqErr)
		_ = resBlocked.Body.Close()
		require.Equal(t, http.StatusForbidden, resBlocked.StatusCode, "origin=%s", blockedOrigin)

		reqUpgrade, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		reqUpgrade.Header.Set("Origin", blockedOrigin)
		reqUpgrade.Header.Set("Connection", "Upgrade")
		reqUpgrade.Header.Set("Upgrade", "websocket")
		reqUpgrade.Header.Set("Sec-WebSocket-Version", "13")
		reqUpgrade.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		resUpgrade, upgErr := client.Do(reqUpgrade)
		require.NoError(t, upgErr)
		_ = resUpgrade.Body.Close()
		require.Equal(t, http.StatusForbidden, resUpgrade.StatusCode, "ws upgrade origin=%s", blockedOrigin)

		if strings.Contains(blockedOrigin, "://") {
			wsCfg, cfgErr := websocket.NewConfig(wsURL, blockedOrigin)
			require.NoError(t, cfgErr)
			if conn, dialErr := websocket.DialConfig(wsCfg); dialErr == nil {
				_ = conn.Close()
				t.Fatalf("expected passwordless /sb-ws handshake from %q to fail", blockedOrigin)
			}
		}
	}

	// 6. Passwordless localhost / IPv6 loopback origins and genuinely omitted Origin header remain allowed.
	for _, allowedOrigin := range []string{"http://localhost:3000", "http://[::1]:8080"} {
		wsCfg, cfgErr := websocket.NewConfig(wsURL, allowedOrigin)
		require.NoError(t, cfgErr)
		conn, dialErr := websocket.DialConfig(wsCfg)
		require.NoError(t, dialErr, "origin=%s", allowedOrigin)
		_ = conn.Close()
	}
	// Genuine omitted Origin header (not dialTestWS, which sets http://127.0.0.1).
	hostAddr := strings.TrimPrefix(ts.URL, "http://")
	rawConn, err := net.DialTimeout("tcp", hostAddr, 2*time.Second)
	require.NoError(t, err)
	defer func() { _ = rawConn.Close() }()
	_ = rawConn.SetDeadline(time.Now().Add(2 * time.Second))
	_, err = rawConn.Write([]byte("GET / HTTP/1.1\r\nHost: " + hostAddr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"))
	require.NoError(t, err)
	buf := make([]byte, 512)
	n, err := rawConn.Read(buf)
	require.NoError(t, err)
	require.Contains(t, string(buf[:n]), "101 Switching Protocols")

	// 7. Passwordless requests with proxy forwarding headers (including repeated/empty/alternate headers) are rejected.
	for _, hdr := range []struct {
		k    string
		vals []string
	}{
		{"X-Forwarded-For", []string{"203.0.113.10"}},
		{"X-Forwarded-For", []string{"", "203.0.113.10"}},
		{"Forwarded", []string{"for=203.0.113.10"}},
		{"X-Real-IP", []string{"203.0.113.10"}},
		{"Via", []string{"1.1 proxy"}},
		{"X-Original-Forwarded-For", []string{"203.0.113.10"}},
	} {
		reqProxied, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		for _, v := range hdr.vals {
			reqProxied.Header.Add(hdr.k, v)
		}
		resProxied, reqErr := client.Do(reqProxied)
		require.NoError(t, reqErr)
		_ = resProxied.Body.Close()
		require.Equal(t, http.StatusForbidden, resProxied.StatusCode, "header=%s vals=%v", hdr.k, hdr.vals)
	}

	// 8. Duplicate, blank-first, and malformed loopback-host Origin headers are rejected when passwordless.
	for _, origins := range [][]string{
		{""},
		{"", "https://evil.example.com"},
		{"http://127.0.0.1", "https://evil.example.com"},
		{"http://user@127.0.0.1:8080"},
		{"http://127.0.0.1:8080/path"},
		{"http://127.0.0.1:8080?x=1"},
		{"http://localhost?"},
		{"http://localhost#"},
		{"http://127.0.0.1:"},
		{"http://127.0.0.1:0"},
		{"http://127.0.0.1:99999"},
	} {
		reqBadOrig, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		for _, o := range origins {
			reqBadOrig.Header.Add("Origin", o)
		}
		resBadOrig, reqErr := client.Do(reqBadOrig)
		require.NoError(t, reqErr)
		_ = resBadOrig.Body.Close()
		require.Equal(t, http.StatusForbidden, resBadOrig.StatusCode, "origins=%v", origins)
	}
}

func TestWSServerNonLoopbackAuthEnforcement(t *testing.T) {
	t.Parallel()

	// 1. Dedicated non-loopback bind without password must fail and record DedicatedError.
	backend := &mockWSBackend{
		actions: []WSActionInfo{{ID: "act-1", Name: "Test", Enabled: true}},
	}
	srv := NewWSServer(backend)
	defer func() { _ = srv.Close() }()

	for _, host := range []string{"0.0.0.0", "192.168.1.50", "::"} {
		err := srv.StartDedicated(host, 0)
		require.Error(t, err, "host=%s", host)
		require.False(t, srv.IsDedicatedRunning())
		require.Contains(t, srv.DedicatedError(), "auth password required")
	}

	// 1b. Rejecting an invalid non-loopback bind must NOT tear down a working loopback listener,
	//     and re-calling StartDedicated with the matching loopback listener clears stale DedicatedError.
	require.NoError(t, srv.StartDedicated("127.0.0.1", 0))
	loopAddr := srv.DedicatedAddr()
	loopPort := srv.DedicatedPort()
	require.True(t, srv.IsDedicatedRunning())
	errBadBind := srv.StartDedicated("0.0.0.0", 0)
	require.Error(t, errBadBind)
	require.Contains(t, srv.DedicatedError(), "auth password required")
	require.True(t, srv.IsDedicatedRunning())
	require.Equal(t, loopAddr, srv.DedicatedAddr())
	loopConn := dialTestWS(t, loopAddr)
	require.Equal(t, "Hello", recvJSONMap(t, loopConn)["request"])
	_ = loopConn.Close()
	require.NoError(t, srv.StartDedicated("127.0.0.1", loopPort))
	require.Empty(t, srv.DedicatedError())
	require.NoError(t, srv.StopDedicated())

	// 2. Non-loopback dedicated bind succeeds with password, requires auth, and stops when password is cleared.
	srv.SetPassword("lan-secret")
	require.NoError(t, srv.StartDedicated("0.0.0.0", 0))
	require.True(t, srv.IsDedicatedRunning())
	dedURL := "ws://127.0.0.1:" + strings.TrimPrefix(strings.TrimSuffix(srv.DedicatedAddr(), "/"), "ws://0.0.0.0:")

	conn := dialTestWS(t, dedURL)
	hello := recvJSONMap(t, conn)
	authObj, ok := hello["authentication"].(map[string]any)
	require.True(t, ok)

	// Unauthenticated DoAction and ExecuteCodeTrigger must fail.
	sendJSONMap(t, conn, map[string]any{"request": "DoAction", "id": "da-1", "action": map[string]any{"id": "act-1"}})
	require.Equal(t, "error", recvJSONMap(t, conn)["status"])
	sendJSONMap(t, conn, map[string]any{"request": "ExecuteCodeTrigger", "id": "ct-1", "triggerName": "trig"})
	require.Equal(t, "error", recvJSONMap(t, conn)["status"])

	// Valid SHA-256 Authenticate succeeds and allows DoAction.
	salt, _ := authObj["salt"].(string)
	challenge, _ := authObj["challenge"].(string)
	sendJSONMap(t, conn, map[string]any{
		"request":        "Authenticate",
		"id":             "auth-ok",
		"authentication": computeSBAuthToken("lan-secret", salt, challenge),
	})
	require.Equal(t, "ok", recvJSONMap(t, conn)["status"])
	sendJSONMap(t, conn, map[string]any{"request": "DoAction", "id": "da-2", "action": map[string]any{"id": "act-1"}})
	require.Equal(t, "ok", recvJSONMap(t, conn)["status"])

	// Re-applying the SAME non-empty password keeps the non-loopback dedicated listener AND client alive.
	srv.SetPassword("lan-secret")
	require.True(t, srv.IsDedicatedRunning())
	require.Empty(t, srv.DedicatedError())
	require.Equal(t, 1, srv.ClientCount())

	// Rotating to a DIFFERENT non-empty password keeps the non-loopback dedicated listener running
	// while evicting existing authenticated clients.
	srv.SetPassword("lan-secret-2")
	require.True(t, srv.IsDedicatedRunning())
	require.Empty(t, srv.DedicatedError())
	require.Equal(t, 0, srv.ClientCount())
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var discarded string
	recvErr := websocket.Message.Receive(conn, &discarded)
	require.Error(t, recvErr)
	var netErr net.Error
	require.False(t, errors.As(recvErr, &netErr) && netErr.Timeout(), "expected socket closure on rotate, not timeout: %v", recvErr)
	_ = conn.Close()

	// New connection authenticates with the rotated password.
	rotConn := dialTestWS(t, dedURL)
	rotHello := recvJSONMap(t, rotConn)
	rotAuth := rotHello["authentication"].(map[string]any)
	sendJSONMap(t, rotConn, map[string]any{
		"request":        "Authenticate",
		"id":             "auth-rot",
		"authentication": computeSBAuthToken("lan-secret-2", rotAuth["salt"].(string), rotAuth["challenge"].(string)),
	})
	require.Equal(t, "ok", recvJSONMap(t, rotConn)["status"])

	// Clearing password while non-loopback dedicated listener is running must stop it AND evict live authenticated clients.
	srv.SetPassword("")
	require.False(t, srv.IsDedicatedRunning())
	require.Contains(t, srv.DedicatedError(), "auth password was cleared")
	require.Equal(t, 0, srv.ClientCount())
	_ = rotConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	recvErr = websocket.Message.Receive(rotConn, &discarded)
	require.Error(t, recvErr)
	require.False(t, errors.As(recvErr, &netErr) && netErr.Timeout(), "expected socket closure, not timeout: %v", recvErr)
	_ = rotConn.Close()

	// 3. Rotating password must evict an already-authenticated shared /sb-ws client.
	srv.SetSharedEnabled(true)
	sharedTS := httptest.NewServer(srv.HTTPHandler())
	defer sharedTS.Close()
	sharedWSURL := "ws" + strings.TrimPrefix(sharedTS.URL, "http")

	srv.SetPassword("mid-secret")
	midConn := dialTestWS(t, sharedWSURL)
	midHello := recvJSONMap(t, midConn)
	midAuthObj, ok := midHello["authentication"].(map[string]any)
	require.True(t, ok)

	sendJSONMap(t, midConn, map[string]any{
		"request":        "Authenticate",
		"id":             "auth-mid",
		"authentication": computeSBAuthToken("mid-secret", midAuthObj["salt"].(string), midAuthObj["challenge"].(string)),
	})
	require.Equal(t, "ok", recvJSONMap(t, midConn)["status"])
	srv.SetPassword("rotated-secret")
	require.Equal(t, 0, srv.ClientCount())
	_ = midConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	recvErr = websocket.Message.Receive(midConn, &discarded)
	require.Error(t, recvErr)
	require.False(t, errors.As(recvErr, &netErr) && netErr.Timeout(), "expected socket closure on rotation, not timeout: %v", recvErr)
	_ = midConn.Close()

	// Clearing password must also close any existing unauthenticated challenge connection.
	unauthConn := dialTestWS(t, sharedWSURL)
	require.NotNil(t, recvJSONMap(t, unauthConn)["authentication"])
	srv.SetPassword("")
	require.Equal(t, 0, srv.ClientCount())
	_ = unauthConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	recvErr = websocket.Message.Receive(unauthConn, &discarded)
	require.Error(t, recvErr)
	require.False(t, errors.As(recvErr, &netErr) && netErr.Timeout(), "expected socket closure on clear, not timeout: %v", recvErr)
	_ = unauthConn.Close()

	// 3b. Deterministic direct handleRequest checks (using real loopback WS pairs for sendJSON):
	//     (a) unauthenticated challenge client fails Authenticate when password is cleared;
	//     (b) already-authenticated passwordless client receives ok on Authenticate;
	//     (c) revoked client (removed from s.clients) returns closeConn=true and never calls backend.DoAction.
	localAuthConn := dialTestWS(t, sharedWSURL)
	_ = recvJSONMap(t, localAuthConn)
	srv.mu.Lock()
	var registered *sbClient
	for c := range srv.clients {
		registered = c
		break
	}
	if registered != nil {
		registered.authenticated = false
		registered.salt = "s1"
		registered.challenge = "c1"
		srv.password = ""
	}
	srv.mu.Unlock()
	require.NotNil(t, registered)
	require.True(t, srv.handleRequest(registered, map[string]any{
		"request":        "Authenticate",
		"id":             "empty-pw-challenge",
		"authentication": "",
	}))
	errAuthResp := recvJSONMap(t, localAuthConn)
	require.Equal(t, "error", errAuthResp["status"])
	require.Equal(t, "authentication failed", errAuthResp["error"])
	srv.mu.RLock()
	stillAuthed := registered.authenticated
	_, stillRegistered := srv.clients[registered]
	srv.mu.RUnlock()
	require.False(t, stillAuthed)
	require.False(t, stillRegistered)

	srv.mu.Lock()
	srv.clients[registered] = struct{}{}
	registered.authenticated = true
	srv.mu.Unlock()
	require.False(t, srv.handleRequest(registered, map[string]any{
		"request": "Authenticate",
		"id":      "already-authed",
	}))
	okAuthResp := recvJSONMap(t, localAuthConn)
	require.Equal(t, "ok", okAuthResp["status"])

	// Revoke client and verify buffered DoAction does NOT invoke backend.
	backend.mu.Lock()
	backend.calledID = ""
	backend.mu.Unlock()
	srv.mu.Lock()
	delete(srv.clients, registered)
	srv.mu.Unlock()
	require.True(t, srv.handleRequest(registered, map[string]any{
		"request": "DoAction",
		"id":      "revoked-da",
		"action":  map[string]any{"id": "act-1"},
	}))
	backend.mu.Lock()
	calledID := backend.calledID
	backend.mu.Unlock()
	require.Empty(t, calledID)
	_ = localAuthConn.Close()

	// Repeated Authenticate on a password-protected authenticated client must still validate the credential.
	srv.SetPassword("reauth-pw")
	reauthConn := dialTestWS(t, sharedWSURL)
	reauthHello := recvJSONMap(t, reauthConn)
	reauthObj := reauthHello["authentication"].(map[string]any)
	sendJSONMap(t, reauthConn, map[string]any{
		"request":        "Authenticate",
		"id":             "reauth-1",
		"authentication": computeSBAuthToken("reauth-pw", reauthObj["salt"].(string), reauthObj["challenge"].(string)),
	})
	require.Equal(t, "ok", recvJSONMap(t, reauthConn)["status"])
	sendJSONMap(t, reauthConn, map[string]any{
		"request":        "Authenticate",
		"id":             "reauth-bad",
		"authentication": "wrong-credential",
	})
	require.Equal(t, "error", recvJSONMap(t, reauthConn)["status"])
	_ = reauthConn.Close()
	srv.SetPassword("")

	// 4. Shared /sb-ws HTTP handler rejects non-loopback RemoteAddr (HTTP & WS upgrade) without password, allows loopback.
	recRemote := httptest.NewRecorder()
	reqRemote := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/sb-ws", nil)
	reqRemote.RemoteAddr = "192.0.2.1:54321"
	reqRemote.Header.Set("Origin", "http://127.0.0.1:3000")
	srv.HTTPHandler().ServeHTTP(recRemote, reqRemote)
	require.Equal(t, http.StatusForbidden, recRemote.Code)
	require.Contains(t, recRemote.Body.String(), "auth password required")
	require.Empty(t, recRemote.Header().Get("Access-Control-Allow-Origin"))

	recRemoteWS := httptest.NewRecorder()
	reqRemoteWS := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/sb-ws", nil)
	reqRemoteWS.RemoteAddr = "192.0.2.1:54321"
	reqRemoteWS.Header.Set("Connection", "Upgrade")
	reqRemoteWS.Header.Set("Upgrade", "websocket")
	reqRemoteWS.Header.Set("Sec-WebSocket-Version", "13")
	reqRemoteWS.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	srv.HTTPHandler().ServeHTTP(recRemoteWS, reqRemoteWS)
	require.Equal(t, http.StatusForbidden, recRemoteWS.Code)

	recLocal := httptest.NewRecorder()
	reqLocal := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1/sb-ws", nil)
	reqLocal.RemoteAddr = "127.0.0.1:54321"
	srv.HTTPHandler().ServeHTTP(recLocal, reqLocal)
	require.Equal(t, http.StatusNoContent, recLocal.Code)

	// With password set, non-loopback RemoteAddr is allowed to reach the auth handshake.
	srv.SetPassword("shared-secret")
	recRemoteAuth := httptest.NewRecorder()
	reqRemoteAuth := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1/sb-ws", nil)
	reqRemoteAuth.RemoteAddr = "192.0.2.1:54321"
	srv.HTTPHandler().ServeHTTP(recRemoteAuth, reqRemoteAuth)
	require.Equal(t, http.StatusNoContent, recRemoteAuth.Code)

	// Disabled shared /sb-ws must return 403 (not 204) for OPTIONS even with a password set.
	srv.SetSharedEnabled(false)
	recDisabledOpts := httptest.NewRecorder()
	reqDisabledOpts := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1/sb-ws", nil)
	reqDisabledOpts.RemoteAddr = "127.0.0.1:54321"
	srv.HTTPHandler().ServeHTTP(recDisabledOpts, reqDisabledOpts)
	require.Equal(t, http.StatusForbidden, recDisabledOpts.Code)
	srv.SetSharedEnabled(true)

	// Unauthenticated challenge connections cap frame size to maxSBWSPreAuthPayloadBytes and lift it after auth.
	srv.SetPassword("frame-cap-pw")
	capConn := dialTestWS(t, sharedWSURL)
	capHello := recvJSONMap(t, capConn)
	capAuth := capHello["authentication"].(map[string]any)
	oversized := `{"request":"GetInfo","pad":"` + strings.Repeat("X", maxSBWSPreAuthPayloadBytes) + `"}`
	require.NoError(t, websocket.Message.Send(capConn, oversized))
	require.Eventually(t, func() bool {
		return srv.ClientCount() == 0
	}, 2*time.Second, 15*time.Millisecond)
	_ = capConn.Close()
	_ = capAuth

	capOKConn := dialTestWS(t, sharedWSURL)
	capOKHello := recvJSONMap(t, capOKConn)
	capOKAuth := capOKHello["authentication"].(map[string]any)
	sendJSONMap(t, capOKConn, map[string]any{
		"request":        "Authenticate",
		"id":             "cap-ok",
		"authentication": computeSBAuthToken("frame-cap-pw", capOKAuth["salt"].(string), capOKAuth["challenge"].(string)),
	})
	require.Equal(t, "ok", recvJSONMap(t, capOKConn)["status"])
	srv.mu.RLock()
	var capClient *sbClient
	for c := range srv.clients {
		capClient = c
		break
	}
	srv.mu.RUnlock()
	require.NotNil(t, capClient)
	require.Equal(t, maxSBWSPayloadBytes, capClient.conn.MaxPayloadBytes)
	_ = capOKConn.Close()

	// Unauthenticated challenge connections time out even if they send non-auth requests.
	srv.mu.Lock()
	srv.authTimeout = 120 * time.Millisecond
	srv.mu.Unlock()
	defer func() {
		srv.mu.Lock()
		srv.authTimeout = 0
		srv.mu.Unlock()
	}()
	idleConn := dialTestWS(t, sharedWSURL)
	require.NotNil(t, recvJSONMap(t, idleConn)["authentication"])
	require.Eventually(t, func() bool {
		return srv.ClientCount() == 0
	}, 2*time.Second, 15*time.Millisecond)
	_ = idleConn.Close()

	pokeConn := dialTestWS(t, sharedWSURL)
	require.NotNil(t, recvJSONMap(t, pokeConn)["authentication"])
	sendJSONMap(t, pokeConn, map[string]any{"request": "GetInfo", "id": "poke-1"})
	require.Equal(t, "error", recvJSONMap(t, pokeConn)["status"])
	require.Eventually(t, func() bool {
		return srv.ClientCount() == 0
	}, 2*time.Second, 15*time.Millisecond)
	_ = pokeConn.Close()
}

func TestWSServerDedicatedLifecycleConcurrency(t *testing.T) {
	srv := NewWSServer(&mockWSBackend{})
	srv.SetSharedEnabled(true)
	sharedTS := httptest.NewServer(srv.HTTPHandler())
	defer sharedTS.Close()
	sharedWSURL := "ws" + strings.TrimPrefix(sharedTS.URL, "http")
	defer func() { _ = srv.Close() }()

	// Deterministic invariant check: bind non-loopback with password, clear, assert stopped & clean.
	srv.SetPassword("pw-init")
	require.NoError(t, srv.StartDedicated("0.0.0.0", 0))
	srv.SetPassword("")
	require.False(t, srv.IsDedicatedRunning())
	require.Equal(t, 0, srv.ClientCount())
	require.Contains(t, srv.DedicatedError(), "auth password was cleared")

	// SetPassword must return promptly even while a subscribed non-reading client is under active write backpressure.
	srv.SetSharedEnabled(true)
	srv.SetPassword("stall-pw")
	stallConn := dialTestWS(t, sharedWSURL)
	stallHello := recvJSONMap(t, stallConn)
	stallAuth := stallHello["authentication"].(map[string]any)
	sendJSONMap(t, stallConn, map[string]any{
		"request":        "Authenticate",
		"id":             "stall-auth",
		"authentication": computeSBAuthToken("stall-pw", stallAuth["salt"].(string), stallAuth["challenge"].(string)),
	})
	require.Equal(t, "ok", recvJSONMap(t, stallConn)["status"])
	sendJSONMap(t, stallConn, map[string]any{
		"request": "Subscribe",
		"id":      "stall-sub",
		"events":  map[string]any{"General": []string{"Custom"}},
	})
	require.Equal(t, "ok", recvJSONMap(t, stallConn)["status"])

	bigPayload := `{"blob":"` + strings.Repeat("A", 64<<10) + `"}`
	pumpStarted := make(chan struct{})
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		close(pumpStarted)
		for range 128 {
			if srv.ClientCount() == 0 {
				return
			}
			srv.BroadcastCustomEvent("pressure", bigPayload)
		}
	}()
	<-pumpStarted
	// Give the broadcaster a brief head start to fill socket buffers before eviction.
	time.Sleep(15 * time.Millisecond)
	t0 := time.Now()
	srv.SetPassword("new-stall-pw")
	require.Less(t, time.Since(t0), time.Second, "SetPassword blocked on backpressured non-reading client")
	select {
	case <-pumpDone:
	case <-time.After(2 * time.Second):
		t.Fatal("broadcast writer goroutine did not exit after password rotation")
	}
	_ = stallConn.Close()
	srv.SetPassword("")

	// Bounded barrier-synchronized stress across dedicated lifecycle, password rotation, Authenticate, and broadcasts.
	const rounds = 30
	startBarrier := make(chan struct{})
	var (
		wg             sync.WaitGroup
		startsOK       atomic.Int64
		broadcastCount atomic.Int64
		dialsOK        atomic.Int64
		helloOK        atomic.Int64
		badInvariant   atomic.Bool
	)
	checkInvariant := func() {
		// Note: SetPassword("") transitions atomically under s.mu, so holding s.mu.RLock guarantees
		// we never observe a torn intermediate state between s.password and s.listener.
		srv.mu.RLock()
		if srv.listener != nil && !netguard.IsLoopbackHost(srv.dedicatedHost) && srv.password == "" {
			badInvariant.Store(true)
		}
		srv.mu.RUnlock()
	}

	wg.Add(4)
	go func() {
		defer wg.Done()
		<-startBarrier
		for range rounds {
			if srv.StartDedicated("0.0.0.0", 0) == nil {
				startsOK.Add(1)
			}
			checkInvariant()
			if srv.StartDedicated("127.0.0.1", 0) == nil {
				startsOK.Add(1)
			}
			checkInvariant()
		}
	}()
	go func() {
		defer wg.Done()
		<-startBarrier
		for range rounds {
			srv.SetPassword("pw-a")
			checkInvariant()
			srv.SetPassword("")
			checkInvariant()
			srv.SetPassword("pw-b")
			checkInvariant()
		}
	}()
	go func() {
		defer wg.Done()
		<-startBarrier
		for range rounds {
			_ = srv.StopDedicated()
			srv.BroadcastCustomEvent("race_ev", `{"ok":true}`)
			broadcastCount.Add(1)
			checkInvariant()
		}
	}()
	go func() {
		defer wg.Done()
		<-startBarrier
		for range rounds {
			conn, err := websocket.Dial(sharedWSURL, "", "http://127.0.0.1")
			if err != nil {
				continue
			}
			dialsOK.Add(1)
			_ = conn.SetDeadline(time.Now().Add(200 * time.Millisecond))
			var raw string
			if err := websocket.Message.Receive(conn, &raw); err == nil {
				var hello map[string]any
				if json.Unmarshal([]byte(raw), &hello) == nil {
					helloOK.Add(1)
					if authObj, ok := hello["authentication"].(map[string]any); ok {
						salt, _ := authObj["salt"].(string)
						ch, _ := authObj["challenge"].(string)
						tok := computeSBAuthToken("pw-a", salt, ch)
						b, _ := json.Marshal(map[string]any{"request": "Authenticate", "id": "r1", "authentication": tok})
						_ = websocket.Message.Send(conn, string(b))
					}
				}
			}
			_ = conn.Close()
		}
	}()

	close(startBarrier)
	wg.Wait()

	require.False(t, badInvariant.Load(), "invariant violated during concurrent stress: non-loopback listener with empty password")
	require.Positive(t, startsOK.Load(), "expected at least one successful StartDedicated during stress")
	require.Positive(t, broadcastCount.Load(), "expected broadcasts during stress")
	require.Positive(t, dialsOK.Load(), "expected at least one successful WS dial during stress")
	require.Positive(t, helloOK.Load(), "expected at least one successful Hello exchange during stress")

	// Verify server still accepts authenticated subscribe + broadcast cleanly after concurrent stress.
	srv.SetPassword("post-stress-pw")
	postConn := dialTestWS(t, sharedWSURL)
	postHello := recvJSONMap(t, postConn)
	postAuth := postHello["authentication"].(map[string]any)
	sendJSONMap(t, postConn, map[string]any{
		"request":        "Authenticate",
		"id":             "post-auth",
		"authentication": computeSBAuthToken("post-stress-pw", postAuth["salt"].(string), postAuth["challenge"].(string)),
	})
	require.Equal(t, "ok", recvJSONMap(t, postConn)["status"])
	_ = postConn.Close()

	// Finish with a deterministic password clear and verify non-loopback listener is stopped.
	srv.SetPassword("")
	checkInvariant()
	require.False(t, badInvariant.Load(), "invariant violated: non-loopback dedicated listener running with empty password")
	require.Equal(t, 0, srv.ClientCount())
}

func TestWSServerDedicatedConcurrentSamePortAndStaleGen(t *testing.T) {
	srv := NewWSServer(&mockWSBackend{})
	defer func() { _ = srv.Close() }()

	// Reserve and release an ephemeral loopback port for deterministic concurrent StartDedicated testing.
	tmpLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	fixedPort := tmpLn.Addr().(*net.TCPAddr).Port
	require.NoError(t, tmpLn.Close())

	const callers = 8
	barrier := make(chan struct{})
	errs := make([]error, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := range callers {
		go func(idx int) {
			defer wg.Done()
			<-barrier
			errs[idx] = srv.StartDedicated("127.0.0.1", fixedPort)
		}(i)
	}
	close(barrier)
	wg.Wait()

	for i, startErr := range errs {
		require.NoError(t, startErr, "caller %d failed", i)
	}
	require.True(t, srv.IsDedicatedRunning())
	require.Equal(t, fixedPort, srv.DedicatedPort())
	require.Empty(t, srv.DedicatedError())

	// A handler bound to the previous dedicatedGen must reject requests after listener replacement.
	srv.mu.RLock()
	oldGen := srv.dedicatedGen
	srv.mu.RUnlock()
	staleHandler := srv.dedicatedHandler(oldGen)

	// Use a different host so StartDedicated replaces the listener instead of hitting the same-host port=0 fast path.
	require.NoError(t, srv.StartDedicated("localhost", 0))
	require.True(t, srv.IsDedicatedRunning())
	srv.mu.RLock()
	newGen := srv.dedicatedGen
	srv.mu.RUnlock()
	require.NotEqual(t, oldGen, newGen)

	recStale := httptest.NewRecorder()
	reqStale := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	reqStale.RemoteAddr = "127.0.0.1:54321"
	staleHandler.ServeHTTP(recStale, reqStale)
	require.Equal(t, http.StatusForbidden, recStale.Code)

	// Attempting to replace a working listener with an occupied port must fail without tearing down the old listener.
	curPort := srv.DedicatedPort()
	curAddr := srv.DedicatedAddr()
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = blocker.Close() }()
	blockedPort := blocker.Addr().(*net.TCPAddr).Port

	errOccupied := srv.StartDedicated("127.0.0.1", blockedPort)
	require.Error(t, errOccupied)
	require.True(t, srv.IsDedicatedRunning())
	require.Equal(t, curPort, srv.DedicatedPort())
	require.NotEmpty(t, srv.DedicatedError())
	survivingConn := dialTestWS(t, curAddr)
	require.Equal(t, "Hello", recvJSONMap(t, survivingConn)["request"])
	_ = survivingConn.Close()
}

func TestWSServerStartDedicatedNormalizesBracketedIPv6(t *testing.T) {
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	require.NoError(t, ln.Close())

	srv := NewWSServer(&mockWSBackend{})
	defer func() { _ = srv.Close() }()

	require.NoError(t, srv.StartDedicated("[::1]", 0))
	require.True(t, srv.IsDedicatedRunning())
	require.Equal(t, "::1", srv.DedicatedHost())
	firstPort := srv.DedicatedPort()
	require.Positive(t, firstPort)

	// Unbracketed "::1" matches the normalized dedicated host and reuses the listener.
	require.NoError(t, srv.StartDedicated("::1", 0))
	require.Equal(t, firstPort, srv.DedicatedPort())
}
