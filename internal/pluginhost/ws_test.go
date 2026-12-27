package pluginhost

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestIsWSAllowed(t *testing.T) {
	t.Parallel()
	allowed := []string{"127.0.0.1:*", "localhost:14564", "*.example.com", "ws.exact.local"}

	require.True(t, IsWSAllowed("ws://127.0.0.1:14564/api/websocket", allowed))
	require.True(t, IsWSAllowed("wss://127.0.0.1:8443/ws", allowed))
	require.True(t, IsWSAllowed("ws://localhost:14564/api/websocket", allowed))
	require.True(t, IsWSAllowed("wss://sub.example.com/socket", allowed))
	require.True(t, IsWSAllowed("ws://ws.exact.local/stream", allowed))

	require.False(t, IsWSAllowed("http://127.0.0.1:14564/api/websocket", allowed))
	require.False(t, IsWSAllowed("https://sub.example.com/socket", allowed))
	require.False(t, IsWSAllowed("ws://localhost:9999/api/websocket", allowed))
	require.False(t, IsWSAllowed("ws://user:pass@127.0.0.1:14564/ws", allowed))
	require.False(t, IsWSAllowed("ws://evil.com/ws", allowed))
	require.False(t, IsWSAllowed("", allowed))
	require.False(t, IsWSAllowed("ws://127.0.0.1:14564", nil))
}

func TestWSHubValidationAndLimits(t *testing.T) {
	t.Parallel()
	hub := newWSHub()
	defer func() {
		hub.Stop()
		hub.Wait()
	}()

	errMissingID := hub.Connect([]string{"127.0.0.1:*"}, true, &pluginv1.WSConnectRequest{Url: "ws://127.0.0.1:14564"})
	require.NotNil(t, errMissingID)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errMissingID.GetCode())

	errScheme := hub.Connect([]string{"127.0.0.1:*"}, true, &pluginv1.WSConnectRequest{ConnId: "a", Url: "http://127.0.0.1:14564"})
	require.NotNil(t, errScheme)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errScheme.GetCode())

	errDenied := hub.Connect([]string{"127.0.0.1:*"}, true, &pluginv1.WSConnectRequest{ConnId: "a", Url: "ws://10.0.0.5:14564/?token=wssecret"})
	require.NotNil(t, errDenied)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, errDenied.GetCode())
	require.NotContains(t, errDenied.GetMessage(), "wssecret")

	errCreds := hub.Connect([]string{"example.com"}, true, &pluginv1.WSConnectRequest{ConnId: "a", Url: "wss://user:secretpass@example.com/?token=wssecret"})
	require.NotNil(t, errCreds)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errCreds.GetCode())
	require.NotContains(t, errCreds.GetMessage(), "secretpass")
	require.NotContains(t, errCreds.GetMessage(), "wssecret")

	errMalformed := hub.Connect([]string{"example.com"}, true, &pluginv1.WSConnectRequest{ConnId: "a", Url: "wss://user:secretpass@[::1]:bad/?token=wssecret"})
	require.NotNil(t, errMalformed)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errMalformed.GetCode())
	require.NotContains(t, errMalformed.GetMessage(), "secretpass")
	require.NotContains(t, errMalformed.GetMessage(), "wssecret")

	errSendNotFound := hub.Send(&pluginv1.WSSendRequest{ConnId: "missing", Text: "hi"})
	require.NotNil(t, errSendNotFound)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_NOT_FOUND, errSendNotFound.GetCode())

	errTooBig := hub.Send(&pluginv1.WSSendRequest{ConnId: "a", Text: strings.Repeat("x", maxWSMessageBytes+1)})
	require.NotNil(t, errTooBig)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errTooBig.GetCode())
}

func TestWSHubBlocksPrivateAndLoopbackIPs(t *testing.T) {
	t.Parallel()
	var conns atomic.Int32
	wsSrv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		conns.Add(1)
		_ = c.Close()
	}))
	defer wsSrv.Close()

	hub := newWSHub()
	defer func() {
		hub.Stop()
		hub.Wait()
	}()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	require.Nil(t, hub.Connect([]string{"127.0.0.1:*"}, true, &pluginv1.WSConnectRequest{
		ConnId: "ssrf",
		Url:    wsURL,
	}))
	select {
	case ev := <-hub.eventCh:
		require.Equal(t, pluginv1.WSEventKind_WS_EVENT_KIND_ERROR, ev.GetKind())
		require.Contains(t, ev.GetError(), "blocked IP")
		require.NotContains(t, ev.GetError(), "127.0.0.1")
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSRF WS error event")
	}
	require.Zero(t, conns.Load(), "default wsHub dialer must block loopback before TCP connect")
}

type recordedWSEvent struct {
	ConnID   string `json:"conn_id"`
	Kind     string `json:"kind"`
	Text     string `json:"text,omitempty"`
	Binary   []byte `json:"binary,omitempty"`
	IsBinary bool   `json:"is_binary,omitempty"`
	Error    string `json:"error,omitempty"`
}

func TestWasmPluginWebSocketLifecycleEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler wasm ws e2e test in -short mode")
	}
	t.Parallel()

	baseDir := t.TempDir()
	wasmDir := filepath.Join(baseDir, "wasm")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))
	wasmOut := filepath.Join(wasmDir, "wsplugin.wasm")

	wasmBytes, wasmCacheDir := prewarmWasmFixture(t, "wsplugin", "./internal/pluginhost/testdata/wsplugin")
	require.NoError(t, os.WriteFile(wasmOut, wasmBytes, 0o600))

	var mu sync.Mutex
	var serverConns []*websocket.Conn
	connClosedCh := make(chan struct{}, 8)

	wsSrv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		mu.Lock()
		serverConns = append(serverConns, c)
		mu.Unlock()
		defer func() {
			_ = c.Close()
			connClosedCh <- struct{}{}
		}()

		for {
			var frame wsFrame
			if rErr := rawWSCodec.Receive(c, &frame); rErr != nil {
				return
			}
			if !frame.isBinary && string(frame.data) == "server-close" {
				return
			}
			if wErr := rawWSCodec.Send(c, frame); wErr != nil {
				return
			}
		}
	}))
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	cfg := config.DefaultConfig()
	mgr := NewManager(Options{
		BaseDir:      baseDir,
		KVDBPath:     ":memory:",
		WasmCacheDir: wasmCacheDir,
		Secrets:      secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			AppVersion: "v1.3.0-test",
			GetConfig:  func() *config.Config { return cfg.Clone() },
		},
	})
	mgr.wsDialer = (&net.Dialer{Timeout: wsDialTimeout}).DialContext
	require.NoError(t, mgr.Start())
	defer func() { _ = mgr.Close() }()

	const uuid = "com.github.mrpoundsign.towncrier.test.wsplugin"
	readEvents := func() []recordedWSEvent {
		raw, found, apiErr := mgr.kvStore.Get(context.Background(), uuid, "ws_events")
		if apiErr != nil || !found {
			return nil
		}
		var evs []recordedWSEvent
		require.NoError(t, json.Unmarshal(raw, &evs))
		return evs
	}

	// Disallowed host fails synchronously with ERROR_CODE_PERMISSION_DENIED.
	_, _, actErr := mgr.RunPluginAction(context.Background(), uuid, "connect", pluginsdk.ActionArgsFromMap(map[string]any{
		"conn_id": "bad",
		"url":     "ws://blocked.example.com:14564/api/websocket",
	}))
	require.Error(t, actErr)
	var apiErr *pluginsdk.APIError
	require.ErrorAs(t, actErr, &apiErr)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, apiErr.Code)

	// Connect to allowed loopback WS server.
	cont, _, actErr := mgr.RunPluginAction(context.Background(), uuid, "connect", pluginsdk.ActionArgsFromMap(map[string]any{
		"conn_id": "goxlr",
		"url":     wsURL,
	}))
	require.NoError(t, actErr)
	require.True(t, cont)

	require.Eventually(t, func() bool {
		evs := readEvents()
		return len(evs) >= 1 && evs[0].Kind == pluginv1.WSEventKind_WS_EVENT_KIND_OPEN.String()
	}, 5*time.Second, 25*time.Millisecond)

	// Send text and binary frames and verify echoes arrive cleanly.
	_, _, err := mgr.RunPluginAction(context.Background(), uuid, "send_text", pluginsdk.ActionArgsFromMap(map[string]any{
		"conn_id": "goxlr",
		"text":    `{"data":"GetStatus"}`,
	}))
	require.NoError(t, err)

	_, _, err = mgr.RunPluginAction(context.Background(), uuid, "send_bin", pluginsdk.ActionArgsFromMap(map[string]any{
		"conn_id": "goxlr",
		"text":    "bin-payload",
	}))
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return len(readEvents()) >= 3
	}, 5*time.Second, 25*time.Millisecond)

	evs := readEvents()
	require.Equal(t, `{"data":"GetStatus"}`, evs[1].Text)
	require.False(t, evs[1].IsBinary)
	require.Equal(t, []byte("bin-payload"), evs[2].Binary)
	require.True(t, evs[2].IsBinary)

	// Replacing an active conn_id closes the prior socket without emitting a stale CLOSED on the new connection.
	_, _, err = mgr.RunPluginAction(context.Background(), uuid, "connect", pluginsdk.ActionArgsFromMap(map[string]any{
		"conn_id": "goxlr",
		"url":     wsURL,
	}))
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		evs := readEvents()
		openCount := 0
		closedCount := 0
		for _, e := range evs {
			if e.Kind == pluginv1.WSEventKind_WS_EVENT_KIND_OPEN.String() {
				openCount++
			}
			if e.Kind == pluginv1.WSEventKind_WS_EVENT_KIND_CLOSED.String() {
				closedCount++
			}
		}
		return openCount == 2 && closedCount == 0
	}, 5*time.Second, 25*time.Millisecond)

	// Server-initiated close delivers WS_EVENT_KIND_CLOSED to the plugin.
	_, _, err = mgr.RunPluginAction(context.Background(), uuid, "send_text", pluginsdk.ActionArgsFromMap(map[string]any{
		"conn_id": "goxlr",
		"text":    "server-close",
	}))
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		evs := readEvents()
		last := evs[len(evs)-1]
		return last.Kind == pluginv1.WSEventKind_WS_EVENT_KIND_CLOSED.String()
	}, 5*time.Second, 25*time.Millisecond)

	// Reconnect and verify Manager.Close() tears down the server-side socket cleanly.
	_, _, err = mgr.RunPluginAction(context.Background(), uuid, "connect", pluginsdk.ActionArgsFromMap(map[string]any{
		"conn_id": "goxlr",
		"url":     wsURL,
	}))
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		mu.Lock()
		n := len(serverConns)
		mu.Unlock()
		return n >= 3
	}, 5*time.Second, 25*time.Millisecond)

	for len(connClosedCh) > 0 {
		<-connClosedCh
	}
	require.NoError(t, mgr.Close())

	select {
	case <-connClosedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected Manager.Close() to close open plugin WebSocket")
	}
}
