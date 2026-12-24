package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/bots"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
)
// WSServer returns the local WebSocket and HTTP REST control server.
func (s *Session) WSServer() *ws.Server {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.wsServer
}

// SetOnVolumeChanged registers a callback invoked when master volume is updated via WebSocket/HTTP control.
func (s *Session) SetOnVolumeChanged(fn func(vol float32)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onVolumeChanged = fn
}

// SetOnOverlayLayoutChanged registers a callback invoked when an action updates Unified Overlay visibility.
func (s *Session) SetOnOverlayLayoutChanged(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onOverlayLayoutChanged = fn
}

// WebSocketAuthToken returns the shared WebSocket/HTTP auth token from OS Keyring,
// falling back to any legacy plaintext config.WebSocket.AuthToken value.
func (s *Session) WebSocketAuthToken() string {
	s.mu.RLock()
	sec := s.secrets
	var legacy string
	if s.cfg != nil {
		legacy = strings.TrimSpace(s.cfg.WebSocket.AuthToken)
	}
	s.mu.RUnlock()

	if sec != nil {
		if val, err := sec.Get(config.SecretWebSocketAuthToken); err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return legacy
}

// SetWebSocketAuthToken persists the WebSocket/HTTP auth token in OS Keyring (or deletes it when empty),
// clears any legacy plaintext config.WebSocket.AuthToken field, and updates the live server.
func (s *Session) SetWebSocketAuthToken(token string) error {
	trimmed := strings.TrimSpace(token)
	s.mu.RLock()
	sec := s.secrets
	srv := s.wsServer
	hasLegacy := s.cfg != nil && strings.TrimSpace(s.cfg.WebSocket.AuthToken) != ""
	s.mu.RUnlock()

	if sec != nil {
		if trimmed == "" {
			_ = sec.Delete(config.SecretWebSocketAuthToken)
		} else if err := sec.Set(config.SecretWebSocketAuthToken, trimmed); err != nil {
			return err
		}
	}
	if hasLegacy {
		_ = s.UpdateConfig(func(c *config.Config) {
			c.WebSocket.AuthToken = ""
		})
	}
	if srv != nil {
		srv.SetAuthToken(trimmed)
		if srv.IsRunning() {
			srv.BroadcastOverlayReload()
		}
	}
	return nil
}

func (s *Session) migrateLegacyWebSocketAuthToken() {
	s.mu.RLock()
	sec := s.secrets
	var legacy string
	if s.cfg != nil {
		legacy = strings.TrimSpace(s.cfg.WebSocket.AuthToken)
	}
	s.mu.RUnlock()

	if sec == nil || legacy == "" {
		return
	}
	existing, err := sec.Get(config.SecretWebSocketAuthToken)
	if err != nil || strings.TrimSpace(existing) == "" {
		if setErr := sec.Set(config.SecretWebSocketAuthToken, legacy); setErr != nil {
			log.Printf("[Session] Warning: failed to migrate WebSocket auth token to keyring: %v", setErr)
			return
		}
	}
	_ = s.UpdateConfig(func(c *config.Config) {
		c.WebSocket.AuthToken = ""
	})
}

func (s *Session) syncWSServer(cfg *config.Config) {
	if s.wsServer == nil || cfg == nil {
		return
	}
	controlOn, ttsOverlayOn, chatOverlayOn, anyOn := cfg.EffectiveWebSocketFeatures()
	if cfg.Bot.StreamerBot.ServerEnabled {
		anyOn = true
	}
	if s.pluginMgr != nil && s.pluginMgr.HasRunningOverlayWidgets() {
		anyOn = true
	}
	authToken := s.WebSocketAuthToken()
	s.wsServer.SetFeatures(controlOn, ttsOverlayOn, chatOverlayOn)
	s.wsServer.SetOverlayMode(cfg.WebSocket.OverlayMode)
	s.wsServer.SetSubtitlesOverlayEnabled(cfg.EffectiveSubtitlesOverlayEnabled())
	s.wsServer.SetOverlayDesignerEnabled(cfg.WebSocket.OverlayDesignerEnabled)
	s.wsServer.SetAuthToken(authToken)
	if !anyOn {
		if s.wsServer.IsRunning() {
			_ = s.wsServer.Stop()
		}
		return
	}

	host := ws.NormalizeHost(cfg.WebSocket.Host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	port := cfg.WebSocket.Port
	if port <= 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}
	if testing.Testing() && (cfg.WebSocket.Port == 0 || cfg.WebSocket.Port == config.DefaultWebSocketPort) {
		port = 0
	}
	if s.wsServer.IsRunning() {
		if s.wsServer.MatchesConfig(host, port) {
			s.wsServer.BroadcastOverlayReload()
			return
		}
		_ = s.wsServer.Stop()
	}
	if err := s.wsServer.Start(host, port, authToken); err != nil {
		log.Printf("[Session] Warning: failed to start WebSocket control server on %s: %v", ws.JoinHostPort(host, port), err)
	}
}

func (s *Session) wsBindState() (bindHost, prefOverlayHost string, port int, token string, loopbackBound bool) {
	cfg := s.ConfigSnapshot()
	bindHost = config.DefaultWebSocketHost
	port = config.DefaultWebSocketPort
	if cfg != nil {
		if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
			bindHost = h
		}
		prefOverlayHost = ws.NormalizeHost(cfg.WebSocket.OverlayHost)
		if cfg.WebSocket.Port > 0 && cfg.WebSocket.Port <= 65535 {
			port = cfg.WebSocket.Port
		}
	}
	token = s.WebSocketAuthToken()
	loopbackBound = true
	if s.wsServer != nil && s.wsServer.IsRunning() {
		if bh := s.wsServer.BindHost(); bh != "" {
			bindHost = bh
		}
		if p := s.wsServer.Port(); p > 0 {
			port = p
		}
		loopbackBound = s.wsServer.IsLoopbackBound()
	}
	return bindHost, prefOverlayHost, port, token, loopbackBound
}

