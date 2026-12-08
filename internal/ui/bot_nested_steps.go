package ui

import (
	"context"
	"fmt"
	"image/color"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	maxSubActionNestingDepth      = 6
	subActionDragDeadzonePx  float32 = 6.0
)

type subActionBranchRef struct {
	stepIdx int
	branch  string // "then" or "else"
}

type subActionLoc struct {
	path    []subActionBranchRef
	stepIdx int
}

type subActionMoveTarget struct {
	path      []subActionBranchRef
	insertIdx int
	label     string
	group     string
}

type subActionAnchorRect struct {
	x             float32
	y             float32
	width         float32
	height        float32
	path          []subActionBranchRef
	stepIdx       int
	isEmptyBranch bool
	isHeader      bool
	branchLabel   string
}

type subActionDropSlot struct {
	x         float32
	y         float32
	width     float32
	path      []subActionBranchRef
	insertIdx int
	label     string
}

type subActionRegisteredAnchor struct {
	obj           fyne.CanvasObject
	tailObj       fyne.CanvasObject
	path          []subActionBranchRef
	stepIdx       int
	isEmptyBranch bool
	isHeader      bool
	branchLabel   string
}

type subActionDragController struct {
	view     *BotTabView
	actIdx   int
	actionID string
	action   config.BotActionDef
	anchors  []subActionRegisteredAnchor
}

func newSubActionDragController(v *BotTabView, actIdx int, actionID string, act config.BotActionDef) *subActionDragController {
	return &subActionDragController{
		view:     v,
		actIdx:   actIdx,
		actionID: actionID,
		action:   act,
	}
}

func (c *subActionDragController) registerRow(path []subActionBranchRef, stepIdx int, branchLabel string, rowObj, tailObj fyne.CanvasObject) {
	if c == nil || rowObj == nil {
		return
	}
	c.anchors = append(c.anchors, subActionRegisteredAnchor{
		obj:         rowObj,
		tailObj:     tailObj,
		path:        slices.Clone(path),
		stepIdx:     stepIdx,
		branchLabel: branchLabel,
	})
}

func (c *subActionDragController) registerHeader(path []subActionBranchRef, branchLabel string, hdrObj fyne.CanvasObject) {
	if c == nil || hdrObj == nil {
		return
	}
	c.anchors = append(c.anchors, subActionRegisteredAnchor{
		obj:         hdrObj,
		path:        slices.Clone(path),
		isHeader:    true,
		branchLabel: branchLabel,
	})
}

func (c *subActionDragController) registerEmptyBranch(path []subActionBranchRef, branchLabel string, emptyObj fyne.CanvasObject) {
	if c == nil || emptyObj == nil {
		return
	}
	c.anchors = append(c.anchors, subActionRegisteredAnchor{
		obj:           emptyObj,
		path:          slices.Clone(path),
		isEmptyBranch: true,
		branchLabel:   branchLabel,
	})
}

func (c *subActionDragController) snapshotRects() ([]subActionAnchorRect, bool) {
	if c == nil || c.view == nil || c.view.actionsDragLayer == nil {
		return nil, false
	}
	layerPos, ok := c.view.dragCanvasPos(c.view.actionsDragLayer)
	if !ok {
		return nil, false
	}
	layerSz := c.view.actionsDragLayer.Size()
	if layerSz.IsZero() && c.view.actionsDetailScroll != nil {
		layerSz = c.view.actionsDetailScroll.Size()
	}
	rects := make([]subActionAnchorRect, 0, len(c.anchors))
	for _, a := range c.anchors {
		pos, posOK := c.view.dragCanvasPos(a.obj)
		if !posOK {
			continue
		}
		rel := pos.Subtract(layerPos)
		sz := a.obj.Size()
		h := sz.Height
		if h <= 0 {
			h = a.obj.MinSize().Height
		}
		w := sz.Width
		if w <= 0 {
			w = layerSz.Width - rel.X - 8
		}
		if a.tailObj != nil {
			if tailPos, tailOK := c.view.dragCanvasPos(a.tailObj); tailOK {
				tailRel := tailPos.Subtract(layerPos)
				tailH := a.tailObj.Size().Height
				if tailH <= 0 {
					tailH = a.tailObj.MinSize().Height
				}
				tailBottom := tailRel.Y + tailH
				if tailBottom-rel.Y > h {
					h = tailBottom - rel.Y
				}
			}
		}
		if layerSz.Height > 0 && (rel.Y+h < 0 || rel.Y > layerSz.Height) {
			continue
		}
		rects = append(rects, subActionAnchorRect{
			x:             rel.X,
			y:             rel.Y,
			width:         w,
			height:        h,
			path:          slices.Clone(a.path),
			stepIdx:       a.stepIdx,
			isEmptyBranch: a.isEmptyBranch,
			isHeader:      a.isHeader,
			branchLabel:   a.branchLabel,
		})
	}
	return rects, len(rects) > 0
}

type subActionDragHandle struct {
	widget.Label
	ctrl    *subActionDragController
	path    []subActionBranchRef
	stepIdx int

	dragging    bool
	moved       bool
	hasStartPos bool
	startPos    fyne.Position
	accumDist   float32
	handleRelY  float32
	slots       []subActionDropSlot
	hasTarget   bool
	targetSlot  subActionDropSlot
}

var (
	_ fyne.Draggable     = (*subActionDragHandle)(nil)
	_ desktop.Cursorable = (*subActionDragHandle)(nil)
	_ desktop.Hoverable  = (*subActionDragHandle)(nil)
)

func newSubActionDragHandle(ctrl *subActionDragController, path []subActionBranchRef, stepIdx int) *subActionDragHandle {
	h := &subActionDragHandle{
		ctrl:    ctrl,
		path:    slices.Clone(path),
		stepIdx: stepIdx,
	}
	h.Text = "≡"
	h.Alignment = fyne.TextAlignCenter
	h.TextStyle = fyne.TextStyle{Bold: true}
	h.ExtendBaseWidget(h)
	return h
}

func (h *subActionDragHandle) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

func (h *subActionDragHandle) MouseIn(*desktop.MouseEvent) {
	if h.ctrl != nil && h.ctrl.view != nil && h.ctrl.view.showTooltip != nil {
		h.ctrl.view.showTooltip(h, "Drag to reorder or move into/out of If/Else branches", true)
	}
}

func (h *subActionDragHandle) MouseMoved(*desktop.MouseEvent) {}

func (h *subActionDragHandle) MouseOut() {
	if h.ctrl != nil && h.ctrl.view != nil && h.ctrl.view.showTooltip != nil {
		h.ctrl.view.showTooltip(h, "", false)
	}
}

