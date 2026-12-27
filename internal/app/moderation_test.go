package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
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

	// 9. Ring-buffer tombstones wrap cleanly past maxDeletedMessageTombstones
	for i := range maxDeletedMessageTombstones + 10 {
		s.recordDeletedMessageID("twitch", fmt.Sprintf("rb-%d", i))
	}
	require.False(t, s.isModerationBlocked("twitch", "rb-0", "", "", time.Time{}, false, false), "oldest tombstone should be evicted after wraparound")
	require.True(t, s.isModerationBlocked("twitch", fmt.Sprintf("rb-%d", maxDeletedMessageTombstones+9), "", "", time.Time{}, false, false), "newest tombstone must remain")
	require.True(t, s.isModerationBlocked("twitch", "rb-10", "", "", time.Time{}, false, false), "entry at wrap boundary must remain")

	// 10. DispatchModeration handles nil queue without panicking
	nilQSess := &Session{cfg: config.DefaultConfig()}
	nilQSess.DispatchModeration(&chat.ModerationEvent{Platform: "twitch", Action: chat.ModActionDeleteMessage, TargetMessageID: "nil-q-del"})
	nilQSess.DispatchModeration(&chat.ModerationEvent{Platform: "twitch", Action: chat.ModActionBanUser, TargetUserID: "999", TargetUserName: "nil_q_user"})
	nilQSess.DispatchModeration(&chat.ModerationEvent{Platform: "twitch", Action: chat.ModActionClearChat})
	require.True(t, nilQSess.isModerationBlocked("twitch", "nil-q-del", "", "", time.Time{}, false, false))

	// 11. SubscribeOverlayChat skips held-* LiveUpdateOutcome and strips OutcomeDetail
	var gotEvents []ws.OverlayStreamEvent
	unsubOverlay := s.SubscribeOverlayChat("", func(ev ws.OverlayStreamEvent) {
		gotEvents = append(gotEvents, ev)
	})
	defer unsubOverlay()

	require.NoError(t, mgr.Append(ctx, &eventlog.Entry{
		ID:        "held-sub-1",
		SessionID: sess2.ID,
		CreatedAt: time.Now().UTC(),
		Platform:  "twitch",
		Kind:      "message",
		UserName:  "bob",
		RawText:   "secret held",
		Outcome:   eventlog.OutcomeHeldForReview,
	}))
	require.NoError(t, mgr.UpdateOutcome(ctx, "held-sub-1", eventlog.OutcomeUpdate{
		Outcome:       eventlog.OutcomeDroppedModeration,
		OutcomeDetail: "internal automod reason",
	}))
	require.NoError(t, mgr.Append(ctx, &eventlog.Entry{
		ID:        "normal-sub-1",
		SessionID: sess2.ID,
		CreatedAt: time.Now().UTC(),
		Platform:  "twitch",
		Kind:      "message",
		UserName:  "alice",
		RawText:   "hello",
		Outcome:   eventlog.OutcomeQueued,
	}))
	require.NoError(t, mgr.UpdateOutcome(ctx, "normal-sub-1", eventlog.OutcomeUpdate{
		Outcome:       eventlog.OutcomeDroppedModeration,
		OutcomeDetail: "secret mod note",
	}))
	sawNormalOutcome := false
	for _, ev := range gotEvents {
		if ev.Kind == string(eventlog.LiveUpdateOutcome) {
			require.NotEqual(t, "held-sub-1", ev.EventID, "held-* outcome must not be forwarded to overlay SSE")
			if ev.EventID == "normal-sub-1" {
				sawNormalOutcome = true
				require.NotNil(t, ev.Update)
				require.Empty(t, ev.Update.OutcomeDetail, "OutcomeDetail must be stripped on overlay SSE")
			}
		}
	}
	require.True(t, sawNormalOutcome, "expected normal-sub-1 outcome event to be forwarded")
}

