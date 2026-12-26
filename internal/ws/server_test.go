package ws

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type mockController struct {
	mu          sync.Mutex
	mode        string
	idleTimeout int32
	panicked    bool
	paused      bool
	volume      float32
	spoken      []SpeakRequest
	queueActs   []controlv1.QueueAction
	overlaySubs   []func(OverlayStreamEvent)
	overlayEmotes []chat.EmoteSpan
	customCSS     string
	styleJSON     string
	unifiedWidth   int
	unifiedHeight  int
	unifiedLayout  string
	chatSummaryPos string
	chatScrollDir  string
	chatGroupMsgs  bool
}

func newMockController() *mockController {
	return &mockController{
		mode:        config.TTSModeAlwaysOn,
		idleTimeout: 15,
		volume:      1.0,
	}
}

func (m *mockController) SnapshotState() *controlv1.StateSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &controlv1.StateSnapshot{
		TtsEnabled:         true,
		OutputMode:         ModeToProto(m.mode),
		IdleTimeoutSeconds: m.idleTimeout,
		SpeakingActive:     m.mode == config.TTSModeAlwaysOn,
		Paused:             m.paused,
		Panicked:           m.panicked,
		QueueDepth:         int32(len(m.spoken)),
		Volume:             m.volume,
		CurrentVoice:       "supertonic:f1",
	}
}

func (m *mockController) SetControlTTSMode(mode string, idleTimeoutSec *int32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = config.NormalizeTTSOutputMode(mode)
	if idleTimeoutSec != nil && *idleTimeoutSec > 0 {
		m.idleTimeout = *idleTimeoutSec
	}
	return nil
}

func (m *mockController) CycleControlTTSMode() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = config.NextTTSOutputMode(m.mode)
	return m.mode
}

func (m *mockController) SpeakCustom(req SpeakRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.spoken = append(m.spoken, req)
	return nil
}

func (m *mockController) ExecutePanicAction(action controlv1.PanicAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch action {
	case controlv1.PanicAction_PANIC_ACTION_MUTE:
		m.panicked = true
	case controlv1.PanicAction_PANIC_ACTION_CLEAR:
		m.panicked = false
	default:
		m.panicked = !m.panicked
	}
	return nil
}

func (m *mockController) ExecuteQueueAction(action controlv1.QueueAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queueActs = append(m.queueActs, action)
	switch action {
	case controlv1.QueueAction_QUEUE_ACTION_PAUSE:
		m.paused = true
	case controlv1.QueueAction_QUEUE_ACTION_RESUME:
		m.paused = false
	}
	return nil
}

func (m *mockController) AdjustVolume(volume *float32, delta *float32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if volume != nil {
		m.volume = *volume
	}
	if delta != nil {
		m.volume += *delta
	}
	return nil
}

func (m *mockController) QueryOverlayChat(_ context.Context, presetID string, limit int) (*ChatOverlaySnapshot, error) {
	if presetID == "" {
		presetID = "latest-session"
	}
	m.mu.Lock()
	summaryPos := m.chatSummaryPos
	scrollDir := m.chatScrollDir
	groupMsgs := m.chatGroupMsgs
	m.mu.Unlock()
	return &ChatOverlaySnapshot{
		Preset: config.LiveLogPreset{
			ID:          presetID,
			Name:        "Mock Preset",
			ShowSummary: true,
		},
		SummaryPosition: summaryPos,
		ScrollDirection: scrollDir,
		GroupMessages:   groupMsgs,
		Scale:           125,
		Entries: []eventlog.Entry{
			{
				ID:          "ev-1",
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				RawText:     "Hello OBS overlay!",
				Emotes:      slices.Clone(m.overlayEmotes),
				Outcome:     eventlog.OutcomeSpoken,
				Spoken:      true,
			},
		},
		Summary: eventlog.QuerySummary{
			TotalSubs: 3,
		},
	}, nil
}

func (m *mockController) SubscribeOverlayChat(_ string, fn func(OverlayStreamEvent)) func() {
	m.mu.Lock()
	m.overlaySubs = append(m.overlaySubs, fn)
	idx := len(m.overlaySubs) - 1
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		if idx >= 0 && idx < len(m.overlaySubs) {
			m.overlaySubs[idx] = nil
		}
		m.mu.Unlock()
	}
}

type localAvatarMockController struct {
	*mockController
}

func (m *localAvatarMockController) ServeLocalAvatar(_ context.Context, platform, _, username, size string) ([]byte, string, string, bool) {
	if username != "alice" {
		return nil, "", "", false
	}
	if size == "thumb" {
		return []byte("thumb-bytes-" + platform), "image/png", `"thumb-` + platform + `"`, true
	}
	return []byte("full-bytes-" + platform), "image/png", `"full-` + platform + `"`, true
}

func (m *mockController) ResolveUserAvatarURL(_ context.Context, platform, channel, username string) string {
	if platform == "twitch" && strings.EqualFold(username, "alice") {
		return "https://cdn.test/twitch-alice.png"
	}
	if platform == "kick" && strings.EqualFold(channel, "chan") && strings.EqualFold(username, "bob") {
		return "https://cdn.test/kick-bob.png"
	}
	return ""
}

func (m *mockController) emitOverlayEvent(ev OverlayStreamEvent) {
	m.mu.Lock()
	subs := slices.Clone(m.overlaySubs)
	m.mu.Unlock()
	for _, fn := range subs {
		if fn != nil {
			fn(ev)
		}
	}
}

func (m *mockController) GetOverlayStyle() OverlayStyleConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.unifiedWidth
	h := m.unifiedHeight
	if w <= 0 {
		w = 1920
	}
	if h <= 0 {
		h = 1080
	}
	return OverlayStyleConfig{
		CustomCSS:           m.customCSS,
		StyleJSON:           m.styleJSON,
		TTSPosition:         "bottom",
		ChatSummaryPosition: m.chatSummaryPos,
		ChatScrollDirection: m.chatScrollDir,
		ChatGroupMessages:   m.chatGroupMsgs,
		UnifiedWidth:        w,
		UnifiedHeight:       h,
		UnifiedLayoutJSON:   m.unifiedLayout,
	}
}

func (m *mockController) SaveOverlayStyle(customCSS, styleJSON string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.customCSS = customCSS
	m.styleJSON = styleJSON
	return nil
}

func (m *mockController) SaveUnifiedLayout(width, height int, layoutJSON string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.unifiedWidth, m.unifiedHeight = config.NormalizeUnifiedOverlaySize(width, height)
	m.unifiedLayout = layoutJSON
	return nil
}

func TestServerDualModeProtobufAndJSONWebSocket(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	addr := srv.Addr()

	// 1. Connect binary Protobuf client (like Stream Deck plugin)
	protoConn, err := websocket.Dial("ws://"+addr+"/ws?format=protobuf", "", "http://"+addr)
	if err != nil {
		t.Fatalf("websocket.Dial protobuf failed: %v", err)
	}
	defer func() { _ = protoConn.Close() }()

	// Read initial StateSnapshot pushed on connect
	var initFrame wsFrame
	if err := rawFrameCodec.Receive(protoConn, &initFrame); err != nil {
		t.Fatalf("Receive initial frame failed: %v", err)
	}
	if !initFrame.binary {
		t.Fatal("expected binary frame for ?format=protobuf client")
	}
	var initEnv controlv1.ServerEnvelope
	if err := proto.Unmarshal(initFrame.data, &initEnv); err != nil {
		t.Fatalf("proto.Unmarshal initial envelope failed: %v", err)
	}
	if !initEnv.GetOk() || initEnv.GetState().GetOutputMode() != controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_ON {
		t.Fatalf("unexpected initial state: %+v", initEnv.GetState())
	}

	// 2. Connect text JSON client
	jsonConn, err := websocket.Dial("ws://"+addr+"/ws", "", "http://"+addr)
	if err != nil {
		t.Fatalf("websocket.Dial json failed: %v", err)
	}
	defer func() { _ = jsonConn.Close() }()

	var jsonInitFrame wsFrame
	if err := rawFrameCodec.Receive(jsonConn, &jsonInitFrame); err != nil {
		t.Fatalf("Receive json initial frame failed: %v", err)
	}
	if jsonInitFrame.binary {
		t.Fatal("expected text frame for default JSON client")
	}

	// 3. Send binary Protobuf CycleTTSModeCommand from protoConn
	cycleReqBytes, err := proto.Marshal(&controlv1.ClientEnvelope{
		RequestId: "req-1",
		Command: &controlv1.ClientEnvelope_CycleTtsMode{
			CycleTtsMode: &controlv1.CycleTTSModeCommand{},
		},
	})
	if err != nil {
		t.Fatalf("proto.Marshal request failed: %v", err)
	}
	if err := rawFrameCodec.Send(protoConn, wsFrame{data: cycleReqBytes, binary: true}); err != nil {
		t.Fatalf("Send binary frame failed: %v", err)
	}

	// Verify binary response on protoConn
	var respFrame wsFrame
	if err := rawFrameCodec.Receive(protoConn, &respFrame); err != nil {
		t.Fatalf("Receive binary response failed: %v", err)
	}
	var respEnv controlv1.ServerEnvelope
	if err := proto.Unmarshal(respFrame.data, &respEnv); err != nil {
		t.Fatalf("proto.Unmarshal response failed: %v", err)
	}
	if respEnv.GetRequestId() != "req-1" || respEnv.GetState().GetOutputMode() != controlv1.TTSOutputMode_TTS_OUTPUT_MODE_AUTO_IDLE {
		t.Fatalf("expected AUTO_IDLE in response, got %+v", respEnv.GetState())
	}

	// Verify broadcast arrived at jsonConn in JSON text format!
	var bcastFrame wsFrame
	if err := rawFrameCodec.Receive(jsonConn, &bcastFrame); err != nil {
		t.Fatalf("Receive broadcast on jsonConn failed: %v", err)
	}
	if bcastFrame.binary {
		t.Fatal("expected text frame broadcast on jsonConn")
	}
	var bcastEnv controlv1.ServerEnvelope
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(bcastFrame.data, &bcastEnv); err != nil {
		t.Fatalf("protojson.Unmarshal broadcast failed: %v", err)
	}
	if bcastEnv.GetState().GetOutputMode() != controlv1.TTSOutputMode_TTS_OUTPUT_MODE_AUTO_IDLE {
		t.Fatalf("expected AUTO_IDLE in JSON broadcast, got %+v", bcastEnv.GetState())
	}

	// 4. Send convenience JSON speak command from jsonConn
	speakJSON := `{"request_id":"json-speak-1","action":"speak","text":"Hello from Streamer.bot","voice_id":"af_bella","speed":1.1}`
	if err := rawFrameCodec.Send(jsonConn, wsFrame{data: []byte(speakJSON), binary: false}); err != nil {
		t.Fatalf("Send JSON speak failed: %v", err)
	}
	var jsonSpeakResp wsFrame
	if err := rawFrameCodec.Receive(jsonConn, &jsonSpeakResp); err != nil {
		t.Fatalf("Receive JSON speak response failed: %v", err)
	}
	if !strings.Contains(string(jsonSpeakResp.data), "json-speak-1") {
		t.Fatalf("expected request_id in JSON response, got %s", string(jsonSpeakResp.data))
	}
}

func TestServerHTTPRESTAndAuth(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	if err := srv.Start("127.0.0.1", 0, "secret-token-123"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. Request without token -> 401 Unauthorized
	resUnauth, err := client.Get(baseURL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status failed: %v", err)
	}
	_ = resUnauth.Body.Close()
	if resUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", resUnauth.StatusCode)
	}

	// 2. Request with Bearer token -> 200 OK
	reqAuth, _ := http.NewRequest(http.MethodGet, baseURL+"/api/status", nil)
	reqAuth.Header.Set("Authorization", "Bearer secret-token-123")
	resAuth, err := client.Do(reqAuth)
	if err != nil {
		t.Fatalf("authenticated GET /api/status failed: %v", err)
	}
	_ = resAuth.Body.Close()
	if resAuth.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resAuth.StatusCode)
	}

	// 3. POST /api/mode with ?token= query param
	resMode, err := client.Post(
		baseURL+"/api/mode?token=secret-token-123",
		"application/json",
		bytes.NewBufferString(`{"mode":"always_off","idle_timeout_seconds":30}`),
	)
	if err != nil {
		t.Fatalf("POST /api/mode failed: %v", err)
	}
	_ = resMode.Body.Close()
	if resMode.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK from /api/mode, got %d", resMode.StatusCode)
	}
	if snap := ctrl.SnapshotState(); snap.GetOutputMode() != controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_OFF || snap.GetIdleTimeoutSeconds() != 30 {
		t.Fatalf("unexpected state after /api/mode: %+v", snap)
	}

	// 4. POST /api/volume with delta
	resVol, err := client.Post(
		baseURL+"/api/volume?token=secret-token-123",
		"application/json",
		bytes.NewBufferString(`{"delta":-0.25}`),
	)
	if err != nil {
		t.Fatalf("POST /api/volume failed: %v", err)
	}
	_ = resVol.Body.Close()
	if snap := ctrl.SnapshotState(); snap.GetVolume() < 0.74 || snap.GetVolume() > 0.76 {
		t.Fatalf("expected volume ~0.75, got %f", snap.GetVolume())
	}
}

