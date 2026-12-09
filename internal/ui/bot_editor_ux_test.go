package ui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestBotRepeatEditorSummaryAndPicker(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Repeat Editor Test")
	defer win.Close()

	var repeatPicker *botPickerItem
	for _, it := range botSubActionKindPickerItems() {
		if it.Key == "repeat" {
			cp := it
			repeatPicker = &cp
			break
		}
	}
	require.NotNil(t, repeatPicker)
	require.Equal(t, "Variables & Logic", repeatPicker.Group)

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "beeps", Scope: "global_persistent", Kind: "int", DefaultValue: "3"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-beep", Name: "Beep Private", Enabled: true},
	}

	numVars := BotNumericTemplateVars(cfg.Bot, nil, nil)
	var hasLoopIter bool
	for _, tv := range numVars {
		if tv.Var == "%loopIteration%" {
			hasLoopIter = true
			break
		}
	}
	require.True(t, hasLoopIter, "expected %%loopIteration%% in BotNumericTemplateVars")

	view := NewBotTabView(win, nil, nil)
	targetLabels := []string{"Beep Private"}
	targetMap := map[string]string{"Beep Private": "act-beep"}
	targetRev := map[string]string{"act-beep": "Beep Private"}

	// Blank new step defaults RepeatCount to "3".
	edNew := newBotRepeatEditor(win, config.BotSubActionDef{Kind: "repeat"}, targetLabels, targetMap, targetRev, numVars, nil)
	require.Equal(t, "3", edNew.countEntry.Text)

	// Existing step loads values cleanly and ApplyTo persists edits.
	existing := config.BotSubActionDef{
		ID:             "sa-rep",
		Kind:           "repeat",
		Enabled:        true,
		RepeatCount:    "%global.beeps%",
		TargetActionID: "act-beep",
		DelayMs:        250,
		StopOnBreak:    true,
	}
	ed := newBotRepeatEditor(win, existing, targetLabels, targetMap, targetRev, numVars, nil)
	require.Equal(t, "%global.beeps%", ed.countEntry.Text)
	require.True(t, ed.stopOnBreakChk.Checked)

	ed.countEntry.SetText("5")
	ed.delayEntry.SetText("400")
	ed.stopOnBreakChk.SetChecked(true)
	var applied config.BotSubActionDef
	applied.Kind = "repeat"
	ed.ApplyTo(&applied)
	require.Equal(t, "5", applied.RepeatCount)
	require.Equal(t, "act-beep", applied.TargetActionID)
	require.Equal(t, 400, applied.DelayMs)
	require.True(t, applied.StopOnBreak)

	sum := view.summarizeSubAction(cfg.Bot, applied)
	require.Equal(t, "Repeat 5 time(s) -> Beep Private (400ms delay, stop on break)", sum)

	sumEmpty := view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{Kind: "repeat", TargetActionID: "act-beep"})
	require.Equal(t, "Repeat 0 time(s) -> Beep Private", sumEmpty)
}

