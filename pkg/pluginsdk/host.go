package pluginsdk

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"google.golang.org/protobuf/proto"
)

type hostTransport interface {
	Call(req *pluginv1.PluginEnvelope) (*pluginv1.HostCallResponse, error)
}

// Host exposes TownCrier's versioned Protobuf capabilities to a running plugin.
type Host struct {
	tr                hostTransport
	locMu             sync.RWMutex
	hostLoc           *time.Location
	metaMu            sync.RWMutex
	hostAPIVersion    *pluginv1.ProtocolVersion
	hostAppVersion    string
	supportedCaps     map[string]struct{}
	supportedCapsList []string
	grantedCaps       map[string]struct{}
	grantedCapsList   []string
}

func newHost(tr hostTransport) *Host {
	return &Host{tr: tr}
}

func (h *Host) setInitInfo(req *pluginv1.InitRequest) {
	if h == nil || req == nil {
		return
	}
	var apiVer *pluginv1.ProtocolVersion
	if req.GetHostApiVersion() != nil {
		if cloned, ok := proto.Clone(req.GetHostApiVersion()).(*pluginv1.ProtocolVersion); ok {
			apiVer = cloned
		}
	}
	supList := make([]string, 0, len(req.GetSupportedCapabilities()))
	supSet := make(map[string]struct{}, len(req.GetSupportedCapabilities()))
	for _, raw := range req.GetSupportedCapabilities() {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		if _, dup := supSet[c]; !dup {
			supSet[c] = struct{}{}
			supList = append(supList, c)
		}
	}
	grantList := make([]string, 0, len(req.GetGrantedCapabilities()))
	grantSet := make(map[string]struct{}, len(req.GetGrantedCapabilities()))
	for _, raw := range req.GetGrantedCapabilities() {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		if _, dup := grantSet[c]; !dup {
			grantSet[c] = struct{}{}
			grantList = append(grantList, c)
		}
	}
	h.metaMu.Lock()
	h.hostAPIVersion = apiVer
	h.hostAppVersion = strings.TrimSpace(req.GetHostAppVersion())
	h.supportedCaps = supSet
	h.supportedCapsList = supList
	h.grantedCaps = grantSet
	h.grantedCapsList = grantList
	h.metaMu.Unlock()
}

// HasCapability reports whether the running TownCrier host advertises capName in supported_capabilities.
func (h *Host) HasCapability(capName string) bool {
	if h == nil {
		return false
	}
	c := strings.TrimSpace(capName)
	if c == "" {
		return false
	}
	h.metaMu.RLock()
	_, ok := h.supportedCaps[c]
	h.metaMu.RUnlock()
	return ok
}

// HasGrantedCapability reports whether capName is in granted_capabilities for this plugin.
// On pre-v1.7 hosts that do not populate granted_capabilities, it falls back to supported_capabilities.
func (h *Host) HasGrantedCapability(capName string) bool {
	if h == nil {
		return false
	}
	c := strings.TrimSpace(capName)
	if c == "" {
		return false
	}
	h.metaMu.RLock()
	isLegacyHost := h.hostAPIVersion == nil ||
		(h.hostAPIVersion.GetMajor() == 1 && h.hostAPIVersion.GetMinor() < 7)
	if len(h.grantedCaps) > 0 || !isLegacyHost {
		_, ok := h.grantedCaps[c]
		h.metaMu.RUnlock()
		return ok
	}
	_, ok := h.supportedCaps[c]
	h.metaMu.RUnlock()
	return ok
}

// SupportedCapabilities returns a copy of the capabilities advertised by the host.
func (h *Host) SupportedCapabilities() []string {
	if h == nil {
		return nil
	}
	h.metaMu.RLock()
	out := slices.Clone(h.supportedCapsList)
	h.metaMu.RUnlock()
	return out
}

// GrantedCapabilities returns a copy of the capabilities granted to this plugin.
func (h *Host) GrantedCapabilities() []string {
	if h == nil {
		return nil
	}
	h.metaMu.RLock()
	out := slices.Clone(h.grantedCapsList)
	h.metaMu.RUnlock()
	return out
}

