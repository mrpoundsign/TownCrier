package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestLogsViewLiveTailAndSearch(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestLogsView")

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "events.db")
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("failed to open sqlite backend: %v", err)
	}

	cfg := config.DefaultConfig()
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	defer func() { _ = mgr.Close() }()

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetEventLogger(mgr)

	var lastStatus string
	lv := NewLogsView(w, sess)
	defer lv.Close()
	lv.SetStatusHandler(func(msg string) {
		lastStatus = msg
	})
	defer lv.Close()

	obj := lv.Build()
	if obj == nil {
		t.Fatal("expected non-nil CanvasObject from LogsView.Build()")
	}

	ctx := context.Background()
	now := time.Now().UTC()

	// Append an event while Live Tail is active with roles
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:            "log-1",
		CreatedAt:     now.Add(-2 * time.Minute),
		Platform:      "twitch",
		Channel:       "streamer_one",
		Kind:          "chat",
		UserID:        "u100",
		UserName:      "alice",
		DisplayName:   "Alice",
		Roles:         []string{"moderator", "subscriber"},
		RawText:       "Hello world",
		SpokenText:    "Alice says Hello world",
		VoiceID:       "af_heart",
		Speed:         1.0,
		PassedFilters: true,
		Spoken:        false,
		Outcome:       eventlog.OutcomeQueued,
	})
	if err != nil {
		t.Fatalf("Append log-1 failed: %v", err)
	}

	// Update outcome to spoken
	err = mgr.UpdateOutcome(ctx, "log-1", eventlog.OutcomeUpdate{
		Spoken:    true,
		Outcome:   eventlog.OutcomeSpoken,
		UpdatedAt: now.Add(-90 * time.Second),
	})
	if err != nil {
		t.Fatalf("UpdateOutcome log-1 failed: %v", err)
	}

	// Append a catch-up dropped event
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:            "log-2",
		CreatedAt:     now.Add(-1 * time.Minute),
		Platform:      "youtube",
		Channel:       "yt_chan",
		Kind:          "chat",
		UserID:        "u200",
		UserName:      "bob",
		DisplayName:   "Bob",
		Roles:         []string{"vip"},
		RawText:       "Burst message",
		SpokenText:    "Bob says Burst message",
		VoiceID:       "am_adam",
		PassedFilters: true,
		Spoken:        false,
		Outcome:       eventlog.OutcomeDroppedStale,
	})
	if err != nil {
		t.Fatalf("Append log-2 failed: %v", err)
	}

	// Append a bot event and a custom-bot event
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:            "log-bot-1",
		CreatedAt:     now.Add(-30 * time.Second),
		Platform:      "twitch",
		Channel:       "streamer_one",
		Kind:          "chat",
		UserID:        "u999",
		UserName:      "nightbot",
		DisplayName:   "Nightbot",
		Roles:         []string{"bot"},
		RawText:       "Follow the stream!",
		PassedFilters: false,
		Spoken:        false,
		Outcome:       eventlog.OutcomeDroppedBot,
	})
	if err != nil {
		t.Fatalf("Append log-bot-1 failed: %v", err)
	}

	_ = sess.UpdateConfig(func(c *config.Config) {
		c.Bots.CustomBots = []string{"customspammerbot"}
	})
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:            "log-bot-2",
		CreatedAt:     now.Add(-20 * time.Second),
		Platform:      "twitch",
		Channel:       "streamer_one",
		Kind:          "chat",
		UserID:        "u998",
		UserName:      "customspammerbot",
		DisplayName:   "CustomSpammerBot",
		RawText:       "Automated promo",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	})
	if err != nil {
		t.Fatalf("Append log-bot-2 failed: %v", err)
	}

	// Switch off Live Tail to run historical search queries
	lv.drainPendingLiveRender()
	lv.liveTailCheck.SetChecked(false)

	// By default, Hide Bots is checked (true), so only Alice and Bob (2 entries) appear
	lv.RefreshQuery()
	var totalCount int
	lv.bus.RunUI(func() { totalCount = len(lv.entries) })
	if totalCount != 2 {
		t.Fatalf("expected 2 non-bot entries with Hide Bots checked, got %d", totalCount)
	}

	// Uncheck Hide Bots and verify all 4 entries (including Nightbot and CustomSpammerBot) appear
	lv.hideBotsCheck.SetChecked(false)
	var allWithBotsCount int
	lv.bus.RunUI(func() { allWithBotsCount = len(lv.entries) })
	if allWithBotsCount != 4 {
		t.Fatalf("expected 4 entries with Hide Bots unchecked, got %d", allWithBotsCount)
	}

	// Re-check Hide Bots
	lv.hideBotsCheck.SetChecked(true)

	// Filter by Dropped in Queue
	lv.outcomeSel.SetSelected(outcomeLabelDroppedQ)
	var droppedCount int
	lv.bus.RunUI(func() { droppedCount = len(lv.entries) })
	if droppedCount != 1 {
		t.Fatalf("expected 1 entry for Dropped in Queue, got %d", droppedCount)
	}

	// Reset filters and verify both non-bot entries return and Hide Bots is restored to true
	lv.ResetFilters()
	var afterResetCount int
	lv.bus.RunUI(func() { afterResetCount = len(lv.entries) })
	if afterResetCount != 2 {
		t.Fatalf("expected 2 entries after ResetFilters(), got %d", afterResetCount)
	}

	// Filter by Platform: Twitch -> should return only Alice (1 entry)
	lv.platformSel.SetSelected("Twitch")
	var twitchCount int
	lv.bus.RunUI(func() { twitchCount = len(lv.entries) })
	if twitchCount != 1 {
		t.Fatalf("expected 1 entry for Platform=Twitch, got %d", twitchCount)
	}

	// Filter by Platform: YouTube -> should return only Bob (1 entry)
	lv.platformSel.SetSelected("YouTube")
	var ytCount int
	lv.bus.RunUI(func() { ytCount = len(lv.entries) })
	if ytCount != 1 {
		t.Fatalf("expected 1 entry for Platform=YouTube, got %d", ytCount)
	}

	// Filter by Platform: Kick -> should return 0 entries
	lv.platformSel.SetSelected("Kick")
	var kickCount int
	lv.bus.RunUI(func() { kickCount = len(lv.entries) })
	if kickCount != 0 {
		t.Fatalf("expected 0 entries for Platform=Kick, got %d", kickCount)
	}

	// Filter by Platform: All Platforms -> should return both Alice and Bob (2 entries)
	lv.platformSel.SetSelected(platformOptionAll)
	var allPlatCount int
	lv.bus.RunUI(func() { allPlatCount = len(lv.entries) })
	if allPlatCount != 2 {
		t.Fatalf("expected 2 entries for Platform=All Platforms, got %d", allPlatCount)
	}

	// Test retention update via dropdown
	lv.chatRetSel.SetSelected("90 Days")
	if sess.Config().Logging.ChatRetentionDays != 90 {
		t.Errorf("expected ChatRetentionDays to update to 90, got %d", sess.Config().Logging.ChatRetentionDays)
	}
	if lastStatus == "" {
		t.Error("expected status message after retention change")
	}
}

func TestLogsTableIconsAndHoverTooltips(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestLogsIcons")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	lv := NewLogsView(w, sess)
	defer lv.Close()
	w.SetContent(lv.Build())

	// Verify platform icons & tooltips
	for _, tc := range []struct {
		platform string
		wantSub  string
	}{
		{"twitch", "Twitch"},
		{"youtube", "YouTube"},
		{"tiktok", "TikTok"},
		{"kick", "Kick"},
	} {
		res, tip := platformIconAndTip(tc.platform)
		if res == nil {
			t.Errorf("expected non-nil resource for platform %s", tc.platform)
		}
		if !strings.Contains(tip, tc.wantSub) {
			t.Errorf("unexpected tooltip for %s: %q", tc.platform, tip)
		}
	}

	// Verify role icons (broadcaster, moderator, vip, subscriber, paid event)
	rolesEntry := eventlog.Entry{
		Roles:         []string{"broadcaster", "moderator", "vip", "subscriber"},
		IsPaidOrEvent: true,
		Kind:          "cheer",
		Amount:        500,
	}
	roleIcons := lv.userRoleIcons(rolesEntry)
	if len(roleIcons) != 5 {
		t.Fatalf("expected 5 role/event icons, got %d", len(roleIcons))
	}

	// Verify hover tooltip lifecycle on hoverIconWidget
	icon := lv.newHoverIcon(resSpokenYes, fyne.NewSize(20, 20), "Spoken: Yes (1.00x speed)", nil)
	icon.MouseIn(&desktop.MouseEvent{})
	if lv.hoverInfoLabel.Text != "Spoken: Yes (1.00x speed)" {
		t.Errorf("expected hoverInfoLabel to show tooltip on MouseIn, got %q", lv.hoverInfoLabel.Text)
	}
	if !lv.tooltipBubble.Visible() {
		t.Error("expected tooltipBubble to be visible on MouseIn")
	}

	icon.MouseOut()
	if lv.hoverInfoLabel.Text != logsIconLegendText {
		t.Errorf("expected hoverInfoLabel to restore legend on MouseOut, got %q", lv.hoverInfoLabel.Text)
	}
	if lv.tooltipBubble.Visible() {
		t.Error("expected tooltipBubble to hide on MouseOut")
	}

	// Verify that a very long message wraps vertically and never expands the table's MinSize width
	baseMinW := lv.listWidget.MinSize().Width
	longMsg := strings.Repeat("supercalifragilisticexpialidocious ", 30)
	row, _ := lv.buildLogRowWithRefAndStyle(0, eventlog.Entry{
		CreatedAt:     time.Now(),
		Platform:      "twitch",
		Channel:       "testchannel",
		UserName:      "chatter",
		DisplayName:   "Chatter",
		RawText:       longMsg,
		SpokenText:    "Chatter says " + longMsg,
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}, lv.effectiveLogStyle(), false)
	if row.MinSize().Width > 900 {
		t.Errorf("expected long message row MinSize().Width <= 900 (clamped), got %v", row.MinSize().Width)
	}
	_ = baseMinW

	// Verify inline emote tokenization and emoteMessageCell rendering
	cache := NewEmoteCache(t.TempDir(), nil)
	defer cache.Close()
	kappaURL := "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0"
	cache.Put(kappaURL, resPlatformTwitch)
	lv.SetEmoteCache(cache)

	tokens := tokenizeMessageWithEmotes("twitch", "Hello Kappa world!", []chat.EmoteSpan{
		{Start: 6, End: 11, ID: "25", Name: "Kappa"},
	})
	if len(tokens) != 3 || !tokens[1].isEmote || tokens[1].name != "Kappa" || tokens[1].imageURL != kappaURL {
		t.Fatalf("unexpected emote tokens: %+v", tokens)
	}

	emoteRow, _ := lv.buildLogRowWithRefAndStyle(1, eventlog.Entry{
		CreatedAt:     time.Now(),
		Platform:      "twitch",
		Channel:       "testchannel",
		UserName:      "emote_user",
		DisplayName:   "EmoteUser",
		RawText:       "Hello Kappa world!",
		Emotes:        []chat.EmoteSpan{{Start: 6, End: 11, ID: "25", Name: "Kappa"}},
		SpokenText:    "EmoteUser says Hello world!",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}, lv.effectiveLogStyle(), false)
	if emoteRow.MinSize().Width > 900 {
		t.Errorf("expected emote message row MinSize().Width <= 900, got %v", emoteRow.MinSize().Width)
	}
}

func TestLogsViewStreamSessionAndTotalsSummary(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestStreamSessionsAndTotals")

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "sessions_events.db")
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("failed to open sqlite backend: %v", err)
	}

	cfg := config.DefaultConfig()
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	startTime := time.Now().UTC().Truncate(time.Second).Add(-6 * time.Hour)
	streamSess, err := backend.StartSession(ctx, startTime, "twitch", "teststreamer")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	sid := streamSess.ID
	_ = backend.AddSessionPlatform(ctx, sid, "youtube", "teststreamer")

	// Event 1: in session 1 (Bits cheer with Recipient and UnitAmount)
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:            "sess-ev-1",
		SessionID:     sid,
		CreatedAt:     startTime.Add(15 * time.Minute),
		Platform:      "twitch",
		Channel:       "teststreamer",
		Kind:          "cheer",
		UserID:        "u1",
		UserName:      "bitsfan",
		DisplayName:   "BitsFan",
		Amount:        500,
		Count:         500,
		Currency:      "BITS",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	})

	// Event 2: in session 1 (YouTube Super Sticker with ItemName and UnitAmount)
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:            "sess-ev-2",
		SessionID:     sid,
		CreatedAt:     startTime.Add(30 * time.Minute),
		Platform:      "youtube",
		Channel:       "teststreamer",
		Kind:          string(chat.EventKindSuperSticker),
		UserID:        "u2",
		UserName:      "stickerfan",
		DisplayName:   "StickerFan",
		ItemName:      "Pear Cheering",
		UnitAmount:    5,
		Amount:        5,
		Currency:      "dollars",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	})

	// Event 3: in session 1 (Twitch Gift Sub with Recipient and SubTier)
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:            "sess-ev-3",
		SessionID:     sid,
		CreatedAt:     startTime.Add(45 * time.Minute),
		Platform:      "twitch",
		Channel:       "teststreamer",
		Kind:          string(chat.EventKindGiftSub),
		UserID:        "u3",
		UserName:      "gifter",
		DisplayName:   "Gifter",
		Recipient:     "lucky_viewer",
		SubTier:       "Tier 1",
		Count:         1,
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	})

	// Close session 1
	endTime := startTime.Add(2 * time.Hour)
	_ = backend.EndSession(ctx, sid, endTime)

	// Event 4: outside session 1 (SessionID = 0)
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:            "out-ev-1",
		SessionID:     0,
		CreatedAt:     endTime.Add(1 * time.Hour),
		Platform:      "tiktok",
		Channel:       "teststreamer",
		Kind:          string(chat.EventKindGift),
		UserID:        "u4",
		UserName:      "ttfan",
		DisplayName:   "TTFan",
		ItemName:      "Heart Me",
		UnitAmount:    1,
		Amount:        10,
		Count:         10,
		Currency:      "Diamonds",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	})

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetEventLogger(mgr)

	lv := NewLogsView(w, sess)
	defer lv.Close()
	_ = lv.Build()

	// 1. Initial All Sessions query: should return all 4 events
	lv.liveTailCheck.SetChecked(false)
	lv.RefreshQuery()
	var countAll int
	var totalBits float64
	lv.bus.RunUI(func() {
		countAll = len(lv.entries)
		totalBits = lv.summary.TotalBits
	})
	if countAll != 4 {
		t.Fatalf("expected 4 entries for All Sessions, got %d", countAll)
	}
	if totalBits != 500 {
		t.Errorf("expected 500 bits in All Sessions summary, got %v", totalBits)
	}

	// 2. Verify Stream Session dropdown options
	if len(lv.sessionSel.Options) < 2 {
		t.Fatalf("expected at least 2 session options ('All Sessions' + Session #1), got %v", lv.sessionSel.Options)
	}

	// 3. Select Session #1 via dropdown
	var sess1Label string
	for lbl, sID := range lv.sessionMap {
		if sID == sid {
			sess1Label = lbl
			break
		}
	}
	if sess1Label == "" {
		t.Fatalf("session #%d not found in sessionMap: %+v", sid, lv.sessionMap)
	}

	lv.sessionSel.SetSelected(sess1Label)
	var sessEntries int
	var sessSummary eventlog.QuerySummary
	lv.bus.RunUI(func() {
		sessEntries = len(lv.entries)
		sessSummary = lv.summary
	})
	if sessEntries != 3 {
		t.Fatalf("expected 3 entries filtered by Session #%d, got %d", sid, sessEntries)
	}
	if sessSummary.TotalBits != 500 || sessSummary.TotalGiftSubs != 1 {
		t.Errorf("unexpected session summary: %+v", sessSummary)
	}

	// 4. Verify summaryTotalsLabel rendering
	totalsText := lv.summaryTotalsLabel.Text
	if !strings.Contains(totalsText, "500 Bits") || !strings.Contains(totalsText, "1 Gift Sub") {
		t.Errorf("summaryTotalsLabel does not contain expected metrics: %q", totalsText)
	}

	// 5. Verify row tooltip contains ItemName, Recipient, and SubTier
	rolesEntry := eventlog.Entry{
		Kind:       string(chat.EventKindGiftSub),
		Recipient:  "lucky_viewer",
		SubTier:    "Tier 1",
		ItemName:   "Sub Gift",
		UnitAmount: 1,
	}
	row, _ := lv.buildLogRowWithRefAndStyle(0, rolesEntry, lv.effectiveLogStyle(), false)
	if row == nil {
		t.Fatal("expected non-nil row")
	}

	// 6. Test timestamp range query with HH:MM:SS
	fromTime := startTime.Add(20 * time.Minute) // 10:20:00 (excludes ev-1 at 10:15:00)
	toTime := startTime.Add(35 * time.Minute)   // 10:35:00 (includes ev-2 at 10:30:00, excludes ev-3 at 10:45:00)
	lv.setDateRange(&fromTime, &toTime)
	lv.RefreshQuery()
	var timeEntries int
	lv.bus.RunUI(func() { timeEntries = len(lv.entries) })
	if timeEntries != 1 {
		t.Fatalf("expected 1 entry in timestamp range 10:20:00–10:35:00, got %d", timeEntries)
	}

	// 7. Verify formatSummaryTotals helper
	testSummary := eventlog.QuerySummary{
		TotalBits:       1000,
		TotalDiamonds:   250,
		TotalJewels:     12,
		TotalSubs:       3,
		TotalGiftSubs:   1,
		TotalFollows:    10,
		TotalRaids:      2,
		SuperChatByCurr: map[string]float64{"USD": 50},
	}
	formatted := formatSummaryTotals(testSummary)
	for _, expectedToken := range []string{"1000 Bits", "250 Diamonds", "12 Jewels", "3 Subs", "1 Gift Sub", "10 Follows", "2 Raids", "50 USD"} {
		if !strings.Contains(formatted, expectedToken) {
			t.Errorf("formatSummaryTotals missing %q: %q", expectedToken, formatted)
		}
	}

	// 8. Verify debounced userSearchEntry and textSearchEntry filtering
	lv.ResetFilters()
	lv.liveTailCheck.SetChecked(false)

	lv.userSearchEntry.SetText("sticker")
	lv.textSearchEntry.SetText("Pear")
	time.Sleep(searchDebounceDuration + 100*time.Millisecond)

	var debouncedCount int
	var firstID string
	lv.bus.RunUI(func() {
		debouncedCount = len(lv.entries)
		if debouncedCount > 0 {
			firstID = lv.entries[0].ID
		}
	})
	if debouncedCount != 1 || firstID != "sess-ev-2" {
		t.Fatalf("expected debounced search to match sess-ev-2, got count=%d firstID=%q", debouncedCount, firstID)
	}
}

