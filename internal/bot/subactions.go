package bot

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	maxActionDepth       = 8
	maxForEachIterations = 250
	maxRepeatIterations  = 250
	maxWhileIterations   = 1000
)

var botLogURLRegex = regexp.MustCompile(`(?i)https?://(?:[^\s"'<>()\[\]/?#]+@)?(?:\[[0-9a-fA-F:%._-]+\][^\s"'<>)\]]*|[^\s"'<>)\]]+)`)

// sanitizeBotLogError redacts URL credentials and query strings before writing
// step errors to the persistent application log.
func sanitizeBotLogError(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	sanitized := botLogURLRegex.ReplaceAllStringFunc(clean, func(match string) string {
		trimmed := strings.TrimRight(match, ".,;:")
		suffix := match[len(trimmed):]
		parsed, err := url.Parse(trimmed)
		if err != nil {
			if schemeIdx := strings.Index(trimmed, "://"); schemeIdx >= 0 {
				rest := trimmed[schemeIdx+3:]
				if atIdx := strings.IndexByte(rest, '@'); atIdx >= 0 {
					slashIdx := strings.IndexAny(rest, "/?#")
					if slashIdx < 0 || atIdx < slashIdx {
						rest = "REDACTED@" + rest[atIdx+1:]
					}
				}
				if cut := strings.IndexAny(rest, "/?#"); cut >= 0 {
					return trimmed[:schemeIdx+3] + rest[:cut] + "/[REDACTED]" + suffix
				}
				return trimmed[:schemeIdx+3] + rest + suffix
			}
			return match
		}
		if parsed.User != nil {
			parsed.User = url.User("REDACTED")
		}
		hasPath := parsed.Path != "" && parsed.Path != "/"
		hasQuery := parsed.RawQuery != "" || strings.Contains(trimmed, "?")
		if hasPath {
			parsed.Path = ""
			parsed.RawPath = ""
		}
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		parsed.RawFragment = ""
		out := parsed.String()
		if hasPath {
			out += "/[REDACTED]"
		}
		if hasQuery {
			out += "?[REDACTED]"
		}
		return out + suffix
	})
	return truncateTraceDetail(sanitized, 240)
}

type execState struct {
	ctx                context.Context
	args               map[string]string
	actionVars         map[string]string
	actionVarKinds     map[string]string
	actionVarSensitive map[string]bool
	channelInfoCache   map[string]ChannelInfo
	platform          string
	userID            string
	channel           string
	replyID           string
	depth             int
	broken            bool
	stopOnError       bool
	stepErrored       bool
	hadError          bool
	lastStepErr       string
	loopBreak         bool
	loopContinue      bool
	loopDepth         int
	isTest            bool
	trace             *ActionRunResult
	traceDepth        int
	currentActionName string
}

func saveRestoreLoopArgs(st *execState, keys ...string) func() {
	if st == nil {
		return func() {}
	}
	if st.args == nil {
		st.args = make(map[string]string, len(keys))
	}
	type savedArg struct {
		val     string
		present bool
	}
	saved := make(map[string]savedArg, len(keys))
	for _, k := range keys {
		if k == "" {
			continue
		}
		v, ok := st.args[k]
		saved[k] = savedArg{val: v, present: ok}
	}
	return func() {
		for k, s := range saved {
			if s.present {
				st.args[k] = s.val
			} else {
				delete(st.args, k)
			}
		}
	}
}

func (e *Engine) executeAction(ctx context.Context, cfg config.BotAutomationConfig, action config.BotActionDef, st *execState) {
	if !action.Enabled || ctx.Err() != nil || st.depth >= maxActionDepth {
		return
	}
	prevCtx := st.ctx
	prevActionName := st.currentActionName
	prevStopOnError := st.stopOnError
	if st.args == nil {
		st.args = make(map[string]string)
	}
	prevArgActionID, hadArgActionID := st.args["actionId"]
	prevArgActionName, hadArgActionName := st.args["actionName"]
	// Preserve root/caller actionId and actionName across nested run_action calls so helper scripts
	// (such as Streamer.bot Configuration Helper) resolve the caller's config filename.
	setArgActionID := !hadArgActionID || strings.TrimSpace(prevArgActionID) == ""
	setArgActionName := !hadArgActionName || strings.TrimSpace(prevArgActionName) == ""
	if setArgActionID {
		st.args["actionId"] = action.ID
	}
	if setArgActionName {
		st.args["actionName"] = action.Name
	}
	st.ctx = ctx
	st.currentActionName = traceActionLabel(action.Name, action.ID)
	st.stopOnError = action.StopOnError
	if !st.isTest && e.bridge.OnActionLifecycle != nil {
		e.bridge.OnActionLifecycle(action.ID, action.Name, false)
	}
	defer func() {
		if !st.isTest && e.bridge.OnActionLifecycle != nil {
			e.bridge.OnActionLifecycle(action.ID, action.Name, true)
		}
		st.ctx = prevCtx
		st.currentActionName = prevActionName
		st.stopOnError = prevStopOnError
		if setArgActionID {
			if hadArgActionID {
				st.args["actionId"] = prevArgActionID
			} else {
				delete(st.args, "actionId")
			}
		}
		if setArgActionName {
			if hadArgActionName {
				st.args["actionName"] = prevArgActionName
			} else {
				delete(st.args, "actionName")
			}
		}
	}()
	if st.channelInfoCache == nil {
		st.channelInfoCache = make(map[string]ChannelInfo)
	}
	if st.actionVars == nil {
		st.actionVars = make(map[string]string, len(action.Variables))
		st.actionVarKinds = make(map[string]string, len(action.Variables))
		st.actionVarSensitive = make(map[string]bool, len(action.Variables))
		for _, v := range action.Variables {
			name := strings.TrimSpace(v.Name)
			if name == "" {
				continue
			}
			st.actionVars[name] = v.DefaultValue
			st.actionVarKinds[name] = v.Kind
			st.actionVarSensitive[name] = v.Sensitive
		}
	}
	for _, sa := range action.SubActions {
		if ctx.Err() != nil || st.broken || st.loopBreak || st.loopContinue {
			return
		}
		if !sa.Enabled {
			if st.traceEnabled() {
				st.recordStep(sa.Kind, sa.Kind, "Step is disabled", StepStatusSkipped, 0)
			}
			continue
		}
		e.executeSubAction(ctx, cfg, sa, st)
	}
}

func (e *Engine) templateCtx(st *execState) TemplateContext {
	return TemplateContext{
		Args:       st.args,
		ActionVars: st.actionVars,
		Store:      e.store,
		Platform:   st.platform,
		UserID:     st.userID,
		LookupOBS: func(key string) (string, bool) {
			switch key {
			case "connected":
				if e.obs != nil && e.obs.IsConnected() {
					return "true", true
				}
				return "false", true
			case "streaming":
				if e.obs == nil || !e.obs.IsConnected() {
					return "false", true
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				return strconv.FormatBool(e.obs.ResolveStreamActive(ctx)), true
			case "recording":
				if e.obs == nil || !e.obs.IsConnected() {
					return "false", true
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				return strconv.FormatBool(e.obs.ResolveRecordActive(ctx)), true
			case "scene":
				if e.obs == nil {
					return "", true
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				return e.obs.ResolveCurrentProgramScene(ctx), true
			case "previous_scene":
				if e.obs == nil {
					return "", true
				}
				return e.obs.PreviousProgramScene(), true
			case "preview_scene":
				if e.obs == nil {
					return "", true
				}
				return e.obs.CurrentPreviewScene(), true
			default:
				if inputName, ok := strings.CutPrefix(key, "muted:"); ok {
					if e.obs == nil {
						return "", true
					}
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					if muted, found := e.obs.ResolveInputMute(ctx, inputName); found {
						return strconv.FormatBool(muted), true
					}
					return "", true
				}
				return "", false
			}
		},
		LookupCC: func(key string) (string, bool) {
			if key == "paused" {
				if e.bridge.IsVoiceSubtitlesPaused != nil && e.bridge.IsVoiceSubtitlesPaused() {
					return "true", true
				}
				return "false", true
			}
			return "", false
		},
		LookupOverlay: func(key string) (string, bool) {
			if e.bridge.IsOverlayObjectVisible == nil {
				return "", false
			}
			if vis, ok := e.bridge.IsOverlayObjectVisible(key); ok {
				return strconv.FormatBool(vis), true
			}
			return "", false
		},
		LookupChannelInfo: func(subject, field string) (string, bool) {
			return e.resolveChannelInfoToken(st, subject, field)
		},
	}
}

func pickChannelInfoField(ci ChannelInfo, field string) string {
	switch field {
	case "streamTitle":
		return ci.Title
	case "category":
		return ci.Category
	default:
		return ""
	}
}

func (e *Engine) resolveChannelInfoToken(st *execState, subject, field string) (string, bool) {
	if st == nil {
		return "", true
	}
	plat := strings.ToLower(strings.TrimSpace(st.platform))
	if plat == "" && st.args != nil {
		plat = strings.ToLower(strings.TrimSpace(st.args["platform"]))
	}

	var uid, login string
	switch subject {
	case "user":
		uid = strings.TrimSpace(st.userID)
		if uid == "" && st.args != nil {
			uid = strings.TrimSpace(st.args["userId"])
		}
		if st.args != nil {
			login = strings.TrimSpace(st.args["user"])
		}
	case "targetUser":
		if st.args != nil {
			login = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(st.args["targetUser"]), "@"))
			if login == "" {
				login = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(st.args["arg0"]), "@"))
			}
			if login != "" {
				if strings.EqualFold(login, strings.TrimSpace(st.args["user"])) {
					uid = strings.TrimSpace(st.userID)
					if uid == "" {
						uid = strings.TrimSpace(st.args["userId"])
					}
				} else if strings.EqualFold(login, strings.TrimSpace(st.args["lookupUser"])) && strings.TrimSpace(st.args["lookupUserId"]) != "" {
					uid = strings.TrimSpace(st.args["lookupUserId"])
				}
			}
		}
	}

	if st.isTest && (uid == "test-user-1" || strings.EqualFold(login, "tester")) {
		return pickChannelInfoField(ChannelInfo{
			Title:    "Test Stream Title",
			Category: "Just Chatting",
		}, field), true
	}

	if (uid == "" && login == "") || e.bridge.LookupChannelInfo == nil {
		return "", true
	}

	var key string
	if uid != "" {
		key = plat + "|id:" + uid
	} else {
		key = plat + "|login:" + strings.ToLower(login)
	}

	if st.channelInfoCache == nil {
		st.channelInfoCache = make(map[string]ChannelInfo)
	}
	if cached, ok := st.channelInfoCache[key]; ok {
		return pickChannelInfoField(cached, field), true
	}

	baseCtx := st.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
	defer cancel()

	info, err := e.bridge.LookupChannelInfo(lookupCtx, plat, uid, login)
	if err != nil {
		if e.bridge.Logf != nil {
			e.bridge.Logf("Channel info lookup (%s %s/%s) failed: %v", plat, uid, login, err)
		}
		st.channelInfoCache[key] = ChannelInfo{}
		return "", true
	}
	st.channelInfoCache[key] = info
	if uid != "" && login != "" {
		st.channelInfoCache[plat+"|login:"+strings.ToLower(login)] = info
	}
	return pickChannelInfoField(info, field), true
}

func (e *Engine) interpolate(raw string, st *execState) string {
	return Interpolate(raw, e.templateCtx(st))
}

var jsonNumberRe = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

func parseJSONPrimitiveValue(resolved string) (any, bool) {
	trimmed := strings.TrimSpace(resolved)
	switch trimmed {
	case "true":
		return true, true
	case "false":
		return false, true
	case "null":
		return nil, true
	}
	if jsonNumberRe.MatchString(trimmed) {
		return json.Number(trimmed), true
	}
	return nil, false
}

func isJSONWS(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func prepareUnquotedJSONPlaceholders(raw string) (string, map[string]string) {
	if !strings.ContainsAny(raw, "%~$") {
		return raw, nil
	}
	prefix := "__TC_JSON_PH_" + cryptorand.Text() + "_"
	for strings.Contains(raw, prefix) {
		prefix += "X"
	}

	var b strings.Builder
	b.Grow(len(raw) + 32)
	var sentinels map[string]string
	inString := false
	escaped := false
	var lastNonWS byte

	for i := 0; i < len(raw); {
		ch := raw[i]
		if inString {
			b.WriteByte(ch)
			switch {
			case escaped:
				escaped = false
			case ch == '\\':
				escaped = true
			case ch == '"':
				inString = false
				lastNonWS = '"'
			}
			i++
			continue
		}

		if ch == '"' {
			inString = true
			b.WriteByte(ch)
			i++
			continue
		}

		if (lastNonWS == ':' || lastNonWS == '[' || lastNonWS == ',') && (ch == '%' || ch == '~' || ch == '$') {
			tokEnd := -1
			switch ch {
			case '%':
				if endRel := strings.IndexByte(raw[i+1:], '%'); endRel > 0 {
					inner := raw[i+1 : i+1+endRel]
					if !strings.ContainsAny(inner, "\r\n") {
						tokEnd = i + 1 + endRel + 1
					}
				}
			case '~':
				if endRel := strings.IndexByte(raw[i+1:], '~'); endRel > 0 {
					inner := raw[i+1 : i+1+endRel]
					if strings.IndexFunc(inner, unicode.IsSpace) < 0 {
						tokEnd = i + 1 + endRel + 1
					}
				}
			case '$':
				if len(raw)-i >= len(mathPrefix) && strings.EqualFold(raw[i:i+len(mathPrefix)], mathPrefix) {
					if endParen, ok := findClosingMathToken(raw, i+len(mathPrefix)); ok {
						tokEnd = endParen + 2
					}
				}
			}
			if tokEnd > i {
				j := tokEnd
				for j < len(raw) && isJSONWS(raw[j]) {
					j++
				}
				if j < len(raw) && (raw[j] == ',' || raw[j] == '}' || raw[j] == ']') {
					if sentinels == nil {
						sentinels = make(map[string]string)
					}
					sentinel := prefix + strconv.Itoa(len(sentinels)) + "__"
					sentinels[sentinel] = raw[i:tokEnd]
					b.WriteByte('"')
					b.WriteString(sentinel)
					b.WriteByte('"')
					i = tokEnd
					lastNonWS = '"'
					continue
				}
			}
		}

		b.WriteByte(ch)
		if !isJSONWS(ch) {
			lastNonWS = ch
		}
		i++
	}

	if len(sentinels) == 0 {
		return raw, nil
	}
	return b.String(), sentinels
}

func (e *Engine) interpolateJSONValue(v any, st *execState, unquotedPlaceholders map[string]string) any {
	switch val := v.(type) {
	case string:
		if rawExpr, ok := unquotedPlaceholders[val]; ok {
			resolved := e.interpolate(rawExpr, st)
			if prim, isPrim := parseJSONPrimitiveValue(resolved); isPrim {
				return prim
			}
			return resolved
		}
		return e.interpolate(val, st)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = e.interpolateJSONValue(item, st, unquotedPlaceholders)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[e.interpolate(k, st)] = e.interpolateJSONValue(item, st, unquotedPlaceholders)
		}
		return out
	default:
		return v
	}
}

func (e *Engine) interpolateJSONAware(raw string, st *execState) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return e.interpolate(raw, st)
	}
	prepared, unquotedPlaceholders := prepareUnquotedJSONPlaceholders(trimmed)
	dec := json.NewDecoder(strings.NewReader(prepared))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return e.interpolate(raw, st)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return e.interpolate(raw, st)
	}
	interpolated := e.interpolateJSONValue(parsed, st, unquotedPlaceholders)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(interpolated); err != nil {
		return e.interpolate(raw, st)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func isJSONPayload(body string) bool {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return false
	}
	return json.Valid([]byte(trimmed))
}

func hasNonJSONContentType(headers map[string]string) bool {
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), "Content-Type") {
			ct := strings.ToLower(strings.TrimSpace(v))
			if ct != "" && !strings.Contains(ct, "json") {
				return true
			}
		}
	}
	return false
}

