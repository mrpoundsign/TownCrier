package bot

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestEngineTimerMinGapRoundRobinAndImmediateUserCommands(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.TimerMinGapSeconds = 100
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-a", Name: "Timer A", Enabled: true, IntervalSeconds: 300, ActionID: "act-a"},
		{ID: "tm-b", Name: "Timer B", Enabled: true, IntervalSeconds: 300, ActionID: "act-b"},
		{ID: "tm-c", Name: "Timer C", Enabled: true, IntervalSeconds: 300, ActionID: "act-c"},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-a", Name: "Cmd A", Enabled: true, Trigger: "!discord", MatchMode: "exact", ActionID: "act-a"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-a", Name: "Act A", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-a", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "A"}},
		},
		{
			ID: "act-b", Name: "Act B", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-b", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "B"}},
		},
		{
			ID: "act-c", Name: "Act C", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-c", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "C"}},
		},
	}

	var mu sync.Mutex
	var sent []string
	var nowMu sync.Mutex
	base := time.Unix(1700000000, 0)
	curNow := base

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text string, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	})
	eng.nowFunc = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	defer func() { _ = eng.Close() }()

	// Seed initial timer timestamps at t=0.
	eng.evaluateTimers(base)

	// At t=300s, all three timers become eligible; TimerMinGapSeconds=100 fires only A.
	eng.evaluateTimers(base.Add(300 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 1
	}, 2*time.Second, 10*time.Millisecond)

	// At t=350s (inside 100s gap), a viewer !discord command runs immediately without waiting for timer gap!
	nowMu.Lock()
	curNow = base.Add(350 * time.Second)
	nowMu.Unlock()
	eng.evaluateTimers(base.Add(350 * time.Second))
	consumed := eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Platform: "twitch", UserName: "viewer1", Text: "!discord"})
	require.False(t, consumed)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 2
	}, 2*time.Second, 10*time.Millisecond)

	// At t=400s, B fires; at t=500s, C fires; at t=600s, A fires again.
	eng.evaluateTimers(base.Add(400 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 3
	}, 2*time.Second, 10*time.Millisecond)

	eng.evaluateTimers(base.Add(500 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 4
	}, 2*time.Second, 10*time.Millisecond)

	eng.evaluateTimers(base.Add(600 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 5
	}, 2*time.Second, 10*time.Millisecond)

	eng.evaluateTimers(base.Add(700 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 6
	}, 2*time.Second, 10*time.Millisecond)

	eng.evaluateTimers(base.Add(800 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 7
	}, 2*time.Second, 10*time.Millisecond)

	mu.Lock()
	require.Equal(t, []string{"A", "A", "B", "C", "A", "B", "C"}, sent)
	mu.Unlock()
}

