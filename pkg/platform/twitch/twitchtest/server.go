// Package twitchtest provides local httptest-style mock servers and fake IRC transports
// for testing Twitch connectors, OAuth managers, and Session orchestration without dialing live Twitch APIs.
package twitchtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	irc "github.com/gempir/go-twitch-irc/v4"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
)

// Server is an httptest-backed local Twitch GQL, Helix, OAuth, EventSub, and anonymous IRC test server.
type Server struct {
	URL        string
	WSURL      string
	HTTPServer *httptest.Server
	Handler    http.Handler // Optional override handler; when set, replaces default HTTP routes.

	mu           sync.Mutex
	closed       bool
	closeCh      chan struct{}
	liveChannels map[string]bool
	joined       []string
	ircClients   []*fakeIRCClient
	wsConns      []*websocket.Conn
}

// NewServer starts and returns a new local Twitch test server with all channels initially offline.
func NewServer() *Server {
	s := &Server{
		closeCh:      make(chan struct{}),
		liveChannels: make(map[string]bool),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/gql", s.handleGQL)
	mux.HandleFunc("/oauth2/validate", s.handleValidate)
	mux.HandleFunc("/oauth2/token", s.handleToken)
	mux.HandleFunc("/oauth2/device", s.handleDevice)
	mux.HandleFunc("/helix/streams", s.handleHelixStreams)
	mux.HandleFunc("/helix/users", s.handleHelixUsers)
	mux.HandleFunc("/helix/eventsub/subscriptions", s.handleHelixEventSubSubs)
	mux.HandleFunc("/helix/", s.handleHelixDefault)
	mux.Handle("/eventsub", websocket.Handler(s.handleEventSubWS))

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
	s.WSURL = "ws" + strings.TrimPrefix(s.URL, "http") + "/eventsub"
	return s
}

// Close disconnects all active fake IRC and EventSub clients and shuts down the underlying HTTP server.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.closeCh)
	clients := slices.Clone(s.ircClients)
	wsConns := slices.Clone(s.wsConns)
	s.ircClients = nil
	s.wsConns = nil
	s.mu.Unlock()

	for _, cl := range clients {
		_ = cl.Disconnect()
	}
	for _, ws := range wsConns {
		_ = ws.Close()
	}
	if s.HTTPServer != nil {
		s.HTTPServer.Close()
	}
}

// Bind wires a twitch.Connector to use this local test server for IRC, GQL, EventSub, Helix, and validation.
func (s *Server) Bind(conn *twitch.Connector) {
	if conn == nil {
		return
	}
	conn.SetIRCClientFactory(s.NewIRCClient)
	conn.SetGQLURL(s.URL + "/gql")
	conn.SetEventSubEndpoints(s.WSURL, s.URL+"/helix", s.URL+"/oauth2/validate", s.HTTPServer.Client())
}

// BindOAuth wires a twitch.OAuthManager to use this local test server for device/token/validate/Helix endpoints.
func (s *Server) BindOAuth(m *twitch.OAuthManager) {
	if m == nil {
		return
	}
	m.SetEndpoints(s.URL+"/oauth2/device", s.URL+"/oauth2/token")
	m.SetHelixBaseURL(s.URL + "/helix")
	m.SetValidateEndpoint(s.URL + "/oauth2/validate")
	m.SetHTTPClient(s.HTTPServer.Client())
}

// SetLive marks channel as live or offline for both GQL and Helix /streams responses.
func (s *Server) SetLive(channel string, live bool) {
	clean := normalizeLogin(channel)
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

// IsLive reports whether channel is currently marked live on this test server.
func (s *Server) IsLive(channel string) bool {
	clean := normalizeLogin(channel)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveChannels[clean]
}

// JoinedChannels returns a snapshot of channels joined via fake IRC clients.
func (s *Server) JoinedChannels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.joined)
}

// NewIRCClient creates a fake twitch.IRCClient bound to this test server.
func (s *Server) NewIRCClient() twitch.IRCClient {
	cl := &fakeIRCClient{
		server: s,
		stopCh: make(chan struct{}),
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = cl.Disconnect()
		return cl
	}
	s.ircClients = append(s.ircClients, cl)
	s.mu.Unlock()
	return cl
}

// SendPrivateMessage delivers an inbound IRC PRIVMSG to all active fake IRC clients.
func (s *Server) SendPrivateMessage(msg irc.PrivateMessage) {
	s.mu.Lock()
	clients := slices.Clone(s.ircClients)
	s.mu.Unlock()
	for _, cl := range clients {
		cl.deliverPrivateMessage(msg)
	}
}

func (s *Server) recordJoin(channels ...string) {
	s.mu.Lock()
	for _, ch := range channels {
		clean := normalizeLogin(ch)
		if clean != "" {
			s.joined = append(s.joined, clean)
		}
	}
	s.mu.Unlock()
}