func TestModerateUserCoversNonMessageAndPreStreamEntries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = mgr.Close() }()

	sess1, err := mgr.StartSession(ctx, time.Now().UTC().Add(-time.Minute), "twitch", "streamer")
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.TTS.Enabled = false
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	s.SetEventLogger(mgr)
	require.NoError(t, s.Start())
	defer func() { _ = s.Stop() }()
	s.streamMu.Lock()
	s.activeSessionID = sess1.ID
	s.streamMu.Unlock()

	subEntry := eventlog.Entry{
		ID: "paid-sub-1", SessionID: sess1.ID, CreatedAt: time.Now().UTC(),
		Platform: "twitch", Kind: "sub", IsPaidOrEvent: true,
		UserID: "u1", UserName: "bad_subber", RawText: "bad sub msg",
		PassedFilters: true, Spoken: true, Outcome: eventlog.OutcomeSpoken,
	}
	preEntry := eventlog.Entry{
		ID: "pre-0-1", SessionID: 0, CreatedAt: time.Now().UTC().Add(-2 * time.Minute),
		Platform: "twitch", Kind: "message",
		UserID: "u2", UserName: "old_pre", RawText: "pre-stream msg",
		PassedFilters: true, Spoken: true, Outcome: eventlog.OutcomeSpoken,
	}
	activeU2 := eventlog.Entry{
		ID: "active-u2-1", SessionID: sess1.ID, CreatedAt: time.Now().UTC(),
		Platform: "twitch", Kind: "message",
		UserID: "u2", UserName: "old_pre", RawText: "active session msg",
		PassedFilters: true, Spoken: true, Outcome: eventlog.OutcomeSpoken,
	}
	for _, e := range []eventlog.Entry{subEntry, preEntry, activeU2} {
		require.NoError(t, mgr.Append(ctx, &e))
	}

	// ModerateTimeoutUser on a paid sub entry must mark the exact entry dropped_moderation.
	require.NoError(t, s.ModerateTimeoutUser(ctx, subEntry, 600, "spam"))
	require.True(t, mgr.IsModerated(ctx, "paid-sub-1"))

	// ModerateBanUser on a session_id=0 entry must mark that exact entry dropped_moderation
	// without retargeting the unrelated active session.
	require.NoError(t, s.ModerateBanUser(ctx, preEntry, "ban"))
	require.True(t, mgr.IsModerated(ctx, "pre-0-1"))
	require.False(t, mgr.IsModerated(ctx, "active-u2-1"), "session_id=0 ban must not retarget active session")
}

