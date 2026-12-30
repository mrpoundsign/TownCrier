package twitch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"golang.org/x/net/websocket"
)

func TestParseEventSubNotification(t *testing.T) {
	t.Parallel()
	// 1. channel.follow
	followJSON := json.RawMessage(`{
		"user_id": "1234",
		"user_login": "newfollower",
		"user_name": "NewFollower",
		"broadcaster_user_id": "9999",
		"broadcaster_user_login": "mrpoundsign",
		"broadcaster_user_name": "MrPoundSign",
		"followed_at": "2026-10-19T12:00:00Z"
	}`)

	fEv, err := ParseEventSubNotification("channel.follow", "msg-follow-1", followJSON, "mrpoundsign")
	if err != nil {
		t.Fatalf("ParseEventSubNotification(channel.follow): %v", err)
	}
	if fEv == nil || fEv.Kind != chat.EventKindFollow || fEv.DisplayName != "NewFollower" || fEv.UserName != "newfollower" || fEv.Channel != "mrpoundsign" {
		t.Fatalf("unexpected follow event: %+v", fEv)
	}

	// 2. channel.channel_points_custom_reward_redemption.add
	redemptionJSON := json.RawMessage(`{
		"id": "redemp-777",
		"broadcaster_user_id": "9999",
		"broadcaster_user_login": "mrpoundsign",
		"broadcaster_user_name": "MrPoundSign",
		"user_id": "5678",
		"user_login": "loyalviewer",
		"user_name": "LoyalViewer",
		"user_input": "Hydrate check!",
		"status": "unfulfilled",
		"redeemed_at": "2026-10-19T12:05:00Z",
		"reward": {
			"id": "reward-abc-123",
			"title": "TTS Message",
			"cost": 500,
			"prompt": "Enter your message"
		}
	}`)

	rEv, err := ParseEventSubNotification("channel.channel_points_custom_reward_redemption.add", "msg-redemp-1", redemptionJSON, "mrpoundsign")
	if err != nil {
		t.Fatalf("ParseEventSubNotification(redemption): %v", err)
	}
	if rEv == nil || rEv.Kind != chat.EventKindRedemption {
		t.Fatalf("expected redemption event, got %+v", rEv)
	}
	if rEv.ID != "redemp-777" || rEv.DisplayName != "LoyalViewer" || rEv.RewardID != "reward-abc-123" || rEv.RewardTitle != "TTS Message" || rEv.Amount != 500 || rEv.Text != "Hydrate check!" {
		t.Errorf("unexpected redemption fields: %+v", rEv)
	}
}