// ReachableOverlayHostsWith returns reachable OBS overlay hosts using the supplied LAN interface list.
func (s *Session) ReachableOverlayHostsWith(ifaces []ws.NetworkInterface) []ws.OverlayHostOption {
	bindHost, _, _, _, loopbackBound := s.wsBindState()
	return ws.ReachableOverlayHosts(bindHost, loopbackBound, ifaces)
}

// ReachableOverlayHosts returns the ordered list of reachable hosts for OBS overlay URLs.
func (s *Session) ReachableOverlayHosts() []ws.OverlayHostOption {
	return s.ReachableOverlayHostsWith(ws.ListLANInterfaces())
}

// ResolveOverlayHostWith resolves the active OBS overlay host using the supplied LAN interface list.
func (s *Session) ResolveOverlayHostWith(ifaces []ws.NetworkInterface) ws.OverlayHostOption {
	bindHost, prefOverlayHost, _, _, loopbackBound := s.wsBindState()
	return ws.ResolveOverlayHost(bindHost, prefOverlayHost, loopbackBound, ifaces)
}

// ResolveOverlayHost resolves the active host option used for generated OBS overlay URLs.
func (s *Session) ResolveOverlayHost() ws.OverlayHostOption {
	return s.ResolveOverlayHostWith(ws.ListLANInterfaces())
}

func buildOverlayURL(host string, port int, token, path string, query map[string]string) string {
	u := &url.URL{
		Scheme: "http",
		Host:   ws.JoinHostPort(host, port),
		Path:   path,
	}
	vals := url.Values{}
	for k, v := range query {
		if strings.TrimSpace(v) != "" {
			vals.Set(k, v)
		}
	}
	if token != "" {
		vals.Set("token", token)
	}
	u.RawQuery = vals.Encode()
	return u.String()
}

// OverlayURL constructs an HTTP URL pointing to the local WebSocket/Overlay server for OBS Browser Sources,
// automatically appending any configured AuthToken and optional query parameters.
func (s *Session) OverlayURL(path string, query map[string]string) string {
	_, _, port, token, _ := s.wsBindState()
	opt := s.ResolveOverlayHost()
	return buildOverlayURL(opt.Host, port, token, path, query)
}

// LocalOverlayURL constructs an HTTP URL preferring 127.0.0.1 for local browser tools (e.g. Style Designer),
// falling back to OverlayURL if loopback is not bound.
func (s *Session) LocalOverlayURL(path string, query map[string]string) string {
	_, _, port, token, loopbackBound := s.wsBindState()
	if loopbackBound {
		return buildOverlayURL("127.0.0.1", port, token, path, query)
	}
	return s.OverlayURL(path, query)
}

func (s *Session) resolveOverlayPresetAndFilter(_ context.Context, presetID string, limit int) (config.LiveLogPreset, bool, eventlog.QueryFilter) {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	explicitPreset := strings.TrimSpace(presetID)
	targetPresetID := explicitPreset
	if targetPresetID == "" {
		targetPresetID = strings.TrimSpace(cfg.WebSocket.ChatOverlayPresetID)
	}
	preset := cfg.ResolveLiveLogPreset(targetPresetID)
	showSummary := cfg.WebSocket.ChatOverlayShowSummary
	if explicitPreset != "" && !strings.EqualFold(explicitPreset, strings.TrimSpace(cfg.WebSocket.ChatOverlayPresetID)) {
		showSummary = preset.ShowSummary
	}

	var sessionID int64
	var fromTime *time.Time
	if !strings.EqualFold(strings.TrimSpace(preset.SessionMode), "all") {
		sessionID = s.ActiveSessionID()
		if sessionID <= 0 && !s.startedAt.IsZero() {
			t := s.startedAt
			fromTime = &t
		}
	}
	var excluded []string
	if preset.HideBots {
		if s.bots != nil {
			excluded = s.bots.ExcludedUserNames(cfg)
		} else {
			excluded = bots.ExcludedUserNames(cfg)
		}
	}
	filter := eventlog.FilterFromPreset(preset, sessionID, excluded, limit)
	if fromTime != nil {
		filter.From = fromTime
	}
	return preset, showSummary, filter
}