func TestDispatchEventDeletionTOCTOUAndDurableHoldApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(enteredCh)
		<-releaseCh
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"translatedText": "Hello world translated"})
	}))
	defer ts.Close()
	defer release()

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = mgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.TTS.Enabled = false
	cfg.Translation.Enabled = true
	cfg.Translation.Provider = config.TranslationProviderLibreTranslate
	cfg.Translation.TargetLang = "en"
	cfg.Translation.MinConfidence = 0.3
	cfg.Translation.EndpointURL = ts.URL

	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	s.SetEventLogger(mgr)
	trSvc := translate.NewService()
	trSvc.SetHTTPClient(ts.Client())
	s.SetTranslator(trSvc)
	require.NoError(t, s.Start())
	defer func() { _ = s.Stop() }()

	// 1. Delete arrives while DispatchEvent is blocked in slow translation I/O.
	dispDone := make(chan error, 1)
	go func() {
		dispDone <- s.DispatchEvent(&chat.Event{
			ID:        "toctou-1",
			Platform:  "twitch",
			Channel:   "streamer",
			Kind:      chat.EventKindMessage,
			Timestamp: time.Now().UTC(),
			UserID:    "501",
			UserName:  "alice",
			Text:      "Hola amigos, este directo está increíble hoy!",
		})
	}()
	select {
	case <-enteredCh:
	case <-time.After(45 * time.Second):
		t.Fatal("timed out waiting for translation request")
	}
	s.DispatchModeration(&chat.ModerationEvent{
		Platform:        "twitch",
		Channel:         "streamer",
		Action:          chat.ModActionDeleteMessage,
		TargetMessageID: "toctou-1",
	})
	release()
	require.NoError(t, <-dispDone)

	snap, err := s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	for _, e := range snap.Entries {
		require.NotEqual(t, "toctou-1", e.ID, "TOCTOU deleted message must not appear in overlay")
	}

	// 2. Delete-before-approve survives > maxDeletedMessageTombstones unrelated deletions via durable held-<id>.
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "durable-hold-1", Channel: "streamer", UserID: "601", UserLogin: "bob", UserName: "Bob",
		Text: "held text", Status: "PENDING", HeldAt: time.Now().UTC(),
	})
	s.DispatchModeration(&chat.ModerationEvent{Platform: "twitch", Channel: "streamer", Action: chat.ModActionDeleteMessage, TargetMessageID: "durable-hold-1"})
	for i := range maxDeletedMessageTombstones + 10 {
		s.recordDeletedMessageID("twitch", fmt.Sprintf("flood-%d", i))
	}
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "durable-hold-1", Channel: "streamer", UserID: "601", UserLogin: "bob", UserName: "Bob",
		Text: "held text", Status: "APPROVED", HeldAt: time.Now().UTC(),
	})
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	for _, e := range snap.Entries {
		require.NotEqual(t, "durable-hold-1", e.ID, "durably deleted hold must not resurrect after tombstone eviction")
	}

	// 3. Ban-before-approve blocks late AutoMod APPROVED for the banned user.
	heldAt := time.Now().UTC().Add(-time.Second)
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "ban-hold-1", Channel: "streamer", UserID: "701", UserLogin: "trollban", UserName: "TrollBan",
		Text: "bad held", Status: "PENDING", HeldAt: heldAt,
	})
	s.DispatchModeration(&chat.ModerationEvent{Platform: "twitch", Channel: "streamer", Action: chat.ModActionBanUser, TargetUserID: "701", TargetUserName: "trollban", Timestamp: time.Now().UTC()})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "ban-hold-1", Channel: "streamer", UserID: "701", UserLogin: "trollban", UserName: "TrollBan",
		Text: "bad held", Status: "APPROVED", HeldAt: heldAt,
	})
	require.True(t, mgr.IsModerated(ctx, "held-ban-hold-1"), "ban must terminate pending held row")
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	for _, e := range snap.Entries {
		require.NotEqual(t, "ban-hold-1", e.ID, "banned user's held message must not resurrect on late approval")
	}

	// 4. Name-only ban blocks both a late DispatchEvent carrying UserID and a pending AutoMod hold.
	nameOnlyHeldAt := time.Now().UTC().Add(-time.Second)
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "nameonly-hold-1", Channel: "streamer", UserID: "901", UserLogin: "nameonly", UserName: "NameOnly",
		Text: "held nameonly", Status: "PENDING", HeldAt: nameOnlyHeldAt,
	})
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionBanUser,
		TargetUserID: "", TargetUserName: "nameonly", Timestamp: time.Now().UTC(),
	})
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID: "nameonly-late-1", Platform: "twitch", Channel: "streamer", Kind: chat.EventKindMessage,
		Timestamp: nameOnlyHeldAt, UserID: "901", UserName: "nameonly", Text: "should drop",
	}))
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "nameonly-hold-1", Channel: "streamer", UserID: "901", UserLogin: "nameonly", UserName: "NameOnly",
		Text: "held nameonly", Status: "APPROVED", HeldAt: nameOnlyHeldAt,
	})
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	for _, e := range snap.Entries {
		require.NotEqual(t, "nameonly-late-1", e.ID, "name-only ban must block late event with UserID")
		require.NotEqual(t, "nameonly-hold-1", e.ID, "name-only ban must block held approval with UserID")
	}

	// 5. Future clear_chat timestamp is clamped to now so a subsequent message is NOT dropped,
	// while an earlier message IS dropped and logged as dropped_moderation for the desktop Live Log.
	clearRef := time.Now().UTC()
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "kick", Channel: "streamer", Action: chat.ModActionClearChat,
		Timestamp: clearRef.Add(time.Minute),
	})
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID: "kick-past-1", Platform: "kick", Channel: "streamer",
		Timestamp: clearRef.Add(-2 * time.Second), UserID: "902", UserName: "kickuser", Text: "should drop at entry",
	}))
	require.NoError(t, s.DispatchEvent(&chat.Event{
		ID: "kick-after-1", Platform: "kick", Channel: "streamer",
		Timestamp: time.Now().UTC().Add(time.Second), UserID: "902", UserName: "kickuser", Text: "should survive clamped clear",
	}))
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	sawKickAfter := false
	for _, e := range snap.Entries {
		require.NotEqual(t, "kick-past-1", e.ID, "pre-clear event must drop at entry")
		if e.ID == "kick-after-1" {
			sawKickAfter = true
		}
	}
	require.True(t, sawKickAfter, "post-clear event must survive when future clear timestamp is clamped to now")
	require.True(t, mgr.IsModerated(ctx, "kick-past-1"), "entry-time dropped event must be audited in desktop Live Log")

	// 5b. nameOnly cutoff must NOT latch across a later ID-qualified ban for the same username.
	t1 := time.Now().UTC().Add(-2 * time.Second)
	t2 := time.Now().UTC().Add(-500 * time.Millisecond)
	s.recordBannedUserCutoff("twitch", "", "latchname", t1)
	s.recordBannedUserCutoff("twitch", "200", "latchname", t2)
	innocent := &chat.Event{
		ID: "innocent-latch-1", Platform: "twitch", Kind: chat.EventKindMessage,
		Timestamp: t1.Add(500 * time.Millisecond), UserID: "300", UserName: "latchname",
	}
	require.False(t, s.isEventModerated(innocent), "later ID-scoped ban must not extend name-only wildcard cutoff")
	realBanned := &chat.Event{
		ID: "real-latch-1", Platform: "twitch", Kind: chat.EventKindMessage,
		Timestamp: t1.Add(500 * time.Millisecond), UserID: "200", UserName: "latchname",
	}
	require.True(t, s.isEventModerated(realBanned), "ID-scoped ban must still block matching user_id")

	// Future HeldAt on PENDING hold is clamped to now so an immediate ban terminates it.
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "future-heldat-1", Channel: "streamer", UserID: "904", UserLogin: "zeroheld", UserName: "ZeroHeld",
		Text: "future heldat", Status: "PENDING", HeldAt: time.Now().UTC().Add(10 * time.Minute),
	})
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionBanUser,
		TargetUserID: "904", TargetUserName: "zeroheld", Timestamp: time.Now().UTC(),
	})
	require.True(t, mgr.IsModerated(ctx, "held-future-heldat-1"), "future HeldAt on PENDING hold must be clamped to now and terminated by ban")
	require.True(t, s.isModerationBlocked("twitch", "future-heldat-1", "", "", time.Time{}, false, false), "terminated hold must be tombstoned so stale ALLOW skips Helix")

	// 5c. HandleAutoModHold(APPROVED) with zero HeldAt or newer HeldAt after a ban stays blocked.
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionBanUser,
		TargetUserID: "904", TargetUserName: "zeroheld", Timestamp: time.Now().UTC(),
	})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "zero-heldat-1", Channel: "streamer", UserID: "904", UserLogin: "zeroheld", UserName: "ZeroHeld",
		Text: "missing heldat", Status: "APPROVED",
	})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "newer-heldat-1", Channel: "streamer", UserID: "904", UserLogin: "zeroheld", UserName: "ZeroHeld",
		Text: "held earlier", Status: "PENDING", HeldAt: time.Now().UTC().Add(-5 * time.Second),
	})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "newer-heldat-1", Channel: "streamer", UserID: "904", UserLogin: "zeroheld", UserName: "ZeroHeld",
		Text: "held earlier", Status: "APPROVED", HeldAt: time.Now().UTC().Add(5 * time.Second),
	})
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	for _, e := range snap.Entries {
		require.NotEqual(t, "zero-heldat-1", e.ID, "zero HeldAt approval after ban must fail closed")
		require.NotEqual(t, "newer-heldat-1", e.ID, "newer approval HeldAt must not bypass earlier pending HeldAt")
	}

	// 6. ResolveHeldMessage(ALLOW) on an already-deleted hold (removed == nil) must NOT overwrite "Deleted by moderator",
	// and late HandleAutoModHold(DENIED) must NOT overwrite "Deleted by moderator" either.
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "del-before-resolve-1", Channel: "streamer", UserID: "903", UserLogin: "bob3", UserName: "Bob3",
		Text: "held then deleted", Status: "PENDING", HeldAt: time.Now().UTC(),
	})
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionDeleteMessage, TargetMessageID: "del-before-resolve-1",
	})
	require.NoError(t, s.ResolveHeldMessage(ctx, "del-before-resolve-1", "ALLOW"))
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "del-before-resolve-1", Channel: "streamer", UserID: "903", UserLogin: "bob3", UserName: "Bob3",
		Text: "held then deleted", Status: "DENIED", HeldAt: time.Now().UTC(),
	})
	fullRes, err := mgr.Query(ctx, eventlog.QueryFilter{Limit: 80})
	require.NoError(t, err)
	foundDelHold := false
	for _, e := range fullRes.Entries {
		if e.ID == "held-del-before-resolve-1" {
			foundDelHold = true
			require.Equal(t, eventlog.OutcomeDroppedModeration, e.Outcome)
			require.Equal(t, "Deleted by moderator", e.OutcomeDetail, "late ALLOW/DENY must not overwrite Deleted by moderator")
		}
	}
	require.True(t, foundDelHold)

	// 6b. recordEventLogChecked covers the TTS-disabled post-5c TOCTOU window.
	ttsOffEv := &chat.Event{
		ID: "tts-off-toctou-1", Platform: "twitch", Channel: "streamer", Kind: chat.EventKindMessage,
		Timestamp: time.Now().UTC(), UserID: "905", UserName: "carol", Text: "in-flight",
	}
	s.recordDeletedMessageID("twitch", ttsOffEv.ID)
	okAppend := s.recordEventLogChecked(ttsOffEv, s.buildLogEntry(ttsOffEv, ttsOffEv.Text, nil, ttsOffEv.Text, "", 0, true, eventlog.OutcomeTTSDisabled, "TTS disabled in settings"))
	require.False(t, okAppend)
	require.True(t, mgr.IsModerated(ctx, ttsOffEv.ID))

	// 7. Persistence error propagates to ModerateTimeoutUser / ModerateBanUser on non-SQLite backend.
	nonSQLMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, nonSQLiteAppSink{})
	defer func() { _ = nonSQLMgr.Close() }()
	s.SetEventLogger(nonSQLMgr)
	err = s.ModerateTimeoutUser(ctx, eventlog.Entry{ID: "e1", Platform: "twitch", UserID: "801", UserName: "x"}, 60, "test")
	require.ErrorIs(t, err, eventlog.ErrBulkModerationUnsupported)
	err = s.ModerateBanUser(ctx, eventlog.Entry{ID: "e2", Platform: "twitch", UserID: "802", UserName: "y"}, "test")
	require.ErrorIs(t, err, eventlog.ErrBulkModerationUnsupported)
}

