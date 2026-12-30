package twitch

import (
	"sync"
	"testing"
	"time"

	"github.com/gempir/go-twitch-irc/v4"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

func TestCleanChannelName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input    string
		expected string
	}{
		{"#mrpoundsign", "mrpoundsign"},
		{"mrpoundsign", "mrpoundsign"},
		{"  #MRPOUNDSIGN  ", "mrpoundsign"},
		{"", ""},
		{"   ", ""},
	}

	for _, tc := range tests {
		got := cleanChannelName(tc.input)
		if got != tc.expected {
			t.Errorf("cleanChannelName(%q) = %q; expected %q", tc.input, got, tc.expected)
		}
	}
}

func TestExtractRoles(t *testing.T) {
	t.Parallel()
	badges := map[string]int{
		"broadcaster": 1,
		"moderator":   1,
		"vip":         1,
		"subscriber":  12,
		"partner":     1,
	}

	roles := extractRoles(badges)
	expected := map[string]bool{
		"broadcaster": true,
		"mod":         true,
		"vip":         true,
		"subscriber":  true,
	}

	if len(roles) != 4 {
		t.Fatalf("expected 4 roles, got %d: %v", len(roles), roles)
	}

	for _, r := range roles {
		if !expected[r] {
			t.Errorf("unexpected role extracted: %s", r)
		}
	}
}

func TestMapEmotes(t *testing.T) {
	t.Parallel()
	twitchEmotes := []*twitch.Emote{
		{
			Name: "Kappa",
			ID:   "25",
			Positions: []twitch.EmotePosition{
				{Start: 0, End: 4},
			},
		},
		{
			Name: "PogChamp",
			ID:   "88",
			Positions: []twitch.EmotePosition{
				{Start: 6, End: 13},
			},
		},
	}

	spans := mapEmotes(twitchEmotes)
	if len(spans) != 2 {
		t.Fatalf("expected 2 emote spans, got %d", len(spans))
	}

	if spans[0].Name != "Kappa" || spans[0].Start != 0 || spans[0].End != 5 {
		t.Errorf("unexpected span[0]: %+v", spans[0])
	}
	if spans[1].Name != "PogChamp" || spans[1].Start != 6 || spans[1].End != 14 {
		t.Errorf("unexpected span[1]: %+v", spans[1])
	}
}

func TestConnectorPrivateMessageHandling(t *testing.T) {
	t.Parallel()
	var dispatched *chat.Event
	conn := NewConnector(
		func(event *chat.Event) {
			dispatched = event
		},
		nil,
		nil,
	)

	now := time.Now()
	msg := twitch.PrivateMessage{
		ID:      "msg-123",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "1001",
			Name:        "viewer1",
			DisplayName: "ViewerOne",
			Badges:      map[string]int{"vip": 1},
		},
		Message: "Hello streamer! Kappa",
		Time:    now,
		Bits:    100,
		Emotes: []*twitch.Emote{
			{Name: "Kappa", ID: "25", Positions: []twitch.EmotePosition{{Start: 16, End: 20}}},
		},
	}

	conn.handlePrivateMessage(msg)

	if dispatched == nil {
		t.Fatal("expected dispatched event, got nil")
	}

	if dispatched.ID != "msg-123" {
		t.Errorf("expected ID 'msg-123', got %q", dispatched.ID)
	}
	if dispatched.Platform != "twitch" {
		t.Errorf("expected platform 'twitch', got %q", dispatched.Platform)
	}
	if dispatched.Kind != chat.EventKindCheer {
		t.Errorf("expected kind 'cheer', got %v", dispatched.Kind)
	}
	if dispatched.Amount != 100 {
		t.Errorf("expected amount 100, got %f", dispatched.Amount)
	}
	if dispatched.DisplayName != "ViewerOne" {
		t.Errorf("expected DisplayName 'ViewerOne', got %q", dispatched.DisplayName)
	}
	if len(dispatched.Roles) != 1 || dispatched.Roles[0] != "vip" {
		t.Errorf("expected roles ['vip'], got %v", dispatched.Roles)
	}
	if len(dispatched.EmoteSpans) != 1 || dispatched.EmoteSpans[0].Name != "Kappa" {
		t.Errorf("expected emote Kappa, got %v", dispatched.EmoteSpans)
	}

	// Reply + @mention handling via IRC PrivateMessage
	replyMsg := twitch.PrivateMessage{
		ID:      "msg-reply-1",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "1002",
			Name:        "viewer2",
			DisplayName: "ViewerTwo",
		},
		Message: "@ViewerOne totally agree with @mrpoundsign!",
		Time:    now,
		Reply: &twitch.Reply{
			ParentMsgID:       "msg-123",
			ParentUserID:      "1001",
			ParentUserLogin:   "viewer1",
			ParentDisplayName: "ViewerOne",
			ParentMsgBody:     "Hello streamer! Kappa",
		},
	}
	conn.handlePrivateMessage(replyMsg)

	if !dispatched.IsReply || dispatched.ReplyToUser != "viewer1" {
		t.Errorf("expected IsReply=true, ReplyToUser='viewer1', got IsReply=%v, ReplyToUser=%q", dispatched.IsReply, dispatched.ReplyToUser)
	}
	if len(dispatched.Mentions) != 2 || dispatched.Mentions[0] != "ViewerOne" || dispatched.Mentions[1] != "mrpoundsign" {
		t.Errorf("expected Mentions=['ViewerOne', 'mrpoundsign'], got %v", dispatched.Mentions)
	}
}

