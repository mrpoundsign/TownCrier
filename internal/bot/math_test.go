package bot

import (
	"context"
	"testing"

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