func TestServerOverlayEndpointsAndFeatureGating(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	// Enable only TTS Overlay initially (Control API false, Chat Overlay false)
	srv.SetFeatures(false, true, false)

	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. /overlay/tts is enabled -> 200 OK
	resTTS, err := client.Get(baseURL + "/overlay/tts")
	if err != nil {
		t.Fatalf("GET /overlay/tts failed: %v", err)
	}
	bodyTTS, _ := io.ReadAll(resTTS.Body)
	_ = resTTS.Body.Close()
	ttsHTML := string(bodyTTS)
	if resTTS.StatusCode != http.StatusOK || !strings.Contains(ttsHTML, "TownCrier — Now Speaking Overlay") {
		t.Fatalf("unexpected /overlay/tts response: status=%d", resTTS.StatusCode)
	}
	for _, want := range []string{
		"--font-scale: 1;",
		"--card-radius: 14px;",
		"font-size: calc(16px * var(--font-scale));",
		"border-radius: var(--card-radius);",
		"font-size: 0.72em;",
		"font-size: 1.02em;",
		"font-size: 0.74em;",
		"font-size: 1.22em;",
		`<style id="baseOverlayScale"></style>`,
		`<style id="customOverlayCSS"></style>`,
	} {
		if !strings.Contains(ttsHTML, want) {
			t.Fatalf("expected /overlay/tts HTML to contain %q", want)
		}
	}
	if strings.Index(ttsHTML, `<style id="baseOverlayScale"></style>`) > strings.Index(ttsHTML, `<style id="customOverlayCSS"></style>`) {
		t.Fatal("expected /overlay/tts #baseOverlayScale to appear before #customOverlayCSS")
	}

	// 2. /overlay/chat and /api/overlay/chat are disabled -> 404 NotFound
	resChatDisabled, err := client.Get(baseURL + "/overlay/chat")
	if err != nil {
		t.Fatalf("GET /overlay/chat failed: %v", err)
	}
	_ = resChatDisabled.Body.Close()
	if resChatDisabled.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for disabled /overlay/chat, got %d", resChatDisabled.StatusCode)
	}

	// 3. Control API /api/status is disabled -> 403 Forbidden
	resCtrlDisabled, err := client.Get(baseURL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status failed: %v", err)
	}
	_ = resCtrlDisabled.Body.Close()
	if resCtrlDisabled.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disabled /api/status, got %d", resCtrlDisabled.StatusCode)
	}

	// 4. WebSocket /ws is allowed in read-only mode when TTSOverlayEnabled is true, but rejects mutating commands
	wsConn, err := websocket.Dial("ws://"+srv.Addr()+"/ws", "", baseURL)
	if err != nil {
		t.Fatalf("websocket.Dial failed when TTSOverlayEnabled=true: %v", err)
	}
	defer func() { _ = wsConn.Close() }()

	var initFrame wsFrame
	if err := rawFrameCodec.Receive(wsConn, &initFrame); err != nil {
		t.Fatalf("Receive initial frame failed: %v", err)
	}
	speakJSON := `{"request_id":"ro-1","action":"speak","text":"Should be rejected"}`
	if err := rawFrameCodec.Send(wsConn, wsFrame{data: []byte(speakJSON), binary: false}); err != nil {
		t.Fatalf("Send JSON speak failed: %v", err)
	}
	var roResp wsFrame
	if err := rawFrameCodec.Receive(wsConn, &roResp); err != nil {
		t.Fatalf("Receive read-only error response failed: %v", err)
	}
	if !strings.Contains(strings.ToLower(string(roResp.data)), "external control api is disabled") {
		t.Fatalf("expected read-only rejection message, got %s", string(roResp.data))
	}

	// 5. Enable Chat Overlay -> /overlay/chat, /api/overlay/chat, and /api/overlay/stream work
	srv.SetFeatures(false, true, true)

	resChatHTML, err := client.Get(baseURL + "/overlay/chat")
	if err != nil {
		t.Fatalf("GET /overlay/chat failed: %v", err)
	}
	bodyChatHTML, _ := io.ReadAll(resChatHTML.Body)
	_ = resChatHTML.Body.Close()
	chatHTML := string(bodyChatHTML)
	if resChatHTML.StatusCode != http.StatusOK || !strings.Contains(chatHTML, "TownCrier — Live Chat Overlay") {
		t.Fatalf("unexpected /overlay/chat response: status=%d", resChatHTML.StatusCode)
	}
	for _, want := range []string{
		"chat_reload",
		"session_id",
		"fade_seconds",
		"fading",
		`<style id="baseOverlayScale"></style>`,
		`<style id="customOverlayCSS"></style>`,
		"removeProperty('--font-scale')",
	} {
		if !strings.Contains(chatHTML, want) {
			t.Fatalf("expected /overlay/chat HTML to contain %q", want)
		}
	}
	if strings.Index(chatHTML, `<style id="baseOverlayScale"></style>`) > strings.Index(chatHTML, `<style id="customOverlayCSS"></style>`) {
		t.Fatal("expected /overlay/chat #baseOverlayScale to appear before #customOverlayCSS")
	}

	// ?preset= URL overrides are ignored: the overlay always follows the Settings-assigned preset.
	resSnap, err := client.Get(baseURL + "/api/overlay/chat?preset=twitch-alerts")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat failed: %v", err)
	}
	var snap ChatOverlaySnapshot
	if err := json.NewDecoder(resSnap.Body).Decode(&snap); err != nil {
		_ = resSnap.Body.Close()
		t.Fatalf("decode ChatOverlaySnapshot failed: %v", err)
	}
	_ = resSnap.Body.Close()
	if snap.Preset.ID != "latest-session" || len(snap.Entries) != 1 || snap.Entries[0].RawText != "Hello OBS overlay!" {
		t.Fatalf("unexpected ChatOverlaySnapshot: %+v", snap)
	}

	// Verify ?summary=0 and ?summary=1 overrides
	resSnapNoSum, err := client.Get(baseURL + "/api/overlay/chat?preset=twitch-alerts&summary=0")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?summary=0 failed: %v", err)
	}
	var snapNoSum ChatOverlaySnapshot
	_ = json.NewDecoder(resSnapNoSum.Body).Decode(&snapNoSum)
	_ = resSnapNoSum.Body.Close()
	if snapNoSum.ShowSummary || snapNoSum.Preset.ShowSummary {
		t.Fatalf("expected ShowSummary=false with ?summary=0, got %+v", snapNoSum)
	}

	resSnapWithSum, err := client.Get(baseURL + "/api/overlay/chat?preset=twitch-alerts&summary=1")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?summary=1 failed: %v", err)
	}
	var snapWithSum ChatOverlaySnapshot
	_ = json.NewDecoder(resSnapWithSum.Body).Decode(&snapWithSum)
	_ = resSnapWithSum.Body.Close()
	if !snapWithSum.ShowSummary || !snapWithSum.Preset.ShowSummary {
		t.Fatalf("expected ShowSummary=true with ?summary=1, got %+v", snapWithSum)
	}

	// 6. Test SSE /api/overlay/stream
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+"/api/overlay/stream?preset=latest-session", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/overlay/stream failed: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	go func() {
		time.Sleep(30 * time.Millisecond)
		ctrl.emitOverlayEvent(OverlayStreamEvent{
			Kind: "append",
			Entry: &eventlog.Entry{
				ID:       "ev-sse-1",
				Platform: "youtube",
				UserName: "bob",
				RawText:  "Live via SSE!",
			},
		})
	}()

	scanner := bufio.NewScanner(sseResp.Body)
	var gotData string
	for scanner.Scan() {
		line := scanner.Text()
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			gotData = after
			break
		}
	}
	if !strings.Contains(gotData, "Live via SSE!") {
		t.Fatalf("expected SSE data containing 'Live via SSE!', got %q", gotData)
	}

	// 7. Test /overlay/preview (Unified mode), opt-in /overlay/designer (404 by default), and /api/overlay/style
	srv.SetOverlayMode("unified")
	resPreview, err := client.Get(baseURL + "/overlay/preview")
	if err != nil {
		t.Fatalf("GET /overlay/preview failed: %v", err)
	}
	bodyPreview, _ := io.ReadAll(resPreview.Body)
	_ = resPreview.Body.Close()
	if resPreview.StatusCode != http.StatusOK || !strings.Contains(string(bodyPreview), "Live Overlay Preview") {
		t.Fatalf("unexpected /overlay/preview response: status=%d", resPreview.StatusCode)
	}
	for _, want := range []string{`data-bg="checker"`, `data-bg="dark"`, `data-bg="light"`, "unifiedPreviewFrame", "q.set('preview', '1')", "fitFrame", "tc:unified:meta", "tc:overlay:close", "beforeunload", "pagehide"} {
		if !strings.Contains(string(bodyPreview), want) {
			t.Fatalf("expected /overlay/preview to contain %q", want)
		}
	}
	if strings.Contains(string(bodyPreview), "new EventSource") {
		t.Fatalf("expected /overlay/preview not to open a duplicate EventSource")
	}

	resUniPreview, err := client.Get(baseURL + "/overlay?preview=1")
	if err != nil {
		t.Fatalf("GET /overlay?preview=1 failed: %v", err)
	}
	bodyUniPreview, _ := io.ReadAll(resUniPreview.Body)
	_ = resUniPreview.Body.Close()
	if resUniPreview.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on /overlay?preview=1, got %d", resUniPreview.StatusCode)
	}
	for _, want := range []string{"renderPreviewDummyData", "StreamerFan42", "NightOwl", "Carlos_MX", "PixelHero", "se.finished", "se.text", "beforeunload", "pagehide", "closeAllStreams", "tc:unified:meta", "tc:overlay:close", "applyPluginStyleMsg"} {
		if !strings.Contains(string(bodyUniPreview), want) {
			t.Fatalf("expected /overlay?preview=1 to contain %q", want)
		}
	}
	for _, bad := range []string{"se.started", "se.spokenText"} {
		if strings.Contains(string(bodyUniPreview), bad) {
			t.Fatalf("did not expect /overlay?preview=1 to reference non-existent field %q", bad)
		}
	}

	resDesignerOff, err := client.Get(baseURL + "/overlay/designer")
	if err != nil {
		t.Fatalf("GET /overlay/designer (disabled) failed: %v", err)
	}
	_ = resDesignerOff.Body.Close()
	if resDesignerOff.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for opt-in /overlay/designer when disabled, got %d", resDesignerOff.StatusCode)
	}

	srv.SetOverlayDesignerEnabled(true)
	resDesigner, err := client.Get(baseURL + "/overlay/designer")
	if err != nil {
		t.Fatalf("GET /overlay/designer failed: %v", err)
	}
	bodyDesigner, _ := io.ReadAll(resDesigner.Body)
	_ = resDesigner.Body.Close()
	if resDesigner.StatusCode != http.StatusOK || !strings.Contains(string(bodyDesigner), "OBS Overlay Style Designer") {
		t.Fatalf("unexpected /overlay/designer response: status=%d", resDesigner.StatusCode)
	}

	savePayload := `{"custom_css":".plat-badge{display:none!important;}","style_json":"{\"showPlatBadge\":false}"}`
	resSaveStyle, err := client.Post(baseURL+"/api/overlay/style", "application/json", bytes.NewBufferString(savePayload))
	if err != nil {
		t.Fatalf("POST /api/overlay/style failed: %v", err)
	}
	_ = resSaveStyle.Body.Close()
	if resSaveStyle.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK from POST /api/overlay/style, got %d", resSaveStyle.StatusCode)
	}

	resGetStyle, err := client.Get(baseURL + "/api/overlay/style")
	if err != nil {
		t.Fatalf("GET /api/overlay/style failed: %v", err)
	}
	var gotStyle OverlayStyleConfig
	if err := json.NewDecoder(resGetStyle.Body).Decode(&gotStyle); err != nil {
		_ = resGetStyle.Body.Close()
		t.Fatalf("decode OverlayStyleConfig failed: %v", err)
	}
	_ = resGetStyle.Body.Close()
	if gotStyle.CustomCSS != ".plat-badge{display:none!important;}" {
		t.Fatalf("unexpected CustomCSS after save: %q", gotStyle.CustomCSS)
	}
}

