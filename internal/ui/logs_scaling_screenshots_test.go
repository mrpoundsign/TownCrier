package ui

import (
	"context"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func captureLogsShotPNG(t *testing.T, w fyne.Window, sz fyne.Size, outPath string) {
	t.Helper()
	w.Resize(sz)
	time.Sleep(80 * time.Millisecond)
	if w.Canvas() != nil && w.Canvas().Content() != nil {
		w.Canvas().Content().Refresh()
	}
	time.Sleep(60 * time.Millisecond)

	img := w.Canvas().Capture()
	if img == nil {
		t.Fatalf("Canvas().Capture() returned nil for %s", outPath)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(outPath), err)
	}
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create %s: %v", outPath, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			t.Errorf("close %s: %v", outPath, closeErr)
		}
	}()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode png %s: %v", outPath, err)
	}
}

func TestCaptureLogsScalingScreenshots(t *testing.T) {
	outDir := os.Getenv("LOGS_SCREENSHOT_DIR")
	if outDir == "" {
		t.Skip("set LOGS_SCREENSHOT_DIR to capture headless logs scaling screenshots")
	}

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
	mgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
	}, backend)
	mgr.SetEnabled(true)
	sess.SetEventLogger(mgr)

	ctx := context.Background()
	t1 := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	s1, err := backend.StartSession(ctx, t1, "twitch", "pixelstreamer")
	if err != nil {
		t.Fatalf("StartSession 1: %v", err)
	}
	_ = backend.EndSession(ctx, s1.ID, t1.Add(1*time.Hour))

	t2 := time.Now().UTC().Truncate(time.Second).Add(-30 * time.Minute)
	s2, err := backend.StartSession(ctx, t2, "twitch", "pixelstreamer")
	if err != nil {
		t.Fatalf("StartSession 2: %v", err)
	}

	// Seed 125 older background messages across Session 1 so pagination (Page 1 of 3) & chunked load-more are exercised.
	for i := range 125 {
		_ = mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("hist-ev-%03d", i),
			SessionID:     s1.ID,
			CreatedAt:     t1.Add(time.Duration(i) * 15 * time.Second),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "message",
			UserID:        fmt.Sprintf("u-hist-%d", i),
			UserName:      fmt.Sprintf("viewer_%03d", i),
			DisplayName:   fmt.Sprintf("Viewer_%03d", i),
			RawText:       fmt.Sprintf("Earlier stream chat message #%d cheering on the run!", i),
			VoiceID:       "supertonic:f1",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		})
	}

	// Seed rich current-session rows showcasing every column variant, badge, pill, emote, translation, and TTS state.
	cache := NewEmoteCache(t.TempDir(), nil)
	defer cache.Close()
	cache.Put("https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0", resPlatformTwitch)

	featured := []eventlog.Entry{
		{
			ID:            "feat-1-filtered",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(1 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "message",
			UserID:        "u-filt",
			UserName:      "lurker_99",
			DisplayName:   "Lurker99",
			RawText:       "!commands",
			PassedFilters: false,
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedBotCommand,
			OutcomeDetail: "Bot command prefix",
		},
		{
			ID:            "feat-2-muted",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(2 * time.Minute),
			Platform:      "kick",
			Channel:       "pixelstreamer",
			Kind:          "message",
			UserID:        "u-mod",
			UserName:      "commandcentermoderator",
			DisplayName:   "CommandCenterModerator",
			Roles:         []string{"moderator", "subscriber"},
			RawText:       "Hold on, panic mute cleared that queue item cleanly.",
			VoiceID:       "am_adam",
			PassedFilters: true,
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedPanic,
		},
		{
			ID:            "feat-3-tiktok-gift",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(3 * time.Minute),
			Platform:      "tiktok",
			Channel:       "@pixelstreamer",
			Kind:          "gift",
			IsPaidOrEvent: true,
			UserID:        "u-tt",
			UserName:      "tiktok_supporter",
			DisplayName:   "TikTokSupporter",
			Roles:         []string{"subscriber"},
			ItemName:      "Galaxy",
			Amount:        1000,
			Currency:      "Diamonds",
			RawText:       "Sent a Galaxy! Keep crushing it!",
			VoiceID:       "supertonic:f2",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:             "feat-4-translated",
			SessionID:      s2.ID,
			CreatedAt:      t2.Add(4 * time.Minute),
			Platform:       "youtube",
			Channel:        "@PixelStreamer",
			Kind:           "super_chat",
			IsPaidOrEvent:  true,
			UserID:         "u-yt",
			UserName:       "carlos_gaming",
			DisplayName:    "CarlosGaming",
			Roles:          []string{"vip", "subscriber"},
			Amount:         25,
			Currency:       "USD",
			RawText:        "¡Increíble jugada hoy!",
			TranslatedText: "Incredible play today!",
			SourceLang:     "es",
			VoiceID:        "supertonic:m2",
			PassedFilters:  true,
			Spoken:         true,
			Outcome:        eventlog.OutcomeSpoken,
		},
		{
			ID:            "feat-5-queued-cheer",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(5 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "cheer",
			IsPaidOrEvent: true,
			UserID:        "u-cheer",
			UserName:      "therealpixelknight_ttv",
			DisplayName:   "TheRealPixelKnight_TTV",
			Roles:         []string{"broadcaster", "moderator", "subscriber"},
			Amount:        500,
			Currency:      "BITS",
			RawText:       "Cheer500 That boss comeback was unreal Kappa",
			Emotes:        []chat.EmoteSpan{{Start: 39, End: 44, ID: "25", Name: "Kappa"}},
			VoiceID:       "af_bella",
			PassedFilters: true,
			Spoken:        false,
			Outcome:       eventlog.OutcomeQueued,
		},
		{
			ID:            "feat-6-speaking",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(6 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "sub",
			IsPaidOrEvent: true,
			UserID:        "u-sub",
			UserName:      "mira_k",
			DisplayName:   "MiraK",
			Roles:         []string{"vip", "subscriber"},
			SubTier:       "Tier 1",
			Months:        12,
			RawText:       "One full year of streams! Love the audio setup!",
			VoiceID:       "supertonic:f1",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "feat-7-follow-badges",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(7 * time.Minute),
			Platform:      "tiktok",
			Channel:       "@pixelstreamer",
			Kind:          "follow",
			IsPaidOrEvent: true,
			UserID:        "u-follow",
			UserName:      "draya_tt",
			DisplayName:   "Draya",
			Roles:         []string{"subscriber"},
			RawText:       "Followed the channel",
			VoiceID:       "supertonic:f1",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "feat-8-long-multiline",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(8 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "message",
			UserID:        "u-mark",
			UserName:      "mastermark182",
			DisplayName:   "MasterMark182",
			RawText:       "etg and adrenaline boost hp regen, removed pain and zagustin stops and prevents bleeds for 3 minutes straight in tough raids!",
			VoiceID:       "supertonic:m1",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "feat-9-long-url",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(9 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "message",
			UserID:        "u-url",
			UserName:      "clip_linker",
			DisplayName:   "ClipLinker",
			RawText:       "https://clips.twitch.tv/VeryLongUnbrokenClipIdentifierPathSegmentForHorizontalOverflowTesting1234567890",
			VoiceID:       "supertonic:f2",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "feat-10-long-emote",
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(10 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "message",
			UserID:        "u-em-long",
			UserName:      "emote_long",
			DisplayName:   "EmoteLong",
			RawText:       "Kappa SuperLongUnbrokenChatterWordThatShouldWrapCleanlyInsideColumn1234567890 Kappa",
			Emotes:        []chat.EmoteSpan{{Start: 0, End: 5, ID: "25", Name: "Kappa"}, {Start: 78, End: 83, ID: "25", Name: "Kappa"}},
			VoiceID:       "supertonic:f1",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
	}
	for i := range featured {
		e := featured[i]
		if err := mgr.Append(ctx, &e); err != nil {
			t.Fatalf("Append featured %s: %v", e.ID, err)
		}
	}

	// Capture pop-out Live Log window at 100%, 150%, 200%, 300% across 860x514 and 1280x720
	for _, pct := range []int{100, 150, 200, 300} {
		for _, sz := range []fyne.Size{
			fyne.NewSize(860, 514),
			fyne.NewSize(1280, 720),
		} {
			if pct == 150 && sz.Width != 860 {
				continue
			}
			popWin := testApp.NewWindow(fmt.Sprintf("Live Log %dx%d %d%%", int(sz.Width), int(sz.Height), pct))
			popView := NewLogsView(popWin, sess)
			popView.SetEmoteCache(cache)
			preset := config.LiveLogPreset{
				ID:          fmt.Sprintf("shot-%dx%d-%d", int(sz.Width), int(sz.Height), pct),
				Name:        "All Events",
				SessionMode: "all",
				HideBots:    true,
				ShowSummary: true,
				Platform:    platformOptionAll,
				EventType:   eventTypeAll,
				Outcome:     outcomeLabelAll,
				ChatScale:   pct,
			}
			popWin.SetContent(popView.buildZeroChrome(preset))
			popView.SetActiveSpeakingID("feat-6-speaking")
			popWin.Show()

			fname := fmt.Sprintf("popout-%dx%d-%dpct.png", int(sz.Width), int(sz.Height), pct)
			captureLogsShotPNG(t, popWin, sz, filepath.Join(outDir, fname))
			popView.Close()
			popWin.Close()
		}
	}

	// Capture Search History with pagination controls at 1280x720
	mainWin := testApp.NewWindow("Search History Pagination")
	mainView := NewLogsView(mainWin, sess)
	mainView.SetEmoteCache(cache)
	mainWin.SetContent(mainView.Build())
	mainView.subTabs.SelectIndex(1)
	mainView.RefreshQuery()
	mainView.SetActiveSpeakingID("feat-6-speaking")
	mainWin.Show()
	captureLogsShotPNG(t, mainWin, fyne.NewSize(1280, 720), filepath.Join(outDir, "search-history-pagination.png"))

	// Seed 15 messages for a chatter and capture Chatter Moderation modal at 860x514 and 1280x720
	for i := range 15 {
		_ = mgr.Append(ctx, &eventlog.Entry{
			ID:            fmt.Sprintf("mod-hist-%02d", i),
			SessionID:     s2.ID,
			CreatedAt:     t2.Add(time.Duration(10+i) * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "message",
			UserID:        "u-mod-target",
			UserName:      "dark_3rd_dimension",
			DisplayName:   "Dark_3rd_Dimension",
			Roles:         []string{"vip", "subscriber"},
			RawText:       fmt.Sprintf("Sample chatter message #%d testing moderation modal history layout and scrolling.", i+1),
			VoiceID:       "supertonic:m1",
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		})
	}
	targetEntry := eventlog.Entry{
		ID:            "mod-hist-14",
		SessionID:     s2.ID,
		CreatedAt:     t2.Add(24 * time.Minute),
		Platform:      "twitch",
		Channel:       "#pixelstreamer",
		Kind:          "message",
		UserID:        "u-mod-target",
		UserName:      "dark_3rd_dimension",
		DisplayName:   "Dark_3rd_Dimension",
		Roles:         []string{"vip", "subscriber"},
		RawText:       "Sample chatter message #15 testing moderation modal history layout and scrolling.",
		VoiceID:       "supertonic:m1",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}

	mainDlg := mainView.openUserModerationModal(targetEntry)
	captureLogsShotPNG(t, mainWin, fyne.NewSize(1280, 720), filepath.Join(outDir, "chatter-mod-modal-1280x720.png"))
	if mainDlg != nil {
		mainDlg.Hide()
	}
	mainView.Close()
	mainWin.Close()

	popModWin := testApp.NewWindow("Popout Chatter Modal 860x514")
	popModView := NewLogsView(popModWin, sess)
	popModView.SetEmoteCache(cache)
	popModWin.SetContent(popModView.buildZeroChrome(config.LiveLogPreset{
		ID:          "mod-pop-860",
		Name:        "All Events",
		SessionMode: "all",
		HideBots:    true,
		ShowSummary: true,
		ChatScale:   100,
	}))
	popModWin.Show()
	popModWin.Resize(fyne.NewSize(860, 514))
	popDlg := popModView.openUserModerationModal(targetEntry)
	captureLogsShotPNG(t, popModWin, fyne.NewSize(860, 514), filepath.Join(outDir, "chatter-mod-modal-860x514.png"))
	if popDlg != nil {
		popDlg.Hide()
	}
	popModView.Close()
	popModWin.Close()
}
