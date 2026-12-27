package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestEvalMathExpressions(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "basic_precedence", in: "Sum = $math(2 + 3 * 4)$", want: "Sum = 14"},
		{name: "f_to_c_freezing", in: "32°F is $math(round((32-32)/1.8,1))$°C", want: "32°F is 0°C"},
		{name: "c_to_f_boiling", in: "100°C is $math(round(100*1.8+32,1))$°F", want: "100°C is 212°F"},
		{name: "floz_to_ml", in: "10 fl oz is $math(round(10*29.57344,1))$ mL", want: "10 fl oz is 295.7 mL"},
		{name: "negative_40", in: "-40°C is $math(round(-40*1.8+32,1))$°F", want: "-40°C is -40°F"},
		{name: "floor_ceil_abs_sqrt", in: "$math(floor(3.9))$ $math(ceil(3.1))$ $math(abs(-7))$ $math(sqrt(16))$", want: "3 4 7 4"},
		{name: "min_max_pow_mod", in: "$math(min(5,2,9))$ $math(max(1,8,3))$ $math(pow(2,5))$ $math(2^3)$ $math(10%3)$", want: "2 8 32 8 1"},
		{name: "hash_modulo_alias", in: "$math(125 # 60)$ $math(10#3)$", want: "5 1"},
		{name: "case_insensitive_tag", in: "$MATH(1 + 2)$", want: "3"},
		{name: "div_zero_preserved", in: "$math(10/0)$", want: "$math(10/0)$"},
		{name: "empty_operand_preserved", in: "$math(round((*1.8)+32,1))$", want: "$math(round((*1.8)+32,1))$"},
		{name: "unterminated_preserved", in: "$math(1+2", want: "$math(1+2"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, evalMathExpressions(tc.in))
		})
	}
}

func TestInterpolateWithMathAndTokens(t *testing.T) {
	ctx := TemplateContext{
		Args: map[string]string{
			"numValue": "68",
		},
	}
	got := Interpolate("%numValue%°F is $math(round((%numValue%-32)/1.8,1))$°C", ctx)
	require.Equal(t, "68°F is 20°C", got)

	// Math without any '%' tokens must also evaluate.
	require.Equal(t, "Result: 42", Interpolate("Result: $math(6*7)$", TemplateContext{}))
}

func TestEvalConditionRegex(t *testing.T) {
	// Default case-insensitive regex
	require.True(t, evalCondition("12 floz", "regex", "floz", true))
	require.True(t, evalCondition("12 FLOZ", "regex", "floz", true))
	require.False(t, evalCondition("12 ml", "regex", "floz", true))

	// (?I) typo normalization
	require.True(t, evalCondition("12 FLOZ", "regex", "(?I)floz", false))

	// Case-sensitive regex
	require.False(t, evalCondition("12 FLOZ", "regex", "floz", false))
	require.True(t, evalCondition("12 floz", "regex", "floz", false))

	// not_regex
	require.True(t, evalCondition("12 ml", "not_regex", "floz", true))
	require.False(t, evalCondition("12 floz", "not_regex", "floz", true))

	// Invalid regex returns false without panicking
	require.False(t, evalCondition("abc", "regex", "[unclosed", true))
	require.True(t, evalCondition("abc", "not_regex", "[unclosed", true))
	require.False(t, evalCondition("abc", "regex", "", true))
}

func TestStreamerBotRemoteActionSubAction(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-remote",
			Name:    "Remote SB",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:             "sa-sb",
					Kind:           "streamerbot_action",
					Enabled:        true,
					TargetActionID: "SB %arg0%",
					Params: map[string]string{
						"target": "%targetUser%",
						"sum":    "$math(2+3)$",
					},
				},
			},
		},
	}

	var gotTarget string
	var gotArgs map[string]string
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		RunStreamerBotAction: func(_ context.Context, actionIDOrName string, args map[string]string) error {
			gotTarget = actionIDOrName
			gotArgs = args
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-remote", map[string]string{
		"user":       "alice",
		"arg0":       "Shoutout",
		"targetUser": "bob",
	})
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	require.Equal(t, "SB Shoutout", gotTarget)
	require.Equal(t, "alice", gotArgs["user"])
	require.Equal(t, "bob", gotArgs["target"])
	require.Equal(t, "5", gotArgs["sum"])
}

