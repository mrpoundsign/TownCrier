package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
)

func TestSessionBotRawEventBusConsumeAndVoiceTrigger(t *testing.T) {
	t.Parallel()
	_, withPlatforms := withTestPlatforms(t)

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.TTS.OutputMode = config.TTSModeAlwaysOn
	cfg.Bots.IgnoreKnownBots = true
	// IgnoredPrefixes filters "!" from TTS, but raw Event Bus must still deliver "!hug" to botEngine.
	twCfg := cfg.Platforms["twitch"]
	twCfg.Enabled = true
	twCfg.AccountName = "streamerchan"
	twCfg.ReadRules.IgnorePrefixes = true
	twCfg.ReadRules.IgnoredPrefixes = []string{"!"}
	cfg.Platforms["twitch"] = twCfg

	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:         "cmd-hug",
			Name:       "Hug",
			Enabled:    true,
			Trigger:    "!hug",
			MatchMode:  "prefix",
			ConsumeTTS: true,
			ActionID:   "act-hug",
		},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{
			ID:        "vc-1",
			Name:      "Voice Scene",
			Enabled:   true,
			Phrase:    "switch scene now",
			MatchMode: "contains",
			ActionID:  "act-voice",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-hug",
			Name:    "Hug Variable",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "set_var", Enabled: true, Scope: "global_persistent", Key: "last_hugger", VarKind: "string", Value: "%user%:%arg0%"},
			},
		},
		{
			ID:      "act-voice",
			Name:    "Voice Action",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "v1", Kind: "set_var", Enabled: true, Scope: "global_ephemeral", Key: "voice_hit", VarKind: "string", Value: "%transcript%"},
			},
		},
	}

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg), withPlatforms)
	t.Cleanup(func() { _ = s.Close() })

	memLog, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memLog)
	defer func() { _ = logMgr.Close() }()
	s.SetEventLogger(logMgr)

	require.NoError(t, s.Start())

	// Dispatch "!hug @bob" as a message -> ConsumeTTS suppresses speech & logs OutcomeDroppedBotCommand
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID:       "ev-hug-1",
		Platform: "twitch",
		Channel:  "streamerchan",
		Kind:     chat.EventKindMessage,
		UserID:   "u1",
		UserName: "alice",
		Text:     "!hug @bob",
	}))

	require.Eventually(t, func() bool {
		v, ok := s.BotEngine().Store().GetGlobalVar("last_hugger", false)
		return ok && v.Value == "alice:@bob"
	}, 2*time.Second, 20*time.Millisecond)

	entries, err := memLog.Query(context.Background(), eventlog.QueryFilter{Limit: 10})
	require.NoError(t, err)
	require.NotEmpty(t, entries.Entries)
	require.Equal(t, eventlog.OutcomeDroppedBotCommand, entries.Entries[0].Outcome)

	// Finalized Whisper transcript triggers voice command even when VoiceSubtitles overlay is disabled.
	s.SetSTTModelDir(t.TempDir())
	s.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) {
			return &mockSTTEngine{text: "please switch scene now", lang: "en"}, nil
		},
		func(segCfg stt.SegmenterConfig) (stt.Segmenter, error) {
			return &mockSTTSegmenter{cfg: segCfg}, nil
		},
	)
	s.syncVoiceSubtitlesSync(s.Config())
	s.processUtteranceSamplesWithID([]float32{0.1, 0.2, 0.3}, "")

	require.Eventually(t, func() bool {
		v, ok := s.BotEngine().Store().GetGlobalVar("voice_hit", true)
		return ok && v.Value == "please switch scene now"
	}, 2*time.Second, 20*time.Millisecond)

	// Panic mute clears queues safely without error
	require.True(t, s.TogglePanic())
	require.True(t, s.IsPanicked())
	require.False(t, s.TogglePanic())

	// Master Voice Detection disable prevents Bot Voice Commands from firing while preserving rules
	require.NoError(t, s.UpdateConfig(func(c *config.Config) {
		c.SetVoiceDetectionEnabled(false)
	}))
	require.NoError(t, s.BotEngine().Store().DeleteGlobalVar("voice_hit", true))
	s.processUtteranceSamplesWithID([]float32{0.1, 0.2, 0.3}, "")
	s.BotEngine().OnVoiceTranscript("please switch scene now")
	time.Sleep(50 * time.Millisecond)
	_, ok := s.BotEngine().Store().GetGlobalVar("voice_hit", true)
	require.False(t, ok, "voice command must not fire when VoiceDetection is disabled")
	require.True(t, s.Config().Bot.HasEnabledVoiceCommands(), "saved voice commands must be preserved")
}

