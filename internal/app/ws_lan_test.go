package app

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestSyncWSServerWildcardDoesNotRestartOnConfigUpdate(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Bot.Enabled = false
	cfg.WebSocket.Enabled = true
	cfg.WebSocket.Host = "0.0.0.0"
	cfg.WebSocket.Port = 0

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	srv := sess.WSServer()
	require.True(t, srv.IsRunning())
	initialPort := srv.Port()
	require.Greater(t, initialPort, 0)
	require.Equal(t, fmt.Sprintf("0.0.0.0:%d", initialPort), srv.Addr())

	// Connect a local WebSocket client so any spurious server restart would drop it.
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", initialPort)
	conn, err := websocket.Dial(wsURL, "", fmt.Sprintf("http://127.0.0.1:%d", initialPort))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	// Wait for initial StateSnapshot frame so the client is guaranteed registered in srv.clients.
	var initMsg string
	require.NoError(t, websocket.Message.Receive(conn, &initMsg))
	require.Equal(t, 1, srv.ClientCount())

	// Update an unrelated config field; syncWSServer should keep the exact same listener and client.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.WebSocket.TTSOverlayPosition = "top"
	}))

	// BroadcastOverlayReload sends an updated StateSnapshot over the preserved connection.
	var reloadMsg string
	require.NoError(t, websocket.Message.Receive(conn, &reloadMsg))

	require.True(t, srv.IsRunning())
	require.Equal(t, initialPort, srv.Port())
	require.Equal(t, 1, srv.ClientCount())
}

func TestSessionOverlayURLAndLocalOverlayURL(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Bot.Enabled = false
	cfg.WebSocket.Enabled = true
	cfg.WebSocket.Host = "0.0.0.0"
	cfg.WebSocket.OverlayHost = "gaming-pc.local"
	cfg.WebSocket.AuthToken = "tok123"
	cfg.WebSocket.Port = 0

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	port := sess.WSServer().Port()
	require.Greater(t, port, 0)

	overlayRaw := sess.OverlayURL("/overlay", map[string]string{"preset": "all"})
	require.NotContains(t, overlayRaw, "0.0.0.0")
	require.NotContains(t, overlayRaw, "[::]")
	u, err := url.Parse(overlayRaw)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("gaming-pc.local:%d", port), u.Host)
	require.Equal(t, "tok123", u.Query().Get("token"))
	require.Equal(t, "all", u.Query().Get("preset"))

	// LocalOverlayURL must stay on 127.0.0.1 even when OverlayHost is a LAN hostname.
	localRaw := sess.LocalOverlayURL("/overlay/designer", map[string]string{"tab": "layout"})
	lu, err := url.Parse(localRaw)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("127.0.0.1:%d", port), lu.Host)
	require.Equal(t, "tok123", lu.Query().Get("token"))
	require.Equal(t, "layout", lu.Query().Get("tab"))

	// Switching bind host to 127.0.0.1 clamps OverlayURL back to 127.0.0.1 even with OverlayHost set.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.WebSocket.Host = "127.0.0.1"
	}))
	clampedRaw := sess.OverlayURL("/overlay/chat", nil)
	cu, err := url.Parse(clampedRaw)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("127.0.0.1:%d", sess.WSServer().Port()), cu.Host)

	// Verify ResolveOverlayHostWith honors injected LAN interfaces on 0.0.0.0.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.WebSocket.Host = "0.0.0.0"
		c.WebSocket.OverlayHost = ""
	}))
	ifaces := []ws.NetworkInterface{
		{Name: "Ethernet", IP: "192.168.1.42", IsPrimary: true},
		{Name: "Wi-Fi", IP: "192.168.1.88"},
	}
	opt := sess.ResolveOverlayHostWith(ifaces)
	require.Equal(t, "192.168.1.42", opt.Host)
	require.Equal(t, "Ethernet", opt.Label)
}
