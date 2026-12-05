package ws

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// PlatformEventColors holds the 3 event-category accent colors for one platform.
type PlatformEventColors struct {
	Positive   string `json:"positive,omitempty"`
	Actionable string `json:"actionable,omitempty"`
	Mod        string `json:"mod,omitempty"`
}

// OverlayColorOverride stores optional per-overlay color, opacity, border, font scale,
// and corner radius overrides on top of the Global Overlay Theme.
type OverlayColorOverride struct {
	Enabled         bool    `json:"enabled"`
	BgColor         string  `json:"bgColor,omitempty"`
	BgOpacity       float64 `json:"bgOpacity"`
	PaidBgColor     string  `json:"paidBgColor,omitempty"`
	PaidBgOpacity   float64 `json:"paidBgOpacity"`
	BorderColor     string  `json:"borderColor,omitempty"`
	NameColor       string  `json:"nameColor,omitempty"`
	TextColor       string  `json:"textColor,omitempty"`
	TransColor      string  `json:"transColor,omitempty"`
	ShowCardBorders bool    `json:"showCardBorders"`
	FontScale       float64 `json:"fontScale,omitempty"`
	CardRadius      float64 `json:"cardRadius"`
}

// DefaultOverlayColorOverride seeds an inactive override from the supplied global style.
func DefaultOverlayColorOverride(base ChatTTSOverlayStyle) OverlayColorOverride {
	return OverlayColorOverride{
		Enabled:         false,
		BgColor:         base.BgColor,
		BgOpacity:       base.BgOpacity,
		PaidBgColor:     base.PaidBgColor,
		PaidBgOpacity:   base.PaidBgOpacity,
		BorderColor:     base.BorderColor,
		NameColor:       base.NameColor,
		TextColor:       base.TextColor,
		TransColor:      base.TransColor,
		ShowCardBorders: base.ShowCardBorders,
		FontScale:       base.FontScale,
		CardRadius:      base.CardRadius,
	}
}

// ChatTTSOverlayStyle holds the Global Overlay Theme and Chat/Now-Speaking style options.
// JSON tags match the legacy /overlay/designer schema for backwards compatibility with config.json.
type ChatTTSOverlayStyle struct {
	BgColor              string                `json:"bgColor"`
	BgOpacity            float64               `json:"bgOpacity"`
	PaidBgColor          string                `json:"paidBgColor"`
	PaidBgOpacity        float64               `json:"paidBgOpacity"`
	BorderColor          string                `json:"borderColor"`
	NameColor            string                `json:"nameColor"`
	TextColor            string                `json:"textColor"`
	TransColor           string                `json:"transColor"`
	ShowPlatformTag      bool                  `json:"showPlatformTag"`
	PlatformBadgeMode    string                `json:"platformBadgeMode,omitempty"` // "tag" (default), "icon", "both", "off"
	ShowUserAvatars      bool                  `json:"showUserAvatars"`
	UseUserNameColors    bool                  `json:"useUserNameColors"`
	PlatformNameColors   bool                  `json:"platformNameColors"`
	PlatformRowColors    bool                  `json:"platformRowColors"`
	PlatformBgTwitch     string                `json:"platformBgTwitch,omitempty"`
	PlatformBgYouTube    string                `json:"platformBgYouTube,omitempty"`
	PlatformBgKick       string                `json:"platformBgKick,omitempty"`
	PlatformBgTikTok     string                `json:"platformBgTikTok,omitempty"`
	EventTypeColors       bool                           `json:"eventTypeColors"`
	EventTintOpacity      float64                        `json:"eventTintOpacity"`
	EventColorPositive    string                         `json:"eventColorPositive,omitempty"`
	EventColorActionable  string                         `json:"eventColorActionable,omitempty"`
	EventColorMod         string                         `json:"eventColorMod,omitempty"`
	EventColorsByPlatform bool                           `json:"eventColorsByPlatform,omitempty"`
	PlatformEventColors   map[string]PlatformEventColors `json:"platformEventColors,omitempty"`
	ShowStatusIcon        bool                           `json:"showStatusIcon"`
	ShowOriginalTrans    bool                  `json:"showOriginalTrans"`
	ShowVoicePill        bool                  `json:"showVoicePill"`
	ShowCardBorders      bool                  `json:"showCardBorders"`
	FontScale            float64               `json:"fontScale"`
	CardRadius           float64               `json:"cardRadius"`
	ChatOverride         *OverlayColorOverride `json:"chatOverride,omitempty"`
	TTSOverride          *OverlayColorOverride `json:"ttsOverride,omitempty"`
}

// DefaultChatTTSOverlayStyle returns the default Obsidian Slate style for Chat & Now-Speaking overlays.
func DefaultChatTTSOverlayStyle() ChatTTSOverlayStyle {
	return ChatTTSOverlayStyle{
		BgColor:              "#0f172a",
		BgOpacity:            86,
		PaidBgColor:          "#1e293b",
		PaidBgOpacity:        94,
		BorderColor:          "#38bdf8",
		NameColor:            "#38bdf8",
		TextColor:            "#f8fafc",
		TransColor:           "#bae6fd",
		ShowPlatformTag:      true,
		PlatformBadgeMode:    "tag",
		ShowUserAvatars:      false,
		UseUserNameColors:    false,
		PlatformNameColors:   false,
		PlatformRowColors:    false,
		PlatformBgTwitch:     "#1c1433",
		PlatformBgYouTube:    "#2a1219",
		PlatformBgKick:       "#102418",
		PlatformBgTikTok:     "#11222d",
		EventTypeColors:      true,
		EventTintOpacity:     18,
		EventColorPositive:   "#34d399",
		EventColorActionable: "#f59e0b",
		EventColorMod:        "#ef4444",
		ShowStatusIcon:       true,
		ShowOriginalTrans:    true,
		ShowVoicePill:        true,
		ShowCardBorders:      true,
		FontScale:            100,
		CardRadius:           10,
	}
}

