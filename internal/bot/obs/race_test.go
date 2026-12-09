package obs

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"
)

func TestOBSClientConcurrentCallsStatusAndDisconnectRace(t *testing.T) {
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
			reqEnv, rErr := recvEnvelope(conn)
			if rErr != nil {
				return
			}
			if reqEnv.Op != opRequest {
				continue
			}
			var req requestPayload
			_ = json.Unmarshal(reqEnv.D, &req)
			_ = sendEnvelope(conn, opRequestResponse, map[string]any{
				"requestType": req.RequestType,
				"requestId":   req.RequestID,
				"requestStatus": map[string]any{
					"result": true,
					"code":   100,
				},
				"responseData": map[string]any{"obsVersion": "31.0.0"},
			})
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	parts := strings.Split(u.Host, ":")
	port, err := strconv.Atoi(parts[1])
	require.NoError(t, err)

	var statusMu sync.Mutex
	var statusCount int
	client := NewClient(nil, func(ClientStatus) {
		statusMu.Lock()
		statusCount++
		statusMu.Unlock()
	})
	defer client.Disconnect()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, client.Connect(ctx, parts[0], port, ""))

	var wg sync.WaitGroup
	wg.Add(4)
	for range 3 {
		go func() {
			defer wg.Done()
			for range 15 {
				callCtx, callCancel := context.WithTimeout(context.Background(), time.Second)
				_, _ = client.Call(callCtx, "GetVersion", nil)
				callCancel()
				_ = client.Status()
				_ = client.IsConnected()
			}
		}()
	}
	go func() {
		defer wg.Done()
		time.Sleep(15 * time.Millisecond)
		client.StartAutoReconnect(parts[0], port, "")
		time.Sleep(15 * time.Millisecond)
		client.Disconnect()
	}()

	wg.Wait()
	statusMu.Lock()
	require.GreaterOrEqual(t, statusCount, 1)
	statusMu.Unlock()
}
