package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	CurrentVersion   = 2
	maxConfigBackups = 5

	DefaultWindowWidth  = 1200
	DefaultWindowHeight = 820
	MinWindowWidth      = 800
	MinWindowHeight     = 600
	MaxWindowWidth      = 7680
	MaxWindowHeight     = 4320

	// MinPitchSemitones is the minimum supported TTS pitch offset (-1 octave).
	MinPitchSemitones float32 = -12.0
	// MaxPitchSemitones is the maximum supported TTS pitch offset (+1 octave).
	MaxPitchSemitones float32 = 12.0
)

// ClampPitchSemitones clamps a TTS pitch shift in semitones to [-12.0, +12.0],
// sanitizing NaN/Inf to 0 and snapping near-zero values (< 0.05 st) to 0.
func ClampPitchSemitones(st float32) float32 {
	if math.IsNaN(float64(st)) || math.IsInf(float64(st), 0) {
		return 0
	}
	if st < MinPitchSemitones {
		return MinPitchSemitones
	}
	if st > MaxPitchSemitones {
		return MaxPitchSemitones
	}
	if st > -0.05 && st < 0.05 {
		return 0
	}
	return st
}

// Config represents the application configuration hierarchy.
type Config struct {
	Version             int                       `json:"version"`
	LoadedSchemaVersion int                       `json:"-"`
	UIScale             string                    `json:"ui_scale,omitempty"`
	WindowWidth         int                       `json:"window_width,omitempty"`
	WindowHeight        int                       `json:"window_height,omitempty"`
	WindowMaximized     bool                      `json:"window_maximized,omitempty"`
	Tray                TrayConfig                `json:"tray,omitzero"`
	Update              UpdateConfig              `json:"update"`
	Audio               AudioConfig               `json:"audio"`
	TTS                 TTSConfig                 `json:"tts"`
	Safety              SafetyConfig              `json:"safety"`
	Queue               QueueConfig               `json:"queue"`
	Bots                BotConfig                 `json:"bots"`
	Logging             LoggingConfig             `json:"logging"`
	WebSocket           WebSocketConfig           `json:"websocket"`
	Remote              RemoteConfig              `json:"remote"`
	Translation         TranslationConfig         `json:"translation"`
	VoiceDetection      VoiceDetectionConfig      `json:"voice_detection,omitzero"`
	VoiceSubtitles      VoiceSubtitlesConfig      `json:"voice_subtitles"`
	Plugins             PluginsConfig             `json:"plugins"`
	Bot                 BotAutomationConfig       `json:"bot"`
	GlobalChatRules     GlobalChatRules           `json:"global_chat_rules"`
	Viewers             map[string]ViewerConfig   `json:"viewers"`
	Platforms           map[string]PlatformConfig `json:"platforms"`
}

const (
	TranslationProviderMyMemory       = "mymemory"
	TranslationProviderGoogle         = "google"
	TranslationProviderDeepL          = "deepl"
	TranslationProviderLibreTranslate = "libretranslate"
	TranslationProviderOllama         = "ollama"
	TranslationProviderRemote         = "remote"

	TranslationRoutingPriority   = "priority"
	TranslationRoutingRoundRobin = "round_robin"

	DefaultTranslationTargetLang    = "en"
	DefaultTranslationMinConfidence = 0.65
	DefaultLibreTranslateURL        = "http://localhost:5000"
	DefaultOllamaURL                = "http://localhost:11434"
	DefaultOllamaModel              = "qwen2.5:3b"
)

// AllTranslationProviders is the canonical ordered list of all supported translation provider IDs.
var AllTranslationProviders = []string{
	TranslationProviderMyMemory,
	TranslationProviderGoogle,
	TranslationProviderDeepL,
	TranslationProviderLibreTranslate,
	TranslationProviderOllama,
}

// RemoteConfig configures optional offloading of TTS, STT, and Translation to a remote
// TownCrier worker (LAN GPU server or cloud endpoint) with optional local fallback when offline.
type RemoteConfig struct {
	Enabled          bool     `json:"enabled"`
	EndpointURL      string   `json:"endpoint_url,omitempty"`
	AuthToken        string   `json:"auth_token,omitempty"`
	OffloadTTS       bool     `json:"offload_tts"`
	TTSModels        []string `json:"tts_models,omitempty"`
	OffloadSTT       bool     `json:"offload_stt"`
	OffloadTranslate bool   `json:"offload_translate"`
	FallbackToLocal  bool   `json:"fallback_to_local"`
	// Legacy field ignored by remote workers; kept for config JSON backward-compatibility.
	TranslateModel   string `json:"translate_model,omitempty"`
}

// DefaultRemoteTTSModels lists the TTS model families offloaded to remote workers by default (GPU-accelerated Kokoro).
var DefaultRemoteTTSModels = []string{"kokoro"}

// AllRemoteTTSModels is the ordered list of canonical TTS model families configurable for remote offload.
var AllRemoteTTSModels = []string{"kokoro", "supertonic", "kitten_mini", "kitten_nano", "piper"}

// NormalizeRemoteTTSModels lowercases, canonicalizes (kokoro_intl -> kokoro), validates, and deduplicates
// a slice of TTS model family IDs configured for remote offload.
func NormalizeRemoteTTSModels(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	out := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, raw := range models {
		fam := strings.ToLower(strings.TrimSpace(raw))
		if fam == "kokoro_intl" {
			fam = "kokoro"
		}
		if !slices.Contains(AllRemoteTTSModels, fam) {
			continue
		}
		if _, dup := seen[fam]; dup {
			continue
		}
		seen[fam] = struct{}{}
		out = append(out, fam)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// DefaultRemoteConfig returns the default RemoteConfig with GPU Kokoro TTS, STT, Translate offload, and offline local fallback ready.
func DefaultRemoteConfig() RemoteConfig {
	return RemoteConfig{
		Enabled:          false,
		OffloadTTS:       true,
		TTSModels:        slices.Clone(DefaultRemoteTTSModels),
		OffloadSTT:       true,
		OffloadTranslate: true,
		FallbackToLocal:  true,
		TranslateModel:   DefaultOllamaModel,
	}
}

// NormalizeRemoteConfig normalizes RemoteConfig fields and applies defaults for legacy zero-value configs.
func NormalizeRemoteConfig(r *RemoteConfig) {
	if r == nil {
		return
	}
	r.EndpointURL = strings.TrimSpace(r.EndpointURL)
	r.AuthToken = strings.TrimSpace(r.AuthToken)
	r.TranslateModel = strings.TrimSpace(r.TranslateModel)
	if !r.Enabled && r.EndpointURL == "" && r.AuthToken == "" &&
		!r.OffloadTTS && len(r.TTSModels) == 0 && !r.OffloadSTT && !r.OffloadTranslate && !r.FallbackToLocal &&
		r.TranslateModel == "" {
		*r = DefaultRemoteConfig()
		return
	}
	r.TTSModels = NormalizeRemoteTTSModels(r.TTSModels)
	if r.OffloadTTS && len(r.TTSModels) == 0 {
		r.TTSModels = slices.Clone(DefaultRemoteTTSModels)
	}
	if r.TranslateModel == "" {
		r.TranslateModel = DefaultOllamaModel
	}
}

// EffectiveTTSModels returns the normalized list of TTS model families selected for remote offload.
func (r RemoteConfig) EffectiveTTSModels() []string {
	norm := NormalizeRemoteTTSModels(r.TTSModels)
	if len(norm) == 0 && r.OffloadTTS {
		return slices.Clone(DefaultRemoteTTSModels)
	}
	return norm
}

// EffectiveRemoteEnabled reports whether remote processing is enabled with a non-empty endpoint URL.
func (c *Config) EffectiveRemoteEnabled() bool {
	return c != nil && c.Remote.Enabled && strings.TrimSpace(c.Remote.EndpointURL) != ""
}

// EffectiveRemoteTTSEnabled reports whether TTS requests should route to the remote server.
func (c *Config) EffectiveRemoteTTSEnabled() bool {
	return c.EffectiveRemoteEnabled() && c.Remote.OffloadTTS
}

// IsTTSModelOffloaded reports whether the given TTS model family should run on the remote worker.
func (c *Config) IsTTSModelOffloaded(family string) bool {
	if !c.EffectiveRemoteTTSEnabled() {
		return false
	}
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == "kokoro_intl" {
		fam = "kokoro"
	}
	return slices.Contains(c.Remote.EffectiveTTSModels(), fam)
}

// EffectiveRemoteTTSModels returns the deduplicated canonical families from required that are offloaded to LAN.
func (c *Config) EffectiveRemoteTTSModels(required []string) []string {
	if !c.EffectiveRemoteTTSEnabled() {
		return nil
	}
	allowed := c.Remote.EffectiveTTSModels()
	if len(allowed) == 0 {
		return nil
	}
	out := make([]string, 0, len(required))
	seen := make(map[string]struct{}, len(required))
	for _, raw := range required {
		fam := strings.ToLower(strings.TrimSpace(raw))
		if fam == "kokoro_intl" {
			fam = "kokoro"
		}
		if fam == "" || !slices.Contains(allowed, fam) {
			continue
		}
		if _, dup := seen[fam]; dup {
			continue
		}
		seen[fam] = struct{}{}
		out = append(out, fam)
	}
	return out
}

// EffectiveLocalTTSModels returns the deduplicated canonical families from required that should run locally.
func (c *Config) EffectiveLocalTTSModels(required []string) []string {
	remoteSet := make(map[string]struct{})
	for _, fam := range c.EffectiveRemoteTTSModels(required) {
		remoteSet[fam] = struct{}{}
	}
	out := make([]string, 0, len(required))
	seen := make(map[string]struct{}, len(required))
	for _, raw := range required {
		fam := strings.ToLower(strings.TrimSpace(raw))
		if fam == "kokoro_intl" {
			fam = "kokoro"
		}
		if fam == "" {
			continue
		}
		if _, isRemote := remoteSet[fam]; isRemote {
			continue
		}
		if _, dup := seen[fam]; dup {
			continue
		}
		seen[fam] = struct{}{}
		out = append(out, fam)
	}
	return out
}

// EffectiveRemoteSTTEnabled reports whether Speech-to-Text requests should route to the remote server.
func (c *Config) EffectiveRemoteSTTEnabled() bool {
	return c.EffectiveRemoteEnabled() && c.Remote.OffloadSTT
}

// EffectiveRemoteTranslateEnabled reports whether Translation requests should route to the remote server.
func (c *Config) EffectiveRemoteTranslateEnabled() bool {
	return c.EffectiveRemoteEnabled() && c.Remote.OffloadTranslate
}

// TranslationProviderEntry configures a single translation provider node in the fallback/load-balancing chain.
type TranslationProviderEntry struct {
	Provider     string `json:"provider"`
	Enabled      bool   `json:"enabled"`
	ContactEmail string `json:"contact_email,omitempty"`
	EndpointURL  string `json:"endpoint_url,omitempty"`
	Model        string `json:"model,omitempty"`
	APIKey       string `json:"api_key,omitempty"`
}

// TranslationConfig configures automatic language detection and foreign chat translation.
type TranslationConfig struct {
	Enabled              bool                       `json:"enabled"`
	RoutingMode          string                     `json:"routing_mode,omitempty"`
	PlayChimeBeforeSpeak bool                       `json:"play_chime_before_speak"`
	ChimeSoundPath       string                     `json:"chime_sound_path,omitempty"`
	Providers            []TranslationProviderEntry `json:"providers,omitempty"`
	Provider             string                     `json:"provider"`
	TargetLang           string                     `json:"target_lang"`
	MinConfidence        float64                    `json:"min_confidence"`
	IgnorePhrases        []string                   `json:"ignore_phrases,omitempty"`
	ContactEmail         string                     `json:"contact_email,omitempty"`
	EndpointURL          string                     `json:"endpoint_url,omitempty"`
	Model                string                     `json:"model,omitempty"`
	APIKey               string                     `json:"api_key,omitempty"`
}

// NormalizeTranslationRoutingMode returns a canonical routing mode ("priority" or "round_robin").
func NormalizeTranslationRoutingMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TranslationRoutingRoundRobin, "rr", "round-robin", "roundrobin":
		return TranslationRoutingRoundRobin
	default:
		return TranslationRoutingPriority
	}
}

// DefaultTranslationProviders returns the default 5-node translation provider list with MyMemory enabled first.
func DefaultTranslationProviders() []TranslationProviderEntry {
	return []TranslationProviderEntry{
		{
			Provider: TranslationProviderMyMemory,
			Enabled:  true,
		},
		{
			Provider: TranslationProviderGoogle,
			Enabled:  false,
		},
		{
			Provider: TranslationProviderDeepL,
			Enabled:  false,
		},
		{
			Provider:    TranslationProviderLibreTranslate,
			Enabled:     false,
			EndpointURL: DefaultLibreTranslateURL,
		},
		{
			Provider:    TranslationProviderOllama,
			Enabled:     false,
			EndpointURL: DefaultOllamaURL,
			Model:       DefaultOllamaModel,
		},
	}
}

func isUntouchedDefaultProviders(providers []TranslationProviderEntry) bool {
	defs := DefaultTranslationProviders()
	if len(providers) != len(defs) {
		return false
	}
	for i := range defs {
		if providers[i] != defs[i] {
			return false
		}
	}
	return true
}

