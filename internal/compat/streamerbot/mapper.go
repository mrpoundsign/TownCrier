package streamerbot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	SourceID      string   `json:"source_id,omitempty"`
	GeneratedID   bool     `json:"generated_id,omitempty"`
	ActionID      string   `json:"action_id"`
	ActionName    string   `json:"action_name"`
	SubActionName string   `json:"sub_action_name"`
	Code          string   `json:"code"`
	References    []string `json:"references,omitempty"`
	LineCount     int      `json:"line_count"`
}

// SubActionReport captures compatibility details for a single Streamer.bot sub-action.
type SubActionReport struct {
	Index               int                   `json:"index"`
	SourceName          string                `json:"source_name"`
	SourceType          string                `json:"source_type"`
	TargetKind          string                `json:"target_kind,omitempty"`
	Status              SupportStatus         `json:"status"`
	Note                string                `json:"note,omitempty"`
	Quarantined         bool                  `json:"quarantined,omitempty"`
	DisabledByParent    bool                  `json:"disabled_by_parent,omitempty"`
	CSharp              *ImportedCSharpScript `json:"csharp,omitempty"`
	UnsupportedChildren int                   `json:"unsupported_children,omitempty"`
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
	CSharpScripts      []ImportedCSharpScript `json:"csharp_scripts,omitempty"`
	Notes              []string               `json:"notes,omitempty"`
	QuarantinedSteps   int                    `json:"quarantined_steps,omitempty"`
	QuarantinedSubIDs  map[string]bool        `json:"quarantined_sub_ids,omitempty"`
	AmbiguousCSharpIDs map[string]bool        `json:"ambiguous_csharp_ids,omitempty"`
}

type actionMapCtx struct {
	usedSubIDs          map[string]bool
	usedCSharpIDs       map[string]bool
	seenSourceCSharpIDs map[string]bool
	dupCSharpSourceIDs  map[string]bool
	quarantinedSubIDs   map[string]bool
	nextSubSuffix       map[string]int
	nextCSharpSuffix    map[string]int
}

func newActionMapCtx() *actionMapCtx {
	return &actionMapCtx{
		usedSubIDs:          make(map[string]bool),
		usedCSharpIDs:       make(map[string]bool),
		seenSourceCSharpIDs: make(map[string]bool),
		dupCSharpSourceIDs:  make(map[string]bool),
		quarantinedSubIDs:   make(map[string]bool),
		nextSubSuffix:       make(map[string]int),
		nextCSharpSuffix:    make(map[string]int),
	}
}

func mergeChildSubActionReports(cReps []SubActionReport, status *SupportStatus, unsupported *int, quarantined, disabledByParent *bool) {
	for _, cr := range cReps {
		if cr.Quarantined {
			*quarantined = true
		}
		if cr.DisabledByParent {
			*disabledByParent = true
		}
		if cr.Status != StatusSupported {
			*status = StatusPartial
		}
		if cr.Status == StatusUnsupported {
			*unsupported++
		}
		*unsupported += cr.UnsupportedChildren
	}
}

const noteDisabledByParentGroup = "disabled by parent group"

func applyRiskyStepQuarantine(base *config.BotSubActionDef, rep *SubActionReport, ancestorEnabled, complete bool, missingNote, reviewNote string, actCtx *actionMapCtx) {
	origEnabled := base.Enabled
	base.Enabled = false
	if !complete {
		rep.Status = StatusPartial
		rep.Note = missingNote
		return
	}
	rep.Status = StatusSupported
	if !origEnabled {
		rep.Note = "disabled in source export"
		return
	}
	if !ancestorEnabled {
		rep.DisabledByParent = true
		rep.Note = noteDisabledByParentGroup
		return
	}
	rep.Quarantined = true
	rep.Note = reviewNote
	if actCtx != nil && base.ID != "" {
		actCtx.quarantinedSubIDs[base.ID] = true
	}
}

// ImportSummary summarizes compatibility counts across an entire export package.
type ImportSummary struct {
	TotalActions       int `json:"total_actions"`
	SupportedActions   int `json:"supported_actions"`
	PartialActions     int `json:"partial_actions"`
	UnsupportedActions int `json:"unsupported_actions"`
	UnsupportedSteps   int `json:"unsupported_steps"`
	CSharpActions      int `json:"csharp_actions"`
	TotalCommands      int `json:"total_commands"`
	TotalTriggers      int `json:"total_triggers"`
	TotalTimers        int `json:"total_timers"`
	TotalCSharpScripts int `json:"total_csharp_scripts"`
	QuarantinedSteps   int `json:"quarantined_steps,omitempty"`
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
	SelectedActionIndices          map[int]bool
	IncludeStandaloneCommands      bool
	IncludeStandaloneTimers        bool
	EnableImportedCommands         bool
	EnableImportedNetworkAndFileIO bool
	EnableBotEngine                bool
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
	QuarantinedSteps  int
	ImportedActionIDs []string
}

