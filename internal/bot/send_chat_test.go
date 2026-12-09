package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type recordedSendChat struct {
	Platform       string
	Text           string
	AsAnnouncement bool
	SendAs         string
}

func TestEngineSendChatTimerConnectedFallbackVsCommandOrigin(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-pp", Name: "Draw On Me!", Enabled: true, IntervalSeconds: 10, ActionID: "act-pp"},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-pp", Name: "PixelParty", Enabled: true, Trigger: "!pp", MatchMode: "exact", ActionID: "act-pp"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-pp",
			Name:    "PixelParty",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "sa-1", Kind: "send_chat", Enabled: true, Text: "Draw on my stream!"},
			},
		},
	}

	var mu sync.Mutex
	var sends []recordedSendChat
	eng := NewEngine(st, HostBridge{
		GetConfig:              func() *config.Config { return cfg.Clone() },
		ConnectedChatPlatforms: func() []string { return []string{"twitch", "youtube"} },
		SendChat: func(_ context.Context, platform, _, text, _ string, asAnnouncement bool, sendAs string) error {
			mu.Lock()
			sends = append(sends, recordedSendChat{
				Platform:       platform,
				Text:           text,
				AsAnnouncement: asAnnouncement,
				SendAs:         sendAs,
			})
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	base := time.Unix(1700000000, 0)
	eng.evaluateTimers(base)
	eng.evaluateTimers(base.Add(10 * time.Second))

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sends) == 2
	}, 2*time.Second, 10*time.Millisecond)

	mu.Lock()
	require.Equal(t, []recordedSendChat{
		{Platform: "twitch", Text: "Draw on my stream!"},
		{Platform: "youtube", Text: "Draw on my stream!"},
	}, sends)
	sends = nil
	mu.Unlock()

	// Viewer typing !pp in Twitch replies ONLY to Twitch (not YouTube).
	eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Platform: "twitch", UserName: "viewer1", Text: "!pp"})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sends) == 1
	}, 2*time.Second, 10*time.Millisecond)

	mu.Lock()
	require.Equal(t, []recordedSendChat{
		{Platform: "twitch", Text: "Draw on my stream!"},
	}, sends)
	mu.Unlock()
}

func TestEngineSendChatMultiSelectAndPlatformSpecificOptions(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-multi",
			Name:    "Multi Promo",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:             "sa-m",
					Kind:           "send_chat",
					Enabled:        true,
					Platforms:      []string{"kick", "twitch"},
					Text:           "Hello chats!",
					AsAnnouncement: true, // Legacy config flag: only passed to Twitch
					SendAs:         "broadcaster",
				},
			},
		},
	}

	var failKick bool
	var mu sync.Mutex
	var sends []recordedSendChat
	var logs []string

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, platform, _, text, _ string, asAnnouncement bool, sendAs string) error {
			mu.Lock()
			sends = append(sends, recordedSendChat{
				Platform:       platform,
				Text:           text,
				AsAnnouncement: asAnnouncement,
				SendAs:         sendAs,
			})
			shouldFail := failKick && platform == "kick"
			mu.Unlock()
			if shouldFail {
				return errors.New("kick offline")
			}
			return nil
		},
		Logf: func(format string, _ ...any) {
			mu.Lock()
			logs = append(logs, format)
			mu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(t.Context(), "act-multi", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	require.Len(t, res.Steps, 1)
	require.Equal(t, StepStatusOK, res.Steps[0].Status)
	require.Contains(t, res.Steps[0].Detail, "[twitch, kick]")

	mu.Lock()
	require.Equal(t, []recordedSendChat{
		{Platform: "twitch", Text: "Hello chats!", AsAnnouncement: true, SendAs: "broadcaster"},
		{Platform: "kick", Text: "Hello chats!", AsAnnouncement: false, SendAs: ""},
	}, sends)
	sends = nil
	failKick = true
	mu.Unlock()

	res, err = eng.TestActionByID(t.Context(), "act-multi", nil)
	require.NoError(t, err)
	require.Equal(t, "error", res.Status)
	require.Equal(t, StepStatusError, res.Steps[0].Status)
	require.Contains(t, res.Steps[0].Detail, "kick: kick offline")

	mu.Lock()
	require.Len(t, sends, 2)
	require.NotEmpty(t, logs)
	mu.Unlock()
}

func TestEngineSendChatNoConnectedPlatformsLogsSkip(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-empty",
			Name:    "Empty Send",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-e", Kind: "send_chat", Enabled: true, Text: "Anyone here?"},
			},
		},
	}

	var mu sync.Mutex
	var logs []string
	eng := NewEngine(st, HostBridge{
		GetConfig:              func() *config.Config { return cfg.Clone() },
		ConnectedChatPlatforms: func() []string { return nil },
		SendChat: func(_ context.Context, _, _, _, _ string, _ bool, _ string) error {
			t.Fatal("SendChat should not be called when no platforms are connected")
			return nil
		},
		Logf: func(format string, _ ...any) {
			mu.Lock()
			logs = append(logs, format)
			mu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(t.Context(), "act-empty", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	require.Len(t, res.Steps, 1)
	require.Equal(t, StepStatusWarning, res.Steps[0].Status)
	require.Contains(t, res.Steps[0].Detail, "no target or connected outbound chat platforms")

	mu.Lock()
	require.True(t, len(logs) > 0 && strings.Contains(logs[0], "Send Chat skipped"))
	mu.Unlock()
}

func TestEnginePlatformActionAnnouncement(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-ann",
			Name:    "Announce Banner",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:                "sa-ann",
					Kind:              "platform_action",
					Enabled:           true,
					Platform:          "twitch",
					Operation:         "announcement",
					Text:              "Welcome %user%!",
					AnnouncementColor: "purple",
					SendAs:            "broadcaster",
				},
			},
		},
		{
			ID:      "act-ann-empty",
			Name:    "Empty Announce",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:        "sa-ann-e",
					Kind:      "platform_action",
					Enabled:   true,
					Platform:  "twitch",
					Operation: "announcement",
					Text:      "   ",
				},
			},
		},
	}

	var mu sync.Mutex
	var gotReqs []PlatformActionRequest
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		PlatformAction: func(_ context.Context, req PlatformActionRequest) (PlatformActionResult, error) {
			mu.Lock()
			gotReqs = append(gotReqs, req)
			mu.Unlock()
			return PlatformActionResult{}, nil
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(t.Context(), "act-ann", map[string]string{"user": "Mookie"})
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	require.Len(t, res.Steps, 1)
	require.Equal(t, StepStatusOK, res.Steps[0].Status)
	require.Contains(t, res.Steps[0].Detail, "Announcement (purple)")
	require.Contains(t, res.Steps[0].Detail, "Welcome Mookie!")

	mu.Lock()
	require.Len(t, gotReqs, 1)
	require.Equal(t, PlatformActionRequest{
		Platform:  "twitch",
		Operation: "announcement",
		Text:      "Welcome Mookie!",
		Color:     "purple",
		SendAs:    "broadcaster",
	}, gotReqs[0])
	mu.Unlock()

	resEmpty, err := eng.TestActionByID(t.Context(), "act-ann-empty", nil)
	require.NoError(t, err)
	require.Equal(t, "error", resEmpty.Status)
	require.Contains(t, resEmpty.Steps[0].Detail, "announcement message text is required")
}
