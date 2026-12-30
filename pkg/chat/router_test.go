package chat

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestRouterVoiceResolutionHierarchy(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "af_bella"

	p := cfg.Platforms["twitch"]
	p.Overrides.OverrideRules = true
	p.Overrides.DefaultVoice = "am_adam"
	cfg.Platforms["twitch"] = p

	// 1. Global fallback when platform override is not enabled
	eventGlobal := &Event{Platform: "youtube", Kind: EventKindMessage, Text: "hi"}
	res := router.Resolve(eventGlobal, cfg)
	if res.VoiceID != "af_bella" {
		t.Errorf("expected global default voice 'af_bella', got %q", res.VoiceID)
	}

	// 2. Platform override
	eventTwitch := &Event{Platform: "twitch", Kind: EventKindMessage, Text: "hi"}
	res = router.Resolve(eventTwitch, cfg)
	if res.VoiceID != "am_adam" {
		t.Errorf("expected platform override voice 'am_adam', got %q", res.VoiceID)
	}

	// 3. Event-specific voice override
	eventCustom := &Event{Platform: "twitch", Kind: EventKindMessage, VoiceOverride: "bf_emma", Text: "hi"}
	res = router.Resolve(eventCustom, cfg)
	if res.VoiceID != "bf_emma" {
		t.Errorf("expected event voice override 'bf_emma', got %q", res.VoiceID)
	}

	// 4. Viewer override takes highest precedence
	cfg.Viewers["twitch:vip1"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "vip1",
		Voice:    "bm_george",
	}
	eventViewer := &Event{Platform: "twitch", UserID: "vip1", VoiceOverride: "bf_emma", Kind: EventKindMessage, Text: "hi"}
	res = router.Resolve(eventViewer, cfg)
	if res.VoiceID != "bm_george" {
		t.Errorf("expected viewer override voice 'bm_george', got %q", res.VoiceID)
	}
}

func TestRouterVoiceResolutionCaseInsensitive(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()

	cfg.Viewers["twitch:mrpoundsign"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "MrPoundSign",
		Voice:    "am_adam",
	}

	event := &Event{
		Platform: "twitch",
		UserID:   "mrpoundsign",
		UserName: "MrPoundSign",
		Kind:     EventKindMessage,
		Text:     "test voice",
	}

	res := router.Resolve(event, cfg)
	if res.VoiceID != "am_adam" {
		t.Errorf("expected voice 'am_adam', got %q", res.VoiceID)
	}

	eventUpper := &Event{
		Platform: "twitch",
		UserID:   "MRPOUNDSIGN",
		UserName: "mrpoundsign",
		Kind:     EventKindMessage,
		Text:     "test voice",
	}
	resUpper := router.Resolve(eventUpper, cfg)
	if resUpper.VoiceID != "am_adam" {
		t.Errorf("expected voice 'am_adam' for uppercase lookup, got %q", resUpper.VoiceID)
	}
}

func TestRouterSpeedResolution(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultSpeed = 1.2

	// 1. Global default
	event := &Event{Platform: "twitch", Kind: EventKindMessage, Text: "hi"}
	res := router.Resolve(event, cfg)
	if res.Speed != 1.2 {
		t.Errorf("expected default speed 1.2, got %f", res.Speed)
	}

	// 2. Viewer with default 1.0x multiplier inherits global 1.2x speed
	cfg.Viewers["twitch:default_user"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "default_user",
		Voice:    "af_sarah",
		Speed:    1.0,
	}
	eventDefaultViewer := &Event{Platform: "twitch", UserID: "default_user", Kind: EventKindMessage, Text: "hi"}
	res = router.Resolve(eventDefaultViewer, cfg)
	if res.Speed != 1.2 {
		t.Errorf("expected viewer with 1.0x multiplier to speak at global 1.2x speed, got %f", res.Speed)
	}

	// 3. Viewer with custom 1.25x multiplier scales relative to global 1.2x speed (1.2 * 1.25 = 1.5)
	cfg.Viewers["twitch:fast_user"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "fast_user",
		Speed:    1.25,
	}
	eventViewer := &Event{Platform: "twitch", UserID: "fast_user", Kind: EventKindMessage, Text: "hi"}
	res = router.Resolve(eventViewer, cfg)
	if res.Speed < 1.499 || res.Speed > 1.501 {
		t.Errorf("expected viewer speed 1.5 (1.2 * 1.25), got %f", res.Speed)
	}

	// 4. Platform override base speed * viewer multiplier (1.1 * 1.25 = 1.375)
	p := cfg.Platforms["twitch"]
	p.Overrides.OverrideRules = true
	p.Overrides.DefaultSpeed = 1.1
	cfg.Platforms["twitch"] = p

	res = router.Resolve(event, cfg)
	if res.Speed != 1.1 {
		t.Errorf("expected platform speed 1.1, got %f", res.Speed)
	}
	res = router.Resolve(eventViewer, cfg)
	if res.Speed < 1.374 || res.Speed > 1.376 {
		t.Errorf("expected platform*viewer speed 1.375 (1.1 * 1.25), got %f", res.Speed)
	}
}