func (e *Engine) executeSubAction(ctx context.Context, cfg config.BotAutomationConfig, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	kind := strings.ToLower(strings.TrimSpace(sa.Kind))
	prevStepErrored := st.stepErrored
	prevLastStepErr := st.lastStepErr
	st.stepErrored = false
	st.lastStepErr = ""
	defer func() {
		if st.stepErrored && !st.broken && (sa.StopOnError || st.stopOnError) {
			st.broken = true
			if e.bridge.Logf != nil && !st.isTest {
				e.bridge.Logf("[Bot] Action %q stopped on %s error: %s", st.currentActionName, kind, sanitizeBotLogError(st.lastStepErr))
			}
		}
		if !st.stepErrored && prevLastStepErr != "" {
			st.lastStepErr = prevLastStepErr
		}
		st.stepErrored = prevStepErrored || st.stepErrored
	}()
	prevStopOnError := st.stopOnError
	st.stopOnError = prevStopOnError || sa.StopOnError
	defer func() { st.stopOnError = prevStopOnError }()
	switch kind {
	case "speak_tts":
		text := strings.TrimSpace(e.interpolate(sa.Text, st))
		if text == "" {
			st.recordStep(kind, "Speak TTS", "Skipped: resolved speech text is empty", StepStatusWarning, time.Since(stepStart))
			return
		}
		if e.bridge.SpeakTTSWithOptions == nil && e.bridge.SpeakTTSOnOutput == nil && e.bridge.SpeakTTS == nil {
			st.recordStep(kind, "Speak TTS", fmt.Sprintf("Warning: TTS bridge unavailable (text: %q)", truncateTraceDetail(text, 200)), StepStatusWarning, time.Since(stepStart))
			return
		}
		user := st.args["displayName"]
		if user == "" {
			user = st.args["user"]
		}
		var fullCfg *config.Config
		if e.bridge.GetConfig != nil {
			fullCfg = e.bridge.GetConfig()
		}
		mode := config.NormalizeTTSVoiceMode(sa.VoiceMode)
		var voiceID string
		var speed float32
		var pitch float32
		var hasPitch bool
		switch mode {
		case config.TTSVoiceModeBot:
			if fullCfg != nil {
				voiceID = strings.TrimSpace(fullCfg.VoiceDetection.ResponseVoiceID)
				if fullCfg.VoiceDetection.ResponseSpeed > 0 {
					speed = fullCfg.VoiceDetection.ResponseSpeed
				}
				if voiceID != "" || fullCfg.VoiceDetection.ResponseSpeed > 0 || config.ClampPitchSemitones(fullCfg.VoiceDetection.ResponsePitch) != 0 {
					pitch = config.ClampPitchSemitones(fullCfg.VoiceDetection.ResponsePitch)
					hasPitch = true
				}
			}
		case config.TTSVoiceModeDefault:
			voiceID = ""
			speed = 0
			pitch = 0
			hasPitch = false
		case config.TTSVoiceModeCustom:
			voiceID = strings.TrimSpace(sa.VoiceID)
			speed = sa.Speed
			pitch = config.ClampPitchSemitones(sa.Pitch)
			hasPitch = true
		default:
			speed = sa.Speed
			if p := config.ClampPitchSemitones(sa.Pitch); p != 0 {
				pitch = p
				hasPitch = true
			}
			if cleanVoice := strings.TrimSpace(sa.VoiceID); cleanVoice != "" {
				voiceID = cleanVoice
				hasPitch = true
			} else if st.args["voicePhrase"] != "" && fullCfg != nil {
				voiceID = strings.TrimSpace(fullCfg.VoiceDetection.ResponseVoiceID)
				if speed <= 0 && fullCfg.VoiceDetection.ResponseSpeed > 0 {
					speed = fullCfg.VoiceDetection.ResponseSpeed
				}
				if !hasPitch && (voiceID != "" || fullCfg.VoiceDetection.ResponseSpeed > 0 || config.ClampPitchSemitones(fullCfg.VoiceDetection.ResponsePitch) != 0) {
					pitch = config.ClampPitchSemitones(fullCfg.VoiceDetection.ResponsePitch)
					hasPitch = true
				}
			}
		}

		rawOut := strings.TrimSpace(sa.AudioOutputID)
		var outputID string
		switch {
		case rawOut == config.BotVoiceAudioOutputSentinel:
			if fullCfg != nil {
				outputID = strings.TrimSpace(fullCfg.VoiceDetection.ResponseOutputID)
			}
		case rawOut == "" && mode == "" && strings.TrimSpace(sa.VoiceID) == "" && st.args["voicePhrase"] != "" && fullCfg != nil:
			outputID = strings.TrimSpace(fullCfg.VoiceDetection.ResponseOutputID)
		default:
			outputID = rawOut
		}
		var err error
		switch {
		case e.bridge.SpeakTTSWithOptions != nil:
			err = e.bridge.SpeakTTSWithOptions(SpeakTTSRequest{
				Text:     text,
				VoiceID:  voiceID,
				Speed:    speed,
				Pitch:    pitch,
				HasPitch: hasPitch,
				Priority: sa.Priority,
				Username: user,
				OutputID: outputID,
			})
		case e.bridge.SpeakTTSOnOutput != nil:
			err = e.bridge.SpeakTTSOnOutput(text, voiceID, speed, sa.Priority, user, outputID)
		default:
			err = e.bridge.SpeakTTS(text, voiceID, speed, sa.Priority, user)
		}
		detail := fmt.Sprintf("Text: %q", truncateTraceDetail(text, 240))
		switch {
		case mode == config.TTSVoiceModeBot && voiceID != "":
			detail += fmt.Sprintf(" (bot voice: %s)", voiceID)
		case mode == config.TTSVoiceModeBot:
			detail += " (bot voice: default)"
		case mode == config.TTSVoiceModeDefault:
			detail += " (default voice)"
		case voiceID != "":
			detail += fmt.Sprintf(" (voice: %s)", voiceID)
		}
		if outputID != "" {
			detail += " -> output: " + outputID
		}
		if err != nil {
			st.recordStep(kind, "Speak TTS", fmt.Sprintf("%s — error: %v", detail, err), StepStatusError, time.Since(stepStart))
		} else {
			st.recordStep(kind, "Speak TTS", detail, StepStatusOK, time.Since(stepStart))
		}

	case "play_sound":
		preset := strings.TrimSpace(sa.SoundPreset)
		soundPath := strings.TrimSpace(e.interpolate(sa.SoundPath, st))
		outputID := strings.TrimSpace(sa.AudioOutputID)
		vol := sa.SoundVolume
		if vol <= 0 {
			vol = 1.0
		}
		if preset == "" && soundPath == "" {
			st.recordStep(kind, "Play Sound", "Skipped: sound preset and path are both empty", StepStatusWarning, time.Since(stepStart))
			return
		}
		if e.bridge.PlaySoundWithOptions == nil && (e.bridge.PlaySound == nil || preset != "" || outputID != "") {
			target := soundPath
			if preset != "" {
				target = "preset:" + preset
			}
			st.recordStep(kind, "Play Sound", fmt.Sprintf("Warning: sound bridge unavailable (%s)", target), StepStatusWarning, time.Since(stepStart))
			return
		}
		var err error
		if e.bridge.PlaySoundWithOptions != nil {
			err = e.bridge.PlaySoundWithOptions(ctx, outputID, preset, soundPath, vol)
		} else {
			err = e.bridge.PlaySound(soundPath)
		}
		target := "Path: " + soundPath
		if preset != "" {
			target = "Preset: " + preset
		}
		if outputID != "" {
			target += " -> output: " + outputID
		}
		if err != nil {
			st.recordStep(kind, "Play Sound", fmt.Sprintf("%s — error: %v", target, err), StepStatusError, time.Since(stepStart))
		} else {
			st.recordStep(kind, "Play Sound", target, StepStatusOK, time.Since(stepStart))
		}

	case "send_chat":
		if e.bridge.SendChat == nil {
			e.logf("[Bot] Send Chat skipped: chat bridge unavailable")
			st.recordStep(kind, "Send Chat", "Warning: chat bridge unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		text := strings.TrimSpace(e.interpolate(sa.Text, st))
		if text == "" {
			e.logf("[Bot] Send Chat skipped: resolved message text is empty")
			st.recordStep(kind, "Send Chat", "Skipped: resolved message text is empty", StepStatusWarning, time.Since(stepStart))
			return
		}
		targets := e.resolveSendChatTargets(sa, st)
		if len(targets) == 0 {
			e.logf("[Bot] Send Chat skipped (%q): no target or connected outbound chat platforms", truncateTraceDetail(text, 80))
			st.recordStep(kind, "Send Chat", "Skipped: no target or connected outbound chat platforms", StepStatusWarning, time.Since(stepStart))
			return
		}
		ch := strings.TrimSpace(e.interpolate(sa.Channel, st))
		if ch == "" {
			ch = st.channel
		}
		replyTo := strings.TrimSpace(e.interpolate(sa.ReplyToMessageID, st))
		var errParts []string
		for _, plat := range targets {
			asAnn := false
			sendAs := ""
			if plat == "twitch" {
				asAnn = sa.AsAnnouncement
				sendAs = sa.SendAs
			}
			if err := e.bridge.SendChat(ctx, plat, ch, text, replyTo, asAnn, sendAs); err != nil {
				e.logf("[Bot] Send Chat (%s) failed: %v", plat, err)
				errParts = append(errParts, fmt.Sprintf("%s: %v", plat, err))
			}
		}
		detail := fmt.Sprintf("[%s] %q", strings.Join(targets, ", "), truncateTraceDetail(text, 240))
		if len(errParts) > 0 {
			st.recordStep(kind, "Send Chat", fmt.Sprintf("%s — error: %s", detail, strings.Join(errParts, "; ")), StepStatusError, time.Since(stepStart))
		} else {
			st.recordStep(kind, "Send Chat", detail, StepStatusOK, time.Since(stepStart))
		}

	case "moderate":
		if e.bridge.Moderate == nil {
			st.recordStep(kind, "Moderate", "Warning: moderation bridge unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		plat := strings.TrimSpace(sa.Platform)
		if plat == "" {
			plat = st.platform
		}
		target := strings.TrimSpace(e.interpolate(sa.Target, st))
		reason := strings.TrimSpace(e.interpolate(sa.Reason, st))
		msgID := st.replyID
		if strings.EqualFold(sa.Operation, "delete") && target != "" {
			msgID = target
		}
		err := e.bridge.Moderate(ctx, plat, sa.Operation, st.userID, target, msgID, sa.DurationSeconds, reason)
		detail := fmt.Sprintf("[%s] %s target=%q", plat, sa.Operation, target)
		if err != nil {
			st.recordStep(kind, "Moderate", fmt.Sprintf("%s — error: %v", detail, err), StepStatusError, time.Since(stepStart))
		} else {
			st.recordStep(kind, "Moderate", detail, StepStatusOK, time.Since(stepStart))
		}

	case "redemption_status":
		if e.bridge.UpdateRedemptionStatus == nil {
			st.recordStep(kind, "Redemption Status", "Warning: redemption bridge unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		plat := strings.TrimSpace(e.interpolate(sa.Platform, st))
		if plat == "" {
			plat = st.platform
		}
		if plat == "" {
			plat = "twitch"
		}
		rewardID := strings.TrimSpace(e.interpolate(sa.RewardID, st))
		if rewardID == "" {
			rewardID = strings.TrimSpace(st.args["rewardId"])
		}
		redemptionID := strings.TrimSpace(e.interpolate(sa.RedemptionID, st))
		if redemptionID == "" {
			redemptionID = strings.TrimSpace(st.args["redemptionId"])
		}
		if redemptionID == "" {
			redemptionID = strings.TrimSpace(st.replyID)
		}
		status := strings.ToUpper(strings.TrimSpace(sa.RedemptionStatus))
		if status == "" {
			status = "FULFILLED"
		}
		err := e.bridge.UpdateRedemptionStatus(ctx, plat, rewardID, redemptionID, status)
		detail := fmt.Sprintf("[%s] %s (reward=%q, redemption=%q)", plat, status, rewardID, redemptionID)
		if err != nil {
			if e.bridge.Logf != nil {
				e.bridge.Logf("Redemption status sub-action (%s) failed: %v", status, err)
			}
			st.recordStep(kind, "Redemption Status", fmt.Sprintf("%s — error: %v", detail, err), StepStatusError, time.Since(stepStart))
		} else {
			st.recordStep(kind, "Redemption Status", detail, StepStatusOK, time.Since(stepStart))
		}

	case "platform_action":
		e.execPlatformSubAction(ctx, sa, st)

	case "set_var":
		e.execSetVarSubAction(sa, st, stepStart)

	case "inc_var":
		e.execIncVarSubAction(sa, st, stepStart)

	case "if_else":
		lhs := normalizeEmptyConditionLHS(sa.LHS, e.interpolate(sa.LHS, st), sa.Operator)
		rhs := e.interpolate(sa.RHS, st)
		if st.args == nil {
			st.args = make(map[string]string)
		}
		matched := evalConditionWithCaptures(lhs, sa.Operator, rhs, sa.IsCaseInsensitive(), st.args)
		branch := sa.ElseSubActions
		branchLabel := "Else"
		if matched {
			branch = sa.ThenSubActions
			branchLabel = "Then"
		}
		if st.traceEnabled() {
			opDisp := sa.Operator
			if strings.TrimSpace(opDisp) == "" {
				opDisp = "eq"
			}
			detail := fmt.Sprintf("%q %s %q → %t (%s: %d step(s))",
				truncateTraceDetail(lhs, 80), opDisp, truncateTraceDetail(rhs, 80), matched, branchLabel, len(branch))
			st.recordStep(kind, "If / Else Condition", detail, StepStatusOK, time.Since(stepStart))
			st.traceDepth++
			defer func() { st.traceDepth-- }()
		}
		for _, child := range branch {
			if ctx.Err() != nil || st.broken || st.loopBreak || st.loopContinue {
				return
			}
			if !child.Enabled {
				if st.traceEnabled() {
					st.recordStep(child.Kind, child.Kind, "Step is disabled", StepStatusSkipped, 0)
				}
				continue
			}
			e.executeSubAction(ctx, cfg, child, st)
		}

	case "while":
		e.execWhileSubAction(ctx, cfg, sa, st, stepStart)

	case "break":
		switch sa.BreakMode() {
		case "loop":
			if st.loopDepth > 0 {
				st.loopBreak = true
				st.recordStep(kind, "Break Loop", "Exited enclosing loop", StepStatusBreak, time.Since(stepStart))
			} else {
				st.broken = true
				st.recordStep(kind, "Break Loop", "Not inside a loop — halted remaining steps", StepStatusWarning, time.Since(stepStart))
			}
		case "continue":
			if st.loopDepth > 0 {
				st.loopContinue = true
				st.recordStep(kind, "Continue Loop", "Skipped to next loop iteration", StepStatusOK, time.Since(stepStart))
			} else {
				st.recordStep(kind, "Continue Loop", "Skipped: not inside a loop", StepStatusWarning, time.Since(stepStart))
			}
		default:
			st.broken = true
			st.recordStep(kind, "Stop Action (Break)", "Halted remaining steps", StepStatusBreak, time.Since(stepStart))
		}

	case "delay":
		ms := sa.DelayMs
		if expr := strings.TrimSpace(sa.DelayExpr); expr != "" {
			raw := strings.TrimSpace(e.interpolate(expr, st))
			if f, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				ms = max(int(math.Round(f)), 0)
			}
		}
		if ms > 0 {
			timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				st.recordStep(kind, "Wait / Delay", fmt.Sprintf("Canceled during %d ms delay", ms), StepStatusWarning, time.Since(stepStart))
				return
			case <-timer.C:
			}
		}
		st.recordStep(kind, "Wait / Delay", fmt.Sprintf("Waited %d ms", ms), StepStatusOK, time.Since(stepStart))

	case "http_request":
		e.execHTTPSubAction(ctx, sa, st)

	case "run_action":
		targetID := strings.TrimSpace(sa.TargetActionID)
		if targetID == "" {
			st.recordStep(kind, "Run Action", "Skipped: no target action specified", StepStatusWarning, time.Since(stepStart))
			return
		}
		var found *config.BotActionDef
		for i := range cfg.Actions {
			if cfg.Actions[i].ID == targetID || strings.EqualFold(cfg.Actions[i].Name, targetID) {
				found = &cfg.Actions[i]
				break
			}
		}
		if found == nil {
			st.recordStep(kind, "Run Action", fmt.Sprintf("Warning: target action %q not found", targetID), StepStatusWarning, time.Since(stepStart))
			return
		}
		if !found.Enabled {
			st.recordStep(kind, "Run Action", fmt.Sprintf("Skipped: target action %q is disabled", traceActionLabel(found.Name, found.ID)), StepStatusSkipped, time.Since(stepStart))
			return
		}
		st.recordStep(kind, "Run Action", "Running "+traceActionLabel(found.Name, found.ID), StepStatusOK, time.Since(stepStart))
		childState := &execState{
			ctx:              ctx,
			args:             maps.Clone(st.args),
			channelInfoCache: st.channelInfoCache,
			platform:         st.platform,
			userID:           st.userID,
			channel:          st.channel,
			replyID:          st.replyID,
			depth:            st.depth + 1,
			isTest:           st.isTest,
			trace:            st.trace,
			traceDepth:       st.traceDepth + 1,
		}
		e.executeAction(ctx, cfg, *found, childState)
		maps.Copy(st.args, childState.args)
		if childState.hadError {
			st.stepErrored = true
			st.hadError = true
			st.lastStepErr = childState.lastStepErr
		}

	case "foreach":
		e.execForEachSubAction(ctx, cfg, sa, st, stepStart)

	case "repeat":
		e.execRepeatSubAction(ctx, cfg, sa, st, stepStart)

	case "overlay_broadcast":
		if e.bridge.OverlayBroadcast == nil {
			st.recordStep(kind, "Overlay Event", "Warning: overlay broadcast bridge unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		payload := e.interpolateJSONAware(sa.Payload, st)
		e.bridge.OverlayBroadcast(sa.PluginUUID, sa.EventName, payload)
		st.recordStep(kind, "Overlay Event", fmt.Sprintf("Event %q payload=%s", sa.EventName, truncateTraceDetail(payload, 180)), StepStatusOK, time.Since(stepStart))

	case "overlay_visibility":
		if e.bridge.SetOverlayObjectVisible == nil {
			st.recordStep(kind, "Unified Overlay Object", "Warning: overlay visibility bridge unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		target := strings.TrimSpace(e.interpolate(sa.Target, st))
		if target == "" {
			st.recordStep(kind, "Unified Overlay Object", "Overlay object target is required", StepStatusError, time.Since(stepStart))
			return
		}
		mode := strings.ToLower(strings.TrimSpace(e.interpolate(sa.Mode, st)))
		if mode == "" {
			mode = "toggle"
		}
		switch mode {
		case "toggle", "show", "enable", "hide", "disable":
		default:
			st.recordStep(kind, "Unified Overlay Object", fmt.Sprintf("Unsupported overlay visibility mode %q", mode), StepStatusError, time.Since(stepStart))
			return
		}
		visible, err := e.bridge.SetOverlayObjectVisible(target, mode)
		if err != nil {
			if e.bridge.Logf != nil {
				e.bridge.Logf("Overlay visibility sub-action (%s %s) failed: %v", mode, target, err)
			}
			st.recordStep(kind, "Unified Overlay Object", fmt.Sprintf("%s (%s) — error: %v", target, mode, err), StepStatusError, time.Since(stepStart))
			return
		}
		if st.args == nil {
			st.args = make(map[string]string)
		}
		st.args["overlayObjectVisible"] = strconv.FormatBool(visible)
		st.recordStep(kind, "Unified Overlay Object", fmt.Sprintf("%s (%s) -> visible=%t", target, mode, visible), StepStatusOK, time.Since(stepStart))

	case "obs":
		e.execOBSSubAction(ctx, sa, st)

	case "voice_subtitles":
		if e.bridge.ControlVoiceSubtitles == nil {
			st.recordStep(kind, "Voice Subtitles", "Warning: voice subtitles bridge unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		op := strings.ToLower(strings.TrimSpace(sa.Operation))
		if op == "" {
			op = "toggle"
		}
		if err := e.bridge.ControlVoiceSubtitles(op); err != nil {
			if e.bridge.Logf != nil {
				e.bridge.Logf("Voice subtitles sub-action (%s) failed: %v", op, err)
			}
			st.recordStep(kind, "Voice Subtitles", fmt.Sprintf("Op: %s — error: %v", op, err), StepStatusError, time.Since(stepStart))
		} else {
			st.recordStep(kind, "Voice Subtitles", "Op: "+op, StepStatusOK, time.Since(stepStart))
		}

	case "plugin_action":
		stepTitle := "Plugin Action"
		isCSharp := isCSharpPluginAction(sa.PluginActionID)
		if isCSharp {
			stepTitle = formatCSharpPluginTraceTitle(sa)
		}
		if e.bridge.RunPluginAction == nil || strings.TrimSpace(sa.PluginUUID) == "" || strings.TrimSpace(sa.PluginActionID) == "" {
			st.recordStep(kind, stepTitle, "Warning: plugin bridge unavailable or action ID missing", StepStatusWarning, time.Since(stepStart))
			return
		}
		var scriptDef *config.BotCSharpScriptDef
		if isCSharp {
			scriptID := strings.TrimSpace(sa.Params["script_id"])
			for i := range cfg.CSharpScripts {
				if cfg.CSharpScripts[i].ID == scriptID {
					scriptDef = &cfg.CSharpScripts[i]
					break
				}
			}
			if scriptDef == nil && strings.TrimSpace(sa.Params["code"]) == "" {
				if e.bridge.Logf != nil {
					e.bridge.Logf("[Bot] Plugin action %s/%s failed (stopping action): C# script %q not found in bot config", sa.PluginUUID, sa.PluginActionID, scriptID)
				}
				st.broken = true
				st.recordStep(kind, stepTitle, fmt.Sprintf("C# script %q not found in bot config", scriptID), StepStatusError, time.Since(stepStart))
				return
			}
		}
		merged := make(map[string]any, len(st.args)+len(sa.Params))
		for k, v := range st.args {
			merged[k] = v
		}
		for k, v := range sa.Params {
			merged[k] = e.interpolate(v, st)
		}
		pbArgs := &pluginv1.ActionArgs{Args: make(map[string]*pluginv1.ActionValue, len(merged)+12)}
		for k, v := range merged {
			if sv, ok := v.(string); ok {
				pbArgs.Args[k] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: sv}}
			}
		}
		if isCSharp {
			populateCSharpPluginArgs(pbArgs, sa, scriptDef, st)
		}
		cont, updated, err := e.bridge.RunPluginAction(ctx, sa.PluginUUID, sa.PluginActionID, pbArgs)
		if err == nil && updated != nil {
			mergeUpdatedPluginArgs(st.args, updated)
		}
		if isCSharp && err == nil {
			if saveVar := strings.TrimSpace(sa.Params["save_result_var"]); saveVar != "" {
				resVal := strconv.FormatBool(cont)
				st.args[saveVar] = resVal
				st.recordStep(kind, stepTitle, fmt.Sprintf("%s (saved %s = %s)", sa.PluginActionID, saveVar, resVal), StepStatusOK, time.Since(stepStart))
				return
			}
		}
		switch {
		case err != nil:
			if e.bridge.Logf != nil {
				e.bridge.Logf("[Bot] Plugin action %s/%s failed (stopping action): %s", sa.PluginUUID, sa.PluginActionID, sanitizeBotLogError(err.Error()))
			}
			st.broken = true
			st.recordStep(kind, stepTitle, fmt.Sprintf("%s — error: %v", sa.PluginActionID, err), StepStatusError, time.Since(stepStart))
		case !cont:
			st.broken = true
			st.recordStep(kind, stepTitle, sa.PluginActionID+" (stopped chain)", StepStatusBreak, time.Since(stepStart))
		default:
			st.recordStep(kind, stepTitle, sa.PluginActionID, StepStatusOK, time.Since(stepStart))
		}

	case "streamerbot_action":
		target := strings.TrimSpace(e.interpolate(sa.TargetActionID, st))
		if e.bridge.RunStreamerBotAction == nil || target == "" {
			st.recordStep(kind, "Streamer.bot Remote Action", "Warning: Streamer.bot bridge unavailable or target action missing", StepStatusWarning, time.Since(stepStart))
			return
		}
		merged := make(map[string]string, len(sa.Params)+5)
		for _, k := range []string{"user", "displayName", "platform", "message", "rawInput"} {
			if val := st.args[k]; val != "" {
				merged[k] = val
			}
		}
		for k, v := range sa.Params {
			cleanKey := strings.TrimSpace(k)
			if cleanKey != "" {
				merged[cleanKey] = e.interpolate(v, st)
			}
		}
		if err := e.bridge.RunStreamerBotAction(ctx, target, merged); err != nil {
			if e.bridge.Logf != nil {
				e.bridge.Logf("Streamer.bot Remote Action %q failed: %v", target, err)
			}
			st.recordStep(kind, "Streamer.bot Remote Action", fmt.Sprintf("%s — error: %v", target, err), StepStatusError, time.Since(stepStart))
			return
		}
		st.recordStep(kind, "Streamer.bot Remote Action", target, StepStatusOK, time.Since(stepStart))

	case "comment":
		if strings.EqualFold(strings.TrimSpace(sa.Operation), "log") {
			text := e.interpolate(sa.Text, st)
			if e.bridge.Logf != nil {
				e.bridge.Logf("[Bot Log] %s", text)
			}
			st.recordStep(kind, "Log Message", truncateTraceDetail(text, 240), StepStatusOK, time.Since(stepStart))
			return
		}
		if !st.traceEnabled() {
			return
		}
		st.recordStep(kind, "Comment", truncateTraceDetail(sa.Text, 240), StepStatusOK, time.Since(stepStart))

	case "file_io":
		e.execFileIOSubAction(sa, st)

	case "bot_control":
		e.execBotControlSubAction(sa, st)

	case "random_group":
		e.execRandomGroupSubAction(ctx, cfg, sa, st)

	case "deck_visual":
		e.execDeckVisualSubAction(cfg, sa, st)

	case "quote":
		e.execQuoteSubAction(sa, st)

	case "input_dialog":
		e.execInputDialogSubAction(ctx, sa, st)

	case "run_program":
		e.execRunProgramSubAction(ctx, cfg, sa, st)

	case "notification":
		title := strings.TrimSpace(e.interpolate(sa.Title, st))
		if title == "" {
			title = "TownCrier"
		}
		body := strings.TrimSpace(e.interpolate(sa.Text, st))
		if e.bridge.SendNotification != nil {
			e.bridge.SendNotification(title, body)
		}
		if e.bridge.Logf != nil {
			e.bridge.Logf("[Bot Notification] %s: %s", title, body)
		}
		st.recordStep(kind, "Desktop Notification", truncateTraceDetail(title+": "+body, 200), StepStatusOK, time.Since(stepStart))
	}
}

func (e *Engine) execDeckVisualSubAction(cfg config.BotAutomationConfig, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	rawTarget := strings.TrimSpace(sa.TargetActionID)
	var targetAct *config.BotActionDef
	targetID := rawTarget
	if rawTarget == "" {
		targetID = strings.TrimSpace(st.args["actionId"])
		for i := range cfg.Actions {
			if cfg.Actions[i].ID == targetID {
				targetAct = &cfg.Actions[i]
				break
			}
		}
	} else {
		for i := range cfg.Actions {
			if cfg.Actions[i].ID == rawTarget || strings.EqualFold(cfg.Actions[i].Name, rawTarget) {
				targetAct = &cfg.Actions[i]
				targetID = cfg.Actions[i].ID
				break
			}
		}
		if targetAct == nil && targetID != strings.TrimSpace(st.args["actionId"]) && sa.DeckVisual == nil {
			st.recordStep("deck_visual", "Set Deck Visual", fmt.Sprintf("Skipped: target action %q not found", rawTarget), StepStatusWarning, time.Since(stepStart))
			return
		}
	}
	if targetID == "" {
		st.recordStep("deck_visual", "Set Deck Visual", "Skipped: unable to determine target action ID", StepStatusWarning, time.Since(stepStart))
		return
	}

	targetLabel := targetID
	if targetAct != nil {
		targetLabel = traceActionLabel(targetAct.Name, targetAct.ID)
	}

	dv := sa.DeckVisual
	if dv != nil && dv.Reset {
		e.ClearActionVisual(targetID)
		st.recordStep("deck_visual", "Set Deck Visual", "Reset "+targetLabel+" to default", StepStatusOK, time.Since(stepStart))
		return
	}

	defTitle := targetID
	defSubtitle := ""
	defColor := DefaultBotDeckColor
	defBg := DefaultBotDeckBg
	defIcon := DefaultBotDeckIcon
	defState := 0
	if existing, ok := e.ActionVisual(targetID); ok {
		defTitle = existing.Title
		defSubtitle = existing.Subtitle
		defColor = existing.Color
		defBg = existing.BackgroundColor
		defIcon = existing.Icon
		defState = existing.State
	} else if targetAct != nil {
		def := DefaultBotActionVisual(*targetAct)
		defTitle = def.Title
		defSubtitle = def.Subtitle
		defColor = def.Color
		defBg = def.BackgroundColor
		defIcon = def.Icon
		defState = def.State
	}

	title := defTitle
	subtitle := defSubtitle
	color := defColor
	bg := defBg
	icon := defIcon
	state := defState

	if dv != nil {
		if t := strings.TrimSpace(e.interpolate(dv.Title, st)); t != "" {
			title = t
		}
		if strings.TrimSpace(dv.Subtitle) != "" {
			subtitle = strings.TrimSpace(e.interpolate(dv.Subtitle, st))
		}
		if c := sanitizeHexColor(e.interpolate(dv.Color, st), ""); c != "" {
			color = c
		}
		if b := sanitizeHexColor(e.interpolate(dv.BackgroundColor, st), ""); b != "" {
			bg = b
		}
		if ic := strings.TrimSpace(dv.Icon); ic != "" {
			icon = NormalizeDeckIcon(ic)
		}
		state = dv.State
	}

	fb := subtitle
	if fb == "" {
		fb = title
	}
	vis := ActionVisual{
		Title:           title,
		Subtitle:        subtitle,
		Color:           color,
		BackgroundColor: bg,
		Icon:            icon,
		Image:           RenderBotDeckTileSVG(icon, color, bg, title, subtitle, state),
		State:           state,
		FeedbackValue:   fb,
	}
	e.SetActionVisual(targetID, vis)

	detail := fmt.Sprintf("%s → %s • %q", targetLabel, color, title)
	if subtitle != "" {
		detail += fmt.Sprintf(" (%s)", subtitle)
	}
	st.recordStep("deck_visual", "Set Deck Visual", detail, StepStatusOK, time.Since(stepStart))
}

func (e *Engine) readVarBeforeTrace(scope, key string, st *execState) (val, kind string, exists bool) {
	switch scope {
	case "arg":
		if st.args == nil {
			return "", "string", false
		}
		if canon, ok := resolveActionVarKey(st.args, key); ok {
			return st.args[canon], "string", true
		}
		return "", "string", false
	case "action":
		if canon, ok := resolveActionVarKey(st.actionVars, key); ok {
			return st.actionVars[canon], st.actionVarKinds[canon], true
		}
		return "", "", false
	case "user":
		if e.store == nil {
			return "", "", false
		}
		if uv, ok := e.store.GetUserVar(st.platform, st.userID, key); ok {
			return uv.Value, uv.Kind, true
		}
		return "", "", false
	case "session":
		if e.store == nil {
			return "", "", false
		}
		if gv, ok := e.store.GetGlobalVar(key, true); ok {
			return gv.Value, gv.Kind, true
		}
		return "", "", false
	default:
		if e.store == nil {
			return "", "", false
		}
		if gv, ok := e.store.GetGlobalVar(key, false); ok {
			return gv.Value, gv.Kind, true
		}
		return "", "", false
	}
}

func (e *Engine) execSetVarSubAction(sa config.BotSubActionDef, st *execState, stepStart time.Time) {
	key := strings.TrimSpace(e.interpolate(sa.Key, st))
	mode := strings.ToLower(strings.TrimSpace(sa.ValueMode))
	scope := strings.ToLower(strings.TrimSpace(sa.Scope))
	scopeLbl := traceScopeLabel(scope)

	if key == "" {
		st.recordStep("set_var", "Set Variable", "Skipped: variable key is empty", StepStatusWarning, time.Since(stepStart))
		return
	}

	beforeVal, beforeKind, beforeExists := e.readVarBeforeTrace(scopeLbl, key, st)
	effKind := strings.TrimSpace(sa.VarKind)
	if effKind == "" {
		effKind = beforeKind
	}

	if !sa.Delete && isListSetVarMode(mode) {
		item := ""
		if mode != "list_clear" {
			item = strings.TrimSpace(e.interpolate(sa.Value, st))
		}
		ci := sa.IsCaseInsensitive()
		var afterVal string
		var err error
		switch scopeLbl {
		case "arg":
			if st.args == nil {
				st.args = make(map[string]string)
			}
			canon := key
			if existing, ok := resolveActionVarKey(st.args, key); ok {
				canon = existing
			}
			next := mutateListItems(config.ParseBotList(st.args[canon]), mode, item, ci)
			afterVal = config.FormatBotList(next)
			st.args[canon] = afterVal
		case "action":
			canon, ok := resolveActionVarKey(st.actionVars, key)
			if !ok {
				st.recordStep("set_var", "Set Variable", fmt.Sprintf("Skipped: per-action variable %q is not declared", key), StepStatusWarning, time.Since(stepStart))
				return
			}
			next := mutateListItems(config.ParseBotList(st.actionVars[canon]), mode, item, ci)
			afterVal = config.FormatBotList(next)
			st.actionVars[canon] = afterVal
			st.actionVarKinds[canon] = "list"
		case "user":
			if e.store == nil {
				st.recordStep("set_var", "Set Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
				return
			}
			var next []string
			next, err = e.store.MutateUserListVar(st.platform, st.userID, key, mode, item, ci)
			afterVal = config.FormatBotList(next)
		case "session":
			if e.store == nil {
				st.recordStep("set_var", "Set Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
				return
			}
			var next []string
			next, err = e.store.MutateGlobalListVar(key, mode, item, ci, true)
			afterVal = config.FormatBotList(next)
		default:
			if e.store == nil {
				st.recordStep("set_var", "Set Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
				return
			}
			var next []string
			next, err = e.store.MutateGlobalListVar(key, mode, item, ci, false)
			afterVal = config.FormatBotList(next)
		}
		if err != nil {
			st.recordStep("set_var", "Set Variable", fmt.Sprintf("%s.%s (%s) — error: %v", scopeLbl, key, mode, err), StepStatusError, time.Since(stepStart))
			return
		}
		sens := e.recordVarChange(st, scopeLbl, key, "list", beforeVal, afterVal, false)
		itemDisp := truncateTraceDetail(item, 80)
		afterDisp := truncateTraceDetail(afterVal, 140)
		if sens {
			if strings.TrimSpace(item) != "" {
				itemDisp = SensitiveValueMask
			}
			afterDisp = maskSensitiveValue(afterVal, true)
		}
		detail := fmt.Sprintf("%s.%s (%s %q) → %s", scopeLbl, key, mode, itemDisp, afterDisp)
		if mode == "list_clear" {
			detail = fmt.Sprintf("%s.%s (list_clear) → []", scopeLbl, key)
		}
		st.recordStep("set_var", "Set Variable", detail, StepStatusOK, time.Since(stepStart))
		return
	}

	var val string
	if !sa.Delete {
		var ok bool
		val, ok = e.evaluateSetVarValue(sa, st)
		if !ok {
			st.recordStep("set_var", "Set Variable", fmt.Sprintf("%s.%s unchanged (%s did not match or was invalid)", scopeLbl, key, mode), StepStatusWarning, time.Since(stepStart))
			return
		}
		if val == "" && strings.TrimSpace(sa.DefaultValue) != "" {
			val = e.interpolate(sa.DefaultValue, st)
		}
	}

	var err error
	afterVal := val
	switch scopeLbl {
	case "arg":
		if st.args == nil {
			st.args = make(map[string]string)
		}
		canon := key
		if existing, ok := resolveActionVarKey(st.args, key); ok {
			canon = existing
		}
		if sa.Delete {
			delete(st.args, canon)
			afterVal = ""
		} else {
			st.args[canon] = val
		}
		effKind = "string"
	case "action":
		canon, ok := resolveActionVarKey(st.actionVars, key)
		if !ok {
			st.recordStep("set_var", "Set Variable", fmt.Sprintf("Skipped: per-action variable %q is not declared", key), StepStatusWarning, time.Since(stepStart))
			return
		}
		if sa.Delete {
			st.actionVars[canon] = ""
			afterVal = ""
		} else {
			if strings.EqualFold(st.actionVarKinds[canon], "list") || strings.EqualFold(sa.VarKind, "list") {
				val = config.FormatBotList(config.ParseBotList(val))
				effKind = "list"
			} else if effKind == "" {
				effKind = st.actionVarKinds[canon]
			}
			st.actionVars[canon] = val
			afterVal = val
		}
	case "user":
		if e.store == nil {
			st.recordStep("set_var", "Set Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		if sa.Delete {
			err = e.store.DeleteUserVar(st.platform, st.userID, key)
			afterVal = ""
		} else {
			err = e.store.SetUserVar(st.platform, st.userID, key, sa.VarKind, val)
			if uv, ok := e.store.GetUserVar(st.platform, st.userID, key); ok {
				afterVal = uv.Value
				effKind = uv.Kind
			}
		}
	case "session":
		if e.store == nil {
			st.recordStep("set_var", "Set Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		if sa.Delete {
			err = e.store.DeleteGlobalVar(key, true)
			afterVal = ""
		} else {
			kind := sa.VarKind
			if strings.TrimSpace(kind) == "" {
				kind = declaredVarKind(e.currentBotConfig().Variables, "session", key)
			}
			err = e.store.SetGlobalVar(key, kind, val, true)
			if gv, ok := e.store.GetGlobalVar(key, true); ok {
				afterVal = gv.Value
				effKind = gv.Kind
			}
		}
	default:
		if e.store == nil {
			st.recordStep("set_var", "Set Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		if sa.Delete {
			err = e.store.DeleteGlobalVar(key, false)
			afterVal = ""
		} else {
			kind := sa.VarKind
			if strings.TrimSpace(kind) == "" {
				kind = declaredVarKind(e.currentBotConfig().Variables, "global", key)
			}
			err = e.store.SetGlobalVar(key, kind, val, false)
			if gv, ok := e.store.GetGlobalVar(key, false); ok {
				afterVal = gv.Value
				effKind = gv.Kind
			}
		}
	}

	if err != nil {
		st.recordStep("set_var", "Set Variable", fmt.Sprintf("%s.%s — error: %v", scopeLbl, key, err), StepStatusError, time.Since(stepStart))
		return
	}
	if effKind == "" {
		effKind = "string"
	}
	if sa.Delete {
		if beforeExists {
			e.recordVarChange(st, scopeLbl, key, effKind, beforeVal, "", true)
		}
		st.recordStep("set_var", "Set Variable", fmt.Sprintf("Deleted %s.%s", scopeLbl, key), StepStatusOK, time.Since(stepStart))
		return
	}
	sens := e.recordVarChange(st, scopeLbl, key, effKind, beforeVal, afterVal, false)
	valDisp := fmt.Sprintf("%q", truncateTraceDetail(afterVal, 160))
	if sens {
		valDisp = maskSensitiveValue(afterVal, true)
		if valDisp == "" {
			valDisp = "(empty)"
		}
	}
	st.recordStep("set_var", "Set Variable", fmt.Sprintf("%s.%s = %s", scopeLbl, key, valDisp), StepStatusOK, time.Since(stepStart))
}

func (e *Engine) isVarSensitive(scopeLbl, key string, st *execState) bool {
	switch strings.ToLower(strings.TrimSpace(scopeLbl)) {
	case "action":
		if st == nil || len(st.actionVarSensitive) == 0 {
			return false
		}
		if canon, ok := resolveActionVarKey(st.actionVars, key); ok {
			return st.actionVarSensitive[canon]
		}
		for k, sens := range st.actionVarSensitive {
			if strings.EqualFold(k, strings.TrimSpace(key)) {
				return sens
			}
		}
		return false
	case "global", "session":
		return e.currentBotConfig().IsVariableSensitive(scopeLbl, key)
	default:
		return false
	}
}

func (e *Engine) recordVarChange(st *execState, scope, key, kind, before, after string, deleted bool) bool {
	sens := e.isVarSensitive(scope, key, st)
	st.recordVarChange(scope, key, kind, before, after, deleted, sens)
	return sens
}

func (e *Engine) execIncVarSubAction(sa config.BotSubActionDef, st *execState, stepStart time.Time) {
	key := strings.TrimSpace(e.interpolate(sa.Key, st))
	delta := sa.Delta
	if delta == 0 {
		delta = 1
	}
	scopeLbl, scopeOK := resolveVarScope(sa.Scope)
	if !scopeOK {
		st.recordStep("inc_var", "Increment Variable", fmt.Sprintf("Skipped: unsupported variable scope %q", strings.TrimSpace(sa.Scope)), StepStatusWarning, time.Since(stepStart))
		return
	}
	if key == "" {
		st.recordStep("inc_var", "Increment Variable", "Skipped: variable key is empty", StepStatusWarning, time.Since(stepStart))
		return
	}

	beforeVal, beforeKind, _ := e.readVarBeforeTrace(scopeLbl, key, st)
	var afterVal string
	var err error
	effKind := beforeKind

	switch scopeLbl {
	case "arg":
		if st.args == nil {
			st.args = make(map[string]string)
		}
		canon := key
		if existing, ok := resolveActionVarKey(st.args, key); ok {
			canon = existing
		}
		var curVal float64
		if rawCur := strings.TrimSpace(st.args[canon]); rawCur != "" {
			parsed, parseErr := strconv.ParseFloat(rawCur, 64)
			if parseErr != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
				st.recordStep("inc_var", "Increment Variable", fmt.Sprintf("Skipped: arg.%s value %q is not a finite number", key, st.args[canon]), StepStatusWarning, time.Since(stepStart))
				return
			}
			curVal = parsed
		}
		newVal := curVal + delta
		if math.IsNaN(newVal) || math.IsInf(newVal, 0) {
			st.recordStep("inc_var", "Increment Variable", fmt.Sprintf("Skipped: arg.%s += %g produces a non-finite value", key, delta), StepStatusWarning, time.Since(stepStart))
			return
		}
		varKind := strings.TrimSpace(sa.VarKind)
		afterVal = formatActionIncNumber(newVal, varKind, delta)
		st.args[canon] = afterVal
		switch {
		case varKind != "":
			effKind = varKind
		case delta == float64(int64(delta)) && newVal == float64(int64(newVal)):
			effKind = "int"
		default:
			effKind = "float"
		}
	case "action":
		canon, ok := resolveActionVarKey(st.actionVars, key)
		if !ok {
			st.recordStep("inc_var", "Increment Variable", fmt.Sprintf("Skipped: per-action variable %q is not declared", key), StepStatusWarning, time.Since(stepStart))
			return
		}
		curVal, _ := strconv.ParseFloat(strings.TrimSpace(st.actionVars[canon]), 64)
		newVal := curVal + delta
		afterVal = formatActionIncNumber(newVal, st.actionVarKinds[canon], delta)
		st.actionVars[canon] = afterVal
		st.args[canon] = afterVal
		effKind = st.actionVarKinds[canon]
	case "user":
		if e.store == nil {
			st.recordStep("inc_var", "Increment Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		var newVal float64
		if newVal, err = e.store.IncrementUserVar(st.platform, st.userID, key, delta); err == nil {
			afterVal = strconv.FormatFloat(newVal, 'f', -1, 64)
			st.args[key] = afterVal
			if uv, ok := e.store.GetUserVar(st.platform, st.userID, key); ok {
				afterVal = uv.Value
				effKind = uv.Kind
			}
		}
	case "session":
		if e.store == nil {
			st.recordStep("inc_var", "Increment Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		var newVal float64
		if newVal, err = e.store.IncrementGlobalVar(key, delta, true); err == nil {
			afterVal = strconv.FormatFloat(newVal, 'f', -1, 64)
			st.args[key] = afterVal
			if gv, ok := e.store.GetGlobalVar(key, true); ok {
				afterVal = gv.Value
				effKind = gv.Kind
			}
		}
	case "global":
		if e.store == nil {
			st.recordStep("inc_var", "Increment Variable", "Warning: variable store unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		var newVal float64
		if newVal, err = e.store.IncrementGlobalVar(key, delta, false); err == nil {
			afterVal = strconv.FormatFloat(newVal, 'f', -1, 64)
			st.args[key] = afterVal
			if gv, ok := e.store.GetGlobalVar(key, false); ok {
				afterVal = gv.Value
				effKind = gv.Kind
			}
		}
	}

	if err != nil {
		st.recordStep("inc_var", "Increment Variable", fmt.Sprintf("%s.%s += %g — error: %v", scopeLbl, key, delta, err), StepStatusError, time.Since(stepStart))
		return
	}
	if effKind == "" {
		effKind = "int"
	}
	sens := e.recordVarChange(st, scopeLbl, key, effKind, beforeVal, afterVal, false)
	bDisp := fmt.Sprintf("%q", beforeVal)
	aDisp := fmt.Sprintf("%q", afterVal)
	if sens {
		bDisp = maskSensitiveValue(beforeVal, true)
		aDisp = maskSensitiveValue(afterVal, true)
	}
	st.recordStep("inc_var", "Increment Variable", fmt.Sprintf("%s.%s += %g (%s → %s)", scopeLbl, key, delta, bDisp, aDisp), StepStatusOK, time.Since(stepStart))
}

func (e *Engine) execPlatformSubAction(ctx context.Context, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	fail := func(msg string) {
		if st.args == nil {
			st.args = make(map[string]string)
		}
		st.args["platformActionError"] = msg
		st.broken = true
		if e.bridge.Logf != nil {
			e.bridge.Logf("Platform action failed (stopping action): %s", msg)
		}
		st.recordStep("platform_action", "Platform Action", "Error: "+msg, StepStatusError, time.Since(stepStart))
	}

	if e.bridge.PlatformAction == nil {
		fail("platform action bridge unavailable")
		return
	}

	plat := strings.ToLower(strings.TrimSpace(e.interpolate(sa.Platform, st)))
	if plat == "" {
		plat = strings.ToLower(strings.TrimSpace(st.platform))
	}
	if plat == "" {
		plat = "twitch"
	}
	op := strings.ToLower(strings.TrimSpace(e.interpolate(sa.Operation, st)))
	if op == "" {
		fail("platform action operation is required")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(e.interpolate(sa.Mode, st)))

	rawTarget := strings.TrimSpace(sa.Target)
	target := strings.TrimSpace(e.interpolate(sa.Target, st))
	if rawTarget != "" && target == rawTarget &&
		strings.HasPrefix(target, "%") && strings.HasSuffix(target, "%") && strings.Count(target, "%") == 2 {
		target = ""
	}
	if rawTarget == "" && (op == "shoutout" || op == "lookup_user" || op == "follow_age" || (op == "raid" && mode != "cancel")) {
		target = strings.TrimSpace(st.args["targetUser"])
		if target == "" {
			target = strings.TrimSpace(st.args["arg0"])
		}
		if target == "" && strings.EqualFold(strings.TrimSpace(st.args["kind"]), string(chat.EventKindRaid)) {
			target = strings.TrimSpace(st.args["user"])
		}
	}
	target = strings.TrimSpace(strings.TrimPrefix(target, "@"))

	rewardID := strings.TrimSpace(e.interpolate(sa.RewardID, st))
	if op == "toggle_reward" && rewardID == "" {
		rewardID = target
	}
	text := strings.TrimSpace(e.interpolate(sa.Text, st))
	description := strings.TrimSpace(e.interpolate(sa.Reason, st))
	category := strings.TrimSpace(e.interpolate(sa.ChannelCategory, st))
	var tags []string
	for _, rawTag := range sa.ChannelTags {
		if cleanTag := strings.TrimSpace(e.interpolate(rawTag, st)); cleanTag != "" {
			tags = append(tags, cleanTag)
		}
	}

	if op == "broadcaster_info" {
		if st.args == nil {
			st.args = make(map[string]string)
		}
		res, err := e.bridge.PlatformAction(ctx, PlatformActionRequest{
			Platform:  plat,
			Operation: op,
		})
		if err != nil {
			st.args["platformActionError"] = err.Error()
			if e.bridge.Logf != nil {
				e.bridge.Logf("Platform broadcaster_info failed: %v", err)
			}
			st.recordStep("platform_action", "Platform Action (Broadcaster Info)",
				fmt.Sprintf("[%s] error: %v", plat, err), StepStatusError, time.Since(stepStart))
			return
		}
		delete(st.args, "platformActionError")
		disp := strings.TrimSpace(res.ResolvedDisplay)
		if disp == "" {
			disp = res.ResolvedUser
		}
		st.args["broadcastUser"] = disp
		st.args["broadcastUserName"] = res.ResolvedUser
		st.args["broadcastUserId"] = res.ResolvedID
		broadcaster := strings.TrimSpace(res.ResolvedUser)
		if broadcaster == "" {
			broadcaster = disp
		}
		st.args["broadcaster"] = broadcaster
		st.args["broadcasterId"] = res.ResolvedID
		st.args["category"] = res.Category
		st.args["broadcastTitle"] = res.StreamTitle
		st.args["broadcastGame"] = res.Category
		st.recordStep("platform_action", "Platform Action (Broadcaster Info)",
			fmt.Sprintf("[%s] %s (%s)", plat, disp, res.ResolvedID), StepStatusOK, time.Since(stepStart))
		return
	}

	if op == "follow_age" {
		if st.args == nil {
			st.args = make(map[string]string)
		}
		clearFollowAge := func() {
			st.args["isFollowing"] = "false"
			delete(st.args, "followAgeLong")
			delete(st.args, "followAgeShort")
			delete(st.args, "followAge")
			delete(st.args, "followDate")
			delete(st.args, "followDateUtc")
			delete(st.args, "followAgeYears")
			delete(st.args, "followAgeMonths")
			delete(st.args, "followAgeDays")
			delete(st.args, "followAgeHours")
			delete(st.args, "followAgeMinutes")
			delete(st.args, "followAgeSeconds")
		}
		if target == "" {
			clearFollowAge()
			st.recordStep("platform_action", "Platform Action (Follow Age)", "Skipped: target username is empty (isFollowing=false)", StepStatusWarning, time.Since(stepStart))
			return
		}
		res, err := e.bridge.PlatformAction(ctx, PlatformActionRequest{
			Platform:  plat,
			Operation: op,
			Target:    target,
		})
		if err != nil {
			st.args["platformActionError"] = err.Error()
			clearFollowAge()
			if e.bridge.Logf != nil {
				e.bridge.Logf("Platform follow_age failed: %v", err)
			}
			st.recordStep("platform_action", "Platform Action (Follow Age)",
				fmt.Sprintf("[%s] %q — error: %v", plat, target, err), StepStatusError, time.Since(stepStart))
			return
		}
		delete(st.args, "platformActionError")
		if res.IsFollowing != nil && *res.IsFollowing && !res.FollowedAt.IsZero() {
			longStr, shortStr, years, months, days, hours, mins, secs := formatFollowAgeComponents(res.FollowedAt, time.Now())
			st.args["isFollowing"] = "true"
			st.args["followAgeLong"] = longStr
			st.args["followAgeShort"] = shortStr
			st.args["followAge"] = longStr
			st.args["followDate"] = res.FollowedAt.Local().Format("2006-01-02 15:04:05")
			st.args["followDateUtc"] = res.FollowedAt.UTC().Format(time.RFC3339)
			st.args["followAgeYears"] = strconv.Itoa(years)
			st.args["followAgeMonths"] = strconv.Itoa(months)
			st.args["followAgeDays"] = strconv.Itoa(days)
			st.args["followAgeHours"] = strconv.Itoa(hours)
			st.args["followAgeMinutes"] = strconv.Itoa(mins)
			st.args["followAgeSeconds"] = strconv.Itoa(secs)
			st.recordStep("platform_action", "Platform Action (Follow Age)",
				fmt.Sprintf("[%s] %q → following (%s)", plat, target, longStr), StepStatusOK, time.Since(stepStart))
			return
		}
		clearFollowAge()
		st.recordStep("platform_action", "Platform Action (Follow Age)",
			fmt.Sprintf("[%s] %q → not following", plat, target), StepStatusOK, time.Since(stepStart))
		return
	}

	if op == "lookup_user" {
		if st.args == nil {
			st.args = make(map[string]string)
		}
		clearLookup := func() {
			st.args["lookupExists"] = "false"
			st.args["lookupUser"] = ""
			st.args["lookupDisplayName"] = ""
			st.args["lookupUserId"] = ""
			st.args["lookupStreamTitle"] = ""
			st.args["lookupCategory"] = ""
			delete(st.args, "targetUser")
			delete(st.args, "targetUserName")
			delete(st.args, "targetUserId")
			delete(st.args, "targetUserProfileImageUrl")
			delete(st.args, "targetDescription")
			delete(st.args, "targetCreatedAt")
			delete(st.args, "targetIsPartner")
			delete(st.args, "targetIsAffiliate")
			delete(st.args, "game")
			delete(st.args, "gameId")
			delete(st.args, "status")
			delete(st.args, "tags")
			delete(st.args, "tagsDelimited")
		}
		if target == "" {
			clearLookup()
			st.recordStep("platform_action", "Platform Action (Lookup User)", "Skipped: target username is empty (lookupExists=false)", StepStatusWarning, time.Since(stepStart))
			return
		}
		res, err := e.bridge.PlatformAction(ctx, PlatformActionRequest{
			Platform:  plat,
			Operation: op,
			Target:    target,
		})
		if err != nil {
			st.args["platformActionError"] = err.Error()
			clearLookup()
			if e.bridge.Logf != nil {
				e.bridge.Logf("Platform lookup_user failed: %v", err)
			}
			st.recordStep("platform_action", "Platform Action (Lookup User)", fmt.Sprintf("[%s] %q — error: %v", plat, target, err), StepStatusError, time.Since(stepStart))
			return
		}
		delete(st.args, "platformActionError")
		exists := res.UserExists != nil && *res.UserExists
		st.args["lookupExists"] = strconv.FormatBool(exists)
		st.args["lookupUser"] = res.ResolvedUser
		disp := strings.TrimSpace(res.ResolvedDisplay)
		if disp == "" {
			disp = res.ResolvedUser
		}
		st.args["lookupDisplayName"] = disp
		st.args["lookupUserId"] = res.ResolvedID
		st.args["lookupStreamTitle"] = res.StreamTitle
		st.args["lookupCategory"] = res.Category
		if exists {
			st.args["targetUser"] = disp
			st.args["targetUserName"] = res.ResolvedUser
			st.args["targetUserId"] = res.ResolvedID
			st.args["targetUserProfileImageUrl"] = res.ProfileImageURL
			st.args["targetDescription"] = res.Description
			st.args["targetCreatedAt"] = res.CreatedAt
			bType := strings.ToLower(strings.TrimSpace(res.BroadcasterType))
			st.args["targetIsPartner"] = strconv.FormatBool(bType == "partner")
			st.args["targetIsAffiliate"] = strconv.FormatBool(bType == "affiliate")
			st.args["game"] = res.Category
			st.args["category"] = res.Category
			st.args["gameId"] = res.CategoryID
			st.args["status"] = res.StreamTitle
			st.args["tags"] = strings.Join(res.Tags, ", ")
			st.args["tagsDelimited"] = strings.Join(res.Tags, ",")
		} else {
			delete(st.args, "targetUser")
			delete(st.args, "targetUserName")
			delete(st.args, "targetUserId")
			delete(st.args, "targetUserProfileImageUrl")
			delete(st.args, "targetDescription")
			delete(st.args, "targetCreatedAt")
			delete(st.args, "targetIsPartner")
			delete(st.args, "targetIsAffiliate")
			delete(st.args, "game")
			delete(st.args, "category")
			delete(st.args, "gameId")
			delete(st.args, "status")
			delete(st.args, "tags")
			delete(st.args, "tagsDelimited")
		}
		st.recordStep("platform_action", "Platform Action (Lookup User)", fmt.Sprintf("[%s] %q → exists=%t (%s)", plat, target, exists, disp), StepStatusOK, time.Since(stepStart))
		return
	}

	switch op {
	case "shoutout":
		if target == "" {
			fail("shoutout target username is required")
			return
		}
	case "announcement":
		if text == "" {
			fail("announcement message text is required")
			return
		}
	case "toggle_reward":
		if rewardID == "" {
			fail("reward ID or title is required")
			return
		}
		if mode == "" {
			mode = "enable"
		}
	case "toggle_reward_group":
		if target == "" {
			fail("reward group name is required")
			return
		}
		if mode == "" {
			mode = "enable"
		}
	case "chat_mode":
		if mode == "" {
			mode = "slow_on"
		}
	case "shield_mode":
		if mode == "" {
			mode = "on"
		}
	case "raid":
		if mode == "" {
			mode = "start"
		}
		if mode != "cancel" && target == "" {
			fail("raid target username is required")
			return
		}
	case "update_channel_info":
		if text == "" && category == "" && len(tags) == 0 {
			fail("update channel info requires a title, category, or at least one tag")
			return
		}
	case "update_broadcast":
		if text == "" && description == "" {
			fail("update broadcast requires a title or description")
			return
		}
	}

	var choices []string
	if op == "create_poll" || op == "create_prediction" {
		choices = tags
	}
	cost := 0
	if op == "update_reward" {
		cost = sa.DurationSeconds
	}
	rewardColor := sa.AnnouncementColor
	if op == "update_reward" && strings.TrimSpace(sa.Value) != "" {
		rewardColor = strings.TrimSpace(e.interpolate(sa.Value, st))
	}
	res, err := e.bridge.PlatformAction(ctx, PlatformActionRequest{
		Platform:    plat,
		Operation:   op,
		Mode:        mode,
		Target:      target,
		RewardID:    rewardID,
		Text:        text,
		Description: description,
		Prompt:      description,
		Color:       rewardColor,
		SendAs:      sa.SendAs,
		Category:    category,
		Tags:        tags,
		Choices:     choices,
		Cost:        cost,
		Count:       sa.Count,
		Duration:    sa.DurationSeconds,
		ExtraID:     target,
	})
	if err != nil {
		fail(err.Error())
		return
	}

	if st.args == nil {
		st.args = make(map[string]string)
	}
	delete(st.args, "platformActionError")
	switch op {
	case "viewer_count":
		st.args["viewerCount"] = strconv.Itoa(res.IntResult)
		if res.BoolResult != nil {
			st.args["isLive"] = strconv.FormatBool(*res.BoolResult)
		}
	case "follower_count":
		st.args["followerCount"] = strconv.Itoa(res.IntResult)
	case "team_info":
		var teams []struct {
			ID              string `json:"id"`
			TeamName        string `json:"team_name"`
			TeamDisplayName string `json:"team_display_name"`
		}
		if strings.TrimSpace(res.JSONResult) != "" {
			_ = json.Unmarshal([]byte(res.JSONResult), &teams)
		}
		st.args["teamCount"] = strconv.Itoa(len(teams))
		if len(teams) > 0 {
			st.args["foundTeam"] = "True"
			st.args["teamId"] = teams[0].ID
			st.args["teamName"] = teams[0].TeamName
			st.args["teamDisplayName"] = teams[0].TeamDisplayName
		} else {
			st.args["foundTeam"] = "False"
			delete(st.args, "teamId")
			delete(st.args, "teamName")
			delete(st.args, "teamDisplayName")
		}
	case "random_users":
		var users []struct {
			ID          string `json:"ID"`
			Login       string `json:"Login"`
			DisplayName string `json:"DisplayName"`
		}
		if strings.TrimSpace(res.JSONResult) != "" {
			_ = json.Unmarshal([]byte(res.JSONResult), &users)
		}
		st.args["randomUsersCount"] = strconv.Itoa(len(users))
		for i, u := range users {
			disp := u.DisplayName
			if disp == "" {
				disp = u.Login
			}
			st.args[fmt.Sprintf("randomUser%d", i)] = disp
			st.args[fmt.Sprintf("randomUserName%d", i)] = u.Login
			st.args[fmt.Sprintf("randomUserId%d", i)] = u.ID
		}
		if len(users) > 0 {
			disp := users[0].DisplayName
			if disp == "" {
				disp = users[0].Login
			}
			st.args["randomUser"] = disp
			st.args["randomUserName"] = users[0].Login
			st.args["randomUserId"] = users[0].ID
		}
	case "present_user":
		var payload struct {
			Total int `json:"total"`
			User  *struct {
				ID          string `json:"ID"`
				Login       string `json:"Login"`
				DisplayName string `json:"DisplayName"`
			} `json:"user"`
		}
		if strings.TrimSpace(res.JSONResult) != "" {
			_ = json.Unmarshal([]byte(res.JSONResult), &payload)
		}
		st.args["presentUserCount"] = strconv.Itoa(payload.Total)
		if payload.User != nil && (payload.User.ID != "" || payload.User.Login != "") {
			disp := payload.User.DisplayName
			if disp == "" {
				disp = payload.User.Login
			}
			st.args["presentUserFound"] = "True"
			st.args["presentUser"] = disp
			st.args["presentUserName"] = payload.User.Login
			st.args["presentUserId"] = payload.User.ID
		} else {
			st.args["presentUserFound"] = "False"
		}
	}
	var clipSaveErr error
	if res.ClipURL != "" {
		st.args["clipUrl"] = res.ClipURL
		if saveKey := strings.TrimSpace(sa.SaveVar); saveKey != "" {
			beforeVal, _, _ := e.readVarBeforeTrace("session", saveKey, st)
			st.args[saveKey] = res.ClipURL
			if e.store != nil {
				clipSaveErr = e.store.SetGlobalVar(saveKey, "string", res.ClipURL, true)
			}
			if clipSaveErr == nil {
				e.recordVarChange(st, "session", saveKey, "string", beforeVal, res.ClipURL, false)
			}
		}
	}
	if res.ResolvedUser != "" {
		st.args["shoutoutUser"] = res.ResolvedUser
	}
	if res.ResolvedID != "" {
		st.args["shoutoutUserId"] = res.ResolvedID
	}

	detail := fmt.Sprintf("[%s] %s", plat, op)
	switch op {
	case "shoutout":
		detail = fmt.Sprintf("[%s] Shoutout → %s", plat, target)
	case "announcement":
		if sa.AnnouncementColor != "" {
			detail = fmt.Sprintf("[%s] Announcement (%s): %q", plat, sa.AnnouncementColor, truncateTraceDetail(text, 240))
		} else {
			detail = fmt.Sprintf("[%s] Announcement: %q", plat, truncateTraceDetail(text, 240))
		}
	case "toggle_reward":
		label := rewardID
		if res.ResolvedTitle != "" {
			label = res.ResolvedTitle
		}
		detail = fmt.Sprintf("[%s] Reward %s: %q", plat, mode, label)
	case "toggle_reward_group":
		detail = fmt.Sprintf("[%s] Reward group %q → %s", plat, target, mode)
	case "viewer_count":
		detail = fmt.Sprintf("[%s] Viewer count → %d", plat, res.IntResult)
	case "follower_count":
		detail = fmt.Sprintf("[%s] Follower count → %d", plat, res.IntResult)
	case "team_info":
		detail = fmt.Sprintf("[%s] Team info (found=%s)", plat, st.args["foundTeam"])
	case "random_users":
		detail = fmt.Sprintf("[%s] Random users (%s)", plat, st.args["randomUsersCount"])
	case "present_user":
		detail = fmt.Sprintf("[%s] Present user (found=%s)", plat, st.args["presentUserFound"])
	case "clear_chat":
		detail = fmt.Sprintf("[%s] Cleared chat", plat)
	case "chat_mode":
		if sa.DurationSeconds > 0 && (mode == "slow_on" || mode == "follower_on") {
			detail = fmt.Sprintf("[%s] Chat mode → %s (%d)", plat, mode, sa.DurationSeconds)
		} else {
			detail = fmt.Sprintf("[%s] Chat mode → %s", plat, mode)
		}
	case "shield_mode":
		detail = fmt.Sprintf("[%s] Shield Mode → %s", plat, mode)
	case "commercial":
		dur := sa.DurationSeconds
		if dur <= 0 {
			dur = 30
		}
		detail = fmt.Sprintf("[%s] Started %ds commercial", plat, dur)
	case "raid":
		if mode == "cancel" {
			detail = fmt.Sprintf("[%s] Cancelled outgoing raid", plat)
		} else {
			detail = fmt.Sprintf("[%s] Started raid → %s", plat, target)
		}
	case "create_clip":
		if res.ClipURL != "" {
			detail = fmt.Sprintf("[%s] Clip created: %s", plat, res.ClipURL)
		} else {
			detail = fmt.Sprintf("[%s] Clip created", plat)
		}
		if clipSaveErr != nil {
			detail += fmt.Sprintf(" (save var error: %v)", clipSaveErr)
		}
	case "stream_marker":
		detail = fmt.Sprintf("[%s] Stream marker %q", plat, text)
	case "update_channel_info":
		detail = fmt.Sprintf("[%s] Updated channel info (title=%q category=%q)", plat, text, category)
	case "update_broadcast":
		detail = fmt.Sprintf("[%s] Updated broadcast (title=%q)", plat, text)
	case "ad_break":
		dur := sa.DurationSeconds
		if dur <= 0 {
			if plat == "kick" {
				dur = 60
			} else {
				dur = 30
			}
		}
		if plat == "kick" {
			detail = fmt.Sprintf("[%s] Started %ds ad break", plat, dur)
		} else {
			detail = fmt.Sprintf("[%s] Inserted %ds ad break cuepoint", plat, dur)
		}
	}
	stepStatus := StepStatusOK
	if clipSaveErr != nil {
		stepStatus = StepStatusWarning
	}
	st.recordStep("platform_action", "Platform Action", detail, stepStatus, time.Since(stepStart))
}

func validateBotHTTPURL(templateURL, resolvedURL string) error {
	if strings.ContainsAny(resolvedURL, "\r\n\x00") {
		return errors.New("URL contains invalid control characters")
	}
	parsed, err := url.Parse(resolvedURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return errors.New("URL must use http:// or https:// with a valid host")
	}

	tpl := strings.TrimSpace(templateURL)
	if schemeEnd := strings.Index(tpl, "://"); schemeEnd > 0 {
		afterScheme := tpl[schemeEnd+3:]
		delimIdx := strings.IndexAny(afterScheme, "/?#")
		if delimIdx < 0 {
			delimIdx = len(afterScheme)
		}
		authorityEnd := schemeEnd + 3 + delimIdx
		tplAuthority := tpl[schemeEnd+3 : authorityEnd]
		if parsed.User != nil && !strings.Contains(tplAuthority, "@") {
			return errors.New("interpolated URL injected unexpected userinfo authority")
		}
		if firstVar := strings.IndexByte(tpl, '%'); firstVar < 0 || firstVar >= authorityEnd {
			if staticParsed, staticErr := url.Parse(tpl[:authorityEnd]); staticErr == nil && staticParsed.Host != "" {
				if !strings.EqualFold(parsed.Scheme, staticParsed.Scheme) || !strings.EqualFold(parsed.Host, staticParsed.Host) {
					return fmt.Errorf("interpolated URL changed scheme or host from %q to %q", staticParsed.Host, parsed.Host)
				}
			}
		}
	}
	return nil
}

func (e *Engine) execHTTPSubAction(ctx context.Context, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	rawURL := strings.TrimSpace(e.interpolate(sa.URL, st))
	if !strings.HasPrefix(strings.ToLower(rawURL), "http://") && !strings.HasPrefix(strings.ToLower(rawURL), "https://") {
		st.recordStep("http_request", "HTTP Request", fmt.Sprintf("Skipped: invalid or empty URL %q", rawURL), StepStatusWarning, time.Since(stepStart))
		return
	}
	if err := validateBotHTTPURL(sa.URL, rawURL); err != nil {
		e.logf("[Bot] HTTP Request blocked (%s): %s", sanitizeBotLogError(rawURL), sanitizeBotLogError(err.Error()))
		st.recordStep("http_request", "HTTP Request", fmt.Sprintf("Blocked: %v", err), StepStatusWarning, time.Since(stepStart))
		return
	}
	method := strings.ToUpper(strings.TrimSpace(sa.Method))
	if method == "" {
		method = http.MethodGet
	}
	var interpolatedHeaders map[string]string
	if len(sa.Headers) > 0 {
		interpolatedHeaders = make(map[string]string, len(sa.Headers))
		for hk, hv := range sa.Headers {
			interpolatedHeaders[hk] = e.interpolate(hv, st)
		}
	}
	var bodyStr string
	var bodyReader io.Reader
	if sa.Body != "" {
		if hasNonJSONContentType(interpolatedHeaders) {
			bodyStr = e.interpolate(sa.Body, st)
		} else {
			bodyStr = e.interpolateJSONAware(sa.Body, st)
		}
		bodyReader = strings.NewReader(bodyStr)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, bodyReader)
	if err != nil {
		e.logf("[Bot] HTTP Request %s %s build error: %s", method, sanitizeBotLogError(rawURL), sanitizeBotLogError(err.Error()))
		st.recordStep("http_request", "HTTP Request", fmt.Sprintf("%s %s — build error: %v", method, rawURL, err), StepStatusError, time.Since(stepStart))
		return
	}
	for hk, hv := range interpolatedHeaders {
		if key := strings.TrimSpace(hk); key != "" {
			req.Header.Set(key, hv)
		}
	}
	_, hasContentType := req.Header["Content-Type"]
	if bodyStr != "" && (method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch) && !hasContentType && isJSONPayload(bodyStr) {
		req.Header.Set("Content-Type", "application/json")
	}
	client := e.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		e.logf("[Bot] HTTP Request %s %s failed: %s", method, sanitizeBotLogError(rawURL), sanitizeBotLogError(err.Error()))
		st.recordStep("http_request", "HTTP Request", fmt.Sprintf("%s %s — error: %v", method, rawURL, err), StepStatusError, time.Since(stepStart))
		return
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	respText := strings.TrimSpace(string(raw))
	st.args["httpStatus"] = strconv.Itoa(resp.StatusCode)
	st.args["httpResponse"] = respText
	savedSensitive := false
	var saveVarErr error
	if key := strings.TrimSpace(sa.SaveVar); key != "" {
		beforeVal, _, _ := e.readVarBeforeTrace("session", key, st)
		st.args[key] = respText
		if e.store != nil {
			saveVarErr = e.store.SetGlobalVar(key, "string", respText, true)
		}
		if saveVarErr == nil {
			savedSensitive = e.recordVarChange(st, "session", key, "string", beforeVal, respText, false)
		} else {
			cfg := e.currentBotConfig()
			savedSensitive = cfg.IsVariableSensitive("session", key)
		}
	}
	if sa.ParseJSON && respText != "" {
		var parsed any
		dec := json.NewDecoder(strings.NewReader(respText))
		dec.UseNumber()
		if dec.Decode(&parsed) == nil {
			prefix := strings.TrimSpace(sa.SaveVar)
			if prefix == "" {
				prefix = "json"
			}
			flattenJSONToArgs(prefix, parsed, st.args, 0)
		}
	}
	detail := fmt.Sprintf("%s %s → HTTP %d (%d bytes)", method, rawURL, resp.StatusCode, len(raw))
	if respText != "" {
		if savedSensitive {
			detail += ": " + SensitiveValueMask
		} else {
			detail += ": " + truncateTraceDetail(respText, 120)
		}
	}
	status := StepStatusOK
	if resp.StatusCode >= 400 || saveVarErr != nil {
		status = StepStatusWarning
	}
	if resp.StatusCode >= 400 {
		if savedSensitive || respText == "" {
			e.logf("[Bot] HTTP Request %s %s returned HTTP %d", method, sanitizeBotLogError(rawURL), resp.StatusCode)
		} else {
			e.logf("[Bot] HTTP Request %s %s returned HTTP %d: %s", method, sanitizeBotLogError(rawURL), resp.StatusCode, sanitizeBotLogError(truncateTraceDetail(respText, 120)))
		}
	}
	if saveVarErr != nil {
		detail += fmt.Sprintf(" (save var error: %v)", saveVarErr)
	}
	st.recordStep("http_request", "HTTP Request", detail, status, time.Since(stepStart))
}

func (e *Engine) execOBSSubAction(ctx context.Context, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	op := strings.ToLower(strings.TrimSpace(sa.OBSOperation))
	if e.obs == nil || !e.obs.IsConnected() {
		if e.bridge.Logf != nil {
			e.bridge.Logf("OBS sub-action %q skipped: OBS is not connected", op)
		}
		st.recordStep("obs", "Control OBS", fmt.Sprintf("Skipped (%s): OBS is not connected", op), StepStatusWarning, time.Since(stepStart))
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	mode := strings.ToLower(strings.TrimSpace(sa.OBSMode))
	scene := strings.TrimSpace(e.interpolate(sa.OBSScene, st))
	source := strings.TrimSpace(e.interpolate(sa.OBSSource, st))
	filter := strings.TrimSpace(e.interpolate(sa.OBSFilter, st))
	input := strings.TrimSpace(e.interpolate(sa.OBSInput, st))
	transition := strings.TrimSpace(e.interpolate(sa.OBSTransition, st))

	var err error
	switch op {
	case "set_scene":
		if scene != "" {
			if mode == "preview" {
				err = e.obs.SetCurrentPreviewScene(opCtx, scene)
			} else {
				err = e.obs.SetCurrentProgramScene(opCtx, scene)
			}
		}
	case "get_current_scene":
		cur := e.obs.ResolveCurrentProgramScene(opCtx)
		if st.args == nil {
			st.args = make(map[string]string)
		}
		st.args["currentScene"] = cur
		st.args["obs.scene"] = cur
	case "previous_scene":
		err = e.obs.SwitchToPreviousScene(opCtx)
	case "set_source_visible":
		if source != "" {
			visMode := mode
			if visMode == "" {
				if sa.OBSVisible {
					visMode = "show"
				} else {
					visMode = "hide"
				}
			}
			err = e.obs.SetSceneItemEnabledMode(opCtx, scene, source, visMode)
		}
	case "set_filter_enabled":
		target := source
		if target == "" {
			target = scene
		}
		if target != "" && filter != "" {
			if mode == "" {
				mode = "toggle"
			}
			err = e.obs.SetSourceFilterEnabledMode(opCtx, target, filter, mode)
		}
	case "zoom_source":
		if source != "" {
			err = e.obs.ZoomSceneItem(opCtx, scene, source, sa.OBSZoomFactor)
		}
	case "set_transform":
		if source != "" && sa.OBSTransform != nil {
			fields := transformFieldsFromConfig(sa.OBSTransform)
			if len(fields) > 0 {
				err = e.obs.SetSceneItemTransformFields(opCtx, scene, source, fields)
			}
		}
	case "reset_transform":
		if source != "" {
			err = e.obs.ResetSceneItemTransform(opCtx, scene, source)
		}
	case "set_mute":
		if input != "" {
			muteMode := mode
			if muteMode == "" {
				if sa.OBSMuted {
					muteMode = "mute"
				} else {
					muteMode = "unmute"
				}
			}
			err = e.obs.SetInputMuteMode(opCtx, input, muteMode)
		}
	case "set_volume":
		if input != "" {
			err = e.obs.SetInputVolumePct(opCtx, input, sa.OBSVolumePct, mode == "step")
		}
	case "set_text":
		if input != "" {
			err = e.obs.SetTextSource(opCtx, input, e.interpolate(sa.Text, st))
		}
	case "media_action":
		if input != "" {
			err = e.obs.TriggerMediaAction(opCtx, input, mode)
		}
	case "refresh_browser":
		if input != "" {
			err = e.obs.RefreshBrowserSource(opCtx, input)
		}
	case "set_transition":
		if transition != "" {
			err = e.obs.SetCurrentSceneTransition(opCtx, transition, sa.OBSDurationMs)
		}
	case "studio_mode":
		err = e.obs.StudioModeAction(opCtx, mode)
	case "toggle_record":
		err = e.obs.ToggleRecord(opCtx)
	case "toggle_stream":
		switch mode {
		case "start":
			err = e.obs.StartStream(opCtx)
		case "stop":
			err = e.obs.StopStream(opCtx)
		default:
			err = e.obs.ToggleStream(opCtx)
		}
	case "save_replay":
		err = e.obs.SaveReplayBuffer(opCtx)
	case "custom_request":
		reqType := strings.TrimSpace(e.interpolate(sa.OBSRequestType, st))
		if reqType != "" {
			reqData := e.interpolateJSONAware(sa.OBSRequestData, st)
			var resp map[string]any
			resp, err = e.obs.CustomRequest(opCtx, reqType, reqData)
			if err == nil && len(resp) > 0 {
				if raw, mErr := json.Marshal(resp); mErr == nil {
					if st.args == nil {
						st.args = make(map[string]string)
					}
					st.args["obsResponse"] = string(raw)
					if sa.ParseJSON || strings.TrimSpace(sa.Prefix) != "" {
						prefix := strings.TrimSpace(sa.Prefix)
						if prefix == "" {
							prefix = "obsRaw"
						}
						st.args[prefix] = string(raw)
						flattenJSONToArgs(prefix, resp, st.args, 0)
					}
				}
			}
		}
	}
	var parts []string
	parts = append(parts, op)
	if scene != "" {
		parts = append(parts, "scene="+scene)
	}
	if source != "" {
		parts = append(parts, "source="+source)
	}
	if input != "" {
		parts = append(parts, "input="+input)
	}
	if filter != "" {
		parts = append(parts, "filter="+filter)
	}
	detail := strings.Join(parts, " • ")
	if err != nil {
		if e.bridge.Logf != nil {
			e.bridge.Logf("OBS sub-action %q failed: %v", op, err)
		}
		st.recordStep("obs", "Control OBS", fmt.Sprintf("%s — error: %v", detail, err), StepStatusError, time.Since(stepStart))
		return
	}
	st.recordStep("obs", "Control OBS", detail, StepStatusOK, time.Since(stepStart))
}

func transformFieldsFromConfig(t *config.BotOBSTransform) map[string]any {
	if t == nil {
		return nil
	}
	fields := make(map[string]any)
	if t.PositionX != nil {
		fields["positionX"] = *t.PositionX
	}
	if t.PositionY != nil {
		fields["positionY"] = *t.PositionY
	}
	if t.ScaleX != nil {
		fields["scaleX"] = *t.ScaleX
	}
	if t.ScaleY != nil {
		fields["scaleY"] = *t.ScaleY
	}
	if t.Rotation != nil {
		fields["rotation"] = *t.Rotation
	}
	if t.CropLeft != nil {
		fields["cropLeft"] = *t.CropLeft
	}
	if t.CropRight != nil {
		fields["cropRight"] = *t.CropRight
	}
	if t.CropTop != nil {
		fields["cropTop"] = *t.CropTop
	}
	if t.CropBottom != nil {
		fields["cropBottom"] = *t.CropBottom
	}
	return fields
}

func isListSetVarMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "list_add_unique", "list_append", "list_remove", "list_clear":
		return true
	default:
		return false
	}
}

func (e *Engine) evaluateSetVarValue(sa config.BotSubActionDef, st *execState) (string, bool) {
	rawVal := e.interpolate(sa.Value, st)
	mode := strings.ToLower(strings.TrimSpace(sa.ValueMode))
	switch mode {
	case "", "direct":
		return rawVal, true
	case "regex_replace", "regex_extract":
		pat := strings.TrimSpace(sa.RegexPattern)
		if pat == "" {
			if e.bridge.Logf != nil {
				e.bridge.Logf("Set Variable (%s) skipped: empty regex pattern", mode)
			}
			return "", false
		}
		if sa.IsCaseInsensitive() && !strings.HasPrefix(pat, "(?i)") && !strings.HasPrefix(pat, "(?-i)") {
			pat = "(?i)" + pat
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			if e.bridge.Logf != nil {
				e.bridge.Logf("Set Variable (%s) invalid regex %q: %v", mode, sa.RegexPattern, err)
			}
			return "", false
		}
		outTmpl := e.interpolate(sa.RegexOutput, st)
		if mode == "regex_replace" {
			return re.ReplaceAllString(rawVal, outTmpl), true
		}
		idx := re.FindStringSubmatchIndex(rawVal)
		if idx == nil {
			return "", false
		}
		if outTmpl == "" {
			if re.NumSubexp() > 0 {
				outTmpl = "$1"
			} else {
				outTmpl = "$0"
			}
		}
		return string(re.ExpandString(nil, outTmpl, rawVal, idx)), true
	default:
		return rawVal, true
	}
}

func resolveActionVarKey(m map[string]string, key string) (string, bool) {
	if m == nil || key == "" {
		return "", false
	}
	if _, ok := m[key]; ok {
		return key, true
	}
	for k := range m {
		if strings.EqualFold(k, key) {
			return k, true
		}
	}
	return "", false
}

func declaredVarKind(vars []config.BotVariableDef, scope, key string) string {
	for _, v := range vars {
		if strings.EqualFold(v.Scope, scope) && strings.EqualFold(v.Name, key) {
			return v.Kind
		}
	}
	return ""
}

func formatActionIncNumber(val float64, kind string, delta float64) string {
	if (kind == "" || kind == "int") && delta == float64(int64(delta)) && val == float64(int64(val)) {
		return strconv.FormatInt(int64(val), 10)
	}
	return strconv.FormatFloat(val, 'f', -1, 64)
}

func isUnresolvedSingleToken(rawExpr, interpolated string) bool {
	raw := strings.TrimSpace(rawExpr)
	return len(raw) >= 3 &&
		raw[0] == '%' &&
		raw[len(raw)-1] == '%' &&
		strings.IndexByte(raw[1:len(raw)-1], '%') < 0 &&
		strings.IndexFunc(raw[1:len(raw)-1], unicode.IsSpace) < 0 &&
		strings.TrimSpace(interpolated) == raw
}

func normalizeEmptyConditionLHS(rawExpr, interpolated, op string) string {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "empty", "not_empty":
		if isUnresolvedSingleToken(rawExpr, interpolated) {
			return ""
		}
	}
	return interpolated
}

func evalCondition(lhs, op, rhs string, caseInsensitive bool) bool {
	return evalConditionWithCaptures(lhs, op, rhs, caseInsensitive, nil)
}

func evalConditionWithCaptures(lhs, op, rhs string, caseInsensitive bool, dstArgs map[string]string) bool {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "neq", "!=":
		if caseInsensitive {
			return !strings.EqualFold(lhs, rhs)
		}
		return lhs != rhs
	case "contains":
		if caseInsensitive {
			return strings.Contains(strings.ToLower(lhs), strings.ToLower(rhs))
		}
		return strings.Contains(lhs, rhs)
	case "regex", "not_regex":
		pat := translateDotNetRegex(strings.TrimSpace(rhs))
		matched := false
		if pat != "" {
			if caseInsensitive && !strings.HasPrefix(pat, "(?i)") && !strings.HasPrefix(pat, "(?-i)") {
				pat = "(?i)" + pat
			}
			if re, err := regexp.Compile(pat); err == nil {
				if dstArgs != nil && !strings.EqualFold(strings.TrimSpace(op), "not_regex") {
					if matches := re.FindStringSubmatch(lhs); matches != nil {
						matched = true
						names := re.SubexpNames()
						for i, val := range matches {
							dstArgs[fmt.Sprintf("match[%d]", i)] = val
							if i < len(names) && names[i] != "" {
								dstArgs[names[i]] = val
							}
						}
					}
				} else {
					matched = re.MatchString(lhs)
				}
			}
		}
		if strings.EqualFold(strings.TrimSpace(op), "not_regex") {
			return !matched
		}
		return matched
	case "list_contains", "in_list":
		want := strings.TrimSpace(rhs)
		if want == "" {
			return false
		}
		for _, it := range config.ParseBotList(lhs) {
			if caseInsensitive {
				if strings.EqualFold(it, want) {
					return true
				}
			} else if it == want {
				return true
			}
		}
		return false
	case "list_not_contains", "not_in_list":
		return !evalCondition(lhs, "list_contains", rhs, caseInsensitive)
	case "empty":
		return strings.TrimSpace(lhs) == ""
	case "not_empty":
		return strings.TrimSpace(lhs) != ""
	case "gt", ">", "gte", ">=", "lt", "<", "lte", "<=":
		lf, err1 := strconv.ParseFloat(strings.TrimSpace(lhs), 64)
		rf, err2 := strconv.ParseFloat(strings.TrimSpace(rhs), 64)
		if err1 != nil || err2 != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(op)) {
		case "gt", ">":
			return lf > rf
		case "gte", ">=":
			return lf >= rf
		case "lt", "<":
			return lf < rf
		case "lte", "<=":
			return lf <= rf
		}
	default: // "eq", "=="
		if caseInsensitive {
			return strings.EqualFold(lhs, rhs)
		}
		return lhs == rhs
	}
	return false
}

func (e *Engine) resolveSendChatTargets(sa config.BotSubActionDef, st *execState) []string {
	configured := sa.TargetChatPlatforms()
	if len(configured) == 1 && configured[0] == "all" {
		if e.bridge.ConnectedChatPlatforms != nil {
			return e.bridge.ConnectedChatPlatforms()
		}
		return nil
	}
	if len(configured) > 0 {
		return configured
	}
	if trigPlat := strings.ToLower(strings.TrimSpace(st.platform)); trigPlat != "" {
		return []string{trigPlat}
	}
	if e.bridge.ConnectedChatPlatforms != nil {
		return e.bridge.ConnectedChatPlatforms()
	}
	return nil
}

const maxBotFileReadBytes = 2 << 20 // 2 MiB guard for bot File I/O reads

func resolveBotFilePath(templatePath, baseDir string, interpolate func(string) string) (string, error) {
	tpl := strings.TrimSpace(templatePath)
	if tpl == "" {
		return "", errors.New("empty file path")
	}
	if strings.ContainsRune(tpl, '\x00') {
		return "", errors.New("file path contains null byte")
	}
	isTemplateAbs := filepath.IsAbs(tpl)

	resolved := strings.TrimSpace(interpolate(tpl))
	if resolved == "" {
		return "", errors.New("empty file path")
	}
	if strings.ContainsRune(resolved, '\x00') {
		return "", errors.New("file path contains null byte")
	}

	if !isTemplateAbs {
		if filepath.IsAbs(resolved) {
			return "", fmt.Errorf("relative file path %q resolved to absolute path %q", tpl, resolved)
		}
		if cleanBase := strings.TrimSpace(baseDir); cleanBase != "" {
			joined := filepath.Clean(filepath.Join(cleanBase, resolved))
			if !netguard.IsSubpath(cleanBase, joined) {
				return "", fmt.Errorf("file path %q escapes bot data directory", resolved)
			}
			return joined, nil
		}
		clean := filepath.Clean(resolved)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("file path %q escapes working directory", resolved)
		}
		return clean, nil
	}

	clean := filepath.Clean(resolved)
	if prefix, _, ok := strings.Cut(tpl, "%"); ok {
		var staticBase string
		if strings.HasSuffix(prefix, "/") || strings.HasSuffix(prefix, "\\") {
			staticBase = filepath.Clean(prefix)
		} else {
			staticBase = filepath.Dir(prefix)
		}
		if !netguard.IsSubpath(staticBase, clean) {
			return "", fmt.Errorf("file path %q escapes base directory %q", clean, staticBase)
		}
	}
	return clean, nil
}

func (e *Engine) execFileIOSubAction(sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	if strings.TrimSpace(sa.FilePath) == "" {
		st.recordStep("file_io", "File I/O", "Skipped: empty file path", StepStatusWarning, time.Since(stepStart))
		return
	}
	path, pathErr := resolveBotFilePath(sa.FilePath, e.bridge.BotDataDir, func(raw string) string {
		return e.interpolate(raw, st)
	})
	if pathErr != nil {
		st.recordStep("file_io", "File I/O", fmt.Sprintf("Blocked: %v", pathErr), StepStatusError, time.Since(stepStart))
		return
	}
	op := strings.ToLower(strings.TrimSpace(sa.Operation))
	if op == "" {
		op = "read_random_line"
	}
	saveVar := strings.TrimSpace(e.interpolate(sa.SaveVar, st))
	if saveVar == "" {
		saveVar = "rawLine"
	}

	readCapped := func() (string, error) {
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if info.Size() > maxBotFileReadBytes {
			return "", fmt.Errorf("file size %d exceeds %d byte limit", info.Size(), maxBotFileReadBytes)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}

	splitCleanLines := func(content string, dropEmpty bool) []string {
		rawLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		out := make([]string, 0, len(rawLines))
		for _, ln := range rawLines {
			clean := strings.TrimSuffix(ln, "\r")
			if dropEmpty && clean == "" {
				continue
			}
			out = append(out, clean)
		}
		return out
	}

	switch op {
	case "read_random_line":
		content, err := readCapped()
		if err != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("read_random_line %q — error: %v", path, err), StepStatusError, time.Since(stepStart))
			return
		}
		lines := splitCleanLines(content, true)
		st.args["lineCount"] = strconv.Itoa(len(lines))
		if len(lines) == 0 {
			st.args[saveVar] = ""
			st.args["randomLine"] = ""
			st.recordStep("file_io", "File I/O", fmt.Sprintf("read_random_line %q — file empty", path), StepStatusWarning, time.Since(stepStart))
			return
		}
		count := sa.Count
		if count <= 1 {
			picked := lines[rand.IntN(len(lines))]
			st.args[saveVar] = picked
			st.args["randomLine"] = picked
			st.args["randomLine0"] = picked
			st.recordStep("file_io", "File I/O", fmt.Sprintf("read_random_line %q -> %%%s%% (%d lines)", filepath.Base(path), saveVar, len(lines)), StepStatusOK, time.Since(stepStart))
			return
		}
		nPick := min(count, len(lines))
		perm := rand.Perm(len(lines))
		for i := range nPick {
			st.args[fmt.Sprintf("randomLine%d", i)] = lines[perm[i]]
		}
		picked := lines[perm[0]]
		st.args[saveVar] = picked
		st.args["randomLine"] = picked
		st.recordStep("file_io", "File I/O", fmt.Sprintf("read_random_line %q x%d (%d lines)", filepath.Base(path), nPick, len(lines)), StepStatusOK, time.Since(stepStart))

	case "read_line":
		content, err := readCapped()
		if err != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("read_line %q — error: %v", path, err), StepStatusError, time.Since(stepStart))
			return
		}
		lines := splitCleanLines(content, false)
		idxStr := strings.TrimSpace(e.interpolate(sa.Value, st))
		idx, convErr := strconv.Atoi(idxStr)
		if convErr != nil || idx < 0 || idx >= len(lines) {
			st.args[saveVar] = ""
			st.recordStep("file_io", "File I/O", fmt.Sprintf("read_line %q index %q out of range (0..%d)", filepath.Base(path), idxStr, len(lines)-1), StepStatusWarning, time.Since(stepStart))
			return
		}
		st.args[saveVar] = lines[idx]
		st.recordStep("file_io", "File I/O", fmt.Sprintf("read_line %q[%d] -> %%%s%%", filepath.Base(path), idx, saveVar), StepStatusOK, time.Since(stepStart))

	case "read_lines", "read_text":
		content, err := readCapped()
		if err != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("%s %q — error: %v", op, path, err), StepStatusError, time.Since(stepStart))
			return
		}
		trimmed := strings.TrimRight(content, "\r\n")
		st.args[saveVar] = trimmed
		lines := splitCleanLines(trimmed, false)
		st.args[saveVar+"Count"] = strconv.Itoa(len(lines))
		limit := min(len(lines), 200)
		for i := range limit {
			st.args[fmt.Sprintf("line%d", i)] = lines[i]
		}
		st.recordStep("file_io", "File I/O", fmt.Sprintf("%s %q -> %%%s%% (%d bytes)", op, filepath.Base(path), saveVar, len(trimmed)), StepStatusOK, time.Since(stepStart))

	case "write_line", "write_text":
		text := e.interpolate(sa.Text, st)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("%s mkdir %q — error: %v", op, path, err), StepStatusError, time.Since(stepStart))
			return
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("%s %q — error: %v", op, path, err), StepStatusError, time.Since(stepStart))
			return
		}
		st.recordStep("file_io", "File I/O", fmt.Sprintf("%s %q (%d bytes)", op, filepath.Base(path), len(text)), StepStatusOK, time.Since(stepStart))

	case "append_line":
		text := e.interpolate(sa.Text, st)
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("append_line mkdir %q — error: %v", path, err), StepStatusError, time.Since(stepStart))
			return
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("append_line %q — error: %v", path, err), StepStatusError, time.Since(stepStart))
			return
		}
		_, writeErr := f.WriteString(text)
		closeErr := f.Close()
		if writeErr == nil {
			writeErr = closeErr
		}
		if writeErr != nil {
			st.recordStep("file_io", "File I/O", fmt.Sprintf("append_line %q — error: %v", path, writeErr), StepStatusError, time.Since(stepStart))
			return
		}
		st.recordStep("file_io", "File I/O", fmt.Sprintf("append_line %q (%d bytes)", filepath.Base(path), len(text)), StepStatusOK, time.Since(stepStart))

	case "file_exists":
		targetVar := saveVar
		if strings.TrimSpace(sa.SaveVar) == "" {
			targetVar = "fileExists"
		}
		info, err := os.Stat(path)
		exists := err == nil && !info.IsDir()
		val := "False"
		if exists {
			val = "True"
		}
		if st.args == nil {
			st.args = make(map[string]string)
		}
		st.args[targetVar] = val
		st.recordStep("file_io", "File I/O", fmt.Sprintf("file_exists %q -> %%%s%% = %s", filepath.Base(path), targetVar, val), StepStatusOK, time.Since(stepStart))

	case "folder_exists":
		targetVar := saveVar
		if strings.TrimSpace(sa.SaveVar) == "" {
			targetVar = "folderExists"
		}
		info, err := os.Stat(path)
		exists := err == nil && info.IsDir()
		val := "False"
		if exists {
			val = "True"
		}
		if st.args == nil {
			st.args = make(map[string]string)
		}
		st.args[targetVar] = val
		st.recordStep("file_io", "File I/O", fmt.Sprintf("folder_exists %q -> %%%s%% = %s", filepath.Base(path), targetVar, val), StepStatusOK, time.Since(stepStart))

	default:
		st.recordStep("file_io", "File I/O", fmt.Sprintf("Unsupported file operation %q", op), StepStatusWarning, time.Since(stepStart))
	}
}

func (e *Engine) execBotControlSubAction(sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	op := strings.ToLower(strings.TrimSpace(sa.Operation))
	target := strings.TrimSpace(e.interpolate(sa.Target, st))
	mode := strings.ToLower(strings.TrimSpace(sa.Mode))

	switch op {
	case "add_user_to_group", "remove_user_from_group", "clear_group":
		if e.store == nil || target == "" {
			st.recordStep("bot_control", "Bot Control", op+" skipped: store unavailable or empty group", StepStatusWarning, time.Since(stepStart))
			return
		}
		if op == "clear_group" {
			if err := e.store.ClearGroup(target); err != nil {
				st.recordStep("bot_control", "Bot Control", fmt.Sprintf("clear_group %q — error: %v", target, err), StepStatusError, time.Since(stepStart))
				return
			}
			st.recordStep("bot_control", "Bot Control", fmt.Sprintf("Cleared user group %q", target), StepStatusOK, time.Since(stepStart))
			return
		}
		plat := strings.ToLower(strings.TrimSpace(e.interpolate(sa.Platform, st)))
		if plat == "" {
			plat = strings.ToLower(strings.TrimSpace(st.platform))
		}
		uname := strings.TrimSpace(e.interpolate(sa.Key, st))
		curUser := strings.TrimSpace(st.args["user"])
		if uname == "" {
			uname = curUser
		}
		uid := strings.TrimSpace(st.userID)
		if uid == "" {
			uid = strings.TrimSpace(st.args["userId"])
		}
		if uname != "" && curUser != "" && !strings.EqualFold(uname, curUser) {
			uid = ""
		}
		if uid == "" {
			uid = uname
		}
		if op == "add_user_to_group" {
			if err := e.store.AddUserToGroup(target, plat, uid, uname); err != nil {
				st.recordStep("bot_control", "Bot Control", fmt.Sprintf("add_user_to_group %q — error: %v", target, err), StepStatusError, time.Since(stepStart))
				return
			}
			st.recordStep("bot_control", "Bot Control", fmt.Sprintf("Added %q (%s) to group %q", uname, plat, target), StepStatusOK, time.Since(stepStart))
			return
		}
		var err error
		if uname != "" && (sa.Key != "" && !strings.EqualFold(uname, curUser) || uid == "") {
			err = e.store.RemoveUserFromGroupByName(target, plat, uname)
		} else {
			err = e.store.RemoveUserFromGroup(target, plat, uid)
			if err != nil && uname != "" {
				err = e.store.RemoveUserFromGroupByName(target, plat, uname)
			}
		}
		if err != nil {
			st.recordStep("bot_control", "Bot Control", fmt.Sprintf("remove_user_from_group %q — error: %v", target, err), StepStatusError, time.Since(stepStart))
			return
		}
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("Removed %q (%s) from group %q", uname, plat, target), StepStatusOK, time.Since(stepStart))

	case "user_in_group":
		if st.args == nil {
			st.args = make(map[string]string)
		}
		if e.store == nil || target == "" {
			st.args["inGroup"] = "False"
			st.recordStep("bot_control", "Bot Control", "user_in_group skipped: store unavailable or empty group", StepStatusWarning, time.Since(stepStart))
			return
		}
		plat := strings.ToLower(strings.TrimSpace(e.interpolate(sa.Platform, st)))
		if plat == "" {
			plat = strings.ToLower(strings.TrimSpace(st.platform))
		}
		if plat == "" {
			plat = "twitch"
		}
		uname := strings.TrimSpace(e.interpolate(sa.Key, st))
		if uname == "" {
			uname = strings.TrimSpace(st.args["user"])
		}
		uid := strings.TrimSpace(st.userID)
		if uid == "" {
			uid = strings.TrimSpace(st.args["userId"])
		}
		if uname != "" && !strings.EqualFold(uname, strings.TrimSpace(st.args["user"])) {
			uid = ""
		}
		inGrp := false
		if uid != "" {
			inGrp = e.store.IsUserInGroup(target, plat, uid)
		}
		if !inGrp && uname != "" {
			inGrp = e.store.IsUserInGroupByName(target, plat, uname)
		}
		val := "False"
		if inGrp {
			val = "True"
		}
		st.args["inGroup"] = val
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("user_in_group %q in %q -> %s", uname, target, val), StepStatusOK, time.Since(stepStart))

	case "get_commands":
		if st.args == nil {
			st.args = make(map[string]string)
		}
		cfg := e.currentBotConfig()
		var triggers []string
		type cmdInfo struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Group   string `json:"group,omitempty"`
			Trigger string `json:"trigger"`
			Enabled bool   `json:"enabled"`
		}
		var infos []cmdInfo
		for _, cmd := range cfg.Commands {
			if target != "" && !strings.EqualFold(strings.TrimSpace(cmd.Group), target) {
				continue
			}
			if t := strings.TrimSpace(cmd.Trigger); t != "" {
				triggers = append(triggers, t)
			}
			infos = append(infos, cmdInfo{
				ID:      cmd.ID,
				Name:    cmd.Name,
				Group:   cmd.Group,
				Trigger: cmd.Trigger,
				Enabled: cmd.Enabled,
			})
		}
		saveVar := strings.TrimSpace(e.interpolate(sa.SaveVar, st))
		if saveVar == "" {
			saveVar = "commands"
		}
		st.args[saveVar] = strings.Join(triggers, ", ")
		st.args["commandCount"] = strconv.Itoa(len(infos))
		if raw, mErr := json.Marshal(infos); mErr == nil {
			st.args[saveVar+"Json"] = string(raw)
		}
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("get_commands (%d matched) -> %%%s%%", len(infos), saveVar), StepStatusOK, time.Since(stepStart))

	case "pause_queue":
		ok := e.PauseQueue(target)
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("pause_queue %q (ok=%t)", target, ok), StepStatusOK, time.Since(stepStart))

	case "resume_queue":
		clearQueue := mode == "clear"
		ok := e.ResumeQueue(target, clearQueue)
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("resume_queue %q clear=%t (ok=%t)", target, clearQueue, ok), StepStatusOK, time.Since(stepStart))

	case "pause_all_queues":
		e.PauseAllQueues()
		st.recordStep("bot_control", "Bot Control", "Paused all queues", StepStatusOK, time.Since(stepStart))

	case "resume_all_queues":
		clearQueue := mode == "clear"
		e.ResumeAllQueues(clearQueue)
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("Resumed all queues (clear=%t)", clearQueue), StepStatusOK, time.Since(stepStart))

	case "set_action_enabled", "set_command_enabled", "set_timer_enabled", "set_action_group_enabled":
		if e.bridge.BotControl == nil {
			st.recordStep("bot_control", "Bot Control", "Warning: bot control bridge unavailable", StepStatusWarning, time.Since(stepStart))
			return
		}
		if mode == "" {
			mode = "toggle"
		}
		ok, err := e.bridge.BotControl(BotControlRequest{
			Operation: op,
			Target:    target,
			Mode:      mode,
		})
		if err != nil {
			st.recordStep("bot_control", "Bot Control", fmt.Sprintf("%s %q (%s) — error: %v", op, target, mode, err), StepStatusError, time.Since(stepStart))
			return
		}
		status := StepStatusOK
		if !ok {
			status = StepStatusWarning
		}
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("%s %q mode=%s (matched=%t)", op, target, mode, ok), status, time.Since(stepStart))

	default:
		st.recordStep("bot_control", "Bot Control", fmt.Sprintf("Unsupported bot_control operation %q", op), StepStatusWarning, time.Since(stepStart))
	}
}

