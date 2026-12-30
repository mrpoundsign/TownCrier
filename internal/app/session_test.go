package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/app/apptest"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

func withTestPlatforms(t *testing.T) (*apptest.PlatformHarness, SessionOption) {
	t.Helper()
	h := apptest.NewPlatformHarness()
	t.Cleanup(h.Close)
	return h, func(s *Session) {
		h.Bind(s)
	}
}

func TestSessionLifecycle(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	store := secrets.NewMemoryStore()
	session := NewSession(cfg, store, config.NewMemoryStore(cfg))

	if session.IsRunning() {
		t.Error("expected session not to be running initially")
	}

	// Stop when not running
	if err := session.Stop(); !errors.Is(err, ErrNotRunning) {
		t.Errorf("expected ErrNotRunning, got %v", err)
	}

	// Start
	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if !session.IsRunning() {
		t.Error("expected session to be running")
	}

	// Start again
	if err := session.Start(); !errors.Is(err, ErrAlreadyStarted) {
		t.Errorf("expected ErrAlreadyStarted, got %v", err)
	}

	// Stop
	if err := session.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if session.IsRunning() {
		t.Error("expected session not to be running after stop")
	}

	// Close permanently shuts down queue
	if err := session.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	// Close must be idempotent when called multiple times
	if err := session.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if session.IsRunning() {
		t.Error("expected session not to be running after close")
	}
}

func TestSessionReloadConfig(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "af_bella"
	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))

	newCfg := cfg.Clone()
	newCfg.GlobalChatRules.DefaultVoice = "am_adam"

	if err := session.ReloadConfig(newCfg); err != nil {
		t.Fatalf("ReloadConfig failed: %v", err)
	}

	loaded := session.Config()
	if loaded.GlobalChatRules.DefaultVoice != "am_adam" {
		t.Errorf("expected voice 'am_adam', got %q", loaded.GlobalChatRules.DefaultVoice)
	}

	if err := session.ReloadConfig(nil); err == nil {
		t.Error("expected error reloading nil config")
	}
}

func TestSessionUpdateConfig(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "af_bella"
	memStore := config.NewMemoryStore(cfg)
	session := NewSession(cfg, secrets.NewMemoryStore(), memStore)

	err := session.UpdateConfig(func(c *config.Config) {
		c.GlobalChatRules.DefaultVoice = "am_michael"
		c.GlobalChatRules.SpeakEmotes = false
	})
	if err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	loaded := session.Config()
	if loaded.GlobalChatRules.DefaultVoice != "am_michael" {
		t.Errorf("expected am_michael, got %s", loaded.GlobalChatRules.DefaultVoice)
	}
	if loaded.GlobalChatRules.SpeakEmotes {
		t.Errorf("expected SpeakEmotes to be false")
	}

	// Verify persistence when FileStore with TestLocations is used
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore failed: %v", err)
	}
	fileSession := NewSession(cfg, secrets.NewMemoryStore(), fileStore)

	err = fileSession.UpdateConfig(func(c *config.Config) {
		c.GlobalChatRules.DefaultVoice = "am_adam"
	})
	if err != nil {
		t.Fatalf("UpdateConfig with FileStore failed: %v", err)
	}

	persisted, err := fileStore.Load()
	if err != nil {
		t.Fatalf("failed to load persisted config from %s: %v", loc.ConfigPath(), err)
	}
	if persisted.GlobalChatRules.DefaultVoice != "am_adam" {
		t.Errorf("expected persisted voice 'am_adam', got %q", persisted.GlobalChatRules.DefaultVoice)
	}

	if err := session.UpdateConfig(nil); err == nil {
		t.Error("expected error with nil mutator")
	}
}

func TestSessionConcurrency(t *testing.T) {
	t.Parallel()
	session := NewSession(config.DefaultConfig(), secrets.NewMemoryStore(), config.NewMemoryStore(nil))
	_ = session.Start()

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = session.IsRunning()
			c := session.Config()
			c.GlobalChatRules.DefaultSpeed = float32(idx)
			_ = session.ReloadConfig(c)
		}(i)
	}
	wg.Wait()
	_ = session.Stop()
}

func TestSessionDispatchEvent(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))

	// Pause queue so we can inspect enqueued items
	session.Queue().Pause()

	// 1. Known bot should be ignored
	botEvent := &chat.Event{
		Platform: "twitch",
		UserName: "nightbot",
		Text:     "I am a bot",
	}
	if err := session.DispatchEvent(botEvent); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}
	if session.Queue().Depth() != 0 {
		t.Errorf("expected bot message to be ignored, depth is %d", session.Queue().Depth())
	}

	// 2. Normal chatter event should be sanitized and enqueued
	chatEvent := &chat.Event{
		ID:          "msg-1",
		Platform:    "twitch",
		UserName:    "alice",
		DisplayName: "Alice",
		Kind:        chat.EventKindMessage,
		Text:        "hello world https://twitch.tv",
	}
	if err := session.DispatchEvent(chatEvent); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}
	if session.Queue().Depth() != 1 {
		t.Fatalf("expected queue depth 1, got %d", session.Queue().Depth())
	}

	// 3. Broadcaster self-chat should be enqueued and spoken (broadcaster is not a bot)
	broadcasterEvent := &chat.Event{
		ID:          "msg-broadcaster",
		Platform:    "twitch",
		UserName:    "mrpoundsign",
		DisplayName: "MrPoundSign",
		Roles:       []string{"broadcaster"},
		Kind:        chat.EventKindMessage,
		Text:        "I am the streamer testing my own voice",
	}
	if err := session.DispatchEvent(broadcasterEvent); err != nil {
		t.Fatalf("DispatchEvent failed for broadcaster: %v", err)
	}
	if session.Queue().Depth() != 2 {
		t.Fatalf("expected queue depth 2 after broadcaster event, got %d", session.Queue().Depth())
	}

	// 4. Paid/Event should be priority 0
	subEvent := &chat.Event{
		ID:          "sub-1",
		Platform:    "twitch",
		UserName:    "bob",
		DisplayName: "Bob",
		Kind:        chat.EventKindSub,
	}
	if err := session.DispatchEvent(subEvent); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}
	if session.Queue().Depth() != 3 {
		t.Fatalf("expected queue depth 3, got %d", session.Queue().Depth())
	}

	// 4. Moderation deletion
	session.DispatchModeration(&chat.ModerationEvent{
		Platform:        "twitch",
		Action:          chat.ModActionDeleteMessage,
		TargetMessageID: "msg-1",
	})
	if session.Queue().Depth() != 2 {
		t.Errorf("expected depth 2 after deleting msg-1, got %d", session.Queue().Depth())
	}

	// 5. Panic mute
	session.Panic()
	if session.Queue().Depth() != 0 {
		t.Errorf("expected depth 0 after Panic, got %d", session.Queue().Depth())
	}
}

func TestSessionTwitchConnector(t *testing.T) {
	t.Parallel()
	platforms, withPlatforms := withTestPlatforms(t)

	cfg := config.DefaultConfig()
	p := cfg.Platforms["twitch"]
	p.Enabled = true
	p.AccountName = "mrpoundsign"
	cfg.Platforms["twitch"] = p

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg), withPlatforms)
	t.Cleanup(func() { _ = session.Close() })
	conn := session.TwitchConnector()
	if conn == nil {
		t.Fatal("expected non-nil TwitchConnector")
	}

	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if conn.Channel() != "mrpoundsign" {
		t.Errorf("expected connector channel 'mrpoundsign', got %q", conn.Channel())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if slices.Contains(platforms.Twitch.JoinedChannels(), "mrpoundsign") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(platforms.Twitch.JoinedChannels(), "mrpoundsign") {
		t.Errorf("expected twitchtest server to record join for 'mrpoundsign', got %v", platforms.Twitch.JoinedChannels())
	}

	_ = session.Stop()
}

func TestSessionDispatchEventEmotes(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.SpeakNames = true
	cfg.GlobalChatRules.SpeakEmotes = false

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	var receivedItem *queue.Item
	itemCh := make(chan *queue.Item, 10)
	session.Queue().SetOnItemStarted(func(item *queue.Item) {
		itemCh <- item
	})

	// 1. Message with emotes when speakEmotes = false -> emote is stripped, chatter name intact
	event := &chat.Event{
		ID:          "msg-with-emote",
		Platform:    "twitch",
		UserName:    "alice",
		DisplayName: "Alice",
		Kind:        chat.EventKindMessage,
		Text:        "Hello streamer! Kappa",
		EmoteSpans: []chat.EmoteSpan{
			{Start: 16, End: 21, Name: "Kappa"},
		},
	}
	if err := session.DispatchEvent(event); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}

	select {
	case receivedItem = <-itemCh:
		expected := "Alice says: Hello streamer!"
		if receivedItem.Text != expected {
			t.Errorf("expected %q, got %q", expected, receivedItem.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for dispatched item")
	}

	// 2. Pure emote message when speakEmotes = false -> dropped completely
	pureEmoteEvent := &chat.Event{
		ID:          "msg-pure-emote",
		Platform:    "twitch",
		UserName:    "bob",
		DisplayName: "Bob",
		Kind:        chat.EventKindMessage,
		Text:        "Kappa",
		EmoteSpans: []chat.EmoteSpan{
			{Start: 0, End: 5, Name: "Kappa"},
		},
	}
	if err := session.DispatchEvent(pureEmoteEvent); err != nil {
		t.Fatalf("DispatchEvent failed for pure emote: %v", err)
	}

	select {
	case item := <-itemCh:
		t.Fatalf("expected pure emote message to be dropped, but got item: %q", item.Text)
	case <-time.After(100 * time.Millisecond):
		// Expected: nothing enqueued
	}

	// 3. Message with emotes when speakEmotes = true -> emotes preserved
	cfgWithEmotes := cfg.Clone()
	cfgWithEmotes.GlobalChatRules.SpeakEmotes = true
	if err := session.ReloadConfig(cfgWithEmotes); err != nil {
		t.Fatalf("ReloadConfig failed: %v", err)
	}

	eventWithEmotes := &chat.Event{
		ID:          "msg-speak-emotes",
		Platform:    "twitch",
		UserName:    "charlie",
		DisplayName: "Charlie",
		Kind:        chat.EventKindMessage,
		Text:        "Hello Kappa world",
		EmoteSpans: []chat.EmoteSpan{
			{Start: 6, End: 11, Name: "Kappa"},
		},
	}
	if err := session.DispatchEvent(eventWithEmotes); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}

	select {
	case receivedItem = <-itemCh:
		expected := "Charlie says: Hello Kappa world"
		if receivedItem.Text != expected {
			t.Errorf("expected %q, got %q", expected, receivedItem.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for dispatched item with speakEmotes=true")
	}
}

func TestSessionTwitchEmotePrefixStrippingAndEventLogPreservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.SpeakNames = true
	cfg.GlobalChatRules.SpeakEmotes = true
	cfg.GlobalChatRules.StripEmotePrefixes = true

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	itemCh := make(chan *queue.Item, 10)
	session.Queue().SetOnItemStarted(func(item *queue.Item) {
		itemCh <- item
	})

	// 1. StripEmotePrefixes=true -> speaks stripped emote, logs raw emote text & spans
	evStrip := &chat.Event{
		ID:          "msg-prefix-strip-on",
		Platform:    "twitch",
		UserID:      "u-1",
		UserName:    "alice",
		DisplayName: "Alice",
		Kind:        chat.EventKindMessage,
		Text:        "Look mrpouEnhance!",
		EmoteSpans: []chat.EmoteSpan{
			{Start: 5, End: 17, ID: "emotesv2_1", Name: "mrpouEnhance", OwnerID: "1001"},
		},
	}
	if err := session.DispatchEvent(evStrip); err != nil {
		t.Fatalf("DispatchEvent(evStrip) failed: %v", err)
	}

	select {
	case item := <-itemCh:
		if want := "Alice says: Look Enhance!"; item.Text != want {
			t.Errorf("got %q, want %q", item.Text, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for evStrip")
	}

	// 2. StripEmotePrefixes=false -> speaks full emote name
	cfgOff := cfg.Clone()
	cfgOff.GlobalChatRules.StripEmotePrefixes = false
	if err := session.ReloadConfig(cfgOff); err != nil {
		t.Fatalf("ReloadConfig failed: %v", err)
	}

	evKeep := &chat.Event{
		ID:          "msg-prefix-strip-off",
		Platform:    "twitch",
		UserID:      "u-2",
		UserName:    "bob",
		DisplayName: "Bob",
		Kind:        chat.EventKindMessage,
		Text:        "Look mrpouEnhance!",
		EmoteSpans: []chat.EmoteSpan{
			{Start: 5, End: 17, ID: "emotesv2_1", Name: "mrpouEnhance", OwnerID: "1001"},
		},
	}
	if err := session.DispatchEvent(evKeep); err != nil {
		t.Fatalf("DispatchEvent(evKeep) failed: %v", err)
	}

	select {
	case item := <-itemCh:
		if want := "Bob says: Look mrpouEnhance!"; item.Text != want {
			t.Errorf("got %q, want %q", item.Text, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for evKeep")
	}

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("logMgr.Query failed: %v", err)
	}
	var loggedStrip *eventlog.Entry
	for i := range res.Entries {
		if res.Entries[i].ID == "msg-prefix-strip-on" {
			loggedStrip = &res.Entries[i]
			break
		}
	}
	if loggedStrip == nil {
		t.Fatal("expected logged entry for msg-prefix-strip-on")
	}
	if loggedStrip.RawText != "Look mrpouEnhance!" {
		t.Errorf("expected RawText preserved as %q, got %q", "Look mrpouEnhance!", loggedStrip.RawText)
	}
	if len(loggedStrip.Emotes) != 1 || loggedStrip.Emotes[0].Name != "mrpouEnhance" {
		t.Errorf("expected raw Emotes preserved, got %+v", loggedStrip.Emotes)
	}

	// 3. Prefix-only ReadRule (!tts) rebases EmoteSpans cleanly without corrupting stripped text
	cfgPrefix := cfg.Clone()
	tw := cfgPrefix.Platforms["twitch"]
	tw.ReadRules.AllChat = false
	tw.ReadRules.PrefixOnly = true
	tw.ReadRules.Prefix = "!tts"
	cfgPrefix.Platforms["twitch"] = tw
	if err := session.ReloadConfig(cfgPrefix); err != nil {
		t.Fatalf("ReloadConfig(cfgPrefix) failed: %v", err)
	}

	evPrefix := &chat.Event{
		ID:          "msg-prefix-only-emote",
		Platform:    "twitch",
		UserID:      "u-3",
		UserName:    "carol",
		DisplayName: "Carol",
		Kind:        chat.EventKindMessage,
		Text:        "!tts abSuperHappy hello there",
		EmoteSpans: []chat.EmoteSpan{
			{Start: 5, End: 17, ID: "emotesv2_2", Name: "abSuperHappy", OwnerID: "1001"},
		},
	}
	if err := session.DispatchEvent(evPrefix); err != nil {
		t.Fatalf("DispatchEvent(evPrefix) failed: %v", err)
	}

	select {
	case item := <-itemCh:
		if want := "Carol says: Super Happy hello there"; item.Text != want {
			t.Errorf("prefix-only stripped spoken = %q, want %q", item.Text, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for evPrefix")
	}

	res2, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("logMgr.Query(2) failed: %v", err)
	}
	var loggedPrefix *eventlog.Entry
	for i := range res2.Entries {
		if res2.Entries[i].ID == "msg-prefix-only-emote" {
			loggedPrefix = &res2.Entries[i]
			break
		}
	}
	if loggedPrefix == nil {
		t.Fatal("expected logged entry for msg-prefix-only-emote")
	}
	if loggedPrefix.RawText != "!tts abSuperHappy hello there" {
		t.Errorf("expected RawText preserved as %q, got %q", "!tts abSuperHappy hello there", loggedPrefix.RawText)
	}
	if len(loggedPrefix.Emotes) != 1 || loggedPrefix.Emotes[0].Start != 5 || loggedPrefix.Emotes[0].End != 17 {
		t.Errorf("expected raw EmoteSpan [5,17) preserved in log, got %+v", loggedPrefix.Emotes)
	}
}

func TestSessionEventLogOutcomes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	p := cfg.Platforms["twitch"]
	p.AccountName = "mrpoundsign"
	cfg.Platforms["twitch"] = p
	cfg.Queue.MaxAgeSeconds = 1

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()

	// Pause queue initially so we can test moderation cancel and staleness before resuming
	session.Queue().Pause()

	// 1. Known bot -> PassedFilters = false, Spoken = false, Outcome = dropped_bot
	_ = session.DispatchEvent(&chat.Event{
		ID:       "ev-bot",
		Platform: "twitch",
		UserID:   "999",
		UserName: "nightbot",
		Text:     "bot message",
	})

	// 2. Message that passes filters and will be deleted by moderation while queued
	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-mod-del",
		Platform:    "twitch",
		UserID:      "200",
		UserName:    "troll",
		DisplayName: "Troll",
		Text:        "delete me",
	})
	session.DispatchModeration(&chat.ModerationEvent{
		Platform:        "twitch",
		Action:          chat.ModActionDeleteMessage,
		TargetMessageID: "ev-mod-del",
	})

	// 3. Message that passes filters and will be spoken when queue resumes
	doneSpoken := make(chan struct{})
	session.Queue().SetOnItemFinished(func(item *queue.Item) {
		if item != nil && item.ID == "ev-spoken" {
			close(doneSpoken)
		}
	})
	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-spoken",
		Platform:    "twitch",
		UserID:      "300",
		UserName:    "alice",
		DisplayName: "Alice",
		Text:        "hello streamer",
	})

	session.Queue().Resume()

	select {
	case <-doneSpoken:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ev-spoken to finish")
	}

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}

	byID := make(map[string]eventlog.Entry)
	for _, e := range res.Entries {
		byID[e.ID] = e
	}

	if b, ok := byID["ev-bot"]; !ok || b.PassedFilters || b.Spoken || b.Outcome != eventlog.OutcomeDroppedBot || b.Channel != "mrpoundsign" {
		t.Errorf("unexpected ev-bot log entry: %+v", b)
	}
	if m, ok := byID["ev-mod-del"]; !ok || !m.PassedFilters || m.Spoken || m.Outcome != eventlog.OutcomeDroppedModeration {
		t.Errorf("unexpected ev-mod-del log entry: %+v", m)
	}
	if s, ok := byID["ev-spoken"]; !ok || !s.PassedFilters || !s.Spoken || s.Outcome != eventlog.OutcomeSpoken {
		t.Errorf("unexpected ev-spoken log entry: %+v", s)
	}
}

func TestSessionStreamEventsAndRedemptionFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	p := cfg.Platforms["twitch"]
	p.AccountName = "mrpoundsign"
	p.CustomRewardID = "TTS Message"
	// Even with RoleGated enabled, stream alerts (sub, redemption, etc.) must bypass chat read rules
	p.ReadRules.RoleGated = true
	p.ReadRules.Roles = []string{"broadcaster"}
	cfg.Platforms["twitch"] = p

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	// 1. Follow event (default Enabled: false) -> logged in EventLog with OutcomeDroppedDisabled
	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-follow-1",
		Platform:    "twitch",
		Kind:        chat.EventKindFollow,
		UserID:      "10",
		UserName:    "newfan",
		DisplayName: "NewFan",
	})

	// 2. Redemption with non-matching reward -> logged in EventLog with OutcomeDroppedDisabled
	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-redemp-other",
		Platform:    "twitch",
		Kind:        chat.EventKindRedemption,
		UserID:      "11",
		UserName:    "viewer1",
		DisplayName: "Viewer1",
		RewardID:    "rew-hydrate",
		RewardTitle: "Hydrate!",
	})

	// 3. Redemption with matching reward title -> passes filters and queues formatted speech
	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-redemp-match",
		Platform:    "twitch",
		Kind:        chat.EventKindRedemption,
		UserID:      "12",
		UserName:    "viewer2",
		DisplayName: "Viewer2",
		RewardID:    "rew-tts",
		RewardTitle: "TTS Message",
		Text:        "Hello world",
	})

	// 4. Kick Gift below threshold vs above threshold
	kickCfg := cfg.Platforms["kick"]
	gNotif := kickCfg.Notifications["gift"]
	gNotif.Threshold = 100
	kickCfg.Notifications["gift"] = gNotif
	cfg.Platforms["kick"] = kickCfg
	_ = session.ReloadConfig(cfg)

	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-kick-gift-low",
		Platform:    "kick",
		Kind:        chat.EventKindGift,
		UserID:      "21",
		UserName:    "kickuser1",
		DisplayName: "KickUser1",
		Count:       10,
		Amount:      10,
		RewardTitle: "Kicks",
	})

	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-kick-gift-high",
		Platform:    "kick",
		Kind:        chat.EventKindGift,
		UserID:      "22",
		UserName:    "kickuser2",
		DisplayName: "KickUser2",
		Count:       200,
		Amount:      200,
		RewardTitle: "Sub Bomb",
		Text:        "Hype!",
	})

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	byID := make(map[string]eventlog.Entry)
	for _, e := range res.Entries {
		byID[e.ID] = e
	}

	if f, ok := byID["ev-follow-1"]; !ok || f.Outcome != eventlog.OutcomeDroppedDisabled || f.RawText != "Followed the channel" {
		t.Errorf("unexpected follow log entry: %+v", f)
	}
	if rOther, ok := byID["ev-redemp-other"]; !ok || rOther.Outcome != eventlog.OutcomeDroppedDisabled || rOther.RawText != "Redeemed Hydrate!" {
		t.Errorf("unexpected filtered redemption log entry: %+v", rOther)
	}
	if rMatch, ok := byID["ev-redemp-match"]; !ok || !rMatch.PassedFilters || rMatch.Outcome != eventlog.OutcomeQueued || rMatch.SpokenText != "Viewer 2 redeemed TTS Message: Hello world" {
		t.Errorf("unexpected matched redemption log entry: %+v", rMatch)
	}
	if gLow, ok := byID["ev-kick-gift-low"]; !ok || gLow.Outcome != eventlog.OutcomeDroppedThreshold {
		t.Errorf("unexpected low kick gift log entry: %+v", gLow)
	}
	if gHigh, ok := byID["ev-kick-gift-high"]; !ok || !gHigh.PassedFilters || gHigh.SpokenText != "Kick User 2 sent 200 Sub Bomb: Hype!" {
		t.Errorf("unexpected high kick gift log entry: %+v", gHigh)
	}
}

func TestUnifiedStreamSessionLifecycleAcrossPlatforms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	if session.ActiveSessionID() != 0 {
		t.Fatalf("expected initial ActiveSessionID=0, got %d", session.ActiveSessionID())
	}

	// 1. Twitch goes live -> starts StreamSession #1
	session.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	sid := session.ActiveSessionID()
	if sid <= 0 {
		t.Fatalf("expected positive ActiveSessionID after twitch live, got %d", sid)
	}

	// 2. TikTok also goes live -> joins same StreamSession #1
	session.UpdatePlatformStreamState("tiktok", "@mrpoundsign", true)
	if session.ActiveSessionID() != sid {
		t.Fatalf("expected same ActiveSessionID %d when tiktok joins, got %d", sid, session.ActiveSessionID())
	}

	// 3. Dispatch an event while live -> automatically stamped with SessionID
	_ = session.DispatchEvent(&chat.Event{
		ID:          "ev-in-session",
		Platform:    "twitch",
		Channel:     "mrpoundsign",
		Kind:        chat.EventKindCheer,
		UserID:      "42",
		UserName:    "cheerer",
		DisplayName: "Cheerer",
		Amount:      500,
		Count:       500,
		Currency:    "BITS",
		Text:        "cheer500 great stream!",
	})

	// 4. Twitch goes offline, but TikTok is still live -> session stays open
	session.UpdatePlatformStreamState("twitch", "mrpoundsign", false)
	if session.ActiveSessionID() != sid {
		t.Fatalf("expected session %d to remain open while tiktok is still live, got %d", sid, session.ActiveSessionID())
	}

	// 5. TikTok goes offline -> all platforms offline -> session closes
	session.UpdatePlatformStreamState("tiktok", "@mrpoundsign", false)
	if session.ActiveSessionID() != 0 {
		t.Fatalf("expected ActiveSessionID=0 after all platforms offline, got %d", session.ActiveSessionID())
	}

	sessions, err := logMgr.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 stream session, got %d", len(sessions))
	}
	if sessions[0].ID != sid || sessions[0].EndedAt.IsZero() {
		t.Errorf("expected session %d to be closed, got %+v", sid, sessions[0])
	}
	if len(sessions[0].Platforms) != 2 || len(sessions[0].Channels) != 2 {
		t.Errorf("expected 2 platforms and 2 channels on session, got platforms=%v channels=%v", sessions[0].Platforms, sessions[0].Channels)
	}

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{SessionID: sid})
	if err != nil {
		t.Fatalf("Query by SessionID: %v", err)
	}
	if len(res.Entries) != 1 || res.Entries[0].ID != "ev-in-session" || res.Entries[0].SessionID != sid {
		t.Errorf("expected ev-in-session in session %d, got %+v", sid, res.Entries)
	}
	if res.Summary.TotalBits != 500 {
		t.Errorf("expected TotalBits=500 in session summary, got %+v", res.Summary)
	}

	// 6. Within 1 hour (event was logged moments ago), Twitch goes live again -> resumes session #1
	session.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	if session.ActiveSessionID() != sid {
		t.Fatalf("expected session %d to be resumed within 1 hour, got %d", sid, session.ActiveSessionID())
	}
	session.UpdatePlatformStreamState("twitch", "mrpoundsign", false)
}

func TestSessionResumeWindowAndCrashCleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.Logging.SessionResumeWindowMinutes = 60

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	session.SetEventLogger(logMgr)

	// Scenario 1: Dangling session from 3 hours ago (e.g. previous crash)
	tOld := time.Now().UTC().Add(-3 * time.Hour)
	oldSess, err := sqlStore.StartSession(ctx, tOld, "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	// Log entry in old session 2.5 hours ago (> 60m)
	_ = sqlStore.Append(ctx, &eventlog.Entry{
		ID:        "old-msg",
		SessionID: oldSess.ID,
		CreatedAt: tOld.Add(30 * time.Minute),
		Platform:  "twitch",
		Channel:   "streamer",
		Kind:      "message",
		UserID:    "u1",
		UserName:  "user1",
		Outcome:   eventlog.OutcomeSpoken,
	})

	// Stream goes live now -> old session is > 1 hour old -> should close dangling old session and start brand new session
	session.UpdatePlatformStreamState("twitch", "streamer", true)
	newSID := session.ActiveSessionID()
	if newSID == 0 || newSID == oldSess.ID {
		t.Fatalf("expected new session distinct from old dangling session %d, got %d", oldSess.ID, newSID)
	}

	// Verify old session was cleanly closed
	sList, _ := logMgr.ListSessions(ctx, 5)
	for _, s := range sList {
		if s.ID == oldSess.ID && s.EndedAt.IsZero() {
			t.Errorf("expected old dangling session %d to be marked ended, but EndedAt is zero", oldSess.ID)
		}
	}

	// Log message in new session
	_ = session.DispatchEvent(&chat.Event{
		ID:       "new-msg-1",
		Platform: "twitch",
		Channel:  "streamer",
		Kind:     chat.EventKindMessage,
		UserID:   "u2",
		UserName: "user2",
		Text:     "Hello from new session!",
	})

	// Simulate disconnect / shutdown
	session.UpdatePlatformStreamState("twitch", "streamer", false)
	if session.ActiveSessionID() != 0 {
		t.Fatalf("expected ActiveSessionID=0 after disconnect, got %d", session.ActiveSessionID())
	}

	// Scenario 2: Reconnect within 1 hour (last message was seconds ago) -> should resume newSID
	session.UpdatePlatformStreamState("twitch", "streamer", true)
	if session.ActiveSessionID() != newSID {
		t.Fatalf("expected resumed session %d, got %d", newSID, session.ActiveSessionID())
	}
}

