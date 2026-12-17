package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestListExternalActionsFiltersExposeToDeckAndPreservesRun(t *testing.T) {
	t.Parallel()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:           "act-exported",
			Name:         "Switch Scene",
			Group:        "OBS",
			Enabled:      true,
			ExposeToDeck: true,
			DeckVisual: &config.BotDeckVisualDef{
				Title: "OBS CAM",
				Color: "#22C55E",
			},
			SubActions: []config.BotSubActionDef{
				{ID: "sa-exp", Kind: "set_var", Enabled: true, Scope: "global_ephemeral", Key: "exp_ran", VarKind: "string", Value: "yes"},
			},
		},
		{
			ID:           "act-hidden",
			Name:         "Helper Function",
			Group:        "Library",
			Enabled:      true,
			ExposeToDeck: false,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-hid", Kind: "set_var", Enabled: true, Scope: "global_ephemeral", Key: "hid_ran", VarKind: "string", Value: "yes"},
			},
		},
	}

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Start())

	cat := s.ListExternalActions()
	require.Len(t, cat.BotActions, 1)
	require.Equal(t, "act-exported", cat.BotActions[0].ID)
	require.Equal(t, "Switch Scene", cat.BotActions[0].Name)
	require.Equal(t, "OBS", cat.BotActions[0].Group)
	require.Equal(t, "OBS CAM", cat.BotActions[0].DefaultTitle)
	require.Equal(t, "#22C55E", cat.BotActions[0].DefaultColor)

	// Hidden/library actions are omitted from the catalog, but direct execution still works.
	require.NoError(t, s.RunExternalBotAction("act-hidden", nil, true))
	require.Eventually(t, func() bool {
		v, ok := s.BotEngine().Store().GetGlobalVar("hid_ran", true)
		return ok && v.Value == "yes"
	}, 2*time.Second, 20*time.Millisecond)
}