func TestEventSubEndToEndWebSocket(t *testing.T) {
	t.Parallel()
	var subMu sync.Mutex
	var createdSubs []string

	mux := http.NewServeMux()
	mux.HandleFunc("/validate", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"9999","login":"mrpoundsign"}`))
	})
	mux.HandleFunc("/helix/eventsub/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type    string `json:"type"`
			Version string `json:"version"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		subMu.Lock()
		createdSubs = append(createdSubs, body.Type+":"+body.Version)
		subMu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"enabled"}]}`))
	})
	mux.Handle("/ws", websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()

		// 1. Send session_welcome
		welcome := `{
			"metadata": {"message_id":"w-1","message_type":"session_welcome","message_timestamp":"2026-10-19T12:00:00Z"},
			"payload": {"session":{"id":"sess-abc","status":"connected","keepalive_timeout_seconds":10}}
		}`
		if err := websocket.Message.Send(conn, welcome); err != nil {
			return
		}

		// Wait briefly for subscriptions to be registered
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			subMu.Lock()
			n := len(createdSubs)
			subMu.Unlock()
			if n >= 4 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		// 2. Send stream.online notification
		onlineNotif := `{
			"metadata": {"message_id":"n-0","message_type":"notification","subscription_type":"stream.online"},
			"payload": {
				"subscription": {"id":"sub-on","type":"stream.online","version":"1"},
				"event": {"id":"stream-1","broadcaster_user_id":"9999","broadcaster_user_login":"mrpoundsign"}
			}
		}`
		_ = websocket.Message.Send(conn, onlineNotif)

		// 3. Send follow notification
		followNotif := `{
			"metadata": {"message_id":"n-1","message_type":"notification","subscription_type":"channel.follow"},
			"payload": {
				"subscription": {"id":"sub-f","type":"channel.follow","version":"2"},
				"event": {"user_id":"101","user_login":"twitchfan","user_name":"TwitchFan","broadcaster_user_login":"mrpoundsign"}
			}
		}`
		_ = websocket.Message.Send(conn, followNotif)

		// 4. Send redemption notification
		redempNotif := `{
			"metadata": {"message_id":"n-2","message_type":"notification","subscription_type":"channel.channel_points_custom_reward_redemption.add"},
			"payload": {
				"subscription": {"id":"sub-r","type":"channel.channel_points_custom_reward_redemption.add","version":"1"},
				"event": {
					"id":"red-202",
					"user_id":"202",
					"user_login":"pointspender",
					"user_name":"PointSpender",
					"broadcaster_user_login":"mrpoundsign",
					"user_input":"Read this aloud!",
					"reward": {"id":"rew-1","title":"Speak Message","cost":250}
				}
			}
		}`
		_ = websocket.Message.Send(conn, redempNotif)

		time.Sleep(150 * time.Millisecond)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	memStore := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("test-client-id", memStore)
	_ = oauthMgr.SaveTokens(&TokenResponse{
		AccessToken:  "valid-access-token",
		RefreshToken: "valid-refresh-token",
		ExpiresIn:    3600,
	})

	var evMu sync.Mutex
	var received []*chat.Event
	var liveStates []bool

	conn := NewConnector(
		func(ev *chat.Event) {
			evMu.Lock()
			received = append(received, ev)
			evMu.Unlock()
		},
		nil,
		nil,
	)
	conn.SetOnStreamStateChange(func(live bool) {
		evMu.Lock()
		liveStates = append(liveStates, live)
		evMu.Unlock()
	})
	conn.SetOAuthManager(oauthMgr)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	conn.SetEventSubEndpoints(wsURL, srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.mu.Lock()
	conn.running = true
	conn.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	go func() {
		_, _ = conn.connectAndStreamEventSub(ctx, wsURL, "mrpoundsign")
	}()

	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		evMu.Lock()
		n := len(received)
		ls := len(liveStates)
		evMu.Unlock()
		if n >= 2 && ls >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	subMu.Lock()
	subs := append([]string(nil), createdSubs...)
	subMu.Unlock()

	if len(subs) != 14 ||
		subs[0] != "channel.chat.message:1" ||
		subs[1] != "channel.chat.message_delete:1" ||
		subs[2] != "channel.chat.clear_user_messages:1" ||
		subs[3] != "channel.chat.clear:1" ||
		subs[4] != "channel.follow:2" ||
		subs[5] != "channel.channel_points_custom_reward_redemption.add:1" ||
		subs[6] != "channel.channel_points_automatic_reward_redemption.add:2" ||
		subs[7] != "channel.bits.use:1" ||
		subs[8] != "channel.chat.notification:1" ||
		subs[9] != "automod.message.hold:2" ||
		subs[10] != "automod.message.update:2" ||
		subs[11] != "stream.online:1" ||
		subs[12] != "stream.offline:1" ||
		subs[13] != "channel.raid:1" {
		t.Fatalf("expected 14 subscriptions, got %v", subs)
	}

	evMu.Lock()
	defer evMu.Unlock()
	if len(received) != 2 {
		t.Fatalf("expected 2 events from EventSub, got %d", len(received))
	}
	if received[0].Kind != chat.EventKindFollow || received[0].DisplayName != "TwitchFan" {
		t.Errorf("unexpected event[0]: %+v", received[0])
	}
	if received[1].Kind != chat.EventKindRedemption || received[1].RewardTitle != "Speak Message" || received[1].Text != "Read this aloud!" {
		t.Errorf("unexpected event[1]: %+v", received[1])
	}
	if len(liveStates) == 0 || !liveStates[0] || !conn.IsLive() {
		t.Errorf("expected stream.online to mark connector live, liveStates=%v isLive=%v", liveStates, conn.IsLive())
	}
}

func TestTwitchCheckChannelLiveHelixAndGQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	mux := http.NewServeMux()
	mux.HandleFunc("/helix/streams", func(w http.ResponseWriter, r *http.Request) {
		login := r.URL.Query().Get("user_login")
		w.Header().Set("Content-Type", "application/json")
		if login == "livechannel" {
			_, _ = w.Write([]byte(`{"data":[{"id":"stream-123","type":"live"}]}`))
		} else {
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	})
	mux.HandleFunc("/gql", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables struct {
				Login string `json:"login"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if body.Variables.Login == "gqllive" {
			_, _ = w.Write([]byte(`{"data":{"user":{"stream":{"id":"99999"}}}}`))
		} else {
			_, _ = w.Write([]byte(`{"data":{"user":{"stream":null}}}`))
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Anonymous GQL fallback
	conn := NewConnector(nil, nil, nil)
	conn.SetEventSubEndpoints("", srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.mu.Lock()
	conn.gqlURL = srv.URL + "/gql"
	conn.mu.Unlock()

	live, err := conn.checkChannelLive(ctx, "gqllive")
	if err != nil || !live {
		t.Fatalf("expected gqllive=true, got live=%v err=%v", live, err)
	}
	live, err = conn.checkChannelLive(ctx, "gqloffline")
	if err != nil || live {
		t.Fatalf("expected gqloffline=false, got live=%v err=%v", live, err)
	}

	// 2. Authenticated Helix /streams check
	memStore := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("test-client-id", memStore)
	_ = oauthMgr.SaveTokens(&TokenResponse{
		AccessToken:  "valid-access-token",
		RefreshToken: "valid-refresh-token",
		ExpiresIn:    3600,
	})
	conn.SetOAuthManager(oauthMgr)

	live, err = conn.checkChannelLive(ctx, "livechannel")
	if err != nil || !live {
		t.Fatalf("expected Helix livechannel=true, got live=%v err=%v", live, err)
	}

	// Also verify exported CheckLive method with channel configured
	conn.channel = "livechannel"
	conn.running = true
	isLiveNow, err := conn.CheckLive(ctx)
	if err != nil || !isLiveNow || !conn.IsLive() {
		t.Fatalf("expected CheckLive=true, got live=%v, isLive=%v, err=%v", isLiveNow, conn.IsLive(), err)
	}
}

func TestCheckUserFollowingAndTTLCache(t *testing.T) {
	t.Parallel()
	var apiHits int
	var aliceFollowing = true
	var mu sync.Mutex

	mux := http.NewServeMux()
	mux.HandleFunc("/validate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"1001","login":"mrpoundsign"}`))
	})
	mux.HandleFunc("/helix/channels/followers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		userID := r.URL.Query().Get("user_id")
		mu.Lock()
		apiHits++
		fol := aliceFollowing
		mu.Unlock()
		if userID == "2001" && fol {
			_, _ = w.Write([]byte(`{
				"data":[{"user_id":"2001","user_login":"alice","user_name":"Alice","followed_at":"2026-10-18T12:00:00Z"}],
				"pagination":{}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[],"pagination":{}}`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	memStore := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("test-client-id", memStore)
	_ = oauthMgr.SaveTokens(&TokenResponse{
		AccessToken:  "valid-access-token",
		RefreshToken: "valid-refresh-token",
		ExpiresIn:    3600,
	})

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauthMgr)
	conn.SetEventSubEndpoints("", srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.SetFollowerCacheTTL(50 * time.Millisecond)

	conn.mu.Lock()
	conn.running = true
	conn.channel = "mrpoundsign"
	conn.mu.Unlock()

	ctx := context.Background()

	// 1. First check hits Helix API -> true
	ok, err := conn.CheckUserFollowing(ctx, "2001", "alice")
	if err != nil || !ok {
		t.Fatalf("expected alice to be following, got ok=%v err=%v", ok, err)
	}
	// 2. Second check within TTL uses cache -> 0 new API hits
	ok, err = conn.CheckUserFollowing(ctx, "2001", "alice")
	if err != nil || !ok {
		t.Fatalf("expected cached alice to be following, got ok=%v err=%v", ok, err)
	}
	mu.Lock()
	if apiHits != 1 {
		t.Fatalf("expected 1 API hit within TTL, got %d", apiHits)
	}
	// 3. Simulate Alice unfollowing and TTL expiring -> re-queries API and returns false
	aliceFollowing = false
	mu.Unlock()

	time.Sleep(60 * time.Millisecond)
	ok, err = conn.CheckUserFollowing(ctx, "2001", "alice")
	if err != nil || ok {
		t.Fatalf("expected unfollowed alice after TTL expiry to return false, got ok=%v err=%v", ok, err)
	}
}

func TestParseEventSubChatNotifications(t *testing.T) {
	t.Parallel()
	// 1. Watch Streak via channel.chat.notification
	streakRaw := json.RawMessage(`{
		"broadcaster_user_id": "1001",
		"broadcaster_user_login": "mrpoundsign",
		"BroadcasterUserName": "MrPoundSign",
		"chatter_user_id": "2002",
		"chatter_user_login": "wifestreamer",
		"chatter_user_name": "WifeStreamer",
		"message_id": "notif-streak-99",
		"notice_type": "watch_streak",
		"message": {"text": "Never missed a stream!"},
		"watch_streak": {
			"streak_count": 7,
			"channel_points_awarded": 500
		}
	}`)
	ev, err := ParseEventSubNotification("channel.chat.notification", "env-1", streakRaw, "mrpoundsign")
	if err != nil || ev == nil {
		t.Fatalf("ParseEventSubNotification(watch_streak) err=%v ev=%v", err, ev)
	}
	if ev.Kind != chat.EventKindWatchStreak || ev.ID != "notif-streak-99" || ev.Count != 7 || ev.Amount != 500 || ev.Text != "Never missed a stream!" {
		t.Errorf("unexpected watch_streak event: %+v", ev)
	}

	// 2. Charity Donation via channel.chat.notification
	charityRaw := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "3003",
		"chatter_user_login": "kindviewer",
		"chatter_user_name": "KindViewer",
		"message_id": "notif-charity-1",
		"notice_type": "charity_donation",
		"message": {"text": "Great cause!"},
		"charity_donation": {
			"charity_name": "Direct Relief",
			"amount": {
				"value": 5000,
				"decimal_places": 2,
				"currency": "USD"
			}
		}
	}`)
	cEv, err := ParseEventSubNotification("channel.chat.notification", "env-2", charityRaw, "mrpoundsign")
	if err != nil || cEv == nil {
		t.Fatalf("ParseEventSubNotification(charity_donation) err=%v ev=%v", err, cEv)
	}
	if cEv.Kind != chat.EventKindCharityDonation || cEv.Amount != 50 || cEv.Currency != "USD" || cEv.RewardTitle != "Direct Relief" {
		t.Errorf("unexpected charity_donation event: %+v", cEv)
	}

	// 3. Chat Message + Emote + Cheer via channel.chat.message
	chatMsgRaw := json.RawMessage(`{
		"broadcaster_user_id": "1001",
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "4004",
		"chatter_user_login": "alice",
		"chatter_user_name": "Alice",
		"message_id": "msg-uuid-123",
		"message_type": "text",
		"message": {
			"text": "Hello Kappa cheer100",
			"fragments": [
				{"type": "text", "text": "Hello "},
				{"type": "emote", "text": "Kappa", "emote": {"id": "25"}},
				{"type": "text", "text": " cheer100"}
			]
		},
		"badges": [{"set_id": "subscriber", "id": "1"}],
		"cheer": {"bits": 100}
	}`)
	mEv, err := ParseEventSubNotification("channel.chat.message", "env-3", chatMsgRaw, "mrpoundsign")
	if err != nil || mEv == nil {
		t.Fatalf("ParseEventSubNotification(channel.chat.message) err=%v ev=%v", err, mEv)
	}
	if mEv.ID != "msg-uuid-123" || mEv.Kind != chat.EventKindCheer || mEv.Amount != 100 || len(mEv.EmoteSpans) != 1 || mEv.EmoteSpans[0].Name != "Kappa" {
		t.Errorf("unexpected channel.chat.message event: %+v", mEv)
	}

	// 3b. Chat Message with Reply + Mention fragment via channel.chat.message
	replyChatRaw := json.RawMessage(`{
		"broadcaster_user_id": "1001",
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "4005",
		"chatter_user_login": "bob",
		"chatter_user_name": "Bob",
		"message_id": "msg-uuid-reply-1",
		"message_type": "text",
		"message": {
			"text": "@Alice hey there @Charlie",
			"fragments": [
				{"type": "mention", "text": "@Alice", "mention": {"user_id": "4004", "user_login": "alice", "user_name": "Alice"}},
				{"type": "text", "text": " hey there @Charlie"}
			]
		},
		"reply": {
			"parent_message_id": "msg-uuid-123",
			"parent_user_id": "4004",
			"parent_user_login": "alice",
			"parent_user_name": "Alice",
			"parent_message_body": "Hello Kappa cheer100"
		}
	}`)
	rChatEv, err := ParseEventSubNotification("channel.chat.message", "env-3b", replyChatRaw, "mrpoundsign")
	if err != nil || rChatEv == nil {
		t.Fatalf("ParseEventSubNotification(reply channel.chat.message) err=%v ev=%v", err, rChatEv)
	}
	if !rChatEv.IsReply || rChatEv.ReplyToUser != "alice" {
		t.Errorf("expected IsReply=true, ReplyToUser='alice', got IsReply=%v ReplyToUser=%q", rChatEv.IsReply, rChatEv.ReplyToUser)
	}
	if len(rChatEv.Mentions) != 2 || rChatEv.Mentions[0] != "alice" || rChatEv.Mentions[1] != "Charlie" {
		t.Errorf("expected Mentions=['alice', 'Charlie'], got %v", rChatEv.Mentions)
	}

	// 4. Moderation events via ParseEventSubModeration
	delMod, err := ParseEventSubModeration("channel.chat.message_delete", json.RawMessage(`{"broadcaster_user_login":"mrpoundsign","message_id":"msg-uuid-123"}`), "mrpoundsign")
	if err != nil || delMod == nil || delMod.Action != chat.ModActionDeleteMessage || delMod.TargetMessageID != "msg-uuid-123" {
		t.Errorf("unexpected message_delete mod event: %+v err=%v", delMod, err)
	}
	banMod, err := ParseEventSubModeration("channel.chat.clear_user_messages", json.RawMessage(`{"broadcaster_user_login":"mrpoundsign","target_user_id":"12345","target_user_login":"troll"}`), "mrpoundsign")
	if err != nil || banMod == nil || banMod.Action != chat.ModActionBanUser || banMod.TargetUserID != "12345" || banMod.TargetUserName != "troll" {
		t.Errorf("unexpected clear_user_messages mod event: %+v err=%v", banMod, err)
	}
	clearMod, err := ParseEventSubModeration("channel.chat.clear", json.RawMessage(`{"broadcaster_user_login":"mrpoundsign"}`), "mrpoundsign")
	if err != nil || clearMod == nil || clearMod.Action != chat.ModActionClearChat {
		t.Errorf("unexpected chat.clear mod event: %+v err=%v", clearMod, err)
	}
}

func TestParseEventSubBitsUseAndAutomaticRedemptions(t *testing.T) {
	t.Parallel()
	// 1. channel.bits.use regular cheer is skipped (handled by channel.chat.message)
	cheerSkipRaw := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"user_id": "10",
		"user_login": "cheerer",
		"user_name": "Cheerer",
		"bits": 100,
		"type": "cheer",
		"message": {"text": "cheer100 hype"}
	}`)
	ev, err := ParseEventSubNotification("channel.bits.use", "bu-1", cheerSkipRaw, "mrpoundsign")
	if err != nil || ev != nil {
		t.Fatalf("expected nil event for channel.bits.use type=cheer, got ev=%+v err=%v", ev, err)
	}

	// 2. channel.bits.use Power-Up (celebration, gigantify_an_emote, message_effect) & combo
	powerUpCases := []struct {
		name     string
		payload  string
		wantItem string
		wantBits int
	}{
		{
			name:     "celebration",
			payload:  `{"broadcaster_user_login":"mrpoundsign","user_id":"11","user_login":"bob","user_name":"Bob","bits":500,"type":"power_up","power_up":{"type":"celebration"},"message":{"text":"Woohoo!"}}`,
			wantItem: "On-Screen Celebration",
			wantBits: 500,
		},
		{
			name:     "gigantify",
			payload:  `{"broadcaster_user_login":"mrpoundsign","user_id":"12","user_login":"alice","user_name":"Alice","bits":300,"type":"power_up","power_up":{"type":"gigantify_an_emote"},"message":{"text":"Kappa"}}`,
			wantItem: "Gigantified Emote",
			wantBits: 300,
		},
		{
			name:     "combo",
			payload:  `{"broadcaster_user_login":"mrpoundsign","user_id":"13","user_login":"carol","user_name":"Carol","bits":50,"type":"combo"}`,
			wantItem: "Bits Combo",
			wantBits: 50,
		},
	}
	for _, tc := range powerUpCases {
		t.Run(tc.name, func(t *testing.T) {
			pev, pErr := ParseEventSubNotification("channel.bits.use", "bu-"+tc.name, json.RawMessage(tc.payload), "mrpoundsign")
			if pErr != nil || pev == nil {
				t.Fatalf("ParseEventSubNotification(channel.bits.use): err=%v ev=%+v", pErr, pev)
			}
			if pev.Kind != chat.EventKindCheer || pev.ItemName != tc.wantItem || pev.RewardTitle != tc.wantItem || pev.Count != tc.wantBits || pev.Currency != "bits" {
				t.Fatalf("unexpected power-up event: %+v", pev)
			}
		})
	}

	// 3. channel.channel_points_automatic_reward_redemption.add v2
	autoRaw := json.RawMessage(`{
		"id": "auto-red-99",
		"broadcaster_user_login": "mrpoundsign",
		"user_id": "20",
		"user_login": "viewer",
		"user_name": "Viewer",
		"user_input": "Notice me!",
		"redeemed_at": "2026-10-19T12:10:00Z",
		"reward": {"type": "send_highlighted_message", "channel_points": 300}
	}`)
	aEv, err := ParseEventSubNotification("channel.channel_points_automatic_reward_redemption.add", "env-auto-1", autoRaw, "mrpoundsign")
	if err != nil || aEv == nil {
		t.Fatalf("ParseEventSubNotification(automatic_reward): err=%v ev=%+v", err, aEv)
	}
	if aEv.ID != "auto-red-99" || aEv.Kind != chat.EventKindRedemption || aEv.RewardTitle != "Highlight My Message" || aEv.Amount != 300 || aEv.Currency != "points" || aEv.Text != "Notice me!" {
		t.Fatalf("unexpected automatic redemption event: %+v", aEv)
	}

	// 4. Leading whitespace in bits.use and automatic_reward_redemption rebases EmoteSpans
	bitsLeadRaw := json.RawMessage(`{
		"broadcaster_user_id": "1001",
		"broadcaster_user_login": "mrpoundsign",
		"user_id": "14",
		"user_login": "dave",
		"user_name": "Dave",
		"bits": 100,
		"type": "power_up",
		"power_up": {"type": "message_effect"},
		"message": {
			"text": " mrpouEnhance hello",
			"fragments": [
				{"type": "text", "text": " "},
				{"type": "emote", "text": "mrpouEnhance", "emote": {"id": "e1", "owner_id": "1001"}},
				{"type": "text", "text": " hello"}
			]
		}
	}`)
	bLeadEv, err := ParseEventSubNotification("channel.bits.use", "bu-lead-1", bitsLeadRaw, "mrpoundsign")
	if err != nil || bLeadEv == nil {
		t.Fatalf("ParseEventSubNotification(channel.bits.use leading space): err=%v ev=%+v", err, bLeadEv)
	}
	if bLeadEv.Text != "mrpouEnhance hello" {
		t.Fatalf("bLeadEv.Text = %q, want %q", bLeadEv.Text, "mrpouEnhance hello")
	}
	if len(bLeadEv.EmoteSpans) != 1 || bLeadEv.EmoteSpans[0].Start != 0 || bLeadEv.EmoteSpans[0].End != 12 {
		t.Fatalf("expected rebased bits.use EmoteSpans [0,12), got %+v", bLeadEv.EmoteSpans)
	}

	autoLeadRaw := json.RawMessage(`{
		"id": "auto-lead-1",
		"broadcaster_user_id": "1001",
		"broadcaster_user_login": "mrpoundsign",
		"user_id": "21",
		"user_login": "eve",
		"user_name": "Eve",
		"user_input": " mrpouEnhance hello ",
		"reward": {"type": "send_highlighted_message", "channel_points": 300},
		"message": {
			"text": " mrpouEnhance hello ",
			"fragments": [
				{"type": "text", "text": " "},
				{"type": "emote", "text": "mrpouEnhance", "emote": {"id": "e1", "owner_id": "1001"}},
				{"type": "text", "text": " hello "}
			]
		}
	}`)
	aLeadEv, err := ParseEventSubNotification("channel.channel_points_automatic_reward_redemption.add", "env-auto-lead", autoLeadRaw, "mrpoundsign")
	if err != nil || aLeadEv == nil {
		t.Fatalf("ParseEventSubNotification(auto_redemption leading space): err=%v ev=%+v", err, aLeadEv)
	}
	if aLeadEv.Text != "mrpouEnhance hello" {
		t.Fatalf("aLeadEv.Text = %q, want %q", aLeadEv.Text, "mrpouEnhance hello")
	}
	if len(aLeadEv.EmoteSpans) != 1 || aLeadEv.EmoteSpans[0].Start != 0 || aLeadEv.EmoteSpans[0].End != 12 {
		t.Fatalf("expected rebased automatic redemption EmoteSpans [0,12), got %+v", aLeadEv.EmoteSpans)
	}
}

func TestEventSubDeduplicatesAutomaticRewardsAndPowerUps(t *testing.T) {
	t.Parallel()
	runDedupScenario := func(t *testing.T, rejectNewSubs bool) []*chat.Event {
		t.Helper()
		var subMu sync.Mutex
		var subsDone int
		expectedSubs := 13

		mux := http.NewServeMux()
		mux.HandleFunc("/validate", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"user_id":"9999","login":"mrpoundsign"}`))
		})
		mux.HandleFunc("/helix/eventsub/subscriptions", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Type string `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			subMu.Lock()
			subsDone++
			subMu.Unlock()
			if rejectNewSubs && (body.Type == "channel.bits.use" || body.Type == "channel.channel_points_automatic_reward_redemption.add") {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"missing scope"}`))
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"enabled"}]}`))
		})
		mux.Handle("/ws", websocket.Handler(func(conn *websocket.Conn) {
			defer func() { _ = conn.Close() }()
			_ = websocket.Message.Send(conn, `{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":10}}}`)

			deadline := time.Now().Add(800 * time.Millisecond)
			for time.Now().Before(deadline) {
				subMu.Lock()
				n := subsDone
				subMu.Unlock()
				if n >= expectedSubs {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}

			// Send channel.chat.message for highlighted + power-up
			_ = websocket.Message.Send(conn, `{
				"metadata":{"message_id":"m-hl","message_type":"notification","subscription_type":"channel.chat.message"},
				"payload":{"subscription":{"type":"channel.chat.message","version":"1"},"event":{"broadcaster_user_login":"mrpoundsign","chatter_user_id":"1","chatter_user_login":"alice","chatter_user_name":"Alice","message_id":"chat-hl","message_type":"channel_points_highlighted","message":{"text":"Hi!"}}}
			}`)
			_ = websocket.Message.Send(conn, `{
				"metadata":{"message_id":"m-pu","message_type":"notification","subscription_type":"channel.chat.message"},
				"payload":{"subscription":{"type":"channel.chat.message","version":"1"},"event":{"broadcaster_user_login":"mrpoundsign","chatter_user_id":"1","chatter_user_login":"alice","chatter_user_name":"Alice","message_id":"chat-pu","message_type":"power_ups_gigantified_emote","message":{"text":"Kappa"}}}
			}`)
			if !rejectNewSubs {
				_ = websocket.Message.Send(conn, `{
					"metadata":{"message_id":"m-auto","message_type":"notification","subscription_type":"channel.channel_points_automatic_reward_redemption.add"},
					"payload":{"subscription":{"type":"channel.channel_points_automatic_reward_redemption.add","version":"2"},"event":{"id":"auto-1","broadcaster_user_login":"mrpoundsign","user_id":"1","user_login":"alice","user_name":"Alice","user_input":"Hi!","reward":{"type":"send_highlighted_message","channel_points":300}}}
				}`)
				_ = websocket.Message.Send(conn, `{
					"metadata":{"message_id":"m-bits","message_type":"notification","subscription_type":"channel.bits.use"},
					"payload":{"subscription":{"type":"channel.bits.use","version":"1"},"event":{"broadcaster_user_login":"mrpoundsign","user_id":"1","user_login":"alice","user_name":"Alice","bits":300,"type":"power_up","power_up":{"type":"gigantify_an_emote"},"message":{"text":"Kappa"}}}
				}`)
			}
			time.Sleep(120 * time.Millisecond)
		}))

		srv := httptest.NewServer(mux)
		defer srv.Close()

		store := secrets.NewMemoryStore()
		oauth := NewOAuthManager("cid", store)
		_ = oauth.SaveTokens(&TokenResponse{AccessToken: "tok", ExpiresIn: 3600})

		var mu sync.Mutex
		var got []*chat.Event
		conn := NewConnector(func(ev *chat.Event) {
			mu.Lock()
			got = append(got, ev)
			mu.Unlock()
		}, nil, nil)
		conn.SetOAuthManager(oauth)
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
		conn.SetEventSubEndpoints(wsURL, srv.URL+"/helix", srv.URL+"/validate", srv.Client())
		conn.mu.Lock()
		conn.running = true
		conn.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		go func() {
			_, _ = conn.connectAndStreamEventSub(ctx, wsURL, "mrpoundsign")
		}()

		deadline := time.Now().Add(800 * time.Millisecond)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(got)
			mu.Unlock()
			if n >= 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(60 * time.Millisecond)
		cancel()

		mu.Lock()
		defer mu.Unlock()
		return append([]*chat.Event(nil), got...)
	}

	// Active subscriptions: chat.message duplicates are suppressed, yielding exactly 2 events (auto redemption + bits power-up).
	activeEvents := runDedupScenario(t, false)
	if len(activeEvents) != 2 {
		t.Fatalf("expected 2 deduplicated events when dedicated subscriptions active, got %d (%+v)", len(activeEvents), activeEvents)
	}
	if activeEvents[0].Kind != chat.EventKindRedemption || activeEvents[0].Amount != 300 {
		t.Fatalf("expected automatic redemption with cost 300, got %+v", activeEvents[0])
	}
	if activeEvents[1].Kind != chat.EventKindCheer || activeEvents[1].ItemName != "Gigantified Emote" {
		t.Fatalf("expected bits power-up cheer, got %+v", activeEvents[1])
	}

	// Fallback when dedicated subscriptions fail: chat.message frames are emitted so events aren't lost.
	fallbackEvents := runDedupScenario(t, true)
	if len(fallbackEvents) != 2 {
		t.Fatalf("expected 2 fallback events when dedicated subscriptions fail, got %d", len(fallbackEvents))
	}
}

