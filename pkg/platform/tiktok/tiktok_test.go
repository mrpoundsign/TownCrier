package tiktok

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/gotiktoklive"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

func TestNormalizeUsername(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  string
	}{
		{"@creator123", "creator123"},
		{"  @creator_name  ", "creator_name"},
		{"https://www.tiktok.com/@creator123/live", "creator123"},
		{"https://tiktok.com/@creator123?is_from_webapp=1", "creator123"},
		{"creator123", "creator123"},
		{"", ""},
		{"   ", ""},
	}

	for _, tc := range tests {
		got := NormalizeUsername(tc.input)
		if got != tc.want {
			t.Errorf("NormalizeUsername(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestGiftDebouncer_StreakRepeatEnd(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var flushed []*chat.Event

	d := NewGiftDebouncer(500*time.Millisecond, func(ev *chat.Event) {
		mu.Lock()
		flushed = append(flushed, ev)
		mu.Unlock()
	})
	defer d.Close()

	// Send streak increment 1, 2, 3, then RepeatEnd on 3
	for i := 1; i <= 3; i++ {
		d.Submit(GiftInput{
			UserID:       "1001",
			UserName:     "viewer1",
			DisplayName:  "Viewer One",
			GiftID:       101,
			GiftName:     "Rose",
			UnitDiamonds: 1,
			RepeatCount:  i,
			RepeatEnd:    i == 3,
			IsStreakable: true,
		})
	}

	mu.Lock()
	defer mu.Unlock()
	if len(flushed) != 1 {
		t.Fatalf("expected 1 flushed gift event on RepeatEnd, got %d", len(flushed))
	}
	ev := flushed[0]
	if ev.Kind != chat.EventKindGift {
		t.Errorf("Kind = %q, want %q", ev.Kind, chat.EventKindGift)
	}
	if ev.Text != "Rose" {
		t.Errorf("Text = %q, want Rose", ev.Text)
	}
	if ev.Count != 3 {
		t.Errorf("Count = %d, want 3", ev.Count)
	}
	if ev.Amount != 3 {
		t.Errorf("Amount = %v, want 3", ev.Amount)
	}
	if ev.Currency != "Diamonds" {
		t.Errorf("Currency = %q, want Diamonds", ev.Currency)
	}
}

func TestGiftDebouncer_SlidingWindowTimeout(t *testing.T) {
	t.Parallel()
	flushedCh := make(chan *chat.Event, 2)

	d := NewGiftDebouncer(60*time.Millisecond, func(ev *chat.Event) {
		flushedCh <- ev
	})
	defer d.Close()

	d.Submit(GiftInput{
		UserID:       "1002",
		UserName:     "viewer2",
		DisplayName:  "Viewer Two",
		GiftID:       202,
		GiftName:     "Finger Heart",
		UnitDiamonds: 5,
		RepeatCount:  1,
		RepeatEnd:    false,
		IsStreakable: true,
	})
	time.Sleep(20 * time.Millisecond)
	d.Submit(GiftInput{
		UserID:       "1002",
		UserName:     "viewer2",
		DisplayName:  "Viewer Two",
		GiftID:       202,
		GiftName:     "Finger Heart",
		UnitDiamonds: 5,
		RepeatCount:  4,
		RepeatEnd:    false,
		IsStreakable: true,
	})

	select {
	case ev := <-flushedCh:
		if ev.Count != 4 {
			t.Errorf("Count = %d, want 4", ev.Count)
		}
		if ev.Amount != 20 {
			t.Errorf("Amount = %v, want 20", ev.Amount)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for debounced gift flush")
	}
}

func TestGiftDebouncer_NonStreakableImmediate(t *testing.T) {
	t.Parallel()
	var flushed []*chat.Event
	d := NewGiftDebouncer(5*time.Second, func(ev *chat.Event) {
		flushed = append(flushed, ev)
	})
	defer d.Close()

	d.Submit(GiftInput{
		UserID:       "9001",
		UserName:     "whale",
		DisplayName:  "Big Whale",
		GiftID:       999,
		GiftName:     "Universe",
		UnitDiamonds: 34999,
		RepeatCount:  1,
		RepeatEnd:    false,
		IsStreakable: false,
	})

	if len(flushed) != 1 {
		t.Fatalf("expected immediate flush for non-streakable gift, got %d", len(flushed))
	}
	if flushed[0].Amount != 34999 {
		t.Errorf("Amount = %v, want 34999", flushed[0].Amount)
	}
}

func TestConnector_ChatFollowAndGiftEvents(t *testing.T) {
	t.Parallel()
	eventsCh := make(chan gotiktoklive.Event, 10)
	var closed sync.Once

	var mu sync.Mutex
	var gotEvents []*chat.Event
	var statuses []ConnectionStatus

	c := NewConnector(
		func(ev *chat.Event) {
			mu.Lock()
			gotEvents = append(gotEvents, ev)
			mu.Unlock()
		},
		func(s ConnectionStatus, _ string) {
			mu.Lock()
			statuses = append(statuses, s)
			mu.Unlock()
		},
	)
	c.waitInterval = 20 * time.Millisecond
	c.debounceWindow = 30 * time.Millisecond
	c.trackUserFn = func(username string) (<-chan gotiktoklive.Event, func(), error) {
		if username != "testcreator" {
			return nil, nil, errors.New("unexpected username")
		}
		return eventsCh, func() {
			closed.Do(func() { close(eventsCh) })
		}, nil
	}

	if err := c.Start("@testcreator"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = c.Stop() }()

	// Send chat event
	eventsCh <- gotiktoklive.ChatEvent{
		Comment: "@otherviewer Hello TikTok!",
		User: &gotiktoklive.User{
			ID:       101,
			Username: "chatter1",
			Nickname: "Chatter One",
		},
	}

	// Send follow event
	eventsCh <- gotiktoklive.UserEvent{
		Event: gotiktoklive.USER_FOLLOW,
		User: &gotiktoklive.User{
			ID:       102,
			Username: "follower1",
			Nickname: "Follower One",
		},
	}

	// Send gift event with RepeatEnd
	eventsCh <- gotiktoklive.GiftEvent{
		ID:          1,
		Name:        "Rose",
		Diamonds:    1,
		Type:        1,
		RepeatCount: 2,
		RepeatEnd:   true,
		User: &gotiktoklive.User{
			ID:       103,
			Username: "gifter1",
			Nickname: "Gifter One",
		},
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(gotEvents)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotEvents) != 3 {
		t.Fatalf("expected 3 events, got %d", len(gotEvents))
	}
	if gotEvents[0].Kind != chat.EventKindMessage || gotEvents[0].Text != "@otherviewer Hello TikTok!" {
		t.Errorf("unexpected event 0: %+v", gotEvents[0])
	}
	if len(gotEvents[0].Mentions) != 1 || gotEvents[0].Mentions[0] != "otherviewer" {
		t.Errorf("expected Mentions=['otherviewer'], got %v", gotEvents[0].Mentions)
	}
	if gotEvents[1].Kind != chat.EventKindFollow || gotEvents[1].DisplayName != "Follower One" {
		t.Errorf("unexpected event 1: %+v", gotEvents[1])
	}
	if gotEvents[2].Kind != chat.EventKindGift || gotEvents[2].Count != 2 {
		t.Errorf("unexpected event 2: %+v", gotEvents[2])
	}
	if len(statuses) == 0 {
		t.Errorf("expected status transitions")
	}
}

func TestExtractRoles_FanClubAndSuperFan(t *testing.T) {
	t.Parallel()
	// 1. Fan Club member (Level 18 via CombineBadge str field)
	fanUser := &gotiktoklive.User{
		ID:       2001,
		Username: "fan18",
		Nickname: "Fan Eighteen",
		Badge: &gotiktoklive.BadgeAttributes{
			Badges: []*gotiktoklive.UserBadge{
				{
					Type: "BADGEDISPLAYTYPE_COMBINE",
					Name: `displayType:BADGEDISPLAYTYPE_COMBINE combine:{icon:{urlList:"https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/fans_badge_icon_lv18.png"} text:{key:"pm_mt_fans_club_name" defaultPattern:"Team Member"} str:"18"}`,
				},
			},
		},
	}
	ev := mapChatEvent(gotiktoklive.ChatEvent{
		Comment: "hello from fan club",
		User:    fanUser,
	})
	if ev == nil {
		t.Fatal("expected mapped chat event")
	}
	if ev.FanClubLevel != 18 {
		t.Errorf("FanClubLevel = %d, want 18", ev.FanClubLevel)
	}
	if len(ev.Roles) != 1 || ev.Roles[0] != "fan_club" {
		t.Errorf("Roles = %v, want [fan_club] (should not falsely match subscriber on 'Team Member')", ev.Roles)
	}

	// 2. Fan Club member via NumberConfig number field
	fanNumUser := &gotiktoklive.User{
		ID:       2002,
		Username: "fan32",
		Badge: &gotiktoklive.BadgeAttributes{
			Badges: []*gotiktoklive.UserBadge{
				{
					Type: "BADGEDISPLAYTYPE_COMBINE",
					Name: `combine:{icon:{uri:"webcast-va/fansclub_badge"} profileCardPanel:{profileContent:{numberConfig:{number: 32}}}}`,
				},
			},
		},
	}
	roles, lvl := extractRoles(fanNumUser, nil)
	if lvl != 32 {
		t.Errorf("lvl = %d, want 32", lvl)
	}
	if len(roles) != 1 || roles[0] != "fan_club" {
		t.Errorf("roles = %v, want [fan_club]", roles)
	}

	// 3. Super Fan (paid LIVE subscriber via UserIdentity.IsSubscriber + Level 10 Fan Club badge)
	superFanUser := &gotiktoklive.User{
		ID:       2003,
		Username: "superfan1",
		Badge: &gotiktoklive.BadgeAttributes{
			Badges: []*gotiktoklive.UserBadge{
				{
					Type: "BADGEDISPLAYTYPE_COMBINE",
					Name: `combine:{icon:{uri:"ttlive_superfan_badge"}}`,
				},
				{
					Type: "BADGEDISPLAYTYPE_COMBINE",
					Name: `combine:{icon:{uri:"fans_badge_lv12"} str: "12"}`,
				},
			},
		},
	}
	sfRoles, sfLvl := extractRoles(superFanUser, &gotiktoklive.UserIdentity{IsSubscriber: true})
	if sfLvl != 12 {
		t.Errorf("sfLvl = %d, want 12", sfLvl)
	}
	if len(sfRoles) != 2 || sfRoles[0] != "subscriber" || sfRoles[1] != "fan_club" {
		t.Errorf("sfRoles = %v, want [subscriber fan_club]", sfRoles)
	}
}

func TestGiftCatalogAndHeartMeInlineImage(t *testing.T) {
	t.Parallel()
	cat := NewGiftCatalog()

	// Default Heart Me lookup by ID or Name
	hmMeta, ok := cat.Lookup(7934, "Heart Me")
	if !ok || hmMeta.ImageURL == "" {
		t.Fatalf("expected default Heart Me icon URL in catalog, got %+v (ok=%v)", hmMeta, ok)
	}

	var got *chat.Event
	d := NewGiftDebouncer(50*time.Millisecond, func(ev *chat.Event) {
		got = ev
	})
	defer d.Close()

	d.Submit(GiftInput{
		UserID:       "501",
		UserName:     "wifestreamviewer",
		DisplayName:  "Wife Stream Viewer",
		GiftID:       7934,
		GiftName:     "Heart Me",
		ImageURL:     hmMeta.ImageURL,
		UnitDiamonds: 1,
		RepeatCount:  1,
		RepeatEnd:    true,
		IsStreakable: false,
	})

	if got == nil {
		t.Fatal("expected Heart Me gift event to flush immediately")
	}
	if got.ItemName != "Heart Me" || got.UnitAmount != 1 || got.Amount != 1 || got.Count != 1 {
		t.Errorf("unexpected Heart Me metadata: ItemName=%q UnitAmount=%v Amount=%v Count=%d", got.ItemName, got.UnitAmount, got.Amount, got.Count)
	}
	if len(got.EmoteSpans) != 1 || got.EmoteSpans[0].URL != hmMeta.ImageURL {
		t.Errorf("expected inline EmoteSpan with Heart Me image URL, got %+v", got.EmoteSpans)
	}
}

func TestHandleTypedEvents_BarrageEmoteAndSubNotify(t *testing.T) {
	t.Parallel()
	var gotEvents []*chat.Event
	c := NewConnector(func(ev *chat.Event) {
		gotEvents = append(gotEvents, ev)
	}, nil)

	// 1. BarrageEvent (FANSLEVELUPGRADE -> Heart Me gift with inline image)
	c.handleRawEventWithStats(gotiktoklive.BarrageEvent{
		MessageID:    1001,
		Type:         "FANSLEVELUPGRADE",
		Content:      "sent a Heart Me",
		CurrentGrade: 5,
		IconURLs:     []string{"https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/heart_me_custom.png"},
		User: &gotiktoklive.User{
			ID:       777,
			Username: "heartfan",
			Nickname: "Heart Fan",
		},
	}, nil)

	// 2. BarrageEvent (SUBSCRIBE)
	c.handleRawEventWithStats(gotiktoklive.BarrageEvent{
		MessageID: 1002,
		Type:      "SUBSCRIBE",
		User: &gotiktoklive.User{
			ID:       778,
			Username: "newsub",
			Nickname: "New Sub",
		},
	}, nil)

	// 3. BarrageEvent (SUBSCRIBEGIFT)
	c.handleRawEventWithStats(gotiktoklive.BarrageEvent{
		MessageID:    1003,
		Type:         "SUBSCRIBEGIFT",
		GiftSubCount: 5,
		User: &gotiktoklive.User{
			ID:       779,
			Username: "subgifter",
			Nickname: "Sub Gifter",
		},
	}, nil)

	// 4. EmoteChatEvent (subscriber custom emote)
	c.handleRawEventWithStats(gotiktoklive.EmoteChatEvent{
		MessageID: 1004,
		User: &gotiktoklive.User{
			ID:       888,
			Username: "subuser",
			Nickname: "Sub User",
		},
		UserIdentity: &gotiktoklive.UserIdentity{
			IsSubscriber: true,
		},
		Emotes: []gotiktoklive.Emote{
			{
				ID:        "em_heart_1",
				ImageURLs: []string{"https://p16-webcast.tiktokcdn.com/img/emote1.png"},
			},
		},
	}, nil)

	// 5. SubNotifyEvent (resubscription 6 months)
	c.handleRawEventWithStats(gotiktoklive.SubNotifyEvent{
		MessageID: 1005,
		User: &gotiktoklive.User{
			ID:       999,
			Username: "loyalsub",
			Nickname: "Loyal Sub",
		},
		SubMonth: 6,
	}, nil)

	if len(gotEvents) != 5 {
		t.Fatalf("expected 5 events from typed gotiktoklive events, got %d", len(gotEvents))
	}

	// Verify Heart Me barrage gift
	ev0 := gotEvents[0]
	if ev0.Kind != chat.EventKindGift || ev0.ItemName != "Heart Me" || len(ev0.EmoteSpans) != 1 {
		t.Errorf("unexpected Heart Me barrage event: %+v", ev0)
	}
	if ev0.EmoteSpans[0].URL != "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/heart_me_custom.png" {
		t.Errorf("unexpected Heart Me image URL: %q", ev0.EmoteSpans[0].URL)
	}
	if ev0.FanClubLevel != 5 {
		t.Errorf("FanClubLevel = %d, want 5", ev0.FanClubLevel)
	}

	// Verify SUBSCRIBE barrage
	if gotEvents[1].Kind != chat.EventKindSub || gotEvents[1].Months != 1 || gotEvents[1].UserName != "newsub" {
		t.Errorf("unexpected SUBSCRIBE barrage event: %+v", gotEvents[1])
	}

	// Verify SUBSCRIBEGIFT barrage
	if gotEvents[2].Kind != chat.EventKindGiftSub || gotEvents[2].Count != 5 || gotEvents[2].UserName != "subgifter" {
		t.Errorf("unexpected SUBSCRIBEGIFT barrage event: %+v", gotEvents[2])
	}

	// Verify EmoteChatEvent
	ev3 := gotEvents[3]
	if ev3.Kind != chat.EventKindMessage || len(ev3.EmoteSpans) != 1 || ev3.EmoteSpans[0].URL != "https://p16-webcast.tiktokcdn.com/img/emote1.png" {
		t.Errorf("unexpected EmoteChat event: %+v", ev3)
	}

	// Verify SubNotifyEvent
	ev4 := gotEvents[4]
	if ev4.Kind != chat.EventKindResub || ev4.Months != 6 {
		t.Errorf("unexpected SubNotify event: %+v", ev4)
	}
}

func TestMapUserEventShare(t *testing.T) {
	t.Parallel()
	ev := mapUserEvent(gotiktoklive.UserEvent{
		Event: gotiktoklive.USER_SHARE,
		User: &gotiktoklive.User{
			ID:       404,
			Username: "sharer1",
			Nickname: "Sharer One",
		},
	})
	if ev == nil {
		t.Fatal("expected non-nil share event")
	}
	if ev.Kind != chat.EventKindShare || ev.UserName != "sharer1" || ev.DisplayName != "Sharer One" {
		t.Errorf("unexpected share event: %+v", ev)
	}
}

func TestIsOfflineErrorAndSummarizePollError(t *testing.T) {
	t.Parallel()
	offlineErrs := []error{
		ErrStreamNotLive,
		fmt.Errorf("wrap: %w", ErrStreamNotLive),
		gotiktoklive.ErrUserOffline,
		gotiktoklive.ErrLiveHasEnded,
		gotiktoklive.ErrUserNotFound,
	}
	for _, err := range offlineErrs {
		if !isOfflineError(err) {
			t.Errorf("expected isOfflineError(%v) = true", err)
		}
	}

	realErrs := []struct {
		err     error
		wantSub string
	}{
		{gotiktoklive.ErrRateLimitExceeded, "Rate limit exceeded"},
		{&gotiktoklive.ErrIPBlockedOrBanned{}, "Blocked or CAPTCHA"},
		{gotiktoklive.UserNotFound{}, "TikTok user not found"},
		{errors.New("dial tcp timeout"), "Connection error"},
	}
	for _, tc := range realErrs {
		if isOfflineError(tc.err) {
			t.Errorf("expected isOfflineError(%v) = false", tc.err)
		}
		got := summarizePollError(tc.err)
		if !strings.Contains(got, tc.wantSub) {
			t.Errorf("summarizePollError(%v) = %q, want substring %q", tc.err, got, tc.wantSub)
		}
	}
}

func TestHandleRawEvent_PointerAndValueDisconnectEvent(t *testing.T) {
	t.Parallel()
	c := NewConnector(nil, nil)

	if !c.handleRawEventWithStats(gotiktoklive.DisconnectEvent{}, nil) {
		t.Error("expected value gotiktoklive.DisconnectEvent to trigger disconnect")
	}
	if !c.handleRawEventWithStats(&gotiktoklive.DisconnectEvent{}, nil) {
		t.Error("expected pointer *gotiktoklive.DisconnectEvent to trigger disconnect")
	}
}

func TestConnector_IdleWatchdogForcesReconnect(t *testing.T) {
	t.Parallel()
	var connectAttempts atomic.Int32
	var closeCalls atomic.Int32

	c := NewConnector(nil, nil)
	c.waitInterval = 15 * time.Millisecond
	c.streamIdleTimeout = 40 * time.Millisecond
	c.heartbeatInterval = 25 * time.Millisecond

	c.trackUserFn = func(_ string) (<-chan gotiktoklive.Event, func(), error) {
		connectAttempts.Add(1)
		// Stalled channel that never sends events nor closes on its own
		ch := make(chan gotiktoklive.Event)
		var once sync.Once
		return ch, func() {
			once.Do(func() {
				closeCalls.Add(1)
			})
		}, nil
	}

	if err := c.Start("@stalledstream"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = c.Stop() }()

	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		if connectAttempts.Load() >= 2 && closeCalls.Load() >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if connectAttempts.Load() < 2 {
		t.Fatalf("expected watchdog to force at least 2 connect attempts, got %d", connectAttempts.Load())
	}
	if closeCalls.Load() < 1 {
		t.Fatalf("expected closeFn to be called on stalled stream, got %d", closeCalls.Load())
	}
}

func TestConnector_SurfacesPollErrorAndRecovers(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var details []string
	var statuses []ConnectionStatus

	c := NewConnector(nil, func(s ConnectionStatus, detail string) {
		mu.Lock()
		statuses = append(statuses, s)
		details = append(details, detail)
		mu.Unlock()
	})
	c.waitInterval = 15 * time.Millisecond

	var calls atomic.Int32
	c.trackUserFn = func(_ string) (<-chan gotiktoklive.Event, func(), error) {
		n := calls.Add(1)
		if n == 1 {
			return nil, nil, fmt.Errorf("signer: %w", gotiktoklive.ErrRateLimitExceeded)
		}
		ch := make(chan gotiktoklive.Event, 1)
		return ch, func() {}, nil
	}

	if err := c.Start("@recoveruser"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = c.Stop() }()

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if c.Status() == StatusConnected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if c.Status() != StatusConnected {
		t.Fatalf("expected connector to recover to StatusConnected, got %s", c.Status())
	}

	mu.Lock()
	defer mu.Unlock()
	foundRateLimitDetail := false
	for _, d := range details {
		if strings.Contains(d, "Rate limit exceeded") {
			foundRateLimitDetail = true
			break
		}
	}
	if !foundRateLimitDetail {
		t.Errorf("expected status detail to surface rate limit error, got details=%v", details)
	}
}

func TestConnector_CheckLiveUser(t *testing.T) {
	t.Parallel()
	c := NewConnector(nil, nil)
	c.checkLiveFn = func(_ context.Context, username string) (bool, error) {
		return username == "livestreamer", nil
	}

	live, err := c.CheckLiveUser(context.Background(), "https://www.tiktok.com/@livestreamer/live")
	if err != nil || !live {
		t.Errorf("CheckLiveUser(livestreamer) = %v, %v; want true, nil", live, err)
	}

	live, err = c.CheckLiveUser(context.Background(), "@offlinestreamer")
	if err != nil || live {
		t.Errorf("CheckLiveUser(offlinestreamer) = %v, %v; want false, nil", live, err)
	}
}

func TestGiftCatalogListAndLikeEventEmission(t *testing.T) {
	t.Parallel()
	cat := NewGiftCatalog()
	cat.Register(GiftCatalogEntry{ID: 500, Name: "Galaxy", Diamonds: 1000})
	cat.Register(GiftCatalogEntry{ID: 600, Name: "Alpha Gift", Diamonds: 10})

	list := cat.List()
	if len(list) < 4 {
		t.Fatalf("expected >= 4 gifts in catalog, got %d", len(list))
	}
	if list[0].Name != "Alpha Gift" {
		t.Fatalf("expected alphabetical sorting with Alpha Gift first, got %q", list[0].Name)
	}

	var mu sync.Mutex
	var got []*chat.Event
	c := NewConnector(func(ev *chat.Event) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
	}, nil)
	c.mu.Lock()
	c.username = "creator"
	c.mu.Unlock()

	likeUser := &gotiktoklive.User{ID: 42, Username: "liker", Nickname: "Liker"}
	c.handleRawEventWithStats(gotiktoklive.LikeEvent{
		MessageID:  777,
		Likes:      15,
		TotalLikes: 1200,
		User:       likeUser,
	}, nil)
	// Likes <= 0 should not emit
	c.handleRawEventWithStats(gotiktoklive.LikeEvent{
		MessageID: 778,
		Likes:     0,
		User:      likeUser,
	}, nil)

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected 1 like event, got %d", len(got))
	}
	ev := got[0]
	if ev.Kind != chat.EventKindLike || ev.Platform != "tiktok" || ev.Count != 15 || ev.Amount != 15 || ev.UnitAmount != 1200 || ev.Currency != "likes" {
		t.Fatalf("unexpected like event: %+v", ev)
	}
	if ev.IsPaidOrEvent() {
		t.Fatal("like event must not be treated as IsPaidOrEvent")
	}
}

func TestMapChatEvent_PreservesSeparateUserFields(t *testing.T) {
	t.Parallel()
	ev := mapChatEvent(gotiktoklive.ChatEvent{
		MessageID: 42,
		Comment:   "hello chat",
		User: &gotiktoklive.User{
			ID:       7001234567890,
			Username: "real.viewer_99",
			Nickname: "Sarah ✨",
		},
	})
	if ev == nil {
		t.Fatal("mapChatEvent returned nil")
	}
	if ev.UserID != "7001234567890" {
		t.Errorf("UserID = %q, want %q", ev.UserID, "7001234567890")
	}
	if ev.UserName != "real.viewer_99" {
		t.Errorf("UserName = %q, want %q", ev.UserName, "real.viewer_99")
	}
	if ev.DisplayName != "Sarah ✨" {
		t.Errorf("DisplayName = %q, want %q", ev.DisplayName, "Sarah ✨")
	}
}

func TestMapChatEvent_InvisibleNicknameFallsBackToUsername(t *testing.T) {
	t.Parallel()
	ev := mapChatEvent(gotiktoklive.ChatEvent{
		MessageID: 99,
		Comment:   "Oh",
		User: &gotiktoklive.User{
			ID:       700999,
			Username: "neukenleven",
			Nickname: "\uFE0F",
		},
	})
	if ev == nil {
		t.Fatal("mapChatEvent returned nil")
	}
	if ev.UserName != "neukenleven" {
		t.Errorf("UserName = %q, want %q", ev.UserName, "neukenleven")
	}
	if ev.DisplayName != "neukenleven" {
		t.Errorf("DisplayName = %q, want %q", ev.DisplayName, "neukenleven")
	}
}

func TestTikTokAvatarExtractionAndRoomLikesCallback(t *testing.T) {
	t.Parallel()
	ev := mapChatEvent(gotiktoklive.ChatEvent{
		MessageID: 101,
		Comment:   "nice!",
		User: &gotiktoklive.User{
			ID:       555,
			Username: "avatar_user",
			Nickname: "Avatar User",
			ProfilePicture: &gotiktoklive.ProfilePicture{
				Urls: []string{"", "https://p16-sign.tiktokcdn-us.com/avatar.webp"},
			},
		},
	})
	if ev == nil || ev.AvatarURL != "https://p16-sign.tiktokcdn-us.com/avatar.webp" {
		t.Fatalf("expected AvatarURL on chat event, got %+v", ev)
	}

	likeEv := mapLikeEvent(gotiktoklive.LikeEvent{
		MessageID:  102,
		Likes:      5,
		TotalLikes: 500,
		User: &gotiktoklive.User{
			ID:       556,
			Username: "like_user",
			Nickname: "Like User",
			ProfilePicture: &gotiktoklive.ProfilePicture{
				Urls: []string{"https://p16-sign.tiktokcdn-us.com/liker.webp"},
			},
		},
	})
	if likeEv == nil || likeEv.AvatarURL != "https://p16-sign.tiktokcdn-us.com/liker.webp" {
		t.Fatalf("expected AvatarURL on like event, got %+v", likeEv)
	}

	var gotChan string
	var gotTotal int
	c := NewConnector(nil, nil)
	c.SetOnRoomLikes(func(ch string, total int) {
		gotChan = ch
		gotTotal = total
	})
	c.mu.Lock()
	cb := c.onRoomLikes
	c.mu.Unlock()
	if cb == nil {
		t.Fatal("expected onRoomLikes callback to be registered")
	}
	cb("creator", 4200)
	if gotChan != "creator" || gotTotal != 4200 {
		t.Fatalf("got (%q, %d), want (%q, %d)", gotChan, gotTotal, "creator", 4200)
	}
}

func TestConnectorOutboundChatSender(t *testing.T) {
	t.Parallel()
	c := NewConnector(nil, nil)
	if c.CanSendChat() {
		t.Fatal("expected CanSendChat() == false before SetOutboundChatSender")
	}
	if err := c.SendChatMessage(t.Context(), "hello"); err == nil {
		t.Fatal("expected error when outbound chat sender is not configured")
	}

	var sent string
	c.SetOutboundChatSender(func(_ context.Context, text string) error {
		sent = text
		return nil
	})
	if !c.CanSendChat() {
		t.Fatal("expected CanSendChat() == true after SetOutboundChatSender")
	}
	if err := c.SendChatMessage(t.Context(), "   "); err == nil {
		t.Fatal("expected error on blank message")
	}
	if err := c.SendChatMessage(t.Context(), "  Hello TikTok!  "); err != nil {
		t.Fatalf("SendChatMessage failed: %v", err)
	}
	if sent != "Hello TikTok!" {
		t.Fatalf("sent = %q, want %q", sent, "Hello TikTok!")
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

	conn := NewConnector(nil, func(st ConnectionStatus, _ string) {
		if st == StatusWaitingForStream {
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
	conn.updateStatusLocked(StatusWaitingForStream, "@creator")
	conn.updateStatusLocked(StatusConnected, "@creator")
	conn.mu.Unlock()

	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		t.Fatal("timed out waiting for StatusWaitingForStream callback")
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
	if len(got) != 2 || got[0] != StatusWaitingForStream || got[1] != StatusConnected {
		t.Fatalf("status callback order = %v, want [%s %s]", got, StatusWaitingForStream, StatusConnected)
	}
}