// QueryOverlayChat implements ws.OverlayProvider, returning the initial filtered entries and summary for an OBS Chat Overlay.
func (s *Session) QueryOverlayChat(ctx context.Context, presetID string, limit int) (*ws.ChatOverlaySnapshot, error) {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	preset, showSummary, filter := s.resolveOverlayPresetAndFilter(ctx, presetID, limit)
	preset.ShowSummary = showSummary
	overlayStyle := ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON)
	scale := int(math.Round(overlayStyle.FontScale))

	likesMode := cfg.WebSocket.EffectiveChatOverlayTikTokLikesMode()
	snap := &ws.ChatOverlaySnapshot{
		SessionID:              filter.SessionID,
		FadeSeconds:            config.NormalizeChatOverlayFadeSeconds(cfg.WebSocket.ChatOverlayFadeSeconds),
		Preset:                 preset,
		ShowSummary:            showSummary,
		SummaryPosition:        config.NormalizeChatOverlaySummaryPosition(cfg.WebSocket.ChatOverlaySummaryPosition),
		ScrollDirection:        config.NormalizeChatOverlayScrollDirection(cfg.WebSocket.ChatOverlayScrollDirection),
		GroupMessages:          cfg.WebSocket.ChatOverlayGroupMessages,
		ShowTikTokLikesCounter: cfg.WebSocket.ChatOverlayShowTikTokLikesCounter,
		ShowTikTokLikesFeed:    likesMode != config.TikTokLikesModeOff,
		TikTokLikesMode:        likesMode,
		ShowUserAvatars:        overlayStyle.ShowUserAvatars,
		Scale:                  scale,
		CustomCSS:              cfg.WebSocket.OverlayCustomCSS,
		Entries:                []eventlog.Entry{},
	}
	if s.tiktokLikes != nil {
		snap.TikTokLikesChannel, snap.TikTokLikesTotal = s.tiktokLikes.Snapshot()
	}
	elog := s.EventLogger()
	if elog == nil {
		return snap, nil
	}
	res, err := elog.Query(ctx, filter)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if res.Entries != nil {
			snap.Entries = res.Entries
		}
		snap.Summary = res.Summary
	}
	return snap, nil
}

// GetOverlayStyle implements ws.OverlayStyleProvider, returning the saved OBS overlay style & custom CSS.
func (s *Session) GetOverlayStyle() ws.OverlayStyleConfig {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		return ws.OverlayStyleConfig{
			TTSPosition:         "bottom",
			ChatSummaryPosition: config.SummaryPositionBottom,
			ChatScrollDirection: config.ScrollDirectionUp,
			UnifiedWidth:        1920,
			UnifiedHeight:       1080,
		}
	}
	pos := strings.ToLower(strings.TrimSpace(cfg.WebSocket.TTSOverlayPosition))
	if pos != "top" {
		pos = "bottom"
	}
	uw, uh := config.NormalizeUnifiedOverlaySize(cfg.WebSocket.UnifiedOverlayWidth, cfg.WebSocket.UnifiedOverlayHeight)
	return ws.OverlayStyleConfig{
		CustomCSS:           cfg.WebSocket.OverlayCustomCSS,
		StyleJSON:           cfg.WebSocket.OverlayStyleJSON,
		TTSPosition:         pos,
		ChatSummaryPosition: config.NormalizeChatOverlaySummaryPosition(cfg.WebSocket.ChatOverlaySummaryPosition),
		ChatScrollDirection: config.NormalizeChatOverlayScrollDirection(cfg.WebSocket.ChatOverlayScrollDirection),
		ChatGroupMessages:   cfg.WebSocket.ChatOverlayGroupMessages,
		UnifiedWidth:        uw,
		UnifiedHeight:       uh,
		UnifiedLayoutJSON:   cfg.WebSocket.UnifiedLayoutJSON,
	}
}

// SaveOverlayStyle implements ws.OverlayStyleProvider, persisting custom CSS and visual designer state to config.json.
func (s *Session) SaveOverlayStyle(customCSS, styleJSON string) error {
	return s.UpdateConfig(func(c *config.Config) {
		c.WebSocket.OverlayCustomCSS = customCSS
		c.WebSocket.OverlayStyleJSON = styleJSON
	})
}

// SaveUnifiedLayout implements ws.UnifiedLayoutProvider, persisting the Unified OBS Canvas resolution and widget layout.
func (s *Session) SaveUnifiedLayout(width, height int, layoutJSON string) error {
	uw, uh := config.NormalizeUnifiedOverlaySize(width, height)
	return s.UpdateConfig(func(c *config.Config) {
		c.WebSocket.UnifiedOverlayWidth = uw
		c.WebSocket.UnifiedOverlayHeight = uh
		c.WebSocket.UnifiedLayoutJSON = layoutJSON
	})
}

func protoFieldTypeToDesignerType(ft pluginv1.SettingFieldType) string {
	switch ft {
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR:
		return "color"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER:
		return "number"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL:
		return "bool"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT:
		return "select"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_MULTILINE:
		return "multiline"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_INFO:
		return "info"
	default:
		return "text"
	}
}