func TestEventSub401RefreshesAndRetriesSubscriptions(t *testing.T) {
	t.Parallel()
	var refreshCount atomic.Int32
	var subMu sync.Mutex
	var authedSubs int

	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "refreshed-access-token",
			RefreshToken: "refreshed-refresh-token",
			ExpiresIn:    3600,
		})
	})
	mux.HandleFunc("/validate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"9999","login":"mrpoundsign"}`))
	})
	mux.HandleFunc("/helix/eventsub/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer refreshed-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Unauthorized","status":401,"message":"Invalid OAuth token"}`))
			return
		}
		subMu.Lock()
		authedSubs++
		subMu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"enabled"}]}`))
	})
	mux.Handle("/ws", websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()
		_ = websocket.Message.Send(conn, `{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":10}}}`)
		time.Sleep(250 * time.Millisecond)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("cid", store)
	oauthMgr.SetEndpoints(srv.URL+"/device", srv.URL+"/token")
	_ = oauthMgr.SaveTokens(&TokenResponse{
		AccessToken:  "stale-access-token",
		RefreshToken: "refresh-1",
		ExpiresIn:    3600,
	})
	_ = store.Set(SecretTwitchUserID, "9999")
	_ = store.Set(SecretTwitchUserLogin, "mrpoundsign")

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauthMgr)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	conn.SetEventSubEndpoints(wsURL, srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.mu.Lock()
	conn.running = true
	conn.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go func() {
		_, _ = conn.connectAndStreamEventSub(ctx, wsURL, "mrpoundsign")
	}()

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		subMu.Lock()
		n := authedSubs
		subMu.Unlock()
		if n >= 14 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	if refreshCount.Load() != 1 {
		t.Fatalf("expected 1 token refresh on 401 subscription, got %d", refreshCount.Load())
	}
	subMu.Lock()
	defer subMu.Unlock()
	if authedSubs != 14 {
		t.Fatalf("expected all 14 subscriptions to succeed after token refresh, got %d", authedSubs)
	}
}

