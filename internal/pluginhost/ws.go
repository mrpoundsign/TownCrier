package pluginhost

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	maxWSConnsPerPlugin = 8
	wsDialTimeout       = 10 * time.Second
	wsWriteTimeout      = 5 * time.Second
	maxWSMessageBytes   = 2 * 1024 * 1024
	wsEventQueueSize    = 128
)

type wsFrame struct {
	isBinary bool
	data     []byte
}

var rawWSCodec = websocket.Codec{
	Marshal: func(v any) ([]byte, byte, error) {
		f, ok := v.(wsFrame)
		if !ok {
			return nil, 0, errors.New("expected wsFrame")
		}
		if f.isBinary {
			return f.data, websocket.BinaryFrame, nil
		}
		return f.data, websocket.TextFrame, nil
	},
	Unmarshal: func(data []byte, payloadType byte, v any) error {
		f, ok := v.(*wsFrame)
		if !ok {
			return errors.New("expected *wsFrame")
		}
		cp := make([]byte, len(data))
		copy(cp, data)
		f.isBinary = payloadType == websocket.BinaryFrame
		f.data = cp
		return nil
	},
}

type wsConnHandle struct {
	id         string
	gen        uint64
	cancel     context.CancelFunc
	writeMu    sync.Mutex
	connMu     sync.Mutex
	closed     bool
	conn       *websocket.Conn
	userClosed atomic.Bool
	replaced   atomic.Bool
}

func (h *wsConnHandle) setConn(c *websocket.Conn) bool {
	h.connMu.Lock()
	if h.closed {
		h.connMu.Unlock()
		if c != nil {
			_ = c.Close()
		}
		return false
	}
	h.conn = c
	h.connMu.Unlock()
	return true
}

func (h *wsConnHandle) getConn() *websocket.Conn {
	h.connMu.Lock()
	c := h.conn
	h.connMu.Unlock()
	return c
}

func (h *wsConnHandle) closeConn() {
	h.connMu.Lock()
	h.closed = true
	c := h.conn
	h.conn = nil
	h.connMu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

type wsHub struct {
	mu      sync.Mutex
	started bool
	closed  bool
	nextGen uint64
	conns   map[string]*wsConnHandle
	dialer  func(ctx context.Context, network, addr string) (net.Conn, error)

	eventCh chan *pluginv1.WSEvent
	stopCh  chan struct{}
	sockWG  sync.WaitGroup
	dispWG  sync.WaitGroup
}

func newWSHub() *wsHub {
	return &wsHub{
		conns:   make(map[string]*wsConnHandle),
		dialer:  netguard.NewSafeDialContext(netguard.SafeClientOptions{DialTimeout: wsDialTimeout}),
		eventCh: make(chan *pluginv1.WSEvent, wsEventQueueSize),
		stopCh:  make(chan struct{}),
	}
}

// Start launches the single ordered dispatcher delivering WS events to ent.
func (h *wsHub) Start(ent *pluginEntry) {
	if h == nil || ent == nil {
		return
	}
	h.mu.Lock()
	if h.started || h.closed {
		h.mu.Unlock()
		return
	}
	h.started = true
	stopCh := h.stopCh
	eventCh := h.eventCh
	h.dispWG.Add(1)
	h.mu.Unlock()

	go func() {
		defer h.dispWG.Done()
		for {
			select {
			case <-stopCh:
				return
			case ev, ok := <-eventCh:
				if !ok || ev == nil {
					return
				}
				h.mu.Lock()
				closed := h.closed
				h.mu.Unlock()
				if closed {
					return
				}
				ent.mu.RLock()
				be := ent.backend
				ent.mu.RUnlock()
				if be == nil {
					continue
				}
				_, err := be.Dispatch(context.Background(), &pluginv1.HostEnvelope{
					Payload: &pluginv1.HostEnvelope_OnWsEvent{
						OnWsEvent: &pluginv1.OnWSEventRequest{Event: ev},
					},
				})
				if err != nil {
					ent.logs.Append("ws event dispatch error: " + err.Error())
				}
			}
		}
	}()
}

// Stop closes all active sockets and waits for socket dial/read goroutines to exit.
// Call Wait after closing the plugin backend so any in-flight Dispatch returns cleanly first.
func (h *wsHub) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		close(h.stopCh)
	}
	handles := make([]*wsConnHandle, 0, len(h.conns))
	for id, handle := range h.conns {
		handle.userClosed.Store(true)
		handles = append(handles, handle)
		delete(h.conns, id)
	}
	h.mu.Unlock()

	for _, handle := range handles {
		handle.cancel()
		handle.closeConn()
	}
	h.sockWG.Wait()
}

