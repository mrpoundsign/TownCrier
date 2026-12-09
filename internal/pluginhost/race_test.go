package pluginhost

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestManagerConcurrentAccessSubscriptionsKVAndCloseRace(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Plugins.Enabled = true

	mgr := NewManager(Options{
		BaseDir:  t.TempDir(),
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	require.NoError(t, mgr.Start())
	defer func() { _ = mgr.Close() }()

	var wg sync.WaitGroup
	wg.Add(5)

	go func() {
		defer wg.Done()
		for range 25 {
			_ = mgr.Plugins()
			_ = mgr.HasRunningOverlayWidgets()
			_ = mgr.PluginLogs("com.example.missing")
			_, _, _, _ = mgr.GetOverlayAsset(context.Background(), "com.example.missing", "index.html")
		}
	}()

	go func() {
		defer wg.Done()
		for range 20 {
			unsubStatus := mgr.SubscribeStatusChange(func() {})
			unsubUI := mgr.SubscribeUIUpdate(func(PluginUIUpdate) {})
			mgr.notifyStatusChange()
			mgr.notifyUIUpdate(PluginUIUpdate{PluginUUID: "com.example.missing", ViewID: "main"})
			unsubUI()
			unsubStatus()
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 25 {
			mgr.DispatchStreamEvent(&chat.Event{
				ID:       fmt.Sprintf("ev-%d", i),
				Platform: "twitch",
				UserName: "alice",
				Text:     "hi",
			})
			mgr.DispatchTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{
				Id:       fmt.Sprintf("tts-%d", i),
				Text:     "hi",
				Platform: "twitch",
				Finished: i%2 == 1,
			})
		}
	}()

	go func() {
		defer wg.Done()
		ctx := context.Background()
		for i := range 25 {
			key := fmt.Sprintf("k-%d", i%5)
			_ = mgr.kvStore.Set(ctx, "com.example.race", key, fmt.Appendf(nil, "v-%d", i))
			_, _, _ = mgr.kvStore.Get(ctx, "com.example.race", key)
			_, _ = mgr.kvStore.List(ctx, "com.example.race", "k-", 10)
		}
	}()

	go func() {
		defer wg.Done()
		for range 10 {
			_ = mgr.NotifyOverlayStyleChanged(context.Background(), "com.example.missing", "w1", map[string]any{"k": "v"}, "", false)
			_ = mgr.Reload()
		}
	}()

	wg.Wait()
	require.NoError(t, mgr.Close())
}
