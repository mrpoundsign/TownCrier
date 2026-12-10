package youtube

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestYouTubeSendChatMessage(t *testing.T) {
	t.Parallel()
	var gotChatID string
	var gotText string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/liveChat/messages", r.URL.Path)
		require.Equal(t, "Bearer yt-tok", r.Header.Get("Authorization"))

		var req youtubeLiveChatMessageInsertRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		gotChatID = req.Snippet.LiveChatID
		gotText = req.Snippet.TextMessageDetails.MessageText
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("yt-cid", "", store)
	require.NoError(t, oauth.SaveToken(&TokenData{
		AccessToken:  "yt-tok",
		RefreshToken: "yt-ref",
		ExpiresAt:    time.Now().Add(time.Hour),
	}))

	conn := NewConnector(nil, nil, nil)
	conn.SetAPIBaseURL(srv.URL)
	conn.mu.Lock()
	conn.httpClient = srv.Client()
	conn.activeLiveChatID = "LCID-123"
	conn.mu.Unlock()
	conn.SetOAuthManager(oauth)

	require.NoError(t, conn.SendChatMessage(t.Context(), "Hello YouTube chat!"))
	require.Equal(t, "LCID-123", gotChatID)
	require.Equal(t, "Hello YouTube chat!", gotText)
}

func TestYouTubeUpdateBroadcastMetadataAndCuepoint(t *testing.T) {
	t.Parallel()
	var putBody map[string]any
	var cueBody map[string]any
	var cueBroadcastID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer yt-tok", r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/liveBroadcasts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id": "bc-123",
						"snippet": map[string]any{
							"title":              "Old Title",
							"description":        "Old Desc",
							"scheduledStartTime": "2026-01-01T00:00:00Z",
							"liveChatId":         "LCID-123",
						},
						"status": map[string]any{
							"privacyStatus": "public",
						},
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/liveBroadcasts":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&putBody))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"bc-123"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/liveBroadcasts/cuepoint":
			cueBroadcastID = r.URL.Query().Get("id")
			require.NoError(t, json.NewDecoder(r.Body).Decode(&cueBody))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cueType":"cueTypeAd"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("yt-cid", "", store)
	require.NoError(t, oauth.SaveToken(&TokenData{
		AccessToken:  "yt-tok",
		RefreshToken: "yt-ref",
		ExpiresAt:    time.Now().Add(time.Hour),
	}))

	conn := NewConnector(nil, nil, nil)
	conn.SetAPIBaseURL(srv.URL)
	conn.mu.Lock()
	conn.httpClient = srv.Client()
	conn.activeLiveChatID = "LCID-123"
	conn.mu.Unlock()
	conn.SetOAuthManager(oauth)

	ctx := t.Context()
	require.NoError(t, conn.UpdateBroadcastMetadata(ctx, "New Live Title", "Updated description"))
	require.Equal(t, "bc-123", putBody["id"])
	snippet, ok := putBody["snippet"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "New Live Title", snippet["title"])
	require.Equal(t, "Updated description", snippet["description"])

	require.NoError(t, conn.InsertCuepoint(ctx, 45))
	require.Equal(t, "bc-123", cueBroadcastID)
	require.Equal(t, "cueTypeAd", cueBody["cueType"])
	require.Equal(t, float64(45), cueBody["durationSecs"])
}
