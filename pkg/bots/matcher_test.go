package bots

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestMatcherKnownBots(t *testing.T) {
	m, err := NewMatcher()
	if err != nil {
		t.Fatalf("failed to create matcher: %v", err)
	}

	cfg := config.DefaultConfig()

	// Nightbot is in known_bots.json
	event := &chat.Event{
		Platform: "twitch",
		UserName: "nightbot",
	}

	if !m.ShouldIgnore(event, cfg) {
		t.Errorf("expected Nightbot to be ignored")
	}

	// Disable IgnoreKnownBots
	cfg.Bots.IgnoreKnownBots = false
	if m.ShouldIgnore(event, cfg) {
		t.Errorf("expected Nightbot not to be ignored when IgnoreKnownBots is false")
	}
}

func TestMatcherBotSignal(t *testing.T) {
	m, err := NewMatcher()
	if err != nil {
		t.Fatalf("failed to create matcher: %v", err)
	}

	cfg := config.DefaultConfig()
	event := &chat.Event{
		Platform:    "twitch",
		UserName:    "streamer",
		IsBotSignal: true,
	}

	if !m.ShouldIgnore(event, cfg) {
		t.Errorf("expected event with IsBotSignal to be ignored")
	}
}

func TestMatcherViewerOverrides(t *testing.T) {
	m, err := NewMatcher()
	if err != nil {
		t.Fatalf("failed to create matcher: %v", err)
	}

	cfg := config.DefaultConfig()

	// Regular user ignored explicitly
	cfg.Viewers["twitch:1234"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "1234",
		Ignored:  true,
	}

	eventUser := &chat.Event{
		Platform: "twitch",
		UserID:   "1234",
		UserName: "friendly_viewer",
	}

	if !m.ShouldIgnore(eventUser, cfg) {
		t.Errorf("expected user with Ignored=true to be ignored")
	}

	// Known bot explicitly allowed
	cfg.Viewers["twitch:nightbot_id"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "nightbot_id",
		Allowed:  true,
	}

	eventBot := &chat.Event{
		Platform: "twitch",
		UserID:   "nightbot_id",
		UserName: "nightbot",
	}

	if m.ShouldIgnore(eventBot, cfg) {
		t.Errorf("expected bot with Allowed=true NOT to be ignored")
	}

	// Case-insensitive matching tests
	cfg.Viewers["twitch:badactor"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "BadActor",
		Ignored:  true,
	}

	eventCase := &chat.Event{
		Platform: "twitch",
		UserID:   "",
		UserName: "badactor",
	}
	if !m.ShouldIgnore(eventCase, cfg) {
		t.Errorf("expected lowercase username matching BadActor to be ignored")
	}

	eventCaseUpper := &chat.Event{
		Platform: "TWITCH",
		UserID:   "BADACTOR",
		UserName: "BADACTOR",
	}
	if !m.ShouldIgnore(eventCaseUpper, cfg) {
		t.Errorf("expected uppercase username matching BadActor to be ignored")
	}
}

func TestMatcherAddRemoveBot(t *testing.T) {
	m, err := NewMatcher()
	if err != nil {
		t.Fatalf("failed to create matcher: %v", err)
	}

	if m.IsKnownBot("custom_bot") {
		t.Errorf("expected custom_bot to not be in known bots initially")
	}

	m.AddBot("custom_bot")
	if !m.IsKnownBot("custom_bot") {
		t.Errorf("expected custom_bot to be recognized after AddBot")
	}

	m.RemoveBot("custom_bot")
	if m.IsKnownBot("custom_bot") {
		t.Errorf("expected custom_bot to be removed after RemoveBot")
	}
}

