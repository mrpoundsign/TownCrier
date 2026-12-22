package ui

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/phrase"
)

const (
	botLinkMaxActionCardPills = 4
	botLinkMaxRowSiblingPills = 2
	botLinkMaxPillLabelRunes  = 24
	botLinkMaxTooltipRunes    = 220
)

type botAssocLink struct {
	Kind          string // "command", "trigger", "timer", "voice", "action", "caller_action", "callee_action", "missing_action", "overflow"
	ID            string
	Label         string
	Tooltip       string
	Enabled       bool
	OverflowLinks []botAssocLink
}

type botLinkIndex struct {
	actions          []config.BotActionDef
	incomingByAction map[string][]botAssocLink
	outgoingByAction map[string][]botAssocLink
	siblingsByAction map[string][]botAssocLink
}

var asciiTooltipReplacer = strings.NewReplacer(
	"\r\n", " ",
	"\n", " ",
	"\r", " ",
	"•", "-",
	"—", "-",
	"–", "-",
	"→", "->",
	"←", "<-",
	"…", "...",
	"≤", "<=",
	"≥", ">=",
)

func sanitizeSingleLineASCII(s string, maxRunes int) string {
	clean := asciiTooltipReplacer.Replace(s)
	clean = strings.Join(strings.Fields(clean), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}

func formatPillLabel(base string, enabled bool, includeDisabled bool) string {
	lbl := sanitizeSingleLineASCII(base, botLinkMaxPillLabelRunes)
	if lbl == "" {
		lbl = "(unnamed)"
	}
	if includeDisabled && !enabled {
		lbl += " (off)"
	}
	return lbl
}

func formatCommandLinkTooltip(c config.BotCommandDef, b config.BotAutomationConfig, v *BotTabView) string {
	trig := strings.TrimSpace(c.Trigger)
	if trig == "" {
		trig = strings.TrimSpace(c.Name)
	}
	head := fmt.Sprintf("Command %q", trig)
	if name := strings.TrimSpace(c.Name); name != "" && !strings.EqualFold(name, trig) {
		head += fmt.Sprintf(" (%s)", name)
	}
	if grp := strings.TrimSpace(c.Group); grp != "" {
		head += fmt.Sprintf(" [%s]", grp)
	}
	parts := []string{head}
	if !c.Enabled {
		parts = append(parts, "Disabled")
	}
	parts = append(parts, botOptionLabel(botCommandMatchModeOptions, c.MatchMode))
	if len(c.Aliases) > 0 {
		parts = append(parts, "Aliases: "+strings.Join(c.Aliases, ", "))
	}
	if c.GlobalCooldownSec > 0 || c.UserCooldownSec > 0 {
		parts = append(parts, fmt.Sprintf("CD: %ds global / %ds user", c.GlobalCooldownSec, c.UserCooldownSec))
	}
	if len(c.AllowedRoles) > 0 {
		parts = append(parts, "Roles: "+strings.Join(c.AllowedRoles, ", "))
	}
	if len(c.AllowedGroups) > 0 {
		parts = append(parts, "Groups: "+strings.Join(c.AllowedGroups, ", "))
	}
	if len(c.Platforms) > 0 {
		parts = append(parts, "Platforms: "+strings.Join(c.Platforms, ", "))
	}
	if c.ConsumeTTS {
		parts = append(parts, "Suppresses TTS")
	}
	if v != nil {
		parts = append(parts, "Action: "+v.actionName(b, c.ActionID))
	}
	parts = append(parts, "Click to edit")
	return sanitizeSingleLineASCII(strings.Join(parts, " | "), botLinkMaxTooltipRunes)
}

func formatTriggerLinkTooltip(t config.BotTriggerDef, b config.BotAutomationConfig, v *BotTabView) string {
	name := strings.TrimSpace(t.Name)
	if name == "" {
		name = strings.TrimSpace(t.EventKind)
	}
	head := fmt.Sprintf("Trigger %q", name)
	if grp := strings.TrimSpace(t.Group); grp != "" {
		head += fmt.Sprintf(" [%s]", grp)
	}
	parts := []string{head}
	if !t.Enabled {
		parts = append(parts, "Disabled")
	}
	src := strings.TrimSpace(t.Source)
	var eventDesc string
	switch {
	case strings.EqualFold(src, "plugin_trigger"):
		if v != nil {
			eventDesc = "Plugin: " + v.pluginTriggerName(t.EventKind)
		} else {
			eventDesc = "Plugin: " + t.EventKind
		}
	case strings.EqualFold(src, "obs_event"):
		eventDesc = "OBS: " + botOptionLabel(botOBSEventPresetOptions, t.EventKind)
	default:
		ev := botOptionLabel(botPlatformEventOptions, t.EventKind)
		plat := botOptionLabel(botPlatformOptions, t.Platform)
		if plat != "" && !strings.EqualFold(plat, "Any Platform") {
			eventDesc = plat + " - " + ev
		} else {
			eventDesc = ev
		}
	}
	parts = append(parts, eventDesc)
	if rf := strings.TrimSpace(t.RewardFilter); rf != "" {
		parts = append(parts, fmt.Sprintf("Item: %q", rf))
	}
	if sf := strings.TrimSpace(t.OBSInputFilter); sf != "" {
		parts = append(parts, fmt.Sprintf("OBS Source: %q", sf))
	}
	if t.MinAmount > 0 || t.MaxAmount > 0 {
		switch {
		case t.MinAmount > 0 && t.MaxAmount > 0 && t.MinAmount == t.MaxAmount:
			parts = append(parts, fmt.Sprintf("Exact: %g", t.MinAmount))
		case t.MinAmount > 0 && t.MaxAmount > 0:
			parts = append(parts, fmt.Sprintf("Range: %g-%g", t.MinAmount, t.MaxAmount))
		case t.MinAmount > 0:
			parts = append(parts, fmt.Sprintf("Min: %g+", t.MinAmount))
		default:
			parts = append(parts, fmt.Sprintf("Max: <=%g", t.MaxAmount))
		}
	}
	if t.CooldownSec > 0 || t.UserCooldownSec > 0 {
		parts = append(parts, fmt.Sprintf("CD: %ds / %ds", t.CooldownSec, t.UserCooldownSec))
	}
	if t.ConsumeTTS {
		parts = append(parts, "Suppresses TTS")
	}
	if v != nil {
		parts = append(parts, "Action: "+v.actionName(b, t.ActionID))
	}
	parts = append(parts, "Click to edit")
	return sanitizeSingleLineASCII(strings.Join(parts, " | "), botLinkMaxTooltipRunes)
}

func formatTimerLinkTooltip(tm config.BotTimerDef, b config.BotAutomationConfig, v *BotTabView) string {
	head := fmt.Sprintf("Timer %q", strings.TrimSpace(tm.Name))
	if grp := strings.TrimSpace(tm.Group); grp != "" {
		head += fmt.Sprintf(" [%s]", grp)
	}
	parts := []string{head}
	if !tm.Enabled {
		parts = append(parts, "Disabled")
	}
	parts = append(parts, "Every "+formatTimerDuration(tm.IntervalSeconds))
	if tm.InitialDelaySeconds > 0 {
		parts = append(parts, "Start after "+formatTimerDuration(tm.InitialDelaySeconds))
	}
	if tm.MinChatLines > 0 {
		parts = append(parts, fmt.Sprintf("Min %d chat lines", tm.MinChatLines))
	}
	if tm.LiveOnly {
		parts = append(parts, "Live only")
	}
	if v != nil {
		parts = append(parts, "Action: "+v.actionName(b, tm.ActionID))
	}
	parts = append(parts, "Click to edit")
	return sanitizeSingleLineASCII(strings.Join(parts, " | "), botLinkMaxTooltipRunes)
}

func formatVoiceLinkTooltip(vc config.BotVoiceCommandDef, b config.BotAutomationConfig, v *BotTabView) string {
	head := fmt.Sprintf("Voice %q", strings.TrimSpace(vc.Name))
	if grp := strings.TrimSpace(vc.Group); grp != "" {
		head += fmt.Sprintf(" [%s]", grp)
	}
	parts := []string{head}
	if !vc.Enabled {
		parts = append(parts, "Disabled")
	}
	modeLbl := botOptionLabel(botVoiceMatchModeOptions, vc.MatchMode)
	if strings.EqualFold(strings.TrimSpace(vc.MatchMode), "regex") {
		parts = append(parts, fmt.Sprintf("Phrase: %q (%s)", vc.Phrase, modeLbl))
	} else if expanded := phrase.Expand(vc.Phrase); len(expanded) > 1 {
		parts = append(parts, fmt.Sprintf("Phrase: %q (%d variants, %s)", vc.Phrase, len(expanded), modeLbl))
	} else {
		parts = append(parts, fmt.Sprintf("Phrase: %q (%s)", vc.Phrase, modeLbl))
	}
	if vc.CooldownSec > 0 {
		parts = append(parts, fmt.Sprintf("CD: %ds", vc.CooldownSec))
	}
	if vc.IgnoreWakeWord {
		parts = append(parts, "Always listens")
	}
	if v != nil {
		parts = append(parts, "Action: "+v.actionName(b, vc.ActionID))
	}
	parts = append(parts, "Click to edit")
	return sanitizeSingleLineASCII(strings.Join(parts, " | "), botLinkMaxTooltipRunes)
}

func formatActionLinkTooltip(a config.BotActionDef, b config.BotAutomationConfig, v *BotTabView, rolePrefix string) string {
	head := fmt.Sprintf("Action %q", actionDisplayLabel(a))
	if rolePrefix != "" {
		head = fmt.Sprintf("%s: %q", rolePrefix, actionDisplayLabel(a))
	}
	if grp := strings.TrimSpace(a.Group); grp != "" {
		head += fmt.Sprintf(" [%s]", grp)
	}
	parts := []string{head}
	if !a.Enabled {
		parts = append(parts, "Disabled")
	}
	qID := strings.TrimSpace(a.QueueID)
	if qID == "" {
		qID = "default"
	}
	if v != nil {
		parts = append(parts, "Queue: "+v.queueName(b, qID))
	}
	stepCount := len(a.SubActions)
	if stepCount == 0 {
		parts = append(parts, "0 steps")
	} else {
		var previews []string
		limit := min(stepCount, 2)
		for i := range limit {
			if v != nil {
				previews = append(previews, sanitizeSingleLineASCII(v.summarizeSubAction(b, a.SubActions[i]), 36))
			} else {
				previews = append(previews, a.SubActions[i].Kind)
			}
		}
		summary := fmt.Sprintf("%d step(s): %s", stepCount, strings.Join(previews, "; "))
		if stepCount > limit {
			summary += fmt.Sprintf(" (+%d more)", stepCount-limit)
		}
		parts = append(parts, summary)
	}
	parts = append(parts, "Click to open")
	return sanitizeSingleLineASCII(strings.Join(parts, " | "), botLinkMaxTooltipRunes)
}

func (idx botLinkIndex) resolveAction(target string) (config.BotActionDef, bool) {
	clean := strings.TrimSpace(target)
	if clean == "" {
		return config.BotActionDef{}, false
	}
	for _, a := range idx.actions {
		if a.ID == clean || strings.EqualFold(strings.TrimSpace(a.Name), clean) {
			return a, true
		}
	}
	return config.BotActionDef{}, false
}

func (idx botLinkIndex) canonicalActionID(target string) string {
	if a, ok := idx.resolveAction(target); ok {
		return a.ID
	}
	return strings.TrimSpace(target)
}

func buildBotLinkIndex(b config.BotAutomationConfig, v *BotTabView) botLinkIndex {
	idx := botLinkIndex{
		actions:          b.Actions,
		incomingByAction: make(map[string][]botAssocLink, len(b.Actions)),
		outgoingByAction: make(map[string][]botAssocLink, len(b.Actions)),
		siblingsByAction: make(map[string][]botAssocLink, len(b.Actions)),
	}
	resolveAction := idx.resolveAction
	resolveAllActions := func(target string) []config.BotActionDef {
		clean := strings.TrimSpace(target)
		if clean == "" {
			return nil
		}
		var out []config.BotActionDef
		for _, a := range b.Actions {
			if a.ID == clean || strings.EqualFold(strings.TrimSpace(a.Name), clean) {
				out = append(out, a)
			}
		}
		return out
	}
	resolveAllCmds := func(target string) []config.BotCommandDef {
		clean := strings.TrimSpace(target)
		if clean == "" {
			return nil
		}
		var out []config.BotCommandDef
		for _, c := range b.Commands {
			if c.ID == clean || strings.EqualFold(strings.TrimSpace(c.Name), clean) || strings.EqualFold(strings.TrimSpace(c.Trigger), clean) {
				out = append(out, c)
			}
		}
		return out
	}
	resolveAllTimers := func(target string) []config.BotTimerDef {
		clean := strings.TrimSpace(target)
		if clean == "" {
			return nil
		}
		var out []config.BotTimerDef
		for _, tm := range b.Timers {
			if tm.ID == clean || strings.EqualFold(strings.TrimSpace(tm.Name), clean) {
				out = append(out, tm)
			}
		}
		return out
	}

	for _, c := range b.Commands {
		actID := idx.canonicalActionID(c.ActionID)
		if actID == "" {
			continue
		}
		lbl := strings.TrimSpace(c.Trigger)
		if lbl == "" {
			lbl = strings.TrimSpace(c.Name)
		}
		link := botAssocLink{
			Kind:    "command",
			ID:      c.ID,
			Label:   formatPillLabel(lbl, c.Enabled, true),
			Tooltip: formatCommandLinkTooltip(c, b, v),
			Enabled: c.Enabled,
		}
		idx.incomingByAction[actID] = append(idx.incomingByAction[actID], link)
		idx.siblingsByAction[actID] = append(idx.siblingsByAction[actID], link)
	}

	for _, t := range b.Triggers {
		actID := idx.canonicalActionID(t.ActionID)
		if actID == "" {
			continue
		}
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = strings.TrimSpace(t.EventKind)
		}
		link := botAssocLink{
			Kind:    "trigger",
			ID:      t.ID,
			Label:   formatPillLabel("Trigger: "+name, t.Enabled, true),
			Tooltip: formatTriggerLinkTooltip(t, b, v),
			Enabled: t.Enabled,
		}
		idx.incomingByAction[actID] = append(idx.incomingByAction[actID], link)
		idx.siblingsByAction[actID] = append(idx.siblingsByAction[actID], link)
	}

	for _, tm := range b.Timers {
		actID := idx.canonicalActionID(tm.ActionID)
		if actID == "" {
			continue
		}
		link := botAssocLink{
			Kind:    "timer",
			ID:      tm.ID,
			Label:   formatPillLabel("Timer: "+strings.TrimSpace(tm.Name), tm.Enabled, true),
			Tooltip: formatTimerLinkTooltip(tm, b, v),
			Enabled: tm.Enabled,
		}
		idx.incomingByAction[actID] = append(idx.incomingByAction[actID], link)
		idx.siblingsByAction[actID] = append(idx.siblingsByAction[actID], link)
	}

	for _, vc := range b.VoiceCommands {
		actID := idx.canonicalActionID(vc.ActionID)
		if actID == "" {
			continue
		}
		name := strings.TrimSpace(vc.Name)
		if name == "" {
			name = strings.TrimSpace(vc.Phrase)
		}
		link := botAssocLink{
			Kind:    "voice",
			ID:      vc.ID,
			Label:   formatPillLabel("Voice: "+name, vc.Enabled, true),
			Tooltip: formatVoiceLinkTooltip(vc, b, v),
			Enabled: vc.Enabled,
		}
		idx.incomingByAction[actID] = append(idx.incomingByAction[actID], link)
		idx.siblingsByAction[actID] = append(idx.siblingsByAction[actID], link)
	}

	for _, a := range b.Actions {
		seenOut := make(map[string]struct{})
		addOut := func(link botAssocLink) {
			k := link.Kind + "\x00" + link.ID + "\x00" + link.Label
			if _, dup := seenOut[k]; dup {
				return
			}
			seenOut[k] = struct{}{}
			idx.outgoingByAction[a.ID] = append(idx.outgoingByAction[a.ID], link)
		}

		addActionRef := func(rawTarget, outPrefix, inPrefix string) {
			tgt := strings.TrimSpace(rawTarget)
			if tgt == "" {
				return
			}
			if target, ok := resolveAction(tgt); ok {
				addOut(botAssocLink{
					Kind:    "callee_action",
					ID:      target.ID,
					Label:   formatPillLabel("-> "+actionDisplayLabel(target), target.Enabled, true),
					Tooltip: formatActionLinkTooltip(target, b, v, outPrefix),
					Enabled: target.Enabled,
				})
				if target.ID != a.ID {
					idx.incomingByAction[target.ID] = append(idx.incomingByAction[target.ID], botAssocLink{
						Kind:    "caller_action",
						ID:      a.ID,
						Label:   formatPillLabel("<- "+actionDisplayLabel(a), a.Enabled, true),
						Tooltip: formatActionLinkTooltip(a, b, v, inPrefix),
						Enabled: a.Enabled,
					})
				}
			} else {
				addOut(botAssocLink{
					Kind:    "missing_action",
					ID:      tgt,
					Label:   "Missing Action",
					Tooltip: sanitizeSingleLineASCII(fmt.Sprintf("Referenced action %q was not found", tgt), botLinkMaxTooltipRunes),
					Enabled: false,
				})
			}
		}

		var walk func(steps []config.BotSubActionDef)
		walk = func(steps []config.BotSubActionDef) {
			for _, s := range steps {
				switch strings.ToLower(strings.TrimSpace(s.Kind)) {
				case "run_action":
					addActionRef(s.TargetActionID, "Calls Action", "Called by Action")
				case "deck_visual":
					addActionRef(s.TargetActionID, "Updates Deck Visual", "Deck Visual updated by")
				case "foreach", "repeat":
					if !s.IsInlineLoop() {
						addActionRef(s.TargetActionID, "Calls Action", "Called by Action")
					}
				case "bot_control":
					tgt := strings.TrimSpace(s.Target)
					switch strings.ToLower(strings.TrimSpace(s.Operation)) {
					case "set_action_enabled":
						for _, target := range resolveAllActions(tgt) {
							addOut(botAssocLink{
								Kind:    "callee_action",
								ID:      target.ID,
								Label:   formatPillLabel("-> "+actionDisplayLabel(target), target.Enabled, true),
								Tooltip: formatActionLinkTooltip(target, b, v, "Toggles Action"),
								Enabled: target.Enabled,
							})
							if target.ID != a.ID {
								idx.incomingByAction[target.ID] = append(idx.incomingByAction[target.ID], botAssocLink{
									Kind:    "caller_action",
									ID:      a.ID,
									Label:   formatPillLabel("<- "+actionDisplayLabel(a), a.Enabled, true),
									Tooltip: formatActionLinkTooltip(a, b, v, "Toggled by Action"),
									Enabled: a.Enabled,
								})
							}
						}
					case "set_command_enabled":
						for _, c := range resolveAllCmds(tgt) {
							lbl := strings.TrimSpace(c.Trigger)
							if lbl == "" {
								lbl = strings.TrimSpace(c.Name)
							}
							addOut(botAssocLink{
								Kind:    "command",
								ID:      c.ID,
								Label:   formatPillLabel(lbl, c.Enabled, true),
								Tooltip: formatCommandLinkTooltip(c, b, v),
								Enabled: c.Enabled,
							})
						}
					case "set_timer_enabled":
						for _, tm := range resolveAllTimers(tgt) {
							addOut(botAssocLink{
								Kind:    "timer",
								ID:      tm.ID,
								Label:   formatPillLabel("Timer: "+strings.TrimSpace(tm.Name), tm.Enabled, true),
								Tooltip: formatTimerLinkTooltip(tm, b, v),
								Enabled: tm.Enabled,
							})
						}
					}
				}
				if len(s.ThenSubActions) > 0 {
					walk(s.ThenSubActions)
				}
				if len(s.ElseSubActions) > 0 {
					walk(s.ElseSubActions)
				}
				if s.HasBodyBlock() && len(s.SubActions) > 0 {
					walk(s.SubActions)
				}
			}
		}
		walk(a.SubActions)
	}

	// Deduplicate incoming caller_action links per action (in case an action calls another multiple times).
	for actID, links := range idx.incomingByAction {
		seen := make(map[string]struct{}, len(links))
		deduped := make([]botAssocLink, 0, len(links))
		for _, l := range links {
			k := l.Kind + "\x00" + l.ID
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			deduped = append(deduped, l)
		}
		idx.incomingByAction[actID] = deduped
	}
	return idx
}

