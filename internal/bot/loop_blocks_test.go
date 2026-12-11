package bot

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestInlineRepeatAndForEachWithNestedVarRestore(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var spoken []string

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-nested",
			Name:    "Nested Inline Loops",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:         "fe-1",
					Kind:       "foreach",
					Mode:       "inline",
					Enabled:    true,
					ListSource: "alpha,beta",
					ItemVar:    "word",
					SubActions: []config.BotSubActionDef{
						{
							ID:      "spk-before",
							Kind:    "speak_tts",
							Enabled: true,
							Text:    "outer-before:%word%:%loopIndex%/%loopIteration%/%loopCount%",
						},
						{
							ID:          "rep-inner",
							Kind:        "repeat",
							Mode:        "inline",
							Enabled:     true,
							RepeatCount: "2",
							SubActions: []config.BotSubActionDef{
								{
									ID:      "spk-inner",
									Kind:    "speak_tts",
									Enabled: true,
									Text:    "inner:%word%:%loopIndex%/%loopIteration%/%loopCount%",
								},
							},
						},
						{
							ID:      "spk-after",
							Kind:    "speak_tts",
							Enabled: true,
							Text:    "outer-after:%word%:%loopIndex%/%loopIteration%/%loopCount%",
						},
					},
				},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTS: func(text, _ string, _ float32, _ int, _ string) error {
			mu.Lock()
			spoken = append(spoken, text)
			mu.Unlock()
			return nil
		},
	})

	res, err := eng.TestActionByID(context.Background(), cfg.Bot.Actions[0].ID, nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)

	mu.Lock()
	got := append([]string(nil), spoken...)
	mu.Unlock()

	require.Equal(t, []string{
		"outer-before:alpha:0/1/2",
		"inner:alpha:0/1/2",
		"inner:alpha:1/2/2",
		"outer-after:alpha:0/1/2",
		"outer-before:beta:1/2/2",
		"inner:beta:0/1/2",
		"inner:beta:1/2/2",
		"outer-after:beta:1/2/2",
	}, got)
}

func TestLoopBreakAndContinueModes(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var spoken []string

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-break-continue",
			Name:    "Break and Continue",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:          "rep-1",
					Kind:        "repeat",
					Mode:        "inline",
					Enabled:     true,
					RepeatCount: "5",
					SubActions: []config.BotSubActionDef{
						{
							ID:       "if-skip-2",
							Kind:     "if_else",
							Enabled:  true,
							LHS:      "%loopIteration%",
							Operator: "eq",
							RHS:      "2",
							ThenSubActions: []config.BotSubActionDef{
								{ID: "cont-1", Kind: "break", Mode: "continue", Enabled: true},
							},
						},
						{
							ID:       "if-stop-4",
							Kind:     "if_else",
							Enabled:  true,
							LHS:      "%loopIteration%",
							Operator: "eq",
							RHS:      "4",
							ThenSubActions: []config.BotSubActionDef{
								{ID: "brk-loop", Kind: "break", Mode: "loop", Enabled: true},
							},
						},
						{
							ID:      "spk-iter",
							Kind:    "speak_tts",
							Enabled: true,
							Text:    "iter:%loopIteration%",
						},
					},
				},
				{
					ID:      "spk-done",
					Kind:    "speak_tts",
					Enabled: true,
					Text:    "after-loop",
				},
			},
		},
		{
			ID:      "act-stop-action",
			Name:    "Stop Action Inside Loop",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:          "rep-stop",
					Kind:        "repeat",
					Mode:        "inline",
					Enabled:     true,
					RepeatCount: "3",
					SubActions: []config.BotSubActionDef{
						{ID: "spk-1", Kind: "speak_tts", Enabled: true, Text: "step:%loopIteration%"},
						{ID: "brk-act", Kind: "break", Mode: "action", Enabled: true},
					},
				},
				{ID: "spk-never", Kind: "speak_tts", Enabled: true, Text: "unreachable"},
			},
		},
		{
			ID:      "act-while-continue",
			Name:    "While Continue and Break",
			Enabled: true,
			Variables: []config.BotVariableDef{
				{Name: "i", Scope: "action", Kind: "int", DefaultValue: "0"},
			},
			SubActions: []config.BotSubActionDef{
				{
					ID:       "wh-1",
					Kind:     "while",
					Enabled:  true,
					LHS:      "%action.i%",
					Operator: "lt",
					RHS:      "4",
					SubActions: []config.BotSubActionDef{
						{ID: "inc-i", Kind: "inc_var", Scope: "action", Key: "i", Delta: 1, Enabled: true},
						{
							ID:       "if-eq-2",
							Kind:     "if_else",
							Enabled:  true,
							LHS:      "%action.i%",
							Operator: "eq",
							RHS:      "2",
							ThenSubActions: []config.BotSubActionDef{
								{ID: "wh-cont", Kind: "break", Mode: "continue", Enabled: true},
							},
						},
						{ID: "spk-w", Kind: "speak_tts", Enabled: true, Text: "w:%action.i%"},
					},
				},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTS: func(text, _ string, _ float32, _ int, _ string) error {
			mu.Lock()
			spoken = append(spoken, text)
			mu.Unlock()
			return nil
		},
	})

	res1, err := eng.TestActionByID(context.Background(), cfg.Bot.Actions[0].ID, nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res1.Status)
	mu.Lock()
	require.Equal(t, []string{"iter:1", "iter:3", "after-loop"}, spoken)
	spoken = nil
	mu.Unlock()

	res2, err := eng.TestActionByID(context.Background(), cfg.Bot.Actions[1].ID, nil)
	require.NoError(t, err)
	require.Equal(t, "stopped", res2.Status)
	mu.Lock()
	require.Equal(t, []string{"step:1"}, spoken)
	spoken = nil
	mu.Unlock()

	res3, err := eng.TestActionByID(context.Background(), cfg.Bot.Actions[2].ID, nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res3.Status)
	mu.Lock()
	require.Equal(t, []string{"w:1", "w:3", "w:4"}, spoken)
	mu.Unlock()
}