func TestSessionDetectLiveStatus(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.Platforms["twitch"] = config.PlatformConfig{
		Enabled:     true,
		AccountName: "twitchuser",
	}
	cfg.Platforms["kick"] = config.PlatformConfig{
		Enabled:     true,
		AccountName: "kickuser",
	}

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()
	session.SetEventLogger(logMgr)

	// Mock Twitch connector CheckLive to return live=true
	session.TwitchConnector().SetCheckLiveFn(func(ctx context.Context, channel string) (bool, error) {
		return channel == "twitchuser", nil
	})
	session.TwitchConnector().SetOnStreamStateChange(func(live bool) {
		session.UpdatePlatformStreamState("twitch", "twitchuser", live)
	})

	// Mock Kick connector CheckLive to return live=false
	session.KickConnector().SetCheckLiveFn(func(ctx context.Context, slug string) (bool, error) {
		return false, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	session.DetectLiveStatus(ctx)

	sid := session.ActiveSessionID()
	if sid <= 0 {
		t.Fatalf("expected active session started via DetectLiveStatus, got %d", sid)
	}
}

func TestSession_InlineGiftAndStickerLogFormatting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.SpeakEmotes = false // Ensure SpeakEmotes=false does NOT strip gift names from TTS!

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	// 1. Dispatch TikTok Heart Me Gift with inline EmoteSpan
	_ = session.DispatchEvent(&chat.Event{
		ID:          "tt-heartme-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindGift,
		UserID:      "501",
		UserName:    "heartgifter",
		DisplayName: "Heart Gifter",
		Text:        "Heart Me",
		ItemName:    "Heart Me",
		RewardTitle: "Heart Me",
		Count:       1,
		UnitAmount:  1,
		Amount:      1,
		Currency:    "Diamonds",
		EmoteSpans: []chat.EmoteSpan{
			{
				ID:    "7934",
				Name:  "Heart Me",
				Start: 0,
				End:   8,
				URL:   "https://p16-webcast.tiktokcdn.com/img/maliva/webcast-va/d56945782445b0b8c8658ed44f894c7b~tplv-obj.webp",
			},
		},
		Timestamp: time.Now(),
	})

	// 2. Dispatch YouTube Super Sticker with inline EmoteSpan
	_ = session.DispatchEvent(&chat.Event{
		ID:          "yt-sticker-1",
		Platform:    "youtube",
		Kind:        chat.EventKindSuperSticker,
		UserID:      "601",
		UserName:    "stickerfan",
		DisplayName: "Sticker Fan",
		Text:        "Pear cheering",
		ItemName:    "Pear cheering",
		Count:       1,
		UnitAmount:  5,
		Amount:      5,
		Currency:    "dollars",
		EmoteSpans: []chat.EmoteSpan{
			{
				ID:    "yt-sticker",
				Name:  "Pear cheering",
				Start: 0,
				End:   13,
				URL:   "https://lh3.googleusercontent.com/sticker.png",
			},
		},
		Timestamp: time.Now(),
	})

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(res.Entries))
	}

	var ttEntry, ytEntry eventlog.Entry
	for _, e := range res.Entries {
		switch e.ID {
		case "tt-heartme-1":
			ttEntry = e
		case "yt-sticker-1":
			ytEntry = e
		}
	}

	// Verify TikTok Heart Me entry has both text and trailing inline icon span
	if ttEntry.RawText != "Sent 1 Heart Me :Heart Me:" {
		t.Errorf("ttEntry.RawText = %q, want %q", ttEntry.RawText, "Sent 1 Heart Me :Heart Me:")
	}
	if len(ttEntry.Emotes) != 1 {
		t.Fatalf("expected 1 emote span on ttEntry, got %d", len(ttEntry.Emotes))
	}
	runes := []rune(ttEntry.RawText)
	emSpan := ttEntry.Emotes[0]
	if string(runes[emSpan.Start:emSpan.End]) != ":Heart Me:" {
		t.Errorf("ttEntry emote span slice = %q, want %q", string(runes[emSpan.Start:emSpan.End]), ":Heart Me:")
	}
	if ttEntry.SpokenText == "" {
		t.Errorf("expected Heart Me gift to be spoken even when SpeakEmotes=false")
	}

	// Verify YouTube Super Sticker entry has trailing inline sticker span
	if ytEntry.RawText != "Super Sticker (5 dollars) :Pear cheering:" {
		t.Errorf("ytEntry.RawText = %q, want %q", ytEntry.RawText, "Super Sticker (5 dollars) :Pear cheering:")
	}
	if len(ytEntry.Emotes) != 1 {
		t.Fatalf("expected 1 emote span on ytEntry, got %d", len(ytEntry.Emotes))
	}
	ytRunes := []rune(ytEntry.RawText)
	ytSpan := ytEntry.Emotes[0]
	if string(ytRunes[ytSpan.Start:ytSpan.End]) != ":Pear cheering:" {
		t.Errorf("ytEntry emote span slice = %q, want %q", string(ytRunes[ytSpan.Start:ytSpan.End]), ":Pear cheering:")
	}
}

func TestSessionFollowerRoleGatingTwitchAndKick(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlBackend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlBackend)
	defer func() { _ = logMgr.Close() }()

	cfg := config.DefaultConfig()
	twCfg := cfg.Platforms["twitch"]
	twCfg.AccountName = "mrpoundsign"
	twCfg.ReadRules.AllChat = true
	twCfg.ReadRules.RoleGated = true
	twCfg.ReadRules.Roles = []string{"follower"}
	cfg.Platforms["twitch"] = twCfg

	kickCfg := cfg.Platforms["kick"]
	kickCfg.AccountName = "mrpoundsign"
	kickCfg.ReadRules.AllChat = true
	kickCfg.ReadRules.RoleGated = true
	kickCfg.ReadRules.Roles = []string{"follower"}
	cfg.Platforms["kick"] = kickCfg

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	// Configure Twitch custom follower checker (requires channel set on connector)
	_ = session.TwitchConnector().SetChannel("mrpoundsign")
	session.TwitchConnector().SetCheckFollowerFn(func(_ context.Context, channel string, userID string, userLogin string) (bool, error) {
		return channel == "mrpoundsign" && (userID == "tw-fol-1" || userLogin == "loyalfollower"), nil
	})

	// Configure Kick custom follower checker
	session.KickConnector().SetCheckFollowerFn(func(_ context.Context, slug, username string) (bool, time.Time, error) {
		if slug == "mrpoundsign" && username == "kickfollower" {
			return true, time.Now().UTC(), nil
		}
		return false, time.Time{}, nil
	})

	// 1. Twitch non-follower should be rejected by RoleGated=["follower"]
	_ = session.DispatchEvent(&chat.Event{
		ID:        "tw-nonfol-msg",
		Platform:  "twitch",
		Channel:   "mrpoundsign",
		Kind:      chat.EventKindMessage,
		UserID:    "tw-stranger-1",
		UserName:  "stranger",
		Text:      "Hello from stranger",
		Timestamp: time.Now(),
	})

	// 2. Twitch follower checked via CheckUserFollowing (30-min TTL) should get "follower" role and pass RoleGated=["follower"]
	_ = session.DispatchEvent(&chat.Event{
		ID:        "tw-fol-msg",
		Platform:  "twitch",
		Channel:   "mrpoundsign",
		Kind:      chat.EventKindMessage,
		UserID:    "tw-fol-1",
		UserName:  "loyalfollower",
		Text:      "Hello from loyal follower",
		Timestamp: time.Now(),
	})

	// 3. Live EventKindFollow from "stranger" should immediately promote them in the TTL cache so their next chat passes
	_ = session.DispatchEvent(&chat.Event{
		ID:        "tw-stranger-follow",
		Platform:  "twitch",
		Channel:   "mrpoundsign",
		Kind:      chat.EventKindFollow,
		UserID:    "tw-stranger-1",
		UserName:  "stranger",
		Timestamp: time.Now(),
	})
	_ = session.DispatchEvent(&chat.Event{
		ID:        "tw-stranger-after-follow",
		Platform:  "twitch",
		Channel:   "mrpoundsign",
		Kind:      chat.EventKindMessage,
		UserID:    "tw-stranger-1",
		UserName:  "stranger",
		Text:      "I just followed!",
		Timestamp: time.Now(),
	})

	// 4. Kick follower checked via CheckUserFollowing should pass RoleGated=["follower"]
	_ = session.DispatchEvent(&chat.Event{
		ID:        "kick-fol-msg",
		Platform:  "kick",
		Channel:   "mrpoundsign",
		Kind:      chat.EventKindMessage,
		UserID:    "k-101",
		UserName:  "kickfollower",
		Text:      "Hello from Kick follower",
		Timestamp: time.Now(),
	})

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	byID := make(map[string]eventlog.Entry)
	for _, e := range res.Entries {
		byID[e.ID] = e
	}

	if byID["tw-nonfol-msg"].PassedFilters {
		t.Error("expected tw-nonfol-msg to be rejected by RoleGated=['follower']")
	}
	if !byID["tw-fol-msg"].PassedFilters {
		t.Error("expected tw-fol-msg to pass RoleGated=['follower']")
	}
	if !byID["tw-stranger-after-follow"].PassedFilters {
		t.Error("expected tw-stranger-after-follow to pass RoleGated=['follower'] after live follow event")
	}
	if !byID["kick-fol-msg"].PassedFilters {
		t.Error("expected kick-fol-msg to pass RoleGated=['follower']")
	}
}

func TestSessionWatchStreakAndExtendedEventFormatting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlBackend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlBackend)
	defer func() { _ = logMgr.Close() }()

	cfg := config.DefaultConfig()
	twCfg := cfg.Platforms["twitch"]
	wsNotif := twCfg.Notifications["watch_streak"]
	wsNotif.Threshold = 3
	twCfg.Notifications["watch_streak"] = wsNotif
	cfg.Platforms["twitch"] = twCfg

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	// 1. Watch Streak above threshold -> logged with formatted RawText and queued for TTS
	_ = session.DispatchEvent(&chat.Event{
		ID:          "tw-streak-5",
		Platform:    "twitch",
		Kind:        chat.EventKindWatchStreak,
		UserID:      "u1",
		UserName:    "streakfan",
		DisplayName: "StreakFan",
		Count:       5,
		Amount:      450,
		Currency:    "points",
		Text:        "Never missed one!",
	})

	// 2. Watch Streak below threshold -> still logged in Chat Log, but dropped from TTS
	_ = session.DispatchEvent(&chat.Event{
		ID:          "tw-streak-2",
		Platform:    "twitch",
		Kind:        chat.EventKindWatchStreak,
		UserID:      "u2",
		UserName:    "newstreak",
		DisplayName: "NewStreak",
		Count:       2,
	})

	// 3. TikTok Share (default Enabled: false) -> logged in Chat Log, dropped from TTS
	_ = session.DispatchEvent(&chat.Event{
		ID:          "tt-share-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "u3",
		UserName:    "sharer",
		DisplayName: "Sharer",
	})

	// 4. Kick Multi-Recipient Gift Sub -> logged with all recipient names
	_ = session.DispatchEvent(&chat.Event{
		ID:          "kick-giftsub-multi",
		Platform:    "kick",
		Kind:        chat.EventKindGiftSub,
		UserID:      "u4",
		UserName:    "biggifter",
		DisplayName: "BigGifter",
		Count:       3,
		Recipient:   "Alice, Bob, Charlie",
	})

	// 5. YouTube Gift (Powered by Jewels) -> logged as "Sent 100 (2 Jewels) :100:" and SpokenText "IgorB-x8u sent 100!"
	_ = session.DispatchEvent(&chat.Event{
		ID:          "yt-gift-100",
		Platform:    "youtube",
		Kind:        chat.EventKindGift,
		UserID:      "UC6391gIzzyKbri_pkMzFcoQ",
		UserName:    "IgorB-x8u",
		DisplayName: "IgorB-x8u",
		ItemName:    "100",
		RewardTitle: "100",
		Count:       1,
		UnitAmount:  2,
		Amount:      2,
		Currency:    "Jewels",
		EmoteSpans: []chat.EmoteSpan{
			{Start: 0, End: 3, ID: "youtube_gift_100", Name: "100", URL: "https://www.gstatic.com/youtube/img/pdg/gift/assets/100.png"},
		},
	})

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	byID := make(map[string]eventlog.Entry)
	for _, e := range res.Entries {
		byID[e.ID] = e
	}

	s5 := byID["tw-streak-5"]
	if !s5.PassedFilters || s5.RawText != "Shared a 5-stream watch streak (+450 pts): Never missed one!" {
		t.Errorf("unexpected tw-streak-5 entry: %+v", s5)
	}
	s2 := byID["tw-streak-2"]
	if s2.PassedFilters || s2.Outcome != eventlog.OutcomeDroppedThreshold || s2.RawText != "Shared a 2-stream watch streak" {
		t.Errorf("unexpected tw-streak-2 entry: %+v", s2)
	}
	sh := byID["tt-share-1"]
	if sh.PassedFilters || sh.Outcome != eventlog.OutcomeDroppedDisabled || sh.RawText != "Shared the stream" {
		t.Errorf("unexpected tt-share-1 entry: %+v", sh)
	}
	kg := byID["kick-giftsub-multi"]
	if !kg.PassedFilters || kg.RawText != "Gifted 3 subscriptions to Alice, Bob, Charlie" {
		t.Errorf("unexpected kick-giftsub-multi entry: %+v", kg)
	}
	ytg := byID["yt-gift-100"]
	if !ytg.PassedFilters || ytg.RawText != "Sent 100 (2 Jewels) :100:" || ytg.SpokenText != "Igor B sent 100!" {
		t.Errorf("unexpected yt-gift-100 entry: RawText=%q SpokenText=%q Entry=%+v", ytg.RawText, ytg.SpokenText, ytg)
	}
	if res.Summary.TotalJewels != 2 {
		t.Errorf("expected TotalJewels=2 in QuerySummary, got %v", res.Summary.TotalJewels)
	}
}

