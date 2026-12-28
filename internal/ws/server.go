package ws

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// SpeakRequest represents a custom TTS synthesis command from a WebSocket or HTTP client.
type SpeakRequest struct {
	Text     string
	VoiceID  string
	Speed    float32
	Pitch    float32
	HasPitch bool
	Priority int
	Username string
	OutputID string
}

// Controller defines the operations exposed by the application session to the control server.
type Controller interface {
	SnapshotState() *controlv1.StateSnapshot
	SetControlTTSMode(mode string, idleTimeoutSec *int32) error
	CycleControlTTSMode() string
	SpeakCustom(req SpeakRequest) error
	ExecutePanicAction(action controlv1.PanicAction) error
	ExecuteQueueAction(action controlv1.QueueAction) error
	AdjustVolume(volume *float32, delta *float32) error
}

// ModeToProto converts a config TTS output mode string to its Protobuf enum value.
func ModeToProto(mode string) controlv1.TTSOutputMode {
	switch config.NormalizeTTSOutputMode(mode) {
	case config.TTSModeAutoIdle:
		return controlv1.TTSOutputMode_TTS_OUTPUT_MODE_AUTO_IDLE
	case config.TTSModeAlwaysOff:
		return controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_OFF
	default:
		return controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_ON
	}
}

// ProtoToMode converts a Protobuf TTSOutputMode enum value to its canonical config string.
func ProtoToMode(mode controlv1.TTSOutputMode) string {
	switch mode {
	case controlv1.TTSOutputMode_TTS_OUTPUT_MODE_AUTO_IDLE:
		return config.TTSModeAutoIdle
	case controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_OFF:
		return config.TTSModeAlwaysOff
	default:
		return config.TTSModeAlwaysOn
	}
}

type wsFrame struct {
	data   []byte
	binary bool
}

var rawFrameCodec = websocket.Codec{
	Marshal: func(v any) ([]byte, byte, error) {
		f, ok := v.(wsFrame)
		if !ok {
			return nil, 0, errors.New("invalid wsFrame type")
		}
		if f.binary {
			return f.data, websocket.BinaryFrame, nil
		}
		return f.data, websocket.TextFrame, nil
	},
	Unmarshal: func(data []byte, payloadType byte, v any) error {
		f, ok := v.(*wsFrame)
		if !ok {
			return errors.New("invalid wsFrame pointer")
		}
		f.data = append(f.data[:0], data...)
		f.binary = payloadType == websocket.BinaryFrame
		return nil
	},
}

type wsClient struct {
	conn   *websocket.Conn
	mu     sync.Mutex
	binary bool
}

func (c *wsClient) sendEnvelope(env *controlv1.ServerEnvelope) error {
	c.mu.Lock()
	useBinary := c.binary
	c.mu.Unlock()

	return c.sendEnvelopeFormatted(env, useBinary)
}

func (c *wsClient) sendEnvelopeFormatted(env *controlv1.ServerEnvelope, useBinary bool) error {
	var (
		payload []byte
		err     error
	)
	if useBinary {
		payload, err = proto.Marshal(env)
	} else {
		payload, err = (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(env)
	}
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return rawFrameCodec.Send(c.conn, wsFrame{
		data:   payload,
		binary: useBinary,
	})
}

// Server provides a dual-mode (binary Protobuf + JSON text) WebSocket server, HTTP REST API,
// and OBS Browser Source overlay endpoints.
type Server struct {
	mu                      sync.RWMutex
	ctrl                    Controller
	host                    string
	bindPort                int
	port                    int
	authToken               string
	cookieKey               [32]byte
	controlEnabled          bool
	ttsOverlayEnabled       bool
	chatOverlayEnabled      bool
	overlayMode             string
	subtitlesOverlayEnabled bool
	overlayDesignerEnabled  bool
	listeners               []net.Listener
	loopbackBound           bool
	lastStartErr            string
	httpSrv                 *http.Server
	stopCh                  chan struct{}
	authEpochCh             chan struct{}
	clients                 map[*wsClient]struct{}
	sbHandler               http.Handler

	overlaySubsMu    sync.Mutex
	overlaySubs      map[uint64]*overlaySubscriber
	overlaySubSeq    uint64
	subtitleSubs     map[uint64]chan SubtitleEvent
	subtitleSubSeq   uint64
	pluginLastEvents map[string]map[string]PluginOverlayEvent
}

const overlayAuthCookieName = "tc_overlay_auth"

type cookieAuthScope string

const (
	cookieScopeNone     cookieAuthScope = ""
	cookieScopeOverlay  cookieAuthScope = "overlay"
	cookieScopeDesigner cookieAuthScope = "designer"

	overlayCookieMaxAge       = 30 * 24 * time.Hour
	designerCookieMaxAge      = 7 * 24 * time.Hour
	overlayCookieMaxClockSkew = 5 * time.Minute
)

func cookieMaxAgeForScope(scope cookieAuthScope) time.Duration {
	if scope == cookieScopeDesigner {
		return designerCookieMaxAge
	}
	return overlayCookieMaxAge
}

func cookieScopeAllows(have, required cookieAuthScope) bool {
	if required == cookieScopeNone {
		return false
	}
	if have == cookieScopeDesigner {
		return required == cookieScopeOverlay || required == cookieScopeDesigner
	}
	return have == cookieScopeOverlay && required == cookieScopeOverlay
}

type overlayCookiePayload struct {
	CID   string          `json:"cid"`
	Scope cookieAuthScope `json:"scope"`
	IAT   int64           `json:"iat"`
}

func deriveOverlayCookieKey(cookieKey [32]byte, expected string) [32]byte {
	h := sha256.New()
	_, _ = h.Write(cookieKey[:])
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write([]byte(expected))
	_, _ = h.Write([]byte(":towncrier-overlay-auth-v2"))
	var key [32]byte
	copy(key[:], h.Sum(nil))
	return key
}

func (s *Server) sealOverlayCookie(cookieKey [32]byte, expected string, scope cookieAuthScope) (string, error) {
	if scope != cookieScopeOverlay && scope != cookieScopeDesigner {
		return "", errors.New("invalid overlay cookie scope")
	}
	var cidBytes [16]byte
	if _, err := rand.Read(cidBytes[:]); err != nil {
		return "", err
	}
	payload, err := json.Marshal(overlayCookiePayload{
		CID:   hex.EncodeToString(cidBytes[:]),
		Scope: scope,
		IAT:   time.Now().Unix(),
	})
	if err != nil {
		return "", err
	}
	key := deriveOverlayCookieKey(cookieKey, expected)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, payload, nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Server) openOverlayCookie(cookieKey [32]byte, expected, raw string) (overlayCookiePayload, bool) {
	if expected == "" || strings.TrimSpace(raw) == "" {
		return overlayCookiePayload{}, false
	}
	sealed, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return overlayCookiePayload{}, false
	}
	key := deriveOverlayCookieKey(cookieKey, expected)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return overlayCookiePayload{}, false
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return overlayCookiePayload{}, false
	}
	nonceSize := aead.NonceSize()
	if len(sealed) < nonceSize+aead.Overhead() {
		return overlayCookiePayload{}, false
	}
	plain, err := aead.Open(nil, sealed[:nonceSize], sealed[nonceSize:], nil)
	if err != nil {
		return overlayCookiePayload{}, false
	}
	var payload overlayCookiePayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return overlayCookiePayload{}, false
	}
	if payload.CID == "" || (payload.Scope != cookieScopeOverlay && payload.Scope != cookieScopeDesigner) {
		return overlayCookiePayload{}, false
	}
	if payload.IAT <= 0 {
		return overlayCookiePayload{}, false
	}
	now := time.Now()
	issuedAt := time.Unix(payload.IAT, 0)
	if issuedAt.After(now.Add(overlayCookieMaxClockSkew)) {
		return overlayCookiePayload{}, false
	}
	if now.Sub(issuedAt) > cookieMaxAgeForScope(payload.Scope) {
		return overlayCookiePayload{}, false
	}
	return payload, true
}

type overlaySubscriber struct {
	ch                chan OverlayStreamEvent
	pluginUUID        string
	chatStream        bool
	pendingMu         sync.Mutex
	pendingReload     map[string]uint64
	reloadNotify      chan struct{}
	pendingChatReload bool
	pendingFullReload bool
	modNotify         chan struct{}
}

func (sub *overlaySubscriber) signalModNotifyLocked() {
	select {
	case sub.modNotify <- struct{}{}:
	default:
	}
}

func (sub *overlaySubscriber) enqueue(ev OverlayStreamEvent, dropWhenPendingReload bool, onFullLocked func()) {
	sub.pendingMu.Lock()
	if dropWhenPendingReload && sub.pendingChatReload {
		sub.pendingMu.Unlock()
		return
	}
	select {
	case sub.ch <- ev:
		sub.pendingMu.Unlock()
	default:
		if ev.Kind == "reload" && sub.chatStream {
			sub.pendingFullReload = true
			sub.pendingChatReload = true
			sub.signalModNotifyLocked()
		} else if onFullLocked != nil {
			onFullLocked()
		}
		sub.pendingMu.Unlock()
	}
}

func (sub *overlaySubscriber) sendModerationOrQueueReload(ev OverlayStreamEvent) {
	sub.enqueue(ev, true, func() {
		sub.pendingChatReload = true
		sub.signalModNotifyLocked()
	})
}

func (sub *overlaySubscriber) sendChatEvent(ev OverlayStreamEvent) {
	sub.enqueue(ev, true, func() {
		if ev.Kind == string(eventlog.LiveUpdateOutcome) && ev.Update != nil && eventlog.IsModeratedOutcome(ev.Update.Outcome) {
			sub.pendingChatReload = true
			sub.signalModNotifyLocked()
		}
	})
}

