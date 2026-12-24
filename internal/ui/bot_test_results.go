package ui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func formatTraceDuration(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.2fs", d.Seconds())
}

func actionRunStatusBadge(status string) (label string, tone badgeTone) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed":
		return "Completed", badgeEmerald
	case "stopped":
		return "Stopped (Break)", badgeAmber
	case "disabled":
		return "Disabled", badgeSlate
	case "canceled":
		return "Canceled", badgeAmber
	case "error":
		return "Error", badgeRose
	default:
		return "Running…", badgeSky
	}
}

func stepStatusBadge(st bot.StepStatus) (label string, tone badgeTone) {
	switch st {
	case bot.StepStatusOK:
		return "OK", badgeEmerald
	case bot.StepStatusSkipped:
		return "Skipped", badgeSlate
	case bot.StepStatusWarning:
		return "Warning", badgeAmber
	case bot.StepStatusError:
		return "Error", badgeRose
	case bot.StepStatusBreak:
		return "Break", badgeAmber
	default:
		return string(st), badgeSlate
	}
}

func (v *BotTabView) runSelectedActionTest() {
	if v.selectedActionID == "" {
		v.reportStatus("Select an action first.")
		return
	}
	if v.session == nil || v.session.BotEngine() == nil {
		v.reportStatus("Bot engine unavailable")
		return
	}
	cfg := v.currentConfig().Bot
	var selectedAction *config.BotActionDef
	for i := range cfg.Actions {
		if cfg.Actions[i].ID == v.selectedActionID {
			cp := cfg.Actions[i]
			selectedAction = &cp
			break
		}
	}
	if selectedAction == nil {
		v.reportStatus("Selected action not found.")
		return
	}

	actName := v.actionName(cfg, selectedAction.ID)
	v.reportStatus("Executed Test Run: " + actName)

	if v.window == nil {
		args := buildActionTestRunArgs(selectedAction)
		actID := selectedAction.ID
		taskCtx := v.ensureTasks().Context()
		v.testRunWg.Go(func() {
			_, _ = v.session.BotEngine().TestActionByID(taskCtx, actID, args)
		})
		return
	}

	v.showActionTestResultsDialog(*selectedAction)
}

func (v *BotTabView) waitTestRun() {
	v.testRunWg.Wait()
}

