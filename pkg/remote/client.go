package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultHeartbeatInterval = 15 * time.Second
	defaultWaitPollInterval  = 1200 * time.Millisecond
	defaultWaitModelTimeout  = 15 * time.Minute
)

// StatusListener is invoked when connection status, server info, or error state changes.
type StatusListener func(connected bool, info InfoResponse, lastErr string)

// Client manages a persistent session with a TownCrier remote processing server
// (heartbeats, capability & per-model state tracking, model ensure/sync, and streaming HTTP).
type Client struct {
	endpoint  string
	authToken string
	clientID  string
	httpCli   *http.Client
	streamCli *http.Client

	cancelHeartbeat context.CancelFunc
	wg              sync.WaitGroup

	mu            sync.RWMutex
	closed        bool
	connected     bool
	lastErr       string
	info          InfoResponse
	desiredModels *EnsureModelsRequest
	listeners     map[uint64]StatusListener
	subSeq        uint64
}

func generateClientID() string {
	host, _ := os.Hostname()
	if host == "" {
		host = "towncrier"
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", host, hex.EncodeToString(b[:]))
}

// NewClient creates a remote processing client targeting endpoint (e.g. "http://192.168.86.50:8770").
// If the server is currently offline or busy loading models, NewClient still succeeds and
// tracks connection and model state in the background so local fallback can operate seamlessly.
func NewClient(endpoint, authToken string) (*Client, error) {
	norm, err := NormalizeEndpoint(endpoint)
	if err != nil {
		return nil, err
	}

	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
		ResponseHeaderTimeout: 0,
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{
		endpoint:  norm,
		authToken: strings.TrimSpace(authToken),
		clientID:  generateClientID(),
		httpCli: &http.Client{
			Transport: transport,
			Timeout:   5 * time.Second,
		},
		streamCli: &http.Client{
			Transport: transport,
			Timeout:   0,
		},
		cancelHeartbeat: cancel,
		listeners:       make(map[uint64]StatusListener),
		info: InfoResponse{
			State:   StateLoading,
			Message: "Connecting to remote server...",
		},
	}

	probeCtx, probeCancel := context.WithTimeout(ctx, 2*time.Second)
	_ = c.RefreshInfo(probeCtx)
	probeCancel()

	c.wg.Add(1)
	go c.heartbeatLoop(ctx)

	return c, nil
}

// Endpoint returns the normalized base URL of the remote server.
func (c *Client) Endpoint() string {
	return c.endpoint
}

// ClientID returns the unique per-instance identifier sent in X-TownCrier-Client-ID.
func (c *Client) ClientID() string {
	return c.clientID
}

// Connected reports whether the last probe or request reached the remote server cleanly.
func (c *Client) Connected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected
}

// Info returns a snapshot of the latest server InfoResponse.
func (c *Client) Info() InfoResponse {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return cloneInfoResponse(c.info)
}

// LastError returns the most recent connection or auth error string, if any.
func (c *Client) LastError() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastErr
}

// Status returns the current connected state, InfoResponse snapshot, and last error string.
func (c *Client) Status() (connected bool, info InfoResponse, lastErr string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected, cloneInfoResponse(c.info), c.lastErr
}

// ModelState returns the latest tracked state for a given model kind ("tts", "stt", "translate") and ID.
func (c *Client) ModelState(kind, id string) (ModelState, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.info.Models) == 0 {
		return ModelState{}, false
	}
	st, ok := c.info.Models[ModelKey(kind, id)]
	return st, ok
}

// SubscribeStatus registers a callback invoked whenever server connectivity or model info updates.
func (c *Client) SubscribeStatus(fn StatusListener) func() {
	if fn == nil {
		return func() {}
	}
	c.mu.Lock()
	c.subSeq++
	id := c.subSeq
	c.listeners[id] = fn
	c.mu.Unlock()

	return func() {
		c.mu.Lock()
		delete(c.listeners, id)
		c.mu.Unlock()
	}
}

func (c *Client) notifyListeners(connected bool, info InfoResponse, lastErr string) {
	c.mu.RLock()
	subs := make([]StatusListener, 0, len(c.listeners))
	for _, fn := range c.listeners {
		subs = append(subs, fn)
	}
	c.mu.RUnlock()
	for _, fn := range subs {
		fn(connected, cloneInfoResponse(info), lastErr)
	}
}