func (sub *overlaySubscriber) consumePendingChatReload() (needsReload bool, promoteFull bool, preserved []OverlayStreamEvent) {
	sub.pendingMu.Lock()
	defer sub.pendingMu.Unlock()
	if !sub.pendingChatReload {
		return false, false, nil
	}
	promoteFull = sub.pendingFullReload
	limit := max(cap(sub.ch), 1)
	for range limit {
		select {
		case ev := <-sub.ch:
			switch ev.Kind {
			case "reload":
				promoteFull = true
			case "plugin_style", "plugin", "plugin_reloaded", "tiktok_likes", "tiktok_like_ticker":
				preserved = append(preserved, ev)
			default:
				// Chat events (append, outcome, update, moderation, chat_reload) are superseded by reload.
			}
		default:
			sub.pendingChatReload = false
			sub.pendingFullReload = false
			return true, promoteFull, preserved
		}
	}
	sub.pendingChatReload = false
	sub.pendingFullReload = false
	return true, promoteFull, preserved
}

func (sub *overlaySubscriber) queuePendingReloadLocked(pluginUUID string, generation uint64) {
	if sub.pendingReload == nil {
		sub.pendingReload = make(map[string]uint64)
	}
	if cur, exists := sub.pendingReload[pluginUUID]; !exists || generation >= cur {
		sub.pendingReload[pluginUUID] = generation
	}
	select {
	case sub.reloadNotify <- struct{}{}:
	default:
	}
}

func (sub *overlaySubscriber) takePendingReloads() map[string]uint64 {
	sub.pendingMu.Lock()
	defer sub.pendingMu.Unlock()
	if len(sub.pendingReload) == 0 {
		return nil
	}
	out := sub.pendingReload
	sub.pendingReload = nil
	return out
}

// NewServer creates a new WebSocket & HTTP control server bound to the given Controller.
func NewServer(ctrl Controller) *Server {
	s := &Server{
		ctrl:                    ctrl,
		host:                    config.DefaultWebSocketHost,
		port:                    config.DefaultWebSocketPort,
		controlEnabled:          true,
		ttsOverlayEnabled:       true,
		chatOverlayEnabled:      true,
		overlayMode:             "unified",
		subtitlesOverlayEnabled: true,
		clients:                 make(map[*wsClient]struct{}),
		authEpochCh:             make(chan struct{}),
		overlaySubs:             make(map[uint64]*overlaySubscriber),
		subtitleSubs:            make(map[uint64]chan SubtitleEvent),
		pluginLastEvents:        make(map[string]map[string]PluginOverlayEvent),
	}
	if _, err := rand.Read(s.cookieKey[:]); err != nil {
		panic("ws: crypto/rand unavailable: " + err.Error())
	}
	return s
}

func (s *Server) addOverlaySubscriber(ch chan OverlayStreamEvent, pluginUUID string, chatStream bool) (uint64, *overlaySubscriber) {
	sub := &overlaySubscriber{
		ch:           ch,
		pluginUUID:   strings.TrimSpace(pluginUUID),
		chatStream:   chatStream,
		reloadNotify: make(chan struct{}, 1),
		modNotify:    make(chan struct{}, 1),
	}
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	if s.overlaySubs == nil {
		s.overlaySubs = make(map[uint64]*overlaySubscriber)
	}
	s.overlaySubSeq++
	id := s.overlaySubSeq
	s.overlaySubs[id] = sub
	return id, sub
}

func (s *Server) addChatOverlaySubscriber(ch chan OverlayStreamEvent) (uint64, *overlaySubscriber) {
	return s.addOverlaySubscriber(ch, "", true)
}

func (s *Server) addOverlayStreamChan(ch chan OverlayStreamEvent) uint64 {
	id, _ := s.addOverlaySubscriber(ch, "", false)
	return id
}

func (s *Server) addPluginOverlaySubscriber(ch chan OverlayStreamEvent, pluginUUID string) (uint64, *overlaySubscriber) {
	return s.addOverlaySubscriber(ch, pluginUUID, false)
}

func (s *Server) removeOverlayStreamChan(id uint64) {
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	delete(s.overlaySubs, id)
}

// BroadcastOverlayReload notifies all connected /api/overlay/stream SSE clients, /api/overlay/subtitles/stream SSE clients,
// and /ws clients to reload their snapshot and style.
func (s *Server) BroadcastOverlayReload() {
	s.overlaySubsMu.Lock()
	ev := OverlayStreamEvent{Kind: "reload"}
	for _, sub := range s.overlaySubs {
		sub.enqueue(ev, false, nil)
	}
	subEv := SubtitleEvent{Kind: "reload"}
	for _, ch := range s.subtitleSubs {
		select {
		case ch <- subEv:
		default:
		}
	}
	s.overlaySubsMu.Unlock()
	s.BroadcastState()
}

// BroadcastOverlayChatReload notifies connected /api/overlay/stream SSE clients that the active
// chat session changed and they should refresh their chat snapshot without reloading TTS, subtitles, or plugins.
func (s *Server) BroadcastOverlayChatReload(sessionID int64) {
	s.overlaySubsMu.Lock()
	ev := OverlayStreamEvent{Kind: "chat_reload", SessionID: sessionID}
	for _, sub := range s.overlaySubs {
		sub.enqueue(ev, true, nil)
	}
	s.overlaySubsMu.Unlock()
}

// BroadcastOverlayTikTokLikes pushes an updated live TikTok stream like count to connected /api/overlay/stream SSE clients.
func (s *Server) BroadcastOverlayTikTokLikes(channel string, total int) {
	s.overlaySubsMu.Lock()
	ev := OverlayStreamEvent{
		Kind: "tiktok_likes",
		TikTokLikes: &TikTokLikesUpdate{
			Channel: strings.TrimSpace(channel),
			Total:   max(0, total),
		},
	}
	for _, sub := range s.overlaySubs {
		sub.enqueue(ev, false, nil)
	}
	s.overlaySubsMu.Unlock()
}

// BroadcastOverlayModeration notifies connected /api/overlay/stream SSE clients to purge moderated messages from the DOM.
// Under backpressure (full subscriber buffer), events are queued and coalesced into a forced chat_reload so purges are never dropped.
func (s *Server) BroadcastOverlayModeration(ev OverlayModerationEvent) {
	streamEv := OverlayStreamEvent{
		Kind:       "moderation",
		Moderation: &ev,
	}
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	for _, sub := range s.overlaySubs {
		if sub.chatStream {
			sub.sendModerationOrQueueReload(streamEv)
		}
	}
}

