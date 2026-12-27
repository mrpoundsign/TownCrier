package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	// StreamerBotCSharpCapability is declared by the optional .NET 8 Roslyn C# sidecar plugin.
	StreamerBotCSharpCapability = pluginhost.StreamerBotCompatCapability
	// StreamerBotCSharpDefaultUUID is the default UUID for TownCrier-SBCompat.
	StreamerBotCSharpDefaultUUID = pluginhost.StreamerBotCompatUUID
)

type sessionSBBackend struct {
	s *Session
}

func (b sessionSBBackend) AppVersion() string {
	return "0.5.0-beta2"
}

func (b sessionSBBackend) InstanceID() string {
	return b.s.sbInstanceID
}

func (b sessionSBBackend) ListActions() []streamerbot.WSActionInfo {
	cfg := b.s.ConfigSnapshot()
	if cfg == nil {
		return nil
	}
	trigCounts := make(map[string]int, len(cfg.Bot.Actions))
	for _, c := range cfg.Bot.Commands {
		trigCounts[c.ActionID]++
	}
	for _, t := range cfg.Bot.Triggers {
		trigCounts[t.ActionID]++
	}
	for _, t := range cfg.Bot.Timers {
		trigCounts[t.ActionID]++
	}

	out := make([]streamerbot.WSActionInfo, 0, len(cfg.Bot.Actions))
	for _, a := range cfg.Bot.Actions {
		grp := strings.TrimSpace(a.Group)
		if grp == "" {
			grp = "None"
		}
		out = append(out, streamerbot.WSActionInfo{
			ID:             a.ID,
			Name:           a.Name,
			Enabled:        a.Enabled,
			Group:          grp,
			SubActionCount: len(a.SubActions),
			TriggerCount:   trigCounts[a.ID],
		})
	}
	return out
}

func (b sessionSBBackend) DoAction(actionID, actionName string, args map[string]string) error {
	target := strings.TrimSpace(actionID)
	if target == "" {
		target = strings.TrimSpace(actionName)
	}
	if target == "" {
		return errors.New("action id or name is required")
	}
	return b.s.RunExternalBotAction(target, args, false)
}

func (b sessionSBBackend) ListGlobals(persisted bool) []streamerbot.WSGlobalVar {
	if b.s.botEngine == nil || b.s.botEngine.Store() == nil {
		return nil
	}
	entries := b.s.botEngine.Store().ListGlobalVars(!persisted)
	out := make([]streamerbot.WSGlobalVar, 0, len(entries))
	for _, e := range entries {
		var lw time.Time
		if e.UpdatedAt > 0 {
			lw = time.Unix(e.UpdatedAt, 0).UTC()
		}
		out = append(out, streamerbot.WSGlobalVar{
			Name:      e.Key,
			Value:     parseTypedBotVarValue(e.Kind, e.Value),
			LastWrite: lw,
		})
	}
	return out
}

func (b sessionSBBackend) GetGlobal(name string, persisted bool) (streamerbot.WSGlobalVar, bool) {
	if b.s.botEngine == nil || b.s.botEngine.Store() == nil {
		return streamerbot.WSGlobalVar{}, false
	}
	e, ok := b.s.botEngine.Store().GetGlobalVar(name, !persisted)
	if !ok {
		return streamerbot.WSGlobalVar{}, false
	}
	var lw time.Time
	if e.UpdatedAt > 0 {
		lw = time.Unix(e.UpdatedAt, 0).UTC()
	}
	return streamerbot.WSGlobalVar{
		Name:      e.Key,
		Value:     parseTypedBotVarValue(e.Kind, e.Value),
		LastWrite: lw,
	}, true
}

func (b sessionSBBackend) ListUserGlobals(platform, variable string) []streamerbot.WSUserGlobalVar {
	if b.s.botEngine == nil || b.s.botEngine.Store() == nil {
		return nil
	}
	entries := b.s.botEngine.Store().ListUserVarsByKey(platform, variable)
	out := make([]streamerbot.WSUserGlobalVar, 0, len(entries))
	for _, e := range entries {
		var lw time.Time
		if e.UpdatedAt > 0 {
			lw = time.Unix(e.UpdatedAt, 0).UTC()
		}
		out = append(out, streamerbot.WSUserGlobalVar{
			Platform:  e.Platform,
			UserID:    e.UserID,
			UserLogin: e.UserID,
			UserName:  e.UserID,
			Name:      e.Key,
			Value:     parseTypedBotVarValue(e.Kind, e.Value),
			LastWrite: lw,
		})
	}
	return out
}

