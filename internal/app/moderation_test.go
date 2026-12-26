package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestResolveHeldMessageNotFoundRemovesStaleAndUpdatesLog(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/validate":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"user_id": "111", "login": "streamerchan"})
		case "/moderation/automod/message":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"Not Found","status":404,"message":"msg_id was not found"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	secStore := secrets.NewMemoryStore()
	s := NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()

	tmpDB := filepath.Join(t.TempDir(), "automod_404.db")
	backend, err := eventlog.NewSQLiteBackend(tmpDB)
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{ChatRetentionDays: 30, EventRetentionDays: 90}, backend)
	s.SetEventLogger(mgr)

	require.NoError(t, s.twitchOAuth.SaveTokens(&twitch.TokenResponse{
		AccessToken: "tok-mod",
		ExpiresIn:   3600,
		Scope:       []string{"moderator:manage:automod"},
	}))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserID, "111"))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserLogin, "streamerchan"))
	s.twitchConnector.SetEventSubEndpoints("", srv.URL, srv.URL+"/validate", srv.Client())
	require.NoError(t, s.twitchConnector.SetChannel("streamerchan"))

	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "expired-hold-1",
		UserID:    "222",
		UserLogin: "chatter",
		UserName:  "Chatter",
		Channel:   "streamerchan",
		Text:      "flagged text",
		Reason:    "AutoMod: sexwords (Lvl 1)",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})
	require.Len(t, s.HeldMessages(), 1)

	err = s.ResolveHeldMessage(context.Background(), "expired-hold-1", "ALLOW")
	require.Error(t, err)
	require.True(t, errors.Is(err, twitch.ErrAutoModMessageNotFound))
	require.Empty(t, s.HeldMessages(), "stale expired hold must be removed from queue after 404")

	res, qErr := mgr.Query(context.Background(), eventlog.QueryFilter{Limit: 10})
	require.NoError(t, qErr)
	require.Len(t, res.Entries, 1)
	require.Equal(t, eventlog.OutcomeDroppedModeration, res.Entries[0].Outcome)
	require.Equal(t, "AutoMod Expired / Already Resolved", res.Entries[0].OutcomeDetail)
}

func TestResolveHeldMessageLate404DoesNotOverwriteApprovedOutcome(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/validate":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"user_id": "111", "login": "streamerchan"})
		case "/moderation/automod/message":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"Not Found","status":404,"message":"msg_id was not found"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	secStore := secrets.NewMemoryStore()
	s := NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()

	tmpDB := filepath.Join(t.TempDir(), "automod_late_404.db")
	backend, err := eventlog.NewSQLiteBackend(tmpDB)
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{ChatRetentionDays: 30, EventRetentionDays: 90}, backend)
	s.SetEventLogger(mgr)

	require.NoError(t, s.twitchOAuth.SaveTokens(&twitch.TokenResponse{
		AccessToken: "tok-mod",
		ExpiresIn:   3600,
		Scope:       []string{"moderator:manage:automod"},
	}))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserID, "111"))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserLogin, "streamerchan"))
	s.twitchConnector.SetEventSubEndpoints("", srv.URL, srv.URL+"/validate", srv.Client())
	require.NoError(t, s.twitchConnector.SetChannel("streamerchan"))

	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "already-approved-1",
		UserID:    "222",
		UserLogin: "chatter",
		UserName:  "Chatter",
		Channel:   "streamerchan",
		Text:      "flagged text",
		Reason:    "AutoMod: sexwords (Lvl 1)",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})

	// Another moderator (or EventSub) approves the hold before this window's call settles with 404.
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "already-approved-1",
		UserID:    "222",
		UserLogin: "chatter",
		UserName:  "Chatter",
		Channel:   "streamerchan",
		Text:      "flagged text",
		Status:    "APPROVED",
		HeldAt:    time.Now().UTC(),
	})
	require.Empty(t, s.HeldMessages())

	err = s.ResolveHeldMessage(context.Background(), "already-approved-1", "ALLOW")
	require.Error(t, err)
	require.True(t, errors.Is(err, twitch.ErrAutoModMessageNotFound))

	res, qErr := mgr.Query(context.Background(), eventlog.QueryFilter{Limit: 10})
	require.NoError(t, qErr)
	var heldEntry *eventlog.Entry
	for i := range res.Entries {
		if res.Entries[i].ID == "held-already-approved-1" {
			heldEntry = &res.Entries[i]
			break
		}
	}
	require.NotNil(t, heldEntry)
	require.Equal(t, "AutoMod Approved", heldEntry.OutcomeDetail, "late 404 must not overwrite confirmed approval outcome")
}

