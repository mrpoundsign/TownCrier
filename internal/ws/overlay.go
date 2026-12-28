package ws

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// ChatOverlaySnapshot holds the resolved LiveLogPreset metadata, initial matching entries,
// and aggregated summary metrics for the OBS Chat Overlay Browser Source.
type ChatOverlaySnapshot struct {
	SessionID              int64                 `json:"session_id"`
	FadeSeconds            int                   `json:"fade_seconds"`
	Preset                 config.LiveLogPreset  `json:"preset"`
	ShowSummary            bool                  `json:"show_summary"`
	SummaryPosition        string                `json:"summary_position"`
	ScrollDirection        string                `json:"scroll_direction"`
	GroupMessages          bool                  `json:"group_messages"`
	ShowTikTokLikesCounter bool                  `json:"show_tiktok_likes_counter"`
	ShowTikTokLikesFeed    bool                  `json:"show_tiktok_likes_feed"`
	TikTokLikesMode        string                `json:"tiktok_likes_mode"`
	TikTokLikesTotal       int                   `json:"tiktok_likes_total"`
	TikTokLikesChannel     string                `json:"tiktok_likes_channel,omitempty"`
	ShowUserAvatars        bool                  `json:"show_user_avatars"`
	Scale                  int                   `json:"scale"`
	CustomCSS              string                `json:"custom_css,omitempty"`
	Entries                []eventlog.Entry      `json:"entries"`
	Summary                eventlog.QuerySummary `json:"summary"`
}

// OverlayStyleConfig holds the persisted visual style and custom CSS for OBS Browser Source overlays.
type OverlayStyleConfig struct {
	OverlayMode          string                     `json:"overlay_mode,omitempty"`
	TTSEnabled           bool                       `json:"tts_enabled"`
	ChatEnabled          bool                       `json:"chat_enabled"`
	SubtitlesEnabled     bool                       `json:"subtitles_enabled"`
	TargetLanguages      []string                   `json:"target_languages,omitempty"`
	TTSPosition          string                     `json:"tts_position"`
	ChatSummaryPosition  string                     `json:"chat_summary_position,omitempty"`
	ChatScrollDirection  string                     `json:"chat_scroll_direction,omitempty"`
	ChatGroupMessages    bool                       `json:"chat_group_messages,omitempty"`
	CustomCSS            string                     `json:"custom_css"`
	TTSCustomCSS         string                     `json:"tts_custom_css,omitempty"`
	ChatCustomCSS        string                     `json:"chat_custom_css,omitempty"`
	StyleJSON            string                     `json:"style_json,omitempty"`
	SubtitlesCustomCSS   string                     `json:"subtitles_custom_css,omitempty"`
	SubtitlesStyleJSON   string                     `json:"subtitles_style_json,omitempty"`
	SubtitlesPartialMode string                     `json:"subtitles_partial_mode,omitempty"`
	SubtitlesMaxLines    int                        `json:"subtitles_max_lines,omitempty"`
	OverlayRev           string                     `json:"overlay_rev,omitempty"`
	UnifiedWidth         int                        `json:"unified_width,omitempty"`
	UnifiedHeight        int                        `json:"unified_height,omitempty"`
	UnifiedLayoutJSON    string                     `json:"unified_layout_json,omitempty"`
	PluginWidgets        []PluginOverlayWidget      `json:"plugin_widgets,omitempty"`
	HostTheme            map[string]string          `json:"host_theme,omitempty"`
	Target               string                     `json:"target,omitempty"`
	PluginUUID           string                     `json:"plugin_uuid,omitempty"`
	WidgetID             string                     `json:"widget_id,omitempty"`
	PluginStyle          *config.PluginOverlayStyle `json:"plugin_style,omitempty"`
}

// OverlayStyleProvider is an optional interface implemented by Controller (such as app.Session)
// to get and persist custom overlay CSS and style settings in config.json.
type OverlayStyleProvider interface {
	GetOverlayStyle() OverlayStyleConfig
	SaveOverlayStyle(customCSS, styleJSON string) error
}

// UnifiedLayoutProvider is an optional interface implemented by Controller (such as app.Session)
// to persist the Unified OBS Canvas resolution and per-widget layout.
type UnifiedLayoutProvider interface {
	SaveUnifiedLayout(width, height int, layoutJSON string) error
}