// BroadcastSubtitleEvent pushes a real-time multi-language voice subtitle event to all connected /api/overlay/subtitles/stream SSE subscribers.
func (s *Server) BroadcastSubtitleEvent(ev SubtitleEvent) {
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	for _, ch := range s.subtitleSubs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// BroadcastPluginEvent pushes a plugin overlay broadcast event to all connected /api/overlay/stream
// and /plugins/<uuid>/events SSE subscribers, and caches the latest payload per event name for replay.
func (s *Server) BroadcastPluginEvent(pluginUUID, eventName, jsonPayload string) {
	pluginUUID = strings.TrimSpace(pluginUUID)
	eventName = strings.TrimSpace(eventName)
	var raw json.RawMessage
	trimmed := strings.TrimSpace(jsonPayload)
	if trimmed != "" && json.Valid([]byte(trimmed)) {
		raw = json.RawMessage(trimmed)
	} else if trimmed != "" {
		if b, err := json.Marshal(trimmed); err == nil {
			raw = b
		}
	}
	pluginEv := &PluginOverlayEvent{
		PluginUUID: pluginUUID,
		EventName:  eventName,
		Payload:    raw,
	}
	ev := OverlayStreamEvent{
		Kind:   "plugin",
		Plugin: pluginEv,
	}
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	if pluginUUID != "" {
		if s.pluginLastEvents == nil {
			s.pluginLastEvents = make(map[string]map[string]PluginOverlayEvent)
		}
		perPlugin := s.pluginLastEvents[pluginUUID]
		if perPlugin == nil {
			perPlugin = make(map[string]PluginOverlayEvent)
			s.pluginLastEvents[pluginUUID] = perPlugin
		}
		if _, exists := perPlugin[eventName]; exists || len(perPlugin) < 32 {
			perPlugin[eventName] = PluginOverlayEvent{
				PluginUUID: pluginUUID,
				EventName:  eventName,
				Payload:    slices.Clone(raw),
			}
		}
	}
	for _, sub := range s.overlaySubs {
		if sub.pluginUUID != "" && sub.pluginUUID != pluginUUID {
			continue
		}
		sub.enqueue(ev, false, nil)
	}
}

// BroadcastPluginStyle pushes updated Designer styling and resolved host theme CSS variables
// to connected plugin overlay SSE subscribers.
func (s *Server) BroadcastPluginStyle(pluginUUID, widgetID string, style config.PluginOverlayStyle, hostTheme map[string]string) {
	styleCopy := config.PluginOverlayStyle{
		CustomCSS:       style.CustomCSS,
		UseHostTheme:    style.UseHostTheme,
		HideCardBorders: style.HideCardBorders,
	}
	if style.Values != nil {
		styleCopy.Values = maps.Clone(style.Values)
	}
	cleanUUID := strings.TrimSpace(pluginUUID)
	ev := OverlayStreamEvent{
		Kind: "plugin_style",
		PluginStyle: &PluginOverlayStyleEvent{
			PluginUUID: cleanUUID,
			WidgetID:   strings.TrimSpace(widgetID),
			Style:      styleCopy,
			HostTheme:  maps.Clone(hostTheme),
		},
	}
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	for _, sub := range s.overlaySubs {
		if sub.pluginUUID != "" && sub.pluginUUID != cleanUUID {
			continue
		}
		sub.enqueue(ev, false, nil)
	}
}

// ClearPluginEvents removes all cached overlay SSE payloads for pluginUUID.
func (s *Server) ClearPluginEvents(pluginUUID string) {
	uuid := strings.TrimSpace(pluginUUID)
	if uuid == "" {
		return
	}
	s.overlaySubsMu.Lock()
	delete(s.pluginLastEvents, uuid)
	s.overlaySubsMu.Unlock()
}

// ClearAllPluginEvents removes all cached overlay SSE payloads across every plugin.
func (s *Server) ClearAllPluginEvents() {
	s.overlaySubsMu.Lock()
	s.pluginLastEvents = make(map[string]map[string]PluginOverlayEvent)
	s.overlaySubsMu.Unlock()
}

// BroadcastPluginReloaded notifies connected /plugins/<uuid>/events SSE subscribers
// that a specific plugin instance started or reloaded.
func (s *Server) BroadcastPluginReloaded(pluginUUID string, generation uint64) {
	uuid := strings.TrimSpace(pluginUUID)
	if uuid == "" {
		return
	}
	ev := OverlayStreamEvent{
		Kind: "plugin_reloaded",
		PluginReload: &PluginReloadEvent{
			PluginUUID: uuid,
			Generation: generation,
		},
	}
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	for _, sub := range s.overlaySubs {
		if sub.pluginUUID != "" && sub.pluginUUID != uuid {
			continue
		}
		sub.enqueue(ev, false, func() {
			sub.queuePendingReloadLocked(uuid, generation)
		})
	}
}

func (s *Server) snapshotPluginEvents(pluginUUID string) []PluginOverlayEvent {
	s.overlaySubsMu.Lock()
	defer s.overlaySubsMu.Unlock()
	perPlugin := s.pluginLastEvents[strings.TrimSpace(pluginUUID)]
	if len(perPlugin) == 0 {
		return nil
	}
	out := make([]PluginOverlayEvent, 0, len(perPlugin))
	for _, ev := range perPlugin {
		out = append(out, PluginOverlayEvent{
			PluginUUID: ev.PluginUUID,
			EventName:  ev.EventName,
			Payload:    slices.Clone(ev.Payload),
		})
	}
	slices.SortFunc(out, func(a, b PluginOverlayEvent) int {
		return strings.Compare(a.EventName, b.EventName)
	})
	return out
}

func (s *Server) hasActivePluginWidgets() bool {
	pwProv, ok := s.ctrl.(PluginOverlayWidgetProvider)
	return ok && pwProv != nil && len(pwProv.ListPluginOverlayWidgets()) > 0
}

func (s *Server) hasAnyOverlayEnabled() bool {
	return s.isTTSOverlayEnabled() || s.isChatOverlayEnabled() || s.IsSubtitlesOverlayEnabled() || s.hasActivePluginWidgets()
}

// SetOverlayMode dynamically switches between "unified" and "individual" overlay modes.
func (s *Server) SetOverlayMode(mode string) {
	s.mu.Lock()
	s.overlayMode = config.NormalizeOverlayMode(mode)
	s.mu.Unlock()
}

// OverlayMode returns the active overlay mode ("unified" or "individual").
func (s *Server) OverlayMode() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return config.NormalizeOverlayMode(s.overlayMode)
}

// SetSubtitlesOverlayEnabled dynamically enables or disables the /overlay/subtitles endpoints without restarting the listener.
func (s *Server) SetSubtitlesOverlayEnabled(enabled bool) {
	s.mu.Lock()
	s.subtitlesOverlayEnabled = enabled
	s.mu.Unlock()
}

// IsSubtitlesOverlayEnabled reports whether the /overlay/subtitles routes are currently enabled.
func (s *Server) IsSubtitlesOverlayEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.subtitlesOverlayEnabled
}

// SetOverlayDesignerEnabled dynamically enables or disables the opt-in legacy /overlay/designer route.
func (s *Server) SetOverlayDesignerEnabled(enabled bool) {
	s.mu.Lock()
	s.overlayDesignerEnabled = enabled
	s.mu.Unlock()
}

// IsOverlayDesignerEnabled reports whether the opt-in legacy /overlay/designer route is currently enabled.
func (s *Server) IsOverlayDesignerEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.overlayDesignerEnabled
}

// SetFeatures dynamically updates which HTTP/WebSocket routes are enabled without restarting the listener.
func (s *Server) SetFeatures(controlEnabled, ttsOverlayEnabled, chatOverlayEnabled bool) {
	s.mu.Lock()
	s.controlEnabled = controlEnabled
	s.ttsOverlayEnabled = ttsOverlayEnabled
	s.chatOverlayEnabled = chatOverlayEnabled
	s.mu.Unlock()
}

// Features returns the currently enabled route groups (control API, TTS overlay, and Chat overlay).
func (s *Server) Features() (controlEnabled, ttsOverlayEnabled, chatOverlayEnabled bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.controlEnabled, s.ttsOverlayEnabled, s.chatOverlayEnabled
}

// SetAuthToken updates the shared bearer/query authentication token at runtime.
// When auth is enabled or rotated to a new non-empty token, all active WebSocket
// clients and SSE overlay streams are disconnected so previously unauthenticated
// or stale-cookie sessions must re-authenticate on reconnect.
func (s *Server) SetAuthToken(token string) {
	trimmed := strings.TrimSpace(token)
	var oldEpoch chan struct{}
	var clients []*wsClient

	s.mu.Lock()
	prev := s.authToken
	s.authToken = trimmed
	if trimmed != "" && trimmed != prev {
		var nextKey [32]byte
		if _, err := rand.Read(nextKey[:]); err != nil {
			panic("ws: crypto/rand unavailable: " + err.Error())
		}
		s.cookieKey = nextKey
		oldEpoch = s.authEpochCh
		s.authEpochCh = make(chan struct{})
		if len(s.clients) > 0 {
			clients = make([]*wsClient, 0, len(s.clients))
			for c := range s.clients {
				clients = append(clients, c)
			}
			clear(s.clients)
		}
	}
	s.mu.Unlock()

	if oldEpoch != nil {
		close(oldEpoch)
	}
	for _, c := range clients {
		if c != nil && c.conn != nil {
			_ = c.conn.Close()
		}
	}
}

// SetStreamerBotHandler registers the HTTP/WebSocket handler mounted at `/sb-ws`.
func (s *Server) SetStreamerBotHandler(h http.Handler) {
	s.mu.Lock()
	s.sbHandler = h
	s.mu.Unlock()
}

func (s *Server) isControlEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.controlEnabled
}

func (s *Server) isTTSOverlayEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ttsOverlayEnabled
}

func (s *Server) isChatOverlayEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.chatOverlayEnabled
}

var closedStopCh = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

func (s *Server) stopChan() <-chan struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.stopCh == nil {
		return closedStopCh
	}
	return s.stopCh
}

func (s *Server) authEpochChan() <-chan struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.authEpochCh == nil {
		return nil
	}
	return s.authEpochCh
}