func (s *Server) handleGQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	login := normalizeLogin(body.Variables["login"])

	w.Header().Set("Content-Type", "application/json")
	if strings.Contains(body.Query, "profileImageURL") {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"user": map[string]any{
					"id":              "1001",
					"login":           login,
					"displayName":     login,
					"profileImageURL": "",
				},
			},
		})
		return
	}

	var stream any
	if s.IsLive(login) {
		stream = map[string]any{"id": "live-" + login}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"user": map[string]any{
				"stream": stream,
			},
		},
	})
}

func (s *Server) handleValidate(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"client_id":  "test-client-id",
		"login":      "testuser",
		"user_id":    "1001",
		"expires_in": 3600,
		"scopes":     []string{"user:read:chat"},
	})
}

func (s *Server) handleToken(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  "test-access-token",
		"refresh_token": "test-refresh-token",
		"expires_in":    3600,
		"token_type":    "bearer",
		"scope":         []string{"user:read:chat"},
	})
}

func (s *Server) handleDevice(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device_code":      "dev-1",
		"user_code":        "ABCD-1234",
		"verification_uri": s.URL + "/activate",
		"expires_in":       1800,
		"interval":         5,
	})
}

func (s *Server) handleHelixStreams(w http.ResponseWriter, r *http.Request) {
	login := normalizeLogin(r.URL.Query().Get("user_login"))
	w.Header().Set("Content-Type", "application/json")
	if s.IsLive(login) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"id": "stream-" + login, "user_login": login, "type": "live"},
			},
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
}

func (s *Server) handleHelixUsers(w http.ResponseWriter, r *http.Request) {
	login := normalizeLogin(r.URL.Query().Get("login"))
	if login == "" {
		login = "testuser"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": []map[string]any{
			{
				"id":                "1001",
				"login":             login,
				"display_name":      login,
				"profile_image_url": "",
			},
		},
	})
}

func (s *Server) handleHelixEventSubSubs(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"enabled"}]}`))
}

func (s *Server) handleHelixDefault(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"data":[]}`))
}

func (s *Server) handleEventSubWS(ws *websocket.Conn) {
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
	welcome := `{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"twitchtest-sess","keepalive_timeout_seconds":30}}}`
	if err := websocket.Message.Send(ws, welcome); err != nil {
		return
	}

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		var buf []byte
		for {
			if err := websocket.Message.Receive(ws, &buf); err != nil {
				return
			}
		}
	}()

	select {
	case <-closeCh:
	case <-readDone:
	}
}

func normalizeLogin(ch string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ch)), "#")
}

type fakeIRCClient struct {
	server *Server

	mu         sync.Mutex
	onConnect  func()
	onPrivMsg  func(irc.PrivateMessage)
	onClearMsg func(irc.ClearMessage)
	onClearCh  func(irc.ClearChatMessage)
	onNotice   func(irc.UserNoticeMessage)
	stopOnce   sync.Once
	stopCh     chan struct{}
}

func (c *fakeIRCClient) OnConnect(fn func()) {
	c.mu.Lock()
	c.onConnect = fn
	c.mu.Unlock()
}

func (c *fakeIRCClient) OnPrivateMessage(fn func(irc.PrivateMessage)) {
	c.mu.Lock()
	c.onPrivMsg = fn
	c.mu.Unlock()
}

func (c *fakeIRCClient) OnClearMessage(fn func(irc.ClearMessage)) {
	c.mu.Lock()
	c.onClearMsg = fn
	c.mu.Unlock()
}

func (c *fakeIRCClient) OnClearChatMessage(fn func(irc.ClearChatMessage)) {
	c.mu.Lock()
	c.onClearCh = fn
	c.mu.Unlock()
}

func (c *fakeIRCClient) OnUserNoticeMessage(fn func(irc.UserNoticeMessage)) {
	c.mu.Lock()
	c.onNotice = fn
	c.mu.Unlock()
}

func (c *fakeIRCClient) Join(channels ...string) {
	c.server.recordJoin(channels...)
}

func (c *fakeIRCClient) Connect() error {
	select {
	case <-c.stopCh:
		return irc.ErrClientDisconnected
	default:
	}
	c.mu.Lock()
	fn := c.onConnect
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
	<-c.stopCh
	return irc.ErrClientDisconnected
}

func (c *fakeIRCClient) Disconnect() error {
	c.stopOnce.Do(func() {
		close(c.stopCh)
	})
	return nil
}

func (c *fakeIRCClient) deliverPrivateMessage(msg irc.PrivateMessage) {
	select {
	case <-c.stopCh:
		return
	default:
	}
	c.mu.Lock()
	fn := c.onPrivMsg
	c.mu.Unlock()
	if fn != nil {
		fn(msg)
	}
}