var sbTemplateAliases = map[string]string{
	"username":              "user",
	"rawinput":              "rawInput",
	"userid":                "userId",
	"targetusername":        "targetUser",
	"targetuserid":          "targetUserId",
	"targetuserdisplayname": "targetUser",
	"broadcastuser":         "broadcaster",
	"broadcastusername":     "broadcaster",
	"broadcastuserid":       "broadcasterId",
	"msgid":                 "messageId",
	"bits":                  "amount",
	"tipamount":             "amount",
	"viewers":               "count",
	"rewardname":            "reward",
	"rewardprompt":          "message",
	"cheermessage":          "message",
	"game":                  "category",
	"gamename":              "category",
	"cumulative":            "months",
	"monthssubscribed":      "months",
	"currentscene":          "obs.scene",
	"previousscene":         "obs.previousScene",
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

	timerByID := make(map[string]SBTimer, len(pkg.Data.Timers))
	for _, tmr := range pkg.Data.Timers {
		if id := strings.TrimSpace(tmr.ID); id != "" {
			timerByID[id] = tmr
		}
	}
	linkedTimerIDs := make(map[string]bool)

	actionIndexByID := make(map[string]int, len(pkg.Data.Actions))
	actionIndexByName := make(map[string]int, len(pkg.Data.Actions))

	for i, sbAct := range pkg.Data.Actions {
		item := mapSingleAction(i, sbAct, queueNames, cmdByID, linkedCmdIDs, timerByID, linkedTimerIDs, opts)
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
		if linkedTimerIDs[strings.TrimSpace(tmr.ID)] {
			continue
		}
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
		res.Summary.QuarantinedSteps += res.Actions[i].QuarantinedSteps
		for _, tr := range res.Actions[i].TriggerReports {
			if tr.Status == StatusUnsupported {
				res.Summary.UnsupportedSteps++
			}
		}
		for _, sr := range res.Actions[i].SubActionReports {
			if sr.Status == StatusUnsupported {
				res.Summary.UnsupportedSteps++
			}
			res.Summary.UnsupportedSteps += sr.UnsupportedChildren
		}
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
	timerByID map[string]SBTimer,
	linkedTimerIDs map[string]bool,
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
	actCtx := newActionMapCtx()
	mappedSubs, subReps, csScripts, subNotes := flattenAndMapSubActions(sbAct.SubActions, actID, actName, "", true, opts, &nextIdx, actCtx)
	item.Action.SubActions = mappedSubs
	item.SubActionReports = subReps
	if len(actCtx.quarantinedSubIDs) > 0 {
		item.QuarantinedSubIDs = actCtx.quarantinedSubIDs
	}
	if len(actCtx.dupCSharpSourceIDs) > 0 {
		item.AmbiguousCSharpIDs = actCtx.dupCSharpSourceIDs
	}
	item.QuarantinedSteps = len(actCtx.quarantinedSubIDs)
	if len(csScripts) > 0 {
		item.HasCSharp = true
		item.CSharpScripts = append(item.CSharpScripts, csScripts...)
	}
	item.Notes = append(item.Notes, subNotes...)

	for ti, tr := range sbAct.Triggers {
		if tr.Type.HasInt && tr.Type.Int == 702 {
			vars := rawStringMap(tr.Raw, "variables", "args")
			if len(vars) > 0 {
				if item.Action.TestArgs == nil {
					item.Action.TestArgs = make(map[string]string, len(vars))
				}
				for k, v := range vars {
					cleanKey := strings.TrimSpace(strings.Trim(strings.TrimSpace(k), "%"))
					if cleanKey != "" {
						item.Action.TestArgs[cleanKey] = v
					}
				}
			}
			dispName := strings.TrimSpace(tr.Name)
			if dispName == "" {
				dispName = "Test Trigger"
			}
			item.TriggerReports = append(item.TriggerReports, TriggerReport{
				SourceName:    dispName,
				SourceType:    tr.Type.String(),
				TargetSummary: fmt.Sprintf("Test Trigger (%d test args)", len(vars)),
				Status:        StatusSupported,
			})
			continue
		}
		resTr := mapTrigger(ti, actID, tr, cmdByID, linkedCmdIDs, timerByID, linkedTimerIDs)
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
	ancestorEnabled bool,
	opts MapOptions,
	nextIdx *int,
	actCtx *actionMapCtx,
) (
	mapped []config.BotSubActionDef,
	reports []SubActionReport,
	csScripts []ImportedCSharpScript,
	notes []string,
) {
	for _, sa := range subs {
		srcType := normalizeSBIdent(sa.Type.String())
		effectiveEnabled := ancestorEnabled && sa.IsEnabled()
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
			if isRandom, ok := rawBool(sa.Raw, "random"); ok && isRandom && len(sa.SubActions) > 0 {
				var childIdx int
				cMapped, cReps, cScripts, cNotes := flattenAndMapSubActions(sa.SubActions, actID, actName, "", effectiveEnabled, opts, &childIdx, actCtx)
				csScripts = append(csScripts, cScripts...)
				notes = append(notes, cNotes...)
				stepIdx := *nextIdx
				*nextIdx++
				dispName := grpName
				if dispName == "" {
					dispName = "Random Group"
				}
				if groupPrefix != "" {
					dispName = groupPrefix + " → " + dispName
				}
				saID := uniqueBotIDWithCursor(fmt.Sprintf("%s-sa-%d", actID, stepIdx+1), sa.ID, actCtx.usedSubIDs, actCtx.nextSubSuffix)
				status := StatusSupported
				hasQuarantined := false
				hasDisabledByParent := false
				unsupportedChildren := 0
				mergeChildSubActionReports(cReps, &status, &unsupportedChildren, &hasQuarantined, &hasDisabledByParent)
				rep := SubActionReport{
					Index:               stepIdx,
					SourceName:          dispName,
					SourceType:          sa.Type.String(),
					TargetKind:          "random_group",
					Status:              status,
					Quarantined:         hasQuarantined,
					DisabledByParent:    hasDisabledByParent,
					UnsupportedChildren: unsupportedChildren,
				}
				if len(cNotes) > 0 {
					rep.Note = strings.Join(cNotes, "; ")
				} else if status != StatusSupported {
					rep.Note = dispName + ": some random group branches have caveats or require C# sidecar"
				}
				reports = append(reports, rep)
				if len(cMapped) > 0 {
					mapped = append(mapped, config.BotSubActionDef{
						ID:         saID,
						Kind:       "random_group",
						Enabled:    effectiveEnabled,
						Weight:     sa.Weight,
						SubActions: cMapped,
					})
				}
				continue
			}
			cMapped, cReps, cScripts, cNotes := flattenAndMapSubActions(sa.SubActions, actID, actName, nextPrefix, effectiveEnabled, opts, nextIdx, actCtx)
			if !effectiveEnabled {
				for i := range cMapped {
					cMapped[i].Enabled = false
				}
			}
			mapped = append(mapped, cMapped...)
			reports = append(reports, cReps...)
			csScripts = append(csScripts, cScripts...)
			notes = append(notes, cNotes...)
			continue
		}

		stepIdx := *nextIdx
		*nextIdx++
		mappedSA, rep, nestedCS := mapSubActionWithNested(stepIdx, actID, actName, groupPrefix, ancestorEnabled, sa, opts, actCtx)
		reports = append(reports, rep)
		if rep.CSharp != nil {
			csScripts = append(csScripts, *rep.CSharp)
		}
		if len(nestedCS) > 0 {
			csScripts = append(csScripts, nestedCS...)
		}
		if mappedSA != nil {
			if sa.Weight > 0 && mappedSA.Weight <= 0 {
				mappedSA.Weight = sa.Weight
			}
			mapped = append(mapped, *mappedSA)
		}
		if rep.Note != "" && (rep.Status != StatusSupported || rep.Quarantined || rep.DisabledByParent) {
			note := rep.Note
			if (rep.Quarantined || rep.Note == noteDisabledByParentGroup) && rep.SourceName != "" {
				note = rep.SourceName + ": " + note
			}
			notes = append(notes, note)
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

func mapSubActionWithNested(idx int, actID, actName, groupPrefix string, ancestorEnabled bool, sa SBSubAction, opts MapOptions, actCtx *actionMapCtx) (*config.BotSubActionDef, SubActionReport, []ImportedCSharpScript) {
	if actCtx == nil {
		actCtx = newActionMapCtx()
	}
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
	saID := uniqueBotIDWithCursor(fmt.Sprintf("%s-sa-%d", actID, idx+1), sa.ID, actCtx.usedSubIDs, actCtx.nextSubSuffix)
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
		subName := srcName
		if method != "" {
			subName = "Execute C# Method: " + method
		}
		cs := &ImportedCSharpScript{
			ID:            scriptID,
			SourceID:      execCodeID,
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
			if saveRes, _ := rawBool(sa.Raw, "saveResultToVariable"); saveRes {
				if saveVar := strings.TrimSpace(rawString(sa.Raw, "saveToVariable", "variableName")); saveVar != "" {
					base.Params["save_result_var"] = saveVar
				}
			}
			rep.TargetKind = "plugin_action"
			if scriptID == "" {
				base.Enabled = false
				rep.Status = StatusPartial
				if method != "" {
					rep.Note = fmt.Sprintf("Execute C# Method %s() missing target executeCodeId; imported disabled", method)
				} else {
					rep.Note = "Execute C# Method missing target executeCodeId; imported disabled"
				}
			} else {
				rep.Status = StatusSupported
				rep.Note = fmt.Sprintf("Execute C# Method %s() bound to C# sidecar plugin", method)
			}
			return &base, rep, nil
		}
		rep.TargetKind = "csharp"
		if method != "" {
			rep.Note = fmt.Sprintf("Execute C# Method %s() — requires the optional C# Sidecar or manual port", method)
		} else {
			rep.Note = "Execute C# Method — requires the optional C# Sidecar or manual port"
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
		origSourceID := strings.TrimSpace(sa.ID)
		rawCSID := origSourceID
		if rawCSID == "" {
			rawCSID = saID
		}
		if origSourceID != "" {
			if actCtx.seenSourceCSharpIDs[origSourceID] {
				actCtx.dupCSharpSourceIDs[origSourceID] = true
			}
			actCtx.seenSourceCSharpIDs[origSourceID] = true
		}
		scriptID := uniqueBotIDWithCursor(actID+"-cs", rawCSID, actCtx.usedCSharpIDs, actCtx.nextCSharpSuffix)
		cs := &ImportedCSharpScript{
			ID:            scriptID,
			SourceID:      origSourceID,
			GeneratedID:   origSourceID == "" || scriptID != origSourceID,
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
			if saveRes, _ := rawBool(sa.Raw, "saveResultToVariable"); saveRes {
				if saveVar := strings.TrimSpace(rawString(sa.Raw, "saveToVariable", "variableName")); saveVar != "" {
					base.Params["save_result_var"] = saveVar
				}
			}
			rep.TargetKind = "plugin_action"
			rep.Status = StatusSupported
			rep.Note = fmt.Sprintf("Execute C# Code (%d lines) bound to C# sidecar plugin", lines)
			return &base, rep, nil
		}
		rep.TargetKind = "csharp"
		rep.Note = fmt.Sprintf("Execute C# Code (%d lines) — requires the optional C# Sidecar or manual port", lines)
		return nil, rep, nil
	}

	// 2. Match known Streamer.bot sub-action types (numeric 1.0.x IDs, string names, and field patterns).
	switch {
	case (sa.Type.HasInt && (sa.Type.Int == 10 || sa.Type.Int == 560)) ||
		matchesAnySubType(srcType,
			"twitch.chat.sendmessage", "twitch.chat.sendannouncement",
			"twitch.chat.replytomessage", "replytomessage",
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
		} else if pref := strings.ToLower(strings.TrimSpace(rawString(sa.Raw, "preferredAccount"))); pref != "" {
			switch pref {
			case "1", "bot":
				sendAs = "bot"
			case "0", "broadcaster":
				sendAs = "broadcaster"
			}
		}
		base.Kind = "send_chat"
		base.Platform = plat
		base.Channel = NormalizeTemplate(rawString(sa.Raw, "channel"))
		base.ReplyToMessageID = NormalizeTemplate(rawString(sa.Raw, "replyId", "replyToMessageId"))
		base.Text = text
		base.AsAnnouncement = asAnnouncement
		if asAnnouncement {
			base.AnnouncementColor = rawString(sa.Raw, "color", "announcementColor")
		}
		base.SendAs = sendAs
		rep.TargetKind = "send_chat"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 601) ||
		matchesAnySubType(srcType,
			"speakerbot.speak", "core.tts", "core.tts.speak", "tts.speak", "speak", "texttospeech"):
		base.Kind = "speak_tts"
		base.Text = NormalizeTemplate(rawString(sa.Raw, "message", "text", "speak", "tts"))
		base.VoiceID = rawString(sa.Raw, "alias", "voiceId", "voiceAlias", "voice")
		if spd, ok := rawFloat(sa.Raw, "speed", "rate"); ok && spd > 0 {
			base.Speed = float32(spd)
		}
		rep.TargetKind = "speak_tts"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 1) ||
		matchesAnySubType(srcType, "core.sounds.playsound", "playsound", "sound.play", "core.sounds.playsoundfromfolder"):
		base.Kind = "play_sound"
		base.SoundPath = rawString(sa.Raw, "soundFile", "fileName", "path", "file", "folder")
		if vol, ok := rawFloat(sa.Raw, "volume"); ok && vol > 0 {
			if vol > 2.0 {
				vol /= 100.0
			}
			base.SoundVolume = float32(vol)
		}
		rep.TargetKind = "play_sound"
		if strings.Contains(srcType, "folder") {
			rep.Status = StatusPartial
			rep.Note = srcName + ": Play Sound From Folder mapped to Play Sound; select a specific audio file"
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 1002) ||
		matchesAnySubType(srcType, "core.delay", "delay", "wait"):
		base.Kind = "delay"
		rep.TargetKind = "delay"
		rawExpr := strings.TrimSpace(rawString(sa.Raw, "delayMs", "ms", "value", "delay"))
		if rawExpr != "" && (strings.Contains(rawExpr, "%") || containsDollarMath(rawExpr)) {
			base.DelayExpr = NormalizeTemplate(rawExpr)
			rep.Status = StatusSupported
			return &base, rep, nil
		}
		ms, isRandom := resolveDelayMs(sa.Raw)
		base.DelayMs = ms
		if isRandom {
			rep.Status = StatusPartial
			rep.Note = fmt.Sprintf("%s: random delay mapped to fixed %d ms", srcName, ms)
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case (sa.Type.HasInt && (sa.Type.Int == 122 || sa.Type.Int == 123)) ||
		matchesAnySubType(srcType,
			"core.arguments.setargument", "setargument",
			"core.globals.globalset", "globalset", "setglobal",
			"core.globals.userglobalset", "userglobalset", "setuserglobal"):
		mapped, outRep := mapSetVarSubAction(base, rep, srcType, srcName, sa.Raw, sa.Type.HasInt && sa.Type.Int == 122)
		return mapped, outRep, nil

	case (sa.Type.HasInt && sa.Type.Int == 121) ||
		matchesAnySubType(srcType,
			"core.globals.globalget", "globalget", "getglobal",
			"core.globals.userglobalget", "userglobalget", "getuserglobal"):
		srcVar := strings.Trim(strings.TrimSpace(NormalizeTemplate(rawString(sa.Raw, "variableName", "globalName", "sourceVariable", "name", "key"))), "%")
		dstVar := NormalizeTemplate(rawString(sa.Raw, "destinationVariable", "outputVariable", "argumentName", "targetVariable"))
		isUser := strings.Contains(srcType, "user")
		if dstVar == "" && srcVar != "" {
			if isUser {
				dstVar = "user_" + srcVar
			} else {
				dstVar = "global_" + srcVar
			}
		}
		prefix := "global"
		if isUser {
			prefix = "user"
		} else if persisted, ok := rawBool(sa.Raw, "persisted", "persistent"); ok && !persisted {
			prefix = "session"
		}
		base.Kind = "set_var"
		base.Scope = "arg"
		base.Key = dstVar
		if srcVar != "" {
			base.Value = "%" + prefix + "." + srcVar + "%"
		}
		if defVal := rawString(sa.Raw, "defaultValue"); defVal != "" {
			base.DefaultValue = NormalizeTemplate(defVal)
		}
		rep.TargetKind = "set_var"
		if srcVar == "" || dstVar == "" {
			rep.Status = StatusPartial
			rep.Note = srcName + ": missing global/destination variable name"
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.arguments.math", "math"):
		dstVar := NormalizeTemplate(rawString(sa.Raw, "destinationVariable", "outputVariable", "variableName", "key"))
		expr := NormalizeTemplate(rawString(sa.Raw, "expression", "equation", "formula", "value", "input"))
		if expr != "" && !strings.Contains(expr, "$math(") {
			expr = "$math(" + expr + ")$"
		}
		base.Kind = "set_var"
		base.Scope = "arg"
		base.Key = dstVar
		base.Value = expr
		rep.TargetKind = "set_var"
		if dstVar == "" || expr == "" {
			rep.Status = StatusPartial
			rep.Note = srcName + ": missing math variable or expression"
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.arguments.randomnumber", "randomnumber", "core.randomnumber"):
		dstVar := NormalizeTemplate(rawString(sa.Raw, "destinationVariable", "outputVariable", "variableName", "key"))
		if dstVar == "" {
			dstVar = "randomNumber"
		}
		minV := 1
		maxV := 100
		if v, ok := rawInt(sa.Raw, "min", "minValue"); ok {
			minV = v
		}
		if v, ok := rawInt(sa.Raw, "max", "maxValue"); ok {
			maxV = v
		}
		base.Kind = "set_var"
		base.Scope = "arg"
		base.Key = dstVar
		base.Value = fmt.Sprintf("%%random(%d,%d)%%", minV, maxV)
		rep.TargetKind = "set_var"
		rep.Status = StatusSupported
		return &base, rep, nil

	case matchesAnySubType(srcType, "core.arguments.remove", "core.arguments.unset", "removeargument", "unsetargument"):
		base.Kind = "set_var"
		base.Scope = "arg"
		base.Key = NormalizeTemplate(rawString(sa.Raw, "variableName", "name", "key"))
		base.Delete = true
		rep.TargetKind = "set_var"
		if base.Key == "" {
			rep.Status = StatusPartial
			rep.Note = srcName + ": missing variable name"
		} else {
			rep.Status = StatusSupported
		}
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 1009) ||
		matchesAnySubType(srcType, "core.logic.comment", "comment"):
		base.Kind = "comment"
		base.Text = rawString(sa.Raw, "comment", "text", "value", "message")
		base.CommentColor = config.NormalizeCommentColor(rawString(sa.Raw, "color", "highlightColor"))
		rep.TargetKind = "comment"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 1020) ||
		matchesAnySubType(srcType, "core.system.log", "core.log", "log"):
		base.Kind = "comment"
		base.Operation = "log"
		base.Text = NormalizeTemplate(rawString(sa.Raw, "message", "text", "log", "value"))
		rep.TargetKind = "comment"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 1024) ||
		matchesAnySubType(srcType, "core.system.toastnotification", "toastnotification", "toast"):
		base.Kind = "notification"
		base.Title = NormalizeTemplate(rawString(sa.Raw, "title", "heading"))
		base.Text = NormalizeTemplate(rawString(sa.Raw, "text", "message", "body"))
		rep.TargetKind = "notification"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && (sa.Type.Int == 3 || sa.Type.Int == 5 || sa.Type.Int == 1006 || sa.Type.Int == 1021 || sa.Type.Int == 1039 || sa.Type.Int == 1040)) ||
		matchesAnySubType(srcType,
			"core.fileio.readrandomlinefromfile", "readrandomlinefromfile", "readrandomline",
			"core.fileio.readspecificlinefromfile", "readspecificlinefromfile",
			"core.fileio.readlinesfromfile", "readlinesfromfile",
			"core.fileio.readfromfile", "readfromfile",
			"core.fileio.writetofile", "writetofile",
			"core.fileio.appendtofile", "appendtofile",
			"core.fileio.fileexists", "fileexists",
			"core.fileio.folderexists", "folderexists"):
		mapped, outRep := mapFileIOSubAction(base, rep, ancestorEnabled, srcType, srcName, sa, sa.Raw, actCtx)
		return mapped, outRep, nil

	case (sa.Type.HasInt && (sa.Type.Int == 8 || sa.Type.Int == 9 || sa.Type.Int == 553 || sa.Type.Int == 558 || sa.Type.Int == 1004 || sa.Type.Int == 1013)) ||
		matchesAnySubType(srcType,
			"core.actions.setactionstate", "setactionstate", "enableaction", "disableaction",
			"core.actions.setactiongroupstate", "setactiongroupstate", "enableactiongroup", "disableactiongroup",
			"core.commands.setcommandstate", "setcommandstate", "enablecommand", "disablecommand",
			"core.commands.getcommands", "getcommands",
			"core.timers.settimerstate", "settimerstate", "enabletimer", "disabletimer",
			"core.groups.addusertogroup", "addusertogroup",
			"core.groups.removeuserfromgroup", "removeuserfromgroup",
			"core.groups.useringroup", "useringroup",
			"core.groups.cleargroup", "cleargroup",
			"core.actions.pausequeue", "pausequeue",
			"core.actions.resumequeue", "resumequeue",
			"core.actions.clearqueue", "clearqueue",
			"core.actions.pauseallqueues", "pauseallqueues",
			"core.actions.resumeallqueues", "resumeallqueues"):
		mapped, outRep := mapBotControlSubAction(base, rep, srcType, srcName, sa, sa.Raw)
		return mapped, outRep, nil

	case (sa.Type.HasInt && (sa.Type.Int == 1000 || sa.Type.Int == 1036 || sa.Type.Int == 1037)) ||
		matchesAnySubType(srcType, "core.quotes.getquote", "core.quotes.addquote", "core.quotes.deletequote", "getquote", "addquote", "deletequote"):
		mapped, outRep := mapQuoteSubAction(base, rep, srcType, srcName, sa, sa.Raw)
		return mapped, outRep, nil

	case (sa.Type.HasInt && sa.Type.Int == 1023) ||
		matchesAnySubType(srcType, "core.system.inputdialog", "inputdialog"):
		base.Kind = "input_dialog"
		base.Title = NormalizeTemplate(rawString(sa.Raw, "title", "heading"))
		base.Text = NormalizeTemplate(rawString(sa.Raw, "prompt", "text", "message"))
		base.DefaultValue = NormalizeTemplate(rawString(sa.Raw, "originalText", "defaultValue", "value"))
		base.SaveVar = NormalizeTemplate(rawString(sa.Raw, "variableName", "destinationVariable", "saveVar"))
		rep.TargetKind = "input_dialog"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 6) ||
		matchesAnySubType(srcType, "core.system.runaprogram", "runaprogram", "runprogram"):
		base.Kind = "run_program"
		base.Enabled = false
		base.Approved = false
		base.FilePath = NormalizeTemplate(rawString(sa.Raw, "program", "file", "fileName", "path", "target"))
		base.ProgramArgs = NormalizeTemplate(rawString(sa.Raw, "arguments", "args"))
		base.WorkingDir = NormalizeTemplate(rawString(sa.Raw, "workingDirectory", "workingDir"))
		if w, ok := rawBool(sa.Raw, "waitForExit", "wait"); ok {
			base.WaitForExit = w
		}
		base.SaveVar = NormalizeTemplate(rawString(sa.Raw, "variableName", "outputVariable"))
		rep.TargetKind = "run_program"
		rep.Status = StatusPartial
		rep.Note = srcName + ": Run Program imported disabled for security; requires AllowRunProgram opt-in and step approval"
		return &base, rep, nil

	case (sa.Type.HasInt && (sa.Type.Int == 11001 || sa.Type.Int == 11002 || sa.Type.Int == 11008)) ||
		matchesAnySubType(srcType, "streamdeck.settitle", "streamdeck.setbackgroundcolor", "streamdeck.setvalue"):
		mapped, outRep := mapDeckVisualSubAction(base, rep, srcType, srcName, sa, sa.Raw)
		return mapped, outRep, nil

	case (sa.Type.HasInt && sa.Type.Int == 7001) ||
		matchesAnySubType(srcType,
			"discord.sendwebhook", "discord.basicwebhook", "senddiscordwebhook", "discordwebhook"):
		mapped, outRep := mapDiscordWebhookSubAction(base, rep, ancestorEnabled, srcName, sa.Raw, actCtx)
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
		return mapIfElseSubAction(base, rep, ancestorEnabled, actID, actName, sa, opts, actCtx)

	case (sa.Type.HasInt && sa.Type.Int == 128) ||
		matchesAnySubType(srcType, "core.logic.while", "while", "logic.while"):
		return mapWhileSubAction(base, rep, ancestorEnabled, actID, actName, sa, opts, actCtx)

	case (sa.Type.HasInt && sa.Type.Int == 124) ||
		matchesAnySubType(srcType, "core.logic.break", "break", "logic.break"):
		base.Kind = "break"
		rep.TargetKind = "break"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 4) ||
		matchesAnySubType(srcType, "core.actions.runaction", "runaction"):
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

	case (sa.Type.HasInt && sa.Type.Int == 1007) ||
		matchesAnySubType(srcType, "core.network.fetchurl", "fetchurl", "httprequest", "core.network.httprequest"):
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
		if pj, ok := rawBool(sa.Raw, "parseAsJson", "parseJson"); ok {
			base.ParseJSON = pj
		}
		rep.TargetKind = "http_request"
		applyRiskyStepQuarantine(
			&base,
			&rep,
			ancestorEnabled,
			strings.TrimSpace(base.URL) != "",
			"missing request URL; imported disabled",
			"imported disabled pending security review — verify URL/headers before enabling",
			actCtx,
		)
		return &base, rep, nil

	case (sa.Type.HasInt && (sa.Type.Int == 30 || sa.Type.Int == 33 || sa.Type.Int == 34 || sa.Type.Int == 38 || sa.Type.Int == 39 || sa.Type.Int == 43 || sa.Type.Int == 46)) ||
		strings.HasPrefix(srcType, "obs.") || strings.Contains(srcType, ".obs."):
		mapped, outRep := mapOBSSubAction(base, rep, srcType, srcName, sa, sa.Raw)
		return mapped, outRep, nil

	case sa.Type.HasInt && sa.Type.Int == 23:
		base.Kind = "platform_action"
		base.Platform = "twitch"
		base.Operation = "announcement"
		base.Text = NormalizeTemplate(rawString(sa.Raw, "text", "message"))
		base.AnnouncementColor = mapSBAnnouncementColor(sa.Raw)
		if useBot, ok := rawBool(sa.Raw, "useBot", "bot"); ok {
			if useBot {
				base.SendAs = "bot"
			} else {
				base.SendAs = "broadcaster"
			}
		}
		rep.TargetKind = "platform_action"
		rep.Status = StatusSupported
		return &base, rep, nil

	case (sa.Type.HasInt && sa.Type.Int == 20) ||
		matchesAnySubType(srcType,
			"twitch.moderation.timeoutuser", "twitch.moderation.banuser",
			"twitch.moderation.unbanuser", "twitch.moderation.deletemessage",
			"youtube.moderation.timeoutuser", "youtube.moderation.banuser", "youtube.moderation.deletemessage",
			"kick.moderation.timeoutuser", "kick.moderation.banuser",
			"kick.moderation.unbanuser", "kick.moderation.deletemessage",
			"moderation.timeout", "moderation.ban", "moderation.unban", "moderation.delete"):
		mapped, outRep := mapModerateSubAction(base, rep, srcType, sa, sa.Raw)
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

	case (sa.Type.HasInt && (sa.Type.Int == 12 || sa.Type.Int == 13 || sa.Type.Int == 14 || sa.Type.Int == 16 || sa.Type.Int == 17 || sa.Type.Int == 19 || sa.Type.Int == 22 || sa.Type.Int == 24 || sa.Type.Int == 28 || sa.Type.Int == 29 || sa.Type.Int == 52 || sa.Type.Int == 211 || sa.Type.Int == 500 || sa.Type.Int == 506 || sa.Type.Int == 550)) ||
		matchesAnySubType(srcType,
			"twitch.user.sendshoutout", "twitch.channel.createclip",
			"twitch.channel.createstreammarker", "twitch.channel.settitle",
			"twitch.channel.setcategory", "twitch.channel.setgame",
			"twitch.chat.sendwhisper",
			"twitch.moderation.warnuser",
			"twitch.moderation.addvip", "twitch.moderation.removevip",
			"twitch.moderation.addmoderator", "twitch.moderation.removemoderator",
			"twitch.polls.create", "twitch.polls.terminate", "twitch.polls.archive",
			"twitch.predictions.create", "twitch.predictions.resolve", "twitch.predictions.cancel", "twitch.predictions.lock",
			"twitch.rewards.updatecost", "twitch.rewards.updatetitle", "twitch.rewards.updateprompt",
			"twitch.rewards.updatecooldown", "twitch.rewards.updatebackgroundcolor",
			"twitch.rewards.setenabled", "twitch.rewards.setpaused", "twitch.rewards.updatereward",
			"twitch.rewards.groupsetenabled", "rewardgroupsetenabled",
			"enablereward", "disablereward", "pausereward", "unpausereward",
			"twitch.chat.clearchat", "clearchat",
			"twitch.chat.slowmode", "twitch.chat.emoteonly",
			"twitch.chat.followeronly", "twitch.chat.subonly", "twitch.chat.uniquechat",
			"twitch.moderation.shieldmode", "shieldmode",
			"twitch.channel.runcommercial", "runcommercial",
			"twitch.channel.startraid", "twitch.channel.cancelraid", "startraid", "cancelraid",
			"twitch.user.addrandomusers", "twitch.user.addpresentuser",
			"twitch.channel.addviewercount", "twitch.channel.getfollowercount", "twitch.user.getteaminfo",
			"youtube.broadcast.updatetitle", "youtube.channel.updatetitle",
			"youtube.broadcast.adbreak", "youtube.channel.adbreak", "youtube.adbreak",
			"kick.channel.adbreak", "kick.adbreak"):
		mapped, outRep := mapPlatformActionSubAction(base, rep, srcType, sa, sa.Raw)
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

func mapSetVarSubAction(base config.BotSubActionDef, rep SubActionReport, srcType, srcName string, raw map[string]any, isNumericGlobalSet bool) (*config.BotSubActionDef, SubActionReport) {
	scope := "arg"
	dest, hasDest := rawInt(raw, "destination")
	switch {
	case strings.Contains(srcType, "userglobal") || strings.Contains(srcType, "user") || (isNumericGlobalSet && hasDest && dest == 1):
		scope = "user_persistent"
	case isNumericGlobalSet || strings.Contains(srcType, "global"):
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
	case (sa.Type.HasInt && sa.Type.Int == 1) || matchesAnySubType(normType, "core.sounds.playsound", "playsound", "sound.play"):
		return "Play Sound"
	case (sa.Type.HasInt && sa.Type.Int == 5) || matchesAnySubType(normType, "core.fileio.readrandomlinefromfile", "readrandomlinefromfile", "readrandomline"):
		return "File I/O: Read Random Line"
	case (sa.Type.HasInt && sa.Type.Int == 6) || matchesAnySubType(normType, "core.system.runaprogram", "runaprogram", "runprogram"):
		return "Run a Program"
	case (sa.Type.HasInt && sa.Type.Int == 9) || matchesAnySubType(normType, "core.commands.setcommandstate", "setcommandstate", "enablecommand", "disablecommand"):
		return "Set Command State"
	case (sa.Type.HasInt && sa.Type.Int == 10) || matchesAnySubType(normType, "twitch.chat.sendmessage"):
		return "Twitch: Send Message"
	case (sa.Type.HasInt && sa.Type.Int == 12) || matchesAnySubType(normType, "twitch.chat.subonly"):
		return "Twitch: Subscriber-Only Mode"
	case (sa.Type.HasInt && sa.Type.Int == 13) || matchesAnySubType(normType, "twitch.chat.emoteonly"):
		return "Twitch: Emote-Only Mode"
	case (sa.Type.HasInt && sa.Type.Int == 14) || matchesAnySubType(normType, "twitch.chat.slowmode"):
		return "Twitch: Slow Mode"
	case (sa.Type.HasInt && sa.Type.Int == 16) || matchesAnySubType(normType, "twitch.channel.setgame", "twitch.channel.setcategory"):
		return "Twitch: Set Channel Game"
	case (sa.Type.HasInt && sa.Type.Int == 17) || matchesAnySubType(normType, "twitch.channel.createstreammarker"):
		return "Twitch: Create Stream Marker"
	case (sa.Type.HasInt && sa.Type.Int == 19) || matchesAnySubType(normType, "twitch.channel.runcommercial", "runcommercial"):
		return "Twitch: Run Commercial"
	case (sa.Type.HasInt && sa.Type.Int == 20) || matchesAnySubType(normType, "twitch.moderation.timeoutuser"):
		return "Twitch: Timeout User"
	case (sa.Type.HasInt && sa.Type.Int == 22) || matchesAnySubType(normType, "twitch.user.addrandomusers"):
		return "Twitch: Add Random Users"
	case (sa.Type.HasInt && sa.Type.Int == 23) || matchesAnySubType(normType, "twitch.chat.sendannouncement"):
		return "Twitch: Send Announcement"
	case (sa.Type.HasInt && sa.Type.Int == 24) || matchesAnySubType(normType, "twitch.channel.addviewercount"):
		return "Twitch: Add Viewer Count"
	case (sa.Type.HasInt && sa.Type.Int == 28) || matchesAnySubType(normType, "twitch.chat.followeronly"):
		return "Twitch: Follower-Only Mode"
	case (sa.Type.HasInt && sa.Type.Int == 29) || matchesAnySubType(normType, "twitch.user.sendshoutout"):
		return "Twitch: Send Shoutout"
	case (sa.Type.HasInt && sa.Type.Int == 3) || matchesAnySubType(normType, "core.fileio.writetofile", "writetofile", "core.fileio.appendtofile", "appendtofile"):
		return "File I/O: Write to File"
	case (sa.Type.HasInt && sa.Type.Int == 4) || matchesAnySubType(normType, "core.actions.runaction", "runaction"):
		return "Run Action"
	case (sa.Type.HasInt && sa.Type.Int == 8) || matchesAnySubType(normType, "core.timers.settimerstate", "settimerstate"):
		return "Set Timer State"
	case (sa.Type.HasInt && sa.Type.Int == 30):
		return "OBS: Set Source Visibility"
	case (sa.Type.HasInt && sa.Type.Int == 33):
		return "OBS: Set Streaming State"
	case (sa.Type.HasInt && sa.Type.Int == 34):
		return "OBS: Set Active Scene"
	case (sa.Type.HasInt && sa.Type.Int == 38):
		return "OBS: Set Browser Source URL"
	case (sa.Type.HasInt && sa.Type.Int == 39):
		return "OBS: Set GDI Text"
	case (sa.Type.HasInt && sa.Type.Int == 43):
		return "OBS: Get Current Scene"
	case (sa.Type.HasInt && sa.Type.Int == 46):
		return "OBS: Raw Request"
	case (sa.Type.HasInt && sa.Type.Int == 52) || matchesAnySubType(normType, "twitch.user.getteaminfo"):
		return "Twitch: Get Team Info for Target"
	case (sa.Type.HasInt && sa.Type.Int == 211) || matchesAnySubType(normType, "twitch.rewards.groupsetenabled", "rewardgroupsetenabled"):
		return "Twitch: Reward Group Set Enabled"
	case (sa.Type.HasInt && sa.Type.Int == 500) || matchesAnySubType(normType, "twitch.channel.startraid", "startraid"):
		return "Twitch: Start Raid"
	case (sa.Type.HasInt && sa.Type.Int == 506) || matchesAnySubType(normType, "twitch.channel.getfollowercount"):
		return "Twitch: Get Follower Count"
	case (sa.Type.HasInt && sa.Type.Int == 550) || matchesAnySubType(normType, "twitch.user.addpresentuser"):
		return "Twitch: Add Present User"
	case (sa.Type.HasInt && sa.Type.Int == 553) || matchesAnySubType(normType, "core.groups.addusertogroup", "addusertogroup"):
		return "Add User to Group"
	case (sa.Type.HasInt && sa.Type.Int == 558) || matchesAnySubType(normType, "core.groups.useringroup", "useringroup"):
		return "User in Group"
	case (sa.Type.HasInt && sa.Type.Int == 560) || matchesAnySubType(normType, "twitch.chat.replytomessage", "replytomessage"):
		return "Twitch: Reply to Message"
	case (sa.Type.HasInt && sa.Type.Int == 601) || matchesAnySubType(normType, "speakerbot.speak"):
		return "Speaker.bot: Speak"
	case (sa.Type.HasInt && sa.Type.Int == 1000) || matchesAnySubType(normType, "core.quotes.getquote", "getquote"):
		return "Quotes: Get Quote"
	case (sa.Type.HasInt && sa.Type.Int == 1004) || matchesAnySubType(normType, "core.actions.setactionstate", "setactionstate", "enableaction", "disableaction"):
		return "Set Action State"
	case (sa.Type.HasInt && sa.Type.Int == 1006) || matchesAnySubType(normType, "core.fileio.readlinesfromfile", "readlinesfromfile"):
		return "File I/O: Read Lines from File"
	case (sa.Type.HasInt && sa.Type.Int == 1007) || matchesAnySubType(normType, "core.network.fetchurl", "fetchurl"):
		return "Network: Fetch URL"
	case (sa.Type.HasInt && sa.Type.Int == 1013) || matchesAnySubType(normType, "core.commands.getcommands", "getcommands"):
		return "Commands: Get Commands"
	case (sa.Type.HasInt && sa.Type.Int == 1021) || matchesAnySubType(normType, "core.fileio.readspecificlinefromfile", "readspecificlinefromfile"):
		return "File I/O: Read Specific Line"
	case (sa.Type.HasInt && sa.Type.Int == 1023) || matchesAnySubType(normType, "core.system.inputdialog", "inputdialog"):
		return "Input Dialog"
	case (sa.Type.HasInt && sa.Type.Int == 1036) || matchesAnySubType(normType, "core.quotes.deletequote", "deletequote"):
		return "Quotes: Delete Quote"
	case (sa.Type.HasInt && sa.Type.Int == 1037) || matchesAnySubType(normType, "core.quotes.addquote", "addquote"):
		return "Quotes: Add Quote"
	case (sa.Type.HasInt && sa.Type.Int == 11001) || matchesAnySubType(normType, "streamdeck.settitle"):
		return "Stream Deck: Set Title"
	case (sa.Type.HasInt && sa.Type.Int == 11002) || matchesAnySubType(normType, "streamdeck.setbackgroundcolor"):
		return "Stream Deck: Set Background Color"
	case (sa.Type.HasInt && sa.Type.Int == 11008) || matchesAnySubType(normType, "streamdeck.setvalue"):
		return "Stream Deck: Set Value"
	case (sa.Type.HasInt && sa.Type.Int == 121) || matchesAnySubType(normType, "core.globals.globalget", "globalget", "getglobal"):
		if k := strings.TrimSpace(rawString(sa.Raw, "variableName", "globalName", "sourceVariable", "name", "key")); k != "" {
			return "Get Global Variable (" + k + ")"
		}
		return "Get Global Variable"
	case (sa.Type.HasInt && sa.Type.Int == 128) || matchesAnySubType(normType, "core.logic.while", "while", "logic.while"):
		lhs := NormalizeTemplate(rawString(sa.Raw, "input", "lhs", "variableName", "variable", "left"))
		rhs := NormalizeTemplate(rawString(sa.Raw, "value", "rhs", "compareValue", "right"))
		op := mapSBWhileOperator(rawString(sa.Raw, "operation", "operator", "condition"))
		if lhs != "" || rhs != "" {
			return fmt.Sprintf("While (%s %s %s)", lhs, op, rhs)
		}
		return "While"
	case (sa.Type.HasInt && sa.Type.Int == 1002) || matchesAnySubType(normType, "core.delay", "delay", "wait"):
		return "Delay"
	case (sa.Type.HasInt && sa.Type.Int == 1020) || matchesAnySubType(normType, "core.system.log", "core.log", "log"):
		return "System Log"
	case (sa.Type.HasInt && sa.Type.Int == 1024) || matchesAnySubType(normType, "core.system.toastnotification", "toastnotification", "toast"):
		if t := strings.TrimSpace(rawString(sa.Raw, "title")); t != "" {
			return "Toast Notification (" + t + ")"
		}
		return "Toast Notification"
	case (sa.Type.HasInt && sa.Type.Int == 1039) || matchesAnySubType(normType, "core.fileio.fileexists", "fileexists"):
		return "File Exists"
	case (sa.Type.HasInt && sa.Type.Int == 1040) || matchesAnySubType(normType, "core.fileio.folderexists", "folderexists"):
		return "Folder Exists"
	case (sa.Type.HasInt && sa.Type.Int == 7001) || matchesAnySubType(normType, "discord.basicwebhook", "discord.sendwebhook", "discordwebhook"):
		return "Discord: Basic Webhook"
	case (sa.Type.HasInt && sa.Type.Int == 1009) || matchesAnySubType(normType, "core.logic.comment", "comment"):
		preview := strings.Join(strings.Fields(rawString(sa.Raw, "comment", "text", "value", "message")), " ")
		if preview == "" {
			return "Comment"
		}
		if runes := []rune(preview); len(runes) > 60 {
			preview = string(runes[:60]) + "…"
		}
		return "Comment (" + preview + ")"
	case (sa.Type.HasInt && sa.Type.Int == 21) || matchesAnySubType(normType, "twitch.user.addbroadcasterinfo", "addbroadcasterinfo", "getbroadcasterinfo"):
		return "Twitch: Get Broadcaster Info"
	case (sa.Type.HasInt && sa.Type.Int == 50) || matchesAnySubType(normType, "twitch.user.addtargetinfo", "addtargetinfo", "getuserinfo"):
		return "Twitch: Add Target Info"
	case (sa.Type.HasInt && sa.Type.Int == 51) || matchesAnySubType(normType, "twitch.user.getfollowage", "twitch.user.getfollowageinfo", "getfollowage", "getfollowageinfo", "followage"):
		return "Twitch: Get Follow Age"
	case (sa.Type.HasInt && sa.Type.Int == 122) || matchesAnySubType(normType, "core.globals.globalset", "globalset", "setglobal"):
		if k := strings.TrimSpace(rawString(sa.Raw, "variableName", "name", "key", "varName")); k != "" {
			return "Set Global Variable (" + k + ")"
		}
		return "Set Global Variable"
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

func mapIfElseSubAction(base config.BotSubActionDef, rep SubActionReport, ancestorEnabled bool, actID, actName string, sa SBSubAction, opts MapOptions, actCtx *actionMapCtx) (*config.BotSubActionDef, SubActionReport, []ImportedCSharpScript) {
	lhs := NormalizeTemplate(rawString(sa.Raw, "input", "lhs", "variableName", "variable", "left"))
	if lhs != "" && !strings.Contains(lhs, "%") {
		lhs = "%" + lhs + "%"
	}
	rhs := NormalizeTemplate(rawString(sa.Raw, "value", "rhs", "compareValue", "right"))
	rawOp := strings.ToLower(strings.TrimSpace(rawString(sa.Raw, "operation", "operator", "condition")))
	op := mapSBOperator(rawOp)
	if op == "regex" || op == "not_regex" {
		rhs = strings.ReplaceAll(rhs, "(?I)", "(?i)")
	}
	ci := true
	if rawOp == "7" || rawOp == "8" {
		ci = true
	} else if caseSensitive, ok := rawBool(sa.Raw, "caseSensitive"); ok {
		ci = !caseSensitive
	} else if ignoreCase, ok := rawBool(sa.Raw, "ignoreCase"); ok {
		ci = ignoreCase
	}

	base.Kind = "if_else"
	base.LHS = lhs
	base.Operator = op
	base.RHS = rhs
	base.CaseInsensitive = &ci

	var childNotes []string
	var nestedCS []ImportedCSharpScript
	worst := StatusSupported
	unsupportedChildren := 0

	var hasBranchContainers bool
	for _, child := range sa.SubActions {
		if child.Type.HasInt && (child.Type.Int == 99901 || child.Type.Int == 99902) {
			hasBranchContainers = true
			break
		}
	}

	applyBranch := func(children []SBSubAction, branchPrefix string, containerEnabled bool) []config.BotSubActionDef {
		var branchIdx int
		branchEffective := ancestorEnabled && base.Enabled && containerEnabled
		cMapped, cReps, cScripts, cNotes := flattenAndMapSubActions(children, actID, actName, branchPrefix, branchEffective, opts, &branchIdx, actCtx)
		if !containerEnabled {
			for i := range cMapped {
				cMapped[i].Enabled = false
			}
		}
		nestedCS = append(nestedCS, cScripts...)
		mergeChildSubActionReports(cReps, &worst, &unsupportedChildren, &rep.Quarantined, &rep.DisabledByParent)
		childNotes = append(childNotes, cNotes...)
		return cMapped
	}

	if hasBranchContainers {
		for _, child := range sa.SubActions {
			switch {
			case child.Type.HasInt && child.Type.Int == 99901:
				base.ThenSubActions = append(base.ThenSubActions, applyBranch(child.SubActions, "Then", child.IsEnabled())...)
			case child.Type.HasInt && child.Type.Int == 99902:
				base.ElseSubActions = append(base.ElseSubActions, applyBranch(child.SubActions, "Else", child.IsEnabled())...)
			default:
				base.ThenSubActions = append(base.ThenSubActions, applyBranch([]SBSubAction{child}, "Then", true)...)
			}
		}
	} else if len(sa.SubActions) > 0 {
		base.ThenSubActions = append(base.ThenSubActions, applyBranch(sa.SubActions, "", true)...)
	}

	// Streamer.bot also supports actionId / trueActionId / falseActionId references on If/Else sub-actions,
	// using the nil GUID 00000000-0000-0000-0000-000000000000 when unset.
	if trueAct := rawString(sa.Raw, "trueActionId", "doActionId", "actionId"); isValidSBActionRef(trueAct) {
		base.ThenSubActions = append(base.ThenSubActions, config.BotSubActionDef{
			ID:             base.ID + "-then-run",
			Kind:           "run_action",
			Enabled:        true,
			TargetActionID: strings.TrimSpace(trueAct),
		})
	}
	if afterAct, hasAfter := rawInt(sa.Raw, "afterAction"); hasAfter && afterAct == 0 {
		base.ThenSubActions = append(base.ThenSubActions, config.BotSubActionDef{
			ID:      base.ID + "-then-break",
			Kind:    "break",
			Enabled: true,
		})
	}
	if falseAct := rawString(sa.Raw, "falseActionId", "elseActionId"); isValidSBActionRef(falseAct) {
		base.ElseSubActions = append(base.ElseSubActions, config.BotSubActionDef{
			ID:             base.ID + "-else-run",
			Kind:           "run_action",
			Enabled:        true,
			TargetActionID: strings.TrimSpace(falseAct),
		})
	}
	if falseAfter, hasFalseAfter := rawInt(sa.Raw, "falseAfterAction"); hasFalseAfter && falseAfter == 0 {
		base.ElseSubActions = append(base.ElseSubActions, config.BotSubActionDef{
			ID:      base.ID + "-else-break",
			Kind:    "break",
			Enabled: true,
		})
	}

	rep.TargetKind = "if_else"
	rep.Status = worst
	rep.UnsupportedChildren = unsupportedChildren
	if len(childNotes) > 0 {
		rep.Note = strings.Join(childNotes, "; ")
	}
	return &base, rep, nestedCS
}

func mapWhileSubAction(base config.BotSubActionDef, rep SubActionReport, ancestorEnabled bool, actID, actName string, sa SBSubAction, opts MapOptions, actCtx *actionMapCtx) (*config.BotSubActionDef, SubActionReport, []ImportedCSharpScript) {
	lhs := NormalizeTemplate(rawString(sa.Raw, "input", "lhs", "variableName", "variable", "left"))
	if lhs != "" && !strings.Contains(lhs, "%") {
		lhs = "%" + lhs + "%"
	}
	rhs := NormalizeTemplate(rawString(sa.Raw, "value", "rhs", "compareValue", "right"))
	rawOp := strings.ToLower(strings.TrimSpace(rawString(sa.Raw, "operation", "operator", "condition")))
	op := mapSBWhileOperator(rawOp)
	if op == "regex" || op == "not_regex" {
		rhs = strings.ReplaceAll(rhs, "(?I)", "(?i)")
	}
	ci := true
	if rawOp == "7" || rawOp == "8" {
		ci = true
	} else if caseSensitive, ok := rawBool(sa.Raw, "caseSensitive"); ok {
		ci = !caseSensitive
	} else if ignoreCase, ok := rawBool(sa.Raw, "ignoreCase"); ok {
		ci = ignoreCase
	}

	base.Kind = "while"
	base.LHS = lhs
	base.Operator = op
	base.RHS = rhs
	base.CaseInsensitive = &ci

	var branchIdx int
	cMapped, cReps, cScripts, cNotes := flattenAndMapSubActions(sa.SubActions, actID, actName, "While", ancestorEnabled && base.Enabled, opts, &branchIdx, actCtx)
	base.SubActions = cMapped

	worst := StatusSupported
	unsupportedChildren := 0
	mergeChildSubActionReports(cReps, &worst, &unsupportedChildren, &rep.Quarantined, &rep.DisabledByParent)

	rep.TargetKind = "while"
	rep.Status = worst
	rep.UnsupportedChildren = unsupportedChildren
	if len(cNotes) > 0 {
		rep.Note = strings.Join(cNotes, "; ")
	}
	return &base, rep, cScripts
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
	case "6", "9", "empty", "isempty":
		return "empty"
	case "7":
		return "eq"
	case "8":
		return "neq"
	case "notempty", "not_empty", "isnotempty":
		return "not_empty"
	default:
		return "eq"
	}
}

func mapSBWhileOperator(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "4":
		return "gt"
	case "5":
		return "lt"
	default:
		return mapSBOperator(raw)
	}
}

func mapSBAnnouncementColor(raw map[string]any) string {
	if n, ok := rawInt(raw, "color"); ok {
		switch n {
		case 1:
			return "blue"
		case 2:
			return "green"
		case 3:
			return "orange"
		case 4:
			return "purple"
		default:
			return "primary"
		}
	}
	return strings.ToLower(strings.TrimSpace(rawString(raw, "color")))
}

func containsDollarMath(s string) bool {
	return strings.Contains(strings.ToLower(s), "$math(")
}

func mapOBSSubAction(base config.BotSubActionDef, rep SubActionReport, srcType, srcName string, sa SBSubAction, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "obs"
	rep.TargetKind = "obs"
	scene := NormalizeTemplate(rawString(raw, "sceneName", "scene"))
	source := NormalizeTemplate(rawString(raw, "sourceName", "source"))
	filter := NormalizeTemplate(rawString(raw, "filterName", "filter"))
	input := NormalizeTemplate(rawString(raw, "inputName", "input", "sourceName", "source"))

	switch {
	case (sa.Type.HasInt && sa.Type.Int == 30):
		base.OBSOperation = "set_source_visible"
		base.OBSScene = scene
		base.OBSSource = source
		mode, vis := resolveSBNumericOBSVisibility(raw)
		base.OBSMode = mode
		base.OBSVisible = vis
		rep.Status = StatusSupported
		return &base, rep
	case (sa.Type.HasInt && sa.Type.Int == 33):
		base.OBSOperation = "toggle_stream"
		if stVal, ok := rawInt(raw, "state"); ok {
			switch stVal {
			case 0:
				base.OBSMode = "stop"
			case 1:
				base.OBSMode = "start"
			default:
				base.OBSMode = "toggle"
			}
		} else {
			base.OBSMode = "toggle"
		}
		rep.Status = StatusSupported
		return &base, rep
	case (sa.Type.HasInt && sa.Type.Int == 34):
		base.OBSOperation = "set_scene"
		base.OBSScene = scene
		rep.Status = StatusSupported
		return &base, rep
	case (sa.Type.HasInt && sa.Type.Int == 39):
		base.OBSOperation = "set_text"
		base.OBSScene = scene
		base.OBSSource = source
		base.OBSInput = input
		base.Text = NormalizeTemplate(rawString(raw, "text", "message"))
		rep.Status = StatusSupported
		return &base, rep
	case (sa.Type.HasInt && sa.Type.Int == 43):
		base.OBSOperation = "get_current_scene"
		rep.Status = StatusSupported
		return &base, rep
	case (sa.Type.HasInt && sa.Type.Int == 46):
		base.OBSOperation = "custom_request"
		reqType, reqData := parseSBObsRawPayload(raw)
		base.OBSRequestType = reqType
		base.OBSRequestData = NormalizeTemplate(reqData)
		base.Prefix = rawString(raw, "prefix")
		if rta, ok := rawBool(raw, "resultsToArgs"); ok {
			base.ParseJSON = rta
		}
		rep.Status = StatusSupported
		return &base, rep
	case (sa.Type.HasInt && sa.Type.Int == 38):
		base.OBSOperation = "custom_request"
		base.OBSRequestType = "SetInputSettings"
		reqURL := NormalizeTemplate(rawString(raw, "url", "browserUrl", "text", "value"))
		payload, _ := json.Marshal(map[string]any{
			"inputName": input,
			"inputSettings": map[string]any{
				"url": reqURL,
			},
		})
		base.OBSRequestData = string(payload)
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "setpreviewscene") || strings.Contains(srcType, "previewscene"):
		base.OBSOperation = "set_scene"
		base.OBSScene = scene
		base.OBSMode = "preview"
		rep.Status = StatusSupported
		return &base, rep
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
	case strings.Contains(srcType, "setbrowsersourceurl") || strings.Contains(srcType, "browserurl"):
		base.OBSOperation = "custom_request"
		base.OBSRequestType = "SetInputSettings"
		reqURL := NormalizeTemplate(rawString(raw, "url", "browserUrl", "text", "value"))
		payload, _ := json.Marshal(map[string]any{
			"inputName": input,
			"inputSettings": map[string]any{
				"url": reqURL,
			},
		})
		base.OBSRequestData = string(payload)
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "settransition") || strings.Contains(srcType, "setcurrentscenetransition"):
		base.OBSOperation = "set_transition"
		base.OBSTransition = NormalizeTemplate(rawString(raw, "transitionName", "transition", "name"))
		if dur, ok := rawInt(raw, "duration", "transitionDuration", "durationMs"); ok && dur > 0 {
			base.OBSDurationMs = dur
		}
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "studiomode"):
		base.OBSOperation = "studio_mode"
		if strings.Contains(srcType, "transition") || strings.Contains(rawString(raw, "action", "mode"), "transition") {
			base.OBSMode = "transition"
		} else {
			mode, _ := resolveOBSTriStateMode(raw, "state", "enabled", "enable", "disable", "toggle")
			base.OBSMode = mode
		}
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "resettransform"):
		base.OBSOperation = "reset_transform"
		base.OBSScene = scene
		base.OBSSource = source
		rep.Status = StatusSupported
		return &base, rep
	case strings.Contains(srcType, "setsourceposition") || strings.Contains(srcType, "setsourcescale") ||
		strings.Contains(srcType, "setsourcerotation") || strings.Contains(srcType, "settransform"):
		base.OBSOperation = "set_transform"
		base.OBSScene = scene
		base.OBSSource = source
		tr := &config.BotOBSTransform{}
		if v, ok := rawFloat(raw, "positionX", "x"); ok {
			tr.PositionX = &v
		}
		if v, ok := rawFloat(raw, "positionY", "y"); ok {
			tr.PositionY = &v
		}
		if v, ok := rawFloat(raw, "scaleX"); ok {
			tr.ScaleX = &v
		}
		if v, ok := rawFloat(raw, "scaleY"); ok {
			tr.ScaleY = &v
		}
		if v, ok := rawFloat(raw, "rotation", "angle"); ok {
			tr.Rotation = &v
		}
		base.OBSTransform = tr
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