func TestConnectorModerationHandling(t *testing.T) {
	t.Parallel()
	var modEvents []*chat.ModerationEvent
	conn := NewConnector(
		nil,
		func(modEvent *chat.ModerationEvent) {
			modEvents = append(modEvents, modEvent)
		},
		nil,
	)

	// 1. Delete message
	conn.handleClearMessage(twitch.ClearMessage{
		TargetMsgID: "bad-msg-456",
	})

	if len(modEvents) != 1 {
		t.Fatalf("expected 1 mod event, got %d", len(modEvents))
	}
	if modEvents[0].Action != chat.ModActionDeleteMessage || modEvents[0].TargetMessageID != "bad-msg-456" {
		t.Errorf("unexpected delete message event: %+v", modEvents[0])
	}

	// 2. Ban user (non-zero msg.Time must propagate so moderation cutoffs match PRIVMSG clock domain)
	banTime := time.Date(2026, 12, 26, 18, 30, 0, 123000000, time.UTC)
	conn.handleClearChat(twitch.ClearChatMessage{
		TargetUserID:   "98765",
		TargetUsername: "troll_user",
		Time:           banTime,
	})

	if len(modEvents) != 2 {
		t.Fatalf("expected 2 mod events, got %d", len(modEvents))
	}
	if modEvents[1].Action != chat.ModActionBanUser || modEvents[1].TargetUserID != "98765" || modEvents[1].TargetUserName != "troll_user" {
		t.Errorf("unexpected ban user event: %+v", modEvents[1])
	}
	if !modEvents[1].Timestamp.Equal(banTime) {
		t.Errorf("expected ban timestamp %v, got %v", banTime, modEvents[1].Timestamp)
	}

	// 3. Clear entire chat (non-zero msg.Time must propagate)
	clearTime := banTime.Add(5 * time.Second)
	conn.handleClearChat(twitch.ClearChatMessage{
		TargetUsername: "",
		Time:           clearTime,
	})

	if len(modEvents) != 3 {
		t.Fatalf("expected 3 mod events, got %d", len(modEvents))
	}
	if modEvents[2].Action != chat.ModActionClearChat {
		t.Errorf("unexpected clear chat event: %+v", modEvents[2])
	}
	if !modEvents[2].Timestamp.Equal(clearTime) {
		t.Errorf("expected clear timestamp %v, got %v", clearTime, modEvents[2].Timestamp)
	}
}

func TestConnectorUserNoticeHandling(t *testing.T) {
	t.Parallel()
	var dispatched *chat.Event
	conn := NewConnector(
		func(event *chat.Event) {
			dispatched = event
		},
		nil,
		nil,
	)

	// Sub message
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "sub-1",
		MsgID:   "resub",
		Message: "Loving the stream!",
		Time:    time.Now(),
		User: twitch.User{
			Name:        "subscriber1",
			DisplayName: "SubOne",
		},
		MsgParams: map[string]string{
			"msg-param-cumulative-months": "5",
		},
	})

	if dispatched == nil {
		t.Fatal("expected dispatched event, got nil")
	}
	if dispatched.Kind != chat.EventKindResub {
		t.Errorf("expected KindResub, got %v", dispatched.Kind)
	}
	if dispatched.Months != 5 {
		t.Errorf("expected 5 months, got %d", dispatched.Months)
	}
	if dispatched.Text != "Loving the stream!" {
		t.Errorf("expected message text, got %q", dispatched.Text)
	}
}