// Start begins listening on host:port (use port 0 for an ephemeral OS port in tests).
func (s *Server) Start(host string, port int, authToken string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.listeners) > 0 {
		return errors.New("websocket control server already running")
	}
	host = NormalizeHost(host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	if port < 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}

	addr := JoinHostPort(host, port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.lastStartErr = err.Error()
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	actualPort := ln.Addr().(*net.TCPAddr).Port
	listeners := []net.Listener{ln}
	loopbackBound := true
	if !IsLoopbackHost(host) && !IsWildcardHost(host) {
		loopAddr := JoinHostPort("127.0.0.1", actualPort)
		if loopLn, loopErr := net.Listen("tcp", loopAddr); loopErr == nil {
			listeners = append(listeners, loopLn)
		} else {
			loopbackBound = false
			log.Printf("[WS] Warning: bound %s but could not also bind %s: %v", JoinHostPort(host, actualPort), loopAddr, loopErr)
		}
	}

	s.host = host
	s.bindPort = port
	s.port = actualPort
	s.authToken = strings.TrimSpace(authToken)
	s.listeners = listeners
	s.loopbackBound = loopbackBound
	s.lastStartErr = ""
	s.stopCh = make(chan struct{})
	if s.authEpochCh == nil {
		s.authEpochCh = make(chan struct{})
	}

	mux := http.NewServeMux()
	wsServer := websocket.Server{
		Handshake: func(cfg *websocket.Config, req *http.Request) error {
			s.mu.RLock()
			expected := s.authToken
			host := s.host
			s.mu.RUnlock()
			if expected == "" && req != nil {
				if origin := strings.TrimSpace(req.Header.Get("Origin")); origin != "" && !netguard.IsAllowedLocalOrigin(origin, host) {
					return errors.New("cross-origin websocket connection rejected without auth token")
				}
			}
			return nil
		},
		Handler: s.handleWebSocket,
	}
	mux.Handle("/ws", s.withOverlayAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.isControlEnabled() && !s.isTTSOverlayEnabled() {
			s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
				Ok:    false,
				Error: "websocket endpoint is disabled in TownCrier settings",
			})
			return
		}
		wsServer.ServeHTTP(w, r)
	})))
	mux.Handle("/sb-ws", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		h := s.sbHandler
		s.mu.RUnlock()
		if h == nil {
			http.Error(w, "Streamer.bot compatibility server unavailable", http.StatusNotFound)
			return
		}
		h.ServeHTTP(w, r)
	}))
	mux.Handle("/api/status", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPStatus))))
	mux.Handle("/api/speak", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPSpeak))))
	mux.Handle("/api/mode", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPMode))))
	mux.Handle("/api/panic", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPPanic))))
	mux.Handle("/api/queue", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPQueue))))
	mux.Handle("/api/volume", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPVolume))))
	mux.Handle("/api/actions", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPListActions))))
	mux.Handle("/api/bot/run", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPRunBotAction))))
	mux.Handle("/api/plugins/run", s.withControlAuth(s.withControlRequired(http.HandlerFunc(s.handleHTTPRunPluginAction))))

	// OBS Browser Source Overlay endpoints
	mux.Handle("/overlay", s.withOverlayAuth(http.HandlerFunc(s.handleOverlayUnified)))
	mux.Handle("/overlay/assets/", http.HandlerFunc(s.handleOverlayAsset))
	mux.Handle("/overlay/tts", s.withOverlayAuth(http.HandlerFunc(s.handleOverlayTTS)))
	mux.Handle("/overlay/chat", s.withOverlayAuth(http.HandlerFunc(s.handleOverlayChat)))
	mux.Handle("/overlay/subtitles", s.withOverlayAuth(http.HandlerFunc(s.handleOverlaySubtitles)))
	mux.Handle("/overlay/preview", s.withOverlayAuth(http.HandlerFunc(s.handleOverlayPreview)))
	mux.Handle("/overlay/designer", s.withDesignerAuth(http.HandlerFunc(s.handleOverlayDesigner)))
	mux.Handle("/api/overlay/chat", s.withOverlayAuth(http.HandlerFunc(s.handleAPIOverlayChat)))
	mux.Handle("/api/overlay/stream", s.withOverlayAuth(http.HandlerFunc(s.handleAPIOverlayStream)))
	mux.Handle("/api/overlay/subtitles", s.withOverlayAuth(http.HandlerFunc(s.handleAPIOverlaySubtitles)))
	mux.Handle("/api/overlay/subtitles/stream", s.withOverlayAuth(http.HandlerFunc(s.handleAPIOverlaySubtitlesStream)))
	mux.Handle("/api/overlay/events", s.withOverlayAuth(http.HandlerFunc(s.handleAPIOverlayEvents)))
	mux.Handle("/api/overlay/style", s.withOverlayReadDesignerWriteAuth(http.HandlerFunc(s.handleAPIOverlayStyle)))
	mux.Handle("/api/overlay/avatar", s.withOverlayAuth(http.HandlerFunc(s.handleAPIOverlayAvatar)))
	mux.Handle("/plugins/", http.HandlerFunc(s.handlePluginRoutes))

	// Local pprof diagnostic endpoints (http://127.0.0.1:8765/debug/pprof/)
	mux.Handle("/debug/pprof/", s.withLoopbackOnly(s.withAuthNoCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/mutex") {
			runtime.SetMutexProfileFraction(1)
		} else if strings.HasSuffix(r.URL.Path, "/block") {
			runtime.SetBlockProfileRate(10000)
		}
		pprof.Index(w, r)
	}))))
	mux.Handle("/debug/pprof/cmdline", s.withLoopbackOnly(s.withAuthNoCORS(http.HandlerFunc(pprof.Cmdline))))
	mux.Handle("/debug/pprof/profile", s.withLoopbackOnly(s.withAuthNoCORS(http.HandlerFunc(pprof.Profile))))
	mux.Handle("/debug/pprof/symbol", s.withLoopbackOnly(s.withAuthNoCORS(http.HandlerFunc(pprof.Symbol))))
	mux.Handle("/debug/pprof/trace", s.withLoopbackOnly(s.withAuthNoCORS(http.HandlerFunc(pprof.Trace))))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	s.httpSrv = srv

	for _, l := range listeners {
		go func(listener net.Listener) {
			if serveErr := srv.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				log.Printf("[WS] Server stopped with error on %s: %v", listener.Addr().String(), serveErr)
			}
		}(l)
	}

	listenDesc := JoinHostPort(host, actualPort)
	if !IsLoopbackHost(host) && !IsWildcardHost(host) && loopbackBound {
		listenDesc += " (+ 127.0.0.1)"
	}
	log.Printf("[WS] Dual-mode Protobuf/JSON control server listening on http://%s (ws://%s/ws)", listenDesc, JoinHostPort(host, actualPort))
	return nil
}

// Stop gracefully closes all active WebSocket connections and shuts down the HTTP listener.
func (s *Server) Stop() error {
	s.mu.Lock()
	srv := s.httpSrv
	listeners := s.listeners
	stopCh := s.stopCh
	s.httpSrv = nil
	s.listeners = nil
	s.loopbackBound = false
	s.lastStartErr = ""
	s.stopCh = nil
	clients := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	clear(s.clients)
	s.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}

	for _, c := range clients {
		_ = c.conn.Close()
	}

	if srv != nil {
		// SSE handlers exit on stopCh, but a graceful Shutdown still waits for
		// every long-lived stream to drain, so cap the grace period and then
		// force-close any connection that has not finished.
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
		cancel()
	} else {
		for _, ln := range listeners {
			if ln != nil {
				_ = ln.Close()
			}
		}
	}
	return nil
}

// IsRunning reports whether the control server is actively listening.
func (s *Server) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.listeners) > 0
}

// Addr returns the bound TCP address ("host:port") if running, or empty string otherwise.
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.listeners) == 0 {
		return ""
	}
	return JoinHostPort(s.host, s.port)
}

// BindHost returns the configured bind host when running, or empty string otherwise.
func (s *Server) BindHost() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.listeners) == 0 {
		return ""
	}
	return s.host
}

// Port returns the active listening TCP port when running, or 0 otherwise.
func (s *Server) Port() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.listeners) == 0 {
		return 0
	}
	return s.port
}

// IsLoopbackBound reports whether 127.0.0.1 is reachable on the active server.
func (s *Server) IsLoopbackBound() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.listeners) > 0 && s.loopbackBound
}

// LastError returns the most recent bind/start error message, if any.
func (s *Server) LastError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastStartErr
}

// MatchesConfig reports whether the server is actively running with the given normalized host and port.
func (s *Server) MatchesConfig(host string, port int) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.listeners) == 0 {
		return false
	}
	normHost := NormalizeHost(host)
	if normHost == "" {
		normHost = config.DefaultWebSocketHost
	}
	if s.host != normHost {
		return false
	}
	return port == 0 || s.port == port
}

// ClientCount returns the number of currently connected WebSocket clients.
func (s *Server) ClientCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.clients)
}

// BroadcastState sends the latest StateSnapshot to all connected WebSocket clients.
func (s *Server) BroadcastState() {
	if s.ctrl == nil {
		return
	}
	snap := s.ctrl.SnapshotState()
	env := &controlv1.ServerEnvelope{
		Ok: true,
		Payload: &controlv1.ServerEnvelope_State{
			State: snap,
		},
	}
	s.broadcastEnvelope(env)
}

// BroadcastSpeechEvent sends a live SpeechEvent (started or finished) to all connected WebSocket clients.
func (s *Server) BroadcastSpeechEvent(ev *controlv1.SpeechEvent) {
	if ev == nil {
		return
	}
	env := &controlv1.ServerEnvelope{
		Ok: true,
		Payload: &controlv1.ServerEnvelope_SpeechEvent{
			SpeechEvent: ev,
		},
	}
	s.broadcastEnvelope(env)
}

func (s *Server) broadcastEnvelope(env *controlv1.ServerEnvelope) {
	s.mu.RLock()
	clients := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	s.mu.RUnlock()

	for _, c := range clients {
		if err := c.sendEnvelope(env); err != nil {
			_ = c.conn.Close()
		}
	}
}

func constantTimeTokenEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// DeriveOverlayToken returns a deterministic, one-way read-only overlay token derived from masterToken.
// Returns "" when masterToken is empty/whitespace.
func DeriveOverlayToken(masterToken string) string {
	trimmed := strings.TrimSpace(masterToken)
	if trimmed == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(trimmed))
	_, _ = mac.Write([]byte("towncrier-overlay-readonly-token-v1"))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// DerivePluginOverlayToken returns a deterministic, one-way read-only token scoped to a single plugin UUID.
// Returns "" when either masterToken or pluginUUID is empty/whitespace.
func DerivePluginOverlayToken(masterToken, pluginUUID string) string {
	trimmed := strings.TrimSpace(masterToken)
	uuid := strings.TrimSpace(pluginUUID)
	if trimmed == "" || uuid == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(trimmed))
	_, _ = mac.Write([]byte("towncrier-plugin-overlay-token-v1:" + uuid))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// deriveEffectivePluginToken returns a plugin-scoped read-only token using masterToken when set,
