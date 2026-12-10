// Package kicktest provides local httptest-style mock servers for testing Kick connectors
// and OAuth managers without dialing live Kick endpoints or Pusher WebSockets.
package kicktest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
)

// Server is an httptest-backed local Kick channel API, Public API v1, OAuth, and Pusher WebSocket test server.
type Server struct {
	URL        string
	WSURL      string
	HTTPServer *httptest.Server
	Handler    http.Handler // Optional override handler; when set, replaces default HTTP routes.

	mu           sync.Mutex
	closed       bool
	closeCh      chan struct{}
	liveChannels map[string]bool
	subscribed   []string
	wsConns      []*websocket.Conn
}

// NewServer starts and returns a new local Kick test server with all channels initially offline.
func NewServer() *Server {
	s := &Server{
		closeCh:      make(chan struct{}),
		liveChannels: make(map[string]bool),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/channels/", s.handleChannelV2)
	mux.HandleFunc("/api/v1/channels/", s.handleChannelV2)
	mux.HandleFunc("/public/v1/channels", s.handlePublicChannels)
	mux.HandleFunc("/public/v1/", s.handlePublicDefault)
	mux.HandleFunc("/oauth/token", s.handleOAuthToken)
	mux.Handle("/pusher", websocket.Handler(s.handlePusherWS))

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
	s.WSURL = "ws" + strings.TrimPrefix(s.URL, "http") + "/pusher"
	return s
}

// Close closes all active Pusher WebSocket connections and shuts down the HTTP server.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.closeCh)
	conns := slices.Clone(s.wsConns)
	s.wsConns = nil
	s.mu.Unlock()

	for _, c := range conns {
		_ = c.Close()
	}
	if s.HTTPServer != nil {
		s.HTTPServer.Close()
	}
}

// Bind wires a kick.Connector to use this local test server.
func (s *Server) Bind(conn *kick.Connector) {
	if conn == nil {
		return
	}
	conn.SetEndpoints(s.URL, s.URL+"/public/v1", s.WSURL, s.HTTPServer.Client())
}

// BindOAuth wires a kick.OAuthManager to use this local test server.
func (s *Server) BindOAuth(m *kick.OAuthManager) {
	if m == nil {
		return
	}
	m.SetEndpoints(s.URL+"/oauth/authorize", s.URL+"/oauth/token", s.URL+"/public/v1")
	m.SetHTTPClient(s.HTTPServer.Client())
}

// SetLive sets the live status returned by channel lookup endpoints for slug.
func (s *Server) SetLive(slug string, live bool) {
	clean, _ := kick.NormalizeChannelInfo(slug)
	if clean == "" {
		return
	}
	s.mu.Lock()
	if live {
		s.liveChannels[clean] = true
	} else {
		delete(s.liveChannels, clean)
	}
	s.mu.Unlock()
}

// IsLive reports whether slug is currently marked live on this test server.
func (s *Server) IsLive(slug string) bool {
	clean, _ := kick.NormalizeChannelInfo(slug)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveChannels[clean]
}

// SubscribedChannels returns a snapshot of Pusher channels subscribed by clients.
func (s *Server) SubscribedChannels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.subscribed)
}

// SendRawFrame sends a raw Pusher JSON frame to all connected WebSocket clients.
func (s *Server) SendRawFrame(frame string) {
	s.mu.Lock()
	conns := slices.Clone(s.wsConns)
	s.mu.Unlock()
	for _, c := range conns {
		_ = websocket.Message.Send(c, frame)
	}
}

func (s *Server) handleChannelV2(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v2/channels/")
	path = strings.TrimPrefix(path, "/api/v1/channels/")
	slug, _, _ := strings.Cut(strings.Trim(path, "/"), "/")
	clean, _ := kick.NormalizeChannelInfo(slug)

	w.Header().Set("Content-Type", "application/json")
	if strings.Contains(r.URL.Path, "/users/") {
		_ = json.NewEncoder(w).Encode(map[string]any{"following": false})
		return
	}

	var livestream any
	if s.IsLive(clean) {
		livestream = map[string]any{"id": 1001, "is_live": true}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":         100500,
		"chatroom":   map[string]any{"id": 200500},
		"livestream": livestream,
	})
}

func (s *Server) handlePublicChannels(w http.ResponseWriter, r *http.Request) {
	slug := r.URL.Query().Get("slug")
	clean, _ := kick.NormalizeChannelInfo(slug)
	if clean == "" {
		clean = "testkick"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": []map[string]any{
			{
				"broadcaster_user_id": 100500,
				"slug":                clean,
				"stream":              map[string]any{"is_live": s.IsLive(clean)},
			},
		},
	})
}

func (s *Server) handlePublicDefault(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"data":[]}`))
}

func (s *Server) handleOAuthToken(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  "kick-test-access",
		"refresh_token": "kick-test-refresh",
		"expires_in":    3600,
		"token_type":    "Bearer",
	})
}

func (s *Server) handlePusherWS(ws *websocket.Conn) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = ws.Close()
		return
	}
	s.wsConns = append(s.wsConns, ws)
	closeCh := s.closeCh
	s.mu.Unlock()

	defer func() { _ = ws.Close() }()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			var raw string
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			var msg struct {
				Event string `json:"event"`
				Data  struct {
					Channel string `json:"channel"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(raw), &msg); err == nil && msg.Event == "pusher:subscribe" && msg.Data.Channel != "" {
				s.mu.Lock()
				s.subscribed = append(s.subscribed, msg.Data.Channel)
				s.mu.Unlock()
			}
		}
	}()

	select {
	case <-closeCh:
	case <-readDone:
	}
}

// SendChatMessage delivers a Pusher ChatMessageEvent to all connected WebSocket clients.
func (s *Server) SendChatMessage(chatroomID int64, msgID, username, content string) {
	inner, _ := json.Marshal(map[string]any{
		"id":      msgID,
		"content": content,
		"sender": map[string]any{
			"id":       77,
			"username": username,
		},
	})
	frame, _ := json.Marshal(map[string]any{
		"event":   `App\Events\ChatMessageEvent`,
		"data":    string(inner),
		"channel": fmt.Sprintf("chatrooms.%d.v2", chatroomID),
	})
	s.SendRawFrame(string(frame))
}