// HostAppVersion returns the TownCrier application version reported at Init.
func (h *Host) HostAppVersion() string {
	if h == nil {
		return ""
	}
	h.metaMu.RLock()
	v := h.hostAppVersion
	h.metaMu.RUnlock()
	return v
}

// HostAPIVersion returns a copy of the host ProtocolVersion reported at Init.
func (h *Host) HostAPIVersion() *pluginv1.ProtocolVersion {
	if h == nil {
		return nil
	}
	h.metaMu.RLock()
	v := h.hostAPIVersion
	h.metaMu.RUnlock()
	if v == nil {
		return nil
	}
	cloned, _ := proto.Clone(v).(*pluginv1.ProtocolVersion)
	return cloned
}

func (h *Host) setHostLocation(tzName string, utcOffsetSeconds int) {
	if h == nil {
		return
	}
	tzName = strings.TrimSpace(tzName)
	if tzName == "" && utcOffsetSeconds == 0 {
		return
	}
	if tzName == "" {
		tzName = "Local"
	}
	h.locMu.Lock()
	h.hostLoc = time.FixedZone(tzName, utcOffsetSeconds)
	h.locMu.Unlock()
}

// HostLocation returns the host's local time zone supplied at Init, falling back to time.Local.
func (h *Host) HostLocation() *time.Location {
	if h != nil {
		h.locMu.RLock()
		loc := h.hostLoc
		h.locMu.RUnlock()
		if loc != nil {
			return loc
		}
	}
	return time.Local
}

func (h *Host) call(req *pluginv1.PluginEnvelope) (*pluginv1.HostCallResponse, error) {
	if h == nil || h.tr == nil {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: "host transport is not initialized",
		}
	}
	resp, err := h.tr.Call(req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("empty host call response")
	}
	if !resp.GetOk() {
		if apiErr := FromProto(resp.GetError()); apiErr != nil {
			return resp, apiErr
		}
		return resp, errors.New("host call failed without error details")
	}
	return resp, nil
}

// Log appends an informational diagnostic message to TownCrier's plugin log buffer.
func (h *Host) Log(level pluginv1.LogLevel, msg string) {
	_, _ = h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_Log{
			Log: &pluginv1.LogRequest{
				Level:   level,
				Message: msg,
			},
		},
	})
}

// Logf appends a formatted informational log line to TownCrier's plugin log buffer.
func (h *Host) Logf(format string, args ...any) {
	h.Log(pluginv1.LogLevel_LOG_LEVEL_INFO, fmt.Sprintf(format, args...))
}

// Speak enqueues a TTS utterance on TownCrier's speech queue.
func (h *Host) Speak(text string, voiceID string, speed float32, priority int32, username string) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_Speak{
			Speak: &pluginv1.SpeakRequest{
				Text:     text,
				VoiceId:  voiceID,
				Speed:    speed,
				Priority: priority,
				Username: username,
			},
		},
	})
	return err
}

// GetGlobalSettings fetches the plugin's persisted settings merged with keyring secrets.
func (h *Host) GetGlobalSettings() (*pluginv1.SettingsMap, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetGlobalSettings{
			GetGlobalSettings: &pluginv1.GetGlobalSettingsRequest{},
		},
	})
	if err != nil {
		return nil, err
	}
	gs := resp.GetGlobalSettings()
	if gs == nil || gs.GetSettings() == nil {
		return &pluginv1.SettingsMap{Values: map[string]*pluginv1.SettingValue{}}, nil
	}
	return gs.GetSettings(), nil
}

// SaveGlobalSettings persists plugin settings, routing password fields to the OS keyring.
func (h *Host) SaveGlobalSettings(settings *pluginv1.SettingsMap) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveGlobalSettings{
			SaveGlobalSettings: &pluginv1.SaveGlobalSettingsRequest{
				Settings: settings,
			},
		},
	})
	return err
}