// Streamer.bot numeric Set Source Visibility (type 30) uses 0=Visible/Show, 1=Hidden/Hide, 2=Toggle.
func resolveSBNumericOBSVisibility(raw map[string]any) (string, bool) {
	if stVal, ok := rawInt(raw, "state"); ok {
		switch stVal {
		case 0:
			return "show", true
		case 1:
			return "hide", false
		default:
			return "toggle", false
		}
	}
	return resolveOBSTriStateMode(raw, "state", "visible", "show", "hide", "toggle")
}

func mapModerateSubAction(base config.BotSubActionDef, rep SubActionReport, srcType string, sa SBSubAction, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "moderate"
	base.Platform = detectPlatformFromType(srcType, raw)
	base.Target = NormalizeTemplate(rawString(raw, "displayName", "userName", "specificId", "user", "target", "messageId"))
	base.Reason = NormalizeTemplate(rawString(raw, "reason"))
	if dur, ok := rawInt(raw, "duration", "durationSeconds"); ok && dur > 0 {
		base.DurationSeconds = dur
	}
	switch {
	case (sa.Type.HasInt && sa.Type.Int == 20) || strings.Contains(srcType, "timeout"):
		base.Operation = "timeout"
		if base.Target == "" {
			if tt, ok := rawInt(raw, "timeoutType"); ok && tt == 0 {
				base.Target = "%user%"
			}
		}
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

func mapPlatformActionSubAction(base config.BotSubActionDef, rep SubActionReport, srcType string, sa SBSubAction, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "platform_action"
	base.Platform = detectPlatformFromType(srcType, raw)
	switch {
	case sa.Type.HasInt && sa.Type.Int == 12:
		base.Operation = "chat_mode"
		if resolveSBNumericChatModeOn(raw) {
			base.Mode = "sub_on"
		} else {
			base.Mode = "sub_off"
		}
	case sa.Type.HasInt && sa.Type.Int == 13:
		base.Operation = "chat_mode"
		if resolveSBNumericChatModeOn(raw) {
			base.Mode = "emote_on"
		} else {
			base.Mode = "emote_off"
		}
	case sa.Type.HasInt && sa.Type.Int == 14:
		base.Operation = "chat_mode"
		if resolveSBNumericChatModeOn(raw) {
			base.Mode = "slow_on"
		} else {
			base.Mode = "slow_off"
		}
		if dur, ok := rawInt(raw, "duration", "delay", "seconds"); ok && dur > 0 {
			base.DurationSeconds = dur
		}
	case sa.Type.HasInt && sa.Type.Int == 28:
		base.Operation = "chat_mode"
		if resolveSBNumericChatModeOn(raw) {
			base.Mode = "follower_on"
		} else {
			base.Mode = "follower_off"
		}
		if dur, ok := rawInt(raw, "duration", "minutes"); ok && dur > 0 {
			base.DurationSeconds = dur
		}
	case sa.Type.HasInt && sa.Type.Int == 16:
		base.Operation = "update_channel_info"
		base.ChannelCategory = NormalizeTemplate(rawString(raw, "game", "category", "gameName"))
		if base.ChannelCategory == "" {
			if gid := strings.TrimSpace(rawString(raw, "gameId")); gid != "" {
				base.Mode = "game_id"
				base.ChannelCategory = NormalizeTemplate(gid)
			}
		}
	case sa.Type.HasInt && sa.Type.Int == 17:
		base.Operation = "stream_marker"
		base.Text = NormalizeTemplate(rawString(raw, "description", "text", "message"))
	case sa.Type.HasInt && sa.Type.Int == 19:
		base.Operation = "commercial"
		if dur, ok := rawInt(raw, "duration", "length", "seconds"); ok && dur > 0 {
			base.DurationSeconds = dur
		}
	case sa.Type.HasInt && sa.Type.Int == 22:
		base.Operation = "random_users"
		if cnt, ok := rawInt(raw, "count"); ok && cnt > 0 {
			base.Count = cnt
		} else {
			base.Count = 1
		}
	case sa.Type.HasInt && sa.Type.Int == 24:
		base.Operation = "viewer_count"
	case sa.Type.HasInt && sa.Type.Int == 29:
		base.Operation = "shoutout"
		base.Target = NormalizeTemplate(rawString(raw, "userLogin", "userName", "targetUser", "user", "target"))
	case sa.Type.HasInt && sa.Type.Int == 52:
		base.Operation = "team_info"
		base.Target = NormalizeTemplate(rawString(raw, "userLogin", "userName", "targetUser", "user", "target"))
	case sa.Type.HasInt && sa.Type.Int == 211:
		base.Operation = "toggle_reward_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
		base.Mode = resolveSBNumericEnableState(raw)
	case sa.Type.HasInt && sa.Type.Int == 500:
		base.Operation = "raid"
		base.Mode = "start"
		base.Target = NormalizeTemplate(rawString(raw, "userLogin", "userName", "targetUser", "user", "target"))
	case sa.Type.HasInt && sa.Type.Int == 506:
		base.Operation = "follower_count"
	case sa.Type.HasInt && sa.Type.Int == 550:
		base.Operation = "present_user"
		if idx, ok := rawInt(raw, "userIndex", "index", "count"); ok && idx >= 0 {
			base.Count = idx
		}
	case strings.Contains(srcType, "addrandomusers"):
		base.Operation = "random_users"
		if cnt, ok := rawInt(raw, "count"); ok && cnt > 0 {
			base.Count = cnt
		} else {
			base.Count = 1
		}
	case strings.Contains(srcType, "addpresentuser"):
		base.Operation = "present_user"
		if idx, ok := rawInt(raw, "userIndex", "index", "count"); ok && idx >= 0 {
			base.Count = idx
		}
	case strings.Contains(srcType, "addviewercount"):
		base.Operation = "viewer_count"
	case strings.Contains(srcType, "getfollowercount"):
		base.Operation = "follower_count"
	case strings.Contains(srcType, "getteaminfo"):
		base.Operation = "team_info"
		base.Target = NormalizeTemplate(rawString(raw, "userLogin", "userName", "targetUser", "user", "target"))
	case strings.Contains(srcType, "rewardgroupsetenabled") || strings.Contains(srcType, "rewards.groupsetenabled"):
		base.Operation = "toggle_reward_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
		base.Mode = resolveSBNumericEnableState(raw)
	case strings.Contains(srcType, "shoutout"):
		base.Operation = "shoutout"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
	case strings.Contains(srcType, "clip"):
		base.Operation = "create_clip"
	case strings.Contains(srcType, "marker"):
		base.Operation = "stream_marker"
		base.Text = NormalizeTemplate(rawString(raw, "description", "text", "message"))
	case strings.Contains(srcType, "sendwhisper"):
		base.Operation = "whisper"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
		base.Text = NormalizeTemplate(rawString(raw, "message", "text"))
	case strings.Contains(srcType, "warnuser"):
		base.Operation = "warn_user"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
		base.Reason = NormalizeTemplate(rawString(raw, "reason", "message", "text"))
	case strings.Contains(srcType, "addvip"):
		base.Operation = "add_vip"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
	case strings.Contains(srcType, "removevip"):
		base.Operation = "remove_vip"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
	case strings.Contains(srcType, "addmoderator"):
		base.Operation = "add_moderator"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
	case strings.Contains(srcType, "removemoderator"):
		base.Operation = "remove_moderator"
		base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
	case strings.Contains(srcType, "polls.create"):
		base.Operation = "create_poll"
		base.Text = NormalizeTemplate(rawString(raw, "title", "question", "name"))
		for _, ch := range rawStringSlice(raw, "choices", "options") {
			if nt := NormalizeTemplate(ch); nt != "" {
				base.ChannelTags = append(base.ChannelTags, nt)
			}
		}
		if dur, ok := rawInt(raw, "duration", "durationSeconds"); ok && dur > 0 {
			base.DurationSeconds = dur
		} else {
			base.DurationSeconds = 60
		}
	case strings.Contains(srcType, "polls.terminate") || strings.Contains(srcType, "polls.archive"):
		base.Operation = "end_poll"
		base.Target = NormalizeTemplate(rawString(raw, "pollId", "id"))
		if strings.Contains(srcType, "archive") {
			base.Mode = "ARCHIVED"
		} else {
			base.Mode = "TERMINATED"
		}
	case strings.Contains(srcType, "predictions.create"):
		base.Operation = "create_prediction"
		base.Text = NormalizeTemplate(rawString(raw, "title", "question", "name"))
		for _, ch := range rawStringSlice(raw, "outcomes", "options", "choices") {
			if nt := NormalizeTemplate(ch); nt != "" {
				base.ChannelTags = append(base.ChannelTags, nt)
			}
		}
		if dur, ok := rawInt(raw, "duration", "predictionWindow", "durationSeconds"); ok && dur > 0 {
			base.DurationSeconds = dur
		} else {
			base.DurationSeconds = 120
		}
	case strings.Contains(srcType, "predictions.resolve") || strings.Contains(srcType, "predictions.cancel") || strings.Contains(srcType, "predictions.lock"):
		base.Operation = "end_prediction"
		base.Target = NormalizeTemplate(rawString(raw, "predictionId", "id"))
		switch {
		case strings.Contains(srcType, "resolve"):
			base.Mode = "RESOLVED"
			base.Reason = NormalizeTemplate(rawString(raw, "winningOutcomeId", "winningId", "outcomeId"))
		case strings.Contains(srcType, "lock"):
			base.Mode = "LOCKED"
		default:
			base.Mode = "CANCELED"
		}
	case strings.Contains(srcType, "rewards.updatecost") || strings.Contains(srcType, "rewards.updatetitle") ||
		strings.Contains(srcType, "rewards.updateprompt") || strings.Contains(srcType, "rewards.updatecooldown") ||
		strings.Contains(srcType, "rewards.updatebackgroundcolor"):
		base.Operation = "update_reward"
		base.RewardID = NormalizeTemplate(rawString(raw, "rewardId", "rewardName", "title", "id"))
		switch {
		case strings.Contains(srcType, "updatecost"):
			base.Mode = "cost"
			if v, ok := rawInt(raw, "cost", "value"); ok {
				base.DurationSeconds = v
			}
		case strings.Contains(srcType, "updatetitle"):
			base.Mode = "title"
			base.Text = NormalizeTemplate(rawString(raw, "newTitle", "title", "value"))
		case strings.Contains(srcType, "updateprompt"):
			base.Mode = "prompt"
			base.Reason = NormalizeTemplate(rawString(raw, "prompt", "value"))
		case strings.Contains(srcType, "updatecooldown"):
			base.Mode = "cooldown"
			if v, ok := rawInt(raw, "cooldown", "value", "seconds"); ok {
				base.DurationSeconds = v
			}
		case strings.Contains(srcType, "updatebackgroundcolor"):
			base.Mode = "color"
			base.Value = NormalizeTemplate(rawString(raw, "backgroundColor", "color", "value"))
		}
	case strings.Contains(srcType, "reward"):
		base.Operation = "toggle_reward"
		base.RewardID = NormalizeTemplate(rawString(raw, "rewardId", "rewardName", "title", "id"))
		switch {
		case strings.Contains(srcType, "unpause"):
			base.Mode = "unpause"
		case strings.Contains(srcType, "pause"):
			if b, ok := rawBool(raw, "paused", "state"); ok && !b {
				base.Mode = "unpause"
			} else {
				base.Mode = "pause"
			}
		case strings.Contains(srcType, "disable"):
			base.Mode = "disable"
		case strings.Contains(srcType, "enable"):
			base.Mode = "enable"
		default:
			base.Mode, _ = resolveOBSTriStateMode(raw, "state", "enabled", "enable", "disable", "toggle")
		}
	case strings.Contains(srcType, "clearchat"):
		base.Operation = "clear_chat"
	case strings.Contains(srcType, "slowmode") || strings.Contains(srcType, "emoteonly") ||
		strings.Contains(srcType, "followeronly") || strings.Contains(srcType, "subonly") ||
		strings.Contains(srcType, "uniquechat"):
		base.Operation = "chat_mode"
		_, on := resolveOBSTriStateMode(raw, "state", "enabled", "on", "off", "toggle")
		if dur, ok := rawInt(raw, "duration", "delay", "seconds"); ok && dur > 0 {
			base.DurationSeconds = dur
		}
		prefix := "slow"
		switch {
		case strings.Contains(srcType, "emote"):
			prefix = "emote"
		case strings.Contains(srcType, "follower"):
			prefix = "follower"
		case strings.Contains(srcType, "subonly"):
			prefix = "sub"
		case strings.Contains(srcType, "unique"):
			prefix = "unique"
		}
		if on {
			base.Mode = prefix + "_on"
		} else {
			base.Mode = prefix + "_off"
		}
	case strings.Contains(srcType, "shieldmode"):
		base.Operation = "shield_mode"
		mode, _ := resolveOBSTriStateMode(raw, "state", "enabled", "on", "off", "toggle")
		if mode == "toggle" {
			mode = "on"
		}
		base.Mode = mode
	case strings.Contains(srcType, "commercial"):
		base.Operation = "commercial"
		if dur, ok := rawInt(raw, "length", "duration", "seconds"); ok && dur > 0 {
			base.DurationSeconds = dur
		}
	case strings.Contains(srcType, "adbreak"):
		base.Operation = "ad_break"
		if dur, ok := rawInt(raw, "length", "duration", "seconds"); ok && dur > 0 {
			base.DurationSeconds = dur
		}
	case strings.Contains(srcType, "raid"):
		base.Operation = "raid"
		if strings.Contains(srcType, "cancel") {
			base.Mode = "cancel"
		} else {
			base.Mode = "start"
			base.Target = NormalizeTemplate(rawString(raw, "userName", "targetUser", "user", "target"))
		}
	case strings.Contains(srcType, "youtube.broadcast") || strings.Contains(srcType, "youtube.channel"):
		base.Platform = "youtube"
		base.Operation = "update_broadcast"
		base.Text = NormalizeTemplate(rawString(raw, "title", "streamTitle", "text"))
		base.Reason = NormalizeTemplate(rawString(raw, "description"))
	default:
		base.Operation = "update_channel_info"
		base.Text = NormalizeTemplate(rawString(raw, "title", "streamTitle", "text"))
		base.ChannelCategory = NormalizeTemplate(rawString(raw, "category", "game", "gameName"))
		for _, tag := range rawStringSlice(raw, "tags") {
			if nt := NormalizeTemplate(tag); nt != "" {
				base.ChannelTags = append(base.ChannelTags, nt)
			}
		}
	}
	rep.TargetKind = "platform_action"
	rep.Status = StatusSupported
	return &base, rep
}

func mapFileIOSubAction(base config.BotSubActionDef, rep SubActionReport, ancestorEnabled bool, srcType, srcName string, sa SBSubAction, raw map[string]any, actCtx *actionMapCtx) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "file_io"
	base.FilePath = NormalizeTemplate(rawString(raw, "file", "filePath", "path", "fileName", "folder", "folderPath"))
	base.SaveVar = NormalizeTemplate(rawString(raw, "variableName", "destinationVariable", "outputVariable", "saveVar"))
	switch {
	case (sa.Type.HasInt && sa.Type.Int == 1039) || strings.Contains(srcType, "fileexists"):
		base.Operation = "file_exists"
		if base.SaveVar == "" {
			base.SaveVar = "fileExists"
		}
	case (sa.Type.HasInt && sa.Type.Int == 1040) || strings.Contains(srcType, "folderexists"):
		base.Operation = "folder_exists"
		if base.SaveVar == "" {
			base.SaveVar = "folderExists"
		}
	case (sa.Type.HasInt && sa.Type.Int == 5) || strings.Contains(srcType, "readrandomline"):
		base.Operation = "read_random_line"
		if cnt, ok := rawInt(raw, "count"); ok && cnt > 0 {
			base.Count = cnt
		}
		if base.SaveVar == "" {
			base.SaveVar = "randomLine"
		}
	case (sa.Type.HasInt && sa.Type.Int == 1021) || strings.Contains(srcType, "readspecificline"):
		base.Operation = "read_line"
		base.Value = NormalizeTemplate(rawString(raw, "count", "lineNumber", "line", "index", "value"))
	case (sa.Type.HasInt && sa.Type.Int == 1006) || strings.Contains(srcType, "readlines") || strings.Contains(srcType, "readfromfile"):
		base.Operation = "read_lines"
	default:
		app, _ := rawBool(raw, "append")
		if app || strings.Contains(srcType, "append") {
			base.Operation = "append_line"
		} else {
			base.Operation = "write_line"
		}
		base.Text = NormalizeTemplate(rawString(raw, "value", "text", "content", "line", "message"))
	}
	rep.TargetKind = "file_io"
	applyRiskyStepQuarantine(
		&base,
		&rep,
		ancestorEnabled,
		strings.TrimSpace(base.FilePath) != "",
		srcName+": missing file path; imported disabled",
		"imported disabled pending security review — verify file path before enabling",
		actCtx,
	)
	return &base, rep
}

func mapBotControlSubAction(base config.BotSubActionDef, rep SubActionReport, srcType, srcName string, sa SBSubAction, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "bot_control"
	rep.TargetKind = "bot_control"

	resolveMode := func() string {
		if strings.Contains(srcType, "disable") {
			return "disable"
		}
		if strings.Contains(srcType, "enable") {
			return "enable"
		}
		mode, _ := resolveOBSTriStateMode(raw, "state", "enabled", "enable", "disable", "toggle")
		return mode
	}

	switch {
	case sa.Type.HasInt && sa.Type.Int == 8:
		base.Operation = "set_timer_enabled"
		base.Target = NormalizeTemplate(rawString(raw, "timerId", "timerName", "name", "target"))
		base.Mode = resolveSBNumericEnableState(raw)
	case sa.Type.HasInt && sa.Type.Int == 9:
		base.Operation = "set_command_enabled"
		base.Target = NormalizeTemplate(rawString(raw, "commandId", "commandName", "command", "name", "target"))
		base.Mode = resolveSBNumericEnableState(raw)
	case sa.Type.HasInt && sa.Type.Int == 1004:
		base.Operation = "set_action_enabled"
		base.Target = NormalizeTemplate(rawString(raw, "actionId", "actionName", "name", "target"))
		base.Mode = resolveSBNumericEnableState(raw)
	case sa.Type.HasInt && sa.Type.Int == 553:
		base.Operation = "add_user_to_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
		base.Key = NormalizeTemplate(rawString(raw, "userLogin", "userName", "user", "targetUser"))
		base.Platform = detectPlatformFromType(srcType, raw)
	case sa.Type.HasInt && sa.Type.Int == 558:
		base.Operation = "user_in_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
		base.Key = NormalizeTemplate(rawString(raw, "userLogin", "userName", "user", "targetUser"))
		base.Platform = detectPlatformFromType(srcType, raw)
	case sa.Type.HasInt && sa.Type.Int == 1013:
		base.Operation = "get_commands"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group"))
		base.SaveVar = NormalizeTemplate(rawString(raw, "variableName", "destinationVariable", "saveVar"))
		if base.SaveVar == "" {
			base.SaveVar = "commands"
		}
	case strings.Contains(srcType, "actiongroup"):
		base.Operation = "set_action_group_enabled"
		base.Target = NormalizeTemplate(rawString(raw, "group", "groupName", "name", "target"))
		base.Mode = resolveMode()
	case strings.Contains(srcType, "actionstate") || strings.Contains(srcType, "enableaction") || strings.Contains(srcType, "disableaction"):
		base.Operation = "set_action_enabled"
		base.Target = NormalizeTemplate(rawString(raw, "actionId", "actionName", "name", "target"))
		base.Mode = resolveMode()
	case strings.Contains(srcType, "getcommands"):
		base.Operation = "get_commands"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group"))
		base.SaveVar = NormalizeTemplate(rawString(raw, "variableName", "destinationVariable", "saveVar"))
		if base.SaveVar == "" {
			base.SaveVar = "commands"
		}
	case strings.Contains(srcType, "command"):
		base.Operation = "set_command_enabled"
		base.Target = NormalizeTemplate(rawString(raw, "commandId", "commandName", "command", "name", "target"))
		base.Mode = resolveMode()
	case strings.Contains(srcType, "timer"):
		base.Operation = "set_timer_enabled"
		base.Target = NormalizeTemplate(rawString(raw, "timerId", "timerName", "name", "target"))
		base.Mode = resolveMode()
	case strings.Contains(srcType, "useringroup"):
		base.Operation = "user_in_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
		base.Key = NormalizeTemplate(rawString(raw, "userLogin", "userName", "user", "targetUser"))
		base.Platform = detectPlatformFromType(srcType, raw)
	case strings.Contains(srcType, "addusertogroup"):
		base.Operation = "add_user_to_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
		base.Key = NormalizeTemplate(rawString(raw, "userLogin", "userName", "user", "targetUser"))
		base.Platform = detectPlatformFromType(srcType, raw)
	case strings.Contains(srcType, "removeuserfromgroup"):
		base.Operation = "remove_user_from_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
		base.Key = NormalizeTemplate(rawString(raw, "userName", "user", "targetUser"))
		base.Platform = detectPlatformFromType(srcType, raw)
	case strings.Contains(srcType, "cleargroup"):
		base.Operation = "clear_group"
		base.Target = NormalizeTemplate(rawString(raw, "groupName", "group", "name"))
	case strings.Contains(srcType, "pauseallqueues"):
		base.Operation = "pause_all_queues"
	case strings.Contains(srcType, "resumeallqueues"):
		base.Operation = "resume_all_queues"
	case strings.Contains(srcType, "pausequeue"):
		base.Operation = "pause_queue"
		base.Target = NormalizeTemplate(rawString(raw, "queueId", "queueName", "queue", "name"))
	case strings.Contains(srcType, "clearqueue"):
		base.Operation = "resume_queue"
		base.Mode = "clear"
		base.Target = NormalizeTemplate(rawString(raw, "queueId", "queueName", "queue", "name"))
	case strings.Contains(srcType, "resumequeue"):
		base.Operation = "resume_queue"
		base.Target = NormalizeTemplate(rawString(raw, "queueId", "queueName", "queue", "name"))
	}

	if base.Operation == "" {
		rep.Status = StatusPartial
		rep.Note = srcName + ": unrecognized bot control operation"
		return &base, rep
	}
	rep.Status = StatusSupported
	return &base, rep
}

func mapDiscordWebhookSubAction(base config.BotSubActionDef, rep SubActionReport, ancestorEnabled bool, srcName string, raw map[string]any, actCtx *actionMapCtx) (*config.BotSubActionDef, SubActionReport) {
	webhookURL := NormalizeTemplate(rawString(raw, "webhookUrl", "url", "webhook"))
	content := NormalizeTemplate(rawString(raw, "content", "message", "text"))
	payload := map[string]any{
		"content": content,
	}
	if uname := NormalizeTemplate(rawString(raw, "username", "botName")); uname != "" {
		payload["username"] = uname
	}
	bodyBytes, _ := json.Marshal(payload)

	base.Kind = "http_request"
	base.Method = "POST"
	base.URL = webhookURL
	base.Headers = map[string]string{"Content-Type": "application/json"}
	base.Body = string(bodyBytes)
	rep.TargetKind = "http_request"
	applyRiskyStepQuarantine(
		&base,
		&rep,
		ancestorEnabled,
		strings.TrimSpace(webhookURL) != "",
		srcName+": Discord webhook URL is empty; imported disabled",
		"imported disabled pending security review — verify webhook URL before enabling",
		actCtx,
	)
	return &base, rep
}

const sbNilGUID = "00000000-0000-0000-0000-000000000000"

func isValidSBActionRef(id string) bool {
	trimmed := strings.TrimSpace(id)
	return trimmed != "" && trimmed != sbNilGUID
}

// resolveSBNumericEnableState maps Streamer.bot numeric tri-state (0=Enable, 1=Disable, 2=Toggle) to TownCrier mode.
func resolveSBNumericEnableState(raw map[string]any) string {
	if stVal, ok := rawInt(raw, "state"); ok {
		switch stVal {
		case 0:
			return "enable"
		case 1:
			return "disable"
		default:
			return "toggle"
		}
	}
	mode, _ := resolveOBSTriStateMode(raw, "state", "enabled", "enable", "disable", "toggle")
	return mode
}

// resolveSBNumericChatModeOn maps Streamer.bot numeric Twitch mode status (0=Enable, 1=Disable).
func resolveSBNumericChatModeOn(raw map[string]any) bool {
	if stVal, ok := rawInt(raw, "status"); ok {
		return stVal == 0
	}
	if b, ok := rawBool(raw, "enabled"); ok {
		return b
	}
	_, on := resolveOBSTriStateMode(raw, "state", "enabled", "on", "off", "toggle")
	return on
}

func parseSBObsRawPayload(raw map[string]any) (reqType, reqData string) {
	reqType = rawString(raw, "requestType", "request")
	reqData = rawString(raw, "requestData", "data", "payload")
	rawBlob := strings.TrimSpace(rawString(raw, "raw"))
	if rawBlob == "" {
		return reqType, reqData
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(rawBlob), &parsed) == nil && len(parsed) > 0 {
		if reqType == "" {
			reqType = rawString(parsed, "requestType", "request")
		}
		if reqData == "" {
			if rd, ok := parsed["requestData"]; ok && rd != nil {
				switch v := rd.(type) {
				case string:
					reqData = v
				default:
					if b, err := json.Marshal(v); err == nil {
						reqData = string(b)
					}
				}
			}
		}
		return reqType, reqData
	}
	if reqData == "" {
		reqData = rawBlob
	}
	return reqType, reqData
}

func mapQuoteSubAction(base config.BotSubActionDef, rep SubActionReport, srcType, srcName string, sa SBSubAction, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "quote"
	rep.TargetKind = "quote"
	switch {
	case (sa.Type.HasInt && sa.Type.Int == 1036) || strings.Contains(srcType, "deletequote"):
		base.Operation = "delete"
		base.Value = NormalizeTemplate(rawString(raw, "quoteId", "id", "value"))
	case (sa.Type.HasInt && sa.Type.Int == 1037) || strings.Contains(srcType, "addquote"):
		base.Operation = "add"
		qVar := strings.Trim(strings.TrimSpace(rawString(raw, "quoteVariable", "variableName")), "%")
		base.Key = qVar
		base.Text = NormalizeTemplate(rawString(raw, "quote", "text", "message"))
		if base.Text == "" && qVar != "" {
			base.Text = "%" + qVar + "%"
		}
	default: // 1000 Get Quote
		base.Operation = "get"
		qt, hasType := rawInt(raw, "quoteType")
		qID := NormalizeTemplate(rawString(raw, "quoteId", "id"))
		if (hasType && qt == 1) || (!hasType && qID != "" && qID != "0") {
			base.Mode = "by_id"
			base.Value = qID
		} else {
			base.Mode = "random"
		}
	}
	rep.Status = StatusSupported
	return &base, rep
}

func mapDeckVisualSubAction(base config.BotSubActionDef, rep SubActionReport, srcType, srcName string, sa SBSubAction, raw map[string]any) (*config.BotSubActionDef, SubActionReport) {
	base.Kind = "deck_visual"
	rep.TargetKind = "deck_visual"
	base.TargetActionID = strings.TrimSpace(rawString(raw, "buttonId", "actionId", "target"))
	dv := &config.BotDeckVisualDef{}
	if stVal, ok := rawInt(raw, "state"); ok {
		dv.State = stVal
	}
	switch {
	case (sa.Type.HasInt && sa.Type.Int == 11001) || strings.Contains(srcType, "settitle"):
		dv.Title = NormalizeTemplate(rawString(raw, "title", "text"))
	case (sa.Type.HasInt && sa.Type.Int == 11002) || strings.Contains(srcType, "setbackground"):
		dv.BackgroundColor = NormalizeTemplate(rawString(raw, "color", "backgroundColor"))
		if img := strings.TrimSpace(rawString(raw, "image")); img != "" && dv.BackgroundColor == "" {
			rep.Note = srcName + ": Stream Deck background image path cannot be imported; set a hex color or icon preset"
		}
	case (sa.Type.HasInt && sa.Type.Int == 11008) || strings.Contains(srcType, "setvalue"):
		dv.Subtitle = NormalizeTemplate(rawString(raw, "value", "text"))
	}
	base.DeckVisual = dv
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
	timerByID map[string]SBTimer,
	linkedTimerIDs map[string]bool,
) mappedTriggerResult {
	srcType := normalizeSBIdent(tr.Type.String())
	srcName := strings.TrimSpace(tr.Name)
	if srcName == "" {
		srcName = tr.Type.String()
	}
	if srcName == "" {
		srcName = fmt.Sprintf("Trigger %d", idx+1)
	}

	// Command trigger referencing an exported commandId (402 is Command Cooldown, handled below).
	if cmdID := strings.TrimSpace(tr.CommandID); cmdID != "" && (!tr.Type.HasInt || tr.Type.Int != 402) {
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

	// Timed Action trigger inline on an action or referencing an exported timerId.
	if (tr.Type.HasInt && tr.Type.Int == 701) ||
		matchesAnySubType(srcType, "core.timedaction", "core.timer", "timedaction", "timer") {
		if timerID := strings.TrimSpace(rawString(tr.Raw, "timerId", "timer_id")); timerID != "" {
			if sbTmr, ok := timerByID[timerID]; ok {
				linkedTimerIDs[timerID] = true
				mappedTimer := mapSBTimer(idx, sbTmr)
				mappedTimer.ActionID = actID
				dispName := strings.TrimSpace(sbTmr.Name)
				if dispName == "" {
					dispName = srcName
				}
				return mappedTriggerResult{
					timer: &mappedTimer,
					report: TriggerReport{
						SourceName:    dispName,
						SourceType:    tr.Type.String(),
						TargetSummary: fmt.Sprintf("Timer every %ds", mappedTimer.IntervalSeconds),
						Status:        StatusSupported,
					},
				}
			}
		}
		return buildInlineTimerResult(idx, actID, srcName, tr)
	}

	// Custom / Code event triggers.
	if matchesAnySubType(srcType, "core.custom", "general.custom", "customevent", "customcodeevent") {
		evName := rawString(tr.Raw, "eventName", "customEvent", "triggerName", "name")
		if evName == "" {
			evName = "custom"
		}
		return buildCustomTriggerResult(idx, actID, srcName, evName, tr)
	}

	// Numeric Streamer.bot 1.0.x EventType trigger IDs.
	if tr.Type.HasInt {
		if res, ok := mapNumericTrigger(idx, actID, srcName, tr); ok {
			return res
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
		case strings.Contains(srcType, "streamstarted") || strings.Contains(srcType, "streamstopped") || strings.Contains(srcType, "streamstatechanged"):
			obsKind = "StreamStateChanged"
		case strings.Contains(srcType, "recordstarted") || strings.Contains(srcType, "recordstopped") || strings.Contains(srcType, "recordstatechanged"):
			obsKind = "RecordStateChanged"
		case strings.Contains(srcType, "sceneitemenablestatechanged"):
			obsKind = "SceneItemEnableStateChanged"
		}
		if obsKind != "" {
			return buildOBSTriggerResult(idx, actID, srcName, obsKind, tr)
		}
	}

	// Platform event triggers (Twitch / YouTube / Kick).
	if plat, evKind, ok := mapPlatformTriggerKind(srcType); ok {
		return buildPlatformTriggerResult(idx, actID, srcName, plat, evKind, tr)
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

func buildInlineTimerResult(idx int, actID, srcName string, tr SBTrigger) mappedTriggerResult {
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

func buildCustomTriggerResult(idx int, actID, srcName, evName string, tr SBTrigger) mappedTriggerResult {
	trg := config.BotTriggerDef{
		ID:        fmt.Sprintf("%s-trg-%d", actID, idx+1),
		Name:      srcName,
		Enabled:   tr.IsEnabled(),
		Source:    "plugin_trigger",
		EventKind: evName,
		ActionID:  actID,
	}
	return mappedTriggerResult{
		trigger: &trg,
		report: TriggerReport{
			SourceName:    srcName,
			SourceType:    tr.Type.String(),
			TargetSummary: "Custom Trigger " + evName,
			Status:        StatusSupported,
		},
	}
}

func buildOBSTriggerResult(idx int, actID, srcName, obsKind string, tr SBTrigger) mappedTriggerResult {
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

func buildPlatformTriggerResult(idx int, actID, srcName, plat, evKind string, tr SBTrigger) mappedTriggerResult {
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

var sbNumericPlatformTriggers = map[int][2]string{
	// Twitch
	101: {"twitch", "follow"},
	102: {"twitch", "cheer"},
	103: {"twitch", "sub"},
	104: {"twitch", "resub"},
	105: {"twitch", "gift_sub"},
	106: {"twitch", "gift_sub"},
	107: {"twitch", "raid"},
	108: {"twitch", "hype_train_start"},
	111: {"twitch", "hype_train_end"},
	112: {"twitch", "redemption"},
	118: {"twitch", "stream_update"},
	120: {"twitch", "first_words"},
	124: {"twitch", "present_viewers"},
	133: {"twitch", "message"},
	136: {"twitch", "user_timed_out"},
	138: {"twitch", "announcement"},
	139: {"twitch", "ad_run"},
	141: {"twitch", "charity_donation"},
	145: {"twitch", "user_unbanned"},
	154: {"twitch", "stream_online"},
	155: {"twitch", "stream_offline"},
	159: {"twitch", "outgoing_raid"},
	173: {"twitch", "broadcaster_authenticated"},
	194: {"twitch", "redemption"},
	196: {"twitch", "redemption"},
	// YouTube
	4003: {"youtube", "message"},
	4006: {"youtube", "super_chat"},
	4007: {"youtube", "super_sticker"},
	4008: {"youtube", "sub"},
	4009: {"youtube", "resub"},
	4014: {"youtube", "gift_sub"},
	4015: {"youtube", "gift_sub"},
	4017: {"youtube", "present_viewers"},
	// Kick
	35009: {"kick", "present_viewers"},
	35010: {"kick", "message"},
	35011: {"kick", "follow"},
	35014: {"kick", "sub"},
	35015: {"kick", "resub"},
	35016: {"kick", "gift_sub"},
	35017: {"kick", "gift_sub"},
	35024: {"kick", "redemption"},
	35025: {"kick", "cheer"},
	// Donation integrations
	201:  {"streamlabs", "donation"},
	1201: {"streamelements", "donation"},
	7001: {"kofi", "donation"},
}

func mapNumericTrigger(idx int, actID, srcName string, tr SBTrigger) (mappedTriggerResult, bool) {
	switch tr.Type.Int {
	case 401:
		return mappedTriggerResult{
			report: TriggerReport{
				SourceName: srcName,
				SourceType: tr.Type.String(),
				Status:     StatusPartial,
				Note:       fmt.Sprintf("Trigger %q references missing command ID", srcName),
			},
		}, true
	case 402:
		return buildCustomTriggerResult(idx, actID, srcName, "command_cooldown", tr), true
	case 504:
		return buildCustomTriggerResult(idx, actID, srcName, "file_watcher", tr), true
	case 602:
		return buildCustomTriggerResult(idx, actID, srcName, "quote_show", tr), true
	case 803:
		return buildCustomTriggerResult(idx, actID, srcName, "ws_client_opened", tr), true
	case 804:
		return buildCustomTriggerResult(idx, actID, srcName, "ws_client_closed", tr), true
	case 805:
		return buildCustomTriggerResult(idx, actID, srcName, "ws_client_message", tr), true
	case 701:
		return buildInlineTimerResult(idx, actID, srcName, tr), true
	case 1, 18001, 18002:
		evName := rawString(tr.Raw, "eventName", "customEvent", "triggerName", "name")
		if evName == "" {
			evName = "custom"
		}
		return buildCustomTriggerResult(idx, actID, srcName, evName, tr), true
	case 14001:
		return buildOBSTriggerResult(idx, actID, srcName, "ObsConnected", tr), true
	case 14002:
		return buildOBSTriggerResult(idx, actID, srcName, "ObsDisconnected", tr), true
	case 14004:
		return buildOBSTriggerResult(idx, actID, srcName, "CurrentProgramSceneChanged", tr), true
	case 14005, 14006:
		return buildOBSTriggerResult(idx, actID, srcName, "StreamStateChanged", tr), true
	case 14007, 14008:
		return buildOBSTriggerResult(idx, actID, srcName, "RecordStateChanged", tr), true
	case 14003:
		obsKind := rawString(tr.Raw, "eventName", "eventType")
		if obsKind == "" {
			obsKind = "ObsEvent"
		}
		return buildOBSTriggerResult(idx, actID, srcName, obsKind, tr), true
	case 25009:
		return mappedTriggerResult{
			report: TriggerReport{
				SourceName: srcName,
				SourceType: tr.Type.String(),
				Status:     StatusPartial,
				Note:       fmt.Sprintf("Trigger %q (Trovo Present Viewers): Trovo is not a TownCrier platform", srcName),
			},
		}, true
	}
	if pair, ok := sbNumericPlatformTriggers[tr.Type.Int]; ok {
		return buildPlatformTriggerResult(idx, actID, srcName, pair[0], pair[1], tr), true
	}
	return mappedTriggerResult{}, false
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
	case strings.Contains(srcType, "announcement"):
		return platform, "announcement", true
	case strings.Contains(srcType, "follow"):
		return platform, "follow", true
	case strings.Contains(srcType, "resub"):
		return platform, "resub", true
	case strings.Contains(srcType, "giftsub") || strings.Contains(srcType, "giftbomb") ||
		strings.Contains(srcType, "massgift") || strings.Contains(srcType, "giftmembership"):
		return platform, "gift_sub", true
	case strings.Contains(srcType, "sub") || strings.Contains(srcType, "member"):
		return platform, "sub", true
	case strings.Contains(srcType, "cheer") || strings.Contains(srcType, "bits") || strings.Contains(srcType, "kicksgifted"):
		return platform, "cheer", true
	case strings.Contains(srcType, "charity"):
		return platform, "charity_donation", true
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
		Group:             strings.TrimSpace(cmd.Group),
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
	remappedCmdIDs := make(map[string]string)
	remappedTimerIDs := make(map[string]string)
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

	precomputedCmds := make(map[int][]config.BotCommandDef, len(selectedIndices))
	precomputedTimers := make(map[int][]config.BotTimerDef, len(selectedIndices))
	for _, idx := range selectedIndices {
		item := res.Actions[idx]
		newActID := remappedActionIDs[item.Action.ID]
		for _, cmd := range item.Commands {
			c := cmd
			c.ID = uniqueBotID("sb-cmd", cmd.ID, usedCmdIDs)
			c.ActionID = newActID
			if sel.EnableImportedCommands {
				c.Enabled = true
			}
			if cmd.ID != "" {
				remappedCmdIDs[cmd.ID] = c.ID
			}
			precomputedCmds[idx] = append(precomputedCmds[idx], c)
		}
		for _, tmr := range item.Timers {
			t := tmr
			t.ID = uniqueBotID("sb-tmr", tmr.ID, usedTmrIDs)
			t.ActionID = newActID
			if tmr.ID != "" {
				remappedTimerIDs[tmr.ID] = t.ID
			}
			precomputedTimers[idx] = append(precomputedTimers[idx], t)
		}
	}
	var precomputedStandaloneCmds []config.BotCommandDef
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
			if cmd.ID != "" {
				remappedCmdIDs[cmd.ID] = c.ID
			}
			precomputedStandaloneCmds = append(precomputedStandaloneCmds, c)
		}
	}
	var precomputedStandaloneTimers []config.BotTimerDef
	if sel.IncludeStandaloneTimers {
		for _, tmr := range res.StandaloneTimers {
			t := tmr
			t.ID = uniqueBotID("sb-tmr", tmr.ID, usedTmrIDs)
			if target, ok := remappedActionIDs[t.ActionID]; ok {
				t.ActionID = target
			}
			if tmr.ID != "" {
				remappedTimerIDs[tmr.ID] = t.ID
			}
			precomputedStandaloneTimers = append(precomputedStandaloneTimers, t)
		}
	}

	hasSelectedScripts := false
	for _, idx := range selectedIndices {
		if len(res.Actions[idx].CSharpScripts) > 0 {
			hasSelectedScripts = true
			break
		}
	}
	var (
		usedScriptIDs             map[string]bool
		fpByID                    map[string]string
		remappedByFamily          map[csharpFamilyKey]string
		precomputedScripts        map[int][]config.BotCSharpScriptDef
		perActionScriptMap        map[int]map[string]string
		packageScriptMap          map[string]string
		ambiguousPackageScriptIDs map[string]bool
	)

	if hasSelectedScripts {
		packageScriptMap = make(map[string]string)
		ambiguousPackageScriptIDs = make(map[string]bool)
		type scriptLoc struct {
			actionIdx int
			scriptIdx int
		}
		scriptFPs := make(map[scriptLoc]string)

		// Detect source-level C# ID ambiguity across the ENTIRE package (regardless of partial selection)
		// so deselecting one conflicting action cannot silently make the other appear unambiguous.
		pkgFPByID := make(map[string]string)
		for i := range res.Actions {
			for ambigID := range res.Actions[i].AmbiguousCSharpIDs {
				ambiguousPackageScriptIDs[ambigID] = true
			}
			for si, cs := range res.Actions[i].CSharpScripts {
				if strings.TrimSpace(cs.Code) == "" || strings.TrimSpace(cs.ID) == "" {
					continue
				}
				fp := csharpScriptFingerprint(cs.Code, cs.References)
				scriptFPs[scriptLoc{actionIdx: i, scriptIdx: si}] = fp
				if cs.GeneratedID && strings.TrimSpace(cs.SourceID) == "" {
					continue
				}
				origID := strings.TrimSpace(cs.SourceID)
				if origID == "" {
					origID = strings.TrimSpace(cs.ID)
				}
				if prevFP, seen := pkgFPByID[origID]; seen && prevFP != fp {
					ambiguousPackageScriptIDs[origID] = true
				} else if !seen {
					pkgFPByID[origID] = fp
				}
			}
		}

		usedScriptIDs = make(map[string]bool, len(cfg.CSharpScripts))
		fpByID = make(map[string]string, len(cfg.CSharpScripts))
		remappedByFamily = make(map[csharpFamilyKey]string)
		scriptNextSuffix := make(map[string]int)
		precomputedScripts = make(map[int][]config.BotCSharpScriptDef, len(selectedIndices))
		perActionScriptMap = make(map[int]map[string]string, len(selectedIndices))
		for _, cs := range cfg.CSharpScripts {
			usedScriptIDs[cs.ID] = true
			fp := csharpScriptFingerprint(cs.Code, cs.References)
			indexExistingCSharpScript(cs.ID, fp, fpByID, remappedByFamily)
		}
		// Reserve IDs referenced by existing actions so importing a new script with a removed ID
		// cannot silently reactivate a dangling C# plugin step.
		for _, act := range cfg.Actions {
			collectReferencedCSharpIDs(act.SubActions, usedScriptIDs)
		}

		for _, idx := range selectedIndices {
			item := res.Actions[idx]
			newActID := remappedActionIDs[item.Action.ID]
			for si, cs := range item.CSharpScripts {
				if strings.TrimSpace(cs.Code) == "" || strings.TrimSpace(cs.ID) == "" {
					continue
				}
				origID := strings.TrimSpace(cs.SourceID)
				if origID == "" {
					origID = strings.TrimSpace(cs.ID)
				}
				isGenerated := cs.GeneratedID || (cs.SourceID != "" && cs.SourceID != cs.ID)
				scriptActID := cs.ActionID
				if remapped, ok := remappedActionIDs[scriptActID]; ok {
					scriptActID = remapped
				} else if scriptActID == "" {
					scriptActID = newActID
				}
				if perActionScriptMap[idx] == nil {
					perActionScriptMap[idx] = make(map[string]string)
				}
				fp := scriptFPs[scriptLoc{actionIdx: idx, scriptIdx: si}]
				var (
					finalID string
					reused  bool
				)
				if fpByID[origID] == fp {
					finalID, reused = origID, true
				} else if id, ok := remappedByFamily[csharpFamilyKey{origID: origID, fp: fp}]; ok {
					finalID, reused = id, true
				}
				if !reused {
					finalID = uniqueBotIDWithCursor("sb-cs", origID, usedScriptIDs, scriptNextSuffix)
					def := config.BotCSharpScriptDef{
						ID:         finalID,
						Name:       cs.SubActionName,
						ActionID:   scriptActID,
						ActionName: item.Action.Name,
						Code:       cs.Code,
						References: slices.Clone(cs.References),
					}
					precomputedScripts[idx] = append(precomputedScripts[idx], def)
					fpByID[finalID] = fp
					key := csharpFamilyKey{origID: origID, fp: fp}
					if _, set := remappedByFamily[key]; !set {
						remappedByFamily[key] = finalID
					}
				}
				perActionScriptMap[idx][cs.ID] = finalID
				if !isGenerated {
					if prev, exists := packageScriptMap[origID]; exists && prev != finalID {
						ambiguousPackageScriptIDs[origID] = true
						delete(packageScriptMap, origID)
					} else if !ambiguousPackageScriptIDs[origID] {
						packageScriptMap[origID] = finalID
					}
				}
			}
		}
	}

	for _, idx := range selectedIndices {
		item := res.Actions[idx]
		newActID := remappedActionIDs[item.Action.ID]

		quarantinedDisabled := 0
		rctx := subActionRemapCtx{
			actionIDs:           remappedActionIDs,
			cmdIDs:              remappedCmdIDs,
			timerIDs:            remappedTimerIDs,
			localScriptIDs:      perActionScriptMap[idx],
			packageScriptIDs:    packageScriptMap,
			ambiguousMethodIDs:  ambiguousPackageScriptIDs,
			quarantinedSubIDs:   item.QuarantinedSubIDs,
			enableRiskySteps:    sel.EnableImportedNetworkAndFileIO,
			quarantinedDisabled: &quarantinedDisabled,
		}
		clonedAct := item.Action
		clonedAct.ID = newActID
		clonedAct.SubActions = remapSubActions(item.Action.SubActions, newActID, rctx)
		cfg.Actions = append(cfg.Actions, clonedAct)
		summary.ActionsAdded++
		summary.ImportedActionIDs = append(summary.ImportedActionIDs, newActID)
		summary.QuarantinedSteps += quarantinedDisabled
		boundCS := countBoundCSharpSubActions(clonedAct.SubActions)
		if skipped := len(item.CSharpScripts) - boundCS; skipped > 0 {
			summary.CSharpSkipped += skipped
		}
		if addedScripts := precomputedScripts[idx]; len(addedScripts) > 0 {
			cfg.CSharpScripts = append(cfg.CSharpScripts, addedScripts...)
			summary.ScriptsAdded += len(addedScripts)
		}

		for _, c := range precomputedCmds[idx] {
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
		for _, tmr := range precomputedTimers[idx] {
			cfg.Timers = append(cfg.Timers, tmr)
			summary.TimersAdded++
		}
	}

	if sel.IncludeStandaloneCommands {
		for _, c := range precomputedStandaloneCmds {
			cfg.Commands = append(cfg.Commands, c)
			summary.CommandsAdded++
		}
	}

	if sel.IncludeStandaloneTimers {
		for _, t := range precomputedStandaloneTimers {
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

func collectReferencedCSharpIDs(subs []config.BotSubActionDef, used map[string]bool) {
	for _, sa := range subs {
		if sa.Kind == "plugin_action" && (sa.PluginActionID == "run_csharp_script" || sa.PluginActionID == "run_csharp_method") {
			if id := strings.TrimSpace(sa.Params["script_id"]); id != "" {
				used[id] = true
			}
		}
		collectReferencedCSharpIDs(sa.ThenSubActions, used)
		collectReferencedCSharpIDs(sa.ElseSubActions, used)
		collectReferencedCSharpIDs(sa.SubActions, used)
	}
}

func countBoundCSharpSubActions(subs []config.BotSubActionDef) int {
	n := 0
	for _, sa := range subs {
		if sa.Kind == "plugin_action" && (sa.PluginActionID == "run_csharp_script" || sa.PluginActionID == "run_csharp_method") && strings.TrimSpace(sa.Params["script_id"]) != "" {
			n++
		}
		n += countBoundCSharpSubActions(sa.ThenSubActions)
		n += countBoundCSharpSubActions(sa.ElseSubActions)
		n += countBoundCSharpSubActions(sa.SubActions)
	}
	return n
}

type csharpFamilyKey struct {
	origID string
	fp     string
}

type subActionRemapCtx struct {
	actionIDs           map[string]string
	cmdIDs              map[string]string
	timerIDs            map[string]string
	localScriptIDs      map[string]string
	packageScriptIDs    map[string]string
	ambiguousMethodIDs  map[string]bool
	quarantinedSubIDs   map[string]bool
	enableRiskySteps    bool
	quarantinedDisabled *int
}

func canonicalizeCSharpRefs(refs []string) []string {
	if len(refs) == 0 {
		return nil
	}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func csharpScriptFingerprint(code string, refs []string) string {
	h := sha256.New()
	writeLP := func(s string) {
		_, _ = fmt.Fprintf(h, "%d:", len(s))
		_, _ = h.Write([]byte(s))
	}
	writeLP(code)
	canon := canonicalizeCSharpRefs(refs)
	_, _ = fmt.Fprintf(h, "|%d:", len(canon))
	for _, r := range canon {
		writeLP(r)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func indexExistingCSharpScript(id, fp string, fpByID map[string]string, remappedByFamily map[csharpFamilyKey]string) {
	fpByID[id] = fp
	base, ok := strings.CutPrefix(id, "sb-cs-")
	if !ok || base == "" {
		return
	}
	exactKey := csharpFamilyKey{origID: base, fp: fp}
	if _, set := remappedByFamily[exactKey]; !set {
		remappedByFamily[exactKey] = id
	}
	if lastDash := strings.LastIndexByte(base, '-'); lastDash > 0 {
		suffix := base[lastDash+1:]
		if n, err := strconv.Atoi(suffix); err == nil && n >= 2 && strconv.Itoa(n) == suffix {
			numKey := csharpFamilyKey{origID: base[:lastDash], fp: fp}
			if _, set := remappedByFamily[numKey]; !set {
				remappedByFamily[numKey] = id
			}
		}
	}
}

func remapSubActions(src []config.BotSubActionDef, actID string, rctx subActionRemapCtx) []config.BotSubActionDef {
	if len(src) == 0 {
		return nil
	}
	out := make([]config.BotSubActionDef, len(src))
	for i, sa := range src {
		c := sa
		c.ID = fmt.Sprintf("%s-sa-%d", actID, i+1)
		if sa.Kind == "http_request" || sa.Kind == "file_io" {
			eligible := rctx.quarantinedSubIDs[sa.ID]
			c.Enabled = rctx.enableRiskySteps && eligible
			if eligible && !c.Enabled && rctx.quarantinedDisabled != nil {
				*rctx.quarantinedDisabled++
			}
		}
		if sa.Headers != nil {
			c.Headers = maps.Clone(sa.Headers)
		}
		if sa.Params != nil {
			c.Params = maps.Clone(sa.Params)
		}
		if sa.Kind == "plugin_action" && (sa.PluginActionID == "run_csharp_script" || sa.PluginActionID == "run_csharp_method") {
			rawID := ""
			if c.Params != nil {
				rawID = strings.TrimSpace(c.Params["script_id"])
			}
			var (
				remapped string
				ok       bool
			)
			if rawID != "" {
				if sa.PluginActionID == "run_csharp_script" {
					remapped, ok = rctx.localScriptIDs[rawID]
				} else if !rctx.ambiguousMethodIDs[rawID] {
					remapped, ok = rctx.packageScriptIDs[rawID]
				}
			}
			if ok {
				c.Params["script_id"] = remapped
			} else {
				// Fail closed on any missing, unresolved, or ambiguous reference so it cannot bind to an unrelated script.
				if c.Params == nil {
					c.Params = make(map[string]string)
				}
				c.Params["script_id"] = ""
				c.Enabled = false
			}
		}
		if sa.TargetActionID != "" {
			if remapped, ok := rctx.actionIDs[sa.TargetActionID]; ok {
				c.TargetActionID = remapped
			}
		}
		if sa.Kind == "bot_control" && sa.Target != "" {
			switch sa.Operation {
			case "set_timer_enabled":
				if remapped, ok := rctx.timerIDs[sa.Target]; ok {
					c.Target = remapped
				}
			case "set_command_enabled":
				if remapped, ok := rctx.cmdIDs[sa.Target]; ok {
					c.Target = remapped
				}
			case "set_action_enabled":
				if remapped, ok := rctx.actionIDs[sa.Target]; ok {
					c.Target = remapped
				}
			}
		}
		c.ThenSubActions = remapSubActions(sa.ThenSubActions, c.ID+"-then", rctx)
		c.ElseSubActions = remapSubActions(sa.ElseSubActions, c.ID+"-else", rctx)
		c.SubActions = remapSubActions(sa.SubActions, c.ID+"-sub", rctx)
		out[i] = c
	}
	return out
}

func uniqueBotID(prefix, preferred string, used map[string]bool) string {
	return uniqueBotIDWithCursor(prefix, preferred, used, nil)
}

func uniqueBotIDWithCursor(prefix, preferred string, used map[string]bool, nextSuffix map[string]int) string {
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
	start := 2
	if nextSuffix != nil && nextSuffix[candidate] > start {
		start = nextSuffix[candidate]
	}
	for n := start; ; n++ {
		numbered := fmt.Sprintf("%s-%d", candidate, n)
		if !used[numbered] {
			used[numbered] = true
			if nextSuffix != nil {
				nextSuffix[candidate] = n + 1
			}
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