type nonSQLiteAppSink struct{ eventlog.BaseSink }

func (nonSQLiteAppSink) Name() string                                        { return "noop" }
func (nonSQLiteAppSink) Append(context.Context, *eventlog.Entry) error       { return nil }

func TestResolveHeldMessageAllowSkipsHelixWhenAlreadyModerated(t *testing.T) {
	t.Parallel()
	var helixCalls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/validate":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"user_id": "111", "login": "streamerchan"})
		case "/moderation/automod/message":
			mu.Lock()
			helixCalls++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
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

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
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
		MessageID: "pre-helix-del-1", Channel: "streamerchan", UserID: "777", UserLogin: "spammer", UserName: "Spammer",
		Text: "bad", Status: "PENDING", HeldAt: time.Now().UTC(),
	})
	s.recordDeletedMessageID("twitch", "pre-helix-del-1")
	require.NoError(t, s.ResolveHeldMessage(context.Background(), "pre-helix-del-1", "ALLOW"))

	// Banning a user terminates their pending hold and tombstones its ID so a subsequent
	// stale ResolveHeldMessage(ALLOW) skips Twitch Helix even though the hold is no longer in memory.
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "pre-helix-ban-1", Channel: "streamerchan", UserID: "778", UserLogin: "bannedheld", UserName: "BannedHeld",
		Text: "bad banned", Status: "PENDING", HeldAt: time.Now().UTC(),
	})
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamerchan", Action: chat.ModActionBanUser,
		TargetUserID: "778", TargetUserName: "bannedheld", Timestamp: time.Now().UTC(),
	})
	require.NoError(t, s.ResolveHeldMessage(context.Background(), "pre-helix-ban-1", "ALLOW"))

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 0, helixCalls, "ALLOW on an already-moderated held message must not call Twitch Helix")
}