// ParseChatTTSOverlayStyle parses saved StyleJSON over defaults and normalizes ranges.
func ParseChatTTSOverlayStyle(styleJSON string) ChatTTSOverlayStyle {
	st := DefaultChatTTSOverlayStyle()
	hasExplicitBadgeMode := false
	hasExplicitEventTypeColors := false
	hasExplicitEventTintOpacity := false
	if trimmed := strings.TrimSpace(styleJSON); trimmed != "" {
		var rawMap map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &rawMap) == nil {
			_ = json.Unmarshal([]byte(trimmed), &st)
			if rawVal, ok := rawMap["platformBadgeMode"]; ok && len(rawVal) > 0 && string(rawVal) != "null" && string(rawVal) != `""` {
				hasExplicitBadgeMode = true
			}
			if rawVal, ok := rawMap["eventTypeColors"]; ok && len(rawVal) > 0 && string(rawVal) != "null" {
				hasExplicitEventTypeColors = true
			}
			if rawVal, ok := rawMap["eventTintOpacity"]; ok && len(rawVal) > 0 && string(rawVal) != "null" {
				hasExplicitEventTintOpacity = true
			}
		}
	}
	st.BgColor = normalizeHexOrDefault(st.BgColor, "#0f172a")
	st.PaidBgColor = normalizeHexOrDefault(st.PaidBgColor, "#1e293b")
	st.BorderColor = normalizeHexOrDefault(st.BorderColor, "#38bdf8")
	st.NameColor = normalizeHexOrDefault(st.NameColor, "#38bdf8")
	st.TextColor = normalizeHexOrDefault(st.TextColor, "#f8fafc")
	st.TransColor = normalizeHexOrDefault(st.TransColor, "#bae6fd")
	st.PlatformBgTwitch = normalizeHexOrDefault(st.PlatformBgTwitch, "#1c1433")
	st.PlatformBgYouTube = normalizeHexOrDefault(st.PlatformBgYouTube, "#2a1219")
	st.PlatformBgKick = normalizeHexOrDefault(st.PlatformBgKick, "#102418")
	st.PlatformBgTikTok = normalizeHexOrDefault(st.PlatformBgTikTok, "#11222d")
	if !hasExplicitEventTypeColors {
		st.EventTypeColors = true
	}
	if !hasExplicitEventTintOpacity {
		st.EventTintOpacity = 18
	} else {
		st.EventTintOpacity = clampFloat(st.EventTintOpacity, 0, 45)
	}
	st.EventColorPositive = normalizeHexOrDefault(st.EventColorPositive, "#34d399")
	st.EventColorActionable = normalizeHexOrDefault(st.EventColorActionable, "#f59e0b")
	st.EventColorMod = normalizeHexOrDefault(st.EventColorMod, "#ef4444")
	if len(st.PlatformEventColors) > 0 {
		cleaned := make(map[string]PlatformEventColors, len(orderedOverlayPlatforms))
		for rawPlat, cols := range st.PlatformEventColors {
			plat := strings.ToLower(strings.TrimSpace(rawPlat))
			if !isKnownOverlayPlatform(plat) {
				continue
			}
			cleaned[plat] = PlatformEventColors{
				Positive:   normalizeHexOrDefault(cols.Positive, st.EventColorPositive),
				Actionable: normalizeHexOrDefault(cols.Actionable, st.EventColorActionable),
				Mod:        normalizeHexOrDefault(cols.Mod, st.EventColorMod),
			}
		}
		if len(cleaned) > 0 {
			st.PlatformEventColors = cleaned
		} else {
			st.PlatformEventColors = nil
		}
	}
	st.BgOpacity = clampFloat(st.BgOpacity, 0, 100)
	st.PaidBgOpacity = clampFloat(st.PaidBgOpacity, 0, 100)
	if st.FontScale <= 0 {
		st.FontScale = 100
	} else {
		st.FontScale = clampFloat(st.FontScale, 70, 200)
	}
	st.CardRadius = clampFloat(st.CardRadius, 0, 24)
	if !hasExplicitBadgeMode {
		st.PlatformBadgeMode = ""
	}
	st.PlatformBadgeMode = normalizePlatformBadgeMode(st.PlatformBadgeMode, st.ShowPlatformTag)
	st.ShowPlatformTag = st.PlatformBadgeMode != "off"
	st.ChatOverride = normalizeColorOverride(st.ChatOverride, st)
	st.TTSOverride = normalizeColorOverride(st.TTSOverride, st)
	return st
}

func normalizeColorOverride(ov *OverlayColorOverride, base ChatTTSOverlayStyle) *OverlayColorOverride {
	if ov == nil {
		return nil
	}
	cp := *ov
	cp.BgColor = normalizeHexOrDefault(cp.BgColor, base.BgColor)
	cp.PaidBgColor = normalizeHexOrDefault(cp.PaidBgColor, base.PaidBgColor)
	cp.BorderColor = normalizeHexOrDefault(cp.BorderColor, base.BorderColor)
	cp.NameColor = normalizeHexOrDefault(cp.NameColor, base.NameColor)
	cp.TextColor = normalizeHexOrDefault(cp.TextColor, base.TextColor)
	cp.TransColor = normalizeHexOrDefault(cp.TransColor, base.TransColor)
	cp.BgOpacity = clampFloat(cp.BgOpacity, 0, 100)
	cp.PaidBgOpacity = clampFloat(cp.PaidBgOpacity, 0, 100)
	if cp.FontScale <= 0 {
		cp.FontScale = base.FontScale
	} else {
		cp.FontScale = clampFloat(cp.FontScale, 70, 200)
	}
	cp.CardRadius = clampFloat(cp.CardRadius, 0, 24)
	return &cp
}