func TestSubActionMoveTreeAndBoundaryArrows(t *testing.T) {
	act := config.BotActionDef{
		ID:      "act-tree",
		Name:    "Tree Test",
		Enabled: true,
		SubActions: []config.BotSubActionDef{
			{ID: "A", Kind: "comment", Text: "Step A", Enabled: true},
			{
				ID:       "IF1",
				Kind:     "if_else",
				LHS:      "%user%",
				Operator: "not_empty",
				Enabled:  true,
				ThenSubActions: []config.BotSubActionDef{
					{ID: "T1", Kind: "comment", Text: "Then 1", Enabled: true},
				},
				ElseSubActions: []config.BotSubActionDef{
					{ID: "E1", Kind: "comment", Text: "Else 1", Enabled: true},
				},
			},
			{ID: "B", Kind: "comment", Text: "Step B", Enabled: true},
		},
	}

	// 1. Cycle protection: cannot move IF1 into its own Then or Else branch.
	require.False(t, moveSubAction(&act, subActionLoc{stepIdx: 1}, []subActionBranchRef{{stepIdx: 1, branch: "then"}}, 0))
	require.False(t, moveSubAction(&act, subActionLoc{stepIdx: 1}, []subActionBranchRef{{stepIdx: 1, branch: "else"}}, 0))

	// 2. Move A (at index 0, BEFORE IF1 at index 1) into IF1.Else[0]: verifies index adjustment for IF1 (1 -> 0).
	require.True(t, moveSubAction(&act, subActionLoc{stepIdx: 0}, []subActionBranchRef{{stepIdx: 1, branch: "else"}}, 0))
	require.Len(t, act.SubActions, 2)
	require.Equal(t, "IF1", act.SubActions[0].ID)
	require.Equal(t, "B", act.SubActions[1].ID)
	require.Equal(t, []string{"A", "E1"}, []string{act.SubActions[0].ElseSubActions[0].ID, act.SubActions[0].ElseSubActions[1].ID})

	// 3. Move B into IF1.Then[0].
	require.True(t, moveSubAction(&act, subActionLoc{stepIdx: 1}, []subActionBranchRef{{stepIdx: 0, branch: "then"}}, 0))
	require.Len(t, act.SubActions, 1)
	require.Equal(t, []string{"B", "T1"}, []string{act.SubActions[0].ThenSubActions[0].ID, act.SubActions[0].ThenSubActions[1].ID})

	// 4. Boundary-crossing Down / Up arrows walk Root -> Expanded Then -> Else -> Root cleanly.
	// Put B back above IF1: now Root = [B, IF1(Then:[T1], Else:[A, E1])]
	require.True(t, moveSubAction(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "then"}}, stepIdx: 0}, nil, 0))
	require.Equal(t, []string{"B", "IF1"}, []string{act.SubActions[0].ID, act.SubActions[1].ID})

	allExpanded := func(_ []subActionBranchRef, _ config.BotSubActionDef, _ int) bool { return true }
	noneExpanded := func(_ []subActionBranchRef, _ config.BotSubActionDef, _ int) bool { return false }

	// From B above expanded IF1 -> enters IF1.Then[0].
	dPath, dIdx, dOK := computeStepDownTarget(&act, subActionLoc{stepIdx: 0}, allExpanded)
	require.True(t, dOK)
	require.Equal(t, []subActionBranchRef{{stepIdx: 1, branch: "then"}}, dPath)
	require.Equal(t, 0, dIdx)
	require.True(t, moveSubAction(&act, subActionLoc{stepIdx: 0}, dPath, dIdx))
	require.Equal(t, "IF1", act.SubActions[0].ID)
	require.Equal(t, []string{"B", "T1"}, []string{act.SubActions[0].ThenSubActions[0].ID, act.SubActions[0].ThenSubActions[1].ID})

	// B at Then[0] Down -> swaps with T1 -> Then[1].
	dPath, dIdx, dOK = computeStepDownTarget(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "then"}}, stepIdx: 0}, allExpanded)
	require.True(t, dOK)
	require.True(t, moveSubAction(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "then"}}, stepIdx: 0}, dPath, dIdx))
	require.Equal(t, []string{"T1", "B"}, []string{act.SubActions[0].ThenSubActions[0].ID, act.SubActions[0].ThenSubActions[1].ID})

	// B at bottom of Then -> Down hops to Else[0].
	dPath, dIdx, dOK = computeStepDownTarget(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "then"}}, stepIdx: 1}, allExpanded)
	require.True(t, dOK)
	require.Equal(t, []subActionBranchRef{{stepIdx: 0, branch: "else"}}, dPath)
	require.Equal(t, 0, dIdx)
	require.True(t, moveSubAction(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "then"}}, stepIdx: 1}, dPath, dIdx))
	require.Equal(t, "B", act.SubActions[0].ElseSubActions[0].ID)

	// B at top of Else -> Up hops back to bottom of Then.
	uPath, uIdx, uOK := computeStepUpTarget(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "else"}}, stepIdx: 0}, allExpanded)
	require.True(t, uOK)
	require.Equal(t, []subActionBranchRef{{stepIdx: 0, branch: "then"}}, uPath)
	require.Equal(t, 1, uIdx)

	// B at bottom of Else -> Down pops out below IF1 at Root[1].
	require.True(t, moveSubAction(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "else"}}, stepIdx: 0}, []subActionBranchRef{{stepIdx: 0, branch: "else"}}, 3))
	dPath, dIdx, dOK = computeStepDownTarget(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "else"}}, stepIdx: 2}, allExpanded)
	require.True(t, dOK)
	require.Empty(t, dPath)
	require.Equal(t, 1, dIdx)
	require.True(t, moveSubAction(&act, subActionLoc{path: []subActionBranchRef{{stepIdx: 0, branch: "else"}}, stepIdx: 2}, dPath, dIdx))
	require.Equal(t, []string{"IF1", "B"}, []string{act.SubActions[0].ID, act.SubActions[1].ID})

	// Collapsed IF1: Up from B skips IF1 and lands above IF1 (Root[0]).
	uPath, uIdx, uOK = computeStepUpTarget(&act, subActionLoc{stepIdx: 1}, noneExpanded)
	require.True(t, uOK)
	require.Empty(t, uPath)
	require.Equal(t, 0, uIdx)

	// 5. Move target picker options list Root + Then + Else cleanly.
	targets := collectSubActionMoveTargets(&act, subActionLoc{stepIdx: 1})
	targetLabels := make([]string, 0, len(targets))
	for _, tgt := range targets {
		targetLabels = append(targetLabels, tgt.label)
	}
	require.Contains(t, targetLabels, "Root (Top)")
	require.Contains(t, targetLabels, "If #1 (%user% not_empty) → Then")
	require.Contains(t, targetLabels, "If #1 (%user% not_empty) → Else")

	// 6. Max nesting depth guard rejects moving child-bearing If into depth maxSubActionNestingDepth.
	deepLeaf := config.BotSubActionDef{ID: "leaf", Kind: "comment", Text: "deep", Enabled: true}
	nestedIfWithChild := config.BotSubActionDef{
		ID: "if-parent", Kind: "if_else", Enabled: true,
		ThenSubActions: []config.BotSubActionDef{deepLeaf},
	}
	// Build depth 6 chain: If0 -> If1 -> ... -> If5 (len(path)=6 points into If5.Then).
	cur := &config.BotActionDef{
		ID:      "act-deep",
		Enabled: true,
		SubActions: []config.BotSubActionDef{
			nestedIfWithChild,
			{
				ID: "d0", Kind: "if_else", Enabled: true,
				ThenSubActions: []config.BotSubActionDef{{
					ID: "d1", Kind: "if_else", Enabled: true,
					ThenSubActions: []config.BotSubActionDef{{
						ID: "d2", Kind: "if_else", Enabled: true,
						ThenSubActions: []config.BotSubActionDef{{
							ID: "d3", Kind: "if_else", Enabled: true,
							ThenSubActions: []config.BotSubActionDef{{
								ID: "d4", Kind: "if_else", Enabled: true,
								ThenSubActions: []config.BotSubActionDef{{
									ID: "d5", Kind: "if_else", Enabled: true,
								}},
							}},
						}},
					}},
				}},
			},
		},
	}
	path6 := []subActionBranchRef{
		{stepIdx: 1, branch: "then"},
		{stepIdx: 0, branch: "then"},
		{stepIdx: 0, branch: "then"},
		{stepIdx: 0, branch: "then"},
		{stepIdx: 0, branch: "then"},
		{stepIdx: 0, branch: "then"},
	}
	// Subtree depth of nestedIfWithChild is 1; 6 + 1 = 7 > 6 -> rejected!
	require.False(t, canMoveSubActionTo(cur, subActionLoc{stepIdx: 0}, path6))
	// Depth 5 (path5) + 1 = 6 <= 6 -> allowed!
	require.True(t, canMoveSubActionTo(cur, subActionLoc{stepIdx: 0}, path6[:5]))
}

