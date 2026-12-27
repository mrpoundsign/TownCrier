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
	"net/url"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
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

// WSGlobalVar describes one persisted or temporary global variable for GetGlobals/GetGlobal responses.
type WSGlobalVar struct {
	Name      string
	Value     any
	LastWrite time.Time
}

// WSUserGlobalVar describes one per-user global variable entry for GetUserGlobals responses.
type WSUserGlobalVar struct {
	Platform  string
	UserID    string
	UserLogin string
	UserName  string
	Name      string
	Value     any
	LastWrite time.Time
}

// WSBroadcasterPlatform summarizes connected broadcaster and bot identity for one streaming platform.
type WSBroadcasterPlatform struct {
	UserID       string
	UserLogin    string
	UserName     string
	BotUserID    string
	BotUserLogin string
	BotUserName  string
	Connected    bool
}

// WSBroadcasterInfo aggregates broadcaster state across platforms for GetBroadcaster responses.
type WSBroadcasterInfo struct {
	Platforms    map[string]WSBroadcasterPlatform
	Connected    []string
	Disconnected []string
}

// WSCommandInfo describes a configured bot chat command for GetCommands responses.
type WSCommandInfo struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Enabled       bool     `json:"enabled"`
	Group         string   `json:"group"`
	Commands      []string `json:"commands"`
	CaseSensitive bool     `json:"caseSensitive"`
	Sources       int      `json:"sources"`
}

// WSCodeTriggerInfo describes a registered custom code/plugin trigger for GetCodeTriggers responses.
type WSCodeTriggerInfo struct {
	Name      string `json:"name"`
	EventName string `json:"eventName"`
	Category  string `json:"category"`
}

// WSActiveViewer tracks a recently active chatter returned by GetActiveViewers.
type WSActiveViewer struct {
	ID             string    `json:"id"`
	Login          string    `json:"login"`
	Display        string    `json:"display"`
	Platform       string    `json:"type"`
	Role           int       `json:"role"`
	Subscribed     bool      `json:"subscribed"`
	PreviousActive time.Time `json:"previousActive"`
	LastActive     time.Time `json:"lastActive"`
}

// WSStateBackend optionally extends WSBackend with global variables, broadcaster info, commands, and code triggers.
type WSStateBackend interface {
	ListGlobals(persisted bool) []WSGlobalVar
	GetGlobal(name string, persisted bool) (WSGlobalVar, bool)
	ListUserGlobals(platform, variable string) []WSUserGlobalVar
	GetBroadcaster() WSBroadcasterInfo
	ListCommands() []WSCommandInfo
	ListCodeTriggers() []WSCodeTriggerInfo
	ExecuteCodeTrigger(triggerName string, args map[string]string) error
}

const (
	activeViewerTTL      = 15 * time.Minute
	maxActiveViewer      = 500
	defaultSBAuthTimeout = 15 * time.Second
)

// WSServer implements the Streamer.bot WebSocket server protocol (v0.2+ / 1.0.x)
// for @streamerbot/client widgets and external Streamer.bot integrations.
type WSServer struct {
	backend     WSBackend
	authTimeout time.Duration

	mu            sync.RWMutex
	// dedicatedStartMu serializes StartDedicated calls (lock order: dedicatedStartMu -> mu).
	// StopDedicated, Close, and SetPassword do not acquire dedicatedStartMu so they never block
	// behind net.Listen and can supersede an in-flight start via dedicatedGen.
	dedicatedStartMu sync.Mutex
	sharedEnabled    bool
	password      string
	clients       map[*sbClient]struct{}
	listener      net.Listener
	httpSrv       *http.Server
	dedicatedHost string
	dedicatedPort int
	dedicatedErr  string
	dedicatedGen  uint64
	closed        bool

	viewersMu     sync.Mutex
	activeViewers map[string]WSActiveViewer

	debug atomic.Bool
}

type sbClient struct {
	conn          *websocket.Conn
	dedicated     bool
	writeMu       sync.Mutex
	deadlineMu    sync.Mutex // lock order: writeMu -> deadlineMu; closeNow acquires only deadlineMu
	closed        bool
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
		"Announcement",
		"Follow",
		"Sub",
		"ReSub",
		"GiftSub",
		"GiftBomb",
		"Cheer",
		"Raid",
		"RewardRedemption",
		"ChatMessageDeleted",
		"ChatCleared",
		"UserBanned",
	},
	"YouTube": {
		"Message",
		"MessageDeleted",
		"SuperChat",
		"SuperSticker",
		"NewSponsor",
		"MemberMileStone",
		"GiftMembershipReceived",
		"UserBanned",
	},
	"Kick": {
		"ChatMessage",
		"ChatMessageDeleted",
		"ChatCleared",
		"Follow",
		"Subscription",
		"Resubscription",
		"GiftedSubscriptions",
		"RewardRedemption",
		"UserBanned",
	},
	"General": {
		"Custom",
	},
	"Command": {
		"Triggered",
	},
	"Misc": {
		"GlobalVariableUpdated",
	},
	"Obs": {
		"Connected",
		"Disconnected",
		"SceneChanged",
		"InputMuteStateChanged",
		"StreamStateChanged",
		"RecordStateChanged",
	},
	"Raw": {
		"Action",
		"ActionCompleted",
	},
}