func TestSessionDeclaredSessionVarsResetOnStreamStart(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "globalTotal", Scope: "global", Kind: "int", DefaultValue: "100"},
		{Name: "sessionHits", Scope: "session", Kind: "int", DefaultValue: "0"},
	}

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = s.Close() })

	memLog, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memLog)
	defer func() { _ = logMgr.Close() }()
	s.SetEventLogger(logMgr)

	require.NoError(t, s.Start())

	st := s.BotEngine().Store()
	require.NoError(t, st.SetGlobalVar("globalTotal", "int", "105", false))
	require.NoError(t, st.SetGlobalVar("sessionHits", "int", "7", true))

	// First platform going live starts a fresh stream session -> resets Session vars, preserves Global vars.
	s.UpdatePlatformStreamState("twitch", "streamer", true)
	gv, ok := st.GetGlobalVar("globalTotal", false)
	require.True(t, ok)
	require.Equal(t, "105", gv.Value)
	sv, ok := st.GetGlobalVar("sessionHits", true)
	require.True(t, ok)
	require.Equal(t, "0", sv.Value)

	// Mutate during live stream, then bring a 2nd platform live -> must NOT reset mid-stream.
	require.NoError(t, st.SetGlobalVar("sessionHits", "int", "4", true))
	s.UpdatePlatformStreamState("youtube", "ytchan", true)
	sv, _ = st.GetGlobalVar("sessionHits", true)
	require.Equal(t, "4", sv.Value)
}

