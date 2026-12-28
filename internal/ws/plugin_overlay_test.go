package ws

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type mockPluginOverlayController struct {
	assets map[string]struct {
		ct   string
		body []byte
	}
	widgets      []PluginOverlayWidget
	widgetStyles map[string]config.PluginOverlayStyle
	overlayStyle OverlayStyleConfig
}

func (m *mockPluginOverlayController) SnapshotState() *controlv1.StateSnapshot {
	return &controlv1.StateSnapshot{}
}
func (m *mockPluginOverlayController) SetControlTTSMode(string, *int32) error { return nil }
func (m *mockPluginOverlayController) CycleControlTTSMode() string            { return "always_on" }
func (m *mockPluginOverlayController) SpeakCustom(SpeakRequest) error         { return nil }
func (m *mockPluginOverlayController) ExecutePanicAction(controlv1.PanicAction) error {
	return nil
}
func (m *mockPluginOverlayController) ExecuteQueueAction(controlv1.QueueAction) error {
	return nil
}
func (m *mockPluginOverlayController) AdjustVolume(*float32, *float32) error { return nil }
func (m *mockPluginOverlayController) GetPluginOverlayAsset(_ context.Context, uuid, assetPath string) (string, []byte, bool, error) {
	if item, ok := m.assets[uuid+":"+assetPath]; ok {
		return item.ct, item.body, true, nil
	}
	return "", nil, false, nil
}
func (m *mockPluginOverlayController) GetOverlayStyle() OverlayStyleConfig {
	return m.overlayStyle
}
func (m *mockPluginOverlayController) SaveOverlayStyle(customCSS, styleJSON string) error {
	m.overlayStyle.CustomCSS = customCSS
	m.overlayStyle.StyleJSON = styleJSON
	return nil
}
func (m *mockPluginOverlayController) ListPluginOverlayWidgets() []PluginOverlayWidget {
	out := make([]PluginOverlayWidget, 0, len(m.widgets))
	for _, w := range m.widgets {
		cp := w
		cp.Style = m.GetPluginOverlayStyle(w.PluginUUID, w.WidgetID)
		out = append(out, cp)
	}
	return out
}
func (m *mockPluginOverlayController) GetPluginOverlayStyle(pluginUUID, widgetID string) config.PluginOverlayStyle {
	if m.widgetStyles == nil {
		return config.PluginOverlayStyle{}
	}
	st := m.widgetStyles[PluginOverlayStyleStorageKey(pluginUUID, widgetID)]
	if st.Values != nil {
		st.Values = maps.Clone(st.Values)
	}
	return st
}
func (m *mockPluginOverlayController) SavePluginOverlayStyle(pluginUUID, widgetID string, style config.PluginOverlayStyle) error {
	if m.widgetStyles == nil {
		m.widgetStyles = make(map[string]config.PluginOverlayStyle)
	}
	cp := config.PluginOverlayStyle{
		CustomCSS:       style.CustomCSS,
		UseHostTheme:    style.UseHostTheme,
		HideCardBorders: style.HideCardBorders,
	}
	if style.Values != nil {
		cp.Values = maps.Clone(style.Values)
	}
	m.widgetStyles[PluginOverlayStyleStorageKey(pluginUUID, widgetID)] = cp
	return nil
}

func TestPluginOverlayRoutesAndSSE(t *testing.T) {
	ctrl := &mockPluginOverlayController{
		assets: map[string]struct {
			ct   string
			body []byte
		}{
			"com.example.dj:index.html": {ct: "text/html; charset=utf-8", body: []byte("<html>DJ</html>")},
			"com.example.dj:bad.exe":    {ct: "application/octet-stream", body: []byte("MZ")},
		},
	}
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()

	base := "http://" + srv.Addr()

	// 1. Serves index.html overlay
	resp, err := http.Get(base + "/plugins/com.example.dj/overlay")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "<html>DJ</html>", string(body))

	// 2. Blocks path traversal
	resp2, err := http.Get(base + "/plugins/com.example.dj/overlay/..%2Fsecret")
	require.NoError(t, err)
	_ = resp2.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp2.StatusCode)

	// 3. Blocks disallowed MIME
	resp3, err := http.Get(base + "/plugins/com.example.dj/overlay/bad.exe")
	require.NoError(t, err)
	_ = resp3.Body.Close()
	require.Equal(t, http.StatusForbidden, resp3.StatusCode)

	// 4. Scoped SSE /plugins/{uuid}/events filters by UUID
	sseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, base+"/plugins/com.example.dj/events", nil)
	require.NoError(t, err)
	sseResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = sseResp.Body.Close() }()
	require.Equal(t, http.StatusOK, sseResp.StatusCode)

	reader := bufio.NewReader(sseResp.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, line, ": connected")
	_, _ = reader.ReadString('\n') // blank line

	// Push unrelated plugin event first (must be filtered out), then matching event
	srv.BroadcastPluginEvent("com.example.other", "ignored", `{"x":1}`)
	srv.BroadcastPluginEvent("com.example.dj", "now_playing", `{"title":"Track A"}`)

	var collected strings.Builder
	for range 4 {
		l, rErr := reader.ReadString('\n')
		require.NoError(t, rErr)
		collected.WriteString(l)
		if strings.Contains(collected.String(), "Track A") {
			break
		}
	}
	outStr := collected.String()
	require.Contains(t, outStr, "event: now_playing")
	require.Contains(t, outStr, "Track A")
	require.NotContains(t, outStr, "ignored")
}

