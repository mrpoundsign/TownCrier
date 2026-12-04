package streamerbot

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// SupportStatus describes how cleanly a Streamer.bot entity maps into TownCrier.
type SupportStatus string

const (
	// StatusSupported indicates full 1:1 native mapping in TownCrier.
	StatusSupported SupportStatus = "supported"
	// StatusPartial indicates the item maps with caveats or skipped minor sub-steps.
	StatusPartial SupportStatus = "partial"
	// StatusUnsupported indicates no native TownCrier equivalent exists yet.
	StatusUnsupported SupportStatus = "unsupported"
	// StatusCSharp indicates an Execute C# Code sub-action requiring the optional C# Sidecar (Part 4c) or manual porting.
	StatusCSharp SupportStatus = "csharp"
)

// MapOptions configures Streamer.bot-to-TownCrier mapping behavior.
type MapOptions struct {
	// CSharpPluginUUID optionally binds Execute C# Code sub-actions to an installed C# sidecar plugin (Part 4c).
	CSharpPluginUUID string
}

// ImportedCSharpScript describes an Execute C# Code block detected in a Streamer.bot export.
type ImportedCSharpScript struct {
	ID            string   `json:"id"`
	ActionID      string   `json:"action_id"`
	ActionName    string   `json:"action_name"`
	SubActionName string   `json:"sub_action_name"`
	Code          string   `json:"code"`
	References    []string `json:"references,omitempty"`
	LineCount     int      `json:"line_count"`
}

// SubActionReport captures compatibility details for a single Streamer.bot sub-action.
type SubActionReport struct {
	Index      int                   `json:"index"`
	SourceName string                `json:"source_name"`
	SourceType string                `json:"source_type"`
	TargetKind string                `json:"target_kind,omitempty"`
	Status     SupportStatus         `json:"status"`
	Note       string                `json:"note,omitempty"`
	CSharp     *ImportedCSharpScript `json:"csharp,omitempty"`
}

// TriggerReport captures compatibility details for a single Streamer.bot trigger or timer.
type TriggerReport struct {
	SourceName    string        `json:"source_name"`
	SourceType    string        `json:"source_type"`
	TargetSummary string        `json:"target_summary,omitempty"`
	Status        SupportStatus `json:"status"`
	Note          string        `json:"note,omitempty"`
}

// MappedActionItem pairs a mapped TownCrier action and its linked commands/triggers/timers with preview diagnostics.
type MappedActionItem struct {
	SourceID         string                 `json:"source_id"`
	Name             string                 `json:"name"`
	Group            string                 `json:"group,omitempty"`
	Action           config.BotActionDef    `json:"action"`
	Commands         []config.BotCommandDef `json:"commands,omitempty"`
	Triggers         []config.BotTriggerDef `json:"triggers,omitempty"`
	Timers           []config.BotTimerDef   `json:"timers,omitempty"`
	Status           SupportStatus          `json:"status"`
	HasCSharp        bool                   `json:"has_csharp,omitempty"`
	SubActionReports []SubActionReport      `json:"sub_action_reports,omitempty"`
	TriggerReports   []TriggerReport        `json:"trigger_reports,omitempty"`
	CSharpScripts    []ImportedCSharpScript `json:"csharp_scripts,omitempty"`
	Notes            []string               `json:"notes,omitempty"`
}

// ImportSummary summarizes compatibility counts across an entire export package.
type ImportSummary struct {
	TotalActions       int `json:"total_actions"`
	SupportedActions   int `json:"supported_actions"`
	PartialActions     int `json:"partial_actions"`
	UnsupportedActions int `json:"unsupported_actions"`
	CSharpActions      int `json:"csharp_actions"`
	TotalCommands      int `json:"total_commands"`
	TotalTriggers      int `json:"total_triggers"`
	TotalTimers        int `json:"total_timers"`
	TotalCSharpScripts int `json:"total_csharp_scripts"`
}

// MappingResult is the complete preview & import output for a decoded Streamer.bot package.
type MappingResult struct {
	Meta               ExportMeta             `json:"meta"`
	Actions            []MappedActionItem     `json:"actions"`
	StandaloneCommands []config.BotCommandDef `json:"standalone_commands,omitempty"`
	StandaloneTimers   []config.BotTimerDef   `json:"standalone_timers,omitempty"`
	Queues             []config.BotQueueDef   `json:"queues,omitempty"`
	Summary            ImportSummary          `json:"summary"`
}

// ImportSelection controls which items from MappingResult are committed into TownCrier's BotAutomationConfig.
type ImportSelection struct {
	SelectedActionIndices     map[int]bool
	IncludeStandaloneCommands bool
	IncludeStandaloneTimers   bool
	EnableImportedCommands    bool
	EnableBotEngine           bool
}

// ApplySummary reports counts and IDs of items added to TownCrier's BotAutomationConfig.
type ApplySummary struct {
	ActionsAdded      int
	CommandsAdded     int
	TriggersAdded     int
	TimersAdded       int
	QueuesAdded       int
	ScriptsAdded      int
	CSharpSkipped     int
	ImportedActionIDs []string
}

var sbTemplateAliases = map[string]string{
	"username":         "user",
	"rawinputescaped":  "rawInput",
	"targetusername":   "targetUser",
	"msgid":            "messageId",
	"bits":             "amount",
	"viewers":          "count",
	"rewardname":       "reward",
	"cumulative":       "months",
	"monthssubscribed": "months",
	"currentscene":     "obs.scene",
}

// NormalizeTemplate rewrites common Streamer.bot %variable% tokens into TownCrier's template token names
// in a single pass so literal percent signs and already-compatible tokens remain intact.
func NormalizeTemplate(in string) string {
	if in == "" || !strings.Contains(in, "%") {
		return in
	}
	var b strings.Builder
	b.Grow(len(in) + 8)
	i := 0
	for i < len(in) {
		if in[i] != '%' {
			b.WriteByte(in[i])
			i++
			continue
		}
		endRel := strings.IndexByte(in[i+1:], '%')
		if endRel < 0 {
			b.WriteString(in[i:])
			break
		}
		tok := in[i+1 : i+1+endRel]
		if mapped, ok := mapSBToken(tok); ok {
			b.WriteByte('%')
			b.WriteString(mapped)
			b.WriteByte('%')
			i = i + 1 + endRel + 1
			continue
		}
		b.WriteByte('%')
		i++
	}
	return b.String()
}

func mapSBToken(token string) (string, bool) {
	clean := strings.TrimSpace(token)
	if clean == "" {
		return "", false
	}
	lower := strings.ToLower(clean)
	if mapped, ok := sbTemplateAliases[lower]; ok {
		return mapped, true
	}
	if strings.HasPrefix(lower, "input") && len(lower) > len("input") {
		if n, err := strconv.Atoi(lower[len("input"):]); err == nil && n >= 0 {
			return fmt.Sprintf("arg%d", n), true
		}
	}
	return "", false
}