func (h *subActionDragHandle) Dragged(ev *fyne.DragEvent) {
	if ev == nil || h.ctrl == nil || h.ctrl.view == nil {
		return
	}
	if !h.dragging {
		h.dragging = true
		h.moved = false
		h.hasTarget = false
		h.accumDist = 0
		h.startPos = ev.Position
		h.hasStartPos = true
		if h.ctrl.view.showTooltip != nil {
			h.ctrl.view.showTooltip(h, "", false)
		}

		if layerPos, lOK := h.ctrl.view.dragCanvasPos(h.ctrl.view.actionsDragLayer); lOK {
			if hPos, hOK := h.ctrl.view.dragCanvasPos(h); hOK {
				h.handleRelY = hPos.Y - layerPos.Y
			}
		}
		if rects, rOK := h.ctrl.snapshotRects(); rOK {
			src := subActionLoc{path: h.path, stepIdx: h.stepIdx}
			actCopy := h.ctrl.action
			h.slots = buildSubActionDropSlots(&actCopy, src, rects)
		}
	}

	stepDist := float32(math.Hypot(float64(ev.Dragged.DX), float64(ev.Dragged.DY)))
	if stepDist > 0 {
		h.accumDist += stepDist
	} else if h.hasStartPos {
		d := float32(math.Hypot(float64(ev.Position.X-h.startPos.X), float64(ev.Position.Y-h.startPos.Y)))
		if d > h.accumDist {
			h.accumDist = d
		}
	}
	if h.accumDist < subActionDragDeadzonePx {
		return
	}
	h.moved = true
	if len(h.slots) == 0 {
		h.hasTarget = false
		h.ctrl.view.hideSubActionDragOverlay()
		return
	}

	pointerRelY := h.handleRelY + ev.Position.Y
	slot, ok := findClosestDropSlot(h.slots, pointerRelY)
	if !ok {
		h.hasTarget = false
		h.ctrl.view.hideSubActionDragOverlay()
		return
	}
	h.hasTarget = true
	h.targetSlot = slot
	h.ctrl.view.showSubActionDragIndicator(slot.x, slot.y, slot.width, slot.label)
}

func (h *subActionDragHandle) DragEnd() {
	wasMoved := h.dragging && h.moved
	hasTarget := h.hasTarget
	slot := h.targetSlot

	h.dragging = false
	h.moved = false
	h.hasStartPos = false
	h.accumDist = 0
	h.slots = nil
	h.hasTarget = false

	if h.ctrl == nil || h.ctrl.view == nil {
		return
	}
	h.ctrl.view.hideSubActionDragOverlay()
	if !wasMoved || !hasTarget {
		return
	}

	src := subActionLoc{path: slices.Clone(h.path), stepIdx: h.stepIdx}
	actID := h.ctrl.actionID
	hintIdx := h.ctrl.actIdx
	v := h.ctrl.view

	moved := false
	_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
		aIdx := findActionIndexByID(cfg, actID, hintIdx)
		if aIdx < 0 {
			return
		}
		adjPath, _ := adjustMoveDstPath(src, slot.path, slot.insertIdx)
		if moveSubAction(&cfg.Actions[aIdx], src, slot.path, slot.insertIdx) {
			moved = true
			v.expandAncestorsForPath(cfg.Actions[aIdx].ID, &cfg.Actions[aIdx], adjPath)
		}
	})
	if moved {
		v.reportStatus("✓ Moved step: " + slot.label)
	}
}

func (v *BotTabView) initActionsDragLayer() {
	v.actionsDragLine = canvas.NewRectangle(colorSkyBlue)
	v.actionsDragDot = canvas.NewRectangle(colorSkyBlue)
	v.actionsDragBadgeBg = canvas.NewRectangle(colorSlateSurface)
	v.actionsDragBadgeBg.StrokeColor = colorSkyBlue
	v.actionsDragBadgeBg.StrokeWidth = 1
	v.actionsDragBadgeBg.CornerRadius = 4
	v.actionsDragBadgeTxt = canvas.NewText("", colorChromeWhite)
	v.actionsDragBadgeTxt.TextSize = 11
	v.actionsDragBadgeTxt.TextStyle = fyne.TextStyle{Bold: true}
	v.actionsDragBadge = container.NewStack(
		v.actionsDragBadgeBg,
		newPaddingBox(6, 2, 6, 2, v.actionsDragBadgeTxt),
	)
	v.actionsDragLayer = container.NewWithoutLayout(v.actionsDragLine, v.actionsDragDot, v.actionsDragBadge)
	v.actionsDragLine.Hide()
	v.actionsDragDot.Hide()
	v.actionsDragBadge.Hide()
}

func (v *BotTabView) isSubActionDragIndicatorVisible() bool {
	return v.actionsDragLine != nil && v.actionsDragLine.Visible()
}

func (v *BotTabView) hideSubActionDragOverlay() {
	if v.actionsDragLine != nil {
		v.actionsDragLine.Hide()
	}
	if v.actionsDragDot != nil {
		v.actionsDragDot.Hide()
	}
	if v.actionsDragBadge != nil {
		v.actionsDragBadge.Hide()
	}
	if v.actionsDragLayer != nil {
		v.actionsDragLayer.Refresh()
	}
}

func (v *BotTabView) showSubActionDragIndicator(x, y, width float32, label string) {
	if v.actionsDragLayer == nil || v.actionsDragLine == nil {
		return
	}
	layerSz := v.actionsDragLayer.Size()
	if layerSz.IsZero() && v.actionsDetailScroll != nil {
		layerSz = v.actionsDetailScroll.Size()
	}
	if width <= 20 {
		width = max(80, layerSz.Width-24)
	}
	if x < 4 {
		x = 4
	}
	if layerSz.Width > 0 && x+width > layerSz.Width-8 {
		width = max(48, layerSz.Width-x-8)
	}
	if y < 2 {
		y = 2
	}
	if layerSz.Height > 8 && y > layerSz.Height-6 {
		y = layerSz.Height - 6
	}
	v.actionsDragDot.Resize(fyne.NewSize(6, 8))
	v.actionsDragDot.Move(fyne.NewPos(x, y-2.5))
	v.actionsDragDot.Show()
	v.actionsDragLine.Resize(fyne.NewSize(width, 3))
	v.actionsDragLine.Move(fyne.NewPos(x+4, y))
	v.actionsDragLine.Show()

	if v.actionsDragBadge != nil && v.actionsDragBadgeTxt != nil {
		if strings.TrimSpace(label) == "" {
			v.actionsDragBadge.Hide()
		} else {
			v.actionsDragBadgeTxt.Text = label
			v.actionsDragBadgeTxt.Refresh()
			bSz := v.actionsDragBadge.MinSize()
			v.actionsDragBadge.Resize(bSz)
			bx := x + 12
			if layerSz.Width > 0 && bx+bSz.Width > layerSz.Width-8 {
				bx = max(8, layerSz.Width-bSz.Width-8)
			}
			by := y - bSz.Height - 4
			if by < 4 {
				by = y + 6
			}
			v.actionsDragBadge.Move(fyne.NewPos(bx, by))
			v.actionsDragBadge.Show()
		}
	}
	v.actionsDragLayer.Refresh()
}

