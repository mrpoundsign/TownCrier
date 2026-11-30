package bots

import (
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
