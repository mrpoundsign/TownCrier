package kick

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestNormalizeChannelInfo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input    string
		wantSlug string
		wantID   int64
	}{
		{"mrpoundsign", "mrpoundsign", 0},
		{"@KickStreamer", "kickstreamer", 0},
		{"https://kick.com/testchannel", "testchannel", 0},
		{"27670567", "27670567", 27670567},
		{"testchannel#27670567", "testchannel", 27670567},
		{"", "", 0},
	}

	for _, tc := range tests {
		slug, info := NormalizeChannelInfo(tc.input)
		if slug != tc.wantSlug || info.ChatroomID != tc.wantID {
			t.Errorf("NormalizeChannelInfo(%q) = (%q, %d), want (%q, %d)", tc.input, slug, info.ChatroomID, tc.wantSlug, tc.wantID)
		}
	}
}

func TestParseKickEmotes(t *testing.T) {
	t.Parallel()
	raw := "Hello [emote:37226:KEKW] world [emote:12345:PogU]!"
	clean, spans := ParseKickEmotes(raw)

	if clean != "Hello KEKW world PogU!" {
		t.Fatalf("clean = %q, want %q", clean, "Hello KEKW world PogU!")
	}
	if len(spans) != 2 {
		t.Fatalf("expected 2 emote spans, got %d", len(spans))
	}
	if spans[0].Name != "KEKW" || spans[0].Start != 6 || spans[0].End != 10 {
		t.Errorf("span 0 = %+v", spans[0])
	}
	if spans[1].Name != "PogU" || spans[1].Start != 17 || spans[1].End != 21 {
		t.Errorf("span 1 = %+v", spans[1])
	}
}

func TestParseRecordedKickFixtures(t *testing.T) {
	t.Parallel()
	fixtureDir := filepath.Join("..", "..", "..", "testdata", "kick")

	// 1. chat_message.json
	chatRaw, err := os.ReadFile(filepath.Join(fixtureDir, "chat_message.json"))
	if err != nil {
		t.Fatalf("read chat_message.json: %v", err)
	}
	ev, mod, _, err := ParsePusherFrame(chatRaw)
	if err != nil {
		t.Fatalf("ParsePusherFrame(chat_message): %v", err)
	}
	if mod != nil {
		t.Errorf("expected nil moderation event for chat_message")
	}
	if ev == nil {
		t.Fatal("expected non-nil chat event")
	}
	if ev.ID != "8c2e1f9a-4b3d-4e1a-9c8b-7a6f5e4d3c2b" {
		t.Errorf("ID = %q", ev.ID)
	}
	if ev.DisplayName != "KickViewer_01" || ev.UserID != "987654" {
		t.Errorf("unexpected user fields: %+v", ev)
	}
	if ev.Text != "Hello Kick stream! KEKW let's go" {
		t.Errorf("Text = %q", ev.Text)
	}
	if len(ev.EmoteSpans) != 1 || ev.EmoteSpans[0].Name != "KEKW" {
		t.Errorf("EmoteSpans = %+v", ev.EmoteSpans)
	}
	if len(ev.Roles) != 3 {
		t.Errorf("expected 3 roles (mod, subscriber, og), got %v", ev.Roles)
	}
	if ev.UserColor != "#53fc18" {
		t.Errorf("UserColor = %q, want #53fc18", ev.UserColor)
	}

	// 2. subscription.json
	subRaw, err := os.ReadFile(filepath.Join(fixtureDir, "subscription.json"))
	if err != nil {
		t.Fatalf("read subscription.json: %v", err)
	}
	subEv, _, _, err := ParsePusherFrame(subRaw)
	if err != nil || subEv == nil {
		t.Fatalf("ParsePusherFrame(subscription): err=%v ev=%v", err, subEv)
	}
	if subEv.Kind != chat.EventKindResub || subEv.Months != 4 || subEv.DisplayName != "LoyalKickSub" {
		t.Errorf("unexpected sub event: %+v", subEv)
	}

	// 3. gifted_subscriptions.json
	giftRaw, err := os.ReadFile(filepath.Join(fixtureDir, "gifted_subscriptions.json"))
	if err != nil {
		t.Fatalf("read gifted_subscriptions.json: %v", err)
	}
	giftEv, _, _, err := ParsePusherFrame(giftRaw)
	if err != nil || giftEv == nil {
		t.Fatalf("ParsePusherFrame(gifted_subscriptions): err=%v ev=%v", err, giftEv)
	}
	if giftEv.Kind != chat.EventKindGiftSub || giftEv.Count != 5 || giftEv.DisplayName != "GenerousGifter" {
		t.Errorf("unexpected gift_sub event: %+v", giftEv)
	}

	// 4. message_deleted.json
	delRaw, err := os.ReadFile(filepath.Join(fixtureDir, "message_deleted.json"))
	if err != nil {
		t.Fatalf("read message_deleted.json: %v", err)
	}
	_, delMod, _, err := ParsePusherFrame(delRaw)
	if err != nil || delMod == nil {
		t.Fatalf("ParsePusherFrame(message_deleted): err=%v mod=%v", err, delMod)
	}
	if delMod.Action != chat.ModActionDeleteMessage || delMod.TargetMessageID != "8c2e1f9a-4b3d-4e1a-9c8b-7a6f5e4d3c2b" {
		t.Errorf("unexpected delete mod event: %+v", delMod)
	}

	// 5. user_banned.json
	banRaw, err := os.ReadFile(filepath.Join(fixtureDir, "user_banned.json"))
	if err != nil {
		t.Fatalf("read user_banned.json: %v", err)
	}
	_, banMod, _, err := ParsePusherFrame(banRaw)
	if err != nil || banMod == nil {
		t.Fatalf("ParsePusherFrame(user_banned): err=%v mod=%v", err, banMod)
	}
	if banMod.Action != chat.ModActionBanUser || banMod.TargetUserID != "987654" {
		t.Errorf("unexpected ban mod event: %+v", banMod)
	}
}