// SetTimer creates, updates, or cancels (intervalMs == 0) a named host timer.
func (h *Host) SetTimer(timerID, ctx string, intervalMs uint32) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SetTimer{
			SetTimer: &pluginv1.SetTimerRequest{
				TimerId:    timerID,
				Context:    ctx,
				IntervalMs: intervalMs,
			},
		},
	})
	return err
}

// HTTPDo executes a synchronous sandboxed HTTP request on the host.
func (h *Host) HTTPDo(req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	if req == nil {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil HTTPRequest",
		}
	}
	cloned := &pluginv1.HTTPRequest{
		Method:    req.GetMethod(),
		Url:       req.GetUrl(),
		Headers:   req.GetHeaders(),
		Body:      req.GetBody(),
		TimeoutMs: req.GetTimeoutMs(),
		Async:     false,
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_HttpRequest{
			HttpRequest: cloned,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetHttpResponse(), nil
}

// HTTPFetchAsync schedules a non-blocking HTTP request on the host; completion arrives via Plugin.OnHTTPResult.
func (h *Host) HTTPFetchAsync(asyncID string, req *pluginv1.HTTPRequest) error {
	if req == nil {
		return &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil HTTPRequest",
		}
	}
	cloned := &pluginv1.HTTPRequest{
		Method:    req.GetMethod(),
		Url:       req.GetUrl(),
		Headers:   req.GetHeaders(),
		Body:      req.GetBody(),
		TimeoutMs: req.GetTimeoutMs(),
		Async:     true,
		AsyncId:   asyncID,
	}
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_HttpRequest{
			HttpRequest: cloned,
		},
	})
	return err
}

// KVGet retrieves a namespaced byte slice from plugin SQLite KV storage.
func (h *Host) KVGet(key string) ([]byte, bool, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_KvGet{
			KvGet: &pluginv1.KVGetRequest{Key: key},
		},
	})
	if err != nil {
		return nil, false, err
	}
	kv := resp.GetKvGet()
	if kv == nil {
		return nil, false, nil
	}
	return kv.GetValue(), kv.GetFound(), nil
}

// KVSet stores a namespaced byte slice in plugin SQLite KV storage.
func (h *Host) KVSet(key string, value []byte) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_KvSet{
			KvSet: &pluginv1.KVSetRequest{
				Key:   key,
				Value: value,
			},
		},
	})
	return err
}

// KVDelete deletes a namespaced key from plugin SQLite KV storage.
func (h *Host) KVDelete(key string) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_KvDelete{
			KvDelete: &pluginv1.KVDeleteRequest{Key: key},
		},
	})
	return err
}

// KVList lists stored keys matching prefix (up to limit; 0 uses host default).
func (h *Host) KVList(prefix string, limit uint32) ([]string, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_KvList{
			KvList: &pluginv1.KVListRequest{
				Prefix: prefix,
				Limit:  limit,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if kv := resp.GetKvList(); kv != nil {
		return kv.GetKeys(), nil
	}
	return nil, nil
}

// OverlayBroadcast pushes a JSON event payload to TownCrier's local overlay SSE/WS server.
func (h *Host) OverlayBroadcast(eventName, jsonPayload string) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_OverlayBroadcast{
			OverlayBroadcast: &pluginv1.OverlayBroadcastRequest{
				EventName:   eventName,
				JsonPayload: jsonPayload,
			},
		},
	})
	return err
}

// SendUISnapshot pushes a full declarative UI view snapshot to TownCrier.
func (h *Host) SendUISnapshot(snap *pluginv1.UISnapshot) error {
	if snap == nil {
		return &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil UISnapshot",
		}
	}
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PushUiSnapshot{
			PushUiSnapshot: snap,
		},
	})
	return err
}

// SendUIPatch pushes incremental UI mutations to an active declarative view in TownCrier.
func (h *Host) SendUIPatch(batch *pluginv1.UIPatchBatch) error {
	if batch == nil {
		return &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil UIPatchBatch",
		}
	}
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PushUiPatch{
			PushUiPatch: batch,
		},
	})
	return err
}