func (b sessionSBBackend) GetBroadcaster() streamerbot.WSBroadcasterInfo {
	connPlats := b.s.ConnectedOutboundChatPlatforms()
	connSet := make(map[string]bool, len(connPlats))
	for _, p := range connPlats {
		connSet[p] = true
	}

	plats := make(map[string]streamerbot.WSBroadcasterPlatform, 3)
	connected := make([]string, 0, 3)
	disconnected := make([]string, 0, 3)

	var botID, botLogin, botDisp string
	if b.s.twitchBotOAuth != nil && b.s.twitchBotOAuth.HasToken() {
		botID, botLogin, botDisp = b.s.twitchBotOAuth.StoredUser()
	}

	for _, plat := range []string{"twitch", "youtube", "kick"} {
		id, login, disp := b.s.LookupBotBroadcasterInfo(plat)
		isConn := connSet[plat]
		if isConn {
			connected = append(connected, plat)
		} else {
			disconnected = append(disconnected, plat)
		}
		if id == "" && login == "" && disp == "" && !isConn {
			continue
		}
		if disp == "" {
			disp = login
		}
		bp := streamerbot.WSBroadcasterPlatform{
			UserID:    id,
			UserLogin: login,
			UserName:  disp,
			Connected: isConn,
		}
		if plat == "twitch" {
			bp.BotUserID = botID
			bp.BotUserLogin = botLogin
			bp.BotUserName = botDisp
		}
		plats[plat] = bp
	}

	return streamerbot.WSBroadcasterInfo{
		Platforms:    plats,
		Connected:    connected,
		Disconnected: disconnected,
	}
}

func (b sessionSBBackend) ListCommands() []streamerbot.WSCommandInfo {
	cfg := b.s.ConfigSnapshot()
	if cfg == nil {
		return nil
	}
	out := make([]streamerbot.WSCommandInfo, 0, len(cfg.Bot.Commands))
	for _, c := range cfg.Bot.Commands {
		triggers := make([]string, 0, 1+len(c.Aliases))
		if strings.TrimSpace(c.Trigger) != "" {
			triggers = append(triggers, c.Trigger)
		}
		for _, a := range c.Aliases {
			if strings.TrimSpace(a) != "" {
				triggers = append(triggers, a)
			}
		}
		name := strings.TrimSpace(c.Name)
		if name == "" && len(triggers) > 0 {
			name = triggers[0]
		}
		out = append(out, streamerbot.WSCommandInfo{
			ID:            c.ID,
			Name:          name,
			Enabled:       c.Enabled,
			Group:         "",
			Commands:      triggers,
			CaseSensitive: c.CaseSensitive,
			Sources:       commandPlatformsBitmask(c.Platforms),
		})
	}
	return out
}

func (b sessionSBBackend) ListCodeTriggers() []streamerbot.WSCodeTriggerInfo {
	var out []streamerbot.WSCodeTriggerInfo
	seen := make(map[string]bool)
	if cfg := b.s.ConfigSnapshot(); cfg != nil {
		for _, tr := range cfg.Bot.Triggers {
			if !strings.EqualFold(strings.TrimSpace(tr.Source), "plugin_trigger") {
				continue
			}
			evName := strings.TrimSpace(tr.EventKind)
			if evName == "" || seen[strings.ToLower(evName)] {
				continue
			}
			seen[strings.ToLower(evName)] = true
			name := strings.TrimSpace(tr.Name)
			if name == "" {
				name = evName
			}
			out = append(out, streamerbot.WSCodeTriggerInfo{
				Name:      name,
				EventName: evName,
				Category:  "Custom",
			})
		}
	}
	if b.s.pluginMgr != nil {
		for _, p := range b.s.pluginMgr.Plugins() {
			for _, td := range p.Triggers {
				if td == nil {
					continue
				}
				evName := strings.TrimSpace(td.GetId())
				if evName == "" || seen[strings.ToLower(evName)] {
					continue
				}
				seen[strings.ToLower(evName)] = true
				cat := strings.TrimSpace(td.GetCategory())
				if cat == "" {
					cat = p.Name
				}
				name := strings.TrimSpace(td.GetName())
				if name == "" {
					name = evName
				}
				out = append(out, streamerbot.WSCodeTriggerInfo{
					Name:      name,
					EventName: evName,
					Category:  cat,
				})
			}
		}
	}
	return out
}