func TestRouterPitchResolution(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultPitch = 2.0

	// 1. Default chatter inherits global base pitch
	evDefault := &Event{Platform: "twitch", UserID: "regular", Kind: EventKindMessage, Text: "hi"}
	res := router.Resolve(evDefault, cfg)
	if res.Pitch != 2.0 {
		t.Errorf("expected global pitch 2.0, got %v", res.Pitch)
	}

	// 2. Per-viewer pitch offset adds to base pitch (2.0 + 3.5 = 5.5)
	cfg.Viewers["twitch:chip"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "chip",
		Pitch:    3.5,
	}
	evChip := &Event{Platform: "twitch", UserID: "chip", Kind: EventKindMessage, Text: "squeak"}
	res = router.Resolve(evChip, cfg)
	if res.Pitch != 5.5 {
		t.Errorf("expected combined pitch 5.5 (2.0 + 3.5), got %v", res.Pitch)
	}

	// 3. Clamps at MaxPitchSemitones (+12)
	cfg.Viewers["twitch:ultra"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "ultra",
		Pitch:    11.0,
	}
	res = router.Resolve(&Event{Platform: "twitch", UserID: "ultra", Kind: EventKindMessage, Text: "hi"}, cfg)
	if res.Pitch != config.MaxPitchSemitones {
		t.Errorf("expected clamped pitch %v, got %v", config.MaxPitchSemitones, res.Pitch)
	}

	// 4. Platform custom voice override replaces base pitch, viewer offset still adds
	p := cfg.Platforms["twitch"]
	p.Overrides.VoiceOverrideMode = config.OverrideModeCustom
	p.Overrides.DefaultPitch = -3.0
	cfg.Platforms["twitch"] = p
	res = router.Resolve(evDefault, cfg)
	if res.Pitch != -3.0 {
		t.Errorf("expected platform override pitch -3.0, got %v", res.Pitch)
	}
	res = router.Resolve(evChip, cfg)
	if res.Pitch != 0.5 {
		t.Errorf("expected platform+viewer pitch 0.5 (-3.0 + 3.5), got %v", res.Pitch)
	}

	// 5. Notification alert PitchOverride takes precedence on non-chat events
	alertEv := &Event{Platform: "twitch", UserID: "chip", Kind: EventKindSub, PitchOverride: 6.0}
	res = router.Resolve(alertEv, cfg)
	if res.Pitch != 6.0 {
		t.Errorf("expected alert PitchOverride 6.0, got %v", res.Pitch)
	}
}