// PluginOverlayEvent represents a custom JSON payload broadcast by a plugin to overlay subscribers.
type PluginOverlayEvent struct {
	PluginUUID string          `json:"plugin_uuid"`
	EventName  string          `json:"event_name"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

// TikTokLikesUpdate carries the live TikTok stream total like count for /api/overlay/stream subscribers.
type TikTokLikesUpdate struct {
	Channel string `json:"channel,omitempty"`
	Total   int    `json:"total"`
}

// TikTokLikeTickerEvent carries a compact single-slot bottom popup update for /api/overlay/stream subscribers.
type TikTokLikeTickerEvent struct {
	ID          string `json:"id,omitempty"`
	Platform    string `json:"platform,omitempty"`
	Channel     string `json:"channel,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	UserName    string `json:"user_name,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	UserColor   string `json:"user_color,omitempty"`
	Count       int    `json:"count,omitempty"`
	Text        string `json:"text,omitempty"`
}

// PluginReloadEvent notifies plugin overlay clients that their plugin instance restarted.
type PluginReloadEvent struct {
	PluginUUID string `json:"plugin_uuid"`
	Generation uint64 `json:"generation"`
}

// OverlayModerationEvent notifies connected OBS Chat Overlay clients to purge moderated messages from the DOM.
type OverlayModerationEvent struct {
	Action          string `json:"action"` // "delete_message", "ban_user", "clear_chat"
	Platform        string `json:"platform,omitempty"`
	SessionID       int64  `json:"session_id,omitempty"`
	SinceUnixMs     int64  `json:"since_unix_ms,omitempty"`
	UntilUnixMs     int64  `json:"until_unix_ms,omitempty"`
	TargetMessageID string `json:"target_message_id,omitempty"`
	TargetUserID    string `json:"target_user_id,omitempty"`
	TargetUserName  string `json:"target_user_name,omitempty"`
}

// OverlayStreamEvent represents a real-time Server-Sent Event pushed to /api/overlay/stream subscribers.
type OverlayStreamEvent struct {
	Kind             string                   `json:"kind"` // "append", "outcome", "update", "reload", "chat_reload", "moderation", "tiktok_likes", "tiktok_like_ticker", "plugin", "plugin_style", or "plugin_reloaded"
	SessionID        int64                    `json:"session_id,omitempty"`
	Force            bool                     `json:"force,omitempty"`
	Entry            *eventlog.Entry          `json:"entry,omitempty"`
	EventID          string                   `json:"event_id,omitempty"`
	Update           *eventlog.OutcomeUpdate  `json:"update,omitempty"`
	Content          *eventlog.ContentUpdate  `json:"content,omitempty"`
	Moderation       *OverlayModerationEvent  `json:"moderation,omitempty"`
	TikTokLikes      *TikTokLikesUpdate       `json:"tiktok_likes,omitempty"`
	TikTokLikeTicker *TikTokLikeTickerEvent   `json:"tiktok_like_ticker,omitempty"`
	Plugin           *PluginOverlayEvent      `json:"plugin,omitempty"`
	PluginStyle      *PluginOverlayStyleEvent `json:"plugin_style,omitempty"`
	PluginReload     *PluginReloadEvent       `json:"plugin_reload,omitempty"`
}

// OverlayProvider is an optional interface implemented by Controller (such as app.Session)
// to serve filtered live chat history and real-time event streams to OBS Browser Sources.
type OverlayProvider interface {
	QueryOverlayChat(ctx context.Context, presetID string, limit int) (*ChatOverlaySnapshot, error)
	SubscribeOverlayChat(presetID string, fn func(OverlayStreamEvent)) func()
}

// AvatarProvider is an optional interface implemented by Controller (such as app.Session)
// to lazily resolve and cache user profile image URLs for platforms like Twitch and Kick.
type AvatarProvider interface {
	ResolveUserAvatarURL(ctx context.Context, platform, channel, username string) string
}

// LocalAvatarProvider is an optional interface implemented by Controller (such as app.Session)
// to serve locally cached viewer avatar image bytes across all supported platforms.
type LocalAvatarProvider interface {
	ServeLocalAvatar(ctx context.Context, platform, channel, username, size string) (data []byte, contentType string, etag string, ok bool)
}