func TestIsBroadcasterAndShouldIgnoreBroadcaster(t *testing.T) {
	cfg := config.DefaultConfig()
	tw := cfg.Platforms["twitch"]
	tw.AccountName = "StreamerJane"
	cfg.Platforms["twitch"] = tw

	// Default IgnoreBroadcaster is false -> never ignored
	evByRole := &chat.Event{Platform: "twitch", UserName: "someone_else", Roles: []string{"broadcaster"}, Kind: chat.EventKindMessage}
	if !IsBroadcaster(evByRole, cfg) {
		t.Fatal("expected broadcaster role to match IsBroadcaster")
	}
	if ShouldIgnoreBroadcaster(evByRole, cfg) {
		t.Fatal("expected ShouldIgnoreBroadcaster=false when cfg.Bots.IgnoreBroadcaster is false")
	}

	cfg.Bots.IgnoreBroadcaster = true

	for _, role := range []string{"broadcaster", "owner", "streamer", "host"} {
		ev := &chat.Event{Platform: "twitch", UserName: "viewer1", Roles: []string{role}, Kind: chat.EventKindMessage}
		if !ShouldIgnoreBroadcaster(ev, cfg) {
			t.Errorf("expected role %q to be ignored when IgnoreBroadcaster is true", role)
		}
	}

	// AccountName match (case-insensitive, with or without '@')
	evByAccount := &chat.Event{Platform: "twitch", UserName: "@streamerjane", Kind: chat.EventKindMessage}
	if !ShouldIgnoreBroadcaster(evByAccount, cfg) {
		t.Fatal("expected AccountName match with @ prefix to be ignored")
	}

	// event.Channel fallback match
	evByChannel := &chat.Event{Platform: "youtube", Channel: "@MyChannel", UserName: "mychannel", Kind: chat.EventKindMessage}
	if !ShouldIgnoreBroadcaster(evByChannel, cfg) {
		t.Fatal("expected event.Channel match to be ignored")
	}

	// Non-message events (e.g. redemption/sub) must not be ignored
	evSub := &chat.Event{Platform: "twitch", UserName: "StreamerJane", Roles: []string{"broadcaster"}, Kind: chat.EventKindSub}
	if ShouldIgnoreBroadcaster(evSub, cfg) {
		t.Fatal("expected non-message broadcaster event not to be ignored")
	}

	// Viewer table Allowed=true overrides IgnoreBroadcaster
	cfg.Viewers["twitch:streamerjane"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "streamerjane",
		Allowed:  true,
	}
	if ShouldIgnoreBroadcaster(evByAccount, cfg) {
		t.Fatal("expected Viewer Allowed=true to override IgnoreBroadcaster")
	}

	// Regular viewer is never matched as broadcaster
	evViewer := &chat.Event{Platform: "twitch", UserName: "alice", Roles: []string{"subscriber"}, Kind: chat.EventKindMessage}
	if ShouldIgnoreBroadcaster(evViewer, cfg) {
		t.Fatal("expected normal viewer not to be treated as broadcaster")
	}
}

func TestPerPlatformKnownBotsAndCustomBots(t *testing.T) {
	m, err := NewMatcher()
	if err != nil {
		t.Fatalf("failed to create matcher: %v", err)
	}
	cfg := config.DefaultConfig()

	// botrix is Kick-specific, not Twitch
	if !m.ShouldIgnore(&chat.Event{Platform: "kick", UserName: "BotRix"}, cfg) {
		t.Errorf("expected BotRix to be ignored on kick")
	}
	if m.ShouldIgnore(&chat.Event{Platform: "twitch", UserName: "BotRix"}, cfg) {
		t.Errorf("expected BotRix NOT to be ignored on twitch")
	}

	// sery_bot is Twitch-specific, not YouTube
	if !m.ShouldIgnore(&chat.Event{Platform: "twitch", UserName: "Sery_Bot"}, cfg) {
		t.Errorf("expected sery_bot to be ignored on twitch")
	}
	if m.ShouldIgnore(&chat.Event{Platform: "youtube", UserName: "Sery_Bot"}, cfg) {
		t.Errorf("expected sery_bot NOT to be ignored on youtube")
	}

	// CustomBots: plain username defaults to "all", "platform:username" is scoped
	cfg.Bots.CustomBots = []string{"globalcustombot", "youtube:@ytcustombot"}
	if !m.ShouldIgnore(&chat.Event{Platform: "twitch", UserName: "globalcustombot"}, cfg) {
		t.Errorf("expected plain custom bot to match twitch")
	}
	if !m.ShouldIgnore(&chat.Event{Platform: "kick", UserName: "globalcustombot"}, cfg) {
		t.Errorf("expected plain custom bot to match kick")
	}
	if !m.ShouldIgnore(&chat.Event{Platform: "youtube", UserName: "ytcustombot"}, cfg) {
		t.Errorf("expected youtube:ytcustombot to match youtube")
	}
	if m.ShouldIgnore(&chat.Event{Platform: "twitch", UserName: "ytcustombot"}, cfg) {
		t.Errorf("expected youtube:ytcustombot NOT to match twitch")
	}

	// ExcludedUserNames emits platform:username for scoped bots and plain username for global
	excl := m.ExcludedUserNames(cfg)
	if !slices.Contains(excl, "globalcustombot") {
		t.Errorf("expected globalcustombot in ExcludedUserNames, got %v", excl)
	}
	if !slices.Contains(excl, "youtube:ytcustombot") {
		t.Errorf("expected youtube:ytcustombot in ExcludedUserNames, got %v", excl)
	}
	if !slices.Contains(excl, "kick:botrix") {
		t.Errorf("expected kick:botrix in ExcludedUserNames, got %v", excl)
	}
}

