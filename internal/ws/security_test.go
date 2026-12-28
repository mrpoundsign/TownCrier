package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"
	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
)

type securityTestController struct {
	*mockPluginActionMediaController
	mu                 sync.Mutex
	spokeCount         int
	saveStyleCount     int
	saveMediaCount     int
	onListWidgetsBlock func()
	onSaveStyleBlock   func()
}

func (c *securityTestController) SpeakCustom(SpeakRequest) error {
	c.mu.Lock()
	c.spokeCount++
	c.mu.Unlock()
	return nil
}

func (c *securityTestController) SaveOverlayStyle(customCSS, styleJSON string) error {
	c.mu.Lock()
	c.saveStyleCount++
	hook := c.onSaveStyleBlock
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	return c.mockPluginActionMediaController.SaveOverlayStyle(customCSS, styleJSON)
}

func (c *securityTestController) SavePluginOverlayMedia(pluginUUID, widgetID, fieldKey, filename string, data []byte) (string, error) {
	c.mu.Lock()
	c.saveMediaCount++
	c.mu.Unlock()
	return c.mockPluginActionMediaController.SavePluginOverlayMedia(pluginUUID, widgetID, fieldKey, filename, data)
}

func (c *securityTestController) ListPluginOverlayWidgets() []PluginOverlayWidget {
	c.mu.Lock()
	hook := c.onListWidgetsBlock
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	return c.mockPluginActionMediaController.ListPluginOverlayWidgets()
}

func (c *securityTestController) ExecutePanicAction(controlv1.PanicAction) error { return nil }
func (c *securityTestController) ExecuteQueueAction(controlv1.QueueAction) error { return nil }
func (c *securityTestController) AdjustVolume(*float32, *float32) error          { return nil }
func (c *securityTestController) ListExternalActions() ExternalActionCatalog {
	return ExternalActionCatalog{}
}
func (c *securityTestController) RunExternalBotAction(string, map[string]string, bool) error {
	return nil
}
func (c *securityTestController) RunExternalPluginAction(context.Context, string, string, map[string]string) error {
	return nil
}