func TestSessionTriggerConsumeTTSLikeGuardAndRedemptionStatusBridge(t *testing.T) {
	t.Parallel()
	_, withPlatforms := withTestPlatforms(t)

	var mu sync.Mutex
	var patchCalls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/validate":
			_, _ = w.Write([]byte(`{"user_id":"111","login":"streamerchan"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/channel_points/custom_rewards/redemptions":
			mu.Lock()
			patchCalls = append(patchCalls, r.URL.RawQuery)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.TTS.OutputMode = config.TTSModeAlwaysOn
	ttCfg := cfg.Platforms["tiktok"]
	ttCfg.Enabled = true
	ttCfg.AccountName = "creator"
	cfg.Platforms["tiktok"] = ttCfg
	twCfg := cfg.Platforms["twitch"]
	twCfg.Enabled = true
	twCfg.AccountName = "streamerchan"
	cfg.Platforms["twitch"] = twCfg

	cfg.Bot.Enabled = true
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{
			ID:           "tr-redemp",
			Name:         "Hydrate Fulfill",
			Enabled:      true,
			Source:       "platform_event",
			EventKind:    "redemption",
			Platform:     "twitch",
			RewardFilter: "Hydrate",
			ConsumeTTS:   true,
			ActionID:     "act-fulfill",
		},
		{
			ID:        "tr-like",
			Name:      "TikTok Likes",
			Enabled:   true,
			Source:    "platform_event",
			EventKind: "like",
			Platform:  "tiktok",
			MinAmount: 10,
			ActionID:  "act-like",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-fulfill",
			Name:    "Fulfill",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "f1", Kind: "redemption_status", Enabled: true, RedemptionStatus: "FULFILLED"},
			},
		},
		{
			ID:      "act-like",
			Name:    "Like Counter",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "l1", Kind: "inc_var", Enabled: true, Scope: "session", Key: "like_bursts", Delta: 1},
			},
		},
	}

	secStore := secrets.NewMemoryStore()
	s := NewSession(cfg, secStore, config.NewMemoryStore(cfg), withPlatforms)
	t.Cleanup(func() { _ = s.Close() })

	require.NoError(t, s.twitchOAuth.SaveTokens(&twitch.TokenResponse{AccessToken: "tok", ExpiresIn: 3600}))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserID, "111"))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserLogin, "streamerchan"))
	s.twitchConnector.SetEventSubEndpoints("", srv.URL, srv.URL+"/validate", srv.Client())

	memLog, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memLog)
	defer func() { _ = logMgr.Close() }()
	s.SetEventLogger(logMgr)

	require.NoError(t, s.Start())

	// 1. Twitch redemption matches ConsumeTTS trigger -> executes redemption_status bridge and logs OutcomeDroppedBotCommand
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID:          "redemp-42",
		Platform:    "twitch",
		Channel:     "streamerchan",
		Kind:        chat.EventKindRedemption,
		UserID:      "u1",
		UserName:    "alice",
		RewardID:    "rew-hydrate",
		RewardTitle: "Hydrate",
		Amount:      500,
		Currency:    "points",
	}))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(patchCalls) == 1
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Contains(t, patchCalls[0], "reward_id=rew-hydrate")
	require.Contains(t, patchCalls[0], "id=redemp-42")
	mu.Unlock()

	res, err := memLog.Query(context.Background(), eventlog.QueryFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, res.Entries, 1)
	require.Equal(t, eventlog.OutcomeDroppedBotCommand, res.Entries[0].Outcome)

	// 2. TikTok Like event triggers bot action, but is NOT spoken or logged in EventLog
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID:         "tt-like-1",
		Platform:   "tiktok",
		Channel:    "creator",
		Kind:       chat.EventKindLike,
		UserID:     "u2",
		UserName:   "liker",
		Count:      20,
		Amount:     20,
		UnitAmount: 500,
		Currency:   "likes",
	}))
	require.Eventually(t, func() bool {
		v, ok := s.BotEngine().Store().GetGlobalVar("like_bursts", true)
		return ok && v.Value == "1"
	}, 2*time.Second, 20*time.Millisecond)

	res, err = memLog.Query(context.Background(), eventlog.QueryFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, res.Entries, 1, "EventKindLike must not spam eventlog when not configured as a spoken notification")
}

func TestSessionPluginChatRDPlatformActions(t *testing.T) {
	t.Parallel()
	var (
		mu          sync.Mutex
		automodReqs []map[string]string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/moderation/automod/message":
			var body map[string]string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			mu.Lock()
			automodReqs = append(automodReqs, body)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/validate":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"user_id":"111","login":"streamerchan"}`))
		case r.URL.Path == "/users":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"111","login":"streamerchan","display_name":"StreamerChan"}]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	ytCfg := cfg.Platforms["youtube"]
	ytCfg.Enabled = true
	ytCfg.AccountName = "@ytcreator"
	cfg.Platforms["youtube"] = ytCfg

	_, withPlatforms := withTestPlatforms(t)
	secStore := secrets.NewMemoryStore()
	cfgStore, err := config.NewFileStore(config.TestLocations(t.TempDir()))
	require.NoError(t, err)
	require.NoError(t, cfgStore.Save(cfg))
	s := NewSession(cfg, secStore, cfgStore, withPlatforms)
	t.Cleanup(func() { _ = s.Close() })

	require.NoError(t, s.twitchOAuth.SaveTokens(&twitch.TokenResponse{
		AccessToken: "tok-chatrd",
		ExpiresIn:   3600,
		Scope:       []string{"moderator:manage:automod"},
	}))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserID, "111"))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserLogin, "streamerchan"))
	s.twitchConnector.SetEventSubEndpoints("", srv.URL, srv.URL+"/validate", srv.Client())
	require.NoError(t, s.twitchConnector.SetChannel("streamerchan"))

	ctx := context.Background()

	// 1. Twitch OAuth credentials for scripts reading CPH.TwitchOAuthToken / CPH.TwitchClientId
	// Must be denied by default until explicitly opted in, and restricted to the SBCompat UUID.
	_, err = s.handlePluginPlatformAction(ctx, StreamerBotCSharpDefaultUUID, &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credentials",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "opt-in")

	require.NoError(t, s.UpdateConfig(func(c *config.Config) {
		c.Bot.StreamerBot.AllowCSharpOAuthCredentials = true
	}))

	_, err = s.handlePluginPlatformAction(ctx, "com.example.other-plugin", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credentials",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "Streamer.bot C# sidecar")

	_, err = s.handlePluginPlatformAction(ctx, StreamerBotCSharpDefaultUUID, &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credent\u0130als",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "ASCII")

	_, err = s.handlePluginPlatformAction(ctx, "COM.MRPOUNDSIGN.TOWNCRIER.SBCOMPAT", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credentials",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "Streamer.bot C# sidecar")

	// Reload failure with working rollback restores BOTH disk and in-memory state to prev (true).
	calls := 0
	rbErr := s.setAllowCSharpOAuthCredentials(false, func(c *config.Config) error {
		calls++
		if calls == 1 {
			return errors.New("reload boom")
		}
		return s.ReloadConfig(c)
	})
	require.ErrorContains(t, rbErr, "reload boom")
	require.True(t, s.Config().Bot.StreamerBot.AllowCSharpOAuthCredentials)
	diskCfg, loadErr := cfgStore.Load()
	require.NoError(t, loadErr)
	require.True(t, diskCfg.Bot.StreamerBot.AllowCSharpOAuthCredentials)

	// Reload failure where rollback Save(prev) and reload(prev) both fail preserves order and joins errors.
	var opOrder []string
	saveCalls := 0
	origStore := s.configStore
	s.mu.Lock()
	s.configStore = &orderTrackingConfigStore{
		Store: origStore,
		onSave: func() error {
			saveCalls++
			opOrder = append(opOrder, "save")
			if saveCalls == 2 {
				return errors.New("save rollback boom")
			}
			return nil
		},
	}
	s.mu.Unlock()
	calls = 0
	rbErr = s.setAllowCSharpOAuthCredentials(false, func(_ *config.Config) error {
		calls++
		opOrder = append(opOrder, fmt.Sprintf("reload-%d", calls))
		if calls == 1 {
			return errors.New("reload boom")
		}
		return errors.New("reload rollback boom")
	})
	s.mu.Lock()
	s.configStore = origStore
	s.mu.Unlock()
	require.ErrorContains(t, rbErr, "reload boom")
	require.ErrorContains(t, rbErr, "save rollback boom")
	require.ErrorContains(t, rbErr, "reload rollback boom")
	require.Equal(t, []string{"save", "reload-1", "save", "reload-2"}, opOrder)

	// With pluginMgr present and no running trusted sidecar, oauth_credentials is denied.
	_, err = s.handlePluginPlatformAction(ctx, StreamerBotCSharpDefaultUUID, &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credentials",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), StreamerBotCSharpDefaultUUID)

	// With pluginMgr absent, oauth_credentials fails closed.
	savedMgr := s.pluginMgr
	s.pluginMgr = nil
	_, err = s.handlePluginPlatformAction(ctx, StreamerBotCSharpDefaultUUID, &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credentials",
	})
	s.pluginMgr = savedMgr
	require.Error(t, err)
	require.Contains(t, err.Error(), "active plugin manager")

	// End-to-end: build and trust a real minimal native sbcompat plugin, verify AuthorizeRunningPluginOAuth
	// allows token retrieval while running & trusted, and blocks immediately on RevokeNativeTrust.
	writeAndBuildTestSBCompatPlugin(t, s.pluginMgr.BaseDir())
	require.NoError(t, s.pluginMgr.Reload())
	require.NoError(t, s.pluginMgr.TrustNativePlugin(StreamerBotCSharpDefaultUUID))
	credResp, err := s.handlePluginPlatformAction(ctx, StreamerBotCSharpDefaultUUID, &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credentials",
	})
	require.NoError(t, err)
	require.True(t, credResp.GetUserExists())
	var creds map[string]string
	require.NoError(t, json.Unmarshal([]byte(credResp.GetJsonResult()), &creds))
	require.Equal(t, "tok-chatrd", creds["token"])
	require.Equal(t, twitch.DefaultTwitchClientID, creds["clientId"])

	require.NoError(t, s.pluginMgr.RevokeNativeTrust(StreamerBotCSharpDefaultUUID))
	_, err = s.handlePluginPlatformAction(ctx, StreamerBotCSharpDefaultUUID, &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "oauth_credentials",
	})
	require.Error(t, err)

	// 2. Twitch AutoMod approve / deny
	_, err = s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "automod_resolve",
		Target:    "held-msg-1",
		Mode:      "ALLOW",
	})
	require.NoError(t, err)
	_, err = s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "automod_resolve",
		Target:    "held-msg-2",
		Mode:      "DENY",
	})
	require.NoError(t, err)

	mu.Lock()
	require.Len(t, automodReqs, 2)
	require.Equal(t, map[string]string{"user_id": "111", "msg_id": "held-msg-1", "action": "ALLOW"}, automodReqs[0])
	require.Equal(t, map[string]string{"user_id": "111", "msg_id": "held-msg-2", "action": "DENY"}, automodReqs[1])
	mu.Unlock()

	// 3. YouTube monitored broadcasts (empty runtime + JSON serialization helper)
	ytResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Platform:  "youtube",
		Operation: "monitored_broadcasts",
	})
	require.NoError(t, err)
	require.False(t, ytResp.GetUserExists())
	require.Equal(t, "[]", ytResp.GetJsonResult())

	encoded, err := marshalYouTubeMonitoredBroadcasts([]youtube.StreamInfo{
		{VideoID: "vid-1", LiveChatID: "lc-1", Title: "Gaming Live"},
	}, "UC12345")
	require.NoError(t, err)
	var broadcasts []sbYouTubeBroadcast
	require.NoError(t, json.Unmarshal([]byte(encoded), &broadcasts))
	require.Len(t, broadcasts, 1)
	require.Equal(t, "vid-1", broadcasts[0].ID)
	require.Equal(t, "UC12345", broadcasts[0].ChannelID)
	require.Equal(t, "lc-1", broadcasts[0].LiveChatID)
	require.Equal(t, "Gaming Live", broadcasts[0].Title)
	require.Equal(t, "live", broadcasts[0].Status)
}