// MapPackage translates a decoded Streamer.bot ExportPackage into native TownCrier Bot definitions
// paired with a compatibility report for the Import Preview UI.
func MapPackage(pkg *ExportPackage, opts MapOptions) *MappingResult {
	res := &MappingResult{}
	if pkg == nil {
		return res
	}
	res.Meta = pkg.Meta

	queueNames := make(map[string]string, len(pkg.Data.Queues))
	for _, q := range pkg.Data.Queues {
		qID := strings.TrimSpace(q.ID)
		qName := strings.TrimSpace(q.Name)
		if qName == "" {
			qName = qID
		}
		if qName == "" {
			continue
		}
		if qID != "" {
			queueNames[qID] = qName
		}
		if !strings.EqualFold(qID, "default") && !strings.EqualFold(qID, "concurrent") &&
			!strings.EqualFold(qName, "Default") && !strings.EqualFold(qName, "Concurrent") {
			res.Queues = append(res.Queues, config.BotQueueDef{
				ID:         qID,
				Name:       qName,
				Blocking:   q.Blocking,
				MaxPending: 64,
			})
		}
	}

	cmdByID := make(map[string]SBCommand, len(pkg.Data.Commands))
	for _, cmd := range pkg.Data.Commands {
		if id := strings.TrimSpace(cmd.ID); id != "" {
			cmdByID[id] = cmd
		}
	}
	linkedCmdIDs := make(map[string]bool)

	actionIndexByID := make(map[string]int, len(pkg.Data.Actions))
	actionIndexByName := make(map[string]int, len(pkg.Data.Actions))

	for i, sbAct := range pkg.Data.Actions {
		item := mapSingleAction(i, sbAct, queueNames, cmdByID, linkedCmdIDs, opts)
		res.Actions = append(res.Actions, item)
		if id := strings.TrimSpace(sbAct.ID); id != "" {
			actionIndexByID[id] = i
		}
		if nm := strings.TrimSpace(sbAct.Name); nm != "" {
			actionIndexByName[strings.ToLower(nm)] = i
		}
	}

	// Attach exported Timers referencing actions in this package; keep unlinked ones as standalone.
	for ti, tmr := range pkg.Data.Timers {
		mappedTimer := mapSBTimer(ti, tmr)
		targetIdx := -1
		if id := strings.TrimSpace(tmr.ActionID); id != "" {
			if idx, ok := actionIndexByID[id]; ok {
				targetIdx = idx
			}
		}
		if targetIdx < 0 && strings.TrimSpace(tmr.ActionName) != "" {
			if idx, ok := actionIndexByName[strings.ToLower(strings.TrimSpace(tmr.ActionName))]; ok {
				targetIdx = idx
			}
		}
		if targetIdx >= 0 {
			mappedTimer.ActionID = res.Actions[targetIdx].Action.ID
			res.Actions[targetIdx].Timers = append(res.Actions[targetIdx].Timers, mappedTimer)
			res.Actions[targetIdx].TriggerReports = append(res.Actions[targetIdx].TriggerReports, TriggerReport{
				SourceName:    mappedTimer.Name,
				SourceType:    "Core.Timer",
				TargetSummary: fmt.Sprintf("Timer every %ds", mappedTimer.IntervalSeconds),
				Status:        StatusSupported,
			})
		} else {
			res.StandaloneTimers = append(res.StandaloneTimers, mappedTimer)
		}
	}

	// Any command not referenced by a trigger inside an action may still carry an actionId in Raw or stay standalone.
	for ci, cmd := range pkg.Data.Commands {
		if linkedCmdIDs[strings.TrimSpace(cmd.ID)] {
			continue
		}
		mappedCmd, ok := mapSBCommand(ci, cmd, "")
		if !ok {
			continue
		}
		targetActionID := rawString(cmd.Raw, "actionId", "action_id")
		if idx, exists := actionIndexByID[targetActionID]; targetActionID != "" && exists {
			mappedCmd.ActionID = res.Actions[idx].Action.ID
			res.Actions[idx].Commands = append(res.Actions[idx].Commands, mappedCmd)
			res.Actions[idx].TriggerReports = append(res.Actions[idx].TriggerReports, TriggerReport{
				SourceName:    mappedCmd.Name,
				SourceType:    "Command",
				TargetSummary: "Command " + mappedCmd.Trigger,
				Status:        StatusSupported,
			})
		} else {
			res.StandaloneCommands = append(res.StandaloneCommands, mappedCmd)
		}
	}

	// Compute summary rollups after timers and commands are attached.
	for i := range res.Actions {
		finalizeActionStatus(&res.Actions[i])
		res.Summary.TotalActions++
		switch res.Actions[i].Status {
		case StatusSupported:
			res.Summary.SupportedActions++
		case StatusPartial:
			res.Summary.PartialActions++
		case StatusCSharp:
			res.Summary.CSharpActions++
		default:
			res.Summary.UnsupportedActions++
		}
		res.Summary.TotalCommands += len(res.Actions[i].Commands)
		res.Summary.TotalTriggers += len(res.Actions[i].Triggers)
		res.Summary.TotalTimers += len(res.Actions[i].Timers)
		res.Summary.TotalCSharpScripts += len(res.Actions[i].CSharpScripts)
	}
	res.Summary.TotalCommands += len(res.StandaloneCommands)
	res.Summary.TotalTimers += len(res.StandaloneTimers)
	return res
}

func mapSingleAction(
	actionIdx int,
	sbAct SBAction,
	queueNames map[string]string,
	cmdByID map[string]SBCommand,
	linkedCmdIDs map[string]bool,
	opts MapOptions,
) MappedActionItem {
	actID := strings.TrimSpace(sbAct.ID)
	if actID == "" {
		actID = fmt.Sprintf("sb-action-%d", actionIdx+1)
	}
	actName := strings.TrimSpace(sbAct.Name)
	if actName == "" {
		actName = fmt.Sprintf("Imported Action %d", actionIdx+1)
	}

	queueID := "default"
	if sbAct.Concurrent {
		queueID = "concurrent"
	} else if q := strings.TrimSpace(sbAct.QueueID); q != "" {
		if qName, ok := queueNames[q]; ok && strings.EqualFold(qName, "Concurrent") {
			queueID = "concurrent"
		} else if strings.EqualFold(q, "concurrent") {
			queueID = "concurrent"
		}
	} else if strings.EqualFold(strings.TrimSpace(sbAct.Queue), "Concurrent") {
		queueID = "concurrent"
	}

	item := MappedActionItem{
		SourceID: actID,
		Name:     actName,
		Group:    strings.TrimSpace(sbAct.Group),
		Action: config.BotActionDef{
			ID:      actID,
			Name:    actName,
			Group:   strings.TrimSpace(sbAct.Group),
			Enabled: sbAct.IsEnabled(),
			QueueID: queueID,
		},
	}

	var subNotes []string
	var nextIdx int
	mappedSubs, subReps, csScripts, subNotes := flattenAndMapSubActions(sbAct.SubActions, actID, actName, "", opts, &nextIdx)
	item.Action.SubActions = mappedSubs
	item.SubActionReports = subReps
	if len(csScripts) > 0 {
		item.HasCSharp = true
		item.CSharpScripts = append(item.CSharpScripts, csScripts...)
	}
	item.Notes = append(item.Notes, subNotes...)

	for ti, tr := range sbAct.Triggers {
		resTr := mapTrigger(ti, actID, tr, cmdByID, linkedCmdIDs)
		item.TriggerReports = append(item.TriggerReports, resTr.report)
		if resTr.cmd != nil {
			item.Commands = append(item.Commands, *resTr.cmd)
		}
		if resTr.trigger != nil {
			item.Triggers = append(item.Triggers, *resTr.trigger)
		}
		if resTr.timer != nil {
			item.Timers = append(item.Timers, *resTr.timer)
		}
		if resTr.report.Note != "" && resTr.report.Status != StatusSupported {
			item.Notes = append(item.Notes, resTr.report.Note)
		}
	}

	return item
}

func finalizeActionStatus(item *MappedActionItem) {
	if item == nil {
		return
	}
	var supported, partial, unsupported, csharp int
	for _, r := range item.SubActionReports {
		switch r.Status {
		case StatusSupported:
			supported++
		case StatusPartial:
			partial++
		case StatusCSharp:
			csharp++
			item.HasCSharp = true
		default:
			unsupported++
		}
	}
	for _, r := range item.TriggerReports {
		switch r.Status {
		case StatusSupported:
			supported++
		case StatusPartial:
			partial++
		case StatusCSharp:
			csharp++
			item.HasCSharp = true
		default:
			unsupported++
		}
	}
	total := supported + partial + unsupported + csharp
	switch {
	case total == 0:
		item.Status = StatusSupported
	case csharp > 0 && supported == 0 && partial == 0 && unsupported == 0:
		item.Status = StatusCSharp
	case unsupported > 0 && supported == 0 && partial == 0 && csharp == 0:
		item.Status = StatusUnsupported
	case partial == 0 && unsupported == 0 && csharp == 0:
		item.Status = StatusSupported
	default:
		item.Status = StatusPartial
	}
}