func TestEventSubKeepaliveReadDeadlineTriggersDisconnect(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/helix/eventsub/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"enabled"}]}`))
	})
	mux.Handle("/ws", websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()
		_ = websocket.Message.Send(conn, `{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":1}}}`)
		// Stay silent past keepalive timeout + grace
		time.Sleep(3 * time.Second)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("cid", store)
	_ = oauthMgr.SaveTokens(&TokenResponse{AccessToken: "tok", RefreshToken: "ref", ExpiresIn: 3600})
	_ = store.Set(SecretTwitchUserID, "9999")
	_ = store.Set(SecretTwitchUserLogin, "mrpoundsign")

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauthMgr)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	conn.SetEventSubEndpoints(wsURL, srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.SetEventSubKeepaliveGrace(20 * time.Millisecond)
	conn.mu.Lock()
	conn.running = true
	conn.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	start := time.Now()
	_, err := conn.connectAndStreamEventSub(ctx, wsURL, "mrpoundsign")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected keepalive deadline error, got nil")
	}
	if ctx.Err() != nil {
		t.Fatalf("expected read deadline error before context deadline, got ctx.Err()=%v err=%v", ctx.Err(), err)
	}
	if elapsed < 800*time.Millisecond {
		t.Fatalf("expected deadline wait around ~1.02s, returned too fast in %v", elapsed)
	}
}