func applyColorOverride(base ChatTTSOverlayStyle, ov *OverlayColorOverride) ChatTTSOverlayStyle {
	if ov == nil || !ov.Enabled {
		return base
	}
	out := base
	out.BgColor = ov.BgColor
	out.BgOpacity = ov.BgOpacity
	out.PaidBgColor = ov.PaidBgColor
	out.PaidBgOpacity = ov.PaidBgOpacity
	out.BorderColor = ov.BorderColor
	out.NameColor = ov.NameColor
	out.TextColor = ov.TextColor
	out.TransColor = ov.TransColor
	out.ShowCardBorders = ov.ShowCardBorders
	out.FontScale = ov.FontScale
	out.CardRadius = ov.CardRadius
	return out
}

// EffectiveChatStyle returns the Chat overlay style with any active ChatOverride applied.
func (s ChatTTSOverlayStyle) EffectiveChatStyle() ChatTTSOverlayStyle {
	return applyColorOverride(s, s.ChatOverride)
}

// EffectiveTTSStyle returns the Now-Speaking overlay style with any active TTSOverride applied.
func (s ChatTTSOverlayStyle) EffectiveTTSStyle() ChatTTSOverlayStyle {
	return applyColorOverride(s, s.TTSOverride)
}

// GenerateChatCSS produces CSS for the Live Chat overlay using ChatOverride if enabled.
func (s ChatTTSOverlayStyle) GenerateChatCSS() string {
	return s.EffectiveChatStyle().GenerateCSS()
}

// GenerateTTSCSS produces CSS for the Now-Speaking overlay using TTSOverride if enabled.
func (s ChatTTSOverlayStyle) GenerateTTSCSS() string {
	return s.EffectiveTTSStyle().GenerateCSS()
}

func normalizePlatformBadgeMode(raw string, legacyShowTag bool) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tag", "icon", "both", "off":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		if legacyShowTag {
			return "tag"
		}
		return "off"
	}
}

// MarshalJSONString serializes the Chat & Now-Speaking overlay style to JSON.
func (s ChatTTSOverlayStyle) MarshalJSONString() string {
	raw, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(raw)
}

// GenerateCSS produces the OBS Browser Source CSS for Chat & Now-Speaking overlays.
func (s ChatTTSOverlayStyle) GenerateCSS() string {
	bgRow := hexToRGBA(s.BgColor, s.BgOpacity)
	bgPaid := hexToRGBA(s.PaidBgColor, s.PaidBgOpacity)
	borderAlpha := 0.0
	paidBorderAlpha := 0.0
	if s.ShowCardBorders {
		borderAlpha = 65
		paidBorderAlpha = 85
	}
	lines := []string{
		":root, .preview-scope {",
		"  --bg: " + bgRow + ";",
		"  --bg-row: " + bgRow + ";",
		"  --bg-paid: " + bgPaid + ";",
		"  --border: " + hexToRGBA(s.BorderColor, borderAlpha) + ";",
		"  --border-row: " + hexToRGBA(s.BorderColor, borderAlpha) + ";",
		"  --border-paid: " + hexToRGBA(s.BorderColor, paidBorderAlpha) + ";",
		"  --accent: " + s.NameColor + ";",
		"  --text: " + s.TextColor + ";",
		"  --trans-color: " + s.TransColor + ";",
		fmt.Sprintf("  --font-scale: %.2f;", s.FontScale/100.0),
		fmt.Sprintf("  --card-radius: %dpx;", int(math.Round(s.CardRadius))),
		"}",
	}
	badgeMode := normalizePlatformBadgeMode(s.PlatformBadgeMode, s.ShowPlatformTag)
	switch badgeMode {
	case "off":
		lines = append(lines,
			".plat, .badge { display: none !important; }",
			".plat-icon, .badge-icon { display: none !important; }",
		)
	case "icon":
		lines = append(lines,
			".plat, .badge { display: none !important; }",
			".plat-icon, .badge-icon { display: inline-flex !important; }",
		)
	case "both":
		lines = append(lines,
			".plat, .badge { display: inline-block !important; }",
			".plat-icon, .badge-icon { display: inline-flex !important; }",
		)
	default: // "tag"
		lines = append(lines, ".plat-icon, .badge-icon { display: none !important; }")
	}
	if s.ShowUserAvatars {
		lines = append(lines, ".avatar { display: inline-flex !important; }")
	} else {
		lines = append(lines, ".avatar { display: none !important; }")
	}
	if s.PlatformNameColors {
		lines = append(lines,
			".user.twitch, .speaker.twitch { color: #B983FF !important; }",
			".user.youtube, .speaker.youtube { color: #FF4D6D !important; }",
			".user.kick, .speaker.kick { color: #53FC18 !important; }",
			".user.tiktok, .speaker.tiktok { color: #00F2FE !important; }",
		)
	}
	if s.UseUserNameColors {
		lines = append(lines, ".user.has-user-color, .speaker.has-user-color { color: var(--user-color) !important; }")
	}
	if !s.ShowStatusIcon {
		lines = append(lines, ".status { display: none !important; }")
	}
	if !s.ShowOriginalTrans {
		lines = append(lines, ".trans { display: none !important; }")
	}
	if !s.ShowVoicePill {
		lines = append(lines, ".voice-pill { display: none !important; }")
	}
	if !s.ShowCardBorders {
		lines = append(lines,
			".msg, .msg.paid, .msg.like, .card { border-color: transparent !important; box-shadow: none !important; }",
			".text, .user, .speaker, .caption { text-shadow: 0 2px 4px rgba(0,0,0,0.9) !important; }",
		)
	}
	if s.BgOpacity <= 0 {
		lines = append(lines, ".msg, .card { backdrop-filter: none !important; }")
	}
	if s.PaidBgOpacity <= 0 {
		lines = append(lines, ".msg.paid { backdrop-filter: none !important; }")
	}
	if s.PlatformRowColors {
		for _, plat := range []string{"twitch", "youtube", "kick", "tiktok"} {
			if hex, ok := s.PlatformBgHex(plat); ok {
				lines = append(lines, fmt.Sprintf(".msg.plat-%s { background: %s !important; }", plat, hexToRGBA(hex, s.BgOpacity)))
			}
		}
	}
	if s.EventTypeColors {
		eventAlpha := s.PaidBgOpacity
		if eventAlpha <= 0 {
			eventAlpha = s.BgOpacity
		}
		for _, cat := range orderedEventColorCategories {
			accentHex, ok := s.eventAccentByCategory(cat)
			if !ok {
				continue
			}
			blended := BlendHexColors(s.BgColor, accentHex, s.EventTintOpacity)
			bgRGBA := hexToRGBA(blended, eventAlpha)
			if s.ShowCardBorders {
				lines = append(lines, fmt.Sprintf(".msg.ev-%s { background: %s !important; border-color: %s !important; border-left: 3px solid %s !important; }", cat, bgRGBA, hexToRGBA(accentHex, 75), accentHex))
			} else {
				lines = append(lines, fmt.Sprintf(".msg.ev-%s { background: %s !important; border-left: 3px solid %s !important; }", cat, bgRGBA, accentHex))
			}
			if s.PlatformRowColors || s.EventColorsByPlatform {
				for _, plat := range orderedOverlayPlatforms {
					baseBg := s.BgColor
					if s.PlatformRowColors {
						if platHex, hasPlat := s.PlatformBgHex(plat); hasPlat {
							baseBg = platHex
						}
					}
					platAccent := accentHex
					if s.EventColorsByPlatform {
						if pa, hasPA := s.platformEventAccentByCategory(plat, cat); hasPA {
							platAccent = pa
						}
					}
					platBlended := BlendHexColors(baseBg, platAccent, s.EventTintOpacity)
					platBgRGBA := hexToRGBA(platBlended, eventAlpha)
					if s.EventColorsByPlatform {
						if s.ShowCardBorders {
							lines = append(lines, fmt.Sprintf(".msg.plat-%s.ev-%s { background: %s !important; border-color: %s !important; border-left: 3px solid %s !important; }", plat, cat, platBgRGBA, hexToRGBA(platAccent, 75), platAccent))
						} else {
							lines = append(lines, fmt.Sprintf(".msg.plat-%s.ev-%s { background: %s !important; border-left: 3px solid %s !important; }", plat, cat, platBgRGBA, platAccent))
						}
					} else if s.PlatformRowColors {
						lines = append(lines, fmt.Sprintf(".msg.plat-%s.ev-%s { background: %s !important; }", plat, cat, platBgRGBA))
					}
				}
			}
		}
	}
	return strings.Join(lines, "\n")
}

