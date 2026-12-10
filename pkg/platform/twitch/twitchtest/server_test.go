package twitchtest_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	irc "github.com/gempir/go-twitch-irc/v4"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch/twitchtest"
)

func TestServerAnonymousIRCAndLiveTransition(t *testing.T) {
	t.Parallel()

	srv := twitchtest.NewServer()
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var events []*chat.Event
	var liveStates []bool

	conn := twitch.NewConnector(
		func(ev *chat.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		nil,
		nil,
	)
	conn.SetLivePollInterval(25 * time.Millisecond)
	conn.SetOnStreamStateChange(func(live bool) {
		mu.Lock()
		liveStates = append(liveStates, live)
		mu.Unlock()
	})
	srv.Bind(conn)

	if err := conn.Start("mrpoundsign"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Stop() })

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if slices.Contains(srv.JoinedChannels(), "mrpoundsign") && conn.Status() == twitch.StatusWaitingForStream {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(srv.JoinedChannels(), "mrpoundsign") {
		t.Fatalf("expected fake IRC client to join mrpoundsign, got %v", srv.JoinedChannels())
	}
	if conn.Status() != twitch.StatusWaitingForStream {
		t.Fatalf("expected StatusWaitingForStream while offline, got %v", conn.Status())
	}

	srv.SendPrivateMessage(irc.PrivateMessage{
		ID:      "irc-msg-1",
		Channel: "mrpoundsign",
		User:    irc.User{ID: "u1", Name: "alice", DisplayName: "Alice"},
		Message: "hello from twitchtest",
		Time:    time.Now(),
	})

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(events) != 1 || events[0].Text != "hello from twitchtest" {
		mu.Unlock()
		t.Fatalf("expected delivered chat message, got %+v", events)
	}
	mu.Unlock()

	srv.SetLive("mrpoundsign", true)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if conn.IsLive() && conn.Status() == twitch.StatusConnected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !conn.IsLive() || conn.Status() != twitch.StatusConnected {
		t.Fatalf("expected live=true and StatusConnected, got live=%v status=%v", conn.IsLive(), conn.Status())
	}

	live, err := conn.CheckLive(context.Background())
	if err != nil || !live {
		t.Fatalf("expected CheckLive=true, got live=%v err=%v", live, err)
	}

	mu.Lock()
	gotLiveStates := slices.Clone(liveStates)
	mu.Unlock()
	if !slices.Contains(gotLiveStates, true) {
		t.Fatalf("expected live state callback true, got %v", gotLiveStates)
	}
}
