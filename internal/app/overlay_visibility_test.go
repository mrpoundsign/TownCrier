package app

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestSessionOverlayObjectVisibilityAndBotIntegration(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.VoiceSubtitles.Enabled = false
	cfg.WebSocket.OverlayMode = "unified"
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = false
	cfg.WebSocket.SubtitlesOverlayEnabled = false
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-hide-tts",
			Name:    "Hide Now Speaking",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "sa-1", Kind: "overlay_visibility", Enabled: true, Target: "tts", Mode: "hide"},
			},
		},
	}

	memStore := config.NewMemoryStore(cfg)
	sess := NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = sess.Close() }()

	var layoutChanged atomic.Int32
	sess.SetOnOverlayLayoutChanged(func() {
		layoutChanged.Add(1)
	})

	// Initial state: tts visible, chat hidden (disabled), subtitles hidden (service disabled).
	vis, ok := sess.IsOverlayObjectVisible("tts")
	require.True(t, ok)
	require.True(t, vis)

	vis, ok = sess.IsOverlayObjectVisible("chat")
	require.True(t, ok)
	require.False(t, vis)

	// Hiding tts sets UnifiedLayoutJSON visible=false while keeping TTSOverlayEnabled=true so WS stays alive.
	nextVis, err := sess.SetOverlayObjectVisible("tts", "hide")
	require.NoError(t, err)
	require.False(t, nextVis)
	require.Equal(t, int32(1), layoutChanged.Load())

	snap := sess.ConfigSnapshot()
	require.True(t, snap.WebSocket.TTSOverlayEnabled)
	layout := ws.ParseUnifiedLayout(snap.WebSocket.UnifiedLayoutJSON, nil)
	require.False(t, layout["tts"].Visible)
	vis, ok = sess.IsOverlayObjectVisible("tts")
	require.True(t, ok)
	require.False(t, vis)

	// Showing chat auto-enables ChatOverlayEnabled because Logging.Enabled is true.
	nextVis, err = sess.SetOverlayObjectVisible("Now Speaking", "show")
	require.NoError(t, err)
	require.True(t, nextVis)
	nextVis, err = sess.SetOverlayObjectVisible("chat", "show")
	require.NoError(t, err)
	require.True(t, nextVis)
	snap = sess.ConfigSnapshot()
	require.True(t, snap.WebSocket.ChatOverlayEnabled)
	layout = ws.ParseUnifiedLayout(snap.WebSocket.UnifiedLayoutJSON, nil)
	require.True(t, layout["chat"].Visible)

	// Showing subtitles fails cleanly when VoiceSubtitles.Enabled is false,
	// or when VoiceSubtitles.Enabled is true but VoiceDetection is disabled.
	_, err = sess.SetOverlayObjectVisible("subtitles", "show")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Voice Subtitles")

	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.VoiceSubtitles.Enabled = true
		c.VoiceDetection.Enabled = new(false)
	}))
	_, err = sess.SetOverlayObjectVisible("subtitles", "show")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Voice Detection")

	// Offline plugin widget keys that already exist in UnifiedLayoutJSON can be hidden, toggled, and persisted.
	const pluginKey = "plugin:com.example.dj:now_playing"
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.WebSocket.UnifiedLayoutJSON = `{"plugin:com.example.dj:now_playing":{"x":10,"y":10,"w":30,"h":20,"z":4,"scale":100,"visible":true}}`
	}))
	nextVis, err = sess.SetOverlayObjectVisible(pluginKey, "hide")
	require.NoError(t, err)
	require.False(t, nextVis)
	vis, ok = sess.IsOverlayObjectVisible(pluginKey)
	require.True(t, ok)
	require.False(t, vis)

	nextVis, err = sess.SetOverlayObjectVisible(pluginKey, "toggle")
	require.NoError(t, err)
	require.True(t, nextVis)

	// Invalid target (including bogus plugin: key) or mode fails cleanly without polluting UnifiedLayoutJSON.
	_, err = sess.SetOverlayObjectVisible("does_not_exist", "toggle")
	require.Error(t, err)
	_, err = sess.SetOverlayObjectVisible("plugin:garbage", "show")
	require.Error(t, err)
	require.NotContains(t, sess.ConfigSnapshot().WebSocket.UnifiedLayoutJSON, "plugin:garbage")
	_, err = sess.SetOverlayObjectVisible("tts", "invalid_mode")
	require.Error(t, err)

	// No-op show on an already-visible widget does not fire onOverlayLayoutChanged.
	prevChanges := layoutChanged.Load()
	nextVis, err = sess.SetOverlayObjectVisible("tts", "show")
	require.NoError(t, err)
	require.True(t, nextVis)
	require.Equal(t, prevChanges, layoutChanged.Load())

	// Executing through BotEngine persists visibility via HostBridge.
	res, err := sess.BotEngine().TestActionByID(context.Background(), "act-hide-tts", nil)
	require.NoError(t, err)
	require.Len(t, res.Steps, 1)
	require.Contains(t, res.Steps[0].Detail, "visible=false")
	vis, ok = sess.IsOverlayObjectVisible("tts")
	require.True(t, ok)
	require.False(t, vis)
}