func (idx botLinkIndex) actionTargetLink(b config.BotAutomationConfig, actionID string, v *BotTabView) botAssocLink {
	clean := strings.TrimSpace(actionID)
	if clean == "" {
		return botAssocLink{
			Kind:    "missing_action",
			Label:   "No Action",
			Tooltip: "No action assigned | Click Edit to choose an action",
		}
	}
	if a, ok := idx.resolveAction(clean); ok {
		return botAssocLink{
			Kind:    "action",
			ID:      a.ID,
			Label:   formatPillLabel("Action: "+actionDisplayLabel(a), a.Enabled, true),
			Tooltip: formatActionLinkTooltip(a, b, v, "Action"),
			Enabled: a.Enabled,
		}
	}
	return botAssocLink{
		Kind:    "missing_action",
		ID:      clean,
		Label:   "Missing Action",
		Tooltip: sanitizeSingleLineASCII(fmt.Sprintf("Target action ID %q was not found", clean), botLinkMaxTooltipRunes),
	}
}

func (idx botLinkIndex) siblingLinksFor(actionID, selfKind, selfID string) []botAssocLink {
	canonID := idx.canonicalActionID(actionID)
	all := idx.siblingsByAction[canonID]
	if len(all) == 0 {
		return nil
	}
	out := make([]botAssocLink, 0, len(all))
	for _, l := range all {
		if l.Kind == selfKind && l.ID == selfID {
			continue
		}
		out = append(out, l)
	}
	return out
}

