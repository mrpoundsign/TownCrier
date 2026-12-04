package streamerbot

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

// WSActionInfo describes an executable TownCrier Bot action exposed via Streamer.bot GetActions.
type WSActionInfo struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	Group          string `json:"group"`
	SubActionCount int    `json:"subaction_count"`
	TriggerCount   int    `json:"trigger_count"`
}

// WSBackend bridges Streamer.bot WebSocket protocol requests to TownCrier's application session.
type WSBackend interface {
	AppVersion() string
	InstanceID() string
	ListActions() []WSActionInfo
	DoAction(actionID, actionName string, args map[string]string) error
}

// WSServer implements the Streamer.bot WebSocket server protocol (v0.2+ / 1.0.x)
// for @streamerbot/client widgets and external Streamer.bot integrations.
type WSServer struct {
	backend WSBackend

	mu            sync.RWMutex
	sharedEnabled bool
	password      string
	clients       map[*sbClient]struct{}
	listener      net.Listener
	httpSrv       *http.Server
	dedicatedHost string
	dedicatedPort int
	dedicatedErr  string
	closed        bool
}

type sbClient struct {
	conn          *websocket.Conn
	dedicated     bool
	writeMu       sync.Mutex
	subMu         sync.RWMutex
	subs          map[string]map[string]bool // lower(source) -> lower(type) -> true
	authenticated bool
	salt          string
	challenge     string
	sessionID     string
}

var sbSupportedEvents = map[string][]string{
	"Twitch": {
		"ChatMessage",
		"Follow",
		"Sub",
		"ReSub",
		"GiftSub",
		"Cheer",
		"Raid",
		"RewardRedemption",
	},
	"YouTube": {
		"Message",
		"SuperChat",
		"SuperSticker",
		"NewSponsor",
		"GiftMembershipReceived",
	},
	"Kick": {
		"ChatMessage",
		"Follow",
		"Subscription",
		"GiftedSubscriptions",
	},
	"General": {
		"Custom",
	},
}

// NewWSServer creates a Streamer.bot-compatible WebSocket server backed by backend.
func NewWSServer(backend WSBackend) *WSServer {
	return &WSServer{
		backend: backend,
		clients: make(map[*sbClient]struct{}),
	}
}

// SetSharedEnabled enables or disables accepting connections on the shared `/sb-ws` endpoint.
func (s *WSServer) SetSharedEnabled(enabled bool) {
	s.mu.Lock()
	s.sharedEnabled = enabled
	var toClose []*sbClient
	if !enabled {
		for c := range s.clients {
			if !c.dedicated {
				toClose = append(toClose, c)
				delete(s.clients, c)
			}
		}
	}
	s.mu.Unlock()
	for _, c := range toClose {
		_ = c.conn.Close()
	}
}

// IsSharedEnabled reports whether the shared `/sb-ws` endpoint is enabled.
func (s *WSServer) IsSharedEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sharedEnabled
}

// SetEnabled enables or disables the shared `/sb-ws` endpoint (alias for SetSharedEnabled).
func (s *WSServer) SetEnabled(enabled bool) {
	s.SetSharedEnabled(enabled)
}

// IsEnabled reports whether the shared `/sb-ws` endpoint is enabled (alias for IsSharedEnabled).
func (s *WSServer) IsEnabled() bool {
	return s.IsSharedEnabled()
}

// IsActive reports whether either the shared `/sb-ws` endpoint or the dedicated listener is active.
func (s *WSServer) IsActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed && (s.sharedEnabled || s.listener != nil)
}

// SetPassword configures the optional shared WebSocket authentication password.
// Leaving password empty disables Streamer.bot SHA-256 authentication on new connections.
func (s *WSServer) SetPassword(password string) {
	s.mu.Lock()
	s.password = password
	s.mu.Unlock()
}

// HasPassword reports whether authentication is currently required.
func (s *WSServer) HasPassword() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.password != ""
}

// ClientCount returns the number of currently connected Streamer.bot WS clients.
func (s *WSServer) ClientCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.clients)
}

// HTTPHandler returns an http.Handler suitable for mounting at `/sb-ws`.
func (s *WSServer) HTTPHandler() http.Handler {
	return s.endpointHandler(false)
}