func (e *Engine) execRandomGroupSubAction(ctx context.Context, cfg config.BotAutomationConfig, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	enabled := make([]config.BotSubActionDef, 0, len(sa.SubActions))
	totalWeight := 0.0
	for _, child := range sa.SubActions {
		if !child.Enabled {
			continue
		}
		w := child.Weight
		if w <= 0 {
			w = 1
		}
		enabled = append(enabled, child)
		totalWeight += w
	}
	if len(enabled) == 0 {
		st.recordStep("random_group", "Random Group", "Skipped: no enabled steps in group", StepStatusSkipped, time.Since(stepStart))
		return
	}
	chosenIdx := len(enabled) - 1
	r := rand.Float64() * totalWeight
	acc := 0.0
	for i, child := range enabled {
		w := child.Weight
		if w <= 0 {
			w = 1
		}
		acc += w
		if r < acc {
			chosenIdx = i
			break
		}
	}
	st.recordStep("random_group", "Random Group", fmt.Sprintf("Picked 1 of %d (choice #%d)", len(enabled), chosenIdx+1), StepStatusOK, time.Since(stepStart))
	if st.traceEnabled() {
		st.traceDepth++
		defer func() { st.traceDepth-- }()
	}
	e.executeSubAction(ctx, cfg, enabled[chosenIdx], st)
}