func TestPluginOverlayWidgetsReplayStateStyleDesignerAndSDK(t *testing.T) {
	ctrl := &mockPluginOverlayController{
		assets: map[string]struct {
			ct   string
			body []byte
		}{
			"com.example.dj:now_playing.html": {ct: "text/html; charset=utf-8", body: []byte("<html>DJ Widget</html>")},
		},
		overlayStyle: OverlayStyleConfig{
			StyleJSON: `{"nameColor":"#22D3EE","bgColor":"#111827","bgOpacity":80,"cardRadius":16}`,
		},
		widgets: []PluginOverlayWidget{
			{
				Key:               PluginWidgetLayoutKey("com.example.dj", "now_playing"),
				PluginUUID:        "com.example.dj",
				PluginName:        "CrowdDJ",
				WidgetID:          "now_playing",
				Name:              "Now Playing",
				EntryAsset:        "now_playing.html",
				DefaultX:          60,
				DefaultY:          70,
				DefaultW:          35,
				DefaultH:          20,
				MinW:              15,
				MinH:              10,
				DefaultVisible:    true,
				SupportsHostTheme: true,
				AllowCustomCSS:    true,
				StyleSchema: []PluginOverlayWidgetField{
					{Key: "accent_color", Label: "Accent", Type: "color", Default: "#38BDF8"},
				},
			},
		},
		widgetStyles: map[string]config.PluginOverlayStyle{
			"com.example.dj:now_playing": {
				Values:       map[string]any{"accent_color": "#A855F7"},
				UseHostTheme: true,
			},
		},
	}

	srv := NewServer(ctrl)
	// Disable all built-in overlays to verify active plugin widgets alone unlock /overlay, /overlay/designer, and /api/overlay/style.
	srv.SetFeatures(false, false, false)
	srv.SetSubtitlesOverlayEnabled(false)
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()

	// Broadcast before SSE client connects to verify replay-on-connect.
	srv.BroadcastPluginEvent("com.example.dj", "now_playing", `{"title":"Before Connect"}`)

	base := "http://" + srv.Addr()

	// 1. /overlay, /overlay/preview, and /overlay/assets/sdk.js are available; /overlay/designer requires opt-in.
	desDisabledResp, err := http.Get(base + "/overlay/designer")
	require.NoError(t, err)
	_ = desDisabledResp.Body.Close()
	require.Equal(t, http.StatusNotFound, desDisabledResp.StatusCode)

	srv.SetOverlayDesignerEnabled(true)
	for _, route := range []string{"/overlay", "/overlay/preview", "/overlay/designer", "/overlay/assets/sdk.js"} {
		resp, err := http.Get(base + route)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "route=%s", route)
		switch route {
		case "/overlay/assets/sdk.js":
			require.Contains(t, string(body), "TownCrierOverlay")
		case "/overlay":
			require.Contains(t, string(body), "plugin-widget-frame")
		case "/overlay/preview":
			require.Contains(t, string(body), "unifiedPreviewFrame")
			require.Contains(t, string(body), `data-bg="checker"`)
		case "/overlay/designer":
			require.Contains(t, string(body), "controlsPluginWidget")
			require.Contains(t, string(body), "pluginPreviewFrame")
		}
	}

	// 2. /api/overlay/style returns plugin_widgets and resolved host_theme.
	styleResp, err := http.Get(base + "/api/overlay/style")
	require.NoError(t, err)
	var styleMeta OverlayStyleConfig
	require.NoError(t, json.NewDecoder(styleResp.Body).Decode(&styleMeta))
	_ = styleResp.Body.Close()
	require.Len(t, styleMeta.PluginWidgets, 1)
	require.Equal(t, "plugin:com.example.dj:now_playing", styleMeta.PluginWidgets[0].Key)
	require.Equal(t, "#22D3EE", styleMeta.HostTheme["--tc-accent"])
	require.Equal(t, "16px", styleMeta.HostTheme["--tc-radius"])

	// 3. /plugins/{uuid}/state & /plugins/{uuid}/widget-style return cached events + style.
	stateResp, err := http.Get(base + "/plugins/com.example.dj/state")
	require.NoError(t, err)
	var stateBody struct {
		Events map[string]json.RawMessage `json:"events"`
	}
	require.NoError(t, json.NewDecoder(stateResp.Body).Decode(&stateBody))
	_ = stateResp.Body.Close()
	require.Contains(t, string(stateBody.Events["now_playing"]), "Before Connect")

	wsResp, err := http.Get(base + "/plugins/com.example.dj/widget-style?widget=now_playing")
	require.NoError(t, err)
	var wsEv PluginOverlayStyleEvent
	require.NoError(t, json.NewDecoder(wsResp.Body).Decode(&wsEv))
	_ = wsResp.Body.Close()
	require.Equal(t, "#A855F7", wsEv.Style.Values["accent_color"])
	require.True(t, wsEv.Style.UseHostTheme)

	// 4. SSE /plugins/{uuid}/events?widget=now_playing replays cached event AND initial style,
	// then streams live style updates posted via /api/overlay/style target="plugin_widget".
	sseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, base+"/plugins/com.example.dj/events?widget=now_playing", nil)
	require.NoError(t, err)
	sseResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = sseResp.Body.Close() }()

	reader := bufio.NewReader(sseResp.Body)
	var replayBuf strings.Builder
	for range 12 {
		l, rErr := reader.ReadString('\n')
		require.NoError(t, rErr)
		replayBuf.WriteString(l)
		if strings.Contains(replayBuf.String(), "Before Connect") && strings.Contains(replayBuf.String(), "#A855F7") {
			break
		}
	}
	require.Contains(t, replayBuf.String(), "Before Connect")
	require.Contains(t, replayBuf.String(), "event: style")
	require.Contains(t, replayBuf.String(), "#A855F7")

	postPayload := map[string]any{
		"target":      "plugin_widget",
		"plugin_uuid": "com.example.dj",
		"widget_id":   "now_playing",
		"plugin_style": map[string]any{
			"values":            map[string]any{"accent_color": "#10B981"},
			"custom_css":        ".card { opacity: 0.75; }",
			"use_host_theme":    false,
			"hide_card_borders": true,
		},
	}
	rawPost, err := json.Marshal(postPayload)
	require.NoError(t, err)
	postResp, err := http.Post(base+"/api/overlay/style", "application/json", bytes.NewReader(rawPost))
	require.NoError(t, err)
	_ = postResp.Body.Close()
	require.Equal(t, http.StatusOK, postResp.StatusCode)
	savedPluginStyle := ctrl.GetPluginOverlayStyle("com.example.dj", "now_playing")
	require.Equal(t, "#10B981", savedPluginStyle.Values["accent_color"])
	require.True(t, savedPluginStyle.HideCardBorders)

	var liveBuf strings.Builder
	for range 8 {
		l, rErr := reader.ReadString('\n')
		require.NoError(t, rErr)
		liveBuf.WriteString(l)
		if strings.Contains(liveBuf.String(), "#10B981") {
			break
		}
	}
	require.Contains(t, liveBuf.String(), "event: style")
	require.Contains(t, liveBuf.String(), "#10B981")
	require.Contains(t, liveBuf.String(), `"hide_card_borders":true`)

	sdkResp, err := http.Get(base + "/overlay/assets/sdk.js")
	require.NoError(t, err)
	sdkBody, _ := io.ReadAll(sdkResp.Body)
	_ = sdkResp.Body.Close()
	require.Equal(t, http.StatusOK, sdkResp.StatusCode)
	require.Contains(t, string(sdkBody), "tc-plugin-border-override")

	// 5. Clearing widgets reverts /overlay to 404 when built-in overlays remain off.
	ctrl.widgets = nil
	res404, err := http.Get(base + "/overlay")
	require.NoError(t, err)
	_ = res404.Body.Close()
	require.Equal(t, http.StatusNotFound, res404.StatusCode)
}

