package app

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestSessionSendPlatformChatTikTokViaTikFinity(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()

	// 1. Disabled by default.
	err := s.SendPlatformChat(t.Context(), "tiktok", "", "hello", "", false, "")
	require.ErrorContains(t, err, "disabled")
	require.NotContains(t, s.ConnectedOutboundChatPlatforms(), "tiktok")

	// 2. Enabled, but Streamer.bot WS server is not active.
	require.NoError(t, s.UpdateConfig(func(c *config.Config) {
		p := c.Platforms["tiktok"]
		p.TikFinityOutboundEnabled = true
		c.Platforms["tiktok"] = p
	}))
	err = s.SendPlatformChat(t.Context(), "tiktok", "", "hello", "", false, "")
	require.ErrorContains(t, err, "not running")

	// 3. Activate Streamer.bot WS server via httptest, with 0 clients.
	require.NoError(t, s.UpdateConfig(func(c *config.Config) {
		c.Bot.StreamerBot.ServerEnabled = true
	}))
	s.StreamerBotServer().SetSharedEnabled(true)
	ts := httptest.NewServer(s.StreamerBotServer().HTTPHandler())
	defer ts.Close()

	err = s.SendPlatformChat(t.Context(), "tiktok", "", "hello", "", false, "")
	require.ErrorContains(t, err, "no Streamer.bot WebSocket clients")
	require.NotContains(t, s.ConnectedOutboundChatPlatforms(), "tiktok")

	// 4. Connect a simulated TikFinity Streamer.bot WS client and subscribe to General.Custom.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/sb-ws"
	conn, err := websocket.Dial(wsURL, "", "http://127.0.0.1")
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	// Read initial Hello frame.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var helloRaw string
	require.NoError(t, websocket.Message.Receive(conn, &helloRaw))

	subReq := `{"request":"Subscribe","id":"sub-1","events":{"General":["Custom"]}}`
	require.NoError(t, websocket.Message.Send(conn, subReq))
	var subResp string
	require.NoError(t, websocket.Message.Receive(conn, &subResp))

	require.True(t, slices.Contains(s.ConnectedOutboundChatPlatforms(), "tiktok"))

	// 5. Send outbound TikTok chat and verify the TikFinity payload on the wire.
	require.NoError(t, s.SendPlatformChat(t.Context(), "tiktok", "", "Hello from TownCrier!", "", false, ""))

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var evRaw string
	require.NoError(t, websocket.Message.Receive(conn, &evRaw))

	var env struct {
		Event struct {
			Source string `json:"source"`
			Type   string `json:"type"`
		} `json:"event"`
		Data struct {
			EventName string            `json:"eventName"`
			Action    string            `json:"action"`
			Args      map[string]string `json:"args"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(evRaw), &env))
	require.Equal(t, "General", env.Event.Source)
	require.Equal(t, "Custom", env.Event.Type)
	require.Equal(t, "sendChatbotMessage", env.Data.Action)
	require.Equal(t, "Hello from TownCrier!", env.Data.Args["message"])
}
