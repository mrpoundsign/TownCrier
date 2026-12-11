package ui

import (
	"testing"

	"fyne.io/fyne/v2/test"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestBodyBlockStepTreeNavigationAndClipboard(t *testing.T) {
	act := config.BotActionDef{
		ID:      "act-body-tree",
		Name:    "Body Tree Test",
		Enabled: true,
		SubActions: []config.BotSubActionDef{
			{ID: "top", Kind: "comment", Text: "Before", Enabled: true},
			{
				ID:          "rep-1",
				Kind:        "repeat",
				Mode:        "inline",
				RepeatCount: "3",
				Enabled:     true,
				SubActions: []config.BotSubActionDef{
					{ID: "r-child", Kind: "comment", Text: "Inside Repeat", Enabled: true},
				},
			},
			{
				ID:       "wh-1",
				Kind:     "while",
				LHS:      "%x%",
				Operator: "lt",
				RHS:      "5",
				Enabled:  true,
			},
		},
	}

	require.True(t, act.SubActions[1].IsInlineLoop())
	require.True(t, act.SubActions[1].HasBodyBlock())
	require.True(t, act.SubActions[2].HasBodyBlock())
	require.True(t, actionHasNestedBlocks(act.SubActions))

	allExpanded := func(_ []subActionBranchRef, _ config.BotSubActionDef, _ int) bool { return true }

	// Step down from "top" above expanded Repeat enters Repeat.Body[0].
	dPath, dIdx, dOK := computeStepDownTarget(&act, subActionLoc{stepIdx: 0}, allExpanded)
	require.True(t, dOK)
	require.Equal(t, []subActionBranchRef{{stepIdx: 1, branch: "body"}}, dPath)
	require.Equal(t, 0, dIdx)
	require.True(t, moveSubAction(&act, subActionLoc{stepIdx: 0}, dPath, dIdx))
	require.Equal(t, []string{"top", "r-child"}, []string{act.SubActions[0].SubActions[0].ID, act.SubActions[0].SubActions[1].ID})

	// Step down from bottom of Repeat.Body exits to Root[1] (above wh-1).
	dPath, dIdx, dOK = computeStepDownTarget(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "body"}}, stepIdx: 1}, allExpanded)
	require.True(t, dOK)
	require.Empty(t, dPath)
	require.Equal(t, 1, dIdx)
	require.True(t, moveSubAction(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "body"}}, stepIdx: 1}, dPath, dIdx))
	require.Equal(t, "r-child", act.SubActions[1].ID)

	// Step up from Root[1] (below expanded Repeat) enters Repeat.Body end.
	uPath, uIdx, uOK := computeStepUpTarget(&act, subActionLoc{stepIdx: 1}, allExpanded)
	require.True(t, uOK)
	require.Equal(t, []subActionBranchRef{{stepIdx: 0, branch: "body"}}, uPath)
	require.Equal(t, 1, uIdx)

	// Cycle protection: cannot move Repeat into its own Body.
	require.False(t, moveSubAction(&act, subActionLoc{stepIdx: 0}, []subActionBranchRef{{stepIdx: 0, branch: "body"}}, 0))

	// Move target list includes Repeat and While Body targets.
	targets := collectSubActionMoveTargets(&act, subActionLoc{stepIdx: 1})
	labels := make([]string, 0, len(targets))
	for _, tgt := range targets {
		labels = append(labels, tgt.label)
	}
	require.Contains(t, labels, "Repeat (3x) #1 → Body")
	require.Contains(t, labels, "While (%x% lt 5) #3 → Body")

	// Clipboard insertion into Body works cleanly.
	require.True(t, canInsertSubActionsAt(&act, []subActionBranchRef{{stepIdx: 0, branch: "body"}}, []config.BotSubActionDef{
		{ID: "p1", Kind: "break", Mode: "continue", Enabled: true},
	}))
}

