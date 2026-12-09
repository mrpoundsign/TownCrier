package bot

import (
	"encoding/base64"
	"fmt"
	"html"
	"strings"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	// DefaultBotDeckColor is the default Electric Sky Blue accent for Bot Action tiles.
	DefaultBotDeckColor = "#38BDF8"
	// DefaultBotDeckBg is the default Obsidian Slate background for Bot Action tiles.
	DefaultBotDeckBg = "#0F172A"
	// DefaultBotDeckIcon uses the TownCrier megaphone mark by default on deck tiles.
	DefaultBotDeckIcon = "towncrier"
)

// ActionVisual holds the live deck tile appearance for a TownCrier Bot Action.
type ActionVisual struct {
	Title           string
	Subtitle        string
	Color           string
	BackgroundColor string
	Image           string
	Icon            string
	State           int
	HasProgress     bool
	ProgressPercent int
	FeedbackValue   string
}

// NormalizeDeckIcon maps a deck icon preset key to a canonical supported identifier.
func NormalizeDeckIcon(icon string) string {
	switch strings.ToLower(strings.TrimSpace(icon)) {
	case "", "towncrier", "logo", "megaphone":
		return DefaultBotDeckIcon
	case "bolt", "bot", "lightning":
		return "bolt"
	case "mic", "microphone":
		return "mic"
	case "mic_off", "mic-off", "micoff", "mic_muted":
		return "mic_off"
	case "volume", "speaker", "audio":
		return "volume"
	case "volume_off", "volume-off", "mute", "muted":
		return "volume_off"
	case "eye", "show", "visible":
		return "eye"
	case "eye_off", "eye-off", "hide", "hidden":
		return "eye_off"
	case "broadcast", "live", "stream":
		return "broadcast"
	case "record", "rec":
		return "record"
	case "alert", "warning", "warn":
		return "alert"
	case "check", "ok", "success":
		return "check"
	case "play":
		return "play"
	case "pause":
		return "pause"
	default:
		return DefaultBotDeckIcon
	}
}

// DefaultBotActionVisual computes the resting deck tile appearance for act from its optional
// DeckVisual overrides and TownCrier logo defaults.
func DefaultBotActionVisual(act config.BotActionDef) ActionVisual {
	title := strings.TrimSpace(act.Name)
	if title == "" {
		title = strings.TrimSpace(act.ID)
	}
	subtitle := ""
	color := DefaultBotDeckColor
	bg := DefaultBotDeckBg
	icon := DefaultBotDeckIcon
	state := 0

	if dv := act.DeckVisual; dv != nil {
		if t := strings.TrimSpace(dv.Title); t != "" {
			title = t
		}
		if s := strings.TrimSpace(dv.Subtitle); s != "" {
			subtitle = s
		}
		if c := sanitizeHexColor(dv.Color, ""); c != "" {
			color = c
		}
		if b := sanitizeHexColor(dv.BackgroundColor, ""); b != "" {
			bg = b
		}
		if ic := strings.TrimSpace(dv.Icon); ic != "" {
			icon = NormalizeDeckIcon(ic)
		}
		if dv.State != 0 {
			state = dv.State
		}
	}

	fb := subtitle
	if fb == "" {
		fb = title
	}
	return ActionVisual{
		Title:           title,
		Subtitle:        subtitle,
		Color:           color,
		BackgroundColor: bg,
		Icon:            icon,
		Image:           RenderBotDeckTileSVG(icon, color, bg, title, subtitle, state),
		State:           state,
		FeedbackValue:   fb,
	}
}

func sanitizeHexColor(raw, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	if !strings.HasPrefix(trimmed, "#") {
		if isHexDigits(trimmed) && (len(trimmed) == 3 || len(trimmed) == 6 || len(trimmed) == 8) {
			return "#" + strings.ToUpper(trimmed)
		}
		return fallback
	}
	hexPart := trimmed[1:]
	if isHexDigits(hexPart) && (len(hexPart) == 3 || len(hexPart) == 6 || len(hexPart) == 8) {
		return "#" + strings.ToUpper(hexPart)
	}
	return fallback
}

func isHexDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func truncateDeckLabel(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

// RenderBotDeckTileSVG renders a 144x144 Obsidian Slate SVG tile encoded as a base64 data URI.
// All rounded rects explicitly set both rx and ry so oksvg rasterizers preserve corner curves.
func RenderBotDeckTileSVG(icon, color, bgColor, title, subtitle string, state int) string {
	accent := sanitizeHexColor(color, DefaultBotDeckColor)
	bg := sanitizeHexColor(bgColor, DefaultBotDeckBg)
	normIcon := NormalizeDeckIcon(icon)

	fgAccent := accent
	if strings.EqualFold(accent, bg) {
		fgAccent = "#F8FAFC"
	}

	safeTitle := html.EscapeString(truncateDeckLabel(title, 14))
	safeSub := html.EscapeString(truncateDeckLabel(subtitle, 16))

	iconMarkup := renderDeckIconMarkup(normIcon, fgAccent)
	var borderElem string
	if state != 0 {
		borderElem = fmt.Sprintf(`<rect x="4" y="4" width="136" height="136" rx="12" ry="12" fill="none" stroke="%s" stroke-width="5"/>`, fgAccent)
	} else if strings.EqualFold(bg, DefaultBotDeckBg) && !strings.EqualFold(accent, DefaultBotDeckColor) {
		borderElem = fmt.Sprintf(`<rect x="4" y="4" width="136" height="136" rx="12" ry="12" fill="none" stroke="%s" stroke-width="3"/>`, fgAccent)
	}

	var subElem string
	if safeSub != "" {
		subElem = fmt.Sprintf(`<text x="72" y="125" text-anchor="middle" font-family="sans-serif" font-size="12" font-weight="700" fill="%s">%s</text>`, fgAccent, safeSub)
	}

	titleY := "106"
	if safeSub == "" {
		titleY = "114"
	}

	svg := fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">`+
			`<rect width="144" height="144" rx="14" ry="14" fill="%s"/>`+
			`%s`+
			`%s`+
			`<text x="72" y="%s" text-anchor="middle" font-family="sans-serif" font-size="14" font-weight="700" fill="#F8FAFC">%s</text>`+
			`%s`+
			`</svg>`,
		bg, borderElem, iconMarkup, titleY, safeTitle, subElem,
	)
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}