func TestServerSubtitlesOverlayAndSSE(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	// Disable Control API, TTS Overlay, and Chat Overlay -> ONLY Subtitles Overlay enabled
	srv.SetFeatures(false, false, false)
	srv.SetSubtitlesOverlayEnabled(true)

	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. /overlay/subtitles HTML page -> 200 OK
	resSub, err := client.Get(baseURL + "/overlay/subtitles")
	if err != nil {
		t.Fatalf("GET /overlay/subtitles failed: %v", err)
	}
	bodySub, _ := io.ReadAll(resSub.Body)
	_ = resSub.Body.Close()
	if resSub.StatusCode != http.StatusOK || !strings.Contains(string(bodySub), "TownCrier — Multi-Language Voice Subtitles") {
		t.Fatalf("unexpected /overlay/subtitles response: status=%d", resSub.StatusCode)
	}

	// 2. /overlay/preview?target=subtitles works when only Subtitles Overlay is enabled, while /overlay/designer requires opt-in
	resPreviewSub, err := client.Get(baseURL + "/overlay/preview?target=subtitles")
	if err != nil {
		t.Fatalf("GET /overlay/preview failed: %v", err)
	}
	_ = resPreviewSub.Body.Close()
	if resPreviewSub.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on /overlay/preview when SubtitlesOverlayEnabled=true, got %d", resPreviewSub.StatusCode)
	}

	srv.SetOverlayDesignerEnabled(true)
	resDesigner, err := client.Get(baseURL + "/overlay/designer")
	if err != nil {
		t.Fatalf("GET /overlay/designer failed: %v", err)
	}
	_ = resDesigner.Body.Close()
	if resDesigner.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on /overlay/designer when SubtitlesOverlayEnabled=true and opt-in enabled, got %d", resDesigner.StatusCode)
	}

	// 3. /api/overlay/subtitles snapshot -> 200 OK
	resSnap, err := client.Get(baseURL + "/api/overlay/subtitles")
	if err != nil {
		t.Fatalf("GET /api/overlay/subtitles failed: %v", err)
	}
	rawSnap, _ := io.ReadAll(resSnap.Body)
	_ = resSnap.Body.Close()
	if !strings.Contains(string(rawSnap), `"max_lines":2`) {
		t.Fatalf("expected /api/overlay/subtitles JSON to include max_lines:2, got %s", string(rawSnap))
	}
	var snap SubtitleOverlaySnapshot
	if err := json.Unmarshal(rawSnap, &snap); err != nil {
		t.Fatalf("decode SubtitleOverlaySnapshot failed: %v", err)
	}
	if snap.Position != "bottom" || snap.MaxLines != 2 || snap.PartialMode != "italic" || snap.OverlayRev == "" || !slices.Equal(snap.TargetLanguages, []string{"en", "tl", "ja"}) {
		t.Fatalf("unexpected default SubtitleOverlaySnapshot: %+v", snap)
	}

	// 4. SSE /api/overlay/subtitles/stream pushes stacked multi-language subtitle events
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/overlay/subtitles/stream", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	go func() {
		time.Sleep(40 * time.Millisecond)
		srv.BroadcastSubtitleEvent(SubtitleEvent{
			Kind:         "subtitle",
			ID:           "sub-1",
			IsPartial:    true,
			SourceLang:   "tl",
			OriginalText: "Magandang gabi po!",
			Lines: []SubtitleLine{
				{Lang: "tl", Label: "FIL", Text: "Magandang gabi po!", IsOriginal: true},
				{Lang: "ja", Label: "JA", Text: "こんばんは！"},
				{Lang: "en", Label: "EN", Text: "Good evening!"},
			},
		})
	}()

	scanner := bufio.NewScanner(sseResp.Body)
	var gotSSE string
	for scanner.Scan() {
		if after, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			gotSSE = after
			break
		}
	}
	if !strings.Contains(gotSSE, "こんばんは！") || !strings.Contains(gotSSE, "Good evening!") || !strings.Contains(gotSSE, `"is_partial":true`) {
		t.Fatalf("unexpected subtitle SSE payload: %q", gotSSE)
	}

	// 5. /overlay unified canvas endpoint + POST /api/overlay/style target="unified"
	srv.SetOverlayMode("unified")
	resUni, err := client.Get(baseURL + "/overlay")
	if err != nil {
		t.Fatalf("GET /overlay failed: %v", err)
	}
	bodyUni, _ := io.ReadAll(resUni.Body)
	_ = resUni.Body.Close()
	if resUni.StatusCode != http.StatusOK || !strings.Contains(string(bodyUni), "TownCrier — Unified OBS Canvas Overlay") || !strings.Contains(string(bodyUni), "--sub-text-align") || !strings.Contains(string(bodyUni), "style.zIndex") || !strings.Contains(string(bodyUni), "isolation: isolate") || !strings.Contains(string(bodyUni), "/api/overlay/events") || !strings.Contains(string(bodyUni), "ensureUnifiedReloadStream") {
		t.Fatalf("unexpected /overlay response: status=%d", resUni.StatusCode)
	}

	resDes, err := client.Get(baseURL + "/overlay/designer")
	if err != nil {
		t.Fatalf("GET /overlay/designer for subtitle controls failed: %v", err)
	}
	bodyDes, _ := io.ReadAll(resDes.Body)
	_ = resDes.Body.Close()
	for _, want := range []string{"subTextOutline", "subOutlineColor", "subTextAlign", "subOverflowMode", "subOverflowDir", "subPartialMode", "provisional-tail", "confirmed", "subEdgeFade", "subPreviewHint", "tcPartialShimmer", "tcGarblePulse", "subShowCardBg", "hide_card_borders", "guideCenterX", "uniWidgetList", "uni-drag-handle", "style.zIndex", "z-index: 10000"} {
		if !strings.Contains(string(bodyDes), want) {
			t.Fatalf("expected /overlay/designer to contain %q", want)
		}
	}

	srv.SetOverlayMode("individual")
	resSubHTML, err := client.Get(baseURL + "/overlay/subtitles")
	if err != nil {
		t.Fatalf("GET /overlay/subtitles failed: %v", err)
	}
	bodySubHTML, _ := io.ReadAll(resSubHTML.Body)
	_ = resSubHTML.Body.Close()
	for _, want := range []string{"partial-blocks", "partial-garbled", "provisional-tail", "confirmed_text", "provisional_text", "overlay_rev", "rollingUtts", "fade-top", "fade-bottom", "tcPartialShimmer", "tcGarblePulse", "line-clamped", "--sub-max-lines", "max_lines", "updateLangEdgeFade"} {
		if !strings.Contains(string(bodySubHTML), want) {
			t.Fatalf("expected /overlay/subtitles to contain %q", want)
		}
	}

	// Verify /api/overlay/events streams event: reload when POST /api/overlay/style saves any target
	evCtx, evCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer evCancel()
	evReq, _ := http.NewRequestWithContext(evCtx, http.MethodGet, baseURL+"/api/overlay/events", nil)
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatalf("GET /api/overlay/events failed: %v", err)
	}
	defer func() { _ = evResp.Body.Close() }()
	if evResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on /api/overlay/events, got %d", evResp.StatusCode)
	}
	evReader := bufio.NewReader(evResp.Body)
	connLine, err := evReader.ReadString('\n')
	if err != nil || !strings.Contains(connLine, ": connected") {
		t.Fatalf("expected : connected on /api/overlay/events, got %q (err=%v)", connLine, err)
	}
	_, _ = evReader.ReadString('\n')

	// Verify POST /api/overlay/style target="unified" persists per-element z values and GET returns them
	unifiedLayout := `{"tts":{"x":24,"y":4,"w":52,"h":16,"z":3,"scale":100,"visible":true},"chat":{"x":2,"y":36,"w":28,"h":60,"z":1,"scale":100,"visible":true},"subtitles":{"x":22,"y":74,"w":56,"h":22,"z":2,"scale":100,"visible":true}}`
	uniPayload, err := json.Marshal(map[string]any{
		"target":              "unified",
		"unified_width":       1920,
		"unified_height":      1080,
		"unified_layout_json": unifiedLayout,
	})
	if err != nil {
		t.Fatalf("marshal unified payload failed: %v", err)
	}
	resSaveUni, err := client.Post(baseURL+"/api/overlay/style", "application/json", bytes.NewReader(uniPayload))
	if err != nil {
		t.Fatalf("POST /api/overlay/style unified failed: %v", err)
	}
	_ = resSaveUni.Body.Close()
	if resSaveUni.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK saving unified layout, got %d", resSaveUni.StatusCode)
	}

	var reloadBuf strings.Builder
	for range 4 {
		l, rErr := evReader.ReadString('\n')
		if rErr != nil {
			t.Fatalf("reading reload event from /api/overlay/events failed: %v", rErr)
		}
		reloadBuf.WriteString(l)
		if strings.Contains(reloadBuf.String(), "event: reload") {
			break
		}
	}
	if !strings.Contains(reloadBuf.String(), "event: reload") {
		t.Fatalf("expected event: reload from /api/overlay/events, got %q", reloadBuf.String())
	}

	resGetUni, err := client.Get(baseURL + "/api/overlay/style")
	if err != nil {
		t.Fatalf("GET /api/overlay/style after unified save failed: %v", err)
	}
	var gotUniStyle OverlayStyleConfig
	if err := json.NewDecoder(resGetUni.Body).Decode(&gotUniStyle); err != nil {
		_ = resGetUni.Body.Close()
		t.Fatalf("decode unified style failed: %v", err)
	}
	_ = resGetUni.Body.Close()
	if gotUniStyle.UnifiedLayoutJSON != unifiedLayout {
		t.Fatalf("unified layout JSON mismatch: got %q, want %q", gotUniStyle.UnifiedLayoutJSON, unifiedLayout)
	}
	if gotUniStyle.OverlayRev == "" {
		t.Fatal("expected OverlayRev to be populated on /api/overlay/style")
	}

	// 6. Disabling SubtitlesOverlay returns 404 on /overlay/subtitles, /overlay, and /overlay/preview
	srv.SetSubtitlesOverlayEnabled(false)
	for _, route := range []string{"/overlay/subtitles", "/overlay/preview"} {
		resDisabled, err := client.Get(baseURL + route)
		if err != nil {
			t.Fatalf("GET disabled %s failed: %v", route, err)
		}
		_ = resDisabled.Body.Close()
		if resDisabled.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 on %s when all overlays disabled, got %d", route, resDisabled.StatusCode)
		}
	}
}