// SubtitlesOverlayStyle holds the visual style configuration for the OBS Voice Subtitles overlay.
// JSON tags match the legacy /overlay/designer schema for backwards compatibility with config.json.
type SubtitlesOverlayStyle struct {
	UseGlobalTheme       bool    `json:"useGlobalTheme"`
	SubBgColor           string  `json:"subBgColor"`
	SubBgOpacity         float64 `json:"subBgOpacity"`
	SubBorderColor       string  `json:"subBorderColor"`
	SubBadgeColor        string  `json:"subBadgeColor"`
	SubBadgeOpacity      float64 `json:"subBadgeOpacity"`
	SubTextColor         string  `json:"subTextColor"`
	SubOrigTextColor     string  `json:"subOrigTextColor"`
	SubDividerColor      string  `json:"subDividerColor"`
	SubPillColor         string  `json:"subPillColor"`
	SubShowMicPill       bool    `json:"subShowMicPill"`
	SubShowLangBadges    bool    `json:"subShowLangBadges"`
	SubHighlightOriginal bool    `json:"subHighlightOriginal"`
	SubShowDividers      bool    `json:"subShowDividers"`
	SubShowCardBg        bool    `json:"subShowCardBg"`
	SubShowCardBorders   bool    `json:"subShowCardBorders"`
	SubTextOutline       bool    `json:"subTextOutline"`
	SubOutlineColor      string  `json:"subOutlineColor"`
	SubOutlineWidth      float64 `json:"subOutlineWidth"`
	SubFontScale         float64 `json:"subFontScale"`
	SubCardRadius        float64 `json:"subCardRadius"`
	SubPartialMode       string  `json:"subPartialMode"`
	SubTextAlign         string  `json:"subTextAlign"`
	SubOverflowMode      string  `json:"subOverflowMode"`
	SubOverflowDir       string  `json:"subOverflowDir"`
	SubEdgeFade          bool    `json:"subEdgeFade"`
}

// DefaultSubtitlesOverlayStyle returns the default Obsidian Slate style for Voice Subtitles overlays.
func DefaultSubtitlesOverlayStyle() SubtitlesOverlayStyle {
	return SubtitlesOverlayStyle{
		UseGlobalTheme:       true,
		SubBgColor:           "#0f172a",
		SubBgOpacity:         90,
		SubBorderColor:       "#38bdf8",
		SubBadgeColor:        "#38bdf8",
		SubBadgeOpacity:      18,
		SubTextColor:         "#f8fafc",
		SubOrigTextColor:     "#f8fafc",
		SubDividerColor:      "#334155",
		SubPillColor:         "#38bdf8",
		SubShowMicPill:       true,
		SubShowLangBadges:    true,
		SubHighlightOriginal: true,
		SubShowDividers:      true,
		SubShowCardBg:        true,
		SubShowCardBorders:   true,
		SubTextOutline:       false,
		SubOutlineColor:      "#000000",
		SubOutlineWidth:      2,
		SubFontScale:         100,
		SubCardRadius:        14,
		SubPartialMode:       "italic",
		SubTextAlign:         "left",
		SubOverflowMode:      "overflow",
		SubOverflowDir:       "up",
		SubEdgeFade:          true,
	}
}

