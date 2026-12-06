package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const maxSubActionNestingDepth = 6

type subActionBranchRef struct {
	stepIdx int
	branch  string // "then" or "else"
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
	path []subActionBranchRef,
	steps []config.BotSubActionDef,
	depth int,
) []fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(steps)*3)
	for sIdx, sa := range steps {
		if sIdx > 0 {
			stepSep := canvas.NewRectangle(colorCardHeaderSep)
			stepSep.SetMinSize(fyne.NewSize(1, 1))
			rows = append(rows, stepSep)
		}

		stepIdx := sIdx
		step := sa
		curPath := slices.Clone(path)

		upBtn := widget.NewButton("↑", func() {
			_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
				if actIdx < 0 || actIdx >= len(cfg.Actions) {
					return
				}
				sl, ok := resolveSubActionSlice(&cfg.Actions[actIdx], curPath)
				if !ok || stepIdx <= 0 || stepIdx >= len(*sl) {
					return
				}
				(*sl)[stepIdx-1], (*sl)[stepIdx] = (*sl)[stepIdx], (*sl)[stepIdx-1]
			})
		})
		downBtn := widget.NewButton("↓", func() {
			_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
				if actIdx < 0 || actIdx >= len(cfg.Actions) {
					return
				}
				sl, ok := resolveSubActionSlice(&cfg.Actions[actIdx], curPath)
				if !ok || stepIdx < 0 || stepIdx+1 >= len(*sl) {
					return
				}
				(*sl)[stepIdx+1], (*sl)[stepIdx] = (*sl)[stepIdx], (*sl)[stepIdx+1]
			})
		})
		if stepIdx == 0 {
			upBtn.Disable()
		}
		if stepIdx+1 >= len(steps) {
			downBtn.Disable()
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
			_ = v.updateBotConfig(func(cfg *config.BotAutomationConfig) {
				if actIdx < 0 || actIdx >= len(cfg.Actions) {
					return
				}
				sl, ok := resolveSubActionSlice(&cfg.Actions[actIdx], curPath)
				if !ok || stepIdx < 0 || stepIdx >= len(*sl) {
					return
				}
				*sl = slices.Delete(*sl, stepIdx, stepIdx+1)
			})
		})
		delStepBtn.Importance = widget.LowImportance

		lbl := widget.NewLabel(fmt.Sprintf("%d. %s", stepIdx+1, v.summarizeSubAction(b, step)))
		lbl.Wrapping = fyne.TextWrapWord

		var leftSide fyne.CanvasObject = lbl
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
			leftSide = container.NewBorder(nil, nil, container.NewVBox(toggleBtn), nil, lbl)

			if ifExpanded {
				thenPath := append(slices.Clone(curPath), subActionBranchRef{stepIdx: stepIdx, branch: "then"})
				elsePath := append(slices.Clone(curPath), subActionBranchRef{stepIdx: stepIdx, branch: "else"})

				addThenBtn := widget.NewButtonWithIcon("Step", theme.ContentAddIcon(), func() {
					v.openSubActionDialogAt(actIdx, thenPath, -1)
				})
				addElseBtn := widget.NewButtonWithIcon("Step", theme.ContentAddIcon(), func() {
					v.openSubActionDialogAt(actIdx, elsePath, -1)
				})

				branchObjs := []fyne.CanvasObject{
					container.NewHBox(
						NewBadgePill("Then", badgeEmerald),
						container.NewThemeOverride(widget.NewLabel(fmt.Sprintf("%d step(s)", len(step.ThenSubActions))), &subtleTextTheme{}),
						layout.NewSpacer(),
						addThenBtn,
					),
				}
				if len(step.ThenSubActions) == 0 {
					branchObjs = append(branchObjs, container.NewThemeOverride(widget.NewLabel("  (no Then steps)"), &subtleTextTheme{}))
				} else {
					branchObjs = append(branchObjs, v.renderSubActionRows(b, actIdx, actionID, thenPath, step.ThenSubActions, depth+1)...)
				}

				branchSep := canvas.NewRectangle(colorCardHeaderSep)
				branchSep.SetMinSize(fyne.NewSize(1, 1))
				branchObjs = append(branchObjs,
					newPaddingBox(0, 4, 0, 4, branchSep),
					container.NewHBox(
						NewBadgePill("Else", badgeAmber),
						container.NewThemeOverride(widget.NewLabel(fmt.Sprintf("%d step(s)", len(step.ElseSubActions))), &subtleTextTheme{}),
						layout.NewSpacer(),
						addElseBtn,
					),
				)
				if len(step.ElseSubActions) == 0 {
					branchObjs = append(branchObjs, container.NewThemeOverride(widget.NewLabel("  (no Else steps)"), &subtleTextTheme{}))
				} else {
					branchObjs = append(branchObjs, v.renderSubActionRows(b, actIdx, actionID, elsePath, step.ElseSubActions, depth+1)...)
				}

				expandedChildren = newPaddingBox(20, 4, 0, 2, NewSubgroupBox(container.NewVBox(branchObjs...)))
			}
		}

		stepBtns := container.NewVBox(container.NewHBox(upBtn, downBtn, editStepBtn, newPaddingBox(8, 0, 0, 0, delStepBtn)))
		rows = append(rows, container.NewBorder(nil, nil, nil, newPaddingBox(8, 0, 0, 0, stepBtns), leftSide))
		if expandedChildren != nil {
			rows = append(rows, expandedChildren)
		}
	}
	return rows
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
		container.NewThemeOverride(resultLbl, &subtleTextTheme{}),
		container.NewHBox(copyBtn, compileBtn, layout.NewSpacer()),
	)

	body := container.NewThemeOverride(newPaddingBox(6, 4, 6, 4, container.NewBorder(top, bottom, nil, nil, codeArea)), &compactActionsTheme{})
	dlg := dialog.NewCustom("Inspect C# Step (Read-Only)", "Close", body, v.window)
	dlg.Resize(fitBotDialogSize(v.window, 720, 540))
	dlg.Show()
}
