package kicktest_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick/kicktest"
)

func TestServerPusherAndLiveCheck(t *testing.T) {
	t.Parallel()

	srv := kicktest.NewServer()
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var events []*chat.Event

	conn := kick.NewConnector(
		func(ev *chat.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		nil,
		nil,
	)
	srv.Bind(conn)

	if err := conn.Start("testkick"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Stop() })

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if slices.Contains(srv.SubscribedChannels(), "chatrooms.200500.v2") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(srv.SubscribedChannels(), "chatrooms.200500.v2") {
		t.Fatalf("expected chatrooms.200500.v2 subscription, got %v", srv.SubscribedChannels())
	}

	srv.SendChatMessage(200500, "k-msg-1", "kickchatter", "hello kicktest")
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
	if len(events) != 1 || events[0].Text != "hello kicktest" {
		mu.Unlock()
		t.Fatalf("expected delivered kick message, got %+v", events)
	}
	mu.Unlock()

	live, err := conn.CheckLive(context.Background())
	if err != nil || live {
		t.Fatalf("expected offline initially, got live=%v err=%v", live, err)
	}

	srv.SetLive("testkick", true)
	live, err = conn.CheckLive(context.Background())
	if err != nil || !live {
		t.Fatalf("expected live=true after SetLive, got live=%v err=%v", live, err)
	}
}