// ParseSubtitlesOverlayStyle parses saved Subtitles StyleJSON over defaults and normalizes ranges.
func ParseSubtitlesOverlayStyle(styleJSON string) SubtitlesOverlayStyle {
	st := DefaultSubtitlesOverlayStyle()
	if trimmed := strings.TrimSpace(styleJSON); trimmed != "" {
		var rawMap map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &rawMap) == nil {
			_ = json.Unmarshal([]byte(trimmed), &st)
			if _, hasCardBg := rawMap["subShowCardBg"]; !hasCardBg {
				if _, hasBorders := rawMap["subShowCardBorders"]; hasBorders {
					st.SubShowCardBg = st.SubShowCardBorders
				}
			}
			if _, hasUseGlobal := rawMap["useGlobalTheme"]; !hasUseGlobal {
				st.UseGlobalTheme = false
			}
		}
	}
	st.SubBgColor = normalizeHexOrDefault(st.SubBgColor, "#0f172a")
	st.SubBorderColor = normalizeHexOrDefault(st.SubBorderColor, "#38bdf8")
	st.SubBadgeColor = normalizeHexOrDefault(st.SubBadgeColor, "#38bdf8")
	st.SubTextColor = normalizeHexOrDefault(st.SubTextColor, "#f8fafc")
	st.SubOrigTextColor = normalizeHexOrDefault(st.SubOrigTextColor, "#f8fafc")
	st.SubDividerColor = normalizeHexOrDefault(st.SubDividerColor, "#334155")
	st.SubPillColor = normalizeHexOrDefault(st.SubPillColor, "#38bdf8")
	st.SubOutlineColor = normalizeHexOrDefault(st.SubOutlineColor, "#000000")

	st.SubBgOpacity = clampFloat(st.SubBgOpacity, 0, 100)
	st.SubBadgeOpacity = clampFloat(st.SubBadgeOpacity, 0, 100)
	if st.SubOutlineWidth <= 0 {
		st.SubOutlineWidth = 2
	} else {
		st.SubOutlineWidth = clampFloat(st.SubOutlineWidth, 1, 5)
	}
	if st.SubFontScale <= 0 {
		st.SubFontScale = 100
	} else {
		st.SubFontScale = clampFloat(st.SubFontScale, 60, 220)
	}
	st.SubCardRadius = clampFloat(st.SubCardRadius, 0, 28)

	switch strings.ToLower(strings.TrimSpace(st.SubPartialMode)) {
	case "italic", "blocks", "garbled", "confirmed", "off":
		st.SubPartialMode = strings.ToLower(strings.TrimSpace(st.SubPartialMode))
	default:
		st.SubPartialMode = "italic"
	}
	switch strings.ToLower(strings.TrimSpace(st.SubTextAlign)) {
	case "left", "center", "right", "justify":
		st.SubTextAlign = strings.ToLower(strings.TrimSpace(st.SubTextAlign))
	default:
		st.SubTextAlign = "left"
	}
	switch strings.ToLower(strings.TrimSpace(st.SubOverflowMode)) {
	case "overflow", "strict":
		st.SubOverflowMode = strings.ToLower(strings.TrimSpace(st.SubOverflowMode))
	default:
		st.SubOverflowMode = "overflow"
	}
	switch strings.ToLower(strings.TrimSpace(st.SubOverflowDir)) {
	case "up", "down":
		st.SubOverflowDir = strings.ToLower(strings.TrimSpace(st.SubOverflowDir))
	default:
		st.SubOverflowDir = "up"
	}
	return st
}

// MarshalJSONString serializes the Voice Subtitles overlay style to JSON.
func (s SubtitlesOverlayStyle) MarshalJSONString() string {
	raw, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(raw)
}

// EffectiveWithGlobalTheme applies global overlay theme colors, borders, font scale,
// and corner radius when UseGlobalTheme is enabled.
func (s SubtitlesOverlayStyle) EffectiveWithGlobalTheme(global ChatTTSOverlayStyle) SubtitlesOverlayStyle {
	if !s.UseGlobalTheme {
		return s
	}
	out := s
	out.SubBgColor = global.BgColor
	out.SubBgOpacity = global.BgOpacity
	out.SubBorderColor = global.BorderColor
	out.SubBadgeColor = global.NameColor
	out.SubPillColor = global.NameColor
	out.SubTextColor = global.TextColor
	out.SubOrigTextColor = global.TextColor
	out.SubShowCardBorders = global.ShowCardBorders
	out.SubFontScale = global.FontScale
	out.SubCardRadius = global.CardRadius
	return out
}

// GenerateCSSWithTheme produces Voice Subtitles CSS, inheriting global theme when UseGlobalTheme is true.
func (s SubtitlesOverlayStyle) GenerateCSSWithTheme(global ChatTTSOverlayStyle) string {
	return s.EffectiveWithGlobalTheme(global).GenerateCSS()
}

func buildTextOutlineShadow(color string, widthPx float64) string {
	w := clampFloat(widthPx, 1, 5)
	c := normalizeHexOrDefault(color, "#000000")
	const steps = 16
	shadows := make([]string, 0, steps+9)
	for i := range steps {
		ang := (float64(i) * 2 * math.Pi) / float64(steps)
		dx := math.Cos(ang) * w
		dy := math.Sin(ang) * w
		shadows = append(shadows, fmt.Sprintf("%.2fpx %.2fpx 0 %s", dx, dy, c))
	}
	if w > 2 {
		inner := w * 0.5
		for i := range 8 {
			ang := (float64(i) * 2 * math.Pi) / 8.0
			dx := math.Cos(ang) * inner
			dy := math.Sin(ang) * inner
			shadows = append(shadows, fmt.Sprintf("%.2fpx %.2fpx 0 %s", dx, dy, c))
		}
	}
	shadows = append(shadows, "0 2px 6px rgba(0,0,0,0.45)")
	return strings.Join(shadows, ", ")
}