func settingValueToAny(sv *pluginv1.SettingValue) any {
	if sv == nil {
		return nil
	}
	switch v := sv.Kind.(type) {
	case *pluginv1.SettingValue_StringVal:
		return v.StringVal
	case *pluginv1.SettingValue_NumberVal:
		return v.NumberVal
	case *pluginv1.SettingValue_BoolVal:
		return v.BoolVal
	case *pluginv1.SettingValue_InfoVal:
		if v.InfoVal != nil {
			return v.InfoVal.GetText()
		}
	case *pluginv1.SettingValue_LinkVal:
		if v.LinkVal != nil {
			return v.LinkVal.GetUrl()
		}
	}
	return nil
}

// ListPluginOverlayWidgets implements ws.PluginOverlayWidgetProvider, enumerating active plugin widgets for /overlay and /overlay/designer.
func (s *Session) ListPluginOverlayWidgets() []ws.PluginOverlayWidget {
	mgr := s.PluginManager()
	if mgr == nil {
		return nil
	}
	plugins := mgr.Plugins()
	var out []ws.PluginOverlayWidget
	for _, p := range plugins {
		if p.State != pluginhost.StatusRunning || len(p.OverlayWidgets) == 0 {
			continue
		}
		for _, wd := range p.OverlayWidgets {
			if wd == nil || strings.TrimSpace(wd.GetId()) == "" {
				continue
			}
			asset := strings.TrimSpace(strings.TrimPrefix(wd.GetEntryAsset(), "/"))
			if asset == "" {
				asset = "index.html"
			}
			defW := wd.GetDefaultW()
			if defW <= 0 {
				defW = 30
			}
			defH := wd.GetDefaultH()
			if defH <= 0 {
				defH = 20
			}
			minW := wd.GetMinW()
			if minW <= 0 {
				minW = 10
			}
			minW = min(100.0, minW)
			minH := wd.GetMinH()
			if minH <= 0 {
				minH = 8
			}
			minH = min(100.0, minH)
			defW = min(100.0, max(defW, minW))
			defH = min(100.0, max(defH, minH))
			schema := make([]ws.PluginOverlayWidgetField, 0, len(wd.GetStyleSchema()))
			for _, f := range wd.GetStyleSchema() {
				if f == nil || strings.TrimSpace(f.GetKey()) == "" {
					continue
				}
				opts := make([]ws.PluginOverlaySelectOption, 0, len(f.GetOptions()))
				for _, o := range f.GetOptions() {
					if o == nil {
						continue
					}
					opts = append(opts, ws.PluginOverlaySelectOption{
						Label: o.GetLabel(),
						Value: o.GetValue(),
					})
				}
				wf := ws.PluginOverlayWidgetField{
					Key:         f.GetKey(),
					Label:       f.GetLabel(),
					Type:        protoFieldTypeToDesignerType(f.GetType()),
					Section:     f.GetSection(),
					Default:     settingValueToAny(f.GetDefaultValue()),
					Placeholder: f.GetPlaceholder(),
					Help:        f.GetHelp(),
					Options:     opts,
				}
				if f.GetMinValue() != 0 || f.GetMaxValue() != 0 {
					minV := f.GetMinValue()
					maxV := f.GetMaxValue()
					wf.Min = &minV
					wf.Max = &maxV
				}
				if f.GetStep() > 0 {
					stepV := f.GetStep()
					wf.Step = &stepV
				}
				schema = append(schema, wf)
			}
			out = append(out, ws.PluginOverlayWidget{
				Key:               ws.PluginWidgetLayoutKey(p.UUID, wd.GetId()),
				PluginUUID:        p.UUID,
				PluginName:        p.Name,
				WidgetID:          wd.GetId(),
				Name:              wd.GetName(),
				Description:       wd.GetDescription(),
				IconName:          wd.GetIconName(),
				EntryAsset:        asset,
				DefaultX:          wd.GetDefaultX(),
				DefaultY:          wd.GetDefaultY(),
				DefaultW:          defW,
				DefaultH:          defH,
				MinW:              minW,
				MinH:              minH,
				DefaultVisible:    !wd.GetDefaultHidden(),
				SupportsHostTheme: wd.GetSupportsHostTheme(),
				AllowCustomCSS:    !wd.GetDisableCustomCss(),
				StyleSchema:       schema,
				Style:             s.GetPluginOverlayStyle(p.UUID, wd.GetId()),
			})
		}
	}
	return out
}

// GetPluginOverlayStyle implements ws.PluginOverlayWidgetProvider, reading saved OBS Designer style for one widget.
func (s *Session) GetPluginOverlayStyle(pluginUUID, widgetID string) config.PluginOverlayStyle {
	cfg := s.ConfigSnapshot()
	if cfg == nil || cfg.WebSocket.PluginOverlayStyles == nil {
		return config.PluginOverlayStyle{}
	}
	key := ws.PluginOverlayStyleStorageKey(pluginUUID, widgetID)
	st, ok := cfg.WebSocket.PluginOverlayStyles[key]
	if !ok {
		return config.PluginOverlayStyle{}
	}
	if st.Values != nil {
		st.Values = maps.Clone(st.Values)
	}
	return st
}