func TestSessionDispatchEventTTSDisabled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()

	dispatchedCh := make(chan *chat.Event, 1)
	session.SetOnEventDispatched(func(ev *chat.Event, voiceID string) {
		dispatchedCh <- ev
	})

	chatEvent := &chat.Event{
		ID:          "msg-tts-disabled",
		Platform:    "twitch",
		UserName:    "alice",
		DisplayName: "Alice",
		Kind:        chat.EventKindMessage,
		Text:        "hello world while tts disabled",
	}

	if err := session.DispatchEvent(chatEvent); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}

	// 1. Verify not queued
	if session.Queue().Depth() != 0 {
		t.Fatalf("expected queue depth 0 when TTS is disabled, got %d", session.Queue().Depth())
	}

	// 2. Verify OnEventDispatched was invoked
	select {
	case ev := <-dispatchedCh:
		if ev.ID != "msg-tts-disabled" {
			t.Errorf("expected dispatched event ID 'msg-tts-disabled', got %q", ev.ID)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for OnEventDispatched")
	}

	// 3. Verify eventlog outcome is OutcomeTTSDisabled
	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(res.Entries) != 1 {
		t.Fatalf("expected 1 log entry, got %d", len(res.Entries))
	}
	entry := res.Entries[0]
	if entry.Outcome != eventlog.OutcomeTTSDisabled {
		t.Errorf("expected outcome %q, got %q", eventlog.OutcomeTTSDisabled, entry.Outcome)
	}
	if !entry.PassedFilters {
		t.Error("expected PassedFilters to be true")
	}
	if entry.Spoken {
		t.Error("expected Spoken to be false")
	}
}

func TestSessionStopAndCloseDeadlockRegression(t *testing.T) {
	t.Parallel()
	_, withPlatforms := withTestPlatforms(t)

	cfg := config.DefaultConfig()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, nil, config.NewMemoryStore(cfg), withPlatforms)
	session.SetEventLogger(logMgr)
	t.Cleanup(func() { _ = session.Close() })

	// Simulate Kick connector reporting live stream state, then verify Stop() and Close()
	// never self-deadlock on Session.mu when connector callbacks invoke UpdatePlatformStreamState.
	session.KickConnector().SetCheckLiveFn(func(_ context.Context, _ string) (bool, error) {
		return true, nil
	})
	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	session.UpdatePlatformStreamState("kick", "mrpoundsign", true)

	done := make(chan struct{})
	go func() {
		// Trigger Kick stream state callback during Stop/Close lifecycle
		_ = session.Stop()
		_ = session.Start()
		_ = session.Close()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Session.Stop/Close deadlocked!")
	}
}

func TestSessionConcurrentLifecycleAndDispatch(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	session.Queue().Pause()

	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := range 10 {
				evID := fmt.Sprintf("conc-%d-%d", worker, j)
				_ = session.DispatchEvent(&chat.Event{
					ID:          evID,
					Platform:    "twitch",
					Channel:     "mrpoundsign",
					UserID:      fmt.Sprintf("u-%d", worker),
					UserName:    fmt.Sprintf("user_%d", worker),
					DisplayName: fmt.Sprintf("User%d", worker),
					Kind:        chat.EventKindMessage,
					Text:        "concurrent test message",
				})
				if j%3 == 0 {
					session.DispatchModeration(&chat.ModerationEvent{
						Platform:        "twitch",
						Action:          chat.ModActionDeleteMessage,
						TargetMessageID: evID,
					})
				}
				if j%4 == 0 {
					session.UpdatePlatformStreamState("twitch", "mrpoundsign", j%8 == 0)
				}
				if j%5 == 0 {
					c := session.Config()
					c.GlobalChatRules.DefaultSpeed = 1.1
					_ = session.ReloadConfig(c)
				}
			}
		}(i)
	}

	wg.Wait()
	if err := session.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}

func TestSingleInstanceLock(t *testing.T) {
	t.Parallel()
	lockName := fmt.Sprintf("TownCrier_TestLock_%d", time.Now().UnixNano())

	release1, err := AcquireInstanceLock(lockName)
	if err != nil {
		t.Fatalf("first AcquireInstanceLock failed: %v", err)
	}
	defer release1()

	if _, err := AcquireInstanceLock(lockName); !errors.Is(err, ErrInstanceAlreadyRunning) {
		t.Fatalf("expected ErrInstanceAlreadyRunning on duplicate lock, got %v", err)
	}

	// Release first lock and verify a subsequent acquisition succeeds
	release1()

	release2, err := AcquireInstanceLock(lockName)
	if err != nil {
		t.Fatalf("AcquireInstanceLock after release failed: %v", err)
	}
	release2()
}

func TestSessionDispatchEventTranslation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Spin up local mock LibreTranslate endpoint
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"translatedText": "Hello friends, this stream is incredible today!",
		})
	}))
	defer ts.Close()

	cfg := config.DefaultConfig()
	cfg.Translation.Enabled = true
	cfg.Translation.Provider = config.TranslationProviderLibreTranslate
	cfg.Translation.TargetLang = "en"
	cfg.Translation.MinConfidence = 0.65
	cfg.Translation.EndpointURL = ts.URL

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	secStore := secrets.NewMemoryStore()
	session := NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	trSvc := translate.NewService()
	trSvc.SetHTTPClient(ts.Client())
	session.SetTranslator(trSvc)

	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = session.Stop() }()

	itemCh := make(chan *queue.Item, 4)
	session.Queue().SetOnItemStarted(func(item *queue.Item) {
		itemCh <- item
	})

	dispatchedCh := make(chan *chat.Event, 4)
	session.SetOnEventDispatched(func(ev *chat.Event, _ string) {
		dispatchedCh <- ev
	})

	// 1. Keyring API key helper roundtrip (legacy + per-provider)
	if err := session.SetTranslationAPIKey("secret-key-123"); err != nil {
		t.Fatalf("SetTranslationAPIKey: %v", err)
	}
	if got := session.TranslationAPIKey(); got != "secret-key-123" {
		t.Errorf("TranslationAPIKey() = %q, want 'secret-key-123'", got)
	}
	if err := session.SetTranslationProviderAPIKey(config.TranslationProviderDeepL, "deepl-key-456"); err != nil {
		t.Fatalf("SetTranslationProviderAPIKey: %v", err)
	}
	if got := session.TranslationProviderAPIKey(config.TranslationProviderDeepL); got != "deepl-key-456" {
		t.Errorf("TranslationProviderAPIKey(deepl) = %q, want 'deepl-key-456'", got)
	}

	// 2. Dispatch a Spanish chat message -> should be translated for TTS and dual-stored
	ev := &chat.Event{
		ID:          "msg-es-1",
		Platform:    "twitch",
		Channel:     "mrpoundsign",
		UserID:      "u-carlos",
		UserName:    "carlos",
		DisplayName: "Carlos",
		Kind:        chat.EventKindMessage,
		Text:        "Hola amigos, este directo está increíble hoy!",
	}
	if err := session.DispatchEvent(ev); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}

	select {
	case item := <-itemCh:
		wantTTS := "Carlos says: Hello friends, this stream is incredible today!"
		if item.Text != wantTTS {
			t.Errorf("TTS item text = %q, want %q", item.Text, wantTTS)
		}
		if item.Event == nil || item.Event.TranslatedText == "" {
			t.Errorf("expected TTS item Event.TranslatedText to be populated")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for translated TTS item")
	}

	select {
	case dispEv := <-dispatchedCh:
		if dispEv.Text != "Hola amigos, este directo está increíble hoy!" {
			t.Errorf("dispatched RawText = %q, want original Spanish", dispEv.Text)
		}
		if dispEv.TranslatedText != "Hello friends, this stream is incredible today!" {
			t.Errorf("dispatched TranslatedText = %q, want English translation", dispEv.TranslatedText)
		}
		if dispEv.SourceLang != "es" {
			t.Errorf("dispatched SourceLang = %q, want 'es'", dispEv.SourceLang)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnEventDispatched")
	}

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("logMgr.Query failed: %v", err)
	}
	if len(res.Entries) != 1 {
		t.Fatalf("expected 1 log entry, got %d", len(res.Entries))
	}
	if res.Entries[0].RawText != "Hola amigos, este directo está increíble hoy!" {
		t.Errorf("log entry RawText = %q", res.Entries[0].RawText)
	}
	if res.Entries[0].TranslatedText != "Hello friends, this stream is incredible today!" {
		t.Errorf("log entry TranslatedText = %q", res.Entries[0].TranslatedText)
	}
	if res.Entries[0].SourceLang != "es" {
		t.Errorf("log entry SourceLang = %q", res.Entries[0].SourceLang)
	}

	// 3. Interactive TestTranslation helper
	testRes, elapsed, err := session.TestTranslation(ctx, "こんにちは、今日の配信最高ですね！")
	if err != nil {
		t.Fatalf("TestTranslation failed: %v", err)
	}
	if testRes.TranslatedText == "" || elapsed < 0 {
		t.Errorf("unexpected TestTranslation result: %+v (%v)", testRes, elapsed)
	}
}

