package bot

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// TemplateContext provides variable & argument lookup for single-pass %token% and ~global~ interpolation.
type TemplateContext struct {
	Args              map[string]string
	ActionVars        map[string]string
	Store             *Store
	Platform          string
	UserID            string
	NowFunc           func() time.Time
	LookupOBS         func(key string) (string, bool)
	LookupCC          func(key string) (string, bool)
	LookupOverlay     func(key string) (string, bool)
	LookupChannelInfo func(subject, field string) (string, bool)
}

// Interpolate expands %key%, ~global~, %global.key%, %user.key%, %random(min,max)%, %pick(a,b,c)%,
// and inline Streamer.bot-style $math(...)$ expressions in a single pass so substituted values
// containing '%' or '~' cannot trigger recursive token expansion.
func Interpolate(tmpl string, ctx TemplateContext) string {
	if tmpl == "" {
		return tmpl
	}
	hasPct := strings.Contains(tmpl, "%")
	hasTilde := strings.Contains(tmpl, "~")
	hasMath := containsMathExpr(tmpl)
	if !hasPct && !hasTilde && !hasMath {
		return tmpl
	}

	out := tmpl
	if hasPct || hasTilde {
		var b strings.Builder
		b.Grow(len(tmpl) + 16)

		i := 0
		for i < len(tmpl) {
			ch := tmpl[i]
			if ch == '%' {
				endRel := strings.IndexByte(tmpl[i+1:], '%')
				if endRel < 0 {
					b.WriteByte('%')
					i++
					continue
				}
				token := tmpl[i+1 : i+1+endRel]
				if replacement, ok := evalToken(token, ctx); ok {
					b.WriteString(replacement)
					i = i + 1 + endRel + 1
					continue
				}
				// Not a recognized token (e.g. "50% of %something"): keep '%' literal and continue scanning.
				b.WriteByte('%')
				i++
				continue
			}
			if ch == '~' {
				endRel := strings.IndexByte(tmpl[i+1:], '~')
				if endRel < 0 {
					b.WriteByte('~')
					i++
					continue
				}
				token := tmpl[i+1 : i+1+endRel]
				if replacement, ok := evalTildeGlobalToken(token, ctx); ok {
					b.WriteString(replacement)
					i = i + 1 + endRel + 1
					continue
				}
				// Not a known global variable (e.g. decorative "~hello~"): keep '~' literal and continue scanning.
				b.WriteByte('~')
				i++
				continue
			}
			b.WriteByte(ch)
			i++
		}
		out = b.String()
	}

	if containsMathExpr(out) {
		out = evalMathExpressions(out)
	}
	return out
}

func evalTildeGlobalToken(token string, ctx TemplateContext) (string, bool) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" || ctx.Store == nil || strings.IndexFunc(trimmed, unicode.IsSpace) >= 0 {
		return "", false
	}
	baseKey, accessor := splitVarKeyAndAccessor(trimmed)
	if baseKey == "" {
		return "", false
	}
	if e, ok := ctx.Store.GetGlobalVar(baseKey, false); ok {
		return resolveListAccessor(e.Value, accessor)
	}
	if e, ok := ctx.Store.GetGlobalVar(baseKey, true); ok {
		return resolveListAccessor(e.Value, accessor)
	}
	return "", false
}

func ctxNow(ctx TemplateContext) time.Time {
	if ctx.NowFunc != nil {
		return ctx.NowFunc()
	}
	return time.Now()
}

var sbDateFormatReplacer = strings.NewReplacer(
	"yyyy", "2006",
	"yy", "06",
	"MMMM", "January",
	"MMM", "Jan",
	"MM", "01",
	"M", "1",
	"dddd", "Monday",
	"ddd", "Mon",
	"dd", "02",
	"d", "2",
	"HH", "15",
	"hh", "03",
	"h", "3",
	"mm", "04",
	"m", "4",
	"ss", "05",
	"s", "5",
	"tt", "PM",
	"fff", "000",
)

func formatSBDateLayout(now time.Time, rawFmt string) string {
	layout := sbDateFormatReplacer.Replace(rawFmt)
	return now.Format(layout)
}