func TestLegacyTargetActionRepeatAndOutOfLoopWarnings(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var spoken []string

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-target",
			Name:    "Target Beep",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "speak_tts", Enabled: true, Text: "beep-%loopIteration%"},
			},
		},
		{
			ID:      "act-legacy-repeat",
			Name:    "Legacy Repeat",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				// Mode == "" with TargetActionID != "" must keep target-action compatibility.
				{ID: "rep-legacy", Kind: "repeat", Enabled: true, RepeatCount: "2", TargetActionID: "act-target"},
			},
		},
		{
			ID:      "act-out-of-loop",
			Name:    "Out Of Loop Warnings",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "c1", Kind: "break", Mode: "continue", Enabled: true},
				{ID: "spk-mid", Kind: "speak_tts", Enabled: true, Text: "still-ran"},
				{ID: "b1", Kind: "break", Mode: "loop", Enabled: true},
				{ID: "spk-end", Kind: "speak_tts", Enabled: true, Text: "halted"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTS: func(text, _ string, _ float32, _ int, _ string) error {
			mu.Lock()
			spoken = append(spoken, text)
			mu.Unlock()
			return nil
		},
	})

	resLegacy, err := eng.TestActionByID(context.Background(), cfg.Bot.Actions[1].ID, nil)
	require.NoError(t, err)
	require.Equal(t, "completed", resLegacy.Status)
	mu.Lock()
	require.Equal(t, []string{"beep-1", "beep-2"}, spoken)
	spoken = nil
	mu.Unlock()

	resWarn, err := eng.TestActionByID(context.Background(), cfg.Bot.Actions[2].ID, nil)
	require.NoError(t, err)
	require.Equal(t, "stopped", resWarn.Status)
	mu.Lock()
	require.Equal(t, []string{"still-ran"}, spoken)
	mu.Unlock()
	var sawContinueWarn, sawBreakWarn bool
	for _, step := range resWarn.Steps {
		if step.Status == StepStatusWarning && strings.Contains(strings.ToLower(step.Detail), "not inside a loop") {
			if strings.Contains(step.Summary, "Continue") {
				sawContinueWarn = true
			}
			if strings.Contains(step.Summary, "Break Loop") {
				sawBreakWarn = true
			}
		}
	}
	require.True(t, sawContinueWarn)
	require.True(t, sawBreakWarn)
}