// SavePluginOverlayStyle implements ws.PluginOverlayWidgetProvider, persisting Designer style and notifying the plugin.
func (s *Session) SavePluginOverlayStyle(pluginUUID, widgetID string, style config.PluginOverlayStyle) error {
	cleanUUID := strings.TrimSpace(pluginUUID)
	cleanWidget := strings.TrimSpace(widgetID)
	if cleanUUID == "" || cleanWidget == "" {
		return errors.New("plugin UUID and widget ID are required")
	}
	stCopy := config.PluginOverlayStyle{
		CustomCSS:       style.CustomCSS,
		UseHostTheme:    style.UseHostTheme,
		HideCardBorders: style.HideCardBorders,
	}
	if style.Values != nil {
		stCopy.Values = maps.Clone(style.Values)
	}
	key := ws.PluginOverlayStyleStorageKey(cleanUUID, cleanWidget)
	if err := s.UpdateConfig(func(c *config.Config) {
		if c.WebSocket.PluginOverlayStyles == nil {
			c.WebSocket.PluginOverlayStyles = make(map[string]config.PluginOverlayStyle)
		}
		c.WebSocket.PluginOverlayStyles[key] = stCopy
	}); err != nil {
		return err
	}
	if s.pluginMgr != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.pluginMgr.NotifyOverlayStyleChanged(ctx, cleanUUID, cleanWidget, stCopy.Values, stCopy.CustomCSS, stCopy.UseHostTheme)
	}
	return nil
}

// SubscribeOverlayChat implements ws.OverlayProvider, streaming real-time filtered chat and outcome updates to an OBS Chat Overlay.
func (s *Session) SubscribeOverlayChat(presetID string, fn func(ws.OverlayStreamEvent)) func() {
	if fn == nil {
		return func() {}
	}
	unsubEphemeral := s.subscribeEphemeralOverlay(func(entry *eventlog.Entry, isTicker bool) {
		if entry == nil {
			return
		}
		cfg := s.ConfigSnapshot()
		if cfg == nil {
			return
		}
		mode := cfg.WebSocket.EffectiveChatOverlayTikTokLikesMode()
		if isTicker && mode != config.TikTokLikesModeTicker {
			return
		}
		if !isTicker && mode != config.TikTokLikesModeFeed {
			return
		}
		_, _, filter := s.resolveOverlayPresetAndFilter(context.Background(), presetID, 100)
		if filter.Platform != "" && !strings.EqualFold(filter.Platform, "all") && !strings.EqualFold(filter.Platform, entry.Platform) {
			return
		}
		switch strings.ToLower(strings.TrimSpace(filter.KindFilter)) {
		case "", "all", "alerts":
		default:
			return
		}
		if filter.OutcomeMode != "" && filter.OutcomeMode != eventlog.FilterOutcomeAll {
			return
		}
		if !eventlog.EntryMatchesFilter(*entry, filter) {
			return
		}
		if isTicker {
			fn(ws.OverlayStreamEvent{
				Kind: "tiktok_like_ticker",
				TikTokLikeTicker: &ws.TikTokLikeTickerEvent{
					ID:          entry.ID,
					Platform:    entry.Platform,
					Channel:     entry.Channel,
					UserID:      entry.UserID,
					UserName:    entry.UserName,
					DisplayName: entry.DisplayName,
					AvatarURL:   entry.AvatarURL,
					UserColor:   entry.UserColor,
					Count:       entry.Count,
					Text:        entry.RawText,
				},
			})
			return
		}
		fn(ws.OverlayStreamEvent{
			Kind:  string(eventlog.LiveUpdateAppend),
			Entry: entry.Clone(),
		})
	})

	elog := s.EventLogger()
	if elog == nil {
		return unsubEphemeral
	}
	unsubLog := elog.Subscribe(func(ev eventlog.LiveUpdate) {
		_, _, filter := s.resolveOverlayPresetAndFilter(context.Background(), presetID, 100)
		switch ev.Kind {
		case eventlog.LiveUpdateAppend:
			if ev.Entry == nil {
				return
			}
			if filter.SessionID > 0 && ev.Entry.SessionID > filter.SessionID {
				filter.SessionID = ev.Entry.SessionID
			}
			if !eventlog.EntryMatchesFilter(*ev.Entry, filter) {
				return
			}
			cp := ev.Entry.Clone()
			fn(ws.OverlayStreamEvent{
				Kind:  string(eventlog.LiveUpdateAppend),
				Entry: cp,
			})
		case eventlog.LiveUpdateOutcome:
			upd := ev.Update
			fn(ws.OverlayStreamEvent{
				Kind:    string(eventlog.LiveUpdateOutcome),
				EventID: ev.EventID,
				Update:  &upd,
			})
		case eventlog.LiveUpdateUpdate:
			if ev.Entry != nil {
				if filter.SessionID > 0 && ev.Entry.SessionID > filter.SessionID {
					filter.SessionID = ev.Entry.SessionID
				}
				if !eventlog.EntryMatchesFilter(*ev.Entry, filter) {
					return
				}
			} else {
				kf := strings.ToLower(strings.TrimSpace(filter.KindFilter))
				allowSnapshotlessSTT := kf == "stt" || (filter.ShowSTT && (kf == "" || kf == "all" || kf == "chat" || kf == "message"))
				if !allowSnapshotlessSTT {
					return
				}
			}
			upd := ev.Content
			fn(ws.OverlayStreamEvent{
				Kind:    string(eventlog.LiveUpdateUpdate),
				EventID: ev.EventID,
				Content: &upd,
			})
		}
	})
	return func() {
		unsubEphemeral()
		unsubLog()
	}
}

