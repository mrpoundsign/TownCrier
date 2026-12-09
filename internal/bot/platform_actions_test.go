package bot

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestExecuteMultiPlatformActionsAndVariables(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var mu sync.Mutex
	var recorded []PlatformActionRequest

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true

	yes := true
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		PlatformAction: func(_ context.Context, req PlatformActionRequest) (PlatformActionResult, error) {
			mu.Lock()
			recorded = append(recorded, req)
			mu.Unlock()

			switch req.Operation {
			case "lookup_user":
				return PlatformActionResult{
					UserExists:      &yes,
					ResolvedID:      "9901",
					ResolvedUser:    req.Target,
					ResolvedDisplay: "FriendChan",
					StreamTitle:     "Cozy Builds",
					Category:        "Science & Technology",
				}, nil
			case "toggle_reward":
				return PlatformActionResult{ResolvedTitle: "Hydrate"}, nil
			case "raid":
				return PlatformActionResult{ResolvedID: "777", ResolvedUser: req.Target}, nil
			default:
				return PlatformActionResult{}, nil
			}
		},
	})
	defer func() { _ = eng.Close() }()

	steps := []config.BotSubActionDef{
		{ID: "t-mod", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "chat_mode", Mode: "slow_on", DurationSeconds: 15, SendAs: "bot"},
		{ID: "t-shield", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "shield_mode", Mode: "on", SendAs: "broadcaster"},
		{ID: "t-comm", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "commercial", DurationSeconds: 90},
		{ID: "t-raid", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "raid", Mode: "start", Target: "friendchan"},
		{ID: "t-clr", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "clear_chat", SendAs: "bot"},
		{ID: "t-rew", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "toggle_reward", RewardID: "Hydrate", Mode: "pause"},
		{ID: "y-bc", Kind: "platform_action", Enabled: true, Platform: "youtube", Operation: "update_broadcast", Text: "Stream %user%", Reason: "Hello YouTube"},
		{ID: "y-ad", Kind: "platform_action", Enabled: true, Platform: "youtube", Operation: "ad_break", DurationSeconds: 30},
		{ID: "k-look", Kind: "platform_action", Enabled: true, Platform: "kick", Operation: "lookup_user", Target: "friendkick"},
		{ID: "k-chan", Kind: "platform_action", Enabled: true, Platform: "kick", Operation: "update_channel_info", Text: "Kick Title", ChannelCategory: "Software", ChannelTags: []string{"go"}},
		{ID: "k-rew", Kind: "platform_action", Enabled: true, Platform: "kick", Operation: "toggle_reward", RewardID: "Hydrate", Mode: "enable"},
		{ID: "k-ad", Kind: "platform_action", Enabled: true, Platform: "kick", Operation: "ad_break", DurationSeconds: 90},
	}

	rs := &execState{args: map[string]string{"user": "alice"}}
	for _, step := range steps {
		eng.execPlatformSubAction(t.Context(), step, rs)
		require.Empty(t, rs.args["platformActionError"], "step %s failed", step.ID)
	}

	require.Equal(t, "true", rs.args["lookupExists"])
	require.Equal(t, "friendkick", rs.args["lookupUser"])
	require.Equal(t, "FriendChan", rs.args["lookupDisplayName"])
	require.Equal(t, "9901", rs.args["lookupUserId"])
	require.Equal(t, "Cozy Builds", rs.args["lookupStreamTitle"])
	require.Equal(t, "Science & Technology", rs.args["lookupCategory"])
	require.Equal(t, "777", rs.args["shoutoutUserId"])

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, recorded, len(steps))
	require.Equal(t, "twitch", recorded[0].Platform)
	require.Equal(t, "chat_mode", recorded[0].Operation)
	require.Equal(t, 15, recorded[0].Duration)
	require.Equal(t, "youtube", recorded[6].Platform)
	require.Equal(t, "Stream alice", recorded[6].Text)
	require.Equal(t, "Hello YouTube", recorded[6].Description)
	require.Equal(t, "kick", recorded[8].Platform)
	require.Equal(t, "lookup_user", recorded[8].Operation)
}
