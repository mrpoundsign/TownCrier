package app

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestSyncWSServerWildcardDoesNotRestartOnConfigUpdate(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	require.Equal(t, ws.DeriveOverlayToken("tok123"), u.Query().Get("token"))
	require.NotEqual(t, "tok123", u.Query().Get("token"))
	require.Equal(t, "all", u.Query().Get("preset"))

	// LocalOverlayURL must stay on 127.0.0.1 even when OverlayHost is a LAN hostname.
	// /overlay/designer keeps the master token; read-only /overlay/preview gets the derived overlay token.
	localRaw := sess.LocalOverlayURL("/overlay/designer", map[string]string{"tab": "layout"})
	lu, err := url.Parse(localRaw)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("127.0.0.1:%d", port), lu.Host)
	require.Equal(t, "tok123", lu.Query().Get("token"))
	require.Equal(t, "layout", lu.Query().Get("tab"))

	previewRaw := sess.LocalOverlayURL("/overlay/preview", nil)
	pu, err := url.Parse(previewRaw)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("127.0.0.1:%d", port), pu.Host)
	require.Equal(t, ws.DeriveOverlayToken("tok123"), pu.Query().Get("token"))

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

func TestSessionWebSocketAuthTokenKeyringAndMigration(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Bot.Enabled = false
	cfg.WebSocket.Enabled = true
	cfg.WebSocket.Host = "127.0.0.1"
	cfg.WebSocket.Port = 0
	cfg.WebSocket.AuthToken = "legacy123"

	secStore := secrets.NewMemoryStore()
	sess := NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	// Legacy plaintext config token is migrated into OS keyring and scrubbed from config.json.
	require.Equal(t, "", sess.Config().WebSocket.AuthToken)
	stored, err := secStore.Get(config.SecretWebSocketAuthToken)
	require.NoError(t, err)
	require.Equal(t, "legacy123", stored)
	require.Equal(t, "legacy123", sess.WebSocketAuthToken())
	require.Contains(t, sess.OverlayURL("/overlay", nil), "token="+ws.DeriveOverlayToken("legacy123"))
	require.NotContains(t, sess.OverlayURL("/overlay", nil), "token=legacy123")

	// Updating token persists to keyring, updates OverlayURL, and enforces auth on the live server.
	require.NoError(t, sess.SetWebSocketAuthToken("NewAlphaNumToken99"))
	stored, err = secStore.Get(config.SecretWebSocketAuthToken)
	require.NoError(t, err)
	require.Equal(t, "NewAlphaNumToken99", stored)
	require.Equal(t, "NewAlphaNumToken99", sess.WebSocketAuthToken())
	require.Equal(t, "", sess.Config().WebSocket.AuthToken)
	require.Contains(t, sess.OverlayURL("/overlay", nil), "token="+ws.DeriveOverlayToken("NewAlphaNumToken99"))
	require.NotContains(t, sess.OverlayURL("/overlay", nil), "token=NewAlphaNumToken99")

	port := sess.WSServer().Port()
	client := &http.Client{Timeout: 3 * time.Second}

	resOld, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/status?token=legacy123", port))
	require.NoError(t, err)
	_ = resOld.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resOld.StatusCode)

	resNew, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/status?token=NewAlphaNumToken99", port))
	require.NoError(t, err)
	_ = resNew.Body.Close()
	require.Equal(t, http.StatusOK, resNew.StatusCode)

	// Clearing token removes it from keyring and disables auth check on live server.
	require.NoError(t, sess.SetWebSocketAuthToken(""))
	_, err = secStore.Get(config.SecretWebSocketAuthToken)
	require.Error(t, err)
	require.Equal(t, "", sess.WebSocketAuthToken())

	resOpen, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/status", port))
	require.NoError(t, err)
	_ = resOpen.Body.Close()
	require.Equal(t, http.StatusOK, resOpen.StatusCode)
}