func (v *BotTabView) dragCanvasPos(obj fyne.CanvasObject) (fyne.Position, bool) {
	if obj == nil {
		return fyne.Position{}, false
	}
	if v.dragPosFn != nil {
		return v.dragPosFn(obj), true
	}
	appInst := fyne.CurrentApp()
	if appInst == nil || appInst.Driver() == nil {
		return fyne.Position{}, false
	}
	return appInst.Driver().AbsolutePositionForObject(obj), true
}

func findActionIndexByID(cfg *config.BotAutomationConfig, actionID string, hintIdx int) int {
	if cfg == nil {
		return -1
	}
	if hintIdx >= 0 && hintIdx < len(cfg.Actions) {
		if actionID == "" || cfg.Actions[hintIdx].ID == actionID {
			return hintIdx
		}
	}
	if actionID != "" {
		for i := range cfg.Actions {
			if cfg.Actions[i].ID == actionID {
				return i
			}
		}
	}
	return -1
}

func subActionPathEqual(a, b []subActionBranchRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].stepIdx != b[i].stepIdx || !strings.EqualFold(strings.TrimSpace(a[i].branch), strings.TrimSpace(b[i].branch)) {
			return false
		}
	}
	return true
}

func isBranchInsideStep(targetPath, srcPath []subActionBranchRef, srcIdx int) bool {
	if len(targetPath) <= len(srcPath) {
		return false
	}
	return subActionPathEqual(targetPath[:len(srcPath)], srcPath) && targetPath[len(srcPath)].stepIdx == srcIdx
}

func subActionSubtreeDepth(step config.BotSubActionDef) int {
	if step.Kind != "if_else" || (len(step.ThenSubActions) == 0 && len(step.ElseSubActions) == 0) {
		return 0
	}
	maxChild := 0
	for _, c := range step.ThenSubActions {
		if d := subActionSubtreeDepth(c); d > maxChild {
			maxChild = d
		}
	}
	for _, c := range step.ElseSubActions {
		if d := subActionSubtreeDepth(c); d > maxChild {
			maxChild = d
		}
	}
	return 1 + maxChild
}