func TestSessionCoalesceConsecutiveViewerMessages(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.SpeakNames = true
	cfg.GlobalChatRules.SpeakPlatformName = true
	cfg.GlobalChatRules.CoalesceConsecutiveSeconds = 20

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	var clockMu sync.Mutex
	now := time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	session.Router().SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	items := make(chan *queue.Item, 8)
	session.Queue().SetOnItemStarted(func(item *queue.Item) {
		items <- item
	})

	// 1. First message from Alice includes platform + "alice says:"
	if err := session.DispatchEvent(&chat.Event{
		ID:       "m1",
		Platform: "twitch",
		UserID:   "u-alice",
		UserName: "alice",
		Kind:     chat.EventKindMessage,
		Text:     "first message",
	}); err != nil {
		t.Fatalf("DispatchEvent m1: %v", err)
	}

	select {
	case it := <-items:
		if it.Text != "twitch, alice says: first message" {
			t.Fatalf("m1 text = %q, want 'twitch, alice says: first message'", it.Text)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for m1")
	}

	// 2. Second message from Alice 4s later coalesces (omits platform and "alice says:")
	advanceClock(4 * time.Second)
	if err := session.DispatchEvent(&chat.Event{
		ID:       "m2",
		Platform: "twitch",
		UserID:   "u-alice",
		UserName: "alice",
		Kind:     chat.EventKindMessage,
		Text:     "second message right after",
	}); err != nil {
		t.Fatalf("DispatchEvent m2: %v", err)
	}

	select {
	case it := <-items:
		if it.Text != "second message right after" {
			t.Fatalf("m2 text = %q, want 'second message right after'", it.Text)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for m2")
	}

	// 3. Panic + ClearPanic resets the speaker streak so Alice's next message announces her name again
	session.Panic()
	session.ClearPanic()

	advanceClock(2 * time.Second)
	if err := session.DispatchEvent(&chat.Event{
		ID:       "m3",
		Platform: "twitch",
		UserID:   "u-alice",
		UserName: "alice",
		Kind:     chat.EventKindMessage,
		Text:     "message after panic reset",
	}); err != nil {
		t.Fatalf("DispatchEvent m3: %v", err)
	}

	select {
	case it := <-items:
		if it.Text != "twitch, alice says: message after panic reset" {
			t.Fatalf("m3 text = %q, want 'twitch, alice says: message after panic reset'", it.Text)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for m3")
	}
}

type mockDuckPlayer struct {
	mu                  sync.Mutex
	duckMult            float32
	paused              atomic.Bool
	resumeSentenceCount atomic.Int32
}

func (m *mockDuckPlayer) Play(_ []float32, _ int) error                                    { return nil }
func (m *mockDuckPlayer) PlayWithOptions(_ []float32, _ int, _ audio.PlayOptions) error    { return nil }
func (m *mockDuckPlayer) Stop()                                                            { m.paused.Store(false) }
func (m *mockDuckPlayer) PanicStop()                                                       { m.paused.Store(false) }
func (m *mockDuckPlayer) ResetPanic()                                                      { m.paused.Store(false) }
func (m *mockDuckPlayer) Pause()                                                           { m.paused.Store(true) }
func (m *mockDuckPlayer) Resume()                                                          { m.paused.Store(false) }
func (m *mockDuckPlayer) ResumeFromSentenceStart() {
	m.paused.Store(false)
	m.resumeSentenceCount.Add(1)
}
func (m *mockDuckPlayer) RewindSentence()                                                  {}
func (m *mockDuckPlayer) IsPaused() bool                                                   { return m.paused.Load() }
func (m *mockDuckPlayer) MarkSentenceBoundary()                                            {}
func (m *mockDuckPlayer) SwitchDevice(_ string) error                                      { return nil }
func (m *mockDuckPlayer) SetVolume(_ float32)                                              {}
func (m *mockDuckPlayer) Volume() float32                                                  { return 1.0 }
func (m *mockDuckPlayer) IsPlaying() bool                                                  { return false }
func (m *mockDuckPlayer) Close() error                                                     { return nil }
func (m *mockDuckPlayer) SetFallbackListener(_ func(reason string))                        {}
func (m *mockDuckPlayer) SetDuckMultiplier(mult float32) {
	m.mu.Lock()
	m.duckMult = mult
	m.mu.Unlock()
}
func (m *mockDuckPlayer) DuckMultiplier() float32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.duckMult
}

func TestSessionMicGateDuckAndPauseCoordination(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Audio.MicGateMode = config.MicGateModeDuck
	cfg.Audio.MicThresholdDB = -30.0
	cfg.Audio.MicDuckLevel = 0.25
	cfg.Audio.MicReleaseMs = 400

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	dp := &mockDuckPlayer{duckMult: 1.0}
	session.SetPlayer(dp)
	if err := session.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if dp.DuckMultiplier() != 1.0 {
		t.Fatalf("expected initial duck multiplier 1.0, got %v", dp.DuckMultiplier())
	}

	t0 := time.Now()
	loud := []float32{0.4, -0.4, 0.4, -0.4}
	quiet := []float32{0.0, 0.0, 0.0, 0.0}

	// Streamer speaks -> player ducks to 0.25
	session.MicMonitor().ProcessSamples(loud, t0)
	if dp.DuckMultiplier() != 0.25 {
		t.Fatalf("expected duck multiplier 0.25 while speaking, got %v", dp.DuckMultiplier())
	}

	// Silence after 500ms (>= 400ms release) -> player restores to 1.0
	session.MicMonitor().ProcessSamples(quiet, t0.Add(500*time.Millisecond))
	if dp.DuckMultiplier() != 1.0 {
		t.Fatalf("expected duck multiplier 1.0 after release hold, got %v", dp.DuckMultiplier())
	}

	// Switch to Pause mode -> IsMicGatePausing reflects mic activity and pauses/resumes player immediately
	_ = session.UpdateConfig(func(c *config.Config) {
		c.Audio.MicGateMode = config.MicGateModePause
	})
	beforeResumeCount := dp.resumeSentenceCount.Load()
	session.MicMonitor().ProcessSamples(loud, t0.Add(600*time.Millisecond))
	if !session.IsMicGatePausing() {
		t.Fatal("expected IsMicGatePausing()=true while speaking in pause mode")
	}
	if !dp.IsPaused() {
		t.Fatal("expected player to be paused immediately while speaking in pause mode")
	}
	session.MicMonitor().ProcessSamples(quiet, t0.Add(1200*time.Millisecond))
	if session.IsMicGatePausing() {
		t.Fatal("expected IsMicGatePausing()=false after release hold in pause mode")
	}
	if dp.IsPaused() {
		t.Fatal("expected player to be resumed after release hold in pause mode")
	}
	if dp.resumeSentenceCount.Load() != beforeResumeCount+1 {
		t.Fatalf("expected ResumeFromSentenceStart called once after release hold, got delta %d", dp.resumeSentenceCount.Load()-beforeResumeCount)
	}
}

func TestSessionCopypastaAndASCIIArtSuppression(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.Platforms["twitch"] = config.PlatformConfig{
		Enabled:     true,
		AccountName: "streamer",
		ReadRules: config.ReadRules{
			AllChat: true,
		},
	}

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	now := time.Now().UTC()
	pasta := "I saw the streamer at the grocery store yesterday and he told me to subscribe!"

	// 1. First occurrence of copypasta is queued
	_ = session.DispatchEvent(&chat.Event{
		ID:        "cp-1",
		Platform:  "twitch",
		Kind:      chat.EventKindMessage,
		UserID:    "u1",
		UserName:  "chatter1",
		Text:      pasta,
		Timestamp: now,
	})

	// 2. Second occurrence from another user 5s later is suppressed as duplicate copypasta
	_ = session.DispatchEvent(&chat.Event{
		ID:        "cp-2",
		Platform:  "twitch",
		Kind:      chat.EventKindMessage,
		UserID:    "u2",
		UserName:  "chatter2",
		Text:      pasta + "!!!",
		Timestamp: now.Add(5 * time.Second),
	})

	// 3. Pure Braille ASCII art is sanitized to empty and dropped
	_ = session.DispatchEvent(&chat.Event{
		ID:        "braille-1",
		Platform:  "twitch",
		Kind:      chat.EventKindMessage,
		UserID:    "u3",
		UserName:  "chatter3",
		Text:      "⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿",
		Timestamp: now.Add(6 * time.Second),
	})

	if session.Queue().Depth() != 1 {
		t.Fatalf("expected only 1 message in speech queue, got %d", session.Queue().Depth())
	}

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(res.Entries) != 3 {
		t.Fatalf("expected 3 logged entries in eventlog, got %d", len(res.Entries))
	}
}

func TestSessionSaveWindowGeometry(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	memStore := config.NewMemoryStore(cfg)
	session := NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = session.Close() }()

	// No-op when identical to current config
	if err := session.SaveWindowGeometry(config.DefaultWindowWidth, config.DefaultWindowHeight, false); err != nil {
		t.Fatalf("SaveWindowGeometry no-op failed: %v", err)
	}

	// Saves clamped values and maximized flag
	if err := session.SaveWindowGeometry(400, 1024, true); err != nil {
		t.Fatalf("SaveWindowGeometry failed: %v", err)
	}

	got := session.Config()
	if got.WindowWidth != config.MinWindowWidth || got.WindowHeight != 1024 || !got.WindowMaximized {
		t.Fatalf("unexpected session config window geometry: %dx%d max=%v", got.WindowWidth, got.WindowHeight, got.WindowMaximized)
	}

	stored, err := memStore.Load()
	if err != nil {
		t.Fatalf("memStore.Load: %v", err)
	}
	if stored.WindowWidth != config.MinWindowWidth || stored.WindowHeight != 1024 || !stored.WindowMaximized {
		t.Fatalf("unexpected persisted window geometry: %dx%d max=%v", stored.WindowWidth, stored.WindowHeight, stored.WindowMaximized)
	}
}

func TestSessionSaveTrayConfig(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	memStore := config.NewMemoryStore(cfg)
	session := NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = session.Close() }()

	snapBefore := session.ConfigSnapshot()

	// No-op when identical to defaults
	if err := session.SaveTrayConfig(true, false); err != nil {
		t.Fatalf("SaveTrayConfig no-op failed: %v", err)
	}

	if err := session.SaveTrayConfig(false, true); err != nil {
		t.Fatalf("SaveTrayConfig failed: %v", err)
	}

	if !snapBefore.Tray.EffectiveKeepInTrayOnClose() || snapBefore.Tray.StartMinimizedToTray {
		t.Fatal("SaveTrayConfig mutated prior ConfigSnapshot in place")
	}

	got := session.Config()
	if got.Tray.EffectiveKeepInTrayOnClose() || !got.Tray.StartMinimizedToTray {
		t.Fatalf("unexpected session tray config: keep=%v startMin=%v", got.Tray.EffectiveKeepInTrayOnClose(), got.Tray.StartMinimizedToTray)
	}

	stored, err := memStore.Load()
	if err != nil {
		t.Fatalf("memStore.Load: %v", err)
	}
	if stored.Tray.EffectiveKeepInTrayOnClose() || !stored.Tray.StartMinimizedToTray {
		t.Fatalf("unexpected persisted tray config: keep=%v startMin=%v", stored.Tray.EffectiveKeepInTrayOnClose(), stored.Tray.StartMinimizedToTray)
	}
}

type failingOnceConfigStore struct {
	mu       sync.Mutex
	inner    *config.MemoryStore
	failNext bool
	saveErr  error
	saves    int
}

func (f *failingOnceConfigStore) Load() (*config.Config, error) {
	return f.inner.Load()
}

func (f *failingOnceConfigStore) Save(cfg *config.Config) error {
	f.mu.Lock()
	f.saves++
	shouldFail := f.failNext
	if shouldFail {
		f.failNext = false
	}
	err := f.saveErr
	f.mu.Unlock()
	if shouldFail {
		return err
	}
	return f.inner.Save(cfg)
}

func (f *failingOnceConfigStore) Location() string {
	return f.inner.Location()
}

func TestSessionSaveTrayConfigRetryAfterSaveError(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	store := &failingOnceConfigStore{
		inner:    config.NewMemoryStore(cfg),
		failNext: true,
		saveErr:  errors.New("disk full"),
	}
	session := NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = session.Close() }()

	if err := session.SaveTrayConfig(false, true); err == nil {
		t.Fatal("expected SaveTrayConfig to fail when store.Save fails")
	}
	if !session.Config().Tray.EffectiveKeepInTrayOnClose() || session.Config().Tray.StartMinimizedToTray {
		t.Fatal("expected failed SaveTrayConfig not to mutate in-memory tray config")
	}

	// Identical retry after storage recovers must re-attempt Save and succeed.
	if err := session.SaveTrayConfig(false, true); err != nil {
		t.Fatalf("expected retry SaveTrayConfig to succeed, got %v", err)
	}
	if store.saves != 2 {
		t.Fatalf("expected 2 store.Save calls across failure + retry, got %d", store.saves)
	}
	if session.Config().Tray.EffectiveKeepInTrayOnClose() || !session.Config().Tray.StartMinimizedToTray {
		t.Fatal("expected retry SaveTrayConfig to update in-memory tray config")
	}
	stored, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if stored.Tray.EffectiveKeepInTrayOnClose() || !stored.Tray.StartMinimizedToTray {
		t.Fatal("expected retry SaveTrayConfig to persist tray config")
	}
}