// NormalizeTranslationIgnorePhrases trims whitespace, removes empty entries,
// and deduplicates ignore-translation phrases case-insensitively while preserving order.
func NormalizeTranslationIgnorePhrases(phrases []string) []string {
	if len(phrases) == 0 {
		return nil
	}
	out := make([]string, 0, len(phrases))
	seen := make(map[string]struct{}, len(phrases))
	for _, raw := range phrases {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizeTranslationProviders ensures t.Providers contains all 5 canonical providers without duplicates,
// migrating any legacy single-provider settings when t.Providers is empty or untouched from defaults.
func NormalizeTranslationProviders(t *TranslationConfig) {
	if t == nil {
		return
	}
	t.RoutingMode = NormalizeTranslationRoutingMode(t.RoutingMode)
	t.Provider = NormalizeTranslationProvider(t.Provider)
	t.TargetLang = NormalizeTranslationTargetLang(t.TargetLang)
	t.MinConfidence = NormalizeTranslationMinConfidence(t.MinConfidence)
	t.IgnorePhrases = NormalizeTranslationIgnorePhrases(t.IgnorePhrases)

	legacyEmpty := len(t.Providers) == 0 || (isUntouchedDefaultProviders(t.Providers) && t.Provider != TranslationProviderMyMemory)
	var out []TranslationProviderEntry
	seen := make(map[string]bool, len(AllTranslationProviders))

	if legacyEmpty {
		legacyPrimary := NormalizeTranslationProvider(t.Provider)
		if legacyPrimary != TranslationProviderMyMemory {
			entry := TranslationProviderEntry{
				Provider: legacyPrimary,
				Enabled:  true,
				APIKey:   strings.TrimSpace(t.APIKey),
			}
			switch legacyPrimary {
			case TranslationProviderLibreTranslate:
				entry.EndpointURL = strings.TrimSpace(t.EndpointURL)
			case TranslationProviderOllama:
				entry.EndpointURL = strings.TrimSpace(t.EndpointURL)
				entry.Model = strings.TrimSpace(t.Model)
			}
			out = append(out, entry)
			seen[legacyPrimary] = true
		}
		mmEntry := TranslationProviderEntry{
			Provider:     TranslationProviderMyMemory,
			Enabled:      true,
			ContactEmail: strings.TrimSpace(t.ContactEmail),
		}
		out = append(out, mmEntry)
		seen[TranslationProviderMyMemory] = true
	} else {
		for _, entry := range t.Providers {
			p := NormalizeTranslationProvider(entry.Provider)
			if seen[p] {
				continue
			}
			seen[p] = true
			entry.Provider = p
			out = append(out, entry)
		}
	}

	for _, def := range DefaultTranslationProviders() {
		if !seen[def.Provider] {
			seen[def.Provider] = true
			out = append(out, def)
		}
	}

	for i := range out {
		switch out[i].Provider {
		case TranslationProviderMyMemory:
			if strings.TrimSpace(out[i].ContactEmail) == "" && strings.TrimSpace(t.ContactEmail) != "" {
				out[i].ContactEmail = strings.TrimSpace(t.ContactEmail)
			}
		case TranslationProviderLibreTranslate:
			if strings.TrimSpace(out[i].EndpointURL) == "" {
				out[i].EndpointURL = DefaultLibreTranslateURL
			}
		case TranslationProviderOllama:
			if strings.TrimSpace(out[i].EndpointURL) == "" {
				out[i].EndpointURL = DefaultOllamaURL
			}
			if strings.TrimSpace(out[i].Model) == "" {
				out[i].Model = DefaultOllamaModel
			}
		}
	}

	t.Providers = out
	if len(t.Providers) > 0 {
		for _, p := range t.Providers {
			if p.Enabled {
				t.Provider = p.Provider
				break
			}
		}
	}
}

// NormalizeTranslationProvider returns a canonical translation provider ("mymemory", "google", "deepl", "libretranslate", or "ollama").
func NormalizeTranslationProvider(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case TranslationProviderGoogle, "google_cloud":
		return TranslationProviderGoogle
	case TranslationProviderDeepL:
		return TranslationProviderDeepL
	case TranslationProviderLibreTranslate, "libre":
		return TranslationProviderLibreTranslate
	case TranslationProviderOllama, "llm", "openai":
		return TranslationProviderOllama
	case TranslationProviderRemote:
		return TranslationProviderRemote
	default:
		return TranslationProviderMyMemory
	}
}

// NormalizeTranslationTargetLang returns a canonical lowercased ISO-639-1 language code, defaulting to "en".
func NormalizeTranslationTargetLang(lang string) string {
	clean := strings.ToLower(strings.TrimSpace(lang))
	switch clean {
	case "en", "es", "fr", "de", "it", "pt", "ja", "ko", "zh", "ru", "hi", "tl":
		return clean
	default:
		return DefaultTranslationTargetLang
	}
}

// NormalizeTranslationMinConfidence clamps confidence to [0.1, 0.99], defaulting to 0.65 when <= 0.
func NormalizeTranslationMinConfidence(c float64) float64 {
	if c <= 0 {
		return DefaultTranslationMinConfidence
	}
	if c < 0.10 {
		return 0.10
	}
	if c > 0.99 {
		return 0.99
	}
	return c
}

// TrayConfig configures desktop system tray and startup visibility behavior.
type TrayConfig struct {
	KeepInTrayOnClose    *bool `json:"keep_in_tray_on_close,omitempty"`
	StartMinimizedToTray bool  `json:"start_minimized_to_tray,omitempty"`
}

// EffectiveKeepInTrayOnClose reports whether closing the main window hides it to the system tray (defaults to true).
func (t TrayConfig) EffectiveKeepInTrayOnClose() bool {
	if t.KeepInTrayOnClose == nil {
		return true
	}
	return *t.KeepInTrayOnClose
}

// SetKeepInTrayOnClose explicitly sets whether closing the main window hides it to the system tray.
func (t *TrayConfig) SetKeepInTrayOnClose(enabled bool) {
	if t == nil {
		return
	}
	v := enabled
	t.KeepInTrayOnClose = &v
}

// UpdateConfig configures application version checking and self-update preferences.
type UpdateConfig struct {
	CheckOnStartup bool   `json:"check_on_startup"`
	SkippedVersion string `json:"skipped_version,omitempty"`
}

const (
	DefaultWebSocketHost     = "127.0.0.1"
	DefaultWebSocketPort     = 8765
	SecretWebSocketAuthToken = "websocket_auth_token"
)

// PluginOverlayStyle holds persisted OBS Designer styling for one plugin-provided overlay widget.
type PluginOverlayStyle struct {
	Values          map[string]any `json:"values,omitempty"`
	CustomCSS       string         `json:"custom_css,omitempty"`
	UseHostTheme    bool           `json:"use_host_theme,omitempty"`
	HideCardBorders bool           `json:"hide_card_borders,omitempty"`
}

// WebSocketConfig configures the local dual-mode (Protobuf + JSON) WebSocket, HTTP REST control server,
// and OBS Browser Source overlay endpoints.
type WebSocketConfig struct {
	Enabled                 bool                          `json:"enabled"`                             // External Control API & Elgato Stream Deck (/ws, /api/*)
	OverlayMode             string                        `json:"overlay_mode,omitempty"`            // "unified" (default) or "individual"
	TTSOverlayEnabled       bool                          `json:"tts_overlay_enabled,omitempty"`       // OBS "Now Speaking" Caption Overlay (/overlay/tts)
	TTSOverlayPosition      string                        `json:"tts_overlay_position,omitempty"`      // "bottom" (default) or "top"
	ChatOverlayEnabled                bool   `json:"chat_overlay_enabled,omitempty"`                  // OBS Live Chat & Alerts Overlay (/overlay/chat)
	ChatOverlayPresetID               string `json:"chat_overlay_preset_id,omitempty"`              // Selected LiveLogPreset ID for /overlay/chat
	ChatOverlayShowSummary            bool   `json:"chat_overlay_show_summary,omitempty"`             // Whether /overlay/chat displays the Events Summary banner
	ChatOverlaySummaryPosition        string `json:"chat_overlay_summary_position,omitempty"`         // "bottom" (default) or "top"
	ChatOverlayScrollDirection        string `json:"chat_overlay_scroll_direction,omitempty"`         // "up" (default, newest at bottom) or "down" (newest at top)
	ChatOverlayShowTikTokLikesCounter bool   `json:"chat_overlay_show_tiktok_likes_counter,omitempty"` // Whether /overlay/chat displays the live TikTok total likes counter
	ChatOverlayShowTikTokLikesFeed    bool   `json:"chat_overlay_show_tiktok_likes_feed,omitempty"`    // Legacy flag (migrated to ChatOverlayTikTokLikesMode="ticker" when unset)
	ChatOverlayTikTokLikesMode        string `json:"chat_overlay_tiktok_likes_mode,omitempty"`         // "off" (default), "ticker" (bottom popup), or "feed" (debounced chat rows)
	ChatOverlayFadeSeconds            int    `json:"chat_overlay_fade_seconds,omitempty"`             // Auto-fade chat overlay rows after N seconds (0 = never fade)
	ChatOverlayGroupMessages          bool   `json:"chat_overlay_group_messages,omitempty"`           // Whether /overlay/chat groups consecutive messages from the same user
	SubtitlesOverlayEnabled bool                          `json:"subtitles_overlay_enabled,omitempty"` // OBS Multi-Language Voice Subtitles Overlay (/overlay/subtitles)
	UnifiedOverlayWidth     int                           `json:"unified_overlay_width,omitempty"`     // Unified OBS Canvas Overlay width (default 1920)
	UnifiedOverlayHeight    int                           `json:"unified_overlay_height,omitempty"`    // Unified OBS Canvas Overlay height (default 1080)
	UnifiedLayoutJSON       string                        `json:"unified_layout_json,omitempty"`       // Unified OBS Canvas per-widget positions/sizes JSON
	OverlayCustomCSS        string                        `json:"overlay_custom_css,omitempty"`        // Custom CSS applied to OBS overlays
	OverlayStyleJSON        string                        `json:"overlay_style_json,omitempty"`        // Visual style designer state JSON
	OverlayDesignerEnabled  bool                          `json:"overlay_designer_enabled,omitempty"`  // Opt-in legacy web Overlay Style Designer (/overlay/designer)
	PluginOverlayStyles     map[string]PluginOverlayStyle `json:"plugin_overlay_styles,omitempty"`     // Per-plugin-widget styles keyed by "<plugin_uuid>:<widget_id>"
	Host                    string                        `json:"host"`
	OverlayHost             string                        `json:"overlay_host,omitempty"` // Preferred host/IP for generated OBS overlay URLs (empty = auto)
	Port                    int                           `json:"port"`
	AuthToken               string                        `json:"auth_token,omitempty"` // Legacy config fallback; persisted encrypted in OS Keyring under SecretWebSocketAuthToken
}

// NormalizeOverlayMode returns "individual" if explicitly set, otherwise "unified".
func NormalizeOverlayMode(mode string) string {
	if mode == "individual" {
		return "individual"
	}
	return "unified"
}

// NormalizeUnifiedOverlaySize clamps custom unified canvas dimensions to sensible bounds, defaulting to 1920x1080.
func NormalizeUnifiedOverlaySize(w, h int) (int, int) {
	switch {
	case w <= 0:
		w = 1920
	case w < 640:
		w = 640
	case w > 7680:
		w = 7680
	}
	switch {
	case h <= 0:
		h = 1080
	case h < 360:
		h = 360
	case h > 4320:
		h = 4320
	}
	return w, h
}

const (
	SummaryPositionTop    = "top"
	SummaryPositionBottom = "bottom"

	ScrollDirectionUp   = "up"
	ScrollDirectionDown = "down"

	PresetToggleOn  = "on"
	PresetToggleOff = "off"

	TikTokLikesModeOff    = "off"
	TikTokLikesModeTicker = "ticker"
	TikTokLikesModeFeed   = "feed"
)

// NormalizeChatOverlayTikTokLikesMode returns "ticker", "feed", or "off" (default) for the OBS Chat Overlay TikTok likes display mode.
func NormalizeChatOverlayTikTokLikesMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case TikTokLikesModeTicker, "popup", "bottom", "compact":
		return TikTokLikesModeTicker
	case TikTokLikesModeFeed, "rows", "chat":
		return TikTokLikesModeFeed
	default:
		return TikTokLikesModeOff
	}
}

// EffectiveChatOverlayTikTokLikesMode resolves the active TikTok likes display mode,
// migrating legacy ChatOverlayShowTikTokLikesFeed=true configs to TikTokLikesModeTicker when the new field is unset.
func (w WebSocketConfig) EffectiveChatOverlayTikTokLikesMode() string {
	if strings.TrimSpace(w.ChatOverlayTikTokLikesMode) != "" {
		return NormalizeChatOverlayTikTokLikesMode(w.ChatOverlayTikTokLikesMode)
	}
	if w.ChatOverlayShowTikTokLikesFeed {
		return TikTokLikesModeTicker
	}
	return TikTokLikesModeOff
}

// NormalizeChatOverlayFadeSeconds clamps the OBS chat overlay auto-fade duration to 0..3600 seconds (0 = never fade).
func NormalizeChatOverlayFadeSeconds(sec int) int {
	if sec <= 0 {
		return 0
	}
	if sec > 3600 {
		return 3600
	}
	return sec
}

// NormalizeChatOverlaySummaryPosition returns "top" or "bottom" (default) for the OBS Chat Overlay summary/likes bar.
func NormalizeChatOverlaySummaryPosition(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), SummaryPositionTop) {
		return SummaryPositionTop
	}
	return SummaryPositionBottom
}

// NormalizeChatOverlayScrollDirection returns "down" or "up" (default) for the OBS Chat Overlay message scroll direction.
func NormalizeChatOverlayScrollDirection(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), ScrollDirectionDown) {
		return ScrollDirectionDown
	}
	return ScrollDirectionUp
}

// NormalizeLogScrollDirection returns "up" or "down" (default, newest at top) for Log Windows.
func NormalizeLogScrollDirection(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), ScrollDirectionUp) {
		return ScrollDirectionUp
	}
	return ScrollDirectionDown
}

// NormalizeLogSummaryPosition returns "bottom" or "top" (default) for Log Windows' Alerts Summary bar.
func NormalizeLogSummaryPosition(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), SummaryPositionBottom) {
		return SummaryPositionBottom
	}
	return SummaryPositionTop
}

// NormalizePresetScrollDirection returns "up", "down", or "" (inherit global default) for a LiveLogPreset.
func NormalizePresetScrollDirection(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ScrollDirectionUp:
		return ScrollDirectionUp
	case ScrollDirectionDown:
		return ScrollDirectionDown
	default:
		return ""
	}
}

// NormalizePresetSummaryPosition returns "top", "bottom", or "" (inherit global default) for a LiveLogPreset.
func NormalizePresetSummaryPosition(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case SummaryPositionTop:
		return SummaryPositionTop
	case SummaryPositionBottom:
		return SummaryPositionBottom
	default:
		return ""
	}
}

// NormalizePresetGroupMessages returns "on", "off", or "" (inherit global default) for a LiveLogPreset.
func NormalizePresetGroupMessages(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case PresetToggleOn, "true", "1", "yes":
		return PresetToggleOn
	case PresetToggleOff, "false", "0", "no":
		return PresetToggleOff
	default:
		return ""
	}
}

// AnyEnabled reports whether any local HTTP/WebSocket feature (Control API, TTS Overlay, Chat Overlay, or Subtitles Overlay) is enabled.
func (w WebSocketConfig) AnyEnabled() bool {
	return w.Enabled || w.TTSOverlayEnabled || w.ChatOverlayEnabled || w.SubtitlesOverlayEnabled
}

// DefaultVoiceWakeWindowSec is the default armed duration (seconds) after hearing the optional wake word.
const DefaultVoiceWakeWindowSec = 6

// VoiceDetectionConfig controls the master Offline Speech Recognition (Silero VAD + Whisper) subsystem.
// When Enabled is nil (legacy/unset), availability is auto-derived from active consumers
// (VoiceSubtitles.Enabled or Bot.HasEnabledVoiceCommands). When explicitly false, Whisper/VAD and all
// dependent features (Voice Subtitles, OBS /overlay/subtitles, and Bot Voice Commands) are disabled
// while preserving the user's saved rules.
type VoiceDetectionConfig struct {
	Enabled          *bool   `json:"enabled,omitempty"`
	WakeWord         string  `json:"wake_word,omitempty"`
	WakeWindowSec    int     `json:"wake_window_sec,omitempty"`
	WakeSoundEnabled *bool   `json:"wake_sound_enabled,omitempty"`
	ResponseVoiceID  string  `json:"response_voice_id,omitempty"`
	ResponseSpeed    float32 `json:"response_speed,omitempty"`
	ResponsePitch    float32 `json:"response_pitch,omitempty"`
	ResponseOutputID string  `json:"response_output_id,omitempty"`
}

// EffectiveWakeSoundEnabled reports whether an ascending beep should play when the wake word activates (default true).
func (vd VoiceDetectionConfig) EffectiveWakeSoundEnabled() bool {
	if vd.WakeSoundEnabled == nil {
		return true
	}
	return *vd.WakeSoundEnabled
}

// SetWakeSoundEnabled explicitly sets whether the wake-word activation beep is enabled.
func (vd *VoiceDetectionConfig) SetWakeSoundEnabled(enabled bool) {
	if vd == nil {
		return
	}
	v := enabled
	vd.WakeSoundEnabled = &v
}

// EffectiveWakeWindowSec returns the clamped armed window duration in seconds (default 6s, range 2..30s).
func (vd VoiceDetectionConfig) EffectiveWakeWindowSec() int {
	if vd.WakeWindowSec <= 0 {
		return DefaultVoiceWakeWindowSec
	}
	if vd.WakeWindowSec < 2 {
		return 2
	}
	if vd.WakeWindowSec > 30 {
		return 30
	}
	return vd.WakeWindowSec
}

// NormalizeVoiceDetectionConfig trims and clamps optional wake word and response voice settings.
func NormalizeVoiceDetectionConfig(vd *VoiceDetectionConfig) {
	if vd == nil {
		return
	}
	vd.WakeWord = strings.TrimSpace(vd.WakeWord)
	if vd.WakeWindowSec != 0 {
		vd.WakeWindowSec = vd.EffectiveWakeWindowSec()
	}
	vd.ResponseVoiceID = strings.TrimSpace(vd.ResponseVoiceID)
	vd.ResponseOutputID = strings.TrimSpace(vd.ResponseOutputID)
	switch {
	case vd.ResponseSpeed < 0:
		vd.ResponseSpeed = 0
	case vd.ResponseSpeed > 0 && vd.ResponseSpeed < 0.5:
		vd.ResponseSpeed = 0.5
	case vd.ResponseSpeed > 2.0:
		vd.ResponseSpeed = 2.0
	}
	vd.ResponsePitch = ClampPitchSemitones(vd.ResponsePitch)
}

// SetVoiceDetectionEnabled explicitly sets the master Voice Detection enabled state.
func (c *Config) SetVoiceDetectionEnabled(enabled bool) {
	if c == nil {
		return
	}
	v := enabled
	c.VoiceDetection.Enabled = &v
}

// EffectiveVoiceDetectionEnabled reports whether Offline Speech Recognition (Silero VAD + Whisper) should run.
func (c *Config) EffectiveVoiceDetectionEnabled() bool {
	if c == nil {
		return false
	}
	if c.VoiceDetection.Enabled != nil {
		return *c.VoiceDetection.Enabled
	}
	return c.VoiceSubtitles.Enabled || c.Bot.HasEnabledVoiceCommands()
}

// EffectiveVoiceSubtitlesEnabled reports whether Voice Subtitles translation/broadcasting is active.
func (c *Config) EffectiveVoiceSubtitlesEnabled() bool {
	if c == nil {
		return false
	}
	return c.EffectiveVoiceDetectionEnabled() && c.VoiceSubtitles.Enabled
}

// EffectiveVoiceCommandsEnabled reports whether Bot Automation Whisper Voice Commands should trigger.
func (c *Config) EffectiveVoiceCommandsEnabled() bool {
	if c == nil {
		return false
	}
	return c.EffectiveVoiceDetectionEnabled() && c.Bot.HasEnabledVoiceCommands()
}

// EffectiveSubtitlesOverlayEnabled reports whether the OBS Multi-Language Voice Subtitles Overlay (/overlay/subtitles)
// is active (requiring VoiceDetection, VoiceSubtitles.Enabled, and WebSocket.SubtitlesOverlayEnabled).
func (c *Config) EffectiveSubtitlesOverlayEnabled() bool {
	if c == nil {
		return false
	}
	return c.WebSocket.SubtitlesOverlayEnabled && c.EffectiveVoiceSubtitlesEnabled()
}

// EffectiveWebSocketFeatures returns the active feature states for the local HTTP/WebSocket server,
// gating TTS Overlay on TTS.Enabled, Chat Overlay on Logging.Enabled, and Subtitles Overlay on VoiceSubtitles.Enabled.
func (c *Config) EffectiveWebSocketFeatures() (controlEnabled, ttsOverlayEnabled, chatOverlayEnabled, anyEnabled bool) {
	if c == nil {
		return false, false, false, false
	}
	controlEnabled = c.WebSocket.Enabled
	ttsOverlayEnabled = c.WebSocket.TTSOverlayEnabled && c.TTS.Enabled
	chatOverlayEnabled = c.WebSocket.ChatOverlayEnabled && c.Logging.Enabled
	subtitlesOverlayEnabled := c.EffectiveSubtitlesOverlayEnabled()
	anyEnabled = controlEnabled || ttsOverlayEnabled || chatOverlayEnabled || subtitlesOverlayEnabled
	return controlEnabled, ttsOverlayEnabled, chatOverlayEnabled, anyEnabled
}

const (
	DefaultVoiceSubtitleModel       = "whisper_turbo"
	DefaultVoiceSubtitleVadThresh   = 0.50
	DefaultVoiceSubtitleMinSilence  = 450
	DefaultVoiceSubtitleMaxSpeech   = 12
	DefaultVoiceSubtitlePartialMs   = 750
	DefaultVoiceSubtitleFadeSeconds = 10
	DefaultVoiceSubtitleScale       = 100
	DefaultVoiceSubtitleMaxLines    = 2
)

// TrustedNativePlugin records explicit user approval for an unsandboxed native plugin binary.
type TrustedNativePlugin struct {
	PackageSHA256 string `json:"package_sha256,omitempty"`
	SHA256        string `json:"sha256"`
	ApprovedAt    string `json:"approved_at,omitempty"`
	BinaryPath    string `json:"binary_path,omitempty"`
}