func flattenAndMapSubActions(
	subs []SBSubAction,
	actID, actName, groupPrefix string,
	opts MapOptions,
	nextIdx *int,
) (
	mapped []config.BotSubActionDef,
	reports []SubActionReport,
	csScripts []ImportedCSharpScript,
	notes []string,
) {
	for _, sa := range subs {
		srcType := normalizeSBIdent(sa.Type.String())
		if isGroupContainerSubAction(srcType, sa) {
			grpName := strings.TrimSpace(sa.Name)
			nextPrefix := groupPrefix
			if grpName != "" {
				if nextPrefix != "" {
					nextPrefix += " / " + grpName
				} else {
					nextPrefix = grpName
				}
			}
			if isRandom, ok := rawBool(sa.Raw, "random"); ok && isRandom {
				notes = append(notes, fmt.Sprintf("Group %q uses random selection; flattened sequentially", grpName))
			}
			cMapped, cReps, cScripts, cNotes := flattenAndMapSubActions(sa.SubActions, actID, actName, nextPrefix, opts, nextIdx)
			mapped = append(mapped, cMapped...)
			reports = append(reports, cReps...)
			csScripts = append(csScripts, cScripts...)
			notes = append(notes, cNotes...)
			continue
		}

		stepIdx := *nextIdx
		*nextIdx++
		mappedSA, rep, nestedCS := mapSubActionWithNested(stepIdx, actID, actName, groupPrefix, sa, opts)
		reports = append(reports, rep)
		if rep.CSharp != nil {
			csScripts = append(csScripts, *rep.CSharp)
		}
		if len(nestedCS) > 0 {
			csScripts = append(csScripts, nestedCS...)
		}
		if mappedSA != nil {
			mapped = append(mapped, *mappedSA)
		}
		if rep.Note != "" && rep.Status != StatusSupported {
			notes = append(notes, rep.Note)
		}
	}
	return mapped, reports, csScripts, notes
}

func isGroupContainerSubAction(normType string, sa SBSubAction) bool {
	if sa.Type.HasInt && sa.Type.Int == 99900 {
		return true
	}
	return matchesAnySubType(normType, "core.group", "subactiongroup", "group")
}