func TestSessionOverlayChatReloadOnGoLive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Bot.Enabled = false
	cfg.Logging.Enabled = true
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.ChatOverlayFadeSeconds = 30
	cfg.WebSocket.Port = 0

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	// Seed a closed previous stream session older than the 60m resume window
	tOld := time.Now().UTC().Add(-2 * time.Hour)
	oldSess, err := sqlStore.StartSession(ctx, tOld, "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession(old): %v", err)
	}
	if err := sqlStore.Append(ctx, &eventlog.Entry{
		ID:        "old-session-msg",
		SessionID: oldSess.ID,
		CreatedAt: tOld.Add(15 * time.Minute),
		Platform:  "twitch",
		Channel:   "streamer",
		Kind:      "message",
		UserID:    "u-old",
		UserName:  "oldviewer",
		RawText:   "From yesterday",
		Outcome:   eventlog.OutcomeTTSDisabled,
	}); err != nil {
		t.Fatalf("Append(old): %v", err)
	}
	if err := sqlStore.EndSession(ctx, oldSess.ID, tOld.Add(20*time.Minute)); err != nil {
		t.Fatalf("EndSession(old): %v", err)
	}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start: %v", err)
	}
	defer func() { _ = sess.Close() }()

	srv := sess.WSServer()
	if srv == nil || !srv.IsRunning() {
		t.Fatal("expected WSServer to be running for ChatOverlayEnabled")
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", srv.Port())

	// Connect an SSE subscriber to /api/overlay/stream
	sseCtx, sseCancel := context.WithTimeout(ctx, 5*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+"/api/overlay/stream", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/overlay/stream failed: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	sseCh := make(chan ws.OverlayStreamEvent, 16)
	go func() {
		scanner := bufio.NewScanner(sseResp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if after, ok := strings.CutPrefix(line, "data: "); ok {
				var ev ws.OverlayStreamEvent
				if json.Unmarshal([]byte(after), &ev) == nil {
					sseCh <- ev
				}
			}
		}
	}()

	// Wait briefly for subscription registration before transitioning live
	time.Sleep(40 * time.Millisecond)

	// 1. Go live on Twitch -> starts new StreamSession (distinct from oldSess) and broadcasts chat_reload
	sess.UpdatePlatformStreamState("twitch", "streamer", true)
	sid1 := sess.ActiveSessionID()
	if sid1 <= 0 || sid1 == oldSess.ID {
		t.Fatalf("expected new session ID distinct from %d, got %d", oldSess.ID, sid1)
	}

	select {
	case ev := <-sseCh:
		if ev.Kind != "chat_reload" || ev.SessionID != sid1 {
			t.Fatalf("expected chat_reload with session_id=%d, got %+v", sid1, ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chat_reload SSE event on go-live")
	}

	// 2. Second platform joins same live session -> should NOT broadcast chat_reload
	sess.UpdatePlatformStreamState("kick", "streamer", true)
	if sess.ActiveSessionID() != sid1 {
		t.Fatalf("expected kick to join session %d, got %d", sid1, sess.ActiveSessionID())
	}
	select {
	case ev := <-sseCh:
		t.Fatalf("did not expect SSE event when second platform joined existing session, got %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}

	// 3. Dispatch a live message -> stamped with sid1, streamed via SSE, and returned by /api/overlay/chat
	if err := sess.DispatchEvent(&chat.Event{
		ID:          "live-msg-1",
		Platform:    "twitch",
		Channel:     "streamer",
		Kind:        chat.EventKindMessage,
		UserID:      "u1",
		UserName:    "viewer1",
		DisplayName: "Viewer1",
		Text:        "Hello new stream!",
		Timestamp:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("DispatchEvent: %v", err)
	}

	select {
	case ev := <-sseCh:
		if ev.Kind != "append" || ev.Entry == nil || ev.Entry.ID != "live-msg-1" || ev.Entry.SessionID != sid1 {
			t.Fatalf("expected append event for live-msg-1 in session %d, got %+v", sid1, ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for append SSE event")
	}

	resSnap, err := http.Get(baseURL + "/api/overlay/chat")
	if err != nil {
		t.Fatalf("GET /api/overlay/chat failed: %v", err)
	}
	var snap ws.ChatOverlaySnapshot
	if err := json.NewDecoder(resSnap.Body).Decode(&snap); err != nil {
		_ = resSnap.Body.Close()
		t.Fatalf("decode ChatOverlaySnapshot: %v", err)
	}
	_ = resSnap.Body.Close()
	if snap.SessionID != sid1 || snap.FadeSeconds != 30 {
		t.Fatalf("expected snapshot session_id=%d fade_seconds=30, got session_id=%d fade_seconds=%d", sid1, snap.SessionID, snap.FadeSeconds)
	}
	if len(snap.Entries) != 1 || snap.Entries[0].ID != "live-msg-1" {
		t.Fatalf("expected only live-msg-1 in snapshot, got %+v", snap.Entries)
	}

	// 4. Go offline -> should NOT clear/reload overlay
	sess.UpdatePlatformStreamState("twitch", "streamer", false)
	sess.UpdatePlatformStreamState("kick", "streamer", false)
	if sess.ActiveSessionID() != 0 {
		t.Fatalf("expected ActiveSessionID=0 after going offline, got %d", sess.ActiveSessionID())
	}
	select {
	case ev := <-sseCh:
		t.Fatalf("did not expect chat_reload when going offline, got %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}

	// 5. Reconnect within resume window -> resumes sid1 and broadcasts chat_reload with sid1
	sess.UpdatePlatformStreamState("twitch", "streamer", true)
	if sess.ActiveSessionID() != sid1 {
		t.Fatalf("expected resumed session %d, got %d", sid1, sess.ActiveSessionID())
	}
	select {
	case ev := <-sseCh:
		if ev.Kind != "chat_reload" || ev.SessionID != sid1 {
			t.Fatalf("expected chat_reload with resumed session_id=%d, got %+v", sid1, ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chat_reload on session resume")
	}
}

func TestSessionDispatchEventIgnoreTranslationPhrases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var apiHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"translatedText": "Should not be called",
		})
	}))
	defer ts.Close()

	cfg := config.DefaultConfig()
	cfg.Translation.Enabled = true
	cfg.Translation.Provider = config.TranslationProviderLibreTranslate
	cfg.Translation.TargetLang = "en"
	cfg.Translation.MinConfidence = 0.65
	cfg.Translation.EndpointURL = ts.URL
	cfg.Translation.IgnorePhrases = []string{"(hi, hello) nana"}

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	trSvc := translate.NewService()
	trSvc.SetHTTPClient(ts.Client())
	session.SetTranslator(trSvc)
	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = session.Stop() }()

	itemCh := make(chan *queue.Item, 2)
	session.Queue().SetOnItemStarted(func(item *queue.Item) {
		itemCh <- item
	})

	ev := &chat.Event{
		ID:          "msg-ignore-1",
		Platform:    "twitch",
		Channel:     "mrpoundsign",
		UserID:      "u-viewer",
		UserName:    "viewer",
		DisplayName: "Viewer",
		Kind:        chat.EventKindMessage,
		Text:        "hiii nanaaa!!",
	}
	if err := session.DispatchEvent(ev); err != nil {
		t.Fatalf("DispatchEvent failed: %v", err)
	}

	select {
	case item := <-itemCh:
		if item.Text != "Viewer says: hii nanaa!" {
			t.Errorf("unexpected spoken text: %q", item.Text)
		}
		if item.Event != nil && item.Event.TranslatedText != "" {
			t.Errorf("expected empty TranslatedText for ignored phrase, got %q", item.Event.TranslatedText)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for spoken item")
	}

	if apiHits.Load() != 0 {
		t.Fatalf("expected 0 translation API hits for ignored phrase, got %d", apiHits.Load())
	}

	testRes, _, err := session.TestTranslationForProvider(ctx, "", "hiii nanaaa!!")
	if err != nil {
		t.Fatalf("TestTranslationForProvider failed: %v", err)
	}
	if testRes.TranslatedText != "" || len(testRes.Sentences) == 0 || !testRes.Sentences[0].SkippedIgnored {
		t.Fatalf("expected SkippedIgnored test result, got %+v", testRes)
	}
}

func TestDispatchEventIgnoreBroadcaster(t *testing.T) {
	t.Parallel()
	_, withPlatforms := withTestPlatforms(t)

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.TTS.OutputMode = config.TTSModeAlwaysOn
	cfg.Bots.IgnoreBroadcaster = true
	tw := cfg.Platforms["twitch"]
	tw.Enabled = true
	tw.AccountName = "mrpoundsign"
	cfg.Platforms["twitch"] = tw

	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:         "cmd-ping",
			Name:       "Ping",
			Enabled:    true,
			Trigger:    "!ping",
			MatchMode:  "prefix",
			ConsumeTTS: true,
			ActionID:   "act-ping",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-ping",
			Name:    "Set Ping Var",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-ping", Kind: "set_var", Enabled: true, Scope: "global_ephemeral", Key: "broadcaster_ping", VarKind: "string", Value: "%user%"},
			},
		},
	}

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg), withPlatforms)
	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	spokenCh := make(chan *queue.Item, 10)
	session.Queue().SetOnItemStarted(func(item *queue.Item) {
		spokenCh <- item
	})

	// Broadcaster must NOT be flagged as a bot for botEngine / pluginMgr IsBotSignal
	broadcasterEv := &chat.Event{
		ID:          "msg-bc-1",
		Platform:    "twitch",
		UserName:    "mrpoundsign",
		DisplayName: "MrPoundSign",
		Roles:       []string{"broadcaster"},
		Kind:        chat.EventKindMessage,
		Text:        "hello my own chat",
	}
	if session.shouldIgnoreForBotsOrViewers(broadcasterEv, session.Config()) {
		t.Fatal("expected broadcaster event not to set bot IsBotSignal")
	}

	// 1. With IgnoreBroadcaster=true, broadcaster chat is suppressed from TTS queue
	if err := session.DispatchEvent(broadcasterEv); err != nil {
		t.Fatalf("DispatchEvent broadcaster: %v", err)
	}
	select {
	case got := <-spokenCh:
		t.Fatalf("expected broadcaster message suppressed when IgnoreBroadcaster=true, got %q", got.Text)
	case <-time.After(60 * time.Millisecond):
	}

	// Regular chatter is still spoken
	viewerEv := &chat.Event{
		ID:          "msg-viewer-1",
		Platform:    "twitch",
		UserName:    "alice",
		DisplayName: "Alice",
		Kind:        chat.EventKindMessage,
		Text:        "hi streamer",
	}
	if err := session.DispatchEvent(viewerEv); err != nil {
		t.Fatalf("DispatchEvent viewer: %v", err)
	}
	select {
	case got := <-spokenCh:
		if got.Text != "Alice says: hi streamer" {
			t.Fatalf("unexpected viewer item text: %q", got.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for viewer TTS item")
	}

	// Bot commands from the broadcaster still run even when IgnoreBroadcaster=true
	cmdEv := &chat.Event{
		ID:          "msg-bc-cmd",
		Platform:    "twitch",
		UserName:    "mrpoundsign",
		DisplayName: "MrPoundSign",
		Roles:       []string{"broadcaster"},
		Kind:        chat.EventKindMessage,
		Text:        "!ping",
	}
	if err := session.DispatchEvent(cmdEv); err != nil {
		t.Fatalf("DispatchEvent broadcaster command: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if val, ok := session.BotEngine().Store().GetGlobalVar("broadcaster_ping", true); ok && val.Value == "mrpoundsign" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if val, ok := session.BotEngine().Store().GetGlobalVar("broadcaster_ping", true); !ok || val.Value != "mrpoundsign" {
		t.Fatalf("expected botEngine to execute broadcaster command with IsBotSignal=false, got (%+v, %v)", val, ok)
	}

	// 2. With IgnoreBroadcaster=false, broadcaster chat IS queued for TTS
	if err := session.UpdateConfig(func(c *config.Config) {
		c.Bots.IgnoreBroadcaster = false
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	broadcasterEv2 := &chat.Event{
		ID:          "msg-bc-2",
		Platform:    "twitch",
		UserName:    "mrpoundsign",
		DisplayName: "MrPoundSign",
		Roles:       []string{"broadcaster"},
		Kind:        chat.EventKindMessage,
		Text:        "solo test message",
	}
	if err := session.DispatchEvent(broadcasterEv2); err != nil {
		t.Fatalf("DispatchEvent broadcaster after disable: %v", err)
	}
	select {
	case got := <-spokenCh:
		if got.Text != "Mr Pound Sign says: solo test message" {
			t.Fatalf("unexpected broadcaster item text: %q", got.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for broadcaster TTS item after IgnoreBroadcaster=false")
	}
}

func TestQueryOverlayChatFontScaleDecoupledFromLiveLog(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Logging.ChatScale = 160
	cfg.Logging.LiveLogs = append(cfg.Logging.LiveLogs, config.LiveLogPreset{
		ID:        "zoomed-log",
		Name:      "Zoomed Log",
		ChatScale: 175,
	})
	cfg.WebSocket.ChatOverlayPresetID = "zoomed-log"

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	ctx := context.Background()

	// 1. Default OverlayStyleJSON -> Scale is 100 even when Logging.ChatScale and preset.ChatScale are set.
	snap, err := sess.QueryOverlayChat(ctx, "zoomed-log", 25)
	if err != nil {
		t.Fatalf("QueryOverlayChat (default style): %v", err)
	}
	if snap.Scale != 100 {
		t.Fatalf("expected default overlay Scale=100 independent of LiveLog ChatScale, got %d", snap.Scale)
	}

	// 2. OverlayStyleJSON specifies fontScale=145 -> Scale reflects 145 and still ignores LiveLog ChatScale.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.WebSocket.OverlayStyleJSON = `{"fontScale":145}`
	}); err != nil {
		t.Fatalf("UpdateConfig (fontScale=145): %v", err)
	}
	snap, err = sess.QueryOverlayChat(ctx, "zoomed-log", 25)
	if err != nil {
		t.Fatalf("QueryOverlayChat (fontScale=145): %v", err)
	}
	if snap.Scale != 145 {
		t.Fatalf("expected overlay Scale=145 from OverlayStyleJSON, got %d", snap.Scale)
	}

	// 3. Clearing OverlayStyleJSON resets Scale back to 100.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.WebSocket.OverlayStyleJSON = ""
	}); err != nil {
		t.Fatalf("UpdateConfig (reset): %v", err)
	}
	snap, err = sess.QueryOverlayChat(ctx, "zoomed-log", 25)
	if err != nil {
		t.Fatalf("QueryOverlayChat (reset): %v", err)
	}
	if snap.Scale != 100 {
		t.Fatalf("expected reset overlay Scale=100, got %d", snap.Scale)
	}
}

func TestSessionTwitchLiveTransitionResetsSessionVars(t *testing.T) {
	t.Parallel()
	platforms, withPlatforms := withTestPlatforms(t)

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.Bots.IgnoreBroadcaster = true
	tw := cfg.Platforms["twitch"]
	tw.Enabled = true
	tw.AccountName = "mrpoundsign"
	cfg.Platforms["twitch"] = tw

	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:         "cmd-ping",
			Name:       "Ping",
			Enabled:    true,
			Trigger:    "!ping",
			MatchMode:  "prefix",
			ConsumeTTS: true,
			ActionID:   "act-ping",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-ping",
			Name:    "Set Ping Var",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-ping", Kind: "set_var", Enabled: true, Scope: "global_ephemeral", Key: "broadcaster_ping", VarKind: "string", Value: "%user%"},
			},
		},
	}

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	t.Cleanup(func() { _ = sqlStore.Close() })
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	t.Cleanup(func() { _ = logMgr.Close() })

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg), withPlatforms)
	session.SetEventLogger(logMgr)
	session.TwitchConnector().SetLivePollInterval(20 * time.Millisecond)
	if err := session.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	// 1. Offline: !ping sets global_ephemeral var and it stays set while channel remains offline.
	if err := session.DispatchEvent(&chat.Event{
		ID:          "msg-bc-offline",
		Platform:    "twitch",
		UserName:    "mrpoundsign",
		DisplayName: "MrPoundSign",
		Roles:       []string{"broadcaster"},
		Kind:        chat.EventKindMessage,
		Text:        "!ping",
	}); err != nil {
		t.Fatalf("DispatchEvent: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if val, ok := session.BotEngine().Store().GetGlobalVar("broadcaster_ping", true); ok && val.Value == "mrpoundsign" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if val, ok := session.BotEngine().Store().GetGlobalVar("broadcaster_ping", true); !ok || val.Value != "mrpoundsign" {
		t.Fatalf("expected broadcaster_ping while offline, got (%+v, %v)", val, ok)
	}

	// Ensure offline polls do not clear ephemeral vars or start a stream session.
	time.Sleep(70 * time.Millisecond)
	if session.ActiveSessionID() != 0 {
		t.Fatalf("expected no active stream session while offline, got %d", session.ActiveSessionID())
	}
	if val, ok := session.BotEngine().Store().GetGlobalVar("broadcaster_ping", true); !ok || val.Value != "mrpoundsign" {
		t.Fatalf("expected broadcaster_ping preserved while offline, got (%+v, %v)", val, ok)
	}

	// 2. Going live on local twitchtest server triggers stream session start and resets ephemeral session vars.
	platforms.Twitch.SetLive("mrpoundsign", true)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, stillSet := session.BotEngine().Store().GetGlobalVar("broadcaster_ping", true)
		if session.ActiveSessionID() > 0 && !stillSet {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if session.ActiveSessionID() <= 0 {
		t.Fatalf("expected active stream session after twitchtest SetLive(true), got %d", session.ActiveSessionID())
	}
	if val, ok := session.BotEngine().Store().GetGlobalVar("broadcaster_ping", true); ok {
		t.Fatalf("expected session-scoped broadcaster_ping cleared on stream start, still got %+v", val)
	}
}

func TestSessionPersistsSessionVarsAcrossRelaunchWithinResumeWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
		{Name: "shouted_out", Scope: "session", Kind: "list", DefaultValue: "[]"},
		{Name: "lifetime_deaths", Scope: "global", Kind: "int", DefaultValue: "10"},
	}

	eventsDBPath := filepath.Join(tmpDir, "logs", "events.db")

	// Launch 1: go live, mutate declared & undeclared session vars + global var, log a message, then close.
	sql1, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend 1: %v", err)
	}
	logMgr1 := eventlog.NewManager(eventlog.RetentionPolicy{}, sql1)
	s1 := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	s1.SetEventLogger(logMgr1)
	if err := s1.Start(); err != nil {
		t.Fatalf("Session 1 Start: %v", err)
	}

	s1.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	sid1 := s1.ActiveSessionID()
	if sid1 <= 0 {
		t.Fatalf("expected positive session ID, got %d", sid1)
	}
	if _, err := s1.BotEngine().Store().IncrementGlobalVar("deaths", 5, true); err != nil {
		t.Fatalf("IncrementGlobalVar(deaths): %v", err)
	}
	if _, err := s1.BotEngine().Store().MutateGlobalListVar("shouted_out", "list_add_unique", "Alice", true, true); err != nil {
		t.Fatalf("MutateGlobalListVar(shouted_out): %v", err)
	}
	if err := s1.BotEngine().Store().SetGlobalVar("runtime_boss", "string", "Malenia", true); err != nil {
		t.Fatalf("SetGlobalVar(runtime_boss): %v", err)
	}
	if _, err := s1.BotEngine().Store().IncrementGlobalVar("lifetime_deaths", 5, false); err != nil {
		t.Fatalf("IncrementGlobalVar(lifetime_deaths): %v", err)
	}

	if err := logMgr1.Append(ctx, &eventlog.Entry{
		ID:        "relaunch-msg-1",
		SessionID: sid1,
		CreatedAt: time.Now().UTC(),
		Platform:  "twitch",
		Channel:   "mrpoundsign",
		Kind:      "message",
		UserID:    "u1",
		UserName:  "alice",
		Outcome:   eventlog.OutcomeTTSDisabled,
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	if err := s1.Close(); err != nil {
		t.Fatalf("Session 1 Close: %v", err)
	}

	// Launch 2 within resume window: opens same temp dir & events.db, starts, and detects live stream.
	sql2, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend 2: %v", err)
	}
	logMgr2 := eventlog.NewManager(eventlog.RetentionPolicy{}, sql2)
	s2 := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	s2.SetEventLogger(logMgr2)
	if err := s2.Start(); err != nil {
		t.Fatalf("Session 2 Start: %v", err)
	}
	defer func() { _ = s2.Close() }()

	// Even before going live, within-window persisted session vars should still be intact.
	if v, ok := s2.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "5" {
		t.Fatalf("expected deaths=5 before re-going live, got (%+v, %v)", v, ok)
	}

	s2.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	if s2.ActiveSessionID() != sid1 {
		t.Fatalf("expected resumed session ID %d, got %d", sid1, s2.ActiveSessionID())
	}

	if v, ok := s2.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "5" {
		t.Fatalf("expected deaths=5 after relaunch resume, got (%+v, %v)", v, ok)
	}
	if v, ok := s2.BotEngine().Store().GetGlobalVar("shouted_out", true); !ok || v.Value != `["Alice"]` {
		t.Fatalf("expected shouted_out=[\"Alice\"] after relaunch resume, got (%+v, %v)", v, ok)
	}
	if v, ok := s2.BotEngine().Store().GetGlobalVar("runtime_boss", true); !ok || v.Value != "Malenia" {
		t.Fatalf("expected runtime_boss=Malenia after relaunch resume, got (%+v, %v)", v, ok)
	}
	if v, ok := s2.BotEngine().Store().GetGlobalVar("lifetime_deaths", false); !ok || v.Value != "15" {
		t.Fatalf("expected global lifetime_deaths=15, got (%+v, %v)", v, ok)
	}
}

