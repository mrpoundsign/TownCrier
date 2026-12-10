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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestTwitchExtendedPlatformActionsAndScopes(t *testing.T) {
	t.Parallel()
	require.Contains(t, RequiredScopesForAction("toggle_reward"), "channel:manage:redemptions")
	require.Contains(t, RequiredScopesForAction("clear_chat"), "moderator:manage:chat_messages")
	require.Contains(t, RequiredScopesForAction("chat_mode"), "moderator:manage:chat_settings")
	require.Contains(t, RequiredScopesForAction("shield_mode"), "moderator:manage:shield_mode")
	require.Contains(t, RequiredScopesForAction("commercial"), "channel:edit:commercial")
	require.Contains(t, RequiredScopesForAction("raid"), "channel:manage:raids")

	var mu sync.Mutex
	var calls []string
	var lastPatchReward map[string]any
	var lastChatSettings map[string]any
	var lastShield map[string]any
	var lastCommercial map[string]any
	var raidToID string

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
			login := "streamer"
			if tok == "tok-bot" {
				uid = "555"
				login = "octothorpebot"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"user_id": uid, "login": login})

		case r.Method == http.MethodGet && r.URL.Path == "/channel_points/custom_rewards":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "rew-1", "title": "Hydrate", "is_enabled": true, "is_paused": false},
				},
			})

		case r.Method == http.MethodPatch && r.URL.Path == "/channel_points/custom_rewards":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&lastPatchReward)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "rew-1", "title": "Hydrate"}}})

		case r.Method == http.MethodDelete && r.URL.Path == "/moderation/chat":
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPatch && r.URL.Path == "/chat/settings":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&lastChatSettings)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{}}})

		case (r.Method == http.MethodPut || r.Method == http.MethodPatch) && r.URL.Path == "/moderation/shield_mode":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&lastShield)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"is_active": true}}})

		case r.Method == http.MethodPost && r.URL.Path == "/channels/commercial":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&lastCommercial)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"length": 60}}})

		case r.Method == http.MethodGet && r.URL.Path == "/users":
			login := r.URL.Query().Get("login")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"id": "777", "login": login, "display_name": login}},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/raids":
			mu.Lock()
			raidToID = r.URL.Query().Get("to_broadcaster_id")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"created_at": "now"}}})

		case r.Method == http.MethodDelete && r.URL.Path == "/raids":
			w.WriteHeader(http.StatusNoContent)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("cid-b", store)
	oauth.SetHelixBaseURL(srv.URL)
	require.NoError(t, oauth.SaveTokens(&TokenResponse{AccessToken: "tok-b", ExpiresIn: 3600}))
	require.NoError(t, store.Set(SecretTwitchUserID, "111"))
	require.NoError(t, store.Set(SecretTwitchUserLogin, "streamer"))

	botOAuth := NewBotOAuthManager("cid-bot", store)
	botOAuth.SetHelixBaseURL(srv.URL)
	require.NoError(t, botOAuth.SaveTokens(&TokenResponse{AccessToken: "tok-bot", ExpiresIn: 3600}))
	require.NoError(t, store.Set("twitch_bot_user_id", "555"))

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauth)
	conn.SetBotOAuthManager(botOAuth)
	conn.mu.Lock()
	conn.channel = "streamer"
	conn.broadcasterID = "111"
	conn.helixBaseURL = srv.URL
	conn.oauthValidateURL = srv.URL + "/validate"
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	ctx := t.Context()

	title, err := conn.UpdateCustomRewardState(ctx, "Hydrate", "pause")
	require.NoError(t, err)
	require.Equal(t, "Hydrate", title)
	require.Equal(t, true, lastPatchReward["is_paused"])

	require.NoError(t, conn.ClearChatAs(ctx, "bot"))
	require.NoError(t, conn.UpdateChatSettingsAs(ctx, "slow_on", 10, "bot"))
	require.Equal(t, true, lastChatSettings["slow_mode"])
	require.Equal(t, float64(10), lastChatSettings["slow_mode_wait_time"])

	require.NoError(t, conn.SetShieldModeAs(ctx, true, "broadcaster"))
	require.Equal(t, true, lastShield["is_active"])

	require.NoError(t, conn.StartCommercial(ctx, 60))
	require.Equal(t, float64(60), lastCommercial["length"])

	resolvedLogin, resolvedID, err := conn.StartRaid(ctx, "", "@Friend")
	require.NoError(t, err)
	require.Equal(t, "friend", resolvedLogin)
	require.Equal(t, "777", resolvedID)
	require.Equal(t, "777", raidToID)

	require.NoError(t, conn.CancelRaid(ctx))

	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, calls, "DELETE /moderation/chat")
	require.Contains(t, calls, "DELETE /raids")
}