func TestOverlayModeStrictRouteGating(t *testing.T) {
	ctrl := &mockPluginOverlayController{
		assets: map[string]struct {
			ct   string
			body []byte
		}{
			"com.example.dj:index.html": {ct: "text/html; charset=utf-8", body: []byte("<html><body>deck</body></html>")},
			"com.example.dj:app.js":     {ct: "application/javascript", body: []byte("console.log('ok');")},
		},
		widgets: []PluginOverlayWidget{
			{
				Key:        "plugin:com.example.dj:deck",
				PluginUUID: "com.example.dj",
				WidgetID:   "deck",
				EntryAsset: "index.html",
			},
		},
	}

	srv := NewServer(ctrl)
	srv.SetFeatures(false, true, true)
	srv.SetSubtitlesOverlayEnabled(true)
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	getStatus := func(path string) int {
		resp, err := client.Get(baseURL + path)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// Unified mode: /overlay + unified preview + embedded plugin assets allowed; individual HTML routes return 404.
	srv.SetOverlayMode("unified")
	require.Equal(t, http.StatusOK, getStatus("/overlay"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/preview"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/preview?target=unified"))
	require.Equal(t, http.StatusOK, getStatus("/plugins/com.example.dj/overlay?embedded=1"))
	require.Equal(t, http.StatusOK, getStatus("/plugins/com.example.dj/overlay/app.js"))
	require.Equal(t, http.StatusNotFound, getStatus("/overlay/tts"))
	require.Equal(t, http.StatusNotFound, getStatus("/overlay/chat"))
	require.Equal(t, http.StatusNotFound, getStatus("/overlay/subtitles"))
	require.Equal(t, http.StatusNotFound, getStatus("/overlay/preview?target=chat"))
	require.Equal(t, http.StatusNotFound, getStatus("/plugins/com.example.dj/overlay"))

	// Individual mode: individual HTML routes + per-target previews allowed; unified /overlay returns 404.
	srv.SetOverlayMode("individual")
	require.Equal(t, http.StatusNotFound, getStatus("/overlay"))
	require.Equal(t, http.StatusNotFound, getStatus("/overlay/preview"))
	require.Equal(t, http.StatusNotFound, getStatus("/overlay/preview?target=unified"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/tts"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/chat"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/subtitles"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/preview?target=tts"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/preview?target=chat"))
	require.Equal(t, http.StatusOK, getStatus("/overlay/preview?target=subtitles"))
	require.Equal(t, http.StatusOK, getStatus("/plugins/com.example.dj/overlay"))
}

type mockPluginActionMediaController struct {
	*mockPluginOverlayController
	gotWidgetID  string
	gotActionKey string
	gotValues    map[string]any
	mediaData    map[string]struct {
		ct   string
		data []byte
	}
}

func (m *mockPluginActionMediaController) InvokePluginOverlayAction(_ context.Context, _, widgetID, actionKey string, values map[string]any) error {
	m.gotWidgetID = widgetID
	m.gotActionKey = actionKey
	m.gotValues = values
	return nil
}

func (m *mockPluginActionMediaController) SavePluginOverlayMedia(pluginUUID, widgetID, fieldKey, filename string, data []byte) (string, error) {
	if strings.HasSuffix(strings.ToLower(filename), ".exe") {
		return "", io.ErrUnexpectedEOF
	}
	if m.mediaData == nil {
		m.mediaData = make(map[string]struct {
			ct   string
			data []byte
		})
	}
	ct := "image/png"
	if strings.HasSuffix(strings.ToLower(filename), ".svg") {
		ct = "image/svg+xml; charset=utf-8"
	}
	m.mediaData[pluginUUID+"/"+widgetID+"/"+fieldKey] = struct {
		ct   string
		data []byte
	}{ct: ct, data: data}
	return "/plugins/" + pluginUUID + "/media/" + widgetID + "/" + fieldKey + "?v=test", nil
}

func (m *mockPluginActionMediaController) GetPluginOverlayMedia(pluginUUID, widgetID, fieldKey string) (string, []byte, bool, error) {
	item, ok := m.mediaData[pluginUUID+"/"+widgetID+"/"+fieldKey]
	if !ok {
		return "", nil, false, nil
	}
	return item.ct, item.data, true, nil
}

func (m *mockPluginActionMediaController) DeletePluginOverlayMedia(pluginUUID, widgetID, fieldKey string) error {
	delete(m.mediaData, pluginUUID+"/"+widgetID+"/"+fieldKey)
	return nil
}

func TestPluginOverlayActionMediaClearReloadAndTargetedStyle(t *testing.T) {
	ctrl := &mockPluginActionMediaController{
		mockPluginOverlayController: &mockPluginOverlayController{},
	}
	srv := NewServer(ctrl)
	srv.SetFeatures(false, true, false)
	srv.SetOverlayDesignerEnabled(true)
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()

	base := "http://" + srv.Addr()

	// 1. ClearPluginEvents wipes cached payloads for target plugin only.
	srv.BroadcastPluginEvent("com.example.a", "state", `{"v":1}`)
	srv.BroadcastPluginEvent("com.example.b", "state", `{"v":2}`)
	srv.ClearPluginEvents("com.example.a")
	require.Empty(t, srv.snapshotPluginEvents("com.example.a"))
	require.Len(t, srv.snapshotPluginEvents("com.example.b"), 1)

	// 2. POST /plugins/<uuid>/action routes to InvokePluginOverlayAction.
	actResp, err := http.Post(base+"/plugins/com.example.jar/action", "application/json",
		strings.NewReader(`{"widget_id":"jar","action_key":"redrop","values":{"gravity":2.5}}`))
	require.NoError(t, err)
	_ = actResp.Body.Close()
	require.Equal(t, http.StatusOK, actResp.StatusCode)
	require.Equal(t, "jar", ctrl.gotWidgetID)
	require.Equal(t, "redrop", ctrl.gotActionKey)
	require.Equal(t, 2.5, ctrl.gotValues["gravity"])

	// 3. POST/GET/DELETE /plugins/<uuid>/media handles SVG upload with strict CSP + nosniff.
	uploadBody := `{"widget_id":"jar","field_key":"custom_cup","filename":"cup.svg","data_base64":"PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciPjwvc3ZnPg=="}`
	upResp, err := http.Post(base+"/plugins/com.example.jar/media", "application/json", strings.NewReader(uploadBody))
	require.NoError(t, err)
	var upOut struct {
		URL string `json:"url"`
	}
	require.NoError(t, json.NewDecoder(upResp.Body).Decode(&upOut))
	_ = upResp.Body.Close()
	require.Equal(t, http.StatusOK, upResp.StatusCode)
	require.Equal(t, "/plugins/com.example.jar/media/jar/custom_cup?v=test", upOut.URL)

	getResp, err := http.Get(base + upOut.URL)
	require.NoError(t, err)
	gotSVG, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	require.Equal(t, http.StatusOK, getResp.StatusCode)
	require.Equal(t, "nosniff", getResp.Header.Get("X-Content-Type-Options"))
	require.Contains(t, getResp.Header.Get("Content-Security-Policy"), "default-src 'none'")
	require.Contains(t, string(gotSVG), "<svg")

	delReq, err := http.NewRequest(http.MethodDelete, base+"/plugins/com.example.jar/media/jar/custom_cup", nil)
	require.NoError(t, err)
	delResp, err := http.DefaultClient.Do(delReq)
	require.NoError(t, err)
	_ = delResp.Body.Close()
	require.Equal(t, http.StatusOK, delResp.StatusCode)

	getAfterDel, err := http.Get(base + "/plugins/com.example.jar/media/jar/custom_cup")
	require.NoError(t, err)
	_ = getAfterDel.Body.Close()
	require.Equal(t, http.StatusNotFound, getAfterDel.StatusCode)

	// 4. BroadcastPluginReloaded delivers plugin_reloaded event on /plugins/<uuid>/events.
	sseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, base+"/plugins/com.example.jar/events", nil)
	require.NoError(t, err)
	sseResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = sseResp.Body.Close() }()
	reader := bufio.NewReader(sseResp.Body)
	_, _ = reader.ReadString('\n')
	_, _ = reader.ReadString('\n')

	srv.BroadcastPluginReloaded("com.example.jar", 99)
	var sseBuf strings.Builder
	for range 4 {
		line, rErr := reader.ReadString('\n')
		require.NoError(t, rErr)
		sseBuf.WriteString(line)
		if strings.Contains(sseBuf.String(), "99") {
			break
		}
	}
	require.Contains(t, sseBuf.String(), "event: plugin_reloaded")
	require.Contains(t, sseBuf.String(), `"generation":99`)

	// 5. POST /api/overlay/style with target="plugin_widget" emits plugin_style WITHOUT global reload.
	evCh := make(chan OverlayStreamEvent, 8)
	subID := srv.addOverlayStreamChan(evCh)
	defer srv.removeOverlayStreamChan(subID)

	postBody := bytes.NewBufferString(`{"target":"plugin_widget","plugin_uuid":"com.example.jar","widget_id":"jar","plugin_style":{"values":{"gravity":2.1}}}`)
	stResp, err := http.Post(base+"/api/overlay/style", "application/json", postBody)
	require.NoError(t, err)
	_ = stResp.Body.Close()
	require.Equal(t, http.StatusOK, stResp.StatusCode)

	var gotKinds []string
	deadline := time.After(150 * time.Millisecond)
drain:
	for {
		select {
		case ev := <-evCh:
			gotKinds = append(gotKinds, ev.Kind)
		case <-deadline:
			break drain
		}
	}
	require.Equal(t, []string{"plugin_style"}, gotKinds)
}

func TestPluginOverlayCookieAuthAndFullQueueReload(t *testing.T) {
	t.Parallel()

	ctrl := &mockPluginActionMediaController{
		mockPluginOverlayController: &mockPluginOverlayController{},
		mediaData: map[string]struct {
			ct   string
			data []byte
		}{
			"com.example.jar/jar/cup": {
				ct:   "image/png",
				data: []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a},
			},
		},
	}
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	require.NoError(t, srv.Start("127.0.0.1", 0, "secret-tok"))
	defer func() { _ = srv.Stop() }()
	base := "http://" + srv.Addr()
	mediaURL := base + "/plugins/com.example.jar/media/jar/cup"

	// 1. Without token or cookie -> 401.
	resp, err := http.Get(mediaURL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// 2. Loading overlay with ?token= sets per-client AES-256-GCM encrypted HttpOnly SameSite=Strict cookie.
	initResp, err := http.Get(base + "/plugins/com.example.jar/widget-style?widget=jar&token=secret-tok")
	require.NoError(t, err)
	_ = initResp.Body.Close()
	require.Equal(t, http.StatusOK, initResp.StatusCode)
	var authCookie *http.Cookie
	for _, c := range initResp.Cookies() {
		if c.Name == overlayAuthCookieName {
			authCookie = c
			break
		}
	}
	require.NotNil(t, authCookie, "expected tc_overlay_auth cookie to be set")
	require.True(t, authCookie.HttpOnly)
	require.Equal(t, http.SameSiteStrictMode, authCookie.SameSite)
	require.Equal(t, "/", authCookie.Path)
	require.NotEqual(t, "secret-tok", authCookie.Value)

	// A second client load mints a distinct ciphertext (unique per-client CID + random GCM nonce).
	initResp2, err := http.Get(base + "/plugins/com.example.jar/widget-style?widget=jar&token=secret-tok")
	require.NoError(t, err)
	_ = initResp2.Body.Close()
	var authCookie2 *http.Cookie
	for _, c := range initResp2.Cookies() {
		if c.Name == overlayAuthCookieName {
			authCookie2 = c
			break
		}
	}
	require.NotNil(t, authCookie2)
	require.NotEqual(t, authCookie.Value, authCookie2.Value, "each client must receive a distinct encrypted cookie")

	// 2b. Overlay cookie is rejected on control API endpoints and mutating designer endpoints.
	for _, path := range []string{"/api/panic", "/api/mode", "/api/bot/run"} {
		ctrlReq, err := http.NewRequest(http.MethodPost, base+path, nil)
		require.NoError(t, err)
		ctrlReq.AddCookie(authCookie)
		ctrlResp, err := http.DefaultClient.Do(ctrlReq)
		require.NoError(t, err)
		_ = ctrlResp.Body.Close()
		require.Equal(t, http.StatusForbidden, ctrlResp.StatusCode, "overlay cookie must not authorize %s", path)
	}
	styleWriteReq, err := http.NewRequest(http.MethodPost, base+"/api/overlay/style", strings.NewReader(`{}`))
	require.NoError(t, err)
	styleWriteReq.AddCookie(authCookie)
	styleWriteResp, err := http.DefaultClient.Do(styleWriteReq)
	require.NoError(t, err)
	_ = styleWriteResp.Body.Close()
	require.Equal(t, http.StatusForbidden, styleWriteResp.StatusCode, "overlay cookie must not save style")

	actionWriteReq, err := http.NewRequest(http.MethodPost, base+"/plugins/com.example.jar/action", strings.NewReader(`{}`))
	require.NoError(t, err)
	actionWriteReq.AddCookie(authCookie)
	actionWriteResp, err := http.DefaultClient.Do(actionWriteReq)
	require.NoError(t, err)
	_ = actionWriteResp.Body.Close()
	require.Equal(t, http.StatusForbidden, actionWriteResp.StatusCode, "overlay cookie must not run plugin designer action")

	// Overlay cookie permits read-only /api/overlay/style GET and read-only /ws.
	styleReadReq, err := http.NewRequest(http.MethodGet, base+"/api/overlay/style", nil)
	require.NoError(t, err)
	styleReadReq.AddCookie(authCookie)
	styleReadResp, err := http.DefaultClient.Do(styleReadReq)
	require.NoError(t, err)
	_ = styleReadResp.Body.Close()
	require.Equal(t, http.StatusOK, styleReadResp.StatusCode)

	wsCfg, err := websocket.NewConfig("ws://"+srv.Addr()+"/ws", "http://"+srv.Addr())
	require.NoError(t, err)
	wsCfg.Header.Set("Cookie", authCookie.Name+"="+authCookie.Value)
	wsConn, err := websocket.DialConfig(wsCfg)
	require.NoError(t, err)
	defer func() { _ = wsConn.Close() }()
	// Consume initial StateSnapshot.
	var initMsg string
	require.NoError(t, websocket.Message.Receive(wsConn, &initMsg))
	// Mutating command must be rejected on cookie-authenticated overlay WS.
	require.NoError(t, websocket.Message.Send(wsConn, `{"action":"panic"}`))
	var cmdResp controlv1.ServerEnvelope
	var cmdRaw string
	require.NoError(t, websocket.Message.Receive(wsConn, &cmdRaw))
	require.NoError(t, json.Unmarshal([]byte(cmdRaw), &cmdResp))
	require.False(t, cmdResp.GetOk())
	require.Contains(t, cmdResp.GetError(), "read-only")

	// 2c. Designer cookie allows POST /api/overlay/style, is not downgraded by /overlay/preview?token=,
	// and is still forbidden on control API endpoints.
	srv.SetOverlayDesignerEnabled(true)
	desInitResp, err := http.Get(base + "/overlay/designer?token=secret-tok")
	require.NoError(t, err)
	_ = desInitResp.Body.Close()
	require.Equal(t, http.StatusOK, desInitResp.StatusCode)
	var designerCookie *http.Cookie
	for _, c := range desInitResp.Cookies() {
		if c.Name == overlayAuthCookieName {
			designerCookie = c
			break
		}
	}
	require.NotNil(t, designerCookie)

	// Opening /overlay/preview?token= with an existing designer cookie must not emit a downgraded cookie.
	prevReq, err := http.NewRequest(http.MethodGet, base+"/overlay/preview?token=secret-tok", nil)
	require.NoError(t, err)
	prevReq.AddCookie(designerCookie)
	prevResp, err := http.DefaultClient.Do(prevReq)
	require.NoError(t, err)
	_ = prevResp.Body.Close()
	require.Empty(t, prevResp.Cookies(), "preview load must not downgrade designer cookie")

	desWriteReq, err := http.NewRequest(http.MethodPost, base+"/api/overlay/style", strings.NewReader(`{"style_json":"{}"}`))
	require.NoError(t, err)
	desWriteReq.Header.Set("Content-Type", "application/json")
	desWriteReq.AddCookie(designerCookie)
	desWriteResp, err := http.DefaultClient.Do(desWriteReq)
	require.NoError(t, err)
	_ = desWriteResp.Body.Close()
	require.Equal(t, http.StatusOK, desWriteResp.StatusCode)

	desCtrlReq, err := http.NewRequest(http.MethodPost, base+"/api/panic", nil)
	require.NoError(t, err)
	desCtrlReq.AddCookie(designerCookie)
	desCtrlResp, err := http.DefaultClient.Do(desCtrlReq)
	require.NoError(t, err)
	_ = desCtrlResp.Body.Close()
	require.Equal(t, http.StatusForbidden, desCtrlResp.StatusCode)

	// 2d. First-party overlay assets must not append token= to sub-requests.
	// unified.html, designer.html, and preview.html pass only per-plugin plugin_token to sandboxed plugin iframes.
	for _, name := range []string{"emotes.js", "chat.html", "tts.html", "subtitles.html"} {
		data, err := overlayAssetsFS.ReadFile("overlays/" + name)
		require.NoError(t, err, "read embedded %s", name)
		content := string(data)
		require.NotContains(t, content, "token=", "overlay %s should rely on HttpOnly cookie instead of token=", name)
		require.NotContains(t, content, "q.set('token'", "overlay %s should rely on HttpOnly cookie instead of q.set('token')", name)
	}
	for _, name := range []string{"unified.html", "designer.html", "preview.html"} {
		data, err := overlayAssetsFS.ReadFile("overlays/" + name)
		require.NoError(t, err, "read embedded %s", name)
		content := string(data)
		require.NotContains(t, content, "params.get('token')", "overlay %s should rely on HttpOnly cookie instead of reading token", name)
		require.NotContains(t, content, "q.set('token'", "overlay %s should not forward master token to sub-requests", name)
	}
	sdkData, err := overlayAssetsFS.ReadFile("overlays/sdk.js")
	require.NoError(t, err)
	require.NotContains(t, string(sdkData), "params.get('token')", "sdk.js must never read or forward general token=")
	require.NotContains(t, string(sdkData), "q.set('token'", "sdk.js should use plugin_token instead of token")

	// 3. Subsequent media fetch with cookie only (no ?token=) -> 200.
	cookieReq, err := http.NewRequest(http.MethodGet, mediaURL, nil)
	require.NoError(t, err)
	cookieReq.AddCookie(authCookie)
	cookieResp, err := http.DefaultClient.Do(cookieReq)
	require.NoError(t, err)
	body, _ := io.ReadAll(cookieResp.Body)
	_ = cookieResp.Body.Close()
	require.Equal(t, http.StatusOK, cookieResp.StatusCode)
	require.Equal(t, []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, body)

	// 4. Cross-origin Origin or Sec-Fetch-Site: cross-site with cookie -> 401.
	evilOriginReq, err := http.NewRequest(http.MethodGet, mediaURL, nil)
	require.NoError(t, err)
	evilOriginReq.AddCookie(authCookie)
	evilOriginReq.Header.Set("Origin", "https://evil.example")
	evilOriginResp, err := http.DefaultClient.Do(evilOriginReq)
	require.NoError(t, err)
	_ = evilOriginResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, evilOriginResp.StatusCode)

	crossSiteReq, err := http.NewRequest(http.MethodGet, mediaURL, nil)
	require.NoError(t, err)
	crossSiteReq.AddCookie(authCookie)
	crossSiteReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossSiteResp, err := http.DefaultClient.Do(crossSiteReq)
	require.NoError(t, err)
	_ = crossSiteResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, crossSiteResp.StatusCode)

	// 5. Rotating auth token invalidates the existing cookie (including clear + re-enable with original token).
	srv.SetAuthToken("rotated-tok")
	staleReq, err := http.NewRequest(http.MethodGet, mediaURL, nil)
	require.NoError(t, err)
	staleReq.AddCookie(authCookie)
	staleResp, err := http.DefaultClient.Do(staleReq)
	require.NoError(t, err)
	_ = staleResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, staleResp.StatusCode)

	srv.SetAuthToken("")
	srv.SetAuthToken("secret-tok")
	reusedReq, err := http.NewRequest(http.MethodGet, mediaURL, nil)
	require.NoError(t, err)
	reusedReq.AddCookie(authCookie)
	reusedResp, err := http.DefaultClient.Do(reusedReq)
	require.NoError(t, err)
	_ = reusedResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, reusedResp.StatusCode)

	// 6. Full 64-slot queue must NOT drop plugin_reloaded (coalesced via reloadNotify).
	evCh := make(chan OverlayStreamEvent, 64)
	subID, sub := srv.addPluginOverlaySubscriber(evCh, "com.example.jar")
	defer srv.removeOverlayStreamChan(subID)
	for i := range 64 {
		evCh <- OverlayStreamEvent{Kind: "plugin", Plugin: &PluginOverlayEvent{PluginUUID: "com.example.jar", EventName: fmt.Sprintf("e%d", i)}}
	}
	srv.BroadcastPluginReloaded("com.example.jar", 42)
	select {
	case <-sub.reloadNotify:
		pending := sub.takePendingReloads()
		require.Equal(t, uint64(42), pending["com.example.jar"])
	case <-time.After(time.Second):
		t.Fatal("expected reloadNotify when subscriber channel is full")
	}

	// Unrelated plugin broadcasts must not enqueue on this plugin's subscriber.
	drained := 0
	for range 64 {
		<-evCh
		drained++
	}
	require.Equal(t, 64, drained)
	srv.BroadcastPluginEvent("com.example.other", "tick", `{"x":1}`)
	select {
	case ev := <-evCh:
		t.Fatalf("unexpected event from unrelated plugin: %+v", ev)
	default:
	}
}