func TestOverlayEmoteAndCheermoteSupport(t *testing.T) {
	ctrl := newMockController()
	ctrl.overlayEmotes = []chat.EmoteSpan{
		{
			Start: 6,
			End:   14,
			ID:    "cheermote:cheer",
			Name:  "Cheer100",
			URL:   "https://d3aqoihi2n8ty8.cloudfront.net/actions/cheer/dark/animated/100/2.gif",
			Bits:  100,
			Color: "#9c3ee8",
		},
	}

	srv := NewServer(ctrl)
	srv.SetFeatures(false, true, true)
	srv.SetSubtitlesOverlayEnabled(true)

	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	for _, route := range []string{"/overlay/chat", "/overlay"} {
		if route == "/overlay" {
			srv.SetOverlayMode("unified")
		} else {
			srv.SetOverlayMode("individual")
		}
		res, err := client.Get(baseURL + route)
		if err != nil {
			t.Fatalf("GET %s failed: %v", route, err)
		}
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		body := string(raw)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", route, res.StatusCode)
		}
		for _, want := range []string{"/overlay/assets/emotes.js", "TownCrierOverlay.appendChatMessage", "cheermote-bits"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q", route, want)
			}
		}
	}

	// Verify /overlay/assets/emotes.js is served even when an auth token is configured,
	// while HTML templates cannot bypass feature-gating via /overlay/assets/.
	srv.SetAuthToken("test-overlay-secret")
	resAsset, err := client.Get(baseURL + "/overlay/assets/emotes.js")
	if err != nil {
		t.Fatalf("GET /overlay/assets/emotes.js failed: %v", err)
	}
	assetRaw, _ := io.ReadAll(resAsset.Body)
	_ = resAsset.Body.Close()
	if resAsset.StatusCode != http.StatusOK || !strings.Contains(resAsset.Header.Get("Content-Type"), "application/javascript") {
		t.Fatalf("unexpected /overlay/assets/emotes.js response: status=%d ct=%q", resAsset.StatusCode, resAsset.Header.Get("Content-Type"))
	}
	for _, want := range []string{"TownCrierEmotes", "Array.from(", "buildEmoteNode", "TownCrierEmotes.renderTextWithEmotes", "TownCrierEmotes.renderTranslatedWithEmotes"} {
		if !strings.Contains(string(assetRaw), want) {
			t.Errorf("/overlay/assets/emotes.js missing %q", want)
		}
	}

	resHTMLAsset, err := client.Get(baseURL + "/overlay/assets/chat.html")
	if err != nil {
		t.Fatalf("GET /overlay/assets/chat.html failed: %v", err)
	}
	_ = resHTMLAsset.Body.Close()
	if resHTMLAsset.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for /overlay/assets/chat.html, got %d", resHTMLAsset.StatusCode)
	}
	srv.SetAuthToken("")

	resPrev, err := client.Get(baseURL + "/overlay?preview=1")
	if err != nil {
		t.Fatalf("GET /overlay?preview=1 failed: %v", err)
	}
	prevRaw, _ := io.ReadAll(resPrev.Body)
	_ = resPrev.Body.Close()
	if resPrev.StatusCode != http.StatusOK || !strings.Contains(string(prevRaw), "cheermote-bits") || !strings.Contains(string(prevRaw), "Cheer100") || !strings.Contains(string(prevRaw), "appendChatEntry") {
		t.Fatalf("expected /overlay?preview=1 to include sample emotes and cheermotes")
	}

	srv.SetOverlayDesignerEnabled(true)
	resDes, err := client.Get(baseURL + "/overlay/designer")
	if err != nil {
		t.Fatalf("GET /overlay/designer failed: %v", err)
	}
	desRaw, _ := io.ReadAll(resDes.Body)
	_ = resDes.Body.Close()
	if resDes.StatusCode != http.StatusOK || !strings.Contains(string(desRaw), "cheermote-bits") || !strings.Contains(string(desRaw), `class="emote"`) {
		t.Fatalf("expected /overlay/designer preview to include sample emotes and cheermotes")
	}

	resSnap, err := client.Get(baseURL + "/api/overlay/chat")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat failed: %v", err)
	}
	var snap ChatOverlaySnapshot
	if err := json.NewDecoder(resSnap.Body).Decode(&snap); err != nil {
		_ = resSnap.Body.Close()
		t.Fatalf("decode /api/overlay/chat failed: %v", err)
	}
	_ = resSnap.Body.Close()
	if len(snap.Entries) == 0 || len(snap.Entries[0].Emotes) != 1 || snap.Entries[0].Emotes[0].Bits != 100 || snap.Entries[0].Emotes[0].Color != "#9c3ee8" {
		t.Fatalf("expected cheermote metadata in /api/overlay/chat response, got %+v", snap.Entries)
	}
}

func TestServerWildcardBindAddrAndLoopbackReachability(t *testing.T) {
	ctrl := &mockController{mode: "always", volume: 1.0}
	srv := NewServer(ctrl)
	if err := srv.Start("0.0.0.0", 0, ""); err != nil {
		t.Fatalf("Start(0.0.0.0) failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	port := srv.Port()
	if port <= 0 {
		t.Fatalf("expected valid port, got %d", port)
	}
	wantAddr := fmt.Sprintf("0.0.0.0:%d", port)
	if got := srv.Addr(); got != wantAddr {
		t.Fatalf("expected Addr()=%q, got %q", wantAddr, got)
	}
	if !srv.MatchesConfig("0.0.0.0", port) {
		t.Fatal("expected MatchesConfig(0.0.0.0, port) to be true")
	}
	if !srv.MatchesConfig("0.0.0.0", 0) {
		t.Fatal("expected MatchesConfig(0.0.0.0, 0) to be true")
	}
	if !srv.IsLoopbackBound() {
		t.Fatal("expected IsLoopbackBound() to be true for 0.0.0.0")
	}

	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/status", port))
	if err != nil {
		t.Fatalf("GET http://127.0.0.1:%d/api/status failed: %v", port, err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on loopback /api/status, got %d", res.StatusCode)
	}
}

func TestServerLastErrorRecordedAndCleared(t *testing.T) {
	ctrl := &mockController{mode: "always", volume: 1.0}
	srv := NewServer(ctrl)

	if err := srv.Start("203.0.113.1", 0, ""); err == nil {
		_ = srv.Stop()
		t.Fatal("expected Start on unassignable TEST-NET-3 IP 203.0.113.1 to fail")
	}
	if srv.LastError() == "" {
		t.Fatal("expected LastError() to be non-empty after failed Start")
	}
	if srv.IsRunning() {
		t.Fatal("expected IsRunning() to be false after failed Start")
	}

	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("recovery Start(127.0.0.1) failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()
	if srv.LastError() != "" {
		t.Fatalf("expected LastError() to clear after successful Start, got %q", srv.LastError())
	}
}

func TestWithLoopbackOnly(t *testing.T) {
	srv := NewServer(&mockController{mode: "always", volume: 1.0})
	handler := srv.withLoopbackOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for _, addr := range []string{"127.0.0.1:54321", "[::1]:54321"} {
		req := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for loopback %q, got %d", addr, rec.Code)
		}
	}

	for _, addr := range []string{"192.168.1.99:54321", ""} {
		req := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for non-loopback %q, got %d", addr, rec.Code)
		}
	}
}

func TestBroadcastOverlayChatReloadTargetsChatStreamOnly(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetFeatures(false, false, true)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Connect to /api/overlay/stream (chat SSE)
	chatReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/overlay/stream", nil)
	chatResp, err := http.DefaultClient.Do(chatReq)
	if err != nil {
		t.Fatalf("GET /api/overlay/stream failed: %v", err)
	}
	defer func() { _ = chatResp.Body.Close() }()
	chatReader := bufio.NewReader(chatResp.Body)
	if line, err := chatReader.ReadString('\n'); err != nil || !strings.Contains(line, ": connected") {
		t.Fatalf("expected : connected on /api/overlay/stream, got %q (err=%v)", line, err)
	}

	// Connect to /api/overlay/events (unified reload SSE)
	evReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/overlay/events", nil)
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatalf("GET /api/overlay/events failed: %v", err)
	}
	defer func() { _ = evResp.Body.Close() }()
	evReader := bufio.NewReader(evResp.Body)
	if line, err := evReader.ReadString('\n'); err != nil || !strings.Contains(line, ": connected") {
		t.Fatalf("expected : connected on /api/overlay/events, got %q (err=%v)", line, err)
	}

	// Verify /overlay unified HTML also includes chat_reload and fade markers
	resUni, err := http.Get(baseURL + "/overlay")
	if err != nil {
		t.Fatalf("GET /overlay failed: %v", err)
	}
	bodyUni, _ := io.ReadAll(resUni.Body)
	_ = resUni.Body.Close()
	for _, want := range []string{"chat_reload", "session_id", "fade_seconds", "#widgetChat .msg.fading"} {
		if !strings.Contains(string(bodyUni), want) {
			t.Fatalf("expected /overlay HTML to contain %q", want)
		}
	}

	// Broadcast chat_reload -> /api/overlay/stream receives it, /api/overlay/events does not
	srv.BroadcastOverlayChatReload(42)

	var gotChatLine string
	for {
		line, err := chatReader.ReadString('\n')
		if err != nil {
			t.Fatalf("read /api/overlay/stream failed: %v", err)
		}
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			gotChatLine = strings.TrimSpace(after)
			break
		}
	}
	var gotEv OverlayStreamEvent
	if err := json.Unmarshal([]byte(gotChatLine), &gotEv); err != nil {
		t.Fatalf("unmarshal chat_reload event: %v (raw=%q)", err, gotChatLine)
	}
	if gotEv.Kind != "chat_reload" || gotEv.SessionID != 42 {
		t.Fatalf("expected chat_reload with session_id=42, got %+v", gotEv)
	}

	evLineCh := make(chan string, 1)
	go func() {
		for {
			line, err := evReader.ReadString('\n')
			if err != nil {
				return
			}
			if strings.Contains(line, "reload") {
				evLineCh <- line
				return
			}
		}
	}()
	select {
	case unexpected := <-evLineCh:
		t.Fatalf("did not expect /api/overlay/events to receive reload on BroadcastOverlayChatReload, got %q", unexpected)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestOverlayAvatarEndpointTikTokLikesStreamAndQueryOverrides(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	srv.SetFeatures(false, false, true)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. /api/overlay/avatar redirect on hit & 404 on miss/invalid platform
	resHit, err := noRedirectClient.Get(baseURL + "/api/overlay/avatar?platform=twitch&user=alice")
	if err != nil {
		t.Fatalf("GET avatar hit: %v", err)
	}
	_ = resHit.Body.Close()
	if resHit.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 Found for twitch alice, got %d", resHit.StatusCode)
	}
	if loc := resHit.Header.Get("Location"); loc != "https://cdn.test/twitch-alice.png" {
		t.Fatalf("unexpected Location: %q", loc)
	}
	if cc := resHit.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age=3600") {
		t.Fatalf("expected Cache-Control max-age=3600, got %q", cc)
	}

	resMiss, err := noRedirectClient.Get(baseURL + "/api/overlay/avatar?platform=twitch&user=nobody")
	if err != nil {
		t.Fatalf("GET avatar miss: %v", err)
	}
	_ = resMiss.Body.Close()
	if resMiss.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on miss, got %d", resMiss.StatusCode)
	}

	resBadPlat, err := noRedirectClient.Get(baseURL + "/api/overlay/avatar?platform=youtube&user=alice")
	if err != nil {
		t.Fatalf("GET avatar bad platform: %v", err)
	}
	_ = resBadPlat.Body.Close()
	if resBadPlat.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on unsupported platform, got %d", resBadPlat.StatusCode)
	}

	// 1b. LocalAvatarProvider serves bytes directly for all 4 platforms with ETag / 304 and size=full|thumb.
	t.Run("LocalAvatarProvider", func(t *testing.T) {
		lc := &localAvatarMockController{mockController: newMockController()}
		lsrv := NewServer(lc)
		lsrv.SetOverlayMode("individual")
		lsrv.SetFeatures(false, false, true)
		if err := lsrv.Start("127.0.0.1", 0, ""); err != nil {
			t.Fatalf("Start local avatar server failed: %v", err)
		}
		defer func() { _ = lsrv.Stop() }()
		lBase := "http://" + lsrv.Addr()

		for _, plat := range []string{"twitch", "kick", "youtube", "tiktok"} {
			rFull, err := noRedirectClient.Get(lBase + "/api/overlay/avatar?platform=" + plat + "&user=alice&size=full")
			if err != nil {
				t.Fatalf("GET local avatar %s: %v", plat, err)
			}
			body, _ := io.ReadAll(rFull.Body)
			_ = rFull.Body.Close()
			if rFull.StatusCode != http.StatusOK {
				t.Fatalf("expected 200 for %s full avatar, got %d", plat, rFull.StatusCode)
			}
			if string(body) != "full-bytes-"+plat {
				t.Fatalf("unexpected body for %s full: %q", plat, string(body))
			}
			if gotCT := rFull.Header.Get("Content-Type"); gotCT != "image/png" {
				t.Fatalf("unexpected Content-Type for %s: %q", plat, gotCT)
			}
			etag := rFull.Header.Get("ETag")
			if etag == "" {
				t.Fatalf("missing ETag for %s", plat)
			}

			req304, _ := http.NewRequest(http.MethodGet, lBase+"/api/overlay/avatar?platform="+plat+"&user=alice&size=full", nil)
			req304.Header.Set("If-None-Match", etag)
			r304, err := noRedirectClient.Do(req304)
			if err != nil {
				t.Fatalf("GET 304 for %s: %v", plat, err)
			}
			_ = r304.Body.Close()
			if r304.StatusCode != http.StatusNotModified {
				t.Fatalf("expected 304 for %s matching ETag, got %d", plat, r304.StatusCode)
			}
		}

		rThumb, err := noRedirectClient.Get(lBase + "/api/overlay/avatar?platform=tiktok&user=alice&size=thumb")
		if err != nil {
			t.Fatalf("GET thumb avatar: %v", err)
		}
		thumbBody, _ := io.ReadAll(rThumb.Body)
		_ = rThumb.Body.Close()
		if rThumb.StatusCode != http.StatusOK || string(thumbBody) != "thumb-bytes-tiktok" {
			t.Fatalf("unexpected thumb response: status=%d body=%q", rThumb.StatusCode, string(thumbBody))
		}
		if cc := rThumb.Header.Get("Cache-Control"); cc != "private, max-age=300" {
			t.Fatalf("expected Cache-Control private, max-age=300, got %q", cc)
		}

		// Weak and comma-separated If-None-Match ETags should return 304.
		reqWeak, _ := http.NewRequest(http.MethodGet, lBase+"/api/overlay/avatar?platform=tiktok&user=alice&size=thumb", nil)
		reqWeak.Header.Set("If-None-Match", `"other", W/`+rThumb.Header.Get("ETag"))
		rWeak, err := noRedirectClient.Do(reqWeak)
		if err != nil {
			t.Fatalf("GET weak ETag 304: %v", err)
		}
		_ = rWeak.Body.Close()
		if rWeak.StatusCode != http.StatusNotModified {
			t.Fatalf("expected 304 for weak multi ETag, got %d", rWeak.StatusCode)
		}
		if !etagMatches("*", `"abc"`) || !etagMatches(`W/"abc"`, `"abc"`) || !etagMatches(`"x", "abc"`, `W/"abc"`) || etagMatches(`"x"`, `"abc"`) {
			t.Fatal("etagMatches helper returned unexpected result")
		}

		rMiss, err := noRedirectClient.Get(lBase + "/api/overlay/avatar?platform=tiktok&user=missing")
		if err != nil {
			t.Fatalf("GET missing local avatar: %v", err)
		}
		_ = rMiss.Body.Close()
		if rMiss.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for missing local avatar, got %d", rMiss.StatusCode)
		}
	})

	// 2. ?likes=1&likes_feed=1 and ?likes=0&likes_feed=0 query overrides
	resOn, err := http.Get(baseURL + "/api/overlay/chat?likes=1&likes_feed=1")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?likes=1: %v", err)
	}
	var snapOn ChatOverlaySnapshot
	_ = json.NewDecoder(resOn.Body).Decode(&snapOn)
	_ = resOn.Body.Close()
	if !snapOn.ShowTikTokLikesCounter || !snapOn.ShowTikTokLikesFeed {
		t.Fatalf("expected ShowTikTokLikesCounter and ShowTikTokLikesFeed true, got %+v", snapOn)
	}

	resOff, err := http.Get(baseURL + "/api/overlay/chat?likes=0&likes_feed=0")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?likes=0: %v", err)
	}
	var snapOff ChatOverlaySnapshot
	_ = json.NewDecoder(resOff.Body).Decode(&snapOff)
	_ = resOff.Body.Close()
	if snapOff.ShowTikTokLikesCounter || snapOff.ShowTikTokLikesFeed {
		t.Fatalf("expected ShowTikTokLikesCounter and ShowTikTokLikesFeed false, got %+v", snapOff)
	}

	// 3. BroadcastOverlayTikTokLikes over /api/overlay/stream
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/overlay/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/overlay/stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	if line, err := reader.ReadString('\n'); err != nil || !strings.Contains(line, ": connected") {
		t.Fatalf("expected : connected, got %q (err=%v)", line, err)
	}

	srv.BroadcastOverlayTikTokLikes("creator", 1234)
	var dataLine string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE: %v", err)
		}
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			dataLine = strings.TrimSpace(after)
			break
		}
	}
	var ev OverlayStreamEvent
	if err := json.Unmarshal([]byte(dataLine), &ev); err != nil {
		t.Fatalf("unmarshal SSE: %v", err)
	}
	if ev.Kind != "tiktok_likes" || ev.TikTokLikes == nil || ev.TikTokLikes.Channel != "creator" || ev.TikTokLikes.Total != 1234 {
		t.Fatalf("unexpected tiktok_likes SSE event: %+v", ev)
	}
}