func TestEventSubRevocationAuthorizationRevoked(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"Invalid refresh token"}`))
	})
	mux.HandleFunc("/helix/eventsub/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"enabled"}]}`))
	})
	mux.Handle("/ws", websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()
		_ = websocket.Message.Send(conn, `{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":10}}}`)
		time.Sleep(40 * time.Millisecond)
		_ = websocket.Message.Send(conn, `{"metadata":{"message_id":"r-1","message_type":"revocation"},"payload":{"subscription":{"id":"sub-1","type":"channel.chat.message","status":"authorization_revoked"}}}`)
		time.Sleep(200 * time.Millisecond)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("cid", store)
	oauthMgr.SetEndpoints(srv.URL+"/device", srv.URL+"/token")
	_ = oauthMgr.SaveTokens(&TokenResponse{AccessToken: "tok", RefreshToken: "ref", ExpiresIn: 3600})
	_ = store.Set(SecretTwitchUserID, "9999")
	_ = store.Set(SecretTwitchUserLogin, "mrpoundsign")

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauthMgr)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	conn.SetEventSubEndpoints(wsURL, srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.mu.Lock()
	conn.running = true
	conn.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err := conn.connectAndStreamEventSub(ctx, wsURL, "mrpoundsign")
	if err == nil || !strings.Contains(err.Error(), "authorization_revoked") {
		t.Fatalf("expected authorization_revoked error, got %v", err)
	}
	if oauthMgr.HasToken() {
		t.Fatal("expected tokens to be cleared after permanent revocation")
	}
}