func TestConnectorWatchStreakAndExtendedUserNotices(t *testing.T) {
	t.Parallel()
	var events []*chat.Event
	conn := NewConnector(
		func(event *chat.Event) {
			events = append(events, event)
		},
		nil,
		nil,
	)

	// 1. Watch Streak (viewermilestone)
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "streak-1",
		MsgID:   "viewermilestone",
		Message: "5 streams in a row!",
		Time:    time.Now(),
		User: twitch.User{
			ID:          "u-streak",
			Name:        "streakviewer",
			DisplayName: "StreakViewer",
		},
		MsgParams: map[string]string{
			"msg-param-category":   "watch-streak",
			"msg-param-value":      "5",
			"msg-param-copoReward": "450",
		},
	})

	// 2. Prime Paid Upgrade
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:    "upgrade-1",
		MsgID: "primepaidupgrade",
		Time:  time.Now(),
		User: twitch.User{
			ID:          "u-up",
			Name:        "upgrader",
			DisplayName: "Upgrader",
		},
		MsgParams: map[string]string{
			"msg-param-sub-plan": "1000",
		},
	})

	// 3. Bits Badge Tier
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "bits-tier-1",
		MsgID:   "bitsbadgetier",
		Message: "1k badge hype!",
		Time:    time.Now(),
		User: twitch.User{
			ID:          "u-bits",
			Name:        "bitfan",
			DisplayName: "BitFan",
		},
		MsgParams: map[string]string{
			"msg-param-threshold": "1000",
		},
	})

	// 4. Announcement
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "ann-1",
		MsgID:   "announcement",
		Message: "Welcome to the tournament!",
		Time:    time.Now(),
		User: twitch.User{
			ID:          "u-mod",
			Name:        "moduser",
			DisplayName: "ModUser",
		},
	})

	// 5. Charity Donation
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "charity-1",
		MsgID:   "charitydonation",
		Message: "For the kids!",
		Time:    time.Now(),
		User: twitch.User{
			ID:          "u-donor",
			Name:        "generous",
			DisplayName: "Generous",
		},
		MsgParams: map[string]string{
			"msg-param-donation-amount":   "2500",
			"msg-param-donation-currency": "USD",
			"msg-param-exponent":          "2",
			"msg-param-charity-name":      "St. Jude",
		},
	})

	// 6. Highlighted Message (Automatic Channel Point Reward via PRIVMSG)
	conn.handlePrivateMessage(twitch.PrivateMessage{
		ID:      "hl-1",
		Message: "Look at my highlighted message!",
		Time:    time.Now(),
		User: twitch.User{
			ID:          "u-hl",
			Name:        "highlighter",
			DisplayName: "Highlighter",
		},
		Tags: map[string]string{
			"msg-id": "highlighted-message",
		},
	})

	// 7. Duplicate ID should be ignored by deduplication cache
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "streak-1",
		MsgID:   "viewermilestone",
		Message: "5 streams in a row!",
		Time:    time.Now(),
		User: twitch.User{
			ID:          "u-streak",
			Name:        "streakviewer",
			DisplayName: "StreakViewer",
		},
		MsgParams: map[string]string{
			"msg-param-category": "watch-streak",
			"msg-param-value":    "5",
		},
	})

	if len(events) != 6 {
		t.Fatalf("expected 6 deduplicated events, got %d", len(events))
	}

	if events[0].Kind != chat.EventKindWatchStreak || events[0].Count != 5 || events[0].Amount != 450 || events[0].Text != "5 streams in a row!" {
		t.Errorf("unexpected watch streak event: %+v", events[0])
	}
	if events[1].Kind != chat.EventKindSubUpgrade || events[1].SubTier != "Tier 1" {
		t.Errorf("unexpected sub upgrade event: %+v", events[1])
	}
	if events[2].Kind != chat.EventKindBitsBadgeTier || events[2].Amount != 1000 || events[2].Text != "1k badge hype!" {
		t.Errorf("unexpected bits badge tier event: %+v", events[2])
	}
	if events[3].Kind != chat.EventKindAnnouncement || events[3].Text != "Welcome to the tournament!" {
		t.Errorf("unexpected announcement event: %+v", events[3])
	}
	if events[4].Kind != chat.EventKindCharityDonation || events[4].Amount != 25 || events[4].Currency != "USD" || events[4].RewardTitle != "St. Jude" {
		t.Errorf("unexpected charity donation event: %+v", events[4])
	}
	if events[5].Kind != chat.EventKindRedemption || events[5].RewardTitle != "Highlight My Message" {
		t.Errorf("unexpected highlighted message event: %+v", events[5])
	}
}

