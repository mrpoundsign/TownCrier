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
	mu       sync.Mutex
	actions  []WSActionInfo
	calledID string
	calledNm string
	args     map[string]string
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
