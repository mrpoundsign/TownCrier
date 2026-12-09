package config

import (
	"strconv"
	"strings"
)

// BotVarRefactorStats summarizes how many actions and individual references were updated
// when renaming, moving, or retyping a bot variable.
type BotVarRefactorStats struct {
	ActionsUpdated    int
	ReferencesUpdated int
}

// RefactorBotVariableUsages rewrites all references to a Global or Session bot variable across
// every action and sub-action in b when its scope, name, or kind changes.
func RefactorBotVariableUsages(b *BotAutomationConfig, oldScope, oldName, newScope, newName, newKind string) BotVarRefactorStats {
	var stats BotVarRefactorStats
	if b == nil {
		return stats
	}
	fromScope := normalizeBotVarScope(oldScope, false)
	toScope := normalizeBotVarScope(newScope, false)
	fromName := strings.TrimSpace(oldName)
	toName := strings.TrimSpace(newName)
	if fromName == "" || toName == "" {
		return stats
	}
	targetKind := ""
	if strings.TrimSpace(newKind) != "" {
		targetKind = normalizeBotVarKind(newKind)
	}

	for i := range b.Actions {
		refs := refactorSubActionsVars(b.Actions[i].SubActions, fromScope, fromName, toScope, toName, targetKind)
		if refs > 0 {
			stats.ActionsUpdated++
			stats.ReferencesUpdated += refs
		}
	}
	return stats
}

// RefactorActionVariableUsages rewrites all per-action variable references (%action.<name>%,
// %local.<name>%, and action-scoped set_var/inc_var steps) inside a single BotActionDef.
func RefactorActionVariableUsages(a *BotActionDef, oldName, newName, newKind string) int {
	if a == nil {
		return 0
	}
	fromName := strings.TrimSpace(oldName)
	toName := strings.TrimSpace(newName)
	if fromName == "" || toName == "" {
		return 0
	}
	targetKind := ""
	if strings.TrimSpace(newKind) != "" {
		targetKind = normalizeBotVarKind(newKind)
	}
	return refactorSubActionsVars(a.SubActions, "action", fromName, "action", toName, targetKind)
}

func canonicalRefactorScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "session", "global_ephemeral", "ephemeral":
		return "session"
	case "action", "local", "per_action":
		return "action"
	case "user", "user_persistent":
		return "user"
	case "arg", "argument":
		return "arg"
	default:
		return "global"
	}
}

func refactorSubActionsVars(sas []BotSubActionDef, oldScope, oldName, newScope, newName, newKind string) int {
	total := 0
	for i := range sas {
		total += refactorSubActionVars(&sas[i], oldScope, oldName, newScope, newName, newKind)
	}
	return total
}

func refactorSubActionVars(sa *BotSubActionDef, oldScope, oldName, newScope, newName, newKind string) int {
	if sa == nil {
		return 0
	}
	refs := 0
	nameChangedExact := strings.TrimSpace(sa.Key) != newName
	scopeChanged := oldScope != newScope

	// 1. Direct variable steps (set_var, inc_var).
	directKeyHandled := false
	kindLower := strings.ToLower(strings.TrimSpace(sa.Kind))
	if kindLower == "set_var" || kindLower == "inc_var" {
		if canonicalRefactorScope(sa.Scope) == oldScope && strings.EqualFold(strings.TrimSpace(sa.Key), oldName) {
			directKeyHandled = true
			stepUpdated := false
			if nameChangedExact {
				sa.Key = newName
				stepUpdated = true
			}
			if scopeChanged {
				switch newScope {
				case "session":
					sa.Scope = "session"
				case "global":
					sa.Scope = "global_persistent"
				}
				stepUpdated = true
			}
			if kindLower == "set_var" && newKind != "" && !strings.EqualFold(strings.TrimSpace(sa.VarKind), newKind) {
				sa.VarKind = newKind
				stepUpdated = true
				modeLower := strings.ToLower(strings.TrimSpace(sa.ValueMode))
				switch {
				case newKind != "list" && isListRefactorMode(modeLower):
					sa.ValueMode = ""
					sa.RegexPattern = ""
					sa.RegexOutput = ""
				case newKind != "string" && (modeLower == "regex_extract" || modeLower == "regex_replace"):
					sa.ValueMode = ""
					sa.RegexPattern = ""
					sa.RegexOutput = ""
				}
			}
			if stepUpdated {
				refs++
			}
		}
	}

	// 2. SaveVar on http_request and platform_action writes to session scope (+ args).
	if (kindLower == "http_request" || kindLower == "platform_action") &&
		oldScope == "session" && newScope == "session" &&
		strings.EqualFold(strings.TrimSpace(sa.SaveVar), oldName) &&
		strings.TrimSpace(sa.SaveVar) != newName {
		sa.SaveVar = newName
		refs++
	}

	// 3. Interpolated %token% occurrences across all template-capable fields.
	if scopeChanged || oldName != newName {
		rewriteField := func(s *string) {
			updated, n := rewriteTemplateVarRefs(*s, oldScope, oldName, newScope, newName)
			if n > 0 {
				*s = updated
				refs += n
			}
		}

		rewriteField(&sa.Title)
		rewriteField(&sa.Text)
		rewriteField(&sa.SoundPath)
		rewriteField(&sa.Platform)
		rewriteField(&sa.Channel)
		rewriteField(&sa.Target)
		rewriteField(&sa.Reason)
		rewriteField(&sa.RewardID)
		rewriteField(&sa.RedemptionID)
		rewriteField(&sa.ChannelCategory)
		for i := range sa.ChannelTags {
			rewriteField(&sa.ChannelTags[i])
		}
		if !directKeyHandled {
			rewriteField(&sa.Key)
		}
		rewriteField(&sa.Value)
		rewriteField(&sa.DefaultValue)
		rewriteField(&sa.RegexOutput)
		rewriteField(&sa.LHS)
		rewriteField(&sa.RHS)
		rewriteField(&sa.ListSource)
		rewriteField(&sa.RepeatCount)
		rewriteField(&sa.DelayExpr)
		rewriteField(&sa.URL)
		rewriteField(&sa.Body)
		for k, v := range sa.Headers {
			if updated, n := rewriteTemplateVarRefs(v, oldScope, oldName, newScope, newName); n > 0 {
				sa.Headers[k] = updated
				refs += n
			}
		}
		rewriteField(&sa.Payload)
		rewriteField(&sa.OBSScene)
		rewriteField(&sa.OBSSource)
		rewriteField(&sa.OBSFilter)
		rewriteField(&sa.OBSInput)
		rewriteField(&sa.OBSTransition)
		rewriteField(&sa.OBSRequestType)
		rewriteField(&sa.OBSRequestData)
		if sa.DeckVisual != nil {
			rewriteField(&sa.DeckVisual.Title)
			rewriteField(&sa.DeckVisual.Subtitle)
			rewriteField(&sa.DeckVisual.Color)
			rewriteField(&sa.DeckVisual.BackgroundColor)
		}
		for k, v := range sa.Params {
			if strings.HasPrefix(k, "__tc_") {
				continue
			}
			if updated, n := rewriteTemplateVarRefs(v, oldScope, oldName, newScope, newName); n > 0 {
				sa.Params[k] = updated
				refs += n
			}
		}
	}

	// 4. Recurse into if_else / while / random_group child branches.
	refs += refactorSubActionsVars(sa.ThenSubActions, oldScope, oldName, newScope, newName, newKind)
	refs += refactorSubActionsVars(sa.ElseSubActions, oldScope, oldName, newScope, newName, newKind)
	refs += refactorSubActionsVars(sa.SubActions, oldScope, oldName, newScope, newName, newKind)

	return refs
}