// SendChat sends an outbound chat message or announcement on a connected platform.
func (h *Host) SendChat(req *pluginv1.SendChatRequest) error {
	if req == nil {
		return &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil SendChatRequest",
		}
	}
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SendChat{
			SendChat: req,
		},
	})
	return err
}

// Moderate performs an outbound moderation action (delete, timeout, ban) on a connected platform.
func (h *Host) Moderate(req *pluginv1.ModerateRequest) error {
	if req == nil {
		return &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil ModerateRequest",
		}
	}
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_Moderate{
			Moderate: req,
		},
	})
	return err
}

// GetVar retrieves a global or user bot variable from TownCrier.
func (h *Host) GetVar(scope pluginv1.VarScope, platform, userID, key string) (*pluginv1.ActionValue, bool, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetVar{
			GetVar: &pluginv1.GetVarRequest{
				Scope:    scope,
				Platform: platform,
				UserId:   userID,
				Key:      key,
			},
		},
	})
	if err != nil {
		return nil, false, err
	}
	gv := resp.GetGetVar()
	if gv == nil {
		return nil, false, nil
	}
	return gv.GetValue(), gv.GetFound(), nil
}

// SetVar stores a global or user bot variable in TownCrier.
func (h *Host) SetVar(scope pluginv1.VarScope, platform, userID, key string, val *pluginv1.ActionValue) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SetVar{
			SetVar: &pluginv1.SetVarRequest{
				Scope:    scope,
				Platform: platform,
				UserId:   userID,
				Key:      key,
				Value:    val,
			},
		},
	})
	return err
}

// DeleteVar deletes a global or user bot variable in TownCrier.
func (h *Host) DeleteVar(scope pluginv1.VarScope, platform, userID, key string) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SetVar{
			SetVar: &pluginv1.SetVarRequest{
				Scope:    scope,
				Platform: platform,
				UserId:   userID,
				Key:      key,
				Delete:   true,
			},
		},
	})
	return err
}

// EmitTrigger fires a custom trigger event into TownCrier's bot automation engine.
func (h *Host) EmitTrigger(triggerID string, args *pluginv1.ActionArgs) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_EmitTrigger{
			EmitTrigger: &pluginv1.EmitTriggerRequest{
				TriggerId: triggerID,
				Args:      args,
			},
		},
	})
	return err
}

// RunBotAction invokes a configured TownCrier bot action by ID or name.
func (h *Host) RunBotAction(actionIDOrName string, args *pluginv1.ActionArgs, runImmediately bool) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_RunBotAction{
			RunBotAction: &pluginv1.RunBotActionRequest{
				ActionIdOrName: actionIDOrName,
				Args:           args,
				RunImmediately: runImmediately,
			},
		},
	})
	return err
}

// UpdateActionVisual pushes live tile/dial visual state (SVG image data URI, colors, title, subtitle, progress)
// for one exported plugin action so Stream Deck & PoundControl stay synchronized.
func (h *Host) UpdateActionVisual(st *pluginv1.ActionVisualState) error {
	if st == nil {
		return &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil ActionVisualState",
		}
	}
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_UpdateActionVisual{
			UpdateActionVisual: st,
		},
	})
	return err
}

// OBSCall executes an OBS Studio control or query request via TownCrier.
func (h *Host) OBSCall(req *pluginv1.OBSRequest) (*pluginv1.OBSResponse, error) {
	if req == nil {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil OBSRequest",
		}
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ObsRequest{
			ObsRequest: req,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetObsResponse(), nil
}

// PlaySound plays an audio file (.wav or .mp3) through TownCrier's audio device and returns its duration in seconds.
func (h *Host) PlaySound(filePath string, volume float32, finishBeforeContinuing bool) (float64, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PlaySound{
			PlaySound: &pluginv1.PlaySoundRequest{
				FilePath:               filePath,
				Volume:                 volume,
				FinishBeforeContinuing: finishBeforeContinuing,
			},
		},
	})
	if err != nil {
		return 0, err
	}
	if ps := resp.GetPlaySound(); ps != nil {
		return ps.GetDurationSeconds(), nil
	}
	return 0, nil
}