func botLinkKindGroupLabel(kind string) string {
	switch kind {
	case "command":
		return "Chat Commands"
	case "trigger":
		return "Event Triggers"
	case "timer":
		return "Interval Timers"
	case "voice":
		return "Voice Commands"
	case "action", "caller_action", "callee_action":
		return "Actions"
	default:
		return "Links"
	}
}

func buildLinkPillVisual(link botAssocLink) fyne.CanvasObject {
	const scale = float32(0.85)
	switch link.Kind {
	case "action", "callee_action":
		return NewScaledBadgePill(link.Label, badgeEmerald, scale)
	case "missing_action":
		return NewScaledBadgePill(link.Label, badgeRose, scale)
	case "command":
		return NewScaledBadgePill(link.Label, badgeSky, scale)
	case "timer":
		return NewScaledBadgePill(link.Label, badgeAmber, scale)
	case "trigger":
		return NewScaledCustomBadgePill(link.Label, color.NRGBA{R: 0xA8, G: 0x55, B: 0xF7, A: 0xFF}, scale)
	case "voice":
		return NewScaledCustomBadgePill(link.Label, color.NRGBA{R: 0x14, G: 0xB8, B: 0xA6, A: 0xFF}, scale)
	default:
		return NewScaledBadgePill(link.Label, badgeSlate, scale)
	}
}