// GenerateCSS produces the OBS Browser Source CSS for Voice Subtitles overlays.
func (s SubtitlesOverlayStyle) GenerateCSS() string {
	showBg := s.SubShowCardBg && s.SubBgOpacity > 0
	showBorder := s.SubShowCardBorders
	bgPct := 0.0
	if showBg {
		bgPct = s.SubBgOpacity
	}
	borderPct := 0.0
	if showBorder {
		borderPct = 55
	}
	bgCard := hexToRGBA(s.SubBgColor, bgPct)
	borderRgba := hexToRGBA(s.SubBorderColor, borderPct)
	badgeBg := hexToRGBA(s.SubBadgeColor, s.SubBadgeOpacity)
	badgeBorder := hexToRGBA(s.SubBadgeColor, min(100, s.SubBadgeOpacity+28))
	origBadgeBg := badgeBg
	origBadgeText := s.SubBadgeColor
	if s.SubHighlightOriginal {
		origBadgeBg = hexToRGBA(s.SubBadgeColor, min(100, s.SubBadgeOpacity+22))
		origBadgeText = "#F8FAFC"
	}
	dividerPct := 0.0
	if s.SubShowDividers {
		dividerPct = 60
	}
	dividerRgba := hexToRGBA(s.SubDividerColor, dividerPct)
	pillBg := hexToRGBA(s.SubBgColor, 85)

	textAlign := "left"
	textAlignLast := "auto"
	rowJustify := "flex-start"
	pillAlign := "flex-start"
	textFlex := "1 1 auto"
	switch s.SubTextAlign {
	case "center":
		textAlign = "center"
		rowJustify = "center"
		pillAlign = "center"
		if s.SubShowLangBadges {
			textFlex = "0 1 auto"
		}
	case "right":
		textAlign = "right"
		rowJustify = "flex-end"
		pillAlign = "flex-end"
		if s.SubShowLangBadges {
			textFlex = "0 1 auto"
		}
	case "justify":
		textAlign = "justify"
		textAlignLast = "left"
		rowJustify = "flex-start"
		pillAlign = "flex-start"
		textFlex = "1 1 auto"
	}

	isStrict := s.SubOverflowMode == "strict"
	isDown := s.SubOverflowDir == "down"
	flexDir := "column"
	if isDown {
		flexDir = "column-reverse"
	}
	flexJustify := "flex-end"
	boxOverflow := "visible"
	cardMaxHeight := "none"
	cardFlexShrink := "0"
	cardMinHeight := "auto"
	rowsOverflowY := "visible"
	if isStrict {
		boxOverflow = "hidden"
		cardMaxHeight = "100%"
		cardFlexShrink = "1"
		cardMinHeight = "0"
		rowsOverflowY = "auto"
	}

	lines := []string{
		":root, .subtitles-preview-scope {",
		"  --bg: " + bgCard + ";",
		"  --border: " + borderRgba + ";",
		"  --accent: " + s.SubBadgeColor + ";",
		"  --badge-bg: " + badgeBg + ";",
		"  --badge-border: " + badgeBorder + ";",
		"  --orig-badge-bg: " + origBadgeBg + ";",
		"  --orig-badge-text: " + origBadgeText + ";",
		"  --text: " + s.SubTextColor + ";",
		"  --orig-text: " + s.SubOrigTextColor + ";",
		"  --row-divider: " + dividerRgba + ";",
		"  --pill-bg: " + pillBg + ";",
		"  --pill-text: " + s.SubPillColor + ";",
		fmt.Sprintf("  --scale: %.2f;", s.SubFontScale/100.0),
		fmt.Sprintf("  --card-radius: %dpx;", int(math.Round(s.SubCardRadius))),
		"  --sub-text-align: " + textAlign + ";",
		"  --sub-text-align-last: " + textAlignLast + ";",
		"  --sub-row-justify: " + rowJustify + ";",
		"  --sub-text-flex: " + textFlex + ";",
		"  --sub-pill-align: " + pillAlign + ";",
		"  --sub-flex-dir: " + flexDir + ";",
		"  --sub-flex-justify: " + flexJustify + ";",
		"  --sub-overflow: " + boxOverflow + ";",
		"  --sub-card-max-height: " + cardMaxHeight + ";",
		"  --sub-card-flex-shrink: " + cardFlexShrink + ";",
		"  --sub-card-min-height: " + cardMinHeight + ";",
		"  --sub-rows-overflow-y: " + rowsOverflowY + ";",
		"}",
	}
	if !s.SubShowMicPill {
		lines = append(lines, ".mic-pill { display: none !important; }")
	}
	if !s.SubShowLangBadges {
		lines = append(lines, ".lang-badge { display: none !important; }")
	}
	if !s.SubShowDividers {
		lines = append(lines, ".lang-row { border-top-color: transparent !important; }")
	}
	if !showBg {
		lines = append(lines, ".card { background: transparent !important; backdrop-filter: none !important; }")
	}
	if !showBorder {
		lines = append(lines,
			".card { border-color: transparent !important; box-shadow: none !important; }",
			".mic-pill { border-color: transparent !important; box-shadow: none !important; }",
		)
	}
	if s.SubTextOutline {
		lines = append(lines, ".lang-text { text-shadow: "+buildTextOutlineShadow(s.SubOutlineColor, s.SubOutlineWidth)+" !important; }")
	} else if !showBg {
		lines = append(lines, ".lang-text { text-shadow: 0 2px 6px rgba(0,0,0,0.95), 0 0 12px rgba(0,0,0,0.85) !important; }")
	}
	return strings.Join(lines, "\n")
}

// UnifiedWidgetLayout represents one module's placement, sizing, Z-order, scale, and visibility on the Unified Canvas.
type UnifiedWidgetLayout struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	W       float64 `json:"w"`
	H       float64 `json:"h"`
	Z       int     `json:"z"`
	Scale   int     `json:"scale"`
	Visible bool    `json:"visible"`
}