// PluginsConfig configures WASM and Native Subprocess plugins and persisted plugin settings.
type PluginsConfig struct {
	Enabled             bool                           `json:"enabled"`
	ExtraPaths          []string                       `json:"extra_paths,omitempty"`
	DisabledPlugins     []string                       `json:"disabled_plugins,omitempty"`
	TrustedNative       map[string]TrustedNativePlugin `json:"trusted_native,omitempty"`
	PluginSettings      map[string]map[string]any      `json:"plugin_settings,omitempty"`
	ApprovedExportPaths map[string]map[string]string   `json:"approved_export_paths,omitempty"`
}

const (
	SubtitlePartialModeItalic    = "italic"
	SubtitlePartialModeBlocks    = "blocks"
	SubtitlePartialModeGarbled   = "garbled"
	SubtitlePartialModeConfirmed = "confirmed"
	SubtitlePartialModeOff       = "off"
)

// VoiceSubtitlesConfig configures offline microphone Speech-to-Text (Silero VAD + Whisper)
// and multi-language OBS Browser Source subtitle fan-out.
// STTVocabularyAlias maps a commonly misheard Whisper phrase to its canonical spelling.
type STTVocabularyAlias struct {
	Spoken    string `json:"spoken"`
	Canonical string `json:"canonical"`
}

// VoiceSubtitlesConfig configures offline Silero VAD + Whisper speech-to-text subtitles.
type VoiceSubtitlesConfig struct {
	Enabled               bool                 `json:"enabled"`
	ModelFamily           string               `json:"model_family,omitempty"`         // "whisper_turbo", "whisper_base", "whisper_small", "whisper_tiny"
	ComputeDevice         string               `json:"compute_device,omitempty"`       // "auto" (default), "igpu", "dgpu", "cpu", or "vulkan:<device>"
	UseGPU                bool                 `json:"use_gpu,omitempty"`              // legacy flag retained for backward compatibility
	NumThreads            int                  `json:"num_threads,omitempty"`          // 0 = Auto (smart cap), or explicit 1..16
	VadThreshold          float32              `json:"vad_threshold,omitempty"`        // default 0.50
	MinSilenceMs          int                  `json:"min_silence_ms,omitempty"`       // default 450
	MaxSpeechSeconds      int                  `json:"max_speech_seconds,omitempty"`   // default 12
	LivePartials          *bool                `json:"live_partials,omitempty"`        // nil/true = emit faster self-correcting interim captions during speech
	PartialMode           string               `json:"partial_mode,omitempty"`         // "italic" (default), "blocks", "garbled", or "off"
	PartialIntervalMs     int                  `json:"partial_interval_ms,omitempty"`  // default 750 ms between interim decodes
	IdleUnloadMinutes     int                  `json:"idle_unload_minutes,omitempty"`  // default 0 (keep warm while enabled)
	SpokenLanguages       []string             `json:"spoken_languages,omitempty"`     // default ["en", "tl"]
	TargetLanguages       []string             `json:"target_languages,omitempty"`     // default ["en", "tl", "ja"]
	VocabularyTerms       []string             `json:"vocabulary_terms,omitempty"`     // proper nouns/jargon used in stateless Whisper initial_prompt
	VocabularyAliases     []STTVocabularyAlias `json:"vocabulary_aliases,omitempty"`   // deterministic post-STT canonical spelling replacements
	AutoSeedChatters      *bool                `json:"auto_seed_chatters,omitempty"`   // nil/true = auto-seed active chat usernames into Whisper prompt
	AutoSeedVoiceCommands *bool                `json:"auto_seed_voice_commands,omitempty"` // nil/true = auto-seed wake phrases & bot voice commands into prompt
	RollingPromptContext  bool                 `json:"rolling_prompt_context,omitempty"`   // opt-in short rolling speech tail across <15s pauses
	OverlayPosition       string               `json:"overlay_position,omitempty"`         // "bottom" (default) or "top"
	OverlayAlign          string               `json:"overlay_align,omitempty"`            // "center" (default) or "left"
	OverlayFadeSeconds    int                  `json:"overlay_fade_seconds,omitempty"`     // default 10, -1 = never fade
	OverlayScale          int                  `json:"overlay_scale,omitempty"`            // default 100 (50..300)
	OverlayMaxLines       int                  `json:"overlay_max_lines,omitempty"`        // default 2 (1..12 lines per language on solo /overlay/subtitles), -1 = unlimited
	OverlayCustomCSS      string               `json:"overlay_custom_css,omitempty"`
	OverlayStyleJSON      string               `json:"overlay_style_json,omitempty"`
	OBSMuteSyncEnabled    bool                 `json:"obs_mute_sync_enabled,omitempty"` // pause live CC when OBSMuteSyncInput is muted in OBS
	OBSMuteSyncInput      string               `json:"obs_mute_sync_input,omitempty"`   // OBS audio input name to mirror mute state from
}

// NormalizeVoiceSubtitlePartialMode normalizes a provisional caption display mode,
// returning "" when unset or unrecognized.
func NormalizeVoiceSubtitlePartialMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "off", "none", "hidden", "disabled":
		return SubtitlePartialModeOff
	case "blocks", "block", "redact", "redacted", "bars":
		return SubtitlePartialModeBlocks
	case "garbled", "garble", "scramble", "scrambled", "cipher", "decode":
		return SubtitlePartialModeGarbled
	case "confirmed", "stable", "hide_tail", "progressive":
		return SubtitlePartialModeConfirmed
	case "italic", "italics", "text", "live":
		return SubtitlePartialModeItalic
	default:
		return ""
	}
}

// EffectivePartialMode returns the active provisional caption display mode,
// honoring legacy LivePartials=false when PartialMode is unset.
func (v VoiceSubtitlesConfig) EffectivePartialMode() string {
	if norm := NormalizeVoiceSubtitlePartialMode(v.PartialMode); norm != "" {
		return norm
	}
	if v.LivePartials != nil && !*v.LivePartials {
		return SubtitlePartialModeOff
	}
	return SubtitlePartialModeItalic
}

// EffectiveLivePartials reports whether rolling live partial captions are enabled (defaults to true when unset).
func (v VoiceSubtitlesConfig) EffectiveLivePartials() bool {
	return v.EffectivePartialMode() != SubtitlePartialModeOff
}

// SetLivePartials explicitly sets LivePartials so false persists across config saves
// and keeps PartialMode synchronized.
func (v *VoiceSubtitlesConfig) SetLivePartials(enabled bool) {
	if v == nil {
		return
	}
	val := enabled
	v.LivePartials = &val
	if !enabled {
		v.PartialMode = SubtitlePartialModeOff
		return
	}
	if v.PartialMode == "" || NormalizeVoiceSubtitlePartialMode(v.PartialMode) == SubtitlePartialModeOff {
		v.PartialMode = SubtitlePartialModeItalic
	}
}

// SetPartialMode sets the provisional caption display mode and keeps LivePartials synchronized.
func (v *VoiceSubtitlesConfig) SetPartialMode(mode string) {
	if v == nil {
		return
	}
	norm := NormalizeVoiceSubtitlePartialMode(mode)
	if norm == "" {
		norm = SubtitlePartialModeItalic
	}
	v.PartialMode = norm
	val := norm != SubtitlePartialModeOff
	v.LivePartials = &val
}

// EffectiveAutoSeedChatters reports whether recently active chat usernames are automatically seeded into Whisper's prompt (default true).
func (v VoiceSubtitlesConfig) EffectiveAutoSeedChatters() bool {
	if v.AutoSeedChatters == nil {
		return true
	}
	return *v.AutoSeedChatters
}

// SetAutoSeedChatters explicitly sets whether recent active chat usernames are seeded into Whisper's prompt.
func (v *VoiceSubtitlesConfig) SetAutoSeedChatters(enabled bool) {
	if v == nil {
		return
	}
	val := enabled
	v.AutoSeedChatters = &val
}

// EffectiveAutoSeedVoiceCommands reports whether wake phrases and enabled bot voice command phrases are seeded into Whisper's prompt (default true).
func (v VoiceSubtitlesConfig) EffectiveAutoSeedVoiceCommands() bool {
	if v.AutoSeedVoiceCommands == nil {
		return true
	}
	return *v.AutoSeedVoiceCommands
}

// SetAutoSeedVoiceCommands explicitly sets whether wake phrases and bot voice commands are seeded into Whisper's prompt.
func (v *VoiceSubtitlesConfig) SetAutoSeedVoiceCommands(enabled bool) {
	if v == nil {
		return
	}
	val := enabled
	v.AutoSeedVoiceCommands = &val
}

func normalizeSubtitleLangCode(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	clean = strings.Trim(clean, "<>|")
	if idx := strings.IndexAny(clean, "-_"); idx > 0 {
		clean = clean[:idx]
	}
	switch clean {
	case "iw":
		return "he"
	case "fil", "tgl", "tagalog", "filipino", "philipino", "philippino":
		return "tl"
	}
	return clean
}

// NormalizeVoiceSubtitleModel returns a canonical Whisper model family ID.
func NormalizeVoiceSubtitleModel(model string) string {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "whisper_tiny", "tiny":
		return "whisper_tiny"
	case "whisper_base", "base":
		return "whisper_base"
	case "whisper_small", "small":
		return "whisper_small"
	case "whisper_turbo", "turbo", "large-v3-turbo", "whisper-large-v3-turbo":
		return "whisper_turbo"
	default:
		return DefaultVoiceSubtitleModel
	}
}

// NormalizeVoiceSubtitleComputeDevice returns a canonical compute device string ("auto", "igpu", "dgpu", "cpu", or "vulkan:<name>").
func NormalizeVoiceSubtitleComputeDevice(dev string) string {
	trimmed := strings.TrimSpace(dev)
	lower := strings.ToLower(trimmed)
	switch lower {
	case "", "auto", "default":
		return "auto"
	case "igpu", "integrated":
		return "igpu"
	case "dgpu", "discrete", "gpu":
		return "dgpu"
	case "cpu", "off", "none", "cpu_only":
		return "cpu"
	}
	if strings.HasPrefix(lower, "vulkan:") {
		spec := strings.TrimSpace(trimmed[len("vulkan:"):])
		if spec != "" {
			return "vulkan:" + spec
		}
	}
	return "auto"
}

// NormalizeVoiceSubtitlesConfig clamps and normalizes all fields of a VoiceSubtitlesConfig.
func NormalizeVoiceSubtitlesConfig(vs *VoiceSubtitlesConfig) {
	if vs == nil {
		return
	}
	vs.ModelFamily = NormalizeVoiceSubtitleModel(vs.ModelFamily)
	rawDev := strings.TrimSpace(vs.ComputeDevice)
	if !vs.UseGPU && strings.EqualFold(rawDev, "auto") {
		vs.ComputeDevice = "cpu"
		vs.UseGPU = false
	} else {
		vs.ComputeDevice = NormalizeVoiceSubtitleComputeDevice(rawDev)
		vs.UseGPU = vs.ComputeDevice != "cpu"
	}
	if vs.NumThreads < 0 {
		vs.NumThreads = 0
	} else if vs.NumThreads > 16 {
		vs.NumThreads = 16
	}
	if vs.VadThreshold <= 0.05 || vs.VadThreshold >= 0.99 {
		vs.VadThreshold = DefaultVoiceSubtitleVadThresh
	}
	switch {
	case vs.MinSilenceMs <= 0:
		vs.MinSilenceMs = DefaultVoiceSubtitleMinSilence
	case vs.MinSilenceMs < 150:
		vs.MinSilenceMs = 150
	case vs.MinSilenceMs > 3000:
		vs.MinSilenceMs = 3000
	}
	switch {
	case vs.MaxSpeechSeconds <= 0:
		vs.MaxSpeechSeconds = DefaultVoiceSubtitleMaxSpeech
	case vs.MaxSpeechSeconds < 3:
		vs.MaxSpeechSeconds = 3
	case vs.MaxSpeechSeconds > 30:
		vs.MaxSpeechSeconds = 30
	}
	switch {
	case vs.PartialIntervalMs <= 0:
		vs.PartialIntervalMs = DefaultVoiceSubtitlePartialMs
	case vs.PartialIntervalMs < 350:
		vs.PartialIntervalMs = 350
	case vs.PartialIntervalMs > 3000:
		vs.PartialIntervalMs = 3000
	}
	if vs.IdleUnloadMinutes < 0 {
		vs.IdleUnloadMinutes = 0
	}
	if strings.TrimSpace(vs.PartialMode) != "" {
		norm := NormalizeVoiceSubtitlePartialMode(vs.PartialMode)
		if norm == "" {
			norm = SubtitlePartialModeItalic
		}
		vs.PartialMode = norm
	}

	var spoken []string
	seenSpoken := make(map[string]struct{}, len(vs.SpokenLanguages))
	for _, raw := range vs.SpokenLanguages {
		c := normalizeSubtitleLangCode(raw)
		switch c {
		case "en", "tl", "ja", "es", "fr", "de", "it", "pt", "ko", "zh", "ru", "hi", "id", "vi", "th", "ar", "nl", "pl", "tr", "uk":
			if _, ok := seenSpoken[c]; !ok {
				seenSpoken[c] = struct{}{}
				spoken = append(spoken, c)
			}
		}
	}
	if len(spoken) == 0 {
		spoken = []string{"en", "tl"}
	}
	vs.SpokenLanguages = spoken

	var targets []string
	seenTarget := make(map[string]struct{}, len(vs.TargetLanguages))
	for _, raw := range vs.TargetLanguages {
		c := normalizeSubtitleLangCode(raw)
		switch c {
		case "en", "es", "fr", "de", "it", "pt", "ja", "ko", "zh", "ru", "hi", "tl":
			if _, ok := seenTarget[c]; !ok {
				seenTarget[c] = struct{}{}
				targets = append(targets, c)
			}
		}
	}
	if len(targets) == 0 {
		targets = []string{"en", "tl", "ja"}
	}
	vs.TargetLanguages = targets

	if strings.EqualFold(strings.TrimSpace(vs.OverlayPosition), "top") {
		vs.OverlayPosition = "top"
	} else {
		vs.OverlayPosition = "bottom"
	}
	if strings.EqualFold(strings.TrimSpace(vs.OverlayAlign), "left") {
		vs.OverlayAlign = "left"
	} else {
		vs.OverlayAlign = "center"
	}

	switch {
	case vs.OverlayFadeSeconds == 0:
		vs.OverlayFadeSeconds = DefaultVoiceSubtitleFadeSeconds
	case vs.OverlayFadeSeconds < 0:
		vs.OverlayFadeSeconds = -1
	case vs.OverlayFadeSeconds > 120:
		vs.OverlayFadeSeconds = 120
	}

	switch {
	case vs.OverlayScale <= 0:
		vs.OverlayScale = DefaultVoiceSubtitleScale
	case vs.OverlayScale < 50:
		vs.OverlayScale = 50
	case vs.OverlayScale > 300:
		vs.OverlayScale = 300
	}

	switch {
	case vs.OverlayMaxLines == 0:
		vs.OverlayMaxLines = DefaultVoiceSubtitleMaxLines
	case vs.OverlayMaxLines < 0:
		vs.OverlayMaxLines = -1
	case vs.OverlayMaxLines > 12:
		vs.OverlayMaxLines = 12
	}
	vs.OBSMuteSyncInput = strings.TrimSpace(vs.OBSMuteSyncInput)

	if len(vs.VocabularyTerms) > 0 {
		terms := make([]string, 0, min(len(vs.VocabularyTerms), 100))
		seenTerms := make(map[string]struct{}, len(vs.VocabularyTerms))
		for _, raw := range vs.VocabularyTerms {
			t := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
			if t == "" {
				continue
			}
			key := strings.ToLower(t)
			if _, ok := seenTerms[key]; ok {
				continue
			}
			seenTerms[key] = struct{}{}
			terms = append(terms, t)
			if len(terms) >= 100 {
				break
			}
		}
		vs.VocabularyTerms = terms
	} else {
		vs.VocabularyTerms = nil
	}

	if len(vs.VocabularyAliases) > 0 {
		aliases := make([]STTVocabularyAlias, 0, min(len(vs.VocabularyAliases), 100))
		seenAliases := make(map[string]struct{}, len(vs.VocabularyAliases))
		for _, raw := range vs.VocabularyAliases {
			spoken := strings.Join(strings.Fields(strings.TrimSpace(raw.Spoken)), " ")
			canon := strings.Join(strings.Fields(strings.TrimSpace(raw.Canonical)), " ")
			if spoken == "" || canon == "" {
				continue
			}
			key := strings.ToLower(spoken)
			if _, ok := seenAliases[key]; ok {
				continue
			}
			seenAliases[key] = struct{}{}
			aliases = append(aliases, STTVocabularyAlias{
				Spoken:    spoken,
				Canonical: canon,
			})
			if len(aliases) >= 100 {
				break
			}
		}
		vs.VocabularyAliases = aliases
	} else {
		vs.VocabularyAliases = nil
	}
}

// ResolveLiveLogPreset finds a saved LiveLogPreset by ID (or case-insensitive name),
// falling back to the first configured preset or DefaultLiveLogPresets()[0].
func (c *Config) ResolveLiveLogPreset(presetID string) LiveLogPreset {
	var presets []LiveLogPreset
	if c != nil && len(c.Logging.LiveLogs) > 0 {
		presets = c.Logging.LiveLogs
	} else {
		presets = DefaultLiveLogPresets()
	}
	target := strings.TrimSpace(presetID)
	if target != "" {
		for _, p := range presets {
			if strings.EqualFold(strings.TrimSpace(p.ID), target) || strings.EqualFold(strings.TrimSpace(p.Name), target) {
				return p
			}
		}
	}
	if len(presets) > 0 {
		return presets[0]
	}
	return DefaultLiveLogPresets()[0]
}