// or an ephemeral per-server token derived from cookieKey when no master token is configured.
// This ensures sandboxed opaque-origin (Origin: null) plugin iframes always carry a capability token.
func deriveEffectivePluginToken(masterToken string, cookieKey [32]byte, pluginUUID string) string {
	uuid := strings.TrimSpace(pluginUUID)
	if uuid == "" {
		return ""
	}
	if strings.TrimSpace(masterToken) != "" {
		return DerivePluginOverlayToken(masterToken, uuid)
	}
	mac := hmac.New(sha256.New, cookieKey[:])
	_, _ = mac.Write([]byte("towncrier-ephemeral-plugin-token-v1:" + uuid))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// BuildPluginOverlayPath builds the canonical plugin overlay route path.
// When pluginToken is non-empty, it embeds the plugin-scoped token under /t/<token>/overlay/...
// so relative CSS/JS/image subresources in sandboxed opaque-origin iframes inherit it without cookies.
func BuildPluginOverlayPath(pluginUUID, assetPath, pluginToken string) string {
	uuid := url.PathEscape(strings.TrimSpace(pluginUUID))
	asset := strings.TrimPrefix(strings.TrimSpace(assetPath), "/")
	if asset == "" {
		asset = "index.html"
	} else {
		segs := strings.Split(asset, "/")
		for i, seg := range segs {
			segs[i] = url.PathEscape(seg)
		}
		asset = strings.Join(segs, "/")
	}
	if tok := strings.TrimSpace(pluginToken); tok != "" {
		return "/plugins/" + uuid + "/t/" + url.PathEscape(tok) + "/overlay/" + asset
	}
	return "/plugins/" + uuid + "/overlay/" + asset
}

// OverlayToken returns the derived read-only overlay token for the active server auth token,
// or "" when no auth token is configured.
func (s *Server) OverlayToken() string {
	s.mu.RLock()
	tok := s.authToken
	s.mu.RUnlock()
	return DeriveOverlayToken(tok)
}

func (s *Server) canMutateOverlay() bool {
	return s.IsOverlayDesignerEnabled() || s.isControlEnabled()
}

func hasMediaType(r *http.Request, allowed ...string) bool {
	raw := strings.TrimSpace(r.Header.Get("Content-Type"))
	if raw == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return false
	}
	mt = strings.ToLower(strings.TrimSpace(mt))
	return slices.Contains(allowed, mt)
}

func readLimitedBody(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, int, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds maximum size of %d bytes", maxBytes)
		}
		return nil, http.StatusBadRequest, err
	}
	return body, 0, nil
}

// decodeLimitedJSON reads the entire request body up to maxBytes and unmarshals it strictly,
// rejecting trailing garbage and oversized payloads after the first JSON value.
func decodeLimitedJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) (int, error) {
	body, status, err := readLimitedBody(w, r, maxBytes)
	if err != nil {
		return status, err
	}
	if len(body) == 0 {
		return http.StatusBadRequest, errors.New("invalid JSON payload")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return http.StatusBadRequest, errors.New("invalid JSON payload")
	}
	return 0, nil
}

func isReadOnlyPreflight(r *http.Request) bool {
	m := strings.ToUpper(strings.TrimSpace(r.Header.Get("Access-Control-Request-Method")))
	return m == "" || m == http.MethodGet || m == http.MethodHead
}

type authCandidate struct {
	token    string
	viaQuery bool
}

func requestTokenCandidates(r *http.Request) []authCandidate {
	if r == nil {
		return nil
	}
	var out []authCandidate
	if qToken := strings.TrimSpace(r.URL.Query().Get("token")); qToken != "" {
		out = append(out, authCandidate{token: qToken, viaQuery: true})
	}
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if rest, ok := strings.CutPrefix(authHeader, "Bearer "); ok {
		if tok := strings.TrimSpace(rest); tok != "" {
			out = append(out, authCandidate{token: tok, viaQuery: false})
		}
	} else if authHeader != "" {
		out = append(out, authCandidate{token: authHeader, viaQuery: false})
	}
	return out
}

func (s *Server) checkTokenAuth(r *http.Request) (ok bool, viaQuery bool) {
	s.mu.RLock()
	expected := s.authToken
	s.mu.RUnlock()
	return checkTokenAuthWithExpected(r, expected)
}

func checkTokenAuthWithExpected(r *http.Request, expected string) (ok bool, viaQuery bool) {
	if expected == "" {
		return true, false
	}
	for _, c := range requestTokenCandidates(r) {
		if constantTimeTokenEqual(c.token, expected) {
			return true, c.viaQuery
		}
	}
	return false, false
}

func checkOverlayTokenAuthWithExpected(r *http.Request, expected string) (ok bool, viaQuery bool, isMaster bool) {
	if expected == "" {
		return true, false, true
	}
	candidates := requestTokenCandidates(r)
	if len(candidates) == 0 {
		return false, false, false
	}
	var overlayTok string
	var matchedOverlay bool
	var overlayViaQuery bool
	for _, c := range candidates {
		if constantTimeTokenEqual(c.token, expected) {
			return true, c.viaQuery, true
		}
		if overlayTok == "" {
			overlayTok = DeriveOverlayToken(expected)
		}
		if !matchedOverlay && constantTimeTokenEqual(c.token, overlayTok) {
			matchedOverlay = true
			overlayViaQuery = c.viaQuery
		}
	}
	if matchedOverlay {
		return true, overlayViaQuery, false
	}
	return false, false, false
}

func checkPluginOverlayTokenAuth(r *http.Request, expected string, cookieKey [32]byte, pluginUUID, pathToken, queryPluginToken string) (ok bool, viaQuery bool, isPluginScoped bool, matchedToken bool) {
	if pathToken != "" {
		pluginTok := deriveEffectivePluginToken(expected, cookieKey, pluginUUID)
		if constantTimeTokenEqual(pathToken, pluginTok) {
			return true, false, true, true
		}
		return false, false, true, false
	}
	if queryPluginToken != "" {
		pluginTok := deriveEffectivePluginToken(expected, cookieKey, pluginUUID)
		if constantTimeTokenEqual(queryPluginToken, pluginTok) {
			return true, true, true, true
		}
		return false, true, true, false
	}
	if expected == "" {
		// Without a master token, non-opaque same-origin/local callers remain frictionless;
		// callers with Origin: null must match the ephemeral plugin token above (matchedToken == true).
		return true, false, false, false
	}
	candidates := requestTokenCandidates(r)
	if len(candidates) == 0 {
		return false, false, false, false
	}
	overlayTok := DeriveOverlayToken(expected)
	pluginTok := deriveEffectivePluginToken(expected, cookieKey, pluginUUID)
	var matchedOverlay, matchedPlugin bool
	var overlayViaQuery, pluginViaQuery bool
	for _, c := range candidates {
		if constantTimeTokenEqual(c.token, expected) {
			return true, c.viaQuery, false, true
		}
		if !matchedOverlay && constantTimeTokenEqual(c.token, overlayTok) {
			matchedOverlay = true
			overlayViaQuery = c.viaQuery
		}
		if !matchedPlugin && constantTimeTokenEqual(c.token, pluginTok) {
			matchedPlugin = true
			pluginViaQuery = c.viaQuery
		}
	}
	if matchedOverlay {
		return true, overlayViaQuery, false, true
	}
	if matchedPlugin {
		return true, pluginViaQuery, true, true
	}
	return false, false, false, false
}

type authEpochContextKey struct{}
type authSnapshotContextKey struct{}

type authSnapshot struct {
	masterToken string
	cookieKey   [32]byte
	epochCh     <-chan struct{}
}

func (s *Server) requestAuthSnapshot(r *http.Request) authSnapshot {
	if r != nil {
		if snap, ok := r.Context().Value(authSnapshotContextKey{}).(authSnapshot); ok {
			return snap
		}
	}
	s.mu.RLock()
	snap := authSnapshot{
		masterToken: s.authToken,
		cookieKey:   s.cookieKey,
		epochCh:     s.authEpochCh,
	}
	s.mu.RUnlock()
	return snap
}

