package ui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const subActionClipboardFormat = "towncrier.subactions.v1"

type subActionClipboardPayload struct {
	Format        string                      `json:"format"`
	Version       int                         `json:"version"`
	Steps         []config.BotSubActionDef    `json:"steps"`
	CSharpScripts []config.BotCSharpScriptDef `json:"csharp_scripts,omitempty"`
}

func cloneSubActionClipboardPayload(p subActionClipboardPayload) subActionClipboardPayload {
	out := subActionClipboardPayload{
		Format:  p.Format,
		Version: p.Version,
		Steps:   config.CloneSubActions(p.Steps),
	}
	if len(p.CSharpScripts) > 0 {
		out.CSharpScripts = make([]config.BotCSharpScriptDef, len(p.CSharpScripts))
		for i, sc := range p.CSharpScripts {
			out.CSharpScripts[i] = config.CloneCSharpScript(sc)
		}
	}
	return out
}

func buildSubActionClipboardPayload(cfg config.BotAutomationConfig, steps []config.BotSubActionDef) subActionClipboardPayload {
	clonedSteps := config.CloneSubActions(steps)
	scriptByID := make(map[string]config.BotCSharpScriptDef, len(cfg.CSharpScripts))
	for _, sc := range cfg.CSharpScripts {
		if id := strings.TrimSpace(sc.ID); id != "" {
			scriptByID[id] = sc
		}
	}

	var bundled []config.BotCSharpScriptDef
	seenScripts := make(map[string]bool)
	var collectScripts func(items []config.BotSubActionDef)
	collectScripts = func(items []config.BotSubActionDef) {
		for _, sa := range items {
			if isCSharpSidecarStep(sa) {
				if sid := strings.TrimSpace(sa.Params["script_id"]); sid != "" && !seenScripts[sid] {
					if sc, ok := scriptByID[sid]; ok {
						seenScripts[sid] = true
						bundled = append(bundled, config.CloneCSharpScript(sc))
					}
				}
			}
			if len(sa.ThenSubActions) > 0 {
				collectScripts(sa.ThenSubActions)
			}
			if len(sa.ElseSubActions) > 0 {
				collectScripts(sa.ElseSubActions)
			}
			if len(sa.SubActions) > 0 {
				collectScripts(sa.SubActions)
			}
		}
	}
	collectScripts(clonedSteps)

	return subActionClipboardPayload{
		Format:        subActionClipboardFormat,
		Version:       1,
		Steps:         clonedSteps,
		CSharpScripts: bundled,
	}
}

func encodeSubActionClipboardPayload(p subActionClipboardPayload) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeSubActionClipboardPayload(raw string) (subActionClipboardPayload, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return subActionClipboardPayload{}, false
	}
	var p subActionClipboardPayload
	if err := json.Unmarshal([]byte(trimmed), &p); err != nil {
		return subActionClipboardPayload{}, false
	}
	if p.Format != subActionClipboardFormat || p.Version != 1 || len(p.Steps) == 0 {
		return subActionClipboardPayload{}, false
	}
	return cloneSubActionClipboardPayload(p), true
}

func prepareClonedSubActionsForInsert(
	cfg *config.BotAutomationConfig,
	actionID, actionName string,
	payload subActionClipboardPayload,
) []config.BotSubActionDef {
	prepared := config.CloneSubActions(payload.Steps)

	bundledByID := make(map[string]config.BotCSharpScriptDef, len(payload.CSharpScripts))
	for _, sc := range payload.CSharpScripts {
		if id := strings.TrimSpace(sc.ID); id != "" {
			bundledByID[id] = sc
		}
	}

	existingByID := make(map[string]config.BotCSharpScriptDef)
	if cfg != nil {
		for _, sc := range cfg.CSharpScripts {
			if id := strings.TrimSpace(sc.ID); id != "" {
				existingByID[id] = sc
			}
		}
	}

	var walk func(items []config.BotSubActionDef)
	walk = func(items []config.BotSubActionDef) {
		for i := range items {
			sa := &items[i]
			sa.ID = newBotItemID("step")

			if isCSharpSidecarStep(*sa) && cfg != nil {
				origScriptID := strings.TrimSpace(sa.Params["script_id"])
				switch strings.TrimSpace(sa.PluginActionID) {
				case "run_csharp_script":
					src, found := bundledByID[origScriptID]
					if !found && origScriptID != "" {
						src, found = existingByID[origScriptID]
					}
					if found || origScriptID != "" || strings.TrimSpace(sa.Params["code"]) != "" {
						newScriptID := newBotItemID("cs")
						var clonedScript config.BotCSharpScriptDef
						if found {
							clonedScript = config.CloneCSharpScript(src)
						} else {
							clonedScript = config.BotCSharpScriptDef{
								Name: strings.TrimSpace(sa.Params["script_name"]),
								Code: sa.Params["code"],
							}
						}
						clonedScript.ID = newScriptID
						clonedScript.ActionID = actionID
						clonedScript.ActionName = actionName
						cfg.CSharpScripts = append(cfg.CSharpScripts, clonedScript)
						existingByID[newScriptID] = clonedScript
						if sa.Params == nil {
							sa.Params = make(map[string]string)
						}
						sa.Params["script_id"] = newScriptID
					}
				case "run_csharp_method":
					if origScriptID != "" {
						if _, exists := existingByID[origScriptID]; !exists {
							if bundled, ok := bundledByID[origScriptID]; ok {
								restored := config.CloneCSharpScript(bundled)
								restored.ID = origScriptID
								cfg.CSharpScripts = append(cfg.CSharpScripts, restored)
								existingByID[origScriptID] = restored
							}
						}
					}
				}
			}

			if len(sa.ThenSubActions) > 0 {
				walk(sa.ThenSubActions)
			}
			if len(sa.ElseSubActions) > 0 {
				walk(sa.ElseSubActions)
			}
			if len(sa.SubActions) > 0 {
				walk(sa.SubActions)
			}
		}
	}
	walk(prepared)
	return prepared
}