func mapSubActionWithNested(idx int, actID, actName, groupPrefix string, sa SBSubAction, opts MapOptions) (*config.BotSubActionDef, SubActionReport, []ImportedCSharpScript) {
	srcType := normalizeSBIdent(sa.Type.String())
	srcName := strings.TrimSpace(sa.Name)
	if srcName == "" {
		srcName = friendlySBStepName(sa, srcType)
	}
	if srcName == "" {
		srcName = sa.Type.String()
	}
	if srcName == "" {
		srcName = fmt.Sprintf("Step %d", idx+1)
	}
	if groupPrefix != "" {
		srcName = groupPrefix + " → " + srcName
	}
	saID := strings.TrimSpace(sa.ID)
	if saID == "" {
		saID = fmt.Sprintf("%s-sa-%d", actID, idx+1)
	}
	base := config.BotSubActionDef{
		ID:      saID,
		Enabled: sa.IsEnabled(),
	}

	rep := SubActionReport{
		Index:      idx,
		SourceName: srcName,
		SourceType: sa.Type.String(),
	}

	// 1. Detect Execute C# Method (99998) and Execute C# Code (99999) sub-actions first.
	if isCSharpMethodSubAction(srcType, sa) {
		method := strings.TrimSpace(rawString(sa.Raw, "method", "methodName"))
		execCodeID := strings.TrimSpace(rawString(sa.Raw, "executeCodeId", "codeId"))
		scriptID := execCodeID
		if scriptID == "" {
			scriptID = saID
		}
		subName := srcName
		if method != "" {
			subName = "Execute C# Method: " + method
		}
		cs := &ImportedCSharpScript{
			ID:            scriptID,
			ActionID:      actID,
			ActionName:    actName,
			SubActionName: subName,
		}
		rep.CSharp = cs
		rep.Status = StatusCSharp
		if pluginUUID := strings.TrimSpace(opts.CSharpPluginUUID); pluginUUID != "" {
			base.Kind = "plugin_action"
			base.PluginUUID = pluginUUID
			base.PluginActionID = "run_csharp_method"
			base.Params = map[string]string{
				"script_id": scriptID,
				"method":    method,
			}
			rep.TargetKind = "plugin_action"
			rep.Status = StatusSupported
			rep.Note = fmt.Sprintf("Execute C# Method %s() bound to C# sidecar plugin", method)
			return &base, rep, nil
		}
		rep.TargetKind = "csharp"
		if method != "" {
			rep.Note = fmt.Sprintf("Execute C# Method %s() — requires the optional C# Sidecar (Part 4c) or manual port", method)
		} else {
			rep.Note = "Execute C# Method — requires the optional C# Sidecar (Part 4c) or manual port"
		}
		return nil, rep, nil
	}

	if isCSharpSubAction(srcType, sa) {
		code := rawString(sa.Raw, "code", "source", "script")
		if strings.TrimSpace(code) == "" {
			if b64 := strings.TrimSpace(rawString(sa.Raw, "byteCode", "bytecode")); b64 != "" {
				if decoded, decErr := decodeBase64Flexible(stripWhitespace([]byte(b64))); decErr == nil {
					code = string(decoded)
				}
			}
		}
		refs := rawStringSlice(sa.Raw, "references", "assemblies")
		lines := countCodeLines(code)
		scriptID := saID
		cs := &ImportedCSharpScript{
			ID:            scriptID,
			ActionID:      actID,
			ActionName:    actName,
			SubActionName: srcName,
			Code:          code,
			References:    refs,
			LineCount:     lines,
		}
		rep.CSharp = cs
		rep.Status = StatusCSharp
		if pluginUUID := strings.TrimSpace(opts.CSharpPluginUUID); pluginUUID != "" {
			base.Kind = "plugin_action"
			base.PluginUUID = pluginUUID
			base.PluginActionID = "run_csharp_script"
			base.Params = map[string]string{
				"script_id":   scriptID,
				"script_name": srcName,
			}
			rep.TargetKind = "plugin_action"
			rep.Status = StatusSupported
			rep.Note = fmt.Sprintf("Execute C# Code (%d lines) bound to C# sidecar plugin", lines)
			return &base, rep, nil
		}
		rep.TargetKind = "csharp"
		rep.Note = fmt.Sprintf("Execute C# Code (%d lines) — requires the optional C# Sidecar (Part 4c) or manual port", lines)
		return nil, rep, nil
	}

	// 2. Match known Streamer.bot sub-action types (numeric 1.0.x IDs, string names, and field patterns).
	switch {
	case matchesAnySubType(srcType,
		"twitch.chat.sendmessage", "twitch.chat.sendannouncement",
		"youtube.chat.sendmessage", "kick.chat.sendmessage",
		"core.chat.sendmessage", "sendmessage", "sendchat", "chat.sendmessage") ||
		(srcType == "" && rawString(sa.Raw, "message") != "" && rawString(sa.Raw, "voice", "voiceAlias") == ""):
		plat := detectPlatformFromType(srcType, sa.Raw)
		text := NormalizeTemplate(rawString(sa.Raw, "message", "text"))
		asAnnouncement := strings.Contains(srcType, "announcement")
		if b, ok := rawBool(sa.Raw, "asAnnouncement", "announcement"); ok {
			asAnnouncement = b
		}
		sendAs := ""
		if useBot, ok := rawBool(sa.Raw, "useBot", "bot"); ok {
			if useBot {
				sendAs = "bot"
			} else {
				sendAs = "broadcaster"
			}
		}
		base.Kind = "send_chat"
		base.Platform = plat
		base.Channel = NormalizeTemplate(rawString(sa.Raw, "channel"))
		base.Text = text
		base.AsAnnouncement = asAnnouncement
		base.SendAs = sendAs
		rep.TargetKind = "send_chat"
		rep.Status = StatusSupported
		return &base, rep, nil

	case matchesAnySubType(srcType,
		"speakerbot.speak", "core.tts", "core.tts.speak", "tts.speak", "speak", "texttospeech"):
		base.Kind = "speak_tts"
		base.Text = NormalizeTemplate(rawString(sa.Raw, "message", "text", "speak", "tts"))
		base.VoiceID = rawString(sa.Raw, "voiceId", "voiceAlias", "voice")
		if spd, ok := rawFloat(sa.Raw, "speed", "rate"); ok && spd > 0 {
			base.Speed = float32(spd)
		}
		rep.TargetKind = "speak_tts"
		rep.Status = StatusSupported
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.sounds.playsound", "playsound", "sound.play", "core.sounds.playsoundfromfolder"):
		base.Kind = "play_sound"
		base.SoundPath = rawString(sa.Raw, "soundFile", "fileName", "path", "file", "folder")
		rep.TargetKind = "play_sound"
		if strings.Contains(srcType, "folder") {
			rep.Status = StatusPartial
			rep.Note = srcName + ": Play Sound From Folder mapped to Play Sound; select a specific audio file"
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.delay", "delay", "wait"):
		ms, isRandom := resolveDelayMs(sa.Raw)
		base.Kind = "delay"
		base.DelayMs = ms
		rep.TargetKind = "delay"
		if isRandom {
			rep.Status = StatusPartial
			rep.Note = fmt.Sprintf("%s: random delay mapped to fixed %d ms", srcName, ms)
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 123) ||
		matchesAnySubType(srcType,
			"core.arguments.setargument", "setargument",
			"core.globals.globalset", "globalset", "setglobal",
			"core.globals.userglobalset", "userglobalset", "setuserglobal"):
		mapped, outRep := mapSetVarSubAction(base, rep, srcType, srcName, sa.Raw)
		return mapped, outRep, nil

	case matchesAnySubType(srcType,
		"core.globals.globalincrement", "globalincrement",
		"core.globals.userglobalincrement", "userglobalincrement"):
		scope := "global_persistent"
		if strings.Contains(srcType, "user") {
			scope = "user_persistent"
		} else if persisted, ok := rawBool(sa.Raw, "persisted", "persistent"); ok && !persisted {
			scope = "global_ephemeral"
		}
		delta := 1.0
		if d, ok := rawFloat(sa.Raw, "value", "delta", "increment", "amount"); ok && d != 0 {
			delta = d
		}
		base.Kind = "inc_var"
		base.Scope = scope
		base.Key = NormalizeTemplate(rawString(sa.Raw, "variableName", "name", "key", "varName"))
		base.Delta = delta
		rep.TargetKind = "inc_var"
		rep.Status = StatusSupported
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.arguments.regexmatch", "core.arguments.regexreplace", "regexmatch", "regexreplace"):
		mode := "regex_extract"
		if strings.Contains(srcType, "replace") {
			mode = "regex_replace"
		}
		base.Kind = "set_var"
		base.Scope = "arg"
		base.Key = NormalizeTemplate(rawString(sa.Raw, "destinationVariable", "outputVariable", "variableName", "key"))
		base.Value = NormalizeTemplate(rawString(sa.Raw, "source", "input", "value"))
		base.ValueMode = mode
		base.RegexPattern = rawString(sa.Raw, "pattern", "regex")
		base.RegexOutput = NormalizeTemplate(rawString(sa.Raw, "replacement", "output", "replace"))
		rep.TargetKind = "set_var"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 120) ||
		matchesAnySubType(srcType, "core.logic.ifelse", "ifelse", "logic.ifelse", "logicifelse"):
		return mapIfElseSubAction(base, rep, actID, actName, sa, opts)

	case (sa.Type.HasInt && sa.Type.Int == 124) ||
		matchesAnySubType(srcType, "core.logic.break", "break", "logic.break"):
		base.Kind = "break"
		rep.TargetKind = "break"
		rep.Status = StatusSupported
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.actions.runaction", "runaction"):
		target := rawString(sa.Raw, "actionId", "targetActionId", "actionName")
		base.Kind = "run_action"
		base.TargetActionID = target
		rep.TargetKind = "run_action"
		if target == "" {
			rep.Status = StatusPartial
			rep.Note = srcName + ": Run Action missing target action ID"
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.network.fetchurl", "fetchurl", "httprequest", "core.network.httprequest"):
		method := strings.ToUpper(strings.TrimSpace(rawString(sa.Raw, "method")))
		if method == "" {
			method = "GET"
		}
		base.Kind = "http_request"
		base.Method = method
		base.URL = NormalizeTemplate(rawString(sa.Raw, "url", "uri"))
		base.Body = NormalizeTemplate(rawString(sa.Raw, "body", "content", "payload"))
		base.Headers = rawStringMap(sa.Raw, "headers")
		base.SaveVar = rawString(sa.Raw, "variableName", "parseVar", "saveVar")
		rep.TargetKind = "http_request"
		rep.Status = StatusSupported
		return &base, rep, nil

	case strings.HasPrefix(srcType, "obs.") || strings.Contains(srcType, ".obs."):
		mapped, outRep := mapOBSSubAction(base, rep, srcType, srcName, sa.Raw)
		return mapped, outRep, nil

	case matchesAnySubType(srcType,
		"twitch.moderation.timeoutuser", "twitch.moderation.banuser",
		"twitch.moderation.unbanuser", "twitch.moderation.deletemessage",
		"moderation.timeout", "moderation.ban", "moderation.unban", "moderation.delete"):
		mapped, outRep := mapModerateSubAction(base, rep, srcType, sa.Raw)
		return mapped, outRep, nil

	case (sa.Type.HasInt && sa.Type.Int == 21) ||
		matchesAnySubType(srcType, "twitch.user.addbroadcasterinfo", "addbroadcasterinfo", "getbroadcasterinfo"):
		base.Kind = "platform_action"
		base.Platform = "twitch"
		base.Operation = "broadcaster_info"
		rep.TargetKind = "platform_action"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 50) ||
		matchesAnySubType(srcType, "twitch.user.addtargetinfo", "addtargetinfo", "getuserinfo"):
		base.Kind = "platform_action"
		base.Platform = "twitch"
		base.Operation = "lookup_user"
		base.Target = NormalizeTemplate(rawString(sa.Raw, "userLogin", "userName", "target", "input"))
		rep.TargetKind = "platform_action"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 51) ||
		matchesAnySubType(srcType, "twitch.user.getfollowage", "twitch.user.getfollowageinfo", "getfollowage", "getfollowageinfo", "followage"):
		base.Kind = "platform_action"
		base.Platform = "twitch"
		base.Operation = "follow_age"
		base.Target = NormalizeTemplate(rawString(sa.Raw, "userLogin", "userName", "target", "input"))
		rep.TargetKind = "platform_action"
		rep.Status = StatusSupported
		return &base, rep, nil

	case matchesAnySubType(srcType,
		"twitch.user.sendshoutout", "twitch.channel.createclip",
		"twitch.channel.createstreammarker", "twitch.channel.settitle",
		"twitch.channel.setcategory", "twitch.channel.setgame"):
		mapped, outRep := mapPlatformActionSubAction(base, rep, srcType, sa.Raw)
		return mapped, outRep, nil

	case matchesAnySubType(srcType, "twitch.rewards.updateredemptionstatus", "updateredemptionstatus"):
		status := strings.ToUpper(strings.TrimSpace(rawString(sa.Raw, "status", "redemptionStatus")))
		if strings.Contains(status, "CANCEL") || strings.Contains(status, "REFUND") {
			status = "CANCELED"
		} else {
			status = "FULFILLED"
		}
		base.Kind = "redemption_status"
		base.Platform = "twitch"
		base.RedemptionStatus = status
		base.RewardID = NormalizeTemplate(rawString(sa.Raw, "rewardId"))
		base.RedemptionID = NormalizeTemplate(rawString(sa.Raw, "redemptionId"))
		rep.TargetKind = "redemption_status"
		rep.Status = StatusSupported
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.websocket.broadcast", "websocketbroadcast", "websocket.broadcast", "customevent"):
		base.Kind = "overlay_broadcast"
		base.EventName = rawString(sa.Raw, "eventName", "event", "name")
		if base.EventName == "" {
			base.EventName = "streamerbot_broadcast"
		}
		base.Payload = NormalizeTemplate(rawString(sa.Raw, "data", "payload", "json", "message"))
		rep.TargetKind = "overlay_broadcast"
		rep.Status = StatusSupported
		return &base, rep, nil

	default:
		rep.Status = StatusUnsupported
		typeLabel := sa.Type.String()
		if typeLabel == "" {
			typeLabel = "unknown"
		}
		rep.Note = fmt.Sprintf("%s (%s): no native TownCrier equivalent", srcName, typeLabel)
		return nil, rep, nil
	}
}

func mapSetVarSubAction(base config.BotSubActionDef, rep SubActionReport, srcType, srcName string, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	scope := "arg"
	switch {
	case strings.Contains(srcType, "userglobal") || strings.Contains(srcType, "user"):
		scope = "user_persistent"
	case strings.Contains(srcType, "global"):
		scope = "global_persistent"
		if persisted, ok := rawBool(raw, "persisted", "persistent"); ok && !persisted {
			scope = "global_ephemeral"
		}
	}
	key := NormalizeTemplate(rawString(raw, "variableName", "name", "key", "varName"))
	val := NormalizeTemplate(rawString(raw, "value", "val"))
	del, _ := rawBool(raw, "delete", "unset")

	base.Kind = "set_var"
	base.Scope = scope
	base.Key = key
	base.Value = val
	base.Delete = del
	rep.TargetKind = "set_var"
	if key == "" {
		rep.Status = StatusPartial
		rep.Note = srcName + ": missing variable name"
	} else {
		rep.Status = StatusSupported
	}
	return &base, rep
}