func TestDelayedPostStreamModerationPurgesJustEndedSessionOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = mgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.TTS.Enabled = false
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	s.SetEventLogger(mgr)
	require.NoError(t, s.Start())
	defer func() { _ = s.Stop() }()

	priorSess, err := mgr.StartSession(ctx, time.Now().UTC().Add(-2*time.Hour), "twitch", "streamer")
	require.NoError(t, err)
	endedSess, err := mgr.StartSession(ctx, time.Now().UTC().Add(-10*time.Minute), "twitch", "streamer")
	require.NoError(t, err)
	require.NoError(t, mgr.EndSession(ctx, priorSess.ID, time.Now().UTC().Add(-time.Hour)))

	s.streamMu.Lock()
	s.activeSessionID = endedSess.ID
	s.streamMu.Unlock()

	now := time.Now().UTC()
	for _, e := range []eventlog.Entry{
		{ID: "prior-u1", SessionID: priorSess.ID, CreatedAt: now.Add(-90 * time.Minute), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "troll", RawText: "old", Outcome: eventlog.OutcomeSpoken},
		{ID: "ended-u1", SessionID: endedSess.ID, CreatedAt: now.Add(-time.Minute), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "troll", RawText: "ban me", Outcome: eventlog.OutcomeSpoken},
		{ID: "ended-u2", SessionID: endedSess.ID, CreatedAt: now.Add(-30 * time.Second), Platform: "twitch", Kind: "message", UserID: "u2", UserName: "innocent", RawText: "clear me", Outcome: eventlog.OutcomeSpoken},
	} {
		require.NoError(t, mgr.Append(ctx, &e))
	}

	// End session; delayed ban_user and clear_chat arrive afterwards.
	s.endActiveStreamSession()
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionBanUser,
		TargetUserID: "u1", TargetUserName: "troll", Timestamp: time.Now().UTC(),
	})
	require.True(t, mgr.IsModerated(ctx, "ended-u1"), "delayed ban after stream end must purge just-ended session")
	require.False(t, mgr.IsModerated(ctx, "ended-u2"))
	require.False(t, mgr.IsModerated(ctx, "prior-u1"), "prior session from before this run must stay untouched")

	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionClearChat,
		Timestamp: time.Now().UTC(),
	})
	require.True(t, mgr.IsModerated(ctx, "ended-u2"), "delayed clear_chat after stream end must purge just-ended session")
	require.False(t, mgr.IsModerated(ctx, "prior-u1"), "prior session from before this run must stay untouched")
}