func TestEvalMathUTF8CaseFoldingNoPanic(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "dotted_I_before_math", in: "İİİ $math(1+2)$ end", want: "İİİ 3 end"},
		{name: "kelvin_before_math", in: "KKK $MATH(3*4)$ end", want: "KKK 12 end"},
		{name: "mixed_utf8_around_math", in: "İ$math(2+2)$K$MATH(5-1)$İ", want: "İ4K4İ"},
		{name: "utf8_inside_invalid_math", in: "İ $math(İ)$ K", want: "İ $math(İ)$ K"},
		{name: "utf8_prefix_only", in: "İKİ $math(6", want: "İKİ $math(6"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, evalMathExpressions(tc.in))
			require.Equal(t, tc.want, Interpolate(tc.in, TemplateContext{}))
		})
	}
}

func TestInterpolatePreventsSecondPassMathInjection(t *testing.T) {
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	require.NoError(t, store.SetGlobalVar("untrusted", "string", "$math(9*9)$", false))

	ctx := TemplateContext{
		Store: store,
		Args: map[string]string{
			"rawInput": "$math(2+2)$",
			"x":        "1)$ $math(9*9)$",
			"op":       "1+2",
			"neg":      "-40",
			"numValue": "68",
		},
	}

	// Untrusted %token% and ~global~ values containing $math(...)$ must stay literal,
	// even when the template itself contains a legitimate $math(...)$ expression.
	require.Equal(t, "2 | $math(2+2)$ | $math(9*9)$", Interpolate("$math(1+1)$ | %rawInput% | ~untrusted~", ctx))

	// Substituted values inside $math(...)$ must be complete finite numeric literals (no operator/AST injection).
	require.Equal(t, "$math(2*%op%)$", Interpolate("$math(2*%op%)$", ctx))
	require.Equal(t, "$math(%x%+2)$", Interpolate("$math(%x%+2)$", ctx))

	// Legitimate numeric operands (including negative values) still evaluate safely.
	require.Equal(t, "68°F is 20°C", Interpolate("%numValue%°F is $math(round((%numValue%-32)/1.8,1))$°C", ctx))
	require.Equal(t, "-40°C is -40°F", Interpolate("%neg%°C is $math(round(%neg%*1.8+32,1))$°F", ctx))

	// Adversarial repeated unclosed $math( prefixes must complete promptly without quadratic rescanning.
	unclosed := strings.Repeat("$math(", 2000) + ")$"
	require.Equal(t, unclosed, Interpolate(unclosed, TemplateContext{}))
}