// GroupOp queries or mutates TownCrier bot permission groups and user memberships.
func (h *Host) GroupOp(req *pluginv1.GroupRequest) (*pluginv1.GroupResponse, error) {
	if req == nil {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil GroupRequest",
		}
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GroupRequest{
			GroupRequest: req,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetGroupResponse(), nil
}

// ListVars enumerates or bulk-deletes global or user bot variables in TownCrier.
func (h *Host) ListVars(req *pluginv1.ListVarsRequest) ([]*pluginv1.VarItem, error) {
	if req == nil {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil ListVarsRequest",
		}
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ListVars{
			ListVars: req,
		},
	})
	if err != nil {
		return nil, err
	}
	if lv := resp.GetListVars(); lv != nil {
		return lv.GetItems(), nil
	}
	return nil, nil
}

// PlatformAction invokes a platform-native bot API operation (Twitch, YouTube, Kick) via TownCrier.
func (h *Host) PlatformAction(req *pluginv1.PlatformActionRequest) (*pluginv1.PlatformActionResponse, error) {
	if req == nil {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil PlatformActionRequest",
		}
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PlatformAction{
			PlatformAction: req,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetPlatformAction(), nil
}

// BotControl inspects or mutates bot actions, commands, cooldowns, timers, and execution queues.
func (h *Host) BotControl(req *pluginv1.BotControlRequest) (*pluginv1.BotControlResponse, error) {
	if req == nil {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "nil BotControlRequest",
		}
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_BotControl{
			BotControl: req,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetBotControl(), nil
}

// WSConnect opens an asynchronous host-managed WebSocket connection identified by connID.
// Lifecycle and incoming frame events arrive asynchronously via WSPlugin.OnWSEvent.
func (h *Host) WSConnect(connID, rawURL string, headers map[string]string, subprotocols ...string) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_WsConnect{
			WsConnect: &pluginv1.WSConnectRequest{
				ConnId:       connID,
				Url:          rawURL,
				Headers:      headers,
				Subprotocols: subprotocols,
			},
		},
	})
	return err
}

// WSSendText transmits a UTF-8 text WebSocket frame on the host-managed connection connID.
func (h *Host) WSSendText(connID, text string) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_WsSend{
			WsSend: &pluginv1.WSSendRequest{
				ConnId:   connID,
				Text:     text,
				IsBinary: false,
			},
		},
	})
	return err
}

// WSSendBinary transmits a binary WebSocket frame on the host-managed connection connID.
func (h *Host) WSSendBinary(connID string, data []byte) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_WsSend{
			WsSend: &pluginv1.WSSendRequest{
				ConnId:   connID,
				Binary:   data,
				IsBinary: true,
			},
		},
	})
	return err
}

// WSClose closes an active or connecting host-managed WebSocket connection identified by connID.
func (h *Host) WSClose(connID string, code int32, reason string) error {
	_, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_WsClose{
			WsClose: &pluginv1.WSCloseRequest{
				ConnId: connID,
				Code:   code,
				Reason: reason,
			},
		},
	})
	return err
}