func friendlySBStepName(sa SBSubAction, normType string) string {
	switch {
	case (sa.Type.HasInt && sa.Type.Int == 21) || matchesAnySubType(normType, "twitch.user.addbroadcasterinfo", "addbroadcasterinfo", "getbroadcasterinfo"):
		return "Twitch: Get Broadcaster Info"
	case (sa.Type.HasInt && sa.Type.Int == 50) || matchesAnySubType(normType, "twitch.user.addtargetinfo", "addtargetinfo", "getuserinfo"):
		return "Twitch: Add Target Info"
	case (sa.Type.HasInt && sa.Type.Int == 51) || matchesAnySubType(normType, "twitch.user.getfollowage", "twitch.user.getfollowageinfo", "getfollowage", "getfollowageinfo", "followage"):
		return "Twitch: Get Follow Age"
	case (sa.Type.HasInt && sa.Type.Int == 123) || matchesAnySubType(normType, "core.arguments.setargument", "setargument"):
		if k := strings.TrimSpace(rawString(sa.Raw, "variableName", "name", "key", "varName")); k != "" {
			return "Set Argument (" + k + ")"
		}
		return "Set Argument"
	case (sa.Type.HasInt && sa.Type.Int == 124) || matchesAnySubType(normType, "core.logic.break", "break", "logic.break"):
		return "Break"
	case (sa.Type.HasInt && sa.Type.Int == 120) || matchesAnySubType(normType, "core.logic.ifelse", "ifelse", "logic.ifelse", "logicifelse"):
		lhs := NormalizeTemplate(rawString(sa.Raw, "input", "lhs", "variableName", "variable", "left"))
		rhs := NormalizeTemplate(rawString(sa.Raw, "value", "rhs", "compareValue", "right"))
		op := mapSBOperator(rawString(sa.Raw, "operation", "operator", "condition"))
		if lhs != "" || rhs != "" {
			return fmt.Sprintf("If / Else (%s %s %s)", lhs, op, rhs)
		}
		return "If / Else"
	case isCSharpMethodSubAction(normType, sa):
		if m := strings.TrimSpace(rawString(sa.Raw, "method", "methodName")); m != "" {
			return fmt.Sprintf("Execute C# Method (%s)", m)
		}
		return "Execute C# Method"
	case isCSharpSubAction(normType, sa):
		return "Execute C# Code"
	default:
		return ""
	}
}

func mapIfElseSubAction(base config.BotSubActionDef, rep SubActionReport, actID, actName string, sa SBSubAction, opts MapOptions) (*config.BotSubActionDef, SubActionReport, []ImportedCSharpScript) {
	lhs := NormalizeTemplate(rawString(sa.Raw, "input", "lhs", "variableName", "variable", "left"))
	if lhs != "" && !strings.Contains(lhs, "%") {
		lhs = "%" + lhs + "%"
	}
	rhs := NormalizeTemplate(rawString(sa.Raw, "value", "rhs", "compareValue", "right"))
	op := mapSBOperator(rawString(sa.Raw, "operation", "operator", "condition"))
	if op == "regex" || op == "not_regex" {
		rhs = strings.ReplaceAll(rhs, "(?I)", "(?i)")
	}
	ci := true
	if caseSensitive, ok := rawBool(sa.Raw, "caseSensitive"); ok {
		ci = !caseSensitive
	}

	base.Kind = "if_else"
	base.LHS = lhs
	base.Operator = op
	base.RHS = rhs
	base.CaseInsensitive = &ci

	var childNotes []string
	var nestedCS []ImportedCSharpScript
	worst := StatusSupported

	var hasBranchContainers bool
	for _, child := range sa.SubActions {
		if child.Type.HasInt && (child.Type.Int == 99901 || child.Type.Int == 99902) {
			hasBranchContainers = true
			break
		}
	}

	applyBranch := func(children []SBSubAction, branchPrefix string) []config.BotSubActionDef {
		var branchIdx int
		cMapped, cReps, cScripts, cNotes := flattenAndMapSubActions(children, actID, actName, branchPrefix, opts, &branchIdx)
		nestedCS = append(nestedCS, cScripts...)
		for _, cr := range cReps {
			if cr.Status != StatusSupported {
				worst = StatusPartial
			}
		}
		childNotes = append(childNotes, cNotes...)
		return cMapped
	}

	if hasBranchContainers {
		for _, child := range sa.SubActions {
			switch {
			case child.Type.HasInt && child.Type.Int == 99901:
				base.ThenSubActions = append(base.ThenSubActions, applyBranch(child.SubActions, "Then")...)
			case child.Type.HasInt && child.Type.Int == 99902:
				base.ElseSubActions = append(base.ElseSubActions, applyBranch(child.SubActions, "Else")...)
			default:
				base.ThenSubActions = append(base.ThenSubActions, applyBranch([]SBSubAction{child}, "Then")...)
			}
		}
	} else if len(sa.SubActions) > 0 {
		base.ThenSubActions = append(base.ThenSubActions, applyBranch(sa.SubActions, "")...)
	}

	// Streamer.bot also supports trueActionId / falseActionId references on If/Else sub-actions.
	if trueAct := rawString(sa.Raw, "trueActionId", "doActionId"); trueAct != "" {
		base.ThenSubActions = append(base.ThenSubActions, config.BotSubActionDef{
			ID:             base.ID + "-then-run",
			Kind:           "run_action",
			Enabled:        true,
			TargetActionID: trueAct,
		})
	}
	if falseAct := rawString(sa.Raw, "falseActionId", "elseActionId"); falseAct != "" {
		base.ElseSubActions = append(base.ElseSubActions, config.BotSubActionDef{
			ID:             base.ID + "-else-run",
			Kind:           "run_action",
			Enabled:        true,
			TargetActionID: falseAct,
		})
	}

	rep.TargetKind = "if_else"
	rep.Status = worst
	if len(childNotes) > 0 {
		rep.Note = strings.Join(childNotes, "; ")
	}
	return &base, rep, nestedCS
}

func mapSBOperator(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "neq", "notequals", "not_equals", "!=":
		return "neq"
	case "2", "contains":
		return "contains"
	case "3", "regex", "regexmatch", "matches_regex":
		return "regex"
	case "notregex", "not_regex", "does_not_match_regex":
		return "not_regex"
	case "gt", "greaterthan", ">", "5":
		return "gt"
	case "gte", "greaterthanorequal", ">=":
		return "gte"
	case "lt", "lessthan", "<", "4":
		return "lt"
	case "lte", "lessthanorequal", "<=":
		return "lte"
	case "6", "empty", "isempty":
		return "empty"
	case "7", "8", "notempty", "not_empty", "isnotempty":
		return "not_empty"
	default:
		return "eq"
	}
}