type LoggingConfig struct {
	Enabled                    bool            `json:"enabled"`
	LogSTT                     *bool           `json:"log_stt,omitempty"`              // nil/true = record finalized STT utterances to event log
	LogSTTWhenOffline          bool            `json:"log_stt_when_offline,omitempty"` // false (default) = suppress STT event logging and plugin transcript dispatch unless a service stream is live
	Backend                    string          `json:"backend"`
	DBPath                     string          `json:"db_path,omitempty"`
	ChatRetentionDays          int             `json:"chat_retention_days"`
	EventRetentionDays         int             `json:"event_retention_days"`
	ChatScale                  int             `json:"chat_scale,omitempty"`
	ChatScrollDirection        string          `json:"chat_scroll_direction,omitempty"` // "down" (default, newest at top) or "up" (newest at bottom)
	SummaryPosition            string          `json:"summary_position,omitempty"`      // "top" (default) or "bottom"
	AnimateEmotes              bool            `json:"animate_emotes"`
	ShowChatInput              bool            `json:"show_chat_input,omitempty"`
	GroupConsecutiveMessages   bool            `json:"group_consecutive_messages,omitempty"`
	SessionResumeWindowMinutes int             `json:"session_resume_window_minutes,omitempty"`
	UseChatOverlayStyle        *bool           `json:"use_chat_overlay_style,omitempty"` // nil/true = sync with Live Chat overlay style
	LogStyleJSON               string          `json:"log_style_json,omitempty"`         // Independent desktop log style JSON when UseChatOverlayStyle == false
	LiveLogs                   []LiveLogPreset `json:"live_logs,omitempty"`
}

// EffectiveLogSTT reports whether finalized STT transcripts are recorded to the event log (defaults to true).
func (l LoggingConfig) EffectiveLogSTT() bool {
	if l.LogSTT == nil {
		return true
	}
	return *l.LogSTT
}

// SetLogSTT explicitly sets whether finalized STT transcripts are recorded to the event log.
func (l *LoggingConfig) SetLogSTT(enabled bool) {
	if l == nil {
		return
	}
	v := enabled
	l.LogSTT = &v
}

// EffectiveUseChatOverlayStyle reports whether desktop logs mirror the Live Chat overlay style (defaults to true).
func (l LoggingConfig) EffectiveUseChatOverlayStyle() bool {
	if l.UseChatOverlayStyle == nil {
		return true
	}
	return *l.UseChatOverlayStyle
}

// SetUseChatOverlayStyle explicitly sets whether desktop logs mirror the Live Chat overlay style.
func (l *LoggingConfig) SetUseChatOverlayStyle(enabled bool) {
	if l == nil {
		return
	}
	v := enabled
	l.UseChatOverlayStyle = &v
}

// LiveLogPreset represents a saved Live Log filter card that can be opened as a zero-chrome pop-out window.
type LiveLogPreset struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	SessionMode     string `json:"session_mode"` // "latest" or "all"
	HideBots        bool   `json:"hide_bots"`
	ShowSummary     bool   `json:"show_summary"`
	ShowChatInput   bool   `json:"show_chat_input,omitempty"`
	ShowSTT         bool   `json:"show_stt,omitempty"`
	Platform        string `json:"platform,omitempty"`
	EventType       string `json:"event_type,omitempty"`
	Outcome         string `json:"outcome,omitempty"`
	UserQuery       string `json:"user_query,omitempty"`
	TextQuery       string `json:"text_query,omitempty"`
	ChatScale       int    `json:"chat_scale,omitempty"`        // 0 = inherit LoggingConfig.ChatScale, or 50..300
	ScrollDirection string `json:"scroll_direction,omitempty"` // "" = inherit LoggingConfig.ChatScrollDirection, "up", or "down"
	SummaryPosition string `json:"summary_position,omitempty"` // "" = inherit LoggingConfig.SummaryPosition, "top", or "bottom"
	GroupMessages   string `json:"group_messages,omitempty"`   // "" = inherit LoggingConfig.GroupConsecutiveMessages, "on", or "off"
}

// DefaultLiveLogPresets returns the two default saved Live Log cards: "Latest Session" and "All Events".
func DefaultLiveLogPresets() []LiveLogPreset {
	return []LiveLogPreset{
		{
			ID:          "default-latest-session",
			Name:        "Latest Session",
			SessionMode: "latest",
			HideBots:    true,
			ShowSummary: true,
			Platform:    "All Platforms",
			EventType:   "All Types",
			Outcome:     "All Statuses",
		},
		{
			ID:          "default-all-events",
			Name:        "All Events",
			SessionMode: "all",
			HideBots:    true,
			ShowSummary: true,
			Platform:    "All Platforms",
			EventType:   "All Types",
			Outcome:     "All Statuses",
		},
	}
}

const (
	MicGateModeOff   = "off"
	MicGateModeDuck  = "duck"
	MicGateModePause = "pause"

	DefaultMicThresholdDB float32 = -35.0
	DefaultMicDuckLevel   float32 = 0.20
	DefaultMicReleaseMs   int     = 600

	DefaultSpatialStageWidthDeg float32 = 70.0
	MinSpatialStageWidthDeg     float32 = 30.0
	MaxSpatialStageWidthDeg     float32 = 90.0
	DefaultSpatialDistanceM     float32 = 2.5
	MinSpatialDistanceM         float32 = 1.0
	MaxSpatialDistanceM         float32 = 6.0
	DefaultSpatialRoomAmbience  float32 = 0.25
)

// NormalizeMicGateMode returns a canonical MicGateMode ("off", "duck", or "pause").
func NormalizeMicGateMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case MicGateModeDuck, "duck_volume", "attenuate":
		return MicGateModeDuck
	case MicGateModePause, "pause_speech", "hold":
		return MicGateModePause
	default:
		return MicGateModeOff
	}
}

// AudioOutputDef defines an optional named WASAPI playback output (e.g. private headphones)
// alongside the primary AudioConfig playback device.
type AudioOutputDef struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	DeviceID   string  `json:"device_id"`
	DeviceName string  `json:"device_name"`
	Volume     float32 `json:"volume"` // 0.0 to 1.0
}

// SpatialAudioConfig configures binaural 3D front-audience placement for chatter voices.
type SpatialAudioConfig struct {
	Enabled          bool    `json:"enabled,omitempty"`
	StageWidthDeg    float32 `json:"stage_width_deg,omitempty"`
	DistanceM        float32 `json:"distance_m,omitempty"`
	RoomAmbience     float32 `json:"room_ambience"`
	SpatializeAlerts bool    `json:"spatialize_alerts,omitempty"`
}

// NormalizeSpatialAudioConfig validates and clamps SpatialAudioConfig settings.
func NormalizeSpatialAudioConfig(cfg SpatialAudioConfig) SpatialAudioConfig {
	switch {
	case math.IsNaN(float64(cfg.StageWidthDeg)) || cfg.StageWidthDeg <= 0:
		cfg.StageWidthDeg = DefaultSpatialStageWidthDeg
	case cfg.StageWidthDeg < MinSpatialStageWidthDeg:
		cfg.StageWidthDeg = MinSpatialStageWidthDeg
	case cfg.StageWidthDeg > MaxSpatialStageWidthDeg:
		cfg.StageWidthDeg = MaxSpatialStageWidthDeg
	}
	switch {
	case math.IsNaN(float64(cfg.DistanceM)) || cfg.DistanceM <= 0:
		cfg.DistanceM = DefaultSpatialDistanceM
	case cfg.DistanceM < MinSpatialDistanceM:
		cfg.DistanceM = MinSpatialDistanceM
	case cfg.DistanceM > MaxSpatialDistanceM:
		cfg.DistanceM = MaxSpatialDistanceM
	}
	switch {
	case math.IsNaN(float64(cfg.RoomAmbience)):
		cfg.RoomAmbience = DefaultSpatialRoomAmbience
	case cfg.RoomAmbience < 0:
		cfg.RoomAmbience = 0
	case cfg.RoomAmbience > 1.0:
		cfg.RoomAmbience = 1.0
	}
	return cfg
}

type AudioConfig struct {
	DeviceID              string             `json:"device_id"`
	DeviceName            string             `json:"device_name"`
	Volume                float32            `json:"volume"`                             // 0.0 to 1.0
	Outputs               []AudioOutputDef   `json:"outputs,omitempty"`                  // optional named secondary playback outputs
	SpatialAudio          SpatialAudioConfig `json:"spatial_audio"`                      // binaural 3D audience spatialization
	MicGateMode           string             `json:"mic_gate_mode,omitempty"`            // "off", "duck", "pause"
	MicDeviceID           string             `json:"mic_device_id,omitempty"`            // capture device ID hex (empty = system default)
	MicDeviceName         string             `json:"mic_device_name,omitempty"`          // capture device display name
	MicThresholdDB        float32            `json:"mic_threshold_db,omitempty"`         // RMS activation threshold in dBFS (default -35.0)
	MicDuckLevel          float32            `json:"mic_duck_level,omitempty"`           // ducked volume multiplier 0.05..0.80 (default 0.20)
	MicReleaseMs          int                `json:"mic_release_ms,omitempty"`           // release hold delay in ms (default 600)
	OBSMicMuteSyncEnabled bool               `json:"obs_mic_mute_sync_enabled,omitempty"` // mute TownCrier mic across app when OBS input is muted
	OBSMicMuteSyncInput   string             `json:"obs_mic_mute_sync_input,omitempty"`   // OBS audio input name to mirror mute state from
}

// NormalizeAudioOutputs validates, deduplicates, and clamps volumes across named AudioConfig.Outputs.
func NormalizeAudioOutputs(outputs []AudioOutputDef) []AudioOutputDef {
	if len(outputs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(outputs))
	out := make([]AudioOutputDef, 0, len(outputs))
	for i, o := range outputs {
		o.ID = strings.TrimSpace(o.ID)
		o.Name = strings.TrimSpace(o.Name)
		o.DeviceID = strings.TrimSpace(o.DeviceID)
		o.DeviceName = strings.TrimSpace(o.DeviceName)
		if o.ID == "" && o.Name == "" {
			continue
		}
		if o.ID == "" {
			candidate := fmt.Sprintf("out-%d", i+1)
			for n := 1; seen[strings.ToLower(candidate)]; n++ {
				candidate = fmt.Sprintf("out-%d-%d", i+1, n)
			}
			o.ID = candidate
		}
		lowID := strings.ToLower(o.ID)
		if seen[lowID] {
			continue
		}
		seen[lowID] = true
		if o.Name == "" {
			if o.DeviceName != "" {
				o.Name = o.DeviceName
			} else {
				o.Name = o.ID
			}
		}
		switch {
		case math.IsNaN(float64(o.Volume)):
			o.Volume = 1.0
		case o.Volume < 0:
			o.Volume = 0
		case o.Volume > 1.0:
			o.Volume = 1.0
		}
		out = append(out, o)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// FindAudioOutput resolves a named secondary output by ID (case-insensitive) or Name.
func (a *AudioConfig) FindAudioOutput(idOrName string) (AudioOutputDef, bool) {
	if a == nil {
		return AudioOutputDef{}, false
	}
	clean := strings.TrimSpace(idOrName)
	if clean == "" {
		return AudioOutputDef{}, false
	}
	for _, o := range a.Outputs {
		if strings.EqualFold(strings.TrimSpace(o.ID), clean) {
			return o, true
		}
	}
	for _, o := range a.Outputs {
		if strings.EqualFold(strings.TrimSpace(o.Name), clean) {
			return o, true
		}
	}
	return AudioOutputDef{}, false
}

// EffectiveOBSMicMuteSyncEnabled reports whether app-wide OBS mic mute sync is enabled,
// checking Audio.OBSMicMuteSyncEnabled with fallback to legacy VoiceSubtitles.OBSMuteSyncEnabled.
func (c *Config) EffectiveOBSMicMuteSyncEnabled() bool {
	if c == nil {
		return false
	}
	return c.Audio.OBSMicMuteSyncEnabled || c.VoiceSubtitles.OBSMuteSyncEnabled
}

// EffectiveOBSMicMuteSyncInput returns the configured OBS audio input name for app-wide mic mute sync,
// falling back to legacy VoiceSubtitles.OBSMuteSyncInput when unset.
func (c *Config) EffectiveOBSMicMuteSyncInput() string {
	if c == nil {
		return ""
	}
	if v := strings.TrimSpace(c.Audio.OBSMicMuteSyncInput); v != "" {
		return v
	}
	return strings.TrimSpace(c.VoiceSubtitles.OBSMuteSyncInput)
}

// TTS operational output modes while the TTS engine remains warm in memory.
const (
	TTSModeAlwaysOn  = "always_on"
	TTSModeAutoIdle  = "auto_idle"
	TTSModeAlwaysOff = "always_off"

	DefaultIdleTimeoutSeconds = 15
	DefaultModeToggleHotkey   = "Ctrl+Shift+T"
	DefaultAlertCooldownMs    = 1500
)

// NormalizeTTSOutputMode returns a valid canonical TTSOutputMode, defaulting to TTSModeAlwaysOn.
func NormalizeTTSOutputMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TTSModeAutoIdle, "auto", "idle", "afk":
		return TTSModeAutoIdle
	case TTSModeAlwaysOff, "off", "disabled", "muted":
		return TTSModeAlwaysOff
	default:
		return TTSModeAlwaysOn
	}
}

// NextTTSOutputMode cycles through Always On -> Auto (AFK Idle) -> Always Off -> Always On.
func NextTTSOutputMode(current string) string {
	switch NormalizeTTSOutputMode(current) {
	case TTSModeAlwaysOn:
		return TTSModeAutoIdle
	case TTSModeAutoIdle:
		return TTSModeAlwaysOff
	default:
		return TTSModeAlwaysOn
	}
}

// MaxCustomVoiceBlends is the hard upper limit on saved or active custom voice blends.
const MaxCustomVoiceBlends = 100

// CustomVoiceBlend defines a user-created linear interpolation between two base voices of the same model family.
type CustomVoiceBlend struct {
	ID      string  `json:"id"`               // Canonical voice ID, e.g. "kokoro_blend:warm_narrator" or "supertonic_blend:calm_host"
	Name    string  `json:"name"`             // Human-readable display name
	Family  string  `json:"family"`           // Parent model family: "kokoro" or "supertonic"
	VoiceA  string  `json:"voice_a"`          // Base voice A canonical ID (weight = 1 - WeightB)
	VoiceB  string  `json:"voice_b"`          // Base voice B canonical ID (weight = WeightB)
	WeightB float32 `json:"weight_b"`         // Interpolation factor for VoiceB in [0.0, 1.0] (default 0.5)
	Gender  string  `json:"gender,omitempty"` // "", "f", "m", or "n" (empty = infer from dominant base voice)
	Pitch   float32 `json:"pitch,omitempty"`  // Optional baked-in pitch offset in semitones [-12, +12]
}