func canInsertSubActionsAt(act *config.BotActionDef, dstPath []subActionBranchRef, steps []config.BotSubActionDef) bool {
	if act == nil || len(steps) == 0 {
		return false
	}
	cur := &act.SubActions
	for _, seg := range dstPath {
		if cur == nil || seg.stepIdx < 0 || seg.stepIdx >= len(*cur) {
			return false
		}
		parent := &(*cur)[seg.stepIdx]
		if parent.Kind != "if_else" {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(seg.branch)) {
		case "then":
			cur = &parent.ThenSubActions
		case "else":
			cur = &parent.ElseSubActions
		default:
			return false
		}
	}
	for _, st := range steps {
		if len(dstPath)+subActionSubtreeDepth(st) > maxSubActionNestingDepth {
			return false
		}
	}
	return true
}

func insertSubActionsAt(
	cfg *config.BotAutomationConfig,
	actIdx int,
	dstPath []subActionBranchRef,
	insertIdx int,
	payload subActionClipboardPayload,
) (int, bool) {
	if cfg == nil || actIdx < 0 || actIdx >= len(cfg.Actions) {
		return 0, false
	}
	act := &cfg.Actions[actIdx]
	if !canInsertSubActionsAt(act, dstPath, payload.Steps) {
		return 0, false
	}
	prepared := prepareClonedSubActionsForInsert(cfg, act.ID, act.Name, payload)
	if len(prepared) == 0 {
		return 0, false
	}
	dstSlice, ok := resolveSubActionSlice(act, dstPath)
	if !ok {
		return 0, false
	}
	idx := len(*dstSlice)
	if insertIdx >= 0 && insertIdx <= len(*dstSlice) {
		idx = insertIdx
	}
	*dstSlice = slices.Insert(*dstSlice, idx, prepared...)
	return len(prepared), true
}

func (v *BotTabView) copySubActionsToClipboard(steps []config.BotSubActionDef) bool {
	if len(steps) == 0 {
		return false
	}
	payload := buildSubActionClipboardPayload(v.currentConfig().Bot, steps)
	cp := cloneSubActionClipboardPayload(payload)
	v.copiedSubActions = &cp

	if appInst := fyne.CurrentApp(); appInst != nil && appInst.Clipboard() != nil {
		if raw, err := encodeSubActionClipboardPayload(payload); err == nil {
			appInst.Clipboard().SetContent(raw)
		}
	}

	switch {
	case len(steps) == 1 && isPlainCommentStep(steps[0]):
		v.reportStatus("Copied comment to clipboard.")
	case len(steps) > 1 && isPlainCommentStep(steps[0]):
		v.reportStatus(fmt.Sprintf("Copied comment (%d steps) to clipboard.", len(steps)))
	case len(steps) == 1:
		v.reportStatus("Copied step to clipboard: " + truncateConfirmPreview(v.summarizeSubAction(v.currentConfig().Bot, steps[0]), 60))
	default:
		v.reportStatus(fmt.Sprintf("Copied %d steps to clipboard.", len(steps)))
	}
	return true
}