func TestLogsViewLiveTailSummaryTotalsUpdate(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestLiveTailSummaryTotals")

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "live_summary_events.db")
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("failed to open sqlite backend: %v", err)
	}

	cfg := config.DefaultConfig()
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	defer func() { _ = mgr.Close() }()

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetEventLogger(mgr)

	lv := NewLogsView(w, sess)
	defer lv.Close()
	_ = lv.Build()

	// Initial state: 0 events, summary banner should be empty
	if lv.summaryTotalsLabel.Text != "" {
		t.Errorf("expected empty initial summaryTotalsLabel, got %q", lv.summaryTotalsLabel.Text)
	}

	ctx := context.Background()

	// 1. Live stream alert arrives: Twitch Cheer
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:        "live-ev-cheer",
		CreatedAt: time.Now().UTC(),
		Platform:  "twitch",
		Kind:      string(chat.EventKindCheer),
		Amount:    250,
		UserName:  "cheerer",
		Spoken:    true,
		Outcome:   eventlog.OutcomeSpoken,
	})
	if err != nil {
		t.Fatalf("Append cheer: %v", err)
	}

	// 2. Live stream alert arrives: Twitch Sub
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:        "live-ev-sub",
		CreatedAt: time.Now().UTC(),
		Platform:  "twitch",
		Kind:      string(chat.EventKindSub),
		UserName:  "subscriber",
		Spoken:    true,
		Outcome:   eventlog.OutcomeSpoken,
	})
	if err != nil {
		t.Fatalf("Append sub: %v", err)
	}

	// 3. Live stream alert arrives: YouTube Superchat
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:        "live-ev-superchat",
		CreatedAt: time.Now().UTC(),
		Platform:  "youtube",
		Kind:      string(chat.EventKindSuperChat),
		Amount:    15,
		Currency:  "USD",
		UserName:  "ytfan",
		Spoken:    true,
		Outcome:   eventlog.OutcomeSpoken,
	})
	if err != nil {
		t.Fatalf("Append superchat: %v", err)
	}

	time.Sleep(150 * time.Millisecond)

	var sum eventlog.QuerySummary
	var count int
	lv.bus.RunUI(func() {
		sum = lv.summary.Clone()
		count = len(lv.entries)
	})

	if count != 3 {
		t.Fatalf("expected 3 entries in live tail, got %d", count)
	}
	if sum.TotalBits != 250 {
		t.Errorf("expected 250 bits in live summary, got %v", sum.TotalBits)
	}
	if sum.TotalSubs != 1 {
		t.Errorf("expected 1 sub in live summary, got %d", sum.TotalSubs)
	}
	if sum.SuperChatByCurr["USD"] != 15 {
		t.Errorf("expected 15 USD in live summary, got %v", sum.SuperChatByCurr["USD"])
	}

	totalsText := lv.summaryTotalsLabel.Text
	if !strings.Contains(totalsText, "250 Bits") || !strings.Contains(totalsText, "1 Sub") || !strings.Contains(totalsText, "15 USD") {
		t.Errorf("summaryTotalsLabel does not reflect live updates: %q", totalsText)
	}
	if !lv.summaryTotalsContainer.Visible() {
		t.Errorf("expected summaryTotalsContainer to be visible after alerts arrived")
	}

	// 4. Regular chat message arrives: should be added to entries but NOT increment alert counts
	err = mgr.Append(ctx, &eventlog.Entry{
		ID:        "live-ev-msg",
		CreatedAt: time.Now().UTC(),
		Platform:  "twitch",
		Kind:      string(chat.EventKindMessage),
		UserName:  "chatter",
		RawText:   "hello stream",
		Spoken:    true,
		Outcome:   eventlog.OutcomeSpoken,
	})
	if err != nil {
		t.Fatalf("Append message: %v", err)
	}

	time.Sleep(150 * time.Millisecond)

	var sumAfterMsg eventlog.QuerySummary
	var countAfterMsg int
	lv.bus.RunUI(func() {
		sumAfterMsg = lv.summary.Clone()
		countAfterMsg = len(lv.entries)
	})

	if countAfterMsg != 4 {
		t.Fatalf("expected 4 entries in live tail after message, got %d", countAfterMsg)
	}
	if sumAfterMsg.TotalBits != 250 || sumAfterMsg.TotalSubs != 1 || sumAfterMsg.SuperChatByCurr["USD"] != 15 {
		t.Errorf("regular chat message modified alert summary: %+v", sumAfterMsg)
	}

	// 5. Toggling Show Summary hides/shows summaryTotalsContainer
	lv.showSummaryCheck.SetChecked(false)
	if lv.summaryTotalsContainer.Visible() {
		t.Error("expected summaryTotalsContainer to hide when showSummaryCheck is unchecked")
	}
	lv.showSummaryCheck.SetChecked(true)
	if !lv.summaryTotalsContainer.Visible() {
		t.Error("expected summaryTotalsContainer to show when showSummaryCheck is re-checked")
	}
}

func TestLogsViewLatestSessionAutoSwitchAndThemeContrast(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestLatestSession")

	// Verify ObsidianTheme provides distinct input background, input border, and button colors vs card surface
	th := NewObsidianTheme()
	inputBg := th.Color("inputBackground", 0)
	inputBorder := th.Color("inputBorder", 0)
	btnBg := th.Color("button", 0)
	if inputBg == colorSlateSurface {
		t.Errorf("expected inputBackground (%v) to differ from colorSlateSurface (%v)", inputBg, colorSlateSurface)
	}
	if btnBg == colorSlateSurface {
		t.Errorf("expected button surface (%v) to differ from colorSlateSurface (%v)", btnBg, colorSlateSurface)
	}
	if inputBorder != colorInputBorder {
		t.Errorf("expected inputBorder (%v) to match colorInputBorder (%v)", inputBorder, colorInputBorder)
	}

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "latest_session_events.db")
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("failed to open sqlite backend: %v", err)
	}

	cfg := config.DefaultConfig()
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	t1 := time.Now().UTC().Truncate(time.Second).Add(-6 * time.Hour)
	s1, err := backend.StartSession(ctx, t1, "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession 1: %v", err)
	}
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:        "s1-ev1",
		SessionID: s1.ID,
		CreatedAt: t1.Add(1 * time.Minute),
		Platform:  "twitch",
		Kind:      "message",
		UserName:  "alice",
		RawText:   "In session 1",
		Outcome:   eventlog.OutcomeSpoken,
	})

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetEventLogger(mgr)

	lv := NewLogsView(w, sess)
	defer lv.Close()
	_ = lv.Build()

	// Select "Latest Session" -> should resolve to Session #1
	lv.sessionSel.SetSelected(sessionOptionLatest)
	time.Sleep(40 * time.Millisecond)
	var c1 int
	var firstS1 string
	lv.bus.RunUI(func() {
		c1 = len(lv.entries)
		if c1 > 0 {
			firstS1 = lv.entries[0].ID
		}
	})
	if c1 != 1 || firstS1 != "s1-ev1" {
		t.Fatalf("expected Latest Session to resolve to s1-ev1, got count=%d", c1)
	}

	// Start Session #2 and append an event in Session #2 -> Latest Session should auto-switch to Session #2
	t2 := t1.Add(2 * time.Hour)
	s2, err := backend.StartSession(ctx, t2, "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession 2: %v", err)
	}
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:        "s2-ev1",
		SessionID: s2.ID,
		CreatedAt: t2.Add(1 * time.Minute),
		Platform:  "twitch",
		Kind:      "message",
		UserName:  "bob",
		RawText:   "In session 2",
		Outcome:   eventlog.OutcomeSpoken,
	})

	time.Sleep(50 * time.Millisecond)

	var c2 int
	var firstID string
	lv.bus.RunUI(func() {
		c2 = len(lv.entries)
		if c2 > 0 {
			firstID = lv.entries[0].ID
		}
	})
	if c2 != 1 || firstID != "s2-ev1" {
		t.Fatalf("expected Latest Session to automatically switch to Session #2 (s2-ev1), got count=%d firstID=%q", c2, firstID)
	}

	// Create Session #3 with an event, then select multiple sessions (Session #1 + Session #2)
	t3 := t2.Add(2 * time.Hour)
	s3, err := backend.StartSession(ctx, t3, "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession 3: %v", err)
	}
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:        "s3-ev1",
		SessionID: s3.ID,
		CreatedAt: t3.Add(1 * time.Minute),
		Platform:  "twitch",
		Kind:      "message",
		UserName:  "charlie",
		RawText:   "In session 3",
		Outcome:   eventlog.OutcomeSpoken,
	})

	lv.SetSelectedSessions([]int64{s1.ID, s2.ID})
	var cMulti int
	lv.bus.RunUI(func() { cMulti = len(lv.entries) })
	if cMulti != 2 {
		t.Fatalf("expected 2 entries when filtering by multiple sessions [s1, s2], got %d", cMulti)
	}
	if lv.multiSessionBtn.Text != "Multi (2)" {
		t.Errorf("expected multiSessionBtn label 'Multi (2)', got %q", lv.multiSessionBtn.Text)
	}
}

func TestLiveLogPresetsAndZeroChromePopOutWindow(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestLiveLogPopOut")

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "popout_events.db")
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("failed to open sqlite backend: %v", err)
	}

	cfg := config.DefaultConfig()
	if len(cfg.Logging.LiveLogs) != 2 || cfg.Logging.LiveLogs[0].Name != "Latest Session" || cfg.Logging.LiveLogs[1].Name != "All Events" {
		t.Fatalf("expected 2 default LiveLogPresets ('Latest Session' and 'All Events'), got %+v", cfg.Logging.LiveLogs)
	}

	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	defer func() { _ = mgr.Close() }()

	ctx := context.Background()
	t1 := time.Now().UTC().Truncate(time.Second).Add(-6 * time.Hour)
	s1, err := backend.StartSession(ctx, t1, "twitch", "streamer")
	if err != nil {
		t.Fatalf("StartSession 1: %v", err)
	}
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:        "pop-s1-ev1",
		SessionID: s1.ID,
		CreatedAt: t1.Add(1 * time.Minute),
		Platform:  "twitch",
		Kind:      "message",
		UserName:  "alice",
		RawText:   "Hello in s1",
		Outcome:   eventlog.OutcomeSpoken,
	})

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetEventLogger(mgr)

	lv := NewLogsView(w, sess)
	defer lv.Close()
	_ = lv.Build()
	time.Sleep(40 * time.Millisecond)

	if len(lv.liveLogsCardsBox.Objects) != 2 {
		t.Fatalf("expected 2 Live Log cards rendered initially, got %d", len(lv.liveLogsCardsBox.Objects))
	}

	// Open the default "Latest Session" card as a pop-out window
	latestPreset := cfg.Logging.LiveLogs[0]
	popWin := lv.OpenLiveLogWindow(latestPreset)
	if popWin == nil {
		t.Fatal("expected non-nil pop-out fyne.Window")
	}
	if popWin.Title() != "TownCrier — Latest Session" {
		t.Errorf("expected pop-out title 'TownCrier — Latest Session', got %q", popWin.Title())
	}

	var openLW *liveLogWindow
	lv.bus.RunUI(func() { openLW = lv.openLiveWindows[latestPreset.ID] })
	if openLW == nil || openLW.view == nil {
		t.Fatal("expected openLiveWindows to track active liveLogWindow")
	}

	var popCount1 int
	openLW.view.bus.RunUI(func() { popCount1 = len(openLW.view.entries) })
	if popCount1 != 1 {
		t.Fatalf("expected 1 entry in pop-out Latest Session window initially, got %d", popCount1)
	}

	// Start Session #2 and append a YouTube event -> pop-out Latest Session window should auto-switch to Session #2
	t2 := t1.Add(1 * time.Hour)
	s2, err := backend.StartSession(ctx, t2, "youtube", "streamer")
	if err != nil {
		t.Fatalf("StartSession 2: %v", err)
	}
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:        "pop-s2-ev1",
		SessionID: s2.ID,
		CreatedAt: t2.Add(1 * time.Minute),
		Platform:  "youtube",
		Kind:      "message",
		UserName:  "bob",
		RawText:   "Hello in s2",
		Outcome:   eventlog.OutcomeSpoken,
	})

	time.Sleep(150 * time.Millisecond)

	var popCount2 int
	var popFirstID string
	openLW.view.bus.RunUI(func() {
		popCount2 = len(openLW.view.entries)
		if popCount2 > 0 {
			popFirstID = openLW.view.entries[0].ID
		}
	})
	if popCount2 != 1 || popFirstID != "pop-s2-ev1" {
		t.Fatalf("expected pop-out Latest Session window to auto-switch to pop-s2-ev1, got count=%d firstID=%q", popCount2, popFirstID)
	}

	// Add a new custom Live Log card and verify card count increases to 3, then delete it
	customPreset := config.LiveLogPreset{
		ID:          "custom-twitch-only",
		Name:        "Twitch Chat",
		SessionMode: "all",
		HideBots:    true,
		ShowSummary: false,
		Platform:    "Twitch",
	}
	lv.saveLiveLogPreset(customPreset)
	if len(lv.liveLogsCardsBox.Objects) != 3 {
		t.Fatalf("expected 3 Live Log cards after adding custom preset, got %d", len(lv.liveLogsCardsBox.Objects))
	}

	lv.deleteLiveLogPreset(customPreset.ID)
	if len(lv.liveLogsCardsBox.Objects) != 2 {
		t.Fatalf("expected 2 Live Log cards after deleting custom preset, got %d", len(lv.liveLogsCardsBox.Objects))
	}
}

func TestLogsViewChatPanelScaling(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Chat Scale Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	tmpDB := filepath.Join(t.TempDir(), "scale.db")
	backend, err := eventlog.NewSQLiteBackend(tmpDB)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	_ = mgr.Append(ctx, &eventlog.Entry{
		ID:        "scale-ev-1",
		CreatedAt: now,
		Platform:  "twitch",
		Kind:      "message",
		UserName:  "chatter",
		Roles:     []string{"subscriber"},
		RawText:   "TestingKappa scale",
		Emotes: []chat.EmoteSpan{
			{Start: 7, End: 12, ID: "25", Name: "Kappa"},
		},
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	})

	cache := NewEmoteCache(t.TempDir(), nil)
	defer cache.Close()
	cache.Put("https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0", resPlatformTwitch)
	lv := NewLogsView(w, sess)
	lv.liveRenderCoalesce = 200 * time.Millisecond
	lv.SetEmoteCache(cache)
	defer lv.Close()
	w.SetContent(lv.Build())
	w.Resize(fyne.NewSize(960, 640))
	time.Sleep(40 * time.Millisecond)

	if lv.effectiveChatScalePct() != 100 {
		t.Fatalf("expected initial effective chat scale 100%%, got %d%%", lv.effectiveChatScalePct())
	}

	// Open two pop-out windows: one inheriting default (ChatScale: 0), one overriding at 175%
	inheritPreset := cfg.Logging.LiveLogs[0]
	inheritPreset.ChatScale = 0
	overridePreset := cfg.Logging.LiveLogs[1]
	overridePreset.ChatScale = 175
	lv.saveLiveLogPreset(overridePreset)

	_ = lv.OpenLiveLogWindow(inheritPreset)
	_ = lv.OpenLiveLogWindow(overridePreset)

	var inheritWin, overrideWin *liveLogWindow
	lv.bus.RunUI(func() {
		inheritWin = lv.openLiveWindows[inheritPreset.ID]
		overrideWin = lv.openLiveWindows[overridePreset.ID]
	})

	if inheritWin == nil || overrideWin == nil {
		t.Fatal("expected both pop-out windows to be open")
	}
	if inheritWin.view.effectiveChatScalePct() != 100 {
		t.Errorf("expected inherit pop-out scale 100%%, got %d%%", inheritWin.view.effectiveChatScalePct())
	}
	if overrideWin.view.effectiveChatScalePct() != 175 {
		t.Errorf("expected override pop-out scale 175%%, got %d%%", overrideWin.view.effectiveChatScalePct())
	}

	// Change Default Chat Panel Scale in Settings to 150%
	lv.chatScaleSel.SetSelected("150%")
	if sess.Config().Logging.ChatScale != 150 {
		t.Errorf("expected persisted Logging.ChatScale 150, got %d", sess.Config().Logging.ChatScale)
	}
	if lv.effectiveChatScalePct() != 150 {
		t.Errorf("expected main LogsView scale 150%%, got %d%%", lv.effectiveChatScalePct())
	}
	if inheritWin.view.effectiveChatScalePct() != 150 {
		t.Errorf("expected inherited pop-out window scale to update to 150%%, got %d%%", inheritWin.view.effectiveChatScalePct())
	}
	if overrideWin.view.effectiveChatScalePct() != 175 {
		t.Errorf("expected overridden pop-out window scale to remain 175%%, got %d%%", overrideWin.view.effectiveChatScalePct())
	}

	// Select Custom... and enter a custom percentage (135%), plus test clamping (400 -> 300)
	lv.chatScaleSel.SetSelected(ChatScaleLabelCustom)
	if !lv.chatScaleCustomBox.Visible() {
		t.Error("expected custom scale input box to become visible when Custom... is selected")
	}
	lv.chatScaleCustomEntry.SetText("135")
	if sess.Config().Logging.ChatScale != 135 {
		t.Errorf("expected custom Logging.ChatScale 135, got %d", sess.Config().Logging.ChatScale)
	}
	lv.chatScaleCustomEntry.OnSubmitted("400")
	if sess.Config().Logging.ChatScale != 300 {
		t.Errorf("expected clamped Logging.ChatScale 300, got %d", sess.Config().Logging.ChatScale)
	}
	if lv.chatScaleCustomEntry.Text != "300" {
		t.Errorf("expected custom entry text clamped to '300', got %q", lv.chatScaleCustomEntry.Text)
	}

	// Verify live preview on an open pop-out window and reset on cancel
	previewDraft := overridePreset
	previewDraft.ChatScale = 200
	lv.previewLiveLogPreset(previewDraft)
	if overrideWin.view.effectiveChatScalePct() != 200 {
		t.Errorf("expected live preview to update open pop-out window to 200%%, got %d%%", overrideWin.view.effectiveChatScalePct())
	}
	// Resetting back to originalPreset (simulating Cancel) restores 175%
	lv.previewLiveLogPreset(overridePreset)
	if overrideWin.view.effectiveChatScalePct() != 175 {
		t.Errorf("expected cancel reset to restore open pop-out window to 175%%, got %d%%", overrideWin.view.effectiveChatScalePct())
	}

	// Verify disabling Event Logging disables the Chat Scale controls while preserving config
	lv.SyncLoggingState(false)
	if !lv.chatScaleSel.Disabled() || !lv.chatScaleCustomEntry.Disabled() {
		t.Error("expected chat scale controls to be disabled when logging is disabled")
	}
	if sess.Config().Logging.ChatScale != 300 {
		t.Errorf("expected Logging.ChatScale 300 to be preserved when disabled, got %d", sess.Config().Logging.ChatScale)
	}
}

