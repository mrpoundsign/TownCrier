package ui

import (
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestSettingsSearchIndexDiscoveryAndRanking(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.Translation.Enabled = false
	cfg.SetVoiceDetectionEnabled(false)
	cfg.VoiceSubtitles.Enabled = false

	view, _, w, cleanup := newSidebarTestSettingsView(t, cfg)
	defer cleanup()

	twitchTab := NewTwitchTabView(w, view.session)
	view.SetPlatformTabs(twitchTab, nil, nil, nil)
	_ = view.Build()

	idx := view.buildSettingsSearchIndex()
	if len(idx) == 0 {
		t.Fatal("expected non-empty settings search index")
	}

	hasMatch := func(section, subsection, settingSubstr string) bool {
		for _, e := range idx {
			if section != "" && !strings.EqualFold(e.Section, section) {
				continue
			}
			if subsection != "" && !strings.EqualFold(e.Subsection, subsection) {
				continue
			}
			if strings.Contains(strings.ToLower(e.Setting), strings.ToLower(settingSubstr)) {
				return true
			}
		}
		return false
	}

	if !hasMatch("Rules & Safety", "Bot Filtering", "Ignore Broadcaster / Streamer Self-Chat") {
		t.Fatal("expected Ignore Broadcaster setting in Rules & Safety › Bot Filtering")
	}
	if !hasMatch("Rules & Safety", "Chat Rules", "Allow @ mentions to broadcaster") {
		t.Fatal("expected Allow @ mentions to broadcaster in Rules & Safety › Chat Rules")
	}
	if !hasMatch("General", "Display & Appearance", "UI Scale") {
		t.Fatal("expected UI Scale in General › Display & Appearance")
	}
	if !hasMatch("General", "Features & Services", "Keep in system tray on close") {
		t.Fatal("expected Keep in system tray on close in General › Features & Services")
	}
	if !hasMatch("General", "Features & Services", "Start minimized to system tray") {
		t.Fatal("expected Start minimized to system tray in General › Features & Services")
	}
	if !hasMatch("Twitch", "Connection & Read Rules", "Role Gated") {
		t.Fatal("expected Twitch Role Gated in Twitch › Connection & Read Rules")
	}
	if hasMatch("Translation", "", "") {
		t.Fatal("expected disabled Translation tab to be excluded from search index")
	}
	if hasMatch("Subtitles", "", "") {
		t.Fatal("expected disabled Subtitles tab to be excluded from search index")
	}
	if hasMatch("Speech Recognition", "Whisper Engine", "Whisper") {
		t.Fatal("expected hidden Whisper Engine card to be excluded when Voice Detection is disabled")
	}
	if !hasMatch("Audio & Devices", "Input", "Microphone Input") {
		t.Fatal("expected canonical Microphone Input in Audio & Devices › Input")
	}
	if !hasMatch("Audio & Devices", "Output", "Output Device") {
		t.Fatal("expected canonical Output Device in Audio & Devices › Output")
	}
	if !hasMatch("Audio & Devices", "Sounds & Alerts", "Wake Beep") && !hasMatch("Audio & Devices", "Sounds & Alerts", "Sounds & Alert Chimes") {
		t.Fatal("expected canonical Sounds & Alerts entries in Audio & Devices › Sounds & Alerts")
	}

	// Ranking checks
	broadcasterMatches := rankSettingsSearchEntries(idx, "broadcaster", 12)
	if len(broadcasterMatches) < 2 {
		t.Fatalf("expected at least 2 matches for 'broadcaster', got %d", len(broadcasterMatches))
	}
	foundIgnore := false
	foundMention := false
	for _, m := range broadcasterMatches {
		if strings.Contains(strings.ToLower(m.Setting), "ignore broadcaster") {
			foundIgnore = true
		}
		if strings.Contains(strings.ToLower(m.Setting), "allow @ mentions to broadcaster") {
			foundMention = true
		}
	}
	if !foundIgnore || !foundMention {
		t.Fatalf("expected both ignore broadcaster and allow @ mentions in matches, got %+v", broadcasterMatches)
	}

	// Synonym matching ("gpu" -> DirectML / GPU Acceleration, "obs token" -> Auth Token)
	gpuMatches := rankSettingsSearchEntries(idx, "directml", 12)
	if len(gpuMatches) == 0 {
		t.Fatal("expected synonym match for 'directml'")
	}

	obsTokenMatches := rankSettingsSearchEntries(idx, "obs token", 12)
	if len(obsTokenMatches) == 0 {
		t.Fatal("expected multi-token match for 'obs token'")
	}

	twitchRoleMatches := rankSettingsSearchEntries(idx, "twitch role", 12)
	if len(twitchRoleMatches) == 0 || !strings.EqualFold(twitchRoleMatches[0].Section, "Twitch") {
		t.Fatalf("expected top match for 'twitch role' in Twitch section, got %+v", twitchRoleMatches)
	}

	if none := rankSettingsSearchEntries(idx, "nonexistentxyzsetting", 12); len(none) != 0 {
		t.Fatalf("expected 0 matches for unknown query, got %d", len(none))
	}
}

func TestSettingsSearchJumpAndHighlight(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.Translation.Enabled = false

	view, _, w, cleanup := newSidebarTestSettingsView(t, cfg)
	defer cleanup()

	var scheduledClear func()
	var scheduledDur time.Duration
	view.searchScheduleTimer = func(d time.Duration, fn func()) *time.Timer {
		scheduledDur = d
		scheduledClear = fn
		return nil
	}
	twitchTab := NewTwitchTabView(w, view.session)
	view.SetPlatformTabs(twitchTab, nil, nil, nil)

	root := view.Build()
	w.SetContent(root)
	w.Show()
	w.Resize(fyne.NewSize(1280, 800))
	fyne.DoAndWait(func() {})

	// Type "ignore broadcaster" into the search entry
	test.Type(view.settingsSearchEntry, "ignore broadcaster")
	fyne.DoAndWait(func() {})

	if !view.settingsSearchOverlay.Visible() {
		t.Fatal("expected search overlay to be visible after typing query")
	}
	if len(view.settingsSearchMatches) == 0 {
		t.Fatal("expected matches for 'ignore broadcaster'")
	}

	// Click first result row -> should jump to Rules & Safety › Bot Filtering and highlight botsCard
	test.Tap(view.settingsSearchRows[0])
	fyne.DoAndWait(func() {})

	if view.settingsSearchOverlay.Visible() {
		t.Fatal("expected search overlay to dismiss after selecting a result")
	}
	if view.subTabs.Selected() != view.rulesTabItem {
		t.Fatalf("expected Rules & Safety tab selected, got %v", view.subTabs.Selected().Text)
	}
	if view.rulesPanel.activeIdx != 2 {
		t.Fatalf("expected Bot Filtering subsection (index 2) active, got %d", view.rulesPanel.activeIdx)
	}
	highlighted := view.searchHighlightedCard
	if highlighted == nil || !highlighted.Highlighted {
		t.Fatal("expected target SectionCard to be highlighted after jump")
	}
	if scheduledClear == nil || scheduledDur != settingsSearchHighlightDefault {
		t.Fatalf("expected highlight auto-clear timer scheduled for %v, got dur=%v fn=%v", settingsSearchHighlightDefault, scheduledDur, scheduledClear != nil)
	}

	// Firing the scheduled clear callback turns off the highlight cleanly
	scheduledClear()
	fyne.DoAndWait(func() {})
	if view.searchHighlightedCard != nil || highlighted.Highlighted {
		t.Fatal("expected card highlight to clear when scheduled callback runs")
	}

	// Disabled features (Translation while off) are excluded from search results
	view.settingsSearchEntry.SetText("target language")
	fyne.DoAndWait(func() {})
	if len(view.settingsSearchMatches) != 0 {
		t.Fatalf("expected 0 matches for 'target language' when Translation is disabled, got %+v", view.settingsSearchMatches)
	}

	// Jumping to Twitch › Features & Alerts works
	view.settingsSearchEntry.SetText("Twitch")
	fyne.DoAndWait(func() {})
	var twitchIdx = -1
	for i, m := range view.settingsSearchMatches {
		if strings.EqualFold(m.Section, "Twitch") && strings.EqualFold(m.Subsection, "Features & Alerts") {
			twitchIdx = i
			break
		}
	}
	if twitchIdx < 0 {
		view.settingsSearchEntry.SetText("Channel Point")
		fyne.DoAndWait(func() {})
		for i, m := range view.settingsSearchMatches {
			if strings.EqualFold(m.Section, "Twitch") && strings.EqualFold(m.Subsection, "Features & Alerts") {
				twitchIdx = i
				break
			}
		}
	}
	if twitchIdx < 0 {
		t.Fatal("expected to find Twitch › Features & Alerts search match")
	}
	test.Tap(view.settingsSearchRows[twitchIdx])
	fyne.DoAndWait(func() {})
	if view.subTabs.Selected() != view.twitchSettingsItem {
		t.Fatalf("expected Twitch tab selected, got %v", view.subTabs.Selected().Text)
	}
	if twitchTab.panel.activeIdx != 1 {
		t.Fatalf("expected Twitch Features & Alerts subsection (index 1) active, got %d", twitchTab.panel.activeIdx)
	}
}

func TestSettingsSearchKeyboardNavigation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true

	view, _, w, cleanup := newSidebarTestSettingsView(t, cfg)
	defer cleanup()

	root := view.Build()
	w.SetContent(root)
	w.Show()
	w.Resize(fyne.NewSize(1280, 800))
	fyne.DoAndWait(func() {})

	view.FocusSearch()
	test.Type(view.settingsSearchEntry, "bot")
	fyne.DoAndWait(func() {})

	if !view.settingsSearchOverlay.Visible() || len(view.settingsSearchMatches) < 2 {
		t.Fatalf("expected visible dropdown with >=2 matches for 'bot', got visible=%v len=%d", view.settingsSearchOverlay.Visible(), len(view.settingsSearchMatches))
	}
	if view.settingsSearchSelectedIdx != 0 {
		t.Fatalf("expected initial selected index 0, got %d", view.settingsSearchSelectedIdx)
	}

	view.settingsSearchEntry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyDown})
	if view.settingsSearchSelectedIdx != 1 {
		t.Fatalf("expected selected index 1 after KeyDown, got %d", view.settingsSearchSelectedIdx)
	}

	view.settingsSearchEntry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyUp})
	if view.settingsSearchSelectedIdx != 0 {
		t.Fatalf("expected selected index 0 after KeyUp, got %d", view.settingsSearchSelectedIdx)
	}

	// First Escape hides dropdown without clearing text; second Escape clears text
	view.settingsSearchEntry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyEscape})
	if view.settingsSearchOverlay.Visible() {
		t.Fatal("expected first Escape to hide search overlay")
	}
	if view.settingsSearchEntry.Text != "bot" {
		t.Fatalf("expected text preserved after first Escape, got %q", view.settingsSearchEntry.Text)
	}
	view.settingsSearchEntry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyEscape})
	if view.settingsSearchEntry.Text != "" {
		t.Fatalf("expected second Escape to clear text, got %q", view.settingsSearchEntry.Text)
	}

	// Type "ignore broadcaster" and hit Enter -> jumps to Rules & Safety › Bot Filtering
	test.Type(view.settingsSearchEntry, "ignore broadcaster")
	fyne.DoAndWait(func() {})
	view.settingsSearchEntry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
	fyne.DoAndWait(func() {})

	if view.settingsSearchOverlay.Visible() {
		t.Fatal("expected Enter to dismiss overlay")
	}
	if view.subTabs.Selected() != view.rulesTabItem {
		t.Fatalf("expected Enter to jump to Rules & Safety, got %v", view.subTabs.Selected().Text)
	}
}