func mapOBSSubAction(base config.BotSubActionDef, rep SubActionReport, srcType, srcName string, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "obs"
	rep.TargetKind = "obs"
	scene := NormalizeTemplate(rawString(raw, "sceneName", "scene"))
	source := NormalizeTemplate(rawString(raw, "sourceName", "source"))
	filter := NormalizeTemplate(rawString(raw, "filterName", "filter"))
	input := NormalizeTemplate(rawString(raw, "inputName", "input", "sourceName", "source"))

	switch {
	case strings.Contains(srcType, "setactivescene") || strings.Contains(srcType, "setscene"):
		base.OBSOperation = "set_scene"
		base.OBSScene = scene
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "previousscene"):
		base.OBSOperation = "previous_scene"
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "sourcevisibility") || strings.Contains(srcType, "sceneitemenabled"):
		base.OBSOperation = "set_source_visible"
		base.OBSScene = scene
		base.OBSSource = source
		base.OBSMode, base.OBSVisible = resolveOBSTriStateMode(raw, "state", "visible", "show", "hide", "toggle")
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "filter"):
		base.OBSOperation = "set_filter_enabled"
		base.OBSScene = scene
		base.OBSSource = source
		base.OBSFilter = filter
		mode, en := resolveOBSTriStateMode(raw, "state", "enabled", "enable", "disable", "toggle")
		if mode == "" {
			if en {
				mode = "enable"
			} else {
				mode = "disable"
			}
		}
		base.OBSMode = mode
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "mute"):
		base.OBSOperation = "set_mute"
		base.OBSInput = input
		mode, muted := resolveOBSTriStateMode(raw, "state", "muted", "mute", "unmute", "toggle")
		base.OBSMode = mode
		base.OBSMuted = muted
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "volume"):
		base.OBSOperation = "set_volume"
		base.OBSInput = input
		if v, ok := rawFloat(raw, "volume", "volumePct", "percent"); ok {
			base.OBSVolumePct = v
		}
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "gditext") || strings.Contains(srcType, "freetypetext") || strings.Contains(srcType, "settext"):
		base.OBSOperation = "set_text"
		base.OBSInput = input
		base.Text = NormalizeTemplate(rawString(raw, "text", "message"))
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "mediacontrol"):
		base.OBSOperation = "media_action"
		base.OBSInput = input
		m := strings.ToLower(rawString(raw, "action", "mediaAction", "state"))
		switch {
		case strings.Contains(m, "pause"):
			base.OBSMode = "pause"
		case strings.Contains(m, "restart"):
			base.OBSMode = "restart"
		case strings.Contains(m, "stop"):
			base.OBSMode = "stop"
		default:
			base.OBSMode = "play"
		}
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "refreshbrowser"):
		base.OBSOperation = "refresh_browser"
		base.OBSInput = input
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "togglerecord") || strings.Contains(srcType, "record"):
		base.OBSOperation = "toggle_record"
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "togglestream") || strings.Contains(srcType, "stream"):
		base.OBSOperation = "toggle_stream"
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "replay"):
		base.OBSOperation = "save_replay"
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "raw") || strings.Contains(srcType, "custom"):
		base.OBSOperation = "custom_request"
		base.OBSRequestType = rawString(raw, "requestType", "request")
		base.OBSRequestData = NormalizeTemplate(rawString(raw, "requestData", "data", "payload"))
		rep.Status = StatusSupported
		return &base, rep
	default:
		rep.TargetKind = ""
		rep.Status = StatusUnsupported
		rep.Note = fmt.Sprintf("%s (%s): unsupported OBS operation", srcName, rep.SourceType)
		return nil, rep
	}
}

func resolveOBSTriStateMode(raw map[string]any, stateKey, boolKey, onWord, offWord, toggleWord string) (string, bool) {
	if s := strings.ToLower(strings.TrimSpace(rawString(raw, stateKey, "mode"))); s != "" {
		switch s {
		case "0", "false", offWord:
			return offWord, false
		case "1", "true", onWord:
			return onWord, true
		case "2", toggleWord:
			return toggleWord, false
		}
	}
	if b, ok := rawBool(raw, boolKey); ok {
		if b {
			return onWord, true
		}
		return offWord, false
	}
	return toggleWord, false
}

func mapModerateSubAction(base config.BotSubActionDef, rep SubActionReport, srcType string, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "moderate"
	base.Platform = detectPlatformFromType(srcType, raw)
	base.Target = NormalizeTemplate(rawString(raw, "userName", "user", "target", "messageId"))
	base.Reason = NormalizeTemplate(rawString(raw, "reason"))
	if dur, ok := rawInt(raw, "duration", "durationSeconds"); ok && dur > 0 {
		base.DurationSeconds = dur
	}
	switch {
	case strings.Contains(srcType, "timeout"):
		base.Operation = "timeout"
		if base.DurationSeconds <= 0 {
			base.DurationSeconds = 600
		}
	case strings.Contains(srcType, "unban"):
		base.Operation = "unban"
	case strings.Contains(srcType, "ban"):
		base.Operation = "ban"
	default:
		base.Operation = "delete"
	}
	rep.TargetKind = "moderate"
	rep.Status = StatusSupported
	return &base, rep
}

func mapPlatformActionSubAction(base config.BotSubActionDef, rep SubActionReport, srcType string, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "platform_action"
	base.Platform = "twitch"
	switch {
	case strings.Contains(srcType, "shoutout"):
		base.Operation = "shoutout"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
	case strings.Contains(srcType, "clip"):
		base.Operation = "create_clip"
	case strings.Contains(srcType, "marker"):
		base.Operation = "stream_marker"
		base.Text = NormalizeTemplate(rawString(raw, "description", "text", "message"))
	default:
		base.Operation = "update_channel_info"
		base.Text = NormalizeTemplate(rawString(raw, "title", "streamTitle", "text"))
		base.ChannelCategory = NormalizeTemplate(rawString(raw, "category", "game", "gameName"))
	}
	rep.TargetKind = "platform_action"
	rep.Status = StatusSupported
	return &base, rep
}

type mappedTriggerResult struct {
	cmd     *config.BotCommandDef
	trigger *config.BotTriggerDef
	timer   *config.BotTimerDef
	report  TriggerReport
}

func mapTrigger(
	idx int,
	actID string,
	tr SBTrigger,
	cmdByID map[string]SBCommand,
	linkedCmdIDs map[string]bool,
) mappedTriggerResult {
	srcType := normalizeSBIdent(tr.Type.String())
	srcName := strings.TrimSpace(tr.Name)
	if srcName == "" {
		srcName = tr.Type.String()
	}
	if srcName == "" {
		srcName = fmt.Sprintf("Trigger %d", idx+1)
	}

	// Command trigger referencing an exported commandId.
	if cmdID := strings.TrimSpace(tr.CommandID); cmdID != "" {
		if sbCmd, ok := cmdByID[cmdID]; ok {
			linkedCmdIDs[cmdID] = true
			if mappedCmd, valid := mapSBCommand(idx, sbCmd, actID); valid {
				displayName := strings.TrimSpace(tr.Name)
				if displayName == "" {
					displayName = mappedCmd.Name
					if displayName == "" {
						displayName = mappedCmd.Trigger
					}
				}
				return mappedTriggerResult{
					cmd: &mappedCmd,
					report: TriggerReport{
						SourceName:    displayName,
						SourceType:    tr.Type.String(),
						TargetSummary: "Command " + mappedCmd.Trigger,
						Status:        StatusSupported,
					},
				}
			}
		}
		return mappedTriggerResult{
			report: TriggerReport{
				SourceName: srcName,
				SourceType: tr.Type.String(),
				Status:     StatusPartial,
				Note:       fmt.Sprintf("Trigger %q references missing command ID %q", srcName, cmdID),
			},
		}
	}

	// Timed Action trigger inline on an action.
	if matchesAnySubType(srcType, "core.timedaction", "core.timer", "timedaction", "timer") {
		interval := 300
		if sec, ok := rawInt(tr.Raw, "interval", "seconds", "intervalSeconds"); ok && sec > 0 {
			interval = sec
		}
		lines, _ := rawInt(tr.Raw, "lines", "minLines", "minChatLines")
		liveOnly, _ := rawBool(tr.Raw, "liveOnly", "onlineOnly")
		tmr := config.BotTimerDef{
			ID:              fmt.Sprintf("%s-tmr-%d", actID, idx+1),
			Name:            srcName,
			Enabled:         tr.IsEnabled(),
			IntervalSeconds: interval,
			LiveOnly:        liveOnly,
			MinChatLines:    lines,
			ActionID:        actID,
		}
		return mappedTriggerResult{
			timer: &tmr,
			report: TriggerReport{
				SourceName:    srcName,
				SourceType:    tr.Type.String(),
				TargetSummary: fmt.Sprintf("Timer every %ds", interval),
				Status:        StatusSupported,
			},
		}
	}

	// OBS triggers.
	if strings.HasPrefix(srcType, "obs.") {
		obsKind := ""
		switch {
		case strings.Contains(srcType, "scenechanged") || strings.Contains(srcType, "currentprogramscenechanged"):
			obsKind = "CurrentProgramSceneChanged"
		case strings.Contains(srcType, "mutestatechanged") || strings.Contains(srcType, "inputmutestatechanged"):
			obsKind = "InputMuteStateChanged"
		}
		if obsKind != "" {
			trg := config.BotTriggerDef{
				ID:             fmt.Sprintf("%s-trg-%d", actID, idx+1),
				Name:           srcName,
				Enabled:        tr.IsEnabled(),
				Source:         "obs_event",
				EventKind:      obsKind,
				OBSInputFilter: rawString(tr.Raw, "sceneName", "inputName", "sourceName"),
				ActionID:       actID,
			}
			return mappedTriggerResult{
				trigger: &trg,
				report: TriggerReport{
					SourceName:    srcName,
					SourceType:    tr.Type.String(),
					TargetSummary: "OBS " + obsKind,
					Status:        StatusSupported,
				},
			}
		}
	}

	// Platform event triggers (Twitch / YouTube / Kick).
	if plat, evKind, ok := mapPlatformTriggerKind(srcType); ok {
		trg := config.BotTriggerDef{
			ID:           fmt.Sprintf("%s-trg-%d", actID, idx+1),
			Name:         srcName,
			Enabled:      tr.IsEnabled(),
			Source:       "platform_event",
			EventKind:    evKind,
			Platform:     plat,
			RewardFilter: rawString(tr.Raw, "rewardId", "rewardName", "rewardTitle"),
			ActionID:     actID,
		}
		if minAmt, hasMin := rawFloat(tr.Raw, "min", "minAmount", "minBits", "minViewers"); hasMin && minAmt > 0 {
			trg.MinAmount = minAmt
		}
		if maxAmt, hasMax := rawFloat(tr.Raw, "max", "maxAmount", "maxBits", "maxViewers"); hasMax && maxAmt > 0 {
			trg.MaxAmount = maxAmt
		}
		return mappedTriggerResult{
			trigger: &trg,
			report: TriggerReport{
				SourceName:    srcName,
				SourceType:    tr.Type.String(),
				TargetSummary: fmt.Sprintf("%s %s", strings.ToUpper(plat[:1])+plat[1:], evKind),
				Status:        StatusSupported,
			},
		}
	}

	return mappedTriggerResult{
		report: TriggerReport{
			SourceName: srcName,
			SourceType: tr.Type.String(),
			Status:     StatusUnsupported,
			Note:       fmt.Sprintf("Trigger %q (%s): no native TownCrier equivalent", srcName, tr.Type.String()),
		},
	}
}