func (v *BotTabView) readSubActionsClipboard() (subActionClipboardPayload, bool) {
	if appInst := fyne.CurrentApp(); appInst != nil && appInst.Clipboard() != nil {
		if p, ok := decodeSubActionClipboardPayload(appInst.Clipboard().Content()); ok {
			return p, true
		}
	}
	if v.copiedSubActions != nil && len(v.copiedSubActions.Steps) > 0 {
		return cloneSubActionClipboardPayload(*v.copiedSubActions), true
	}
	return subActionClipboardPayload{}, false
}

func (v *BotTabView) hasPasteableSubActions() bool {
	_, ok := v.readSubActionsClipboard()
	return ok
}

func (v *BotTabView) duplicateSubActionRange(
	actIdx int,
	actionID string,
	path []subActionBranchRef,
	firstID string,
	startIdx, count int,
	isCommentBlock bool,
) {
	if count <= 0 {
		count = 1
	}
	curPath := slices.Clone(path)
	inserted := 0
	var dupLabel string

	_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
		aIdx := findActionIndexByID(cfg, actionID, actIdx)
		if aIdx < 0 {
			return
		}
		sl, ok := resolveSubActionSlice(&cfg.Actions[aIdx], curPath)
		if !ok {
			return
		}
		curStart := findItemIndexByID(*sl, firstID, startIdx, func(s config.BotSubActionDef) string { return s.ID })
		if curStart < 0 || curStart >= len(*sl) {
			return
		}
		curEnd := min(curStart+count, len(*sl))
		if isCommentBlock {
			curEnd = min(plainCommentRunEnd(*sl, curStart), curStart+count)
		}
		if curEnd <= curStart {
			return
		}
		srcSteps := (*sl)[curStart:curEnd]
		if !canInsertSubActionsAt(&cfg.Actions[aIdx], curPath, srcSteps) {
			return
		}
		payload := buildSubActionClipboardPayload(*cfg, srcSteps)
		n, ok := insertSubActionsAt(cfg, aIdx, curPath, curEnd, payload)
		if ok {
			inserted = n
			v.expandAncestorsForPath(cfg.Actions[aIdx].ID, &cfg.Actions[aIdx], curPath)
			if n == 1 && len(payload.Steps) == 1 && !isPlainCommentStep(payload.Steps[0]) {
				dupLabel = truncateConfirmPreview(v.summarizeSubAction(*cfg, payload.Steps[0]), 60)
			}
		}
	})

	switch {
	case inserted == 0:
		v.reportStatus("Could not duplicate step.")
	case isCommentBlock:
		v.reportStatus("Duplicated comment.")
	case dupLabel != "":
		v.reportStatus("Duplicated step: " + dupLabel)
	default:
		v.reportStatus(fmt.Sprintf("Duplicated %d step(s).", inserted))
	}
}

func (v *BotTabView) pasteSubActionsAt(actIdx int, actionID string, path []subActionBranchRef, insertIdx int) {
	payload, ok := v.readSubActionsClipboard()
	if !ok {
		v.reportStatus("Clipboard does not contain a copied TownCrier sub-action.")
		return
	}
	curPath := slices.Clone(path)
	inserted := 0
	rejectedDepth := false

	_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
		aIdx := findActionIndexByID(cfg, actionID, actIdx)
		if aIdx < 0 {
			return
		}
		if !canInsertSubActionsAt(&cfg.Actions[aIdx], curPath, payload.Steps) {
			rejectedDepth = true
			return
		}
		n, did := insertSubActionsAt(cfg, aIdx, curPath, insertIdx, payload)
		if did {
			inserted = n
			v.expandAncestorsForPath(cfg.Actions[aIdx].ID, &cfg.Actions[aIdx], curPath)
		}
	})

	if rejectedDepth {
		v.reportStatus(fmt.Sprintf("Cannot paste here: exceeds maximum If/Else nesting depth (%d).", maxSubActionNestingDepth))
		return
	}
	if inserted == 0 {
		v.reportStatus("Could not paste sub-action.")
		return
	}
	branchLbl := branchDisplayLabel(curPath)
	if len(curPath) > 0 {
		v.reportStatus(fmt.Sprintf("Pasted %d step(s) into %s.", inserted, branchLbl))
	} else {
		v.reportStatus(fmt.Sprintf("Pasted %d step(s).", inserted))
	}
}