func TestSubActionDropSlotsAndDragHandle(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	act := config.BotActionDef{
		ID:      "act-drag",
		Name:    "Drag Flow",
		Enabled: true,
		SubActions: []config.BotSubActionDef{
			{ID: "step-a", Kind: "comment", Text: "Alpha", Enabled: true},
			{
				ID: "step-if", Kind: "if_else", LHS: "%user%", Operator: "not_empty", Enabled: true,
			},
			{ID: "step-b", Kind: "comment", Text: "Beta", Enabled: true},
		},
	}

	// Pure geometry slot tests (dedupe + empty branch target + cycle filter).
	rects := []subActionAnchorRect{
		{x: 10, y: 0, width: 400, height: 36, path: nil, stepIdx: 0, branchLabel: "Root"},
		{x: 10, y: 38, width: 400, height: 140, path: nil, stepIdx: 1, branchLabel: "Root"},
		{x: 32, y: 92, width: 360, height: 22, path: []subActionBranchRef{{stepIdx: 1, branch: "then"}}, isEmptyBranch: true, branchLabel: "If #2 → Then"},
		{x: 32, y: 140, width: 360, height: 22, path: []subActionBranchRef{{stepIdx: 1, branch: "else"}}, isEmptyBranch: true, branchLabel: "If #2 → Else"},
		{x: 10, y: 180, width: 400, height: 36, path: nil, stepIdx: 2, branchLabel: "Root"},
	}

	slotsForA := buildSubActionDropSlots(&act, subActionLoc{stepIdx: 0}, rects)
	closestThen, ok := findClosestDropSlot(slotsForA, 102)
	require.True(t, ok)
	require.Equal(t, []subActionBranchRef{{stepIdx: 1, branch: "then"}}, closestThen.path)
	require.Equal(t, 0, closestThen.insertIdx)

	// Dragging IF itself filters out its own Then/Else branch slots cleanly.
	slotsForIf := buildSubActionDropSlots(&act, subActionLoc{stepIdx: 1}, rects)
	for _, s := range slotsForIf {
		require.Empty(t, s.path, "dragging IF should filter out nested Then/Else child slots")
	}

	// Full BotTabView drop-on-release drag handle test.
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{act}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Drag Handle Test")
	defer win.Close()

	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) { lastStatus = msg })
	tabs := view.Build().(*container.AppTabs)
	tabs.SelectIndex(1)
	view.selectedActionID = "act-drag"
	ifKey := view.ifStepExpandKey("act-drag", nil, act.SubActions[1], 1)
	view.expandedIfSteps[ifKey] = true

	// Provide deterministic vertical positions for headless driver coordinate mapping.
	view.dragPosFn = func(obj fyne.CanvasObject) fyne.Position {
		if obj == view.actionsDragLayer {
			return fyne.NewPos(0, 0)
		}
		if h, isHandle := obj.(*subActionDragHandle); isHandle {
			return fyne.NewPos(16, float32(h.stepIdx)*40+10)
		}
		var hasAlpha, hasIf, hasThenEmpty, hasElseEmpty, hasBeta bool
		findWidgetsInTree(obj, func(o fyne.CanvasObject) {
			if lbl, ok := o.(*widget.Label); ok {
				switch {
				case strings.Contains(lbl.Text, "Alpha"):
					hasAlpha = true
				case strings.Contains(lbl.Text, "If %user%"):
					hasIf = true
				case strings.Contains(lbl.Text, "(no Then steps)"):
					hasThenEmpty = true
				case strings.Contains(lbl.Text, "(no Else steps)"):
					hasElseEmpty = true
				case strings.Contains(lbl.Text, "Beta"):
					hasBeta = true
				}
			}
		})
		switch {
		case hasThenEmpty && hasElseEmpty:
			return fyne.NewPos(32, 160)
		case hasElseEmpty:
			return fyne.NewPos(32, 150)
		case hasThenEmpty:
			return fyne.NewPos(32, 110)
		case hasAlpha:
			return fyne.NewPos(12, 10)
		case hasIf:
			return fyne.NewPos(12, 50)
		case hasBeta:
			return fyne.NewPos(12, 200)
		default:
			return fyne.NewPos(12, 85)
		}
	}

	view.Refresh()
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(960, 700))
	if view.actionsDragLayer != nil {
		view.actionsDragLayer.Resize(fyne.NewSize(620, 500))
	}

	var handles []*subActionDragHandle
	findWidgetsInTree(view.actionsBox, func(o fyne.CanvasObject) {
		if h, ok := o.(*subActionDragHandle); ok {
			handles = append(handles, h)
		}
	})
	require.Len(t, handles, 3)

	dragHandleA := handles[0]
	// Below 6px deadzone -> should not show indicator or move step on release.
	dragHandleA.Dragged(&fyne.DragEvent{Position: fyne.NewPos(2, 2), Dragged: fyne.Delta{DX: 2, DY: 2}})
	require.False(t, view.isSubActionDragIndicatorVisible())
	dragHandleA.DragEnd()
	require.Len(t, sess.Config().Bot.Actions[0].SubActions, 3)

	// Drag past deadzone over Then empty slot (~Y=121 -> handle at Y=10 + ev.Position.Y=111) and release.
	dragHandleA.Dragged(&fyne.DragEvent{Position: fyne.NewPos(0, 111), Dragged: fyne.Delta{DX: 0, DY: 111}})
	require.True(t, view.isSubActionDragIndicatorVisible())
	require.Contains(t, view.actionsDragBadgeTxt.Text, "Then")

	dragHandleA.DragEnd()
	require.False(t, view.isSubActionDragIndicatorVisible())
	require.Contains(t, lastStatus, "Moved step")

	updatedAct := sess.Config().Bot.Actions[0]
	require.Len(t, updatedAct.SubActions, 2)
	require.Equal(t, "step-if", updatedAct.SubActions[0].ID)
	require.Len(t, updatedAct.SubActions[0].ThenSubActions, 1)
	require.Equal(t, "step-a", updatedAct.SubActions[0].ThenSubActions[0].ID)
}