// DefaultUnifiedLayout returns the default Unified OBS Canvas widget placements for built-in and plugin widgets.
func DefaultUnifiedLayout(pluginWidgets []PluginOverlayWidget) map[string]UnifiedWidgetLayout {
	out := map[string]UnifiedWidgetLayout{
		"tts":       {X: 24, Y: 4, W: 52, H: 16, Z: 1, Scale: 100, Visible: true},
		"chat":      {X: 2, Y: 36, W: 28, H: 60, Z: 2, Scale: 100, Visible: true},
		"subtitles": {X: 22, Y: 74, W: 56, H: 22, Z: 3, Scale: 100, Visible: true},
	}
	for idx, w := range pluginWidgets {
		if strings.TrimSpace(w.Key) == "" {
			continue
		}
		defW := w.DefaultW
		if defW <= 0 {
			defW = 30
		}
		defH := w.DefaultH
		if defH <= 0 {
			defH = 20
		}
		out[w.Key] = UnifiedWidgetLayout{
			X:       w.DefaultX,
			Y:       w.DefaultY,
			W:       defW,
			H:       defH,
			Z:       4 + idx,
			Scale:   100,
			Visible: w.DefaultVisible,
		}
	}
	return out
}

// ParseUnifiedLayout merges saved UnifiedLayoutJSON onto defaults, clamping bounds and preserving extra saved plugin slots.
func ParseUnifiedLayout(layoutJSON string, pluginWidgets []PluginOverlayWidget) map[string]UnifiedWidgetLayout {
	out := DefaultUnifiedLayout(pluginWidgets)
	minSizes := make(map[string][2]float64, len(pluginWidgets))
	for _, w := range pluginWidgets {
		if strings.TrimSpace(w.Key) == "" {
			continue
		}
		mw := w.MinW
		if mw <= 0 {
			mw = 10
		}
		mh := w.MinH
		if mh <= 0 {
			mh = 8
		}
		minSizes[w.Key] = [2]float64{mw, mh}
	}

	if trimmed := strings.TrimSpace(layoutJSON); trimmed != "" {
		var rawMap map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &rawMap) == nil {
			for k, rawVal := range rawMap {
				base, hasBase := out[k]
				if !hasBase {
					base = UnifiedWidgetLayout{
						X:       0,
						Y:       0,
						W:       30,
						H:       20,
						Z:       len(out) + 1,
						Scale:   100,
						Visible: true,
					}
				}
				var parsed UnifiedWidgetLayout
				if json.Unmarshal(rawVal, &parsed) != nil {
					continue
				}
				var fields map[string]json.RawMessage
				_ = json.Unmarshal(rawVal, &fields)
				if _, ok := fields["x"]; ok {
					base.X = parsed.X
				}
				if _, ok := fields["y"]; ok {
					base.Y = parsed.Y
				}
				if _, ok := fields["w"]; ok {
					base.W = parsed.W
				}
				if _, ok := fields["h"]; ok {
					base.H = parsed.H
				}
				if _, ok := fields["z"]; ok {
					base.Z = parsed.Z
				}
				if _, ok := fields["scale"]; ok {
					base.Scale = parsed.Scale
				}
				if _, ok := fields["visible"]; ok {
					base.Visible = parsed.Visible
				}
				out[k] = base
			}
		}
	}

	for k, st := range out {
		minW, minH := 10.0, 8.0
		if lim, ok := minSizes[k]; ok {
			minW, minH = lim[0], lim[1]
		}
		st.W = clampFloat(roundTenth(st.W), minW, 100)
		st.H = clampFloat(roundTenth(st.H), minH, 100)
		st.X = clampFloat(roundTenth(st.X), 0, 100-st.W)
		st.Y = clampFloat(roundTenth(st.Y), 0, 100-st.H)
		if st.Z < -999 {
			st.Z = -999
		} else if st.Z > 999 {
			st.Z = 999
		}
		switch {
		case st.Scale <= 0:
			st.Scale = 100
		case st.Scale < 50:
			st.Scale = 50
		case st.Scale > 200:
			st.Scale = 200
		}
		out[k] = st
	}
	return out
}

// MarshalUnifiedLayout serializes a unified layout map to JSON.
func MarshalUnifiedLayout(layout map[string]UnifiedWidgetLayout) string {
	raw, err := json.Marshal(layout)
	if err != nil {
		return ""
	}
	return string(raw)
}

// hexToRGBA converts a #rrggbb or #rrggbbaa color into a CSS rgba() string. The final alpha is the
// color's own alpha channel (opaque when omitted) multiplied by alphaPct (0..100).
func hexToRGBA(hex string, alphaPct float64) string {
	a := clampFloat(alphaPct, 0, 100) / 100.0
	rv, gv, bv, av, ok := parseHexRGBA(hex)
	if !ok {
		return fmt.Sprintf("rgba(15, 23, 42, %.2f)", a)
	}
	return fmt.Sprintf("rgba(%d, %d, %d, %.2f)", rv, gv, bv, a*float64(av)/255.0)
}

// normalizeHexOrDefault validates a #rrggbb or #rrggbbaa color, returning fallback when invalid.
func normalizeHexOrDefault(raw, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	clean := strings.TrimPrefix(trimmed, "#")
	if len(clean) != 6 && len(clean) != 8 {
		return fallback
	}
	if _, err := strconv.ParseUint(clean, 16, 32); err != nil {
		return fallback
	}
	return "#" + clean
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return lo
	}
	return max(lo, min(hi, v))
}

func roundTenth(v float64) float64 {
	return math.Round(v*10) / 10
}

var orderedOverlayPlatforms = []string{
	"twitch",
	"youtube",
	"kick",
	"tiktok",
}

func isKnownOverlayPlatform(plat string) bool {
	switch plat {
	case "twitch", "youtube", "kick", "tiktok":
		return true
	default:
		return false
	}
}

var orderedEventColorCategories = []string{
	"positive",
	"actionable",
	"moderation",
}

// EventColorCategory maps an eventlog/chat event kind into one of the 3 colorizable event categories
// ("positive", "actionable", "moderation"), returning "" for standard chat messages, announcements,
// or unrecognized kinds.
func EventColorCategory(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "follow", "share", "like", "watch_streak",
		"sub", "resub", "gift_sub", "giftsub", "gift_redemption", "sub_upgrade", "membership", "gift_membership",
		"cheer", "bits_powerup", "bits_badge_tier", "gift",
		"super_chat", "superchat", "super_sticker", "supersticker", "charity_donation",
		"raid":
		return "positive"
	case "redemption", "held_for_review":
		return "actionable"
	case "moderation":
		return "moderation"
	default:
		return ""
	}
}