func (s *Session) subscribeEphemeralOverlay(fn func(*eventlog.Entry, bool)) func() {
	if fn == nil {
		return func() {}
	}
	id := s.ephemeralOverlaySeq.Add(1)
	s.ephemeralOverlayMu.Lock()
	if s.ephemeralOverlaySubs == nil {
		s.ephemeralOverlaySubs = make(map[uint64]func(*eventlog.Entry, bool))
	}
	s.ephemeralOverlaySubs[id] = fn
	s.ephemeralOverlayMu.Unlock()
	return func() {
		s.ephemeralOverlayMu.Lock()
		delete(s.ephemeralOverlaySubs, id)
		s.ephemeralOverlayMu.Unlock()
	}
}

func (s *Session) broadcastEphemeralOverlay(entry *eventlog.Entry, isTicker bool) {
	if entry == nil {
		return
	}
	cp := entry.Clone()
	if cp.SessionID <= 0 {
		cp.SessionID = s.ActiveSessionID()
	}
	s.ephemeralOverlayMu.Lock()
	if len(s.ephemeralOverlaySubs) == 0 {
		s.ephemeralOverlayMu.Unlock()
		return
	}
	subs := make([]func(*eventlog.Entry, bool), 0, len(s.ephemeralOverlaySubs))
	for _, fn := range s.ephemeralOverlaySubs {
		if fn != nil {
			subs = append(subs, fn)
		}
	}
	s.ephemeralOverlayMu.Unlock()
	for _, fn := range subs {
		fn(cp, isTicker)
	}
}

func (s *Session) broadcastEphemeralOverlayEntry(entry *eventlog.Entry) {
	s.broadcastEphemeralOverlay(entry, false)
}

func (s *Session) broadcastEphemeralOverlayTicker(entry *eventlog.Entry) {
	s.broadcastEphemeralOverlay(entry, true)
}

// ResolveUserAvatarURL implements ws.AvatarProvider, lazily resolving and caching Twitch/Kick user avatars.
func (s *Session) ResolveUserAvatarURL(ctx context.Context, platform, channel, username string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		if s.twitchConnector != nil {
			return s.twitchConnector.LookupAvatarURL(ctx, username)
		}
	case "kick":
		if s.kickConnector != nil {
			return s.kickConnector.LookupAvatarURL(ctx, channel, username)
		}
	}
	return ""
}

// SnapshotState implements ws.Controller, returning the current StateSnapshot for WebSocket/HTTP clients.
func (s *Session) SnapshotState() *controlv1.StateSnapshot {
	s.mu.RLock()
	var (
		ttsEnabled     bool
		outputMode     string
		idleTimeoutSec int
		cfgVol         float32
		defaultVoice   string
	)
	if s.cfg != nil {
		ttsEnabled = s.cfg.TTS.Enabled
		outputMode = s.cfg.TTS.OutputMode
		idleTimeoutSec = s.cfg.TTS.IdleTimeoutSeconds
		cfgVol = s.cfg.Audio.Volume
		defaultVoice = s.cfg.GlobalChatRules.DefaultVoice
	} else {
		def := config.DefaultConfig()
		ttsEnabled = def.TTS.Enabled
		outputMode = def.TTS.OutputMode
		idleTimeoutSec = def.TTS.IdleTimeoutSeconds
		cfgVol = def.Audio.Volume
		defaultVoice = def.GlobalChatRules.DefaultVoice
	}
	s.mu.RUnlock()

	idleDur := s.CurrentIdleDuration()
	q := s.Queue()
	var (
		paused     bool
		panicked   bool
		queueDepth int
		curText    string
	)
	if q != nil {
		paused = q.IsPaused()
		panicked = q.IsPanicked()
		queueDepth = q.Depth()
		if cur := q.CurrentItem(); cur != nil {
			curText = cur.Text
		}
	}
	vol := cfgVol
	if p := s.Player(); p != nil {
		vol = p.Volume()
	}
	timeoutSec := idleTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = config.DefaultIdleTimeoutSeconds
	}
	return &controlv1.StateSnapshot{
		TtsEnabled:         ttsEnabled,
		OutputMode:         ws.ModeToProto(outputMode),
		UserIdle:           s.IsUserIdle(),
		IdleSeconds:        int64(idleDur.Seconds()),
		IdleTimeoutSeconds: int32(timeoutSec),
		SpeakingActive:     s.IsTTSSpeakingActive(),
		Paused:             paused,
		Panicked:           panicked,
		QueueDepth:         int32(queueDepth),
		Volume:             vol,
		CurrentVoice:       defaultVoice,
		CurrentlySpeaking:  curText,
	}
}

// SetControlTTSMode implements ws.Controller, updating OutputMode and optionally IdleTimeoutSeconds.
func (s *Session) SetControlTTSMode(mode string, idleTimeoutSec *int32) error {
	norm := config.NormalizeTTSOutputMode(mode)
	return s.UpdateConfig(func(c *config.Config) {
		c.TTS.OutputMode = norm
		if idleTimeoutSec != nil && *idleTimeoutSec > 0 {
			c.TTS.IdleTimeoutSeconds = int(*idleTimeoutSec)
		}
	})
}