func TestEngineTimerInitialDelayAndLiveOnlyAnchor(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	live := false
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Timers = []config.BotTimerDef{
		{
			ID:                  "tm-init",
			Name:                "Staggered Promo",
			Enabled:             true,
			IntervalSeconds:     300,
			InitialDelaySeconds: 60,
			LiveOnly:            true,
			ActionID:            "act-promo",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-promo", Name: "Promo", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-p", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "promo"}},
		},
	}

	var mu sync.Mutex
	var fired int
	eng := NewEngine(st, HostBridge{
		GetConfig:    func() *config.Config { return cfg.Clone() },
		IsStreamLive: func() bool { return live },
		SendChat: func(_ context.Context, _, _, _ string, _ string, _ bool, _ string) error {
			mu.Lock()
			fired++
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	base := time.Unix(1700000000, 0)
	// Offline for 20 minutes before going live.
	eng.evaluateTimers(base)
	eng.evaluateTimers(base.Add(1200 * time.Second))

	// Flip live at t=1200s: must anchor instead of firing immediately!
	live = true
	eng.evaluateTimers(base.Add(1200 * time.Second))
	// 59s after going live -> still waiting for InitialDelaySeconds (60s).
	eng.evaluateTimers(base.Add(1259 * time.Second))
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	require.Equal(t, 0, fired)
	mu.Unlock()

	// At +60s live (t=1260s) -> fires once!
	eng.evaluateTimers(base.Add(1260 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return fired == 1
	}, 2*time.Second, 10*time.Millisecond)

	// Next fire waits full IntervalSeconds (300s from 1260 -> 1560), not InitialDelaySeconds.
	eng.evaluateTimers(base.Add(1320 * time.Second))
	eng.evaluateTimers(base.Add(1559 * time.Second))
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	require.Equal(t, 1, fired)
	mu.Unlock()

	eng.evaluateTimers(base.Add(1560 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return fired == 2
	}, 2*time.Second, 10*time.Millisecond)
}

func TestEngineTimerResetOnManualRun(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.TimerMinGapSeconds = 60
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-reset", Name: "Discord", Enabled: true, IntervalSeconds: 300, ResetOnManualRun: true, ActionID: "act-discord"},
		{ID: "tm-keep", Name: "Merch", Enabled: true, IntervalSeconds: 300, ResetOnManualRun: false, ActionID: "act-merch"},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-discord", Name: "Discord", Enabled: true, Trigger: "!discord", MatchMode: "exact", ActionID: "act-discord"},
		{ID: "cmd-merch", Name: "Merch", Enabled: true, Trigger: "!merch", MatchMode: "exact", ActionID: "act-merch"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-discord", Name: "Discord", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-d", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "discord"}},
		},
		{
			ID: "act-merch", Name: "Merch", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-m", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "merch"}},
		},
	}

	var mu sync.Mutex
	var sent []string
	var nowMu sync.Mutex
	base := time.Unix(1700000000, 0)
	curNow := base

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text string, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	})
	eng.nowFunc = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	defer func() { _ = eng.Close() }()

	eng.evaluateTimers(base)

	// At t=200s, TestRun must NOT reset tm-reset.
	nowMu.Lock()
	curNow = base.Add(200 * time.Second)
	nowMu.Unlock()
	_, testErr := eng.TestActionByID(t.Context(), "act-discord", nil)
	require.NoError(t, testErr)

	// At t=250s, viewers type !discord and !merch.
	// Only tm-reset (ResetOnManualRun=true) should reset its cooldown to t=250s.
	nowMu.Lock()
	curNow = base.Add(250 * time.Second)
	nowMu.Unlock()
	eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Platform: "twitch", UserName: "u1", Text: "!discord"})
	eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Platform: "twitch", UserName: "u1", Text: "!merch"})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 3 // TestRun + !discord + !merch
	}, 2*time.Second, 10*time.Millisecond)

	// Clear recorded sends, then evaluate at t=300s:
	// - tm-keep must fire immediately (not reset by !merch, and not blocked by TimerMinGapSeconds after manual run)
	// - tm-reset must NOT fire (was reset at t=250s, next due at t=550s)
	mu.Lock()
	sent = nil
	mu.Unlock()

	eng.evaluateTimers(base.Add(300 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 1
	}, 2*time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"merch"}, sent)
	mu.Unlock()

	eng.evaluateTimers(base.Add(549 * time.Second))
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"merch"}, sent)
	mu.Unlock()

	eng.evaluateTimers(base.Add(550 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 2
	}, 2*time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"merch", "discord"}, sent)
	mu.Unlock()
}

func TestEngineTimerIgnoreMinGap(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.TimerMinGapSeconds = 100
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-a", Name: "Timer A", Enabled: true, IntervalSeconds: 300, ActionID: "act-a"},
		{ID: "tm-b", Name: "Timer B", Enabled: true, IntervalSeconds: 300, ActionID: "act-b"},
		{ID: "tm-x", Name: "Fast Sync X", Enabled: true, IntervalSeconds: 55, IgnoreMinGap: true, ActionID: "act-x"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-a", Name: "Act A", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-a", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "A"}},
		},
		{
			ID: "act-b", Name: "Act B", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-b", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "B"}},
		},
		{
			ID: "act-x", Name: "Act X", Enabled: true, QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{{ID: "sa-x", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "X"}},
		},
	}

	var mu sync.Mutex
	var sent []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, text string, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	base := time.Unix(1700000000, 0)
	eng.evaluateTimers(base)

	// At t=300s, A (paced) and X (IgnoreMinGap=true) are both due on the same tick -> both fire!
	// B (paced) waits for the 100s gap.
	eng.evaluateTimers(base.Add(300 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 2
	}, 2*time.Second, 10*time.Millisecond)
	mu.Lock()
	require.ElementsMatch(t, []string{"A", "X"}, sent)
	sent = nil
	mu.Unlock()

	// At t=355s (inside A's 100s gap), X fires again without resetting lastAnyTimerFired.
	eng.evaluateTimers(base.Add(355 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 1
	}, 2*time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"X"}, sent)
	sent = nil
	mu.Unlock()

	// At t=399s (44s after X < 55s interval, and 99s after A < 100s gap), neither X nor B fires.
	eng.evaluateTimers(base.Add(399 * time.Second))
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	require.Empty(t, sent)
	mu.Unlock()

	// At t=400s (100s after A, even though only 45s after X), B fires!
	eng.evaluateTimers(base.Add(400 * time.Second))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 1
	}, 2*time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, []string{"B"}, sent)
	mu.Unlock()
}

func TestNormalizeBotAutomationConfigTimerBounds(t *testing.T) {
	b := config.BotAutomationConfig{
		TimerMinGapSeconds: -10,
		Timers: []config.BotTimerDef{
			{ID: "tm1", IntervalSeconds: 60, InitialDelaySeconds: -5, MinChatLines: -3},
		},
	}
	config.NormalizeBotAutomationConfig(&b)
	require.Equal(t, 0, b.TimerMinGapSeconds)
	require.Equal(t, 0, b.Timers[0].InitialDelaySeconds)
	require.Equal(t, 0, b.Timers[0].MinChatLines)
}