func newBotLinkPill(v *BotTabView, link botAssocLink, onTap func()) *hoverStatusPillWidget {
	var shower func(fyne.CanvasObject, string, bool)
	if v != nil {
		shower = v.showTooltip
	}
	tapFn := onTap
	if tapFn == nil && link.Kind != "missing_action" && link.Kind != "overflow" {
		target := link
		tapFn = func() {
			if v != nil {
				v.navigateToLink(target)
			}
		}
	}
	var wrappedTap func()
	if tapFn != nil {
		wrappedTap = func() {
			if v != nil {
				v.hideTooltip()
			}
			tapFn()
		}
	}
	w := &hoverStatusPillWidget{
		pill:    buildLinkPillVisual(link),
		tooltip: link.Tooltip,
		onHover: shower,
		onTap:   wrappedTap,
	}
	w.ExtendBaseWidget(w)
	return w
}

func buildOverflowLinkTooltip(hidden []botAssocLink) string {
	names := make([]string, 0, min(len(hidden), 5))
	for i := 0; i < len(hidden) && i < 5; i++ {
		names = append(names, hidden[i].Label)
	}
	suffix := ""
	if len(hidden) > 5 {
		suffix = fmt.Sprintf(", ...+%d more", len(hidden)-5)
	}
	return sanitizeSingleLineASCII("Also linked: "+strings.Join(names, ", ")+suffix+" | Click to browse all", botLinkMaxTooltipRunes)
}