func TestConnectorEndToEndWithMockPusher(t *testing.T) {
	t.Parallel()
	fixtureDir := filepath.Join("..", "..", "..", "testdata", "kick")
	chatFixture, err := os.ReadFile(filepath.Join(fixtureDir, "chat_message.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	var subscribedChannel string
	var subMu sync.Mutex

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/channels/testkick/chatroom", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id": 27670567}`))
	})
	mux.Handle("/pusher", websocket.Handler(func(ws *websocket.Conn) {
		var subMsg string
		if err := websocket.Message.Receive(ws, &subMsg); err != nil {
			return
		}
		var env struct {
			Event string `json:"event"`
			Data  struct {
				Channel string `json:"channel"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(subMsg), &env)
		subMu.Lock()
		subscribedChannel = env.Data.Channel
		subMu.Unlock()

		// Send recorded chat message fixture
		_ = websocket.Message.Send(ws, string(chatFixture))
		time.Sleep(100 * time.Millisecond)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	var evMu sync.Mutex
	var events []*chat.Event

	conn := NewConnector(
		func(ev *chat.Event) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
		nil,
		nil,
	)
	conn.apiBaseURL = srv.URL
	conn.wsURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/pusher"
	conn.reconnectDelay = 50 * time.Millisecond

	if err := conn.Start("testkick"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = conn.Stop() }()

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		evMu.Lock()
		n := len(events)
		evMu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	subMu.Lock()
	gotSub := subscribedChannel
	subMu.Unlock()
	if gotSub != "chatrooms.27670567.v2" {
		t.Errorf("subscribedChannel = %q, want chatrooms.27670567.v2", gotSub)
	}

	evMu.Lock()
	defer evMu.Unlock()
	if len(events) != 1 {
		t.Fatalf("expected 1 chat event, got %d", len(events))
	}
	if events[0].Text != "Hello Kick stream! KEKW let's go" {
		t.Errorf("Text = %q", events[0].Text)
	}
}

