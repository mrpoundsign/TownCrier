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