// etagMatches checks an HTTP If-None-Match header against etag, supporting "*",
// comma-separated lists, and weak ETag prefixes (W/"...").
func etagMatches(ifNoneMatch, etag string) bool {
	want := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	if want == "" {
		return false
	}
	for raw := range strings.SplitSeq(ifNoneMatch, ",") {
		cand := strings.TrimSpace(raw)
		if cand == "*" {
			return true
		}
		cand = strings.TrimPrefix(cand, "W/")
		if cand == want {
			return true
		}
	}
	return false
}

func (s *Server) handleOverlayTTS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.OverlayMode() != "individual" {
		http.Error(w, "Individual OBS Overlays are disabled in Unified mode", http.StatusNotFound)
		return
	}
	if !s.isTTSOverlayEnabled() {
		http.Error(w, "OBS Now-Speaking Overlay is disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	s.serveEmbeddedOverlayHTML(w, "tts.html")
}

func (s *Server) handleOverlayChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.OverlayMode() != "individual" {
		http.Error(w, "Individual OBS Overlays are disabled in Unified mode", http.StatusNotFound)
		return
	}
	if !s.isChatOverlayEnabled() {
		http.Error(w, "OBS Live Chat Overlay is disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	s.serveEmbeddedOverlayHTML(w, "chat.html")
}

func (s *Server) handleOverlayDesigner(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.IsOverlayDesignerEnabled() {
		http.Error(w, "Web Overlay Designer is disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	if !s.hasAnyOverlayEnabled() {
		http.Error(w, "OBS Overlays are disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	s.serveEmbeddedOverlayHTML(w, "designer.html")
}

func (s *Server) handleOverlayPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.hasAnyOverlayEnabled() {
		http.Error(w, "OBS Overlays are disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	target := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("target")))
	if target == "" || target == "unified" {
		if s.OverlayMode() != "unified" {
			http.Error(w, "Unified OBS Overlay Preview is disabled in Individual mode", http.StatusNotFound)
			return
		}
	} else {
		if s.OverlayMode() != "individual" {
			http.Error(w, "Individual OBS Overlay Previews are disabled in Unified mode", http.StatusNotFound)
			return
		}
	}
	s.serveEmbeddedOverlayHTML(w, "preview.html")
}

// ResolveHostThemeVars parses TownCrier's Obsidian Slate Designer StyleJSON and returns
// standardized --tc-* CSS custom properties for plugin widgets with supports_host_theme.
func ResolveHostThemeVars(styleJSON string) map[string]string {
	st := ParseChatTTSOverlayStyle(styleJSON)
	borderVal := "transparent"
	borderWidth := "0px"
	shadowVal := "none"
	if st.ShowCardBorders {
		borderVal = hexToRGBA(st.BorderColor, 65)
		borderWidth = "1px"
		shadowVal = "0 12px 32px rgba(0, 0, 0, 0.55)"
	}
	return map[string]string{
		"--tc-bg":           hexToRGBA(st.BgColor, st.BgOpacity),
		"--tc-bg-solid":     st.BgColor,
		"--tc-bg-opacity":   fmt.Sprintf("%.2f", st.BgOpacity/100.0),
		"--tc-border":       borderVal,
		"--tc-border-width": borderWidth,
		"--tc-shadow":       shadowVal,
		"--tc-accent":       st.NameColor,
		"--tc-text":         st.TextColor,
		"--tc-muted":        "#94A3B8",
		"--tc-radius":       fmt.Sprintf("%dpx", int(st.CardRadius)),
		"--tc-font-scale":   fmt.Sprintf("%.2f", st.FontScale/100.0),
	}
}

func (s *Server) resolvedHostTheme() map[string]string {
	var styleJSON string
	if styleProv, ok := s.ctrl.(OverlayStyleProvider); ok && styleProv != nil {
		styleJSON = styleProv.GetOverlayStyle().StyleJSON
	}
	return ResolveHostThemeVars(styleJSON)
}

func (s *Server) populateOverlayStyleMeta(cfg *OverlayStyleConfig, snap authSnapshot) {
	if cfg == nil {
		return
	}
	cfg.OverlayMode = s.OverlayMode()
	cfg.TTSEnabled = s.isTTSOverlayEnabled()
	cfg.ChatEnabled = s.isChatOverlayEnabled()
	cfg.SubtitlesEnabled = s.IsSubtitlesOverlayEnabled()
	if cfg.TTSPosition == "" {
		cfg.TTSPosition = "bottom"
	}
	cfg.ChatSummaryPosition = config.NormalizeChatOverlaySummaryPosition(cfg.ChatSummaryPosition)
	cfg.ChatScrollDirection = config.NormalizeChatOverlayScrollDirection(cfg.ChatScrollDirection)
	cfg.UnifiedWidth, cfg.UnifiedHeight = config.NormalizeUnifiedOverlaySize(cfg.UnifiedWidth, cfg.UnifiedHeight)
	globalStyle := ParseChatTTSOverlayStyle(cfg.StyleJSON)
	cfg.TTSCustomCSS = globalStyle.GenerateTTSCSS()
	cfg.ChatCustomCSS = globalStyle.GenerateChatCSS()
	if subStyleProv, ok := s.ctrl.(SubtitlesStyleProvider); ok && subStyleProv != nil {
		cfg.SubtitlesCustomCSS, cfg.SubtitlesStyleJSON = subStyleProv.GetSubtitlesOverlayStyle()
	}
	subStyle := ParseSubtitlesOverlayStyle(cfg.SubtitlesStyleJSON)
	if subStyle.UseGlobalTheme || strings.TrimSpace(cfg.SubtitlesCustomCSS) == "" {
		cfg.SubtitlesCustomCSS = subStyle.GenerateCSSWithTheme(globalStyle)
	}
	if subProv, ok := s.ctrl.(SubtitlesOverlayProvider); ok && subProv != nil {
		subSnap := subProv.SnapshotOverlaySubtitles()
		if len(subSnap.TargetLanguages) > 0 {
			cfg.TargetLanguages = subSnap.TargetLanguages
		}
		if subSnap.PartialMode != "" {
			cfg.SubtitlesPartialMode = subSnap.PartialMode
		}
		if subSnap.MaxLines != 0 {
			cfg.SubtitlesMaxLines = subSnap.MaxLines
		}
	}
	cfg.HostTheme = ResolveHostThemeVars(cfg.StyleJSON)
	cfg.OverlayRev = OverlayRevision()
	if pwProv, ok := s.ctrl.(PluginOverlayWidgetProvider); ok && pwProv != nil {
		cfg.PluginWidgets = pwProv.ListPluginOverlayWidgets()
		for i := range cfg.PluginWidgets {
			cfg.PluginWidgets[i].PluginToken = deriveEffectivePluginToken(snap.masterToken, snap.cookieKey, cfg.PluginWidgets[i].PluginUUID)
		}
	}
}

const maxOverlayStyleBodyBytes = 1 << 20 // 1 MiB

func (s *Server) handleAPIOverlayStyle(w http.ResponseWriter, r *http.Request) {
	if !s.hasAnyOverlayEnabled() {
		http.Error(w, "OBS Overlays are disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	snap := s.requestAuthSnapshot(r)
	styleProv, hasProv := s.ctrl.(OverlayStyleProvider)
	subStyleProv, hasSubProv := s.ctrl.(SubtitlesStyleProvider)
	layoutProv, hasLayoutProv := s.ctrl.(UnifiedLayoutProvider)
	pwProv, hasPWProv := s.ctrl.(PluginOverlayWidgetProvider)
	switch r.Method {
	case http.MethodGet:
		var cfg OverlayStyleConfig
		if hasProv && styleProv != nil {
			cfg = styleProv.GetOverlayStyle()
		}
		s.populateOverlayStyleMeta(&cfg, snap)
		if isAuthEpochInvalidated(snap.epochCh) {
			http.Error(w, "unauthorized: auth token changed", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(cfg)
	case http.MethodPost:
		if !s.canMutateOverlay() {
			http.Error(w, "overlay mutations require Web Overlay Designer or Control API to be enabled", http.StatusForbidden)
			return
		}
		if !hasMediaType(r, "application/json") {
			http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		var req OverlayStyleConfig
		if status, err := decodeLimitedJSON(w, r, maxOverlayStyleBodyBytes, &req); err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		if isAuthEpochInvalidated(snap.epochCh) {
			http.Error(w, "unauthorized: auth token changed", http.StatusUnauthorized)
			return
		}
		if !s.canMutateOverlay() {
			http.Error(w, "overlay mutations require Web Overlay Designer or Control API to be enabled", http.StatusForbidden)
			return
		}
		target := strings.ToLower(strings.TrimSpace(req.Target))
		switch target {
		case "subtitles":
			if hasSubProv && subStyleProv != nil {
				if err := subStyleProv.SaveSubtitlesOverlayStyle(req.SubtitlesCustomCSS, req.SubtitlesStyleJSON); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			} else if hasProv && styleProv != nil {
				if err := styleProv.SaveOverlayStyle(req.SubtitlesCustomCSS, req.SubtitlesStyleJSON); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
		case "unified":
			if hasLayoutProv && layoutProv != nil {
				if err := layoutProv.SaveUnifiedLayout(req.UnifiedWidth, req.UnifiedHeight, req.UnifiedLayoutJSON); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
		case "plugin_widget":
			if !hasPWProv || pwProv == nil {
				http.Error(w, "plugin overlay widget provider unavailable", http.StatusServiceUnavailable)
				return
			}
			pluginUUID := strings.TrimSpace(req.PluginUUID)
			widgetID := strings.TrimSpace(req.WidgetID)
			if pluginUUID == "" || widgetID == "" || req.PluginStyle == nil {
				http.Error(w, "plugin_uuid, widget_id, and plugin_style are required", http.StatusBadRequest)
				return
			}
			if err := pwProv.SavePluginOverlayStyle(pluginUUID, widgetID, *req.PluginStyle); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		default:
			if hasProv && styleProv != nil {
				if err := styleProv.SaveOverlayStyle(req.CustomCSS, req.StyleJSON); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
		}
		var out OverlayStyleConfig
		if hasProv && styleProv != nil {
			out = styleProv.GetOverlayStyle()
		} else {
			out = req
		}
		s.populateOverlayStyleMeta(&out, snap)
		if isAuthEpochInvalidated(snap.epochCh) {
			for i := range out.PluginWidgets {
				out.PluginWidgets[i].PluginToken = ""
			}
		}
		if target == "plugin_widget" && req.PluginStyle != nil {
			s.BroadcastPluginStyle(req.PluginUUID, req.WidgetID, *req.PluginStyle, out.HostTheme)
		} else {
			if target == "" || target == "chat_tts" {
				for _, pw := range out.PluginWidgets {
					if pw.SupportsHostTheme && pw.Style.UseHostTheme {
						s.BroadcastPluginStyle(pw.PluginUUID, pw.WidgetID, pw.Style, out.HostTheme)
					}
				}
			}
			s.BroadcastOverlayReload()
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(out)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAPIOverlayChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.isChatOverlayEnabled() {
		http.Error(w, "OBS Live Chat Overlay is disabled in TownCrier Settings", http.StatusNotFound)
		return
	}

	// There is exactly one /overlay/chat stream: it always follows the Live Log
	// preset assigned in Settings (ChatOverlayPresetID). URL preset overrides
	// are intentionally unsupported so the overlay can never silently diverge
	// from the configured view.
	summaryParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("summary")))
	summaryPosParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("summary_pos")))
	scrollParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scroll")))
	groupParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("group")))
	likesParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("likes")))
	likesFeedParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("likes_feed")))
	likesModeParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("likes_mode")))
	limit := 25
	if lStr := strings.TrimSpace(r.URL.Query().Get("limit")); lStr != "" {
		if parsed, err := strconv.Atoi(lStr); err == nil && parsed > 0 && parsed <= 100 {
			limit = parsed
		}
	}

	applyLayoutOverrides := func(snap *ChatOverlaySnapshot) {
		if snap == nil {
			return
		}
		snap.SummaryPosition = config.NormalizeChatOverlaySummaryPosition(snap.SummaryPosition)
		snap.ScrollDirection = config.NormalizeChatOverlayScrollDirection(snap.ScrollDirection)
		switch summaryPosParam {
		case config.SummaryPositionTop, config.SummaryPositionBottom:
			snap.SummaryPosition = summaryPosParam
		}
		switch scrollParam {
		case config.ScrollDirectionUp, config.ScrollDirectionDown:
			snap.ScrollDirection = scrollParam
		}
		switch groupParam {
		case "1", "true", "on", "yes":
			snap.GroupMessages = true
		case "0", "false", "off", "no":
			snap.GroupMessages = false
		}
	}

	prov, ok := s.ctrl.(OverlayProvider)
	if !ok || prov == nil {
		defPreset := config.DefaultLiveLogPresets()[0]
		defPreset.ShowSummary = false
		snap := &ChatOverlaySnapshot{
			Preset:          defPreset,
			ShowSummary:     false,
			SummaryPosition: config.SummaryPositionBottom,
			ScrollDirection: config.ScrollDirectionUp,
			TikTokLikesMode: config.TikTokLikesModeOff,
			Scale:           100,
			Entries:         []eventlog.Entry{},
		}
		applyLayoutOverrides(snap)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
		return
	}

	snap, err := prov.QueryOverlayChat(r.Context(), "", limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if snap != nil {
		switch summaryParam {
		case "1", "true", "on", "yes":
			snap.ShowSummary = true
			snap.Preset.ShowSummary = true
		case "0", "false", "off", "no":
			snap.ShowSummary = false
			snap.Preset.ShowSummary = false
		}
		switch likesParam {
		case "1", "true", "on", "yes":
			snap.ShowTikTokLikesCounter = true
		case "0", "false", "off", "no":
			snap.ShowTikTokLikesCounter = false
		}
		if strings.TrimSpace(snap.TikTokLikesMode) == "" {
			if snap.ShowTikTokLikesFeed {
				snap.TikTokLikesMode = config.TikTokLikesModeTicker
			} else {
				snap.TikTokLikesMode = config.TikTokLikesModeOff
			}
		} else {
			snap.TikTokLikesMode = config.NormalizeChatOverlayTikTokLikesMode(snap.TikTokLikesMode)
		}
		switch likesFeedParam {
		case "0", "false", "off", "no":
			snap.TikTokLikesMode = config.TikTokLikesModeOff
		case config.TikTokLikesModeTicker, "popup", "bottom", "compact":
			snap.TikTokLikesMode = config.TikTokLikesModeTicker
		case config.TikTokLikesModeFeed, "rows", "1", "true", "on", "yes":
			snap.TikTokLikesMode = config.TikTokLikesModeFeed
		}
		if likesModeParam != "" {
			snap.TikTokLikesMode = config.NormalizeChatOverlayTikTokLikesMode(likesModeParam)
		}
		snap.ShowTikTokLikesFeed = snap.TikTokLikesMode != config.TikTokLikesModeOff
		applyLayoutOverrides(snap)
		if styleProv, ok := s.ctrl.(OverlayStyleProvider); ok && styleProv != nil {
			st := styleProv.GetOverlayStyle()
			if strings.TrimSpace(st.StyleJSON) != "" {
				snap.CustomCSS = ParseChatTTSOverlayStyle(st.StyleJSON).GenerateChatCSS()
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(snap)
}

func (s *Server) handleAPIOverlayStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.isChatOverlayEnabled() {
		http.Error(w, "OBS Live Chat Overlay is disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	prov, hasProv := s.ctrl.(OverlayProvider)
	if !hasProv || prov == nil {
		http.Error(w, "overlay provider unavailable", http.StatusServiceUnavailable)
		return
	}

	// Single-stream overlay: always the Settings-assigned preset (see handleAPIOverlayChat).
	evCh := make(chan OverlayStreamEvent, 64)
	subID, sub := s.addChatOverlaySubscriber(evCh)
	defer s.removeOverlayStreamChan(subID)

	unsub := prov.SubscribeOverlayChat("", func(ev OverlayStreamEvent) {
		sub.sendChatEvent(ev)
	})
	defer unsub()

	stopCh := s.stopChan()
	authEpochCh := s.requestAuthEpochChan(r)
	select {
	case <-stopCh:
		return
	case <-authEpochCh:
		return
	default:
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprintf(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()

	ctx := r.Context()
	flushModReload := func() bool {
		if !s.isChatOverlayEnabled() {
			return false
		}
		needsReload, promoteFull, preserved := sub.consumePendingChatReload()
		if needsReload {
			reloadEv := OverlayStreamEvent{Kind: "chat_reload", Force: true}
			if promoteFull {
				reloadEv = OverlayStreamEvent{Kind: "reload"}
			}
			if raw, err := json.Marshal(reloadEv); err == nil {
				if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
					return false
				}
				flusher.Flush()
			}
		}
		for _, ev := range preserved {
			if raw, err := json.Marshal(ev); err == nil {
				if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
					return false
				}
				flusher.Flush()
			}
		}
		return true
	}
	for {
		select {
		case <-sub.modNotify:
			if !flushModReload() {
				return
			}
			continue
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			return
		case <-authEpochCh:
			return
		case <-keepAlive.C:
			if !s.isChatOverlayEnabled() {
				return
			}
			if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-sub.modNotify:
			if !flushModReload() {
				return
			}
		case ev := <-evCh:
			if !s.isChatOverlayEnabled() {
				return
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleAPIOverlayEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.hasAnyOverlayEnabled() {
		http.Error(w, "OBS Overlays are disabled in TownCrier Settings", http.StatusNotFound)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	evCh := make(chan OverlayStreamEvent, 64)
	subID := s.addOverlayStreamChan(evCh)
	defer s.removeOverlayStreamChan(subID)

	stopCh := s.stopChan()
	authEpochCh := s.requestAuthEpochChan(r)
	select {
	case <-stopCh:
		return
	case <-authEpochCh:
		return
	default:
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprintf(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			return
		case <-authEpochCh:
			return
		case <-keepAlive.C:
			if !s.hasAnyOverlayEnabled() {
				return
			}
			if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-evCh:
			if !s.hasAnyOverlayEnabled() {
				return
			}
			switch ev.Kind {
			case "reload":
				if _, err := fmt.Fprintf(w, "event: reload\ndata: {\"kind\":\"reload\"}\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case "plugin_style":
				if ev.PluginStyle != nil {
					if raw, err := json.Marshal(ev.PluginStyle); err == nil {
						if _, err := fmt.Fprintf(w, "event: plugin_style\ndata: %s\n\n", raw); err != nil {
							return
						}
						flusher.Flush()
					}
				}
			}
		}
	}
}

func (s *Server) handleAPIOverlayAvatar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.hasAnyOverlayEnabled() {
		http.Error(w, "OBS Overlays are disabled in TownCrier Settings", http.StatusNotFound)
		return
	}

	platform := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("platform")))
	username := strings.TrimSpace(r.URL.Query().Get("user"))
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	size := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("size")))
	if size != "thumb" {
		size = "full"
	}
	switch platform {
	case "twitch", "kick", "youtube", "tiktok":
	default:
		http.NotFound(w, r)
		return
	}
	if username == "" {
		http.NotFound(w, r)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	if localProv, ok := s.ctrl.(LocalAvatarProvider); ok && localProv != nil {
		data, contentType, etag, found := localProv.ServeLocalAvatar(ctx, platform, channel, username, size)
		if !found || len(data) == 0 {
			w.Header().Set("Cache-Control", "private, max-age=30")
			http.NotFound(w, r)
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
			if etagMatches(r.Header.Get("If-None-Match"), etag) {
				w.Header().Set("Cache-Control", "private, max-age=300")
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}

	if platform != "twitch" && platform != "kick" {
		http.NotFound(w, r)
		return
	}

	prov, ok := s.ctrl.(AvatarProvider)
	if !ok || prov == nil {
		w.Header().Set("Cache-Control", "public, max-age=300")
		http.NotFound(w, r)
		return
	}

	avatarURL := strings.TrimSpace(prov.ResolveUserAvatarURL(ctx, platform, channel, username))
	if !strings.HasPrefix(avatarURL, "https://") && !strings.HasPrefix(avatarURL, "http://") {
		w.Header().Set("Cache-Control", "public, max-age=300")
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.Redirect(w, r, avatarURL, http.StatusFound)
}