func TestRouterTextFormatting(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.SpeakNames = true

	// Standard message with speak_names = true (naturalize_names = true by default)
	event := &Event{
		Platform:    "twitch",
		UserName:    "bob",
		DisplayName: "BobTheStreamer",
		Kind:        EventKindMessage,
		Text:        "hello world",
	}

	res := router.Resolve(event, cfg)
	if res.Text != "Bob The Streamer says: hello world" {
		t.Errorf("expected 'Bob The Streamer says: hello world', got %q", res.Text)
	}

	cfg.GlobalChatRules.NaturalizeNames = false
	router.ResetSpeaker()
	res = router.Resolve(event, cfg)
	if res.Text != "BobTheStreamer says: hello world" {
		t.Errorf("expected 'BobTheStreamer says: hello world' when NaturalizeNames is false, got %q", res.Text)
	}
	cfg.GlobalChatRules.NaturalizeNames = true
	router.ResetSpeaker()

	// Nickname override in viewers
	cfg.Viewers["twitch:bob_id"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "bob_id",
		Nickname: "Bobby",
	}
	event.UserID = "bob_id"
	res = router.Resolve(event, cfg)
	if res.Text != "Bobby says: hello world" {
		t.Errorf("expected 'Bobby says: hello world', got %q", res.Text)
	}

	// Speak names = false
	cfg.GlobalChatRules.SpeakNames = false
	res = router.Resolve(event, cfg)
	if res.Text != "hello world" {
		t.Errorf("expected 'hello world', got %q", res.Text)
	}

	// Speak platform name = true
	cfg.GlobalChatRules.SpeakPlatformName = true
	res = router.Resolve(event, cfg)
	if res.Text != "twitch, hello world" {
		t.Errorf("expected 'twitch, hello world', got %q", res.Text)
	}

	// Leading '@' in YouTube/TikTok/Kick display names should never be spoken as "at"
	cfg.GlobalChatRules.SpeakNames = true
	cfg.GlobalChatRules.SpeakPlatformName = false
	ytEvent := &Event{
		Platform:    "youtube",
		UserName:    "@mrpoundsign",
		DisplayName: "@mrpoundsign",
		Kind:        EventKindMessage,
		Text:        "testing youtube handle",
	}
	resYT := router.Resolve(ytEvent, cfg)
	if resYT.Text != "mrpoundsign says: testing youtube handle" {
		t.Errorf("expected 'mrpoundsign says: testing youtube handle', got %q", resYT.Text)
	}

	// Per-setting platform overrides (SpeakNamesMode = off, SpeakPlatformNameMode = on) honored by Router
	ytCfg := cfg.Platforms["youtube"]
	ytCfg.Overrides.SpeakNamesMode = config.OverrideModeOff
	ytCfg.Overrides.SpeakPlatformNameMode = config.OverrideModeOn
	cfg.Platforms["youtube"] = ytCfg

	resYTOverride := router.Resolve(ytEvent, cfg)
	if resYTOverride.Text != "youtube, testing youtube handle" {
		t.Errorf("expected 'youtube, testing youtube handle', got %q", resYTOverride.Text)
	}
}

func TestRouterNotificationEvents(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()

	eventSub := &Event{
		Platform: "twitch",
		UserName: "alice",
		Kind:     EventKindSub,
	}
	res := router.Resolve(eventSub, cfg)
	if res.Text != "alice just subscribed!" {
		t.Errorf("expected 'alice just subscribed!', got %q", res.Text)
	}

	eventResub := &Event{
		Platform: "twitch",
		UserName: "charlie",
		Kind:     EventKindResub,
		Months:   6,
	}
	res = router.Resolve(eventResub, cfg)
	if res.Text != "charlie resubscribed for 6 months!" {
		t.Errorf("expected 'charlie resubscribed for 6 months!', got %q", res.Text)
	}

	eventCheer := &Event{
		Platform: "twitch",
		UserName: "dan",
		Kind:     EventKindCheer,
		Amount:   500,
		Text:     "hype train!",
	}
	res = router.Resolve(eventCheer, cfg)
	if res.Text != "dan cheered 500 bits: hype train!" {
		t.Errorf("expected 'dan cheered 500 bits: hype train!', got %q", res.Text)
	}

	eventStreak := &Event{
		Platform: "twitch",
		UserName: "wifestreamer",
		Kind:     EventKindWatchStreak,
		Count:    5,
		Amount:   450,
		Text:     "Five in a row!",
	}
	res = router.Resolve(eventStreak, cfg)
	if res.Text != "wifestreamer is on a 5 stream watch streak! Five in a row!" {
		t.Errorf("unexpected watch streak speech: %q", res.Text)
	}

	eventGiftRedemp := &Event{
		Platform:  "youtube",
		UserName:  "lucky",
		Kind:      EventKindGiftRedemption,
		Recipient: "gifter123",
	}
	res = router.Resolve(eventGiftRedemp, cfg)
	if res.Text != "lucky received a gift membership from gifter123!" {
		t.Errorf("unexpected gift redemption speech: %q", res.Text)
	}
}