func (v *BotTabView) showActionTestResultsDialog(act config.BotActionDef) {
	if v.window == nil || v.session == nil || v.session.BotEngine() == nil {
		return
	}

	contentBox := container.NewVBox()
	footerLeft := container.NewHBox()
	var dlg dialog.Dialog
	var closed atomic.Bool
	var runGen atomic.Uint64
	// Owned exclusively by the Fyne UI thread (startRun and SetOnClosed).
	var activeCancel context.CancelFunc

	closeBtn := widget.NewButtonWithIcon("Close", theme.CancelIcon(), func() {
		if dlg != nil {
			dlg.Hide()
		}
	})
	closeBtn.Importance = widget.MediumImportance

	var startRun func(target config.BotActionDef, showFirst bool)
	startRun = func(target config.BotActionDef, showFirst bool) {
		if activeCancel != nil {
			activeCancel()
		}
		ctx, cancel := context.WithCancel(v.ensureTasks().Context())
		activeCancel = cancel
		gen := runGen.Add(1)

		args := buildActionTestRunArgs(&target)

		cancelRunBtn := widget.NewButtonWithIcon("Cancel Run", theme.MediaStopIcon(), func() {
			cancel()
		})
		cancelRunBtn.Importance = widget.DangerImportance

		footerLeft.Objects = []fyne.CanvasObject{cancelRunBtn}
		footerLeft.Refresh()
		contentBox.Objects = []fyne.CanvasObject{
			NewCalloutBanner(fmt.Sprintf("Running %q with configured Test Run variables…", target.Name), badgeSky),
		}
		contentBox.Refresh()

		if showFirst && dlg != nil {
			dlg.Show()
		}

		bus := v.ensureBus()
		v.testRunWg.Go(func() {
			defer cancel()
			res, err := v.session.BotEngine().TestActionByID(ctx, target.ID, args)
			if v.closed.Load() || closed.Load() || runGen.Load() != gen {
				return
			}
			bus.Post(func() {
				if v.closed.Load() || closed.Load() || runGen.Load() != gen {
					return
				}
				activeCancel = nil
				if v.queuesTabActive.Load() && res != nil && len(res.VarChanges) > 0 {
					v.refreshQueuesAndVars(v.currentConfig().Bot)
				}

				runAgainBtn := widget.NewButtonWithIcon("Run Again", theme.MediaPlayIcon(), func() {
					latestCfg := v.currentConfig().Bot
					nextAct := target
					for i := range latestCfg.Actions {
						if latestCfg.Actions[i].ID == target.ID {
							nextAct = latestCfg.Actions[i]
							break
						}
					}
					startRun(nextAct, false)
				})
				footerLeft.Objects = []fyne.CanvasObject{container.NewThemeOverride(runAgainBtn, sharedSkyButtonTheme)}
				footerLeft.Refresh()

				contentBox.Objects = buildActionTestResultWidgets(res, err)
				contentBox.Refresh()
			})
		})
	}

	scroll := container.NewVScroll(contentBox)
	footerSep := canvas.NewRectangle(colorCardHeaderSep)
	footerSep.SetMinSize(fyne.NewSize(1, 1))
	footer := container.NewVBox(
		newPaddingBox(0, 6, 0, 4, footerSep),
		container.NewBorder(nil, nil, footerLeft, closeBtn),
	)
	body := container.NewThemeOverride(newPaddingBox(10, 8, 10, 8, container.NewBorder(nil, footer, nil, nil, scroll)), sharedCompactActionsTheme)

	dlg = dialog.NewCustomWithoutButtons("Test Run Results — "+act.Name, body, v.window)
	dlg.SetOnClosed(func() {
		closed.Store(true)
		runGen.Add(1)
		if activeCancel != nil {
			activeCancel()
			activeCancel = nil
		}
	})
	dlg.Resize(fitBotDialogSize(v.window, 740, 540))
	startRun(act, true)
}