func TestBotTabDeleteConfirmations(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Queues = append(cfg.Bot.Queues, config.BotQueueDef{ID: "q-vip", Name: "VIP Queue", Blocking: true})
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-1", Name: "Hi Command", Trigger: "!hi", ActionID: "act-main", Enabled: true},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{ID: "trig-1", Name: "Sub Alert", Source: "platform_event", EventKind: "sub", ActionID: "act-main", Enabled: true},
	}
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-1", Name: "Mute Beep Timer", IntervalSeconds: 30, ActionID: "act-main", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Check Mute Voice", Phrase: "am i muted", ActionID: "act-main", Enabled: true},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-main",
			Name:    "Main Flow",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "sa-if", Kind: "if_else", LHS: "%user%", Operator: "not_empty", Enabled: true,
					ThenSubActions: []config.BotSubActionDef{
						{ID: "sa-t1", Kind: "comment", Text: "Child 1", Enabled: true},
						{ID: "sa-t2", Kind: "comment", Text: "Child 2", Enabled: true},
					},
				},
				{ID: "sa-tail", Kind: "comment", Text: "Tail Step", Enabled: true},
			},
		},
		{
			ID:      "act-caller",
			Name:    "Caller Flow",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-call", Kind: "run_action", TargetActionID: "act-main", Enabled: true},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Delete Confirmations Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()
	view.selectedActionID = "act-main"
	view.Refresh()

	type promptReq struct {
		title   string
		message string
		label   string
		confirm func()
	}
	var prompts []promptReq
	view.confirmActionFn = func(title, message, confirmLabel string, onConfirm func()) {
		prompts = append(prompts, promptReq{title: title, message: message, label: confirmLabel, confirm: onConfirm})
	}
	pop := func() promptReq {
		require.NotEmpty(t, prompts)
		p := prompts[len(prompts)-1]
		prompts = prompts[:len(prompts)-1]
		return p
	}
	trashButtonsIn := func(root fyne.CanvasObject, icon fyne.Resource) []*widget.Button {
		var btns []*widget.Button
		findWidgetsInTree(root, func(o fyne.CanvasObject) {
			if b, ok := o.(*widget.Button); ok && b.Icon == icon && b.Text == "" {
				btns = append(btns, b)
			}
		})
		return btns
	}

	// 1. Step delete confirmation warns about nested child steps; Cancel keeps, Confirm deletes.
	actTrashBtns := trashButtonsIn(view.actionsBox, resIconTrashMuted)
	// [0] is action card delete button, [1] is step 1 (if_else), [2] is step 2 (tail).
	require.GreaterOrEqual(t, len(actTrashBtns), 3)
	test.Tap(actTrashBtns[1])
	p := pop()
	require.Equal(t, "Delete Step", p.title)
	require.Equal(t, "Delete", p.label)
	require.Contains(t, p.message, "2 nested child step(s)")
	require.Len(t, sess.Config().Bot.Actions[0].SubActions, 2) // Cancel/unconfirmed keeps
	p.confirm()
	require.Len(t, sess.Config().Bot.Actions[0].SubActions, 1)

	// 2. Action delete confirmation lists Command/Trigger/Timer/Voice/Action references; Confirm deletes.
	actTrashBtns = trashButtonsIn(view.actionsBox, resIconTrashMuted)
	require.GreaterOrEqual(t, len(actTrashBtns), 1)
	test.Tap(actTrashBtns[0])
	p = pop()
	require.Equal(t, "Delete Action", p.title)
	require.Contains(t, p.message, "Main Flow")
	require.Contains(t, p.message, "Command !hi")
	require.Contains(t, p.message, "Trigger Sub Alert")
	require.Contains(t, p.message, "Timer Mute Beep Timer")
	require.Contains(t, p.message, "Voice Command Check Mute Voice")
	require.Contains(t, p.message, "Action Caller Flow")
	require.Len(t, sess.Config().Bot.Actions, 2)
	p.confirm()
	require.Len(t, sess.Config().Bot.Actions, 1)

	// 3. Chat Command delete confirmation.
	cmdBtns := findThemeDeleteButtons(view.commandsBox)
	require.Len(t, cmdBtns, 1)
	test.Tap(cmdBtns[0])
	p = pop()
	require.Equal(t, "Delete Command", p.title)
	require.Contains(t, p.message, "!hi")
	require.Len(t, sess.Config().Bot.Commands, 1)
	p.confirm()
	require.Empty(t, sess.Config().Bot.Commands)

	// 4. Event Trigger delete confirmation.
	trigBtns := findThemeDeleteButtons(view.triggersBox)
	require.Len(t, trigBtns, 1)
	test.Tap(trigBtns[0])
	p = pop()
	require.Equal(t, "Delete Trigger", p.title)
	require.Contains(t, p.message, "Sub Alert")
	require.Len(t, sess.Config().Bot.Triggers, 1)
	p.confirm()
	require.Empty(t, sess.Config().Bot.Triggers)

	// 5. Timer delete confirmation.
	timerBtns := findThemeDeleteButtons(view.timersBox)
	require.Len(t, timerBtns, 1)
	test.Tap(timerBtns[0])
	p = pop()
	require.Equal(t, "Delete Timer", p.title)
	require.Contains(t, p.message, "Mute Beep Timer")
	require.Len(t, sess.Config().Bot.Timers, 1)
	p.confirm()
	require.Empty(t, sess.Config().Bot.Timers)

	// 6. Voice Command delete confirmation.
	vcBtns := findThemeDeleteButtons(view.voiceCmdsBox)
	require.Len(t, vcBtns, 1)
	test.Tap(vcBtns[0])
	p = pop()
	require.Equal(t, "Delete Voice Command", p.title)
	require.Contains(t, p.message, "Check Mute Voice")
	require.Len(t, sess.Config().Bot.VoiceCommands, 1)
	p.confirm()
	require.Empty(t, sess.Config().Bot.VoiceCommands)

	// 7. Custom Queue delete confirmation.
	qBtns := trashButtonsIn(view.queuesBox, resIconTrashMuted)
	require.Len(t, qBtns, 1)
	test.Tap(qBtns[0])
	p = pop()
	require.Equal(t, "Delete Queue", p.title)
	require.Contains(t, p.message, "VIP Queue")
	require.Len(t, sess.Config().Bot.Queues, 3) // default, concurrent, q-vip
	p.confirm()
	require.Len(t, sess.Config().Bot.Queues, 2)
}