// Wait blocks until the WS event dispatch loop exits after Stop.
func (h *wsHub) Wait() {
	if h == nil {
		return
	}
	h.dispWG.Wait()
}

func (h *wsHub) enqueueEvent(ev *pluginv1.WSEvent) {
	if h == nil || ev == nil {
		return
	}
	select {
	case <-h.stopCh:
		return
	case h.eventCh <- ev:
	}
}

func (h *wsHub) removeIfCurrent(connID string, gen uint64) {
	h.mu.Lock()
	if cur, ok := h.conns[connID]; ok && cur.gen == gen {
		delete(h.conns, connID)
	}
	h.mu.Unlock()
}

// Connect validates allowlists and initiates an asynchronous WebSocket connection.
func (h *wsHub) Connect(allowedHosts []string, enforceAllowlist bool, req *pluginv1.WSConnectRequest) *pluginv1.APIError {
	if h == nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: "websocket hub is not initialized",
		}
	}
	if req == nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "missing ws_connect payload",
		}
	}
	connID := strings.TrimSpace(req.GetConnId())
	if connID == "" {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "ws_connect requires a non-empty conn_id",
		}
	}
	rawURL := strings.TrimSpace(req.GetUrl())
	if rawURL == "" {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "ws_connect requires a non-empty url",
		}
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "invalid websocket URL",
		}
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "ws" && scheme != "wss" {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: fmt.Sprintf("websocket URL must use ws:// or wss:// scheme (got %q)", parsed.Scheme),
		}
	}
	if parsed.Hostname() == "" || parsed.User != nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "invalid websocket host or embedded credentials",
		}
	}
	if enforceAllowlist && !IsWSAllowed(rawURL, allowedHosts) {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: fmt.Sprintf("WebSocket connection to %s blocked by plugin allowed_hosts sandbox", sanitizeURLForError(rawURL)),
			Detail:  "Declare matching hosts in manifest.permissions.allowed_hosts",
		}
	}

	wsCfg, dialAddr, err := buildWSConfig(rawURL, parsed, req.GetHeaders(), req.GetSubprotocols())
	if err != nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "invalid websocket configuration",
		}
	}

	connCtx, cancel := context.WithCancel(context.Background())

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		cancel()
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: "plugin websocket hub is closed",
		}
	}
	prev, replacing := h.conns[connID]
	if !replacing && len(h.conns) >= maxWSConnsPerPlugin {
		h.mu.Unlock()
		cancel()
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_RATE_LIMITED,
			Message: fmt.Sprintf("plugin websocket connection limit (%d) exceeded", maxWSConnsPerPlugin),
		}
	}
	h.nextGen++
	gen := h.nextGen
	handle := &wsConnHandle{
		id:     connID,
		gen:    gen,
		cancel: cancel,
	}
	h.conns[connID] = handle
	if replacing {
		prev.replaced.Store(true)
		prev.cancel()
	}
	h.sockWG.Add(1)
	h.mu.Unlock()

	if replacing {
		prev.closeConn()
	}

	go h.runConn(connCtx, handle, wsCfg, scheme == "wss", dialAddr, parsed.Hostname())
	return nil
}