func TestIncVarArgAndUnknownScopeSafety(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-inc-scopes",
			Name:    "Inc Scopes",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "inc_var", Enabled: true, Scope: "arg", Key: "counter", Delta: 2},
				{ID: "s2", Kind: "inc_var", Enabled: true, Scope: "argument", Key: "counter", Delta: 3},
				{ID: "s3", Kind: "inc_var", Enabled: true, Scope: "arg", Key: "missing", Delta: 4},
				{ID: "s4", Kind: "inc_var", Enabled: true, Scope: "arg", Key: "badText", Delta: 1},
				{ID: "s5", Kind: "inc_var", Enabled: true, Scope: "arg", Key: "badNaN", Delta: 1},
				{ID: "s6", Kind: "inc_var", Enabled: true, Scope: "arg", Key: "badInf", Delta: 1},
				{ID: "s7", Kind: "inc_var", Enabled: true, Scope: "arg", Key: "badOverflow", Delta: 1e308},
				{ID: "s8", Kind: "inc_var", Enabled: true, Scope: "bogus", Key: "counter", Delta: 100},
				{ID: "s9", Kind: "inc_var", Enabled: true, Scope: "global", Key: "globCounter", Delta: 5},
				{ID: "s10", Kind: "inc_var", Enabled: true, Scope: "", Key: "globCounter", Delta: 1},
				{ID: "s11", Kind: "set_var", Enabled: true, Scope: "arg", Key: "out", Value: "%counter%|%missing%|%badText%|%badNaN%|%badInf%|%badOverflow%"},
			},
		},
	}

	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	require.NoError(t, store.SetGlobalVar("counter", "int", "10", false))
	require.NoError(t, store.SetGlobalVar("globCounter", "int", "1", false))

	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-inc-scopes", map[string]string{
		"counter":     "5",
		"badText":     "abc",
		"badNaN":      "NaN",
		"badInf":      "+Inf",
		"badOverflow": "1e308",
	})
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)

	// Persistent global "counter" must remain untouched by arg/argument/bogus inc_var.
	gv, ok := store.GetGlobalVar("counter", false)
	require.True(t, ok)
	require.Equal(t, "10", gv.Value)

	// Explicit "global" and empty scope "" must still increment persistent globals.
	gg, ok := store.GetGlobalVar("globCounter", false)
	require.True(t, ok)
	require.Equal(t, "7", gg.Value)

	// Unknown scope and invalid/non-finite arg increments must warn and leave args intact.
	var warnCount int
	var sawArgResult bool
	for _, step := range res.Steps {
		if step.Status == StepStatusWarning && step.Kind == "inc_var" {
			warnCount++
		}
		if step.Kind == "set_var" && step.Detail == `arg.out = "10|4|abc|NaN|+Inf|1e308"` {
			sawArgResult = true
		}
	}
	require.Equal(t, 5, warnCount, "expected 5 warning steps (badText, badNaN, badInf, badOverflow, bogus), got %+v", res.Steps)
	require.True(t, sawArgResult, "expected arg values preserved/incremented cleanly, got %+v", res.Steps)
}

func TestUnnamedTimerFiresWithoutDeadlock(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-unnamed-timer",
			Name:    "Unnamed Timer Action",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "inc_var", Enabled: true, Scope: "global", Key: "ticks", Delta: 1},
			},
		},
	}
	cfg.Bot.Timers = []config.BotTimerDef{
		{
			ID:               "tm-unnamed",
			Name:             "",
			ActionID:         "act-unnamed-timer",
			Enabled:          true,
			IntervalSeconds:  10,
			ResetOnManualRun: true,
		},
	}

	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
	})
	defer func() { _ = eng.Close() }()

	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	curNow := t0
	eng.nowFunc = func() time.Time { return curNow }
	eng.evaluateTimers(t0)

	t1 := t0.Add(15 * time.Second)
	curNow = t1
	done := make(chan struct{})
	go func() {
		eng.evaluateTimers(t1)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("evaluateTimers deadlocked on unnamed timer")
	}

	require.Eventually(t, func() bool {
		gv, ok := store.GetGlobalVar("ticks", false)
		return ok && gv.Value == "1"
	}, 2*time.Second, 15*time.Millisecond)

	// Manual dispatch at t2 = t1 + 4s must reset lastFired and postpone the next timer firing.
	t2 := t1.Add(4 * time.Second)
	curNow = t2
	eng.dispatchActionByID(cfg.Bot, "act-unnamed-timer", nil, "", "", "", "", false)
	require.Eventually(t, func() bool {
		gv, ok := store.GetGlobalVar("ticks", false)
		return ok && gv.Value == "2"
	}, 2*time.Second, 15*time.Millisecond)

	eng.mu.Lock()
	st := eng.timerStates["tm-unnamed"]
	eng.mu.Unlock()
	require.True(t, st.firedOnce)
	require.Equal(t, t2, st.lastFired, "manual run must advance lastFired for ResetOnManualRun timer")

	// t2 + 7s is >10s past t1 (would have fired if not reset) but <10s past t2 (must NOT fire).
	eng.evaluateTimers(t2.Add(7 * time.Second))
	time.Sleep(30 * time.Millisecond)
	gv, ok := store.GetGlobalVar("ticks", false)
	require.True(t, ok)
	require.Equal(t, "2", gv.Value, "postponed timer must not fire before new interval elapses")
}