func TestCheckChannelLive401RefreshesAndRetries(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "fresh-tok",
			RefreshToken: "fresh-ref",
			ExpiresIn:    3600,
		})
	})
	mux.HandleFunc("/helix/streams", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fresh-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"stream-123","type":"live"}]}`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("cid", store)
	oauthMgr.SetEndpoints(srv.URL+"/device", srv.URL+"/token")
	_ = oauthMgr.SaveTokens(&TokenResponse{
		AccessToken:  "expired-tok",
		RefreshToken: "ref-1",
		ExpiresIn:    3600,
	})

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauthMgr)
	conn.SetEventSubEndpoints("", srv.URL+"/helix", srv.URL+"/validate", srv.Client())

	live, err := conn.checkChannelLive(context.Background(), "mrpoundsign")
	if err != nil || !live {
		t.Fatalf("expected checkChannelLive to succeed after 401 refresh, got live=%v err=%v", live, err)
	}
}

func TestParseEventSubBotBadgeSignal(t *testing.T) {
	t.Parallel()
	botMsgJSON := json.RawMessage(`{
		"broadcaster_user_id": "9999",
		"broadcaster_user_login": "mrpoundsign",
		"broadcaster_user_name": "MrPoundSign",
		"chatter_user_id": "bot-42",
		"chatter_user_login": "customchannelbot",
		"chatter_user_name": "CustomChannelBot",
		"message_id": "msg-es-bot-1",
		"message_type": "text",
		"message": {"text": "Stream command output", "fragments": []},
		"badges": [{"set_id": "moderator", "id": "1"}, {"set_id": "bot-badge", "id": "1"}]
	}`)

	botEv, err := ParseEventSubNotification("channel.chat.message", "msg-es-bot-1", botMsgJSON, "mrpoundsign")
	if err != nil {
		t.Fatalf("ParseEventSubNotification(bot): %v", err)
	}
	if botEv == nil || !botEv.IsBotSignal {
		t.Fatalf("expected IsBotSignal=true for bot-badge chatter, got %+v", botEv)
	}

	humanMsgJSON := json.RawMessage(`{
		"broadcaster_user_id": "9999",
		"broadcaster_user_login": "mrpoundsign",
		"broadcaster_user_name": "MrPoundSign",
		"chatter_user_id": "user-7",
		"chatter_user_login": "regularchatter",
		"chatter_user_name": "RegularChatter",
		"message_id": "msg-es-human-1",
		"message_type": "text",
		"message": {"text": "Hey everyone!", "fragments": []},
		"badges": [{"set_id": "subscriber", "id": "6"}]
	}`)

	humanEv, err := ParseEventSubNotification("channel.chat.message", "msg-es-human-1", humanMsgJSON, "mrpoundsign")
	if err != nil {
		t.Fatalf("ParseEventSubNotification(human): %v", err)
	}
	if humanEv == nil || humanEv.IsBotSignal {
		t.Fatalf("expected IsBotSignal=false for non-bot chatter, got %+v", humanEv)
	}
}

func TestParseEventSubUserColorAndLookupAvatarURL(t *testing.T) {
	t.Parallel()
	msgJSON := json.RawMessage(`{
		"broadcaster_user_id": "9999",
		"broadcaster_user_login": "mrpoundsign",
		"broadcaster_user_name": "MrPoundSign",
		"chatter_user_id": "user-99",
		"chatter_user_login": "neonchatter",
		"chatter_user_name": "NeonChatter",
		"color": "#9146FF",
		"message_id": "msg-es-color-1",
		"message_type": "text",
		"message": {"text": "Hello!", "fragments": []},
		"badges": []
	}`)
	ev, err := ParseEventSubNotification("channel.chat.message", "msg-es-color-1", msgJSON, "mrpoundsign")
	if err != nil {
		t.Fatalf("ParseEventSubNotification: %v", err)
	}
	if ev.UserColor != "#9146ff" {
		t.Fatalf("ev.UserColor = %q, want #9146ff", ev.UserColor)
	}

	var gqlHits int
	var helixHits int
	mux := http.NewServeMux()
	mux.HandleFunc("/gql", func(w http.ResponseWriter, r *http.Request) {
		gqlHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"user":{"id":"u1","login":"anonuser","displayName":"AnonUser","profileImageURL":"https://cdn.test/gql-avatar.png"}}}`))
	})
	mux.HandleFunc("/helix/users", func(w http.ResponseWriter, r *http.Request) {
		helixHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"u2","login":"helixuser","display_name":"HelixUser","profile_image_url":"https://cdn.test/helix-avatar.png"}]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Anonymous GQL fallback + caching
	conn := NewConnector(nil, nil, nil)
	conn.SetEventSubEndpoints("", srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.mu.Lock()
	conn.gqlURL = srv.URL + "/gql"
	conn.mu.Unlock()

	got := conn.LookupAvatarURL(context.Background(), "@AnonUser")
	if got != "https://cdn.test/gql-avatar.png" {
		t.Fatalf("GQL LookupAvatarURL = %q", got)
	}
	gotCached := conn.LookupAvatarURL(context.Background(), "anonuser")
	if gotCached != got || gqlHits != 1 {
		t.Fatalf("expected cached GQL hit=1, gotHits=%d url=%q", gqlHits, gotCached)
	}

	// 2. Authenticated Helix lookup + caching
	memStore := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("test-client-id", memStore)
	_ = oauthMgr.SaveTokens(&TokenResponse{AccessToken: "tok", RefreshToken: "ref", ExpiresIn: 3600})
	conn.SetOAuthManager(oauthMgr)

	gotHelix := conn.LookupAvatarURL(context.Background(), "helixuser")
	if gotHelix != "https://cdn.test/helix-avatar.png" || helixHits != 1 {
		t.Fatalf("Helix LookupAvatarURL = %q (hits=%d)", gotHelix, helixHits)
	}
}

func TestParseEventSubOutgoingRaidAndReplyText(t *testing.T) {
	t.Parallel()
	t.Run("outgoing_raid", func(t *testing.T) {
		raidJSON := json.RawMessage(`{
			"from_broadcaster_user_id": "9999",
			"from_broadcaster_user_login": "mrpoundsign",
			"from_broadcaster_user_name": "MrPoundSign",
			"to_broadcaster_user_id": "4242",
			"to_broadcaster_user_login": "targetstreamer",
			"to_broadcaster_user_name": "TargetStreamer",
			"viewers": 77
		}`)
		ev, err := ParseEventSubNotification("channel.raid", "raid-1", raidJSON, "mrpoundsign")
		if err != nil {
			t.Fatalf("ParseEventSubNotification(channel.raid): %v", err)
		}
		if ev == nil || ev.Kind != chat.EventKindOutgoingRaid {
			t.Fatalf("expected EventKindOutgoingRaid, got %+v", ev)
		}
		if ev.UserName != "targetstreamer" || ev.DisplayName != "TargetStreamer" || ev.UserID != "4242" {
			t.Errorf("unexpected target fields: %+v", ev)
		}
		if ev.Amount != 0 || ev.Count != 77 {
			t.Errorf("unexpected raid viewer count: Count=%d Amount=%v", ev.Count, ev.Amount)
		}
	})

	t.Run("reply_message_body", func(t *testing.T) {
		msgJSON := json.RawMessage(`{
			"broadcaster_user_id": "9999",
			"broadcaster_user_login": "mrpoundsign",
			"broadcaster_user_name": "MrPoundSign",
			"chatter_user_id": "user-2",
			"chatter_user_login": "replier",
			"chatter_user_name": "Replier",
			"message_id": "msg-reply-1",
			"message_type": "text",
			"message": {"text": "Right back at you!", "fragments": []},
			"reply": {
				"parent_message_id": "parent-1",
				"parent_message_body": "How is the stream?",
				"parent_user_id": "user-1",
				"parent_user_login": "origuser",
				"parent_user_name": "OrigUser"
			},
			"badges": []
		}`)
		ev, err := ParseEventSubNotification("channel.chat.message", "msg-reply-1", msgJSON, "mrpoundsign")
		if err != nil {
			t.Fatalf("ParseEventSubNotification(channel.chat.message): %v", err)
		}
		if !ev.IsReply || ev.ReplyToUser != "origuser" || ev.ReplyToText != "How is the stream?" {
			t.Fatalf("unexpected reply metadata: %+v", ev)
		}
	})

	t.Run("ctcp action /me message strips framing and shifts emotes", func(t *testing.T) {
		msgJSON := json.RawMessage(`{
			"broadcaster_user_id": "100",
			"broadcaster_user_login": "mrpoundsign",
			"chatter_user_id": "200",
			"chatter_user_login": "octothorpebot",
			"chatter_user_name": "OctothorpeBot",
			"message_id": "msg-action-1",
			"message": {
				"text": "\u0001ACTION says \"Hello everyone!\" Kappa\u0001",
				"fragments": [
					{"type": "text", "text": "\u0001ACTION says \"Hello everyone!\" "},
					{"type": "emote", "text": "Kappa", "emote": {"id": "25"}},
					{"type": "text", "text": "\u0001"}
				]
			},
			"badges": [{"set_id": "moderator", "id": "1"}]
		}`)
		ev, err := ParseEventSubNotification("channel.chat.message", "msg-action-1", msgJSON, "mrpoundsign")
		if err != nil {
			t.Fatalf("ParseEventSubNotification(channel.chat.message): %v", err)
		}
		if !ev.IsAction {
			t.Fatalf("expected IsAction=true, got false")
		}
		if ev.Kind != chat.EventKindMessage {
			t.Fatalf("expected Kind=message, got %q", ev.Kind)
		}
		wantText := `says "Hello everyone!" Kappa`
		if ev.Text != wantText {
			t.Fatalf("ev.Text = %q, want %q", ev.Text, wantText)
		}
		if len(ev.EmoteSpans) != 1 || ev.EmoteSpans[0].Start != 23 || ev.EmoteSpans[0].End != 28 || ev.EmoteSpans[0].ID != "25" {
			t.Fatalf("unexpected shifted EmoteSpans: %+v", ev.EmoteSpans)
		}
	})

	t.Run("ctcp action /me with unframed fragments preserves body-relative emotes", func(t *testing.T) {
		msgJSON := json.RawMessage(`{
			"broadcaster_user_id": "100",
			"broadcaster_user_login": "mrpoundsign",
			"chatter_user_id": "201",
			"chatter_user_login": "viewer",
			"chatter_user_name": "Viewer",
			"message_id": "msg-action-unframed-1",
			"message": {
				"text": "\u0001ACTION waves Kappa\u0001",
				"fragments": [
					{"type": "text", "text": "waves "},
					{"type": "emote", "text": "Kappa", "emote": {"id": "25"}}
				]
			},
			"badges": []
		}`)
		ev, err := ParseEventSubNotification("channel.chat.message", "msg-action-unframed-1", msgJSON, "mrpoundsign")
		if err != nil {
			t.Fatalf("ParseEventSubNotification(channel.chat.message): %v", err)
		}
		if !ev.IsAction || ev.Text != "waves Kappa" {
			t.Fatalf("unexpected action event: isAction=%v text=%q", ev.IsAction, ev.Text)
		}
		if len(ev.EmoteSpans) != 1 || ev.EmoteSpans[0].Start != 6 || ev.EmoteSpans[0].End != 11 || ev.EmoteSpans[0].ID != "25" {
			t.Fatalf("unexpected unshifted EmoteSpans: %+v", ev.EmoteSpans)
		}
	})

	t.Run("populates OwnerID for global and channel emotes", func(t *testing.T) {
		msgJSON := json.RawMessage(`{
			"broadcaster_user_id": "1001",
			"broadcaster_user_login": "mrpoundsign",
			"chatter_user_id": "202",
			"chatter_user_login": "viewer",
			"chatter_user_name": "Viewer",
			"message_id": "msg-owner-id-1",
			"message": {
				"text": "Kappa mrpouEnhance",
				"fragments": [
					{"type": "emote", "text": "Kappa", "emote": {"id": "25", "emote_set_id": "0", "owner_id": "0"}},
					{"type": "text", "text": " "},
					{"type": "emote", "text": "mrpouEnhance", "emote": {"id": "emotesv2_123", "emote_set_id": "99", "owner_id": "1001"}}
				]
			},
			"badges": []
		}`)
		ev, err := ParseEventSubNotification("channel.chat.message", "msg-owner-id-1", msgJSON, "mrpoundsign")
		if err != nil {
			t.Fatalf("ParseEventSubNotification(channel.chat.message): %v", err)
		}
		if len(ev.EmoteSpans) != 2 {
			t.Fatalf("expected 2 EmoteSpans, got %+v", ev.EmoteSpans)
		}
		if ev.EmoteSpans[0].OwnerID != "0" {
			t.Errorf("expected global emote OwnerID='0', got %q", ev.EmoteSpans[0].OwnerID)
		}
		if ev.EmoteSpans[1].OwnerID != "1001" {
			t.Errorf("expected channel emote OwnerID='1001', got %q", ev.EmoteSpans[1].OwnerID)
		}
	})
}