func evalToken(token string, ctx TemplateContext) (string, bool) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return "", false
	}

	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "random(") && strings.HasSuffix(trimmed, ")") {
		inner := trimmed[len("random(") : len(trimmed)-1]
		parts := strings.Split(inner, ",")
		if len(parts) == 2 {
			minVal, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			maxVal, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
			if err1 == nil && err2 == nil {
				if maxVal < minVal {
					minVal, maxVal = maxVal, minVal
				}
				if minVal == maxVal {
					return strconv.Itoa(minVal), true
				}
				return strconv.Itoa(minVal + rand.IntN(maxVal-minVal+1)), true
			}
		}
		return "", false
	}

	if strings.HasPrefix(lower, "pick(") && strings.HasSuffix(trimmed, ")") {
		inner := trimmed[len("pick(") : len(trimmed)-1]
		parts := strings.Split(inner, ",")
		if len(parts) > 0 {
			choice := strings.TrimSpace(parts[rand.IntN(len(parts))])
			return choice, true
		}
		return "", false
	}

	if strings.HasPrefix(lower, "global.") {
		rawKey := strings.TrimSpace(trimmed[len("global."):])
		baseKey, accessor := splitVarKeyAndAccessor(rawKey)
		if baseKey != "" && ctx.Store != nil {
			if e, ok := ctx.Store.GetGlobalVar(baseKey, false); ok {
				return resolveListAccessor(e.Value, accessor)
			}
			if e, ok := ctx.Store.GetGlobalVar(baseKey, true); ok {
				return resolveListAccessor(e.Value, accessor)
			}
			return resolveListAccessor("", accessor)
		}
	}

	if strings.HasPrefix(lower, "session.") {
		rawKey := strings.TrimSpace(trimmed[len("session."):])
		baseKey, accessor := splitVarKeyAndAccessor(rawKey)
		if baseKey != "" && ctx.Store != nil {
			if e, ok := ctx.Store.GetGlobalVar(baseKey, true); ok {
				return resolveListAccessor(e.Value, accessor)
			}
			return resolveListAccessor("", accessor)
		}
	}

	if strings.HasPrefix(lower, "action.") || strings.HasPrefix(lower, "local.") {
		dot := strings.IndexByte(trimmed, '.')
		rawKey := ""
		if dot >= 0 && dot+1 < len(trimmed) {
			rawKey = strings.TrimSpace(trimmed[dot+1:])
		}
		baseKey, accessor := splitVarKeyAndAccessor(rawKey)
		if baseKey != "" && ctx.ActionVars != nil {
			if val, ok := ctx.ActionVars[baseKey]; ok {
				return resolveListAccessor(val, accessor)
			}
			for k, v := range ctx.ActionVars {
				if strings.EqualFold(k, baseKey) {
					return resolveListAccessor(v, accessor)
				}
			}
			return resolveListAccessor("", accessor)
		}
	}

	if ctx.LookupChannelInfo != nil {
		switch lower {
		case "user.streamtitle":
			if val, ok := ctx.LookupChannelInfo("user", "streamTitle"); ok {
				return val, true
			}
		case "user.category":
			if val, ok := ctx.LookupChannelInfo("user", "category"); ok {
				return val, true
			}
		case "targetuser.streamtitle":
			if val, ok := ctx.LookupChannelInfo("targetUser", "streamTitle"); ok {
				return val, true
			}
		case "targetuser.category":
			if val, ok := ctx.LookupChannelInfo("targetUser", "category"); ok {
				return val, true
			}
		}
	}

	if strings.HasPrefix(lower, "user.") {
		rawKey := strings.TrimSpace(trimmed[len("user."):])
		baseKey, accessor := splitVarKeyAndAccessor(rawKey)
		if baseKey != "" && ctx.Store != nil {
			if e, ok := ctx.Store.GetUserVar(ctx.Platform, ctx.UserID, baseKey); ok {
				return resolveListAccessor(e.Value, accessor)
			}
			return resolveListAccessor("", accessor)
		}
	}

	if ctx.LookupOBS != nil {
		var obsKey string
		switch lower {
		case "obs.scene", "obsscene", "currentscene":
			obsKey = "scene"
		case "obs.previousscene", "obspreviousscene", "previousscene":
			obsKey = "previous_scene"
		case "obs.previewscene", "obspreviewscene":
			obsKey = "preview_scene"
		case "obs.connected", "obsconnected":
			obsKey = "connected"
		case "obs.streaming", "obsstreaming":
			obsKey = "streaming"
		case "obs.recording", "obsrecording":
			obsKey = "recording"
		default:
			if strings.HasPrefix(lower, "obs.muted(") && strings.HasSuffix(trimmed, ")") {
				inner := strings.TrimSpace(trimmed[len("obs.muted(") : len(trimmed)-1])
				inner = strings.Trim(inner, `"'`)
				if inner != "" {
					obsKey = "muted:" + inner
				}
			}
		}
		if obsKey != "" {
			if val, ok := ctx.LookupOBS(obsKey); ok {
				return val, true
			}
		}
	}

	if ctx.LookupCC != nil {
		switch lower {
		case "cc.paused", "ccpaused", "subtitles.paused", "subtitlespaused":
			if val, ok := ctx.LookupCC("paused"); ok {
				return val, true
			}
		}
	}

	if ctx.LookupOverlay != nil {
		var overlayKey string
		switch {
		case strings.HasPrefix(lower, "overlay.visible(") && strings.HasSuffix(trimmed, ")"):
			inner := strings.TrimSpace(trimmed[len("overlay.visible(") : len(trimmed)-1])
			overlayKey = strings.Trim(inner, `"'`)
		case strings.HasPrefix(lower, "overlay.visible:"):
			inner := strings.TrimSpace(trimmed[len("overlay.visible:"):])
			overlayKey = strings.Trim(inner, `"'`)
		}
		if overlayKey != "" {
			if val, ok := ctx.LookupOverlay(overlayKey); ok {
				return val, true
			}
		}
	}

	if ctx.Args != nil {
		if val, ok := ctx.Args[trimmed]; ok {
			return val, true
		}
		for k, v := range ctx.Args {
			if strings.EqualFold(k, trimmed) {
				return v, true
			}
		}
	}

	switch lower {
	case "date":
		return ctxNow(ctx).Format("2006/01/02"), true
	case "time":
		return ctxNow(ctx).Format("15:04"), true
	case "longtime":
		return ctxNow(ctx).Format("15:04:05"), true
	case "unixtime":
		return strconv.FormatInt(ctxNow(ctx).Unix(), 10), true
	case "filedatetime":
		return ctxNow(ctx).Format("2006-01-02_15-04-05"), true
	case "utcdate":
		return ctxNow(ctx).UTC().Format("2006/01/02"), true
	case "utctime":
		return ctxNow(ctx).UTC().Format("15:04"), true
	}
	if strings.HasPrefix(lower, "date:") && len(trimmed) > len("date:") {
		return formatSBDateLayout(ctxNow(ctx), trimmed[len("date:"):]), true
	}
	if strings.HasPrefix(lower, "time:") && len(trimmed) > len("time:") {
		return formatSBDateLayout(ctxNow(ctx), trimmed[len("time:"):]), true
	}
	if strings.HasPrefix(lower, "utcdate:") && len(trimmed) > len("utcdate:") {
		return formatSBDateLayout(ctxNow(ctx).UTC(), trimmed[len("utcdate:"):]), true
	}
	if strings.HasPrefix(lower, "utctime:") && len(trimmed) > len("utctime:") {
		return formatSBDateLayout(ctxNow(ctx).UTC(), trimmed[len("utctime:"):]), true
	}
	return "", false
}