func TestConnectorBotBadgeSignal(t *testing.T) {
	t.Parallel()
	var events []*chat.Event
	conn := NewConnector(
		func(event *chat.Event) {
			events = append(events, event)
		},
		nil,
		nil,
	)

	conn.handlePrivateMessage(twitch.PrivateMessage{
		ID:      "msg-bot-badge",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "bot-1",
			Name:        "verifiedbot",
			DisplayName: "VerifiedBot",
			Badges:      map[string]int{"bot-badge": 1, "moderator": 1},
		},
		Message: "Welcome!",
		Time:    time.Now(),
	})

	conn.handlePrivateMessage(twitch.PrivateMessage{
		ID:      "msg-human-mod",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "human-1",
			Name:        "humanmod",
			DisplayName: "HumanMod",
			Badges:      map[string]int{"moderator": 1},
		},
		Message: "Hello!",
		Time:    time.Now(),
	})

	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if !events[0].IsBotSignal {
		t.Errorf("expected IsBotSignal=true when bot-badge is present")
	}
	if events[1].IsBotSignal {
		t.Errorf("expected IsBotSignal=false for human moderator without bot-badge")
	}
}

func TestConnectorIRCUserColorAndCachedAvatar(t *testing.T) {
	t.Parallel()
	var events []*chat.Event
	conn := NewConnector(
		func(event *chat.Event) {
			events = append(events, event)
		},
		nil,
		nil,
	)

	conn.storeUserLookupCache("coloruser", userLookupCacheEntry{
		info: UserInfo{
			ID:              "42",
			Login:           "coloruser",
			DisplayName:     "ColorUser",
			ProfileImageURL: "https://static-cdn.jtvnw.net/jtv_user_pictures/coloruser-70x70.png",
		},
		exists:    true,
		expiresAt: time.Now().Add(time.Minute),
	}, time.Now())

	conn.handlePrivateMessage(twitch.PrivateMessage{
		ID:      "msg-color-1",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "42",
			Name:        "coloruser",
			DisplayName: "ColorUser",
			Color:       "#1E90FF",
		},
		Message: "Colorful hello",
		Time:    time.Now(),
	})

	conn.handlePrivateMessage(twitch.PrivateMessage{
		ID:      "msg-color-2",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "43",
			Name:        "tagcoloruser",
			DisplayName: "TagColorUser",
		},
		Tags:    map[string]string{"color": "#FF69B4"},
		Message: "Tag color hello",
		Time:    time.Now(),
	})

	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].UserColor != "#1e90ff" {
		t.Errorf("events[0].UserColor = %q, want #1e90ff", events[0].UserColor)
	}
	if events[0].AvatarURL != "https://static-cdn.jtvnw.net/jtv_user_pictures/coloruser-70x70.png" {
		t.Errorf("events[0].AvatarURL = %q", events[0].AvatarURL)
	}
	if events[1].UserColor != "#ff69b4" {
		t.Errorf("events[1].UserColor = %q, want #ff69b4", events[1].UserColor)
	}
}

func TestConnectorIRCActionMessages(t *testing.T) {
	t.Parallel()
	var events []*chat.Event
	conn := NewConnector(
		func(event *chat.Event) {
			events = append(events, event)
		},
		nil,
		nil,
	)

	conn.handlePrivateMessage(twitch.PrivateMessage{
		ID:      "msg-action-irc-flag",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "1",
			Name:        "octothorpebot",
			DisplayName: "OctothorpeBot",
		},
		Action:  true,
		Message: `says "Hello everyone!"`,
		Time:    time.Now(),
	})

	conn.handlePrivateMessage(twitch.PrivateMessage{
		ID:      "msg-action-ctcp",
		Channel: "mrpoundsign",
		User: twitch.User{
			ID:          "2",
			Name:        "viewer",
			DisplayName: "Viewer",
		},
		Message: "\x01ACTION waves Kappa\x01",
		Emotes: []*twitch.Emote{
			{
				ID:   "25",
				Name: "Kappa",
				Positions: []twitch.EmotePosition{
					{Start: 14, End: 18},
				},
			},
		},
		Time: time.Now(),
	})

	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if !events[0].IsAction || events[0].Text != `says "Hello everyone!"` {
		t.Errorf("events[0] unexpected: %+v", events[0])
	}
	if !events[1].IsAction || events[1].Text != "waves Kappa" {
		t.Errorf("events[1] unexpected: %+v", events[1])
	}
	if len(events[1].EmoteSpans) != 1 || events[1].EmoteSpans[0].Start != 6 || events[1].EmoteSpans[0].End != 11 {
		t.Errorf("events[1].EmoteSpans = %+v, want [6,11]", events[1].EmoteSpans)
	}
}