func appendCappedAssocPills(
	objs []fyne.CanvasObject,
	v *BotTabView,
	links []botAssocLink,
	maxVisible int,
	pickerTitle string,
) []fyne.CanvasObject {
	if len(links) == 0 {
		return objs
	}
	shown := links
	var hidden []botAssocLink
	if maxVisible > 0 && len(links) > maxVisible {
		shown = links[:maxVisible]
		hidden = links[maxVisible:]
	}
	for _, l := range shown {
		objs = append(objs, newBotLinkPill(v, l, nil))
	}
	if len(hidden) > 0 {
		allLinks := slices.Clone(links)
		overflow := botAssocLink{
			Kind:          "overflow",
			Label:         fmt.Sprintf("+%d more", len(hidden)),
			Tooltip:       buildOverflowLinkTooltip(hidden),
			Enabled:       true,
			OverflowLinks: allLinks,
		}
		objs = append(objs, newBotLinkPill(v, overflow, func() {
			if v == nil || v.window == nil {
				return
			}
			items := make([]botPickerItem, 0, len(allLinks))
			byIdx := make(map[string]botAssocLink, len(allLinks))
			for i, l := range allLinks {
				k := strconv.Itoa(i)
				byIdx[k] = l
				items = append(items, botPickerItem{
					Key:      k,
					Label:    l.Label,
					Group:    botLinkKindGroupLabel(l.Kind),
					Detail:   l.Tooltip,
					Keywords: l.Label + " " + l.Tooltip,
				})
			}
			openSearchablePickerDialog(
				v.window,
				pickerTitle,
				"Search linked items...",
				items,
				"",
				func(it botPickerItem) {
					if chosen, ok := byIdx[it.Key]; ok {
						v.navigateToLink(chosen)
					}
				},
			)
		}))
	}
	return objs
}