func TestParseKickFollowAndGiftEvents(t *testing.T) {
	t.Parallel()
	// 1. FollowEvent
	followRaw := []byte(`{"event":"App\\Events\\FollowEvent","data":"{\"username\":\"NewKickFollower\"}","channel":"channel.111222"}`)
	fEv, _, _, err := ParsePusherFrame(followRaw)
	if err != nil || fEv == nil {
		t.Fatalf("ParsePusherFrame(FollowEvent): err=%v ev=%v", err, fEv)
	}
	if fEv.Kind != chat.EventKindFollow || fEv.DisplayName != "NewKickFollower" {
		t.Errorf("unexpected follow event: %+v", fEv)
	}

	// 2. KicksGifted
	giftRaw := []byte(`{"event":"KicksGifted","data":"{\"sender\":{\"username\":\"KickSupporter\"},\"gift\":{\"name\":\"Sub Bomb\",\"amount\":250},\"message\":\"Great stream!\"}","channel":"chatrooms.27670567.v2"}`)
	gEv, _, _, err := ParsePusherFrame(giftRaw)
	if err != nil || gEv == nil {
		t.Fatalf("ParsePusherFrame(KicksGifted): err=%v ev=%v", err, gEv)
	}
	if gEv.Kind != chat.EventKindGift || gEv.DisplayName != "KickSupporter" || gEv.RewardTitle != "Sub Bomb" || gEv.Count != 250 || gEv.Amount != 250 || gEv.Currency != "kicks" || gEv.Text != "Great stream!" {
		t.Errorf("unexpected gift event: %+v", gEv)
	}

	// 3. RewardRedeemedEvent
	redempRaw := []byte(`{"event":"RewardRedeemedEvent","data":"{\"id\":\"kr-1\",\"username\":\"KickRedeemer\",\"reward_title\":\"Hydrate\",\"cost\":500,\"user_input\":\"Drink water!\"}","channel":"chatrooms.27670567.v2"}`)
	rEv, _, _, err := ParsePusherFrame(redempRaw)
	if err != nil || rEv == nil {
		t.Fatalf("ParsePusherFrame(RewardRedeemedEvent): err=%v ev=%v", err, rEv)
	}
	if rEv.Kind != chat.EventKindRedemption || rEv.DisplayName != "KickRedeemer" || rEv.RewardTitle != "Hydrate" || rEv.Amount != 500 || rEv.Text != "Drink water!" {
		t.Errorf("unexpected redemption event: %+v", rEv)
	}

	// 4. Multi-recipient GiftedSubscriptionsEvent
	giftSubRaw := []byte(`{"event":"GiftedSubscriptionsEvent","data":"{\"gifter_username\":\"BigGifter\",\"gifted_usernames\":[\"Alice\",\"Bob\",\"Charlie\"]}","channel":"chatrooms.27670567.v2"}`)
	gsEv, _, _, err := ParsePusherFrame(giftSubRaw)
	if err != nil || gsEv == nil {
		t.Fatalf("ParsePusherFrame(GiftedSubscriptionsEvent): err=%v ev=%v", err, gsEv)
	}
	if gsEv.Kind != chat.EventKindGiftSub || gsEv.Count != 3 || gsEv.Recipient != "Alice, Bob, Charlie" {
		t.Errorf("unexpected multi-recipient gift sub event: %+v", gsEv)
	}

	// 5. ChatMessageEvent with type="reply", metadata.original_sender, and @mentions
	replyRaw := []byte(`{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-reply-1\",\"chatroom_id\":27670567,\"content\":\"@OriginalChatter I agree with @KickStreamer!\",\"type\":\"reply\",\"created_at\":\"2026-11-01T12:00:00Z\",\"sender\":{\"id\":123,\"username\":\"Replier\",\"slug\":\"replier\"},\"metadata\":{\"original_sender\":{\"id\":456,\"username\":\"OriginalChatter\"},\"original_message\":{\"id\":\"orig-1\",\"content\":\"Hi\"}}}","channel":"chatrooms.27670567.v2"}`)
	repEv, _, _, err := ParsePusherFrame(replyRaw)
	if err != nil || repEv == nil {
		t.Fatalf("ParsePusherFrame(reply ChatMessageEvent): err=%v ev=%v", err, repEv)
	}
	if !repEv.IsReply || repEv.ReplyToUser != "OriginalChatter" {
		t.Errorf("expected IsReply=true, ReplyToUser='OriginalChatter', got IsReply=%v ReplyToUser=%q", repEv.IsReply, repEv.ReplyToUser)
	}
	if len(repEv.Mentions) != 2 || repEv.Mentions[0] != "OriginalChatter" || repEv.Mentions[1] != "KickStreamer" {
		t.Errorf("expected Mentions=['OriginalChatter', 'KickStreamer'], got %v", repEv.Mentions)
	}
}