func TestOverlayChatTikTokLikesModeOverridesAndTickerJSON(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	srv.SetFeatures(false, false, true)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	cases := []struct {
		query    string
		wantMode string
		wantFeed bool
	}{
		{query: "", wantMode: config.TikTokLikesModeOff, wantFeed: false},
		{query: "?likes_mode=ticker", wantMode: config.TikTokLikesModeTicker, wantFeed: true},
		{query: "?likes_mode=feed", wantMode: config.TikTokLikesModeFeed, wantFeed: true},
		{query: "?likes_mode=off", wantMode: config.TikTokLikesModeOff, wantFeed: false},
		{query: "?likes_feed=ticker", wantMode: config.TikTokLikesModeTicker, wantFeed: true},
		{query: "?likes_feed=feed&likes_mode=off", wantMode: config.TikTokLikesModeOff, wantFeed: false},
	}
	for _, tc := range cases {
		res, err := http.Get(baseURL + "/api/overlay/chat" + tc.query)
		if err != nil {
			t.Fatalf("GET /api/overlay/chat%s: %v", tc.query, err)
		}
		var snap ChatOverlaySnapshot
		if err := json.NewDecoder(res.Body).Decode(&snap); err != nil {
			_ = res.Body.Close()
			t.Fatalf("decode %s: %v", tc.query, err)
		}
		_ = res.Body.Close()
		if snap.TikTokLikesMode != tc.wantMode || snap.ShowTikTokLikesFeed != tc.wantFeed {
			t.Fatalf("query %q: got mode=%q feed=%v, want mode=%q feed=%v", tc.query, snap.TikTokLikesMode, snap.ShowTikTokLikesFeed, tc.wantMode, tc.wantFeed)
		}
	}

	ev := OverlayStreamEvent{
		Kind: "tiktok_like_ticker",
		TikTokLikeTicker: &TikTokLikeTickerEvent{
			ID:          "tt-like-ticker-1",
			Platform:    "tiktok",
			Channel:     "creator",
			UserName:    "arson",
			DisplayName: "Arson",
			Count:       30,
			Text:        "liked the stream (×30)",
		},
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal ticker event: %v", err)
	}
	var decoded OverlayStreamEvent
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal ticker event: %v", err)
	}
	if decoded.Kind != "tiktok_like_ticker" || decoded.TikTokLikeTicker == nil || decoded.TikTokLikeTicker.DisplayName != "Arson" || decoded.TikTokLikeTicker.Count != 30 {
		t.Fatalf("unexpected decoded ticker event: %+v", decoded)
	}
}

func TestOverlayChatSummaryPositionAndScrollDirection(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	srv.SetFeatures(false, false, true)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()

	// 1. Defaults: SummaryPosition = "bottom", ScrollDirection = "up"
	resDef, err := http.Get(baseURL + "/api/overlay/chat")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat default: %v", err)
	}
	var snapDef ChatOverlaySnapshot
	if err := json.NewDecoder(resDef.Body).Decode(&snapDef); err != nil {
		t.Fatalf("decode default chat snapshot: %v", err)
	}
	_ = resDef.Body.Close()
	if snapDef.SummaryPosition != config.SummaryPositionBottom {
		t.Fatalf("default SummaryPosition = %q, want %q", snapDef.SummaryPosition, config.SummaryPositionBottom)
	}
	if snapDef.ScrollDirection != config.ScrollDirectionUp {
		t.Fatalf("default ScrollDirection = %q, want %q", snapDef.ScrollDirection, config.ScrollDirectionUp)
	}

	resStyleDef, err := http.Get(baseURL + "/api/overlay/style")
	if err != nil {
		t.Fatalf("GET /api/overlay/style default: %v", err)
	}
	var styleDef OverlayStyleConfig
	if err := json.NewDecoder(resStyleDef.Body).Decode(&styleDef); err != nil {
		t.Fatalf("decode default style: %v", err)
	}
	_ = resStyleDef.Body.Close()
	if styleDef.ChatSummaryPosition != config.SummaryPositionBottom || styleDef.ChatScrollDirection != config.ScrollDirectionUp {
		t.Fatalf("unexpected default style metadata: summary=%q scroll=%q", styleDef.ChatSummaryPosition, styleDef.ChatScrollDirection)
	}

	// 2. Configured values propagate to both /api/overlay/chat and /api/overlay/style
	ctrl.mu.Lock()
	ctrl.chatSummaryPos = config.SummaryPositionTop
	ctrl.chatScrollDir = config.ScrollDirectionDown
	ctrl.mu.Unlock()

	resCfg, err := http.Get(baseURL + "/api/overlay/chat")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat configured: %v", err)
	}
	var snapCfg ChatOverlaySnapshot
	_ = json.NewDecoder(resCfg.Body).Decode(&snapCfg)
	_ = resCfg.Body.Close()
	if snapCfg.SummaryPosition != config.SummaryPositionTop || snapCfg.ScrollDirection != config.ScrollDirectionDown {
		t.Fatalf("expected configured top/down, got summary=%q scroll=%q", snapCfg.SummaryPosition, snapCfg.ScrollDirection)
	}

	resStyleCfg, err := http.Get(baseURL + "/api/overlay/style")
	if err != nil {
		t.Fatalf("GET /api/overlay/style configured: %v", err)
	}
	var styleCfg OverlayStyleConfig
	_ = json.NewDecoder(resStyleCfg.Body).Decode(&styleCfg)
	_ = resStyleCfg.Body.Close()
	if styleCfg.ChatSummaryPosition != config.SummaryPositionTop || styleCfg.ChatScrollDirection != config.ScrollDirectionDown {
		t.Fatalf("expected configured style metadata top/down, got summary=%q scroll=%q", styleCfg.ChatSummaryPosition, styleCfg.ChatScrollDirection)
	}

	// 3. Query overrides (?summary_pos=bottom&scroll=up and ?summary_pos=top&scroll=down)
	resOv1, err := http.Get(baseURL + "/api/overlay/chat?summary_pos=bottom&scroll=up")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?summary_pos=bottom&scroll=up: %v", err)
	}
	var snapOv1 ChatOverlaySnapshot
	_ = json.NewDecoder(resOv1.Body).Decode(&snapOv1)
	_ = resOv1.Body.Close()
	if snapOv1.SummaryPosition != config.SummaryPositionBottom || snapOv1.ScrollDirection != config.ScrollDirectionUp {
		t.Fatalf("expected query override bottom/up, got summary=%q scroll=%q", snapOv1.SummaryPosition, snapOv1.ScrollDirection)
	}

	ctrl.mu.Lock()
	ctrl.chatSummaryPos = ""
	ctrl.chatScrollDir = ""
	ctrl.mu.Unlock()

	resOv2, err := http.Get(baseURL + "/api/overlay/chat?summary_pos=top&scroll=down")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?summary_pos=top&scroll=down: %v", err)
	}
	var snapOv2 ChatOverlaySnapshot
	_ = json.NewDecoder(resOv2.Body).Decode(&snapOv2)
	_ = resOv2.Body.Close()
	if snapOv2.SummaryPosition != config.SummaryPositionTop || snapOv2.ScrollDirection != config.ScrollDirectionDown {
		t.Fatalf("expected query override top/down, got summary=%q scroll=%q", snapOv2.SummaryPosition, snapOv2.ScrollDirection)
	}
}

