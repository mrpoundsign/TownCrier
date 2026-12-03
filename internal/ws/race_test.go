package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type raceOverlayCtrl struct {
	*mockController
	subStyleMu  sync.Mutex
	subCustom   string
	subStyle    string
	pluginStyle map[string]config.PluginOverlayStyle
}

func newRaceOverlayCtrl() *raceOverlayCtrl {
	return &raceOverlayCtrl{
		mockController: newMockController(),
		pluginStyle:    make(map[string]config.PluginOverlayStyle),
	}
}

func (r *raceOverlayCtrl) SnapshotOverlaySubtitles() SubtitleOverlaySnapshot {
	return SubtitleOverlaySnapshot{
		Position:        "bottom",
		Align:           "center",
		FadeSeconds:     5,
		Scale:           100,
		PartialMode:     "italic",
		TargetLanguages: []string{"en", "tl"},
	}
}

func (r *raceOverlayCtrl) GetSubtitlesOverlayStyle() (string, string) {
	r.subStyleMu.Lock()
	defer r.subStyleMu.Unlock()
	return r.subCustom, r.subStyle
}

func (r *raceOverlayCtrl) SaveSubtitlesOverlayStyle(customCSS, styleJSON string) error {
	r.subStyleMu.Lock()
	r.subCustom = customCSS
	r.subStyle = styleJSON
	r.subStyleMu.Unlock()
	return nil
}

func (r *raceOverlayCtrl) ListPluginOverlayWidgets() []PluginOverlayWidget {
	r.subStyleMu.Lock()
	defer r.subStyleMu.Unlock()
	st := r.pluginStyle["com.example.race:widget"]
	return []PluginOverlayWidget{
		{
			Key:               PluginWidgetLayoutKey("com.example.race", "widget"),
			PluginUUID:        "com.example.race",
			PluginName:        "RacePlugin",
			WidgetID:          "widget",
			Name:              "Race Widget",
			DefaultW:          30,
			DefaultH:          20,
			MinW:              10,
			MinH:              8,
			DefaultVisible:    true,
			SupportsHostTheme: true,
			AllowCustomCSS:    true,
			Style:             st,
		},
	}
}

func (r *raceOverlayCtrl) GetPluginOverlayStyle(pluginUUID, widgetID string) config.PluginOverlayStyle {
	r.subStyleMu.Lock()
	defer r.subStyleMu.Unlock()
	return r.pluginStyle[PluginOverlayStyleStorageKey(pluginUUID, widgetID)]
}

func (r *raceOverlayCtrl) SavePluginOverlayStyle(pluginUUID, widgetID string, style config.PluginOverlayStyle) error {
	r.subStyleMu.Lock()
	r.pluginStyle[PluginOverlayStyleStorageKey(pluginUUID, widgetID)] = style
	r.subStyleMu.Unlock()
	return nil
}

func (r *raceOverlayCtrl) GetPluginOverlayAsset(_ context.Context, _, assetPath string) (string, []byte, bool, error) {
	if assetPath == "index.html" {
		return "text/html; charset=utf-8", []byte("<html></html>"), true, nil
	}
	return "", nil, false, nil
}