func TestDualChannelPusherSubscription(t *testing.T) {
	t.Parallel()
	var subMu sync.Mutex
	var subscribedChannels []string

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/channels/dualkick", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id": 999888, "chatroom": {"id": 27670567}}`))
	})
	mux.Handle("/pusher", websocket.Handler(func(ws *websocket.Conn) {
		for range 2 {
			var subMsg string
			if err := websocket.Message.Receive(ws, &subMsg); err != nil {
				return
			}
			var env struct {
				Event string `json:"event"`
				Data  struct {
					Channel string `json:"channel"`
				} `json:"data"`
			}
			_ = json.Unmarshal([]byte(subMsg), &env)
			subMu.Lock()
			subscribedChannels = append(subscribedChannels, env.Data.Channel)
			subMu.Unlock()
		}
		followFrame := `{"event":"App\\Events\\FollowersUpdated","data":"{\"username\":\"DualFollower\"}","channel":"channel.999888"}`
		_ = websocket.Message.Send(ws, followFrame)
		time.Sleep(100 * time.Millisecond)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	var evMu sync.Mutex
	var events []*chat.Event

	conn := NewConnector(
		func(ev *chat.Event) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
		nil,
		nil,
	)
	conn.apiBaseURL = srv.URL
	conn.wsURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/pusher"
	conn.reconnectDelay = 50 * time.Millisecond

	if err := conn.Start("dualkick"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = conn.Stop() }()

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		evMu.Lock()
		n := len(events)
		evMu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	subMu.Lock()
	gotSubs := append([]string(nil), subscribedChannels...)
	subMu.Unlock()

	if len(gotSubs) != 2 || gotSubs[0] != "chatrooms.27670567.v2" || gotSubs[1] != "channel.999888" {
		t.Fatalf("expected [chatrooms.27670567.v2, channel.999888], got %v", gotSubs)
	}

	evMu.Lock()
	defer evMu.Unlock()
	if len(events) != 1 || events[0].Kind != chat.EventKindFollow || events[0].DisplayName != "DualFollower" {
		t.Fatalf("expected follow event from DualFollower, got %+v", events)
	}
}

func TestKickLiveStreamStateTransitions(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/channels/livekick", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id": 555666, "chatroom": {"id": 27670567}, "livestream": {"id": 1001, "is_live": true}}`))
	})
	mux.Handle("/pusher", websocket.Handler(func(ws *websocket.Conn) {
		for range 2 {
			var subMsg string
			if err := websocket.Message.Receive(ws, &subMsg); err != nil {
				return
			}
		}
		offlineFrame := `{"event":"App\\Events\\StopStreamBroadcast","data":"{}","channel":"channel.555666"}`
		_ = websocket.Message.Send(ws, offlineFrame)
		time.Sleep(50 * time.Millisecond)
		onlineFrame := `{"event":"App\\Events\\StreamerIsLive","data":"{}","channel":"channel.555666"}`
		_ = websocket.Message.Send(ws, onlineFrame)
		time.Sleep(100 * time.Millisecond)
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	var stateMu sync.Mutex
	var states []bool

	conn := NewConnector(nil, nil, nil)
	conn.apiBaseURL = srv.URL
	conn.wsURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/pusher"
	conn.reconnectDelay = 50 * time.Millisecond
	conn.SetOnStreamStateChange(func(live bool) {
		stateMu.Lock()
		states = append(states, live)
		stateMu.Unlock()
	})

	if err := conn.Start("livekick"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		stateMu.Lock()
		n := len(states)
		stateMu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = conn.Stop()

	// Wait briefly for Stop() callback
	time.Sleep(30 * time.Millisecond)

	stateMu.Lock()
	validTransitions := len(states) >= 3 && states[0] && !states[1] && states[2]
	savedStates := append([]bool(nil), states...)
	stateMu.Unlock()

	if !validTransitions {
		t.Fatalf("expected live transitions [true, false, true, ...], got %v", savedStates)
	}

	// Verify CheckLive on live channel
	conn.channel = "livekick"
	conn.running = true
	isLive, err := conn.CheckLive(context.Background())
	if err != nil || !isLive || !conn.IsLive() {
		t.Fatalf("expected CheckLive=true, got isLive=%v, conn.IsLive()=%v, err=%v", isLive, conn.IsLive(), err)
	}
}

func TestParsePusherErrorFrame(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"event":"pusher:error","data":{"code":4001,"message":"App key 32cbd69e4b950bf97679 not in this cluster. Did you forget to specify the cluster?"}}`)
	ev, mod, evName, err := ParsePusherFrame(raw)
	if ev != nil || mod != nil {
		t.Fatalf("expected nil event/mod for pusher:error, got ev=%v mod=%v", ev, mod)
	}
	if evName != "pusher:error" {
		t.Fatalf("expected evName 'pusher:error', got %q", evName)
	}
	pusherErr, ok := errors.AsType[*PusherError](err)
	if !ok {
		t.Fatalf("expected *PusherError, got %v", err)
	}
	if pusherErr.Code != 4001 || !pusherErr.IsFatal() {
		t.Errorf("expected fatal code 4001, got code=%d fatal=%v", pusherErr.Code, pusherErr.IsFatal())
	}
	if !strings.Contains(pusherErr.Message, "32cbd69e4b950bf97679") {
		t.Errorf("unexpected error message: %q", pusherErr.Message)
	}
}

func TestConnectorPusherErrorBackoffAndStatusDedup(t *testing.T) {
	t.Parallel()
	var wsAttempts atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/channels/retiredkey", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id": 111222, "chatroom": {"id": 27670567}}`))
	})
	mux.Handle("/pusher", websocket.Handler(func(ws *websocket.Conn) {
		wsAttempts.Add(1)
		errFrame := `{"event":"pusher:error","data":{"code":4001,"message":"App key 32cbd69e4b950bf97679 not in this cluster."}}`
		_ = websocket.Message.Send(ws, errFrame)
		time.Sleep(20 * time.Millisecond)
		_ = ws.Close()
	}))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	type statusUpdate struct {
		status ConnectionStatus
		detail string
	}
	var statusMu sync.Mutex
	var statuses []statusUpdate

	conn := NewConnector(nil, nil, func(status ConnectionStatus, detail string) {
		statusMu.Lock()
		statuses = append(statuses, statusUpdate{status: status, detail: detail})
		statusMu.Unlock()
	})
	conn.apiBaseURL = srv.URL
	conn.wsURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/pusher"
	conn.reconnectDelay = 15 * time.Millisecond

	if err := conn.Start("retiredkey"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Wait long enough for initial attempt + fatal backoff (12 * 15ms = 180ms)
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if wsAttempts.Load() >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = conn.Stop()
	time.Sleep(20 * time.Millisecond)

	statusMu.Lock()
	defer statusMu.Unlock()

	for _, s := range statuses {
		if s.status == StatusConnected || s.status == StatusWaitingForStream {
			t.Fatalf("expected never to enter %s on Pusher 4001 error, got statuses=%+v", s.status, statuses)
		}
	}

	// Verify status transitioned to Disconnected with the 4001 error message and did not spam duplicate Disconnected updates
	var fatalDisconnectedCount int
	for _, s := range statuses {
		if s.status == StatusDisconnected && strings.Contains(s.detail, "4001") {
			fatalDisconnectedCount++
		}
	}
	if fatalDisconnectedCount != 1 {
		t.Fatalf("expected exactly 1 deduplicated StatusDisconnected (4001) update across multiple retries, got %d (statuses=%+v)", fatalDisconnectedCount, statuses)
	}
}