func TestSecurityOriginChecksAndTokenIsolation(t *testing.T) {
	t.Parallel()

	ctrl := &securityTestController{
		mockPluginActionMediaController: &mockPluginActionMediaController{
			mockPluginOverlayController: &mockPluginOverlayController{
				assets: map[string]struct {
					ct   string
					body []byte
				}{
					"com.example.a:index.html": {ct: "text/html; charset=utf-8", body: []byte("<html>A</html>")},
					"com.example.a:style.css":  {ct: "text/css; charset=utf-8", body: []byte("body{margin:0}")},
					"com.example.a:icon.svg":   {ct: "image/svg+xml", body: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
					"com.example.b:index.html": {ct: "text/html; charset=utf-8", body: []byte("<html>B</html>")},
				},
				widgets: []PluginOverlayWidget{
					{
						Key:        PluginWidgetLayoutKey("com.example.a", "w1"),
						PluginUUID: "com.example.a",
						WidgetID:   "w1",
						Name:       "Widget A",
						EntryAsset: "index.html",
					},
				},
			},
			mediaData: map[string]struct {
				ct   string
				data []byte
			}{
				"com.example.a/w1/icon": {
					ct:   "image/svg+xml; charset=utf-8",
					data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
				},
			},
		},
	}

	srv := NewServer(ctrl)
	srv.SetFeatures(true, true, true)
	srv.SetOverlayMode("individual")
	srv.SetOverlayDesignerEnabled(true)
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()

	base := "http://" + srv.Addr()
	wsURL := "ws://" + srv.Addr() + "/ws"
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. Unauthenticated Origin: null and file:// are rejected on Control API, /ws, and /debug/pprof/.
	for _, badOrigin := range []string{"null", "NULL", "file:///C:/evil.html"} {
		for _, path := range []string{"/api/status", "/debug/pprof/", "/overlay/tts"} {
			req, _ := http.NewRequest(http.MethodGet, base+path, nil)
			req.Header.Set("Origin", badOrigin)
			resp, err := client.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusForbidden, resp.StatusCode, "origin=%s path=%s", badOrigin, path)
		}

		if badOrigin == "null" || badOrigin == "NULL" {
			// golang.org/x/net/websocket rejects non-URI Origin values client-side, so issue a raw HTTP Upgrade request.
			upReq, _ := http.NewRequest(http.MethodGet, base+"/ws", nil)
			upReq.Header.Set("Origin", badOrigin)
			upReq.Header.Set("Connection", "Upgrade")
			upReq.Header.Set("Upgrade", "websocket")
			upReq.Header.Set("Sec-WebSocket-Version", "13")
			upReq.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			upResp, upErr := client.Do(upReq)
			require.NoError(t, upErr)
			_ = upResp.Body.Close()
			require.Equal(t, http.StatusForbidden, upResp.StatusCode, "ws upgrade origin=%s", badOrigin)
		} else {
			wsCfg, err := websocket.NewConfig(wsURL, badOrigin)
			require.NoError(t, err)
			if conn, dialErr := websocket.DialConfig(wsCfg); dialErr == nil {
				_ = conn.Close()
				t.Fatalf("expected /ws handshake with Origin %q to fail", badOrigin)
			}
		}
	}

	// 2. Without a master Auth Token, Origin: null on plugin GET routes still requires the ephemeral plugin_token.
	// Without a token -> 401; with ephemeral plugin_token -> 200 + ACAO: * without credentials; mutations -> 403.
	pluginNoTokReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/state", nil)
	pluginNoTokReq.Header.Set("Origin", "null")
	pluginNoTokResp, err := client.Do(pluginNoTokReq)
	require.NoError(t, err)
	_ = pluginNoTokResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, pluginNoTokResp.StatusCode)

	unauthStyleResp, err := client.Get(base + "/api/overlay/style")
	require.NoError(t, err)
	var unauthStyleCfg OverlayStyleConfig
	require.NoError(t, json.NewDecoder(unauthStyleResp.Body).Decode(&unauthStyleCfg))
	_ = unauthStyleResp.Body.Close()
	require.Equal(t, http.StatusOK, unauthStyleResp.StatusCode)
	require.Len(t, unauthStyleCfg.PluginWidgets, 1)
	ephemeralTok := unauthStyleCfg.PluginWidgets[0].PluginToken
	require.NotEmpty(t, ephemeralTok)

	pluginReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/state?plugin_token="+ephemeralTok, nil)
	pluginReq.Header.Set("Origin", "null")
	pluginResp, err := client.Do(pluginReq)
	require.NoError(t, err)
	_ = pluginResp.Body.Close()
	require.Equal(t, http.StatusOK, pluginResp.StatusCode)
	require.Equal(t, "*", pluginResp.Header.Get("Access-Control-Allow-Origin"))
	require.Empty(t, pluginResp.Header.Get("Access-Control-Allow-Credentials"))

	// Standalone plugin HTML navigation without master token 302-redirects to /t/<ephemeralTok>/overlay/index.html
	// so the sandboxed iframe works even when authentication is disabled.
	noRedirectClient := &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	standaloneResp, err := noRedirectClient.Get(base + "/plugins/com.example.a/overlay/index.html?widget=w1")
	require.NoError(t, err)
	_ = standaloneResp.Body.Close()
	require.Equal(t, http.StatusFound, standaloneResp.StatusCode)
	require.Equal(t, "no-referrer", standaloneResp.Header.Get("Referrer-Policy"))
	require.Equal(t, "/plugins/com.example.a/t/"+ephemeralTok+"/overlay/index.html?widget=w1", standaloneResp.Header.Get("Location"))

	// Invalid explicit ?plugin_token= and invalid /t/<tok>/ must fail closed even when no master token is set.
	badQueryReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/state?plugin_token=bogus", nil)
	badQueryResp, err := client.Do(badQueryReq)
	require.NoError(t, err)
	_ = badQueryResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, badQueryResp.StatusCode)

	badPathUnauthReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/t/bogus/overlay/index.html", nil)
	badPathUnauthResp, err := client.Do(badPathUnauthReq)
	require.NoError(t, err)
	_ = badPathUnauthResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, badPathUnauthResp.StatusCode)

	mutReq, _ := http.NewRequest(http.MethodPost, base+"/plugins/com.example.a/action", strings.NewReader(`{"widget_id":"w1","action_key":"go"}`))
	mutReq.Header.Set("Origin", "null")
	mutReq.Header.Set("Content-Type", "application/json")
	mutResp, err := client.Do(mutReq)
	require.NoError(t, err)
	_ = mutResp.Body.Close()
	require.Equal(t, http.StatusForbidden, mutResp.StatusCode)

	// 3. Configure master token and verify strict scope isolation.
	const master = "MasterControlSecret99"
	srv.SetAuthToken(master)
	overlayTok := DeriveOverlayToken(master)
	pluginATok := DerivePluginOverlayToken(master, "com.example.a")
	require.NotEmpty(t, overlayTok)
	require.NotEqual(t, master, overlayTok)
	require.NotEmpty(t, pluginATok)
	require.NotEqual(t, master, pluginATok)
	require.NotEqual(t, overlayTok, pluginATok)

	// /api/overlay/style returns per-plugin scoped token (never master).
	stResp, err := client.Get(base + "/api/overlay/style?token=" + overlayTok)
	require.NoError(t, err)
	var stCfg OverlayStyleConfig
	require.NoError(t, json.NewDecoder(stResp.Body).Decode(&stCfg))
	_ = stResp.Body.Close()
	require.Equal(t, http.StatusOK, stResp.StatusCode)
	require.Len(t, stCfg.PluginWidgets, 1)
	require.Equal(t, pluginATok, stCfg.PluginWidgets[0].PluginToken)

	// Grab overlay auth cookie from a read-only overlay route.
	var overlayCookie *http.Cookie
	for _, c := range stResp.Cookies() {
		if c.Name == overlayAuthCookieName {
			overlayCookie = c
		}
	}
	require.NotNil(t, overlayCookie)

	// Derived overlay token works on read-only overlay routes.
	for _, path := range []string{"/overlay/tts", "/api/overlay/style", "/api/overlay/chat", "/plugins/com.example.a/state"} {
		resp, err := client.Get(base + path + "?token=" + overlayTok)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "overlayTok GET %s", path)
	}

	// Authorization: Bearer <master> succeeds even when ?token=stale is present.
	staleQReq, _ := http.NewRequest(http.MethodGet, base+"/api/status?token=stale", nil)
	staleQReq.Header.Set("Authorization", "Bearer "+master)
	staleQResp, err := client.Do(staleQReq)
	require.NoError(t, err)
	_ = staleQResp.Body.Close()
	require.Equal(t, http.StatusOK, staleQResp.StatusCode)

	// Derived overlay token is rejected on Control API, /debug/pprof/, /overlay/designer, and mutations.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/status", ""},
		{http.MethodGet, "/api/actions", ""},
		{http.MethodGet, "/debug/pprof/", ""},
		{http.MethodGet, "/overlay/designer", ""},
		{http.MethodPost, "/api/speak", `{"text":"hi"}`},
		{http.MethodPost, "/api/bot/run", `{"action_id":"a"}`},
		{http.MethodPost, "/api/plugins/run", `{"plugin_uuid":"x","action_id":"y"}`},
		{http.MethodPost, "/api/overlay/style", `{}`},
		{http.MethodPost, "/plugins/com.example.a/action", `{"widget_id":"w1","action_key":"go"}`},
		{http.MethodPost, "/plugins/com.example.a/media", `{"widget_id":"w1","field_key":"icon","filename":"a.svg","data_base64":"PHN2Zz48L3N2Zz4="}`},
		{http.MethodDelete, "/plugins/com.example.a/media/w1/icon", ""},
	} {
		req, _ := http.NewRequest(tc.method, base+tc.path+"?token="+overlayTok, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "overlayTok %s %s", tc.method, tc.path)

		// Overlay cookie must also never authorize control/designer/pprof routes.
		// Scoped middleware returns 403 insufficient cookie scope; /debug/pprof/ ignores cookies entirely (401).
		cReq, _ := http.NewRequest(tc.method, base+tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			cReq.Header.Set("Content-Type", "application/json")
		}
		cReq.AddCookie(overlayCookie)
		cResp, err := client.Do(cReq)
		require.NoError(t, err)
		_ = cResp.Body.Close()
		wantCookieStatus := http.StatusForbidden
		if tc.path == "/debug/pprof/" {
			wantCookieStatus = http.StatusUnauthorized
		}
		require.Equal(t, wantCookieStatus, cResp.StatusCode, "overlayCookie %s %s", tc.method, tc.path)
	}

	// Path-capability routing /plugins/<uuid>/t/<pluginTok>/overlay/<asset> works with no cookie/query
	// and Origin: null (matching sandbox="allow-scripts" iframe relative subresource loads).
	for _, asset := range []string{"index.html", "style.css"} {
		capReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/t/"+pluginATok+"/overlay/"+asset, nil)
		capReq.Header.Set("Origin", "null")
		capResp, err := client.Do(capReq)
		require.NoError(t, err)
		_ = capResp.Body.Close()
		require.Equal(t, http.StatusOK, capResp.StatusCode, "path cap %s", asset)
		require.Equal(t, "*", capResp.Header.Get("Access-Control-Allow-Origin"))
		for _, c := range capResp.Cookies() {
			require.NotEqual(t, overlayAuthCookieName, c.Name, "path cap must not mint overlay cookie")
		}
	}
	// Wrong UUID, bad token (even with valid overlay cookie), and non-overlay route under /t/<tok>/ are rejected.
	for _, tc := range []struct {
		method     string
		path       string
		withCookie bool
		wantStatus int
	}{
		{http.MethodGet, "/plugins/com.example.b/t/" + pluginATok + "/overlay/index.html", false, http.StatusUnauthorized},
		{http.MethodGet, "/plugins/com.example.a/t/wrongtok/overlay/index.html", false, http.StatusUnauthorized},
		{http.MethodGet, "/plugins/com.example.a/t/wrongtok/overlay/index.html", true, http.StatusUnauthorized},
		{http.MethodPost, "/plugins/com.example.a/t/" + pluginATok + "/action", false, http.StatusNotFound},
	} {
		req, _ := http.NewRequest(tc.method, base+tc.path, nil)
		if tc.withCookie {
			req.AddCookie(overlayCookie)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, tc.wantStatus, resp.StatusCode, "%s %s cookie=%v", tc.method, tc.path, tc.withCookie)
	}

	// Plugin-scoped token works ONLY on its own plugin's read-only GET routes (via ?plugin_token= or ?token=)
	// and must NEVER mint a general tc_overlay_auth cookie (checked on both redirect and final response).
	for _, path := range []string{
		"/plugins/com.example.a/overlay/index.html",
		"/plugins/com.example.a/state",
		"/plugins/com.example.a/widget-style?widget=w1",
		"/plugins/com.example.a/media/w1/icon",
	} {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		target := base + path + sep + "plugin_token=" + pluginATok
		resp, err := noRedirectClient.Get(target)
		require.NoError(t, err)
		_ = resp.Body.Close()
		for _, c := range resp.Cookies() {
			require.NotEqual(t, overlayAuthCookieName, c.Name, "plugin_token must not mint general overlay cookie on %s", path)
		}
		if resp.StatusCode == http.StatusFound {
			loc := resp.Header.Get("Location")
			resp2, err := noRedirectClient.Get(base + loc)
			require.NoError(t, err)
			_ = resp2.Body.Close()
			require.Equal(t, http.StatusOK, resp2.StatusCode, "pluginATok redirected GET %s", loc)
			for _, c := range resp2.Cookies() {
				require.NotEqual(t, overlayAuthCookieName, c.Name, "plugin_token must not mint general overlay cookie on %s", loc)
			}
		} else {
			require.Equal(t, http.StatusOK, resp.StatusCode, "pluginATok GET %s", path)
		}
	}
	for _, path := range []string{
		"/plugins/com.example.b/state",
		"/plugins/com.example.b/overlay/index.html",
		"/api/overlay/chat",
		"/api/status",
	} {
		for _, param := range []string{"plugin_token", "token"} {
			resp, err := client.Get(base + path + "?" + param + "=" + pluginATok)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "pluginATok via %s must not access %s", param, path)
		}
	}

	// Plugin-scoped token must be rejected on /ws.
	pluginWSCfg, err := websocket.NewConfig(wsURL+"?token="+pluginATok, "http://127.0.0.1")
	require.NoError(t, err)
	if conn, dialErr := websocket.DialConfig(pluginWSCfg); dialErr == nil {
		_ = conn.Close()
		t.Fatal("expected /ws handshake with plugin-scoped token to fail")
	}

	// Legacy plugin HTML URL with ?token=<master> redirects to /t/<pluginATok>/overlay/index.html with token stripped.
	legacyHTMLResp, err := noRedirectClient.Get(base + "/plugins/com.example.a/overlay/index.html?widget=w1&token=" + master)
	require.NoError(t, err)
	_ = legacyHTMLResp.Body.Close()
	require.Equal(t, http.StatusFound, legacyHTMLResp.StatusCode)
	require.Equal(t, "no-referrer", legacyHTMLResp.Header.Get("Referrer-Policy"))
	legacyLoc := legacyHTMLResp.Header.Get("Location")
	require.Equal(t, "/plugins/com.example.a/t/"+pluginATok+"/overlay/index.html?widget=w1", legacyLoc)
	require.NotContains(t, legacyLoc, master)

	// Already-tokenized plugin HTML URL with extra ?token=<master> also redirects to strip the query param.
	dupHTMLResp, err := noRedirectClient.Get(base + "/plugins/com.example.a/t/" + pluginATok + "/overlay/index.html?widget=w1&token=" + master)
	require.NoError(t, err)
	_ = dupHTMLResp.Body.Close()
	require.Equal(t, http.StatusFound, dupHTMLResp.StatusCode)
	require.Equal(t, "/plugins/com.example.a/t/"+pluginATok+"/overlay/index.html?widget=w1", dupHTMLResp.Header.Get("Location"))
	require.NotContains(t, dupHTMLResp.Header.Get("Location"), master)

	// Master token must NOT be accepted via ?plugin_token=, and invalid ?plugin_token= fails closed
	// even with valid Bearer header, overlay cookie, or designer cookie.
	masterAsPluginResp, err := client.Get(base + "/plugins/com.example.a/state?plugin_token=" + master)
	require.NoError(t, err)
	_ = masterAsPluginResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, masterAsPluginResp.StatusCode)

	badPluginBearerReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/state?plugin_token=stale", nil)
	badPluginBearerReq.Header.Set("Authorization", "Bearer "+master)
	badPluginBearerResp, err := client.Do(badPluginBearerReq)
	require.NoError(t, err)
	_ = badPluginBearerResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, badPluginBearerResp.StatusCode)

	badPluginCookieReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/state?plugin_token=stale", nil)
	badPluginCookieReq.AddCookie(overlayCookie)
	badPluginCookieResp, err := client.Do(badPluginCookieReq)
	require.NoError(t, err)
	_ = badPluginCookieResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, badPluginCookieResp.StatusCode)

	desCookieResp, err := client.Get(base + "/overlay/designer?token=" + master)
	require.NoError(t, err)
	_ = desCookieResp.Body.Close()
	var designerCookie *http.Cookie
	for _, c := range desCookieResp.Cookies() {
		if c.Name == overlayAuthCookieName {
			designerCookie = c
		}
	}
	require.NotNil(t, designerCookie)
	badPluginDesReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/state?plugin_token=stale", nil)
	badPluginDesReq.AddCookie(designerCookie)
	badPluginDesResp, err := client.Do(badPluginDesReq)
	require.NoError(t, err)
	_ = badPluginDesResp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, badPluginDesResp.StatusCode)

	// Read-only /ws connection accepts get_state and rejects mutating commands (speak).
	roWSCfg, err := websocket.NewConfig(wsURL+"?token="+overlayTok, "http://127.0.0.1")
	require.NoError(t, err)
	roConn, err := websocket.DialConfig(roWSCfg)
	require.NoError(t, err)
	defer func() { _ = roConn.Close() }()

	var initMsg string
	require.NoError(t, websocket.Message.Receive(roConn, &initMsg))
	require.NoError(t, websocket.Message.Send(roConn, `{"request_id":"1","action":"get_state"}`))
	var stateResp string
	require.NoError(t, websocket.Message.Receive(roConn, &stateResp))
	require.Contains(t, stateResp, `"ok":true`)

	require.NoError(t, websocket.Message.Send(roConn, `{"request_id":"2","action":"speak","text":"hack"}`))
	var speakResp string
	require.NoError(t, websocket.Message.Receive(roConn, &speakResp))
	require.Contains(t, speakResp, `"ok":false`)
	ctrl.mu.Lock()
	require.Equal(t, 0, ctrl.spokeCount)
	ctrl.mu.Unlock()

	// 4. Plugin overlay assets and uploaded SVG media emit restrictive CSP and Referrer-Policy headers.
	htmlResp, err := client.Get(base + "/plugins/com.example.a/t/" + pluginATok + "/overlay/index.html")
	require.NoError(t, err)
	_ = htmlResp.Body.Close()
	require.Equal(t, http.StatusOK, htmlResp.StatusCode)
	require.Equal(t, "no-referrer", htmlResp.Header.Get("Referrer-Policy"))
	htmlCSP := htmlResp.Header.Get("Content-Security-Policy")
	require.Contains(t, htmlCSP, "sandbox allow-scripts")
	require.NotContains(t, htmlCSP, "allow-same-origin")
	require.Contains(t, htmlCSP, "default-src 'self' "+base+" data: blob:")
	require.Contains(t, htmlCSP, "connect-src 'self' "+base)
	require.Contains(t, htmlCSP, "frame-src 'none'; child-src 'none'")

	// Spoofed external Host header must NOT be echoed into plugin HTML CSP.
	spoofReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/t/"+pluginATok+"/overlay/index.html", nil)
	spoofReq.Host = "evil.example:8765"
	spoofResp, err := client.Do(spoofReq)
	require.NoError(t, err)
	_ = spoofResp.Body.Close()
	require.Equal(t, http.StatusOK, spoofResp.StatusCode)
	spoofCSP := spoofResp.Header.Get("Content-Security-Policy")
	require.NotContains(t, spoofCSP, "evil.example")
	require.Contains(t, spoofCSP, "default-src 'self' data: blob:")

	// Port-less Host header (effective port 80) must NOT widen CSP when bound to a non-80 port.
	portlessReq, _ := http.NewRequest(http.MethodGet, base+"/plugins/com.example.a/t/"+pluginATok+"/overlay/index.html", nil)
	portlessReq.Host = "127.0.0.1"
	portlessResp, err := client.Do(portlessReq)
	require.NoError(t, err)
	_ = portlessResp.Body.Close()
	require.Equal(t, http.StatusOK, portlessResp.StatusCode)
	portlessCSP := portlessResp.Header.Get("Content-Security-Policy")
	require.NotContains(t, portlessCSP, "http://127.0.0.1")
	require.Contains(t, portlessCSP, "default-src 'self' data: blob:")

	svgResp, err := client.Get(base + "/plugins/com.example.a/overlay/icon.svg?token=" + pluginATok)
	require.NoError(t, err)
	_ = svgResp.Body.Close()
	require.Equal(t, http.StatusOK, svgResp.StatusCode)
	require.Contains(t, svgResp.Header.Get("Content-Security-Policy"), "sandbox; default-src 'none'")

	mediaSVGResp, err := client.Get(base + "/plugins/com.example.a/media/w1/icon?token=" + pluginATok)
	require.NoError(t, err)
	_ = mediaSVGResp.Body.Close()
	require.Equal(t, http.StatusOK, mediaSVGResp.StatusCode)
	require.Contains(t, mediaSVGResp.Header.Get("Content-Security-Policy"), "sandbox; default-src 'none'")
	// Wildcard-bound server must NOT accept arbitrary *.local Host headers in plugin HTML CSP.
	wildcardSrv := NewServer(ctrl)
	wildcardSrv.SetFeatures(true, true, true)
	wildcardSrv.SetOverlayMode("individual")
	require.NoError(t, wildcardSrv.Start("0.0.0.0", 0, ""))
	defer func() { _ = wildcardSrv.Stop() }()
	localSpoofReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strings.Split(wildcardSrv.Addr(), ":")[1]+"/plugins/com.example.a/overlay/index.html", nil)
	localSpoofReq.Host = "evil.local:" + strings.Split(wildcardSrv.Addr(), ":")[1]
	// Follow redirect manually on loopback while keeping spoofed Host on final 200.
	lResp, err := noRedirectClient.Do(localSpoofReq)
	require.NoError(t, err)
	_ = lResp.Body.Close()
	require.Equal(t, http.StatusFound, lResp.StatusCode)
	localSpoofFinal, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strings.Split(wildcardSrv.Addr(), ":")[1]+lResp.Header.Get("Location"), nil)
	localSpoofFinal.Host = "evil.local:" + strings.Split(wildcardSrv.Addr(), ":")[1]
	lfResp, err := client.Do(localSpoofFinal)
	require.NoError(t, err)
	_ = lfResp.Body.Close()
	require.Equal(t, http.StatusOK, lfResp.StatusCode)
	require.NotContains(t, lfResp.Header.Get("Content-Security-Policy"), "evil.local")
}