func (b sessionSBBackend) ExecuteCodeTrigger(triggerName string, args map[string]string) error {
	clean := strings.TrimSpace(triggerName)
	if clean == "" {
		return errors.New("triggerName is required")
	}
	if b.s.botEngine == nil {
		return errors.New("bot engine unavailable")
	}
	b.s.botEngine.OnPluginTrigger(clean, args)
	return nil
}

func commandPlatformsBitmask(platforms []string) int {
	if len(platforms) == 0 {
		return 0
	}
	var mask int
	for _, p := range platforms {
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "twitch":
			mask |= 1
		case "youtube":
			mask |= 2
		case "kick":
			mask |= 8
		}
	}
	return mask
}

func parseTypedBotVarValue(kind, val string) any {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "int", "integer":
		if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
			return n
		}
	case "float", "double", "number":
		if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			return f
		}
	case "bool", "boolean":
		if b, err := strconv.ParseBool(strings.TrimSpace(val)); err == nil {
			return b
		}
	case "list", "array":
		return slices.Clone(config.ParseBotList(val))
	}
	return val
}

func (s *Session) initStreamerBotCompat() {
	var idBuf [8]byte
	_, _ = rand.Read(idBuf[:])
	s.sbInstanceID = "towncrier-" + hex.EncodeToString(idBuf[:])

	s.sbServer = streamerbot.NewWSServer(sessionSBBackend{s: s})
	s.sbBridge = streamerbot.NewWSBridge(
		s.handleStreamerBotBridgeEvent,
		func(st streamerbot.BridgeStatus) {
			s.sbBridgeStatusMu.Lock()
			fn := s.onSBBridgeStatus
			s.sbBridgeStatusMu.Unlock()
			if fn != nil {
				fn(st)
			}
		},
	)
}

func (s *Session) handleStreamerBotBridgeEvent(ev streamerbot.BridgeEvent) {
	cfg := s.Config()
	if cfg == nil || !cfg.Bot.Enabled || !cfg.Bot.StreamerBot.BridgeForwardEvents || s.botEngine == nil {
		return
	}
	args := make(map[string]string, len(ev.Data)+3)
	args["sbSource"] = ev.Source
	args["sbEventType"] = ev.Type
	if ev.TimeStamp != "" {
		args["sbTimeStamp"] = ev.TimeStamp
	}
	for k, v := range ev.Data {
		if v == nil {
			continue
		}
		switch tv := v.(type) {
		case string:
			args[k] = tv
		default:
			args[k] = fmt.Sprint(tv)
		}
	}
	if u, ok := ev.Data["user"].(map[string]any); ok {
		if dn, ok := u["displayName"].(string); ok && dn != "" {
			args["displayName"] = dn
		}
		if nm, ok := u["name"].(string); ok && nm != "" {
			args["user"] = nm
		}
		if id, ok := u["id"].(string); ok && id != "" {
			args["userId"] = id
		}
	}
	trigID := strings.TrimSpace("streamerbot." + ev.Source + "." + ev.Type)
	s.botEngine.OnPluginTrigger(trigID, args)
}

// SyncStreamerBotCompat reconciles the inbound Streamer.bot WS listener and outbound bridge
// against the current saved configuration and keyring secrets without mutating config.
func (s *Session) SyncStreamerBotCompat() {
	s.syncStreamerBotCompat(s.ConfigSnapshot())
}