// QueryEventLogs queries TownCrier's historical event log store (requires read_events permission).
func (h *Host) QueryEventLogs(req *pluginv1.QueryEventLogsRequest) (*pluginv1.QueryEventLogsResponse, error) {
	if req == nil {
		req = &pluginv1.QueryEventLogsRequest{}
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_QueryEventLogs{
			QueryEventLogs: req,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetQueryEventLogs(), nil
}

// ListSessions returns recent livestream sessions from TownCrier's event log store (requires read_events permission).
func (h *Host) ListSessions(limit uint32) (*pluginv1.ListSessionsResponse, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ListSessions{
			ListSessions: &pluginv1.ListSessionsRequest{Limit: limit},
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetListSessions(), nil
}

// SaveExportFile writes a file into TownCrier's plugin-scoped exports directory and returns the saved path.
func (h *Host) SaveExportFile(filename string, data []byte) (string, error) {
	return h.SaveExportFileToSetting(filename, data, "")
}

// SaveExportFileToSetting writes a file either to the user-configured SETTING_FIELD_TYPE_FILE path
// identified by targetSettingKey (fallback to exports directory when blank) and returns the saved path.
func (h *Host) SaveExportFileToSetting(filename string, data []byte, targetSettingKey string) (string, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename:         filename,
				Data:             data,
				TargetSettingKey: targetSettingKey,
			},
		},
	})
	if err != nil {
		return "", err
	}
	return resp.GetSaveExportFile().GetSavedPath(), nil
}

// GetOverlayTheme fetches TownCrier's resolved --tc-* global overlay theme CSS variables.
func (h *Host) GetOverlayTheme() (map[string]string, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetOverlayTheme{
			GetOverlayTheme: &pluginv1.GetOverlayThemeRequest{},
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetOverlayTheme().GetCssVars(), nil
}

// GetChatFilterConfig returns TownCrier's configured chat prefixes, bot command triggers, custom bots, and broadcaster accounts.
func (h *Host) GetChatFilterConfig() (*pluginv1.GetChatFilterConfigResponse, error) {
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetChatFilterConfig{
			GetChatFilterConfig: &pluginv1.GetChatFilterConfigRequest{},
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetChatFilterConfig(), nil
}

// LLMChat executes a chat completion through TownCrier's configured LLM host (remote worker or Ollama).
// Requires use_llm permission and llm.chat.v1 capability.
func (h *Host) LLMChat(req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
	if req == nil || len(req.GetMessages()) == 0 {
		return nil, &APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "LLMChat requires at least one message",
		}
	}
	resp, err := h.call(&pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_LlmChat{
			LlmChat: req,
		},
	})
	if err != nil {
		return nil, err
	}
	return resp.GetLlmChat(), nil
}

// ActionValueString constructs a string ActionValue.
func ActionValueString(v string) *pluginv1.ActionValue {
	return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: v}}
}

// ActionValueInt constructs an int64 ActionValue.
func ActionValueInt(v int64) *pluginv1.ActionValue {
	return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_IntVal{IntVal: v}}
}

// ActionValueFloat constructs a float64 ActionValue.
func ActionValueFloat(v float64) *pluginv1.ActionValue {
	return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_DoubleVal{DoubleVal: v}}
}

// ActionValueBool constructs a bool ActionValue.
func ActionValueBool(v bool) *pluginv1.ActionValue {
	return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_BoolVal{BoolVal: v}}
}

// ActionArgsFromMap converts a Go map[string]any into a protobuf ActionArgs message.
func ActionArgsFromMap(m map[string]any) *pluginv1.ActionArgs {
	out := &pluginv1.ActionArgs{Args: make(map[string]*pluginv1.ActionValue, len(m))}
	for k, v := range m {
		switch tv := v.(type) {
		case string:
			out.Args[k] = ActionValueString(tv)
		case int:
			out.Args[k] = ActionValueInt(int64(tv))
		case int64:
			out.Args[k] = ActionValueInt(tv)
		case int32:
			out.Args[k] = ActionValueInt(int64(tv))
		case float64:
			out.Args[k] = ActionValueFloat(tv)
		case float32:
			out.Args[k] = ActionValueFloat(float64(tv))
		case bool:
			out.Args[k] = ActionValueBool(tv)
		case *pluginv1.ActionValue:
			if tv != nil {
				out.Args[k] = tv
			}
		default:
			if tv != nil {
				out.Args[k] = ActionValueString(fmt.Sprint(tv))
			}
		}
	}
	return out
}