func TestSecurityOverlayStyleTokenRotationRace(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	defer closeRelease()

	ctrl := &securityTestController{
		mockPluginActionMediaController: &mockPluginActionMediaController{
			mockPluginOverlayController: &mockPluginOverlayController{
				widgets: []PluginOverlayWidget{
					{
						Key:        PluginWidgetLayoutKey("com.example.a", "w1"),
						PluginUUID: "com.example.a",
						WidgetID:   "w1",
					},
				},
			},
		},
		onListWidgetsBlock: func() {
			enterOnce.Do(func() {
				close(entered)
				<-release
			})
		},
	}

	srv := NewServer(ctrl)
	srv.SetFeatures(true, true, true)
	srv.SetOverlayDesignerEnabled(true)
	require.NoError(t, srv.Start("127.0.0.1", 0, "old-master"))
	defer func() { _ = srv.Stop() }()

	base := "http://" + srv.Addr()
	oldOverlayTok := DeriveOverlayToken("old-master")
	newPluginTok := DerivePluginOverlayToken("new-master", "com.example.a")
	client := &http.Client{Timeout: 3 * time.Second}

	type result struct {
		status int
		body   string
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, err := client.Get(base + "/api/overlay/style?token=" + oldOverlayTok)
		if err != nil {
			resCh <- result{err: err}
			return
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		resCh <- result{status: resp.StatusCode, body: string(raw)}
	}()

	select {
	case <-entered:
	case res := <-resCh:
		t.Fatalf("request finished before ListPluginOverlayWidgets (status=%d err=%v body=%s)", res.status, res.err, res.body)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ListPluginOverlayWidgets")
	}

	srv.SetAuthToken("new-master")
	closeRelease()

	var res result
	select {
	case res = <-resCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for GET /api/overlay/style response")
	}
	require.NoError(t, res.err)
	require.Equal(t, http.StatusUnauthorized, res.status)
	require.NotContains(t, res.body, newPluginTok)
	require.NotContains(t, res.body, "new-master")

	// POST /api/overlay/style rotating mid-commit must still broadcast and must not leak plugin tokens.
	evCh := make(chan OverlayStreamEvent, 4)
	subID := srv.addOverlayStreamChan(evCh)
	defer srv.removeOverlayStreamChan(subID)

	postEntered := make(chan struct{})
	postRelease := make(chan struct{})
	var postEnterOnce, postReleaseOnce sync.Once
	closePostRelease := func() { postReleaseOnce.Do(func() { close(postRelease) }) }
	defer closePostRelease()

	ctrl.mu.Lock()
	ctrl.onListWidgetsBlock = nil
	ctrl.onSaveStyleBlock = func() {
		postEnterOnce.Do(func() {
			close(postEntered)
			<-postRelease
		})
	}
	ctrl.mu.Unlock()

	postResCh := make(chan result, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, base+"/api/overlay/style?token=new-master", strings.NewReader(`{"custom_css":".x{}"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			postResCh <- result{err: err}
			return
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		postResCh <- result{status: resp.StatusCode, body: string(raw)}
	}()

	select {
	case <-postEntered:
	case res := <-postResCh:
		t.Fatalf("POST finished before SaveOverlayStyle (status=%d err=%v body=%s)", res.status, res.err, res.body)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SaveOverlayStyle")
	}
	srv.SetAuthToken("newer-master")
	closePostRelease()

	var postRes result
	select {
	case postRes = <-postResCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for POST /api/overlay/style response")
	}
	require.NoError(t, postRes.err)
	require.Equal(t, http.StatusOK, postRes.status)
	var postOut OverlayStyleConfig
	require.NoError(t, json.Unmarshal([]byte(postRes.body), &postOut))
	for _, w := range postOut.PluginWidgets {
		require.Empty(t, w.PluginToken, "post-rotation response must omit plugin_token")
	}
	select {
	case ev := <-evCh:
		require.Equal(t, "reload", ev.Kind)
	case <-time.After(time.Second):
		t.Fatal("expected reload broadcast after committed POST mutation")
	}
}

func TestSecurityCSRFContentTypeBodyLimitsAndGating(t *testing.T) {
	t.Parallel()

	ctrl := &securityTestController{
		mockPluginActionMediaController: &mockPluginActionMediaController{
			mockPluginOverlayController: &mockPluginOverlayController{
				widgets: []PluginOverlayWidget{
					{
						Key:        PluginWidgetLayoutKey("com.example.a", "w1"),
						PluginUUID: "com.example.a",
						WidgetID:   "w1",
					},
				},
			},
			mediaData: map[string]struct {
				ct   string
				data []byte
			}{
				"com.example.a/w1/icon": {ct: "image/png", data: []byte{0x89, 0x50, 0x4e, 0x47}},
			},
		},
	}

	srv := NewServer(ctrl)
	srv.SetFeatures(true, true, true)
	srv.SetOverlayDesignerEnabled(true)
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()

	base := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. text/plain or missing Content-Type is rejected with 415 Unsupported Media Type.
	for _, path := range []string{
		"/api/bot/run",
		"/api/plugins/run",
		"/api/overlay/style",
		"/plugins/com.example.a/action",
		"/plugins/com.example.a/media",
		"/api/speak",
		"/api/mode",
		"/api/panic",
		"/api/queue",
		"/api/volume",
	} {
		for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
			req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(`{}`))
			if ct != "" {
				req.Header.Set("Content-Type", ct)
			}
			resp, err := client.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode, "path=%s ct=%q", path, ct)
		}
	}

	// /api/speak accepts application/x-protobuf.
	pbBody, err := proto.Marshal(&controlv1.SpeakCommand{Text: "hello proto"})
	require.NoError(t, err)
	pbReq, _ := http.NewRequest(http.MethodPost, base+"/api/speak", bytes.NewReader(pbBody))
	pbReq.Header.Set("Content-Type", "application/x-protobuf")
	pbResp, err := client.Do(pbReq)
	require.NoError(t, err)
	_ = pbResp.Body.Close()
	require.Equal(t, http.StatusOK, pbResp.StatusCode)
	ctrl.mu.Lock()
	require.Equal(t, 1, ctrl.spokeCount)
	ctrl.mu.Unlock()

	// Malformed JSON on control endpoints returns 400 Bad Request.
	for _, path := range []string{"/api/mode", "/api/panic", "/api/queue", "/api/volume"} {
		badReq, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(`{not-json`))
		badReq.Header.Set("Content-Type", "application/json")
		badResp, err := client.Do(badReq)
		require.NoError(t, err)
		_ = badResp.Body.Close()
		require.Equal(t, http.StatusBadRequest, badResp.StatusCode, path)
	}

	// 2. Oversized JSON bodies return 413 Request Entity Too Large; trailing JSON returns 400 with zero mutations.
	bigStyle := `{"custom_css":"` + strings.Repeat("a", maxOverlayStyleBodyBytes+1024) + `"}`
	reqStyle, _ := http.NewRequest(http.MethodPost, base+"/api/overlay/style", strings.NewReader(bigStyle))
	reqStyle.Header.Set("Content-Type", "application/json")
	resStyle, err := client.Do(reqStyle)
	require.NoError(t, err)
	_ = resStyle.Body.Close()
	require.Equal(t, http.StatusRequestEntityTooLarge, resStyle.StatusCode)

	trailingStyle, _ := http.NewRequest(http.MethodPost, base+"/api/overlay/style", strings.NewReader(`{}{}`))
	trailingStyle.Header.Set("Content-Type", "application/json")
	resTrailing, err := client.Do(trailingStyle)
	require.NoError(t, err)
	_ = resTrailing.Body.Close()
	require.Equal(t, http.StatusBadRequest, resTrailing.StatusCode)

	bigTrailingWS := `{}` + strings.Repeat(" ", maxOverlayStyleBodyBytes+1024)
	reqTrailingWS, _ := http.NewRequest(http.MethodPost, base+"/api/overlay/style", strings.NewReader(bigTrailingWS))
	reqTrailingWS.Header.Set("Content-Type", "application/json")
	resTrailingWS, err := client.Do(reqTrailingWS)
	require.NoError(t, err)
	_ = resTrailingWS.Body.Close()
	require.Equal(t, http.StatusRequestEntityTooLarge, resTrailingWS.StatusCode)
	ctrl.mu.Lock()
	require.Equal(t, 0, ctrl.saveStyleCount)
	ctrl.mu.Unlock()

	bigBot := `{"action_id":"` + strings.Repeat("x", 40*1024) + `"}`
	reqBot, _ := http.NewRequest(http.MethodPost, base+"/api/bot/run", strings.NewReader(bigBot))
	reqBot.Header.Set("Content-Type", "application/json")
	resBot, err := client.Do(reqBot)
	require.NoError(t, err)
	_ = resBot.Body.Close()
	require.Equal(t, http.StatusRequestEntityTooLarge, resBot.StatusCode)

	bigAct := `{"widget_id":"w1","action_key":"` + strings.Repeat("y", (1<<20)+1024) + `"}`
	reqAct, _ := http.NewRequest(http.MethodPost, base+"/plugins/com.example.a/action", strings.NewReader(bigAct))
	reqAct.Header.Set("Content-Type", "application/json")
	resAct, err := client.Do(reqAct)
	require.NoError(t, err)
	_ = resAct.Body.Close()
	require.Equal(t, http.StatusRequestEntityTooLarge, resAct.StatusCode)

	bigMedia := `{"widget_id":"w1","field_key":"icon","filename":"a.png","data_base64":"` + strings.Repeat("A", maxPluginOverlayMediaUploadBytes+1024) + `"}`
	reqMedia, _ := http.NewRequest(http.MethodPost, base+"/plugins/com.example.a/media", strings.NewReader(bigMedia))
	reqMedia.Header.Set("Content-Type", "application/json")
	resMedia, err := client.Do(reqMedia)
	require.NoError(t, err)
	_ = resMedia.Body.Close()
	require.Equal(t, http.StatusRequestEntityTooLarge, resMedia.StatusCode)

	// Oversized multipart upload (valid form + excessive epilogue, sent chunked) must return 413 without saving.
	var mpBuf bytes.Buffer
	mpWriter := multipart.NewWriter(&mpBuf)
	require.NoError(t, mpWriter.WriteField("widget_id", "w1"))
	require.NoError(t, mpWriter.WriteField("field_key", "icon"))
	fw, err := mpWriter.CreateFormFile("file", "a.png")
	require.NoError(t, err)
	_, err = fw.Write([]byte{0x89, 0x50, 0x4e, 0x47})
	require.NoError(t, err)
	require.NoError(t, mpWriter.Close())
	mpBuf.Write(bytes.Repeat([]byte("Z"), maxPluginOverlayMediaUploadBytes+1024))
	mpReq, _ := http.NewRequest(http.MethodPost, base+"/plugins/com.example.a/media", &mpBuf)
	mpReq.Header.Set("Content-Type", mpWriter.FormDataContentType())
	mpReq.ContentLength = -1 // force chunked so drain check exercises MaxBytesReader
	mpRes, err := client.Do(mpReq)
	require.NoError(t, err)
	_ = mpRes.Body.Close()
	require.Equal(t, http.StatusRequestEntityTooLarge, mpRes.StatusCode)
	ctrl.mu.Lock()
	require.Equal(t, 0, ctrl.saveMediaCount)
	ctrl.mu.Unlock()

	// 3. Mutating overlay endpoints return 403 when both Designer and Control API are disabled.
	srv.SetFeatures(false, true, true)
	srv.SetOverlayDesignerEnabled(false)
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/overlay/style", `{}`},
		{http.MethodPost, "/plugins/com.example.a/action", `{"widget_id":"w1","action_key":"go"}`},
		{http.MethodPost, "/plugins/com.example.a/media", `{"widget_id":"w1","field_key":"icon","filename":"a.png","data_base64":"AAAA"}`},
		{http.MethodDelete, "/plugins/com.example.a/media/w1/icon", ""},
	} {
		req, _ := http.NewRequest(tc.method, base+tc.path, bytes.NewBufferString(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusForbidden, resp.StatusCode, "gated %s %s", tc.method, tc.path)
	}

	// 4. Embedded overlay templates sandbox plugin iframes without allow-same-origin,
	// use /t/<plugin_token>/overlay/ + referrerpolicy="no-referrer", and validate preview routes.
	srv.SetOverlayDesignerEnabled(true)
	srv.SetOverlayMode("unified")
	for _, tc := range []struct {
		path      string
		mustHave  []string
		mustAvoid []string
	}{
		{
			path:      "/overlay",
			mustHave:  []string{`setAttribute('sandbox', 'allow-scripts')`, `setAttribute('referrerpolicy', 'no-referrer')`, `'/t/' + encodeURIComponent(w.plugin_token) + '/overlay/'`},
			mustAvoid: []string{`allow-same-origin`, `params.get('token')`},
		},
		{
			path:      "/overlay/designer",
			mustHave:  []string{`id="pluginPreviewFrame" sandbox="allow-scripts" referrerpolicy="no-referrer"`, `'/t/' + encodeURIComponent(w.plugin_token) + '/overlay/'`},
			mustAvoid: []string{`allow-same-origin`, `params.get('token')`},
		},
		{
			path:      "/overlay/preview",
			mustHave:  []string{`setAttribute('sandbox', 'allow-scripts')`, `setAttribute('referrerpolicy', 'no-referrer')`, `validatePluginOverlayRoute`, `'/t/' + encodeURIComponent(match.plugin_token) + '/overlay'`},
			mustAvoid: []string{`allow-same-origin`, `params.get('token')`},
		},
	} {
		resp, err := client.Get(base + tc.path)
		require.NoError(t, err)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, tc.path)
		html := string(raw)
		for _, want := range tc.mustHave {
			require.Contains(t, html, want, tc.path)
		}
		for _, bad := range tc.mustAvoid {
			require.NotContains(t, html, bad, tc.path)
		}
	}
}

func TestDeriveOverlayTokensDistinctAndDeterministic(t *testing.T) {
	t.Parallel()
	require.Empty(t, DeriveOverlayToken(""))
	require.Empty(t, DeriveOverlayToken("   "))
	require.Empty(t, DerivePluginOverlayToken("", "com.example.a"))
	require.Empty(t, DerivePluginOverlayToken("secret", ""))

	ov1 := DeriveOverlayToken("secret")
	ov2 := DeriveOverlayToken("secret")
	require.Equal(t, ov1, ov2)
	require.NotEqual(t, "secret", ov1)
	require.NotEqual(t, ov1, DeriveOverlayToken("other"))

	pA := DerivePluginOverlayToken("secret", "com.example.a")
	pB := DerivePluginOverlayToken("secret", "com.example.b")
	require.NotEqual(t, pA, pB)
	require.NotEqual(t, ov1, pA)
	require.NotEqual(t, "secret", pA)

	// FormatMaskedURL must redact /t/<tok>/ path capabilities (including ambiguous plugin UUIDs and no trailing slash)
	// and plugin_token=/token= query params (including duplicates and malformed queries).
	maskedPath := FormatMaskedURL("http://127.0.0.1:8765/plugins/com.example.a/t/secretCapTok/overlay/index.html?widget=w1", "Localhost", false)
	require.Contains(t, maskedPath, "/t/••••/overlay/index.html?widget=w1")
	require.NotContains(t, maskedPath, "secretCapTok")

	maskedAmbiguousUUID := FormatMaskedURL("http://127.0.0.1:8765/plugins/t/t/secretCapTok/overlay/index.html", "Localhost", false)
	require.Contains(t, maskedAmbiguousUUID, "/plugins/t/t/••••/overlay/index.html")
	require.NotContains(t, maskedAmbiguousUUID, "secretCapTok")

	maskedNoTrail := FormatMaskedURL("http://127.0.0.1:8765/plugins/com.example.a/t/secretNoTrail", "Localhost", false)
	require.Contains(t, maskedNoTrail, "/plugins/com.example.a/t/••••")
	require.NotContains(t, maskedNoTrail, "secretNoTrail")

	maskedQuery := FormatMaskedURL("http://127.0.0.1:8765/plugins/com.example.a/state?widget=w1&plugin_token=secretQueryTok", "Localhost", false)
	require.Contains(t, maskedQuery, "plugin_token=••••")
	require.Contains(t, maskedQuery, "widget=w1")
	require.NotContains(t, maskedQuery, "secretQueryTok")

	maskedDup := FormatMaskedURL("http://127.0.0.1:8765/overlay?token=&token=dupSecret", "Localhost", false)
	require.Contains(t, maskedDup, "token=••••")
	require.NotContains(t, maskedDup, "dupSecret")

	maskedBadQuery := FormatMaskedURL("http://127.0.0.1:8765/overlay?token=badSecret%ZZ", "Localhost", false)
	require.Contains(t, maskedBadQuery, "?••••")
	require.NotContains(t, maskedBadQuery, "badSecret")

	// BuildOverlayURL must not embed masterToken on non-loopback /overlay/designer URLs
	// and must not double-escape plugin UUIDs containing spaces/special chars.
	lanDesigner := BuildOverlayURL("192.168.1.10", 8765, "MasterSecret", "/overlay/designer", nil)
	require.NotContains(t, lanDesigner, "MasterSecret")
	require.NotContains(t, lanDesigner, "token=")

	escapedPlugin := BuildOverlayURL("127.0.0.1", 8765, "MasterSecret", "/plugins/com%20ex/overlay/index.html", nil)
	require.Contains(t, escapedPlugin, "/plugins/com%20ex/t/")
	require.NotContains(t, escapedPlugin, "%2520")

	// Assets containing spaces must be segment-escaped cleanly without double-escaping.
	rawAssetPath := BuildPluginOverlayPath("com.example.a", "sub dir/my asset.html", "tok1")
	require.Equal(t, "/plugins/com.example.a/t/tok1/overlay/sub%20dir/my%20asset.html", rawAssetPath)
	preEscapedAssetURL := BuildOverlayURL("127.0.0.1", 8765, "MasterSecret", "/plugins/com.example.a/overlay/sub%20dir/my%20asset.html", map[string]string{"token": "evil", "plugin_token": "evil2", "widget": "w1"})
	require.Contains(t, preEscapedAssetURL, "/overlay/sub%20dir/my%20asset.html")
	require.NotContains(t, preEscapedAssetURL, "%2520")
	require.NotContains(t, preEscapedAssetURL, "evil")
	require.Contains(t, preEscapedAssetURL, "widget=w1")
}

func TestSecurityJSRouteValidatorAndSDK(t *testing.T) {
	t.Parallel()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}

	previewRaw, err := overlayAssetsFS.ReadFile("overlays/preview.html")
	require.NoError(t, err)
	previewSrc := string(previewRaw)
	start := strings.Index(previewSrc, "function validatePluginOverlayRoute(raw)")
	require.Greater(t, start, 0)
	end := strings.Index(previewSrc[start:], "\n  const target =")
	require.Greater(t, end, 0)
	validatorJS := previewSrc[start : start+end]

	script := validatorJS + `
const assert = require('node:assert/strict');
assert.equal(validatePluginOverlayRoute('/plugins/../overlay'), null);
assert.equal(validatePluginOverlayRoute('/plugins/./overlay'), null);
assert.equal(validatePluginOverlayRoute('/plugins/%2e%2e/overlay'), null);
assert.equal(validatePluginOverlayRoute('/plugins/a%2Fb/overlay'), null);
assert.equal(validatePluginOverlayRoute('/plugins/com.example.a/overlay/../secret'), null);
assert.equal(validatePluginOverlayRoute('/plugins/com.example.a/overlay/%2e%2e/secret'), null);
assert.equal(validatePluginOverlayRoute('/plugins/com.example.a/overlay//index.html'), null);
assert.equal(validatePluginOverlayRoute('/plugins/com.example.a/overlay/%ZZ.html'), null);
const ok = validatePluginOverlayRoute('/plugins/com.example.a/overlay/index.html');
assert.deepEqual(ok, { path: '/plugins/com.example.a/overlay/index.html', pluginUUID: 'com.example.a' });
const escaped = validatePluginOverlayRoute('/plugins/com%20ex/overlay/sub%20dir/my%20asset.html');
assert.deepEqual(escaped, { path: '/plugins/com%20ex/overlay/sub%20dir/my%20asset.html', pluginUUID: 'com ex' });
console.log('validator_ok');
`
	out, err := exec.Command(nodePath, "-e", script).CombinedOutput()
	require.NoError(t, err, "node validator check failed: %s", string(out))
	require.Contains(t, string(out), "validator_ok")

	sdkRaw, err := overlayAssetsFS.ReadFile("overlays/sdk.js")
	require.NoError(t, err)
	sdkHarness := `
const assert = require('node:assert/strict');
const vm = require('node:vm');
const sdkCode = ` + "`" + strings.ReplaceAll(strings.ReplaceAll(string(sdkRaw), "\\", "\\\\"), "`", "\\`") + "`" + `;

function runSDK(href, styleValues) {
  const fetches = [];
  const eventsURLs = [];
  const msgListeners = [];
  const stylesSeen = [];
  const parentWin = {};
  const parsedLoc = new URL(href);
  const win = {
    location: {
      href: parsedLoc.href,
      pathname: parsedLoc.pathname,
      search: parsedLoc.search,
      origin: 'null', // simulate sandbox="allow-scripts" opaque origin
    },
    parent: parentWin,
    document: {
      documentElement: { setAttribute() {}, removeAttribute() {}, classList: { toggle() {} }, appendChild() {} },
      head: { appendChild() {} },
      getElementById() { return null; },
      createElement() { return { id: '', textContent: '' }; },
    },
    addEventListener(name, fn) { if (name === 'message') msgListeners.push(fn); },
  };
  assert.equal(win.location.origin, 'null');
  const ctx = vm.createContext({
    window: win,
    document: win.document,
    URL,
    URLSearchParams,
    Date,
    setTimeout,
    clearTimeout,
    fetch(u) {
      fetches.push(String(u));
      if (String(u).includes('/widget-style')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve({ style: { values: styleValues || {} }, host_theme: {} }) });
      }
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) });
    },
    EventSource: class {
      constructor(u) { eventsURLs.push(String(u)); }
      addEventListener() {}
      close() {}
    },
  });
  vm.runInContext(sdkCode, ctx);
  const client = win.TownCrierOverlay.connect({ onStyle(s) { stylesSeen.push(s); } });
  return { fetches, eventsURLs, msgListeners, stylesSeen, parentWin, client };
}

