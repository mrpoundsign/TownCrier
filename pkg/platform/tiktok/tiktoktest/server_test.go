package tiktoktest_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/gotiktoklive"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/platform/tiktok"
	"github.com/mrpoundsign/TownCrier/pkg/platform/tiktok/tiktoktest"
)

func TestServerLiveTrackerAndEvents(t *testing.T) {
	t.Parallel()

	srv := tiktoktest.NewServer()
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var events []*chat.Event

	conn := tiktok.NewConnector(
		func(ev *chat.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		nil,
	)
	srv.Bind(conn)

	live, err := conn.CheckLiveUser(context.Background(), "@testtt")
	if err != nil || live {
		t.Fatalf("expected offline initially, got live=%v err=%v", live, err)
	}

	srv.SetLive("@testtt", true)
	if err := conn.Start("@testtt"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Stop() })

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.SendEvent("@testtt", gotiktoklive.ChatEvent{
			Comment: "hello tiktoktest",
			User:    &gotiktoklive.User{ID: 7, Username: "ttuser", Nickname: "TT User"},
		}) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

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
	if len(events) != 1 || events[0].Text != "hello tiktoktest" {
		mu.Unlock()
		t.Fatalf("expected delivered tiktok chat event, got %+v", events)
	}
	mu.Unlock()
}