func TestSettingsViewIgnoreBroadcasterToggleAndSync(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Bots.IgnoreBroadcaster = false

	view, sess, w, cleanup := newSidebarTestSettingsView(t, cfg)
	defer cleanup()

	root := view.Build()
	view.EnsureTabBuilt(view.rulesTabItem)
	w.SetContent(root)
	w.Show()
	w.Resize(fyne.NewSize(1280, 800))
	fyne.DoAndWait(func() {})

	if view.ignoreBroadcasterCheck == nil {
		t.Fatal("expected ignoreBroadcasterCheck to be initialized")
	}
	if view.ignoreBroadcasterCheck.Checked {
		t.Fatal("expected ignoreBroadcasterCheck unchecked initially")
	}

	test.Tap(view.ignoreBroadcasterCheck)
	fyne.DoAndWait(func() {})

	if !sess.Config().Bots.IgnoreBroadcaster {
		t.Fatal("expected tapping ignoreBroadcasterCheck to persist Bots.IgnoreBroadcaster=true")
	}

	// SyncFromConfig updates checkbox from external config change
	_ = sess.UpdateConfig(func(c *config.Config) {
		c.Bots.IgnoreBroadcaster = false
	})
	view.cfg = sess.Config()
	view.SyncFromConfig()
	fyne.DoAndWait(func() {})
	if view.ignoreBroadcasterCheck.Checked {
		t.Fatal("expected SyncFromConfig to uncheck ignoreBroadcasterCheck")
	}
}