// PlatformBgHex returns the configured row background hex color for the given platform when PlatformRowColors is enabled.
func (s ChatTTSOverlayStyle) PlatformBgHex(platform string) (string, bool) {
	if !s.PlatformRowColors {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		return normalizeHexOrDefault(s.PlatformBgTwitch, "#1c1433"), true
	case "youtube":
		return normalizeHexOrDefault(s.PlatformBgYouTube, "#2a1219"), true
	case "kick":
		return normalizeHexOrDefault(s.PlatformBgKick, "#102418"), true
	case "tiktok":
		return normalizeHexOrDefault(s.PlatformBgTikTok, "#11222d"), true
	default:
		return "", false
	}
}

func (s ChatTTSOverlayStyle) eventAccentByCategory(cat string) (string, bool) {
	switch cat {
	case "positive":
		return normalizeHexOrDefault(s.EventColorPositive, "#34d399"), true
	case "actionable":
		return normalizeHexOrDefault(s.EventColorActionable, "#f59e0b"), true
	case "moderation":
		return normalizeHexOrDefault(s.EventColorMod, "#ef4444"), true
	default:
		return "", false
	}
}

// EffectivePlatformEventColors returns the 3 event-category accent colors for platform,
// falling back per-field to the global event colors.
func (s ChatTTSOverlayStyle) EffectivePlatformEventColors(platform string) PlatformEventColors {
	pos := normalizeHexOrDefault(s.EventColorPositive, "#34d399")
	act := normalizeHexOrDefault(s.EventColorActionable, "#f59e0b")
	mod := normalizeHexOrDefault(s.EventColorMod, "#ef4444")
	plat := strings.ToLower(strings.TrimSpace(platform))
	if cols, ok := s.PlatformEventColors[plat]; ok {
		pos = normalizeHexOrDefault(cols.Positive, pos)
		act = normalizeHexOrDefault(cols.Actionable, act)
		mod = normalizeHexOrDefault(cols.Mod, mod)
	}
	return PlatformEventColors{
		Positive:   pos,
		Actionable: act,
		Mod:        mod,
	}
}

func (s ChatTTSOverlayStyle) platformEventAccentByCategory(platform, cat string) (string, bool) {
	cols := s.EffectivePlatformEventColors(platform)
	switch cat {
	case "positive":
		return cols.Positive, true
	case "actionable":
		return cols.Actionable, true
	case "moderation":
		return cols.Mod, true
	default:
		return "", false
	}
}

// EventAccentForPlatform returns the configured accent hex color for platform and event kind
// when EventTypeColors is enabled, honoring EventColorsByPlatform when active.
func (s ChatTTSOverlayStyle) EventAccentForPlatform(platform, kind string) (string, bool) {
	if !s.EventTypeColors {
		return "", false
	}
	cat := EventColorCategory(kind)
	if cat == "" {
		return "", false
	}
	if s.EventColorsByPlatform {
		return s.platformEventAccentByCategory(platform, cat)
	}
	return s.eventAccentByCategory(cat)
}

// EventAccentHex returns the configured global accent hex color for the given event kind when EventTypeColors is enabled.
func (s ChatTTSOverlayStyle) EventAccentHex(kind string) (string, bool) {
	if !s.EventTypeColors {
		return "", false
	}
	cat := EventColorCategory(kind)
	if cat == "" {
		return "", false
	}
	return s.eventAccentByCategory(cat)
}

// PlatformNameHex returns the canonical platform username accent color.
func PlatformNameHex(platform string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		return "#B983FF", true
	case "youtube":
		return "#FF4D6D", true
	case "kick":
		return "#53FC18", true
	case "tiktok":
		return "#00F2FE", true
	default:
		return "", false
	}
}

// parseHexRGBA parses #rrggbb (alpha 255) or #rrggbbaa into 0..255 channels.
func parseHexRGBA(hex string) (r, g, b, a int, ok bool) {
	clean := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(clean) != 6 && len(clean) != 8 {
		return 0, 0, 0, 0, false
	}
	v, err := strconv.ParseUint(clean, 16, 32)
	if err != nil {
		return 0, 0, 0, 0, false
	}
	if len(clean) == 6 {
		return int(v>>16) & 0xFF, int(v>>8) & 0xFF, int(v) & 0xFF, 0xFF, true
	}
	return int(v>>24) & 0xFF, int(v>>16) & 0xFF, int(v>>8) & 0xFF, int(v) & 0xFF, true
}

// formatHexRGBA renders #rrggbb for opaque colors and #rrggbbaa otherwise.
func formatHexRGBA(r, g, b, a int) string {
	if a >= 0xFF {
		return fmt.Sprintf("#%02x%02x%02x", r, g, b)
	}
	return fmt.Sprintf("#%02x%02x%02x%02x", r, g, b, max(0, a))
}

// BlendHexColors linearly blends accentPct% (0..100) of accentHex over baseHex across all RGBA channels,
// returning #rrggbb when the result is opaque or #rrggbbaa otherwise.
func BlendHexColors(baseHex, accentHex string, accentPct float64) string {
	br, bg, bb, ba, ok1 := parseHexRGBA(baseHex)
	if !ok1 {
		br, bg, bb, ba = 15, 23, 42, 0xFF
	}
	ar, ag, ab, aa, ok2 := parseHexRGBA(accentHex)
	if !ok2 {
		return formatHexRGBA(br, bg, bb, ba)
	}
	t := clampFloat(accentPct, 0, 100) / 100.0
	lerp := func(x, y int) int {
		return max(0, min(255, int(math.Round(float64(x)*(1-t)+float64(y)*t))))
	}
	return formatHexRGBA(lerp(br, ar), lerp(bg, ag), lerp(bb, ab), lerp(ba, aa))
}