// NormalizeCustomVoiceBlends cleans, clamps, and deduplicates saved custom voice blends.
func NormalizeCustomVoiceBlends(blends []CustomVoiceBlend) []CustomVoiceBlend {
	if len(blends) == 0 {
		return nil
	}
	out := make([]CustomVoiceBlend, 0, min(len(blends), MaxCustomVoiceBlends))
	seen := make(map[string]struct{}, min(len(blends), MaxCustomVoiceBlends))
	for _, raw := range blends {
		if len(out) >= MaxCustomVoiceBlends {
			break
		}
		fam := strings.ToLower(strings.TrimSpace(raw.Family))
		switch fam {
		case "kokoro", "kokoro_intl":
			fam = "kokoro"
		case "supertonic":
			fam = "supertonic"
		default:
			continue
		}

		voiceA := strings.TrimSpace(raw.VoiceA)
		voiceB := strings.TrimSpace(raw.VoiceB)
		if voiceA == "" || voiceB == "" {
			continue
		}

		name := strings.TrimSpace(raw.Name)
		if name == "" {
			name = "Custom Voice"
		}

		prefix := "kokoro_blend:"
		if fam == "supertonic" {
			prefix = "supertonic_blend:"
		}

		rawID := strings.ToLower(strings.TrimSpace(raw.ID))
		slug := ""
		if after, ok := strings.CutPrefix(rawID, prefix); ok {
			slug = sanitizeBlendSlug(after)
		} else {
			slug = sanitizeBlendSlug(name)
		}
		if slug == "" || slug == "__preview__" {
			slug = "custom_voice"
		}

		candID := prefix + slug
		if _, exists := seen[candID]; exists {
			for n := 2; ; n++ {
				next := fmt.Sprintf("%s%s_%d", prefix, slug, n)
				if _, dup := seen[next]; !dup {
					candID = next
					break
				}
			}
		}
		seen[candID] = struct{}{}

		w := raw.WeightB
		switch {
		case math.IsNaN(float64(w)) || math.IsInf(float64(w), 0):
			w = 0.5
		case w < 0:
			w = 0
		case w > 1:
			w = 1
		}

		gender := strings.ToLower(strings.TrimSpace(raw.Gender))
		switch gender {
		case "f", "m", "n":
		default:
			gender = ""
		}

		out = append(out, CustomVoiceBlend{
			ID:      candID,
			Name:    name,
			Family:  fam,
			VoiceA:  voiceA,
			VoiceB:  voiceB,
			WeightB: w,
			Gender:  gender,
			Pitch:   ClampPitchSemitones(raw.Pitch),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeBlendSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	lastUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

type TTSConfig struct {
	Enabled               bool               `json:"enabled"`
	OutputMode            string             `json:"output_mode,omitempty"`          // "always_on", "auto_idle", "always_off"
	IdleTimeoutSeconds    int                `json:"idle_timeout_seconds,omitempty"` // seconds of keyboard/mouse inactivity before enabling TTS in auto_idle mode
	PlayAlertWhenDisabled bool               `json:"play_alert_when_disabled"`       // play chime/WAV/MP3 alert when TTS output is inactive
	AlertSoundPath        string             `json:"alert_sound_path,omitempty"`     // optional custom .wav or .mp3 file path (empty = built-in chime)
	AlertCooldownMs       int                `json:"alert_cooldown_ms,omitempty"`    // minimum interval between alert sounds in ms (default 1500)
	Preset                string             `json:"preset,omitempty"`               // "ultra_low", "fast_lean", "balanced", "beefy", "custom"
	EnabledModels         []string           `json:"enabled_models,omitempty"`       // ["kokoro", "supertonic", "kitten_mini", "kitten_nano", "piper"]
	ModelFamily           string             `json:"model_family"`                   // "kokoro"
	ModelPath             string             `json:"model_path"`
	NumThreads            int                `json:"num_threads"`
	UseGPU                bool               `json:"use_gpu"`
	KokoroComputeMode     string             `json:"kokoro_compute_mode,omitempty"` // "gpu", "cpu_fast", "cpu_low_ram"
	MaxClauseWords        int                `json:"max_clause_words,omitempty"`
	IdleUnloadMinutes     int                `json:"idle_unload_minutes,omitempty"`
	CustomBlends          []CustomVoiceBlend `json:"custom_blends,omitempty"`
}

// EffectiveEnabledModels returns the non-empty list of enabled TTS model families.
func (t TTSConfig) EffectiveEnabledModels() []string {
	if len(t.EnabledModels) > 0 {
		out := make([]string, 0, len(t.EnabledModels))
		seen := make(map[string]struct{}, len(t.EnabledModels))
		for _, m := range t.EnabledModels {
			m = strings.ToLower(strings.TrimSpace(m))
			if m == "" {
				continue
			}
			if _, ok := seen[m]; !ok {
				seen[m] = struct{}{}
				out = append(out, m)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	fam := strings.ToLower(strings.TrimSpace(t.ModelFamily))
	if fam == "" {
		fam = "kokoro"
	}
	return []string{fam}
}

// EffectiveKokoroComputeMode returns the normalized local Kokoro execution mode
// ("gpu", "cpu_fast", or "cpu_low_ram"), falling back to legacy UseGPU when unset.
func (t TTSConfig) EffectiveKokoroComputeMode() string {
	switch strings.ToLower(strings.TrimSpace(t.KokoroComputeMode)) {
	case "gpu":
		return "gpu"
	case "cpu_fast":
		return "cpu_fast"
	case "cpu_low_ram":
		return "cpu_low_ram"
	default:
		if t.UseGPU {
			return "gpu"
		}
		return "cpu_low_ram"
	}
}

// NeedsKokoroFP32 reports whether the configured Kokoro compute mode requires the FP32 model.onnx weights.
func (t TTSConfig) NeedsKokoroFP32() bool {
	mode := t.EffectiveKokoroComputeMode()
	return mode == "gpu" || mode == "cpu_fast"
}

type SafetyConfig struct {
	PanicHotkey          string   `json:"panic_hotkey"`
	ModeToggleHotkey     string   `json:"mode_toggle_hotkey,omitempty"`
	BlockDefaultBadWords bool     `json:"block_default_bad_words"`
	BlockedWords         []string `json:"blocked_words"`
}

type QueueConfig struct {
	MaxAgeSeconds    int     `json:"max_age_seconds"`
	CatchupThreshold int     `json:"catchup_threshold"`
	CatchupSpeed     float32 `json:"catchup_speed"`
}

type BotConfig struct {
	IgnoreKnownBots   bool     `json:"ignore_known_bots"`
	IgnoreBroadcaster bool     `json:"ignore_broadcaster"`
	AutoUpdate        bool     `json:"auto_update"`
	CustomBots        []string `json:"custom_bots,omitempty"`
}

const (
	IgnoreMentionsOff               = "off"
	IgnoreMentionsRepliesAndLeading = "replies_and_leading"
	IgnoreMentionsAll               = "all"

	UnknownGenderBalanced        = "balanced"
	UnknownGenderPreferFeminine  = "prefer_feminine"
	UnknownGenderPreferMasculine = "prefer_masculine"
	UnknownGenderPreferNeutral   = "prefer_neutral"
	UnknownGenderDefaultVoice    = "default_voice"

	DefaultCoalesceConsecutiveSeconds = 20
	DefaultCopypastaWindowSeconds     = 30

	MaxAutoBlendCount = 100
	AutoBlendStep     = 10
)

// NormalizeAutoBlendCount clamps the requested pre-compiled auto-blend pool size to [0, MaxAutoBlendCount].
func NormalizeAutoBlendCount(n int) int {
	if n <= 0 {
		return 0
	}
	if n >= MaxAutoBlendCount {
		return MaxAutoBlendCount
	}
	return n
}

// NormalizeUnknownGenderPolicy returns a canonical UnknownGenderPolicy ("balanced", "prefer_feminine", "prefer_masculine", "prefer_neutral", or "default_voice").
func NormalizeUnknownGenderPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case UnknownGenderPreferFeminine, "feminine", "female", "f":
		return UnknownGenderPreferFeminine
	case UnknownGenderPreferMasculine, "masculine", "male", "m":
		return UnknownGenderPreferMasculine
	case UnknownGenderPreferNeutral, "neutral", "n", "blended":
		return UnknownGenderPreferNeutral
	case UnknownGenderDefaultVoice, "default":
		return UnknownGenderDefaultVoice
	default:
		return UnknownGenderBalanced
	}
}

// NormalizeIgnoreMentionsMode returns a canonical IgnoreMentionsMode ("off", "replies_and_leading", or "all").
func NormalizeIgnoreMentionsMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case IgnoreMentionsRepliesAndLeading, "replies", "leading":
		return IgnoreMentionsRepliesAndLeading
	case IgnoreMentionsAll, "any":
		return IgnoreMentionsAll
	default:
		return IgnoreMentionsOff
	}
}

type GlobalChatRules struct {
	SpeakNames                        bool     `json:"speak_names"`
	NaturalizeNames                   bool     `json:"naturalize_names"`
	CoalesceConsecutiveSeconds        int      `json:"coalesce_consecutive_seconds,omitempty"`
	SpeakEmotes                       bool     `json:"speak_emotes"`
	DeduplicateEmotes                 bool     `json:"deduplicate_emotes"`
	StripEmotePrefixes                bool     `json:"strip_emote_prefixes"`
	MaxDuplicateWords                 int      `json:"max_duplicate_words"`
	StripZalgo                        bool     `json:"strip_zalgo"`
	StripASCIIArt                     bool     `json:"strip_ascii_art"`
	DeduplicateCopypastaWindowSeconds int      `json:"deduplicate_copypasta_window_seconds,omitempty"`
	SpeakPlatformName                 bool     `json:"speak_platform_name"`
	IgnoreMentionsMode                string   `json:"ignore_mentions_mode,omitempty"`
	AllowBroadcasterMentions          bool     `json:"allow_broadcaster_mentions,omitempty"`
	PlayAlertOnIgnoredMention         bool     `json:"play_alert_on_ignored_mention,omitempty"`
	HashChatterVoices                 bool     `json:"hash_chatter_voices,omitempty"`
	SmartGenderVoices                 bool     `json:"smart_gender_voices,omitempty"`
	UnknownGenderPolicy               string   `json:"unknown_gender_policy,omitempty"`
	DisabledChatterVoices             []string `json:"disabled_chatter_voices,omitempty"`
	AutoBlendCount                    int      `json:"auto_blend_count,omitempty"`
	AvoidReservedChatterVoices        bool     `json:"avoid_reserved_chatter_voices,omitempty"`
	DefaultVoice                      string   `json:"default_voice"`
	DefaultSpeed                      float32  `json:"default_speed"`
	DefaultPitch                      float32  `json:"default_pitch,omitempty"`
}

const (
	OverrideModeGlobal = "global"
	OverrideModeOn     = "on"
	OverrideModeOff    = "off"
	OverrideModeCustom = "custom"
)

// NormalizeBoolOverrideMode returns "global", "on", or "off".
func NormalizeBoolOverrideMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case OverrideModeOn, "true", "yes", "1":
		return OverrideModeOn
	case OverrideModeOff, "false", "no", "0":
		return OverrideModeOff
	default:
		return OverrideModeGlobal
	}
}

// BoolToOverrideMode converts a boolean to "on" or "off".
func BoolToOverrideMode(b bool) string {
	if b {
		return OverrideModeOn
	}
	return OverrideModeOff
}

// NormalizeDuplicateWordsOverrideMode returns "global", "off", "1", "2", or "3".
func NormalizeDuplicateWordsOverrideMode(mode string) string {
	clean := strings.ToLower(strings.TrimSpace(mode))
	switch clean {
	case OverrideModeOff, "-1", "unlimited":
		return OverrideModeOff
	case "1", "2", "3":
		return clean
	default:
		if n, err := strconv.Atoi(clean); err == nil && n > 0 {
			return strconv.Itoa(n)
		}
		return OverrideModeGlobal
	}
}

// DuplicateWordsToOverrideMode converts a MaxDuplicateWords integer into its explicit override mode string.
func DuplicateWordsToOverrideMode(val int) string {
	if val < 0 {
		return OverrideModeOff
	}
	if val == 0 {
		return "2"
	}
	return strconv.Itoa(val)
}

// NormalizeCoalesceOverrideMode returns "global", "off", or a positive seconds string (e.g. "10", "15", "20", "30", "60").
func NormalizeCoalesceOverrideMode(mode string) string {
	clean := strings.ToLower(strings.TrimSpace(mode))
	clean = strings.TrimSuffix(clean, "s")
	switch clean {
	case OverrideModeOff, "-1", "0", "false", "no", "disabled":
		return OverrideModeOff
	default:
		if n, err := strconv.Atoi(clean); err == nil && n > 0 {
			return strconv.Itoa(n)
		}
		return OverrideModeGlobal
	}
}

// CoalesceSecondsToOverrideMode converts a CoalesceConsecutiveSeconds integer into its explicit override mode string.
func CoalesceSecondsToOverrideMode(val int) string {
	if val < 0 {
		return OverrideModeOff
	}
	if val == 0 {
		return strconv.Itoa(DefaultCoalesceConsecutiveSeconds)
	}
	return strconv.Itoa(val)
}

// NormalizeIgnoreMentionsOverrideMode returns "global", "off", "replies_and_leading", or "all".
func NormalizeIgnoreMentionsOverrideMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case IgnoreMentionsOff:
		return IgnoreMentionsOff
	case IgnoreMentionsRepliesAndLeading, "replies", "leading":
		return IgnoreMentionsRepliesAndLeading
	case IgnoreMentionsAll, "any":
		return IgnoreMentionsAll
	default:
		return OverrideModeGlobal
	}
}

// NormalizeVoiceOverrideMode returns "global" or "custom".
func NormalizeVoiceOverrideMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), OverrideModeCustom) {
		return OverrideModeCustom
	}
	return OverrideModeGlobal
}

type PlatformOverrides struct {
	OverrideRules                 bool    `json:"override_rules,omitempty"`
	SpeakNamesMode                string  `json:"speak_names_mode,omitempty"`
	NaturalizeNamesMode           string  `json:"naturalize_names_mode,omitempty"`
	CoalesceConsecutiveMode       string  `json:"coalesce_consecutive_mode,omitempty"`
	SpeakEmotesMode               string  `json:"speak_emotes_mode,omitempty"`
	DeduplicateEmotesMode         string  `json:"deduplicate_emotes_mode,omitempty"`
	StripEmotePrefixesMode        string  `json:"strip_emote_prefixes_mode,omitempty"`
	MaxDuplicateWordsMode         string  `json:"max_duplicate_words_mode,omitempty"`
	StripZalgoMode                string  `json:"strip_zalgo_mode,omitempty"`
	StripASCIIArtMode             string  `json:"strip_ascii_art_mode,omitempty"`
	DeduplicateCopypastaMode      string  `json:"deduplicate_copypasta_mode,omitempty"`
	SpeakPlatformNameMode         string  `json:"speak_platform_name_mode,omitempty"`
	IgnoreMentionsOverride        string  `json:"ignore_mentions_override,omitempty"`
	AllowBroadcasterMentionsMode  string  `json:"allow_broadcaster_mentions_mode,omitempty"`
	PlayAlertOnIgnoredMentionMode string  `json:"play_alert_on_ignored_mention_mode,omitempty"`
	HashChatterVoicesMode         string  `json:"hash_chatter_voices_mode,omitempty"`
	SmartGenderVoicesMode         string  `json:"smart_gender_voices_mode,omitempty"`
	TranslateMode                 string  `json:"translate_mode,omitempty"`
	VoiceOverrideMode             string  `json:"voice_override_mode,omitempty"`
	SpeakNames                    bool    `json:"speak_names"`
	NaturalizeNames               bool    `json:"naturalize_names"`
	CoalesceConsecutiveSeconds    int     `json:"coalesce_consecutive_seconds,omitempty"`
	SpeakEmotes                   bool    `json:"speak_emotes"`
	DeduplicateEmotes             bool    `json:"deduplicate_emotes"`
	StripEmotePrefixes            bool    `json:"strip_emote_prefixes"`
	MaxDuplicateWords             int     `json:"max_duplicate_words"`
	SpeakPlatformName             bool    `json:"speak_platform_name"`
	IgnoreMentionsMode            string  `json:"ignore_mentions_mode,omitempty"`
	AllowBroadcasterMentions      bool    `json:"allow_broadcaster_mentions,omitempty"`
	PlayAlertOnIgnoredMention     bool    `json:"play_alert_on_ignored_mention,omitempty"`
	HashChatterVoices             bool    `json:"hash_chatter_voices,omitempty"`
	SmartGenderVoices             bool    `json:"smart_gender_voices,omitempty"`
	DefaultVoice                  string  `json:"default_voice"`
	DefaultSpeed                  float32 `json:"default_speed"`
	DefaultPitch                  float32 `json:"default_pitch,omitempty"`
}

type ReadRules struct {
	AllChat         bool     `json:"all_chat"`
	Prefix          string   `json:"prefix"`
	PrefixOnly      bool     `json:"prefix_only"`
	IgnorePrefixes  bool     `json:"ignore_prefixes"`
	IgnoredPrefixes []string `json:"ignored_prefixes"`
	RoleGated       bool     `json:"role_gated"`
	Roles           []string `json:"roles"`
	MinFanClubLevel int      `json:"min_fan_club_level,omitempty"`
	PaidOnly        bool     `json:"paid_only"`
}

type NotificationEventConfig struct {
	Enabled   bool    `json:"enabled"`
	Template  string  `json:"template"`
	Voice     string  `json:"voice"`
	Pitch     float32 `json:"pitch,omitempty"`
	SoundFile string  `json:"sound_file"`
	Threshold float64 `json:"threshold"`
}

type PlatformConfig struct {
	Enabled                  bool                               `json:"enabled"`
	EverEnabled              bool                               `json:"ever_enabled"`
	AccountName              string                             `json:"account_name"`
	TikFinityOutboundEnabled bool                               `json:"tikfinity_outbound_enabled,omitempty"`
	ReadRules                ReadRules                          `json:"read_rules"`
	CustomRewardID           string                             `json:"custom_reward_id"`
	ModCommandsEnabled       bool                               `json:"mod_commands_enabled"`
	Notifications            map[string]NotificationEventConfig `json:"notifications"`
	Overrides                PlatformOverrides                  `json:"overrides"`
}

type ViewerAccount struct {
	Platform string `json:"platform"`
	UserID   string `json:"user_id"`
}

type ViewerConfig struct {
	Platform string          `json:"platform"`
	UserID   string          `json:"user_id"`
	Accounts []ViewerAccount `json:"accounts,omitempty"`
	Voice    string          `json:"voice"`
	Speed    float32         `json:"speed"`
	Pitch    float32         `json:"pitch,omitempty"`
	Nickname string          `json:"nickname"`
	Ignored  bool            `json:"ignored"`
	Allowed  bool            `json:"allowed"`
}

// EffectiveAccounts returns all unique platform+userID pairs linked to this viewer profile.
func (v ViewerConfig) EffectiveAccounts() []ViewerAccount {
	var out []ViewerAccount
	seen := make(map[string]struct{})

	add := func(plat, uid string) {
		p := strings.ToLower(strings.TrimSpace(plat))
		u := strings.TrimSpace(uid)
		if u == "" {
			return
		}
		k := p + ":" + strings.ToLower(strings.TrimPrefix(u, "@"))
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		out = append(out, ViewerAccount{
			Platform: p,
			UserID:   u,
		})
	}

	for _, acc := range v.Accounts {
		add(acc.Platform, acc.UserID)
	}
	if v.UserID != "" {
		add(v.Platform, v.UserID)
	}
	return out
}

func normalizeHandle(s string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "@"))
}

// ViewerKey returns the canonical lowercased lookup key for a platform and user ID or username.
func ViewerKey(platform, idOrName string) string {
	return strings.ToLower(strings.TrimSpace(platform)) + ":" + strings.ToLower(strings.TrimSpace(idOrName))
}

// LookupViewerWithKey finds a ViewerConfig and its map key in viewers using case-insensitive matching
// across primary and all linked multi-platform accounts.
func LookupViewerWithKey(viewers map[string]ViewerConfig, platform, userID, userName string) (string, ViewerConfig, bool) {
	if len(viewers) == 0 {
		return "", ViewerConfig{}, false
	}

	p := strings.ToLower(strings.TrimSpace(platform))
	uID := strings.TrimSpace(userID)
	uName := strings.TrimSpace(userName)
	uIDNorm := normalizeHandle(uID)
	uNameNorm := normalizeHandle(uName)

	// 1. Direct match with canonical ViewerKey using UserID
	if uID != "" {
		k := ViewerKey(p, uID)
		if v, ok := viewers[k]; ok {
			return k, v, true
		}
	}

	// 2. Direct match with canonical ViewerKey using UserName
	if uName != "" {
		k := ViewerKey(p, uName)
		if v, ok := viewers[k]; ok {
			return k, v, true
		}
	}

	// 3. Scan all viewer profiles and their linked accounts
	targetIDKey := ""
	if uID != "" {
		targetIDKey = ViewerKey(p, uID)
	}
	targetNameKey := ""
	if uName != "" {
		targetNameKey = ViewerKey(p, uName)
	}

	for k, v := range viewers {
		kLower := strings.ToLower(k)
		if targetIDKey != "" && kLower == targetIDKey {
			return k, v, true
		}
		if targetNameKey != "" && kLower == targetNameKey {
			return k, v, true
		}

		for _, acc := range v.EffectiveAccounts() {
			if acc.Platform != "" && !strings.EqualFold(acc.Platform, p) {
				continue
			}
			accNorm := normalizeHandle(acc.UserID)
			if accNorm == "" {
				continue
			}
			if (uIDNorm != "" && accNorm == uIDNorm) || (uNameNorm != "" && accNorm == uNameNorm) {
				return k, v, true
			}
		}

		// Legacy fallback: key matches username/userID directly
		if uName != "" && strings.EqualFold(k, uName) && (strings.EqualFold(v.Platform, p) || v.Platform == "") {
			return k, v, true
		}
		if uID != "" && strings.EqualFold(k, uID) && (strings.EqualFold(v.Platform, p) || v.Platform == "") {
			return k, v, true
		}
	}

	return "", ViewerConfig{}, false
}