func isListRefactorMode(mode string) bool {
	switch mode {
	case "list_add_unique", "list_append", "list_remove", "list_clear":
		return true
	default:
		return false
	}
}

func rewriteTemplateVarRefs(tmpl, oldScope, oldName, newScope, newName string) (string, int) {
	if tmpl == "" || !strings.Contains(tmpl, "%") {
		return tmpl, 0
	}

	var b strings.Builder
	b.Grow(len(tmpl) + 8)
	count := 0
	i := 0
	for i < len(tmpl) {
		if tmpl[i] != '%' {
			b.WriteByte(tmpl[i])
			i++
			continue
		}
		endRel := strings.IndexByte(tmpl[i+1:], '%')
		if endRel < 0 {
			b.WriteString(tmpl[i:])
			break
		}
		token := tmpl[i+1 : i+1+endRel]
		if rewritten, ok := rewriteSingleVarToken(token, oldScope, oldName, newScope, newName); ok {
			b.WriteByte('%')
			b.WriteString(rewritten)
			b.WriteByte('%')
			count++
			i = i + 1 + endRel + 1
			continue
		}
		// Keep '%' literal and continue scanning so "50% off %global.foo%" behaves like Interpolate.
		b.WriteByte('%')
		i++
	}
	if count == 0 {
		return tmpl, 0
	}
	return b.String(), count
}

func rewriteSingleVarToken(token, oldScope, oldName, newScope, newName string) (string, bool) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return "", false
	}
	lower := strings.ToLower(trimmed)

	var matchedPrefix string
	var rest string
	switch oldScope {
	case "global":
		if strings.HasPrefix(lower, "global.") {
			matchedPrefix = "global."
			rest = strings.TrimSpace(trimmed[len("global."):])
		}
	case "session":
		if strings.HasPrefix(lower, "session.") {
			matchedPrefix = "session."
			rest = strings.TrimSpace(trimmed[len("session."):])
		}
	case "action":
		switch {
		case strings.HasPrefix(lower, "action."):
			matchedPrefix = "action."
			rest = strings.TrimSpace(trimmed[len("action."):])
		case strings.HasPrefix(lower, "local."):
			matchedPrefix = "local."
			rest = strings.TrimSpace(trimmed[len("local."):])
		}
	}
	if matchedPrefix == "" || rest == "" {
		return "", false
	}

	baseKey, accessor := splitRefactorKeyAndAccessor(rest)
	if !strings.EqualFold(baseKey, oldName) {
		return "", false
	}

	targetPrefix := matchedPrefix
	switch newScope {
	case "global":
		targetPrefix = "global."
	case "session":
		targetPrefix = "session."
	}

	rewritten := targetPrefix + newName + accessor
	if rewritten == trimmed {
		return "", false
	}
	return rewritten, true
}

func splitRefactorKeyAndAccessor(keyExpr string) (baseKey, accessor string) {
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
			return strings.TrimSpace(trimmed[:len(trimmed)-len(suf)]), trimmed[len(trimmed)-len(suf):]
		}
	}
	return trimmed, ""
}