func splitVarKeyAndAccessor(keyExpr string) (baseKey, accessor string) {
	trimmed := strings.TrimSpace(keyExpr)
	if trimmed == "" {
		return "", ""
	}
	if strings.HasSuffix(trimmed, "]") {
		if lb := strings.LastIndexByte(trimmed, '['); lb > 0 {
			idxStr := strings.TrimSpace(trimmed[lb+1 : len(trimmed)-1])
			if idx, err := strconv.Atoi(idxStr); err == nil && idx >= 0 {
				return strings.TrimSpace(trimmed[:lb]), trimmed[lb:]
			}
		}
	}
	lower := strings.ToLower(trimmed)
	for _, suf := range []string{".count", ".length", ".join", ".random"} {
		if strings.HasSuffix(lower, suf) && len(trimmed) > len(suf) {
			return strings.TrimSpace(trimmed[:len(trimmed)-len(suf)]), suf
		}
	}
	return trimmed, ""
}

func resolveListAccessor(rawVal, accessor string) (string, bool) {
	if accessor == "" {
		return rawVal, true
	}
	items := config.ParseBotList(rawVal)
	switch strings.ToLower(accessor) {
	case ".count", ".length":
		return strconv.Itoa(len(items)), true
	case ".join":
		return strings.Join(items, ", "), true
	case ".random":
		if len(items) == 0 {
			return "", true
		}
		return items[rand.IntN(len(items))], true
	default:
		if strings.HasPrefix(accessor, "[") && strings.HasSuffix(accessor, "]") {
			idx, err := strconv.Atoi(strings.TrimSpace(accessor[1 : len(accessor)-1]))
			if err == nil && idx >= 0 && idx < len(items) {
				return items[idx], true
			}
			return "", true
		}
		return rawVal, true
	}
}