func TestEventSubChatAndModerationShareMetadataTimestamp(t *testing.T) {
	t.Parallel()
	chatTS := time.Date(2026, 12, 26, 19, 0, 0, 250000000, time.UTC)
	banTS := chatTS.Add(150 * time.Millisecond)

	mux := http.NewServeMux()
	mux.HandleFunc("/helix/eventsub/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[{"id":"sub-1","status":"enabled"}]}`))
	})
	mux.Handle("/ws", websocket.Handler(func(conn *websocket.Conn) {
		defer func() { _ = conn.Close() }()
		_ = websocket.Message.Send(conn, `{"metadata":{"message_id":"w-1","message_type":"session_welcome"},"payload":{"session":{"id":"sess-1","keepalive_timeout_seconds":10}}}`)
		time.Sleep(20 * time.Millisecond)
		_ = websocket.Message.Send(conn, fmt.Sprintf(`{"metadata":{"message_id":"n-1","message_type":"notification","message_timestamp":%q,"subscription_type":"channel.chat.message"},"payload":{"subscription":{"id":"sub-1","type":"channel.chat.message"},"event":{"broadcaster_user_login":"mrpoundsign","chatter_user_id":"42","chatter_user_login":"troll","chatter_user_name":"Troll","message_id":"msg-42","message":{"text":"hello","fragments":[{"type":"text","text":"hello"}]},"badges":[]}}}`, chatTS.Format(time.RFC3339Nano)))
		_ = websocket.Message.Send(conn, fmt.Sprintf(`{"metadata":{"message_id":"n-2","message_type":"notification","message_timestamp":%q,"subscription_type":"channel.chat.clear_user_messages"},"payload":{"subscription":{"id":"sub-2","type":"channel.chat.clear_user_messages"},"event":{"broadcaster_user_login":"mrpoundsign","target_user_id":"42","target_user_login":"troll"}}}`, banTS.Format(time.RFC3339Nano)))
		time.Sleep(150 * time.Millisecond)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	store := secrets.NewMemoryStore()
	oauthMgr := NewOAuthManager("cid", store)
	oauthMgr.SetEndpoints(srv.URL+"/device", srv.URL+"/token")
	_ = oauthMgr.SaveTokens(&TokenResponse{AccessToken: "tok", RefreshToken: "ref", ExpiresIn: 3600})
	_ = store.Set(SecretTwitchUserID, "9999")
	_ = store.Set(SecretTwitchUserLogin, "mrpoundsign")

	evCh := make(chan *chat.Event, 4)
	modCh := make(chan *chat.ModerationEvent, 4)
	conn := NewConnector(func(ev *chat.Event) { evCh <- ev }, func(ev *chat.ModerationEvent) { modCh <- ev }, nil)
	conn.SetOAuthManager(oauthMgr)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	conn.SetEventSubEndpoints(wsURL, srv.URL+"/helix", srv.URL+"/validate", srv.Client())
	conn.mu.Lock()
	conn.running = true
	conn.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		_, _ = conn.connectAndStreamEventSub(ctx, wsURL, "mrpoundsign")
	}()
	defer func() {
		cancel()
		<-doneCh
	}()

	var gotEv *chat.Event
	var gotMod *chat.ModerationEvent
	select {
	case gotEv = <-evCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for EventSub chat event")
	}
	select {
	case gotMod = <-modCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for EventSub moderation event")
	}
	if !gotEv.Timestamp.Equal(chatTS) {
		t.Fatalf("expected EventSub chat timestamp %v, got %v", chatTS, gotEv.Timestamp)
	}
	if !gotMod.Timestamp.Equal(banTS) {
		t.Fatalf("expected EventSub moderation timestamp %v, got %v", banTS, gotMod.Timestamp)
	}
}

func TestParseEventSubGiftSubConsolidation(t *testing.T) {
	t.Parallel()

	// 1. community_sub_gift emits a single EventKindGiftSub with total count
	communityRaw := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "100",
		"chatter_user_login": "generousgifter",
		"chatter_user_name": "GenerousGifter",
		"color": "#1E90FF",
		"message_id": "notif-comm-1",
		"notice_type": "community_sub_gift",
		"community_sub_gift": {
			"id": "cg-500",
			"total": 5,
			"sub_tier": "1000"
		}
	}`)
	commEv, err := ParseEventSubNotification("channel.chat.notification", "env-comm-1", communityRaw, "mrpoundsign")
	if err != nil || commEv == nil {
		t.Fatalf("ParseEventSubNotification(community_sub_gift) err=%v ev=%v", err, commEv)
	}
	if commEv.Kind != chat.EventKindGiftSub || commEv.Count != 5 || commEv.UserName != "generousgifter" || commEv.DisplayName != "GenerousGifter" || commEv.SubTier != "Tier 1" {
		t.Fatalf("unexpected community_sub_gift event: %+v", commEv)
	}

	// 2. sub_gift WITH community_gift_id maps to EventKindGiftRedemption even statelessly
	childRaw := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "100",
		"chatter_user_login": "generousgifter",
		"chatter_user_name": "GenerousGifter",
		"color": "#1E90FF",
		"badges": [{"set_id": "moderator", "id": "1"}],
		"message_id": "notif-child-1",
		"notice_type": "sub_gift",
		"sub_gift": {
			"duration_months": 1,
			"recipient_user_id": "201",
			"recipient_user_login": "luckyviewer",
			"recipient_user_name": "LuckyViewer",
			"sub_tier": "1000",
			"community_gift_id": "cg-500"
		}
	}`)
	childEv, err := ParseEventSubNotification("channel.chat.notification", "env-child-1", childRaw, "mrpoundsign")
	if err != nil || childEv == nil {
		t.Fatalf("ParseEventSubNotification(community sub_gift) err=%v ev=%v", err, childEv)
	}
	if childEv.Kind != chat.EventKindGiftRedemption || childEv.UserID != "201" || childEv.UserName != "luckyviewer" || childEv.DisplayName != "LuckyViewer" || childEv.Recipient != "GenerousGifter" || childEv.Count != 1 || childEv.SubTier != "Tier 1" {
		t.Fatalf("unexpected community sub_gift event: %+v", childEv)
	}
	if len(childEv.Roles) != 0 || childEv.UserColor != "" {
		t.Errorf("expected gifter roles/color not copied onto recipient redemption event, got roles=%v color=%q", childEv.Roles, childEv.UserColor)
	}

	// 3. Standalone sub_gift WITHOUT community_gift_id emits EventKindGiftSub (Count: 1)
	standaloneRaw := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "100",
		"chatter_user_login": "generousgifter",
		"chatter_user_name": "GenerousGifter",
		"message_id": "notif-solo-1",
		"notice_type": "sub_gift",
		"sub_gift": {
			"duration_months": 1,
			"recipient_user_id": "202",
			"recipient_user_login": "solorecipient",
			"recipient_user_name": "SoloRecipient",
			"sub_tier": "2000"
		}
	}`)
	soloEv, err := ParseEventSubNotification("channel.chat.notification", "env-solo-1", standaloneRaw, "mrpoundsign")
	if err != nil || soloEv == nil {
		t.Fatalf("ParseEventSubNotification(standalone sub_gift) err=%v ev=%v", err, soloEv)
	}
	if soloEv.Kind != chat.EventKindGiftSub || soloEv.Count != 1 || soloEv.UserName != "generousgifter" || soloEv.Recipient != "SoloRecipient" || soloEv.SubTier != "Tier 2" {
		t.Fatalf("unexpected standalone sub_gift event: %+v", soloEv)
	}

	// 4. Stateful tracker: fallback gifter burst matching when community_gift_id is omitted,
	//    and exhaustion so subsequent standalone gifts still emit EventKindGiftSub.
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	tracker := newCommunityGiftTracker()
	tracker.nowFn = func() time.Time { return now }
	opts := eventSubParseOptions{giftTracker: tracker}

	burstRaw := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "300",
		"chatter_user_login": "burstgifter",
		"chatter_user_name": "BurstGifter",
		"message_id": "notif-burst-summary",
		"notice_type": "community_sub_gift",
		"community_sub_gift": {"id": "cg-2", "total": 2, "sub_tier": "1000"}
	}`)
	evSummary, err := parseEventSubNotificationWithOptions("channel.chat.notification", "env-b0", burstRaw, "mrpoundsign", nil, opts)
	if err != nil || evSummary == nil || evSummary.Kind != chat.EventKindGiftSub || evSummary.Count != 2 {
		t.Fatalf("unexpected burst summary event: ev=%+v err=%v", evSummary, err)
	}

	// 1st child with matching community_gift_id -> redemption, remaining drops 2 -> 1
	burstChild1 := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "300",
		"chatter_user_login": "burstgifter",
		"chatter_user_name": "BurstGifter",
		"message_id": "notif-burst-1",
		"notice_type": "sub_gift",
		"sub_gift": {
			"recipient_user_id": "301",
			"recipient_user_login": "rec1",
			"recipient_user_name": "Rec1",
			"sub_tier": "1000",
			"community_gift_id": "cg-2"
		}
	}`)
	evC1, err := parseEventSubNotificationWithOptions("channel.chat.notification", "env-b1", burstChild1, "mrpoundsign", nil, opts)
	if err != nil || evC1 == nil || evC1.Kind != chat.EventKindGiftRedemption || evC1.UserName != "rec1" || evC1.Recipient != "BurstGifter" {
		t.Fatalf("unexpected 1st burst child: ev=%+v err=%v", evC1, err)
	}

	// 2nd child WITHOUT community_gift_id -> matched by gifter burst fallback, remaining drops 1 -> 0
	burstChild2 := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "300",
		"chatter_user_login": "burstgifter",
		"chatter_user_name": "BurstGifter",
		"message_id": "notif-burst-2",
		"notice_type": "sub_gift",
		"sub_gift": {
			"recipient_user_id": "302",
			"recipient_user_login": "rec2",
			"recipient_user_name": "Rec2",
			"sub_tier": "1000"
		}
	}`)
	evC2, err := parseEventSubNotificationWithOptions("channel.chat.notification", "env-b2", burstChild2, "mrpoundsign", nil, opts)
	if err != nil || evC2 == nil || evC2.Kind != chat.EventKindGiftRedemption || evC2.UserName != "rec2" || evC2.Recipient != "BurstGifter" {
		t.Fatalf("unexpected 2nd burst child (fallback): ev=%+v err=%v", evC2, err)
	}

	// 3rd sub_gift WITHOUT community_gift_id -> burst exhausted, treated as standalone EventKindGiftSub
	burstAfter := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_user_id": "300",
		"chatter_user_login": "burstgifter",
		"chatter_user_name": "BurstGifter",
		"message_id": "notif-burst-3",
		"notice_type": "sub_gift",
		"sub_gift": {
			"recipient_user_id": "303",
			"recipient_user_login": "rec3",
			"recipient_user_name": "Rec3",
			"sub_tier": "1000"
		}
	}`)
	evAfter, err := parseEventSubNotificationWithOptions("channel.chat.notification", "env-b3", burstAfter, "mrpoundsign", nil, opts)
	if err != nil || evAfter == nil || evAfter.Kind != chat.EventKindGiftSub || evAfter.Count != 1 || evAfter.Recipient != "Rec3" {
		t.Fatalf("expected standalone GiftSub after burst exhausted, got ev=%+v err=%v", evAfter, err)
	}

	// 5. TTL expiry: a burst that expires before a missing-ID sub_gift does not swallow it
	_, _ = parseEventSubNotificationWithOptions("channel.chat.notification", "env-b4", burstRaw, "mrpoundsign", nil, opts)
	now = now.Add(defaultCommunityGiftBurstTTL + time.Second)
	evExpired, err := parseEventSubNotificationWithOptions("channel.chat.notification", "env-b5", burstAfter, "mrpoundsign", nil, opts)
	if err != nil || evExpired == nil || evExpired.Kind != chat.EventKindGiftSub {
		t.Fatalf("expected standalone GiftSub after burst TTL expiry, got ev=%+v err=%v", evExpired, err)
	}

	// 6. Anonymous community gift child -> Recipient is "Anonymous"
	anonChildRaw := json.RawMessage(`{
		"broadcaster_user_login": "mrpoundsign",
		"chatter_is_anonymous": true,
		"message_id": "notif-anon-1",
		"notice_type": "sub_gift",
		"sub_gift": {
			"recipient_user_id": "401",
			"recipient_user_login": "anonrec",
			"recipient_user_name": "AnonRec",
			"sub_tier": "1000",
			"community_gift_id": "cg-anon"
		}
	}`)
	anonEv, err := ParseEventSubNotification("channel.chat.notification", "env-anon-1", anonChildRaw, "mrpoundsign")
	if err != nil || anonEv == nil || anonEv.Kind != chat.EventKindGiftRedemption || anonEv.UserName != "anonrec" || anonEv.Recipient != "Anonymous" {
		t.Fatalf("unexpected anonymous community sub_gift event: ev=%+v err=%v", anonEv, err)
	}
}


