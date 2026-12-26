package eventlog

import (
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestQuerySummaryAddEntryAndClone(t *testing.T) {
	var s QuerySummary

	// 1. Regular chat message, moderation event, and STT entry should be ignored
	s.AddEntry(Entry{Kind: "message", Amount: 50})
	s.AddEntry(Entry{Kind: "moderation", Amount: 10})
	s.AddEntry(Entry{Kind: "stt", Amount: 25})
	if s.TotalSubs != 0 || s.TotalBits != 0 || s.TotalRaids != 0 {
		t.Fatalf("expected non-alert entries to be ignored, got %+v", s)
	}

	// 2. Add various alert types
	s.AddEntry(Entry{Kind: "sub", Platform: "twitch"})
	s.AddEntry(Entry{Kind: "resub", Platform: "twitch"})
	s.AddEntry(Entry{Kind: "gift_sub", Platform: "twitch", Count: 5})
	s.AddEntry(Entry{Kind: "cheer", Platform: "twitch", Amount: 250})
	s.AddEntry(Entry{Kind: "gift", Platform: "kick", Amount: 100})
	s.AddEntry(Entry{Kind: "gift", Platform: "tiktok", Amount: 50})
	s.AddEntry(Entry{Kind: "super_chat", Platform: "youtube", Amount: 25, Currency: "USD"})
	s.AddEntry(Entry{Kind: "superchat", Platform: "youtube", Amount: 10, Currency: "EUR"})
	s.AddEntry(Entry{Kind: "raid", Platform: "twitch", Count: 42})
	s.AddEntry(Entry{Kind: "follow", Platform: "twitch"})
	s.AddEntry(Entry{Kind: "redemption", Platform: "twitch"})

	if s.TotalSubs != 2 {
		t.Errorf("expected 2 subs, got %d", s.TotalSubs)
	}
	if s.TotalGiftSubs != 5 {
		t.Errorf("expected 5 gift subs, got %d", s.TotalGiftSubs)
	}
	if s.TotalBits != 250 {
		t.Errorf("expected 250 bits, got %v", s.TotalBits)
	}
	if s.TotalKicks != 100 {
		t.Errorf("expected 100 kicks, got %v", s.TotalKicks)
	}
	if s.TotalDiamonds != 50 {
		t.Errorf("expected 50 diamonds, got %v", s.TotalDiamonds)
	}
	if s.SuperChatByCurr["USD"] != 25 {
		t.Errorf("expected 25 USD superchat, got %v", s.SuperChatByCurr["USD"])
	}
	if s.SuperChatByCurr["EUR"] != 10 {
		t.Errorf("expected 10 EUR superchat, got %v", s.SuperChatByCurr["EUR"])
	}
	if s.TotalRaids != 1 || s.TotalRaidViewers != 42 {
		t.Errorf("expected 1 raid with 42 viewers, got %d raids / %d viewers", s.TotalRaids, s.TotalRaidViewers)
	}
	if s.TotalFollows != 1 {
		t.Errorf("expected 1 follow, got %d", s.TotalFollows)
	}
	if s.TotalRedemptions != 1 {
		t.Errorf("expected 1 redemption, got %d", s.TotalRedemptions)
	}

	// 3. Test Clone independence
	cloned := s.Clone()
	cloned.SuperChatByCurr["USD"] = 999
	cloned.TotalSubs = 100

	if s.SuperChatByCurr["USD"] != 25 {
		t.Errorf("modifying cloned map mutated original: %v", s.SuperChatByCurr["USD"])
	}
	if s.TotalSubs != 2 {
		t.Errorf("modifying cloned struct mutated original: %d", s.TotalSubs)
	}
}

func TestQuerySummaryGiftCurrencyGuard(t *testing.T) {
	var s QuerySummary

	// TikTok gift (by platform or currency) increments TotalDiamonds
	s.AddEntry(Entry{Kind: "gift", Platform: "tiktok", Amount: 25})
	s.AccumulateRow("gift", "other", "DIAMONDS", 1, 15, 1)
	s.AccumulateRow("gift", "other", "diamond", 1, 10, 1)

	// Kick and YouTube gifts increment their respective totals
	s.AccumulateRow("gift", "kick", "KICKS", 1, 100, 1)
	s.AccumulateRow("gift", "youtube", "JEWELS", 1, 30, 1)
	s.AccumulateRow("gift", "other", "jewel", 1, 12, 1)

	// Unknown / Twitch gift must NOT fall through into TotalDiamonds
	s.AddEntry(Entry{Kind: "gift", Platform: "twitch", Amount: 500, Currency: "USD"})
	s.AccumulateRow("gift", "unknown", "", 1, 999, 999)

	if s.TotalDiamonds != 50 {
		t.Errorf("expected 50 diamonds (TikTok/DIAMONDS only), got %v", s.TotalDiamonds)
	}
	if s.TotalKicks != 100 {
		t.Errorf("expected 100 kicks, got %v", s.TotalKicks)
	}
	if s.TotalJewels != 42 {
		t.Errorf("expected 42 jewels, got %v", s.TotalJewels)
	}
}

func TestFilterFromPresetMatchesCurrentUILabels(t *testing.T) {
	// Every EventType/Outcome label the Live Log preset dialog can store
	// (internal/ui eventType* / outcomeLabel* consts) must translate to the
	// same filter the desktop log windows use. Legacy spellings keep working.
	eventCases := map[string]string{
		"All Types":      "",
		"Chat Only":      "chat",
		"Alerts Only":    "alerts",
		"Follows":        "follow",
		"Subscriptions":  "sub",
		"Cheers / Gifts": "cheer",
		"Raids / Hosts":  "raid",
		"Redemptions":    "redemption",
		"Moderation":     "moderation",
		"Voice (STT)":    "stt",
		// Legacy labels from older app versions.
		"Chat Messages Only":           "chat",
		"Stream Alerts & Paid Only":    "alerts",
		"Subs & Giftsubs":              "sub",
		"Cheers / Super Chats / Gifts": "cheer",
		"Raids":                        "raid",
		"Channel Point Redemptions":    "redemption",
		"Moderation Actions":           "moderation",
		"chat":                         "chat",
		"alerts":                       "alerts",
	}
	for label, want := range eventCases {
		f := FilterFromPreset(config.LiveLogPreset{EventType: label}, 0, nil, 50)
		if f.KindFilter != want {
			t.Errorf("EventType %q: expected kindFilter %q, got %q", label, want, f.KindFilter)
		}
	}

	outcomeCases := map[string]OutcomeFilterMode{
		"All Statuses": FilterOutcomeAll,
		"Spoken Only":  FilterOutcomeSpokenOnly,
		"Passed Filters (Spoken + Queue-Dropped)":       FilterOutcomePassedFilters,
		"Dropped in Queue (Stale / Panic / Mod / Skip)": FilterOutcomeDroppedQueue,
		"Filtered Out (Bot / Read Rules / Blocked)":     FilterOutcomeFilteredOut,
		"Moderation Actions":                            FilterOutcomeModeration,
		// Legacy labels from older app versions.
		"Passed Filters (Spoken + Queued)":           FilterOutcomePassedFilters,
		"Dropped in Queue (Stale / Panic / Skipped)": FilterOutcomeDroppedQueue,
		"Filtered Out (Bots / Rules / Thresholds)":   FilterOutcomeFilteredOut,
		"All Events":  FilterOutcomeAll,
		"spoken_only": FilterOutcomeSpokenOnly,
	}
	for label, want := range outcomeCases {
		f := FilterFromPreset(config.LiveLogPreset{Outcome: label}, 0, nil, 50)
		if f.OutcomeMode != want {
			t.Errorf("Outcome %q: expected mode %q, got %q", label, want, f.OutcomeMode)
		}
	}

	// End-to-end: an "Alerts Only" preset must match alerts and reject plain chat.
	alerts := FilterFromPreset(config.LiveLogPreset{EventType: "Alerts Only"}, 0, nil, 50)
	if !EntryMatchesFilter(Entry{Kind: "redemption"}, alerts) {
		t.Error("expected Alerts Only preset to match redemption entries")
	}
	if !EntryMatchesFilter(Entry{Kind: "raid"}, alerts) {
		t.Error("expected Alerts Only preset to match raid entries")
	}
	if EntryMatchesFilter(Entry{Kind: "message"}, alerts) {
		t.Error("expected Alerts Only preset to reject plain chat messages")
	}
	if EntryMatchesFilter(Entry{Kind: "stt", Outcome: OutcomeSTT}, alerts) {
		t.Error("expected Alerts Only preset to reject STT entries")
	}

	// ShowSTT preset mapping & filtering
	sttOpt := FilterFromPreset(config.LiveLogPreset{EventType: "All Types", Platform: "Twitch", ShowSTT: true}, 0, nil, 50)
	if !sttOpt.ShowSTT {
		t.Error("expected FilterFromPreset to propagate ShowSTT=true")
	}
	sttEntry := Entry{Kind: "stt", Platform: "stt", Outcome: OutcomeSTT, RawText: "testing mic"}
	if !EntryMatchesFilter(sttEntry, sttOpt) {
		t.Error("expected ShowSTT=true with Platform=Twitch to include STT entry")
	}
	if EntryMatchesFilter(sttEntry, FilterFromPreset(config.LiveLogPreset{EventType: "All Types"}, 0, nil, 50)) {
		t.Error("expected ShowSTT=false to exclude STT entry")
	}
	sttOnly := FilterFromPreset(config.LiveLogPreset{EventType: "Voice (STT)", Platform: "Twitch", ShowSTT: false}, 0, nil, 50)
	if !EntryMatchesFilter(sttEntry, sttOnly) {
		t.Error("expected EventType=Voice (STT) to match STT entry even when ShowSTT=false and Platform=Twitch")
	}
	if EntryMatchesFilter(Entry{Kind: "message", Platform: "twitch"}, sttOnly) {
		t.Error("expected EventType=Voice (STT) to exclude chat messages")
	}
}

func TestEntryMatchesFilterExcludedUsersPlatformAware(t *testing.T) {
	f := QueryFilter{
		HideBots:      true,
		ExcludedUsers: []string{"twitch:sery_bot", "globalbot"},
	}
	if EntryMatchesFilter(Entry{Platform: "twitch", UserName: "sery_bot", Outcome: OutcomeSpoken}, f) {
		t.Error("expected twitch:sery_bot to be excluded")
	}
	if !EntryMatchesFilter(Entry{Platform: "youtube", UserName: "sery_bot", Outcome: OutcomeSpoken}, f) {
		t.Error("expected sery_bot on youtube NOT to be excluded by twitch:sery_bot")
	}
	if EntryMatchesFilter(Entry{Platform: "kick", UserName: "GlobalBot", Outcome: OutcomeSpoken}, f) {
		t.Error("expected globalbot to be excluded on kick")
	}
}

func TestEntryMatchesFilterExcludeModerated(t *testing.T) {
	f := QueryFilter{ExcludeModerated: true}

	excluded := []Entry{
		{ID: "h1", Kind: "message", Outcome: OutcomeHeldForReview},
		{ID: "d1", Kind: "message", Outcome: OutcomeDroppedModeration},
		{ID: "m1", Kind: "moderation", Outcome: OutcomeModerationEvent},
		{ID: "m2", Kind: "Moderation", Outcome: OutcomeSpoken},
		{ID: "m3", Kind: "message", Outcome: OutcomeModerationEvent},
	}
	for _, e := range excluded {
		if EntryMatchesFilter(e, f) {
			t.Errorf("expected entry %+v to be excluded when ExcludeModerated=true", e)
		}
	}

	// Even when KindFilter or OutcomeMode explicitly requests moderation, ExcludeModerated still wins.
	modPreset := QueryFilter{KindFilter: "moderation", OutcomeMode: FilterOutcomeModeration, ExcludeModerated: true}
	for _, e := range excluded {
		if EntryMatchesFilter(e, modPreset) {
			t.Errorf("expected entry %+v to be excluded even under moderation preset when ExcludeModerated=true", e)
		}
	}

	allowed := []Entry{
		{ID: "ok1", Kind: "message", Outcome: OutcomeSpoken, Spoken: true},
		{ID: "ok2", Kind: "message", Outcome: OutcomeQueued},
		{ID: "ok3", Kind: "sub", Outcome: OutcomeSpoken, Spoken: true},
		{ID: "ok4", Kind: "stt", Outcome: OutcomeSTT},
	}
	for _, e := range allowed {
		f2 := f
		if e.Kind == "stt" {
			f2.ShowSTT = true
		}
		if !EntryMatchesFilter(e, f2) {
			t.Errorf("expected entry %+v to remain visible when ExcludeModerated=true", e)
		}
	}
}