func findBotActionByIDOrName(cfg config.BotAutomationConfig, targetID string) *config.BotActionDef {
	for i := range cfg.Actions {
		if cfg.Actions[i].ID == targetID || strings.EqualFold(cfg.Actions[i].Name, targetID) {
			return &cfg.Actions[i]
		}
	}
	return nil
}

func waitSubActionDelay(ctx context.Context, delayMs int) bool {
	if delayMs <= 0 {
		return true
	}
	timer := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
	select {
	case <-ctx.Done():
		timer.Stop()
		return false
	case <-timer.C:
		return true
	}
}

func parseRepeatCount(raw string) (int, bool) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(clean); err == nil {
		return n, true
	}
	f, err := strconv.ParseFloat(clean, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if f > float64(maxRepeatIterations) {
		if f > float64(math.MaxInt32) {
			return maxRepeatIterations + 1, true
		}
		return int(f), true
	}
	if f <= 0 {
		return 0, true
	}
	return int(f), true
}

func (e *Engine) execInlineBlockSteps(ctx context.Context, cfg config.BotAutomationConfig, steps []config.BotSubActionDef, st *execState) {
	for _, child := range steps {
		if ctx.Err() != nil || st.broken || st.loopBreak || st.loopContinue {
			return
		}
		if !child.Enabled {
			if st.traceEnabled() {
				st.recordStep(child.Kind, child.Kind, "Step is disabled", StepStatusSkipped, 0)
			}
			continue
		}
		e.executeSubAction(ctx, cfg, child, st)
	}
}