func TestSessionResetsExpiredSessionVarsOnRelaunchOutsideResumeWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
		{Name: "lifetime_deaths", Scope: "global", Kind: "int", DefaultValue: "10"},
	}

	eventsDBPath := filepath.Join(tmpDir, "logs", "events.db")
	sqlSeed, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	tOld := time.Now().UTC().Add(-3 * time.Hour)
	oldSess, err := sqlSeed.StartSession(ctx, tOld, "twitch", "mrpoundsign")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := sqlSeed.Append(ctx, &eventlog.Entry{
		ID:        "old-expired-msg",
		SessionID: oldSess.ID,
		CreatedAt: tOld.Add(15 * time.Minute),
		Platform:  "twitch",
		Channel:   "mrpoundsign",
		Kind:      "message",
		UserID:    "u1",
		UserName:  "alice",
		Outcome:   eventlog.OutcomeTTSDisabled,
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := sqlSeed.EndSession(ctx, oldSess.ID, tOld.Add(20*time.Minute)); err != nil {
		t.Fatalf("EndSession: %v", err)
	}
	_ = sqlSeed.Close()

	// Seed bot_state.db bound to oldSess.ID with modified session vars + global var.
	sSeed := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := sSeed.BotEngine().Store().SetSessionID(oldSess.ID); err != nil {
		t.Fatalf("SetSessionID: %v", err)
	}
	if err := sSeed.BotEngine().Store().SetGlobalVar("deaths", "int", "9", true); err != nil {
		t.Fatalf("SetGlobalVar(deaths): %v", err)
	}
	if err := sSeed.BotEngine().Store().SetGlobalVar("runtime_boss", "string", "OldBoss", true); err != nil {
		t.Fatalf("SetGlobalVar(runtime_boss): %v", err)
	}
	if err := sSeed.BotEngine().Store().SetGlobalVar("lifetime_deaths", "int", "42", false); err != nil {
		t.Fatalf("SetGlobalVar(lifetime_deaths): %v", err)
	}
	if err := sSeed.Close(); err != nil {
		t.Fatalf("sSeed Close: %v", err)
	}

	// Relaunch outside 60m resume window -> startup reconciliation resets expired session vars immediately.
	sql2, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend 2: %v", err)
	}
	logMgr2 := eventlog.NewManager(eventlog.RetentionPolicy{}, sql2)
	s2 := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	s2.SetEventLogger(logMgr2)
	if err := s2.Start(); err != nil {
		t.Fatalf("s2 Start: %v", err)
	}
	defer func() { _ = s2.Close() }()

	if v, ok := s2.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "0" {
		t.Fatalf("expected expired deaths reset to 0 at startup, got (%+v, %v)", v, ok)
	}
	if _, ok := s2.BotEngine().Store().GetGlobalVar("runtime_boss", true); ok {
		t.Fatal("expected expired undeclared runtime_boss cleared at startup")
	}
	if v, ok := s2.BotEngine().Store().GetGlobalVar("lifetime_deaths", false); !ok || v.Value != "42" {
		t.Fatalf("expected global lifetime_deaths=42 preserved, got (%+v, %v)", v, ok)
	}

	// Going live starts a new session ID and binds bot_state.db to it.
	s2.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	newSID := s2.ActiveSessionID()
	if newSID <= 0 || newSID == oldSess.ID {
		t.Fatalf("expected new session ID distinct from %d, got %d", oldSess.ID, newSID)
	}
	if gotSID := s2.BotEngine().Store().SessionID(); gotSID != newSID {
		t.Fatalf("expected bound bot session ID %d, got %d", newSID, gotSID)
	}
}

func TestSessionPersistsAndExpiresSessionVarsWithoutEventLog(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
	}

	// 1. Live session without event log sets deaths=4 and closes.
	s1 := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := s1.Start(); err != nil {
		t.Fatalf("s1 Start: %v", err)
	}
	s1.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	if _, err := s1.BotEngine().Store().IncrementGlobalVar("deaths", 4, true); err != nil {
		t.Fatalf("IncrementGlobalVar: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("s1 Close: %v", err)
	}

	// 2. Relaunch within 60m resume window without event log -> preserves deaths=4 across Start and GoLive.
	s2 := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := s2.Start(); err != nil {
		t.Fatalf("s2 Start: %v", err)
	}
	s2.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	if v, ok := s2.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "4" {
		t.Fatalf("expected deaths=4 preserved across relaunch without event log, got (%+v, %v)", v, ok)
	}
	// Backdate fallback activity beyond resume window before closing.
	expiredAt := time.Now().UTC().Add(-2 * time.Hour)
	if err := s2.Close(); err != nil {
		t.Fatalf("s2 Close: %v", err)
	}

	sBackdate := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := sBackdate.BotEngine().Store().SetStreamLastLive(expiredAt); err != nil {
		t.Fatalf("SetStreamLastLive: %v", err)
	}
	if err := sBackdate.BotEngine().Store().SetSessionLastActive(expiredAt); err != nil {
		t.Fatalf("SetSessionLastActive: %v", err)
	}
	if err := sBackdate.Close(); err != nil {
		t.Fatalf("sBackdate Close: %v", err)
	}

	// 3. Relaunch after expiry -> resets deaths back to 0.
	s3 := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := s3.Start(); err != nil {
		t.Fatalf("s3 Start: %v", err)
	}
	defer func() { _ = s3.Close() }()
	if v, ok := s3.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "0" {
		t.Fatalf("expected expired deaths reset to 0 without event log, got (%+v, %v)", v, ok)
	}
}