func TestServerSSEBroadcastAndStopRace(t *testing.T) {
	ctrl := newRaceOverlayCtrl()
	srv := NewServer(ctrl)
	srv.SetFeatures(true, true, true)
	srv.SetSubtitlesOverlayEnabled(true)
	srv.SetOverlayDesignerEnabled(true)
	require.NoError(t, srv.Start("127.0.0.1", 0, "race-token"))
	defer func() { _ = srv.Stop() }()

	baseURL := "http://" + srv.Addr()
	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
	}

	// Open persistent SSE connections across all 4 streaming endpoints.
	ssePaths := []string{
		"/api/overlay/stream?token=race-token",
		"/api/overlay/events?token=race-token",
		"/api/overlay/subtitles/stream?token=race-token",
		"/plugins/com.example.race/events?widget=widget&token=race-token",
	}

	sseCtx := t.Context()

	var sseWg sync.WaitGroup
	sseReady := make(chan struct{}, len(ssePaths))
	for _, p := range ssePaths {
		sseWg.Add(1)
		go func(path string) {
			defer sseWg.Done()
			req, reqErr := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+path, nil)
			if reqErr != nil {
				return
			}
			resp, doErr := client.Do(req)
			if doErr != nil {
				return
			}
			sseReady <- struct{}{}
			buf := make([]byte, 1024)
			for {
				if _, rErr := resp.Body.Read(buf); rErr != nil {
					_ = resp.Body.Close()
					return
				}
			}
		}(p)
	}

	// Wait until all 4 SSE streams have connected and flushed headers.
	for range len(ssePaths) {
		select {
		case <-sseReady:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for SSE clients to connect")
		}
	}

	// Drive concurrent broadcasts, avatar lookups, and style POSTs/GETs.
	var workersWg sync.WaitGroup
	workersWg.Add(6)

	go func() {
		defer workersWg.Done()
		for i := range 25 {
			srv.BroadcastOverlayTikTokLikes("creator", 100+i)
			srv.BroadcastOverlayChatReload(int64(i + 1))
			srv.BroadcastOverlayReload()
		}
	}()

	go func() {
		defer workersWg.Done()
		for i := range 25 {
			srv.BroadcastSubtitleEvent(SubtitleEvent{
				Kind:         "subtitle",
				ID:           fmt.Sprintf("sub-%d", i),
				OriginalText: "hello",
			})
			srv.BroadcastPluginEvent("com.example.race", "tick", fmt.Sprintf(`{"n":%d}`, i))
			srv.BroadcastPluginStyle("com.example.race", "widget", config.PluginOverlayStyle{UseHostTheme: true}, map[string]string{"--tc-accent": "#38BDF8"})
		}
	}()

	go func() {
		defer workersWg.Done()
		for i := range 20 {
			ctrl.emitOverlayEvent(OverlayStreamEvent{
				Kind: "append",
				Entry: &eventlog.Entry{
					ID:        fmt.Sprintf("ev-%d", i),
					SessionID: 1,
					Platform:  "twitch",
					UserName:  "alice",
					RawText:   "hi",
				},
			})
		}
	}()

	go func() {
		defer workersWg.Done()
		noRedirect := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Timeout: 2 * time.Second,
		}
		for range 15 {
			resp, err := noRedirect.Get(baseURL + "/api/overlay/avatar?platform=twitch&user=alice&token=race-token")
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	}()

	go func() {
		defer workersWg.Done()
		for i := range 15 {
			payload, _ := json.Marshal(OverlayStyleConfig{
				Target:    "chat_tts",
				CustomCSS: fmt.Sprintf(".msg { opacity: 0.%d; }", i%9+1),
				StyleJSON: `{"fontScale":110}`,
			})
			req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/overlay/style?token=race-token", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	}()

	go func() {
		defer workersWg.Done()
		for range 15 {
			resp, err := client.Get(baseURL + "/api/overlay/style?token=race-token")
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	}()

	workersWg.Wait()

	// Regression check: Server.Stop() must close all active SSE streams promptly (<1s)
	// and never hang because of a nil stopCh.
	stopStart := time.Now()
	stopDone := make(chan error, 1)
	go func() {
		stopDone <- srv.Stop()
	}()
	select {
	case err := <-stopDone:
		require.NoError(t, err)
		require.Less(t, time.Since(stopStart), time.Second, "Server.Stop() stalled with active SSE subscribers")
	case <-time.After(3 * time.Second):
		t.Fatal("Server.Stop() timed out with active SSE subscribers")
	}

	sseWaitDone := make(chan struct{})
	go func() {
		sseWg.Wait()
		close(sseWaitDone)
	}()
	select {
	case <-sseWaitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE client goroutines did not exit after Server.Stop()")
	}
}

func TestHandleSSEExitsImmediatelyWhenStopChanClosedRace(t *testing.T) {
	ctrl := newRaceOverlayCtrl()
	srv := NewServer(ctrl)
	// Never started (stopCh is nil -> stopChan() returns closedStopCh)
	srv.SetFeatures(true, true, true)
	srv.SetSubtitlesOverlayEnabled(true)

	endpoints := []struct {
		path    string
		handler func(http.ResponseWriter, *http.Request)
	}{
		{"/api/overlay/stream", srv.handleAPIOverlayStream},
		{"/api/overlay/events", srv.handleAPIOverlayEvents},
		{"/api/overlay/subtitles/stream", srv.handleAPIOverlaySubtitlesStream},
		{"/plugins/com.example.race/events", func(w http.ResponseWriter, r *http.Request) {
			srv.handlePluginOverlayEvents(w, r, "com.example.race")
		}},
	}

	for _, ep := range endpoints {
		req := httptest.NewRequest(http.MethodGet, ep.path, nil)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			ep.handler(rec, req)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("SSE handler %s blocked when server is stopped (nil stopCh)", ep.path)
		}
	}
}