func buildAssocPillsFlow(
	v *BotTabView,
	leadLabel string,
	leadLink *botAssocLink,
	onLeadTap func(),
	links []botAssocLink,
	maxVisible int,
	getWidth func() float32,
	pickerTitle string,
) fyne.CanvasObject {
	objs := make([]fyne.CanvasObject, 0, maxVisible+3)
	if strings.TrimSpace(leadLabel) != "" {
		lbl := widget.NewLabel(leadLabel)
		objs = append(objs, container.NewThemeOverride(lbl, sharedCompactSubtleTextTheme))
	}
	if leadLink != nil {
		objs = append(objs, newBotLinkPill(v, *leadLink, onLeadTap))
	}
	objs = appendCappedAssocPills(objs, v, links, maxVisible, pickerTitle)
	return container.New(&pillFlowLayout{
		getWidth: getWidth,
		getScale: func() float32 { return 0.9 },
	}, objs...)
}

func (v *BotTabView) navigateToLink(link botAssocLink) {
	if v == nil {
		return
	}
	v.hideTooltip()
	b := v.currentConfig().Bot
	switch link.Kind {
	case "action", "caller_action", "callee_action":
		var found *config.BotActionDef
		for i := range b.Actions {
			if b.Actions[i].ID == link.ID {
				found = &b.Actions[i]
				break
			}
		}
		if found == nil {
			v.reportStatus("Target action no longer exists.")
			return
		}
		if v.subTabs != nil && v.actionsTabItem != nil {
			v.subTabs.Select(v.actionsTabItem)
		}
		if v.actionsSearchEntry != nil && strings.TrimSpace(v.actionsSearchEntry.Text) != "" {
			v.actionsSearchEntry.SetText("")
		}
		if v.expandedActionGroups == nil {
			v.expandedActionGroups = make(map[string]bool)
		}
		v.expandedActionGroups[strings.ToLower(strings.TrimSpace(found.Group))] = true
		v.selectedActionID = found.ID
		v.pendingScrollActionSidebar = true
		v.refreshActions(v.currentConfig().Bot)
		if v.actionsDetailScroll != nil {
			v.actionsDetailScroll.ScrollToTop()
		}
	case "command":
		if v.subTabs != nil && v.commandsVoiceTabItem != nil {
			v.subTabs.Select(v.commandsVoiceTabItem)
		}
		if v.commandsPanel != nil {
			v.commandsPanel.ScrollTo(0)
		}
		for i, c := range b.Commands {
			if c.ID == link.ID {
				if v.commandsBrowser != nil {
					v.commandsBrowser.selectAndReveal(c.ID, c.Group)
				}
				v.refreshCommandsAndTriggers(v.currentConfig().Bot)
				v.openCommandDialog(i)
				return
			}
		}
	case "voice":
		if v.subTabs != nil && v.commandsVoiceTabItem != nil {
			v.subTabs.Select(v.commandsVoiceTabItem)
		}
		if v.commandsPanel != nil {
			v.commandsPanel.ScrollTo(1)
		}
		for i, vc := range b.VoiceCommands {
			if vc.ID == link.ID {
				if v.voiceBrowser != nil {
					v.voiceBrowser.selectAndReveal(vc.ID, vc.Group)
				}
				v.refreshTimersAndVoice(v.currentConfig().Bot)
				v.openVoiceCmdDialog(i)
				return
			}
		}
	case "trigger":
		if v.subTabs != nil && v.triggersTimersTabItem != nil {
			v.subTabs.Select(v.triggersTimersTabItem)
		}
		if v.triggersTimersPanel != nil {
			v.triggersTimersPanel.ScrollTo(0)
		}
		for i, t := range b.Triggers {
			if t.ID == link.ID {
				if v.triggersBrowser != nil {
					v.triggersBrowser.selectAndReveal(t.ID, t.Group)
				}
				v.refreshCommandsAndTriggers(v.currentConfig().Bot)
				v.openTriggerDialog(i)
				return
			}
		}
	case "timer":
		if v.subTabs != nil && v.triggersTimersTabItem != nil {
			v.subTabs.Select(v.triggersTimersTabItem)
		}
		if v.triggersTimersPanel != nil {
			v.triggersTimersPanel.ScrollTo(1)
		}
		for i, tm := range b.Timers {
			if tm.ID == link.ID {
				if v.timersBrowser != nil {
					v.timersBrowser.selectAndReveal(tm.ID, tm.Group)
				}
				v.refreshTimersAndVoice(v.currentConfig().Bot)
				v.openTimerDialog(i)
				return
			}
		}
	}
}