func findThemeDeleteButtons(root fyne.CanvasObject) []*widget.Button {
	var out []*widget.Button
	findWidgetsInTree(root, func(o fyne.CanvasObject) {
		if b, ok := o.(*widget.Button); ok && b.Text == "" && b.Importance == widget.MediumImportance && b.Icon != nil {
			out = append(out, b)
		}
	})
	return out
}

func TestCommentStepRowStylingAndLogDistinction(t *testing.T) {
	plain := config.BotSubActionDef{ID: "c1", Kind: "comment", Text: "Section Header", CommentColor: "#0080FF", Enabled: true}
	emptyPlain := config.BotSubActionDef{ID: "c2", Kind: "comment", Enabled: true}
	logStep := config.BotSubActionDef{ID: "c3", Kind: "comment", Operation: "log", Text: "Hello %user%", Enabled: true}

	require.True(t, isPlainCommentStep(plain))
	require.True(t, isPlainCommentStep(emptyPlain))
	require.False(t, isPlainCommentStep(logStep))

	for _, tc := range []struct {
		step config.BotSubActionDef
		want string
	}{
		{step: plain, want: "// Section Header"},
		{step: emptyPlain, want: "// (empty comment)"},
	} {
		row := buildCommentStepRow(tc.step, widget.NewLabel(""), widget.NewLabel(""))
		var gotTexts []string
		findWidgetsInTree(row, func(o fyne.CanvasObject) {
			if l, ok := o.(*widget.Label); ok && l.Text != "" {
				gotTexts = append(gotTexts, l.Text)
			}
		})
		require.Contains(t, gotTexts, tc.want)
	}
}