// LookupViewer finds a ViewerConfig in viewers using case-insensitive matching across platform, userID, and username.
func LookupViewer(viewers map[string]ViewerConfig, platform, userID, userName string) (ViewerConfig, bool) {
	_, v, ok := LookupViewerWithKey(viewers, platform, userID, userName)
	return v, ok
}

// NormalizeWindowSize clamps non-zero window dimensions to sensible bounds, defaulting <= 0 to 1200x820.
func NormalizeWindowSize(w, h int) (int, int) {
	switch {
	case w <= 0:
		w = DefaultWindowWidth
	case w < MinWindowWidth:
		w = MinWindowWidth
	case w > MaxWindowWidth:
		w = MaxWindowWidth
	}
	switch {
	case h <= 0:
		h = DefaultWindowHeight
	case h < MinWindowHeight:
		h = MinWindowHeight
	case h > MaxWindowHeight:
		h = MaxWindowHeight
	}
	return w, h
}

// DefaultConfig returns a new Config initialized with production defaults.
func DefaultConfig() *Config {
	keepInTray := true
	return &Config{
		Version:             CurrentVersion,
		LoadedSchemaVersion: CurrentVersion,
		UIScale:             "1.0",
		WindowWidth:         DefaultWindowWidth,
		WindowHeight:        DefaultWindowHeight,
		WindowMaximized:     false,
		Tray: TrayConfig{
			KeepInTrayOnClose:    &keepInTray,
			StartMinimizedToTray: false,
		},
		Update: UpdateConfig{
			CheckOnStartup: true,
		},
		Audio: AudioConfig{
			DeviceID:   "",
			DeviceName: "",
			Volume:     1.0,
			SpatialAudio: SpatialAudioConfig{
				Enabled:          false,
				StageWidthDeg:    DefaultSpatialStageWidthDeg,
				DistanceM:        DefaultSpatialDistanceM,
				RoomAmbience:     DefaultSpatialRoomAmbience,
				SpatializeAlerts: false,
			},
			MicGateMode:    MicGateModeOff,
			MicDeviceID:    "",
			MicDeviceName:  "",
			MicThresholdDB: DefaultMicThresholdDB,
			MicDuckLevel:   DefaultMicDuckLevel,
			MicReleaseMs:   DefaultMicReleaseMs,
		},
		TTS: TTSConfig{
			Enabled:               true,
			OutputMode:            TTSModeAlwaysOn,
			IdleTimeoutSeconds:    DefaultIdleTimeoutSeconds,
			PlayAlertWhenDisabled: true,
			AlertSoundPath:        "",
			AlertCooldownMs:       DefaultAlertCooldownMs,
			Preset:                "fast_lean",
			EnabledModels:         []string{"supertonic"},
			ModelFamily:           "supertonic",
			ModelPath:             "",
			NumThreads:            4,
			UseGPU:                false,
			MaxClauseWords:        12,
			IdleUnloadMinutes:     0,
		},
		Safety: SafetyConfig{
			PanicHotkey:          "Ctrl+Shift+M",
			ModeToggleHotkey:     DefaultModeToggleHotkey,
			BlockDefaultBadWords: true,
			BlockedWords:         []string{},
		},
		Queue: QueueConfig{
			MaxAgeSeconds:    30,
			CatchupThreshold: 5,
			CatchupSpeed:     1.3,
		},
		Bots: BotConfig{
			IgnoreKnownBots: true,
			AutoUpdate:      false,
		},
		Logging: LoggingConfig{
			Enabled:                    true,
			Backend:                    "sqlite",
			DBPath:                     "",
			ChatRetentionDays:          30,
			EventRetentionDays:         90,
			ChatScale:                  100,
			AnimateEmotes:              true,
			SessionResumeWindowMinutes: 60,
			LiveLogs:                   DefaultLiveLogPresets(),
		},
		WebSocket: WebSocketConfig{
			Enabled:   true,
			Host:                DefaultWebSocketHost,
			Port:                DefaultWebSocketPort,
			AuthToken:           "",
			PluginOverlayStyles: make(map[string]PluginOverlayStyle),
		},
		Remote: DefaultRemoteConfig(),
		Translation: TranslationConfig{
			Enabled:              false,
			RoutingMode:          TranslationRoutingPriority,
			PlayChimeBeforeSpeak: true,
			ChimeSoundPath:       "",
			Providers:            DefaultTranslationProviders(),
			Provider:             TranslationProviderMyMemory,
			TargetLang:           DefaultTranslationTargetLang,
			MinConfidence:        DefaultTranslationMinConfidence,
		},
		VoiceSubtitles: VoiceSubtitlesConfig{
			Enabled:            false,
			ModelFamily:        DefaultVoiceSubtitleModel,
			ComputeDevice:      "auto",
			UseGPU:             true,
			NumThreads:         0,
			VadThreshold:       DefaultVoiceSubtitleVadThresh,
			MinSilenceMs:       DefaultVoiceSubtitleMinSilence,
			MaxSpeechSeconds:   DefaultVoiceSubtitleMaxSpeech,
			PartialIntervalMs:  DefaultVoiceSubtitlePartialMs,
			IdleUnloadMinutes:  0,
			SpokenLanguages:    []string{"en", "tl"},
			TargetLanguages:    []string{"en", "tl", "ja"},
			OverlayPosition:    "bottom",
			OverlayAlign:       "center",
			OverlayFadeSeconds: DefaultVoiceSubtitleFadeSeconds,
			OverlayScale:       DefaultVoiceSubtitleScale,
			OverlayMaxLines:    DefaultVoiceSubtitleMaxLines,
		},
		Plugins: PluginsConfig{
			Enabled:             true,
			TrustedNative:       make(map[string]TrustedNativePlugin),
			PluginSettings:      make(map[string]map[string]any),
			ApprovedExportPaths: make(map[string]map[string]string),
		},
		Bot: DefaultBotAutomationConfig(),
		GlobalChatRules: GlobalChatRules{
			SpeakNames:                        true,
			NaturalizeNames:                   true,
			CoalesceConsecutiveSeconds:        DefaultCoalesceConsecutiveSeconds,
			SpeakEmotes:                       false,
			DeduplicateEmotes:                 true,
			StripEmotePrefixes:                true,
			MaxDuplicateWords:                 2,
			StripZalgo:                        true,
			StripASCIIArt:                     true,
			DeduplicateCopypastaWindowSeconds: DefaultCopypastaWindowSeconds,
			SpeakPlatformName:                 false,
			HashChatterVoices:                 false,
			SmartGenderVoices:                 true,
			UnknownGenderPolicy:               UnknownGenderBalanced,
			DefaultVoice:                      "supertonic:f1",
			DefaultSpeed:                      1.0,
		},
		Viewers: make(map[string]ViewerConfig),
		Platforms: map[string]PlatformConfig{
			"twitch": {
				Enabled:     false,
				EverEnabled: true, // Twitch is MVP, visible by default
				AccountName: "",
				ReadRules: ReadRules{
					AllChat:         true,
					Prefix:          "!tts",
					PrefixOnly:      false,
					IgnorePrefixes:  true,
					IgnoredPrefixes: []string{"!"},
					RoleGated:       false,
					Roles:           []string{"broadcaster", "mod", "vip", "subscriber"},
					PaidOnly:        false,
				},
				CustomRewardID:     "",
				ModCommandsEnabled: false,
				Notifications: map[string]NotificationEventConfig{
					"follow": {
						Enabled:   false,
						Template:  "{user} is now following!",
						Voice:     "",
						Threshold: 0,
					},
					"sub": {
						Enabled:   true,
						Template:  "{user} just subscribed!",
						Voice:     "",
						Threshold: 0,
					},
					"resub": {
						Enabled:   true,
						Template:  "{user} resubscribed for {months} months! {message}",
						Voice:     "",
						Threshold: 0,
					},
					"gift_sub": {
						Enabled:   true,
						Template:  "{user} gifted {count} subscriptions!",
						Voice:     "",
						Threshold: 1,
					},
					"sub_upgrade": {
						Enabled:   true,
						Template:  "{user} upgraded their subscription! {message}",
						Voice:     "",
						Threshold: 0,
					},
					"watch_streak": {
						Enabled:   true,
						Template:  "{user} is on a {count} stream watch streak! {message}",
						Voice:     "",
						Threshold: 0,
					},
					"cheer": {
						Enabled:   true,
						Template:  "{user} cheered {bits} bits: {message}",
						Voice:     "",
						Threshold: 100,
					},
					"bits_badge_tier": {
						Enabled:   true,
						Template:  "{user} unlocked the {amount} bits badge! {message}",
						Voice:     "",
						Threshold: 0,
					},
					"raid": {
						Enabled:   true,
						Template:  "{user} raided with {viewers} viewers!",
						Voice:     "",
						Threshold: 5,
					},
					"outgoing_raid": {
						Enabled:   true,
						Template:  "Raiding {user} with {viewers} viewers!",
						Voice:     "",
						Threshold: 0,
					},
					"redemption": {
						Enabled:   true,
						Template:  "{user} redeemed {reward}: {message}",
						Voice:     "",
						Threshold: 0,
					},
					"charity_donation": {
						Enabled:   true,
						Template:  "{user} donated {amount} {currency} to {reward}! {message}",
						Voice:     "",
						Threshold: 0,
					},
					"announcement": {
						Enabled:   false,
						Template:  "Announcement from {user}: {message}",
						Voice:     "",
						Threshold: 0,
					},
				},
				Overrides: PlatformOverrides{
					OverrideRules:              false,
					SpeakNames:                 true,
					NaturalizeNames:            true,
					CoalesceConsecutiveSeconds: DefaultCoalesceConsecutiveSeconds,
					SpeakEmotes:                false,
					DeduplicateEmotes:          true,
					StripEmotePrefixes:         true,
					MaxDuplicateWords:          2,
					SpeakPlatformName:          false,
					DefaultVoice:               "",
					DefaultSpeed:               1.0,
				},
			},
			"youtube": {
				Enabled:     false,
				EverEnabled: true,
				AccountName: "",
				ReadRules: ReadRules{
					AllChat:         true,
					Prefix:          "!tts",
					PrefixOnly:      false,
					IgnorePrefixes:  true,
					IgnoredPrefixes: []string{"!"},
					RoleGated:       false,
					Roles:           []string{"broadcaster", "mod", "vip", "subscriber"},
					PaidOnly:        false,
				},
				ModCommandsEnabled: false,
				Notifications: map[string]NotificationEventConfig{
					"super_chat": {
						Enabled:   true,
						Template:  "{user} sent {amount} {currency}! {message}",
						Voice:     "",
						Threshold: 0,
					},
					"super_sticker": {
						Enabled:   true,
						Template:  "{user} sent a {amount} {currency} super sticker!",
						Voice:     "",
						Threshold: 0,
					},
					"gift": {
						Enabled:   true,
						Template:  "{user} sent {gift}!",
						Voice:     "",
						Threshold: 0,
					},
					"sub": {
						Enabled:   true,
						Template:  "{user} just became a member!",
						Voice:     "",
						Threshold: 0,
					},
					"resub": {
						Enabled:   true,
						Template:  "{user} has been a member for {months} months! {message}",
						Voice:     "",
						Threshold: 0,
					},
					"gift_sub": {
						Enabled:   true,
						Template:  "{user} gifted {count} memberships!",
						Voice:     "",
						Threshold: 0,
					},
					"gift_redemption": {
						Enabled:   false,
						Template:  "{user} received a gift membership from {recipient}!",
						Voice:     "",
						Threshold: 0,
					},
					"raid": {
						Enabled:   true,
						Template:  "{user} raided with a live redirect!",
						Voice:     "",
						Threshold: 0,
					},
					"charity_donation": {
						Enabled:   true,
						Template:  "{user} donated {amount} {currency}! {message}",
						Voice:     "",
						Threshold: 0,
					},
				},
				Overrides: PlatformOverrides{
					OverrideRules:              false,
					SpeakNames:                 true,
					NaturalizeNames:            true,
					CoalesceConsecutiveSeconds: DefaultCoalesceConsecutiveSeconds,
					SpeakEmotes:                false,
					DeduplicateEmotes:          true,
					StripEmotePrefixes:         true,
					MaxDuplicateWords:          2,
					SpeakPlatformName:          false,
					DefaultVoice:               "",
					DefaultSpeed:               1.0,
				},
			},
			"tiktok": {
				Enabled:     false,
				EverEnabled: true,
				AccountName: "",
				ReadRules: ReadRules{
					AllChat:         true,
					Prefix:          "!tts",
					PrefixOnly:      false,
					IgnorePrefixes:  true,
					IgnoredPrefixes: []string{"!"},
					RoleGated:       false,
					Roles:           []string{"broadcaster", "mod", "vip", "subscriber"},
					MinFanClubLevel: 1,
					PaidOnly:        false,
				},
				ModCommandsEnabled: false,
				Notifications: map[string]NotificationEventConfig{
					"gift": {
						Enabled:   true,
						Template:  "{user} sent {count} {gift}!",
						Voice:     "",
						Threshold: 0,
					},
					"sub": {
						Enabled:   true,
						Template:  "{user} became a Super Fan!",
						Voice:     "",
						Threshold: 0,
					},
					"resub": {
						Enabled:   true,
						Template:  "{user} has been a Super Fan for {months} months!",
						Voice:     "",
						Threshold: 0,
					},
					"gift_sub": {
						Enabled:   true,
						Template:  "{user} gifted {count} Super Fan memberships!",
						Voice:     "",
						Threshold: 1,
					},
					"follow": {
						Enabled:   false,
						Template:  "{user} followed on TikTok!",
						Voice:     "",
						Threshold: 0,
					},
					"share": {
						Enabled:   false,
						Template:  "{user} shared the stream!",
						Voice:     "",
						Threshold: 0,
					},
				},
				Overrides: PlatformOverrides{
					OverrideRules:              false,
					SpeakNames:                 true,
					NaturalizeNames:            true,
					CoalesceConsecutiveSeconds: DefaultCoalesceConsecutiveSeconds,
					SpeakEmotes:                false,
					DeduplicateEmotes:          true,
					StripEmotePrefixes:         true,
					MaxDuplicateWords:          2,
					SpeakPlatformName:          false,
					DefaultVoice:               "",
					DefaultSpeed:               1.0,
				},
			},
			"kick": {
				Enabled:     false,
				EverEnabled: true,
				AccountName: "",
				ReadRules: ReadRules{
					AllChat:         true,
					Prefix:          "!tts",
					PrefixOnly:      false,
					IgnorePrefixes:  true,
					IgnoredPrefixes: []string{"!"},
					RoleGated:       false,
					Roles:           []string{"broadcaster", "mod", "vip", "og", "subscriber"},
					PaidOnly:        false,
				},
				ModCommandsEnabled: false,
				Notifications: map[string]NotificationEventConfig{
					"follow": {
						Enabled:   false,
						Template:  "{user} followed on Kick!",
						Voice:     "",
						Threshold: 0,
					},
					"sub": {
						Enabled:   true,
						Template:  "{user} just subscribed on Kick!",
						Voice:     "",
						Threshold: 0,
					},
					"resub": {
						Enabled:   true,
						Template:  "{user} resubscribed for {months} months!",
						Voice:     "",
						Threshold: 0,
					},
					"gift_sub": {
						Enabled:   true,
						Template:  "{user} gifted {count} subscriptions!",
						Voice:     "",
						Threshold: 1,
					},
					"raid": {
						Enabled:   true,
						Template:  "{user} hosted with {viewers} viewers!",
						Voice:     "",
						Threshold: 1,
					},
					"gift": {
						Enabled:   true,
						Template:  "{user} sent {count} {gift}: {message}",
						Voice:     "",
						Threshold: 1,
					},
					"redemption": {
						Enabled:   true,
						Template:  "{user} redeemed {reward}: {message}",
						Voice:     "",
						Threshold: 0,
					},
				},
				Overrides: PlatformOverrides{
					OverrideRules:              false,
					SpeakNames:                 true,
					NaturalizeNames:            true,
					CoalesceConsecutiveSeconds: DefaultCoalesceConsecutiveSeconds,
					SpeakEmotes:                false,
					DeduplicateEmotes:          true,
					StripEmotePrefixes:         true,
					MaxDuplicateWords:          2,
					SpeakPlatformName:          false,
					DefaultVoice:               "",
					DefaultSpeed:               1.0,
				},
			},
		},
	}
}

// ConfigPath returns the standard configuration file path on the host system.
func ConfigPath() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("user config dir: %w", err)
	}
	return filepath.Join(configDir, "com.github.mrpoundsign.towncrier", "config.json"), nil
}