func isAuthEpochInvalidated(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (s *Server) requestAuthEpochChan(r *http.Request) <-chan struct{} {
	if r != nil {
		if ch, ok := r.Context().Value(authEpochContextKey{}).(<-chan struct{}); ok && ch != nil {
			return ch
		}
	}
	return s.authEpochChan()
}

func canonicalHostPort(rawHost, scheme string) string {
	h := strings.TrimSpace(rawHost)
	if h == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		// Bare host (possibly bracketed IPv6).
		host = strings.Trim(h, "[]")
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	} else {
		host = strings.Trim(host, "[]")
		if port == "" {
			if scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
	}
	return strings.ToLower(net.JoinHostPort(host, port))
}

func isSameRequestOrigin(r *http.Request, origin string) bool {
	if r == nil {
		return false
	}
	parsed, err := url.Parse(strings.TrimSpace(origin))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	wantScheme := "http"
	if r.TLS != nil {
		wantScheme = "https"
	}
	if scheme != wantScheme {
		return false
	}
	originHP := canonicalHostPort(parsed.Host, scheme)
	reqHP := canonicalHostPort(r.Host, wantScheme)
	return originHP != "" && originHP == reqHP
}

func (s *Server) parseCookieAuthWithState(r *http.Request, expected, host string, cookieKey [32]byte) (overlayCookiePayload, bool) {
	if expected == "" || r == nil {
		return overlayCookiePayload{}, false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !netguard.IsAllowedLocalOrigin(origin, host) && !isSameRequestOrigin(r, origin) {
		return overlayCookiePayload{}, false
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return overlayCookiePayload{}, false
	}
	cookie, err := r.Cookie(overlayAuthCookieName)
	if err != nil || cookie == nil {
		return overlayCookiePayload{}, false
	}
	return s.openOverlayCookie(cookieKey, expected, cookie.Value)
}

func (s *Server) checkAuth(r *http.Request) bool {
	ok, _ := s.checkTokenAuth(r)
	return ok
}

func (s *Server) withAuthNoCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		host := s.host
		s.mu.RUnlock()
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !netguard.IsAllowedLocalOrigin(origin, host) {
			s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
				Ok:    false,
				Error: "cross-origin request blocked on diagnostic endpoint",
			})
			return
		}
		if !s.checkAuth(r) {
			s.writeHTTPEnvelope(w, r, http.StatusUnauthorized, &controlv1.ServerEnvelope{
				Ok:    false,
				Error: "unauthorized: invalid or missing auth token",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withControlAuth(next http.Handler) http.Handler {
	return s.withCORSAndScopedAuth(func(*http.Request) cookieAuthScope { return cookieScopeNone }, func(*http.Request) cookieAuthScope { return cookieScopeNone }, next)
}

func (s *Server) withOverlayAuth(next http.Handler) http.Handler {
	return s.withCORSAndScopedAuth(func(*http.Request) cookieAuthScope { return cookieScopeOverlay }, func(*http.Request) cookieAuthScope { return cookieScopeOverlay }, next)
}

func (s *Server) withDesignerAuth(next http.Handler) http.Handler {
	return s.withCORSAndScopedAuth(func(*http.Request) cookieAuthScope { return cookieScopeDesigner }, func(*http.Request) cookieAuthScope { return cookieScopeDesigner }, next)
}

func (s *Server) withOverlayReadDesignerWriteAuth(next http.Handler) http.Handler {
	scopeFn := func(r *http.Request) cookieAuthScope {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			return cookieScopeOverlay
		}
		return cookieScopeDesigner
	}
	return s.withCORSAndScopedAuth(scopeFn, scopeFn, next)
}

func (s *Server) withCORSAndAuth(next http.Handler) http.Handler {
	return s.withControlAuth(next)
}

func (s *Server) finishAuthorizedRequest(w http.ResponseWriter, r *http.Request, snap authSnapshot, hasCookie bool, existingCookie overlayCookiePayload, mintScope cookieAuthScope, shouldMint bool, next http.Handler) {
	if shouldMint && snap.masterToken != "" && mintScope != cookieScopeNone {
		if !hasCookie || !cookieScopeAllows(existingCookie.Scope, mintScope) {
			if val, err := s.sealOverlayCookie(snap.cookieKey, snap.masterToken, mintScope); err == nil {
				http.SetCookie(w, &http.Cookie{
					Name:     overlayAuthCookieName,
					Value:    val,
					Path:     "/",
					MaxAge:   int(cookieMaxAgeForScope(mintScope).Seconds()),
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
					Secure:   r.TLS != nil,
				})
			}
		}
	}
	ctx := context.WithValue(r.Context(), authSnapshotContextKey{}, snap)
	if snap.epochCh != nil {
		ctx = context.WithValue(ctx, authEpochContextKey{}, snap.epochCh)
	}
	next.ServeHTTP(w, r.WithContext(ctx))
}

func (s *Server) withCORSAndScopedAuth(requiredScopeFn, mintScopeFn func(*http.Request) cookieAuthScope, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		snap := authSnapshot{
			masterToken: s.authToken,
			cookieKey:   s.cookieKey,
			epochCh:     s.authEpochCh,
		}
		host := s.host
		s.mu.RUnlock()

		if snap.masterToken != "" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		} else if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if !netguard.IsAllowedLocalOrigin(origin, host) {
				s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
					Ok:    false,
					Error: "cross-origin request blocked: configure an auth token for cross-origin access",
				})
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		reqScope := requiredScopeFn(r)
		mintScope := mintScopeFn(r)
		var ok, viaQuery bool
		if reqScope == cookieScopeOverlay {
			ok, viaQuery, _ = checkOverlayTokenAuthWithExpected(r, snap.masterToken)
		} else {
			ok, viaQuery = checkTokenAuthWithExpected(r, snap.masterToken)
		}
		existingCookie, hasCookie := s.parseCookieAuthWithState(r, snap.masterToken, host, snap.cookieKey)
		if !ok {
			if !hasCookie {
				s.writeHTTPEnvelope(w, r, http.StatusUnauthorized, &controlv1.ServerEnvelope{
					Ok:    false,
					Error: "unauthorized: invalid or missing auth token",
				})
				return
			}
			if !cookieScopeAllows(existingCookie.Scope, reqScope) {
				s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
					Ok:    false,
					Error: "forbidden: insufficient cookie scope",
				})
				return
			}
		}
		// Mint a per-client AES-256-GCM encrypted cookie on initial ?token= authentication,
		// without downgrading an existing higher-scoped (e.g. designer) cookie.
		s.finishAuthorizedRequest(w, r, snap, hasCookie, existingCookie, mintScope, viaQuery, next)
	})
}

func (s *Server) withPluginOverlayReadAuth(pluginUUID, pathToken string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		snap := authSnapshot{
			masterToken: s.authToken,
			cookieKey:   s.cookieKey,
			epochCh:     s.authEpochCh,
		}
		host := s.host
		s.mu.RUnlock()

		origin := strings.TrimSpace(r.Header.Get("Origin"))
		isOpaque := strings.EqualFold(origin, "null")
		switch {
		case isOpaque:
			// Sandboxed plugin iframes (sandbox="allow-scripts" without allow-same-origin) send Origin: null.
			// Require a valid plugin/overlay/master capability token before allowing ACAO: * (never credentials).
		case snap.masterToken != "":
			w.Header().Set("Access-Control-Allow-Origin", "*")
		case origin != "":
			if !netguard.IsAllowedLocalOrigin(origin, host) {
				s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
					Ok:    false,
					Error: "cross-origin request blocked: configure an auth token for cross-origin access",
				})
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		if r.Method == http.MethodOptions {
			if isOpaque {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		var queryPluginToken string
		if r != nil {
			queryPluginToken = strings.TrimSpace(r.URL.Query().Get("plugin_token"))
		}
		ok, viaQuery, isPluginScoped, matchedToken := checkPluginOverlayTokenAuth(r, snap.masterToken, snap.cookieKey, pluginUUID, pathToken, queryPluginToken)
		if (pathToken != "" || queryPluginToken != "") && !matchedToken {
			s.writeHTTPEnvelope(w, r, http.StatusUnauthorized, &controlv1.ServerEnvelope{
				Ok:    false,
				Error: "unauthorized: invalid plugin overlay token",
			})
			return
		}
		if isOpaque && !matchedToken {
			s.writeHTTPEnvelope(w, r, http.StatusUnauthorized, &controlv1.ServerEnvelope{
				Ok:    false,
				Error: "unauthorized: opaque-origin plugin requests require a valid plugin_token",
			})
			return
		}
		existingCookie, hasCookie := s.parseCookieAuthWithState(r, snap.masterToken, host, snap.cookieKey)
		if !ok {
			if !hasCookie {
				s.writeHTTPEnvelope(w, r, http.StatusUnauthorized, &controlv1.ServerEnvelope{
					Ok:    false,
					Error: "unauthorized: invalid or missing auth token",
				})
				return
			}
			if !cookieScopeAllows(existingCookie.Scope, cookieScopeOverlay) {
				s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
					Ok:    false,
					Error: "forbidden: insufficient cookie scope",
				})
				return
			}
		}
		if isOpaque {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		// Never mint a general overlay cookie from a plugin-scoped token.
		s.finishAuthorizedRequest(w, r, snap, hasCookie, existingCookie, cookieScopeOverlay, viaQuery && !isPluginScoped, next)
	})
}

func (s *Server) withControlRequired(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.isControlEnabled() {
			s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
				Ok:    false,
				Error: "external control API is disabled in TownCrier settings",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withLoopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRemoteAddr(r.RemoteAddr) {
			s.writeHTTPEnvelope(w, r, http.StatusForbidden, &controlv1.ServerEnvelope{
				Ok:    false,
				Error: "diagnostic endpoints are restricted to localhost",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

const maxWSPayloadBytes = 1 << 20 // 1 MiB per WebSocket frame

func (s *Server) handleWebSocket(conn *websocket.Conn) {
	defer func() { _ = conn.Close() }()
	conn.MaxPayloadBytes = maxWSPayloadBytes

	req := conn.Request()
	defaultBinary := false
	if req != nil {
		qFmt := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("format")))
		if qFmt == "protobuf" || qFmt == "proto" || qFmt == "bin" || qFmt == "binary" {
			defaultBinary = true
		}
		if strings.Contains(strings.ToLower(req.Header.Get("Sec-WebSocket-Protocol")), "protobuf") {
			defaultBinary = true
		}
	}

	client := &wsClient{
		conn:   conn,
		binary: defaultBinary,
	}

	// Re-verify auth under s.mu.Lock() before registering so a concurrent SetAuthToken
	// cannot leave an unauthenticated/stale-cookie connection registered after rotation.
	// Pre-compute auth check inputs outside the lock to minimize exclusive critical section time.
	s.mu.RLock()
	preAuthToken := s.authToken
	preHost := s.host
	preCookieKey := s.cookieKey
	s.mu.RUnlock()
	preHasOverlayTok, _, preIsMaster := checkOverlayTokenAuthWithExpected(req, preAuthToken)
	preCookie, preHasCookie := s.parseCookieAuthWithState(req, preAuthToken, preHost, preCookieKey)

	readOnly := false
	s.mu.Lock()
	if s.authToken != preAuthToken || s.host != preHost || s.cookieKey != preCookieKey {
		s.mu.Unlock()
		return
	}
	if s.authToken != "" {
		readOnly = !preIsMaster
		if !preHasOverlayTok && (!preHasCookie || !cookieScopeAllows(preCookie.Scope, cookieScopeOverlay)) {
			s.mu.Unlock()
			return
		}
	}
	s.clients[client] = struct{}{}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.clients, client)
		s.mu.Unlock()
	}()

	// Send initial StateSnapshot immediately on connection
	if s.ctrl != nil {
		initEnv := &controlv1.ServerEnvelope{
			Ok: true,
			Payload: &controlv1.ServerEnvelope_State{
				State: s.ctrl.SnapshotState(),
			},
		}
		_ = client.sendEnvelope(initEnv)
	}

	var frame wsFrame
	for {
		if err := rawFrameCodec.Receive(conn, &frame); err != nil {
			return
		}

		client.mu.Lock()
		client.binary = frame.binary
		client.mu.Unlock()

		var cmdEnv controlv1.ClientEnvelope
		var parseErr error
		if frame.binary {
			parseErr = proto.Unmarshal(frame.data, &cmdEnv)
		} else {
			parseErr = parseJSONClientEnvelope(frame.data, &cmdEnv)
		}

		if parseErr != nil {
			_ = client.sendEnvelopeFormatted(&controlv1.ServerEnvelope{
				Ok:    false,
				Error: fmt.Sprintf("invalid command payload: %v", parseErr),
			}, frame.binary)
			continue
		}

		if readOnly && cmdEnv.GetGetState() == nil {
			_ = client.sendEnvelopeFormatted(&controlv1.ServerEnvelope{
				Ok:    false,
				Error: "unauthorized: overlay session is read-only",
			}, frame.binary)
			continue
		}

		respEnv, mutated := s.executeCommand(&cmdEnv)
		_ = client.sendEnvelopeFormatted(respEnv, frame.binary)

		if mutated {
			s.broadcastEnvelopeExcept(respEnv, client)
		}
	}
}

func (s *Server) broadcastEnvelopeExcept(env *controlv1.ServerEnvelope, skip *wsClient) {
	s.mu.RLock()
	clients := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		if c != skip {
			clients = append(clients, c)
		}
	}
	s.mu.RUnlock()

	for _, c := range clients {
		if err := c.sendEnvelope(env); err != nil {
			_ = c.conn.Close()
		}
	}
}