func mapPlatformTriggerKind(srcType string) (platform, eventKind string, ok bool) {
	switch {
	case strings.HasPrefix(srcType, "twitch."):
		platform = "twitch"
	case strings.HasPrefix(srcType, "youtube."):
		platform = "youtube"
	case strings.HasPrefix(srcType, "kick."):
		platform = "kick"
	default:
		return "", "", false
	}
	switch {
	case strings.Contains(srcType, "chatmessage") || strings.Contains(srcType, "message"):
		return platform, "message", true
	case strings.Contains(srcType, "follow"):
		return platform, "follow", true
	case strings.Contains(srcType, "resub"):
		return platform, "resub", true
	case strings.Contains(srcType, "giftsub") || strings.Contains(srcType, "giftmembership"):
		return platform, "gift_sub", true
	case strings.Contains(srcType, "sub") || strings.Contains(srcType, "member"):
		return platform, "sub", true
	case strings.Contains(srcType, "cheer") || strings.Contains(srcType, "bits"):
		return platform, "cheer", true
	case strings.Contains(srcType, "raid"):
		return platform, "raid", true
	case strings.Contains(srcType, "reward") || strings.Contains(srcType, "redemption"):
		return platform, "redemption", true
	case strings.Contains(srcType, "superchat"):
		return platform, "super_chat", true
	case strings.Contains(srcType, "supersticker"):
		return platform, "super_sticker", true
	default:
		return "", "", false
	}
}

func mapSBCommand(idx int, cmd SBCommand, actionID string) (config.BotCommandDef, bool) {
	triggers := slices.Clone(cmd.Commands)
	if rawMain := strings.TrimSpace(cmd.Command); rawMain != "" {
		var mainList []string
		for line := range strings.SplitSeq(rawMain, "\n") {
			clean := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if clean != "" {
				mainList = appendIfMissing(mainList, clean)
			}
		}
		for _, t := range triggers {
			mainList = appendIfMissing(mainList, t)
		}
		triggers = mainList
	}
	if len(triggers) == 0 {
		return config.BotCommandDef{}, false
	}

	matchMode := "prefix"
	switch {
	case cmd.Mode == 1:
		matchMode = "regex"
	case cmd.Location == 1:
		matchMode = "exact"
	}

	name := strings.TrimSpace(cmd.Name)
	if name == "" {
		name = triggers[0]
	}
	cmdID := strings.TrimSpace(cmd.ID)
	if cmdID == "" {
		cmdID = fmt.Sprintf("sb-cmd-%d", idx+1)
	}

	var roles []string
	for _, g := range cmd.PermittedGroups {
		switch strings.ToLower(strings.TrimSpace(g)) {
		case "broadcaster", "streamer", "owner":
			roles = appendIfMissing(roles, "broadcaster")
		case "moderator", "moderators", "mod", "mods":
			roles = appendIfMissing(roles, "mod")
		case "vip", "vips":
			roles = appendIfMissing(roles, "vip")
		case "subscriber", "subscribers", "sub", "subs":
			roles = appendIfMissing(roles, "subscriber")
		}
	}

	var platforms []string
	for _, src := range cmd.Sources {
		lower := strings.ToLower(strings.TrimSpace(src))
		switch {
		case strings.Contains(lower, "twitch"):
			platforms = appendIfMissing(platforms, "twitch")
		case strings.Contains(lower, "youtube"):
			platforms = appendIfMissing(platforms, "youtube")
		case strings.Contains(lower, "kick"):
			platforms = appendIfMissing(platforms, "kick")
		case strings.Contains(lower, "tiktok"):
			platforms = appendIfMissing(platforms, "tiktok")
		}
	}

	return config.BotCommandDef{
		ID:                cmdID,
		Name:              name,
		Enabled:           cmd.IsEnabled(),
		Trigger:           triggers[0],
		Aliases:           triggers[1:],
		MatchMode:         matchMode,
		CaseSensitive:     cmd.CaseSensitive,
		GlobalCooldownSec: max(cmd.GlobalCooldown, 0),
		UserCooldownSec:   max(cmd.UserCooldown, 0),
		AllowedRoles:      roles,
		Platforms:         platforms,
		ActionID:          actionID,
	}, true
}

func mapSBTimer(idx int, t SBTimer) config.BotTimerDef {
	id := strings.TrimSpace(t.ID)
	if id == "" {
		id = fmt.Sprintf("sb-tmr-%d", idx+1)
	}
	name := strings.TrimSpace(t.Name)
	if name == "" {
		name = fmt.Sprintf("Imported Timer %d", idx+1)
	}
	interval := t.Interval
	if interval <= 0 {
		interval = 300
	}
	return config.BotTimerDef{
		ID:              id,
		Name:            name,
		Enabled:         t.IsEnabled(),
		IntervalSeconds: interval,
		LiveOnly:        t.LiveOnly || t.OnlineOnly,
		MinChatLines:    max(t.Lines, 0),
		ActionID:        strings.TrimSpace(t.ActionID),
	}
}