func TestBotAccountScopesPollTokenStringAndNotify(t *testing.T) {
	t.Parallel()
	var requestedScopes string
	pollCount := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device":
			bodyBytes, _ := io.ReadAll(r.Body)
			requestedScopes = string(bodyBytes)
			_ = json.NewEncoder(w).Encode(DeviceCodeResponse{
				DeviceCode:      "dev-1",
				UserCode:        "ABCD-EFGH",
				VerificationURI: "https://www.twitch.tv/activate",
				ExpiresIn:       600,
				Interval:        1,
			})
		case "/token":
			pollCount++
			if pollCount == 1 {
				// Space-separated string "scope" instead of JSON array should still decode cleanly.
				_, _ = w.Write([]byte(`{"access_token":"bot-tok-1","refresh_token":"bot-ref-1","expires_in":3600,"token_type":"bearer","scope":"user:write:chat moderator:manage:announcements"}`))
				return
			}
			// Malformed 200 OK payload should return an error instead of spinning forever.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`not-json`))
		case "/users":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"id": "555", "login": "mybot", "display_name": "MyBot"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	botOAuth := NewBotOAuthManager("cid-bot", store)
	botOAuth.SetEndpoints(srv.URL+"/device", srv.URL+"/token")
	botOAuth.SetHelixBaseURL(srv.URL)
	botOAuth.SetHTTPClient(srv.Client())

	authChanged := make(chan struct{}, 2)
	botOAuth.AddOnAuthChange(func() {
		authChanged <- struct{}{}
	})

	dResp, err := botOAuth.RequestDeviceCode(t.Context(), nil)
	require.NoError(t, err)
	require.Equal(t, "dev-1", dResp.DeviceCode)
	require.Contains(t, requestedScopes, "user%3Awrite%3Achat")
	require.NotContains(t, requestedScopes, "channel%3Aedit%3Acommercial")
	require.NotContains(t, requestedScopes, "channel%3Amanage%3Araids")

	tResp, err := botOAuth.PollToken(t.Context(), "dev-1", 1)
	require.NoError(t, err)
	require.Equal(t, []string{"user:write:chat", "moderator:manage:announcements"}, tResp.Scope)

	select {
	case <-authChanged:
	default:
		t.Fatal("expected NotifyAuthChange on PollToken completion")
	}

	_, err = botOAuth.PollToken(t.Context(), "dev-1", 1)
	require.Error(t, err)
}

func TestGetBroadcasterInfoAndGetFollowAge(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/users":
			id := r.URL.Query().Get("id")
			login := r.URL.Query().Get("login")
			switch {
			case id == "111" || login == "streamerchan":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]string{{"id": "111", "login": "streamerchan", "display_name": "StreamerChan"}},
				})
			case login == "alice":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]string{{"id": "222", "login": "alice", "display_name": "Alice"}},
				})
			case login == "bob":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]string{{"id": "333", "login": "bob", "display_name": "Bob"}},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
			}
		case "/channels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"broadcaster_id":   "111",
					"broadcaster_name": "StreamerChan",
					"title":            "Late Night Coding",
					"game_name":        "Software and Game Development",
				}},
			})
		case "/channels/followers":
			uid := r.URL.Query().Get("user_id")
			if uid == "222" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]string{{
						"user_id":     "222",
						"user_login":  "alice",
						"user_name":   "Alice",
						"followed_at": "2024-01-15T10:20:30Z",
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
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

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauth)
	conn.mu.Lock()
	conn.channel = "streamerchan"
	conn.broadcasterID = "111"
	conn.helixBaseURL = srv.URL
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	ctx := context.Background()
	bInfo, err := conn.GetBroadcasterInfo(ctx)
	require.NoError(t, err)
	require.Equal(t, "111", bInfo.ID)
	require.Equal(t, "streamerchan", bInfo.Login)
	require.Equal(t, "StreamerChan", bInfo.DisplayName)
	require.Equal(t, "Late Night Coding", bInfo.Title)
	require.Equal(t, "Software and Game Development", bInfo.Game)

	faAlice, err := conn.GetFollowAge(ctx, "@Alice")
	require.NoError(t, err)
	require.True(t, faAlice.Following)
	require.Equal(t, "222", faAlice.UserID)
	require.Equal(t, "Alice", faAlice.UserName)
	require.Equal(t, 2024, faAlice.FollowedAt.Year())

	faBob, err := conn.GetFollowAge(ctx, "bob")
	require.NoError(t, err)
	require.False(t, faBob.Following)
	require.Equal(t, "333", faBob.UserID)

	faSelf, err := conn.GetFollowAge(ctx, "streamerchan")
	require.NoError(t, err)
	require.False(t, faSelf.Following)

	faMissing, err := conn.GetFollowAge(ctx, "nobody_exists")
	require.NoError(t, err)
	require.False(t, faMissing.Following)
}