func TestSensitiveVariableUIRevealSummaryEditorAndPromotion(t *testing.T) {
	require.Equal(t, "(empty)", formatBotVarDisplayValue("string", "", true, false))
	require.Equal(t, "(empty)", formatBotVarDisplayValue("list", "[]", true, false))
	require.Equal(t, maskedSecretDisplay, formatBotVarDisplayValue("string", "secret-val", true, false))
	require.Equal(t, `"secret-val"`, formatBotVarDisplayValue("string", "secret-val", true, true))

	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())
	win := fyneApp.NewWindow("Sensitive Vars Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "apiKey", Scope: "global", Kind: "string", DefaultValue: "def-secret", Sensitive: true},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-1",
			Name:    "Use Key",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-1", Kind: "set_var", Enabled: true, Scope: "global_persistent", Key: "apiKey", Value: "live-secret-999"},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())
	st := sess.BotEngine().Store()
	require.NoError(t, st.SetGlobalVar("apiKey", "string", "live-secret-999", false))
	require.NoError(t, st.SetGlobalVar("rtSecret", "string", "runtime-tok", false))

	view := NewBotTabView(win, sess, nil)
	view.selectedActionID = "act-1"

	// 1. Sub-action summary masks sensitive variable value.
	sum := view.summarizeSubAction(sess.Config().Bot, cfg.Bot.Actions[0].SubActions[0])
	require.NotContains(t, sum, "live-secret-999")
	require.Contains(t, sum, maskedSecretDisplay)

	// 2. Declared variable card masks by default, reveals when eye icon tapped, and re-hides on second tap.
	cardHidden := view.buildDeclaredVarCard(sess.Config().Bot, cfg.Bot.Variables[0], st)
	var hiddenTexts []string
	var eyeBtn *widget.Button
	findWidgetsInTree(cardHidden, func(o fyne.CanvasObject) {
		if l, ok := o.(*widget.Label); ok {
			hiddenTexts = append(hiddenTexts, l.Text)
		}
		if b, ok := o.(*widget.Button); ok && b.Icon == theme.VisibilityIcon() {
			eyeBtn = b
		}
	})
	joinedHidden := strings.Join(hiddenTexts, " ")
	require.NotContains(t, joinedHidden, "live-secret-999")
	require.NotContains(t, joinedHidden, "def-secret")
	require.Contains(t, joinedHidden, maskedSecretDisplay)
	require.NotNil(t, eyeBtn)

	test.Tap(eyeBtn)
	cardShown := view.buildDeclaredVarCard(sess.Config().Bot, cfg.Bot.Variables[0], st)
	var shownTexts []string
	var hideBtn *widget.Button
	findWidgetsInTree(cardShown, func(o fyne.CanvasObject) {
		if l, ok := o.(*widget.Label); ok {
			shownTexts = append(shownTexts, l.Text)
		}
		if b, ok := o.(*widget.Button); ok && b.Icon == theme.VisibilityOffIcon() {
			hideBtn = b
		}
	})
	joinedShown := strings.Join(shownTexts, " ")
	require.Contains(t, joinedShown, "live-secret-999")
	require.Contains(t, joinedShown, "def-secret")
	require.NotNil(t, hideBtn)

	test.Tap(hideBtn)
	require.False(t, view.isVarRevealed(varCardKey("global", "apiKey")))

	// 3. set_var editor masks Password field for sensitive targets and toggles via eye button.
	ed := newBotSetVarEditor(win, cfg.Bot, &cfg.Bot.Actions[0], cfg.Bot.Actions[0].SubActions[0], BotTemplateVars(), nil)
	require.True(t, ed.valEntry.Password)
	require.True(t, ed.defaultValEntry.Password)
	test.Tap(ed.valToggleBtn)
	require.False(t, ed.valEntry.Password)
	test.Tap(ed.valToggleBtn)
	require.True(t, ed.valEntry.Password)

	// 4. Runtime variable inline editor allows promoting runtime variable to Declared Sensitive.
	rtKey := runtimeVarCardKey(false, "rtSecret")
	view.setVarExpanded(rtKey, true)
	rtCard := view.buildRuntimeVarCard(bot.VarEntry{Key: "rtSecret", Kind: "string", Value: "runtime-tok"}, false, st)
	var sensChk *widget.Check
	var saveBtn *widget.Button
	findWidgetsInTree(rtCard, func(o fyne.CanvasObject) {
		if c, ok := o.(*widget.Check); ok && strings.Contains(c.Text, "Sensitive") {
			sensChk = c
		}
		if b, ok := o.(*widget.Button); ok && b.Text == "Save Changes" {
			saveBtn = b
		}
	})
	require.NotNil(t, sensChk)
	require.NotNil(t, saveBtn)
	sensChk.SetChecked(true)
	test.Tap(saveBtn)
	require.True(t, sess.Config().Bot.IsVariableSensitive("global", "rtSecret"))
}

func TestBotTabOpenBotDataFolderButton(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())
	win := fyneApp.NewWindow("Bot Data Folder Test")
	defer win.Close()

	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	store, err := config.NewFileStore(config.TestLocations(tmpDir))
	require.NoError(t, err)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	wantDir := filepath.Join(tmpDir, "bot-data")
	require.Equal(t, wantDir, sess.BotDataDir())

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()
	require.NotNil(t, view.sbOpenBotDataBtn)

	origOpenFolder := openFolderFunc
	defer func() { openFolderFunc = origOpenFolder }()
	var openedDir string
	openFolderFunc = func(dir string) error {
		openedDir = dir
		return nil
	}

	test.Tap(view.sbOpenBotDataBtn)
	require.Equal(t, wantDir, openedDir)
	st, statErr := os.Stat(wantDir)
	require.NoError(t, statErr)
	require.True(t, st.IsDir())
}