func TestOverlayChatGroupMessages(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	srv.SetFeatures(false, true, true)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. Default false in /api/overlay/chat and /api/overlay/style
	resDef, err := client.Get(baseURL + "/api/overlay/chat")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat default: %v", err)
	}
	var snapDef ChatOverlaySnapshot
	if err := json.NewDecoder(resDef.Body).Decode(&snapDef); err != nil {
		t.Fatalf("decode default chat snapshot: %v", err)
	}
	_ = resDef.Body.Close()
	if snapDef.GroupMessages {
		t.Fatal("expected default GroupMessages=false")
	}

	resStyleDef, err := client.Get(baseURL + "/api/overlay/style")
	if err != nil {
		t.Fatalf("GET /api/overlay/style default: %v", err)
	}
	var styleDef OverlayStyleConfig
	if err := json.NewDecoder(resStyleDef.Body).Decode(&styleDef); err != nil {
		t.Fatalf("decode default style: %v", err)
	}
	_ = resStyleDef.Body.Close()
	if styleDef.ChatGroupMessages {
		t.Fatal("expected default ChatGroupMessages=false")
	}

	// 2. Configured true propagates to both endpoints
	ctrl.mu.Lock()
	ctrl.chatGroupMsgs = true
	ctrl.mu.Unlock()

	resCfg, err := client.Get(baseURL + "/api/overlay/chat")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat configured: %v", err)
	}
	var snapCfg ChatOverlaySnapshot
	_ = json.NewDecoder(resCfg.Body).Decode(&snapCfg)
	_ = resCfg.Body.Close()
	if !snapCfg.GroupMessages {
		t.Fatal("expected configured GroupMessages=true")
	}

	resStyleCfg, err := client.Get(baseURL + "/api/overlay/style")
	if err != nil {
		t.Fatalf("GET /api/overlay/style configured: %v", err)
	}
	var styleCfg OverlayStyleConfig
	_ = json.NewDecoder(resStyleCfg.Body).Decode(&styleCfg)
	_ = resStyleCfg.Body.Close()
	if !styleCfg.ChatGroupMessages {
		t.Fatal("expected configured ChatGroupMessages=true")
	}

	// 3. Query overrides ?group=0 and ?group=1
	resOff, err := client.Get(baseURL + "/api/overlay/chat?group=0")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?group=0: %v", err)
	}
	var snapOff ChatOverlaySnapshot
	_ = json.NewDecoder(resOff.Body).Decode(&snapOff)
	_ = resOff.Body.Close()
	if snapOff.GroupMessages {
		t.Fatal("expected ?group=0 to override GroupMessages=false")
	}

	ctrl.mu.Lock()
	ctrl.chatGroupMsgs = false
	ctrl.mu.Unlock()

	resOn, err := client.Get(baseURL + "/api/overlay/chat?group=1")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat?group=1: %v", err)
	}
	var snapOn ChatOverlaySnapshot
	_ = json.NewDecoder(resOn.Body).Decode(&snapOn)
	_ = resOn.Body.Close()
	if !snapOn.GroupMessages {
		t.Fatal("expected ?group=1 to override GroupMessages=true")
	}

	// 4. Embedded chat.html, unified.html, and emotes.js include merged-card grouping helpers.
	for _, tc := range []struct {
		route string
		mode  string
		wants []string
	}{
		{route: "/overlay/chat", mode: "individual", wants: []string{"appendChatMessage", "groupMessages", ".msg-line"}},
		{route: "/overlay", mode: "unified", wants: []string{"appendChatMessage", "chatGroupMessages", "#widgetChat .msg-line"}},
		{route: "/overlay/assets/emotes.js", mode: "unified", wants: []string{"chatGroupKey", "appendChatMessage", "msg-grouped", "msg-line"}},
	} {
		srv.SetOverlayMode(tc.mode)
		res, err := client.Get(baseURL + tc.route)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.route, err)
		}
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		body := string(raw)
		for _, w := range tc.wants {
			if !strings.Contains(body, w) {
				t.Errorf("%s missing %q", tc.route, w)
			}
		}
	}
}

func TestCORSAndOriginHardening(t *testing.T) {
	ctrl := &mockController{mode: "always", volume: 1.0}
	srv := NewServer(ctrl)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	wsURL := "ws://" + srv.Addr() + "/ws"
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. Cross-origin HTTP request without auth token must be rejected with 403 and no ACAO header.
	reqEvil, _ := http.NewRequest(http.MethodGet, baseURL+"/api/status", nil)
	reqEvil.Header.Set("Origin", "https://evil.example.com")
	resEvil, err := client.Do(reqEvil)
	if err != nil {
		t.Fatalf("GET /api/status evil origin failed: %v", err)
	}
	_ = resEvil.Body.Close()
	if resEvil.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin /api/status without auth token, got %d", resEvil.StatusCode)
	}
	if acao := resEvil.Header.Get("Access-Control-Allow-Origin"); acao != "" {
		t.Fatalf("expected empty Access-Control-Allow-Origin on 403, got %q", acao)
	}

	// 2. Local loopback Origin is allowed and echoed instead of wildcard when unauthenticated.
	reqLocal, _ := http.NewRequest(http.MethodGet, baseURL+"/api/status", nil)
	reqLocal.Header.Set("Origin", "http://localhost:3000")
	resLocal, err := client.Do(reqLocal)
	if err != nil {
		t.Fatalf("GET /api/status local origin failed: %v", err)
	}
	_ = resLocal.Body.Close()
	if resLocal.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for loopback Origin /api/status, got %d", resLocal.StatusCode)
	}
	if acao := resLocal.Header.Get("Access-Control-Allow-Origin"); acao != "http://localhost:3000" {
		t.Fatalf("expected echoed Access-Control-Allow-Origin, got %q", acao)
	}

	// 3. Cross-origin WebSocket handshake without auth token must be rejected.
	wsCfgEvil, err := websocket.NewConfig(wsURL, "https://evil.example.com")
	if err != nil {
		t.Fatalf("NewConfig failed: %v", err)
	}
	if conn, dialErr := websocket.DialConfig(wsCfgEvil); dialErr == nil {
		_ = conn.Close()
		t.Fatal("expected cross-origin /ws handshake without auth token to fail")
	}

	// 4. Loopback WebSocket handshake without auth token succeeds.
	wsCfgLocal, err := websocket.NewConfig(wsURL, "http://127.0.0.1:8765")
	if err != nil {
		t.Fatalf("NewConfig local failed: %v", err)
	}
	connLocal, dialErr := websocket.DialConfig(wsCfgLocal)
	if dialErr != nil {
		t.Fatalf("expected loopback /ws handshake to succeed, got %v", dialErr)
	}
	_ = connLocal.Close()

	// 5. /debug/pprof/ must never emit Access-Control-Allow-Origin and must reject non-local Origins.
	reqPprofEvil, _ := http.NewRequest(http.MethodGet, baseURL+"/debug/pprof/", nil)
	reqPprofEvil.Header.Set("Origin", "https://evil.example.com")
	resPprofEvil, err := client.Do(reqPprofEvil)
	if err != nil {
		t.Fatalf("GET /debug/pprof/ evil origin failed: %v", err)
	}
	_ = resPprofEvil.Body.Close()
	if resPprofEvil.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin /debug/pprof/, got %d", resPprofEvil.StatusCode)
	}
	if acao := resPprofEvil.Header.Get("Access-Control-Allow-Origin"); acao != "" {
		t.Fatalf("expected no Access-Control-Allow-Origin on /debug/pprof/, got %q", acao)
	}

	reqPprofLocal, _ := http.NewRequest(http.MethodGet, baseURL+"/debug/pprof/", nil)
	resPprofLocal, err := client.Do(reqPprofLocal)
	if err != nil {
		t.Fatalf("GET /debug/pprof/ local failed: %v", err)
	}
	_ = resPprofLocal.Body.Close()
	if resPprofLocal.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for local /debug/pprof/, got %d", resPprofLocal.StatusCode)
	}
	if acao := resPprofLocal.Header.Get("Access-Control-Allow-Origin"); acao != "" {
		t.Fatalf("expected no Access-Control-Allow-Origin on /debug/pprof/ 200, got %q", acao)
	}

	// 6. With an auth token configured, cross-origin requests with valid Bearer token are allowed.
	srv.SetAuthToken("secret-token-123")
	reqAuthed, _ := http.NewRequest(http.MethodGet, baseURL+"/api/status", nil)
	reqAuthed.Header.Set("Origin", "https://remote.example.com")
	reqAuthed.Header.Set("Authorization", "Bearer secret-token-123")
	resAuthed, err := client.Do(reqAuthed)
	if err != nil {
		t.Fatalf("GET /api/status authed failed: %v", err)
	}
	_ = resAuthed.Body.Close()
	if resAuthed.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for authed cross-origin /api/status, got %d", resAuthed.StatusCode)
	}
	if acao := resAuthed.Header.Get("Access-Control-Allow-Origin"); acao != "*" {
		t.Fatalf("expected Access-Control-Allow-Origin=* when token configured, got %q", acao)
	}
}

func TestOverlayModerationBroadcastAndHTMLWiring(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	srv.SetFeatures(false, true, true)
	if err := srv.Start("127.0.0.1", 0, ""); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/overlay/stream", nil)
	if err != nil {
		t.Fatalf("new stream request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/overlay/stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	reader := bufio.NewReader(resp.Body)
	// Read initial ": connected\n\n"
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read connected line: %v", err)
	}
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read connected blank line: %v", err)
	}

	srv.BroadcastOverlayModeration(OverlayModerationEvent{
		Action:          string(chat.ModActionDeleteMessage),
		Platform:        "twitch",
		TargetMessageID: "msg-bad-1",
	})

	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE moderation line: %v", err)
	}
	if !strings.HasPrefix(line, "data: ") {
		t.Fatalf("expected SSE data line, got %q", line)
	}
	var got OverlayStreamEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &got); err != nil {
		t.Fatalf("unmarshal SSE moderation event: %v", err)
	}
	if got.Kind != "moderation" || got.Moderation == nil || got.Moderation.Action != "delete_message" || got.Moderation.TargetMessageID != "msg-bad-1" || got.Moderation.Platform != "twitch" {
		t.Fatalf("unexpected moderation SSE event: %+v", got)
	}

	// Verify embedded overlay HTML and emotes.js wire moderation removal helpers and data attributes.
	client := &http.Client{Timeout: 3 * time.Second}
	checkContains := func(path string, needles ...string) {
		t.Helper()
		res, err := client.Get(baseURL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		txt := string(body)
		for _, needle := range needles {
			if !strings.Contains(txt, needle) {
				t.Errorf("expected %s to contain %q", path, needle)
			}
		}
	}
	checkContains("/overlay/assets/emotes.js", "removeChatMessage", "removeChatUser", "clearChatPlatform", "handleChatModerationEvent", "dataset.platform", "dataset.kind", "dataset.sessionId", "dataset.userId", "dataset.userName")
	checkContains("/overlay/chat", "handleChatModerationEvent", "ev.force")
	srv.SetOverlayMode("unified")
	checkContains("/overlay", "handleChatModerationEvent", "ev.force")
}

type blockingSSERecorder struct {
	mu           sync.Mutex
	header       http.Header
	status       int
	buf          bytes.Buffer
	firstFlush   bool
	connectedCh  chan struct{}
	releaseCh    chan struct{}
	reloadSeenCh chan struct{}
	reloadSignaled bool
}

func newBlockingSSERecorder() *blockingSSERecorder {
	return &blockingSSERecorder{
		header:       make(http.Header),
		connectedCh:  make(chan struct{}),
		releaseCh:    make(chan struct{}),
		reloadSeenCh: make(chan struct{}),
	}
}

func (b *blockingSSERecorder) Header() http.Header { return b.header }

func (b *blockingSSERecorder) WriteHeader(code int) {
	b.mu.Lock()
	b.status = code
	b.mu.Unlock()
}

func (b *blockingSSERecorder) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.buf.Write(p)
	s := b.buf.String()
	if !b.reloadSignaled && (strings.Contains(s, `"kind":"chat_reload"`) || strings.Contains(s, `"kind":"reload"`)) {
		b.reloadSignaled = true
		close(b.reloadSeenCh)
	}
	b.mu.Unlock()
	return n, err
}

func (b *blockingSSERecorder) Flush() {
	b.mu.Lock()
	isFirst := !b.firstFlush
	b.firstFlush = true
	b.mu.Unlock()
	if isFirst {
		close(b.connectedCh)
		<-b.releaseCh
	}
}

