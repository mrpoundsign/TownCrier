package twitch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestBotOAuthScopesAndPrefixIsolation(t *testing.T) {
	store := secrets.NewMemoryStore()
	broadcaster := NewOAuthManager("cid-broadcaster", store)
	bot := NewBotOAuthManager("cid-bot", store)

	require.NoError(t, broadcaster.SaveTokens(&TokenResponse{
		AccessToken: "tok-broadcaster",
		Scope:       []string{"user:read:chat", "bits:read"},
		ExpiresIn:   3600,
	}))
	require.NoError(t, bot.SaveTokens(&TokenResponse{
		AccessToken: "tok-bot",
		Scope:       []string{"user:write:chat"},
		ExpiresIn:   3600,
	}))

	bTok, err := broadcaster.GetValidAccessToken(context.Background())
	require.NoError(t, err)
	require.Equal(t, "tok-broadcaster", bTok)

	botTok, err := bot.GetValidAccessToken(context.Background())
	require.NoError(t, err)
	require.Equal(t, "tok-bot", botTok)

	require.False(t, broadcaster.HasScope("user:write:chat"))
	require.NotEmpty(t, broadcaster.MissingScopes(BotWriteTwitchScopes))
	require.True(t, bot.HasScope("user:write:chat"))
}

func TestTwitchOutboundActionsWithBotAccount(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var lastChatAuth string
	var lastChatBody map[string]string
	var lastAnnounceAuth string
	var lastAnnounceModID string
	var announceRejectBot bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()

		switch {
		case r.URL.Path == "/validate":
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "OAuth ")
			if tok == "" {
				tok = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			uid := "111"
			login := "streamerchan"
			if tok == "tok-bot" {
				uid = "555"
				login = "octothorpebot"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"user_id": uid, "login": login})

		case r.Method == http.MethodGet && r.URL.Path == "/users":
			login := r.URL.Query().Get("login")
			if login == "missinguser" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{}})
				return
			}
			id := "999"
			switch {
			case login == "octothorpebot":
				id = "555"
			case r.Header.Get("Authorization") == "Bearer tok-bot" && login == "":
				id = "555"
			case r.Header.Get("Authorization") == "Bearer tok-broadcaster" && login == "":
				id = "111"
			case login == "streamerchan":
				id = "111"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"id": id, "login": login, "display_name": login}},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/games":
			name := r.URL.Query().Get("name")
			if strings.EqualFold(name, "Software and Game Development") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]string{{"id": "1469308723", "name": "Software and Game Development"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{}})

		case r.Method == http.MethodPost && r.URL.Path == "/chat/messages":
			bodyBytes, _ := io.ReadAll(r.Body)
			mu.Lock()
			lastChatAuth = r.Header.Get("Authorization")
			_ = json.Unmarshal(bodyBytes, &lastChatBody)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/chat/announcements":
			auth := r.Header.Get("Authorization")
			mu.Lock()
			reject := announceRejectBot && auth == "Bearer tok-bot"
			if !reject {
				lastAnnounceAuth = auth
				lastAnnounceModID = r.URL.Query().Get("moderator_id")
			}
			mu.Unlock()
			if reject {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"Forbidden","status":403,"message":"bot is not a moderator"}`))
				return
			}
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPost && r.URL.Path == "/chat/shoutouts":
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPatch && r.URL.Path == "/channel_points/custom_rewards/redemptions":
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && r.URL.Path == "/channel_points/custom_rewards":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":                      "rew-1",
						"title":                   "Hydrate",
						"cost":                    500,
						"prompt":                  "Drink water",
						"is_enabled":              true,
						"is_paused":               false,
						"is_user_input_required":  false,
					},
					{
						"id":                      "rew-2",
						"title":                   "TTS Alert",
						"cost":                    1000,
						"is_enabled":              true,
						"is_user_input_required":  true,
					},
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/clips":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"id": "ClipABC", "edit_url": "https://clips.twitch.tv/ClipABC/edit"}},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/streams/markers":
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPatch && r.URL.Path == "/channels":
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodDelete && r.URL.Path == "/moderation/bans":
			w.WriteHeader(http.StatusNoContent)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("cid-broadcaster", store)
	oauth.SetHelixBaseURL(srv.URL)
	require.NoError(t, oauth.SaveTokens(&TokenResponse{AccessToken: "tok-broadcaster", ExpiresIn: 3600}))
	require.NoError(t, store.Set(SecretTwitchUserID, "111"))
	require.NoError(t, store.Set(SecretTwitchUserLogin, "streamerchan"))

	botOAuth := NewBotOAuthManager("cid-bot", store)
	botOAuth.SetHelixBaseURL(srv.URL)
	require.NoError(t, botOAuth.SaveTokens(&TokenResponse{AccessToken: "tok-bot", ExpiresIn: 3600}))
	require.NoError(t, store.Set("twitch_bot_user_id", "555"))
	require.NoError(t, store.Set("twitch_bot_user_login", "octothorpebot"))

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauth)
	conn.SetBotOAuthManager(botOAuth)
	conn.mu.Lock()
	conn.channel = "streamerchan"
	conn.broadcasterID = "111"
	conn.helixBaseURL = srv.URL
	conn.oauthValidateURL = srv.URL + "/validate"
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	ctx := context.Background()
	require.NoError(t, conn.ReplyChatMessage(ctx, "hello chat", "msg-42"))
	require.Equal(t, "Bearer tok-bot", lastChatAuth)
	require.Equal(t, "555", lastChatBody["sender_id"])
	require.Equal(t, "111", lastChatBody["broadcaster_id"])
	require.Equal(t, "msg-42", lastChatBody["reply_parent_message_id"])

	// 1. Default ("auto") prefers bot account for Announcements too when connected
	require.NoError(t, conn.SendAnnouncement(ctx, "Live now!", "blue"))
	mu.Lock()
	require.Equal(t, "Bearer tok-bot", lastAnnounceAuth)
	require.Equal(t, "555", lastAnnounceModID)
	mu.Unlock()

	// 2. Explicit "broadcaster" override uses primary broadcaster account even when bot is connected
	require.NoError(t, conn.SendAnnouncementAs(ctx, "Streamer announcement", "purple", "broadcaster"))
	mu.Lock()
	require.Equal(t, "Bearer tok-broadcaster", lastAnnounceAuth)
	require.Equal(t, "111", lastAnnounceModID)
	mu.Unlock()

	// 3. When bot lacks moderator permission (403), "auto" automatically falls back to broadcaster, while explicit "bot" returns the error
	mu.Lock()
	announceRejectBot = true
	mu.Unlock()
	require.Error(t, conn.SendAnnouncementAs(ctx, "Bot only", "", "bot"))
	require.NoError(t, conn.SendAnnouncementAs(ctx, "Auto fallback", "", "auto"))
	mu.Lock()
	require.Equal(t, "Bearer tok-broadcaster", lastAnnounceAuth)
	require.Equal(t, "111", lastAnnounceModID)
	announceRejectBot = false
	mu.Unlock()

	require.NoError(t, conn.SendShoutout(ctx, "", "friendchan"))
	require.NoError(t, conn.UpdateRedemptionStatus(ctx, "rew-1", "red-1", "FULFILLED"))

	rewards, err := conn.ListCustomRewards(ctx)
	require.NoError(t, err)
	require.Len(t, rewards, 2)
	require.Equal(t, "rew-1", rewards[0].ID)
	require.Equal(t, "Hydrate", rewards[0].Title)
	require.Equal(t, 500, rewards[0].Cost)
	require.True(t, rewards[1].IsUserInputRequired)

	clipURL, err := conn.CreateClip(ctx)
	require.NoError(t, err)
	require.Equal(t, "https://clips.twitch.tv/ClipABC/edit", clipURL)

	require.NoError(t, conn.CreateStreamMarker(ctx, "Cool moment"))
	require.NoError(t, conn.ModifyChannelInfo(ctx, "Building TownCrier", "509658", []string{"Coding"}))
	require.NoError(t, conn.UnbanUser(ctx, "999", "friendchan"))

	require.Contains(t, calls, "POST /chat/messages")
	require.Contains(t, calls, "POST /chat/announcements")
	require.Contains(t, calls, "POST /chat/shoutouts")
	require.Contains(t, calls, "GET /channel_points/custom_rewards")
	require.Contains(t, calls, "PATCH /channel_points/custom_rewards/redemptions")
	require.Contains(t, calls, "POST /clips")
	require.Contains(t, calls, "POST /streams/markers")
	require.Contains(t, calls, "PATCH /channels")
	require.Contains(t, calls, "DELETE /moderation/bans")

	// 4. SendShoutoutAs validates user existence before calling POST /chat/shoutouts
	mu.Lock()
	callsBefore := len(calls)
	mu.Unlock()
	_, _, err = conn.SendShoutoutAs(ctx, "", "@missinguser", "auto")
	require.ErrorContains(t, err, "not found")
	mu.Lock()
	afterCalls := calls[callsBefore:]
	mu.Unlock()
	require.NotContains(t, afterCalls, "POST /chat/shoutouts")

	// Empty target fails immediately without network calls
	_, _, err = conn.SendShoutoutAs(ctx, "", "   @  ", "auto")
	require.ErrorContains(t, err, "required")

	// Valid @login strips @ and resolves ID + login
	resLogin, resID, err := conn.SendShoutoutAs(ctx, "", "@friendchan", "broadcaster")
	require.NoError(t, err)
	require.Equal(t, "friendchan", resLogin)
	require.Equal(t, "999", resID)

	// ResolveGameID passes numeric IDs directly, resolves known names, and rejects unknown names
	gid, err := conn.ResolveGameID(ctx, "509658")
	require.NoError(t, err)
	require.Equal(t, "509658", gid)

	gid, err = conn.ResolveGameID(ctx, "Software and Game Development")
	require.NoError(t, err)
	require.Equal(t, "1469308723", gid)

	_, err = conn.ResolveGameID(ctx, "Nonexistent Category XYZ")
	require.ErrorContains(t, err, "not found")
}

func TestLookupUserCachesFoundAndMissingAndSkipsErrors(t *testing.T) {
	var mu sync.Mutex
	requestCount := 0
	returnError := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestCount++
		fail := returnError
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/users" {
			http.NotFound(w, r)
			return
		}
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"server error"}`))
			return
		}
		switch r.URL.Query().Get("login") {
		case "karenchaudesigns":
			_, _ = w.Write([]byte(`{"data":[{"id":"4242","login":"karenchaudesigns","display_name":"KarenChauDesigns"}]}`))
		case "bad!name":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"Bad Request","status":400}`))
		default:
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	defer srv.Close()

	sec := secrets.NewMemoryStore()
	oauth := NewOAuthManager("cid", sec)
	oauth.SetHelixBaseURL(srv.URL)
	require.NoError(t, oauth.SaveTokens(&TokenResponse{AccessToken: "tok-broadcaster", ExpiresIn: 3600}))

	conn := NewConnector(nil, nil, nil)
	conn.helixBaseURL = srv.URL
	conn.oauth = oauth

	ctx := context.Background()

	// 1. Found user populates cache; second lookup hits cache without another HTTP request.
	info, exists, err := conn.LookupUser(ctx, "@KarenChauDesigns")
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, UserInfo{ID: "4242", Login: "karenchaudesigns", DisplayName: "KarenChauDesigns"}, info)
	mu.Lock()
	require.Equal(t, 1, requestCount)
	mu.Unlock()

	info2, exists2, err := conn.LookupUser(ctx, "KARENCHAUDESIGNS")
	require.NoError(t, err)
	require.True(t, exists2)
	require.Equal(t, info, info2)
	mu.Lock()
	require.Equal(t, 1, requestCount)
	mu.Unlock()

	// 2. Missing user (empty Helix data) returns exists=false and is cached.
	_, exists, err = conn.LookupUser(ctx, "nobody_here")
	require.NoError(t, err)
	require.False(t, exists)
	mu.Lock()
	require.Equal(t, 2, requestCount)
	mu.Unlock()

	_, exists, err = conn.LookupUser(ctx, "nobody_here")
	require.NoError(t, err)
	require.False(t, exists)
	mu.Lock()
	require.Equal(t, 2, requestCount)
	mu.Unlock()

	// 3. HTTP 400 malformed login returns exists=false without error.
	_, exists, err = conn.LookupUser(ctx, "bad!name")
	require.NoError(t, err)
	require.False(t, exists)
	mu.Lock()
	require.Equal(t, 3, requestCount)
	mu.Unlock()

	// 4. Transient HTTP 500 returns an error and is NOT cached.
	mu.Lock()
	returnError = true
	mu.Unlock()
	_, _, err = conn.LookupUser(ctx, "flakyuser")
	require.Error(t, err)
	mu.Lock()
	require.Equal(t, 4, requestCount)
	returnError = false
	mu.Unlock()

	_, exists, err = conn.LookupUser(ctx, "flakyuser")
	require.NoError(t, err)
	require.False(t, exists)
	mu.Lock()
	require.Equal(t, 5, requestCount)
	mu.Unlock()
}

func TestGetChannelInfoDirectByIDAndByLoginCaching(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	returnError := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.Path+"?"+r.URL.RawQuery)
		fail := returnError
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"upstream error"}`))
			return
		}
		switch r.URL.Path {
		case "/users":
			switch r.URL.Query().Get("login") {
			case "friendchan":
				_, _ = w.Write([]byte(`{"data":[{"id":"999","login":"friendchan","display_name":"FriendChan"}]}`))
			default:
				_, _ = w.Write([]byte(`{"data":[]}`))
			}
		case "/channels":
			switch r.URL.Query().Get("broadcaster_id") {
			case "9001":
				_, _ = w.Write([]byte(`{"data":[{"broadcaster_id":"9001","broadcaster_login":"raiderchan","broadcaster_name":"RaiderChan","broadcaster_language":"en","game_id":"509658","game_name":"Just Chatting","title":"Late Night Co-Working!","tags":["Cozy","Dev"]}]}`))
			case "999":
				_, _ = w.Write([]byte(`{"data":[{"broadcaster_id":"999","broadcaster_login":"friendchan","broadcaster_name":"FriendChan","broadcaster_language":"en","game_id":"1469308723","game_name":"Software and Game Development","title":"Building Bot Actions","tags":["Go"]}]}`))
			case "badid":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"Bad Request","status":400}`))
			default:
				_, _ = w.Write([]byte(`{"data":[]}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sec := secrets.NewMemoryStore()
	oauth := NewOAuthManager("cid", sec)
	oauth.SetHelixBaseURL(srv.URL)
	require.NoError(t, oauth.SaveTokens(&TokenResponse{AccessToken: "tok-broadcaster", ExpiresIn: 3600}))

	conn := NewConnector(nil, nil, nil)
	conn.helixBaseURL = srv.URL
	conn.oauth = oauth

	ctx := context.Background()

	// 1. Direct lookup by userID skips /users and calls /channels once; second call hits TTL cache.
	info, found, err := conn.GetChannelInfo(ctx, "9001", "raiderchan")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "Late Night Co-Working!", info.Title)
	require.Equal(t, "Just Chatting", info.Category)
	require.Equal(t, []string{"Cozy", "Dev"}, info.Tags)

	info2, found2, err := conn.GetChannelInfo(ctx, "9001", "raiderchan")
	require.NoError(t, err)
	require.True(t, found2)
	require.Equal(t, info, info2)
	mu.Lock()
	require.Equal(t, []string{"/channels?broadcaster_id=9001"}, calls)
	mu.Unlock()

	// 2. Lookup by login resolves /users once then /channels once; second call hits caches.
	fInfo, fFound, err := conn.GetChannelInfo(ctx, "", "@FriendChan")
	require.NoError(t, err)
	require.True(t, fFound)
	require.Equal(t, "Building Bot Actions", fInfo.Title)
	require.Equal(t, "Software and Game Development", fInfo.Category)

	fInfo2, fFound2, err := conn.GetChannelInfo(ctx, "", "friendchan")
	require.NoError(t, err)
	require.True(t, fFound2)
	require.Equal(t, fInfo, fInfo2)
	mu.Lock()
	require.Equal(t, []string{
		"/channels?broadcaster_id=9001",
		"/users?login=friendchan",
		"/channels?broadcaster_id=999",
	}, calls)
	mu.Unlock()

	// 3. HTTP 400 and empty data cache missing without error.
	_, found, err = conn.GetChannelInfo(ctx, "badid", "")
	require.NoError(t, err)
	require.False(t, found)
	_, found, err = conn.GetChannelInfo(ctx, "badid", "")
	require.NoError(t, err)
	require.False(t, found)

	_, found, err = conn.GetChannelInfo(ctx, "emptyid", "")
	require.NoError(t, err)
	require.False(t, found)
	_, found, err = conn.GetChannelInfo(ctx, "emptyid", "")
	require.NoError(t, err)
	require.False(t, found)

	// 4. Transient HTTP 500 returns error and is NOT cached; subsequent call retries and succeeds.
	mu.Lock()
	returnError = true
	countBeforeErr := len(calls)
	mu.Unlock()
	_, _, err = conn.GetChannelInfo(ctx, "9001-flaky", "")
	require.Error(t, err)

	mu.Lock()
	returnError = false
	require.Equal(t, countBeforeErr+1, len(calls))
	mu.Unlock()

	_, found, err = conn.GetChannelInfo(ctx, "9001-flaky", "")
	require.NoError(t, err)
	require.False(t, found)
	mu.Lock()
	require.Equal(t, countBeforeErr+2, len(calls))
	mu.Unlock()
}