func TestCheckAndUpdateAndCache(t *testing.T) {
	m, err := NewMatcher()
	if err != nil {
		t.Fatalf("failed to create matcher: %v", err)
	}
	baseVer := m.Version()
	if baseVer < 1 {
		t.Fatalf("expected embedded version >= 1, got %d", baseVer)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version": 999, "platforms": {"twitch": ["newremote_bot"], "kick": ["kickremote_bot"]}}`))
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "cache", "known_bots.json")
	updated, ver, err := m.CheckAndUpdate(context.Background(), srv.URL, cachePath, srv.Client())
	if err != nil {
		t.Fatalf("CheckAndUpdate failed: %v", err)
	}
	if !updated || ver != 999 {
		t.Fatalf("expected updated=true version=999, got updated=%v ver=%d", updated, ver)
	}
	if !m.IsKnownBotForPlatform("twitch", "newremote_bot") {
		t.Errorf("expected newremote_bot to be active on twitch after update")
	}
	if m.IsKnownBotForPlatform("twitch", "kickremote_bot") {
		t.Errorf("expected kickremote_bot NOT to be active on twitch")
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected cache file to be written: %v", err)
	}

	// Second matcher loads from cache without hitting network
	m2, err := NewMatcher()
	if err != nil {
		t.Fatalf("failed to create second matcher: %v", err)
	}
	if err := m2.LoadCache(cachePath); err != nil {
		t.Fatalf("LoadCache failed: %v", err)
	}
	if m2.Version() != 999 || !m2.IsKnownBotForPlatform("kick", "kickremote_bot") {
		t.Errorf("expected m2 to load cached version 999")
	}

	// Same version on server -> no update
	updated, _, err = m2.CheckAndUpdate(context.Background(), srv.URL, cachePath, srv.Client())
	if err != nil || updated {
		t.Errorf("expected no update when version matches, got updated=%v err=%v", updated, err)
	}

	// Offline/server error -> keeps existing list
	srv.Close()
	updated, ver, err = m2.CheckAndUpdate(context.Background(), srv.URL, cachePath, srv.Client())
	if err == nil || updated || ver != 999 {
		t.Errorf("expected error and preserved version 999 when offline, got updated=%v ver=%d err=%v", updated, ver, err)
	}
}

func TestParseCustomBotEntryAndEmptyVersionedJSON(t *testing.T) {
	plat, name := ParseCustomBotEntry("foo:bar")
	if plat != "all" || name != "foo:bar" {
		t.Errorf("expected unrecognized prefix to stay literal global name, got plat=%q name=%q", plat, name)
	}
	plat, name = ParseCustomBotEntry("Twitch:@MyBot")
	if plat != "twitch" || name != "mybot" {
		t.Errorf("expected twitch:mybot, got plat=%q name=%q", plat, name)
	}

	m, err := NewMatcher()
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version": 999}`))
	}))
	defer srv.Close()

	updated, _, err := m.CheckAndUpdate(context.Background(), srv.URL, "", srv.Client())
	if err == nil || updated {
		t.Errorf("expected empty versioned JSON to be rejected, got updated=%v err=%v", updated, err)
	}
	if !m.IsKnownBotForPlatform("twitch", "nightbot") {
		t.Errorf("expected existing known bots to remain intact after rejected update")
	}
}