// NewWSServer creates a Streamer.bot-compatible WebSocket server backed by backend.
func NewWSServer(backend WSBackend) *WSServer {
	return &WSServer{
		backend:       backend,
		clients:       make(map[*sbClient]struct{}),
		activeViewers: make(map[string]WSActiveViewer),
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
	closeClients(toClose)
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
// Leaving password empty disables Streamer.bot SHA-256 authentication on loopback connections;
// if a non-loopback dedicated listener is active, it is stopped immediately. Changing the
// password disconnects all existing clients so sessions cannot survive rotation or clearing.
func (s *WSServer) SetPassword(password string) {
	s.mu.Lock()
	changed := s.password != password
	s.password = password
	var (
		srv     *http.Server
		ln      net.Listener
		toClose []*sbClient
	)
	stopNonLoopback := false
	if password == "" {
		srv, ln, toClose = s.detachNonLoopbackDedicatedLocked()
		stopNonLoopback = srv != nil || ln != nil
		if stopNonLoopback {
			s.dedicatedErr = fmt.Sprintf("stopped non-loopback Streamer.bot WebSocket listener on %q after auth password was cleared", s.dedicatedHost)
		}
	}
	if changed {
		for c := range s.clients {
			toClose = append(toClose, c)
			delete(s.clients, c)
		}
	}
	s.mu.Unlock()
	if stopNonLoopback {
		log.Printf("[SB-WS] Warning: stopping non-loopback dedicated listener because auth password was cleared")
	}
	_ = shutdownDedicated(srv, ln, toClose)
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

// SetDebug enables or disables verbose [SB-WS DEBUG] request and broadcast logging.
func (s *WSServer) SetDebug(enabled bool) {
	s.debug.Store(enabled)
}

// IsDebug reports whether verbose [SB-WS DEBUG] logging is currently enabled.
func (s *WSServer) IsDebug() bool {
	return s.debug.Load()
}

// HTTPHandler returns an http.Handler suitable for mounting at `/sb-ws`.
func (s *WSServer) HTTPHandler() http.Handler {
	return s.endpointHandler(false, 0)
}

func (s *WSServer) dedicatedHandler(gen uint64) http.Handler {
	return s.endpointHandler(true, gen)
}

var sbForwardingHeaders = [...]string{
	"X-Forwarded-For",
	"Forwarded",
	"X-Real-IP",
	"X-Forwarded-Host",
	"X-Forwarded-Proto",
	"X-Forwarded-Port",
	"Via",
	"CF-Connecting-IP",
	"True-Client-IP",
	"X-Original-Forwarded-For",
	"X-Client-IP",
}

func isAllowedPasswordlessSBOrigin(origin string) bool {
	trimmed := strings.TrimSpace(origin)
	if trimmed == "" {
		return true
	}
	if strings.ContainsAny(trimmed, "?#") {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	if parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return false
	}
	if strings.HasSuffix(parsed.Host, ":") {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if p := parsed.Port(); p != "" {
		port, err := strconv.Atoi(p)
		if err != nil || port < 1 || port > 65535 {
			return false
		}
	}
	h := netguard.NormalizeHost(parsed.Hostname())
	if h == "" {
		return false
	}
	return netguard.IsLoopbackHost(h)
}

func hasForwardingHeaders(h http.Header) bool {
	if h == nil {
		return false
	}
	for _, key := range sbForwardingHeaders {
		if len(h.Values(key)) > 0 {
			return true
		}
	}
	return false
}

func extractAdmissionMeta(req *http.Request) (remoteAddr, origin string, originMalformed, proxied bool) {
	if req == nil {
		return "", "", false, false
	}
	remoteAddr = req.RemoteAddr
	proxied = hasForwardingHeaders(req.Header)
	vals := req.Header.Values("Origin")
	switch len(vals) {
	case 0:
		return remoteAddr, "", false, proxied
	case 1:
		trimmed := strings.TrimSpace(vals[0])
		if trimmed == "" {
			return remoteAddr, "", true, proxied
		}
		return remoteAddr, trimmed, false, proxied
	default:
		return remoteAddr, "", true, proxied
	}
}

// checkPasswordlessAdmissionLocked enforces origin, peer, and direct-connection rules when no password is set.
// Note: header inspection is defense-in-depth and cannot detect proxies that strip forwarding headers;
// deployments behind a reverse proxy or TCP forwarder must configure an authentication password.
// Caller must hold s.mu.
func (s *WSServer) checkPasswordlessAdmissionLocked(dedicated bool, remoteAddr, origin string, originMalformed, proxied bool) string {
	if s.password != "" {
		return ""
	}
	if originMalformed || (origin != "" && !isAllowedPasswordlessSBOrigin(origin)) {
		return "cross-origin request blocked: configure a Streamer.bot WS password for cross-origin access"
	}
	if dedicated && !netguard.IsLoopbackHost(s.dedicatedHost) {
		return "Streamer.bot WebSocket auth password required for non-loopback listener"
	}
	if proxied {
		return "Streamer.bot WebSocket auth password required for proxied clients"
	}
	if !netguard.IsLoopbackAddr(remoteAddr) {
		return "Streamer.bot WebSocket auth password required for non-loopback clients"
	}
	return ""
}

func (s *WSServer) isEndpointOpenLocked(dedicated bool, dedicatedGen uint64) bool {
	if s.closed {
		return false
	}
	if dedicated {
		return s.listener != nil && s.dedicatedGen == dedicatedGen
	}
	return s.sharedEnabled
}

func (s *WSServer) effectiveAuthTimeoutLocked() time.Duration {
	if s.authTimeout > 0 {
		return s.authTimeout
	}
	return defaultSBAuthTimeout
}

func (s *WSServer) endpointHandler(dedicated bool, dedicatedGen uint64) http.Handler {
	wsSrv := websocket.Server{
		Handshake: func(_ *websocket.Config, req *http.Request) error {
			remoteAddr, origin, originMalformed, proxied := extractAdmissionMeta(req)
			s.mu.RLock()
			if dedicated && !s.isEndpointOpenLocked(true, dedicatedGen) {
				s.mu.RUnlock()
				return errors.New("dedicated Streamer.bot WebSocket listener is no longer active")
			}
			rejectReason := s.checkPasswordlessAdmissionLocked(dedicated, remoteAddr, origin, originMalformed, proxied)
			s.mu.RUnlock()
			if rejectReason != "" {
				return errors.New(rejectReason)
			}
			return nil
		},
		Handler: func(conn *websocket.Conn) {
			s.handleConn(conn, dedicated, dedicatedGen)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteAddr, origin, originMalformed, proxied := extractAdmissionMeta(r)
		s.mu.RLock()
		hasPass := s.password != ""
		allowed := s.isEndpointOpenLocked(dedicated, dedicatedGen)
		rejectReason := s.checkPasswordlessAdmissionLocked(dedicated, remoteAddr, origin, originMalformed, proxied)
		s.mu.RUnlock()

		if hasPass {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		} else {
			if rejectReason != "" {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"status": "error",
					"error":  rejectReason,
				})
				return
			}
			if origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if !allowed {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"status":"error","error":"Streamer.bot WebSocket compatibility endpoint is disabled in TownCrier settings"}`))
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		wsSrv.ServeHTTP(w, r)
	})
}

func (s *WSServer) detachDedicatedLocked() (srv *http.Server, ln net.Listener, toClose []*sbClient) {
	s.dedicatedGen++
	srv = s.httpSrv
	ln = s.listener
	s.httpSrv = nil
	s.listener = nil
	s.dedicatedPort = 0
	for c := range s.clients {
		if c.dedicated {
			toClose = append(toClose, c)
			delete(s.clients, c)
		}
	}
	return srv, ln, toClose
}

func (s *WSServer) detachNonLoopbackDedicatedLocked() (srv *http.Server, ln net.Listener, toClose []*sbClient) {
	if s.password == "" && s.listener != nil && !netguard.IsLoopbackHost(s.dedicatedHost) {
		return s.detachDedicatedLocked()
	}
	return nil, nil, nil
}

func closeClients(clients []*sbClient) {
	for _, c := range clients {
		c.closeNow()
	}
}

func shutdownDedicated(srv *http.Server, ln net.Listener, toClose []*sbClient) error {
	closeClients(toClose)
	var retErr error
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		retErr = srv.Shutdown(ctx)
		cancel()
		if retErr != nil {
			_ = srv.Close()
		}
	}
	if ln != nil {
		if closeErr := ln.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) && retErr == nil {
			retErr = closeErr
		}
	}
	return retErr
}

func nonLoopbackBindError(host string) string {
	return fmt.Sprintf("auth password required to bind Streamer.bot WebSocket listener on non-loopback host %q", host)
}

func (s *WSServer) requireNonLoopbackPasswordLocked(host string) error {
	if !netguard.IsLoopbackHost(host) && s.password == "" {
		errMsg := nonLoopbackBindError(host)
		s.dedicatedErr = errMsg
		return errors.New(errMsg)
	}
	return nil
}

// StartDedicated starts an optional standalone Streamer.bot WebSocket listener on host:port (e.g. 127.0.0.1:8080).
// Passing port == 0 while a listener is already active on the same host reuses that listener.
func (s *WSServer) StartDedicated(host string, port int) error {
	s.dedicatedStartMu.Lock()
	defer s.dedicatedStartMu.Unlock()

	cleanHost := netguard.NormalizeHost(host)
	if cleanHost == "" {
		cleanHost = "127.0.0.1"
	}
	if port < 0 || port > 65535 {
		port = 8080
	}

	addr := net.JoinHostPort(cleanHost, strconv.Itoa(port))
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("streamer.bot WS server is closed")
	}
	if err := s.requireNonLoopbackPasswordLocked(cleanHost); err != nil {
		srv, ln, toClose := s.detachNonLoopbackDedicatedLocked()
		s.mu.Unlock()
		_ = shutdownDedicated(srv, ln, toClose)
		return err
	}
	if s.listener != nil && strings.EqualFold(s.dedicatedHost, cleanHost) && (port == 0 || s.dedicatedPort == port) {
		s.dedicatedErr = ""
		s.mu.Unlock()
		return nil
	}
	var (
		prevSrv   *http.Server
		prevLn    net.Listener
		prevClose []*sbClient
		gen       uint64
	)
	switch {
	case s.listener != nil && port != 0 && s.dedicatedPort == port:
		// Same explicit port on a different host: OS cannot bind twice, so detach and shut down first.
		prevSrv, prevLn, prevClose = s.detachDedicatedLocked()
		gen = s.dedicatedGen
	case s.listener != nil:
		// Different target port (or ephemeral port 0): bind first so a failed listen keeps the existing listener alive.
		gen = s.dedicatedGen
	default:
		s.dedicatedGen++
		gen = s.dedicatedGen
	}
	s.mu.Unlock()

	if prevSrv != nil || prevLn != nil || len(prevClose) > 0 {
		_ = shutdownDedicated(prevSrv, prevLn, prevClose)
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return errors.New("streamer.bot WS server is closed")
		}
		if s.dedicatedGen != gen {
			s.mu.Unlock()
			return errors.New("dedicated Streamer.bot WebSocket listener start superseded")
		}
		if err := s.requireNonLoopbackPasswordLocked(cleanHost); err != nil {
			s.mu.Unlock()
			return err
		}
		s.mu.Unlock()
	}

	// Bind outside s.mu so slow DNS lookups cannot stall active requests or SetPassword.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.mu.Lock()
		if !s.closed && s.dedicatedGen == gen {
			s.dedicatedErr = err.Error()
		}
		s.mu.Unlock()
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = ln.Close()
		return errors.New("streamer.bot WS server is closed")
	}
	if s.dedicatedGen != gen {
		// Superseded by a concurrent StopDedicated, Close, or newer StartDedicated.
		s.mu.Unlock()
		_ = ln.Close()
		return errors.New("dedicated Streamer.bot WebSocket listener start superseded")
	}
	if err := s.requireNonLoopbackPasswordLocked(cleanHost); err != nil {
		s.mu.Unlock()
		_ = ln.Close()
		return err
	}
	var (
		swapSrv   *http.Server
		swapLn    net.Listener
		swapClose []*sbClient
	)
	if s.listener != nil {
		swapSrv, swapLn, swapClose = s.detachDedicatedLocked()
		gen = s.dedicatedGen
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.Handle("/", s.dedicatedHandler(gen))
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

	if swapSrv != nil || swapLn != nil || len(swapClose) > 0 {
		_ = shutdownDedicated(swapSrv, swapLn, swapClose)
	}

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
	srv, ln, toClose := s.detachDedicatedLocked()
	s.mu.Unlock()
	return shutdownDedicated(srv, ln, toClose)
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
	srv, ln, toClose := s.detachDedicatedLocked()
	for c := range s.clients {
		toClose = append(toClose, c)
		delete(s.clients, c)
	}
	s.mu.Unlock()
	return shutdownDedicated(srv, ln, toClose)
}

func (s *WSServer) isEndpointOpen(dedicated bool, dedicatedGen uint64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isEndpointOpenLocked(dedicated, dedicatedGen)
}

const (
	maxSBWSPayloadBytes        = 4 << 20  // 4 MiB per authenticated Streamer.bot WebSocket frame
	maxSBWSPreAuthPayloadBytes = 16 << 10 // 16 KiB prior to Authenticate
)

func (s *WSServer) handleConn(conn *websocket.Conn, dedicated bool, dedicatedGen uint64) {
	defer func() { _ = conn.Close() }()
	conn.MaxPayloadBytes = maxSBWSPayloadBytes

	remoteAddr, origin, originMalformed, proxied := extractAdmissionMeta(conn.Request())

	sessionID := randomHexToken(12)
	s.mu.Lock()
	if !s.isEndpointOpenLocked(dedicated, dedicatedGen) {
		s.mu.Unlock()
		return
	}
	if rejectReason := s.checkPasswordlessAdmissionLocked(dedicated, remoteAddr, origin, originMalformed, proxied); rejectReason != "" {
		s.mu.Unlock()
		log.Printf("[SB-WS] Rejecting unauthenticated connection (remote=%s, origin=%q, proxied=%v, dedicated=%v): %s", remoteAddr, origin, proxied, dedicated, rejectReason)
		return
	}
	hasAuth := s.password != ""
	var authTimeout time.Duration
	c := &sbClient{
		conn:          conn,
		dedicated:     dedicated,
		subs:          make(map[string]map[string]bool),
		authenticated: !hasAuth,
		sessionID:     sessionID,
	}
	if hasAuth {
		c.salt = randomBase64Token(24)
		c.challenge = randomBase64Token(24)
		authTimeout = s.effectiveAuthTimeoutLocked()
		conn.MaxPayloadBytes = maxSBWSPreAuthPayloadBytes
	}
	s.clients[c] = struct{}{}
	clientTotal := len(s.clients)
	s.mu.Unlock()
	log.Printf("[SB-WS] Client connected (session=%s, dedicated=%v, authRequired=%v, clients=%d)", c.sessionID, dedicated, hasAuth, clientTotal)

	defer func() {
		s.mu.Lock()
		delete(s.clients, c)
		remaining := len(s.clients)
		s.mu.Unlock()
		c.closeNow()
		log.Printf("[SB-WS] Client disconnected (session=%s, dedicated=%v, clients=%d)", c.sessionID, dedicated, remaining)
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
		if !c.setReadDeadline(time.Now().Add(authTimeout)) {
			return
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
		if !s.isEndpointOpen(dedicated, dedicatedGen) {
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

	if s.debug.Load() {
		s.logDebugRequest(c.sessionID, reqType, reqID, req)
	}

	if strings.EqualFold(reqType, "Authenticate") {
		provided, _ := req["authentication"].(string)
		s.mu.Lock()
		_, active := s.clients[c]
		if !active {
			s.mu.Unlock()
			return true
		}
		if c.authenticated && s.password == "" {
			s.mu.Unlock()
			_ = c.sendJSON(map[string]any{
				"id":     reqID,
				"status": "ok",
			})
			return false
		}
		ok := s.password != "" && verifySBAuth(s.password, c.salt, c.challenge, provided)
		if ok {
			c.authenticated = true
		} else {
			c.authenticated = false
			delete(s.clients, c)
		}
		s.mu.Unlock()

		if ok {
			c.conn.MaxPayloadBytes = maxSBWSPayloadBytes
			if !c.setReadDeadline(time.Time{}) {
				return true
			}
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

	s.mu.RLock()
	_, active := s.clients[c]
	authed := c.authenticated
	s.mu.RUnlock()
	if !active {
		return true
	}
	if !authed {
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

	case "GetGlobals":
		persisted := true
		if b, ok := req["persisted"].(bool); ok {
			persisted = b
		}
		var vars []WSGlobalVar
		if sb, ok := s.backend.(WSStateBackend); ok {
			vars = sb.ListGlobals(persisted)
		}
		varMap := make(map[string]any, len(vars))
		for _, v := range vars {
			lw := ""
			if !v.LastWrite.IsZero() {
				lw = v.LastWrite.UTC().Format(time.RFC3339Nano)
			}
			varMap[v.Name] = map[string]any{
				"name":      v.Name,
				"value":     v.Value,
				"lastWrite": lw,
			}
		}
		_ = c.sendJSON(map[string]any{
			"id":        reqID,
			"status":    "ok",
			"count":     len(varMap),
			"variables": varMap,
		})

	case "GetGlobal":
		varName, _ := req["variable"].(string)
		if strings.TrimSpace(varName) == "" {
			varName, _ = req["name"].(string)
		}
		varName = strings.TrimSpace(varName)
		persisted := true
		if b, ok := req["persisted"].(bool); ok {
			persisted = b
		}
		sb, ok := s.backend.(WSStateBackend)
		if !ok || varName == "" {
			_ = c.sendJSON(map[string]any{
				"id":     reqID,
				"status": "error",
				"error":  "variable not found",
			})
			return false
		}
		v, found := sb.GetGlobal(varName, persisted)
		if !found {
			_ = c.sendJSON(map[string]any{
				"id":     reqID,
				"status": "error",
				"error":  "variable not found",
			})
			return false
		}
		lw := ""
		if !v.LastWrite.IsZero() {
			lw = v.LastWrite.UTC().Format(time.RFC3339Nano)
		}
		_ = c.sendJSON(map[string]any{
			"id":       reqID,
			"status":   "ok",
			"variable": v.Name,
			"value":    v.Value,
			"variables": map[string]any{
				v.Name: map[string]any{
					"name":      v.Name,
					"value":     v.Value,
					"lastWrite": lw,
				},
			},
		})

	case "GetUserGlobals", "TwitchGetUserGlobals", "YouTubeGetUserGlobals", "KickGetUserGlobals":
		plat := ""
		switch reqType {
		case "TwitchGetUserGlobals":
			plat = "twitch"
		case "YouTubeGetUserGlobals":
			plat = "youtube"
		case "KickGetUserGlobals":
			plat = "kick"
		}
		if pOverride, ok := req["platform"].(string); ok && strings.TrimSpace(pOverride) != "" {
			plat = strings.ToLower(strings.TrimSpace(pOverride))
		}
		varName, _ := req["variable"].(string)
		if strings.TrimSpace(varName) == "" {
			varName, _ = req["name"].(string)
		}
		var items []WSUserGlobalVar
		if sb, ok := s.backend.(WSStateBackend); ok {
			items = sb.ListUserGlobals(plat, strings.TrimSpace(varName))
		}
		varsOut := make([]map[string]any, 0, len(items))
		for _, u := range items {
			lw := ""
			if !u.LastWrite.IsZero() {
				lw = u.LastWrite.UTC().Format(time.RFC3339Nano)
			}
			varsOut = append(varsOut, map[string]any{
				"id":           u.UserID,
				"login":        u.UserLogin,
				"name":         u.UserName,
				"type":         u.Platform,
				"variableName": u.Name,
				"value":        u.Value,
				"lastWrite":    lw,
			})
		}
		_ = c.sendJSON(map[string]any{
			"id":        reqID,
			"status":    "ok",
			"count":     len(varsOut),
			"variables": varsOut,
		})

	case "GetBroadcaster":
		var info WSBroadcasterInfo
		if sb, ok := s.backend.(WSStateBackend); ok {
			info = sb.GetBroadcaster()
		}
		platformsOut := make(map[string]any)
		if tw, ok := info.Platforms["twitch"]; ok {
			platformsOut["twitch"] = map[string]any{
				"broadcastUser":     tw.UserName,
				"broadcastUserName": tw.UserLogin,
				"broadcastUserId":   tw.UserID,
				"botUser":           tw.BotUserName,
				"botUserName":       tw.BotUserLogin,
				"botUserId":         tw.BotUserID,
			}
		}
		if yt, ok := info.Platforms["youtube"]; ok {
			platformsOut["youtube"] = map[string]any{
				"broadcastUserName": yt.UserName,
				"broadcastUserId":   yt.UserID,
			}
		}
		if kk, ok := info.Platforms["kick"]; ok {
			platformsOut["kick"] = map[string]any{
				"broadcasterLogin":    kk.UserLogin,
				"broadcasterUserName": kk.UserName,
				"broadcasterUserId":   kk.UserID,
			}
		}
		connected := info.Connected
		if connected == nil {
			connected = []string{}
		}
		disconnected := info.Disconnected
		if disconnected == nil {
			disconnected = []string{}
		}
		_ = c.sendJSON(map[string]any{
			"id":           reqID,
			"status":       "ok",
			"platforms":    platformsOut,
			"connected":    connected,
			"disconnected": disconnected,
		})

	case "GetCommands":
		var cmds []WSCommandInfo
		if sb, ok := s.backend.(WSStateBackend); ok {
			cmds = sb.ListCommands()
		}
		if cmds == nil {
			cmds = []WSCommandInfo{}
		}
		_ = c.sendJSON(map[string]any{
			"id":       reqID,
			"status":   "ok",
			"count":    len(cmds),
			"commands": cmds,
		})

	case "GetCodeTriggers":
		var trigs []WSCodeTriggerInfo
		if sb, ok := s.backend.(WSStateBackend); ok {
			trigs = sb.ListCodeTriggers()
		}
		if trigs == nil {
			trigs = []WSCodeTriggerInfo{}
		}
		_ = c.sendJSON(map[string]any{
			"id":       reqID,
			"status":   "ok",
			"count":    len(trigs),
			"triggers": trigs,
		})

	case "ExecuteCodeTrigger":
		trigName, _ := req["triggerName"].(string)
		if strings.TrimSpace(trigName) == "" {
			trigName, _ = req["eventName"].(string)
		}
		if strings.TrimSpace(trigName) == "" {
			trigName, _ = req["trigger"].(string)
		}
		trigName = strings.TrimSpace(trigName)
		sb, ok := s.backend.(WSStateBackend)
		if !ok {
			_ = c.sendJSON(map[string]any{
				"id":     reqID,
				"status": "error",
				"error":  "TownCrier code trigger backend unavailable",
			})
			return false
		}
		if err := sb.ExecuteCodeTrigger(trigName, stringifyArgsMap(req["args"])); err != nil {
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

	case "GetActiveViewers":
		viewers := s.snapshotActiveViewers()
		_ = c.sendJSON(map[string]any{
			"id":      reqID,
			"status":  "ok",
			"count":   len(viewers),
			"viewers": viewers,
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
		"mode":       "normal",
	}
}

// BroadcastChatEvent translates a TownCrier chat.Event into Streamer.bot JSON format
// and sends it to all authenticated clients subscribed to that source/type.
func (s *WSServer) BroadcastChatEvent(ev *chat.Event) {
	if ev == nil {
		return
	}
	s.recordActiveViewer(ev)
	if !s.IsActive() {
		return
	}
	source, evType, data, ok := mapChatEventToSB(ev)
	if !ok {
		return
	}
	s.broadcastEvent(source, evType, data)
}

func (s *WSServer) recordActiveViewer(ev *chat.Event) {
	if ev == nil || (ev.UserID == "" && ev.UserName == "") {
		return
	}
	plat := strings.ToLower(strings.TrimSpace(ev.Platform))
	if plat == "" {
		plat = "twitch"
	}
	ident := strings.TrimSpace(ev.UserID)
	if ident == "" {
		ident = strings.TrimSpace(ev.UserName)
	}
	key := plat + ":" + strings.ToLower(ident)
	now := time.Now().UTC()
	disp := strings.TrimSpace(ev.DisplayName)
	if disp == "" {
		disp = ev.UserName
	}

	s.viewersMu.Lock()
	defer s.viewersMu.Unlock()
	if s.activeViewers == nil {
		s.activeViewers = make(map[string]WSActiveViewer)
	}
	for k, existing := range s.activeViewers {
		if now.Sub(existing.LastActive) > activeViewerTTL {
			delete(s.activeViewers, k)
		}
	}
	prev := now
	if existing, exists := s.activeViewers[key]; exists {
		prev = existing.LastActive
	} else if len(s.activeViewers) >= maxActiveViewer {
		oldestKey := ""
		var oldestTime time.Time
		for k, existing := range s.activeViewers {
			if oldestKey == "" || existing.LastActive.Before(oldestTime) {
				oldestKey = k
				oldestTime = existing.LastActive
			}
		}
		if oldestKey != "" {
			delete(s.activeViewers, oldestKey)
		}
	}
	s.activeViewers[key] = WSActiveViewer{
		ID:             ev.UserID,
		Login:          ev.UserName,
		Display:        disp,
		Platform:       plat,
		Role:           sbRoleRank(ev.Roles),
		Subscribed:     hasAnyRole(ev.Roles, "subscriber", "sub"),
		PreviousActive: prev,
		LastActive:     now,
	}
}

func (s *WSServer) snapshotActiveViewers() []WSActiveViewer {
	now := time.Now().UTC()
	s.viewersMu.Lock()
	out := make([]WSActiveViewer, 0, len(s.activeViewers))
	for k, v := range s.activeViewers {
		if now.Sub(v.LastActive) > activeViewerTTL {
			delete(s.activeViewers, k)
			continue
		}
		out = append(out, v)
	}
	s.viewersMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastActive.After(out[j].LastActive)
	})
	return out
}

// BroadcastModerationEvent emits Twitch/YouTube/Kick moderation events to subscribed Streamer.bot WS clients.
func (s *WSServer) BroadcastModerationEvent(ev *chat.ModerationEvent) {
	if ev == nil || !s.IsActive() {
		return
	}
	plat := strings.ToLower(strings.TrimSpace(ev.Platform))
	var source string
	switch plat {
	case "twitch":
		source = "Twitch"
	case "youtube":
		source = "YouTube"
	case "kick":
		source = "Kick"
	default:
		return
	}
	var evType string
	switch ev.Action {
	case chat.ModActionDeleteMessage:
		if source == "YouTube" {
			evType = "MessageDeleted"
		} else {
			evType = "ChatMessageDeleted"
		}
	case chat.ModActionBanUser:
		evType = "UserBanned"
	case chat.ModActionClearChat:
		if source == "YouTube" {
			return
		}
		evType = "ChatCleared"
	default:
		return
	}
	data := map[string]any{
		"platform":  plat,
		"channel":   ev.Channel,
		"action":    string(ev.Action),
		"messageId": ev.TargetMessageID,
		"userId":    ev.TargetUserID,
	}
	s.broadcastEvent(source, evType, data)
}

// BroadcastCommandTriggered emits Command.Triggered when a bot chat command fires.
func (s *WSServer) BroadcastCommandTriggered(cmdID, cmdName, trigger, platform, userID, userName, displayName, rawInput string) {
	if !s.IsActive() {
		return
	}
	if displayName == "" {
		displayName = userName
	}
	s.broadcastEvent("Command", "Triggered", map[string]any{
		"commandId":   cmdID,
		"commandName": cmdName,
		"command":     trigger,
		"source":      platform,
		"userId":      userID,
		"userName":    userName,
		"displayName": displayName,
		"rawInput":    rawInput,
	})
}

// BroadcastGlobalVariableUpdated emits Misc.GlobalVariableUpdated when a global variable changes.
func (s *WSServer) BroadcastGlobalVariableUpdated(name string, oldVal, newVal any, persisted bool) {
	if !s.IsActive() || strings.TrimSpace(name) == "" {
		return
	}
	s.broadcastEvent("Misc", "GlobalVariableUpdated", map[string]any{
		"name":      name,
		"oldValue":  oldVal,
		"newValue":  newVal,
		"persisted": persisted,
	})
}

// BroadcastOBSEvent forwards an OBS WebSocket event to subscribed Obs.* clients.
func (s *WSServer) BroadcastOBSEvent(eventType string, data map[string]any) {
	if !s.IsActive() {
		return
	}
	var sbType string
	switch eventType {
	case "CurrentProgramSceneChanged":
		sbType = "SceneChanged"
	case "InputMuteStateChanged":
		sbType = "InputMuteStateChanged"
	case "StreamStateChanged":
		sbType = "StreamStateChanged"
	case "RecordStateChanged":
		sbType = "RecordStateChanged"
	default:
		return
	}
	payload := maps.Clone(data)
	if payload == nil {
		payload = map[string]any{}
	}
	if sbType == "SceneChanged" {
		if sc, ok := payload["sceneName"].(string); ok {
			payload["scene"] = sc
		}
	}
	s.broadcastEvent("Obs", sbType, payload)
}

// BroadcastOBSConnectionState emits Obs.Connected or Obs.Disconnected on OBS connection transitions.
func (s *WSServer) BroadcastOBSConnectionState(connected bool, address string) {
	if !s.IsActive() {
		return
	}
	evType := "Disconnected"
	if connected {
		evType = "Connected"
	}
	s.broadcastEvent("Obs", evType, map[string]any{
		"connected": connected,
		"address":   address,
	})
}

// BroadcastActionLifecycle emits Raw.Action (start) or Raw.ActionCompleted (finish) when an action runs.
func (s *WSServer) BroadcastActionLifecycle(actionID, actionName string, completed bool) {
	if !s.IsActive() {
		return
	}
	evType := "Action"
	if completed {
		evType = "ActionCompleted"
	}
	s.broadcastEvent("Raw", evType, map[string]any{
		"id":   actionID,
		"name": actionName,
	})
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
	totalClients := len(s.clients)
	targets := make([]*sbClient, 0, totalClients)
	for c := range s.clients {
		if c.authenticated && c.isSubscribed(source, evType) {
			targets = append(targets, c)
		}
	}
	s.mu.RUnlock()

	if len(targets) == 0 {
		if s.debug.Load() {
			log.Printf("[SB-WS DEBUG] -> %s.%s targets=0/%d (no subscribed authenticated clients)", source, evType, totalClients)
		}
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
	if s.debug.Load() {
		preview := string(raw)
		if len(preview) > 600 {
			preview = preview[:600] + "..."
		}
		log.Printf("[SB-WS DEBUG] -> %s.%s targets=%d/%d payload=%s", source, evType, len(targets), totalClients, preview)
	}
	for _, c := range targets {
		if sendErr := c.sendRaw(raw); sendErr != nil {
			c.closeNow()
		}
	}
}

func (s *WSServer) logDebugRequest(sessionID, reqType, reqID string, req map[string]any) {
	detail := ""
	switch reqType {
	case "Subscribe", "UnSubscribe":
		if evMap, ok := req["events"].(map[string]any); ok {
			if b, err := json.Marshal(evMap); err == nil {
				detail = " events=" + string(b)
			}
		}
	case "DoAction":
		var actID, actName string
		if actMap, ok := req["action"].(map[string]any); ok {
			actID, _ = actMap["id"].(string)
			actName, _ = actMap["name"].(string)
		} else if sName, ok := req["action"].(string); ok {
			actName = sName
		}
		detail = fmt.Sprintf(" actionId=%q actionName=%q", actID, actName)
	case "GetGlobal":
		varName, _ := req["variable"].(string)
		if varName == "" {
			varName, _ = req["name"].(string)
		}
		detail = fmt.Sprintf(" variable=%q", varName)
	case "ExecuteCodeTrigger":
		trigName, _ := req["triggerName"].(string)
		detail = fmt.Sprintf(" triggerName=%q", trigName)
	case "Authenticate":
		detail = " (credentials redacted)"
	}
	log.Printf("[SB-WS DEBUG] <- session=%s request=%q id=%q%s", sessionID, reqType, reqID, detail)
}

func (c *sbClient) sendJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.sendRaw(raw)
}

func (c *sbClient) closeNow() {
	c.deadlineMu.Lock()
	if c.closed {
		c.deadlineMu.Unlock()
		return
	}
	c.closed = true
	_ = c.conn.SetDeadline(time.Now())
	c.deadlineMu.Unlock()
	_ = c.conn.Close()
}

func (c *sbClient) setReadDeadline(t time.Time) bool {
	c.deadlineMu.Lock()
	defer c.deadlineMu.Unlock()
	if c.closed {
		return false
	}
	_ = c.conn.SetReadDeadline(t)
	return true
}

func (c *sbClient) sendRaw(raw []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.deadlineMu.Lock()
	if c.closed {
		c.deadlineMu.Unlock()
		return net.ErrClosed
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	c.deadlineMu.Unlock()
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
		case chat.EventKindMessage:
			evType = "ChatMessage"
		case chat.EventKindAnnouncement:
			evType = "Announcement"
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
		case chat.EventKindSub:
			evType = "NewSponsor"
		case chat.EventKindResub:
			if ev.Months > 1 {
				evType = "MemberMileStone"
			} else {
				evType = "NewSponsor"
			}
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
		case chat.EventKindSub:
			evType = "Subscription"
		case chat.EventKindResub:
			evType = "Resubscription"
		case chat.EventKindGiftSub:
			evType = "GiftedSubscriptions"
		case chat.EventKindRedemption:
			evType = "RewardRedemption"
		default:
			return "", "", nil, false
		}
	default:
		return "", "", nil, false
	}

	isBroadcaster := hasAnyRole(ev.Roles, "broadcaster", "streamer")
	isMod := hasAnyRole(ev.Roles, "mod", "moderator")
	isVIP := hasAnyRole(ev.Roles, "vip")
	isSub := hasAnyRole(ev.Roles, "subscriber", "sub")
	isVerified := hasAnyRole(ev.Roles, "verified")
	displayName := strings.TrimSpace(ev.DisplayName)
	if displayName == "" {
		displayName = ev.UserName
	}
	login := strings.ToLower(strings.TrimSpace(ev.UserName))
	roleRank := sbRoleRank(ev.Roles)
	badges := buildSBBadges(plat, ev.Roles)

	user := map[string]any{
		"id":               ev.UserID,
		"login":            login,
		"name":             displayName,
		"displayName":      displayName,
		"color":            ev.UserColor,
		"role":             roleRank,
		"roles":            ev.Roles,
		"badges":           badges,
		"subscribed":       isSub,
		"isSubscribed":     isSub,
		"isSponsor":        isSub,
		"isModerator":      isMod,
		"isVip":            isVIP,
		"isBroadcaster":    isBroadcaster,
		"isOwner":          isBroadcaster,
		"isVerified":       isVerified,
		"subscriptionTier": ev.SubTier,
		"profilePicture":   ev.AvatarURL,
		"profileImageUrl":  ev.AvatarURL,
		"type":             plat,
	}
	if plat == "youtube" {
		ytUserURL := ""
		if strings.TrimSpace(ev.UserID) != "" {
			ytUserURL = "https://www.youtube.com/channel/" + strings.TrimSpace(ev.UserID)
		}
		user["url"] = ytUserURL
	}

	data = map[string]any{
		"user":          user,
		"userId":        ev.UserID,
		"userName":      displayName,
		"channel":       ev.Channel,
		"platform":      plat,
		"subscriber":    isSub,
		"isSubscribed":  isSub,
		"isModerator":   isMod,
		"isVip":         isVIP,
		"isBroadcaster": isBroadcaster,
		"role":          roleRank,
	}

	switch ev.Kind {
	case chat.EventKindMessage, chat.EventKindAnnouncement:
		msgID := strings.TrimSpace(ev.ID)
		if msgID == "" {
			msgID = "tc-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		}
		isAction := strings.HasPrefix(ev.Text, "/me ")
		emotes := make([]map[string]any, 0, len(ev.EmoteSpans))
		for _, sp := range ev.EmoteSpans {
			emotes = append(emotes, map[string]any{
				"id":         sp.ID,
				"name":       sp.Name,
				"type":       plat,
				"imageUrl":   sp.ImageURL(plat),
				"startIndex": sp.Start,
				"endIndex":   sp.End,
			})
		}
		parts := buildSBMessageParts(ev.Text, ev.EmoteSpans, plat)

		data["messageId"] = msgID
		data["eventId"] = msgID
		data["text"] = ev.Text
		data["emotes"] = emotes
		data["parts"] = parts
		data["isReply"] = ev.IsReply
		data["isInSharedChat"] = false
		data["isFromSharedChatGuest"] = false
		data["meta"] = map[string]any{
			"isMe":          isAction,
			"firstMessage":  false,
			"isHighlighted": false,
		}
		if ev.IsReply {
			data["reply"] = map[string]any{
				"userName": ev.ReplyToUser,
				"msgBody":  "",
				"content":  "",
				"sender": map[string]any{
					"name": ev.ReplyToUser,
				},
			}
		}

		if plat == "youtube" {
			data["message"] = ev.Text
			broadcastTags := []string{}
			if strings.EqualFold(ev.StreamOrientation, "vertical") {
				broadcastTags = append(broadcastTags, "vertical")
			}
			data["broadcast"] = map[string]any{
				"id":        ev.StreamID,
				"channelId": ev.Channel,
				"title":     ev.StreamTitle,
				"tags":      broadcastTags,
			}
		} else {
			data["message"] = map[string]any{
				"msgId":         msgID,
				"userId":        ev.UserID,
				"username":      ev.UserName,
				"displayName":   displayName,
				"color":         ev.UserColor,
				"message":       ev.Text,
				"channel":       ev.Channel,
				"subscriber":    isSub,
				"isSubscribed":  isSub,
				"isModerator":   isMod,
				"isVip":         isVIP,
				"isBroadcaster": isBroadcaster,
				"isAction":      isAction,
				"isReply":       ev.IsReply,
				"replyToUser":   ev.ReplyToUser,
				"firstMessage":  false,
				"emotes":        emotes,
				"parts":         parts,
				"badges":        badges,
				"role":          roleRank,
			}
			if plat == "kick" {
				data["sender"] = user
			}
		}
	case chat.EventKindFollow:
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		data["user_id"] = ev.UserID
		data["user_login"] = ev.UserName
		data["user_name"] = ev.DisplayName
		data["followed_at"] = ts.UTC().Format(time.RFC3339)
	case chat.EventKindCheer:
		data["bits"] = int(ev.Amount)
		data["message"] = ev.Text
		data["text"] = ev.Text
		data["isAnonymous"] = ev.UserID == "" && ev.UserName == ""
	case chat.EventKindRaid:
		data["viewers"] = ev.Count
		data["from"] = user
		data["from_broadcaster_user_id"] = ev.UserID
		data["from_broadcaster_user_login"] = ev.UserName
		data["from_broadcaster_user_name"] = ev.DisplayName
	case chat.EventKindSub, chat.EventKindResub, chat.EventKindGiftSub:
		data["tier"] = ev.SubTier
		data["subTier"] = ev.SubTier
		data["sub_tier"] = ev.SubTier
		data["isPrime"] = strings.EqualFold(strings.TrimSpace(ev.SubTier), "prime")
		data["months"] = ev.Months
		data["cumulativeMonths"] = ev.Months
		data["streakMonths"] = ev.Months
		data["total"] = ev.Count
		data["gifts"] = ev.Count
		data["recipient"] = ev.Recipient
		data["recipientUser"] = ev.Recipient
		data["recipientUserName"] = strings.ToLower(strings.TrimSpace(ev.Recipient))
		data["message"] = ev.Text
	case chat.EventKindRedemption:
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		data["id"] = ev.ID
		data["redemptionId"] = ev.ID
		data["status"] = "unfulfilled"
		data["redeemedAt"] = ts.UTC().Format(time.RFC3339)
		data["reward"] = map[string]any{
			"id":     ev.RewardID,
			"title":  ev.RewardTitle,
			"cost":   int(ev.Amount),
			"prompt": ev.Text,
		}
		data["userInput"] = ev.Text
		data["user_input"] = ev.Text
	case chat.EventKindSuperChat, chat.EventKindSuperSticker:
		data["amount"] = ev.Amount
		data["currency"] = ev.Currency
		data["message"] = ev.Text
	}

	return source, evType, maps.Clone(data), true
}

func buildSBMessageParts(text string, spans []chat.EmoteSpan, platform string) []map[string]any {
	if len(spans) == 0 {
		return []map[string]any{{"type": "text", "text": text}}
	}
	srcLabel := "Twitch"
	switch platform {
	case "kick":
		srcLabel = "Kick"
	case "youtube":
		srcLabel = "YouTube"
	}
	runes := []rune(text)
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b chat.EmoteSpan) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}
		return a.End - b.End
	})
	parts := make([]map[string]any, 0, len(sorted)*2+1)
	cursor := 0
	for _, sp := range sorted {
		if sp.Start < cursor || sp.Start < 0 || sp.End > len(runes) || sp.End <= sp.Start {
			continue
		}
		if sp.Start > cursor {
			parts = append(parts, map[string]any{
				"type": "text",
				"text": string(runes[cursor:sp.Start]),
			})
		}
		name := sp.Name
		if name == "" {
			name = string(runes[sp.Start:sp.End])
		}
		imgURL := sp.ImageURL(platform)
		parts = append(parts, map[string]any{
			"type":     "emote",
			"text":     name,
			"id":       sp.ID,
			"source":   srcLabel,
			"imageUrl": imgURL,
			"url":      imgURL,
		})
		cursor = sp.End
	}
	if cursor < len(runes) {
		parts = append(parts, map[string]any{
			"type": "text",
			"text": string(runes[cursor:]),
		})
	}
	if len(parts) == 0 {
		return []map[string]any{{"type": "text", "text": text}}
	}
	return parts
}

func buildSBBadges(platform string, roles []string) []map[string]any {
	out := []map[string]any{}
	if len(roles) == 0 || platform == "youtube" {
		return out
	}
	seen := make(map[string]bool, len(roles))
	switch platform {
	case "kick":
		for _, r := range roles {
			id := ""
			count := 0
			switch strings.ToLower(strings.TrimSpace(r)) {
			case "broadcaster", "streamer":
				id = "broadcaster"
			case "mod", "moderator":
				id = "moderator"
			case "vip":
				id = "vip"
			case "sub", "subscriber":
				id = "subscriber"
				count = 1
			case "og":
				id = "og"
			case "founder":
				id = "founder"
			case "verified":
				id = "verified"
			}
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			badge := map[string]any{
				"id":   id,
				"text": id,
				"type": id,
			}
			if count > 0 {
				badge["count"] = count
			}
			out = append(out, badge)
		}
	case "twitch":
		for _, r := range roles {
			name := ""
			imgURL := ""
			switch strings.ToLower(strings.TrimSpace(r)) {
			case "broadcaster", "streamer":
				name = "broadcaster"
				imgURL = "https://static-cdn.jtvnw.net/badges/v1/5527c58c-fb7d-422d-b71b-f309dcb85cc1/1"
			case "mod", "moderator":
				name = "moderator"
				imgURL = "https://static-cdn.jtvnw.net/badges/v1/3267646d-33f0-4b17-b3df-f923a41db1d0/1"
			case "vip":
				name = "vip"
				imgURL = "https://static-cdn.jtvnw.net/badges/v1/b817aba4-fad8-49e2-b88a-7cc744dfa6ec/1"
			}
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, map[string]any{
				"name":     name,
				"version":  "1",
				"imageUrl": imgURL,
			})
		}
	}
	return out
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