// ActionArgsToMap converts a protobuf ActionArgs message into a Go map[string]any.
func ActionArgsToMap(a *pluginv1.ActionArgs) map[string]any {
	if a == nil || len(a.GetArgs()) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(a.GetArgs()))
	for k, v := range a.GetArgs() {
		if v == nil {
			continue
		}
		switch tv := v.Kind.(type) {
		case *pluginv1.ActionValue_StringVal:
			out[k] = tv.StringVal
		case *pluginv1.ActionValue_IntVal:
			out[k] = tv.IntVal
		case *pluginv1.ActionValue_DoubleVal:
			out[k] = tv.DoubleVal
		case *pluginv1.ActionValue_BoolVal:
			out[k] = tv.BoolVal
		}
	}
	return out
}

// GetArgString reads a string argument from ActionArgs with fallback.
func GetArgString(a *pluginv1.ActionArgs, key, fallback string) string {
	if a == nil || a.Args == nil {
		return fallback
	}
	av := a.Args[key]
	if av == nil {
		return fallback
	}
	switch v := av.Kind.(type) {
	case *pluginv1.ActionValue_StringVal:
		return v.StringVal
	case *pluginv1.ActionValue_IntVal:
		return strconv.FormatInt(v.IntVal, 10)
	case *pluginv1.ActionValue_DoubleVal:
		return fmt.Sprintf("%g", v.DoubleVal)
	case *pluginv1.ActionValue_BoolVal:
		if v.BoolVal {
			return "true"
		}
		return "false"
	}
	return fallback
}

// EnsureActionArgs initializes args (and its map) if nil and returns it.
func EnsureActionArgs(a *pluginv1.ActionArgs) *pluginv1.ActionArgs {
	if a == nil {
		return &pluginv1.ActionArgs{Args: make(map[string]*pluginv1.ActionValue)}
	}
	if a.Args == nil {
		a.Args = make(map[string]*pluginv1.ActionValue)
	}
	return a
}

// SetArgString sets a string argument inside ActionArgs.
func SetArgString(a *pluginv1.ActionArgs, key, val string) *pluginv1.ActionArgs {
	a = EnsureActionArgs(a)
	a.Args[key] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: val}}
	return a
}

// SetArgInt sets an int64 argument inside ActionArgs.
func SetArgInt(a *pluginv1.ActionArgs, key string, val int64) *pluginv1.ActionArgs {
	a = EnsureActionArgs(a)
	a.Args[key] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_IntVal{IntVal: val}}
	return a
}

// SetArgFloat sets a float64 argument inside ActionArgs.
func SetArgFloat(a *pluginv1.ActionArgs, key string, val float64) *pluginv1.ActionArgs {
	a = EnsureActionArgs(a)
	a.Args[key] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_DoubleVal{DoubleVal: val}}
	return a
}

// SetArgBool sets a bool argument inside ActionArgs.
func SetArgBool(a *pluginv1.ActionArgs, key string, val bool) *pluginv1.ActionArgs {
	a = EnsureActionArgs(a)
	a.Args[key] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_BoolVal{BoolVal: val}}
	return a
}

// EnsureSettingsMap initializes m (and its map) if nil and returns it.
func EnsureSettingsMap(m *pluginv1.SettingsMap) *pluginv1.SettingsMap {
	if m == nil {
		return &pluginv1.SettingsMap{Values: make(map[string]*pluginv1.SettingValue)}
	}
	if m.Values == nil {
		m.Values = make(map[string]*pluginv1.SettingValue)
	}
	return m
}

// GetSettingString reads a string setting from m (handling string_val and info_val/link_val fallbacks).
func GetSettingString(m *pluginv1.SettingsMap, key, fallback string) string {
	if m == nil || m.Values == nil {
		return fallback
	}
	sv, ok := m.Values[key]
	if !ok || sv == nil {
		return fallback
	}
	switch v := sv.Kind.(type) {
	case *pluginv1.SettingValue_StringVal:
		return v.StringVal
	case *pluginv1.SettingValue_InfoVal:
		if v.InfoVal != nil {
			return v.InfoVal.GetText()
		}
	case *pluginv1.SettingValue_LinkVal:
		if v.LinkVal != nil {
			return v.LinkVal.GetUrl()
		}
	case *pluginv1.SettingValue_NumberVal:
		return fmt.Sprintf("%g", v.NumberVal)
	case *pluginv1.SettingValue_BoolVal:
		if v.BoolVal {
			return "true"
		}
		return "false"
	}
	return fallback
}