// EffectiveChatRules returns effective chat rules for a platform, taking per-setting platform overrides into account.
func (c *Config) EffectiveChatRules(platform string) (speakNames, speakEmotes, deduplicateEmotes bool, maxDuplicateWords int, speakPlatformName bool, voice string, speed float32) {
	speakNames = c.GlobalChatRules.SpeakNames
	speakEmotes = c.GlobalChatRules.SpeakEmotes
	deduplicateEmotes = c.GlobalChatRules.DeduplicateEmotes
	maxDuplicateWords = c.GlobalChatRules.MaxDuplicateWords
	speakPlatformName = c.GlobalChatRules.SpeakPlatformName
	voice = c.GlobalChatRules.DefaultVoice
	speed = c.GlobalChatRules.DefaultSpeed

	p, ok := c.Platforms[platform]
	if !ok {
		return speakNames, speakEmotes, deduplicateEmotes, maxDuplicateWords, speakPlatformName, voice, speed
	}
	ov := p.Overrides

	switch NormalizeBoolOverrideMode(ov.SpeakNamesMode) {
	case OverrideModeOn:
		speakNames = true
	case OverrideModeOff:
		speakNames = false
	default:
		if ov.OverrideRules {
			speakNames = ov.SpeakNames
		}
	}

	switch NormalizeBoolOverrideMode(ov.SpeakEmotesMode) {
	case OverrideModeOn:
		speakEmotes = true
	case OverrideModeOff:
		speakEmotes = false
	default:
		if ov.OverrideRules {
			speakEmotes = ov.SpeakEmotes
		}
	}

	switch NormalizeBoolOverrideMode(ov.DeduplicateEmotesMode) {
	case OverrideModeOn:
		deduplicateEmotes = true
	case OverrideModeOff:
		deduplicateEmotes = false
	default:
		if ov.OverrideRules {
			deduplicateEmotes = ov.DeduplicateEmotes
		}
	}

	switch dupMode := NormalizeDuplicateWordsOverrideMode(ov.MaxDuplicateWordsMode); dupMode {
	case OverrideModeOff:
		maxDuplicateWords = -1
	case OverrideModeGlobal:
		if ov.OverrideRules {
			maxDuplicateWords = ov.MaxDuplicateWords
		}
	default:
		if n, err := strconv.Atoi(dupMode); err == nil {
			maxDuplicateWords = n
		}
	}

	switch NormalizeBoolOverrideMode(ov.SpeakPlatformNameMode) {
	case OverrideModeOn:
		speakPlatformName = true
	case OverrideModeOff:
		speakPlatformName = false
	default:
		if ov.OverrideRules {
			speakPlatformName = ov.SpeakPlatformName
		}
	}

	if NormalizeVoiceOverrideMode(ov.VoiceOverrideMode) == OverrideModeCustom || ov.OverrideRules {
		if ov.DefaultVoice != "" {
			voice = ov.DefaultVoice
		}
		if ov.DefaultSpeed > 0 {
			speed = ov.DefaultSpeed
		}
	}

	return speakNames, speakEmotes, deduplicateEmotes, maxDuplicateWords, speakPlatformName, voice, speed
}

// EffectiveChatPitch returns the effective base TTS pitch offset in semitones [-12, +12] for a platform,
// inheriting GlobalChatRules.DefaultPitch unless the platform specifies a custom voice override.
func (c *Config) EffectiveChatPitch(platform string) float32 {
	if c == nil {
		return 0
	}
	pitch := ClampPitchSemitones(c.GlobalChatRules.DefaultPitch)
	if p, ok := c.Platforms[platform]; ok {
		ov := p.Overrides
		if NormalizeVoiceOverrideMode(ov.VoiceOverrideMode) == OverrideModeCustom || ov.OverrideRules {
			pitch = ClampPitchSemitones(ov.DefaultPitch)
		}
	}
	return pitch
}

// EffectiveNaturalizeNames reports whether automatic username naturalization is enabled for a platform,
// taking per-setting platform overrides into account.
func (c *Config) EffectiveNaturalizeNames(platform string) bool {
	if c == nil {
		return true
	}
	val := c.GlobalChatRules.NaturalizeNames
	if p, ok := c.Platforms[platform]; ok {
		ov := p.Overrides
		switch NormalizeBoolOverrideMode(ov.NaturalizeNamesMode) {
		case OverrideModeOn:
			val = true
		case OverrideModeOff:
			val = false
		default:
			if ov.OverrideRules {
				val = ov.NaturalizeNames
			}
		}
	}
	return val
}

// EffectiveStripEmotePrefixes reports whether Twitch emote prefix stripping is enabled for a platform,
// taking per-setting platform overrides into account.
func (c *Config) EffectiveStripEmotePrefixes(platform string) bool {
	if c == nil {
		return true
	}
	val := c.GlobalChatRules.StripEmotePrefixes
	if p, ok := c.Platforms[platform]; ok {
		ov := p.Overrides
		switch NormalizeBoolOverrideMode(ov.StripEmotePrefixesMode) {
		case OverrideModeOn:
			val = true
		case OverrideModeOff:
			val = false
		}
	}
	return val
}

// EffectiveCoalesceSeconds returns the effective consecutive-speaker coalescing window in seconds
// for a platform (or 0 when disabled), taking per-setting platform overrides into account.
func (c *Config) EffectiveCoalesceSeconds(platform string) int {
	if c == nil {
		return DefaultCoalesceConsecutiveSeconds
	}
	speakNames, _, _, _, _, _, _ := c.EffectiveChatRules(platform)
	if !speakNames {
		return 0
	}
	val := c.GlobalChatRules.CoalesceConsecutiveSeconds
	if val == 0 {
		val = DefaultCoalesceConsecutiveSeconds
	}

	if p, ok := c.Platforms[platform]; ok {
		ov := p.Overrides
		switch mode := NormalizeCoalesceOverrideMode(ov.CoalesceConsecutiveMode); mode {
		case OverrideModeOff:
			val = -1
		case OverrideModeGlobal:
			if ov.OverrideRules && ov.CoalesceConsecutiveSeconds != 0 {
				val = ov.CoalesceConsecutiveSeconds
			}
		default:
			if n, err := strconv.Atoi(mode); err == nil {
				val = n
			}
		}
	}

	if val < 0 {
		return 0
	}
	return val
}

// EffectiveMentionRules returns the effective @mention and reply filtering rules for a platform,
// taking per-setting platform overrides into account.
func (c *Config) EffectiveMentionRules(platform string) (mode string, allowBroadcaster bool, playAlert bool) {
	mode = NormalizeIgnoreMentionsMode(c.GlobalChatRules.IgnoreMentionsMode)
	allowBroadcaster = c.GlobalChatRules.AllowBroadcasterMentions
	playAlert = c.GlobalChatRules.PlayAlertOnIgnoredMention

	p, ok := c.Platforms[platform]
	if !ok {
		return mode, allowBroadcaster, playAlert
	}
	ov := p.Overrides

	switch mentionMode := NormalizeIgnoreMentionsOverrideMode(ov.IgnoreMentionsOverride); mentionMode {
	case IgnoreMentionsOff, IgnoreMentionsRepliesAndLeading, IgnoreMentionsAll:
		mode = mentionMode
	default:
		if ov.OverrideRules {
			mode = NormalizeIgnoreMentionsMode(ov.IgnoreMentionsMode)
		}
	}

	switch NormalizeBoolOverrideMode(ov.AllowBroadcasterMentionsMode) {
	case OverrideModeOn:
		allowBroadcaster = true
	case OverrideModeOff:
		allowBroadcaster = false
	default:
		if ov.OverrideRules {
			allowBroadcaster = ov.AllowBroadcasterMentions
		}
	}

	switch NormalizeBoolOverrideMode(ov.PlayAlertOnIgnoredMentionMode) {
	case OverrideModeOn:
		playAlert = true
	case OverrideModeOff:
		playAlert = false
	default:
		if ov.OverrideRules {
			playAlert = ov.PlayAlertOnIgnoredMention
		}
	}

	return mode, allowBroadcaster, playAlert
}

// EffectiveChatterVoiceRules reports whether automatic deterministic chatter voice assignment and
// smart gender detection are enabled for a platform, taking per-platform overrides into account.
func (c *Config) EffectiveChatterVoiceRules(platform string) (hashVoices bool, smartGender bool) {
	if c == nil {
		return false, true
	}
	hashVoices = c.GlobalChatRules.HashChatterVoices
	smartGender = c.GlobalChatRules.SmartGenderVoices

	if p, ok := c.Platforms[platform]; ok {
		ov := p.Overrides
		switch NormalizeBoolOverrideMode(ov.HashChatterVoicesMode) {
		case OverrideModeOn:
			hashVoices = true
		case OverrideModeOff:
			hashVoices = false
		default:
			if ov.OverrideRules {
				hashVoices = ov.HashChatterVoices
			}
		}

		switch NormalizeBoolOverrideMode(ov.SmartGenderVoicesMode) {
		case OverrideModeOn:
			smartGender = true
		case OverrideModeOff:
			smartGender = false
		default:
			if ov.OverrideRules {
				smartGender = ov.SmartGenderVoices
			}
		}
	}
	return hashVoices, smartGender
}

// EffectiveTranslationEnabled reports whether foreign chat translation is enabled for a platform,
// taking per-platform TranslateMode ("global", "on", "off") into account.
func (c *Config) EffectiveTranslationEnabled(platform string) bool {
	if c == nil {
		return false
	}
	if p, ok := c.Platforms[platform]; ok {
		switch NormalizeBoolOverrideMode(p.Overrides.TranslateMode) {
		case OverrideModeOn:
			return true
		case OverrideModeOff:
			return false
		}
	}
	return c.Translation.Enabled
}

// EffectiveAntiSpamRules returns the effective Zalgo stripping, Braille/ASCII art stripping, and
// sliding-window copypasta deduplication window in seconds (or 0 when disabled) for a platform,
// taking per-platform override modes into account.
func (c *Config) EffectiveAntiSpamRules(platform string) (stripZalgo, stripASCIIArt bool, copypastaWindowSeconds int) {
	if c == nil {
		return true, true, DefaultCopypastaWindowSeconds
	}
	stripZalgo = c.GlobalChatRules.StripZalgo
	stripASCIIArt = c.GlobalChatRules.StripASCIIArt
	copypastaWindowSeconds = c.GlobalChatRules.DeduplicateCopypastaWindowSeconds
	if copypastaWindowSeconds == 0 {
		copypastaWindowSeconds = DefaultCopypastaWindowSeconds
	}

	if p, ok := c.Platforms[platform]; ok {
		ov := p.Overrides
		switch NormalizeBoolOverrideMode(ov.StripZalgoMode) {
		case OverrideModeOn:
			stripZalgo = true
		case OverrideModeOff:
			stripZalgo = false
		}

		switch NormalizeBoolOverrideMode(ov.StripASCIIArtMode) {
		case OverrideModeOn:
			stripASCIIArt = true
		case OverrideModeOff:
			stripASCIIArt = false
		}

		switch mode := NormalizeCoalesceOverrideMode(ov.DeduplicateCopypastaMode); mode {
		case OverrideModeOff:
			copypastaWindowSeconds = -1
		case OverrideModeGlobal:
			// inherit global
		default:
			if n, err := strconv.Atoi(mode); err == nil {
				copypastaWindowSeconds = n
			}
		}
	}

	if copypastaWindowSeconds < 0 {
		copypastaWindowSeconds = 0
	}
	return stripZalgo, stripASCIIArt, copypastaWindowSeconds
}

// Clone creates a deep copy of the Config without JSON serialization overhead.
func (c *Config) Clone() *Config {
	if c == nil {
		return DefaultConfig()
	}
	clone := *c
	if c.Tray.KeepInTrayOnClose != nil {
		kit := *c.Tray.KeepInTrayOnClose
		clone.Tray.KeepInTrayOnClose = &kit
	}
	clone.Audio.Outputs = slices.Clone(c.Audio.Outputs)
	clone.TTS.EnabledModels = slices.Clone(c.TTS.EnabledModels)
	clone.TTS.CustomBlends = slices.Clone(c.TTS.CustomBlends)
	clone.Remote.TTSModels = slices.Clone(c.Remote.TTSModels)
	clone.GlobalChatRules.DisabledChatterVoices = slices.Clone(c.GlobalChatRules.DisabledChatterVoices)
	clone.Safety.BlockedWords = slices.Clone(c.Safety.BlockedWords)
	clone.Bots.CustomBots = slices.Clone(c.Bots.CustomBots)
	clone.Logging.LiveLogs = slices.Clone(c.Logging.LiveLogs)
	if c.Logging.UseChatOverlayStyle != nil {
		uc := *c.Logging.UseChatOverlayStyle
		clone.Logging.UseChatOverlayStyle = &uc
	}
	clone.Translation.Providers = slices.Clone(c.Translation.Providers)
	clone.Translation.IgnorePhrases = slices.Clone(c.Translation.IgnorePhrases)
	if c.VoiceDetection.Enabled != nil {
		vd := *c.VoiceDetection.Enabled
		clone.VoiceDetection.Enabled = &vd
	}
	if c.VoiceDetection.WakeSoundEnabled != nil {
		ws := *c.VoiceDetection.WakeSoundEnabled
		clone.VoiceDetection.WakeSoundEnabled = &ws
	}
	if c.VoiceSubtitles.LivePartials != nil {
		lp := *c.VoiceSubtitles.LivePartials
		clone.VoiceSubtitles.LivePartials = &lp
	}
	clone.VoiceSubtitles.SpokenLanguages = slices.Clone(c.VoiceSubtitles.SpokenLanguages)
	clone.VoiceSubtitles.TargetLanguages = slices.Clone(c.VoiceSubtitles.TargetLanguages)
	clone.VoiceSubtitles.VocabularyTerms = slices.Clone(c.VoiceSubtitles.VocabularyTerms)
	clone.VoiceSubtitles.VocabularyAliases = slices.Clone(c.VoiceSubtitles.VocabularyAliases)
	if c.VoiceSubtitles.AutoSeedChatters != nil {
		asc := *c.VoiceSubtitles.AutoSeedChatters
		clone.VoiceSubtitles.AutoSeedChatters = &asc
	}
	if c.VoiceSubtitles.AutoSeedVoiceCommands != nil {
		asvc := *c.VoiceSubtitles.AutoSeedVoiceCommands
		clone.VoiceSubtitles.AutoSeedVoiceCommands = &asvc
	}
	clone.Plugins.ExtraPaths = slices.Clone(c.Plugins.ExtraPaths)
	clone.Plugins.DisabledPlugins = slices.Clone(c.Plugins.DisabledPlugins)
	if c.Plugins.TrustedNative != nil {
		clone.Plugins.TrustedNative = maps.Clone(c.Plugins.TrustedNative)
	}
	if c.WebSocket.PluginOverlayStyles != nil {
		clone.WebSocket.PluginOverlayStyles = make(map[string]PluginOverlayStyle, len(c.WebSocket.PluginOverlayStyles))
		for k, st := range c.WebSocket.PluginOverlayStyles {
			if st.Values != nil {
				st.Values = maps.Clone(st.Values)
			}
			clone.WebSocket.PluginOverlayStyles[k] = st
		}
	}
	if c.Plugins.PluginSettings != nil {
		clone.Plugins.PluginSettings = make(map[string]map[string]any, len(c.Plugins.PluginSettings))
		for k, ps := range c.Plugins.PluginSettings {
			clone.Plugins.PluginSettings[k] = maps.Clone(ps)
		}
	}
	if c.Plugins.ApprovedExportPaths != nil {
		clone.Plugins.ApprovedExportPaths = make(map[string]map[string]string, len(c.Plugins.ApprovedExportPaths))
		for k, ap := range c.Plugins.ApprovedExportPaths {
			clone.Plugins.ApprovedExportPaths[k] = maps.Clone(ap)
		}
	}
	clone.Bot = cloneBotAutomationConfig(c.Bot)

	if c.Viewers != nil {
		clone.Viewers = make(map[string]ViewerConfig, len(c.Viewers))
		for k, v := range c.Viewers {
			v.Accounts = slices.Clone(v.Accounts)
			clone.Viewers[k] = v
		}
	}

	if c.Platforms != nil {
		clone.Platforms = make(map[string]PlatformConfig, len(c.Platforms))
		for k, p := range c.Platforms {
			p.ReadRules.IgnoredPrefixes = slices.Clone(p.ReadRules.IgnoredPrefixes)
			p.ReadRules.Roles = slices.Clone(p.ReadRules.Roles)
			if p.Notifications != nil {
				p.Notifications = maps.Clone(p.Notifications)
			}
			clone.Platforms[k] = p
		}
	}

	return &clone
}

var fileLock sync.Mutex

// Load loads the configuration from the given file path.
// The file path must be explicitly provided and non-empty.
// If the file does not exist, DefaultConfig() is returned.
func Load(path string) (*Config, error) {
	if path == "" {
		return nil, errors.New("cannot load config: explicit path must be provided")
	}

	fileLock.Lock()
	defer fileLock.Unlock()

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Migration fallback: check if legacy config exists
			if configDir, errDir := os.UserConfigDir(); errDir == nil {
				candidates := []string{
					filepath.Join(configDir, "TownCrier", "config.json"),
					filepath.Join(configDir, "com.github.mrpoundsign.octochorpebot", "config.json"),
					filepath.Join(configDir, "OctochorpeBot", "config.json"),
				}
				for _, legacyPath := range candidates {
					if legacyData, errLegacy := os.ReadFile(legacyPath); errLegacy == nil {
						cfg := DefaultConfig()
						cfg.TTS.Preset = ""
						cfg.TTS.EnabledModels = nil
						cfg.Translation.Providers = nil
						cfg.VoiceSubtitles.SpokenLanguages = nil
						cfg.VoiceSubtitles.TargetLanguages = nil
						cfg.Bot.DeckExportMigrated = false
						if errParse := json.Unmarshal(legacyData, cfg); errParse == nil {
							_ = migrate(cfg)
							// Migrate immediately to the new location
							_ = saveLocked(path, cfg)
							return cfg, nil
						}
					}
				}
			}
			return DefaultConfig(), nil
		}
		return nil, fmt.Errorf("read config file: %w", err)
	}

	cfg := DefaultConfig()
	cfg.Version = 0
	cfg.TTS.Preset = ""
	cfg.TTS.EnabledModels = nil
	cfg.Translation.Providers = nil
	cfg.VoiceSubtitles.SpokenLanguages = nil
	cfg.VoiceSubtitles.TargetLanguages = nil
	cfg.Bot.DeckExportMigrated = false
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config json: %w", err)
	}

	needsDeckExportSave := !cfg.Bot.DeckExportMigrated && len(cfg.Bot.Actions) > 0

	rawVersion := cfg.Version
	if rawVersion <= 0 {
		rawVersion = 1
	}
	cfg.LoadedSchemaVersion = rawVersion

	if rawVersion < CurrentVersion {
		if err := createPreMigrationConfigBackup(path, data, rawVersion); err != nil {
			return nil, fmt.Errorf("backup config before schema migration: %w", err)
		}
	}

	if err := migrate(cfg); err != nil {
		return nil, fmt.Errorf("migrate config: %w", err)
	}

	if rawVersion < CurrentVersion || needsDeckExportSave {
		_ = saveLocked(path, cfg)
	}

	return cfg, nil
}