// CycleControlTTSMode implements ws.Controller, cycling OutputMode and returning the new mode.
func (s *Session) CycleControlTTSMode() string {
	return s.CycleTTSOutputMode()
}

// SpeakCustom implements ws.Controller, enqueuing a direct custom TTS command from WebSocket/HTTP.
func (s *Session) SpeakCustom(req ws.SpeakRequest) error {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return errors.New("speak text cannot be empty")
	}
	cfg := s.ConfigSnapshot()
	if cfg == nil || !cfg.TTS.Enabled {
		return errors.New("TTS is disabled")
	}
	q := s.Queue()
	if q == nil {
		return errors.New("speech queue unavailable")
	}

	voiceID := strings.TrimSpace(req.VoiceID)
	if voiceID == "" {
		voiceID = cfg.GlobalChatRules.DefaultVoice
	}
	speed := req.Speed
	if speed <= 0 {
		speed = cfg.GlobalChatRules.DefaultSpeed
		if speed <= 0 {
			speed = 1.0
		}
	}
	pitch := config.ClampPitchSemitones(req.Pitch)
	if !req.HasPitch && pitch == 0 {
		pitch = config.ClampPitchSemitones(cfg.GlobalChatRules.DefaultPitch)
	}
	user := strings.TrimSpace(req.Username)
	if user == "" {
		user = "RemoteControl"
	}

	ev := &chat.Event{
		ID:          fmt.Sprintf("ws-%d-%d", time.Now().UTC().UnixNano(), s.eventSeq.Add(1)),
		Platform:    "websocket",
		Kind:        chat.EventKindMessage,
		Timestamp:   time.Now().UTC(),
		UserName:    user,
		DisplayName: user,
		Text:        text,
	}

	if s.router != nil {
		s.router.ResetSpeaker()
	}
	return q.Enqueue(&queue.Item{
		ID:         ev.ID,
		Event:      ev,
		Text:       text,
		VoiceID:    voiceID,
		Speed:      speed,
		Pitch:      pitch,
		EnqueuedAt: time.Now(),
		Priority:   req.Priority,
		OutputID:   strings.TrimSpace(req.OutputID),
	})
}

// ExecutePanicAction implements ws.Controller, executing Toggle, Mute, or Clear panic actions.
func (s *Session) ExecutePanicAction(action controlv1.PanicAction) error {
	switch action {
	case controlv1.PanicAction_PANIC_ACTION_MUTE:
		s.Panic()
	case controlv1.PanicAction_PANIC_ACTION_CLEAR:
		s.ClearPanic()
	default:
		s.TogglePanic()
	}
	return nil
}

// ExecuteQueueAction implements ws.Controller, executing Pause, Resume, Skip, or Clear queue actions.
func (s *Session) ExecuteQueueAction(action controlv1.QueueAction) error {
	q := s.Queue()
	if q == nil {
		return errors.New("speech queue unavailable")
	}
	switch action {
	case controlv1.QueueAction_QUEUE_ACTION_PAUSE:
		q.Pause()
	case controlv1.QueueAction_QUEUE_ACTION_RESUME:
		q.Resume()
	case controlv1.QueueAction_QUEUE_ACTION_SKIP:
		if s.router != nil {
			s.router.ResetSpeaker()
		}
		q.Skip()
	case controlv1.QueueAction_QUEUE_ACTION_CLEAR:
		if s.router != nil {
			s.router.ResetSpeaker()
		}
		q.Clear()
	default:
		return errors.New("unsupported queue action")
	}
	return nil
}

func resolveUnifiedOverlayTarget(raw string, pluginWidgets []ws.PluginOverlayWidget) (key string, isCore bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "tts", "now_speaking", "now speaking":
		return "tts", true
	case "chat", "live_chat", "live chat":
		return "chat", true
	case "subtitles", "voice_subtitles", "voice subtitles", "cc":
		return "subtitles", true
	}
	for _, pw := range pluginWidgets {
		if strings.EqualFold(pw.Key, trimmed) {
			return pw.Key, false
		}
	}
	var matchedKey string
	matchCount := 0
	for _, pw := range pluginWidgets {
		if strings.EqualFold(pw.WidgetID, trimmed) || strings.EqualFold(pw.Name, trimmed) {
			matchedKey = pw.Key
			matchCount++
		}
	}
	if matchCount == 1 {
		return matchedKey, false
	}
	if strings.HasPrefix(lower, "plugin:") {
		return "plugin:" + trimmed[len("plugin:"):], false
	}
	return "", false
}

// IsOverlayObjectVisible reports whether a Unified OBS Overlay widget is currently visible.
func (s *Session) IsOverlayObjectVisible(target string) (bool, bool) {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	pluginWidgets := s.ListPluginOverlayWidgets()
	key, isCore := resolveUnifiedOverlayTarget(target, pluginWidgets)
	if key == "" {
		return false, false
	}
	layout := ws.ParseUnifiedLayout(cfg.WebSocket.UnifiedLayoutJSON, pluginWidgets)
	slot, ok := layout[key]
	if !ok {
		return false, false
	}
	if isCore {
		_, ttsOn, chatOn, _ := cfg.EffectiveWebSocketFeatures()
		subOn := cfg.EffectiveSubtitlesOverlayEnabled()
		switch key {
		case "tts":
			return ttsOn && slot.Visible, true
		case "chat":
			return chatOn && slot.Visible, true
		case "subtitles":
			return subOn && slot.Visible, true
		}
	}
	return slot.Visible, true
}