func TestOverlayModerationSaturatedSubscriberCoalescesAndDelivers(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("individual")
	srv.SetFeatures(false, true, true)
	srv.stopCh = make(chan struct{})
	defer close(srv.stopCh)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/overlay/stream", nil).WithContext(ctx)
	rec := newBlockingSSERecorder()

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		srv.handleAPIOverlayStream(rec, req)
	}()

	select {
	case <-rec.connectedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE handler initial Flush")
	}

	srv.overlaySubsMu.Lock()
	var liveSub *overlaySubscriber
	for _, s := range srv.overlaySubs {
		if s.chatStream {
			liveSub = s
			break
		}
	}
	srv.overlaySubsMu.Unlock()
	if liveSub == nil {
		t.Fatal("live SSE subscriber not registered")
	}

	// Fill buffer with non-chat control events + chat appends that MUST survive coalescing.
	liveSub.ch <- OverlayStreamEvent{Kind: "plugin_style", PluginStyle: &PluginOverlayStyleEvent{PluginUUID: "plug-1"}}
	liveSub.ch <- OverlayStreamEvent{Kind: "tiktok_likes", TikTokLikes: &TikTokLikesUpdate{Channel: "ch", Total: 77}}
	liveSub.ch <- OverlayStreamEvent{Kind: "tiktok_like_ticker", TikTokLikeTicker: &TikTokLikeTickerEvent{ID: "tt-1", Channel: "ch", Count: 5}}
	for len(liveSub.ch) < cap(liveSub.ch) {
		liveSub.ch <- OverlayStreamEvent{Kind: "append", EventID: fmt.Sprintf("stale-pre-mod-%d", len(liveSub.ch))}
	}

	// Send moderation AND a subsequent BroadcastOverlayReload while already saturated
	// to verify reload is promoted via pendingFullReload and never silently dropped.
	srv.BroadcastOverlayModeration(OverlayModerationEvent{
		Action:    string(chat.ModActionClearChat),
		Platform:  "twitch",
		SessionID: 1,
	})
	srv.BroadcastOverlayReload()

	// Verify sendChatEvent also triggers pendingChatReload on OutcomeDroppedModeration when saturated.
	outcomeSub := &overlaySubscriber{
		ch:         make(chan OverlayStreamEvent, 1),
		chatStream: true,
		modNotify:  make(chan struct{}, 1),
	}
	outcomeSub.ch <- OverlayStreamEvent{Kind: "append", EventID: "fill"}
	outcomeSub.sendChatEvent(OverlayStreamEvent{
		Kind:    string(eventlog.LiveUpdateOutcome),
		EventID: "drop-1",
		Update:  &eventlog.OutcomeUpdate{Outcome: eventlog.OutcomeDroppedModeration},
	})
	if !outcomeSub.pendingChatReload {
		t.Fatal("expected sendChatEvent saturation on OutcomeDroppedModeration to set pendingChatReload")
	}

	// Send a bounded burst of concurrent appends before releasing the SSE writer.
	prodDone := make(chan struct{})
	go func() {
		defer close(prodDone)
		for i := range 200 {
			liveSub.sendChatEvent(OverlayStreamEvent{Kind: "append", EventID: fmt.Sprintf("flood-%d", i)})
		}
	}()
	<-prodDone
	close(rec.releaseCh)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		out := rec.buf.String()
		rec.mu.Unlock()
		if strings.Contains(out, `"kind":"reload"`) &&
			strings.Contains(out, `"kind":"plugin_style"`) &&
			strings.Contains(out, `"kind":"tiktok_likes"`) &&
			strings.Contains(out, `"kind":"tiktok_like_ticker"`) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE handler exit")
	}

	rec.mu.Lock()
	out := rec.buf.String()
	rec.mu.Unlock()
	if !strings.Contains(out, `"kind":"reload"`) {
		t.Fatalf("expected chat_reload promoted to full reload when BroadcastOverlayReload arrived while saturated, got %q", out)
	}
	if !strings.Contains(out, `"kind":"plugin_style"`) || !strings.Contains(out, `"kind":"tiktok_likes"`) || !strings.Contains(out, `"kind":"tiktok_like_ticker"`) {
		t.Fatalf("expected plugin_style, tiktok_likes, and tiktok_like_ticker preserved across saturation drain, got %q", out)
	}
	if strings.Contains(out, "stale-pre-mod") {
		t.Fatalf("expected zero stale buffered appends emitted alongside reload, got %q", out)
	}
	reloadIdx := strings.Index(out, `"kind":"reload"`)
	if firstFloodIdx := strings.Index(out, `"flood-`); firstFloodIdx >= 0 && firstFloodIdx < reloadIdx {
		t.Fatalf("expected no flooded chat appends before reload, got %q", out)
	}
}