// ApplySelection merges the selected items from res into cfg without overwriting existing items,
// generating collision-free IDs and remapping ActionID/TargetActionID references.
func ApplySelection(cfg *config.BotAutomationConfig, res *MappingResult, sel ImportSelection) ApplySummary {
	var summary ApplySummary
	if cfg == nil || res == nil {
		return summary
	}

	usedActionIDs := make(map[string]bool, len(cfg.Actions))
	for _, a := range cfg.Actions {
		usedActionIDs[a.ID] = true
	}
	usedCmdIDs := make(map[string]bool, len(cfg.Commands))
	for _, c := range cfg.Commands {
		usedCmdIDs[c.ID] = true
	}
	usedTrgIDs := make(map[string]bool, len(cfg.Triggers))
	for _, t := range cfg.Triggers {
		usedTrgIDs[t.ID] = true
	}
	usedTmrIDs := make(map[string]bool, len(cfg.Timers))
	for _, t := range cfg.Timers {
		usedTmrIDs[t.ID] = true
	}
	usedQueueIDs := make(map[string]bool, len(cfg.Queues))
	for _, q := range cfg.Queues {
		usedQueueIDs[q.ID] = true
	}

	for _, q := range res.Queues {
		if q.ID == "" || usedQueueIDs[q.ID] {
			continue
		}
		usedQueueIDs[q.ID] = true
		cfg.Queues = append(cfg.Queues, q)
		summary.QueuesAdded++
	}

	// First pass: assign final collision-free action IDs for all selected actions so cross-action
	// Run Action references can be remapped cleanly in pass two.
	remappedActionIDs := make(map[string]string, len(res.Actions))
	selectedIndices := make([]int, 0, len(res.Actions))
	for idx, item := range res.Actions {
		if sel.SelectedActionIndices != nil && !sel.SelectedActionIndices[idx] {
			continue
		}
		newID := uniqueBotID("sb-act", item.Action.ID, usedActionIDs)
		remappedActionIDs[item.SourceID] = newID
		remappedActionIDs[item.Action.ID] = newID
		selectedIndices = append(selectedIndices, idx)
	}

	for _, idx := range selectedIndices {
		item := res.Actions[idx]
		newActID := remappedActionIDs[item.Action.ID]

		clonedAct := item.Action
		clonedAct.ID = newActID
		clonedAct.SubActions = remapSubActions(item.Action.SubActions, newActID, remappedActionIDs)
		cfg.Actions = append(cfg.Actions, clonedAct)
		summary.ActionsAdded++
		summary.ImportedActionIDs = append(summary.ImportedActionIDs, newActID)
		boundCS := countBoundCSharpSubActions(clonedAct.SubActions)
		if skipped := len(item.CSharpScripts) - boundCS; skipped > 0 {
			summary.CSharpSkipped += skipped
		}
		for _, cs := range item.CSharpScripts {
			if strings.TrimSpace(cs.Code) == "" || strings.TrimSpace(cs.ID) == "" {
				continue
			}
			scriptActID := cs.ActionID
			if remapped, ok := remappedActionIDs[scriptActID]; ok {
				scriptActID = remapped
			} else if scriptActID == "" {
				scriptActID = newActID
			}
			def := config.BotCSharpScriptDef{
				ID:         cs.ID,
				Name:       cs.SubActionName,
				ActionID:   scriptActID,
				ActionName: clonedAct.Name,
				Code:       cs.Code,
				References: slices.Clone(cs.References),
			}
			idxExisting := -1
			for si := range cfg.CSharpScripts {
				if cfg.CSharpScripts[si].ID == def.ID {
					idxExisting = si
					break
				}
			}
			if idxExisting >= 0 {
				cfg.CSharpScripts[idxExisting] = def
			} else {
				cfg.CSharpScripts = append(cfg.CSharpScripts, def)
				summary.ScriptsAdded++
			}
		}

		for _, cmd := range item.Commands {
			c := cmd
			c.ID = uniqueBotID("sb-cmd", cmd.ID, usedCmdIDs)
			c.ActionID = newActID
			if sel.EnableImportedCommands {
				c.Enabled = true
			}
			cfg.Commands = append(cfg.Commands, c)
			summary.CommandsAdded++
		}
		for _, trg := range item.Triggers {
			t := trg
			t.ID = uniqueBotID("sb-trg", trg.ID, usedTrgIDs)
			t.ActionID = newActID
			cfg.Triggers = append(cfg.Triggers, t)
			summary.TriggersAdded++
		}
		for _, tmr := range item.Timers {
			t := tmr
			t.ID = uniqueBotID("sb-tmr", tmr.ID, usedTmrIDs)
			t.ActionID = newActID
			cfg.Timers = append(cfg.Timers, t)
			summary.TimersAdded++
		}
	}

	if sel.IncludeStandaloneCommands {
		for _, cmd := range res.StandaloneCommands {
			c := cmd
			c.ID = uniqueBotID("sb-cmd", cmd.ID, usedCmdIDs)
			if target, ok := remappedActionIDs[c.ActionID]; ok {
				c.ActionID = target
			}
			if sel.EnableImportedCommands {
				c.Enabled = true
			}
			cfg.Commands = append(cfg.Commands, c)
			summary.CommandsAdded++
		}
	}

	if sel.IncludeStandaloneTimers {
		for _, tmr := range res.StandaloneTimers {
			t := tmr
			t.ID = uniqueBotID("sb-tmr", tmr.ID, usedTmrIDs)
			if target, ok := remappedActionIDs[t.ActionID]; ok {
				t.ActionID = target
			}
			cfg.Timers = append(cfg.Timers, t)
			summary.TimersAdded++
		}
	}

	if sel.EnableBotEngine {
		cfg.Enabled = true
	}
	config.NormalizeBotAutomationConfig(cfg)
	return summary
}

func countBoundCSharpSubActions(subs []config.BotSubActionDef) int {
	n := 0
	for _, sa := range subs {
		if sa.Kind == "plugin_action" && (sa.PluginActionID == "run_csharp_script" || sa.PluginActionID == "run_csharp_method") {
			n++
		}
		n += countBoundCSharpSubActions(sa.ThenSubActions)
		n += countBoundCSharpSubActions(sa.ElseSubActions)
	}
	return n
}

func remapSubActions(src []config.BotSubActionDef, actID string, idMap map[string]string) []config.BotSubActionDef {
	if len(src) == 0 {
		return nil
	}
	out := make([]config.BotSubActionDef, len(src))
	for i, sa := range src {
		c := sa
		c.ID = fmt.Sprintf("%s-sa-%d", actID, i+1)
		if sa.Headers != nil {
			c.Headers = maps.Clone(sa.Headers)
		}
		if sa.Params != nil {
			c.Params = maps.Clone(sa.Params)
		}
		if sa.TargetActionID != "" {
			if remapped, ok := idMap[sa.TargetActionID]; ok {
				c.TargetActionID = remapped
			}
		}
		c.ThenSubActions = remapSubActions(sa.ThenSubActions, c.ID+"-then", idMap)
		c.ElseSubActions = remapSubActions(sa.ElseSubActions, c.ID+"-else", idMap)
		out[i] = c
	}
	return out
}

func uniqueBotID(prefix, preferred string, used map[string]bool) string {
	base := strings.TrimSpace(preferred)
	if base == "" {
		base = prefix
	}
	if !used[base] {
		used[base] = true
		return base
	}
	candidate := prefix + "-" + base
	if !used[candidate] {
		used[candidate] = true
		return candidate
	}
	for n := 2; ; n++ {
		numbered := fmt.Sprintf("%s-%d", candidate, n)
		if !used[numbered] {
			used[numbered] = true
			return numbered
		}
	}
}

func normalizeSBIdent(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	return s
}

func matchesAnySubType(normType string, candidates ...string) bool {
	if normType == "" {
		return false
	}
	for _, c := range candidates {
		if normType == normalizeSBIdent(c) {
			return true
		}
	}
	return false
}

func isCSharpMethodSubAction(normType string, sa SBSubAction) bool {
	if sa.Type.HasInt && sa.Type.Int == 99998 {
		return true
	}
	return matchesAnySubType(normType, "core.csharp.executemethod", "executemethod", "executecsharpmethod")
}

func isCSharpSubAction(normType string, sa SBSubAction) bool {
	if sa.Type.HasInt && sa.Type.Int == 99999 {
		return true
	}
	if matchesAnySubType(normType, "core.csharp.executecode", "executecode", "executecsharp", "csharp", "csharpcode") {
		return true
	}
	if code := strings.TrimSpace(rawString(sa.Raw, "code", "source", "script")); code != "" {
		if strings.Contains(code, "CPH.") || strings.Contains(code, "CPHInline") || strings.Contains(code, "public bool Execute") {
			return true
		}
	}
	return false
}

func countCodeLines(code string) int {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return 0
	}
	return strings.Count(trimmed, "\n") + 1
}

func detectPlatformFromType(normType string, raw map[string]any) string {
	if p := strings.ToLower(strings.TrimSpace(rawString(raw, "platform"))); p != "" {
		return p
	}
	switch {
	case strings.Contains(normType, "youtube"):
		return "youtube"
	case strings.Contains(normType, "kick"):
		return "kick"
	case strings.Contains(normType, "tiktok"):
		return "tiktok"
	default:
		return "twitch"
	}
}

func resolveDelayMs(raw map[string]any) (ms int, isRandom bool) {
	if minV, hasMin := rawInt(raw, "minValue", "minDelay", "min"); hasMin {
		if maxV, hasMax := rawInt(raw, "maxValue", "maxDelay", "max"); hasMax && maxV > minV {
			return max(minV, 0), true
		}
	}
	if v, ok := rawInt(raw, "delayMs", "ms", "value", "delay"); ok && v >= 0 {
		return v, false
	}
	if sec, ok := rawFloat(raw, "seconds", "delaySeconds"); ok && sec >= 0 {
		return int(sec * 1000), false
	}
	return 1000, false
}

func appendIfMissing(slice []string, item string) []string {
	if slices.Contains(slice, item) {
		return slice
	}
	return append(slice, item)
}