func TestRepeatForEachInlineEditorsAndBreakDecode(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	win := fyneApp.NewWindow("Loop Editors Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Helper", Enabled: true},
	}
	targetLabels := []string{"Helper"}
	targetMap := map[string]string{"Helper": "act-1"}
	targetRev := map[string]string{"act-1": "Helper"}

	// New Repeat defaults to Inline Steps mode and clears TargetActionID on ApplyTo.
	repNew := newBotRepeatEditor(win, config.BotSubActionDef{Kind: "repeat"}, targetLabels, targetMap, targetRev, nil, nil)
	require.Equal(t, "inline", botOptionKey(botLoopExecModeOptions, repNew.modeSelect.Selected))
	require.False(t, repNew.targetActRow.Visible())

	var outInline config.BotSubActionDef
	outInline.Kind = "repeat"
	repNew.ApplyTo(&outInline)
	require.Equal(t, "inline", outInline.Mode)
	require.Empty(t, outInline.TargetActionID)
	require.True(t, outInline.IsInlineLoop())

	// New For Each defaults to Inline Steps mode too.
	feNew := newBotForEachEditor(win, cfg.Bot, nil, config.BotSubActionDef{Kind: "foreach"}, targetLabels, targetMap, targetRev, nil, nil)
	require.Equal(t, "inline", botOptionKey(botLoopExecModeOptions, feNew.modeSelect.Selected))
	require.False(t, feNew.targetActRow.Visible())
	feNew.modeSelect.SetSelected(botOptionLabel(botLoopExecModeOptions, "action"))
	require.True(t, feNew.targetActRow.Visible())

	var outAction config.BotSubActionDef
	outAction.Kind = "foreach"
	feNew.ApplyTo(&outAction)
	require.Equal(t, "action", outAction.Mode)
	require.Equal(t, "act-1", outAction.TargetActionID)
	require.False(t, outAction.IsInlineLoop())

	// If/Else decodeConditionBranch keeps Break Loop and Continue Loop as custom steps (not collapsed to "break").
	mLoop, _, customLoop := decodeConditionBranch([]config.BotSubActionDef{{ID: "b1", Kind: "break", Mode: "loop", Enabled: true}})
	require.Equal(t, "custom", mLoop)
	require.Len(t, customLoop, 1)

	mCont, _, customCont := decodeConditionBranch([]config.BotSubActionDef{{ID: "b2", Kind: "break", Mode: "continue", Enabled: true}})
	require.Equal(t, "custom", mCont)
	require.Len(t, customCont, 1)

	mStop, _, _ := decodeConditionBranch([]config.BotSubActionDef{{ID: "b3", Kind: "break", Enabled: true}})
	require.Equal(t, "break", mStop)

	// Two-step [run_action, break] preserves Break Loop and Continue Loop as custom steps.
	mRunLoop, _, customRunLoop := decodeConditionBranch([]config.BotSubActionDef{
		{ID: "r1", Kind: "run_action", TargetActionID: "act-1", Enabled: true},
		{ID: "b4", Kind: "break", Mode: "loop", Enabled: true},
	})
	require.Equal(t, "custom", mRunLoop)
	require.Len(t, customRunLoop, 2)

	mRunCont, _, customRunCont := decodeConditionBranch([]config.BotSubActionDef{
		{ID: "r2", Kind: "run_action", TargetActionID: "act-1", Enabled: true},
		{ID: "b5", Kind: "break", Mode: "continue", Enabled: true},
	})
	require.Equal(t, "custom", mRunCont)
	require.Len(t, customRunCont, 2)

	mRunStop, actStopID, _ := decodeConditionBranch([]config.BotSubActionDef{
		{ID: "r3", Kind: "run_action", TargetActionID: "act-1", Enabled: true},
		{ID: "b6", Kind: "break", Mode: "action", Enabled: true},
	})
	require.Equal(t, "run_action_break", mRunStop)
	require.Equal(t, "act-1", actStopID)

	// stepReferencesAction ignores inactive SubActions retained inside action-mode repeat/foreach.
	require.False(t, stepReferencesAction([]config.BotSubActionDef{
		{
			ID:             "rep-action",
			Kind:           "repeat",
			Mode:           "action",
			TargetActionID: "act-other",
			SubActions: []config.BotSubActionDef{
				{ID: "stale", Kind: "run_action", TargetActionID: "act-1"},
			},
		},
	}, "act-1", "Helper"))
}