func TestCSharpScriptEditorSaveAndCompatEditButton(t *testing.T) {
	require.Equal(t,
		[]string{"System.Net.Http.dll", "Newtonsoft.Json.dll"},
		parseCSharpReferences("System.Net.Http.dll, Newtonsoft.Json.dll\nSystem.Net.Http.dll , "),
	)

	b := config.BotAutomationConfig{
		Enabled: true,
		CSharpScripts: []config.BotCSharpScriptDef{
			{
				ID:         "cs-1",
				Name:       "Calc Script",
				ActionID:   "act-1",
				ActionName: "Calculator",
				Code:       "public class CPHInline { public bool Execute() { return true; } }",
			},
		},
		Actions: []config.BotActionDef{
			{
				ID:      "act-1",
				Name:    "Calculator",
				Enabled: true,
				SubActions: []config.BotSubActionDef{
					{
						ID:             "sa-cs",
						Kind:           "plugin_action",
						Enabled:        true,
						PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
						PluginActionID: "run_csharp_script",
						Params: map[string]string{
							"script_id":       "cs-1",
							"script_name":     "Calc Script",
							"save_result_var": "oldVar",
						},
					},
					{
						ID:             "sa-method",
						Kind:           "plugin_action",
						Enabled:        true,
						PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
						PluginActionID: "run_csharp_method",
						Params: map[string]string{
							"script_id": "cs-missing",
							"method":    "OldMethod",
						},
					},
				},
			},
		},
	}

	// 1. Editing existing script updates code (CRLF -> LF), refs, name, and clears empty save_result_var.
	target1 := &csharpStepEditTarget{
		actIdx:   0,
		actionID: "act-1",
		stepIdx:  0,
		stepID:   "sa-cs",
		step:     b.Actions[0].SubActions[0],
	}
	savedID := saveCSharpScriptEdit(
		&b,
		"cs-1",
		"Calculator v2",
		"public class CPHInline {\r\n\tpublic bool Execute() { return false; }\r\n}",
		[]string{"System.Net.Http.dll"},
		target1,
		"",
		"",
	)
	require.Equal(t, "cs-1", savedID)
	require.Len(t, b.CSharpScripts, 1)
	require.Equal(t, "Calculator v2", b.CSharpScripts[0].Name)
	require.Equal(t, "public class CPHInline {\n\tpublic bool Execute() { return false; }\n}", b.CSharpScripts[0].Code)
	require.Equal(t, []string{"System.Net.Http.dll"}, b.CSharpScripts[0].References)
	require.Equal(t, "Calculator v2", b.Actions[0].SubActions[0].Params["script_name"])
	_, hasSaveVar := b.Actions[0].SubActions[0].Params["save_result_var"]
	require.False(t, hasSaveVar)

	// 2. Editing a method step whose script definition didn't exist creates it and updates method + save_result_var.
	target2 := &csharpStepEditTarget{
		actIdx:   0,
		actionID: "act-1",
		stepIdx:  1,
		stepID:   "sa-method",
		step:     b.Actions[0].SubActions[1],
	}
	savedID2 := saveCSharpScriptEdit(
		&b,
		"cs-missing",
		"Helper Methods",
		"public class CPHInline { public bool RunHelper() { return true; } }",
		nil,
		target2,
		"RunHelper",
		"helperOut",
	)
	require.Equal(t, "cs-missing", savedID2)
	require.Len(t, b.CSharpScripts, 2)
	require.Equal(t, "act-1", b.CSharpScripts[1].ActionID)
	require.Equal(t, "Calculator", b.CSharpScripts[1].ActionName)
	require.Equal(t, "RunHelper", b.Actions[0].SubActions[1].Params["method"])
	require.Equal(t, "helperOut", b.Actions[0].SubActions[1].Params["save_result_var"])

	// 3. UI: Compat card shows Edit button, and action step uses pencil icon (not eye icon).
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())
	win := fyneApp.NewWindow("C# Script Editor UI Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot = b
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()
	view.selectedActionID = "act-1"
	view.Refresh()

	var compatEditBtn *widget.Button
	findWidgetsInTree(view.sbCSharpScriptsBox, func(o fyne.CanvasObject) {
		if btn, ok := o.(*widget.Button); ok && btn.Text == "Edit" && btn.Icon == theme.DocumentCreateIcon() {
			compatEditBtn = btn
		}
	})
	require.NotNil(t, compatEditBtn, "Streamer.bot Compat C# script row should render an Edit button")

	var stepEyeBtns, stepPencilBtns int
	findWidgetsInTree(view.actionsBox, func(o fyne.CanvasObject) {
		if btn, ok := o.(*widget.Button); ok && btn.Text == "" && btn.Importance == widget.MediumImportance {
			if btn.Icon == theme.VisibilityIcon() {
				stepEyeBtns++
			}
			if btn.Icon == theme.DocumentCreateIcon() {
				stepPencilBtns++
			}
		}
	})
	require.Zero(t, stepEyeBtns)
	require.Equal(t, 2, stepPencilBtns)
}