func (s *Session) syncStreamerBotCompat(cfg *config.Config) {
	if cfg == nil {
		return
	}
	sb := cfg.Bot.StreamerBot
	if s.sbServer != nil {
		s.sbServer.SetDebug(sb.DebugLogging)
		s.sbServer.SetPassword(s.StreamerBotServerPassword())
		s.sbServer.SetSharedEnabled(sb.ServerEnabled)
		if sb.DedicatedListener {
			if !s.ephemeralDefaultPorts || sb.ServerPort != config.DefaultStreamerBotPort {
				if err := s.sbServer.StartDedicated(sb.ServerHost, sb.ServerPort); err != nil {
					log.Printf("[Session] Warning: Streamer.bot dedicated WS listener failed on %s:%d: %v", sb.ServerHost, sb.ServerPort, err)
				}
			}
		} else {
			_ = s.sbServer.StopDedicated()
		}
	}

	if s.sbBridge == nil {
		return
	}
	pw := s.StreamerBotBridgePassword()
	bridgeKey := fmt.Sprintf("%t|%t|%s:%d%s|%t|%s",
		sb.BridgeEnabled, sb.BridgeAutoReconnect, sb.BridgeHost, sb.BridgePort, sb.BridgeEndpoint, sb.BridgeForwardEvents, pw)

	s.sbBridgeStatusMu.Lock()
	prevKey := s.lastSBBridgeKey
	s.lastSBBridgeKey = bridgeKey
	s.sbBridgeStatusMu.Unlock()

	if !sb.BridgeEnabled {
		if s.sbBridge.Status().State != streamerbot.BridgeDisconnected {
			_ = s.sbBridge.Disconnect()
		}
		return
	}
	if s.disableAutoNetworkProbes {
		return
	}
	if bridgeKey != prevKey || s.sbBridge.Status().State == streamerbot.BridgeDisconnected {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.sbBridge.Connect(ctx, sb.BridgeHost, sb.BridgePort, sb.BridgeEndpoint, pw, sb.BridgeAutoReconnect, sb.BridgeForwardEvents)
		}()
	}
}

func (s *Session) stopStreamerBotCompat() {
	if s.sbServer != nil {
		_ = s.sbServer.StopDedicated()
	}
	if s.sbBridge != nil {
		_ = s.sbBridge.Disconnect()
	}
}

func (s *Session) closeStreamerBotCompat() {
	if s.sbServer != nil {
		_ = s.sbServer.Close()
	}
	if s.sbBridge != nil {
		_ = s.sbBridge.Close()
	}
}

func (s *Session) broadcastStreamerBotCustomEvent(eventName, jsonPayload string) {
	if s.sbServer != nil && s.sbServer.IsActive() {
		s.sbServer.BroadcastCustomEvent(eventName, jsonPayload)
	}
}

// StreamerBotServer returns the inbound Streamer.bot WebSocket compatibility server.
func (s *Session) StreamerBotServer() *streamerbot.WSServer {
	return s.sbServer
}

// StreamerBotBridge returns the outbound Streamer.bot WebSocket bridge client.
func (s *Session) StreamerBotBridge() *streamerbot.WSBridge {
	return s.sbBridge
}

// SetOnStreamerBotBridgeStatus registers a listener invoked when the outbound bridge status changes.
func (s *Session) SetOnStreamerBotBridgeStatus(fn func(streamerbot.BridgeStatus)) {
	s.sbBridgeStatusMu.Lock()
	s.onSBBridgeStatus = fn
	s.sbBridgeStatusMu.Unlock()
}

// ConnectStreamerBotBridge manually connects the outbound Streamer.bot bridge using current settings.
func (s *Session) ConnectStreamerBotBridge(ctx context.Context) error {
	if s.sbBridge == nil {
		return errors.New("streamer.bot bridge unavailable")
	}
	cfg := s.Config()
	if cfg == nil {
		return errors.New("configuration unavailable")
	}
	sb := cfg.Bot.StreamerBot
	return s.sbBridge.Connect(ctx, sb.BridgeHost, sb.BridgePort, sb.BridgeEndpoint, s.StreamerBotBridgePassword(), sb.BridgeAutoReconnect, sb.BridgeForwardEvents)
}

// DisconnectStreamerBotBridge disconnects the outbound Streamer.bot bridge.
func (s *Session) DisconnectStreamerBotBridge() error {
	if s.sbBridge == nil {
		return nil
	}
	return s.sbBridge.Disconnect()
}