// SetOverlayObjectVisible shows, hides, or toggles a built-in or plugin widget on the Unified OBS Overlay,
// persisting the updated layout to config.json and broadcasting a live reload to connected overlays.
func (s *Session) SetOverlayObjectVisible(target, mode string) (bool, error) {
	normMode := strings.ToLower(strings.TrimSpace(mode))
	switch normMode {
	case "", "toggle":
		normMode = "toggle"
	case "show", "enable":
		normMode = "show"
	case "hide", "disable":
		normMode = "hide"
	default:
		return false, fmt.Errorf("unsupported overlay visibility mode %q", mode)
	}

	pluginWidgets := s.ListPluginOverlayWidgets()
	key, isCore := resolveUnifiedOverlayTarget(target, pluginWidgets)
	if key == "" {
		return false, fmt.Errorf("unknown unified overlay object %q", target)
	}

	// Fast-path check on current snapshot so no-ops and validation errors avoid ReloadConfig and config.json writes.
	if snap := s.ConfigSnapshot(); snap != nil {
		if preNext, preChanged, preErr := evalOverlayVisibilityChange(snap, key, isCore, target, normMode, pluginWidgets); preErr != nil {
			return false, preErr
		} else if !preChanged {
			return preNext, nil
		}
	}

	var opErr error
	var nextVisible bool
	var changed bool
	if err := s.UpdateConfig(func(c *config.Config) {
		nextVisible, changed, opErr = applyOverlayVisibilityChange(c, key, isCore, target, normMode, pluginWidgets)
	}); err != nil {
		return false, err
	}
	if opErr != nil {
		return false, opErr
	}
	if !s.IsRunning() {
		s.mu.RLock()
		srv := s.wsServer
		s.mu.RUnlock()
		if srv != nil && srv.IsRunning() {
			srv.BroadcastOverlayReload()
		}
	}
	if changed {
		s.mu.RLock()
		fn := s.onOverlayLayoutChanged
		s.mu.RUnlock()
		if fn != nil {
			fn()
		}
	}
	return nextVisible, nil
}

func evalOverlayVisibilityChange(cfg *config.Config, key string, isCore bool, target, normMode string, pluginWidgets []ws.PluginOverlayWidget) (bool, bool, error) {
	if cfg == nil {
		return false, false, errors.New("configuration unavailable")
	}
	return applyOverlayVisibilityChange(cfg.Clone(), key, isCore, target, normMode, pluginWidgets)
}

func applyOverlayVisibilityChange(c *config.Config, key string, isCore bool, target, normMode string, pluginWidgets []ws.PluginOverlayWidget) (nextVisible bool, changed bool, opErr error) {
	layout := ws.ParseUnifiedLayout(c.WebSocket.UnifiedLayoutJSON, pluginWidgets)
	slot, ok := layout[key]
	if !ok {
		return false, false, fmt.Errorf("unknown unified overlay object %q", target)
	}

	curVisible := slot.Visible
	if isCore {
		_, ttsOn, chatOn, _ := c.EffectiveWebSocketFeatures()
		subOn := c.EffectiveSubtitlesOverlayEnabled()
		switch key {
		case "tts":
			curVisible = ttsOn && slot.Visible
		case "chat":
			curVisible = chatOn && slot.Visible
		case "subtitles":
			curVisible = subOn && slot.Visible
		}
	}

	switch normMode {
	case "show":
		nextVisible = true
	case "hide":
		nextVisible = false
	default:
		nextVisible = !curVisible
	}

	if isCore && nextVisible {
		switch key {
		case "tts":
			if !c.TTS.Enabled {
				return false, false, errors.New("cannot show Now Speaking overlay object while Text-to-Speech is disabled")
			}
			if !c.WebSocket.TTSOverlayEnabled {
				c.WebSocket.TTSOverlayEnabled = true
				changed = true
			}
		case "chat":
			if !c.Logging.Enabled {
				return false, false, errors.New("cannot show Live Chat overlay object while Chat Logging is disabled")
			}
			if !c.WebSocket.ChatOverlayEnabled {
				c.WebSocket.ChatOverlayEnabled = true
				changed = true
			}
		case "subtitles":
			if !c.VoiceSubtitles.Enabled || !c.EffectiveVoiceDetectionEnabled() {
				return false, false, errors.New("cannot show Voice Subtitles overlay object while Voice Subtitles or Voice Detection are disabled")
			}
			if !c.WebSocket.SubtitlesOverlayEnabled {
				c.WebSocket.SubtitlesOverlayEnabled = true
				changed = true
			}
		}
	}

	if slot.Visible != nextVisible {
		slot.Visible = nextVisible
		layout[key] = slot
		c.WebSocket.UnifiedLayoutJSON = ws.MarshalUnifiedLayout(layout)
		changed = true
	}
	return nextVisible, changed, nil
}
