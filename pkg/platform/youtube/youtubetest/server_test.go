package youtubetest_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube/youtubetest"
)

func TestServerLiveChatAndLiveCheck(t *testing.T) {
	t.Parallel()

	srv := youtubetest.NewServer()
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var events []*chat.Event

	conn := youtube.NewConnector(
		func(ev *chat.Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
		nil,
		nil,
	)
	srv.Bind(conn)

	live, err := conn.CheckLiveTarget(context.Background(), "@testyt")
	if err != nil || live {
		t.Fatalf("expected offline initially, got live=%v err=%v", live, err)
	}

	srv.SetLive("@testyt", true)
	srv.SendChatMessage("YTChatter", "hello youtubetest")

	if err := conn.Start("@testyt"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Stop() })

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	if len(events) != 1 || events[0].Text != "hello youtubetest" || events[0].UserName != "YTChatter" {
		mu.Unlock()
		t.Fatalf("expected delivered youtube chat message, got %+v", events)
	}
	mu.Unlock()

	live, err = conn.CheckLive(context.Background())
	if err != nil || !live {
		t.Fatalf("expected CheckLive=true, got live=%v err=%v", live, err)
	}
}