func TestConnectorStatusCallbacksAreStrictlyOrdered(t *testing.T) {
	t.Parallel()
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var got []string
	done := make(chan struct{})
	var doneOnce sync.Once

	record := func(entry string, gate bool) {
		if gate {
			firstOnce.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		mu.Lock()
		got = append(got, entry)
		n := len(got)
		mu.Unlock()
		if n == 3 {
			doneOnce.Do(func() { close(done) })
		}
	}

	conn := NewConnector(nil, nil, func(st ConnectionStatus, _ string) {
		record("status:"+string(st), st == StatusConnecting)
	})
	conn.SetOnStreamStateChange(func(live bool) {
		if live {
			record("live:true", false)
		} else {
			record("live:false", false)
		}
	})

	conn.mu.Lock()
	conn.updateStatusLocked(StatusConnecting, "#chan")
	conn.setStreamLiveLocked(true)
	conn.updateStatusLocked(StatusConnected, "#chan")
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
		t.Fatal("timed out waiting for all callbacks")
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"status:connecting", "live:true", "status:connected"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("callback order = %v, want %v", got, want)
	}
}

func TestConnectorIRCGiftSubConsolidation(t *testing.T) {
	t.Parallel()

	var events []*chat.Event
	conn := NewConnector(func(ev *chat.Event) {
		events = append(events, ev)
	}, nil, nil)

	// 1. submysterygift (count=2, origin-id=orig-1) + 2 matching subgifts + 1 mid-burst standalone with distinct origin-id
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-myst-1",
		Channel: "mrpoundsign",
		MsgID:   "submysterygift",
		Time:    time.Now(),
		User:    twitch.User{ID: "10", Name: "alice", DisplayName: "Alice"},
		MsgParams: map[string]string{
			"msg-param-mass-gift-count": "2",
			"msg-param-origin-id":       "orig-1",
			"msg-param-sub-plan":        "1000",
		},
	})
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-child-1",
		Channel: "mrpoundsign",
		MsgID:   "subgift",
		Time:    time.Now(),
		User:    twitch.User{ID: "10", Name: "alice", DisplayName: "Alice", Badges: map[string]int{"moderator": 1}, Color: "#FF0000"},
		MsgParams: map[string]string{
			"msg-param-origin-id":              "orig-1",
			"msg-param-recipient-id":           "101",
			"msg-param-recipient-user-name":    "bob",
			"msg-param-recipient-display-name": "Bob",
			"msg-param-sub-plan":               "1000",
		},
	})
	// Standalone gift from same gifter with a DIFFERENT origin-id while burst is still active
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-solo-mid",
		Channel: "mrpoundsign",
		MsgID:   "subgift",
		Time:    time.Now(),
		User:    twitch.User{ID: "10", Name: "alice", DisplayName: "Alice"},
		MsgParams: map[string]string{
			"msg-param-origin-id":              "orig-standalone",
			"msg-param-recipient-id":           "102",
			"msg-param-recipient-user-name":    "charlie",
			"msg-param-recipient-display-name": "Charlie",
			"msg-param-sub-plan":               "1000",
		},
	})
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-child-2",
		Channel: "mrpoundsign",
		MsgID:   "subgift",
		Time:    time.Now(),
		User:    twitch.User{ID: "10", Name: "alice", DisplayName: "Alice"},
		MsgParams: map[string]string{
			"msg-param-origin-id":              "orig-1",
			"msg-param-recipient-id":           "103",
			"msg-param-recipient-user-name":    "dana",
			"msg-param-recipient-display-name": "Dana",
			"msg-param-sub-plan":               "1000",
		},
	})

	if len(events) != 4 {
		t.Fatalf("expected 4 events, got %d", len(events))
	}
	if events[0].Kind != chat.EventKindGiftSub || events[0].Count != 2 || events[0].UserName != "alice" {
		t.Errorf("events[0] (submysterygift) = %+v", events[0])
	}
	if events[1].Kind != chat.EventKindGiftRedemption || events[1].UserName != "bob" || events[1].DisplayName != "Bob" || events[1].Recipient != "Alice" || len(events[1].Roles) != 0 || events[1].UserColor != "" {
		t.Errorf("events[1] (1st burst child) = %+v", events[1])
	}
	if events[2].Kind != chat.EventKindGiftSub || events[2].Count != 1 || events[2].UserName != "alice" || events[2].Recipient != "Charlie" {
		t.Errorf("events[2] (standalone mid-burst) = %+v", events[2])
	}
	if events[3].Kind != chat.EventKindGiftRedemption || events[3].UserName != "dana" || events[3].Recipient != "Alice" {
		t.Errorf("events[3] (2nd burst child) = %+v", events[3])
	}

	// 2. Fallback gifter burst tracking without msg-param-origin-id
	events = nil
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-myst-no-orig",
		Channel: "mrpoundsign",
		MsgID:   "submysterygift",
		Time:    time.Now(),
		User:    twitch.User{ID: "20", Name: "eve", DisplayName: "Eve"},
		MsgParams: map[string]string{
			"msg-param-mass-gift-count": "1",
		},
	})
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-child-no-orig",
		Channel: "mrpoundsign",
		MsgID:   "subgift",
		Time:    time.Now(),
		User:    twitch.User{ID: "20", Name: "eve", DisplayName: "Eve"},
		MsgParams: map[string]string{
			"msg-param-recipient-user-name":    "frank",
			"msg-param-recipient-display-name": "Frank",
		},
	})
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-after-no-orig",
		Channel: "mrpoundsign",
		MsgID:   "subgift",
		Time:    time.Now(),
		User:    twitch.User{ID: "20", Name: "eve", DisplayName: "Eve"},
		MsgParams: map[string]string{
			"msg-param-recipient-user-name":    "grace",
			"msg-param-recipient-display-name": "Grace",
		},
	})
	if len(events) != 3 {
		t.Fatalf("expected 3 fallback-burst events, got %d", len(events))
	}
	if events[0].Kind != chat.EventKindGiftSub || events[0].Count != 1 {
		t.Errorf("expected summary GiftSub(1), got %+v", events[0])
	}
	if events[1].Kind != chat.EventKindGiftRedemption || events[1].UserName != "frank" || events[1].Recipient != "Eve" {
		t.Errorf("expected fallback GiftRedemption, got %+v", events[1])
	}
	if events[2].Kind != chat.EventKindGiftSub || events[2].Count != 1 || events[2].Recipient != "Grace" {
		t.Errorf("expected standalone GiftSub after burst exhaustion, got %+v", events[2])
	}

	// 3. Anonymous submysterygift + anonsubgift
	events = nil
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-anon-myst",
		Channel: "mrpoundsign",
		MsgID:   "submysterygift",
		Time:    time.Now(),
		User:    twitch.User{Name: "ananonymousgifter", DisplayName: "AnAnonymousGifter"},
		MsgParams: map[string]string{
			"msg-param-mass-gift-count": "1",
			"msg-param-origin-id":       "orig-anon",
		},
	})
	conn.handleUserNotice(twitch.UserNoticeMessage{
		ID:      "irc-anon-child",
		Channel: "mrpoundsign",
		MsgID:   "anonsubgift",
		Time:    time.Now(),
		User:    twitch.User{Name: "ananonymousgifter", DisplayName: "AnAnonymousGifter"},
		MsgParams: map[string]string{
			"msg-param-origin-id":              "orig-anon",
			"msg-param-recipient-user-name":    "heidi",
			"msg-param-recipient-display-name": "Heidi",
		},
	})
	if len(events) != 2 {
		t.Fatalf("expected 2 anon events, got %d", len(events))
	}
	if events[1].Kind != chat.EventKindGiftRedemption || events[1].UserName != "heidi" || events[1].Recipient != "Anonymous" {
		t.Errorf("expected anon GiftRedemption with Recipient=Anonymous, got %+v", events[1])
	}
}