func TestDispatchModerationPreservesTwitchLoginForStreamerBot(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	require.NoError(t, s.Start())
	defer func() { _ = s.Stop() }()

	sb := streamerbot.NewWSServer(sessionSBBackend{s: s})
	sb.SetSharedEnabled(true)
	s.sbServer = sb
	ts := httptest.NewServer(sb.HTTPHandler())
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	conn, err := websocket.Dial(wsURL, "", "http://127.0.0.1")
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	var hello map[string]any
	var raw string
	require.NoError(t, websocket.Message.Receive(conn, &raw))
	require.NoError(t, json.Unmarshal([]byte(raw), &hello))

	subReq := `{"request":"Subscribe","id":"sub-1","events":{"Twitch":["ChatMessageDeleted","UserBanned"]}}`
	require.NoError(t, websocket.Message.Send(conn, subReq))
	require.NoError(t, websocket.Message.Receive(conn, &raw))

	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionBanUser,
		TargetUserID: "98765", TargetUserName: "troll_login", Timestamp: time.Now().UTC(),
	})

	require.NoError(t, websocket.Message.Receive(conn, &raw))
	var ev map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &ev))
	data, ok := ev["data"].(map[string]any)
	require.True(t, ok, "expected event data map in %s", raw)
	require.Equal(t, "troll_login", data["userId"], "external Streamer.bot payload must preserve Twitch login in userId")
}

func TestDispatchEventPostEnqueueModerationCancelsSpeech(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = mgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.TTS.Enabled = true
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	s.SetEventLogger(mgr)
	require.NoError(t, s.Start())
	defer func() { _ = s.Stop() }()
	s.queue.Pause()

	for i := range 20 {
		msgID := fmt.Sprintf("race-enq-%d", i)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = s.DispatchEvent(&chat.Event{
				ID: msgID, Platform: "twitch", Channel: "streamer", Kind: chat.EventKindMessage,
				Timestamp: time.Now().UTC(), UserID: "400", UserName: "racer", Text: "hello world",
			})
		}()
		s.DispatchModeration(&chat.ModerationEvent{
			Platform: "twitch", Channel: "streamer", Action: chat.ModActionDeleteMessage,
			TargetMessageID: msgID, Timestamp: time.Now().UTC(),
		})
		<-done
	}
	require.Equal(t, 0, s.queue.Depth(), "no concurrently deleted message may remain in the TTS queue")
	require.True(t, mgr.IsModerated(ctx, "race-enq-0"))
}