func canMoveSubActionTo(act *config.BotActionDef, src subActionLoc, dstPath []subActionBranchRef) bool {
	if act == nil {
		return false
	}
	srcSlice, ok := resolveSubActionSlice(act, src.path)
	if !ok || src.stepIdx < 0 || src.stepIdx >= len(*srcSlice) {
		return false
	}
	if isBranchInsideStep(dstPath, src.path, src.stepIdx) {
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
	moving := (*srcSlice)[src.stepIdx]
	return len(dstPath)+subActionSubtreeDepth(moving) <= maxSubActionNestingDepth
}

func isNoOpSubActionMove(src subActionLoc, dstPath []subActionBranchRef, dstInsertIdx int) bool {
	return subActionPathEqual(src.path, dstPath) && (dstInsertIdx == src.stepIdx || dstInsertIdx == src.stepIdx+1)
}

func adjustMoveDstPath(src subActionLoc, dstPath []subActionBranchRef, dstInsertIdx int) ([]subActionBranchRef, int) {
	adjDstPath := slices.Clone(dstPath)
	adjInsertIdx := dstInsertIdx
	if len(adjDstPath) > len(src.path) && subActionPathEqual(adjDstPath[:len(src.path)], src.path) {
		if adjDstPath[len(src.path)].stepIdx > src.stepIdx {
			adjDstPath[len(src.path)].stepIdx--
		}
	}
	if subActionPathEqual(src.path, adjDstPath) && adjInsertIdx > src.stepIdx {
		adjInsertIdx--
	}
	return adjDstPath, adjInsertIdx
}

func moveSubAction(act *config.BotActionDef, src subActionLoc, dstPath []subActionBranchRef, dstInsertIdx int) bool {
	if !canMoveSubActionTo(act, src, dstPath) {
		return false
	}
	if isNoOpSubActionMove(src, dstPath, dstInsertIdx) {
		return false
	}
	srcSlice, ok := resolveSubActionSlice(act, src.path)
	if !ok || src.stepIdx < 0 || src.stepIdx >= len(*srcSlice) {
		return false
	}
	adjDstPath, adjInsertIdx := adjustMoveDstPath(src, dstPath, dstInsertIdx)

	moving := (*srcSlice)[src.stepIdx]
	*srcSlice = slices.Delete(*srcSlice, src.stepIdx, src.stepIdx+1)

	dstSlice, dstOK := resolveSubActionSlice(act, adjDstPath)
	if !dstOK {
		// Restore original item if re-resolution fails unexpectedly.
		*srcSlice = slices.Insert(*srcSlice, min(src.stepIdx, len(*srcSlice)), moving)
		return false
	}
	clampedIdx := min(max(0, adjInsertIdx), len(*dstSlice))
	*dstSlice = slices.Insert(*dstSlice, clampedIdx, moving)
	return true
}

func computeStepDownTarget(
	act *config.BotActionDef,
	src subActionLoc,
	isExpanded func(path []subActionBranchRef, step config.BotSubActionDef, stepIdx int) bool,
) ([]subActionBranchRef, int, bool) {
	srcSlice, ok := resolveSubActionSlice(act, src.path)
	if !ok || src.stepIdx < 0 || src.stepIdx >= len(*srcSlice) {
		return nil, 0, false
	}
	if src.stepIdx+1 < len(*srcSlice) {
		nextStep := (*srcSlice)[src.stepIdx+1]
		if nextStep.Kind == "if_else" && isExpanded != nil && isExpanded(src.path, nextStep, src.stepIdx+1) {
			thenPath := append(slices.Clone(src.path), subActionBranchRef{stepIdx: src.stepIdx + 1, branch: "then"})
			if canMoveSubActionTo(act, src, thenPath) {
				return thenPath, 0, true
			}
		}
		return slices.Clone(src.path), src.stepIdx + 2, true
	}
	if len(src.path) == 0 {
		return nil, 0, false
	}
	lastSeg := src.path[len(src.path)-1]
	parentPath := src.path[:len(src.path)-1]
	if strings.EqualFold(lastSeg.branch, "then") {
		elsePath := append(slices.Clone(parentPath), subActionBranchRef{stepIdx: lastSeg.stepIdx, branch: "else"})
		if canMoveSubActionTo(act, src, elsePath) {
			return elsePath, 0, true
		}
	}
	return slices.Clone(parentPath), lastSeg.stepIdx + 1, true
}

func computeStepUpTarget(
	act *config.BotActionDef,
	src subActionLoc,
	isExpanded func(path []subActionBranchRef, step config.BotSubActionDef, stepIdx int) bool,
) ([]subActionBranchRef, int, bool) {
	srcSlice, ok := resolveSubActionSlice(act, src.path)
	if !ok || src.stepIdx < 0 || src.stepIdx >= len(*srcSlice) {
		return nil, 0, false
	}
	if src.stepIdx > 0 {
		prevStep := (*srcSlice)[src.stepIdx-1]
		if prevStep.Kind == "if_else" && isExpanded != nil && isExpanded(src.path, prevStep, src.stepIdx-1) {
			elsePath := append(slices.Clone(src.path), subActionBranchRef{stepIdx: src.stepIdx - 1, branch: "else"})
			if canMoveSubActionTo(act, src, elsePath) {
				return elsePath, len(prevStep.ElseSubActions), true
			}
		}
		return slices.Clone(src.path), src.stepIdx - 1, true
	}
	if len(src.path) == 0 {
		return nil, 0, false
	}
	lastSeg := src.path[len(src.path)-1]
	parentPath := src.path[:len(src.path)-1]
	if strings.EqualFold(lastSeg.branch, "else") {
		parentSlice, pOK := resolveSubActionSlice(act, parentPath)
		if pOK && lastSeg.stepIdx >= 0 && lastSeg.stepIdx < len(*parentSlice) {
			thenPath := append(slices.Clone(parentPath), subActionBranchRef{stepIdx: lastSeg.stepIdx, branch: "then"})
			if canMoveSubActionTo(act, src, thenPath) {
				return thenPath, len((*parentSlice)[lastSeg.stepIdx].ThenSubActions), true
			}
		}
	}
	return slices.Clone(parentPath), lastSeg.stepIdx, true
}

func actionHasIfElse(steps []config.BotSubActionDef) bool {
	for _, s := range steps {
		if s.Kind == "if_else" {
			return true
		}
	}
	return false
}

func collectSubActionMoveTargets(act *config.BotActionDef, src subActionLoc) []subActionMoveTarget {
	if act == nil {
		return nil
	}
	var out []subActionMoveTarget
	if canMoveSubActionTo(act, src, nil) {
		if !isNoOpSubActionMove(src, nil, 0) {
			out = append(out, subActionMoveTarget{
				path:      nil,
				insertIdx: 0,
				label:     "Root (Top)",
				group:     "Root Action",
			})
		}
		if len(act.SubActions) > 0 && !isNoOpSubActionMove(src, nil, len(act.SubActions)) {
			out = append(out, subActionMoveTarget{
				path:      nil,
				insertIdx: len(act.SubActions),
				label:     "Root (Bottom)",
				group:     "Root Action",
			})
		}
	}
	var walk func(steps []config.BotSubActionDef, path []subActionBranchRef, prefix string)
	walk = func(steps []config.BotSubActionDef, path []subActionBranchRef, prefix string) {
		for i, st := range steps {
			if st.Kind != "if_else" {
				continue
			}
			condTxt := strings.TrimSpace(st.LHS + " " + st.Operator + " " + st.RHS)
			condPreview := truncateConfirmPreview(condTxt, 28)
			ifBodyName := "If #" + strconv.Itoa(i+1)
			if condPreview != "" {
				ifBodyName += " (" + condPreview + ")"
			}
			fullName := ifBodyName
			if prefix != "" {
				fullName = prefix + " > " + ifBodyName
			}

			thenPath := append(slices.Clone(path), subActionBranchRef{stepIdx: i, branch: "then"})
			if canMoveSubActionTo(act, src, thenPath) {
				if !isNoOpSubActionMove(src, thenPath, len(st.ThenSubActions)) {
					out = append(out, subActionMoveTarget{
						path:      thenPath,
						insertIdx: len(st.ThenSubActions),
						label:     fullName + " → Then",
						group:     "Conditional Branches",
					})
				}
				walk(st.ThenSubActions, thenPath, fullName+" → Then")
			}

			elsePath := append(slices.Clone(path), subActionBranchRef{stepIdx: i, branch: "else"})
			if canMoveSubActionTo(act, src, elsePath) {
				if !isNoOpSubActionMove(src, elsePath, len(st.ElseSubActions)) {
					out = append(out, subActionMoveTarget{
						path:      elsePath,
						insertIdx: len(st.ElseSubActions),
						label:     fullName + " → Else",
						group:     "Conditional Branches",
					})
				}
				walk(st.ElseSubActions, elsePath, fullName+" → Else")
			}
		}
	}
	walk(act.SubActions, nil, "")
	return out
}

func encodeSubActionTargetKey(idx int) string {
	return strconv.Itoa(idx)
}

func slotPositionLabel(branchLabel string, isBefore bool, stepIdx int) string {
	verb := "Before #"
	if !isBefore {
		verb = "After #"
	}
	base := verb + strconv.Itoa(stepIdx+1)
	if strings.TrimSpace(branchLabel) != "" && branchLabel != "Root" {
		return branchLabel + " • " + base
	}
	return base
}

func countTotalSubActions(steps []config.BotSubActionDef) int {
	total := 0
	for _, s := range steps {
		total++
		total += countTotalSubActions(s.ThenSubActions)
		total += countTotalSubActions(s.ElseSubActions)
		total += countTotalSubActions(s.SubActions)
	}
	return total
}

func countNestedChildSteps(sa config.BotSubActionDef) int {
	return countTotalSubActions(sa.ThenSubActions) +
		countTotalSubActions(sa.ElseSubActions) +
		countTotalSubActions(sa.SubActions)
}

func stepReferencesAction(steps []config.BotSubActionDef, actionID, actionName string) bool {
	for _, s := range steps {
		switch strings.ToLower(strings.TrimSpace(s.Kind)) {
		case "run_action", "foreach", "repeat", "deck_visual":
			tgt := strings.TrimSpace(s.TargetActionID)
			if tgt != "" && (tgt == actionID || (actionName != "" && strings.EqualFold(tgt, actionName))) {
				return true
			}
		}
		if stepReferencesAction(s.ThenSubActions, actionID, actionName) ||
			stepReferencesAction(s.ElseSubActions, actionID, actionName) ||
			stepReferencesAction(s.SubActions, actionID, actionName) {
			return true
		}
	}
	return false
}

func describeActionReferences(b config.BotAutomationConfig, actionID string) []string {
	if strings.TrimSpace(actionID) == "" {
		return nil
	}
	actionName := ""
	for _, a := range b.Actions {
		if a.ID == actionID {
			actionName = strings.TrimSpace(a.Name)
			break
		}
	}
	var refs []string
	for _, c := range b.Commands {
		if c.ActionID == actionID {
			label := strings.TrimSpace(c.Trigger)
			if label == "" {
				label = strings.TrimSpace(c.Name)
			}
			refs = append(refs, "Command "+label)
		}
	}
	for _, t := range b.Triggers {
		if t.ActionID == actionID {
			refs = append(refs, "Trigger "+strings.TrimSpace(t.Name))
		}
	}
	for _, tm := range b.Timers {
		if tm.ActionID == actionID {
			refs = append(refs, "Timer "+strings.TrimSpace(tm.Name))
		}
	}
	for _, vc := range b.VoiceCommands {
		if vc.ActionID == actionID {
			refs = append(refs, "Voice Command "+strings.TrimSpace(vc.Name))
		}
	}
	for _, a := range b.Actions {
		if a.ID == actionID {
			continue
		}
		if stepReferencesAction(a.SubActions, actionID, actionName) {
			refs = append(refs, "Action "+actionDisplayLabel(a))
		}
	}
	return refs
}

func findItemIndexByID[T any](items []T, targetID string, hintIdx int, idFn func(T) string) int {
	if targetID != "" {
		for i, it := range items {
			if idFn(it) == targetID {
				return i
			}
		}
		return -1
	}
	if hintIdx >= 0 && hintIdx < len(items) {
		return hintIdx
	}
	return -1
}

func buildSubActionDropSlots(act *config.BotActionDef, src subActionLoc, rects []subActionAnchorRect) []subActionDropSlot {
	if act == nil || len(rects) == 0 {
		return nil
	}
	slots := make([]subActionDropSlot, 0, len(rects)*2)
	addSlot := func(s subActionDropSlot) {
		if isNoOpSubActionMove(src, s.path, s.insertIdx) {
			return
		}
		if n := len(slots); n > 0 && subActionPathEqual(slots[n-1].path, s.path) && slots[n-1].insertIdx == s.insertIdx {
			slots[n-1].y = (slots[n-1].y + s.y) / 2
			return
		}
		slots = append(slots, s)
	}
	for _, r := range rects {
		if !canMoveSubActionTo(act, src, r.path) {
			continue
		}
		switch {
		case r.isEmptyBranch:
			lbl := "Move into " + r.branchLabel
			if strings.TrimSpace(r.branchLabel) == "" {
				lbl = "Move into branch"
			}
			addSlot(subActionDropSlot{
				x:         r.x,
				y:         r.y + r.height/2,
				width:     r.width,
				path:      slices.Clone(r.path),
				insertIdx: 0,
				label:     lbl,
			})
		case r.isHeader:
			lbl := "Move to top of " + r.branchLabel
			addSlot(subActionDropSlot{
				x:         r.x,
				y:         r.y + r.height,
				width:     r.width,
				path:      slices.Clone(r.path),
				insertIdx: 0,
				label:     lbl,
			})
		default:
			addSlot(subActionDropSlot{
				x:         r.x,
				y:         r.y,
				width:     r.width,
				path:      slices.Clone(r.path),
				insertIdx: r.stepIdx,
				label:     slotPositionLabel(r.branchLabel, true, r.stepIdx),
			})
			addSlot(subActionDropSlot{
				x:         r.x,
				y:         r.y + r.height,
				width:     r.width,
				path:      slices.Clone(r.path),
				insertIdx: r.stepIdx + 1,
				label:     slotPositionLabel(r.branchLabel, false, r.stepIdx),
			})
		}
	}
	return slots
}

func findClosestDropSlot(slots []subActionDropSlot, pointerY float32) (subActionDropSlot, bool) {
	if len(slots) == 0 {
		return subActionDropSlot{}, false
	}
	best := slots[0]
	bestDist := math.Abs(float64(pointerY - best.y))
	for _, s := range slots[1:] {
		d := math.Abs(float64(pointerY - s.y))
		if d < bestDist {
			best = s
			bestDist = d
		}
	}
	return best, true
}

func (v *BotTabView) expandAncestorsForPath(actionID string, act *config.BotActionDef, path []subActionBranchRef) {
	if v == nil || act == nil || len(path) == 0 {
		return
	}
	if v.expandedIfSteps == nil {
		v.expandedIfSteps = make(map[string]bool)
	}
	cur := &act.SubActions
	var prefix []subActionBranchRef
	for _, seg := range path {
		if cur == nil || seg.stepIdx < 0 || seg.stepIdx >= len(*cur) {
			return
		}
		step := (*cur)[seg.stepIdx]
		key := v.ifStepExpandKey(actionID, prefix, step, seg.stepIdx)
		v.expandedIfSteps[key] = true
		prefix = append(slices.Clone(prefix), seg)
		switch strings.ToLower(strings.TrimSpace(seg.branch)) {
		case "then":
			cur = &(*cur)[seg.stepIdx].ThenSubActions
		case "else":
			cur = &(*cur)[seg.stepIdx].ElseSubActions
		default:
			return
		}
	}
}

func resolveSubActionSlice(act *config.BotActionDef, path []subActionBranchRef) (*[]config.BotSubActionDef, bool) {
	if act == nil {
		return nil, false
	}
	cur := &act.SubActions
	for _, seg := range path {
		if cur == nil || seg.stepIdx < 0 || seg.stepIdx >= len(*cur) {
			return nil, false
		}
		parent := &(*cur)[seg.stepIdx]
		switch strings.ToLower(strings.TrimSpace(seg.branch)) {
		case "then":
			cur = &parent.ThenSubActions
		case "else":
			cur = &parent.ElseSubActions
		default:
			return nil, false
		}
	}
	return cur, true
}

func subActionPathKey(actionID string, path []subActionBranchRef, stepIdx int) string {
	var b strings.Builder
	b.WriteString(actionID)
	for _, seg := range path {
		b.WriteByte('/')
		b.WriteString(strconv.Itoa(seg.stepIdx))
		b.WriteByte(':')
		b.WriteString(seg.branch)
	}
	b.WriteByte('/')
	b.WriteString(strconv.Itoa(stepIdx))
	return b.String()
}

func (v *BotTabView) ifStepExpandKey(actionID string, path []subActionBranchRef, step config.BotSubActionDef, stepIdx int) string {
	if id := strings.TrimSpace(step.ID); id != "" {
		return actionID + "#id:" + id
	}
	return subActionPathKey(actionID, path, stepIdx)
}

func isCSharpSidecarStep(sa config.BotSubActionDef) bool {
	if sa.Kind != "plugin_action" {
		return false
	}
	id := strings.TrimSpace(sa.PluginActionID)
	return id == "run_csharp_script" || id == "run_csharp_method"
}

func (v *BotTabView) renderSubActionRows(
	b config.BotAutomationConfig,
	actIdx int,
	actionID string,
	act config.BotActionDef,
	path []subActionBranchRef,
	steps []config.BotSubActionDef,
	depth int,
	dragCtrl *subActionDragController,
) []fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(steps)*3)
	branchLabel := branchDisplayLabel(path)
	isExpandedFn := func(p []subActionBranchRef, s config.BotSubActionDef, i int) bool {
		return v.expandedIfSteps != nil && v.expandedIfSteps[v.ifStepExpandKey(actionID, p, s, i)]
	}
	hasBranching := actionHasIfElse(act.SubActions)

	for sIdx, sa := range steps {
		if sIdx > 0 {
			stepSep := canvas.NewRectangle(colorCardHeaderSep)
			stepSep.SetMinSize(fyne.NewSize(1, 1))
			rows = append(rows, stepSep)
		}

		stepIdx := sIdx
		step := sa
		curPath := slices.Clone(path)
		curLoc := subActionLoc{path: curPath, stepIdx: stepIdx}
		actSnap := act

		_, _, canUp := computeStepUpTarget(&actSnap, curLoc, isExpandedFn)
		_, _, canDown := computeStepDownTarget(&actSnap, curLoc, isExpandedFn)

		upBtn := widget.NewButton("↑", func() {
			_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
				aIdx := findActionIndexByID(cfg, actionID, actIdx)
				if aIdx < 0 {
					return
				}
				dstPath, dstIdx, ok := computeStepUpTarget(&cfg.Actions[aIdx], subActionLoc{path: curPath, stepIdx: stepIdx}, func(p []subActionBranchRef, s config.BotSubActionDef, i int) bool {
					return v.expandedIfSteps != nil && v.expandedIfSteps[v.ifStepExpandKey(cfg.Actions[aIdx].ID, p, s, i)]
				})
				if !ok {
					return
				}
				src := subActionLoc{path: curPath, stepIdx: stepIdx}
				adjPath, _ := adjustMoveDstPath(src, dstPath, dstIdx)
				if moveSubAction(&cfg.Actions[aIdx], src, dstPath, dstIdx) {
					v.expandAncestorsForPath(cfg.Actions[aIdx].ID, &cfg.Actions[aIdx], adjPath)
				}
			})
		})
		downBtn := widget.NewButton("↓", func() {
			_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
				aIdx := findActionIndexByID(cfg, actionID, actIdx)
				if aIdx < 0 {
					return
				}
				dstPath, dstIdx, ok := computeStepDownTarget(&cfg.Actions[aIdx], subActionLoc{path: curPath, stepIdx: stepIdx}, func(p []subActionBranchRef, s config.BotSubActionDef, i int) bool {
					return v.expandedIfSteps != nil && v.expandedIfSteps[v.ifStepExpandKey(cfg.Actions[aIdx].ID, p, s, i)]
				})
				if !ok {
					return
				}
				src := subActionLoc{path: curPath, stepIdx: stepIdx}
				adjPath, _ := adjustMoveDstPath(src, dstPath, dstIdx)
				if moveSubAction(&cfg.Actions[aIdx], src, dstPath, dstIdx) {
					v.expandAncestorsForPath(cfg.Actions[aIdx].ID, &cfg.Actions[aIdx], adjPath)
				}
			})
		})
		if !canUp {
			upBtn.Disable()
		}
		if !canDown {
			downBtn.Disable()
		}

		var moveBtn *widget.Button
		if hasBranching && v.window != nil {
			moveTargets := collectSubActionMoveTargets(&actSnap, curLoc)
			moveBtn = widget.NewButton("⇄", func() {
				targets := moveTargets
				if len(targets) == 0 {
					return
				}
				items := make([]botPickerItem, len(targets))
				for tIdx, tgt := range targets {
					items[tIdx] = botPickerItem{
						Key:      encodeSubActionTargetKey(tIdx),
						Label:    tgt.label,
						Group:    tgt.group,
						Keywords: tgt.label + " " + tgt.group,
					}
				}
				openSearchablePickerDialog(
					v.window,
					"Move Step To...",
					"Search branch destination (Root, If → Then, If → Else)...",
					items,
					"",
					func(it botPickerItem) {
						chosenIdx, err := strconv.Atoi(it.Key)
						if err != nil || chosenIdx < 0 || chosenIdx >= len(targets) {
							return
						}
						chosen := targets[chosenIdx]
						_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
							aIdx := findActionIndexByID(cfg, actionID, actIdx)
							if aIdx < 0 {
								return
							}
							src := subActionLoc{path: curPath, stepIdx: stepIdx}
							adjPath, _ := adjustMoveDstPath(src, chosen.path, chosen.insertIdx)
							if moveSubAction(&cfg.Actions[aIdx], src, chosen.path, chosen.insertIdx) {
								v.expandAncestorsForPath(cfg.Actions[aIdx].ID, &cfg.Actions[aIdx], adjPath)
							}
						})
						v.reportStatus("✓ Moved step to " + chosen.label)
					},
				)
			})
			if len(moveTargets) == 0 {
				moveBtn.Disable()
			}
			moveBtn.Importance = widget.LowImportance
		}

		var editStepBtn *widget.Button
		if isCSharpSidecarStep(step) {
			editStepBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
				v.openCSharpStepViewerDialog(v.currentConfig().Bot, step)
			})
		} else {
			editStepBtn = widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), func() {
				v.openSubActionDialogAt(actIdx, curPath, stepIdx)
			})
		}
		editStepBtn.Importance = widget.MediumImportance

		delStepBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
			summary := truncateConfirmPreview(v.summarizeSubAction(v.currentConfig().Bot, step), 120)
			msg := fmt.Sprintf("Delete step %d (%s)?", stepIdx+1, summary)
			if childCount := countNestedChildSteps(step); childCount > 0 {
				msg += fmt.Sprintf("\n\nWarning: This will also delete %d nested child step(s).", childCount)
			}
			v.confirmDestructiveAction("Delete Step", msg, "Delete", func() {
				deleted := false
				_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
					aIdx := findActionIndexByID(cfg, actionID, actIdx)
					if aIdx < 0 {
						return
					}
					sl, ok := resolveSubActionSlice(&cfg.Actions[aIdx], curPath)
					if !ok {
						return
					}
					delIdx := findItemIndexByID(*sl, step.ID, stepIdx, func(s config.BotSubActionDef) string { return s.ID })
					if delIdx < 0 {
						return
					}
					*sl = slices.Delete(*sl, delIdx, delIdx+1)
					deleted = true
				})
				if deleted {
					v.reportStatus("✓ Deleted step.")
				}
			})
		})
		delStepBtn.Importance = widget.LowImportance

		lbl := widget.NewLabel(fmt.Sprintf("%d. %s", stepIdx+1, v.summarizeSubAction(b, step)))
		lbl.Wrapping = fyne.TextWrapWord
		dragHandle := newSubActionDragHandle(dragCtrl, curPath, stepIdx)

		var leftLead fyne.CanvasObject = container.NewVBox(container.NewCenter(dragHandle))
		var expandedChildren fyne.CanvasObject
		if step.Kind == "if_else" && depth < maxSubActionNestingDepth {
			expandKey := v.ifStepExpandKey(actionID, curPath, step, stepIdx)
			ifExpanded := v.expandedIfSteps != nil && v.expandedIfSteps[expandKey]
			toggleText := "▸"
			if ifExpanded {
				toggleText = "▾"
			}
			toggleBtn := widget.NewButton(toggleText, func() {
				if v.expandedIfSteps == nil {
					v.expandedIfSteps = make(map[string]bool)
				}
				v.expandedIfSteps[expandKey] = !ifExpanded
				v.refreshActions(v.currentConfig().Bot)
			})
			toggleBtn.Importance = widget.LowImportance
			leftLead = container.NewVBox(container.NewHBox(container.NewCenter(dragHandle), toggleBtn))

			if ifExpanded {
				thenPath := append(slices.Clone(curPath), subActionBranchRef{stepIdx: stepIdx, branch: "then"})
				elsePath := append(slices.Clone(curPath), subActionBranchRef{stepIdx: stepIdx, branch: "else"})
				thenLabel := branchDisplayLabel(thenPath)
				elseLabel := branchDisplayLabel(elsePath)

				addThenBtn := widget.NewButtonWithIcon("Step", theme.ContentAddIcon(), func() {
					v.openSubActionDialogAt(actIdx, thenPath, -1)
				})
				addElseBtn := widget.NewButtonWithIcon("Step", theme.ContentAddIcon(), func() {
					v.openSubActionDialogAt(actIdx, elsePath, -1)
				})

				thenHdr := container.NewHBox(
					NewBadgePill("Then", badgeEmerald),
					container.NewThemeOverride(widget.NewLabel(fmt.Sprintf("%d step(s)", len(step.ThenSubActions))), sharedSubtleTextTheme),
					layout.NewSpacer(),
					addThenBtn,
				)
				branchObjs := []fyne.CanvasObject{thenHdr}
				if len(step.ThenSubActions) == 0 {
					thenEmpty := container.NewThemeOverride(widget.NewLabel("  (no Then steps)"), sharedSubtleTextTheme)
					branchObjs = append(branchObjs, thenEmpty)
					dragCtrl.registerEmptyBranch(thenPath, thenLabel, thenEmpty)
				} else {
					dragCtrl.registerHeader(thenPath, thenLabel, thenHdr)
					branchObjs = append(branchObjs, v.renderSubActionRows(b, actIdx, actionID, act, thenPath, step.ThenSubActions, depth+1, dragCtrl)...)
				}

				branchSep := canvas.NewRectangle(colorCardHeaderSep)
				branchSep.SetMinSize(fyne.NewSize(1, 1))
				elseHdr := container.NewHBox(
					NewBadgePill("Else", badgeAmber),
					container.NewThemeOverride(widget.NewLabel(fmt.Sprintf("%d step(s)", len(step.ElseSubActions))), sharedSubtleTextTheme),
					layout.NewSpacer(),
					addElseBtn,
				)
				branchObjs = append(branchObjs,
					newPaddingBox(0, 4, 0, 4, branchSep),
					elseHdr,
				)
				if len(step.ElseSubActions) == 0 {
					elseEmpty := container.NewThemeOverride(widget.NewLabel("  (no Else steps)"), sharedSubtleTextTheme)
					branchObjs = append(branchObjs, elseEmpty)
					dragCtrl.registerEmptyBranch(elsePath, elseLabel, elseEmpty)
				} else {
					dragCtrl.registerHeader(elsePath, elseLabel, elseHdr)
					branchObjs = append(branchObjs, v.renderSubActionRows(b, actIdx, actionID, act, elsePath, step.ElseSubActions, depth+1, dragCtrl)...)
				}

				expandedChildren = newPaddingBox(20, 4, 0, 2, NewSubgroupBox(container.NewVBox(branchObjs...)))
			}
		}

		btnItems := make([]fyne.CanvasObject, 0, 5)
		btnItems = append(btnItems, upBtn, downBtn)
		if moveBtn != nil {
			btnItems = append(btnItems, moveBtn)
		}
		btnItems = append(btnItems, editStepBtn, newPaddingBox(8, 0, 0, 0, delStepBtn))
		stepBtns := container.NewVBox(container.NewHBox(btnItems...))
		var stepRow fyne.CanvasObject
		if isPlainCommentStep(step) {
			stepRow = buildCommentStepRow(step, leftLead, stepBtns)
		} else {
			stepRow = container.NewBorder(nil, nil, leftLead, newPaddingBox(8, 0, 0, 0, stepBtns), lbl)
		}
		dragCtrl.registerRow(curPath, stepIdx, branchLabel, stepRow, expandedChildren)

		rows = append(rows, stepRow)
		if expandedChildren != nil {
			rows = append(rows, expandedChildren)
		}
	}
	return rows
}

