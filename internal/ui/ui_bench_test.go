package ui

import (
	"fmt"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func newBenchmarkConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.WindowWidth = 1280
	cfg.WindowHeight = 880
	cfg.TTS.Enabled = true
	cfg.TTS.EnabledModels = []string{tts.ModelSupertonic, tts.ModelKokoro}
	cfg.Logging.Enabled = true
	cfg.Bot.Enabled = true
	cfg.Plugins.Enabled = false

	for _, plat := range []string{"twitch", "youtube", "tiktok", "kick"} {
		p := cfg.Platforms[plat]
		p.Enabled = true
		p.EverEnabled = true
		p.AccountName = "bench_" + plat
		cfg.Platforms[plat] = p
	}

	cfg.Viewers = make(map[string]config.ViewerConfig, 30)
	platforms := []string{"twitch", "youtube", "kick", "tiktok"}
	for i := range 30 {
		plat := platforms[i%len(platforms)]
		user := fmt.Sprintf("viewer_%03d", i)
		cfg.Viewers[config.ViewerKey(plat, user)] = config.ViewerConfig{
			Platform: plat,
			UserID:   user,
			Accounts: []config.ViewerAccount{{Platform: plat, UserID: user}},
			Voice:    tts.DefaultVoiceID,
			Speed:    1.0 + float32(i%5)*0.05,
			Nickname: fmt.Sprintf("Nick%d", i),
			Allowed:  i%7 == 0,
			Ignored:  i%11 == 0,
		}
	}

	cfg.Bot = newBenchmarkBotConfig(20)
	config.NormalizeBotAutomationConfig(&cfg.Bot)
	return cfg
}