func TestSessionQuietLiveHeartbeatRefreshesStreamLastLive(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Bot.Enabled = true

	var ticks atomic.Int64
	s := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	stale := time.Now().UTC().Add(-75 * time.Minute).Truncate(time.Millisecond)
	if err := s.BotEngine().Store().SetStreamLastLive(stale); err != nil {
		t.Fatalf("SetStreamLastLive: %v", err)
	}
	s.idleProvider = func() time.Duration {
		ticks.Add(1)
		return 0
	}
	s.startIdleMonitor()
	defer func() { _ = s.Close() }()

	// Offline: wait for at least 2 idle monitor ticks (confirming tick 1 finished touchBotStreamActivityThrottled) and assert StreamLastLive is untouched.
	offlineDeadline := time.Now().Add(2 * time.Second)
	for ticks.Load() < 2 && time.Now().Before(offlineDeadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if ticks.Load() < 2 {
		t.Fatalf("expected >= 2 offline idle monitor ticks, got %d", ticks.Load())
	}
	if got := s.BotEngine().Store().StreamLastLive(); !got.Equal(stale) {
		t.Fatalf("expected offline idle monitor not to change StreamLastLive (%v), got %v", stale, got)
	}

	// Go live, then simulate 70m quiet period (backdated StreamLastLive + expired throttle timestamps).
	s.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	if err := s.BotEngine().Store().SetStreamLastLive(stale); err != nil {
		t.Fatalf("SetStreamLastLive(stale): %v", err)
	}
	s.lastBotStreamTouchUnix.Store(stale.Unix())
	s.lastBotStreamAttemptUnix.Store(stale.Unix())

	// Idle monitor tick refreshes StreamLastLive without chat or another live notification.
	deadline := time.Now().Add(2 * time.Second)
	var refreshed time.Time
	for time.Now().Before(deadline) {
		refreshed = s.BotEngine().Store().StreamLastLive()
		if time.Since(refreshed) < 10*time.Second {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if time.Since(refreshed) >= 10*time.Second {
		t.Fatalf("expected idle monitor heartbeat to refresh StreamLastLive to recent time, got %v", refreshed)
	}

	// Stop the idle monitor before asserting the quiet-poll path synchronously.
	s.stopIdleMonitor()
	if err := s.BotEngine().Store().SetStreamLastLive(stale); err != nil {
		t.Fatalf("SetStreamLastLive(stale2): %v", err)
	}
	s.lastBotStreamTouchUnix.Store(stale.Unix())
	s.lastBotStreamAttemptUnix.Store(stale.Unix())
	s.UpdatePlatformStreamState("twitch", "mrpoundsign", true)
	refreshed2 := s.BotEngine().Store().StreamLastLive()
	if time.Since(refreshed2) > 10*time.Second {
		t.Fatalf("expected quiet live poll to refresh StreamLastLive to recent time, got %v", refreshed2)
	}
}

func TestSessionNoLoggerChannelSwitchResetsAndLiveAttachPreserves(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
	}

	s := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	// 1. Go live on channelA, mutate deaths=5, go offline, then go live on channelB -> resets deaths to 0.
	s.UpdatePlatformStreamState("twitch", "channelA", true)
	if _, err := s.BotEngine().Store().IncrementGlobalVar("deaths", 5, true); err != nil {
		t.Fatalf("IncrementGlobalVar(channelA): %v", err)
	}
	s.UpdatePlatformStreamState("twitch", "channelA", false)
	s.UpdatePlatformStreamState("twitch", "channelB", true)
	if v, ok := s.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "0" {
		t.Fatalf("expected channel switch channelA->channelB to reset deaths=0, got (%+v, %v)", v, ok)
	}

	// 2. While live on channelB with modified deaths=3, attaching an event logger binds without resetting deaths.
	if _, err := s.BotEngine().Store().IncrementGlobalVar("deaths", 3, true); err != nil {
		t.Fatalf("IncrementGlobalVar(channelB): %v", err)
	}
	if err := s.UpdateConfig(func(c *config.Config) {
		c.Logging.Enabled = true
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	sqlStore, err := eventlog.NewSQLiteBackend(filepath.Join(tmpDir, "logs", "events.db"))
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	s.SetEventLogger(logMgr)

	if s.ActiveSessionID() <= 0 {
		t.Fatalf("expected active event-log session ID after attaching logger to live stream, got %d", s.ActiveSessionID())
	}
	if gotSID := s.BotEngine().Store().SessionID(); gotSID != s.ActiveSessionID() {
		t.Fatalf("expected bound bot session ID %d, got %d", s.ActiveSessionID(), gotSID)
	}
	if v, ok := s.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "3" {
		t.Fatalf("expected deaths=3 preserved when attaching logger to already-live stream, got (%+v, %v)", v, ok)
	}
}

func TestSessionChannelSwitchDoesNotExtendExpiredEventLogViaStreamLastLive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
	}

	eventsDBPath := filepath.Join(tmpDir, "logs", "events.db")
	sqlSeed, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	tOld := time.Now().UTC().Add(-90 * time.Minute).Truncate(time.Millisecond)
	oldSess, err := sqlSeed.StartSession(ctx, tOld, "twitch", "alice")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	_ = sqlSeed.Close()

	s := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	sqlStore, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend(reopen): %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	s.SetEventLogger(logMgr)

	// Bind bot state to Alice's old event-log session with a recent StreamLastLive heartbeat.
	st := s.BotEngine().Store()
	if err := st.SetSessionID(oldSess.ID); err != nil {
		t.Fatalf("SetSessionID: %v", err)
	}
	if err := st.SetSessionStartedAt(oldSess.StartedAt); err != nil {
		t.Fatalf("SetSessionStartedAt: %v", err)
	}
	if err := st.SetStreamIdentity("twitch:alice"); err != nil {
		t.Fatalf("SetStreamIdentity: %v", err)
	}
	if _, err := st.IncrementGlobalVar("deaths", 4, true); err != nil {
		t.Fatalf("IncrementGlobalVar: %v", err)
	}
	if err := st.SetStreamLastLive(time.Now().UTC().Add(-2 * time.Minute)); err != nil {
		t.Fatalf("SetStreamLastLive: %v", err)
	}

	// Going live on a different channel (twitch:bob) must NOT extend Alice's expired event-log session via StreamLastLive.
	s.UpdatePlatformStreamState("twitch", "bob", true)
	if s.ActiveSessionID() <= oldSess.ID {
		t.Fatalf("expected new session ID > %d for channel bob, got %d", oldSess.ID, s.ActiveSessionID())
	}
	if v, ok := s.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "0" {
		t.Fatalf("expected deaths reset to 0 for channel bob, got (%+v, %v)", v, ok)
	}
}

func TestSessionMatchesPlatformChannelPreUpgradeFallback(t *testing.T) {
	t.Parallel()

	multiPlat := &eventlog.StreamSession{
		ID:        10,
		Platforms: []string{"twitch", "youtube"},
		Channels:  []string{"alice", "bob"},
	}
	if sessionMatchesPlatformChannel(multiPlat, "", "twitch", "bob") {
		t.Fatal("expected pre-upgrade multi-platform session without stored identity not to match unpaired platform/channel")
	}
	if !sessionMatchesPlatformChannel(multiPlat, `["twitch:alice","youtube:@bob"]`, "youtube", "@bob") {
		t.Fatal("expected paired stored identity to match youtube:@bob")
	}

	singlePlat := &eventlog.StreamSession{
		ID:        11,
		Platforms: []string{"twitch"},
		Channels:  []string{"alice"},
	}
	if !sessionMatchesPlatformChannel(singlePlat, "", "twitch", "Alice") {
		t.Fatal("expected single-platform pre-upgrade session to match matching platform/channel")
	}
	if sessionMatchesPlatformChannel(singlePlat, "", "twitch", "bob") {
		t.Fatal("expected single-platform pre-upgrade session not to match different channel")
	}
}

func TestSessionLiveAttachReopenPreservesModifiedSessionVars(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	// Pre-populate events.db with a recent completed session eligible for reopening (10m ago < 60m resume window).
	eventsDBPath := filepath.Join(tmpDir, "logs", "events.db")
	sqlSeed, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	tRecent := time.Now().UTC().Add(-15 * time.Minute).Truncate(time.Millisecond)
	prevSess, err := sqlSeed.StartSession(ctx, tRecent, "twitch", "channelA")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := sqlSeed.EndSession(ctx, prevSess.ID, tRecent.Add(5*time.Minute)); err != nil {
		t.Fatalf("EndSession: %v", err)
	}
	_ = sqlSeed.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
	}

	s := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Live unlogged run initializes with SessionID=0 and modifies deaths=5.
	s.UpdatePlatformStreamState("twitch", "channelA", true)
	if _, err := s.BotEngine().Store().IncrementGlobalVar("deaths", 5, true); err != nil {
		t.Fatalf("IncrementGlobalVar: %v", err)
	}

	// Enabling and attaching Event Log reopens prevSess while preserving live modified deaths=5.
	if err := s.UpdateConfig(func(c *config.Config) {
		c.Logging.Enabled = true
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	sqlStore, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend(reopen): %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	s.SetEventLogger(logMgr)

	if s.ActiveSessionID() != prevSess.ID {
		t.Fatalf("expected reopened active session ID %d, got %d", prevSess.ID, s.ActiveSessionID())
	}
	if gotSID := s.BotEngine().Store().SessionID(); gotSID != prevSess.ID {
		t.Fatalf("expected bound bot session ID %d, got %d", prevSess.ID, gotSID)
	}
	if v, ok := s.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "5" {
		t.Fatalf("expected deaths=5 preserved when reopening Event Log row for already-live run, got (%+v, %v)", v, ok)
	}
}

func TestSessionMidRunLoggingEnablePreservesModifiedSessionVarsAndCaseIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	// Pre-populate events.db with a recent completed session so enabling logging mid-run reopens it.
	eventsDBPath := filepath.Join(tmpDir, "logs", "events.db")
	sqlSeed, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	tRecent := time.Now().UTC().Add(-15 * time.Minute).Truncate(time.Millisecond)
	prevSess, err := sqlSeed.StartSession(ctx, tRecent, "twitch", "channelA")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := sqlSeed.EndSession(ctx, prevSess.ID, tRecent.Add(5*time.Minute)); err != nil {
		t.Fatalf("EndSession: %v", err)
	}
	_ = sqlSeed.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.Logging.SessionResumeWindowMinutes = 60
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
	}

	s := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	sqlStore, err := eventlog.NewSQLiteBackend(eventsDBPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend(reopen): %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	s.SetEventLogger(logMgr) // Attached while Logging.Enabled == false
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Go live unlogged and modify session var deaths=5.
	s.UpdatePlatformStreamState("twitch", "channelA", true)
	if _, err := s.BotEngine().Store().IncrementGlobalVar("deaths", 5, true); err != nil {
		t.Fatalf("IncrementGlobalVar: %v", err)
	}

	// Enable logging via UpdateConfig (without calling SetEventLogger) and join a second platform.
	if err := s.UpdateConfig(func(c *config.Config) {
		c.Logging.Enabled = true
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	s.UpdatePlatformStreamState("youtube", "@channelA", true)

	if s.ActiveSessionID() != prevSess.ID {
		t.Fatalf("expected reopened active session ID %d, got %d", prevSess.ID, s.ActiveSessionID())
	}
	if v, ok := s.BotEngine().Store().GetGlobalVar("deaths", true); !ok || v.Value != "5" {
		t.Fatalf("expected deaths=5 preserved when enabling attached logger mid-run, got (%+v, %v)", v, ok)
	}

	// YouTube case-sensitive UC channel IDs must remain distinct in legacy Event Log fallback.
	ytSess := &eventlog.StreamSession{
		ID:        99,
		Platforms: []string{"youtube"},
		Channels:  []string{"UCAbCdEf1234567890abcd"},
	}
	if !sessionMatchesPlatformChannel(ytSess, "", "youtube", "UCAbCdEf1234567890abcd") {
		t.Fatal("expected exact-case YouTube UC channel ID to match")
	}
	if sessionMatchesPlatformChannel(ytSess, "", "youtube", "UCabcdef1234567890abcd") {
		t.Fatal("expected differently cased YouTube UC channel ID not to match")
	}
}

func TestSessionTikTokShareDeduplication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	sqlBackend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlBackend)
	defer func() { _ = logMgr.Close() }()

	cfg := config.DefaultConfig()
	ttCfg := cfg.Platforms["tiktok"]
	shareNotif := ttCfg.Notifications[string(chat.EventKindShare)]
	shareNotif.Enabled = true
	ttCfg.Notifications[string(chat.EventKindShare)] = shareNotif
	cfg.Platforms["tiktok"] = ttCfg

	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	// 1. First TikTok share from viewer A (by UserID) -> queued for TTS
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-a-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "uid-100",
		UserName:    "viewer_a",
		DisplayName: "Viewer A",
	}); err != nil {
		t.Fatalf("DispatchEvent(a-1): %v", err)
	}
	if got := session.Queue().Depth(); got != 1 {
		t.Fatalf("expected queue depth 1 after first share, got %d", got)
	}

	// 2. Second TikTok share from viewer A (same UserID, even if display name changes) -> NOT queued, logged as dropped
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-a-2",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "uid-100",
		UserName:    "viewer_a_renamed",
		DisplayName: "Viewer A Renamed",
	}); err != nil {
		t.Fatalf("DispatchEvent(a-2): %v", err)
	}
	if got := session.Queue().Depth(); got != 1 {
		t.Fatalf("expected queue depth to remain 1 after repeat share by UserID, got %d", got)
	}

	// 3. Different viewer B -> queued for TTS
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-b-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "uid-200",
		UserName:    "viewer_b",
		DisplayName: "Viewer B",
	}); err != nil {
		t.Fatalf("DispatchEvent(b-1): %v", err)
	}
	if got := session.Queue().Depth(); got != 2 {
		t.Fatalf("expected queue depth 2 after different viewer share, got %d", got)
	}

	// 4. Fallback username dedupe (empty UserID, case-insensitive and trimmed)
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-c-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserName:    "  CaseUser ",
		DisplayName: "CaseUser",
	}); err != nil {
		t.Fatalf("DispatchEvent(c-1): %v", err)
	}
	if got := session.Queue().Depth(); got != 3 {
		t.Fatalf("expected queue depth 3 after first fallback-username share, got %d", got)
	}
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-c-2",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserName:    "caseuser",
		DisplayName: "CaseUser",
	}); err != nil {
		t.Fatalf("DispatchEvent(c-2): %v", err)
	}
	if got := session.Queue().Depth(); got != 3 {
		t.Fatalf("expected queue depth to remain 3 after repeat fallback-username share, got %d", got)
	}

	// 5. Fallback DisplayName dedupe (empty UserID and UserName, case-insensitive and trimmed)
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-d-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		DisplayName: "  Display Only ",
	}); err != nil {
		t.Fatalf("DispatchEvent(d-1): %v", err)
	}
	if got := session.Queue().Depth(); got != 4 {
		t.Fatalf("expected queue depth 4 after first displayname-only share, got %d", got)
	}
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-d-2",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		DisplayName: "display only",
	}); err != nil {
		t.Fatalf("DispatchEvent(d-2): %v", err)
	}
	if got := session.Queue().Depth(); got != 4 {
		t.Fatalf("expected queue depth to remain 4 after repeat displayname-only share, got %d", got)
	}

	// Verify Event Log recorded both spoken/queued and dropped duplicate entries
	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	byID := make(map[string]eventlog.Entry, len(res.Entries))
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	for _, id := range []string{"tt-share-a-1", "tt-share-b-1", "tt-share-c-1", "tt-share-d-1"} {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("expected event %q in event log", id)
		}
		if !e.PassedFilters || e.Outcome != eventlog.OutcomeQueued {
			t.Errorf("event %q: expected PassedFilters=true, Outcome=%q; got PassedFilters=%v, Outcome=%q", id, eventlog.OutcomeQueued, e.PassedFilters, e.Outcome)
		}
	}
	for _, id := range []string{"tt-share-a-2", "tt-share-c-2", "tt-share-d-2"} {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("expected duplicate event %q in event log", id)
		}
		if e.PassedFilters || e.Outcome != eventlog.OutcomeDroppedSanitized {
			t.Errorf("duplicate event %q: expected PassedFilters=false, Outcome=%q; got PassedFilters=%v, Outcome=%q", id, eventlog.OutcomeDroppedSanitized, e.PassedFilters, e.Outcome)
		}
		if !strings.Contains(strings.ToLower(e.OutcomeDetail), "duplicate") {
			t.Errorf("duplicate event %q: expected OutcomeDetail to mention duplicate, got %q", id, e.OutcomeDetail)
		}
	}
}

func TestSessionTikTokShareDeduplicationDisabledThenEnabledAndSessionReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	sqlBackend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, sqlBackend)
	defer func() { _ = logMgr.Close() }()

	cfg := config.DefaultConfig()
	// Default TikTok Share notification is Enabled: false.
	session := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	session.SetEventLogger(logMgr)
	defer func() { _ = session.Close() }()
	session.Queue().Pause()

	// 1. Share while disabled -> dropped as disabled, must NOT mark viewer as seen
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-disabled-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "uid-300",
		UserName:    "early_sharer",
		DisplayName: "EarlySharer",
	}); err != nil {
		t.Fatalf("DispatchEvent(disabled): %v", err)
	}
	if got := session.Queue().Depth(); got != 0 {
		t.Fatalf("expected queue depth 0 while share notifications disabled, got %d", got)
	}

	// 2. Enable share notifications -> viewer's next share SHOULD be announced
	if err := session.UpdateConfig(func(c *config.Config) {
		tt := c.Platforms["tiktok"]
		n := tt.Notifications[string(chat.EventKindShare)]
		n.Enabled = true
		tt.Notifications[string(chat.EventKindShare)] = n
		c.Platforms["tiktok"] = tt
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-enabled-1",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "uid-300",
		UserName:    "early_sharer",
		DisplayName: "EarlySharer",
	}); err != nil {
		t.Fatalf("DispatchEvent(enabled-1): %v", err)
	}
	if got := session.Queue().Depth(); got != 1 {
		t.Fatalf("expected queue depth 1 after enabling share notifications, got %d", got)
	}

	// 3. Repeat share in same session -> suppressed
	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-enabled-2",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "uid-300",
		UserName:    "early_sharer",
		DisplayName: "EarlySharer",
	}); err != nil {
		t.Fatalf("DispatchEvent(enabled-2): %v", err)
	}
	if got := session.Queue().Depth(); got != 1 {
		t.Fatalf("expected queue depth to remain 1 on repeat share, got %d", got)
	}

	// 4. Start -> Stop -> Start resets the seen-share set, allowing announcement again
	if err := session.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := session.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	session.Queue().Clear()
	session.Queue().Pause()

	if err := session.DispatchEvent(&chat.Event{
		ID:          "tt-share-after-reset",
		Platform:    "tiktok",
		Kind:        chat.EventKindShare,
		UserID:      "uid-300",
		UserName:    "early_sharer",
		DisplayName: "EarlySharer",
	}); err != nil {
		t.Fatalf("DispatchEvent(after-reset): %v", err)
	}
	if got := session.Queue().Depth(); got != 1 {
		t.Fatalf("expected queue depth 1 after session reset, got %d", got)
	}

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	byID := make(map[string]eventlog.Entry, len(res.Entries))
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	if e := byID["tt-share-disabled-1"]; e.Outcome != eventlog.OutcomeDroppedDisabled {
		t.Errorf("tt-share-disabled-1: expected Outcome=%q, got %q", eventlog.OutcomeDroppedDisabled, e.Outcome)
	}
	if e := byID["tt-share-enabled-1"]; !e.PassedFilters || (e.Outcome != eventlog.OutcomeQueued && e.Outcome != eventlog.OutcomeSpoken) {
		t.Errorf("tt-share-enabled-1: expected PassedFilters=true Outcome=%q|%q, got %v %q", eventlog.OutcomeQueued, eventlog.OutcomeSpoken, e.PassedFilters, e.Outcome)
	}
	if e := byID["tt-share-enabled-2"]; e.PassedFilters || e.Outcome != eventlog.OutcomeDroppedSanitized {
		t.Errorf("tt-share-enabled-2: expected PassedFilters=false Outcome=%q, got %v %q", eventlog.OutcomeDroppedSanitized, e.PassedFilters, e.Outcome)
	}
	if e := byID["tt-share-after-reset"]; !e.PassedFilters || e.Outcome != eventlog.OutcomeQueued {
		t.Errorf("tt-share-after-reset: expected PassedFilters=true Outcome=%q, got %v %q", eventlog.OutcomeQueued, e.PassedFilters, e.Outcome)
	}
}