func TestZeroHeldAtApprovalAfterClearChatIsAllowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = mgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.TTS.Enabled = false
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	s.SetEventLogger(mgr)
	require.NoError(t, s.Start())
	defer func() { _ = s.Stop() }()

	// Earlier process-lifetime clear_chat must NOT block an unrelated later approval lacking HeldAt.
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionClearChat,
		Timestamp: time.Now().UTC().Add(-time.Second),
	})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "zero-after-clear-1", Channel: "streamer", UserID: "500", UserLogin: "cleanuser", UserName: "CleanUser",
		Text: "clean approved msg", Status: "APPROVED",
	})
	snap, err := s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	foundClean := false
	for _, e := range snap.Entries {
		if e.ID == "zero-after-clear-1" {
			foundClean = true
		}
	}
	require.True(t, foundClean, "zero HeldAt approval must not be blocked by an earlier platform clear_chat")

	// Zero HeldAt approval for a banned user must still fail closed.
	s.DispatchModeration(&chat.ModerationEvent{
		Platform: "twitch", Channel: "streamer", Action: chat.ModActionBanUser,
		TargetUserID: "501", TargetUserName: "banneduser", Timestamp: time.Now().UTC(),
	})
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "zero-after-ban-1", Channel: "streamer", UserID: "501", UserLogin: "banneduser", UserName: "BannedUser",
		Text: "should stay blocked", Status: "APPROVED",
	})
	// Non-PENDING APPROVED with removed==nil and a future HeldAt after a ban treats HeldAt as unknown and stays blocked.
	s.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "future-nonpending-after-ban-1", Channel: "streamer", UserID: "501", UserLogin: "banneduser", UserName: "BannedUser",
		Text: "future non-pending", Status: "APPROVED", HeldAt: time.Now().UTC().Add(10 * time.Minute),
	})
	snap, err = s.QueryOverlayChat(ctx, "", 25)
	require.NoError(t, err)
	for _, e := range snap.Entries {
		require.NotEqual(t, "zero-after-ban-1", e.ID, "zero HeldAt approval for banned user must still fail closed")
		require.NotEqual(t, "future-nonpending-after-ban-1", e.ID, "future HeldAt on non-PENDING approval must fail closed against user ban")
	}
}

func TestRecordEventLogCheckedPreventsFlashAndSanitizedBypass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	require.NoError(t, err)
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = mgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.TTS.Enabled = false
	cfg.Logging.LiveLogs = append(cfg.Logging.LiveLogs, config.LiveLogPreset{
		ID:          "all-preset",
		Name:        "All",
		SessionMode: "all",
		Platform:    "all",
		EventType:   "all",
		Outcome:     string(eventlog.FilterOutcomeAll),
	})
	s := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	s.SetEventLogger(mgr)
	require.NoError(t, s.Start())
	defer func() { _ = s.Stop() }()

	var appended []ws.OverlayStreamEvent
	unsub := s.SubscribeOverlayChat("all-preset", func(ev ws.OverlayStreamEvent) {
		if ev.Kind == string(eventlog.LiveUpdateAppend) {
			appended = append(appended, ev)
		}
	})
	defer unsub()

	ev := &chat.Event{
		ID: "sanitized-mod-1", Platform: "twitch", Channel: "streamer", Kind: chat.EventKindMessage,
		Timestamp: time.Now().UTC(), UserID: "601", UserName: "alice", Text: "filtered",
	}
	s.recordDeletedMessageID("twitch", ev.ID)
	ok := s.recordEventLogChecked(ev, s.buildLogEntry(ev, ev.Text, nil, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Sanitized to empty text"))
	require.False(t, ok, "already-moderated event must return false from recordEventLogChecked")
	require.Empty(t, appended, "pre-append moderation check must prevent any live overlay append flash")
	require.True(t, mgr.IsModerated(ctx, ev.ID), "sanitized drop after moderation must persist as dropped_moderation")

	snap, err := s.QueryOverlayChat(ctx, "all-preset", 25)
	require.NoError(t, err)
	for _, e := range snap.Entries {
		require.NotEqual(t, ev.ID, e.ID, "dropped_moderation row must never appear even in an All-outcomes overlay preset")
	}
}