func isPlainCommentStep(step config.BotSubActionDef) bool {
	return strings.EqualFold(strings.TrimSpace(step.Kind), "comment") &&
		!strings.EqualFold(strings.TrimSpace(step.Operation), "log")
}

func buildCommentStepRow(step config.BotSubActionDef, leftLead, stepBtns fyne.CanvasObject) fyne.CanvasObject {
	txt := strings.TrimSpace(step.Text)
	displayText := "// (empty comment)"
	if txt != "" {
		displayText = "// " + txt
	}
	lbl := widget.NewLabel(displayText)
	lbl.Wrapping = fyne.TextWrapWord
	lbl.TextStyle = fyne.TextStyle{Italic: true}

	accentCol := color.NRGBA{R: 0x64, G: 0x74, B: 0x8B, A: 0xFF}
	fillCol := color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0x70}
	borderCol := color.NRGBA{R: 0x47, G: 0x55, B: 0x69, A: 0x90}
	if col, ok := parseHexColor(config.NormalizeCommentColor(step.CommentColor)); ok {
		accentCol = color.NRGBA{R: col.R, G: col.G, B: col.B, A: 0xFF}
		fillCol = color.NRGBA{R: col.R, G: col.G, B: col.B, A: 0x24}
		borderCol = color.NRGBA{R: col.R, G: col.G, B: col.B, A: 0x88}
	}

	bg := canvas.NewRectangle(fillCol)
	bg.CornerRadius = 6
	bg.StrokeColor = borderCol
	bg.StrokeWidth = 1

	bar := canvas.NewRectangle(accentCol)
	bar.SetMinSize(fyne.NewSize(3, 14))
	bar.CornerRadius = 2

	leadWithBar := container.NewHBox(leftLead, newPaddingBox(2, 2, 4, 2, bar))
	styledLbl := container.NewThemeOverride(lbl, sharedCompactSubtleTextTheme)
	inner := container.NewBorder(nil, nil, leadWithBar, newPaddingBox(8, 0, 0, 0, stepBtns), styledLbl)
	return container.NewStack(bg, newPaddingBox(4, 2, 6, 2, inner))
}