func (c *Client) heartbeatLoop(ctx context.Context) {
	defer c.wg.Done()
	ticker := time.NewTicker(defaultHeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			hbCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			_ = c.sendHeartbeat(hbCtx)
			cancel()
		}
	}
}

// ApplyHeaders attaches client identification and bearer authentication headers to req.
func (c *Client) ApplyHeaders(req *http.Request) {
	req.Header.Set("X-TownCrier-Client-ID", c.clientID)
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
}

// RefreshInfo queries GET /v1/health and updates cached server and model metadata.
func (c *Client) RefreshInfo(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"/v1/health", nil)
	if err != nil {
		return err
	}
	c.ApplyHeaders(req)
	return c.doInfoRequest(req)
}

func (c *Client) sendHeartbeat(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/v1/client/heartbeat", nil)
	if err != nil {
		return err
	}
	c.ApplyHeaders(req)
	return c.doInfoRequest(req)
}

func (c *Client) doInfoRequest(req *http.Request) error {
	resp, err := c.httpCli.Do(req)
	if err != nil {
		c.MarkOffline(err)
		return errors.Join(ErrServerOffline, err)
	}
	defer DrainAndCloseBody(resp.Body)

	if resp.StatusCode == http.StatusUnauthorized {
		c.mu.Lock()
		c.connected = false
		c.lastErr = ErrUnauthorized.Error()
		info := cloneInfoResponse(c.info)
		c.mu.Unlock()
		c.notifyListeners(false, info, ErrUnauthorized.Error())
		return ErrUnauthorized
	}

	var info InfoResponse
	if decErr := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&info); decErr != nil {
		c.mu.Lock()
		c.connected = false
		c.lastErr = decErr.Error()
		snap := cloneInfoResponse(c.info)
		c.mu.Unlock()
		c.notifyListeners(false, snap, decErr.Error())
		return decErr
	}

	c.mu.Lock()
	wasOffline := !c.connected
	c.connected = true
	c.lastErr = ""
	c.info = info
	var resyncReq *EnsureModelsRequest
	if wasOffline && c.desiredModels != nil && !c.closed {
		cp := cloneEnsureRequest(*c.desiredModels)
		resyncReq = &cp
	}
	snap := cloneInfoResponse(info)
	c.mu.Unlock()

	c.notifyListeners(true, snap, "")
	if resyncReq != nil {
		go func(r EnsureModelsRequest) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = c.EnsureModels(ctx, r)
		}(*resyncReq)
	}
	return nil
}

// MarkOffline records an unreachable/network failure state and notifies subscribers.
func (c *Client) MarkOffline(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	c.mu.Lock()
	c.connected = false
	c.lastErr = msg
	snap := cloneInfoResponse(c.info)
	c.mu.Unlock()
	c.notifyListeners(false, snap, msg)
}

// UpdateInfoFromResponse updates the client's cached InfoResponse from a 503 response body.
func (c *Client) UpdateInfoFromResponse(info InfoResponse) {
	c.mu.Lock()
	c.connected = true
	c.lastErr = ""
	c.info = info
	snap := cloneInfoResponse(info)
	c.mu.Unlock()
	c.notifyListeners(true, snap, "")
}

// EnsureModels asks the server to install/load the requested TTS, STT, Translate models and custom blends.
// The request is remembered so if the server restarts or reconnects, models are automatically re-synced.
func (c *Client) EnsureModels(ctx context.Context, reqPayload EnsureModelsRequest) (InfoResponse, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return InfoResponse{}, ErrClientClosed
	}
	cp := cloneEnsureRequest(reqPayload)
	c.desiredModels = &cp
	c.mu.Unlock()

	return c.postJSONForInfo(ctx, "/v1/models/ensure", reqPayload)
}

// DesiredModels returns a snapshot of the last EnsureModels request passed to this client.
func (c *Client) DesiredModels() EnsureModelsRequest {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.desiredModels == nil {
		return EnsureModelsRequest{}
	}
	return cloneEnsureRequest(*c.desiredModels)
}

// CheckUpdates triggers a read-only check on the server for upstream model updates.
func (c *Client) CheckUpdates(ctx context.Context) (InfoResponse, error) {
	return c.postJSONForInfo(ctx, "/v1/models/check-updates", struct{}{})
}