func newBenchmarkBotConfig(actionCount int) config.BotAutomationConfig {
	groups := []string{"Community", "OBS Scenes", "Alerts", "Moderation", "Fun"}
	actions := make([]config.BotActionDef, 0, actionCount)
	for i := range actionCount {
		grp := groups[i%len(groups)]
		actID := fmt.Sprintf("bench-act-%02d", i)
		actions = append(actions, config.BotActionDef{
			ID:      actID,
			Name:    fmt.Sprintf("Action %02d (%s)", i, grp),
			Group:   grp,
			QueueID: "default",
			Enabled: i%6 != 0,
			SubActions: []config.BotSubActionDef{
				{
					ID:      actID + "-s1",
					Kind:    "inc_var",
					Enabled: true,
					Scope:   "global_ephemeral",
					Key:     fmt.Sprintf("counter_%d", i),
					Delta:   1,
				},
				{
					ID:             actID + "-s2",
					Kind:           "if_else",
					Enabled:        true,
					LHS:            "%user%",
					Operator:       "neq",
					RHS:            "",
					ThenSubActions: []config.BotSubActionDef{{ID: actID + "-s2-t1", Kind: "speak_tts", Enabled: true, Text: "Hello %user%!"}},
					ElseSubActions: []config.BotSubActionDef{{ID: actID + "-s2-e1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "Fallback"}},
				},
				{
					ID:       actID + "-s3",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     fmt.Sprintf("Executed action %d for %%user%%", i),
				},
			},
		})
	}

	cmds := make([]config.BotCommandDef, 0, 15)
	for i := range 15 {
		cmds = append(cmds, config.BotCommandDef{
			ID:       fmt.Sprintf("bench-cmd-%02d", i),
			Name:     fmt.Sprintf("Command %02d", i),
			Trigger:  fmt.Sprintf("!cmd%02d", i),
			Enabled:  true,
			ActionID: actions[i%len(actions)].ID,
		})
	}

	triggers := make([]config.BotTriggerDef, 0, 10)
	for i := range 10 {
		triggers = append(triggers, config.BotTriggerDef{
			ID:        fmt.Sprintf("bench-trig-%02d", i),
			Name:      fmt.Sprintf("Trigger %02d", i),
			Enabled:   true,
			Source:    "platform_event",
			EventKind: "follow",
			Platform:  "twitch",
			ActionID:  actions[i%len(actions)].ID,
		})
	}

	timers := make([]config.BotTimerDef, 0, 10)
	for i := range 10 {
		timers = append(timers, config.BotTimerDef{
			ID:              fmt.Sprintf("bench-timer-%02d", i),
			Name:            fmt.Sprintf("Timer %02d", i),
			Enabled:         true,
			IntervalSeconds: 600 + i*60,
			ActionID:        actions[i%len(actions)].ID,
		})
	}

	vars := make([]config.BotVariableDef, 0, 20)
	for i := range 20 {
		scope := "global"
		if i%2 == 0 {
			scope = "session"
		}
		vars = append(vars, config.BotVariableDef{
			Name:         fmt.Sprintf("var_%02d", i),
			Scope:        scope,
			Kind:         "string",
			DefaultValue: fmt.Sprintf("value_%02d", i),
		})
	}

	return config.BotAutomationConfig{
		Enabled: true,
		Queues: []config.BotQueueDef{
			{ID: "default", Name: "Default (Blocking)", Blocking: true, MaxPending: 64},
			{ID: "concurrent", Name: "Concurrent", Blocking: false, MaxPending: 128},
		},
		Actions:   actions,
		Commands:  cmds,
		Triggers:  triggers,
		Timers:    timers,
		Variables: vars,
	}
}

func cleanupBenchmarkMainWindow(mw *MainWindow) {
	if mw == nil {
		return
	}
	if mw.hotkeyMgr != nil {
		mw.hotkeyMgr.Close()
	}
	if mw.modeHotkeyMgr != nil {
		mw.modeHotkeyMgr.Close()
	}
	if mw.dashboardTab != nil {
		mw.dashboardTab.Close()
	}
	if mw.chatLogsTab != nil {
		mw.chatLogsTab.Close()
	}
	if mw.settingsTab != nil {
		mw.settingsTab.Close()
	}
	if mw.Window != nil {
		mw.Window.Close()
	}
}

func isolateBenchmarkDefaultEmoteCache(b *testing.B) {
	b.Helper()
	tmpCache := NewEmoteCache(b.TempDir(), nil)
	prev := defaultEmoteCacheOverride.Swap(tmpCache)
	b.Cleanup(func() {
		defaultEmoteCacheOverride.Store(prev)
		tmpCache.Close()
	})
}

func BenchmarkMainWindowBuild(b *testing.B) {
	isolateBenchmarkDefaultEmoteCache(b)
	b.ReportAllocs()
	for range b.N {
		b.StopTimer()
		appObj := test.NewApp()
		cfg := newBenchmarkConfig()
		sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		b.StartTimer()

		mw := NewMainWindow(appObj, sess)
		mw.Window.Resize(fyne.NewSize(1280, 880))

		b.StopTimer()
		cleanupBenchmarkMainWindow(mw)
		_ = sess.Close()
		appObj.Quit()
	}
}

func BenchmarkLogsViewChatBurst200(b *testing.B) {
	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	tmpDir := b.TempDir()
	emoteCache := NewEmoteCache(tmpDir, nil)
	defer emoteCache.Close()
	avatarCache := NewAvatarCache(tmpDir, nil)

	refTime := time.Date(2026, 3, 15, 14, 0, 0, 0, time.UTC)
	platforms := []string{"twitch", "youtube", "kick", "tiktok"}
	entries := make([]eventlog.Entry, 200)
	for i := range entries {
		entries[i] = eventlog.Entry{
			ID:          fmt.Sprintf("burst-%04d", i),
			CreatedAt:   refTime.Add(time.Duration(i) * time.Second),
			Platform:    platforms[i%len(platforms)],
			Kind:        "chat",
			UserID:      fmt.Sprintf("u%d", i%40),
			UserName:    fmt.Sprintf("chatter_%02d", i%40),
			DisplayName: fmt.Sprintf("Chatter_%02d", i%40),
			RawText:     fmt.Sprintf("Chat burst message #%d with some realistic length to exercise wrapping and layout!", i),
			Outcome:     eventlog.OutcomeSpoken,
			Spoken:      true,
		}
	}

	b.ReportAllocs()
	for range b.N {
		b.StopTimer()
		w := appObj.NewWindow("LogsBench")
		lv := NewLogsView(w, sess)
		lv.SetEmoteCache(emoteCache)
		lv.SetAvatarCache(avatarCache)
		w.SetContent(lv.Build())
		w.Resize(fyne.NewSize(1200, 700))
		lv.SetTabActive(true)
		b.StartTimer()

		for i := range entries {
			lv.PushInMemoryEntry(entries[i])
		}

		b.StopTimer()
		lv.Close()
		w.Close()
	}
}

func BenchmarkMainWindowSwitchAllTabs(b *testing.B) {
	isolateBenchmarkDefaultEmoteCache(b)
	appObj := test.NewApp()
	defer appObj.Quit()

	cfg := newBenchmarkConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	mw := NewMainWindow(appObj, sess)
	defer cleanupBenchmarkMainWindow(mw)
	mw.Window.Resize(fyne.NewSize(1280, 880))

	// Warm up one cycle so lazy-built tabs are measured on steady-state switching.
	for _, tab := range []int{TabIndexViewers, TabIndexLogs, TabIndexSettings, TabIndexBot, TabIndexDashboard} {
		mw.SelectTab(tab)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		mw.SelectTab(TabIndexViewers)
		mw.SelectTab(TabIndexLogs)
		mw.SelectTab(TabIndexSettings)
		mw.SelectTab(TabIndexBot)
		mw.SelectTab(TabIndexDashboard)
	}
}

func BenchmarkBotTabRefresh(b *testing.B) {
	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot = newBenchmarkBotConfig(25)
	config.NormalizeBotAutomationConfig(&cfg.Bot)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	w := appObj.NewWindow("BotBench")
	defer w.Close()
	bt := NewBotTabView(w, sess, nil)
	w.SetContent(bt.Build())
	w.Resize(fyne.NewSize(1280, 800))

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		bt.Refresh()
	}
}

func BenchmarkViewersTabRefresh(b *testing.B) {
	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Viewers = make(map[string]config.ViewerConfig, 100)
	platforms := []string{"twitch", "youtube", "kick", "tiktok"}
	for i := range 100 {
		plat := platforms[i%len(platforms)]
		user := fmt.Sprintf("viewer_%03d", i)
		cfg.Viewers[config.ViewerKey(plat, user)] = config.ViewerConfig{
			Platform: plat,
			UserID:   user,
			Accounts: []config.ViewerAccount{{Platform: plat, UserID: user}},
			Voice:    tts.DefaultVoiceID,
			Speed:    1.0,
			Nickname: fmt.Sprintf("Viewer %d", i),
			Allowed:  i%5 == 0,
			Ignored:  i%13 == 0,
		}
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	w := appObj.NewWindow("ViewersBench")
	defer w.Close()
	vt := NewViewersTabView(w, sess)
	w.SetContent(vt.Build())
	w.Resize(fyne.NewSize(1280, 800))

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		vt.refreshTable()
	}
}