func TestRouterCoalesceConsecutiveMessages(t *testing.T) {
	router := NewRouter()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	router.SetClock(func() time.Time { return now })

	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.SpeakNames = true
	cfg.GlobalChatRules.SpeakPlatformName = true
	cfg.GlobalChatRules.CoalesceConsecutiveSeconds = 20

	msg1 := &Event{
		Platform: "twitch",
		UserID:   "u-alice",
		UserName: "alice",
		Kind:     EventKindMessage,
		Text:     "hey everyone!",
	}
	res1 := router.Resolve(msg1, cfg)
	if res1.Coalesced {
		t.Errorf("expected first message not to be coalesced")
	}
	if res1.Text != "twitch, alice says: hey everyone!" {
		t.Errorf("unexpected first message text: %q", res1.Text)
	}

	// Second message from same viewer 5s later -> coalesced (omits both platform and '<User> says:')
	now = now.Add(5 * time.Second)
	msg2 := &Event{
		Platform: "twitch",
		UserID:   "u-alice",
		UserName: "alice",
		Kind:     EventKindMessage,
		Text:     "how is the stream going?",
	}
	res2 := router.Resolve(msg2, cfg)
	if !res2.Coalesced {
		t.Errorf("expected second message within 20s window to be coalesced")
	}
	if res2.Text != "how is the stream going?" {
		t.Errorf("expected coalesced text 'how is the stream going?', got %q", res2.Text)
	}

	// Third message after window expires (25s after msg2) -> speaks platform and name again
	now = now.Add(25 * time.Second)
	msg3 := &Event{
		Platform: "twitch",
		UserID:   "u-alice",
		UserName: "alice",
		Kind:     EventKindMessage,
		Text:     "i am back!",
	}
	res3 := router.Resolve(msg3, cfg)
	if res3.Coalesced {
		t.Errorf("expected message after window expiry not to be coalesced")
	}
	if res3.Text != "twitch, alice says: i am back!" {
		t.Errorf("unexpected text after window expiry: %q", res3.Text)
	}

	// TouchSpeaker refreshes the window (e.g. when long speech finishes playing)
	now = now.Add(15 * time.Second)
	router.TouchSpeaker(msg3)
	now = now.Add(10 * time.Second) // 25s since msg3 resolved, but only 10s since TouchSpeaker
	msg4 := &Event{
		Platform: "twitch",
		UserID:   "u-alice",
		UserName: "alice",
		Kind:     EventKindMessage,
		Text:     "still within touched window",
	}
	res4 := router.Resolve(msg4, cfg)
	if !res4.Coalesced || res4.Text != "still within touched window" {
		t.Errorf("expected message within touched window to coalesce, got coalesced=%v text=%q", res4.Coalesced, res4.Text)
	}

	// Interleaved message from another viewer breaks the streak
	now = now.Add(2 * time.Second)
	bobMsg := &Event{
		Platform: "twitch",
		UserID:   "u-bob",
		UserName: "bob",
		Kind:     EventKindMessage,
		Text:     "hi alice",
	}
	resBob := router.Resolve(bobMsg, cfg)
	if resBob.Coalesced || resBob.Text != "twitch, bob says: hi alice" {
		t.Errorf("unexpected bob speech: %+v", resBob)
	}

	now = now.Add(2 * time.Second)
	res5 := router.Resolve(msg2, cfg)
	if res5.Coalesced || res5.Text != "twitch, alice says: how is the stream going?" {
		t.Errorf("expected alice after bob to re-announce name, got coalesced=%v text=%q", res5.Coalesced, res5.Text)
	}

	// Interleaved notification alert (e.g. sub) also resets speaker streak
	now = now.Add(2 * time.Second)
	subEv := &Event{
		Platform: "twitch",
		UserID:   "u-charlie",
		UserName: "charlie",
		Kind:     EventKindSub,
	}
	_ = router.Resolve(subEv, cfg)

	now = now.Add(2 * time.Second)
	res6 := router.Resolve(msg2, cfg)
	if res6.Coalesced {
		t.Errorf("expected alice after sub alert not to be coalesced")
	}

	// ResetSpeaker explicitly clears continuation state
	now = now.Add(2 * time.Second)
	router.ResetSpeaker()
	res7 := router.Resolve(msg2, cfg)
	if res7.Coalesced {
		t.Errorf("expected alice after ResetSpeaker() not to be coalesced")
	}

	// ResolveWithOptions(..., commitState=false) does not advance state until RecordSpoken is called
	router.ResetSpeaker()
	preview := router.ResolveWithOptions(msg1, cfg, false)
	if preview.Coalesced {
		t.Errorf("expected preview not to coalesce")
	}
	secondWithoutCommit := router.ResolveWithOptions(msg2, cfg, false)
	if secondWithoutCommit.Coalesced {
		t.Errorf("expected second ResolveWithOptions(commitState=false) not to coalesce when first was not committed")
	}
	router.RecordSpoken(msg1, cfg)
	now = now.Add(3 * time.Second)
	afterCommit := router.ResolveWithOptions(msg2, cfg, false)
	if !afterCommit.Coalesced || afterCommit.Text != "how is the stream going?" {
		t.Errorf("expected ResolveWithOptions after RecordSpoken to coalesce, got %+v", afterCommit)
	}
}

