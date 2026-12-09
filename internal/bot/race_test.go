package bot

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestEngineConcurrentActionsVarsSyncAndCloseRace(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var cfgMu sync.RWMutex
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Queues = []config.BotQueueDef{
		{ID: "q-race", Name: "RaceQueue", Blocking: true},
	}
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "hits", Kind: "int", Scope: "session", DefaultValue: "0"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-race",
			Name:    "Race Action",
			Enabled: true,
			QueueID: "q-race",
			SubActions: []config.BotSubActionDef{
				{
					ID:      "sa-inc",
					Kind:    "inc_var",
					Enabled: true,
					Scope:   "global_ephemeral",
					Key:     "hits",
					Delta:   1,
				},
			},
		},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:       "cmd-race",
			Name:     "Race Cmd",
			Enabled:  true,
			Trigger:  "!race",
			ActionID: "act-race",
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config {
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			return cfg.Clone()
		},
	})
	eng.Start()
	defer func() { _ = eng.Close() }()

	var wg sync.WaitGroup
	wg.Add(5)

	go func() {
		defer wg.Done()
		for i := range 20 {
			_ = eng.RunActionByID("act-race", map[string]string{"iter": strconv.Itoa(i)}, false)
		}
	}()

	go func() {
		defer wg.Done()
		for range 15 {
			_, _ = eng.TestActionByID(context.Background(), "act-race", map[string]string{"user": "tester"})
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 20 {
			_ = eng.OnEvent(&chat.Event{
				ID:        fmt.Sprintf("ev-%d", i),
				Platform:  "twitch",
				Channel:   "streamer",
				Kind:      chat.EventKindMessage,
				UserID:    "u1",
				UserName:  "chatter",
				Text:      "!race",
				Timestamp: time.Now(),
			})
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 15 {
			_ = st.SetGlobalVar("runtime_var", "string", fmt.Sprintf("v-%d", i), true)
			_, _ = st.GetGlobalVar("runtime_var", true)
			_ = eng.QueueStats()
		}
	}()

	go func() {
		defer wg.Done()
		for range 10 {
			eng.SyncConfig()
		}
	}()

	wg.Wait()
	require.NoError(t, eng.Close())
}
