// Package youtubetest provides local httptest-style mock servers for testing YouTube connectors
// and OAuth managers without dialing live youtube.com or googleapis.com endpoints.
package youtubetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
)

// Server is an httptest-backed local YouTube web, InnerTube, Data API v3, and OAuth test server.
type Server struct {
	URL        string
	HTTPServer *httptest.Server
	Handler    http.Handler // Optional override handler; when set, replaces default HTTP routes.

	mu          sync.Mutex
	liveTargets map[string]bool
	pendingMsgs []queuedChatMsg
	msgSeq      int
}

type queuedChatMsg struct {
	id     string
	author string
	text   string
	usec   int64
}

// NewServer starts and returns a new local YouTube test server with all targets initially offline.
func NewServer() *Server {
	s := &Server{
		liveTargets: make(map[string]bool),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/youtubei/v1/live_chat/get_live_chat", s.handleGetLiveChat)
	mux.HandleFunc("/youtube/v3/", s.handleDataAPI)
	mux.HandleFunc("/oauth/token", s.handleOAuthToken)
	mux.HandleFunc("/watch", s.handleWatch)
	mux.HandleFunc("/", s.handleChannelPage)

	s.HTTPServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		h := s.Handler
		s.mu.Unlock()
		if h != nil {
			h.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	s.URL = s.HTTPServer.URL
	return s
}

// Close shuts down the underlying HTTP server.
func (s *Server) Close() {
	if s.HTTPServer != nil {
		s.HTTPServer.Close()
	}
}

// Bind wires a youtube.Connector to use this local test server.
func (s *Server) Bind(conn *youtube.Connector) {
	if conn == nil {
		return
	}
	conn.SetEndpoints(s.URL, s.URL+"/youtube/v3", s.HTTPServer.Client())
}

// BindOAuth wires a youtube.OAuthManager to use this local test server.
func (s *Server) BindOAuth(m *youtube.OAuthManager) {
	if m == nil {
		return
	}
	m.SetEndpoints(s.URL+"/oauth/authorize", s.URL+"/oauth/token")
	m.SetAPIBaseURL(s.URL + "/youtube/v3")
	m.SetHTTPClient(s.HTTPServer.Client())
}

// SetLive marks target (e.g. "@channel" or "channel") as live or offline.
func (s *Server) SetLive(target string, live bool) {
	clean := normalizeTargetKey(target)
	if clean == "" {
		return
	}
	s.mu.Lock()
	if live {
		s.liveTargets[clean] = true
	} else {
		delete(s.liveTargets, clean)
	}
	s.mu.Unlock()
}

// IsLive reports whether target is currently marked live on this test server.
func (s *Server) IsLive(target string) bool {
	clean := normalizeTargetKey(target)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveTargets[clean] {
		return true
	}
	// Match video IDs generated as "vid-<key>".
	if after, ok := strings.CutPrefix(clean, "vid-"); ok {
		return s.liveTargets[after]
	}
	return false
}

// SendChatMessage queues a chat message delivered on the next InnerTube get_live_chat poll.
func (s *Server) SendChatMessage(author, text string) {
	s.mu.Lock()
	s.msgSeq++
	s.pendingMsgs = append(s.pendingMsgs, queuedChatMsg{
		id:     fmt.Sprintf("yt-msg-%d", s.msgSeq),
		author: author,
		text:   text,
		usec:   time.Now().UnixMicro(),
	})
	s.mu.Unlock()
}

func (s *Server) handleChannelPage(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) == 0 || parts[0] == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	target := parts[0]
	if !s.IsLive(target) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body>Channel is offline</body></html>`))
		return
	}

	if len(parts) > 1 && parts[1] == "streams" {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<html><a href="/watch?v=vid-%s">Live</a></html>`, target)
		return
	}

	s.writeLiveWatchHTML(w, "vid-"+target)
}

func (s *Server) handleWatch(w http.ResponseWriter, r *http.Request) {
	vid := strings.TrimSpace(r.URL.Query().Get("v"))
	if !s.IsLive(vid) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body>Stream offline</body></html>`))
		return
	}
	s.writeLiveWatchHTML(w, vid)
}

func (s *Server) writeLiveWatchHTML(w http.ResponseWriter, videoID string) {
	w.Header().Set("Content-Type", "text/html")
	_, _ = fmt.Fprintf(
		w,
		`<html><script>var ytcfg = {"INNERTUBE_API_KEY":"TestAPIKey"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":%q,"title":"Test Live Stream","isLive":true,"isLiveContent":true}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"cont-1","timeoutMs":50}}]}}};</script></html>`,
		videoID,
	)
}

func (s *Server) handleGetLiveChat(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	msgs := s.pendingMsgs
	s.pendingMsgs = nil
	s.mu.Unlock()

	actions := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		actions = append(actions, map[string]any{
			"addChatItemAction": map[string]any{
				"item": map[string]any{
					"liveChatTextMessageRenderer": map[string]any{
						"id":            m.id,
						"timestampUsec": strconv.FormatInt(m.usec, 10),
						"authorName":    map[string]any{"simpleText": m.author},
						"message": map[string]any{
							"runs": []map[string]any{{"text": m.text}},
						},
					},
				},
			},
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"continuationContents": map[string]any{
			"liveChatContinuation": map[string]any{
				"continuations": []map[string]any{
					{"timedContinuationData": map[string]any{"continuation": "cont-next", "timeoutMs": 50}},
				},
				"actions": actions,
			},
		},
	})
}

func (s *Server) handleDataAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"items":[]}`))
}

func (s *Server) handleOAuthToken(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  "yt-test-access",
		"refresh_token": "yt-test-refresh",
		"expires_in":    3600,
		"token_type":    "Bearer",
	})
}

func normalizeTargetKey(target string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(target), "@"))
}