func TestRouterOutgoingRaidFormatting(t *testing.T) {
	router := NewRouter()

	ev := &Event{
		Platform:    "twitch",
		Channel:     "mrpoundsign",
		Kind:        EventKindOutgoingRaid,
		UserID:      "9001",
		UserName:    "peeper49",
		DisplayName: "Peeper49",
		Count:       4,
		Text:        "raided Peeper49 with 4 viewers!",
	}

	// Default config includes Twitch "outgoing_raid" template (with NaturalizeNames=true).
	cfg := config.DefaultConfig()
	res := router.Resolve(ev, cfg)
	if res.Text != "Raiding Peeper 49 with 4 viewers!" {
		t.Fatalf("expected default outgoing_raid speech %q, got %q", "Raiding Peeper 49 with 4 viewers!", res.Text)
	}

	// Without a configured notification template, formatEventText must still use
	// the EventKindOutgoingRaid template instead of falling back to "{user}: {message}".
	noNotifCfg := config.DefaultConfig()
	pCfg := noNotifCfg.Platforms["twitch"]
	pCfg.Notifications = nil
	noNotifCfg.Platforms["twitch"] = pCfg
	resFallback := router.Resolve(ev, noNotifCfg)
	if resFallback.Text != "Raiding Peeper 49 with 4 viewers!" {
		t.Fatalf("expected fallback outgoing_raid speech %q, got %q", "Raiding Peeper 49 with 4 viewers!", resFallback.Text)
	}
}

func TestRouterSpatialSeatResolutionAndCommit(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()

	msg := &Event{
		Platform:    "twitch",
		UserID:      "u1",
		UserName:    "chatter_one",
		DisplayName: "ChatterOne",
		Kind:        EventKindMessage,
		Text:        "hello!",
	}
	// Disabled by default: neither ResolveWithOptions nor AssignChatterPosition assigns or commits seats.
	if resOff := router.ResolveWithOptions(msg, cfg, true); resOff.SpatialSeat != nil {
		t.Fatalf("expected nil SpatialSeat when spatial audio is disabled, got %+v", resOff.SpatialSeat)
	}
	if seatOff := router.AssignChatterPosition(msg, cfg); seatOff != nil {
		t.Fatalf("expected nil AssignChatterPosition when spatial audio is disabled, got %+v", seatOff)
	}

	cfg.Audio.SpatialAudio.Enabled = true
	res := router.ResolveWithOptions(msg, cfg, false)
	if res.SpatialSeat == nil {
		t.Fatal("expected SpatialSeat populated for chat message when spatial audio enabled")
	}
	router.RecordChatterPosition(msg, res.SpatialSeat.Index)

	// Second distinct chatter must not collide with committed seat.
	msg2 := &Event{
		Platform: "twitch",
		UserID:   "u2",
		UserName: "chatter_two",
		Kind:     EventKindMessage,
		Text:     "hey!",
	}
	res2 := router.ResolveWithOptions(msg2, cfg, true)
	if res2.SpatialSeat == nil {
		t.Fatal("expected SpatialSeat populated for second chatter")
	}
	if res2.SpatialSeat.Index == res.SpatialSeat.Index {
		t.Fatalf("expected distinct seats for distinct chatters, both got %d", res.SpatialSeat.Index)
	}

	// Non-message alert leaves SpatialSeat nil when SpatializeAlerts is false.
	alertEv := &Event{
		Platform: "twitch",
		UserID:   "u3",
		UserName: "raider",
		Kind:     EventKindSub,
	}
	resAlertOff := router.ResolveWithOptions(alertEv, cfg, true)
	if resAlertOff.SpatialSeat != nil {
		t.Fatalf("expected nil SpatialSeat for alert when SpatializeAlerts=false, got %+v", resAlertOff.SpatialSeat)
	}

	// With SpatializeAlerts=true, alert resolves a SpatialSeat.
	cfg.Audio.SpatialAudio.SpatializeAlerts = true
	resAlertOn := router.ResolveWithOptions(alertEv, cfg, true)
	if resAlertOn.SpatialSeat == nil {
		t.Fatal("expected SpatialSeat populated for alert when SpatializeAlerts=true")
	}

	router.ResetChatterPositions()
}