// GetSettingNumber reads a numeric setting from m, returning fallback when missing.
func GetSettingNumber(m *pluginv1.SettingsMap, key string, fallback float64) float64 {
	if m == nil || m.Values == nil {
		return fallback
	}
	sv, ok := m.Values[key]
	if !ok || sv == nil {
		return fallback
	}
	if v, ok := sv.Kind.(*pluginv1.SettingValue_NumberVal); ok {
		return v.NumberVal
	}
	return fallback
}

// GetSettingBool reads a boolean setting from m, returning fallback when missing.
func GetSettingBool(m *pluginv1.SettingsMap, key string, fallback bool) bool {
	if m == nil || m.Values == nil {
		return fallback
	}
	sv, ok := m.Values[key]
	if !ok || sv == nil {
		return fallback
	}
	if v, ok := sv.Kind.(*pluginv1.SettingValue_BoolVal); ok {
		return v.BoolVal
	}
	return fallback
}

// SetSettingString sets a string value in m, allocating m if nil.
func SetSettingString(m *pluginv1.SettingsMap, key, val string) *pluginv1.SettingsMap {
	m = EnsureSettingsMap(m)
	m.Values[key] = &pluginv1.SettingValue{
		Kind: &pluginv1.SettingValue_StringVal{StringVal: val},
	}
	return m
}

// SetSettingNumber sets a numeric value in m, allocating m if nil.
func SetSettingNumber(m *pluginv1.SettingsMap, key string, val float64) *pluginv1.SettingsMap {
	m = EnsureSettingsMap(m)
	m.Values[key] = &pluginv1.SettingValue{
		Kind: &pluginv1.SettingValue_NumberVal{NumberVal: val},
	}
	return m
}

// SetSettingBool sets a boolean value in m, allocating m if nil.
func SetSettingBool(m *pluginv1.SettingsMap, key string, val bool) *pluginv1.SettingsMap {
	m = EnsureSettingsMap(m)
	m.Values[key] = &pluginv1.SettingValue{
		Kind: &pluginv1.SettingValue_BoolVal{BoolVal: val},
	}
	return m
}

// SetSettingInfo sets a read-only info field value in m.
func SetSettingInfo(m *pluginv1.SettingsMap, key, text string, copyable bool) *pluginv1.SettingsMap {
	m = EnsureSettingsMap(m)
	m.Values[key] = &pluginv1.SettingValue{
		Kind: &pluginv1.SettingValue_InfoVal{
			InfoVal: &pluginv1.InfoValue{Text: text, Copyable: copyable},
		},
	}
	return m
}

// SetSettingLink sets a clickable link field value in m.
func SetSettingLink(m *pluginv1.SettingsMap, key, rawURL, label string) *pluginv1.SettingsMap {
	m = EnsureSettingsMap(m)
	m.Values[key] = &pluginv1.SettingValue{
		Kind: &pluginv1.SettingValue_LinkVal{
			LinkVal: &pluginv1.LinkValue{Url: rawURL, Label: label},
		},
	}
	return m
}

// SetSettingButton sets a button field's label and disabled state in m.
func SetSettingButton(m *pluginv1.SettingsMap, key, label string, disabled bool) *pluginv1.SettingsMap {
	m = EnsureSettingsMap(m)
	m.Values[key] = &pluginv1.SettingValue{
		Kind: &pluginv1.SettingValue_ButtonVal{
			ButtonVal: &pluginv1.ButtonValue{Label: label, Disabled: disabled},
		},
	}
	return m
}