func buildActionTestResultWidgets(res *bot.ActionRunResult, runErr error) []fyne.CanvasObject {
	if runErr != nil {
		return []fyne.CanvasObject{
			NewCalloutBanner("Test Run failed: "+runErr.Error(), badgeRose),
		}
	}
	if res == nil {
		return []fyne.CanvasObject{
			NewCalloutBanner("No execution result returned.", badgeAmber),
		}
	}

	var out []fyne.CanvasObject

	// 1. Summary badges bar.
	statusLbl, statusTone := actionRunStatusBadge(res.Status)
	summaryPills := []fyne.CanvasObject{
		NewBadgePill(statusLbl, statusTone),
		NewBadgePill("Duration: "+formatTraceDuration(res.Duration), badgeSlate),
		NewBadgePill(fmt.Sprintf("%d Step(s)", len(res.Steps)), badgeSky),
	}
	if len(res.VarChanges) > 0 {
		summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d Var Change(s)", len(res.VarChanges)), badgeEmerald))
	}
	summaryPills = append(summaryPills, layout.NewSpacer())
	out = append(out, container.NewHBox(summaryPills...))

	if res.Status == "disabled" {
		out = append(out, newPaddingBox(0, 6, 0, 0, NewCalloutBanner("This action is currently disabled. Enable it on the Actions list to run its steps.", badgeAmber)))
		return out
	}
	if res.Error != "" {
		out = append(out, newPaddingBox(0, 6, 0, 0, NewCalloutBanner("Execution error: "+res.Error, badgeRose)))
	}

	// 2. Step-by-step execution trace.
	out = append(out, NewSubsectionHeader("Execution Steps"))
	if len(res.Steps) == 0 {
		out = append(out, NewCompactRowCard(widget.NewLabel("This action has no sub-action steps.")))
	} else {
		for _, step := range res.Steps {
			stLbl, stTone := stepStatusBadge(step.Status)
			title := fmt.Sprintf("#%d • %s", step.Index, step.Summary)
			if step.ActionName != "" && step.Depth > 0 && !strings.EqualFold(step.ActionName, res.ActionName) {
				title = fmt.Sprintf("#%d • [%s] %s", step.Index, step.ActionName, step.Summary)
			}
			durTxt := canvas.NewText(formatTraceDuration(step.Duration), colorSlateMuted)
			durTxt.TextSize = 12

			stepTop := container.NewHBox(
				NewBadgePill(stLbl, stTone),
				widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
				layout.NewSpacer(),
				container.NewCenter(durTxt),
			)

			stepContent := container.NewVBox(stepTop)
			if strings.TrimSpace(step.Detail) != "" {
				detLbl := widget.NewLabel(step.Detail)
				detLbl.Wrapping = fyne.TextWrapWord
				stepContent.Add(container.NewThemeOverride(detLbl, sharedSubtleTextTheme))
			}

			card := NewCompactRowCard(stepContent)
			indent := float32(min(step.Depth, 4)) * 18
			if indent > 0 {
				card = newPaddingBox(indent, 0, 0, 0, card)
			}
			out = append(out, card)
		}
	}

	// 3. Variable mutations.
	if len(res.VarChanges) > 0 {
		out = append(out, NewSubsectionHeader("Variable Changes"))
		for _, vc := range res.VarChanges {
			var scopeTone badgeTone
			switch vc.Scope {
			case "session":
				scopeTone = badgeAmber
			case "global":
				scopeTone = badgeSky
			default:
				scopeTone = badgeSlate
			}
			var beforeDisp, afterDisp string
			if vc.Sensitive {
				beforeDisp = "(empty)"
				if strings.TrimSpace(vc.Before) != "" {
					beforeDisp = bot.SensitiveValueMask
				}
				afterDisp = "(empty)"
				if vc.Deleted {
					afterDisp = "(deleted)"
				} else if strings.TrimSpace(vc.After) != "" {
					afterDisp = bot.SensitiveValueMask
				}
			} else {
				beforeDisp = formatBotVarCardValue(vc.Kind, vc.Before)
				afterDisp = formatBotVarCardValue(vc.Kind, vc.After)
				if vc.Deleted {
					afterDisp = "(deleted)"
				}
			}
			diffLbl := widget.NewLabel(fmt.Sprintf("%s  →  %s", beforeDisp, afterDisp))
			diffLbl.Wrapping = fyne.TextWrapWord

			topItems := []fyne.CanvasObject{
				NewBadgePill(cleanBotScopeLabel(vc.Scope), scopeTone),
			}
			if vc.Sensitive {
				topItems = append(topItems, NewBadgePill("Sensitive", badgeRose))
			}
			topItems = append(topItems, container.NewCenter(newBotVarTokenPill(vc.Key)), layout.NewSpacer())
			top := container.NewHBox(topItems...)
			out = append(out, NewCompactRowCard(container.NewVBox(top, container.NewThemeOverride(diffLbl, sharedSubtleTextTheme))))
		}
	}

	// 4. Collapsible Test Variables Used section.
	if len(res.InputArgs) > 0 {
		keys := slices.Sorted(maps.Keys(res.InputArgs))
		argLines := make([]string, 0, len(keys))
		for _, k := range keys {
			argLines = append(argLines, fmt.Sprintf("%%%s%% = %q", k, res.InputArgs[k]))
		}
		argsLbl := widget.NewLabel(strings.Join(argLines, "\n"))
		argsLbl.Wrapping = fyne.TextWrapWord
		argsBox := NewSubgroupBox(container.NewThemeOverride(argsLbl, sharedSubtleTextTheme))
		argsBox.Hide()

		expanded := false
		var toggleBtn *widget.Button
		toggleBtn = widget.NewButton(fmt.Sprintf("> Test Variables Used (%d)", len(keys)), func() {
			expanded = !expanded
			if expanded {
				toggleBtn.SetText(fmt.Sprintf("v Test Variables Used (%d)", len(keys)))
				argsBox.Show()
			} else {
				toggleBtn.SetText(fmt.Sprintf("> Test Variables Used (%d)", len(keys)))
				argsBox.Hide()
			}
			argsBox.Refresh()
		})
		toggleBtn.Importance = widget.LowImportance
		out = append(out, newPaddingBox(0, 6, 0, 0, container.NewVBox(container.NewHBox(toggleBtn, layout.NewSpacer()), argsBox)))
	}

	return out
}