func (e *Engine) execForEachSubAction(ctx context.Context, cfg config.BotAutomationConfig, sa config.BotSubActionDef, st *execState, stepStart time.Time) {
	const kind = "foreach"
	inline := sa.IsInlineLoop()
	var targetAction *config.BotActionDef
	if !inline {
		targetID := strings.TrimSpace(sa.TargetActionID)
		if targetID == "" || st.depth >= maxActionDepth {
			st.recordStep(kind, "For Each", "Skipped: missing target action or max depth reached", StepStatusWarning, time.Since(stepStart))
			return
		}
		targetAction = findBotActionByIDOrName(cfg, targetID)
		if targetAction == nil || !targetAction.Enabled {
			st.recordStep(kind, "For Each", fmt.Sprintf("Skipped: target action %q unavailable or disabled", targetID), StepStatusWarning, time.Since(stepStart))
			return
		}
	}

	rawList := e.interpolate(sa.ListSource, st)
	items := config.ParseBotList(rawList)
	if len(items) == 0 {
		st.recordStep(kind, "For Each", fmt.Sprintf("List %q is empty (0 iterations)", strings.TrimSpace(sa.ListSource)), StepStatusOK, time.Since(stepStart))
		return
	}
	capped := false
	if len(items) > maxForEachIterations {
		capped = true
		if e.bridge.Logf != nil {
			e.bridge.Logf("For Each capped at %d items (list had %d items)", maxForEachIterations, len(items))
		}
		items = items[:maxForEachIterations]
	}
	itemKey := strings.TrimSpace(sa.ItemVar)
	if itemKey == "" {
		itemKey = "item"
	}
	if config.IsReservedBotLoopArgName(itemKey) {
		msg := fmt.Sprintf("Skipped: item argument %q collides with reserved loop counter (loopIndex, loopIteration, loopCount)", itemKey)
		if e.bridge.Logf != nil {
			e.bridge.Logf("For Each skipped: %s", msg)
		}
		st.recordStep(kind, "For Each", msg, StepStatusWarning, time.Since(stepStart))
		return
	}
	var loopDetail string
	if inline {
		loopDetail = fmt.Sprintf("%d item(s) (%%%s%%, %d step(s))", len(items), itemKey, len(sa.SubActions))
	} else {
		loopDetail = fmt.Sprintf("%d item(s) -> %s (%%%s%%)", len(items), traceActionLabel(targetAction.Name, targetAction.ID), itemKey)
	}
	if capped {
		loopDetail += fmt.Sprintf(" [capped at %d]", maxForEachIterations)
	}
	st.recordStep(kind, "For Each", loopDetail, StepStatusOK, time.Since(stepStart))

	totalStr := strconv.Itoa(len(items))
	if inline {
		restore := saveRestoreLoopArgs(st, itemKey, "loopIndex", "loopIteration", "loopCount")
		defer restore()
		st.loopDepth++
		defer func() { st.loopDepth-- }()

		for i, elem := range items {
			if ctx.Err() != nil || st.broken {
				return
			}
			st.args[itemKey] = elem
			st.args["loopIndex"] = strconv.Itoa(i)
			st.args["loopIteration"] = strconv.Itoa(i + 1)
			st.args["loopCount"] = totalStr
			if st.traceEnabled() {
				st.traceDepth++
				st.recordStep(kind, fmt.Sprintf("Iteration %d/%d", i+1, len(items)), fmt.Sprintf("%%%s%% = %q", itemKey, truncateTraceDetail(elem, 120)), StepStatusOK, 0)
			}
			e.execInlineBlockSteps(ctx, cfg, sa.SubActions, st)
			if st.traceEnabled() {
				st.traceDepth--
			}
			if st.broken {
				return
			}
			if st.loopBreak {
				st.loopBreak = false
				break
			}
			if st.loopContinue {
				st.loopContinue = false
			}
			if sa.DelayMs > 0 && i+1 < len(items) && !waitSubActionDelay(ctx, sa.DelayMs) {
				return
			}
		}
		return
	}

	for i, elem := range items {
		if ctx.Err() != nil || st.broken || st.loopBreak || st.loopContinue {
			return
		}
		childArgs := maps.Clone(st.args)
		if childArgs == nil {
			childArgs = make(map[string]string, 4)
		}
		childArgs[itemKey] = elem
		childArgs["loopIndex"] = strconv.Itoa(i)
		childArgs["loopIteration"] = strconv.Itoa(i + 1)
		childArgs["loopCount"] = totalStr
		if st.traceEnabled() {
			st.traceDepth++
			st.recordStep(kind, fmt.Sprintf("Iteration %d/%d", i+1, len(items)), fmt.Sprintf("%%%s%% = %q", itemKey, truncateTraceDetail(elem, 120)), StepStatusOK, 0)
		}
		childState := &execState{
			ctx:              ctx,
			args:             childArgs,
			channelInfoCache: st.channelInfoCache,
			platform:         st.platform,
			userID:           st.userID,
			channel:          st.channel,
			replyID:          st.replyID,
			depth:            st.depth + 1,
			isTest:           st.isTest,
			trace:            st.trace,
			traceDepth:       st.traceDepth + 1,
		}
		e.executeAction(ctx, cfg, *targetAction, childState)
		if st.traceEnabled() {
			st.traceDepth--
		}
		if childState.hadError {
			st.stepErrored = true
			st.hadError = true
			st.lastStepErr = childState.lastStepErr
			if sa.StopOnError || st.stopOnError {
				break
			}
		}
		if childState.broken && sa.StopOnBreak {
			break
		}
		if sa.DelayMs > 0 && i+1 < len(items) && !waitSubActionDelay(ctx, sa.DelayMs) {
			return
		}
	}
}