// ApplyUpdates asks the server to apply pending model updates immediately.
func (c *Client) ApplyUpdates(ctx context.Context) (InfoResponse, error) {
	return c.postJSONForInfo(ctx, "/v1/models/apply-updates", struct{}{})
}

func (c *Client) postJSONForInfo(ctx context.Context, path string, payload any) (InfoResponse, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return InfoResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return InfoResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.ApplyHeaders(req)

	resp, doErr := c.httpCli.Do(req)
	if doErr != nil {
		c.MarkOffline(doErr)
		return InfoResponse{}, errors.Join(ErrServerOffline, doErr)
	}
	defer DrainAndCloseBody(resp.Body)

	if resp.StatusCode == http.StatusUnauthorized {
		return InfoResponse{}, ErrUnauthorized
	}

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return InfoResponse{}, err
	}
	var info InfoResponse
	if len(rawBody) > 0 {
		_ = json.Unmarshal(rawBody, &info)
	}

	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusServiceUnavailable {
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rawBody, &errObj)
		msg := strings.TrimSpace(errObj.Error)
		if msg == "" {
			msg = strings.TrimSpace(string(rawBody))
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return info, errors.New(msg)
	}

	if info.State != "" {
		c.UpdateInfoFromResponse(info)
	}
	return info, nil
}

// WaitForModel polls the server until the specified model reaches ModelStatusReady,
// returning ErrServerOffline if the server disconnects or an error if installation fails.
func (c *Client) WaitForModel(ctx context.Context, kind, id string) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultWaitModelTimeout)
		defer cancel()
	}

	key := ModelKey(kind, id)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.mu.RLock()
		closed := c.closed
		c.mu.RUnlock()
		if closed {
			return ErrClientClosed
		}

		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := c.RefreshInfo(probeCtx)
		cancel()
		if err != nil {
			if errors.Is(err, ErrServerOffline) || errors.Is(err, ErrUnauthorized) {
				return err
			}
			// Transient decode error on a reachable server: wait briefly and retry unless ctx expired
		} else {
			info := c.Info()
			if st, ok := info.Models[key]; ok {
				switch st.Status {
				case ModelStatusReady:
					return nil
				case ModelStatusError:
					msg := strings.TrimSpace(st.Error)
					if msg == "" {
						msg = "model installation failed"
					}
					return fmt.Errorf("remote %s model %q failed: %s", kind, id, msg)
				}
			} else if info.State == StateReady && kind == ModelKindTTS {
				// If a server runs a single primary fallback or loaded families list contains id
				if slices.Contains(info.LoadedFamilies, strings.ToLower(strings.TrimSpace(id))) {
					return nil
				}
			}
			if info.State == StateError && len(info.Models) == 0 {
				return fmt.Errorf("remote server error: %s", info.Message)
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(defaultWaitPollInterval):
		}
	}
}

// DoStreamRequest executes an HTTP request using the long-lived streaming client,
// annotating network transport errors with ErrServerOffline and HTTP 401 with ErrUnauthorized.
func (c *Client) DoStreamRequest(
	ctx context.Context,
	method string,
	path string,
	body io.Reader,
	contentType string,
	extraHeaders map[string]string,
) (*http.Response, error) {
	c.mu.RLock()
	closed := c.closed
	c.mu.RUnlock()
	if closed {
		return nil, ErrClientClosed
	}

	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	c.ApplyHeaders(req)

	resp, doErr := c.streamCli.Do(req)
	if doErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		c.MarkOffline(doErr)
		return nil, errors.Join(ErrServerOffline, doErr)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		DrainAndCloseBody(resp.Body)
		return nil, ErrUnauthorized
	}

	return resp, nil
}

