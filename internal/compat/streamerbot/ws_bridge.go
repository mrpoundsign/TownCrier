package streamerbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"
)

// BridgeState describes the lifecycle state of the outbound Streamer.bot WebSocket bridge.
type BridgeState string

const (
	BridgeDisconnected BridgeState = "disconnected"
	BridgeConnecting   BridgeState = "connecting"
	BridgeConnected    BridgeState = "connected"
	BridgeError        BridgeState = "error"
)

// BridgeStatus summarizes the outbound Streamer.bot WebSocket bridge connection state.
type BridgeStatus struct {
	State         BridgeState `json:"state"`
	Address       string      `json:"address,omitempty"`
	ServerName    string      `json:"server_name,omitempty"`
	ServerVersion string      `json:"server_version,omitempty"`
	ActionCount   int         `json:"action_count,omitempty"`
	LastError     string      `json:"last_error,omitempty"`
}

// RemoteAction describes an action retrieved from an external Streamer.bot instance via GetActions.
type RemoteAction struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Group   string `json:"group,omitempty"`
	Enabled bool   `json:"enabled"`
}

// BridgeEvent represents an event forwarded from a connected external Streamer.bot instance.
type BridgeEvent struct {
	Source    string         `json:"source"`
	Type      string         `json:"type"`
	TimeStamp string         `json:"timeStamp,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// WSBridge manages a persistent outbound WebSocket client connection to an external Streamer.bot server.
type WSBridge struct {
	onEvent  func(BridgeEvent)
	onStatus func(BridgeStatus)

	mu            sync.RWMutex
	conn          *websocket.Conn
	writeMu       sync.Mutex
	status        BridgeStatus
	cachedActions []RemoteAction
	pending       map[string]chan map[string]any
	reqSeq        atomic.Uint64
	stopCh        chan struct{}
	closed        bool
	autoReconnect bool
	forwardEvents bool
	host          string
	port          int
	endpoint      string
	password      string
}

// NewWSBridge creates a new outbound Streamer.bot WebSocket bridge client.
func NewWSBridge(onEvent func(BridgeEvent), onStatus func(BridgeStatus)) *WSBridge {
	return &WSBridge{
		onEvent:  onEvent,
		onStatus: onStatus,
		status:   BridgeStatus{State: BridgeDisconnected},
		pending:  make(map[string]chan map[string]any),
	}
}

// Status returns the current outbound bridge connection status.
func (b *WSBridge) Status() BridgeStatus {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.status
}

// IsConnected reports whether the bridge currently has an active authenticated connection.
func (b *WSBridge) IsConnected() bool {
	return b.Status().State == BridgeConnected
}

// CachedActions returns a snapshot of the actions last fetched from the remote Streamer.bot server.
func (b *WSBridge) CachedActions() []RemoteAction {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]RemoteAction, len(b.cachedActions))
	copy(out, b.cachedActions)
	return out
}

// Connect establishes a connection to an external Streamer.bot WebSocket server, authenticates if
// challenged, loads remote actions, and optionally subscribes to live events.
func (b *WSBridge) Connect(ctx context.Context, host string, port int, endpoint, password string, autoReconnect, forwardEvents bool) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return errors.New("streamer.bot bridge is closed")
	}
	b.mu.Unlock()

	_ = b.Disconnect()

	cleanHost := strings.TrimSpace(host)
	if cleanHost == "" {
		cleanHost = "127.0.0.1"
	}
	if port <= 0 || port > 65535 {
		port = 8080
	}
	cleanEP := strings.TrimSpace(endpoint)
	if cleanEP == "" {
		cleanEP = "/"
	} else if !strings.HasPrefix(cleanEP, "/") {
		cleanEP = "/" + cleanEP
	}
	addr := fmt.Sprintf("ws://%s%s", net.JoinHostPort(cleanHost, strconv.Itoa(port)), cleanEP)

	b.mu.Lock()
	b.host = cleanHost
	b.port = port
	b.endpoint = cleanEP
	b.password = password
	b.autoReconnect = autoReconnect
	b.forwardEvents = forwardEvents
	stopCh := make(chan struct{})
	b.stopCh = stopCh
	b.mu.Unlock()

	b.setStatus(BridgeStatus{State: BridgeConnecting, Address: addr})

	if err := b.dialAndInit(ctx, addr, password, forwardEvents, stopCh); err != nil {
		b.setStatus(BridgeStatus{State: BridgeError, Address: addr, LastError: err.Error()})
		if autoReconnect && ctx.Err() == nil {
			go b.reconnectLoop(stopCh)
		}
		return err
	}
	return nil
}

func (b *WSBridge) dialAndInit(ctx context.Context, addr, password string, forwardEvents bool, stopCh chan struct{}) error {
	dialCfg, err := websocket.NewConfig(addr, "http://127.0.0.1")
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: 4 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", dialCfg.Location.Host)
	if err != nil {
		return fmt.Errorf("connect %s: %w", addr, err)
	}
	conn, err := websocket.NewClient(dialCfg, rawConn)
	if err != nil {
		_ = rawConn.Close()
		return fmt.Errorf("websocket handshake %s: %w", addr, err)
	}

	b.mu.Lock()
	b.conn = conn
	b.mu.Unlock()

	var serverName, serverVer string

	// Streamer.bot sends an immediate Hello envelope on connect.
	_ = conn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	var helloRaw string
	if recvErr := websocket.Message.Receive(conn, &helloRaw); recvErr == nil {
		_ = conn.SetReadDeadline(time.Time{})
		var hello map[string]any
		if json.Unmarshal([]byte(helloRaw), &hello) == nil {
			if info, ok := hello["info"].(map[string]any); ok {
				serverName, _ = info["name"].(string)
				serverVer, _ = info["version"].(string)
			}
			if auth, ok := hello["authentication"].(map[string]any); ok {
				salt, _ := auth["salt"].(string)
				challenge, _ := auth["challenge"].(string)
				if salt != "" && challenge != "" {
					if password == "" {
						b.closeConn()
						return errors.New("streamer.bot server requires a WebSocket password")
					}
					authReq := map[string]any{
						"request":        "Authenticate",
						"id":             b.nextID(),
						"authentication": computeSBAuthToken(password, salt, challenge),
					}
					if sendErr := b.writeJSON(conn, authReq); sendErr != nil {
						b.closeConn()
						return sendErr
					}
					_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
					var authRespRaw string
					if rErr := websocket.Message.Receive(conn, &authRespRaw); rErr != nil {
						b.closeConn()
						return fmt.Errorf("read auth response: %w", rErr)
					}
					_ = conn.SetReadDeadline(time.Time{})
					var authResp map[string]any
					if json.Unmarshal([]byte(authRespRaw), &authResp) == nil {
						if st, _ := authResp["status"].(string); !strings.EqualFold(st, "ok") {
							b.closeConn()
							errMsg, _ := authResp["error"].(string)
							if errMsg == "" {
								errMsg = "authentication rejected"
							}
							return errors.New(errMsg)
						}
					}
				}
			}
		}
	} else {
		_ = conn.SetReadDeadline(time.Time{})
	}

	go b.readLoop(conn, stopCh)

	if serverName == "" {
		if infoResp, infoErr := b.sendRequest(ctx, "GetInfo", nil); infoErr == nil {
			if info, ok := infoResp["info"].(map[string]any); ok {
				serverName, _ = info["name"].(string)
				serverVer, _ = info["version"].(string)
			}
		}
	}

	actions, _ := b.RefreshActions(ctx)
	if forwardEvents {
		_, _ = b.sendRequest(ctx, "Subscribe", map[string]any{
			"events": sbSupportedEvents,
		})
	}

	b.setStatus(BridgeStatus{
		State:         BridgeConnected,
		Address:       addr,
		ServerName:    serverName,
		ServerVersion: serverVer,
		ActionCount:   len(actions),
	})
	return nil
}

// RefreshActions fetches the latest actions from the remote Streamer.bot server.
func (b *WSBridge) RefreshActions(ctx context.Context) ([]RemoteAction, error) {
	resp, err := b.sendRequest(ctx, "GetActions", nil)
	if err != nil {
		return nil, err
	}
	rawList, _ := resp["actions"].([]any)
	actions := make([]RemoteAction, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		name, _ := m["name"].(string)
		grp, _ := m["group"].(string)
		enabled, _ := m["enabled"].(bool)
		actions = append(actions, RemoteAction{
			ID:      id,
			Name:    name,
			Group:   grp,
			Enabled: enabled,
		})
	}
	b.mu.Lock()
	b.cachedActions = actions
	b.status.ActionCount = len(actions)
	b.mu.Unlock()
	return actions, nil
}

// DoAction executes an action on the remote Streamer.bot server by action ID or exact name.
func (b *WSBridge) DoAction(ctx context.Context, actionIDOrName string, args map[string]string) error {
	target := strings.TrimSpace(actionIDOrName)
	if target == "" {
		return errors.New("streamer.bot target action ID or name is required")
	}

	actionRef := map[string]any{}
	b.mu.RLock()
	for _, a := range b.cachedActions {
		if strings.EqualFold(a.ID, target) || strings.EqualFold(a.Name, target) {
			actionRef["id"] = a.ID
			break
		}
	}
	b.mu.RUnlock()
	if len(actionRef) == 0 {
		actionRef["name"] = target
	}

	extra := map[string]any{
		"action": actionRef,
	}
	if len(args) > 0 {
		argCopy := make(map[string]any, len(args))
		for k, v := range args {
			argCopy[k] = v
		}
		extra["args"] = argCopy
	}
	resp, err := b.sendRequest(ctx, "DoAction", extra)
	if err != nil {
		return err
	}
	if st, _ := resp["status"].(string); st != "" && !strings.EqualFold(st, "ok") {
		errMsg, _ := resp["error"].(string)
		if errMsg == "" {
			errMsg = "remote DoAction returned error"
		}
		return errors.New(errMsg)
	}
	return nil
}

// GetGlobals retrieves all persisted or temporary global variables from the remote Streamer.bot server.
func (b *WSBridge) GetGlobals(ctx context.Context, persisted bool) (map[string]any, error) {
	resp, err := b.sendRequest(ctx, "GetGlobals", map[string]any{"persisted": persisted})
	if err != nil {
		return nil, err
	}
	if err := checkSBWSStatus(resp, "GetGlobals"); err != nil {
		return nil, err
	}
	if vars, ok := resp["variables"].(map[string]any); ok {
		return vars, nil
	}
	return map[string]any{}, nil
}

// GetGlobal retrieves a single persisted or temporary global variable from the remote Streamer.bot server.
func (b *WSBridge) GetGlobal(ctx context.Context, variable string, persisted bool) (any, bool, error) {
	clean := strings.TrimSpace(variable)
	if clean == "" {
		return nil, false, errors.New("variable name is required")
	}
	resp, err := b.sendRequest(ctx, "GetGlobal", map[string]any{
		"variable":  clean,
		"persisted": persisted,
	})
	if err != nil {
		return nil, false, err
	}
	if st, _ := resp["status"].(string); st != "" && !strings.EqualFold(st, "ok") {
		errMsg, _ := resp["error"].(string)
		if strings.Contains(strings.ToLower(errMsg), "not found") {
			return nil, false, nil
		}
		if errMsg == "" {
			errMsg = "remote GetGlobal returned error"
		}
		return nil, false, errors.New(errMsg)
	}
	if val, ok := resp["value"]; ok {
		return val, true, nil
	}
	if vars, ok := resp["variables"].(map[string]any); ok {
		if entry, exists := vars[clean].(map[string]any); exists {
			return entry["value"], true, nil
		}
	}
	return nil, false, nil
}

// GetBroadcaster retrieves connected broadcaster/bot info from the remote Streamer.bot server.
func (b *WSBridge) GetBroadcaster(ctx context.Context) (map[string]any, error) {
	resp, err := b.sendRequest(ctx, "GetBroadcaster", nil)
	if err != nil {
		return nil, err
	}
	if err := checkSBWSStatus(resp, "GetBroadcaster"); err != nil {
		return nil, err
	}
	if plats, ok := resp["platforms"].(map[string]any); ok {
		return plats, nil
	}
	return map[string]any{}, nil
}

// GetCommands retrieves the configured commands list from the remote Streamer.bot server.
func (b *WSBridge) GetCommands(ctx context.Context) ([]map[string]any, error) {
	resp, err := b.sendRequest(ctx, "GetCommands", nil)
	if err != nil {
		return nil, err
	}
	if err := checkSBWSStatus(resp, "GetCommands"); err != nil {
		return nil, err
	}
	rawList, _ := resp["commands"].([]any)
	out := make([]map[string]any, 0, len(rawList))
	for _, it := range rawList {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// ExecuteCodeTrigger fires a registered custom code trigger on the remote Streamer.bot server.
func (b *WSBridge) ExecuteCodeTrigger(ctx context.Context, triggerName string, args map[string]string) error {
	clean := strings.TrimSpace(triggerName)
	if clean == "" {
		return errors.New("triggerName is required")
	}
	extra := map[string]any{
		"triggerName": clean,
	}
	if len(args) > 0 {
		argCopy := make(map[string]any, len(args))
		for k, v := range args {
			argCopy[k] = v
		}
		extra["args"] = argCopy
	}
	resp, err := b.sendRequest(ctx, "ExecuteCodeTrigger", extra)
	if err != nil {
		return err
	}
	return checkSBWSStatus(resp, "ExecuteCodeTrigger")
}

func checkSBWSStatus(resp map[string]any, op string) error {
	if st, _ := resp["status"].(string); st != "" && !strings.EqualFold(st, "ok") {
		errMsg, _ := resp["error"].(string)
		if errMsg == "" {
			errMsg = fmt.Sprintf("remote %s returned error", op)
		}
		return errors.New(errMsg)
	}
	return nil
}

// Disconnect closes the active outbound connection and cancels auto-reconnect.
func (b *WSBridge) Disconnect() error {
	b.mu.Lock()
	stopCh := b.stopCh
	b.stopCh = nil
	conn := b.conn
	b.conn = nil
	b.autoReconnect = false
	for id, ch := range b.pending {
		close(ch)
		delete(b.pending, id)
	}
	b.mu.Unlock()

	if stopCh != nil {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
	}
	if conn != nil {
		_ = conn.Close()
	}
	b.setStatus(BridgeStatus{State: BridgeDisconnected})
	return nil
}

// Close permanently shuts down the outbound bridge.
func (b *WSBridge) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return b.Disconnect()
}

func (b *WSBridge) closeConn() {
	b.mu.Lock()
	conn := b.conn
	b.conn = nil
	b.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (b *WSBridge) nextID() string {
	return fmt.Sprintf("tc-sb-%d", b.reqSeq.Add(1))
}

func (b *WSBridge) writeJSON(conn *websocket.Conn, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return websocket.Message.Send(conn, string(raw))
}

func (b *WSBridge) sendRequest(ctx context.Context, reqType string, extra map[string]any) (map[string]any, error) {
	b.mu.Lock()
	conn := b.conn
	if conn == nil {
		b.mu.Unlock()
		return nil, errors.New("streamer.bot bridge is not connected")
	}
	id := b.nextID()
	ch := make(chan map[string]any, 1)
	b.pending[id] = ch
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}()

	payload := make(map[string]any, len(extra)+2)
	maps.Copy(payload, extra)
	payload["request"] = reqType
	payload["id"] = id

	if err := b.writeJSON(conn, payload); err != nil {
		return nil, err
	}

	waitCtx := ctx
	if waitCtx == nil {
		waitCtx = context.Background()
	}
	var cancel context.CancelFunc
	if _, hasDeadline := waitCtx.Deadline(); !hasDeadline {
		waitCtx, cancel = context.WithTimeout(waitCtx, 5*time.Second)
		defer cancel()
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("streamer.bot bridge connection closed")
		}
		return resp, nil
	case <-waitCtx.Done():
		return nil, waitCtx.Err()
	}
}

func (b *WSBridge) readLoop(conn *websocket.Conn, stopCh chan struct{}) {
	for {
		var raw string
		if err := websocket.Message.Receive(conn, &raw); err != nil {
			b.mu.Lock()
			wasCurrent := b.conn == conn
			if wasCurrent {
				b.conn = nil
			}
			shouldReconnect := wasCurrent && b.autoReconnect && !b.closed
			addr := b.status.Address
			for id, ch := range b.pending {
				close(ch)
				delete(b.pending, id)
			}
			b.mu.Unlock()

			if wasCurrent {
				if shouldReconnect {
					b.setStatus(BridgeStatus{State: BridgeError, Address: addr, LastError: err.Error()})
					go b.reconnectLoop(stopCh)
				} else {
					b.setStatus(BridgeStatus{State: BridgeDisconnected, Address: addr})
				}
			}
			return
		}

		var msg map[string]any
		if json.Unmarshal([]byte(raw), &msg) != nil {
			continue
		}

		if id, _ := msg["id"].(string); id != "" {
			b.mu.RLock()
			ch := b.pending[id]
			b.mu.RUnlock()
			if ch != nil {
				select {
				case ch <- msg:
				default:
				}
				continue
			}
		}

		if evMap, ok := msg["event"].(map[string]any); ok {
			src, _ := evMap["source"].(string)
			typ, _ := evMap["type"].(string)
			ts, _ := msg["timeStamp"].(string)
			data, _ := msg["data"].(map[string]any)
			if b.onEvent != nil && (src != "" || typ != "") {
				b.onEvent(BridgeEvent{
					Source:    src,
					Type:      typ,
					TimeStamp: ts,
					Data:      data,
				})
			}
		}
	}
}

func (b *WSBridge) reconnectLoop(stopCh chan struct{}) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			b.mu.RLock()
			if b.closed || !b.autoReconnect || b.conn != nil {
				b.mu.RUnlock()
				return
			}
			host := b.host
			port := b.port
			ep := b.endpoint
			pw := b.password
			fwd := b.forwardEvents
			b.mu.RUnlock()

			addr := fmt.Sprintf("ws://%s%s", net.JoinHostPort(host, strconv.Itoa(port)), ep)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := b.dialAndInit(ctx, addr, pw, fwd, stopCh)
			cancel()
			if err == nil {
				return
			}
		}
	}
}

func (b *WSBridge) setStatus(st BridgeStatus) {
	b.mu.Lock()
	b.status = st
	b.mu.Unlock()
	if b.onStatus != nil {
		b.onStatus(st)
	}
}