func (e *Engine) execRepeatSubAction(ctx context.Context, cfg config.BotAutomationConfig, sa config.BotSubActionDef, st *execState, stepStart time.Time) {
	const kind = "repeat"
	inline := sa.IsInlineLoop()
	var targetAction *config.BotActionDef
	if !inline {
		targetID := strings.TrimSpace(sa.TargetActionID)
		if targetID == "" || st.depth >= maxActionDepth {
			st.recordStep(kind, "Repeat", "Skipped: missing target action or max depth reached", StepStatusWarning, time.Since(stepStart))
			return
		}
		targetAction = findBotActionByIDOrName(cfg, targetID)
		if targetAction == nil || !targetAction.Enabled {
			st.recordStep(kind, "Repeat", fmt.Sprintf("Skipped: target action %q unavailable or disabled", targetID), StepStatusWarning, time.Since(stepStart))
			return
		}
	}
	rawCount := strings.TrimSpace(e.interpolate(sa.RepeatCount, st))
	count, ok := parseRepeatCount(rawCount)
	if !ok {
		st.recordStep(kind, "Repeat", fmt.Sprintf("Skipped: invalid repeat count %q", rawCount), StepStatusWarning, time.Since(stepStart))
		return
	}
	if count <= 0 {
		st.recordStep(kind, "Repeat", fmt.Sprintf("Count %d (0 iterations)", count), StepStatusOK, time.Since(stepStart))
		return
	}
	capped := false
	requested := count
	if count > maxRepeatIterations {
		capped = true
		if e.bridge.Logf != nil {
			e.bridge.Logf("Repeat capped at %d runs (requested %d)", maxRepeatIterations, requested)
		}
		count = maxRepeatIterations
	}
	var loopDetail string
	if inline {
		loopDetail = fmt.Sprintf("%d time(s) (%d step(s))", count, len(sa.SubActions))
	} else {
		loopDetail = fmt.Sprintf("%d time(s) -> %s", count, traceActionLabel(targetAction.Name, targetAction.ID))
	}
	if capped {
		loopDetail += fmt.Sprintf(" [capped at %d]", maxRepeatIterations)
	}
	st.recordStep(kind, "Repeat", loopDetail, StepStatusOK, time.Since(stepStart))

	totalStr := strconv.Itoa(count)
	if inline {
		restore := saveRestoreLoopArgs(st, "loopIndex", "loopIteration", "loopCount")
		defer restore()
		st.loopDepth++
		defer func() { st.loopDepth-- }()

		for i := range count {
			if ctx.Err() != nil || st.broken {
				return
			}
			st.args["loopIndex"] = strconv.Itoa(i)
			st.args["loopIteration"] = strconv.Itoa(i + 1)
			st.args["loopCount"] = totalStr
			if st.traceEnabled() {
				st.traceDepth++
				st.recordStep(kind, fmt.Sprintf("Iteration %d/%d", i+1, count), fmt.Sprintf("Run %d of %d", i+1, count), StepStatusOK, 0)
			}
			e.execInlineBlockSteps(ctx, cfg, sa.SubActions, st)
			if st.traceEnabled() {
				st.traceDepth--
			}
			if st.broken {
				return
			}
			if st.loopBreak {
				st.loopBreak = false
				break
			}
			if st.loopContinue {
				st.loopContinue = false
			}
			if sa.DelayMs > 0 && i+1 < count && !waitSubActionDelay(ctx, sa.DelayMs) {
				return
			}
		}
		return
	}

	for i := range count {
		if ctx.Err() != nil || st.broken || st.loopBreak || st.loopContinue {
			return
		}
		childArgs := maps.Clone(st.args)
		if childArgs == nil {
			childArgs = make(map[string]string, 3)
		}
		childArgs["loopIndex"] = strconv.Itoa(i)
		childArgs["loopIteration"] = strconv.Itoa(i + 1)
		childArgs["loopCount"] = totalStr
		if st.traceEnabled() {
			st.traceDepth++
			st.recordStep(kind, fmt.Sprintf("Iteration %d/%d", i+1, count), fmt.Sprintf("Run %d of %d", i+1, count), StepStatusOK, 0)
		}
		childState := &execState{
			ctx:              ctx,
			args:             childArgs,
			channelInfoCache: st.channelInfoCache,
			platform:         st.platform,
			userID:           st.userID,
			channel:          st.channel,
			replyID:          st.replyID,
			depth:            st.depth + 1,
			isTest:           st.isTest,
			trace:            st.trace,
			traceDepth:       st.traceDepth + 1,
		}
		e.executeAction(ctx, cfg, *targetAction, childState)
		if st.traceEnabled() {
			st.traceDepth--
		}
		if childState.hadError {
			st.stepErrored = true
			st.hadError = true
			st.lastStepErr = childState.lastStepErr
			if sa.StopOnError || st.stopOnError {
				break
			}
		}
		if childState.broken && sa.StopOnBreak {
			break
		}
		if sa.DelayMs > 0 && i+1 < count && !waitSubActionDelay(ctx, sa.DelayMs) {
			return
		}
	}
}