// parseJSONClientEnvelope supports both canonical protojson ClientEnvelope payloads and
// flat convenience JSON payloads (e.g. {"action":"cycle_tts_mode"} or {"action":"speak","text":"hello"}).
func parseJSONClientEnvelope(data []byte, out *controlv1.ClientEnvelope) error {
	unmarshaler := protojson.UnmarshalOptions{DiscardUnknown: true}
	if err := unmarshaler.Unmarshal(data, out); err == nil && out.GetCommand() != nil {
		return nil
	}

	var raw struct {
		RequestID          string   `json:"request_id"`
		Action             string   `json:"action"`
		Command            string   `json:"command"`
		Mode               string   `json:"mode"`
		IdleTimeoutSeconds *int32   `json:"idle_timeout_seconds"`
		Text               string   `json:"text"`
		VoiceID            string   `json:"voice_id"`
		Speed              float32  `json:"speed"`
		Priority           int32    `json:"priority"`
		Username           string   `json:"username"`
		Volume             *float32 `json:"volume"`
		Delta              *float32 `json:"delta"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	out.RequestId = raw.RequestID
	act := strings.ToLower(strings.TrimSpace(raw.Action))
	if act == "" {
		act = strings.ToLower(strings.TrimSpace(raw.Command))
	}

	switch act {
	case "get_state", "state", "status":
		out.Command = &controlv1.ClientEnvelope_GetState{GetState: &controlv1.GetStateCommand{}}
	case "cycle_tts_mode", "cycle_mode", "toggle_mode":
		out.Command = &controlv1.ClientEnvelope_CycleTtsMode{CycleTtsMode: &controlv1.CycleTTSModeCommand{}}
	case "set_tts_mode", "set_mode", "mode":
		out.Command = &controlv1.ClientEnvelope_SetTtsMode{
			SetTtsMode: &controlv1.SetTTSModeCommand{
				Mode:               ModeToProto(raw.Mode),
				IdleTimeoutSeconds: raw.IdleTimeoutSeconds,
			},
		}
	case "speak", "tts":
		out.Command = &controlv1.ClientEnvelope_Speak{
			Speak: &controlv1.SpeakCommand{
				Text:     raw.Text,
				VoiceId:  raw.VoiceID,
				Speed:    raw.Speed,
				Priority: raw.Priority,
				Username: raw.Username,
			},
		}
	case "panic", "panic_toggle", "toggle_panic":
		out.Command = &controlv1.ClientEnvelope_Panic{
			Panic: &controlv1.PanicCommand{Action: controlv1.PanicAction_PANIC_ACTION_TOGGLE},
		}
	case "panic_mute", "mute":
		out.Command = &controlv1.ClientEnvelope_Panic{
			Panic: &controlv1.PanicCommand{Action: controlv1.PanicAction_PANIC_ACTION_MUTE},
		}
	case "panic_clear", "unmute":
		out.Command = &controlv1.ClientEnvelope_Panic{
			Panic: &controlv1.PanicCommand{Action: controlv1.PanicAction_PANIC_ACTION_CLEAR},
		}
	case "pause", "queue_pause":
		out.Command = &controlv1.ClientEnvelope_QueueAction{
			QueueAction: &controlv1.QueueActionCommand{Action: controlv1.QueueAction_QUEUE_ACTION_PAUSE},
		}
	case "resume", "queue_resume":
		out.Command = &controlv1.ClientEnvelope_QueueAction{
			QueueAction: &controlv1.QueueActionCommand{Action: controlv1.QueueAction_QUEUE_ACTION_RESUME},
		}
	case "skip", "queue_skip":
		out.Command = &controlv1.ClientEnvelope_QueueAction{
			QueueAction: &controlv1.QueueActionCommand{Action: controlv1.QueueAction_QUEUE_ACTION_SKIP},
		}
	case "clear", "queue_clear":
		out.Command = &controlv1.ClientEnvelope_QueueAction{
			QueueAction: &controlv1.QueueActionCommand{Action: controlv1.QueueAction_QUEUE_ACTION_CLEAR},
		}
	case "set_volume", "volume":
		out.Command = &controlv1.ClientEnvelope_SetVolume{
			SetVolume: &controlv1.SetVolumeCommand{
				Volume: raw.Volume,
				Delta:  raw.Delta,
			},
		}
	default:
		return fmt.Errorf("unrecognized command action %q", act)
	}
	return nil
}

func (s *Server) executeCommand(cmdEnv *controlv1.ClientEnvelope) (*controlv1.ServerEnvelope, bool) {
	if s.ctrl == nil {
		return &controlv1.ServerEnvelope{
			RequestId: cmdEnv.GetRequestId(),
			Ok:        false,
			Error:     "controller unavailable",
		}, false
	}

	var (
		err     error
		mutated bool
	)

	if _, isGetState := cmdEnv.GetCommand().(*controlv1.ClientEnvelope_GetState); !isGetState && !s.isControlEnabled() {
		return &controlv1.ServerEnvelope{
			RequestId: cmdEnv.GetRequestId(),
			Ok:        false,
			Error:     "external control API is disabled in TownCrier settings",
			Payload: &controlv1.ServerEnvelope_State{
				State: s.ctrl.SnapshotState(),
			},
		}, false
	}

	switch c := cmdEnv.GetCommand().(type) {
	case *controlv1.ClientEnvelope_GetState:
		// Read-only state query
	case *controlv1.ClientEnvelope_SetTtsMode:
		modeStr := ProtoToMode(c.SetTtsMode.GetMode())
		var timeoutPtr *int32
		if c.SetTtsMode.IdleTimeoutSeconds != nil {
			v := c.SetTtsMode.GetIdleTimeoutSeconds()
			timeoutPtr = &v
		}
		err = s.ctrl.SetControlTTSMode(modeStr, timeoutPtr)
		mutated = err == nil
	case *controlv1.ClientEnvelope_CycleTtsMode:
		_ = s.ctrl.CycleControlTTSMode()
		mutated = true
	case *controlv1.ClientEnvelope_Speak:
		err = s.ctrl.SpeakCustom(SpeakRequest{
			Text:     c.Speak.GetText(),
			VoiceID:  c.Speak.GetVoiceId(),
			Speed:    c.Speak.GetSpeed(),
			Priority: int(c.Speak.GetPriority()),
			Username: c.Speak.GetUsername(),
		})
		mutated = err == nil
	case *controlv1.ClientEnvelope_Panic:
		err = s.ctrl.ExecutePanicAction(c.Panic.GetAction())
		mutated = err == nil
	case *controlv1.ClientEnvelope_QueueAction:
		err = s.ctrl.ExecuteQueueAction(c.QueueAction.GetAction())
		mutated = err == nil
	case *controlv1.ClientEnvelope_SetVolume:
		var volPtr, deltaPtr *float32
		if c.SetVolume.Volume != nil {
			v := c.SetVolume.GetVolume()
			volPtr = &v
		}
		if c.SetVolume.Delta != nil {
			d := c.SetVolume.GetDelta()
			deltaPtr = &d
		}
		err = s.ctrl.AdjustVolume(volPtr, deltaPtr)
		mutated = err == nil
	default:
		err = errors.New("missing or unsupported command in ClientEnvelope")
	}

	resp := &controlv1.ServerEnvelope{
		RequestId: cmdEnv.GetRequestId(),
		Ok:        err == nil,
		Payload: &controlv1.ServerEnvelope_State{
			State: s.ctrl.SnapshotState(),
		},
	}
	if err != nil {
		resp.Error = err.Error()
	}
	return resp, mutated
}

func (s *Server) writeHTTPEnvelope(w http.ResponseWriter, r *http.Request, status int, env *controlv1.ServerEnvelope) {
	accept := strings.ToLower(r.Header.Get("Accept"))
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(accept, "application/x-protobuf") || strings.Contains(contentType, "application/x-protobuf") {
		raw, err := proto.Marshal(env)
		if err == nil {
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(status)
			_, _ = w.Write(raw)
			return
		}
	}

	raw, err := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(env)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func (s *Server) handleHTTPStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeHTTPEnvelope(w, r, http.StatusMethodNotAllowed, &controlv1.ServerEnvelope{Ok: false, Error: "method not allowed"})
		return
	}
	env := &controlv1.ServerEnvelope{
		Ok: true,
	}
	if s.ctrl != nil {
		env.Payload = &controlv1.ServerEnvelope_State{State: s.ctrl.SnapshotState()}
	}
	s.writeHTTPEnvelope(w, r, http.StatusOK, env)
}

func (s *Server) handleHTTPSpeak(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeHTTPEnvelope(w, r, http.StatusMethodNotAllowed, &controlv1.ServerEnvelope{Ok: false, Error: "method not allowed"})
		return
	}
	if !hasMediaType(r, "application/json", "application/x-protobuf") {
		s.writeHTTPEnvelope(w, r, http.StatusUnsupportedMediaType, &controlv1.ServerEnvelope{Ok: false, Error: "Content-Type must be application/json or application/x-protobuf"})
		return
	}
	body, errStatus, err := readLimitedBody(w, r, 64*1024)
	if err != nil {
		s.writeHTTPEnvelope(w, r, errStatus, &controlv1.ServerEnvelope{Ok: false, Error: err.Error()})
		return
	}

	var speakCmd controlv1.SpeakCommand
	if hasMediaType(r, "application/x-protobuf") {
		err = proto.Unmarshal(body, &speakCmd)
	} else if len(body) > 0 {
		err = (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(body, &speakCmd)
	}
	if err != nil {
		s.writeHTTPEnvelope(w, r, http.StatusBadRequest, &controlv1.ServerEnvelope{Ok: false, Error: err.Error()})
		return
	}
	if strings.TrimSpace(speakCmd.GetText()) == "" {
		speakCmd.Text = strings.TrimSpace(r.URL.Query().Get("text"))
	}

	resp, mutated := s.executeCommand(&controlv1.ClientEnvelope{
		Command: &controlv1.ClientEnvelope_Speak{Speak: &speakCmd},
	})
	if mutated {
		s.broadcastEnvelope(resp)
	}
	status := http.StatusOK
	if !resp.GetOk() {
		status = http.StatusBadRequest
	}
	s.writeHTTPEnvelope(w, r, status, resp)
}

func (s *Server) handleHTTPMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeHTTPEnvelope(w, r, http.StatusMethodNotAllowed, &controlv1.ServerEnvelope{Ok: false, Error: "method not allowed"})
		return
	}
	if !hasMediaType(r, "application/json") {
		s.writeHTTPEnvelope(w, r, http.StatusUnsupportedMediaType, &controlv1.ServerEnvelope{Ok: false, Error: "Content-Type must be application/json"})
		return
	}
	body, errStatus, err := readLimitedBody(w, r, 16*1024)
	if err != nil {
		s.writeHTTPEnvelope(w, r, errStatus, &controlv1.ServerEnvelope{Ok: false, Error: err.Error()})
		return
	}
	var payload struct {
		Mode               string `json:"mode"`
		IdleTimeoutSeconds *int32 `json:"idle_timeout_seconds"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			s.writeHTTPEnvelope(w, r, http.StatusBadRequest, &controlv1.ServerEnvelope{Ok: false, Error: "invalid JSON payload"})
			return
		}
	}
	if payload.Mode == "" {
		payload.Mode = r.URL.Query().Get("mode")
	}

	var cmdEnv controlv1.ClientEnvelope
	if strings.EqualFold(strings.TrimSpace(payload.Mode), "cycle") || strings.EqualFold(strings.TrimSpace(payload.Mode), "toggle") {
		cmdEnv.Command = &controlv1.ClientEnvelope_CycleTtsMode{CycleTtsMode: &controlv1.CycleTTSModeCommand{}}
	} else {
		cmdEnv.Command = &controlv1.ClientEnvelope_SetTtsMode{
			SetTtsMode: &controlv1.SetTTSModeCommand{
				Mode:               ModeToProto(payload.Mode),
				IdleTimeoutSeconds: payload.IdleTimeoutSeconds,
			},
		}
	}

	resp, mutated := s.executeCommand(&cmdEnv)
	if mutated {
		s.broadcastEnvelope(resp)
	}
	s.writeHTTPEnvelope(w, r, http.StatusOK, resp)
}