func TestOverlayModerationUnifiedModeSSEStream(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetOverlayMode("unified")
	srv.SetFeatures(true, true, true)
	srv.stopCh = make(chan struct{})
	defer close(srv.stopCh)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/overlay/stream", nil).WithContext(ctx)
	rec := newBlockingSSERecorder()

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		srv.handleAPIOverlayStream(rec, req)
	}()
	select {
	case <-rec.connectedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unified SSE initial flush")
	}
	close(rec.releaseCh)

	srv.BroadcastOverlayModeration(OverlayModerationEvent{
		Action:         string(chat.ModActionBanUser),
		Platform:       "twitch",
		SessionID:      5,
		UntilUnixMs:    123456789,
		TargetUserID:   "UCabc",
		TargetUserName: "troll",
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		got := rec.buf.String()
		rec.mu.Unlock()
		if strings.Contains(got, `"kind":"moderation"`) && strings.Contains(got, `"until_unix_ms":123456789`) {
			cancel()
			<-doneCh
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-doneCh
	rec.mu.Lock()
	defer rec.mu.Unlock()
	t.Fatalf("expected unified SSE stream to receive ban_user moderation event, got %q", rec.buf.String())
}

func TestOverlayEmotesJSModerationDOMBehavior(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	jsTest := `
const assert = require('assert');
const fs = require('fs');
const vm = require('vm');

class ClassList {
  constructor(el) { this.el = el; this.set = new Set(); }
  _sync() { this.el.className = Array.from(this.set).join(' '); }
  add(...names) { names.forEach(n => n && this.set.add(n)); this._sync(); }
  remove(...names) { names.forEach(n => this.set.delete(n)); this._sync(); }
  contains(name) { return this.set.has(name); }
  toggle(name, force) {
    if (force === undefined) force = !this.set.has(name);
    if (force) this.set.add(name); else this.set.delete(name);
    this._sync();
    return force;
  }
}

function matchesSelector(el, sel) {
  sel = sel.trim();
  if (sel.includes(',')) return sel.split(',').some(p => matchesSelector(el, p));
  const idMatch = sel.match(/^\[data-id="([^"]*)"\]$/);
  if (idMatch) return (el.dataset.id || '') === idMatch[1].replace(/\\(.)/g, '$1');
  if (sel === '.msg-line') return el.classList.contains('msg-line');
  if (sel === '.msg-line:not(.fading)') return el.classList.contains('msg-line') && !el.classList.contains('fading');
  if (sel === '.msg:not(.msg-grouped)') return el.classList.contains('msg') && !el.classList.contains('msg-grouped');
  if (sel === '.msg-head') return el.classList.contains('msg-head');
  if (sel === '.user') return el.classList.contains('user');
  if (sel === '.status') return el.classList.contains('status');
  return false;
}

class FakeEl {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.children = [];
    this.parentNode = null;
    this.dataset = {};
    this.style = { setProperty() {}, removeProperty() {} };
    this._className = '';
    this.classList = new ClassList(this);
    this.textContent = '';
  }
  get className() { return this._className; }
  set className(v) {
    this._className = String(v || '');
    this.classList.set = new Set(this._className.split(/\s+/).filter(Boolean));
  }
  get firstChild() { return this.children[0] || null; }
  get firstElementChild() { return this.children[0] || null; }
  get lastElementChild() { return this.children[this.children.length - 1] || null; }
  get nextSibling() {
    if (!this.parentNode) return null;
    const i = this.parentNode.children.indexOf(this);
    return i >= 0 && i + 1 < this.parentNode.children.length ? this.parentNode.children[i + 1] : null;
  }
  appendChild(ch) {
    if (ch.parentNode) ch.parentNode.removeChild(ch);
    ch.parentNode = this;
    this.children.push(ch);
    return ch;
  }
  insertBefore(ch, ref) {
    if (ch.parentNode) ch.parentNode.removeChild(ch);
    ch.parentNode = this;
    const i = ref ? this.children.indexOf(ref) : -1;
    if (i >= 0) this.children.splice(i, 0, ch); else this.children.push(ch);
    return ch;
  }
  removeChild(ch) {
    const i = this.children.indexOf(ch);
    if (i >= 0) { this.children.splice(i, 1); ch.parentNode = null; }
    return ch;
  }
  querySelectorAll(sel) {
    const out = [];
    const walk = node => {
      for (const ch of node.children) {
        if (matchesSelector(ch, sel)) out.push(ch);
        walk(ch);
      }
    };
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

const document = {
  createElement: tag => new FakeEl(tag),
  createTextNode: text => { const n = new FakeEl('#text'); n.textContent = text; return n; },
};
const CSS = { escape: s => String(s).replace(/(["\\])/g, '\\$1') };
const window = {};
vm.runInNewContext(fs.readFileSync('overlays/emotes.js', 'utf8'), { window, document, CSS, console, setTimeout, clearTimeout, URLSearchParams, Object, Array, Set, Number, String, Math });
const O = window.TownCrierOverlay;

// Fake timer queue to verify zombie fade timer cancellation.
let nextTid = 1;
const timers = new Map();
const scheduleFade = (fn, ms) => { const id = nextTid++; timers.set(id, { fn, ms }); return id; };
const cancelFade = id => { timers.delete(id); };
const flushAllTimers = () => {
  let guard = 0;
  while (timers.size > 0 && guard++ < 50) {
    const batch = Array.from(timers.entries());
    for (const [id, t] of batch) {
      if (!timers.has(id)) continue;
      timers.delete(id);
      t.fn();
    }
  }
};

// 1. Grouped card: removing line 1 promotes header to line 2 and cancels line 1's fade timer.
const feed = new FakeEl('div');
O.appendChatMessage({ feed, entry: { id: 'g1', platform: 'twitch', kind: 'message', session_id: 2, user_id: '10', user_name: 'alice', raw_text: 'one' }, groupMessages: true, remMs: 5000, scheduleFade, cancelFade });
O.appendChatMessage({ feed, entry: { id: 'g2', platform: 'twitch', kind: 'message', session_id: 2, user_id: '10', user_name: 'alice', raw_text: 'two' }, groupMessages: true, remMs: -1, scheduleFade, cancelFade });
assert.strictEqual(feed.children.length, 1);
assert.strictEqual(timers.size, 1);
assert.strictEqual(O.removeChatMessage(feed, 'g1'), true);
assert.strictEqual(timers.size, 0, 'removing grouped line 1 must cancel its fade timer');
const gCard = feed.firstElementChild;
assert.ok(gCard && gCard.querySelector('.msg-head'), 'header must promote to surviving line g2');
assert.strictEqual(gCard.querySelectorAll('.msg-line').length, 1);
flushAllTimers();
assert.strictEqual(feed.children.length, 1, 'g2 must survive after cancelled timer flush');
// Removing sole remaining line removes empty grouped card wrapper.
assert.strictEqual(O.removeChatMessage(feed, 'g2'), true);
assert.strictEqual(feed.children.length, 0, 'empty .msg-grouped card must be removed');

// 2. Ungrouped row: removing cancels fade timer cleanly.
O.appendChatMessage({ feed, entry: { id: 'u1', platform: 'twitch', kind: 'message', session_id: 2, user_id: '20', user_name: 'bob', raw_text: 'hi' }, remMs: 5000, scheduleFade, cancelFade });
assert.strictEqual(timers.size, 1);
assert.strictEqual(O.handleChatModerationEvent(feed, { kind: 'outcome', event_id: 'u1', update: { outcome: 'dropped_moderation' } }), true);
assert.strictEqual(timers.size, 0, 'removing ungrouped row must cancel its fade timer');
assert.strictEqual(feed.children.length, 0);

// 3. Separate user_id/user_name namespaces, kind='message' preservation, session scoping, empty-platform guard.
O.appendChatMessage({ feed, entry: { id: 'm-troll', platform: 'twitch', kind: 'message', session_id: 2, user_id: '200', user_name: 'troll', raw_text: 'bad' } });
O.appendChatMessage({ feed, entry: { id: 'm-legacy', platform: 'twitch', kind: 'message', session_id: 2, user_id: '', user_name: 'troll', raw_text: 'legacy bad' } });
O.appendChatMessage({ feed, entry: { id: 'm-collide', platform: 'twitch', kind: 'message', session_id: 2, user_id: '300', user_name: '200', raw_text: 'numeric name innocent' } });
O.appendChatMessage({ feed, entry: { id: 'm-old-sess', platform: 'twitch', kind: 'message', session_id: 1, user_id: '200', user_name: 'troll', raw_text: 'old session' } });
O.appendChatMessage({ feed, entry: { id: 'm-sub', platform: 'twitch', kind: 'sub', session_id: 2, user_id: '200', user_name: 'troll', raw_text: 'subscribed!', is_paid_or_event: true } });
O.appendChatMessage({ feed, entry: { id: 'm-yt', platform: 'youtube', kind: 'message', session_id: 2, user_id: '200', user_name: 'troll', raw_text: 'yt msg' } });

assert.strictEqual(O.handleChatModerationEvent(feed, { kind: 'moderation', moderation: { action: 'ban_user', platform: 'twitch', session_id: 2, target_user_id: '200', target_user_name: '@troll' } }), true);
assert.strictEqual(feed.querySelector('[data-id="m-troll"]'), null);
assert.strictEqual(feed.querySelector('[data-id="m-legacy"]'), null);
assert.ok(feed.querySelector('[data-id="m-collide"]'), 'numeric username collision must survive');
assert.ok(feed.querySelector('[data-id="m-old-sess"]'), 'prior session row must survive');
assert.ok(feed.querySelector('[data-id="m-sub"]'), 'subscription row must survive');
assert.ok(feed.querySelector('[data-id="m-yt"]'), 'other platform row must survive');

// Empty-platform clear_chat must NOT wipe all platforms.
assert.strictEqual(O.clearChatPlatform(feed, ''), 0);
assert.ok(feed.querySelector('[data-id="m-collide"]'));
assert.ok(feed.querySelector('[data-id="m-yt"]'));

// Scoped twitch clear_chat removes m-collide only, preserving sub, old session, and youtube.
assert.strictEqual(O.handleChatModerationEvent(feed, { kind: 'moderation', moderation: { action: 'clear_chat', platform: 'twitch', session_id: 2 } }), true);
assert.strictEqual(feed.querySelector('[data-id="m-collide"]'), null);
assert.ok(feed.querySelector('[data-id="m-old-sess"]'));
assert.ok(feed.querySelector('[data-id="m-sub"]'));
assert.ok(feed.querySelector('[data-id="m-yt"]'));

// Unscoped session_id=0 with since_unix_ms removes only rows created at/after since_unix_ms (never prior history).
const floorMs = Date.parse('2026-12-26T10:00:00Z');
O.appendChatMessage({ feed, entry: { id: 'hist-0', platform: 'twitch', kind: 'message', session_id: 0, created_at: '2026-12-26T09:00:00Z', user_id: '70', user_name: 'hist', raw_text: 'old' } });
O.appendChatMessage({ feed, entry: { id: 'new-0', platform: 'twitch', kind: 'message', session_id: 0, created_at: '2026-12-26T10:05:00Z', user_id: '71', user_name: 'fresh', raw_text: 'new' } });
assert.strictEqual(O.clearChatPlatform(feed, 'twitch', 0, 0), 0, 'completely unscoped clear must remove nothing');
assert.strictEqual(O.clearChatPlatform(feed, 'twitch', 0, floorMs), 1);
assert.ok(feed.querySelector('[data-id="hist-0"]'), 'pre-floor row must survive');
assert.strictEqual(feed.querySelector('[data-id="new-0"]'), null, 'at/after-floor row must be removed');
// Outcome moderation_event also removes visible row.
assert.strictEqual(O.handleChatModerationEvent(feed, { kind: 'outcome', event_id: 'hist-0', update: { outcome: 'moderation_event' } }), true);
assert.strictEqual(feed.querySelector('[data-id="hist-0"]'), null);

// 4. Defense-in-depth: appendChatMessage refuses moderated/held/action entries directly.
const beforeLen = feed.children.length;
O.appendChatMessage({ feed, entry: { id: 'rej-held', platform: 'twitch', kind: 'message', outcome: 'held_for_review', raw_text: 'x' } });
O.appendChatMessage({ feed, entry: { id: 'rej-drop', platform: 'twitch', kind: 'message', outcome: 'dropped_moderation', raw_text: 'x' } });
O.appendChatMessage({ feed, entry: { id: 'rej-mev', platform: 'twitch', kind: 'message', outcome: 'moderation_event', raw_text: 'x' } });
O.appendChatMessage({ feed, entry: { id: 'rej-kind', platform: 'twitch', kind: 'moderation', outcome: 'spoken', raw_text: 'x' } });
assert.strictEqual(feed.children.length, beforeLen, 'moderated entries must never append');

// 5. removeChatUser requires non-empty platform and separates user_id==user_name from different user_id.
O.appendChatMessage({ feed, entry: { id: 'same-id-name-diff-uid', platform: 'twitch', kind: 'message', session_id: 2, user_id: '999', user_name: '200', raw_text: 'keep me' } });
assert.strictEqual(O.removeChatUser(feed, '', '999', '200', 2, 0), 0, 'empty platform must not remove users');
assert.strictEqual(O.removeChatUser(feed, 'twitch', '200', '200', 2, 0), 0, 'user_id=200 must not collide with user_id=999 user_name=200');
assert.ok(feed.querySelector('[data-id="same-id-name-diff-uid"]'));

// 6. trimChatFeed cancels fade timers on evicted ungrouped and single-line grouped rows.
const trimFeed = new FakeEl('div');
timers.clear();
O.appendChatMessage({ feed: trimFeed, entry: { id: 'tu1', platform: 'twitch', kind: 'message', session_id: 2, user_id: '1', user_name: 'a', raw_text: 'one' }, maxRows: 1, remMs: 5000, scheduleFade, cancelFade });
assert.strictEqual(timers.size, 1);
O.appendChatMessage({ feed: trimFeed, entry: { id: 'tu2', platform: 'twitch', kind: 'message', session_id: 2, user_id: '2', user_name: 'b', raw_text: 'two' }, maxRows: 1, remMs: -1, scheduleFade, cancelFade });
assert.strictEqual(timers.size, 0, 'evicting ungrouped row must cancel its fade timer');
const trimGrpFeed = new FakeEl('div');
timers.clear();
O.appendChatMessage({ feed: trimGrpFeed, entry: { id: 'tg1', platform: 'twitch', kind: 'message', session_id: 2, user_id: '1', user_name: 'a', raw_text: 'one' }, groupMessages: true, maxRows: 1, remMs: 5000, scheduleFade, cancelFade });
assert.strictEqual(timers.size, 1);
O.appendChatMessage({ feed: trimGrpFeed, entry: { id: 'tg2', platform: 'twitch', kind: 'message', session_id: 2, user_id: '2', user_name: 'b', raw_text: 'two' }, groupMessages: true, maxRows: 1, remMs: -1, scheduleFade, cancelFade });
assert.strictEqual(timers.size, 0, 'evicting single-line grouped card must cancel its fade timer');

// 7. until_unix_ms cutoff, session_id=0 vs active session scoping, case-sensitive user_id, multi-@ username, and platform-scoped delete.
const scFeed = new FakeEl('div');
const tBase = Date.parse('2026-12-26T10:00:00Z');
O.appendChatMessage({ feed: scFeed, entry: { id: 'ended-s1', platform: 'twitch', kind: 'message', session_id: 1, created_at: new Date(tBase + 1000).toISOString(), user_id: 'UCabc', user_name: 'alice', raw_text: 's1' } });
O.appendChatMessage({ feed: scFeed, entry: { id: 'pre-0', platform: 'twitch', kind: 'message', session_id: 0, created_at: new Date(tBase + 2000).toISOString(), user_id: 'UCabc', user_name: 'alice', raw_text: 'pre' } });
O.appendChatMessage({ feed: scFeed, entry: { id: 'upper-uid', platform: 'twitch', kind: 'message', session_id: 2, created_at: new Date(tBase + 3000).toISOString(), user_id: 'UCABC', user_name: 'bob', raw_text: 'upper' } });
O.appendChatMessage({ feed: scFeed, entry: { id: 'after-until', platform: 'twitch', kind: 'message', session_id: 2, created_at: new Date(tBase + 9000).toISOString(), user_id: 'UCabc', user_name: 'alice', raw_text: 'after' } });
O.appendChatMessage({ feed: scFeed, entry: { id: 'multi-at', platform: 'twitch', kind: 'message', session_id: 2, created_at: new Date(tBase + 3000).toISOString(), user_id: '', user_name: '@@Troll', raw_text: 'legacy' } });
O.appendChatMessage({ feed: scFeed, entry: { id: 'yt-same-id', platform: 'youtube', kind: 'message', session_id: 2, created_at: new Date(tBase + 3000).toISOString(), user_id: 'z', user_name: 'z', raw_text: 'yt' } });
// session_id=0 clear with since_unix_ms must NOT remove ended session_id=1 row.
assert.strictEqual(O.handleChatModerationEvent(scFeed, { kind: 'moderation', moderation: { action: 'clear_chat', platform: 'twitch', session_id: 0, since_unix_ms: tBase, until_unix_ms: tBase + 5000 } }), true);
assert.ok(scFeed.querySelector('[data-id="ended-s1"]'), 'ended session_id=1 must survive post-stream clear');
assert.strictEqual(scFeed.querySelector('[data-id="pre-0"]'), null, 'pre-stream session_id=0 must be cleared');
// Re-add pre-0 and test active session_id=2 ban with case-sensitive user_id and until_unix_ms.
O.appendChatMessage({ feed: scFeed, entry: { id: 'pre-0-b', platform: 'twitch', kind: 'message', session_id: 0, created_at: new Date(tBase + 2000).toISOString(), user_id: 'UCabc', user_name: 'alice', raw_text: 'pre2' } });
assert.strictEqual(O.handleChatModerationEvent(scFeed, { kind: 'moderation', moderation: { action: 'ban_user', platform: 'twitch', session_id: 2, since_unix_ms: tBase, until_unix_ms: tBase + 5000, target_user_id: 'UCabc', target_user_name: 'alice' } }), true);
assert.strictEqual(scFeed.querySelector('[data-id="pre-0-b"]'), null, 'active session ban must cover current-run pre-stream row');
assert.ok(scFeed.querySelector('[data-id="upper-uid"]'), 'case-sensitive UCABC must survive ban of UCabc');
assert.ok(scFeed.querySelector('[data-id="after-until"]'), 'row after until_unix_ms must survive');
// Multi-@ legacy username removal.
assert.strictEqual(O.removeChatUser(scFeed, 'twitch', '', 'troll', 2, tBase, tBase + 5000), 1);
assert.strictEqual(scFeed.querySelector('[data-id="multi-at"]'), null);
// Platform-scoped delete_message does not remove mismatched platform.
assert.strictEqual(O.removeChatMessage(scFeed, 'yt-same-id', 'twitch'), false);
assert.ok(scFeed.querySelector('[data-id="yt-same-id"]'));
assert.strictEqual(O.removeChatMessage(scFeed, 'yt-same-id', 'youtube'), true);
assert.strictEqual(scFeed.querySelector('[data-id="yt-same-id"]'), null);
// Missing or malformed created_at stamps createdAtMs='0' (never Date.now()), so ban_user/clear_chat fail closed even when until_unix_ms is in the past.
O.appendChatMessage({ feed: scFeed, entry: { id: 'no-ts-0', platform: 'twitch', kind: 'message', session_id: 0, user_id: '77', user_name: 'nots', raw_text: 'no ts' } });
O.appendChatMessage({ feed: scFeed, entry: { id: 'bad-ts-s2', platform: 'twitch', kind: 'message', session_id: 2, created_at: 'not-a-date', user_id: '78', user_name: 'badts', raw_text: 'bad ts' } });
assert.strictEqual(scFeed.querySelector('[data-id="no-ts-0"]').dataset.createdAtMs, '0');
assert.strictEqual(scFeed.querySelector('[data-id="bad-ts-s2"]').dataset.createdAtMs, '0');
assert.strictEqual(O.removeChatUser(scFeed, 'twitch', '78', 'badts', 2, tBase, tBase + 5000), 1);
assert.strictEqual(scFeed.querySelector('[data-id="bad-ts-s2"]'), null, 'malformed created_at row in matching session must fail closed under past until_unix_ms');
assert.strictEqual(O.clearChatPlatform(scFeed, 'twitch', 0, tBase, tBase + 5000), 1);
assert.strictEqual(scFeed.querySelector('[data-id="no-ts-0"]'), null, 'missing created_at session_id=0 row must fail closed under past until_unix_ms');
console.log('DOM_TESTS_OK');
`
	cmd := exec.Command(nodePath, "-e", jsTest)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("node DOM test failed: %v\n%s", runErr, string(out))
	}
	if !strings.Contains(string(out), "DOM_TESTS_OK") {
		t.Fatalf("unexpected node DOM test output: %s", string(out))
	}
}