func (v *BotTabView) pasteSubActionsAfter(
	actIdx int,
	actionID string,
	path []subActionBranchRef,
	firstID string,
	startIdx, count int,
	isCommentBlock bool,
) {
	payload, ok := v.readSubActionsClipboard()
	if !ok {
		v.reportStatus("Clipboard does not contain a copied TownCrier sub-action.")
		return
	}
	if count <= 0 {
		count = 1
	}
	curPath := slices.Clone(path)
	inserted := 0
	rejectedDepth := false

	_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
		aIdx := findActionIndexByID(cfg, actionID, actIdx)
		if aIdx < 0 {
			return
		}
		if !canInsertSubActionsAt(&cfg.Actions[aIdx], curPath, payload.Steps) {
			rejectedDepth = true
			return
		}
		sl, slOK := resolveSubActionSlice(&cfg.Actions[aIdx], curPath)
		if !slOK {
			return
		}
		curStart := findItemIndexByID(*sl, firstID, startIdx, func(s config.BotSubActionDef) string { return s.ID })
		insertIdx := -1
		if curStart >= 0 && curStart < len(*sl) {
			curEnd := min(curStart+count, len(*sl))
			if isCommentBlock {
				curEnd = min(plainCommentRunEnd(*sl, curStart), curStart+count)
			}
			insertIdx = curEnd
		}
		n, did := insertSubActionsAt(cfg, aIdx, curPath, insertIdx, payload)
		if did {
			inserted = n
			v.expandAncestorsForPath(cfg.Actions[aIdx].ID, &cfg.Actions[aIdx], curPath)
		}
	})

	if rejectedDepth {
		v.reportStatus(fmt.Sprintf("Cannot paste here: exceeds maximum If/Else nesting depth (%d).", maxSubActionNestingDepth))
		return
	}
	if inserted == 0 {
		v.reportStatus("Could not paste sub-action.")
		return
	}
	if len(curPath) > 0 {
		v.reportStatus(fmt.Sprintf("Pasted %d step(s) into %s.", inserted, branchDisplayLabel(curPath)))
	} else {
		v.reportStatus(fmt.Sprintf("Pasted %d step(s).", inserted))
	}
}

type subActionContextWrapper struct {
	widget.BaseWidget
	content   fyne.CanvasObject
	onContext func(fyne.Position)
}

var _ fyne.SecondaryTappable = (*subActionContextWrapper)(nil)

func newSubActionContextWrapper(content fyne.CanvasObject, onContext func(fyne.Position)) *subActionContextWrapper {
	w := &subActionContextWrapper{
		content:   content,
		onContext: onContext,
	}
	w.ExtendBaseWidget(w)
	return w
}

func (w *subActionContextWrapper) TappedSecondary(ev *fyne.PointEvent) {
	if ev != nil && w.onContext != nil {
		w.onContext(ev.AbsolutePosition)
	}
}

func (w *subActionContextWrapper) MinSize() fyne.Size {
	if w.content == nil {
		return fyne.NewSize(0, 0)
	}
	return w.BaseWidget.MinSize()
}

func (w *subActionContextWrapper) CreateRenderer() fyne.WidgetRenderer {
	if w.content == nil {
		return widget.NewSimpleRenderer(canvas.NewRectangle(color.Transparent))
	}
	return widget.NewSimpleRenderer(w.content)
}

type subActionRowMenuOpts struct {
	isCommentBlock bool
	onDuplicate    func()
	onCopy         func()
	onPasteAfter   func()
	onEdit         func()
	onDelete       func()
}

func (v *BotTabView) buildSubActionRowMenu(opts subActionRowMenuOpts) *fyne.Menu {
	dupItem := fyne.NewMenuItem("Duplicate", opts.onDuplicate)
	dupItem.Icon = theme.ContentAddIcon()

	copyLbl := "Copy Step"
	if opts.isCommentBlock {
		copyLbl = "Copy Comment"
	}
	copyItem := fyne.NewMenuItem(copyLbl, opts.onCopy)
	copyItem.Icon = theme.ContentCopyIcon()

	pasteItem := fyne.NewMenuItem("Paste Step After", opts.onPasteAfter)
	pasteItem.Icon = theme.ContentPasteIcon()
	pasteItem.Disabled = !v.hasPasteableSubActions()

	editItem := fyne.NewMenuItem("Edit…", opts.onEdit)
	editItem.Icon = theme.DocumentCreateIcon()

	delItem := fyne.NewMenuItem("Delete", opts.onDelete)
	delItem.Icon = resIconTrashMuted

	return fyne.NewMenu(
		"",
		editItem,
		fyne.NewMenuItemSeparator(),
		dupItem,
		copyItem,
		pasteItem,
		fyne.NewMenuItemSeparator(),
		delItem,
	)
}

func (v *BotTabView) showSubActionRowMenuAt(pos fyne.Position, opts subActionRowMenuOpts) {
	if v.window == nil || v.window.Canvas() == nil {
		return
	}
	menu := v.buildSubActionRowMenu(opts)
	widget.ShowPopUpMenuAtPosition(menu, v.window.Canvas(), pos)
}
