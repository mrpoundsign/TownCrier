package kick

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestKickSendChatMessage(t *testing.T) {
	t.Parallel()
	var gotReq kickSendChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/chat", r.URL.Path)
		require.Equal(t, "Bearer kick-tok", r.Header.Get("Authorization"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&gotReq))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("kick-cid", "kick-sec", store)
	oauth.SetEndpoints(srv.URL+"/oauth/authorize", srv.URL+"/oauth/token", srv.URL)
	require.NoError(t, oauth.SaveToken(&TokenData{
		AccessToken:       "kick-tok",
		BroadcasterUserID: 7788,
		ExpiresAt:         time.Now().Add(time.Hour),
	}))

	conn := NewConnector(nil, nil, nil)
	conn.SetPublicAPIBaseURL(srv.URL)
	conn.mu.Lock()
	conn.httpClient = srv.Client()
	conn.mu.Unlock()
	conn.SetOAuthManager(oauth)

	require.NoError(t, conn.SendChatMessage(context.Background(), "Hello Kick!", "msg-9"))
	require.Equal(t, int64(7788), gotReq.BroadcasterUserID)
	require.Equal(t, "Hello Kick!", gotReq.Content)
	require.Equal(t, "msg-9", gotReq.ReplyToMessageID)
}

func TestKickListCustomRewards(t *testing.T) {
	t.Parallel()
	statusCode := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/channels/rewards", r.URL.Path)
		w.WriteHeader(statusCode)
		if statusCode == http.StatusOK {
			_, _ = w.Write([]byte(`{"data":[{"id":123,"title":"Drink Water","cost":250,"prompt":"Stay hydrated","is_enabled":true}]}`))
		}
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("kick-cid", "kick-sec", store)
	oauth.SetEndpoints(srv.URL+"/oauth/authorize", srv.URL+"/oauth/token", srv.URL)
	require.NoError(t, oauth.SaveToken(&TokenData{
		AccessToken:       "kick-tok",
		BroadcasterUserID: 7788,
		ExpiresAt:         time.Now().Add(time.Hour),
	}))

	conn := NewConnector(nil, nil, nil)
	conn.SetPublicAPIBaseURL(srv.URL)
	conn.mu.Lock()
	conn.httpClient = srv.Client()
	conn.mu.Unlock()
	conn.SetOAuthManager(oauth)

	rewards, err := conn.ListCustomRewards(context.Background())
	require.NoError(t, err)
	require.Len(t, rewards, 1)
	require.Equal(t, "123", rewards[0].ID)
	require.Equal(t, "Drink Water", rewards[0].Title)
	require.Equal(t, 250, rewards[0].Cost)

	// 404 returns empty slice gracefully
	statusCode = http.StatusNotFound
	rewards, err = conn.ListCustomRewards(t.Context())
	require.NoError(t, err)
	require.Empty(t, rewards)
}

func TestKickChannelActionsLookupAndScopes(t *testing.T) {
	t.Parallel()
	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("kick-cid", "kick-sec", store)
	require.NoError(t, oauth.SaveToken(&TokenData{
		AccessToken:       "kick-tok",
		BroadcasterUserID: 7788,
		Scope:             "user:read channel:read chat:write",
		ExpiresAt:         time.Now().Add(time.Hour),
	}))
	require.True(t, oauth.HasScope("chat:write"))
	require.False(t, oauth.HasScope("channel:write"))
	require.Equal(t, []string{"channel:write"}, oauth.MissingScopes(RequiredScopesForAction("update_channel_info")))
	require.Equal(t, []string{"channel:rewards:write"}, oauth.MissingScopes(RequiredScopesForAction("toggle_reward")))
	require.Equal(t, []string{"ads:write"}, oauth.MissingScopes(RequiredScopesForAction("ad_break")))

	var patchChannel map[string]any
	var patchReward map[string]any
	var postAdBreak map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/channels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"broadcaster_user_id": 9901,
						"slug":                "friendkick",
						"stream_title":        "Chill Coding",
						"category":            map[string]any{"id": 42, "name": "Software Development"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"id": 42, "name": "Software Development"}},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/channels":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&patchChannel))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/channels/rewards":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"id": 123, "title": "Hydrate", "cost": 250, "is_enabled": true}},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/channels/rewards/123":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&patchReward))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/ads/ad-break":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&postAdBreak))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "kick-tok-2",
				"refresh_token": "kick-ref-2",
				"expires_in":    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oauth.SetEndpoints(srv.URL+"/oauth/authorize", srv.URL+"/oauth/token", srv.URL)
	oauth.SetHTTPClient(srv.Client())
	conn := NewConnector(nil, nil, nil)
	conn.SetPublicAPIBaseURL(srv.URL)
	conn.mu.Lock()
	conn.httpClient = srv.Client()
	conn.mu.Unlock()
	conn.SetOAuthManager(oauth)

	ctx := t.Context()
	info, found, err := conn.LookupChannel(ctx, "@FriendKick")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, int64(9901), info.BroadcasterUserID)
	require.Equal(t, "Chill Coding", info.StreamTitle)
	require.Equal(t, "Software Development", info.Category)

	catID, err := conn.ResolveCategoryID(ctx, "Software Development")
	require.NoError(t, err)
	require.Equal(t, 42, catID)

	require.NoError(t, conn.UpdateChannelInfo(ctx, "Updated Kick Stream", "Software Development", []string{"go", "coding"}))
	require.Equal(t, "Updated Kick Stream", patchChannel["stream_title"])
	require.Equal(t, float64(42), patchChannel["category_id"])

	title, err := conn.UpdateCustomRewardState(ctx, "Hydrate", "disable")
	require.NoError(t, err)
	require.Equal(t, "Hydrate", title)
	require.Equal(t, false, patchReward["is_enabled"])

	require.NoError(t, conn.StartAdBreak(ctx, 90))
	require.Equal(t, float64(7788), postAdBreak["broadcaster_user_id"])
	require.Equal(t, float64(90), postAdBreak["duration"])

	// Refresh without "scope" in JSON response preserves previous scopes.
	refreshed, err := oauth.RefreshToken(ctx, "old-ref")
	require.NoError(t, err)
	require.Equal(t, "user:read channel:read chat:write", refreshed.Scope)

	// exchangeCode notifies registered auth-change listeners.
	authChanged := make(chan struct{}, 2)
	oauth.AddOnAuthChange(func() {
		authChanged <- struct{}{}
	})
	_, err = oauth.exchangeCode(ctx, "auth-code", "http://localhost:54321/kick/callback", "verifier")
	require.NoError(t, err)
	select {
	case <-authChanged:
	default:
		t.Fatal("expected NotifyAuthChange on Kick exchangeCode completion")
	}
}