func (e *Engine) execWhileSubAction(ctx context.Context, cfg config.BotAutomationConfig, sa config.BotSubActionDef, st *execState, stepStart time.Time) {
	const kind = "while"
	restore := saveRestoreLoopArgs(st, "loopIndex", "loopIteration")
	defer restore()
	st.loopDepth++
	defer func() { st.loopDepth-- }()

	iterations := 0
	capped := false
	for iterations < maxWhileIterations {
		if ctx.Err() != nil || st.broken {
			break
		}
		st.args["loopIndex"] = strconv.Itoa(iterations)
		st.args["loopIteration"] = strconv.Itoa(iterations + 1)
		lhs := normalizeEmptyConditionLHS(sa.LHS, e.interpolate(sa.LHS, st), sa.Operator)
		rhs := e.interpolate(sa.RHS, st)
		if !evalConditionWithCaptures(lhs, sa.Operator, rhs, sa.IsCaseInsensitive(), st.args) {
			break
		}
		iterations++
		if st.traceEnabled() {
			st.traceDepth++
		}
		e.execInlineBlockSteps(ctx, cfg, sa.SubActions, st)
		if st.traceEnabled() {
			st.traceDepth--
		}
		if st.broken {
			break
		}
		if st.loopBreak {
			st.loopBreak = false
			break
		}
		if st.loopContinue {
			st.loopContinue = false
		}
		if sa.DelayMs > 0 && !waitSubActionDelay(ctx, sa.DelayMs) {
			break
		}
		if iterations == maxWhileIterations {
			capped = true
		}
	}
	if capped {
		if e.bridge.Logf != nil {
			e.bridge.Logf("While loop capped at %d iterations", maxWhileIterations)
		}
		st.recordStep(kind, "While Loop", fmt.Sprintf("Ran %d iterations [capped at %d]", iterations, maxWhileIterations), StepStatusWarning, time.Since(stepStart))
		return
	}
	st.recordStep(kind, "While Loop", fmt.Sprintf("Completed %d iteration(s)", iterations), StepStatusOK, time.Since(stepStart))
}