func TestParseKickBotBadgeSignal(t *testing.T) {
	t.Parallel()
	botFrame := []byte(`{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-bot-1\",\"content\":\"!discord\",\"sender\":{\"id\":555,\"username\":\"KickBot\",\"identity\":{\"badges\":[{\"type\":\"bot\",\"text\":\"Bot\"}]}}}","channel":"chatrooms.27670567.v2"}`)
	botEv, _, _, err := ParsePusherFrame(botFrame)
	if err != nil || botEv == nil {
		t.Fatalf("ParsePusherFrame(bot): err=%v ev=%v", err, botEv)
	}
	if !botEv.IsBotSignal {
		t.Fatalf("expected IsBotSignal=true for Kick bot badge, got %+v", botEv)
	}

	humanFrame := []byte(`{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-human-1\",\"content\":\"hello!\",\"sender\":{\"id\":556,\"username\":\"KickHuman\",\"identity\":{\"badges\":[{\"type\":\"subscriber\",\"text\":\"Subscriber\"}]}}}","channel":"chatrooms.27670567.v2"}`)
	humanEv, _, _, err := ParsePusherFrame(humanFrame)
	if err != nil || humanEv == nil {
		t.Fatalf("ParsePusherFrame(human): err=%v ev=%v", err, humanEv)
	}
	if humanEv.IsBotSignal {
		t.Fatalf("expected IsBotSignal=false for Kick non-bot badge, got %+v", humanEv)
	}
}

