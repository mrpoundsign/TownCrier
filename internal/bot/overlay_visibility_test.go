package bot

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestOverlayVisibilitySubActionAndTemplate(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	vis := map[string]bool{
		"tts":                    true,
		"chat":                   false,
		"plugin:com.ex.dj:track": true,
	}

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-toggle-tts",
			Name:    "Toggle Now Speaking",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "overlay_visibility", Enabled: true, Target: "%targetObj%", Mode: "%targetMode%"},
				{ID: "s2", Kind: "set_var", Enabled: true, Scope: "session", Key: "last_vis", VarKind: "string", Value: "%overlayObjectVisible%|%overlay.visible(tts)%|%overlay.visible:chat%"},
			},
		},
		{
			ID:      "act-branch",
			Name:    "Branch On Overlay Visibility",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{
					ID:       "b1",
					Kind:     "if_else",
					Enabled:  true,
					LHS:      "%overlay.visible(plugin:com.ex.dj:track)%",
					Operator: "eq",
					RHS:      "true",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "t1", Kind: "overlay_visibility", Enabled: true, Target: "plugin:com.ex.dj:track", Mode: "hide"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{ID: "e1", Kind: "overlay_visibility", Enabled: true, Target: "plugin:com.ex.dj:track", Mode: "show"},
					},
				},
			},
		},
		{
			ID:      "act-errors",
			Name:    "Error Cases",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "err1", Kind: "overlay_visibility", Enabled: true, Target: "", Mode: "toggle"},
				{ID: "err2", Kind: "overlay_visibility", Enabled: true, Target: "tts", Mode: "spin"},
				{ID: "err3", Kind: "overlay_visibility", Enabled: true, Target: "unknown", Mode: "show"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		IsOverlayObjectVisible: func(target string) (bool, bool) {
			mu.Lock()
			defer mu.Unlock()
			v, ok := vis[target]
			return v, ok
		},
		SetOverlayObjectVisible: func(target, mode string) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			cur, ok := vis[target]
			if !ok {
				return false, errors.New("unknown overlay object")
			}
			var next bool
			switch mode {
			case "show", "enable":
				next = true
			case "hide", "disable":
				next = false
			default:
				next = !cur
			}
			vis[target] = next
			return next, nil
		},
	})
	defer func() { _ = eng.Close() }()

	// Toggle tts off via interpolated target & mode.
	res, err := eng.TestActionByID(context.Background(), "act-toggle-tts", map[string]string{
		"targetObj":  "tts",
		"targetMode": "toggle",
	})
	require.NoError(t, err)
	require.Equal(t, StepStatusOK, res.Steps[0].Status)
	require.Contains(t, res.Steps[0].Detail, "visible=false")
	gotVar, ok := st.GetGlobalVar("last_vis", true)
	require.True(t, ok)
	require.Equal(t, "false|false|false", gotVar.Value)

	// Toggle tts back on and verify template lookups update.
	res, err = eng.TestActionByID(context.Background(), "act-toggle-tts", map[string]string{
		"targetObj":  "tts",
		"targetMode": "",
	})
	require.NoError(t, err)
	require.Equal(t, StepStatusOK, res.Steps[0].Status)
	gotVar, ok = st.GetGlobalVar("last_vis", true)
	require.True(t, ok)
	require.Equal(t, "true|true|false", gotVar.Value)

	// Branching on %overlay.visible(...)% hides then shows plugin widget.
	_, err = eng.TestActionByID(context.Background(), "act-branch", nil)
	require.NoError(t, err)
	mu.Lock()
	require.False(t, vis["plugin:com.ex.dj:track"])
	mu.Unlock()

	_, err = eng.TestActionByID(context.Background(), "act-branch", nil)
	require.NoError(t, err)
	mu.Lock()
	require.True(t, vis["plugin:com.ex.dj:track"])
	mu.Unlock()

	// Error paths record StepStatusError without panicking.
	errRes, err := eng.TestActionByID(context.Background(), "act-errors", nil)
	require.NoError(t, err)
	require.Len(t, errRes.Steps, 3)
	for _, step := range errRes.Steps {
		require.Equal(t, StepStatusError, step.Status)
	}
}