// Save atomically writes the configuration to the specified path.
// It writes to a temporary file in the same directory first, then renames.
func Save(path string, cfg *Config) error {
	fileLock.Lock()
	defer fileLock.Unlock()
	return saveLocked(path, cfg)
}

func saveLocked(path string, cfg *Config) error {
	if path == "" {
		return errors.New("cannot save config: explicit path must be provided")
	}
	if testing.Testing() {
		// During unit tests, never write to the host user config.
		// Only writes inside os.TempDir() are permitted.
		tempDir := filepath.Clean(os.TempDir())
		cleanPath := filepath.Clean(path)
		rel, err := filepath.Rel(tempDir, cleanPath)
		isTemp := err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
		if !isTemp {
			return errors.New("refusing to save configuration outside of temporary directory during unit tests")
		}
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	tmpFile := filepath.Join(dir, fmt.Sprintf(".config.tmp.%d", os.Getpid()))
	if err := os.WriteFile(tmpFile, data, 0600); err != nil {
		return fmt.Errorf("write temporary config: %w", err)
	}

	if err := os.Rename(tmpFile, path); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("atomic rename config: %w", err)
	}

	if cfg != nil && cfg.Version > 0 {
		cfg.LoadedSchemaVersion = cfg.Version
	}

	return nil
}

func voiceFamilyFromID(voiceID string) string {
	id := strings.ToLower(strings.TrimSpace(voiceID))
	if id == "" {
		return ""
	}
	if prefix, _, ok := strings.Cut(id, ":"); ok {
		switch prefix {
		case "supertonic", "kokoro", "kokoro_intl", "kitten_mini", "kitten_nano", "piper":
			return prefix
		case "kokoro_blend":
			return "kokoro"
		case "supertonic_blend":
			return "supertonic"
		}
	}
	raw := strings.TrimPrefix(id, "kokoro:")
	if len(raw) >= 3 && raw[2] == '_' {
		switch raw[:2] {
		case "ef", "em", "ff", "hf", "hm", "if", "im", "jf", "jm", "pf", "pm", "zf", "zm":
			return "kokoro_intl"
		}
	}
	return "kokoro"
}

func migrate(cfg *Config) error {
	// Baseline migration runner: normalize in-memory schema version to CurrentVersion
	cfg.Version = CurrentVersion

	if len(cfg.TTS.EnabledModels) == 0 {
		cfg.TTS.EnabledModels = cfg.TTS.EffectiveEnabledModels()
	}
	cfg.TTS.CustomBlends = NormalizeCustomVoiceBlends(cfg.TTS.CustomBlends)
	cfg.GlobalChatRules.AutoBlendCount = NormalizeAutoBlendCount(cfg.GlobalChatRules.AutoBlendCount)

	// Ensure any model family referenced by assigned voices (global, viewers, platforms) is enabled
	enabledSet := make(map[string]bool, len(cfg.TTS.EnabledModels))
	for _, m := range cfg.TTS.EnabledModels {
		enabledSet[strings.ToLower(strings.TrimSpace(m))] = true
	}
	ensureVoiceFamily := func(voiceID string) {
		fam := voiceFamilyFromID(voiceID)
		if fam != "" && !enabledSet[fam] {
			enabledSet[fam] = true
			cfg.TTS.EnabledModels = append(cfg.TTS.EnabledModels, fam)
		}
	}
	ensureVoiceFamily(cfg.GlobalChatRules.DefaultVoice)
	for _, v := range cfg.Viewers {
		if !v.Ignored {
			ensureVoiceFamily(v.Voice)
		}
	}
	for _, p := range cfg.Platforms {
		if p.Overrides.OverrideRules || NormalizeVoiceOverrideMode(p.Overrides.VoiceOverrideMode) == OverrideModeCustom {
			ensureVoiceFamily(p.Overrides.DefaultVoice)
		}
		for _, n := range p.Notifications {
			if n.Enabled {
				ensureVoiceFamily(n.Voice)
			}
		}
	}

	if cfg.TTS.Preset == "" {
		switch {
		case cfg.TTS.UseGPU || len(cfg.TTS.EnabledModels) > 1:
			cfg.TTS.Preset = "custom"
		case len(cfg.TTS.EnabledModels) == 1 && cfg.TTS.EnabledModels[0] == "supertonic":
			cfg.TTS.Preset = "fast_lean"
		default:
			cfg.TTS.Preset = "balanced"
		}
	}
	if cfg.TTS.MaxClauseWords <= 0 {
		cfg.TTS.MaxClauseWords = 12
	}
	cfg.TTS.OutputMode = NormalizeTTSOutputMode(cfg.TTS.OutputMode)
	if cfg.TTS.IdleTimeoutSeconds <= 0 {
		cfg.TTS.IdleTimeoutSeconds = DefaultIdleTimeoutSeconds
	}
	cfg.Audio.Outputs = NormalizeAudioOutputs(cfg.Audio.Outputs)
	cfg.Audio.SpatialAudio = NormalizeSpatialAudioConfig(cfg.Audio.SpatialAudio)
	cfg.Audio.MicGateMode = NormalizeMicGateMode(cfg.Audio.MicGateMode)
	if cfg.Audio.MicThresholdDB == 0 || cfg.Audio.MicThresholdDB < -58.0 || cfg.Audio.MicThresholdDB > -5.0 {
		cfg.Audio.MicThresholdDB = DefaultMicThresholdDB
	}
	if cfg.Audio.MicDuckLevel <= 0 || cfg.Audio.MicDuckLevel > 1.0 {
		cfg.Audio.MicDuckLevel = DefaultMicDuckLevel
	}
	if cfg.Audio.MicReleaseMs <= 0 {
		cfg.Audio.MicReleaseMs = DefaultMicReleaseMs
	}
	if !cfg.Audio.OBSMicMuteSyncEnabled && cfg.VoiceSubtitles.OBSMuteSyncEnabled {
		cfg.Audio.OBSMicMuteSyncEnabled = true
	}
	if strings.TrimSpace(cfg.Audio.OBSMicMuteSyncInput) == "" && strings.TrimSpace(cfg.VoiceSubtitles.OBSMuteSyncInput) != "" {
		cfg.Audio.OBSMicMuteSyncInput = strings.TrimSpace(cfg.VoiceSubtitles.OBSMuteSyncInput)
	}
	cfg.Audio.OBSMicMuteSyncInput = strings.TrimSpace(cfg.Audio.OBSMicMuteSyncInput)
	cfg.VoiceSubtitles.OBSMuteSyncEnabled = false
	cfg.VoiceSubtitles.OBSMuteSyncInput = ""
	if cfg.TTS.AlertCooldownMs <= 0 {
		cfg.TTS.AlertCooldownMs = DefaultAlertCooldownMs
		cfg.TTS.PlayAlertWhenDisabled = true
	}
	if strings.TrimSpace(cfg.Safety.ModeToggleHotkey) == "" {
		cfg.Safety.ModeToggleHotkey = DefaultModeToggleHotkey
	}
	if strings.TrimSpace(cfg.WebSocket.Host) == "" {
		cfg.WebSocket.Host = DefaultWebSocketHost
	} else {
		cfg.WebSocket.Host = strings.TrimSpace(cfg.WebSocket.Host)
	}
	cfg.WebSocket.OverlayHost = strings.TrimSpace(cfg.WebSocket.OverlayHost)
	if cfg.WebSocket.Port <= 0 || cfg.WebSocket.Port > 65535 {
		cfg.WebSocket.Port = DefaultWebSocketPort
	}
	cfg.WebSocket.ChatOverlayFadeSeconds = NormalizeChatOverlayFadeSeconds(cfg.WebSocket.ChatOverlayFadeSeconds)
	if strings.TrimSpace(cfg.WebSocket.ChatOverlaySummaryPosition) != "" {
		cfg.WebSocket.ChatOverlaySummaryPosition = NormalizeChatOverlaySummaryPosition(cfg.WebSocket.ChatOverlaySummaryPosition)
	}
	if strings.TrimSpace(cfg.WebSocket.ChatOverlayScrollDirection) != "" {
		cfg.WebSocket.ChatOverlayScrollDirection = NormalizeChatOverlayScrollDirection(cfg.WebSocket.ChatOverlayScrollDirection)
	}
	if strings.TrimSpace(cfg.WebSocket.ChatOverlayTikTokLikesMode) != "" {
		cfg.WebSocket.ChatOverlayTikTokLikesMode = NormalizeChatOverlayTikTokLikesMode(cfg.WebSocket.ChatOverlayTikTokLikesMode)
	}

	if strings.TrimSpace(cfg.UIScale) == "" {
		cfg.UIScale = "1.0"
	}
	cfg.WindowWidth, cfg.WindowHeight = NormalizeWindowSize(cfg.WindowWidth, cfg.WindowHeight)
	if strings.TrimSpace(cfg.Logging.Backend) == "" {
		cfg.Logging.Backend = "sqlite"
	}
	if cfg.Logging.ChatRetentionDays < 0 {
		cfg.Logging.ChatRetentionDays = 0
	}
	if cfg.Logging.EventRetentionDays < 0 {
		cfg.Logging.EventRetentionDays = 0
	}
	switch {
	case cfg.Logging.ChatScale <= 0:
		cfg.Logging.ChatScale = 100
	case cfg.Logging.ChatScale < 50:
		cfg.Logging.ChatScale = 50
	case cfg.Logging.ChatScale > 300:
		cfg.Logging.ChatScale = 300
	}
	if strings.TrimSpace(cfg.Logging.ChatScrollDirection) != "" {
		cfg.Logging.ChatScrollDirection = NormalizeLogScrollDirection(cfg.Logging.ChatScrollDirection)
	}
	if strings.TrimSpace(cfg.Logging.SummaryPosition) != "" {
		cfg.Logging.SummaryPosition = NormalizeLogSummaryPosition(cfg.Logging.SummaryPosition)
	}
	if len(cfg.Logging.LiveLogs) == 0 {
		cfg.Logging.LiveLogs = DefaultLiveLogPresets()
	}
	for i := range cfg.Logging.LiveLogs {
		sc := cfg.Logging.LiveLogs[i].ChatScale
		switch {
		case sc < 0:
			cfg.Logging.LiveLogs[i].ChatScale = 0
		case sc > 0 && sc < 50:
			cfg.Logging.LiveLogs[i].ChatScale = 50
		case sc > 300:
			cfg.Logging.LiveLogs[i].ChatScale = 300
		}
		cfg.Logging.LiveLogs[i].ScrollDirection = NormalizePresetScrollDirection(cfg.Logging.LiveLogs[i].ScrollDirection)
		cfg.Logging.LiveLogs[i].SummaryPosition = NormalizePresetSummaryPosition(cfg.Logging.LiveLogs[i].SummaryPosition)
		cfg.Logging.LiveLogs[i].GroupMessages = NormalizePresetGroupMessages(cfg.Logging.LiveLogs[i].GroupMessages)
	}

	// Normalize viewer keys and populate multi-platform Accounts slice
	if len(cfg.Viewers) > 0 {
		normalized := make(map[string]ViewerConfig, len(cfg.Viewers))
		for k, v := range cfg.Viewers {
			accs := v.EffectiveAccounts()
			v.Accounts = accs
			if len(accs) > 0 && v.UserID == "" {
				v.Platform = accs[0].Platform
				v.UserID = accs[0].UserID
			}
			key := ViewerKey(v.Platform, v.UserID)
			if key == ":" || v.UserID == "" {
				key = strings.ToLower(k)
			}
			normalized[key] = v
		}
		cfg.Viewers = normalized
	}

	// Backfill any newly added notification event defaults per platform
	defaults := DefaultConfig()
	if cfg.Platforms == nil {
		cfg.Platforms = defaults.Platforms
	} else {
		for platKey, defPlat := range defaults.Platforms {
			p, ok := cfg.Platforms[platKey]
			if !ok {
				cfg.Platforms[platKey] = defPlat
				continue
			}
			if p.Notifications == nil {
				p.Notifications = make(map[string]NotificationEventConfig, len(defPlat.Notifications))
			}
			for evKey, defNotif := range defPlat.Notifications {
				existing, exists := p.Notifications[evKey]
				if !exists {
					p.Notifications[evKey] = defNotif
					continue
				}
				// Repair legacy placeholder fallback templates ("{user}: {message}") on events without messages
				if (evKey == "follow" || evKey == "gift_sub") && existing.Template == "{user}: {message}" {
					existing.Template = defNotif.Template
					if evKey == "follow" {
						existing.Enabled = defNotif.Enabled
					}
					p.Notifications[evKey] = existing
				}
			}
			if p.Overrides.MaxDuplicateWords == 0 {
				p.Overrides.MaxDuplicateWords = 2
			}
			if p.Overrides.CoalesceConsecutiveSeconds == 0 {
				p.Overrides.CoalesceConsecutiveSeconds = DefaultCoalesceConsecutiveSeconds
			}
			p.Overrides.IgnoreMentionsMode = NormalizeIgnoreMentionsMode(p.Overrides.IgnoreMentionsMode)
			if p.Overrides.OverrideRules {
				if p.Overrides.SpeakNamesMode == "" {
					p.Overrides.SpeakNamesMode = BoolToOverrideMode(p.Overrides.SpeakNames)
				}
				if p.Overrides.NaturalizeNamesMode == "" {
					p.Overrides.NaturalizeNamesMode = BoolToOverrideMode(p.Overrides.NaturalizeNames)
				}
				if p.Overrides.CoalesceConsecutiveMode == "" && p.Overrides.CoalesceConsecutiveSeconds != DefaultCoalesceConsecutiveSeconds {
					p.Overrides.CoalesceConsecutiveMode = CoalesceSecondsToOverrideMode(p.Overrides.CoalesceConsecutiveSeconds)
				}
				if p.Overrides.SpeakEmotesMode == "" {
					p.Overrides.SpeakEmotesMode = BoolToOverrideMode(p.Overrides.SpeakEmotes)
				}
				if p.Overrides.DeduplicateEmotesMode == "" {
					p.Overrides.DeduplicateEmotesMode = BoolToOverrideMode(p.Overrides.DeduplicateEmotes)
				}
				if p.Overrides.MaxDuplicateWordsMode == "" {
					p.Overrides.MaxDuplicateWordsMode = DuplicateWordsToOverrideMode(p.Overrides.MaxDuplicateWords)
				}
				if p.Overrides.SpeakPlatformNameMode == "" {
					p.Overrides.SpeakPlatformNameMode = BoolToOverrideMode(p.Overrides.SpeakPlatformName)
				}
				if p.Overrides.IgnoreMentionsOverride == "" {
					p.Overrides.IgnoreMentionsOverride = p.Overrides.IgnoreMentionsMode
				}
				if p.Overrides.AllowBroadcasterMentionsMode == "" {
					p.Overrides.AllowBroadcasterMentionsMode = BoolToOverrideMode(p.Overrides.AllowBroadcasterMentions)
				}
				if p.Overrides.PlayAlertOnIgnoredMentionMode == "" {
					p.Overrides.PlayAlertOnIgnoredMentionMode = BoolToOverrideMode(p.Overrides.PlayAlertOnIgnoredMention)
				}
				if p.Overrides.VoiceOverrideMode == "" && (strings.TrimSpace(p.Overrides.DefaultVoice) != "" || (p.Overrides.DefaultSpeed > 0 && p.Overrides.DefaultSpeed != 1.0) || ClampPitchSemitones(p.Overrides.DefaultPitch) != 0) {
					p.Overrides.VoiceOverrideMode = OverrideModeCustom
				}
				p.Overrides.OverrideRules = false
			}
			p.Overrides.DefaultPitch = ClampPitchSemitones(p.Overrides.DefaultPitch)
			for nk, nv := range p.Notifications {
				nv.Pitch = ClampPitchSemitones(nv.Pitch)
				p.Notifications[nk] = nv
			}
			cfg.Platforms[platKey] = p
		}
	}

	cfg.GlobalChatRules.DefaultPitch = ClampPitchSemitones(cfg.GlobalChatRules.DefaultPitch)
	for vk, vv := range cfg.Viewers {
		vv.Pitch = ClampPitchSemitones(vv.Pitch)
		cfg.Viewers[vk] = vv
	}

	if cfg.GlobalChatRules.MaxDuplicateWords == 0 {
		cfg.GlobalChatRules.MaxDuplicateWords = 2
	}
	if cfg.GlobalChatRules.CoalesceConsecutiveSeconds == 0 {
		cfg.GlobalChatRules.CoalesceConsecutiveSeconds = DefaultCoalesceConsecutiveSeconds
	}
	if cfg.GlobalChatRules.DeduplicateCopypastaWindowSeconds == 0 {
		cfg.GlobalChatRules.DeduplicateCopypastaWindowSeconds = DefaultCopypastaWindowSeconds
	}
	cfg.GlobalChatRules.IgnoreMentionsMode = NormalizeIgnoreMentionsMode(cfg.GlobalChatRules.IgnoreMentionsMode)
	NormalizeTranslationProviders(&cfg.Translation)
	NormalizeRemoteConfig(&cfg.Remote)
	NormalizeVoiceDetectionConfig(&cfg.VoiceDetection)
	NormalizeVoiceSubtitlesConfig(&cfg.VoiceSubtitles)
	if cfg.Plugins.TrustedNative == nil {
		cfg.Plugins.TrustedNative = make(map[string]TrustedNativePlugin)
	}
	if cfg.WebSocket.PluginOverlayStyles == nil {
		cfg.WebSocket.PluginOverlayStyles = make(map[string]PluginOverlayStyle)
	}
	if cfg.Plugins.PluginSettings == nil {
		cfg.Plugins.PluginSettings = make(map[string]map[string]any)
	}
	if cfg.Plugins.ApprovedExportPaths == nil {
		cfg.Plugins.ApprovedExportPaths = make(map[string]map[string]string)
	}
	NormalizeBotAutomationConfig(&cfg.Bot)

	return nil
}
