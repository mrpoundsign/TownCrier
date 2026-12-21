package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestPluginActionErrorStopsChainAndLogs(t *testing.T) {
	t.Parallel()

	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var logs []string
	var sent []string
	var mu sync.Mutex

	cfg := config.DefaultConfig()
	cfg.Bot = config.BotAutomationConfig{
		Actions: []config.BotActionDef{
			{
				ID:          "act-catchup",
				Name:        "Catchup",
				Enabled:     true,
				StopOnError: false, // Even on existing actions without StopOnError, plugin_action errors must halt.
				SubActions: []config.BotSubActionDef{
					{
						ID:             "s1",
						Kind:           "plugin_action",
						Enabled:        true,
						PluginUUID:     "com.example.summary",
						PluginActionID: "catchup",
					},
					{
						ID:       "s2",
						Kind:     "send_chat",
						Enabled:  true,
						Platform: "twitch",
						Text:     "Catchup: %catchup%",
					},
				},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		RunPluginAction: func(_ context.Context, _, _ string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
			return false, args, errors.New(`plugin "Session Summary (LLM)" is not running (state=error)`)
		},
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-catchup", nil)
	require.NoError(t, err)
	require.Equal(t, "error", res.Status)
	require.Len(t, res.Steps, 1)
	require.Equal(t, StepStatusError, res.Steps[0].Status)
	require.Empty(t, sent, "failed plugin_action must stop chain before send_chat runs")

	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, logs)
	require.Contains(t, strings.Join(logs, "\n"), "Plugin action com.example.summary/catchup failed (stopping action)")
}

func TestActionAndSubActionStopOnError(t *testing.T) {
	t.Parallel()

	makeCfg := func(actionStop, stepStop bool) *config.Config {
		cfg := config.DefaultConfig()
		cfg.Bot = config.BotAutomationConfig{
			Actions: []config.BotActionDef{
				{
					ID:          "act-err",
					Name:        "Error Chain",
					Enabled:     true,
					StopOnError: actionStop,
					SubActions: []config.BotSubActionDef{
						{
							ID:          "s1",
							Kind:        "send_chat",
							Enabled:     true,
							StopOnError: stepStop,
							Platform:    "twitch",
							Text:        "step1-fails",
						},
						{
							ID:       "s2",
							Kind:     "send_chat",
							Enabled:  true,
							Platform: "twitch",
							Text:     "step2-after",
						},
					},
				},
			},
		}
		return cfg
	}

	runCase := func(actionStop, stepStop bool) ([]string, *ActionRunResult) {
		st, err := OpenStore(":memory:")
		require.NoError(t, err)
		defer func() { _ = st.Close() }()

		cfg := makeCfg(actionStop, stepStop)
		var sent []string
		eng := NewEngine(st, HostBridge{
			GetConfig: func() *config.Config { return cfg.Clone() },
			SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
				if text == "step1-fails" {
					return errors.New("boom")
				}
				sent = append(sent, text)
				return nil
			},
		})
		defer func() { _ = eng.Close() }()
		res, err := eng.TestActionByID(context.Background(), "act-err", nil)
		require.NoError(t, err)
		return sent, res
	}

	// Default (both false): continues to step 2.
	sentCont, resCont := runCase(false, false)
	require.Equal(t, []string{"step2-after"}, sentCont)
	require.Len(t, resCont.Steps, 2)
	require.Equal(t, StepStatusError, resCont.Steps[0].Status)
	require.Equal(t, StepStatusOK, resCont.Steps[1].Status)

	// Action-level StopOnError: stops after step 1.
	sentAct, resAct := runCase(true, false)
	require.Empty(t, sentAct)
	require.Len(t, resAct.Steps, 1)
	require.Equal(t, "error", resAct.Status)

	// Per-step StopOnError: stops after step 1 even when action StopOnError is false.
	sentStep, resStep := runCase(false, true)
	require.Empty(t, sentStep)
	require.Len(t, resStep.Steps, 1)
	require.Equal(t, "error", resStep.Status)
}

func TestStopOnError_LogRedactsURLCredentialsAndQuery(t *testing.T) {
	t.Parallel()

	sanitized := sanitizeBotLogError(`POST https://apiuser:supersecretpass@example.com:8443/hook?token=secret123&mode=test — error: Get "https://another:pw@example.com/cb?key=topsecret": dial tcp 127.0.0.1:1: connect: connection refused`)
	require.NotContains(t, sanitized, "supersecretpass")
	require.NotContains(t, sanitized, "secret123")
	require.NotContains(t, sanitized, "/hook")
	require.NotContains(t, sanitized, "pw@")
	require.NotContains(t, sanitized, "/cb")
	require.NotContains(t, sanitized, "topsecret")
	require.Contains(t, sanitized, "https://REDACTED@example.com:8443/[REDACTED]?[REDACTED]")

	webhookSanitized := sanitizeBotLogError(`POST https://discord.com/api/webhooks/123456/secretWebhookToken#frag — error`)
	require.NotContains(t, webhookSanitized, "123456")
	require.NotContains(t, webhookSanitized, "secretWebhookToken")
	require.NotContains(t, webhookSanitized, "frag")
	require.Equal(t, "POST https://discord.com/[REDACTED] — error", webhookSanitized)

	ipv6Sanitized := sanitizeBotLogError(`GET http://user:ipv6secret@[::1]:8080/hook?token=ipv6token — error`)
	require.NotContains(t, ipv6Sanitized, "ipv6secret")
	require.NotContains(t, ipv6Sanitized, "/hook")
	require.NotContains(t, ipv6Sanitized, "ipv6token")
	require.Equal(t, "GET http://REDACTED@[::1]:8080/[REDACTED]?[REDACTED] — error", ipv6Sanitized)

	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var logs []string
	var mu sync.Mutex

	cfg := config.DefaultConfig()
	action := config.BotActionDef{
		ID:          "act-http-err",
		Name:        "HTTP Redact Test",
		Enabled:     true,
		StopOnError: true,
		SubActions: []config.BotSubActionDef{
			{
				ID:      "s1",
				Kind:    "http_request",
				Enabled: true,
				Method:  "GET",
				URL:     "http://user:mySecretPass@192.0.2.1:1/hook?api_key=mySecretToken",
			},
			{
				ID:       "s2",
				Kind:     "send_chat",
				Enabled:  true,
				Platform: "twitch",
				Text:     "should-not-run",
			},
		},
	}
	cfg.Bot = config.BotAutomationConfig{Actions: []config.BotActionDef{action}}

	var sent []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()
	eng.httpClient = &http.Client{Transport: errRoundTripper{}}

	state := &execState{ctx: context.Background(), args: map[string]string{}}
	eng.executeAction(context.Background(), cfg.Bot, action, state)
	require.True(t, state.broken)
	require.Empty(t, sent)

	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	require.Contains(t, joined, "stopped on http_request error")
	require.NotContains(t, joined, "mySecretPass")
	require.NotContains(t, joined, "mySecretToken")
	require.Contains(t, joined, "?[REDACTED]")
}

func TestStopOnError_ContainerAndActionLoops(t *testing.T) {
	t.Parallel()

	makeLoopEngine := func(t *testing.T, parentStop, stepStop bool, kind string) ([]string, int, *ActionRunResult) {
		t.Helper()
		st, err := OpenStore(":memory:")
		require.NoError(t, err)
		defer func() { _ = st.Close() }()

		var sent []string
		childRuns := 0

		targetAction := config.BotActionDef{
			ID:      "child-fail",
			Name:    "Child Fail",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:       "c1",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "child-fails",
				},
			},
		}

		var loopStep config.BotSubActionDef
		switch kind {
		case "repeat":
			loopStep = config.BotSubActionDef{
				ID:             "l1",
				Kind:           "repeat",
				Enabled:        true,
				StopOnError:    stepStop,
				RepeatCount:    "3",
				TargetActionID: "child-fail",
			}
		case "foreach":
			loopStep = config.BotSubActionDef{
				ID:             "l1",
				Kind:           "foreach",
				Enabled:        true,
				StopOnError:    stepStop,
				ListSource:     "a,b,c",
				ItemVar:        "item",
				TargetActionID: "child-fail",
			}
		}

		cfg := config.DefaultConfig()
		cfg.Bot = config.BotAutomationConfig{
			Actions: []config.BotActionDef{
				targetAction,
				{
					ID:          "parent-loop",
					Name:        "Parent Loop",
					Enabled:     true,
					StopOnError: parentStop,
					SubActions: []config.BotSubActionDef{
						loopStep,
						{
							ID:       "after",
							Kind:     "send_chat",
							Enabled:  true,
							Platform: "twitch",
							Text:     "parent-after",
						},
					},
				},
			},
		}

		eng := NewEngine(st, HostBridge{
			GetConfig: func() *config.Config { return cfg.Clone() },
			SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
				if text == "child-fails" {
					childRuns++
					return errors.New("child boom")
				}
				sent = append(sent, text)
				return nil
			},
		})
		defer func() { _ = eng.Close() }()
		res, err := eng.TestActionByID(context.Background(), "parent-loop", nil)
		require.NoError(t, err)
		return sent, childRuns, res
	}

	for _, kind := range []string{"repeat", "foreach"} {
		// Both false: all 3 iterations + parent follow-up run.
		sentCont, runsCont, _ := makeLoopEngine(t, false, false, kind)
		require.Equal(t, 3, runsCont, "%s should finish all 3 iterations when StopOnError=false", kind)
		require.Equal(t, []string{"parent-after"}, sentCont, "%s should continue parent when StopOnError=false", kind)

		// Step StopOnError=true: halts after 1st failing iteration and stops parent.
		sentStep, runsStep, resStep := makeLoopEngine(t, false, true, kind)
		require.Equal(t, 1, runsStep, "%s with step StopOnError=true should stop after 1st failed iteration", kind)
		require.Empty(t, sentStep)
		require.Equal(t, "error", resStep.Status)

		// Parent StopOnError=true: halts after 1st failing iteration and stops parent.
		sentParent, runsParent, resParent := makeLoopEngine(t, true, false, kind)
		require.Equal(t, 1, runsParent, "%s with parent StopOnError=true should stop after 1st failed iteration", kind)
		require.Empty(t, sentParent)
		require.Equal(t, "error", resParent.Status)
	}

	// Container if_else with StopOnError=true inside an action with StopOnError=false:
	// sibling step inside the branch and downstream parent step must not run.
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var sent []string
	cfg := config.DefaultConfig()
	cfg.Bot = config.BotAutomationConfig{
		Actions: []config.BotActionDef{
			{
				ID:          "act-ifelse",
				Name:        "Container Stop",
				Enabled:     true,
				StopOnError: false,
				SubActions: []config.BotSubActionDef{
					{
						ID:          "if1",
						Kind:        "if_else",
						Enabled:     true,
						StopOnError: true,
						LHS:         "1",
						Operator:    "eq",
						RHS:         "1",
						ThenSubActions: []config.BotSubActionDef{
							{ID: "t1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "branch-fails"},
							{ID: "t2", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "branch-sibling"},
						},
					},
					{ID: "after", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "after-ifelse"},
				},
			},
		},
	}
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text, _ string, _ bool, _ string) error {
			if text == "branch-fails" {
				return errors.New("branch boom")
			}
			sent = append(sent, text)
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-ifelse", nil)
	require.NoError(t, err)
	require.Empty(t, sent, "if_else StopOnError=true must halt branch sibling and parent continuation")
	require.Equal(t, "error", res.Status)
}

type errRoundTripper struct{}

func (errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial failed")
}