func TestWhileConditionUsesInitializedCountersAndAmbiguousLegacyTargetWins(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var spoken []string

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-while-counter",
			Name:    "While Counter Condition",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:       "wh-idx",
					Kind:     "while",
					Enabled:  true,
					LHS:      "%loopIndex%",
					Operator: "lt",
					RHS:      "3",
					SubActions: []config.BotSubActionDef{
						{ID: "spk-idx", Kind: "speak_tts", Enabled: true, Text: "idx:%loopIndex%:%loopIteration%"},
					},
				},
			},
		},
		{
			ID:      "act-target",
			Name:    "Target Action",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "t1", Kind: "speak_tts", Enabled: true, Text: "target-%loopIteration%"},
			},
		},
		{
			ID:      "act-legacy-with-stale-body",
			Name:    "Legacy Target With Stale Body",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:             "rep-ambig",
					Kind:           "repeat",
					Enabled:        true,
					RepeatCount:    "2",
					TargetActionID: "act-target",
					SubActions: []config.BotSubActionDef{
						{ID: "stale", Kind: "speak_tts", Enabled: true, Text: "stale-body"},
					},
				},
			},
		},
	}

	require.False(t, cfg.Bot.Actions[2].SubActions[0].IsInlineLoop())

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTS: func(text, _ string, _ float32, _ int, _ string) error {
			mu.Lock()
			spoken = append(spoken, text)
			mu.Unlock()
			return nil
		},
	})

	// Pre-populate caller loopIndex=99 to verify While uses its own 0-based counter for the first check
	// and restores 99 afterward.
	res, err := eng.TestActionByID(context.Background(), "act-while-counter", map[string]string{
		"loopIndex":     "99",
		"loopIteration": "100",
	})
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	mu.Lock()
	require.Equal(t, []string{"idx:0:1", "idx:1:2", "idx:2:3"}, spoken)
	spoken = nil
	mu.Unlock()
	require.Equal(t, "99", res.FinalArgs["loopIndex"])
	require.Equal(t, "100", res.FinalArgs["loopIteration"])

	resLegacy, err := eng.TestActionByID(context.Background(), "act-legacy-with-stale-body", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", resLegacy.Status)
	mu.Lock()
	require.Equal(t, []string{"target-1", "target-2"}, spoken)
	mu.Unlock()
}

func TestForEachRejectsReservedLoopCounterItemVar(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var spoken []string

	reserved := []string{"loopIndex", "loopIteration", "loopCount", "LOOPINDEX"}
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTS: func(text, _ string, _ float32, _ int, _ string) error {
			mu.Lock()
			spoken = append(spoken, text)
			mu.Unlock()
			return nil
		},
	})

	for _, itemVar := range reserved {
		for _, mode := range []string{"inline", "action"} {
			cfg.Bot.Actions = []config.BotActionDef{
				{
					ID:      "act-target",
					Name:    "Target",
					Enabled: true,
					SubActions: []config.BotSubActionDef{
						{ID: "t-spk", Kind: "speak_tts", Enabled: true, Text: "%" + itemVar + "%"},
					},
				},
				{
					ID:      "act-loop",
					Name:    "Loop",
					Enabled: true,
					SubActions: []config.BotSubActionDef{
						{
							ID:             "fe-1",
							Kind:           "foreach",
							Mode:           mode,
							Enabled:        true,
							ListSource:     "alpha,beta",
							ItemVar:        itemVar,
							TargetActionID: "act-target",
							SubActions: []config.BotSubActionDef{
								{ID: "i-spk", Kind: "speak_tts", Enabled: true, Text: "%" + itemVar + "%"},
							},
						},
					},
				},
			}
			mu.Lock()
			spoken = nil
			mu.Unlock()

			res, runErr := eng.TestActionByID(context.Background(), "act-loop", nil)
			require.NoError(t, runErr)
			require.Equal(t, "completed", res.Status)

			mu.Lock()
			require.Empty(t, spoken, "reserved itemVar=%q mode=%q should skip loop body", itemVar, mode)
			mu.Unlock()

			var sawWarn bool
			for _, step := range res.Steps {
				if step.Status == StepStatusWarning && strings.Contains(strings.ToLower(step.Detail), "reserved loop counter") {
					sawWarn = true
				}
			}
			require.True(t, sawWarn, "expected warning trace for itemVar=%q mode=%q", itemVar, mode)
		}
	}

	// Ordinary itemVar such as "item" continues to execute normally.
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-loop",
			Name:    "Loop",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:         "fe-ok",
					Kind:       "foreach",
					Mode:       "inline",
					Enabled:    true,
					ListSource: "alpha,beta",
					ItemVar:    "item",
					SubActions: []config.BotSubActionDef{
						{ID: "i-spk", Kind: "speak_tts", Enabled: true, Text: "%item%"},
					},
				},
			},
		},
	}
	resOK, err := eng.TestActionByID(context.Background(), "act-loop", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", resOK.Status)
	mu.Lock()
	require.Equal(t, []string{"alpha", "beta"}, spoken)
	mu.Unlock()
}