func TestKickInlineProfilePicAndLookupAvatarURL(t *testing.T) {
	t.Parallel()
	frame := []byte(`{"event":"App\\Events\\ChatMessageEvent","data":"{\"id\":\"kick-av-1\",\"content\":\"hi\",\"sender\":{\"id\":77,\"username\":\"AvUser\",\"profile_pic\":\"https://files.kick.com/avatars/77.jpg\",\"identity\":{\"color\":\"#FF00AA\"}}}","channel":"chatrooms.27670567.v2"}`)
	ev, _, _, err := ParsePusherFrame(frame)
	if err != nil || ev == nil {
		t.Fatalf("ParsePusherFrame: err=%v ev=%v", err, ev)
	}
	if ev.AvatarURL != "https://files.kick.com/avatars/77.jpg" || ev.UserColor != "#ff00aa" {
		t.Fatalf("unexpected AvatarURL/UserColor: %+v", ev)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/api/v2/channels/mychan/users/avuser" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"profile_pic":"https://files.kick.com/avatars/cached.jpg"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	conn := NewConnector(nil, nil, nil)
	conn.mu.Lock()
	conn.apiBaseURL = srv.URL
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	if got := conn.LookupAvatarURL(context.Background(), "mychan", "AvUser"); got != "https://files.kick.com/avatars/cached.jpg" {
		t.Fatalf("LookupAvatarURL = %q", got)
	}
	if got := conn.LookupAvatarURL(context.Background(), "mychan", "AvUser"); got != "https://files.kick.com/avatars/cached.jpg" || hits.Load() != 1 {
		t.Fatalf("expected cached hit=1, got hits=%d url=%q", hits.Load(), got)
	}
	if got := conn.LookupAvatarURL(context.Background(), "mychan", "missing"); got != "" {
		t.Fatalf("expected empty URL for 404, got %q", got)
	}
	// Negative cache should prevent a second HTTP call
	if got := conn.LookupAvatarURL(context.Background(), "mychan", "missing"); got != "" || hits.Load() != 2 {
		t.Fatalf("expected negative cache to keep hits=2, got hits=%d url=%q", hits.Load(), got)
	}
}

func TestKickUnbanUser(t *testing.T) {
	t.Parallel()
	store := secrets.NewMemoryStore()
	var gotMethod, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		buf := make([]byte, 256)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		if r.URL.Path == "/moderation/bans" && r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	oauth := NewOAuthManager("kick-cid", "kick-sec", store)
	oauth.SetEndpoints(srv.URL+"/oauth/authorize", srv.URL+"/oauth/token", srv.URL)
	if err := oauth.SaveToken(&TokenData{
		AccessToken:       "kick-tok",
		BroadcasterUserID: 7788,
		ExpiresAt:         time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("SaveToken: %v", err)
	}

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauth)
	conn.SetPublicAPIBaseURL(srv.URL)
	conn.mu.Lock()
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	if err := conn.UnbanUser(context.Background(), "4242"); err != nil {
		t.Fatalf("UnbanUser failed: %v", err)
	}
	if gotMethod != http.MethodDelete || !strings.Contains(gotBody, `"broadcaster_user_id":7788`) || !strings.Contains(gotBody, `"user_id":4242`) {
		t.Fatalf("unexpected DELETE /moderation/bans call: method=%s body=%s", gotMethod, gotBody)
	}
}

func TestKickLookupAvatarByUserIDPublicAPIAndFallback(t *testing.T) {
	t.Parallel()
	store := secrets.NewMemoryStore()
	var publicHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/public/v1/users" && r.URL.Query().Get("id") == "77":
			publicHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"user_id":77,"name":"MrPoundsign","profile_picture":"https://files.kick.com/images/user/77/avatar.webp"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/channels/mychan/users/legacyuser":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"profile_pic":"https://files.kick.com/avatars/legacy.jpg"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oauth := NewOAuthManager("kick-cid", "kick-sec", store)
	oauth.SetEndpoints(srv.URL+"/oauth/authorize", srv.URL+"/oauth/token", srv.URL+"/public/v1")
	if err := oauth.SaveToken(&TokenData{
		AccessToken: "kick-tok",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("SaveToken: %v", err)
	}

	conn := NewConnector(nil, nil, nil)
	conn.SetOAuthManager(oauth)
	conn.SetPublicAPIBaseURL(srv.URL + "/public/v1")
	conn.mu.Lock()
	conn.apiBaseURL = srv.URL
	conn.httpClient = srv.Client()
	conn.mu.Unlock()

	// 1. Public API v1 lookup hits /public/v1/users?id=77 once and caches both ID and slug keys.
	const wantPublic = "https://files.kick.com/images/user/77/avatar.webp"
	if got := conn.LookupAvatarByUserID(context.Background(), "77", "mychan", "MrPoundsign"); got != wantPublic {
		t.Fatalf("LookupAvatarByUserID = %q, want %q", got, wantPublic)
	}
	if got := conn.LookupAvatarByUserID(context.Background(), "77", "mychan", "MrPoundsign"); got != wantPublic || publicHits.Load() != 1 {
		t.Fatalf("expected cached hit=1, got hits=%d url=%q", publicHits.Load(), got)
	}

	// 2. Fallback to LookupAvatarURL when OAuth is unavailable.
	noAuthConn := NewConnector(nil, nil, nil)
	noAuthConn.mu.Lock()
	noAuthConn.apiBaseURL = srv.URL
	noAuthConn.httpClient = srv.Client()
	noAuthConn.mu.Unlock()
	if got := noAuthConn.LookupAvatarByUserID(context.Background(), "88", "mychan", "legacyuser"); got != "https://files.kick.com/avatars/legacy.jpg" {
		t.Fatalf("fallback LookupAvatarByUserID = %q", got)
	}
}

func TestConnectorStatusCallbacksAreStrictlyOrdered(t *testing.T) {
	t.Parallel()
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var got []ConnectionStatus
	done := make(chan struct{})
	var doneOnce sync.Once

	conn := NewConnector(nil, nil, func(st ConnectionStatus, _ string) {
		if st == StatusConnecting {
			firstOnce.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		mu.Lock()
		got = append(got, st)
		n := len(got)
		mu.Unlock()
		if n == 2 {
			doneOnce.Do(func() { close(done) })
		}
	})

	conn.mu.Lock()
	conn.updateStatusLocked(StatusConnecting, "mychan")
	conn.updateStatusLocked(StatusConnected, "mychan")
	conn.mu.Unlock()

	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		t.Fatal("timed out waiting for StatusConnecting callback")
	}
	time.Sleep(25 * time.Millisecond)
	close(releaseFirst)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for both status callbacks")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != StatusConnecting || got[1] != StatusConnected {
		t.Fatalf("status callback order = %v, want [%s %s]", got, StatusConnecting, StatusConnected)
	}
}