func buildWSConfig(rawURL string, parsed *url.URL, headers map[string]string, subprotocols []string) (*websocket.Config, string, error) {
	port := parsed.Port()
	if port == "" {
		if strings.EqualFold(parsed.Scheme, "wss") {
			port = "443"
		} else {
			port = "80"
		}
	}
	dialAddr := net.JoinHostPort(parsed.Hostname(), port)

	origin := "http://" + parsed.Host
	if strings.EqualFold(parsed.Scheme, "wss") {
		origin = "https://" + parsed.Host
	}
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), "Origin") && strings.TrimSpace(v) != "" {
			origin = strings.TrimSpace(v)
			break
		}
	}

	wsCfg, err := websocket.NewConfig(rawURL, origin)
	if err != nil {
		return nil, "", err
	}
	if len(subprotocols) > 0 {
		wsCfg.Protocol = slices.Clone(subprotocols)
	}
	if len(headers) > 0 {
		if wsCfg.Header == nil {
			wsCfg.Header = make(http.Header, len(headers))
		}
		for k, v := range headers {
			if strings.EqualFold(strings.TrimSpace(k), "Origin") {
				continue
			}
			wsCfg.Header.Set(k, v)
		}
	}
	return wsCfg, dialAddr, nil
}

func (h *wsHub) runConn(connCtx context.Context, handle *wsConnHandle, wsCfg *websocket.Config, useTLS bool, dialAddr, serverName string) {
	defer h.sockWG.Done()
	defer handle.cancel()

	dialFn := h.dialer
	if dialFn == nil {
		dialFn = netguard.NewSafeDialContext(netguard.SafeClientOptions{DialTimeout: wsDialTimeout})
	}
	dialCtx, dialCancel := context.WithTimeout(connCtx, wsDialTimeout)
	rawConn, err := dialWSTransport(dialCtx, dialFn, useTLS, dialAddr, serverName)
	if err != nil {
		dialCancel()
		h.removeIfCurrent(handle.id, handle.gen)
		if !handle.userClosed.Load() && !handle.replaced.Load() && h.stopChOpen() {
			h.enqueueEvent(&pluginv1.WSEvent{
				ConnId: handle.id,
				Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_ERROR,
				Error:  sanitizeWSError(err),
			})
			h.enqueueEvent(&pluginv1.WSEvent{
				ConnId: handle.id,
				Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_CLOSED,
			})
		}
		return
	}

	_ = rawConn.SetDeadline(time.Now().Add(wsDialTimeout))
	stopCancel := context.AfterFunc(dialCtx, func() {
		_ = rawConn.Close()
	})
	wsConn, err := websocket.NewClient(wsCfg, rawConn)
	stopCancel()
	dialCancel()
	if err != nil {
		_ = rawConn.Close()
		h.removeIfCurrent(handle.id, handle.gen)
		if !handle.userClosed.Load() && !handle.replaced.Load() && h.stopChOpen() {
			h.enqueueEvent(&pluginv1.WSEvent{
				ConnId: handle.id,
				Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_ERROR,
				Error:  sanitizeWSError(err),
			})
			h.enqueueEvent(&pluginv1.WSEvent{
				ConnId: handle.id,
				Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_CLOSED,
			})
		}
		return
	}

	_ = wsConn.SetDeadline(time.Time{})
	wsConn.MaxPayloadBytes = maxWSMessageBytes

	if connCtx.Err() != nil || handle.userClosed.Load() || handle.replaced.Load() || !h.stopChOpen() {
		_ = wsConn.Close()
		h.removeIfCurrent(handle.id, handle.gen)
		return
	}

	if !handle.setConn(wsConn) {
		h.removeIfCurrent(handle.id, handle.gen)
		return
	}
	h.enqueueEvent(&pluginv1.WSEvent{
		ConnId: handle.id,
		Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_OPEN,
	})

	var closeErr error
	for {
		var frame wsFrame
		if recvErr := rawWSCodec.Receive(wsConn, &frame); recvErr != nil {
			closeErr = recvErr
			break
		}
		ev := &pluginv1.WSEvent{
			ConnId:   handle.id,
			Kind:     pluginv1.WSEventKind_WS_EVENT_KIND_MESSAGE,
			IsBinary: frame.isBinary,
		}
		if frame.isBinary {
			ev.Binary = frame.data
		} else {
			ev.Text = string(frame.data)
		}
		h.enqueueEvent(ev)
	}

	handle.closeConn()
	h.removeIfCurrent(handle.id, handle.gen)

	if !handle.userClosed.Load() && !handle.replaced.Load() && h.stopChOpen() {
		if closeErr != nil && !errors.Is(closeErr, io.EOF) {
			h.enqueueEvent(&pluginv1.WSEvent{
				ConnId: handle.id,
				Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_ERROR,
				Error:  closeErr.Error(),
			})
		}
		h.enqueueEvent(&pluginv1.WSEvent{
			ConnId: handle.id,
			Kind:   pluginv1.WSEventKind_WS_EVENT_KIND_CLOSED,
		})
	}
}