func TestPhase5TwitchHelixPollsPredictionsWhisperWarnModsVipsClipsRewards(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"channel:manage:polls"}, RequiredScopesForAction("create_poll"))
	require.Equal(t, []string{"channel:manage:predictions"}, RequiredScopesForAction("create_prediction"))
	require.Equal(t, []string{"user:manage:whispers"}, RequiredScopesForAction("whisper"))
	require.Equal(t, []string{"moderator:manage:warnings"}, RequiredScopesForAction("warn_user"))
	require.Equal(t, []string{"channel:manage:moderators"}, RequiredScopesForAction("add_moderator"))
	require.Equal(t, []string{"channel:manage:vips"}, RequiredScopesForAction("list_vips"))
	require.Equal(t, []string{"channel:manage:redemptions"}, RequiredScopesForAction("update_reward"))
	require.Nil(t, RequiredScopesForAction("get_clips"))

	var mu sync.Mutex
	var calls []string
	var lastRewardPatch map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(bodyBytes))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users":
			login := r.URL.Query().Get("login")
			_, _ = w.Write([]byte(`{"data":[{"id":"999","login":"` + login + `","display_name":"` + login + `"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/polls":
			_, _ = w.Write([]byte(`{"data":[{"id":"poll-123"}]}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/polls":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/predictions":
			_, _ = w.Write([]byte(`{"data":[{"id":"pred-456"}]}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/predictions":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/whispers":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/moderation/warnings":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"user_id":"999"}]}`))
		case (r.Method == http.MethodPost || r.Method == http.MethodDelete) && r.URL.Path == "/moderation/moderators":
			w.WriteHeader(http.StatusNoContent)
		case (r.Method == http.MethodPost || r.Method == http.MethodDelete) && r.URL.Path == "/channels/vips":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/channels/vips":
			_, _ = w.Write([]byte(`{"data":[{"user_id":"77","user_login":"vip1","user_name":"VipOne"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/clips":
			_, _ = w.Write([]byte(`{"data":[{"id":"clip-1","url":"https://clips.twitch.tv/clip-1","title":"Nice","creator_id":"42","is_featured":true,"created_at":"2026-01-01T00:00:00Z"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/channel_points/custom_rewards":
			_, _ = w.Write([]byte(`{"data":[{"id":"rw-1","title":"Hydrate","cost":250,"is_enabled":true}]}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/channel_points/custom_rewards":
			var p map[string]any
			_ = json.Unmarshal(bodyBytes, &p)
			mu.Lock()
			lastRewardPatch = p
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("cid-broadcaster", store)
	oauth.SetHelixBaseURL(srv.URL)
	oauth.SetHTTPClient(srv.Client())
	require.NoError(t, oauth.SaveTokens(&TokenResponse{AccessToken: "tok-b", ExpiresIn: 3600}))
	require.NoError(t, store.Set(SecretTwitchUserID, "111"))
	require.NoError(t, store.Set(SecretTwitchUserLogin, "streamerchan"))

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauth)
	conn.mu.Lock()
	conn.channel = "streamerchan"
	conn.broadcasterID = "111"
	conn.helixBaseURL = srv.URL
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	ctx := context.Background()
	pollID, err := conn.CreatePoll(ctx, "Lunch?", []string{"Pizza", "Tacos"}, 60, 100)
	require.NoError(t, err)
	require.Equal(t, "poll-123", pollID)
	require.NoError(t, conn.EndPoll(ctx, pollID, "TERMINATED"))

	predID, err := conn.CreatePrediction(ctx, "Win?", []string{"Yes", "No"}, 120)
	require.NoError(t, err)
	require.Equal(t, "pred-456", predID)
	require.NoError(t, conn.EndPrediction(ctx, predID, "RESOLVED", "out-1"))

	require.NoError(t, conn.SendWhisperAs(ctx, "", "alice", "hello", ""))
	require.NoError(t, conn.WarnUserAs(ctx, "", "alice", "be kind", ""))
	require.NoError(t, conn.AddModerator(ctx, "", "alice"))
	require.NoError(t, conn.RemoveModerator(ctx, "", "alice"))
	require.NoError(t, conn.AddVIP(ctx, "", "alice"))
	require.NoError(t, conn.RemoveVIP(ctx, "", "alice"))

	vips, err := conn.ListVIPs(ctx)
	require.NoError(t, err)
	require.Len(t, vips, 1)
	require.Equal(t, "vip1", vips[0].Login)

	feat := true
	clips, err := conn.GetClips(ctx, ClipQueryOptions{BroadcasterLogin: "alice", First: 5, IsFeatured: &feat})
	require.NoError(t, err)
	require.Len(t, clips, 1)
	require.Equal(t, "clip-1", clips[0].ID)

	addCost := 50
	require.NoError(t, conn.UpdateCustomReward(ctx, "Hydrate", CustomRewardUpdate{Cost: &addCost, CostAdditive: true}))
	mu.Lock()
	require.Equal(t, float64(300), lastRewardPatch["cost"])
	mu.Unlock()
	_ = calls
}

func TestCommunityAuditTwitchHelixEndpoints(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"moderator:manage:blocked_terms"}, RequiredScopesForAction("add_blocked_term"))
	require.Equal(t, []string{"channel:manage:broadcast"}, RequiredScopesForAction("add_channel_tag"))
	require.Equal(t, []string{"channel:manage:redemptions"}, RequiredScopesForAction("toggle_reward_group"))
	require.Equal(t, []string{"moderator:read:followers"}, RequiredScopesForAction("follower_count"))
	require.Equal(t, []string{"moderator:read:chatters"}, RequiredScopesForAction("random_users"))
	require.Nil(t, RequiredScopesForAction("viewer_count"))

	var mu sync.Mutex
	var patchPayloads []string
	var lastBlockedTerm string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users":
			_, _ = w.Write([]byte(`{"data":[{"id":"222","login":"targetuser","display_name":"TargetUser"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/streams":
			_, _ = w.Write([]byte(`{"data":[{"viewer_count":421}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/channels/followers":
			_, _ = w.Write([]byte(`{"total":9876,"data":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/teams/channel":
			_, _ = w.Write([]byte(`{"data":[{"id":"tm-1","team_name":"coolteam","team_display_name":"Cool Team"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/chat/chatters":
			_, _ = w.Write([]byte(`{"data":[{"user_id":"10","user_login":"chatter1","user_name":"Chatter1"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/channels":
			_, _ = w.Write([]byte(`{"data":[{"broadcaster_id":"111","title":"Test","game_name":"Coding","tags":["Go","Live"]}]}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/channels":
			mu.Lock()
			patchPayloads = append(patchPayloads, string(body))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/moderation/blocked_terms":
			mu.Lock()
			lastBlockedTerm = string(body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"id":"bt-1"}]}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/chat/settings":
			mu.Lock()
			patchPayloads = append(patchPayloads, string(body))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauth := NewOAuthManager("cid-b", store)
	oauth.SetHelixBaseURL(srv.URL)
	oauth.SetHTTPClient(srv.Client())
	require.NoError(t, oauth.SaveTokens(&TokenResponse{AccessToken: "tok-b", ExpiresIn: 3600}))
	require.NoError(t, store.Set(SecretTwitchUserID, "111"))
	require.NoError(t, store.Set(SecretTwitchUserLogin, "streamerchan"))

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauth)
	conn.mu.Lock()
	conn.channel = "streamerchan"
	conn.broadcasterID = "111"
	conn.helixBaseURL = srv.URL
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	ctx := context.Background()
	vc, live, err := conn.GetStreamViewerCount(ctx)
	require.NoError(t, err)
	require.True(t, live)
	require.Equal(t, 421, vc)

	fc, err := conn.GetFollowerCount(ctx)
	require.NoError(t, err)
	require.Equal(t, 9876, fc)

	teams, err := conn.GetChannelTeams(ctx, "targetuser")
	require.NoError(t, err)
	require.Len(t, teams, 1)
	require.Equal(t, "Cool Team", teams[0].TeamDisplayName)

	chatters, err := conn.GetChatters(ctx, 10)
	require.NoError(t, err)
	require.Len(t, chatters, 1)
	require.Equal(t, "chatter1", chatters[0].Login)

	require.NoError(t, conn.AddBlockedTerm(ctx, "badword"))
	require.NoError(t, conn.AddChannelTag(ctx, "TTS"))
	require.NoError(t, conn.RemoveChannelTag(ctx, "Live"))
	require.NoError(t, conn.UpdateChatSettingsAs(ctx, "sub_on", 0, ""))
	require.NoError(t, conn.UpdateChatSettingsAs(ctx, "sub_off", 0, ""))

	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, lastBlockedTerm, `"badword"`)
	require.Len(t, patchPayloads, 4)
	require.Contains(t, patchPayloads[0], `"TTS"`)
	require.NotContains(t, patchPayloads[1], `"Live"`)
	require.Contains(t, patchPayloads[2], `"subscriber_mode":true`)
	require.Contains(t, patchPayloads[3], `"subscriber_mode":false`)
}