var dotNetNamedGroupRe = regexp.MustCompile(`\(\?<([A-Za-z_][A-Za-z0-9_]*)>`)

func translateDotNetRegex(pat string) string {
	out := strings.ReplaceAll(pat, "(?I)", "(?i)")
	return dotNetNamedGroupRe.ReplaceAllString(out, "(?P<$1>")
}

func (e *Engine) execQuoteSubAction(sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	if st.args == nil {
		st.args = make(map[string]string)
	}
	if e.store == nil {
		st.recordStep("quote", "Quotes", "Warning: bot quote store unavailable", StepStatusWarning, time.Since(stepStart))
		return
	}
	op := strings.ToLower(strings.TrimSpace(sa.Operation))
	if op == "" {
		op = "get"
	}
	switch op {
	case "add":
		text := strings.TrimSpace(e.interpolate(sa.Text, st))
		if text == "" && strings.TrimSpace(sa.Key) != "" {
			if canon, ok := resolveActionVarKey(st.args, strings.TrimSpace(sa.Key)); ok {
				text = strings.TrimSpace(st.args[canon])
			}
		}
		if text == "" {
			st.recordStep("quote", "Add Quote", "Skipped: quote text is empty", StepStatusWarning, time.Since(stepStart))
			return
		}
		plat := strings.ToLower(strings.TrimSpace(st.platform))
		if plat == "" {
			plat = "twitch"
		}
		user := strings.TrimSpace(st.args["displayName"])
		if user == "" {
			user = strings.TrimSpace(st.args["user"])
		}
		game := strings.TrimSpace(st.args["category"])
		if game == "" {
			game = strings.TrimSpace(st.args["game"])
		}
		id, err := e.store.AddQuote(plat, st.userID, user, game, text)
		if err != nil {
			st.recordStep("quote", "Add Quote", fmt.Sprintf("Error: %v", err), StepStatusError, time.Since(stepStart))
			return
		}
		st.args["quoteId"] = strconv.Itoa(id)
		st.args["quote"] = text
		st.args["quoteCount"] = strconv.Itoa(e.store.QuoteCount())
		st.recordStep("quote", "Add Quote", fmt.Sprintf("Added quote #%d: %q", id, truncateTraceDetail(text, 120)), StepStatusOK, time.Since(stepStart))

	case "delete":
		idStr := strings.TrimSpace(e.interpolate(sa.Value, st))
		id, err := strconv.Atoi(idStr)
		if err != nil || id <= 0 {
			st.args["quoteDeleted"] = "False"
			st.recordStep("quote", "Delete Quote", fmt.Sprintf("Skipped: invalid quote ID %q", idStr), StepStatusWarning, time.Since(stepStart))
			return
		}
		deleted, err := e.store.DeleteQuote(id)
		if err != nil {
			st.args["quoteDeleted"] = "False"
			st.recordStep("quote", "Delete Quote", fmt.Sprintf("Error: %v", err), StepStatusError, time.Since(stepStart))
			return
		}
		if deleted {
			st.args["quoteDeleted"] = "True"
		} else {
			st.args["quoteDeleted"] = "False"
		}
		st.args["quoteCount"] = strconv.Itoa(e.store.QuoteCount())
		st.recordStep("quote", "Delete Quote", fmt.Sprintf("Quote #%d deleted=%s", id, st.args["quoteDeleted"]), StepStatusOK, time.Since(stepStart))

	default: // "get"
		var (
			entry QuoteEntry
			found bool
		)
		if strings.EqualFold(strings.TrimSpace(sa.Mode), "by_id") {
			idStr := strings.TrimSpace(e.interpolate(sa.Value, st))
			if id, err := strconv.Atoi(idStr); err == nil && id > 0 {
				entry, found = e.store.GetQuote(id)
			}
		} else {
			entry, found = e.store.GetRandomQuote()
		}
		st.args["quoteCount"] = strconv.Itoa(e.store.QuoteCount())
		if !found {
			st.args["quoteFound"] = "False"
			st.args["quote"] = ""
			st.args["quoteId"] = "0"
			st.recordStep("quote", "Get Quote", "No quote found", StepStatusWarning, time.Since(stepStart))
			return
		}
		st.args["quoteFound"] = "True"
		st.args["quoteId"] = strconv.Itoa(entry.ID)
		st.args["quote"] = entry.Quote
		st.args["quoteUser"] = entry.UserName
		st.args["quoteUserId"] = entry.UserID
		st.args["quoteGame"] = entry.GameName
		st.args["quoteTimestamp"] = time.Unix(entry.Timestamp, 0).Local().Format("2006-01-02 15:04:05")
		if !st.isTest && st.depth < 2 {
			e.OnPluginTrigger("quote_show", map[string]string{
				"quoteId":        st.args["quoteId"],
				"quote":          entry.Quote,
				"quoteUser":      entry.UserName,
				"quoteUserId":    entry.UserID,
				"quoteGame":      entry.GameName,
				"quoteTimestamp": st.args["quoteTimestamp"],
				"platform":       entry.Platform,
			})
		}
		st.recordStep("quote", "Get Quote", fmt.Sprintf("Quote #%d: %q", entry.ID, truncateTraceDetail(entry.Quote, 120)), StepStatusOK, time.Since(stepStart))
	}
}

func (e *Engine) execInputDialogSubAction(ctx context.Context, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	if st.args == nil {
		st.args = make(map[string]string)
	}
	title := strings.TrimSpace(e.interpolate(sa.Title, st))
	if title == "" {
		title = "Input Required"
	}
	prompt := strings.TrimSpace(e.interpolate(sa.Text, st))
	defVal := e.interpolate(sa.DefaultValue, st)
	saveVar := strings.TrimSpace(e.interpolate(sa.SaveVar, st))
	if saveVar == "" {
		saveVar = "userInput"
	}
	if e.bridge.PromptInput != nil && !st.isTest {
		val, ok := e.bridge.PromptInput(ctx, title, prompt, defVal)
		if ok {
			st.args[saveVar] = val
			st.args["inputCanceled"] = "False"
			st.recordStep("input_dialog", "Input Dialog", fmt.Sprintf("%s -> %%%s%% = %q", title, saveVar, truncateTraceDetail(val, 120)), StepStatusOK, time.Since(stepStart))
			return
		}
		st.args[saveVar] = defVal
		st.args["inputCanceled"] = "True"
		st.recordStep("input_dialog", "Input Dialog", fmt.Sprintf("%s canceled (used default %q)", title, truncateTraceDetail(defVal, 80)), StepStatusWarning, time.Since(stepStart))
		return
	}
	st.args[saveVar] = defVal
	st.args["inputCanceled"] = "False"
	st.recordStep("input_dialog", "Input Dialog", fmt.Sprintf("%s -> %%%s%% = %q (headless default)", title, saveVar, truncateTraceDetail(defVal, 120)), StepStatusOK, time.Since(stepStart))
}

var botVarPlaceholderRe = regexp.MustCompile(`%[^%\s]+%`)

func splitAndInterpolateProgramArgs(rawArgs string, interpolate func(string) string) []string {
	rawTokens := splitShellArgs(rawArgs)
	if len(rawTokens) == 0 {
		return nil
	}
	args := make([]string, 0, len(rawTokens))
	for _, tok := range rawTokens {
		args = append(args, interpolate(tok))
	}
	return args
}

func (e *Engine) execRunProgramSubAction(ctx context.Context, cfg config.BotAutomationConfig, sa config.BotSubActionDef, st *execState) {
	stepStart := time.Now()
	if st.args == nil {
		st.args = make(map[string]string)
	}
	if !cfg.AllowRunProgram || !sa.Approved {
		msg := "Blocked: Run Program requires BotAutomationConfig.AllowRunProgram opt-in and per-step approval"
		if e.bridge.Logf != nil {
			e.bridge.Logf("[Bot] %s (target=%q)", msg, sa.FilePath)
		}
		st.recordStep("run_program", "Run Program", msg, StepStatusWarning, time.Since(stepStart))
		return
	}
	prog := strings.TrimSpace(sa.FilePath)
	if prog == "" {
		st.recordStep("run_program", "Run Program", "Skipped: program path is empty", StepStatusWarning, time.Since(stepStart))
		return
	}
	if botVarPlaceholderRe.MatchString(prog) {
		st.recordStep("run_program", "Run Program", "Blocked: Run Program executable path cannot contain variable placeholders", StepStatusWarning, time.Since(stepStart))
		return
	}
	args := splitAndInterpolateProgramArgs(sa.ProgramArgs, func(raw string) string {
		return e.interpolate(raw, st)
	})
	workDir := strings.TrimSpace(sa.WorkingDir)

	if sa.WaitForExit {
		runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(runCtx, prog, args...)
		if workDir != "" {
			cmd.Dir = workDir
		}
		outBytes, err := cmd.CombinedOutput()
		if len(outBytes) > 64*1024 {
			outBytes = outBytes[:64*1024]
		}
		outText := strings.TrimSpace(string(outBytes))
		if saveVar := strings.TrimSpace(e.interpolate(sa.SaveVar, st)); saveVar != "" {
			st.args[saveVar] = outText
		}
		if err != nil {
			exitCode := 1
			if cmd.ProcessState != nil {
				exitCode = cmd.ProcessState.ExitCode()
			}
			st.args["programExitCode"] = strconv.Itoa(exitCode)
			st.recordStep("run_program", "Run Program", fmt.Sprintf("%s exited with error: %v", filepath.Base(prog), err), StepStatusError, time.Since(stepStart))
			return
		}
		st.args["programExitCode"] = "0"
		st.recordStep("run_program", "Run Program", fmt.Sprintf("Ran %s (exit 0)", filepath.Base(prog)), StepStatusOK, time.Since(stepStart))
		return
	}

	cmd := exec.Command(prog, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	if err := cmd.Start(); err != nil {
		st.recordStep("run_program", "Run Program", fmt.Sprintf("Start %s failed: %v", filepath.Base(prog), err), StepStatusError, time.Since(stepStart))
		return
	}
	go func() { _ = cmd.Wait() }()
	st.recordStep("run_program", "Run Program", "Started "+filepath.Base(prog), StepStatusOK, time.Since(stepStart))
}

func flattenJSONToArgs(prefix string, val any, dst map[string]string, depth int) {
	if dst == nil || depth > 8 || val == nil {
		return
	}
	switch v := val.(type) {
	case map[string]any:
		for k, item := range v {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flattenJSONToArgs(key, item, dst, depth+1)
		}
	case []any:
		if prefix != "" {
			dst[prefix+".length"] = strconv.Itoa(len(v))
		}
		limit := min(len(v), 50)
		for i := range limit {
			key := fmt.Sprintf("%s.%d", prefix, i)
			if prefix == "" {
				key = strconv.Itoa(i)
			}
			flattenJSONToArgs(key, v[i], dst, depth+1)
		}
	case string:
		if prefix != "" {
			dst[prefix] = v
		}
	case json.Number:
		if prefix != "" {
			dst[prefix] = v.String()
		}
	case bool:
		if prefix != "" {
			dst[prefix] = strconv.FormatBool(v)
		}
	default:
		if prefix != "" {
			dst[prefix] = fmt.Sprint(v)
		}
	}
}

func splitShellArgs(raw string) []string {
	var args []string
	var cur strings.Builder
	var quote rune
	inToken := false
	for _, r := range raw {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args
}