func TestRouterAssignChatterPositionConcurrentDistinct(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()
	cfg.Audio.SpatialAudio.Enabled = true

	const n = 27
	seats := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			platform := "twitch"
			if idx%2 == 1 {
				platform = "youtube"
			}
			seat := router.AssignChatterPosition(&Event{
				Platform: platform,
				UserID:   fmt.Sprintf("uid-%d", idx),
				UserName: fmt.Sprintf("concurrent_chatter_%d", idx),
				Kind:     EventKindMessage,
			}, cfg)
			if seat == nil {
				seats[idx] = -1
				return
			}
			seats[idx] = seat.Index
		}(i)
	}
	close(start)
	wg.Wait()

	seen := make(map[int]struct{}, n)
	for i, s := range seats {
		if s < 0 {
			t.Fatalf("goroutine %d received nil seat", i)
		}
		if _, dup := seen[s]; dup {
			t.Fatalf("concurrent AssignChatterPosition produced duplicate seat %d", s)
		}
		seen[s] = struct{}{}
	}
}

func TestRouterGiftSubSingularAndPlural(t *testing.T) {
	router := NewRouter()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.NaturalizeNames = false

	tests := []struct {
		name      string
		cfgMod    func(*config.Config)
		event     *Event
		wantText  string
	}{
		{
			name: "twitch default plural",
			event: &Event{
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       5,
			},
			wantText: "Alice gifted 5 subscriptions!",
		},
		{
			name: "twitch default singular with recipient",
			event: &Event{
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       1,
				Recipient:   "Bob",
			},
			wantText: "Alice gifted a subscription to Bob!",
		},
		{
			name: "twitch default singular without recipient",
			event: &Event{
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       1,
			},
			wantText: "Alice gifted a subscription!",
		},
		{
			name: "twitch default zero count coerces to singular",
			event: &Event{
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       0,
			},
			wantText: "Alice gifted a subscription!",
		},
		{
			name: "fallback template singular with recipient",
			cfgMod: func(c *config.Config) {
				c.Platforms = map[string]config.PlatformConfig{}
			},
			event: &Event{
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       1,
				Recipient:   "Bob",
			},
			wantText: "Alice gifted a subscription to Bob!",
		},
		{
			name: "fallback template plural",
			cfgMod: func(c *config.Config) {
				c.Platforms = map[string]config.PlatformConfig{}
			},
			event: &Event{
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       3,
			},
			wantText: "Alice gifted 3 subscriptions!",
		},
		{
			name: "youtube default singular",
			event: &Event{
				Platform:    "youtube",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       1,
			},
			wantText: "Alice gifted a membership!",
		},
		{
			name: "tiktok default singular",
			event: &Event{
				Platform:    "tiktok",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       1,
			},
			wantText: "Alice gifted a Super Fan membership!",
		},
		{
			name: "custom user template preserved verbatim for count 1",
			cfgMod: func(c *config.Config) {
				p := c.Platforms["twitch"]
				n := p.Notifications["gift_sub"]
				n.Template = "{user} dropped {count} hype bombs!"
				p.Notifications["gift_sub"] = n
				c.Platforms["twitch"] = p
			},
			event: &Event{
				Platform:    "twitch",
				UserName:    "alice",
				DisplayName: "Alice",
				Kind:        EventKindGiftSub,
				Count:       1,
			},
			wantText: "Alice dropped 1 hype bombs!",
		},
		{
			name: "twitch gift redemption uses subscription wording",
			event: &Event{
				Platform:    "twitch",
				UserName:    "lucky",
				DisplayName: "Lucky",
				Kind:        EventKindGiftRedemption,
				Recipient:   "Alice",
			},
			wantText: "Lucky received a gift subscription from Alice!",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runCfg := cfg.Clone()
			if tc.cfgMod != nil {
				tc.cfgMod(runCfg)
			}
			got := router.Resolve(tc.event, runCfg)
			if got.Text != tc.wantText {
				t.Errorf("got %q, want %q", got.Text, tc.wantText)
			}
		})
	}
}