func TestCommentBlockGroupingCollapseExpandAndEdit(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())
	win := fyneApp.NewWindow("Comment Block Grouping Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-notes",
			Name:    "Documented Action",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "c1", Kind: "comment", Text: "First note", CommentColor: "#38BDF8", Enabled: true},
				{ID: "c2", Kind: "comment", Text: "Second note", CommentColor: "#38BDF8", Enabled: true},
				{ID: "c3", Kind: "comment", Text: "Third note", CommentColor: "#38BDF8", Enabled: true},
				{ID: "c4", Kind: "comment", Text: "Fourth note", CommentColor: "#38BDF8", Enabled: true},
				{ID: "s1", Kind: "send_chat", Platform: "twitch", Text: "hello!", Enabled: true},
				{ID: "cLog", Kind: "comment", Operation: "log", Text: "trace log", Enabled: true},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()
	view.selectedActionID = "act-notes"
	view.Refresh()

	collectLabels := func(root fyne.CanvasObject) []string {
		var out []string
		findWidgetsInTree(root, func(o fyne.CanvasObject) {
			if l, ok := o.(*widget.Label); ok && l.Text != "" {
				out = append(out, l.Text)
			}
		})
		return out
	}

	// 1. Collapsed by default: looks like a single comment with (+3 more lines) + sequential numbering on executable steps.
	collapsedLabels := collectLabels(view.actionsBox)
	joinedCollapsed := strings.Join(collapsedLabels, "\n")
	require.Contains(t, joinedCollapsed, "// First note  (+3 more lines)")
	require.NotContains(t, joinedCollapsed, "Notes (4 comments)")
	require.NotContains(t, joinedCollapsed, "Second note")
	require.Contains(t, joinedCollapsed, "1. Send Chat (Twitch):")
	require.Contains(t, joinedCollapsed, "2. Log:")

	// 2. Expanding renders all 4 lines inside one single comment card (no "Edit Block" header or per-line buttons).
	var expandBtn *widget.Button
	findWidgetsInTree(view.actionsBox, func(o fyne.CanvasObject) {
		if btn, ok := o.(*widget.Button); ok && btn.Text == ">" {
			expandBtn = btn
		}
	})
	require.NotNil(t, expandBtn)
	test.Tap(expandBtn)

	expandedLabels := collectLabels(view.actionsBox)
	joinedExpanded := strings.Join(expandedLabels, "\n")
	require.Contains(t, joinedExpanded, "// First note\nSecond note\nThird note\nFourth note")
	require.NotContains(t, joinedExpanded, "Notes (4 comments)")

	var editBlockBtnFound bool
	var medEditBtns int
	findWidgetsInTree(view.actionsBox, func(o fyne.CanvasObject) {
		if btn, ok := o.(*widget.Button); ok {
			if btn.Text == "Edit Block" {
				editBlockBtnFound = true
			}
			if btn.Text == "" && btn.Importance == widget.MediumImportance && btn.Icon == theme.DocumentCreateIcon() {
				medEditBtns++
			}
		}
	})
	require.False(t, editBlockBtnFound)
	require.Equal(t, 3, medEditBtns, "expected 1 edit button for the unified comment + 1 each for s1 and cLog")

	var collapseBtn *widget.Button
	findWidgetsInTree(view.actionsBox, func(o fyne.CanvasObject) {
		if btn, ok := o.(*widget.Button); ok && btn.Text == "v" {
			collapseBtn = btn
		}
	})
	require.NotNil(t, collapseBtn)
	test.Tap(collapseBtn)
	require.NotContains(t, strings.Join(collectLabels(view.actionsBox), "\n"), "Second note")

	// 3. moveCommentRun shifts the entire multi-step comment run as a single unit.
	movedSl := slices.Clone(cfg.Bot.Actions[0].SubActions)
	require.True(t, moveCommentRun(&movedSl, 0, 4, 1))
	require.Equal(t, []string{"s1", "c1", "c2", "c3", "c4", "cLog"}, []string{
		movedSl[0].ID, movedSl[1].ID, movedSl[2].ID, movedSl[3].ID, movedSl[4].ID, movedSl[5].ID,
	})
	require.True(t, moveCommentRun(&movedSl, 1, 5, -1))
	require.Equal(t, []string{"c1", "c2", "c3", "c4", "s1", "cLog"}, []string{
		movedSl[0].ID, movedSl[1].ID, movedSl[2].ID, movedSl[3].ID, movedSl[4].ID, movedSl[5].ID,
	})

	// 4. applyCommentBlockEdit consolidates consecutive comments into 1 multi-line comment step without touching adjacent steps.
	sl := slices.Clone(cfg.Bot.Actions[0].SubActions)
	n := applyCommentBlockEdit(&sl, 0, 4, "Line A\r\nLine B\n", "#0080ff")
	require.Equal(t, 1, n)
	require.Len(t, sl, 3)
	require.Equal(t, "c1", sl[0].ID)
	require.Equal(t, "Line A\nLine B", sl[0].Text)
	require.Equal(t, "#0080ff", sl[0].CommentColor)
	require.Equal(t, "s1", sl[1].ID)
	require.Equal(t, "cLog", sl[2].ID)

	// 5. A single consolidated multi-line comment still renders as a collapsible single-comment card.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Bot.Actions[0].SubActions = sl
	}))
	view.Refresh()
	require.Contains(t, strings.Join(collectLabels(view.actionsBox), "\n"), "// Line A  (+1 more line)")
}