(async () => {
  // 1. Legacy ?token=<master> must NOT be forwarded by sdk.js.
  const legacy = runSDK('http://127.0.0.1:8765/plugins/com.example.a/overlay/index.html?widget=w1&token=MASTER_SECRET', { icon: '/plugins/com.example.a/media/w1/icon?v=1' });
  await new Promise(r => setImmediate(r));
  for (const u of [...legacy.fetches, ...legacy.eventsURLs]) {
    assert.ok(!u.includes('MASTER_SECRET'), 'must not forward master token: ' + u);
    assert.ok(!u.includes('token='), 'must not append token=: ' + u);
  }
  const legacyLast = legacy.stylesSeen[legacy.stylesSeen.length - 1];
  assert.ok(!legacyLast.values.icon.includes('MASTER_SECRET'));

  // 2. Path-capability URL /t/<tok>/overlay/index.html forwards plugin_token=<tok> including media URLs.
  const scoped = runSDK('http://127.0.0.1:8765/plugins/com.example.a/t/PLUGIN_CAP_TOK/overlay/index.html?widget=w1', { icon: '/plugins/com.example.a/media/w1/icon?v=1' });
  await new Promise(r => setImmediate(r));
  for (const u of [...scoped.fetches, ...scoped.eventsURLs]) {
    assert.ok(u.includes('plugin_token=PLUGIN_CAP_TOK'), 'expected plugin_token on ' + u);
  }
  const scopedLast = scoped.stylesSeen[scoped.stylesSeen.length - 1];
  assert.ok(scopedLast.values.icon.includes('plugin_token=PLUGIN_CAP_TOK'));

  // 3. postMessage rejects wrong origin and wrong source, accepts matching parent + expected origin.
  const before = scoped.stylesSeen.length;
  scoped.msgListeners[0]({ source: {}, origin: 'http://127.0.0.1:8765', data: { type: 'tc:overlay:style', widget_id: 'w1', style: { custom_css: 'bad-src' } } });
  scoped.msgListeners[0]({ source: scoped.parentWin, origin: 'https://evil.example', data: { type: 'tc:overlay:style', widget_id: 'w1', style: { custom_css: 'bad-origin' } } });
  assert.equal(scoped.stylesSeen.length, before);
  scoped.msgListeners[0]({ source: scoped.parentWin, origin: 'http://127.0.0.1:8765', data: { type: 'tc:overlay:style', widget_id: 'w1', style: { custom_css: 'ok-css' } } });
  assert.equal(scoped.stylesSeen[scoped.stylesSeen.length - 1].custom_css, 'ok-css');
  console.log('sdk_ok');
})().catch(e => { console.error(e); process.exit(1); });
`
	sdkOut, err := exec.Command(nodePath, "-e", sdkHarness).CombinedOutput()
	require.NoError(t, err, "node sdk check failed: %s", string(sdkOut))
	require.Contains(t, string(sdkOut), "sdk_ok")
}