func TestSetAuthTokenDisconnectsActiveSSEAndWS(t *testing.T) {
	t.Parallel()

	ctrl := &mockPluginOverlayController{}
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	srv.SetFeatures(true, true, true)
	srv.SetSubtitlesOverlayEnabled(true)
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()
	base := "http://" + srv.Addr()

	// Connect two SSE streams and a /ws client while auth is disabled.
	sseEndpoints := []string{
		"/api/overlay/events",
		"/api/overlay/subtitles/stream",
		"/plugins/com.example.jar/events",
	}
	sseDone := make([]chan error, len(sseEndpoints))
	for i, ep := range sseEndpoints {
		resp, err := http.Get(base + ep)
		require.NoError(t, err, "connect %s", ep)
		require.Equal(t, http.StatusOK, resp.StatusCode, "status %s", ep)
		br := bufio.NewReader(resp.Body)
		line, err := br.ReadString('\n')
		require.NoError(t, err, "initial comment %s", ep)
		require.Contains(t, line, ": connected")
		doneCh := make(chan error, 1)
		sseDone[i] = doneCh
		go func(body io.ReadCloser, r *bufio.Reader, ch chan error) {
			defer func() { _ = body.Close() }()
			for {
				_, readErr := r.ReadString('\n')
				if readErr != nil {
					ch <- readErr
					return
				}
			}
		}(resp.Body, br, doneCh)
	}

	wsConn, err := websocket.Dial("ws://"+srv.Addr()+"/ws", "", "http://"+srv.Addr())
	require.NoError(t, err)
	defer func() { _ = wsConn.Close() }()
	var initMsg string
	require.NoError(t, websocket.Message.Receive(wsConn, &initMsg))
	wsDone := make(chan error, 1)
	go func() {
		var msg string
		wsDone <- websocket.Message.Receive(wsConn, &msg)
	}()

	// Enable auth token — all open SSE streams and /ws clients must disconnect promptly.
	srv.SetAuthToken("new-secret")

	for i, ep := range sseEndpoints {
		select {
		case readErr := <-sseDone[i]:
			require.Error(t, readErr, "expected SSE %s to close after SetAuthToken", ep)
		case <-time.After(2 * time.Second):
			t.Fatalf("SSE %s stayed open after SetAuthToken", ep)
		}
		retryResp, retryErr := http.Get(base + ep)
		require.NoError(t, retryErr)
		_ = retryResp.Body.Close()
		require.Equal(t, http.StatusUnauthorized, retryResp.StatusCode, "expected 401 on reconnect to %s", ep)
	}

	select {
	case wsErr := <-wsDone:
		require.Error(t, wsErr, "expected /ws connection to close after SetAuthToken")
	case <-time.After(2 * time.Second):
		t.Fatal("/ws connection stayed open after SetAuthToken")
	}
}