func TestSessionPluginCommunityParityRPCs(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{{ID: "btn-1", Name: "Deck Button", Enabled: true}}
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = s.Close() })

	var gotTitle, gotBody string
	s.SetNotificationHandler(func(title, body string) {
		gotTitle = title
		gotBody = body
	})

	var gotWebhookBody string
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotWebhookBody = string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer whSrv.Close()

	ctx := context.Background()

	// 1. OS Notification
	nResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Operation:   "send_notification",
		Text:        "Test Title",
		Description: "Test Body",
	})
	require.NoError(t, err)
	require.True(t, nResp.GetUserExists())
	require.Equal(t, "Test Title", gotTitle)
	require.Equal(t, "Test Body", gotBody)

	// 2. Discord Webhook
	dResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Operation:   "discord_webhook",
		Target:      whSrv.URL,
		Text:        "Hello Discord",
		Description: "BotName",
	})
	require.NoError(t, err)
	require.True(t, dResp.GetUserExists())
	require.Contains(t, gotWebhookBody, `"Hello Discord"`)

	// 3. Quotes RPCs
	qaResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "quote_add",
		Target:    "Alice",
		Text:      "Great stream!",
	})
	require.NoError(t, err)
	require.True(t, qaResp.GetUserExists())
	require.Equal(t, "1", qaResp.GetResolvedId())

	qcResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{Operation: "quote_count"})
	require.NoError(t, err)
	require.Equal(t, "1", qcResp.GetResolvedId())

	qgResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{Operation: "quote_get", Cost: 1})
	require.NoError(t, err)
	require.True(t, qgResp.GetUserExists())
	require.Contains(t, qgResp.GetJsonResult(), `"Great stream!"`)

	qdResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{Operation: "quote_delete", Cost: 1})
	require.NoError(t, err)
	require.True(t, qdResp.GetUserExists())

	// 4. Deck visual set
	_, err = s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Operation: "deck_visual_set",
		Target:    "btn-1",
		Mode:      "title",
		Text:      "LIVE",
	})
	require.NoError(t, err)
	_, err = s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Operation: "deck_visual_set",
		Target:    "btn-1",
		Mode:      "background_color",
		Color:     "#22C55E",
	})
	require.NoError(t, err)
	vis, ok := s.botEngine.ActionVisual("btn-1")
	require.True(t, ok)
	require.Equal(t, "LIVE", vis.Title)
	require.Equal(t, "#22C55E", vis.BackgroundColor)

	// 5. Batch user vars + reward counters
	_, err = s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "increment_users_var",
		Target:    "coins",
		Text:      "10",
		Choices:   []string{"u1", "u2"},
	})
	require.NoError(t, err)
	_, err = s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "increment_all_users_var",
		Target:    "coins",
		Text:      "5",
	})
	require.NoError(t, err)
	uv, ok := s.botEngine.Store().GetUserVar("twitch", "u1", "coins")
	require.True(t, ok)
	require.Equal(t, "15", uv.Value)

	require.NoError(t, s.botEngine.Store().IncrementRewardUserCounter("rw-1", "u1", "alice", "Alice"))
	rwResp, err := s.handlePluginPlatformAction(ctx, "", &pluginv1.PlatformActionRequest{
		Platform:  "twitch",
		Operation: "reward_user_counters",
		RewardId:  "rw-1",
	})
	require.NoError(t, err)
	require.Contains(t, rwResp.GetJsonResult(), `"user_id":"u1"`)
}