func (s *WSServer) dedicatedHandler() http.Handler {
	return s.endpointHandler(true)
}

func (s *WSServer) endpointHandler(dedicated bool) http.Handler {
	wsSrv := websocket.Server{
		Handshake: func(_ *websocket.Config, _ *http.Request) error {
			return nil
		},
		Handler: func(conn *websocket.Conn) {
			s.handleConn(conn, dedicated)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		allowed := s.IsSharedEnabled()
		if dedicated {
			allowed = s.IsDedicatedRunning()
		}
		if !allowed {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"status":"error","error":"Streamer.bot WebSocket compatibility endpoint is disabled in TownCrier settings"}`))
			return
		}
		wsSrv.ServeHTTP(w, r)
	})
}

// StartDedicated starts an optional standalone Streamer.bot WebSocket listener on host:port (e.g. 127.0.0.1:8080).
func (s *WSServer) StartDedicated(host string, port int) error {
	cleanHost := strings.TrimSpace(host)
	if cleanHost == "" {
		cleanHost = "127.0.0.1"
	}
	if port < 0 || port > 65535 {
		port = 8080
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("streamer.bot WS server is closed")
	}
	if s.listener != nil {
		if strings.EqualFold(s.dedicatedHost, cleanHost) && (port == 0 || s.dedicatedPort == port) {
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		_ = s.StopDedicated()
		s.mu.Lock()
	}

	addr := net.JoinHostPort(cleanHost, strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.dedicatedErr = err.Error()
		s.mu.Unlock()
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.Handle("/", s.dedicatedHandler())
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	s.listener = ln
	s.httpSrv = srv
	s.dedicatedHost = cleanHost
	s.dedicatedPort = actualPort
	s.dedicatedErr = ""
	s.mu.Unlock()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Printf("[SB-WS] Dedicated listener stopped on %s: %v", addr, serveErr)
		}
	}()
	log.Printf("[SB-WS] Dedicated Streamer.bot compatibility server listening on ws://%s/", net.JoinHostPort(cleanHost, strconv.Itoa(actualPort)))
	return nil
}

// StopDedicated stops the optional standalone Streamer.bot WebSocket listener without disabling /sb-ws.
func (s *WSServer) StopDedicated() error {
	s.mu.Lock()
	srv := s.httpSrv
	ln := s.listener
	s.httpSrv = nil
	s.listener = nil
	s.dedicatedPort = 0
	var toClose []*sbClient
	for c := range s.clients {
		if c.dedicated {
			toClose = append(toClose, c)
			delete(s.clients, c)
		}
	}
	s.mu.Unlock()

	for _, c := range toClose {
		_ = c.conn.Close()
	}

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return srv.Shutdown(ctx)
	}
	if ln != nil {
		return ln.Close()
	}
	return nil
}

// IsDedicatedRunning reports whether the dedicated standalone listener is active.
func (s *WSServer) IsDedicatedRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listener != nil
}

// DedicatedAddr returns the active ws://host:port/ address of the dedicated listener, or empty if stopped.
func (s *WSServer) DedicatedAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener == nil {
		return ""
	}
	return fmt.Sprintf("ws://%s/", net.JoinHostPort(s.dedicatedHost, strconv.Itoa(s.dedicatedPort)))
}

// DedicatedHost returns the configured dedicated host.
func (s *WSServer) DedicatedHost() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dedicatedHost
}

// DedicatedPort returns the active dedicated port (0 if stopped).
func (s *WSServer) DedicatedPort() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dedicatedPort
}

// DedicatedError returns the last dedicated listener startup error, if any.
func (s *WSServer) DedicatedError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dedicatedErr
}

// Close shuts down the dedicated listener and closes all connected clients.
func (s *WSServer) Close() error {
	s.mu.Lock()
	s.closed = true
	s.sharedEnabled = false
	clients := make([]*sbClient, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	clear(s.clients)
	s.mu.Unlock()

	for _, c := range clients {
		_ = c.conn.Close()
	}
	return s.StopDedicated()
}

func (s *WSServer) isEndpointOpen(dedicated bool) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return false
	}
	if dedicated {
		return s.listener != nil
	}
	return s.sharedEnabled
}

func (s *WSServer) handleConn(conn *websocket.Conn, dedicated bool) {
	defer func() { _ = conn.Close() }()

	if !s.isEndpointOpen(dedicated) {
		return
	}

	s.mu.RLock()
	hasAuth := s.password != ""
	s.mu.RUnlock()

	c := &sbClient{
		conn:          conn,
		dedicated:     dedicated,
		subs:          make(map[string]map[string]bool),
		authenticated: !hasAuth,
		sessionID:     randomHexToken(12),
	}
	if hasAuth {
		c.salt = randomBase64Token(24)
		c.challenge = randomBase64Token(24)
	}

	s.mu.Lock()
	open := !s.closed && ((dedicated && s.listener != nil) || (!dedicated && s.sharedEnabled))
	if !open {
		s.mu.Unlock()
		return
	}
	s.clients[c] = struct{}{}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.clients, c)
		s.mu.Unlock()
	}()

	hello := map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"session":   c.sessionID,
		"request":   "Hello",
		"info":      s.buildInfoPayload(),
	}
	if hasAuth {
		hello["authentication"] = map[string]string{
			"salt":      c.salt,
			"challenge": c.challenge,
		}
	}
	if err := c.sendJSON(hello); err != nil {
		return
	}

	for {
		var raw string
		if err := websocket.Message.Receive(conn, &raw); err != nil {
			return
		}
		if !s.isEndpointOpen(dedicated) {
			return
		}
		var req map[string]any
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			_ = c.sendJSON(map[string]any{
				"status": "error",
				"error":  "invalid JSON request",
			})
			continue
		}
		if closeConn := s.handleRequest(c, req); closeConn {
			return
		}
	}
}

func (s *WSServer) handleRequest(c *sbClient, req map[string]any) (closeConn bool) {
	reqType, _ := req["request"].(string)
	reqID, _ := req["id"].(string)

	if strings.EqualFold(reqType, "Authenticate") {
		provided, _ := req["authentication"].(string)
		s.mu.RLock()
		pw := s.password
		s.mu.RUnlock()

		if pw == "" || verifySBAuth(pw, c.salt, c.challenge, provided) {
			c.authenticated = true
			_ = c.sendJSON(map[string]any{
				"id":     reqID,
				"status": "ok",
			})
			return false
		}
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "error",
			"error":  "authentication failed",
		})
		return true
	}

	if !c.authenticated {
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "error",
			"error":  "authentication required",
		})
		return false
	}

	switch reqType {
	case "GetInfo":
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "ok",
			"info":   s.buildInfoPayload(),
		})

	case "GetEvents":
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "ok",
			"events": sbSupportedEvents,
		})

	case "GetActions":
		var actions []WSActionInfo
		if s.backend != nil {
			actions = s.backend.ListActions()
		}
		if actions == nil {
			actions = []WSActionInfo{}
		}
		_ = c.sendJSON(map[string]any{
			"id":      reqID,
			"status":  "ok",
			"count":   len(actions),
			"actions": actions,
		})

	case "DoAction":
		var actID, actName string
		if actMap, ok := req["action"].(map[string]any); ok {
			actID, _ = actMap["id"].(string)
			actName, _ = actMap["name"].(string)
		} else if sName, ok := req["action"].(string); ok {
			actName = sName
		}
		args := stringifyArgsMap(req["args"])
		if s.backend == nil {
			_ = c.sendJSON(map[string]any{
				"id":     reqID,
				"status": "error",
				"error":  "TownCrier bot backend unavailable",
			})
			return false
		}
		if err := s.backend.DoAction(strings.TrimSpace(actID), strings.TrimSpace(actName), args); err != nil {
			_ = c.sendJSON(map[string]any{
				"id":     reqID,
				"status": "error",
				"error":  err.Error(),
			})
			return false
		}
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "ok",
		})

	case "Subscribe":
		c.subscribe(parseSubscriptionEvents(req["events"]))
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "ok",
			"events": c.snapshotSubs(),
		})

	case "UnSubscribe":
		c.unsubscribe(parseSubscriptionEvents(req["events"]))
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "ok",
			"events": c.snapshotSubs(),
		})

	default:
		_ = c.sendJSON(map[string]any{
			"id":     reqID,
			"status": "error",
			"error":  fmt.Sprintf("unsupported Streamer.bot request %q", reqType),
		})
	}
	return false
}

func (s *WSServer) buildInfoPayload() map[string]any {
	ver := "0.0.0"
	instID := "towncrier"
	if s.backend != nil {
		if v := strings.TrimSpace(s.backend.AppVersion()); v != "" {
			ver = v
		}
		if id := strings.TrimSpace(s.backend.InstanceID()); id != "" {
			instID = id
		}
	}
	return map[string]any{
		"instanceId": instID,
		"name":       "TownCrier",
		"os":         runtime.GOOS,
		"osVersion":  runtime.GOARCH,
		"version":    ver,
		"source":     "websocketServer",
	}
}

// BroadcastChatEvent translates a TownCrier chat.Event into Streamer.bot JSON format
// and sends it to all authenticated clients subscribed to that source/type.
func (s *WSServer) BroadcastChatEvent(ev *chat.Event) {
	if ev == nil || !s.IsActive() {
		return
	}
	source, evType, data, ok := mapChatEventToSB(ev)
	if !ok {
		return
	}
	s.broadcastEvent(source, evType, data)
}

// BroadcastCustomEvent emits a Streamer.bot `General.Custom` event to subscribed clients.
func (s *WSServer) BroadcastCustomEvent(eventName, jsonPayload string) {
	if !s.IsActive() {
		return
	}
	payload := map[string]any{
		"eventName": strings.TrimSpace(eventName),
	}
	trimmed := strings.TrimSpace(jsonPayload)
	if trimmed != "" {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			payload["data"] = parsed
			if m, ok := parsed.(map[string]any); ok {
				for k, v := range m {
					if _, exists := payload[k]; !exists {
						payload[k] = v
					}
				}
			}
		} else {
			payload["data"] = trimmed
		}
	}
	s.broadcastEvent("General", "Custom", payload)
}

// BroadcastTestEvent emits sample Twitch.ChatMessage and General.Custom events to connected clients.
func (s *WSServer) BroadcastTestEvent() int {
	if !s.IsActive() {
		return 0
	}
	sample := &chat.Event{
		ID:          "sb-test-" + strconv.FormatInt(time.Now().UnixMilli(), 10),
		Platform:    "twitch",
		Channel:     "towncrier",
		Kind:        chat.EventKindMessage,
		Timestamp:   time.Now().UTC(),
		UserID:      "test-user-1",
		UserName:    "tester",
		DisplayName: "Tester",
		UserColor:   "#38BDF8",
		Roles:       []string{"subscriber"},
		Text:        "Hello from TownCrier Streamer.bot WS compatibility test!",
	}
	s.BroadcastChatEvent(sample)
	s.BroadcastCustomEvent("towncrier_test", `{"message":"Hello from TownCrier","source":"sb_compat_test"}`)
	return s.ClientCount()
}

func (s *WSServer) broadcastEvent(source, evType string, data map[string]any) {
	s.mu.RLock()
	if s.closed || (!s.sharedEnabled && s.listener == nil) || len(s.clients) == 0 {
		s.mu.RUnlock()
		return
	}
	targets := make([]*sbClient, 0, len(s.clients))
	for c := range s.clients {
		if c.authenticated && c.isSubscribed(source, evType) {
			targets = append(targets, c)
		}
	}
	s.mu.RUnlock()

	if len(targets) == 0 {
		return
	}
	envelope := map[string]any{
		"timeStamp": time.Now().UTC().Format(time.RFC3339Nano),
		"event": map[string]string{
			"source": source,
			"type":   evType,
		},
		"data": data,
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return
	}
	for _, c := range targets {
		if sendErr := c.sendRaw(raw); sendErr != nil {
			_ = c.conn.Close()
		}
	}
}

func (c *sbClient) sendJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.sendRaw(raw)
}

func (c *sbClient) sendRaw(raw []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return websocket.Message.Send(c.conn, string(raw))
}

func (c *sbClient) subscribe(events map[string][]string) {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	for src, types := range events {
		ls := strings.ToLower(strings.TrimSpace(src))
		if ls == "" {
			continue
		}
		if c.subs[ls] == nil {
			c.subs[ls] = make(map[string]bool)
		}
		if len(types) == 0 {
			c.subs[ls]["*"] = true
			continue
		}
		for _, t := range types {
			lt := strings.ToLower(strings.TrimSpace(t))
			if lt != "" {
				c.subs[ls][lt] = true
			}
		}
	}
}

func (c *sbClient) unsubscribe(events map[string][]string) {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	for src, types := range events {
		ls := strings.ToLower(strings.TrimSpace(src))
		if ls == "" {
			continue
		}
		if len(types) == 0 {
			delete(c.subs, ls)
			continue
		}
		set := c.subs[ls]
		if set == nil {
			continue
		}
		for _, t := range types {
			delete(set, strings.ToLower(strings.TrimSpace(t)))
		}
		if len(set) == 0 {
			delete(c.subs, ls)
		}
	}
}

func (c *sbClient) isSubscribed(source, evType string) bool {
	c.subMu.RLock()
	defer c.subMu.RUnlock()
	if len(c.subs) == 0 {
		return false
	}
	ls := strings.ToLower(source)
	lt := strings.ToLower(evType)
	if star := c.subs["*"]; star != nil && (star["*"] || star[lt]) {
		return true
	}
	if set := c.subs[ls]; set != nil && (set["*"] || set[lt]) {
		return true
	}
	return false
}

func (c *sbClient) snapshotSubs() map[string][]string {
	c.subMu.RLock()
	defer c.subMu.RUnlock()
	out := make(map[string][]string, len(c.subs))
	for src, types := range c.subs {
		list := make([]string, 0, len(types))
		for t := range types {
			list = append(list, t)
		}
		out[src] = list
	}
	return out
}

func parseSubscriptionEvents(raw any) map[string][]string {
	out := make(map[string][]string)
	m, ok := raw.(map[string]any)
	if !ok {
		return out
	}
	for src, val := range m {
		switch items := val.(type) {
		case []any:
			var list []string
			for _, it := range items {
				if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
					list = append(list, s)
				}
			}
			out[src] = list
		case []string:
			out[src] = items
		}
	}
	return out
}

func mapChatEventToSB(ev *chat.Event) (source, evType string, data map[string]any, ok bool) {
	plat := strings.ToLower(strings.TrimSpace(ev.Platform))
	switch plat {
	case "twitch":
		source = "Twitch"
		switch ev.Kind {
		case chat.EventKindMessage, chat.EventKindAnnouncement:
			evType = "ChatMessage"
		case chat.EventKindFollow:
			evType = "Follow"
		case chat.EventKindSub:
			evType = "Sub"
		case chat.EventKindResub:
			evType = "ReSub"
		case chat.EventKindGiftSub, chat.EventKindGiftRedemption:
			evType = "GiftSub"
		case chat.EventKindCheer:
			evType = "Cheer"
		case chat.EventKindRaid:
			evType = "Raid"
		case chat.EventKindRedemption:
			evType = "RewardRedemption"
		default:
			return "", "", nil, false
		}
	case "youtube":
		source = "YouTube"
		switch ev.Kind {
		case chat.EventKindMessage:
			evType = "Message"
		case chat.EventKindSuperChat:
			evType = "SuperChat"
		case chat.EventKindSuperSticker:
			evType = "SuperSticker"
		case chat.EventKindSub, chat.EventKindResub:
			evType = "NewSponsor"
		case chat.EventKindGiftSub:
			evType = "GiftMembershipReceived"
		default:
			return "", "", nil, false
		}
	case "kick":
		source = "Kick"
		switch ev.Kind {
		case chat.EventKindMessage:
			evType = "ChatMessage"
		case chat.EventKindFollow:
			evType = "Follow"
		case chat.EventKindSub, chat.EventKindResub:
			evType = "Subscription"
		case chat.EventKindGiftSub:
			evType = "GiftedSubscriptions"
		default:
			return "", "", nil, false
		}
	default:
		return "", "", nil, false
	}

	user := map[string]any{
		"id":          ev.UserID,
		"login":       ev.UserName,
		"name":        ev.UserName,
		"displayName": ev.DisplayName,
		"color":       ev.UserColor,
		"roles":       ev.Roles,
		"subscribed":  hasAnyRole(ev.Roles, "subscriber", "sub"),
		"type":        plat,
	}
	if user["displayName"] == "" {
		user["displayName"] = ev.UserName
	}

	data = map[string]any{
		"user":       user,
		"userId":     ev.UserID,
		"userName":   ev.DisplayName,
		"channel":    ev.Channel,
		"platform":   plat,
		"subscriber": hasAnyRole(ev.Roles, "subscriber", "sub"),
		"role":       sbRoleRank(ev.Roles),
	}

	switch ev.Kind {
	case chat.EventKindMessage, chat.EventKindAnnouncement:
		data["message"] = map[string]any{
			"msgId":       ev.ID,
			"userId":      ev.UserID,
			"username":    ev.UserName,
			"displayName": ev.DisplayName,
			"color":       ev.UserColor,
			"message":     ev.Text,
			"channel":     ev.Channel,
			"subscriber":  hasAnyRole(ev.Roles, "subscriber", "sub"),
			"role":        sbRoleRank(ev.Roles),
		}
		data["text"] = ev.Text
	case chat.EventKindCheer:
		data["bits"] = int(ev.Amount)
		data["message"] = ev.Text
	case chat.EventKindRaid:
		data["viewers"] = ev.Count
		data["from_broadcaster_user_name"] = ev.DisplayName
	case chat.EventKindSub, chat.EventKindResub, chat.EventKindGiftSub:
		data["tier"] = ev.SubTier
		data["cumulativeMonths"] = ev.Months
		data["streakMonths"] = ev.Months
		data["total"] = ev.Count
		data["recipient"] = ev.Recipient
		data["message"] = ev.Text
	case chat.EventKindRedemption:
		data["reward"] = map[string]any{
			"id":     ev.RewardID,
			"title":  ev.RewardTitle,
			"cost":   int(ev.Amount),
			"prompt": ev.Text,
		}
		data["userInput"] = ev.Text
		data["redemptionId"] = ev.ID
	case chat.EventKindSuperChat, chat.EventKindSuperSticker:
		data["amount"] = ev.Amount
		data["currency"] = ev.Currency
		data["message"] = ev.Text
	}

	return source, evType, maps.Clone(data), true
}

func hasAnyRole(roles []string, targets ...string) bool {
	for _, r := range roles {
		lr := strings.ToLower(strings.TrimSpace(r))
		if slices.Contains(targets, lr) {
			return true
		}
	}
	return false
}

func sbRoleRank(roles []string) int {
	switch {
	case hasAnyRole(roles, "broadcaster", "streamer"):
		return 4
	case hasAnyRole(roles, "mod", "moderator"):
		return 3
	case hasAnyRole(roles, "vip"):
		return 2
	case hasAnyRole(roles, "subscriber", "sub"):
		return 1
	default:
		return 0
	}
}

func stringifyArgsMap(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v == nil {
			continue
		}
		switch tv := v.(type) {
		case string:
			out[k] = tv
		case float64:
			out[k] = strconv.FormatFloat(tv, 'f', -1, 64)
		case bool:
			out[k] = strconv.FormatBool(tv)
		default:
			if b, err := json.Marshal(tv); err == nil {
				out[k] = string(b)
			} else {
				out[k] = fmt.Sprint(tv)
			}
		}
	}
	return out
}

func computeSBAuthToken(password, salt, challenge string) string {
	h1 := sha256.Sum256([]byte(password + salt))
	secret := base64.StdEncoding.EncodeToString(h1[:])
	h2 := sha256.Sum256([]byte(secret + challenge))
	return base64.StdEncoding.EncodeToString(h2[:])
}

func verifySBAuth(password, salt, challenge, provided string) bool {
	expected := computeSBAuthToken(password, salt, challenge)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(strings.TrimSpace(provided))) == 1
}

func randomBase64Token(byteLen int) string {
	buf := make([]byte, byteLen)
	_, _ = rand.Read(buf)
	return base64.StdEncoding.EncodeToString(buf)
}

func randomHexToken(byteLen int) string {
	buf := make([]byte, byteLen)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