func renderDeckIconMarkup(icon, accent string) string {
	switch icon {
	case "bolt":
		return fmt.Sprintf(`<polygon points="78,22 50,56 70,56 64,82 94,46 74,46" fill="%s"/>`, accent)
	case "mic":
		return fmt.Sprintf(
			`<rect x="61" y="24" width="22" height="36" rx="11" ry="11" fill="none" stroke="%s" stroke-width="4"/>`+
				`<path d="M51,48 A21,21 0 0 0 93,48" fill="none" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<line x1="72" y1="69" x2="72" y2="82" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<line x1="58" y1="82" x2="86" y2="82" stroke="%s" stroke-width="4" stroke-linecap="round"/>`,
			accent, accent, accent, accent,
		)
	case "mic_off":
		return fmt.Sprintf(
			`<rect x="61" y="24" width="22" height="36" rx="11" ry="11" fill="none" stroke="%s" stroke-width="4"/>`+
				`<path d="M51,48 A21,21 0 0 0 93,48" fill="none" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<line x1="72" y1="69" x2="72" y2="82" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<line x1="58" y1="82" x2="86" y2="82" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<line x1="48" y1="26" x2="96" y2="76" stroke="%s" stroke-width="5" stroke-linecap="round"/>`,
			accent, accent, accent, accent, accent,
		)
	case "volume":
		return fmt.Sprintf(
			`<polygon points="40,42 54,42 70,26 70,70 54,54 40,54" fill="#F8FAFC"/>`+
				`<path d="M80,37 Q90,48 80,59" fill="none" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<path d="M90,29 Q104,48 90,67" fill="none" stroke="%s" stroke-width="4" stroke-linecap="round"/>`,
			accent, accent,
		)
	case "volume_off":
		return fmt.Sprintf(
			`<polygon points="40,42 54,42 70,26 70,70 54,54 40,54" fill="#F8FAFC"/>`+
				`<line x1="82" y1="38" x2="100" y2="58" stroke="%s" stroke-width="5" stroke-linecap="round"/>`+
				`<line x1="100" y1="38" x2="82" y2="58" stroke="%s" stroke-width="5" stroke-linecap="round"/>`,
			accent, accent,
		)
	case "eye":
		return fmt.Sprintf(
			`<path d="M36,50 Q72,22 108,50 Q72,78 36,50 Z" fill="none" stroke="%s" stroke-width="4" stroke-linejoin="round"/>`+
				`<circle cx="72" cy="50" r="9" fill="#F8FAFC"/>`,
			accent,
		)
	case "eye_off":
		return fmt.Sprintf(
			`<path d="M36,50 Q72,22 108,50 Q72,78 36,50 Z" fill="none" stroke="%s" stroke-width="4" stroke-linejoin="round"/>`+
				`<circle cx="72" cy="50" r="8" fill="none" stroke="%s" stroke-width="3"/>`+
				`<line x1="44" y1="26" x2="100" y2="74" stroke="%s" stroke-width="5" stroke-linecap="round"/>`,
			accent, accent, accent,
		)
	case "broadcast":
		return fmt.Sprintf(
			`<circle cx="72" cy="50" r="8" fill="%s"/>`+
				`<path d="M55,34 Q44,50 55,66" fill="none" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<path d="M89,34 Q100,50 89,66" fill="none" stroke="%s" stroke-width="4" stroke-linecap="round"/>`+
				`<path d="M44,24 Q28,50 44,76" fill="none" stroke="#F8FAFC" stroke-width="4" stroke-linecap="round"/>`+
				`<path d="M100,24 Q116,50 100,76" fill="none" stroke="#F8FAFC" stroke-width="4" stroke-linecap="round"/>`,
			accent, accent, accent,
		)
	case "record":
		return fmt.Sprintf(
			`<circle cx="72" cy="50" r="24" fill="none" stroke="#F8FAFC" stroke-width="4"/>`+
				`<circle cx="72" cy="50" r="13" fill="%s"/>`,
			accent,
		)
	case "alert":
		return fmt.Sprintf(
			`<polygon points="72,22 104,76 40,76" fill="none" stroke="%s" stroke-width="4" stroke-linejoin="round"/>`+
				`<line x1="72" y1="38" x2="72" y2="56" stroke="#F8FAFC" stroke-width="4" stroke-linecap="round"/>`+
				`<circle cx="72" cy="66" r="3" fill="#F8FAFC"/>`,
			accent,
		)
	case "check":
		return fmt.Sprintf(
			`<circle cx="72" cy="50" r="24" fill="none" stroke="%s" stroke-width="4"/>`+
				`<polyline points="59,51 68,60 87,40" fill="none" stroke="#F8FAFC" stroke-width="4.5" stroke-linecap="round" stroke-linejoin="round"/>`,
			accent,
		)
	case "play":
		return fmt.Sprintf(`<polygon points="56,28 98,50 56,72" fill="%s"/>`, accent)
	case "pause":
		return fmt.Sprintf(
			`<rect x="52" y="28" width="13" height="44" rx="4" ry="4" fill="%s"/>`+
				`<rect x="79" y="28" width="13" height="44" rx="4" ry="4" fill="%s"/>`,
			accent, accent,
		)
	default: // "towncrier" simplified megaphone brand mark
		return fmt.Sprintf(
			`<path d="M62,67 L67,66 L70,76 C71.5,79 76.5,77.5 76,74 L73,64 L78,63 L81,75 C83,82 68,85 65,77 Z" fill="#CBD5E1"/>`+
				`<polygon points="45,56 87,22 101,58 52,70" fill="#F8FAFC"/>`+
				`<polygon points="50,66 97,48 101,58 52,70" fill="#CBD5E1"/>`+
				`<polygon points="45,56 51,51 58,68 52,70" fill="%s"/>`+
				`<path d="M39,59 C37,60 36,62.5 38,65 L41,71.5 C42,74 45,74.5 47,73.5 L50,72 L43,57 Z" fill="%s"/>`+
				`<path d="M86,19 C82.5,19 83.3,28.4 87.6,39.6 C92.0,50.8 98.3,60 101.8,60 C105.2,60 104.4,50.8 100.1,39.6 C95.7,28.4 89.4,19 86,19 Z" fill="#0F172A" stroke="%s" stroke-width="3"/>`,
			accent, accent, accent,
		)
	}
}