func sanitizeWSError(err error) string {
	switch {
	case errors.Is(err, netguard.ErrBlockedOutboundIP):
		return "WebSocket connection blocked by SSRF network guard: blocked IP address"
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return "WebSocket connection timed out"
	case errors.Is(err, context.Canceled):
		return "WebSocket connection canceled"
	default:
		return "WebSocket connection failed"
	}
}

func (h *wsHub) stopChOpen() bool {
	select {
	case <-h.stopCh:
		return false
	default:
		return true
	}
}

func dialWSTransport(ctx context.Context, dialFn func(context.Context, string, string) (net.Conn, error), useTLS bool, dialAddr, serverName string) (net.Conn, error) {
	rawConn, err := dialFn(ctx, "tcp", dialAddr)
	if err != nil {
		return nil, err
	}
	if !useTLS {
		return rawConn, nil
	}
	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	return tlsConn, nil
}

// Send transmits a text or binary frame on an open WebSocket connection.
func (h *wsHub) Send(req *pluginv1.WSSendRequest) *pluginv1.APIError {
	if h == nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: "websocket hub is not initialized",
		}
	}
	if req == nil || strings.TrimSpace(req.GetConnId()) == "" {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "ws_send requires a non-empty conn_id",
		}
	}
	connID := strings.TrimSpace(req.GetConnId())

	var payload []byte
	if req.GetIsBinary() {
		payload = req.GetBinary()
	} else {
		payload = []byte(req.GetText())
	}
	if len(payload) > maxWSMessageBytes {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: fmt.Sprintf("websocket payload size %d exceeds %d byte limit", len(payload), maxWSMessageBytes),
		}
	}

	h.mu.Lock()
	handle := h.conns[connID]
	h.mu.Unlock()
	if handle == nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_NOT_FOUND,
			Message: fmt.Sprintf("websocket connection %q is not active", connID),
		}
	}
	wsConn := handle.getConn()
	if wsConn == nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: fmt.Sprintf("websocket connection %q is still connecting", connID),
		}
	}

	handle.writeMu.Lock()
	_ = wsConn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	err := rawWSCodec.Send(wsConn, wsFrame{isBinary: req.GetIsBinary(), data: payload})
	_ = wsConn.SetWriteDeadline(time.Time{})
	handle.writeMu.Unlock()
	if err != nil {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
			Message: fmt.Sprintf("websocket send failed: %v", err),
		}
	}
	return nil
}

// CloseConn closes an active or connecting WebSocket identified by conn_id.
func (h *wsHub) CloseConn(req *pluginv1.WSCloseRequest) *pluginv1.APIError {
	if h == nil {
		return nil
	}
	if req == nil || strings.TrimSpace(req.GetConnId()) == "" {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "ws_close requires a non-empty conn_id",
		}
	}
	connID := strings.TrimSpace(req.GetConnId())

	h.mu.Lock()
	handle, ok := h.conns[connID]
	if ok {
		handle.userClosed.Store(true)
		delete(h.conns, connID)
	}
	h.mu.Unlock()
	if ok {
		handle.cancel()
		handle.closeConn()
	}
	return nil
}