func TestWildcardCookieAuthAllowsSameOriginLANAndRejectsCrossOrigin(t *testing.T) {
	srv := NewServer(newMockController())
	srv.SetOverlayMode("individual")
	srv.SetFeatures(true, true, true)
	if err := srv.Start("0.0.0.0", 0, "lan-secret"); err != nil {
		t.Fatalf("Start wildcard server failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	_, portStr, err := net.SplitHostPort(srv.Addr())
	require.NoError(t, err)
	localURL := "http://127.0.0.1:" + portStr

	initResp, err := http.Get(localURL + "/overlay/designer?token=lan-secret")
	require.NoError(t, err)
	var authCookie *http.Cookie
	for _, c := range initResp.Cookies() {
		if c.Name == overlayAuthCookieName {
			authCookie = c
		}
	}
	_ = initResp.Body.Close()
	require.NotNil(t, authCookie)

	lanHost := "192.168.1.50:" + portStr
	// Same-origin LAN Origin matching r.Host should be allowed on cookie auth.
	sameReq, err := http.NewRequest(http.MethodGet, localURL+"/api/overlay/style", nil)
	require.NoError(t, err)
	sameReq.Host = lanHost
	sameReq.Header.Set("Origin", "http://"+lanHost)
	sameReq.AddCookie(authCookie)
	sameResp, err := http.DefaultClient.Do(sameReq)
	require.NoError(t, err)
	_ = sameResp.Body.Close()
	require.Equal(t, http.StatusOK, sameResp.StatusCode)

	// Cross-origin Origin that does NOT match r.Host must remain rejected.
	evilReq, err := http.NewRequest(http.MethodGet, localURL+"/api/overlay/style", nil)
	require.NoError(t, err)
	evilReq.Host = lanHost
	evilReq.Header.Set("Origin", "https://evil.example")
	evilReq.AddCookie(authCookie)
	evilResp, err := http.DefaultClient.Do(evilReq)
	require.NoError(t, err)
	_ = evilResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, evilResp.StatusCode)

	// Request-bound SSE authEpochChan in context is returned instead of latest server epoch.
	oldEpoch := make(chan struct{})
	close(oldEpoch)
	reqWithEpoch, err := http.NewRequest(http.MethodGet, localURL+"/api/overlay/events", nil)
	require.NoError(t, err)
	reqWithEpoch = reqWithEpoch.WithContext(context.WithValue(reqWithEpoch.Context(), authEpochContextKey{}, (<-chan struct{})(oldEpoch)))
	select {
	case <-srv.requestAuthEpochChan(reqWithEpoch):
	default:
		t.Fatal("expected requestAuthEpochChan to return closed request-bound epoch")
	}

	// Minted cookie carries positive MaxAge, and openOverlayCookie rejects expired or future IAT.
	require.Equal(t, int(designerCookieMaxAge.Seconds()), authCookie.MaxAge)
	var testKey [32]byte
	makeCookie := func(scope cookieAuthScope, iat int64) string {
		payload, mErr := json.Marshal(overlayCookiePayload{CID: "cid-1", Scope: scope, IAT: iat})
		require.NoError(t, mErr)
		key := deriveOverlayCookieKey(testKey, "lan-secret")
		block, cErr := aes.NewCipher(key[:])
		require.NoError(t, cErr)
		aead, gErr := cipher.NewGCM(block)
		require.NoError(t, gErr)
		nonce := make([]byte, aead.NonceSize())
		sealed := aead.Seal(nonce, nonce, payload, nil)
		return base64.RawURLEncoding.EncodeToString(sealed)
	}
	srv.mu.Lock()
	srv.cookieKey = testKey
	srv.mu.Unlock()
	_, okValid := srv.openOverlayCookie(testKey, "lan-secret", makeCookie(cookieScopeDesigner, time.Now().Unix()))
	require.True(t, okValid)
	_, okExpDesigner := srv.openOverlayCookie(testKey, "lan-secret", makeCookie(cookieScopeDesigner, time.Now().Add(-designerCookieMaxAge-time.Minute).Unix()))
	require.False(t, okExpDesigner, "expired designer cookie must be rejected")
	_, okExpOverlay := srv.openOverlayCookie(testKey, "lan-secret", makeCookie(cookieScopeOverlay, time.Now().Add(-overlayCookieMaxAge-time.Minute).Unix()))
	require.False(t, okExpOverlay, "expired overlay cookie must be rejected")
	_, okFuture := srv.openOverlayCookie(testKey, "lan-secret", makeCookie(cookieScopeOverlay, time.Now().Add(time.Hour).Unix()))
	require.False(t, okFuture, "future-dated IAT cookie must be rejected")
}