func (s *Server) handleHTTPPanic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeHTTPEnvelope(w, r, http.StatusMethodNotAllowed, &controlv1.ServerEnvelope{Ok: false, Error: "method not allowed"})
		return
	}
	if !hasMediaType(r, "application/json") {
		s.writeHTTPEnvelope(w, r, http.StatusUnsupportedMediaType, &controlv1.ServerEnvelope{Ok: false, Error: "Content-Type must be application/json"})
		return
	}
	body, errStatus, err := readLimitedBody(w, r, 16*1024)
	if err != nil {
		s.writeHTTPEnvelope(w, r, errStatus, &controlv1.ServerEnvelope{Ok: false, Error: err.Error()})
		return
	}
	var payload struct {
		Action string `json:"action"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			s.writeHTTPEnvelope(w, r, http.StatusBadRequest, &controlv1.ServerEnvelope{Ok: false, Error: "invalid JSON payload"})
			return
		}
	}
	if payload.Action == "" {
		payload.Action = r.URL.Query().Get("action")
	}

	action := controlv1.PanicAction_PANIC_ACTION_TOGGLE
	switch strings.ToLower(strings.TrimSpace(payload.Action)) {
	case "mute", "on", "panic":
		action = controlv1.PanicAction_PANIC_ACTION_MUTE
	case "clear", "unmute", "off", "reset":
		action = controlv1.PanicAction_PANIC_ACTION_CLEAR
	}

	resp, mutated := s.executeCommand(&controlv1.ClientEnvelope{
		Command: &controlv1.ClientEnvelope_Panic{
			Panic: &controlv1.PanicCommand{Action: action},
		},
	})
	if mutated {
		s.broadcastEnvelope(resp)
	}
	s.writeHTTPEnvelope(w, r, http.StatusOK, resp)
}

func (s *Server) handleHTTPQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeHTTPEnvelope(w, r, http.StatusMethodNotAllowed, &controlv1.ServerEnvelope{Ok: false, Error: "method not allowed"})
		return
	}
	if !hasMediaType(r, "application/json") {
		s.writeHTTPEnvelope(w, r, http.StatusUnsupportedMediaType, &controlv1.ServerEnvelope{Ok: false, Error: "Content-Type must be application/json"})
		return
	}
	body, errStatus, err := readLimitedBody(w, r, 16*1024)
	if err != nil {
		s.writeHTTPEnvelope(w, r, errStatus, &controlv1.ServerEnvelope{Ok: false, Error: err.Error()})
		return
	}
	var payload struct {
		Action string `json:"action"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			s.writeHTTPEnvelope(w, r, http.StatusBadRequest, &controlv1.ServerEnvelope{Ok: false, Error: "invalid JSON payload"})
			return
		}
	}
	if payload.Action == "" {
		payload.Action = r.URL.Query().Get("action")
	}

	var action controlv1.QueueAction
	switch strings.ToLower(strings.TrimSpace(payload.Action)) {
	case "pause":
		action = controlv1.QueueAction_QUEUE_ACTION_PAUSE
	case "resume":
		action = controlv1.QueueAction_QUEUE_ACTION_RESUME
	case "skip":
		action = controlv1.QueueAction_QUEUE_ACTION_SKIP
	case "clear":
		action = controlv1.QueueAction_QUEUE_ACTION_CLEAR
	}

	resp, mutated := s.executeCommand(&controlv1.ClientEnvelope{
		Command: &controlv1.ClientEnvelope_QueueAction{
			QueueAction: &controlv1.QueueActionCommand{Action: action},
		},
	})
	if mutated {
		s.broadcastEnvelope(resp)
	}
	status := http.StatusOK
	if !resp.GetOk() {
		status = http.StatusBadRequest
	}
	s.writeHTTPEnvelope(w, r, status, resp)
}

func (s *Server) handleHTTPVolume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeHTTPEnvelope(w, r, http.StatusMethodNotAllowed, &controlv1.ServerEnvelope{Ok: false, Error: "method not allowed"})
		return
	}
	if !hasMediaType(r, "application/json") {
		s.writeHTTPEnvelope(w, r, http.StatusUnsupportedMediaType, &controlv1.ServerEnvelope{Ok: false, Error: "Content-Type must be application/json"})
		return
	}
	body, errStatus, err := readLimitedBody(w, r, 16*1024)
	if err != nil {
		s.writeHTTPEnvelope(w, r, errStatus, &controlv1.ServerEnvelope{Ok: false, Error: err.Error()})
		return
	}
	var payload struct {
		Volume *float32 `json:"volume"`
		Delta  *float32 `json:"delta"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			s.writeHTTPEnvelope(w, r, http.StatusBadRequest, &controlv1.ServerEnvelope{Ok: false, Error: "invalid JSON payload"})
			return
		}
	}

	resp, mutated := s.executeCommand(&controlv1.ClientEnvelope{
		Command: &controlv1.ClientEnvelope_SetVolume{
			SetVolume: &controlv1.SetVolumeCommand{
				Volume: payload.Volume,
				Delta:  payload.Delta,
			},
		},
	})
	if mutated {
		s.broadcastEnvelope(resp)
	}
	status := http.StatusOK
	if !resp.GetOk() {
		status = http.StatusBadRequest
	}
	s.writeHTTPEnvelope(w, r, status, resp)
}