// TestStreamerBotBridge performs a one-shot connection check against a Streamer.bot WS server
// without altering the active bridge connection.
func (s *Session) TestStreamerBotBridge(ctx context.Context, host string, port int, endpoint, password string) (streamerbot.BridgeStatus, error) {
	probe := streamerbot.NewWSBridge(nil, nil)
	defer func() { _ = probe.Close() }()
	if err := probe.Connect(ctx, host, port, endpoint, password, false, false); err != nil {
		return probe.Status(), err
	}
	return probe.Status(), nil
}

// StreamerBotServerPassword retrieves the optional inbound Streamer.bot WS password from the OS keyring.
func (s *Session) StreamerBotServerPassword() string {
	if s.secrets == nil {
		return ""
	}
	pw, _ := s.secrets.Get(config.SecretStreamerBotServerPassword)
	return pw
}

// SetStreamerBotServerPassword stores (or deletes when empty) the inbound Streamer.bot WS password in the OS keyring.
func (s *Session) SetStreamerBotServerPassword(pw string) error {
	if s.secrets == nil {
		return errors.New("secret store unavailable")
	}
	if pw == "" {
		err := s.secrets.Delete(config.SecretStreamerBotServerPassword)
		if s.sbServer != nil {
			s.sbServer.SetPassword("")
		}
		return err
	}
	if err := s.secrets.Set(config.SecretStreamerBotServerPassword, pw); err != nil {
		return err
	}
	if s.sbServer != nil {
		s.sbServer.SetPassword(pw)
	}
	return nil
}

// StreamerBotBridgePassword retrieves the optional outbound Streamer.bot WS bridge password from the OS keyring.
func (s *Session) StreamerBotBridgePassword() string {
	if s.secrets == nil {
		return ""
	}
	pw, _ := s.secrets.Get(config.SecretStreamerBotBridgePassword)
	return pw
}

// SetStreamerBotBridgePassword stores (or deletes when empty) the outbound Streamer.bot WS bridge password.
func (s *Session) SetStreamerBotBridgePassword(pw string) error {
	if s.secrets == nil {
		return errors.New("secret store unavailable")
	}
	if pw == "" {
		return s.secrets.Delete(config.SecretStreamerBotBridgePassword)
	}
	return s.secrets.Set(config.SecretStreamerBotBridgePassword, pw)
}

// CSharpSidecarPluginUUID returns the UUID of the running Streamer.bot C# sidecar plugin, if any.
func (s *Session) CSharpSidecarPluginUUID() string {
	if s == nil || s.pluginMgr == nil {
		return ""
	}
	uuid, ok := s.pluginMgr.FindRunningPluginByCapability(StreamerBotCSharpCapability)
	if !ok {
		return ""
	}
	return uuid
}

// CSharpSidecarStatus returns the discovered status of the Streamer.bot C# sidecar plugin, if installed.
func (s *Session) CSharpSidecarStatus() (pluginhost.PluginStatus, bool) {
	if s == nil || s.pluginMgr == nil {
		return pluginhost.PluginStatus{}, false
	}
	return s.pluginMgr.FindPluginByCapability(StreamerBotCSharpCapability)
}

