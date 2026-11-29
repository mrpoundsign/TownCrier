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
	rewards, err = conn.ListCustomRewards(context.Background())
	require.NoError(t, err)
	require.Empty(t, rewards)
}