// LLMChat sends a chat completion request to POST /v1/llm/chat on the remote worker.
// Low-priority requests automatically yield to active TTS, STT, and translation traffic on the worker.
func (c *Client) LLMChat(ctx context.Context, reqPayload LLMChatRequest) (LLMChatResponse, error) {
	c.mu.RLock()
	closed := c.closed
	c.mu.RUnlock()
	if closed {
		return LLMChatResponse{}, ErrClientClosed
	}

	rawBody, err := json.Marshal(reqPayload)
	if err != nil {
		return LLMChatResponse{}, fmt.Errorf("marshal llm chat request: %w", err)
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		reqCtx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.endpoint+"/v1/llm/chat", bytes.NewReader(rawBody))
	if err != nil {
		return LLMChatResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.ApplyHeaders(req)

	chatCli := sameOriginClient(c.streamCli, req.URL)
	resp, doErr := chatCli.Do(req)
	if doErr != nil {
		if reqCtx.Err() != nil {
			return LLMChatResponse{}, reqCtx.Err()
		}
		c.MarkOffline(doErr)
		return LLMChatResponse{}, errors.Join(ErrServerOffline, doErr)
	}
	defer DrainAndCloseBody(resp.Body)

	if resp.StatusCode == http.StatusUnauthorized {
		return LLMChatResponse{}, ErrUnauthorized
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		var info InfoResponse
		if json.NewDecoder(resp.Body).Decode(&info) == nil && info.State != "" {
			c.UpdateInfoFromResponse(info)
		}
		return LLMChatResponse{}, ErrModelNotReady
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return LLMChatResponse{}, fmt.Errorf("remote llm chat HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var out LLMChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return LLMChatResponse{}, fmt.Errorf("decode llm chat response: %w", err)
	}
	return out, nil
}

func sameOriginClient(base *http.Client, origin *url.URL) *http.Client {
	if base == nil {
		base = &http.Client{}
	}
	cloned := *base
	prevCheck := base.CheckRedirect
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if origin == nil || !strings.EqualFold(req.URL.Scheme, origin.Scheme) || !strings.EqualFold(req.URL.Host, origin.Host) {
			return errors.New("cross-origin redirect rejected for remote LLM chat")
		}
		if prevCheck != nil {
			return prevCheck(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &cloned
}

// Close notifies the remote server of client disconnection and stops background heartbeats.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()

	if c.cancelHeartbeat != nil {
		c.cancelHeartbeat()
	}
	c.wg.Wait()

	discCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if req, err := http.NewRequestWithContext(discCtx, http.MethodPost, c.endpoint+"/v1/client/disconnect", nil); err == nil {
		c.ApplyHeaders(req)
		if resp, doErr := c.httpCli.Do(req); doErr == nil {
			DrainAndCloseBody(resp.Body)
		}
	}

	c.httpCli.CloseIdleConnections()
	c.streamCli.CloseIdleConnections()
	return nil
}

// TestConnection probes a remote processing server's /v1/health endpoint and returns its InfoResponse and RTT.
func TestConnection(ctx context.Context, endpoint, authToken string) (*InfoResponse, time.Duration, error) {
	norm, err := NormalizeEndpoint(endpoint)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, norm+"/v1/health", nil)
	if err != nil {
		return nil, 0, err
	}
	if tok := strings.TrimSpace(authToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	cli := &http.Client{Timeout: 5 * time.Second}
	start := time.Now()
	resp, err := cli.Do(req)
	rtt := time.Since(start)
	if err != nil {
		return nil, rtt, errors.Join(ErrServerOffline, err)
	}
	defer DrainAndCloseBody(resp.Body)

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, rtt, ErrUnauthorized
	}
	var info InfoResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&info); err != nil {
		return nil, rtt, fmt.Errorf("invalid response from server (HTTP %d): %w", resp.StatusCode, err)
	}
	return &info, rtt, nil
}

func cloneInfoResponse(in InfoResponse) InfoResponse {
	out := in
	out.LoadedFamilies = slices.Clone(in.LoadedFamilies)
	out.AllowedTTSModels = slices.Clone(in.AllowedTTSModels)
	out.Voices = slices.Clone(in.Voices)
	if in.GPU != nil {
		g := *in.GPU
		out.GPU = &g
	}
	if in.Models != nil {
		m := make(map[string]ModelState, len(in.Models))
		maps.Copy(m, in.Models)
		out.Models = m
	}
	return out
}

func cloneEnsureRequest(in EnsureModelsRequest) EnsureModelsRequest {
	return EnsureModelsRequest{
		TTSModels:       slices.Clone(in.TTSModels),
		EnsureSTT:       in.EnsureSTT,
		STTModels:       slices.Clone(in.STTModels),
		EnsureTranslate: in.EnsureTranslate,
		TranslateModels: slices.Clone(in.TranslateModels),
		CustomBlends:    slices.Clone(in.CustomBlends),
	}
}