func branchDisplayLabel(path []subActionBranchRef) string {
	if len(path) == 0 {
		return "Root"
	}
	parts := make([]string, 0, len(path))
	for _, seg := range path {
		bName := "Then"
		if strings.EqualFold(strings.TrimSpace(seg.branch), "else") {
			bName = "Else"
		}
		parts = append(parts, "If #"+strconv.Itoa(seg.stepIdx+1)+" → "+bName)
	}
	return strings.Join(parts, " > ")
}

func (v *BotTabView) openCSharpStepViewerDialog(b config.BotAutomationConfig, sa config.BotSubActionDef) {
	if v.window == nil {
		return
	}
	scriptID := strings.TrimSpace(sa.Params["script_id"])
	scriptName := strings.TrimSpace(sa.Params["script_name"])
	method := strings.TrimSpace(sa.Params["method"])
	if method == "" && strings.TrimSpace(sa.PluginActionID) == "run_csharp_script" {
		method = "Execute"
	}

	var scriptDef *config.BotCSharpScriptDef
	for i := range b.CSharpScripts {
		if b.CSharpScripts[i].ID == scriptID {
			cp := b.CSharpScripts[i]
			scriptDef = &cp
			break
		}
	}
	if scriptName == "" && scriptDef != nil {
		scriptName = strings.TrimSpace(scriptDef.Name)
	}
	if scriptName == "" {
		scriptName = "Imported C# Script"
	}

	stepType := "Execute C# Script (99999)"
	if strings.TrimSpace(sa.PluginActionID) == "run_csharp_method" {
		stepType = "Execute C# Method (99998)"
	}

	code := ""
	if scriptDef != nil {
		code = scriptDef.Code
	}
	lines := 0
	if trimmed := strings.TrimSpace(code); trimmed != "" {
		lines = strings.Count(trimmed, "\n") + 1
	}

	metaBox := NewSubgroupBox(widget.NewForm(
		widget.NewFormItem("Step Type", widget.NewLabel(stepType)),
		widget.NewFormItem("Entry Method", widget.NewLabel(method+"()")),
		widget.NewFormItem("Script Name", widget.NewLabel(scriptName)),
		widget.NewFormItem("Script ID", widget.NewLabel(scriptID)),
		widget.NewFormItem("Plugin UUID", widget.NewLabel(strings.TrimSpace(sa.PluginUUID))),
	))

	resultLbl := widget.NewLabel("")
	resultLbl.Wrapping = fyne.TextWrapWord

	var codeArea fyne.CanvasObject
	if strings.TrimSpace(code) == "" {
		codeArea = NewCalloutBanner(
			fmt.Sprintf("Source code for script ID %q is not stored in C# Scripts.", scriptID),
			badgeAmber,
		)
	} else {
		codeLbl := widget.NewLabelWithStyle(code, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
		codeScroll := container.NewScroll(codeLbl)
		codeScroll.SetMinSize(fyne.NewSize(680, 260))
		codeArea = NewSubgroupBox(codeScroll)
	}

	copyBtn := widget.NewButtonWithIcon("Copy C# Code", theme.ContentCopyIcon(), func() {
		if a := fyne.CurrentApp(); a != nil && code != "" {
			a.Clipboard().SetContent(code)
			resultLbl.SetText("Copied C# source code to clipboard.")
			v.reportStatus("Copied C# source code to clipboard.")
		}
	})
	if strings.TrimSpace(code) == "" {
		copyBtn.Disable()
	}

	compileBtn := widget.NewButtonWithIcon("Verify Compile", theme.ConfirmIcon(), func() {
		if v.session == nil || scriptDef == nil {
			return
		}
		resultLbl.SetText(fmt.Sprintf("Compiling %q…", scriptName))
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			err := v.session.CompileCSharpScript(ctx, scriptDef.ID)
			fyne.Do(func() {
				if err != nil {
					msg := fmt.Sprintf("Compile failed: %v", err)
					resultLbl.SetText(msg)
					v.reportStatus(msg)
					return
				}
				msg := fmt.Sprintf("✓ Compiled %q cleanly (%d lines).", scriptName, lines)
				resultLbl.SetText(msg)
				v.reportStatus(msg)
			})
		}()
	})
	if v.session == nil || scriptDef == nil || v.session.CSharpSidecarPluginUUID() == "" {
		compileBtn.Disable()
	}

	var codeLabelHeader string
	if lines > 0 {
		codeLabelHeader = fmt.Sprintf("C# Source (%d line(s) — Read-Only)", lines)
	} else {
		codeLabelHeader = "C# Source (Read-Only)"
	}

	top := container.NewVBox(
		NewCalloutBanner("Read-Only • Imported Streamer.bot C# Sidecar Step. Use ↑ / ↓ or Delete in the action list to reorder or remove it.", badgeSky),
		metaBox,
		newPaddingBox(0, 6, 0, 2, widget.NewLabelWithStyle(codeLabelHeader, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})),
	)
	bottom := container.NewVBox(
		container.NewThemeOverride(resultLbl, sharedSubtleTextTheme),
		container.NewHBox(copyBtn, compileBtn, layout.NewSpacer()),
	)

	body := container.NewThemeOverride(newPaddingBox(6, 4, 6, 4, container.NewBorder(top, bottom, nil, nil, codeArea)), sharedCompactActionsTheme)
	dlg := dialog.NewCustom("Inspect C# Step (Read-Only)", "Close", body, v.window)
	dlg.Resize(fitBotDialogSize(v.window, 720, 540))
	dlg.Show()
}