func TestAutoModHoldAndModerationNeverLeakToChatOverlay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	cfg.Logging.LiveLogs = []config.LiveLogPreset{
		{
			ID:          "default-latest-session",
			Name:        "All",
			SessionMode: "latest",
			EventType:   "All Types",
			Outcome:     "All Statuses",
		},
		{
			ID:          "mod-preset",
			Name:        "Moderation Only",
			SessionMode: "all",
			EventType:   "Moderation",
			Outcome:     "Moderation Actions",
		},
	}
	cfg.WebSocket.ChatOverlayPresetID = "default-latest-session"

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = s.Close() }()

	tmpDB := filepath.Join(t.TempDir(), "overlay_mod.db")
	backend, err := eventlog.NewSQLiteBackend(tmpDB)
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	s.SetEventLogger(mgr)

	var streamed []ws.OverlayStreamEvent
	unsub := s.SubscribeOverlayChat("", func(ev ws.OverlayStreamEvent) {
		streamed = append(streamed, ev)
	})
	defer unsub()

	// 1. AutoMod hold (PENDING) must not stream to overlay or appear in snapshot
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-deny-1",
		UserID:    "222",
		UserLogin: "aussie",
		UserName:  "Aussie",
		Channel:   "streamerchan",
		Text:      "held naughty text",
		Reason:    "AutoMod: profanity",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})
	for _, ev := range streamed {
		if ev.Kind == "append" {
			t.Fatalf("held AutoMod message leaked to overlay SSE: %+v", ev.Entry)
		}
	}
	snap, err := s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	require.Empty(t, snap.Entries)

	// 2. Denying the held message still keeps it out of overlay snapshot and never appends
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-deny-1",
		UserID:    "222",
		UserLogin: "aussie",
		UserName:  "Aussie",
		Channel:   "streamerchan",
		Text:      "held naughty text",
		Status:    "DENIED",
		HeldAt:    time.Now().UTC(),
	})
	for _, ev := range streamed {
		if ev.Kind == "append" {
			t.Fatalf("denied AutoMod message leaked to overlay SSE: %+v", ev.Entry)
		}
	}
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	require.Empty(t, snap.Entries)

	// 3. Approving a held message dispatches exactly one normal chat event
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-allow-1",
		UserID:    "223",
		UserLogin: "friendly",
		UserName:  "Friendly",
		Channel:   "streamerchan",
		Text:      "approved text",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-allow-1",
		UserID:    "223",
		UserLogin: "friendly",
		UserName:  "Friendly",
		Channel:   "streamerchan",
		Text:      "approved text",
		Status:    "APPROVED",
		HeldAt:    time.Now().UTC(),
	})
	var approvedAppends int
	for _, ev := range streamed {
		if ev.Kind == "append" && ev.Entry != nil {
			approvedAppends++
			require.Equal(t, "hold-allow-1", ev.Entry.ID)
		}
	}
	require.Equal(t, 1, approvedAppends)
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	require.Len(t, snap.Entries, 1)
	require.Equal(t, "hold-allow-1", snap.Entries[0].ID)

	// 4. Deleting that message marks it dropped_moderation and excludes it from overlay snapshots
	s.DispatchModeration(&chat.ModerationEvent{
		Platform:        "twitch",
		Channel:         "streamerchan",
		Action:          chat.ModActionDeleteMessage,
		TargetMessageID: "hold-allow-1",
	})
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	require.Empty(t, snap.Entries, "deleted message must not reappear on overlay reload")

	// 5. Out-of-order delete arriving BEFORE AutoMod APPROVED must prevent the message from appearing
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-race-1",
		UserID:    "224",
		UserLogin: "racer",
		UserName:  "Racer",
		Channel:   "streamerchan",
		Text:      "raced text",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})
	s.DispatchModeration(&chat.ModerationEvent{
		Platform:        "twitch",
		Channel:         "streamerchan",
		Action:          chat.ModActionDeleteMessage,
		TargetMessageID: "hold-race-1",
	})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-race-1",
		UserID:    "224",
		UserLogin: "racer",
		UserName:  "Racer",
		Channel:   "streamerchan",
		Text:      "raced text",
		Status:    "APPROVED",
		HeldAt:    time.Now().UTC(),
	})
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	require.Empty(t, snap.Entries, "late approval after delete_message must not appear in overlay")

	// 6. Ban and ClearChat purge chat messages (via session/time floor) while preserving desktop log rows
	sess1, err := mgr.StartSession(ctx, time.Now().UTC().Add(-time.Hour), "twitch", "streamerchan")
	require.NoError(t, err)
	sess2, err := mgr.StartSession(ctx, time.Now().UTC(), "twitch", "streamerchan")
	require.NoError(t, err)
	require.NoError(t, mgr.Append(ctx, &eventlog.Entry{
		ID:            "old-sess-msg",
		SessionID:     sess1.ID,
		CreatedAt:     time.Now().UTC().Add(-30 * time.Minute),
		Platform:      "twitch",
		Kind:          "message",
		UserID:        "500",
		UserName:      "olduser",
		RawText:       "historical msg",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}))
	require.NoError(t, mgr.Append(ctx, &eventlog.Entry{
		ID:            "cur-sess-msg",
		SessionID:     sess2.ID,
		CreatedAt:     time.Now().UTC(),
		Platform:      "twitch",
		Kind:          "message",
		UserID:        "500",
		UserName:      "olduser",
		RawText:       "current msg",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}))
	// ModerateTimeoutUser on an entry from sess1 scopes persistence to entry.SessionID (sess1), leaving sess2 untouched
	require.NoError(t, s.ModerateTimeoutUser(ctx, eventlog.Entry{
		ID:        "old-sess-msg",
		SessionID: sess1.ID,
		Platform:  "twitch",
		UserID:    "500",
		UserName:  "olduser",
	}, 300, "timeout"))
	s1After, err := mgr.Query(ctx, eventlog.QueryFilter{SessionID: sess1.ID, ExcludeModerated: true, Limit: 10})
	require.NoError(t, err)
	require.Empty(t, s1After.Entries)
	s2After, err := mgr.Query(ctx, eventlog.QueryFilter{SessionID: sess2.ID, ExcludeModerated: true, Limit: 10})
	require.NoError(t, err)
	require.Len(t, s2After.Entries, 1)
	require.Equal(t, "cur-sess-msg", s2After.Entries[0].ID)

	// EventSub ban with distinct numeric TargetUserID vs numeric username collision routed through DispatchModeration
	require.NoError(t, mgr.Append(ctx, &eventlog.Entry{
		ID:            "evsub-troll",
		SessionID:     sess2.ID,
		CreatedAt:     time.Now().UTC(),
		Platform:      "twitch",
		Kind:          "message",
		UserID:        "200",
		UserName:      "troll_login",
		RawText:       "ban me",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}))
	require.NoError(t, mgr.Append(ctx, &eventlog.Entry{
		ID:            "evsub-innocent-numname",
		SessionID:     sess2.ID,
		CreatedAt:     time.Now().UTC(),
		Platform:      "twitch",
		Kind:          "message",
		UserID:        "300",
		UserName:      "200",
		RawText:       "innocent with numeric username",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}))
	// Mark sess2 as active so DispatchModeration targets sess2 cleanly.
	s.streamMu.Lock()
	s.activeSessionID = sess2.ID
	s.streamMu.Unlock()
	evBan, parseErr := twitch.ParseEventSubModeration("channel.chat.clear_user_messages", json.RawMessage(`{"broadcaster_user_login":"streamerchan","target_user_id":"200","target_user_login":"troll_login"}`), "streamerchan")
	require.NoError(t, parseErr)
	require.NotNil(t, evBan)
	s.DispatchModeration(evBan)
	afterBan, err := mgr.Query(ctx, eventlog.QueryFilter{SessionID: sess2.ID, ExcludeModerated: true, Limit: 20})
	require.NoError(t, err)
	gotBanIDs := make(map[string]bool)
	for _, e := range afterBan.Entries {
		gotBanIDs[e.ID] = true
	}
	require.False(t, gotBanIDs["evsub-troll"], "banned numeric user_id=200 must be moderated")
	require.True(t, gotBanIDs["evsub-innocent-numname"], "innocent user_id=300 user_name=200 must survive")

	// ClearChat moderates remaining sess2 twitch messages.
	s.DispatchModeration(&chat.ModerationEvent{Platform: "twitch", Channel: "streamerchan", Action: chat.ModActionClearChat})
	afterClear, err := mgr.Query(ctx, eventlog.QueryFilter{SessionID: sess2.ID, ExcludeModerated: true, Limit: 20})
	require.NoError(t, err)
	require.Empty(t, afterClear.Entries)

	// 7. Even a preset explicitly selecting Moderation must never expose moderation/held/dropped rows in OBS Chat Overlay
	modSnap, err := s.QueryOverlayChat(ctx, "mod-preset", 25)
	require.NoError(t, err)
	require.Empty(t, modSnap.Entries)

	// 8. Desktop Live Log (without ExcludeModerated) still retains held and moderation action records
	fullRes, err := mgr.Query(ctx, eventlog.QueryFilter{Limit: 30})
	require.NoError(t, err)
	byID := make(map[string]eventlog.Entry, len(fullRes.Entries))
	for _, e := range fullRes.Entries {
		byID[e.ID] = e
	}
	require.Equal(t, eventlog.OutcomeDroppedModeration, byID["held-hold-deny-1"].Outcome)
	require.Equal(t, eventlog.OutcomeDroppedModeration, byID["hold-allow-1"].Outcome)
	require.Equal(t, eventlog.OutcomeDroppedModeration, byID["old-sess-msg"].Outcome)
}