type orderTrackingConfigStore struct {
	config.Store
	onSave func() error
}

func (o *orderTrackingConfigStore) Save(cfg *config.Config) error {
	if o.onSave != nil {
		if err := o.onSave(); err != nil {
			return err
		}
	}
	return o.Store.Save(cfg)
}

func writeAndBuildTestSBCompatPlugin(t *testing.T, baseDir string) {
	t.Helper()
	plugDir := filepath.Join(baseDir, "native", "sbcompat")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))
	binName := "sbcompat-test"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(plugDir, binName)
	srcDir := t.TempDir()
	src := `package main
import (
	"os"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)
type p struct{ pluginsdk.BasePlugin }
func (p) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid: "` + StreamerBotCSharpDefaultUUID + `",
		Name: "SBCompat Test",
		Version: "1.0.0",
		ApiVersion: &pluginv1.ProtocolVersion{Major: 1, Minor: 0, Patch: 0},
		RequiredCapabilities: []string{"core.v1", "compat.streamerbot.v1"},
		Permissions: &pluginv1.Permissions{RunActions: true},
	}
}
func main() {
	pluginsdk.Register(p{})
	if err := pluginsdk.Run(); err != nil {
		os.Exit(1)
	}
}
`
	srcFile := filepath.Join(srcDir, "main.go")
	require.NoError(t, os.WriteFile(srcFile, []byte(src), 0o600))
	repoRoot, err := filepath.Abs("../..")
	require.NoError(t, err)
	cmd := exec.Command("go", "build", "-o", binPath, srcFile)
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "build test sbcompat plugin: %s", string(out))
	manifest := fmt.Sprintf(`{"uuid":%q,"name":"SBCompat Test","version":"1.0.0","binaries":{%q:%q}}`,
		StreamerBotCSharpDefaultUUID, runtime.GOOS+"/"+runtime.GOARCH, binName)
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(manifest), 0o644))
}