func TestLogsViewModerationAndHeldQueueFIFO(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Moderation & Held Queue Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	tmpDB := filepath.Join(t.TempDir(), "mod_test.db")
	backend, err := eventlog.NewSQLiteBackend(tmpDB)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	sess.SetEventLogger(mgr)

	var lastStatus string
	lv := NewLogsView(w, sess)
	lv.SetStatusHandler(func(msg string) {
		lastStatus = msg
	})
	defer lv.Close()
	w.SetContent(lv.Build())
	w.Resize(fyne.NewSize(960, 640))

	// 1. Initially 0 held messages -> heldQueueContainer is hidden
	if lv.heldQueueContainer.Visible() {
		t.Fatal("expected heldQueueContainer to be hidden when 0 messages are held")
	}

	// 2. Verify filterStatusIconAndTip returns resFilterHeld for OutcomeHeldForReview
	res, tip := filterStatusIconAndTip(eventlog.Entry{
		Outcome:       eventlog.OutcomeHeldForReview,
		OutcomeDetail: "AutoMod: Aggression (Level 2)",
	})
	if res != resFilterHeld || !strings.Contains(tip, "Held for Review") {
		t.Errorf("expected resFilterHeld and Held for Review tooltip, got res=%v tip=%q", res, tip)
	}

	// 3. Simulate two inbound AutoMod held messages in sequence -> verify FIFO ordering (oldest at top, newest at bottom)
	now := time.Now().UTC()
	sess.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-msg-1",
		UserID:    "u901",
		UserLogin: "first_troll",
		UserName:  "FirstTroll",
		Channel:   "streamer",
		Text:      "First held message (oldest)",
		Reason:    "AutoMod: Aggression (Level 2)",
		Status:    "PENDING",
		HeldAt:    now.Add(-20 * time.Second),
	})
	sess.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "hold-msg-2",
		UserID:    "u902",
		UserLogin: "second_troll",
		UserName:  "SecondTroll",
		Channel:   "streamer",
		Text:      "Second held message (newest)",
		Reason:    "Blocked Term",
		Status:    "PENDING",
		HeldAt:    now.Add(-5 * time.Second),
	})
	time.Sleep(150 * time.Millisecond)

	held := sess.HeldMessages()
	if len(held) != 2 || held[0].MessageID != "hold-msg-1" || held[1].MessageID != "hold-msg-2" {
		t.Fatalf("expected strict FIFO order [hold-msg-1, hold-msg-2], got %+v", held)
	}
	if !lv.heldQueueContainer.Visible() {
		t.Error("expected heldQueueContainer to become visible when messages are held")
	}
	if len(lv.heldQueueItemsBox.Objects) != 2 {
		t.Fatalf("expected 2 rendered rows in heldQueueItemsBox, got %d", len(lv.heldQueueItemsBox.Objects))
	}
	if !strings.Contains(lv.heldQueueHeaderLbl.Text, "HELD FOR REVIEW (2)") {
		t.Errorf("unexpected heldQueueHeaderLbl text: %q", lv.heldQueueHeaderLbl.Text)
	}

	// 4. Test Collapse / Expand toggle on Held-for-Review banner
	lv.heldQueueToggleBtn.OnTapped()
	if lv.heldQueueItemsBox.Visible() {
		t.Error("expected heldQueueItemsBox to hide when collapsed")
	}
	lv.heldQueueToggleBtn.OnTapped()
	if !lv.heldQueueItemsBox.Visible() {
		t.Error("expected heldQueueItemsBox to show when expanded")
	}

	// 5. Resolve first held message ("ALLOW") and second held message ("DENY") -> banner auto-hides when 0 remain
	if err := sess.ResolveHeldMessage(context.Background(), "hold-msg-1", "ALLOW"); err != nil {
		t.Fatalf("ResolveHeldMessage ALLOW: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if len(sess.HeldMessages()) != 1 || sess.HeldMessages()[0].MessageID != "hold-msg-2" {
		t.Fatalf("expected only hold-msg-2 remaining after resolving hold-msg-1, got %+v", sess.HeldMessages())
	}

	if err := sess.ResolveHeldMessage(context.Background(), "hold-msg-2", "DENY"); err != nil {
		t.Fatalf("ResolveHeldMessage DENY: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	lv.renderHeldQueue()
	if lv.heldQueueContainer.Visible() {
		t.Error("expected heldQueueContainer to auto-hide once all held messages are resolved")
	}

	// 6. Test Local TTS Mute toggle across platforms (e.g. YouTube & Twitch)
	ytEntry := eventlog.Entry{
		ID:          "yt-msg-1",
		Platform:    "youtube",
		UserID:      "uc_yt_123",
		UserName:    "noisy_chatter",
		DisplayName: "NoisyChatter",
		Kind:        "message",
		RawText:     "Spamming TTS",
	}
	lv.toggleMuteUserTTS(ytEntry)
	if !sess.IsUserLocallyMutedTTS("youtube", "uc_yt_123", "noisy_chatter") {
		t.Error("expected noisy_chatter to be muted in local TTS after first toggle")
	}
	if !strings.Contains(lastStatus, "Muted @noisy_chatter") {
		t.Errorf("unexpected status after mute: %q", lastStatus)
	}

	lv.toggleMuteUserTTS(ytEntry)
	if sess.IsUserLocallyMutedTTS("youtube", "uc_yt_123", "noisy_chatter") {
		t.Error("expected noisy_chatter to be unmuted in local TTS after second toggle")
	}
	if !strings.Contains(lastStatus, "Unmuted @noisy_chatter") {
		t.Errorf("unexpected status after unmute: %q", lastStatus)
	}

	// 7. Verify platform moderation capability checks, per-user recent chat history, and Chatter Moderation modal lifecycle.
	if ok, msg := lv.canModeratePlatform("tiktok"); ok || !strings.Contains(msg, "TikTok") {
		t.Errorf("expected TikTok moderation unavailable, got ok=%v msg=%q", ok, msg)
	}
	if ok, msg := lv.canModeratePlatform("youtube"); ok || !strings.Contains(msg, "YouTube") {
		t.Errorf("expected unauthenticated YouTube moderation unavailable, got ok=%v msg=%q", ok, msg)
	}

	_ = sess.YouTubeOAuth().SaveToken(&youtube.TokenData{
		AccessToken:  "yt-tok",
		RefreshToken: "yt-ref",
	})
	if ok, msg := lv.canModeratePlatform("youtube"); !ok || msg != "" {
		t.Errorf("expected authenticated YouTube moderation enabled, got ok=%v msg=%q", ok, msg)
	}

	// Verify newest-first history aggregation merges in-memory feed entries for matching chatter.
	lv.PushInMemoryEntry(eventlog.Entry{
		ID:          "yt-msg-older",
		CreatedAt:   time.Now().Add(-2 * time.Minute),
		Platform:    "youtube",
		UserID:      "uc_yt_123",
		UserName:    "noisy_chatter",
		DisplayName: "NoisyChatter",
		Kind:        "chat",
		RawText:     "Earlier message",
	})
	hist := lv.loadRecentUserEntries(ytEntry, 15)
	if len(hist) < 2 {
		t.Fatalf("expected at least 2 recent entries for noisy_chatter, got %d", len(hist))
	}

	// Open Chatter Moderation modal in a compact 860x514 window and verify sizing + clean dismissal.
	w.Resize(fyne.NewSize(860, 514))
	dlg := lv.openUserModerationModal(ytEntry)
	if dlg == nil {
		t.Fatal("expected non-nil Chatter Moderation dialog")
	}
	if modDlg, ok := dlg.(*modalPopUpDialog); !ok || modDlg.popup == nil {
		t.Fatalf("expected *modalPopUpDialog, got %T", dlg)
	} else {
		popSz := modDlg.popup.Size()
		if popSz.Width > 860-36+1 || popSz.Height > 514-36+1 {
			t.Errorf("expected modal popup to fit inside 860x514 with margin, got %v", popSz)
		}
		if modDlg.popup.MinSize().Height > popSz.Height+1 {
			t.Errorf("expected modal MinSize().Height (%v) <= popup Height (%v)", modDlg.popup.MinSize().Height, popSz.Height)
		}
	}
	dlg.Hide()
}

func TestLogsViewCoalescedLiveRenderAndTabDeferral(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Coalesce & Tab Deferral Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	sess.SetEventLogger(mgr)

	cache := NewEmoteCache(t.TempDir(), nil)
	defer cache.Close()
	cache.Put("https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0", resPlatformTwitch)
	lv := NewLogsView(w, sess)
	lv.liveRenderCoalesce = 200 * time.Millisecond
	lv.SetEmoteCache(cache)
	defer lv.Close()
	w.SetContent(lv.Build())

	// 1. Mark Logs tab inactive (e.g. user is on Dashboard tab)
	lv.SetTabActive(false)
	var rendersBeforeHiddenBurst uint64
	lv.bus.RunUI(func() { rendersBeforeHiddenBurst = lv.renderCount })

	ctx := context.Background()
	now := time.Now().UTC()
	for i := range 15 {
		_ = mgr.Append(ctx, &eventlog.Entry{
			ID:            filepath.Join("hidden", string(rune('a'+i))),
			CreatedAt:     now.Add(time.Duration(i) * time.Millisecond),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "viewer",
			RawText:       "message while logs tab is hidden",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		})
	}
	time.Sleep(80 * time.Millisecond)

	var rendersAfterHiddenBurst uint64
	var entriesCount int
	var isDirty bool
	lv.bus.RunUI(func() {
		rendersAfterHiddenBurst = lv.renderCount
		entriesCount = len(lv.entries)
		isDirty = lv.renderDirty
	})

	if entriesCount != 15 {
		t.Fatalf("expected 15 entries buffered while hidden, got %d", entriesCount)
	}
	if rendersAfterHiddenBurst != rendersBeforeHiddenBurst {
		t.Fatalf("expected 0 UI renders while tab is hidden, got %d (before=%d, after=%d)",
			rendersAfterHiddenBurst-rendersBeforeHiddenBurst, rendersBeforeHiddenBurst, rendersAfterHiddenBurst)
	}
	if !isDirty {
		t.Fatal("expected renderDirty=true after hidden live-tail updates")
	}

	// 2. Activate Logs tab -> should trigger a single catch-up render
	lv.SetTabActive(true)
	var rendersAfterActivate uint64
	lv.bus.RunUI(func() { rendersAfterActivate = lv.renderCount })
	if rendersAfterActivate != rendersBeforeHiddenBurst+1 {
		t.Fatalf("expected exactly 1 catch-up render when activating dirty tab, got %d", rendersAfterActivate-rendersBeforeHiddenBurst)
	}

	// 3. Burst 20 events while tab is active -> should coalesce into at most 2 renders (leading + trailing)
	for i := range 20 {
		_ = mgr.Append(ctx, &eventlog.Entry{
			ID:            filepath.Join("active", string(rune('a'+i))),
			CreatedAt:     now.Add(time.Duration(100+i) * time.Millisecond),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "viewer",
			RawText:       "burst message while logs tab is active",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		})
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var done bool
		lv.bus.RunUI(func() {
			done = lv.renderCount > rendersAfterActivate && !lv.renderDirty && !lv.tasks.HasPendingKey("logs.render")
		})
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var rendersAfterActiveBurst uint64
	lv.bus.RunUI(func() { rendersAfterActiveBurst = lv.renderCount })

	deltaRenders := rendersAfterActiveBurst - rendersAfterActivate
	if deltaRenders < 1 || deltaRenders >= 10 {
		t.Fatalf("expected 20 rapid live updates to coalesce into <10 renders, got %d renders", deltaRenders)
	}
}

func TestLogsViewTranslationToggle(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Translation Toggle Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	sess.SetEventLogger(mgr)

	lv := NewLogsView(w, sess)
	defer lv.Close()
	w.SetContent(lv.Build())

	entry := eventlog.Entry{
		ID:             "trans-row-1",
		CreatedAt:      time.Now().UTC(),
		Platform:       "twitch",
		Channel:        "mrpoundsign",
		Kind:           "message",
		UserID:         "u-es",
		UserName:       "carlos",
		DisplayName:    "Carlos",
		RawText:        "Hola amigos, este directo está increíble hoy!",
		TranslatedText: "Hello friends, this stream is incredible today!",
		SourceLang:     "es",
		SpokenText:     "Carlos says: Hello friends, this stream is incredible today!",
		PassedFilters:  true,
		Spoken:         true,
		Outcome:        eventlog.OutcomeSpoken,
	}
	if err := mgr.Append(context.Background(), &entry); err != nil {
		t.Fatalf("Append: %v", err)
	}
	lv.RefreshQuery()

	if lv.IsShowingOriginalText("trans-row-1") {
		t.Fatal("expected translated log row to default to showing translated text")
	}

	// Toggle to original text
	lv.ToggleEntryTranslationView("trans-row-1", entry)
	if !lv.IsShowingOriginalText("trans-row-1") {
		t.Fatal("expected IsShowingOriginalText to be true after first toggle")
	}

	// Toggle back to translated text
	lv.ToggleEntryTranslationView("trans-row-1", entry)
	if lv.IsShowingOriginalText("trans-row-1") {
		t.Fatal("expected IsShowingOriginalText to be false after second toggle")
	}
}

func TestLogsViewZeroChromeChunkedLoadMore(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("ZeroChrome Load More Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	baseTime := time.Now().UTC().Add(-5 * time.Hour)
	for i := range 250 {
		if err := mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("chunk-ev-%03d", i),
			CreatedAt:     baseTime.Add(time.Duration(i) * time.Second),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "chatter",
			DisplayName:   "Chatter",
			RawText:       fmt.Sprintf("Message number %d", i),
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	lv := NewLogsView(w, sess)
	defer lv.Close()
	allPreset := config.LiveLogPreset{
		ID:          "all-events-test",
		Name:        "All Events",
		SessionMode: "all",
		HideBots:    true,
		ShowSummary: true,
	}
	content := lv.buildZeroChrome(allPreset)
	w.SetContent(content)
	w.Resize(fyne.NewSize(860, 514))

	// Initial chunk = 100 rows
	var initLen, total int
	lv.bus.RunUI(func() {
		initLen = len(lv.entries)
		total = lv.totalCount
	})
	if initLen != liveLogChunkSize {
		t.Fatalf("expected initial chunk of %d rows, got %d", liveLogChunkSize, initLen)
	}
	if total != 250 {
		t.Fatalf("expected totalCount=250, got %d", total)
	}

	// Scroll near the bottom -> triggers loadMoreOlderEntriesAsync to 200 rows
	scrollH := lv.listWidget.ViewportHeight()
	contentH := lv.listWidget.ContentHeight()
	lv.listScroll.OnScrolled(fyne.NewPos(0, max(contentH-scrollH-10, 50)))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var cur int
		var loading bool
		lv.bus.RunUI(func() {
			cur = len(lv.entries)
			loading = lv.loadingMore
		})
		if cur == 200 && !loading {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var afterChunk2 int
	lv.bus.RunUI(func() { afterChunk2 = len(lv.entries) })
	if afterChunk2 != 200 {
		t.Fatalf("expected 200 rows after second chunk, got %d", afterChunk2)
	}

	// Live-tail append while older chunks are loaded must NOT trim back to maxLiveTailRows (150)
	if err := mgr.Append(ctx, &eventlog.Entry{
		ID:            "chunk-ev-live-251",
		CreatedAt:     baseTime.Add(500 * time.Second),
		Platform:      "twitch",
		Kind:          "message",
		UserName:      "chatter",
		DisplayName:   "Chatter",
		RawText:       "New live event",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append live: %v", err)
	}
	time.Sleep(80 * time.Millisecond)

	var afterLive int
	lv.bus.RunUI(func() { afterLive = len(lv.entries) })
	if afterLive != 201 {
		t.Fatalf("expected 201 rows preserved after live append (not trimmed to 150), got %d", afterLive)
	}

	// Load final chunk -> all 251 rows
	lv.loadMoreOlderEntriesAsync()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var cur int
		var loading bool
		lv.bus.RunUI(func() {
			cur = len(lv.entries)
			loading = lv.loadingMore
		})
		if cur == 251 && !loading {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var finalLen int
	lv.bus.RunUI(func() { finalLen = len(lv.entries) })
	if finalLen != 251 {
		t.Fatalf("expected 251 total rows after final chunk, got %d", finalLen)
	}
}

func TestLogsViewSearchHistoryPageSizeAndIndicator(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Pagination Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	baseTime := time.Now().UTC().Add(-2 * time.Hour)
	for i := range 130 {
		if err := mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("pg-ev-%03d", i),
			CreatedAt:     baseTime.Add(time.Duration(i) * time.Second),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "viewer",
			RawText:       fmt.Sprintf("Row %d", i),
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	lv := NewLogsView(w, sess)
	defer lv.Close()
	w.SetContent(lv.Build())

	if lv.pageInfoLabel.Text != "Page 1 of 3" {
		t.Fatalf("expected 'Page 1 of 3' at 50/page, got %q", lv.pageInfoLabel.Text)
	}
	if lv.summaryLabel.Text != "Showing 1–50 of 130 matching events" {
		t.Fatalf("unexpected summaryLabel: %q", lv.summaryLabel.Text)
	}

	lv.nextPageBtn.OnTapped()
	if lv.pageInfoLabel.Text != "Page 2 of 3" {
		t.Fatalf("expected 'Page 2 of 3' after Next, got %q", lv.pageInfoLabel.Text)
	}
	if lv.summaryLabel.Text != "Showing 51–100 of 130 matching events" {
		t.Fatalf("unexpected summaryLabel on page 2: %q", lv.summaryLabel.Text)
	}

	lv.pageSizeSel.SetSelected("100 / page")
	if lv.pageInfoLabel.Text != "Page 1 of 2" {
		t.Fatalf("expected 'Page 1 of 2' at 100/page, got %q", lv.pageInfoLabel.Text)
	}
	if lv.summaryLabel.Text != "Showing 1–100 of 130 matching events" {
		t.Fatalf("unexpected summaryLabel at 100/page: %q", lv.summaryLabel.Text)
	}

	lv.pageSizeSel.SetSelected("250 / page")
	if lv.pageInfoLabel.Text != "Page 1 of 1" {
		t.Fatalf("expected 'Page 1 of 1' at 250/page, got %q", lv.pageInfoLabel.Text)
	}
	if lv.nextPageBtn.Visible() || lv.prevPageBtn.Visible() {
		t.Fatalf("expected Prev/Next buttons hidden when all 130 rows fit on single 250/page")
	}
}

func TestLogsViewSummaryBannerScopeLabel(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Banner Scope Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	lv.zeroChrome = true
	lv.initSummaryTotalsBanner()

	collectText := func(objs []fyne.CanvasObject) string {
		var sb strings.Builder
		var walk func(o fyne.CanvasObject)
		walk = func(o fyne.CanvasObject) {
			if o == nil {
				return
			}
			switch x := o.(type) {
			case *canvas.Text:
				sb.WriteString(x.Text)
				sb.WriteByte(' ')
			case *fyne.Container:
				for _, child := range x.Objects {
					walk(child)
				}
			}
		}
		for _, o := range objs {
			walk(o)
		}
		return sb.String()
	}

	summary := eventlog.QuerySummary{TotalBits: 500, TotalSubs: 2}

	lv.selectedSessionID = sessionIDAll
	allText := collectText(lv.buildSummaryTotalsObjects(summary))
	if !strings.Contains(allText, "All Sessions:") {
		t.Errorf("expected 'All Sessions:' in zeroChrome banner when selectedSessionID=sessionIDAll, got %q", allText)
	}
	if strings.Contains(allText, "This Session:") {
		t.Errorf("did not expect 'This Session:' when selectedSessionID=sessionIDAll, got %q", allText)
	}

	lv.selectedSessionID = sessionIDLatest
	latestText := collectText(lv.buildSummaryTotalsObjects(summary))
	if !strings.Contains(latestText, "This Session:") {
		t.Errorf("expected 'This Session:' in zeroChrome banner when selectedSessionID=sessionIDLatest, got %q", latestText)
	}
}

func TestLogsViewScaledRowWidgets(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Scaled Row Test")
	defer w.Close()

	lv := NewLogsView(w, nil)
	lv.presetChatScale = 200
	defer lv.Close()

	entry := eventlog.Entry{
		ID:             "scaled-row-1",
		CreatedAt:      time.Now(),
		Platform:       "twitch",
		Kind:           "cheer",
		UserName:       "big_supporter",
		DisplayName:    "BigSupporter",
		Roles:          []string{"subscriber"},
		RawText:        "Hola chat!",
		TranslatedText: "Hello chat!",
		SourceLang:     "es",
		PassedFilters:  true,
		Spoken:         true,
		Outcome:        eventlog.OutcomeQueued,
	}

	_, cached := lv.buildLogRowWithRefAndStyle(0, entry, lv.effectiveLogStyle(), false)
	if cached == nil || cached.rowCols == nil || len(cached.rowCols.Objects) < 5 {
		t.Fatal("expected 5 columns in cached row")
	}

	// [0] Time cell should render directly via hoverCellLabel at 2.0x -> TextSize 26 (no ThemeOverride wrapper)
	var timeLbl *hoverCellLabel
	if padBox, ok := cached.rowCols.Objects[0].(*fyne.Container); ok && len(padBox.Objects) > 0 {
		timeLbl, _ = padBox.Objects[0].(*hoverCellLabel)
	}
	if timeLbl == nil {
		t.Fatalf("expected time cell to contain *hoverCellLabel directly without ThemeOverride, got %T", cached.rowCols.Objects[0])
	}
	if got := timeLbl.effectiveTextSize(); got != 26 {
		t.Errorf("expected 200%% timestamp text size 26, got %v", got)
	}

	// [2] User cell should render directly via hoverCellLabel at 2.0x (no ThemeOverride wrapper)
	var userLbl *hoverCellLabel
	if userBox, ok := cached.rowCols.Objects[2].(*fyne.Container); ok && len(userBox.Objects) > 0 {
		userLbl, _ = userBox.Objects[0].(*hoverCellLabel)
	}
	if userLbl == nil {
		t.Fatalf("expected user cell to contain *hoverCellLabel directly without ThemeOverride, got %T", cached.rowCols.Objects[2])
	}
	wantUserSz := NewObsidianTheme().Size(theme.SizeNameText) * 2.0
	if got := userLbl.effectiveTextSize(); got != wantUserSz {
		t.Errorf("expected 200%% user cell text size %v, got %v", wantUserSz, got)
	}

	// [3] Message cell should use msgPillBodyLayout with scaled alert & translation pills (TextSize 25)
	msgCont, ok := cached.rowCols.Objects[3].(*fyne.Container)
	if !ok {
		t.Fatalf("expected message cell to be *fyne.Container, got %T", cached.rowCols.Objects[3])
	}
	if _, isMsgLayout := msgCont.Layout.(*msgPillBodyLayout); !isMsgLayout {
		t.Fatalf("expected message cell layout *msgPillBodyLayout, got %T", msgCont.Layout)
	}

	var pillTextSizes []float32
	var collectPillTextSizes func(o fyne.CanvasObject)
	collectPillTextSizes = func(o fyne.CanvasObject) {
		switch x := o.(type) {
		case *canvas.Text:
			pillTextSizes = append(pillTextSizes, x.TextSize)
		case *hoverStatusPillWidget:
			collectPillTextSizes(x.pill)
		case *StatusPill:
			if r := test.WidgetRenderer(x); r != nil {
				for _, child := range r.Objects() {
					collectPillTextSizes(child)
				}
			}
		case *fyne.Container:
			for _, child := range x.Objects {
				collectPillTextSizes(child)
			}
		}
	}
	collectPillTextSizes(msgCont.Objects[0])
	collectPillTextSizes(cached.rowCols.Objects[4])

	if len(pillTextSizes) < 3 {
		t.Fatalf("expected at least 3 scaled pill texts (alert, translation, TTS status), got %v", pillTextSizes)
	}
	for _, sz := range pillTextSizes {
		if sz != 25 {
			t.Errorf("expected 200%% pill text size 25, got %v (all=%v)", sz, pillTextSizes)
		}
	}
}

func TestLogsViewLongMultilineRowHeightAndColumnContainment(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()
	testApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	mgr.SetEnabled(true)
	sess.SetEventLogger(mgr)

	now := time.Now().UTC()
	longMsg := "etg and adrenaline boost hp regen, removed pain and zagustin stops and prevents bleeds for 3 minutes straight during heavy combat fights in labs"
	longURL := "https://example.com/" + strings.Repeat("verylongunbrokensegment/", 6)
	longEmoteMsg := "Kappa " + strings.Repeat("SuperLongUnbrokenToken1234567890", 4) + " Kappa"

	for _, e := range []eventlog.Entry{
		{
			ID:            "wrap-multi-1",
			CreatedAt:     now.Add(-3 * time.Minute),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "mastermark182",
			DisplayName:   "MasterMark182",
			RawText:       longMsg,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "wrap-url-2",
			CreatedAt:     now.Add(-2 * time.Minute),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "url_tester",
			DisplayName:   "URLTester",
			RawText:       longURL,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "wrap-emote-3",
			CreatedAt:     now.Add(-1 * time.Minute),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "emote_spammer",
			DisplayName:   "EmoteSpammer",
			RawText:       longEmoteMsg,
			Emotes:        []chat.EmoteSpan{{Start: 0, End: 5, ID: "25", Name: "Kappa"}},
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
	} {
		ev := e
		if err := mgr.Append(context.Background(), &ev); err != nil {
			t.Fatalf("Append %s: %v", ev.ID, err)
		}
	}

	cache := NewEmoteCache(t.TempDir(), nil)
	defer cache.Close()
	cache.Put("https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0", resPlatformTwitch)

	// 1. Measure row height at 100% vs 200% on 860x514 pop-out window
	w1 := testApp.NewWindow("Wrap 100%")
	lv1 := NewLogsView(w1, sess)
	lv1.SetEmoteCache(cache)
	w1.SetContent(lv1.buildZeroChrome(config.LiveLogPreset{ID: "w1", Name: "All", SessionMode: "all", ChatScale: 100}))
	w1.Show()
	w1.Resize(fyne.NewSize(860, 514))
	time.Sleep(80 * time.Millisecond)

	var r1 *logRowSlot
	lv1.bus.RunUI(func() { r1 = lv1.visibleRowForID("wrap-multi-1") })
	if r1 == nil {
		t.Fatal("expected wrap-multi-1 visible at 100%")
	}
	h100 := r1.root.Size().Height

	w2 := testApp.NewWindow("Wrap 200%")
	lv2 := NewLogsView(w2, sess)
	lv2.SetEmoteCache(cache)
	w2.SetContent(lv2.buildZeroChrome(config.LiveLogPreset{ID: "w2", Name: "All", SessionMode: "all", ChatScale: 200}))
	w2.Show()
	w2.Resize(fyne.NewSize(860, 514))
	time.Sleep(80 * time.Millisecond)

	inspectRowAt200 := func(id string) (h, minH float32, msgPosX, msgW, ttsPosX float32, emoteObjs []fyne.CanvasObject) {
		t.Helper()
		lv2.bus.RunUI(func() {
			if idx, ok := lv2.entryDisplayIdx[id]; ok {
				lv2.listWidget.ScrollToIndex(idx)
			}
			row := lv2.visibleRowForID(id)
			if row == nil {
				t.Fatalf("expected row %q visible at 200%% after scrolling into view", id)
			}
			h = row.root.Size().Height
			minH = row.root.MinSize().Height
			msgObj := row.rowCols.Objects[3]
			ttsObj := row.rowCols.Objects[4]
			msgPosX = msgObj.Position().X
			msgW = msgObj.Size().Width
			ttsPosX = ttsObj.Position().X
			if row.emoteCell != nil {
				emoteObjs = slices.Clone(row.emoteCell.flowBox.Objects)
			}
		})
		return h, minH, msgPosX, msgW, ttsPosX, emoteObjs
	}

	h200, minH200, _, _, _, _ := inspectRowAt200("wrap-multi-1")
	if h200 <= h100*1.4 {
		t.Errorf("expected 200%% wrapped multi-line row height (%v) to scale substantially beyond 100%% (%v)", h200, h100)
	}
	if minH200 > h200+1 {
		t.Errorf("row height clipped: Size.Height=%v < MinSize.Height=%v", h200, minH200)
	}

	// Verify unbroken URL and emote tokens never spill into TTS Status column
	for _, id := range []string{"wrap-url-2", "wrap-emote-3"} {
		_, _, msgX, msgW, ttsX, emoteObjs := inspectRowAt200(id)
		if msgX+msgW > ttsX+0.5 {
			t.Errorf("%s: message column (%v+%v) overlaps TTS column (%v)", id, msgX, msgW, ttsX)
		}
		for _, flowObj := range emoteObjs {
			if txt, ok := flowObj.(*canvas.Text); ok {
				if txt.MinSize().Width > msgW+0.5 {
					t.Errorf("%s: emote flow text chunk %q width=%v exceeds message column width=%v", id, txt.Text, txt.MinSize().Width, msgW)
				}
			}
		}
	}

	lv2.Close()
	w2.Close()

	// 2. Resizing 100% window wider (1280x720) -> narrower (860x514) must increase wrapped row height
	w1.Resize(fyne.NewSize(1280, 720))
	time.Sleep(80 * time.Millisecond)
	hWide := r1.root.MinSize().Height

	w1.Resize(fyne.NewSize(860, 514))
	time.Sleep(80 * time.Millisecond)
	hNarrow := r1.root.MinSize().Height
	if hNarrow <= hWide {
		t.Errorf("expected narrowing window 1280->860 to increase wrapped row MinSize().Height (%v -> %v)", hWide, hNarrow)
	}

	lv1.Close()
	w1.Close()
}

func TestLogsViewLiveAppendConcurrentFilterAndScaleRace(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("LogsView Live Concurrent Filter & Scale Race")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	sess.SetEventLogger(mgr)

	lv := NewLogsView(w, sess)
	defer lv.Close()
	w.SetContent(lv.Build())
	w.Resize(fyne.NewSize(1024, 720))

	ctx := context.Background()
	now := time.Now().UTC()
	for i := range 20 {
		if err := mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("race-filter-%02d", i),
			CreatedAt:     now.Add(time.Duration(i) * time.Millisecond),
			Platform:      "twitch",
			Kind:          "chat",
			UserName:      "chatter",
			DisplayName:   "Chatter",
			RawText:       fmt.Sprintf("Concurrent filter message %d", i),
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	// Cross the 80ms coalescing boundary while mutating filters & scale directly
	time.Sleep(75 * time.Millisecond)
	lv.hideBotsCheck.SetChecked(false)
	lv.showSummaryCheck.SetChecked(false)
	_ = sess.UpdateConfig(func(c *config.Config) {
		c.Logging.ChatScale = 150
	})
	lv.ApplyChatScale()
}

func TestLogsViewZeroChromeLiveAppendAndLoadMoreRace(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("ZeroChrome Live & LoadMore Race")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	baseTime := time.Now().UTC().Add(-2 * time.Hour)
	for i := range 140 {
		if err := mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("race-zc-seed-%03d", i),
			CreatedAt:     baseTime.Add(time.Duration(i) * time.Second),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "chatter",
			DisplayName:   "Chatter",
			RawText:       fmt.Sprintf("Seed message %d", i),
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		}); err != nil {
			t.Fatalf("Append seed %d: %v", i, err)
		}
	}

	lv := NewLogsView(w, sess)
	defer lv.Close()
	allPreset := config.LiveLogPreset{
		ID:          "all-events-race",
		Name:        "All Events",
		SessionMode: "all",
		HideBots:    true,
		ShowSummary: true,
		ChatScale:   150,
	}
	w.SetContent(lv.buildZeroChrome(allPreset))
	w.Resize(fyne.NewSize(860, 514))

	for i := range 15 {
		if err := mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("race-zc-live-%02d", i),
			CreatedAt:     baseTime.Add(time.Duration(1000+i) * time.Second),
			Platform:      "twitch",
			Kind:          "message",
			UserName:      "chatter",
			DisplayName:   "Chatter",
			RawText:       fmt.Sprintf("Live burst message %d", i),
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		}); err != nil {
			t.Fatalf("Append live %d: %v", i, err)
		}
	}

	lv.loadMoreOlderEntriesAsync()
	time.Sleep(75 * time.Millisecond)
	lv.ApplyChatScale()
}

func TestLogsViewScrollUpOrderSummaryPositionAndInfiniteScroll(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("ScrollUp & Summary Position Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	cfg.Logging.ChatScrollDirection = config.ScrollDirectionUp
	cfg.Logging.SummaryPosition = config.SummaryPositionBottom
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	backend, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	now := time.Now().In(time.Local)
	d1 := now.AddDate(0, 0, -2)
	d2 := now.AddDate(0, 0, -1)
	day1 := time.Date(d1.Year(), d1.Month(), d1.Day(), 12, 0, 0, 0, time.Local)
	day2 := time.Date(d2.Year(), d2.Month(), d2.Day(), 12, 0, 0, 0, time.Local)
	for i := range 150 {
		ts := day1.Add(time.Duration(i) * time.Second)
		if i >= 75 {
			ts = day2.Add(time.Duration(i) * time.Second)
		}
		kind := "message"
		if i == 149 {
			kind = "sub"
		}
		if err := mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("up-ev-%03d", i),
			CreatedAt:     ts,
			Platform:      "twitch",
			Kind:          kind,
			UserName:      "chatter",
			DisplayName:   "Chatter",
			RawText:       fmt.Sprintf("Msg %03d", i),
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	lv := NewLogsView(w, sess)
	defer lv.Close()
	preset := config.LiveLogPreset{
		ID:          "up-preset",
		Name:        "Scroll Up Preset",
		SessionMode: "all",
		HideBots:    true,
		ShowSummary: true,
	}
	w.SetContent(lv.buildZeroChrome(preset))
	w.Resize(fyne.NewSize(860, 514))

	// 1. Summary banner should start in summaryBottomSlot when Logging.SummaryPosition = "bottom".
	if len(lv.summaryTopSlot.Objects) != 0 {
		t.Fatalf("expected summaryTopSlot empty when SummaryPosition=bottom, got %d objects", len(lv.summaryTopSlot.Objects))
	}
	if len(lv.summaryBottomSlot.Objects) != 1 || lv.summaryBottomSlot.Objects[0] != lv.summaryTotalsContainer {
		t.Fatalf("expected summaryTotalsContainer in summaryBottomSlot")
	}

	// Toggle global SummaryPosition -> "top" and verify ApplyLogLayout moves it.
	_ = sess.UpdateConfig(func(c *config.Config) {
		c.Logging.SummaryPosition = config.SummaryPositionTop
	})
	lv.ApplyLogLayout()
	if len(lv.summaryTopSlot.Objects) != 1 || lv.summaryTopSlot.Objects[0] != lv.summaryTotalsContainer {
		t.Fatalf("expected summaryTotalsContainer in summaryTopSlot after ApplyLogLayout")
	}
	if len(lv.summaryBottomSlot.Objects) != 0 {
		t.Fatalf("expected summaryBottomSlot empty after moving summary to top")
	}

	// 2. Scroll-up rendering order: "Load Older Events" at top (index 0), oldest loaded entry before newest.
	if len(lv.displayItems) == 0 {
		t.Fatal("expected displayItems to be populated")
	}
	if lv.displayItems[0].kind != logItemLoadMore || !lv.displayItems[0].bannerIsBtn || !strings.Contains(lv.displayItems[0].bannerText, "Load Older Events") {
		t.Fatalf("expected Load Older Events button at index 0 in scroll-up mode, got %+v", lv.displayItems[0])
	}

	// Verify oldest-to-newest display order via virtual Y positions (up-ev-050 above up-ev-149).
	oldestIdx, hasOldest := lv.entryDisplayIdx["up-ev-050"]
	newestIdx, hasNewest := lv.entryDisplayIdx["up-ev-149"]
	if !hasOldest || !hasNewest {
		t.Fatalf("expected up-ev-050 and up-ev-149 in displayItems, got oldest=%v newest=%v", hasOldest, hasNewest)
	}
	if lv.listWidget.ItemY(oldestIdx) >= lv.listWidget.ItemY(newestIdx) {
		t.Fatalf("expected oldest row Y (%.1f) < newest row Y (%.1f) in scroll-up mode",
			lv.listWidget.ItemY(oldestIdx), lv.listWidget.ItemY(newestIdx))
	}

	// 3. Scroll-up infinite scroll: scrolling near top (pos.Y = 20) loads the remaining 50 entries and preserves Offset.Y > 20.
	lv.listWidget.SetScrollOffset(fyne.NewPos(0, 20))
	lv.listScroll.OnScrolled(fyne.NewPos(0, 20))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var cur int
		var loading bool
		lv.bus.RunUI(func() {
			cur = len(lv.entries)
			loading = lv.loadingMore
		})
		if cur == 150 && !loading {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var afterLen int
	var gotOffsetY float32
	lv.bus.RunUI(func() {
		afterLen = len(lv.entries)
		gotOffsetY = lv.listWidget.ScrollOffset().Y
	})
	if afterLen != 150 {
		t.Fatalf("expected 150 entries after top-edge infinite scroll, got %d", afterLen)
	}
	if gotOffsetY <= 20 {
		t.Fatalf("expected listScroll.Offset.Y to advance beyond 20 to preserve viewport after prepending older rows, got %.1f", gotOffsetY)
	}
}

func TestLogsViewPresetInheritanceAndOverridesForLayout(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	parentWin := testApp.NewWindow("Parent Logs")
	defer parentWin.Close()

	cfg := config.DefaultConfig()
	cfg.Logging.ChatScrollDirection = config.ScrollDirectionDown
	cfg.Logging.SummaryPosition = config.SummaryPositionTop
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	parentLV := NewLogsView(parentWin, sess)
	defer parentLV.Close()
	parentWin.SetContent(parentLV.Build())

	inheritPreset := config.LiveLogPreset{
		ID:          "inherit-layout",
		Name:        "Inherit Layout",
		SessionMode: "all",
		ShowSummary: true,
	}
	overridePreset := config.LiveLogPreset{
		ID:              "override-layout",
		Name:            "Override Layout",
		SessionMode:     "all",
		ShowSummary:     true,
		ScrollDirection: config.ScrollDirectionDown,
		SummaryPosition: config.SummaryPositionTop,
	}

	wInherit := parentLV.OpenLiveLogWindow(inheritPreset)
	if wInherit == nil {
		t.Fatal("expected inherited live log window to open")
	}
	wOverride := parentLV.OpenLiveLogWindow(overridePreset)
	if wOverride == nil {
		t.Fatal("expected override live log window to open")
	}

	var lwInherit, lwOverride *liveLogWindow
	parentLV.bus.RunUI(func() {
		lwInherit = parentLV.openLiveWindows[inheritPreset.ID]
		lwOverride = parentLV.openLiveWindows[overridePreset.ID]
	})

	if lwInherit.view.effectiveScrollDirection() != config.ScrollDirectionDown || lwInherit.view.effectiveSummaryPosition() != config.SummaryPositionTop {
		t.Fatalf("unexpected initial inherited layout: dir=%q sum=%q", lwInherit.view.effectiveScrollDirection(), lwInherit.view.effectiveSummaryPosition())
	}

	// Update global defaults -> inherited window updates, override window stays on explicit overrides.
	_ = sess.UpdateConfig(func(c *config.Config) {
		c.Logging.ChatScrollDirection = config.ScrollDirectionUp
		c.Logging.SummaryPosition = config.SummaryPositionBottom
	})
	parentLV.ApplyLogLayout()

	if lwInherit.view.effectiveScrollDirection() != config.ScrollDirectionUp || lwInherit.view.effectiveSummaryPosition() != config.SummaryPositionBottom {
		t.Fatalf("expected inherited window to follow global update (up/bottom), got dir=%q sum=%q",
			lwInherit.view.effectiveScrollDirection(), lwInherit.view.effectiveSummaryPosition())
	}
	if lwOverride.view.effectiveScrollDirection() != config.ScrollDirectionDown || lwOverride.view.effectiveSummaryPosition() != config.SummaryPositionTop {
		t.Fatalf("expected override window to retain down/top, got dir=%q sum=%q",
			lwOverride.view.effectiveScrollDirection(), lwOverride.view.effectiveSummaryPosition())
	}

	// Applying a new preset directly updates overrides cleanly.
	lwOverride.view.applyLivePreset(config.LiveLogPreset{
		ID:              "override-layout",
		Name:            "Override Layout",
		SessionMode:     "all",
		ShowSummary:     true,
		ScrollDirection: config.ScrollDirectionUp,
		SummaryPosition: config.SummaryPositionBottom,
	})
	if lwOverride.view.effectiveScrollDirection() != config.ScrollDirectionUp || lwOverride.view.effectiveSummaryPosition() != config.SummaryPositionBottom {
		t.Fatalf("expected applyLivePreset to apply up/bottom, got dir=%q sum=%q",
			lwOverride.view.effectiveScrollDirection(), lwOverride.view.effectiveSummaryPosition())
	}
}

func TestLogsViewColorizationSyncAndOverride(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Test Log Colorization")
	defer w.Close()

	cfg := config.DefaultConfig()
	style := ws.DefaultChatTTSOverlayStyle()
	style.PlatformRowColors = true
	style.PlatformBgTwitch = "#221144"
	style.PlatformNameColors = true
	style.UseUserNameColors = true
	style.EventTypeColors = true
	style.EventColorPositive = "#ff2266"
	style.EventColorActionable = "#ffaa00"
	style.EventColorMod = "#ee1122"
	style.ShowUserAvatars = true
	style.PlatformBadgeMode = "both"
	cfg.WebSocket.OverlayStyleJSON = style.MarshalJSONString()

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	lv.SetAvatarCache(NewAvatarCache(t.TempDir(), nil))
	w.SetContent(lv.listWidget)
	w.Resize(fyne.NewSize(1000, 600))

	// Default synced mode inherits Chat Overlay style
	if !cfg.Logging.EffectiveUseChatOverlayStyle() {
		t.Fatal("expected EffectiveUseChatOverlayStyle() to default to true")
	}

	// Build Log Appearance card and verify initial synced state
	card := lv.BuildLogAppearanceCard()
	if card == nil || lv.logStyleEd == nil {
		t.Fatal("expected BuildLogAppearanceCard to initialize logStyleEd")
	}
	lv.logStyleEd.syncSave = true
	if !lv.logStyleEd.useChatOverlayCheck.Checked {
		t.Fatal("expected useChatOverlayCheck to be checked by default")
	}
	if lv.logStyleEd.customBox.Visible() {
		t.Fatal("expected customBox to be hidden while synced")
	}

	// Test row rendering across chat + all event categories, dark color lift, badges, and avatars
	lv.entries = []eventlog.Entry{
		{ID: "chat-tw", CreatedAt: time.Now(), Platform: "twitch", Kind: "message", UserName: "darkuser", UserColor: "#000080", RawText: "Hello"},
		{ID: "ev-follow", CreatedAt: time.Now(), Platform: "youtube", Kind: "follow", UserName: "follower1", RawText: "followed"},
		{ID: "ev-gsub", CreatedAt: time.Now(), Platform: "twitch", Kind: "gift_sub", UserName: "gifter", RawText: "gifted sub"},
		{ID: "ev-cheer", CreatedAt: time.Now(), Platform: "twitch", Kind: "cheer", UserName: "cheerer", RawText: "Cheer100"},
		{ID: "ev-sc", CreatedAt: time.Now(), Platform: "youtube", Kind: "super_chat", UserName: "superfan", RawText: "$10"},
		{ID: "ev-raid", CreatedAt: time.Now(), Platform: "kick", Kind: "raid", UserName: "raider", RawText: "raid"},
		{ID: "ev-redeem", CreatedAt: time.Now(), Platform: "twitch", Kind: "redemption", UserName: "redeemer", RawText: "hydrate"},
		{ID: "ev-streak", CreatedAt: time.Now(), Platform: "twitch", Kind: "watch_streak", UserName: "streaker", RawText: "5 streams"},
		{ID: "ev-like", CreatedAt: time.Now(), Platform: "tiktok", Kind: "like", UserName: "liker", RawText: "liked"},
		{ID: "ev-held", CreatedAt: time.Now(), Platform: "twitch", Kind: "message", Outcome: eventlog.OutcomeHeldForReview, UserName: "held", RawText: "held msg"},
		{ID: "ev-mod", CreatedAt: time.Now(), Platform: "twitch", Kind: "moderation", Outcome: eventlog.OutcomeModerationEvent, UserName: "mod", RawText: "deleted msg"},
		{ID: "ev-announce", CreatedAt: time.Now(), Platform: "twitch", Kind: "announcement", UserName: "broadcaster", RawText: "stream update"},
	}
	lv.totalCount = len(lv.entries)

	lv.renderEntries()

	chatCached := lv.visibleRowForID("chat-tw")
	followCached := lv.visibleRowForID("ev-follow")
	gsubCached := lv.visibleRowForID("ev-gsub")
	redeemCached := lv.visibleRowForID("ev-redeem")
	heldCached := lv.visibleRowForID("ev-held")
	modCached := lv.visibleRowForID("ev-mod")
	announceCached := lv.visibleRowForID("ev-announce")

	if chatCached == nil || followCached == nil || gsubCached == nil || redeemCached == nil || heldCached == nil || modCached == nil || announceCached == nil {
		t.Fatal("expected all test rows visible in VirtualList")
	}

	// Platform background applied to chat-tw and announcement (announcements stay uncolored like normal chat)
	wantTwitchBg, _ := parseHexColor("#221144")
	wantTwitchOddBg := color.NRGBA{R: wantTwitchBg.R + 6, G: wantTwitchBg.G + 9, B: wantTwitchBg.B + 12, A: wantTwitchBg.A}
	if chatCached.rowBg.FillColor != wantTwitchBg {
		t.Fatalf("expected twitch chat row bg %v, got %v", wantTwitchBg, chatCached.rowBg.FillColor)
	}
	if announceCached.rowBg.FillColor != wantTwitchOddBg {
		t.Fatalf("expected announcement row bg %v (same as normal odd chat row), got %v", wantTwitchOddBg, announceCached.rowBg.FillColor)
	}
	wantActionable, _ := parseHexColor("#ffaa00")
	if redeemCached.rowBg.FillColor != wantActionable {
		t.Fatalf("expected redemption row bg %v, got %v", wantActionable, redeemCached.rowBg.FillColor)
	}
	if heldCached.rowBg.FillColor != wantActionable {
		t.Fatalf("expected held_for_review row bg %v (solid, unaffected by zebra striping), got %v", wantActionable, heldCached.rowBg.FillColor)
	}
	wantMod, _ := parseHexColor("#ee1122")
	if modCached.rowBg.FillColor != wantMod {
		t.Fatalf("expected moderation row bg %v, got %v", wantMod, modCached.rowBg.FillColor)
	}

	// Per-platform event colors override global event colors when EventColorsByPlatform is enabled
	byPlatStyle := style
	byPlatStyle.PlatformRowColors = false
	byPlatStyle.EventColorPositive = "#34d399"
	byPlatStyle.PlatformEventColors = map[string]ws.PlatformEventColors{
		"twitch":  {Positive: "#9146ff"},
		"youtube": {Positive: "#ff0000"},
	}
	byPlatStyle.EventColorsByPlatform = true
	twBg := resolveLogRowColors(0, eventlog.Entry{Platform: "twitch", Kind: "follow"}, byPlatStyle)
	ytBg := resolveLogRowColors(0, eventlog.Entry{Platform: "youtube", Kind: "follow"}, byPlatStyle)
	wantTwBg, _ := parseHexColor("#9146ff")
	wantYtBg, _ := parseHexColor("#ff0000")
	if twBg != wantTwBg || ytBg != wantYtBg {
		t.Fatalf("expected per-platform solid bgs twitch=%v youtube=%v, got %v / %v", wantTwBg, wantYtBg, twBg, ytBg)
	}
	byPlatStyle.EventColorsByPlatform = false
	globalBg := resolveLogRowColors(0, eventlog.Entry{Platform: "twitch", Kind: "follow"}, byPlatStyle)
	wantGlobalBg, _ := parseHexColor("#34d399")
	if globalBg != wantGlobalBg {
		t.Fatalf("expected global solid bg %v when EventColorsByPlatform=false, got %v", wantGlobalBg, globalBg)
	}

	// Dark user color lifted to readable luminance on dark background, rendered without per-row ThemeOverride
	userLbl := unwrapHoverCellLabel(chatCached.rowCols.Objects[2])
	if userLbl == nil {
		t.Fatal("expected Objects[2] to unwrap to hoverCellLabel even with avatar enabled")
	}
	if _, hasOv := chatCached.rowCols.Objects[2].(*fyne.Container).Objects[0].(*container.ThemeOverride); hasOv {
		t.Fatal("expected userCell Objects[0] NOT to wrap in *container.ThemeOverride")
	}
	if padBox, ok := chatCached.rowCols.Objects[0].(*fyne.Container); ok && len(padBox.Objects) > 0 {
		if _, hasOv := padBox.Objects[0].(*container.ThemeOverride); hasOv {
			t.Fatal("expected timeCell NOT to wrap in *container.ThemeOverride")
		}
	}
	if _, hasOv := chatCached.rowCols.Objects[3].(*container.ThemeOverride); hasOv {
		t.Fatal("expected msgCell NOT to wrap in *container.ThemeOverride")
	}
	liftedFg := color.NRGBAModel.Convert(userLbl.effectiveColor()).(color.NRGBA)
	if relativeLuminance(liftedFg) < 0.21 {
		t.Fatalf("expected dark UserColor #000080 to be lifted for readability, got %v (lum=%v)", liftedFg, relativeLuminance(liftedFg))
	}

	// Cached-row background tint regression: re-running renderEntries() must NOT overwrite follow/gsub/mod tint back to slate!
	followBgBefore := followCached.rowBg.FillColor
	gsubBgBefore := gsubCached.rowBg.FillColor
	modBgBefore := modCached.rowBg.FillColor
	if followBgBefore == colorObsidianSlate || gsubBgBefore == colorObsidianSlate || modBgBefore == colorObsidianSlate {
		t.Fatalf("expected event rows to have tinted backgrounds, got follow=%v gsub=%v mod=%v", followBgBefore, gsubBgBefore, modBgBefore)
	}
	lv.renderEntries()
	if followCached.rowBg.FillColor != followBgBefore {
		t.Fatalf("cached follow row lost tint on re-render: got %v, want %v", followCached.rowBg.FillColor, followBgBefore)
	}
	if gsubCached.rowBg.FillColor != gsubBgBefore {
		t.Fatalf("cached gift_sub row lost tint on re-render: got %v, want %v", gsubCached.rowBg.FillColor, gsubBgBefore)
	}

	// Column collapsing when Service is off and ShowStatusIcon is false
	colsOff := computeLogTableColumnsWithOpts(1000, 1.0, logTableColumnOpts{serviceMode: "off", hideTTS: true})
	if colsOff.serviceW != 0 || colsOff.ttsW != 0 {
		t.Fatalf("expected serviceW=0 and ttsW=0 when off/hidden, got svc=%v tts=%v", colsOff.serviceW, colsOff.ttsW)
	}

	// Uncheck sync toggle -> seeds from active chat overlay style and lets desktop logs customize independently
	lv.logStyleEd.useChatOverlayCheck.SetChecked(false)
	if sess.Config().Logging.EffectiveUseChatOverlayStyle() {
		t.Fatal("expected EffectiveUseChatOverlayStyle() to become false")
	}
	if !lv.logStyleEd.customBox.Visible() {
		t.Fatal("expected customBox to be visible when un-synced")
	}
	if lv.logStyleEd.platBgTwitch.ColorHex() != "#221144" {
		t.Fatalf("expected seeded platBgTwitch '#221144', got %q", lv.logStyleEd.platBgTwitch.ColorHex())
	}

	lv.logStyleEd.platformBadgeMode.SetSelected("Hidden")
	lv.logStyleEd.showStatusIcon.SetChecked(false)
	lv.ApplyLogStyle()

	chatAfterOff := lv.visibleRowForID("chat-tw")
	if chatAfterOff == nil {
		t.Fatal("expected chat-tw rebuilt after ApplyLogStyle")
	}
	if chatAfterOff.rowCols.Objects[1].Visible() {
		t.Fatal("expected Service cell hidden when platformBadgeMode='off'")
	}
	if chatAfterOff.rowCols.Objects[4].Visible() {
		t.Fatal("expected TTS Status cell hidden when showStatusIcon=false")
	}

	// Verify effectiveLogStyle / effectiveColumnOpts caching across repeated layout passes and ApplyLogStyle refresh
	if !lv.styleCached {
		t.Fatal("expected styleCached=true after render")
	}
	chatAfterOff.rowLayout.Layout(chatAfterOff.rowCols.Objects, fyne.NewSize(960, 48))
	_ = chatAfterOff.rowLayout.MinSize(chatAfterOff.rowCols.Objects)
	if got := lv.effectiveColumnOpts(); got.serviceMode != "off" || !got.hideTTS {
		t.Fatalf("expected cached column opts serviceMode='off' hideTTS=true, got %+v", got)
	}

	// Hidden tab defers rebuild via renderDirty until activated again
	lv.SetTabActive(false)
	lv.logStyleEd.platformBadgeMode.SetSelected(platformBadgeModeToLabel("tag"))
	lv.ApplyLogStyle()
	dirtyWhenHidden := lv.renderDirty
	poolCleared := lv.listWidget.VisibleCount() == 0
	if !dirtyWhenHidden || !poolCleared {
		t.Fatalf("expected deferred renderDirty=true and recycled visible rows when inactive, got dirty=%v cleared=%v", dirtyWhenHidden, poolCleared)
	}
	lv.SetTabActive(true)
	rebuilt := lv.visibleRowForID("chat-tw")
	if rebuilt == nil || !rebuilt.rowCols.Objects[1].Visible() {
		t.Fatal("expected visible row rebuilt and Service cell visible after SetTabActive(true)")
	}
}

func TestLogsViewWhiteBackgroundAndUserGrouping(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Test Grouping")
	defer w.Close()

	cfg := config.DefaultConfig()
	cfg.Logging.ChatScrollDirection = config.ScrollDirectionDown
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	_ = lv.BuildRetentionCard()
	_ = lv.BuildChatDisplayCard()
	w.SetContent(lv.Build())
	w.Resize(fyne.NewSize(1000, 700))

	if lv.listBg == nil || lv.listBg.FillColor != colorLogViewportBg {
		t.Fatalf("expected white log viewport background %v, got %v", colorLogViewportBg, lv.listBg)
	}

	// Empty state renders dark readable text against the white background.
	lv.entries = nil
	lv.totalCount = 0
	lv.renderEntries()
	if len(lv.displayItems) != 1 || lv.displayItems[0].kind != logItemEmpty {
		t.Fatalf("expected 1 empty-state display item, got %d", len(lv.displayItems))
	}
	emptyItem, _ := lv.listWidget.VisibleObject(0).(*logListItemWidget)
	if emptyItem == nil || emptyItem.bannerText == nil || emptyItem.bannerText.Text != "No matching log entries found." || emptyItem.bannerText.Color != colorLogViewportMutedText {
		t.Fatal("expected empty-state label to use dark contrast text on white background")
	}

	day2 := time.Date(2026, 12, 5, 18, 0, 0, 0, time.Local)
	day1 := time.Date(2026, 12, 4, 23, 50, 0, 0, time.Local)
	// Stored newest-first matching EventLogger.Query DESC order.
	baseEntries := []eventlog.Entry{
		{ID: "msg-a3", CreatedAt: day2.Add(30 * time.Second), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "third"},
		{ID: "msg-a2", CreatedAt: day2.Add(20 * time.Second), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "second"},
		{ID: "ev-sub", CreatedAt: day2.Add(15 * time.Second), Platform: "twitch", Kind: "sub", IsPaidOrEvent: true, UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "subscribed"},
		{ID: "msg-a1", CreatedAt: day2.Add(10 * time.Second), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "first"},
		{ID: "msg-b1", CreatedAt: day2.Add(5 * time.Second), Platform: "youtube", Kind: "chat", UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "yt hello"},
		{ID: "msg-c1", CreatedAt: day1.Add(20 * time.Second), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "day1 later"},
		{ID: "msg-c0", CreatedAt: day1.Add(10 * time.Second), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "day1 earlier"},
	}

	lv.entries = slices.Clone(baseEntries)
	lv.totalCount = len(baseEntries)
	lv.renderEntries()

	// Grouping disabled by default: every row shows user & divider.
	for _, id := range []string{"msg-a3", "msg-a2", "ev-sub", "msg-a1", "msg-b1", "msg-c1", "msg-c0"} {
		r := lv.visibleRowForID(id)
		if r == nil || r.grouped {
			t.Fatalf("expected %s ungrouped when disabled, got %+v", id, r)
		}
		if unwrapHoverCellLabel(r.rowCols.Objects[2]) == nil {
			t.Fatalf("expected %s to render username label when ungrouped", id)
		}
		if r.divider == nil || !r.divider.Visible() {
			t.Fatalf("expected %s divider visible when ungrouped", id)
		}
	}

	// Enable grouping via UI check -> Scroll Down (newest at top): topmost message of each run keeps header.
	if lv.groupMessagesCheck == nil {
		t.Fatal("expected groupMessagesCheck initialized")
	}
	lv.groupMessagesCheck.SetChecked(true)
	if !sess.Config().Logging.GroupConsecutiveMessages {
		t.Fatal("expected Logging.GroupConsecutiveMessages=true after checking groupMessagesCheck")
	}

	assertRowState := func(id string, wantGrouped, wantDividerVis, wantFlush bool) {
		t.Helper()
		r := lv.visibleRowForID(id)
		if r == nil {
			t.Fatalf("missing visible row %q", id)
		}
		if r.grouped != wantGrouped {
			t.Fatalf("%s grouped=%v, want %v", id, r.grouped, wantGrouped)
		}
		hasUser := unwrapHoverCellLabel(r.rowCols.Objects[2]) != nil
		if hasUser == wantGrouped {
			t.Fatalf("%s user label presence=%v, want %v", id, hasUser, !wantGrouped)
		}
		hasSvcChildren := len(r.rowCols.Objects[1].(*fyne.Container).Objects) > 0
		if hasSvcChildren == wantGrouped {
			t.Fatalf("%s service cell children=%v, want %v", id, hasSvcChildren, !wantGrouped)
		}
		if r.divider == nil || r.divider.Visible() != wantDividerVis {
			t.Fatalf("%s divider visible=%v, want %v", id, r.divider != nil && r.divider.Visible(), wantDividerVis)
		}
		if gotFlush := lv.isEntryFlush(id); gotFlush != wantFlush {
			t.Fatalf("%s flushWithPrev=%v, want %v", id, gotFlush, wantFlush)
		}
	}

	assertRowState("msg-a3", false, false, false)
	assertRowState("msg-a2", true, true, true)
	assertRowState("ev-sub", false, true, false)
	assertRowState("msg-a1", false, true, false)
	assertRowState("msg-b1", false, true, false)
	assertRowState("msg-c1", false, false, false)
	assertRowState("msg-c0", true, true, true)

	if lv.visibleRowForID("msg-a3").rowBg.FillColor != lv.visibleRowForID("msg-a2").rowBg.FillColor {
		t.Fatalf("expected grouped rows msg-a3 and msg-a2 to share zebra bg (%v vs %v)",
			lv.visibleRowForID("msg-a3").rowBg.FillColor, lv.visibleRowForID("msg-a2").rowBg.FillColor)
	}

	// Live append in Scroll Down from the same user promotes new top header and collapses previous top row.
	lv.entries = append([]eventlog.Entry{
		{ID: "msg-a4", CreatedAt: day2.Add(40 * time.Second), Platform: "twitch", Kind: "message", UserID: "u1", UserName: "alice", DisplayName: "Alice", RawText: "fourth"},
	}, lv.entries...)
	lv.totalCount = len(lv.entries)
	lv.renderEntries()

	assertRowState("msg-a4", false, false, false)
	assertRowState("msg-a3", true, false, true)
	assertRowState("msg-a2", true, true, true)

	// Switch to Scroll Up (newest at bottom): oldest message of each run gets header, newer rows collapse.
	_ = sess.UpdateConfig(func(c *config.Config) {
		c.Logging.ChatScrollDirection = config.ScrollDirectionUp
	})
	lv.ApplyLogLayout()

	assertRowState("msg-c0", false, false, false)
	assertRowState("msg-c1", true, true, true)
	assertRowState("msg-b1", false, true, false)
	assertRowState("msg-a1", false, true, false)
	assertRowState("ev-sub", false, true, false)
	assertRowState("msg-a2", false, false, false)
	assertRowState("msg-a3", true, false, true)
	assertRowState("msg-a4", true, true, true)

	if lv.visibleRowForID("msg-a2").rowBg.FillColor != lv.visibleRowForID("msg-a3").rowBg.FillColor ||
		lv.visibleRowForID("msg-a3").rowBg.FillColor != lv.visibleRowForID("msg-a4").rowBg.FillColor {
		t.Fatalf("expected scroll-up group msg-a2..a4 to share zebra color")
	}

	// Zero-chrome pop-out window has white background and respects preset inheritance + explicit override.
	inheritPreset := config.LiveLogPreset{ID: "pop-inherit", Name: "Pop Inherit", SessionMode: "all"}
	overridePreset := config.LiveLogPreset{ID: "pop-off", Name: "Pop Off", SessionMode: "all", GroupMessages: config.PresetToggleOff}
	if lv.OpenLiveLogWindow(inheritPreset) == nil || lv.OpenLiveLogWindow(overridePreset) == nil {
		t.Fatal("expected live log pop-out windows to open")
	}
	lwInherit := lv.openLiveWindows[inheritPreset.ID]
	lwOverride := lv.openLiveWindows[overridePreset.ID]

	if lwInherit.view.listBg == nil || lwInherit.view.listBg.FillColor != colorLogViewportBg {
		t.Fatal("expected pop-out zero-chrome view to have white background")
	}
	if !lwInherit.view.effectiveGroupMessages() {
		t.Fatal("expected inherited preset to inherit GroupConsecutiveMessages=true")
	}
	if lwOverride.view.effectiveGroupMessages() {
		t.Fatal("expected explicit 'off' preset override to keep grouping disabled")
	}
	_ = sess.UpdateConfig(func(c *config.Config) {
		c.Logging.GroupConsecutiveMessages = false
	})
	lv.ApplyLogLayout()
	if lwInherit.view.effectiveGroupMessages() {
		t.Fatal("expected inherited preset to follow global GroupConsecutiveMessages=false update")
	}
	lwOverride.view.applyLivePreset(config.LiveLogPreset{
		ID:            "pop-off",
		Name:          "Pop Off",
		SessionMode:   "all",
		GroupMessages: config.PresetToggleOn,
	})
	if !lwOverride.view.effectiveGroupMessages() {
		t.Fatal("expected applyLivePreset with GroupMessages='on' to enable grouping")
	}
}

func TestLiveLogPresetDirectFilterAndLegacyLabels(t *testing.T) {
	if got := canonicalPlatformOption("twitch"); got != "Twitch" {
		t.Fatalf("canonicalPlatformOption(twitch) = %q, want Twitch", got)
	}
	if got := canonicalPlatformOption("all platforms"); got != platformOptionAll {
		t.Fatalf("canonicalPlatformOption(all platforms) = %q, want %q", got, platformOptionAll)
	}
	if got := canonicalEventTypeOption("chat"); got != eventTypeChatOnly {
		t.Fatalf("canonicalEventTypeOption(chat) = %q, want %q", got, eventTypeChatOnly)
	}
	if got := canonicalEventTypeOption("Stream Alerts & Paid Only"); got != eventTypeAlertsOnly {
		t.Fatalf("canonicalEventTypeOption(legacy alerts) = %q, want %q", got, eventTypeAlertsOnly)
	}
	if got := canonicalEventTypeOption("Subs & GiftSubs"); got != eventTypeSubs {
		t.Fatalf("canonicalEventTypeOption(legacy subs) = %q, want %q", got, eventTypeSubs)
	}
	if got := canonicalOutcomeOption("All Events"); got != outcomeLabelAll {
		t.Fatalf("canonicalOutcomeOption(All Events) = %q, want %q", got, outcomeLabelAll)
	}
	if got := canonicalOutcomeOption("spoken_only"); got != outcomeLabelSpoken {
		t.Fatalf("canonicalOutcomeOption(spoken_only) = %q, want %q", got, outcomeLabelSpoken)
	}
	if got := canonicalOutcomeOption("Passed Filters (Spoken + Queued)"); got != outcomeLabelPassed {
		t.Fatalf("canonicalOutcomeOption(legacy passed) = %q, want %q", got, outcomeLabelPassed)
	}

	for _, dp := range config.DefaultLiveLogPresets() {
		if dp.Outcome != outcomeLabelAll {
			t.Fatalf("default preset %q Outcome = %q, want %q", dp.ID, dp.Outcome, outcomeLabelAll)
		}
	}

	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestPresetDirect")
	defer w.Close()

	dbPath := filepath.Join(t.TempDir(), "events.db")
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("failed to open sqlite backend: %v", err)
	}
	cfg := config.DefaultConfig()
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	defer func() { _ = mgr.Close() }()

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	now := time.Now().UTC()
	for _, entry := range []*eventlog.Entry{
		{
			ID:            "tw-chat-spoken",
			CreatedAt:     now.Add(-4 * time.Minute),
			Platform:      "twitch",
			Channel:       "streamer",
			Kind:          "message",
			UserID:        "u1",
			UserName:      "alice",
			RawText:       "hello twitch",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "tw-follow-spoken",
			CreatedAt:     now.Add(-3 * time.Minute),
			Platform:      "twitch",
			Channel:       "streamer",
			Kind:          "follow",
			UserID:        "u2",
			UserName:      "bob",
			RawText:       "bob followed",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "yt-chat-spoken",
			CreatedAt:     now.Add(-2 * time.Minute),
			Platform:      "youtube",
			Channel:       "streamer",
			Kind:          "message",
			UserID:        "u3",
			UserName:      "carol",
			RawText:       "hello youtube",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "tw-chat-filtered",
			CreatedAt:     now.Add(-1 * time.Minute),
			Platform:      "twitch",
			Channel:       "streamer",
			Kind:          "message",
			UserID:        "u4",
			UserName:      "dave",
			RawText:       "blocked message",
			PassedFilters: false,
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedReadRules,
		},
	} {
		if err := mgr.Append(ctx, entry); err != nil {
			t.Fatalf("Append %s failed: %v", entry.ID, err)
		}
	}

	popView := NewLogsView(w, sess)
	defer popView.Close()
	obj := popView.buildZeroChrome(config.LiveLogPreset{
		ID:          "p-legacy",
		Name:        "Legacy Alerts",
		SessionMode: "all",
		Platform:    "twitch",
		EventType:   "alerts",
		Outcome:     "spoken_only",
		HideBots:    true,
	})
	if obj == nil {
		t.Fatal("expected non-nil zero-chrome content")
	}
	if popView.platformSel != nil || popView.eventTypeSel != nil || popView.outcomeSel != nil || popView.sessionSel != nil {
		t.Fatal("expected zero-chrome view not to allocate filter drawer Select widgets")
	}

	f := popView.currentFilter()
	if f.Platform != "twitch" || f.KindFilter != "alerts" || f.OutcomeMode != eventlog.FilterOutcomeSpokenOnly {
		t.Fatalf("unexpected direct preset filter: %+v", f)
	}

	var gotIDs []string
	popView.bus.RunUI(func() {
		gotIDs = make([]string, len(popView.entries))
		for i, e := range popView.entries {
			gotIDs[i] = e.ID
		}
	})
	if !slices.Equal(gotIDs, []string{"tw-follow-spoken"}) {
		t.Fatalf("zero-chrome filtered entries = %v, want [tw-follow-spoken]", gotIDs)
	}

	// Re-applying with legacy label strings updates activePreset and query results directly.
	popView.applyLivePreset(config.LiveLogPreset{
		ID:          "p-legacy",
		Name:        "YT Chat",
		SessionMode: "all",
		Platform:    "youtube",
		EventType:   "chat messages only",
		Outcome:     "All Events",
		HideBots:    true,
	})
	var ytIDs []string
	popView.bus.RunUI(func() {
		ytIDs = make([]string, len(popView.entries))
		for i, e := range popView.entries {
			ytIDs[i] = e.ID
		}
	})
	if !slices.Equal(ytIDs, []string{"yt-chat-spoken"}) {
		t.Fatalf("updated preset entries = %v, want [yt-chat-spoken]", ytIDs)
	}

	// Closing the view must prevent subsequent RefreshQuery calls from mutating state.
	popView.Close()
	if err := mgr.Append(ctx, &eventlog.Entry{
		ID:            "yt-after-close",
		CreatedAt:     now,
		Platform:      "youtube",
		Channel:       "streamer",
		Kind:          "message",
		UserID:        "u5",
		UserName:      "eve",
		RawText:       "late event",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}); err != nil {
		t.Fatalf("Append yt-after-close failed: %v", err)
	}
	popView.RefreshQuery()
	afterCloseLen := len(popView.entries)
	if afterCloseLen != 1 {
		t.Fatalf("entries len after Close()+RefreshQuery() = %d, want unchanged 1", afterCloseLen)
	}
}

func TestLogsViewSTTControlsRowRenderingAndRetention(t *testing.T) {
	if got := canonicalEventTypeOption("stt"); got != eventTypeSTT {
		t.Fatalf("canonicalEventTypeOption(stt) = %q, want %q", got, eventTypeSTT)
	}

	appObj := test.NewApp()
	defer appObj.Quit()
	w := appObj.NewWindow("TestSTTLogs")
	defer w.Close()

	dbPath := filepath.Join(t.TempDir(), "events.db")
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("failed to open sqlite backend: %v", err)
	}
	cfg := config.DefaultConfig()
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	defer func() { _ = mgr.Close() }()

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	now := time.Now().UTC()
	for _, entry := range []*eventlog.Entry{
		{
			ID:            "tw-msg-1",
			CreatedAt:     now.Add(-3 * time.Minute),
			Platform:      "twitch",
			Channel:       "streamer",
			Kind:          "message",
			UserID:        "u1",
			UserName:      "alice",
			DisplayName:   "Alice",
			RawText:       "hello twitch",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "stt-1",
			CreatedAt:     now.Add(-2 * time.Minute),
			Platform:      "stt",
			Kind:          "stt",
			RawText:       "mic check one two",
			SourceLang:    "en",
			Outcome:       eventlog.OutcomeSTT,
			OutcomeDetail: "en • 75ms",
		},
		{
			ID:             "stt-cmd",
			CreatedAt:      now.Add(-1 * time.Minute),
			Platform:       "stt",
			Kind:           "stt",
			RawText:        "clip that",
			TranslatedText: "それをクリップして",
			SourceLang:     "en",
			Outcome:        eventlog.OutcomeSTT,
			OutcomeDetail:  "en • 90ms • Fired: Clip That",
		},
	} {
		if err := mgr.Append(ctx, entry); err != nil {
			t.Fatalf("Append %s failed: %v", entry.ID, err)
		}
	}

	lv := NewLogsView(w, sess)
	defer lv.Close()
	if lv.Build() == nil {
		t.Fatal("expected non-nil LogsView.Build()")
	}

	entryIDs := func(view *LogsView) []string {
		var ids []string
		view.bus.RunUI(func() {
			ids = make([]string, len(view.entries))
			for i, e := range view.entries {
				ids[i] = e.ID
			}
		})
		return ids
	}

	// 1. Default Search History excludes STT
	if lv.showSTTCheck == nil || lv.showSTTCheck.Checked {
		t.Fatal("expected showSTTCheck to exist and default to unchecked")
	}
	if got := entryIDs(lv); !slices.Equal(got, []string{"tw-msg-1"}) {
		t.Fatalf("default entries = %v, want [tw-msg-1]", got)
	}

	// 2. Enabling Show STT reveals STT alongside chat (even with Platform=Twitch)
	lv.platformSel.SetSelected("Twitch")
	lv.showSTTCheck.SetChecked(true)
	if got := entryIDs(lv); !slices.Equal(got, []string{"stt-cmd", "stt-1", "tw-msg-1"}) {
		t.Fatalf("ShowSTT+Twitch entries = %v, want [stt-cmd stt-1 tw-msg-1]", got)
	}

	// 3. Selecting Voice (STT) Event Type shows only STT rows even when Show STT is unchecked
	lv.showSTTCheck.SetChecked(false)
	lv.eventTypeSel.SetSelected(eventTypeSTT)
	if got := entryIDs(lv); !slices.Equal(got, []string{"stt-cmd", "stt-1"}) {
		t.Fatalf("Voice (STT) EventType entries = %v, want [stt-cmd stt-1]", got)
	}

	// 4. STT row rendering: empty user cell (no clickable label), non-clickable status cell, STT badge, Voice Cmd pill
	_, cachedPlain := lv.buildLogRowWithRefAndStyle(0, eventlog.Entry{
		ID:            "stt-1",
		CreatedAt:     now,
		Platform:      "stt",
		Kind:          "stt",
		RawText:       "mic check one two",
		Outcome:       eventlog.OutcomeSTT,
		OutcomeDetail: "en • 75ms",
	}, lv.effectiveLogStyle(), false)
	if userLbl := unwrapHoverCellLabel(cachedPlain.rowCols.Objects[2]); userLbl != nil {
		t.Fatalf("expected STT user cell to be empty with no label, got %q", userLbl.Text)
	}
	if got := logAlertBadgeLabel(cachedPlain.entry); got != "STT" {
		t.Fatalf("logAlertBadgeLabel = %q, want STT", got)
	}

	_, cachedCmd := lv.buildLogRowWithRefAndStyle(1, eventlog.Entry{
		ID:            "stt-cmd",
		CreatedAt:     now,
		Platform:      "stt",
		Kind:          "stt",
		RawText:       "clip that",
		Outcome:       eventlog.OutcomeSTT,
		OutcomeDetail: "en • 90ms • Fired: Clip That",
	}, lv.effectiveLogStyle(), false)
	if cachedCmd.ttsStatusCell == nil {
		t.Fatal("expected non-nil ttsStatusCell on STT command row")
	}

	// 5. Live Log preset ShowSTT filtering
	popView := NewLogsView(w, sess)
	defer popView.Close()
	if popView.buildZeroChrome(config.LiveLogPreset{
		ID:          "stt-live",
		Name:        "With Mic",
		SessionMode: "all",
		Platform:    "Twitch",
		EventType:   eventTypeAll,
		ShowSTT:     true,
	}) == nil {
		t.Fatal("expected non-nil zeroChrome view")
	}
	if got := entryIDs(popView); !slices.Equal(got, []string{"stt-cmd", "stt-1", "tw-msg-1"}) {
		t.Fatalf("zeroChrome ShowSTT entries = %v, want [stt-cmd stt-1 tw-msg-1]", got)
	}
	popView.applyLivePreset(config.LiveLogPreset{
		ID:          "stt-live",
		Name:        "No Mic",
		SessionMode: "all",
		Platform:    "Twitch",
		EventType:   eventTypeAll,
		ShowSTT:     false,
	})
	if got := entryIDs(popView); !slices.Equal(got, []string{"tw-msg-1"}) {
		t.Fatalf("zeroChrome ShowSTT=false entries = %v, want [tw-msg-1]", got)
	}

	// 6. Retention Log STT Transcripts & Offline toggles update config and disable cleanly
	if lv.logSTTCheck == nil || !lv.logSTTCheck.Checked {
		t.Fatal("expected logSTTCheck to exist and default to checked")
	}
	if lv.logSTTWhenOfflineCheck == nil || lv.logSTTWhenOfflineCheck.Checked {
		t.Fatal("expected logSTTWhenOfflineCheck to exist and default to unchecked")
	}
	if lv.logSTTWhenOfflineCheck.Disabled() {
		t.Fatal("expected logSTTWhenOfflineCheck to be enabled while Event Logging and Log STT are enabled")
	}
	lv.logSTTWhenOfflineCheck.SetChecked(true)
	if !sess.Config().Logging.LogSTTWhenOffline {
		t.Fatal("expected LogSTTWhenOffline=true after checking logSTTWhenOfflineCheck")
	}
	lv.logSTTCheck.SetChecked(false)
	if sess.Config().Logging.EffectiveLogSTT() {
		t.Fatal("expected LogSTT=false after unchecking logSTTCheck")
	}
	if !lv.logSTTWhenOfflineCheck.Disabled() {
		t.Fatal("expected logSTTWhenOfflineCheck to be disabled when Log STT Transcripts is unchecked")
	}
	lv.logSTTCheck.SetChecked(true)
	if lv.logSTTWhenOfflineCheck.Disabled() {
		t.Fatal("expected logSTTWhenOfflineCheck to re-enable when Log STT Transcripts is re-checked")
	}
	lv.enableLogCheck.SetChecked(false)
	if !lv.logSTTCheck.Disabled() || !lv.logSTTWhenOfflineCheck.Disabled() {
		t.Fatal("expected logSTTCheck and logSTTWhenOfflineCheck to be disabled when Enable Event Logging is unchecked")
	}
}

func TestLogsViewHeldQueueButtonsTapAndDeduplication(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	var (
		mu          sync.Mutex
		statusCode  atomic.Int32
		automodReqs []map[string]string
	)
	statusCode.Store(http.StatusNoContent)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/validate":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"user_id": "111", "login": "streamerchan"})
		case "/moderation/automod/message":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			automodReqs = append(automodReqs, body)
			mu.Unlock()
			code := int(statusCode.Load())
			w.WriteHeader(code)
			if code >= 400 {
				_, _ = fmt.Fprintf(w, `{"error":"err","status":%d,"message":"mock helix error"}`, code)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	require.NoError(t, sess.TwitchOAuth().SaveTokens(&twitch.TokenResponse{
		AccessToken: "tok-ui-test",
		ExpiresIn:   3600,
		Scope:       []string{"moderator:manage:automod"},
	}))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserID, "111"))
	require.NoError(t, secStore.Set(twitch.SecretTwitchUserLogin, "streamerchan"))
	sess.TwitchConnector().SetEventSubEndpoints("", srv.URL, srv.URL+"/validate", srv.Client())
	require.NoError(t, sess.TwitchConnector().SetChannel("streamerchan"))

	var collectButtons func(obj fyne.CanvasObject, out *[]*widget.Button)
	collectButtons = func(obj fyne.CanvasObject, out *[]*widget.Button) {
		switch x := obj.(type) {
		case *widget.Button:
			*out = append(*out, x)
		case *heldQueueRowWidget:
			collectButtons(x.root, out)
		case *fyne.Container:
			for _, child := range x.Objects {
				collectButtons(child, out)
			}
		case *container.ThemeOverride:
			collectButtons(x.Content, out)
		}
	}

	// 1. Pop-out zero-chrome window at narrow width (480x514) with 125% chat scale:
	//    verify all 4 buttons are laid out within canvas bounds, survive live chat renders,
	//    and respond to real canvas taps.
	popWin := testApp.NewWindow("Held Queue Popout")
	popLV := NewLogsView(popWin, sess)
	defer popLV.Close()
	popWin.SetContent(popLV.buildZeroChrome(config.LiveLogPreset{
		ID:        "held-pop-test",
		Name:      "Current Live",
		ChatScale: 125,
	}))
	popWin.Resize(fyne.NewSize(480, 514))
	popWin.Show()

	sess.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "held-pop-1",
		UserID:    "u1",
		UserLogin: "pokoactual",
		UserName:  "pokoactual",
		Channel:   "streamerchan",
		Text:      "one of shturman's guards landed a nade in my crotch",
		Reason:    "AutoMod: sexwords (Lvl 1)",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})

	require.Eventually(t, func() bool {
		var ok bool
		popLV.bus.RunUI(func() {
			ok = popLV.heldQueueContainer.Visible() && len(popLV.heldQueueItemsBox.Objects) == 1
		})
		return ok
	}, 2*time.Second, 20*time.Millisecond)

	var btns []*widget.Button
	popLV.bus.RunUI(func() {
		collectButtons(popLV.heldQueueItemsBox.Objects[0], &btns)
	})
	require.Len(t, btns, 4, "expected Allow, Deny, Timeout, Ban buttons")
	allowBtn := btns[0]
	denyBtn := btns[1]
	require.Equal(t, "Allow", allowBtn.Text)
	require.Equal(t, "Deny", denyBtn.Text)

	// Verify signature deduplication keeps the exact same button widgets across live chat updates.
	popLV.PushInMemoryEntry(eventlog.Entry{
		ID:        "chat-while-held-1",
		CreatedAt: time.Now(),
		Platform:  "twitch",
		UserName:  "chatter",
		Kind:      "message",
		RawText:   "hello chat",
	})
	popLV.renderEntries()

	var btnsAfter []*widget.Button
	popLV.bus.RunUI(func() {
		collectButtons(popLV.heldQueueItemsBox.Objects[0], &btnsAfter)
	})
	require.Len(t, btnsAfter, 4)
	require.Same(t, allowBtn, btnsAfter[0], "live chat updates must not destroy/rebuild held action buttons")

	// Verify buttons sit inside the 480x514 canvas with positive size and tap Deny on the canvas.
	drv := testApp.Driver()
	popLV.bus.RunUI(func() {
		denyPos := drv.AbsolutePositionForObject(denyBtn)
		denySz := denyBtn.Size()
		require.Greater(t, denySz.Width, float32(10))
		require.Greater(t, denySz.Height, float32(10))
		require.LessOrEqual(t, denyPos.X+denySz.Width, float32(480)+1, "Deny button must fit within narrow pop-out width")

		test.TapCanvas(popWin.Canvas(), fyne.NewPos(denyPos.X+denySz.Width/2, denyPos.Y+denySz.Height/2))
	})

	require.Eventually(t, func() bool {
		mu.Lock()
		reqCount := len(automodReqs)
		mu.Unlock()
		var vis bool
		popLV.bus.RunUI(func() {
			vis = popLV.heldQueueContainer.Visible()
		})
		return reqCount == 1 && !vis
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, map[string]string{"user_id": "111", "msg_id": "held-pop-1", "action": "DENY"}, automodReqs[0])
	mu.Unlock()

	popLV.Close()
	popWin.Close()

	// 2. Main LogsView.Build() window: verify Allow tap, 500 error toast + button re-enable, and 404 stale cleanup.
	mainWin := testApp.NewWindow("Held Queue Main")
	defer mainWin.Close()
	mainLV := NewLogsView(mainWin, sess)
	defer mainLV.Close()
	mainWin.SetContent(mainLV.Build())
	mainWin.Resize(fyne.NewSize(960, 640))
	mainWin.Show()

	sess.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "held-main-1",
		UserID:    "u2",
		UserLogin: "viewer2",
		UserName:  "Viewer2",
		Channel:   "streamerchan",
		Text:      "test held message",
		Reason:    "AutoMod: aggression (Lvl 1)",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})
	require.Eventually(t, func() bool {
		var ok bool
		mainLV.bus.RunUI(func() {
			ok = mainLV.heldQueueContainer.Visible() && len(mainLV.heldQueueItemsBox.Objects) == 1
		})
		return ok
	}, 2*time.Second, 20*time.Millisecond)

	// Verify pending button disabled state survives row updates when another held message arrives.
	mainLV.setHeldMessagePending("held-main-1", true)
	sess.HandleAutoModHold(&twitch.AutoModHoldEvent{
		MessageID: "held-main-2",
		UserID:    "u3",
		UserLogin: "viewer3",
		UserName:  "Viewer3",
		Channel:   "streamerchan",
		Text:      "second held message",
		Reason:    "Blocked Term",
		Status:    "PENDING",
		HeldAt:    time.Now().UTC(),
	})
	require.Eventually(t, func() bool {
		var ok bool
		mainLV.bus.RunUI(func() {
			ok = len(mainLV.heldQueueItemsBox.Objects) == 2
		})
		return ok
	}, 2*time.Second, 20*time.Millisecond)

	var row1Btns, row2Btns []*widget.Button
	mainLV.bus.RunUI(func() {
		collectButtons(mainLV.heldQueueItemsBox.Objects[0], &row1Btns)
		collectButtons(mainLV.heldQueueItemsBox.Objects[1], &row2Btns)
		require.Len(t, row1Btns, 4)
		require.Len(t, row2Btns, 4)
		require.True(t, row1Btns[0].Disabled(), "in-flight held row buttons must stay disabled across rebuilds")
		require.False(t, row2Btns[0].Disabled(), "other held rows must remain enabled")
	})

	mainLV.setHeldMessagePending("held-main-1", false)
	mainLV.renderHeldQueue()

	var mainBtns []*widget.Button
	mainLV.bus.RunUI(func() {
		collectButtons(mainLV.heldQueueItemsBox.Objects[0], &mainBtns)
		require.Len(t, mainBtns, 4)
		require.False(t, mainBtns[0].Disabled())
	})

	// Simulate transient Helix 500 -> shows error toast and re-enables Allow button.
	statusCode.Store(http.StatusInternalServerError)
	mainLV.bus.RunUI(func() {
		test.Tap(mainBtns[0])
	})
	require.Eventually(t, func() bool {
		var ok bool
		mainLV.bus.RunUI(func() {
			var curBtns []*widget.Button
			collectButtons(mainLV.heldQueueItemsBox.Objects[0], &curBtns)
			ok = mainLV.toastBox.Visible() && len(curBtns) == 4 && !curBtns[0].Disabled()
		})
		return ok
	}, 2*time.Second, 20*time.Millisecond)
	mainLV.bus.RunUI(func() {
		require.Equal(t, "AutoMod action failed", mainLV.toastTitleLbl.Text)
		require.True(t, mainLV.heldQueueContainer.Visible())
		mainBtns = nil
		collectButtons(mainLV.heldQueueItemsBox.Objects[0], &mainBtns)
	})

	// Successful retry clears the prior error toast and resolves held-main-1.
	statusCode.Store(http.StatusNoContent)
	mainLV.bus.RunUI(func() {
		test.Tap(mainBtns[0])
	})
	require.Eventually(t, func() bool {
		var ok bool
		mainLV.bus.RunUI(func() {
			ok = len(mainLV.heldQueueItemsBox.Objects) == 1 && !mainLV.toastBox.Visible()
		})
		return ok
	}, 2*time.Second, 20*time.Millisecond)

	// Simulate Helix 404 on remaining held-main-2 (already expired on Twitch) -> shows expired toast and removes stale row.
	mainLV.bus.RunUI(func() {
		mainBtns = nil
		collectButtons(mainLV.heldQueueItemsBox.Objects[0], &mainBtns)
	})
	require.Len(t, mainBtns, 4)

	statusCode.Store(http.StatusNotFound)
	mainLV.bus.RunUI(func() {
		test.Tap(mainBtns[0])
	})
	require.Eventually(t, func() bool {
		var ok bool
		mainLV.bus.RunUI(func() {
			ok = !mainLV.heldQueueContainer.Visible() && mainLV.toastBox.Visible() && mainLV.toastTitleLbl.Text == "Held message expired"
		})
		return ok
	}, 2*time.Second, 20*time.Millisecond)
}

func TestLogsViewActionMessageItalicAndLegacyCTCPStripping(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("Logs Action Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()

	// 1. Flagged IsAction entry renders italicized without CTCP framing.
	cellFlagged := lv.buildMessageCell(eventlog.Entry{
		ID:       "act-flagged",
		Platform: "twitch",
		Kind:     "message",
		IsAction: true,
		RawText:  `says "Hello everyone!"`,
	}, 1.0)
	lblFlagged, ok := cellFlagged.(*wrappedCellLabel)
	if !ok {
		t.Fatalf("expected *wrappedCellLabel, got %T", cellFlagged)
	}
	if !lblFlagged.TextStyle.Italic || lblFlagged.rawText != `says "Hello everyone!"` {
		t.Fatalf("unexpected flagged action label: style=%+v text=%q", lblFlagged.TextStyle, lblFlagged.rawText)
	}

	// 2. Legacy DB row with raw \x01ACTION ...\x01 strips wrapper and italicizes.
	cellLegacy := lv.buildMessageCell(eventlog.Entry{
		ID:       "act-legacy",
		Platform: "twitch",
		Kind:     "message",
		RawText:  "\x01ACTION waves hello\x01",
	}, 1.0)
	lblLegacy, ok := cellLegacy.(*wrappedCellLabel)
	if !ok {
		t.Fatalf("expected *wrappedCellLabel for legacy action, got %T", cellLegacy)
	}
	if !lblLegacy.TextStyle.Italic || lblLegacy.rawText != "waves hello" {
		t.Fatalf("unexpected legacy action label: style=%+v text=%q", lblLegacy.TextStyle, lblLegacy.rawText)
	}

	// 3. Action message with emotes aligns spans and sets italic text style.
	cellEmote := lv.buildMessageCell(eventlog.Entry{
		ID:       "act-emote",
		Platform: "twitch",
		Kind:     "message",
		RawText:  "\x01ACTION waves Kappa\x01",
		Emotes: []chat.EmoteSpan{
			{Start: 14, End: 19, ID: "25", Name: "Kappa"},
		},
	}, 1.0)
	ec, ok := cellEmote.(*emoteMessageCell)
	if !ok {
		t.Fatalf("expected *emoteMessageCell, got %T", cellEmote)
	}
	if !ec.effectiveTextStyle().Italic {
		t.Fatalf("expected emoteMessageCell text style Italic=true")
	}
	if len(ec.tokens) != 2 || ec.tokens[0].text != "waves" || !ec.tokens[1].isEmote || ec.tokens[1].name != "Kappa" {
		t.Fatalf("unexpected tokens after CTCP strip: %+v", ec.tokens)
	}
}

func TestLogsViewLiveUpdateContentRebuildsSTTEntryInPlace(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()
	w := testApp.NewWindow("logs-stt-live-update")
	defer w.Close()

	ctx := context.Background()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	if lv.Build() == nil {
		t.Fatal("expected non-nil LogsView.Build()")
	}
	lv.SetTabActive(true)
	lv.showSTTCheck.SetChecked(true)
	if lv.liveTailCheck != nil && !lv.liveTailCheck.Checked {
		lv.liveTailCheck.SetChecked(true)
	}

	now := time.Now().UTC()
	if err := logMgr.Append(ctx, &eventlog.Entry{
		ID:            "stt-live-1",
		CreatedAt:     now,
		UpdatedAt:     now,
		Platform:      "stt",
		Kind:          "stt",
		RawText:       "first thought",
		SourceLang:    "en",
		Outcome:       eventlog.OutcomeSTT,
		OutcomeDetail: "en • 30ms",
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	// Render initial row into VirtualList
	lv.renderEntries()
	var initialCount, initialEntriesLen int
	var initialCached *logRowSlot
	var initialMsgObj fyne.CanvasObject
	lv.bus.RunUI(func() {
		initialCount = lv.totalCount
		initialEntriesLen = len(lv.entries)
		initialCached = lv.visibleRowForID("stt-live-1")
		if initialCached != nil && initialCached.rowCols != nil && len(initialCached.rowCols.Objects) > 3 {
			initialMsgObj = initialCached.rowCols.Objects[3]
		}
	})
	if initialCount != 1 || initialEntriesLen != 1 || initialCached == nil {
		t.Fatalf("expected 1 initial visible STT entry, got count=%d len=%d visible=%v", initialCount, initialEntriesLen, initialCached != nil)
	}

	// Push LiveUpdateUpdate via Manager.UpdateContent
	if err := logMgr.UpdateContent(ctx, "stt-live-1", eventlog.ContentUpdate{
		RawText:        "first thought and second part.",
		TranslatedText: "primer pensamiento y segunda parte.",
		SourceLang:     "en",
		OutcomeDetail:  "en • 65ms • 2 parts • refined",
		UpdatedAt:      now.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	lv.renderEntries()
	var afterCount int
	var afterEntries []eventlog.Entry
	var afterCached *logRowSlot
	var afterMsgObj fyne.CanvasObject
	lv.bus.RunUI(func() {
		afterCount = lv.totalCount
		afterEntries = slices.Clone(lv.entries)
		afterCached = lv.visibleRowForID("stt-live-1")
		if afterCached != nil && afterCached.rowCols != nil && len(afterCached.rowCols.Objects) > 3 {
			afterMsgObj = afterCached.rowCols.Objects[3]
		}
	})

	if afterCount != 1 || len(afterEntries) != 1 {
		t.Fatalf("expected UpdateContent to update in place without adding rows, got count=%d len=%d", afterCount, len(afterEntries))
	}
	if afterEntries[0].RawText != "first thought and second part." ||
		afterEntries[0].TranslatedText != "primer pensamiento y segunda parte." ||
		afterEntries[0].OutcomeDetail != "en • 65ms • 2 parts • refined" {
		t.Fatalf("unexpected updated entry in LogsView: %+v", afterEntries[0])
	}
	if afterCached == nil || afterMsgObj == initialMsgObj || afterCached.entry.RawText != "first thought and second part." {
		t.Fatalf("expected visible row message cell to rebuild for stt-live-1, got sameMsg=%v entry=%+v", afterMsgObj == initialMsgObj, afterCached)
	}
}

func TestLogsViewCoalesceHistoricalSTTLogs(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()
	w := testApp.NewWindow("logs-stt-coalesce")
	defer w.Close()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "events.db")
	sqlStore, err := eventlog.NewSQLiteBackend(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	base := time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: base}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	for _, entry := range []*eventlog.Entry{
		{
			ID:            "hist-stt-1",
			SessionID:     5,
			CreatedAt:     base,
			UpdatedAt:     base,
			Platform:      "stt",
			Kind:          "stt",
			RawText:       "Testing one two",
			SourceLang:    "en",
			Outcome:       eventlog.OutcomeSTT,
			OutcomeDetail: "en • 80ms",
		},
		{
			ID:            "hist-stt-2",
			SessionID:     5,
			CreatedAt:     base.Add(2500 * time.Millisecond),
			UpdatedAt:     base.Add(2500 * time.Millisecond),
			Platform:      "stt",
			Kind:          "stt",
			RawText:       "three four.",
			SourceLang:    "en",
			Outcome:       eventlog.OutcomeSTT,
			OutcomeDetail: "en • 90ms",
		},
	} {
		if err := logMgr.Append(ctx, entry); err != nil {
			t.Fatalf("Append %s: %v", entry.ID, err)
		}
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	if lv.Build() == nil {
		t.Fatal("expected non-nil LogsView.Build()")
	}
	if card := lv.BuildStorageMaintenanceCard(); card == nil {
		t.Fatal("expected non-nil BuildStorageMaintenanceCard")
	}
	lv.tasks.Wait()
	lv.bus.Flush()
	if lv.coalesceSTTBtn == nil || lv.coalesceSTTBtn.Disabled() {
		t.Fatal("expected coalesceSTTBtn to be initialized and enabled when logging is enabled")
	}
	if lv.coalesceSTTRow == nil || !lv.coalesceSTTRow.Visible() {
		t.Fatal("expected coalesceSTTRow to be visible when fragmented historical STT rows exist")
	}
	lv.SyncLoggingState(false)
	if !lv.coalesceSTTBtn.Disabled() {
		t.Fatal("expected coalesceSTTBtn disabled when logging is disabled")
	}
	lv.SyncLoggingState(true)
	if lv.coalesceSTTBtn.Disabled() {
		t.Fatal("expected coalesceSTTBtn re-enabled when logging is enabled")
	}

	// Second open LogsView subscribed to the same EventLogger must refresh via LiveUpdateReset.
	lv2 := NewLogsView(w, sess)
	defer lv2.Close()
	if lv2.Build() == nil {
		t.Fatal("expected non-nil second LogsView.Build()")
	}
	lv2.showSTTCheck.SetChecked(true)

	lv.showSTTCheck.SetChecked(true)
	// Avoid modal dialog blocking in headless unit test by testing applyHistoricalSTTCoalesce directly with window=nil
	lv.window = nil
	var statusMsg string
	lv.onStatus = func(s string) { statusMsg = s }
	lv.applyHistoricalSTTCoalesce()
	lv.tasks.Wait()
	lv.bus.Flush()
	lv2.tasks.Wait()
	lv2.bus.Flush()

	res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true, KindFilter: "stt"})
	if err != nil || res.TotalCount != 1 {
		t.Fatalf("expected 1 coalesced STT entry after apply, got %+v (err=%v)", res, err)
	}
	if res.Entries[0].RawText != "Testing one two three four." {
		t.Fatalf("unexpected coalesced RawText: %q", res.Entries[0].RawText)
	}
	backups, err := logMgr.ListBackupInfos()
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 automatic backup file created, got %+v (err=%v)", backups, err)
	}
	if !strings.Contains(statusMsg, "Coalesced") || !strings.Contains(statusMsg, "Backup saved:") {
		t.Fatalf("unexpected status message: %q", statusMsg)
	}
	if !logMgr.IsSTTCompacted(ctx) {
		t.Fatal("expected DB-backed IsSTTCompacted=true after compaction")
	}
	if lv.coalesceSTTRow.Visible() {
		t.Fatal("expected coalesceSTTRow to hide once historical compaction ran")
	}
	if card := lv.BuildStorageMaintenanceCard(); card == nil {
		t.Fatal("expected non-nil BuildStorageMaintenanceCard")
	}
	lv.tasks.Wait()
	lv.bus.Flush()
	if lv.coalesceSTTRow.Visible() {
		t.Fatal("expected coalesceSTTRow to stay hidden when rebuilding Storage & Database Maintenance")
	}

	var lv2Count int
	var lv2Entries []eventlog.Entry
	lv2.bus.RunUI(func() {
		lv2Count = lv2.totalCount
		lv2Entries = slices.Clone(lv2.entries)
	})
	if lv2Count != 1 || len(lv2Entries) != 1 || lv2Entries[0].RawText != "Testing one two three four." {
		t.Fatalf("expected second LogsView to refresh via LiveUpdateReset, got count=%d entries=%+v", lv2Count, lv2Entries)
	}

	// Restoring the pre-compaction backup clears IsSTTCompacted and restores coalesceSTTRow visibility.
	if err := logMgr.RestoreBackup(backups[0].Path); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	lv.tasks.Wait()
	lv.bus.Flush()
	if logMgr.IsSTTCompacted(ctx) {
		t.Fatal("expected IsSTTCompacted=false after restoring pre-compaction backup")
	}
	var coalesceVisible bool
	lv.bus.RunUI(func() { coalesceVisible = lv.coalesceSTTRow.Visible() })
	if !coalesceVisible {
		t.Fatal("expected coalesceSTTRow visible again after restoring fragmented backup")
	}
}

func TestLogsViewInactiveTabTextQueryRefreshesOnLiveUpdate(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()
	w := testApp.NewWindow("logs-inactive-query")
	defer w.Close()

	ctx := context.Background()
	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
	defer func() { _ = logMgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = true
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	if lv.Build() == nil {
		t.Fatal("expected non-nil LogsView.Build()")
	}
	lv.SetTabActive(true)
	lv.showSTTCheck.SetChecked(true)
	lv.textSearchEntry.SetText("second")
	lv.RefreshQuery()

	now := time.Now().UTC()
	if err := logMgr.Append(ctx, &eventlog.Entry{
		ID:         "stt-inactive-1",
		CreatedAt:  now,
		UpdatedAt:  now,
		Platform:   "stt",
		Kind:       "stt",
		RawText:    "first",
		SourceLang: "en",
		Outcome:    eventlog.OutcomeSTT,
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	// Tab goes inactive; LiveUpdateUpdate adds matching keyword "second"
	lv.SetTabActive(false)
	if err := logMgr.UpdateContent(ctx, "stt-inactive-1", eventlog.ContentUpdate{
		RawText:    "first second",
		SourceLang: "en",
		UpdatedAt:  now.Add(time.Second),
	}); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	var emptyWhileInactive bool
	lv.bus.RunUI(func() {
		emptyWhileInactive = len(lv.entries) == 0 && lv.queryDirty
	})
	if !emptyWhileInactive {
		t.Fatalf("expected queryDirty=true and empty filtered list while tab is inactive")
	}

	// Reactivating tab must re-query and show the updated matching entry
	lv.SetTabActive(true)
	var gotCount int
	var gotEntries []eventlog.Entry
	lv.bus.RunUI(func() {
		gotCount = lv.totalCount
		gotEntries = slices.Clone(lv.entries)
	})
	if gotCount != 1 || len(gotEntries) != 1 || gotEntries[0].RawText != "first second" {
		t.Fatalf("expected reactivated tab to re-query and show 'first second', got count=%d entries=%+v", gotCount, gotEntries)
	}
}

func TestPushInMemoryEntryTruncatesOversizedSliceAndClearsCaches(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Oversized Push Test")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	lv.Build()
	lv.SetTabActive(false)

	const initialLen = 200
	entries := make([]eventlog.Entry, initialLen)
	for i := range initialLen {
		id := fmt.Sprintf("hist-%d", i)
		entries[i] = eventlog.Entry{ID: id, RawText: id, CreatedAt: time.Now()}
		lv.heightCache[id] = 28
		lv.showOriginalByID[id] = true
	}
	lv.entries = entries

	lv.PushInMemoryEntry(eventlog.Entry{ID: "new-0", RawText: "newest", CreatedAt: time.Now()})

	lv.bus.RunUI(func() {
		if len(lv.entries) != maxLiveTailRows {
			t.Fatalf("expected len(entries)=%d after truncating oversized slice, got %d", maxLiveTailRows, len(lv.entries))
		}
		if lv.entries[0].ID != "new-0" {
			t.Fatalf("expected newest entry at index 0, got %q", lv.entries[0].ID)
		}
		if lv.entries[maxLiveTailRows-1].ID != fmt.Sprintf("hist-%d", maxLiveTailRows-2) {
			t.Fatalf("expected oldest kept entry hist-%d, got %q", maxLiveTailRows-2, lv.entries[maxLiveTailRows-1].ID)
		}
		// Kept entries remain cached; every displaced entry (hist-149..hist-199) is evicted.
		if _, ok := lv.heightCache["hist-0"]; !ok {
			t.Fatalf("expected kept entry hist-0 heightCache to remain")
		}
		for i := maxLiveTailRows - 1; i < initialLen; i++ {
			id := fmt.Sprintf("hist-%d", i)
			if _, ok := lv.heightCache[id]; ok {
				t.Fatalf("expected displaced entry %s evicted from heightCache", id)
			}
			if _, ok := lv.showOriginalByID[id]; ok {
				t.Fatalf("expected displaced entry %s evicted from showOriginalByID", id)
			}
		}
	})
}

func TestLiveLogCardOBSOverlayBadge(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.WebSocket.ChatOverlayEnabled = false
	cfg.WebSocket.ChatOverlayPresetID = "default-latest-session"

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	w := testApp.NewWindow("OBS Overlay Badge Test")
	defer w.Close()

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetSession(sess)
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) { return nil, nil })
	_ = sv.Build()
	sv.EnsureTabBuilt(sv.obsTabItem)

	lv := sv.logsView
	if lv == nil {
		lv = NewLogsView(w, sess)
		sv.logsView = lv
	}
	_ = lv.Build()

	var findCard func(obj fyne.CanvasObject, title string) *SectionCard
	findCard = func(obj fyne.CanvasObject, title string) *SectionCard {
		if card, ok := obj.(*SectionCard); ok && card.Title == title {
			return card
		}
		if box, ok := obj.(*liveLogCardBox); ok {
			return findCard(box.child, title)
		}
		if c, ok := obj.(*fyne.Container); ok {
			for _, child := range c.Objects {
				if found := findCard(child, title); found != nil {
					return found
				}
			}
		}
		return nil
	}
	findCardByTitle := func(title string) *SectionCard {
		return findCard(lv.liveLogsCardsBox, title)
	}

	// 1. Disabled overlay: no card shows the OBS Chat Overlay badge
	c1 := findCardByTitle("Latest Session")
	c2 := findCardByTitle("All Events")
	if c1 == nil || c2 == nil {
		t.Fatalf("expected both default Live Log cards, got c1=%v c2=%v", c1, c2)
	}
	if c1.HeaderRight != nil || c2.HeaderRight != nil {
		t.Fatalf("expected no OBS Chat Overlay badge when ChatOverlayEnabled=false")
	}

	// 2. Enabling via Settings checkbox moves badge onto Latest Session without manual refresh
	sv.wsChatOverlayCheck.SetChecked(true)
	c1 = findCardByTitle("Latest Session")
	c2 = findCardByTitle("All Events")
	if c1.HeaderRight == nil || c1.AccentColor != colorSuccessGreen {
		t.Fatalf("expected Latest Session card to show OBS Chat Overlay badge and green accent")
	}
	if c2.HeaderRight != nil || c2.AccentColor == colorSuccessGreen {
		t.Fatalf("expected All Events card NOT to show OBS Chat Overlay badge")
	}

	// 3. Switching preset via Settings dropdown moves badge immediately without manual refresh
	sv.wsChatOverlayPresetSelect.SetSelected("All Events")
	c1 = findCardByTitle("Latest Session")
	c2 = findCardByTitle("All Events")
	if c1.HeaderRight != nil || c1.AccentColor == colorSuccessGreen {
		t.Fatalf("expected Latest Session card badge cleared after switch")
	}
	if c2.HeaderRight == nil || c2.AccentColor != colorSuccessGreen {
		t.Fatalf("expected All Events card to show OBS Chat Overlay badge after switch")
	}

	// 4. Disabling via Settings checkbox clears all badges
	sv.wsChatOverlayCheck.SetChecked(false)
	c1 = findCardByTitle("Latest Session")
	c2 = findCardByTitle("All Events")
	if c1.HeaderRight != nil || c2.HeaderRight != nil {
		t.Fatalf("expected all badges cleared when ChatOverlayEnabled=false")
	}
}