// CompileCSharpScript asks the running Streamer.bot C# sidecar plugin to compile scriptID and verify Roslyn diagnostics.
func (s *Session) CompileCSharpScript(ctx context.Context, scriptID string) error {
	if s == nil {
		return errors.New("plugin manager unavailable")
	}
	cfg := s.Config()
	if cfg == nil {
		return errors.New("configuration unavailable")
	}
	cleanID := strings.TrimSpace(scriptID)
	var found *config.BotCSharpScriptDef
	for i := range cfg.Bot.CSharpScripts {
		if cfg.Bot.CSharpScripts[i].ID == cleanID {
			found = &cfg.Bot.CSharpScripts[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("c# script %q not found in bot config", cleanID)
	}
	return s.CompileCSharpSource(ctx, *found)
}

// CompileCSharpSource asks the running Streamer.bot C# sidecar plugin to compile an unsaved or saved C# script definition.
func (s *Session) CompileCSharpSource(ctx context.Context, script config.BotCSharpScriptDef) error {
	if s == nil || s.pluginMgr == nil {
		return errors.New("plugin manager unavailable")
	}
	uuid := s.CSharpSidecarPluginUUID()
	if uuid == "" {
		return errors.New("c# sidecar plugin is not running")
	}
	refsJSON := "[]"
	if len(script.References) > 0 {
		if b, err := json.Marshal(script.References); err == nil {
			refsJSON = string(b)
		}
	}
	pbArgs := &pluginv1.ActionArgs{
		Args: map[string]*pluginv1.ActionValue{
			"script_id":        {Kind: &pluginv1.ActionValue_StringVal{StringVal: script.ID}},
			"script_name":      {Kind: &pluginv1.ActionValue_StringVal{StringVal: script.Name}},
			"__tc_script_id":   {Kind: &pluginv1.ActionValue_StringVal{StringVal: script.ID}},
			"__tc_script_name": {Kind: &pluginv1.ActionValue_StringVal{StringVal: script.Name}},
			"__tc_script_code": {Kind: &pluginv1.ActionValue_StringVal{StringVal: script.Code}},
			"__tc_script_refs": {Kind: &pluginv1.ActionValue_StringVal{StringVal: refsJSON}},
		},
	}
	_, _, err := s.pluginMgr.RunPluginAction(ctx, uuid, "compile_csharp_script", pbArgs)
	return err
}

// isTikTokOutboundChatReady reports whether TikTok outbound chat via TikFinity is enabled
// and at least one Streamer.bot WebSocket client is connected to receive messages.
func (s *Session) isTikTokOutboundChatReady() bool {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		return false
	}
	ttCfg, ok := cfg.Platforms["tiktok"]
	if !ok || !ttCfg.TikFinityOutboundEnabled {
		return false
	}
	return s.sbServer != nil && s.sbServer.IsActive() && s.sbServer.ClientCount() > 0
}

// TikFinityBridgeStatus returns the current TikTok outbound bridge state, whether TownCrier's
// Streamer.bot WebSocket server is active, the connected client count, and the dedicated WS address.
func (s *Session) TikFinityBridgeStatus() (enabled bool, sbActive bool, clientCount int, dedicatedAddr string) {
	cfg := s.ConfigSnapshot()
	if cfg != nil {
		if ttCfg, ok := cfg.Platforms["tiktok"]; ok {
			enabled = ttCfg.TikFinityOutboundEnabled
		}
		sb := cfg.Bot.StreamerBot
		host := strings.TrimSpace(sb.ServerHost)
		if host == "" {
			host = config.DefaultStreamerBotHost
		}
		port := sb.ServerPort
		if port <= 0 {
			port = config.DefaultStreamerBotPort
		}
		dedicatedAddr = fmt.Sprintf("ws://%s:%d/", host, port)
	}
	if s.sbServer != nil {
		sbActive = s.sbServer.IsActive()
		clientCount = s.sbServer.ClientCount()
	}
	return enabled, sbActive, clientCount, dedicatedAddr
}

func (s *Session) sendTikTokChatViaTikFinity(_ context.Context, text string) error {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		return errors.New("configuration unavailable")
	}
	ttCfg := cfg.Platforms["tiktok"]
	if !ttCfg.TikFinityOutboundEnabled {
		return errors.New("tiktok outbound chat via TikFinity is disabled (enable it on the TikTok tab)")
	}
	if s.sbServer == nil || !s.sbServer.IsActive() {
		return errors.New("streamer.bot WebSocket server is not running (enable it in Bot → SB Compat or on the TikTok tab)")
	}
	if s.sbServer.ClientCount() == 0 {
		return errors.New("no Streamer.bot WebSocket clients connected (connect TikFinity → Setup → Streamer.bot Connection)")
	}
	raw, err := json.Marshal(map[string]any{
		"action": "sendChatbotMessage",
		"args": map[string]string{
			"message": text,
		},
	})
	if err != nil {
		return fmt.Errorf("marshal tikfinity payload: %w", err)
	}
	s.sbServer.BroadcastCustomEvent("sendChatbotMessage", string(raw))
	return nil
}
