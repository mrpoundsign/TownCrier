package obs

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"
)

func TestOBSClientAuthCallsAndEvents(t *testing.T) {
	const (
		password  = "secret123"
		salt      = "saltABC"
		challenge = "chalXYZ"
	)

	var mu sync.Mutex
	var gotRequests []string
	var receivedEvent = make(chan Event, 1)

	srv := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()
		_ = sendEnvelope(conn, opHello, map[string]any{
			"obsWebSocketVersion": "5.4.2",
			"rpcVersion":          1,
			"authentication": map[string]string{
				"salt":      salt,
				"challenge": challenge,
			},
		})

		env, err := recvEnvelope(conn)
		if err != nil || env.Op != opIdentify {
			return
		}
		var id identifyPayload
		_ = json.Unmarshal(env.D, &id)
		if id.Authentication != ComputeAuth(password, salt, challenge) {
			return
		}
		_ = sendEnvelope(conn, opIdentified, map[string]any{"negotiatedRpcVersion": 1})

		// Push one async OBS event right after Identify
		_ = sendEnvelope(conn, opEvent, map[string]any{
			"eventType": "CurrentProgramSceneChanged",
			"eventData": map[string]any{"sceneName": "Gaming"},
		})

		for {
			reqEnv, rErr := recvEnvelope(conn)
			if rErr != nil {
				return
			}
			if reqEnv.Op != opRequest {
				continue
			}
			var req requestPayload
			_ = json.Unmarshal(reqEnv.D, &req)
			mu.Lock()
			gotRequests = append(gotRequests, req.RequestType)
			mu.Unlock()

			respData := map[string]any{}
			switch req.RequestType {
			case "GetVersion":
				respData = map[string]any{"obsVersion": "30.2.0", "obsWebSocketVersion": "5.4.2"}
			case "GetSceneItemId":
				respData = map[string]any{"sceneItemId": 42}
			}
			_ = sendEnvelope(conn, opRequestResponse, map[string]any{
				"requestType": req.RequestType,
				"requestId":   req.RequestID,
				"requestStatus": map[string]any{
					"result": true,
					"code":   100,
				},
				"responseData": respData,
			})
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	host, _, _ := strings.Cut(u.Host, ":")

	client := NewClient(func(ev Event) {
		select {
		case receivedEvent <- ev:
		default:
		}
	}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, client.Connect(ctx, host, port, password))
	defer client.Disconnect()

	st := client.Status()
	require.Equal(t, StateConnected, st.State)
	require.Equal(t, "30.2.0", st.OBSVersion)

	select {
	case ev := <-receivedEvent:
		require.Equal(t, "CurrentProgramSceneChanged", ev.Type)
		require.Equal(t, "Gaming", ev.Data["sceneName"])
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OBS event")
	}

	require.NoError(t, client.SetCurrentProgramScene(ctx, "StartingSoon"))
	require.NoError(t, client.SetSceneItemEnabled(ctx, "Main", "Camera", false))
	require.NoError(t, client.SetInputMute(ctx, "Mic/Aux", true))
	require.NoError(t, client.ToggleRecord(ctx))
	require.NoError(t, client.ToggleStream(ctx))
	require.NoError(t, client.SaveReplayBuffer(ctx))
	require.NoError(t, client.RefreshBrowserSource(ctx, "ChatOverlay"))

	mu.Lock()
	reqs := append([]string(nil), gotRequests...)
	mu.Unlock()
	require.Contains(t, reqs, "SetCurrentProgramScene")
	require.Contains(t, reqs, "GetSceneItemId")
	require.Contains(t, reqs, "SetSceneItemEnabled")
	require.Contains(t, reqs, "SetInputMute")
	require.Contains(t, reqs, "ToggleRecord")
	require.Contains(t, reqs, "ToggleStream")
	require.Contains(t, reqs, "SaveReplayBuffer")
	require.Contains(t, reqs, "PressInputPropertiesButton")
	_ = http.StatusOK
}

func TestOBSClientStatusCallbacksAreStrictlyOrdered(t *testing.T) {
	srv := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()
		_ = sendEnvelope(conn, opHello, map[string]any{
			"obsWebSocketVersion": "5.4.2",
			"rpcVersion":          1,
		})
		if _, err := recvEnvelope(conn); err != nil {
			return
		}
		_ = sendEnvelope(conn, opIdentified, map[string]any{"negotiatedRpcVersion": 1})
		for {
			reqEnv, err := recvEnvelope(conn)
			if err != nil {
				return
			}
			if reqEnv.Op != opRequest {
				continue
			}
			var req requestPayload
			_ = json.Unmarshal(reqEnv.D, &req)
			_ = sendEnvelope(conn, opRequestResponse, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  map[string]any{"obsVersion": "30.2.0", "obsWebSocketVersion": "5.4.2"},
			})
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	host, _, _ := strings.Cut(u.Host, ":")

	connectingEntered := make(chan struct{})
	releaseConnecting := make(chan struct{})
	var enterOnce sync.Once
	var mu sync.Mutex
	var got []ConnectionState

	client := NewClient(nil, func(st ClientStatus) {
		if st.State == StateConnecting {
			enterOnce.Do(func() { close(connectingEntered) })
			<-releaseConnecting
		}
		mu.Lock()
		got = append(got, st.State)
		mu.Unlock()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, client.Connect(ctx, host, port, ""))

	select {
	case <-connectingEntered:
	case <-time.After(2 * time.Second):
		close(releaseConnecting)
		t.Fatal("timed out waiting for StateConnecting callback")
	}
	// Yield so an unordered StateConnected goroutine overtakes StateConnecting.
	time.Sleep(25 * time.Millisecond)
	close(releaseConnecting)
	client.Disconnect()

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []ConnectionState{StateConnecting, StateConnected, StateDisconnected}, got)
}

func TestOBSClientEventCallbacksAreStrictlyOrdered(t *testing.T) {
	srv := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()
		_ = sendEnvelope(conn, opHello, map[string]any{
			"obsWebSocketVersion": "5.4.2",
			"rpcVersion":          1,
		})
		if _, err := recvEnvelope(conn); err != nil {
			return
		}
		_ = sendEnvelope(conn, opIdentified, map[string]any{"negotiatedRpcVersion": 1})
		// Push two back-to-back mute transitions immediately after Identify.
		_ = sendEnvelope(conn, opEvent, map[string]any{
			"eventType": "InputMuteStateChanged",
			"eventData": map[string]any{"inputName": "Mic/Aux", "inputMuted": true},
		})
		_ = sendEnvelope(conn, opEvent, map[string]any{
			"eventType": "InputMuteStateChanged",
			"eventData": map[string]any{"inputName": "Mic/Aux", "inputMuted": false},
		})
		for {
			reqEnv, err := recvEnvelope(conn)
			if err != nil {
				return
			}
			if reqEnv.Op != opRequest {
				continue
			}
			var req requestPayload
			_ = json.Unmarshal(reqEnv.D, &req)
			_ = sendEnvelope(conn, opRequestResponse, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  map[string]any{},
			})
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	host, _, _ := strings.Cut(u.Host, ":")

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var got []bool
	done := make(chan struct{})
	var doneOnce sync.Once

	client := NewClient(func(ev Event) {
		if ev.Type != "InputMuteStateChanged" {
			return
		}
		muted, _ := ev.Data["inputMuted"].(bool)
		if muted {
			firstOnce.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		mu.Lock()
		got = append(got, muted)
		n := len(got)
		mu.Unlock()
		if n == 2 {
			doneOnce.Do(func() { close(done) })
		}
	}, nil)
	defer client.Disconnect()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, client.Connect(ctx, host, port, ""))

	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		t.Fatal("timed out waiting for first InputMuteStateChanged event")
	}
	// Yield so an unordered second event goroutine overtakes the first.
	time.Sleep(25 * time.Millisecond)
	close(releaseFirst)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for both InputMuteStateChanged events")
	}

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []bool{true, false}, got)
}

func TestOBSClientHandshakeDeadlineOnStalledUpgrade(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()

	reqReceived := make(chan struct{}, 1)
	stopSrv := make(chan struct{})
	defer close(stopSrv)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 512)
		if n, _ := conn.Read(buf); n > 0 {
			reqReceived <- struct{}{}
		}
		select {
		case <-stopSrv:
		case <-time.After(3 * time.Second):
		}
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)

	client := NewClient(nil, nil)
	defer client.Disconnect()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.Connect(ctx, host, port, "")
	}()

	select {
	case <-reqReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server to receive WebSocket upgrade request")
	}

	select {
	case err = <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("websocket upgrade handshake did not honor deadline")
	}

	require.Error(t, err)
	var netErr net.Error
	require.True(t, (errors.As(err, &netErr) && netErr.Timeout()) || errors.Is(err, os.ErrDeadlineExceeded), "expected timeout/deadline error, got %v", err)
}
