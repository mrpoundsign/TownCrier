package ui

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

// TestUIBusCausalOrderingPostOrDropPanicAndTimerRace exercises causal FIFO delivery across
// discrete Emit, CoalescingEvent re-emission, and Post callbacks; PostOrDrop guarantees;
// mid-batch unsubscribe/close stopping; panic recovery of drainDepth; interface subscribers;
// and concurrent timer generation stress under -race.
func TestUIBusCausalOrderingPostOrDropPanicAndTimerRace(t *testing.T) {
	// 1. Causal order: CoalescingEvent -> discrete Emit -> Post -> CoalescingEvent re-emit.
	bus := NewUIBus(WithSyncMode(true))
	defer bus.Close()

	var order []string
	Subscribe(bus, func(ev testCoalescedEvent) {
		order = append(order, fmt.Sprintf("coal:%s=%d", ev.Key, ev.Val))
	})
	Subscribe(bus, func(ev testDiscreteEvent) {
		order = append(order, fmt.Sprintf("disc:%d", ev.Seq))
	})

	// Simulate launcher.go: progress (coalescing) -> fatal error (discrete) -> Post -> progress2.
	bus.Emit(testCoalescedEvent{Key: "dl", Val: 1})
	bus.Emit(testCoalescedEvent{Key: "dl", Val: 2})
	bus.Emit(testDiscreteEvent{Seq: 10})
	bus.Post(func() { order = append(order, "post:1") })
	bus.Emit(testCoalescedEvent{Key: "other", Val: 7})
	bus.Emit(testCoalescedEvent{Key: "dl", Val: 3}) // re-emitting advances key to tail
	bus.Flush()

	want := []string{"disc:10", "post:1", "coal:other=7", "coal:dl=3"}
	require.Equal(t, want, order, "expected strict causal FIFO ordering across discrete, Post, and coalesced events")

	// 2. Interface subscriber matching (CoalescingEvent).
	var ifaceCount int
	unsubIface := Subscribe[CoalescingEvent](bus, func(_ CoalescingEvent) {
		ifaceCount++
	})
	bus.Emit(testCoalescedEvent{Key: "k", Val: 1})
	bus.Flush()
	unsubIface()
	require.Equal(t, 1, ifaceCount)

	// 3. Mid-batch unsubscribe stops later subscriber in the same batch.
	var unsubSecond func()
	secondCalled := false
	Subscribe(bus, func(_ testDiscreteEvent) {
		if unsubSecond != nil {
			unsubSecond()
		}
	})
	unsubSecond = Subscribe(bus, func(_ testDiscreteEvent) {
		secondCalled = true
	})
	bus.Emit(testDiscreteEvent{Seq: 99})
	bus.Flush()
	require.False(t, secondCalled, "unsubscribed handler must not be invoked later in the same batch")

	// 4. Panic inside RunUI must not wedge drainDepth for subsequent emits.
	panicBus := NewUIBus(WithFlushInterval(0))
	defer panicBus.Close()
	var afterPanic atomic.Int32
	Subscribe(panicBus, func(ev testDiscreteEvent) {
		afterPanic.Store(int32(ev.Seq))
	})
	func() {
		defer func() { _ = recover() }()
		panicBus.RunUI(func() {
			panic("boom")
		})
	}()
	panicBus.Emit(testDiscreteEvent{Seq: 42})
	require.Equal(t, int32(42), afterPanic.Load(), "bus must still drain after recovered panic inside RunUI")

	// 5. PostOrDrop guarantees: eviction, Close() with queued posts, already-closed bus, and mid-batch Close().
	dropBus := NewUIBus(WithSyncMode(true), WithMaxPending(2))
	var drops atomic.Int32
	var runs atomic.Int32
	dropBus.PostOrDrop(func() { runs.Add(1) }, func() { drops.Add(1) })
	dropBus.PostOrDrop(func() { runs.Add(1) }, func() { drops.Add(1) })
	// Third post evicts the first -> 1 drop.
	dropBus.PostOrDrop(func() { runs.Add(1) }, func() { drops.Add(1) })
	require.Equal(t, int32(1), drops.Load(), "evicted PostOrDrop must invoke onDrop")
	// Closing drops the 2 remaining queued posts -> +2 drops.
	dropBus.Close()
	require.Equal(t, int32(3), drops.Load(), "Close() must invoke onDrop for queued posts")
	// Posting after Close invokes onDrop immediately -> +1 drop.
	dropBus.PostOrDrop(func() { runs.Add(1) }, func() { drops.Add(1) })
	require.Equal(t, int32(4), drops.Load())
	require.Zero(t, runs.Load())

	// Mid-batch close: first post closes bus; second post in same batch must still call onDrop.
	midBus := NewUIBus(WithSyncMode(true))
	var midDropped atomic.Bool
	midBus.Post(func() { midBus.Close() })
	midBus.PostOrDrop(func() { t.Error("post after mid-batch close should not run") }, func() { midDropped.Store(true) })
	midBus.Flush()
	require.True(t, midDropped.Load(), "post remaining in batch after Close() must invoke onDrop")

	// 6. Concurrent timer-generation stress under -race.
	raceBus := NewUIBus(WithFlushInterval(time.Millisecond))
	var raceSum atomic.Int64
	Subscribe(raceBus, func(ev testDiscreteEvent) {
		raceSum.Add(int64(ev.Seq))
	})
	var wg sync.WaitGroup
	for g := range 6 {
		worker := g
		wg.Go(func() {
			for i := range 50 {
				raceBus.Emit(testDiscreteEvent{Seq: 1})
				raceBus.Emit(testCoalescedEvent{Key: fmt.Sprintf("w%d", worker), Val: i})
				if i%7 == 0 {
					raceBus.Flush()
				}
			}
		})
	}
	wg.Wait()
	raceBus.Flush()
	raceBus.Close()
	require.Equal(t, int64(300), raceSum.Load())
}

// TestTaskRunnerCoalescedWaitAndPruneRace verifies RunCoalesced leading-edge preservation,
// race-free Wait() with armed timers, empty-key isolation, and completed keyed-state pruning.
func TestTaskRunnerCoalescedWaitAndPruneRace(t *testing.T) {
	bus := NewUIBus(WithSyncMode(true))
	defer bus.Close()
	runner := NewTaskRunner(context.Background(), bus)
	defer runner.Close()

	var got []int
	Subscribe(bus, func(ev testDiscreteEvent) {
		got = append(got, ev.Seq)
	})

	// 1. RunCoalesced: while first leading-edge task is running, arming a second timer must
	// NOT cancel or invalidate the in-flight first task's emission. Use a long second delay
	// so the test never depends on wall-clock scheduling speed before releaseFirst.
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstCtxErr error
	runner.RunCoalesced("live", 5*time.Millisecond, func(ctx context.Context) UIEvent {
		close(firstEntered)
		<-releaseFirst
		firstCtxErr = ctx.Err()
		return testDiscreteEvent{Seq: 1}
	})

	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first coalesced task to start")
	}

	// Arm next coalesced tick far in the future while first is in flight.
	runner.RunCoalesced("live", 5*time.Second, func(_ context.Context) UIEvent {
		return testDiscreteEvent{Seq: 99}
	})
	close(releaseFirst)

	// Wait deterministically for the first task to publish before cancelling the armed timer.
	require.Eventually(t, func() bool {
		bus.Flush()
		return len(got) == 1
	}, 2*time.Second, 5*time.Millisecond, "leading-edge coalesced task must emit even when next tick is armed while running")
	require.NoError(t, firstCtxErr, "arming next coalesced tick must not cancel the running first task")
	require.Equal(t, []int{1}, got)
	runner.CancelKey("live")

	// Verify a subsequent coalesced tick runs cleanly and Wait() tracks armed timers with zero race.
	runner.RunCoalesced("live", 5*time.Millisecond, func(_ context.Context) UIEvent {
		return testDiscreteEvent{Seq: 2}
	})
	runner.Wait()
	bus.Flush()
	require.Equal(t, []int{1, 2}, got)

	// 2. Dynamic keys must prune from r.keyed after completion.
	for i := range 25 {
		k := fmt.Sprintf("ephemeral-%d", i)
		runner.RunLatest(k, func(_ context.Context) UIEvent { return nil })
	}
	runner.Wait()
	runner.mu.Lock()
	remaining := len(runner.keyed)
	runner.mu.Unlock()
	require.Zero(t, remaining, "completed keyed tasks must be pruned from TaskRunner.keyed")

	// 3. Concurrent RunDebounced + Wait + empty-key stress under -race.
	var emptyCount atomic.Int32
	for range 4 {
		runner.RunDebounced("", 5*time.Millisecond, func(_ context.Context) UIEvent {
			emptyCount.Add(1)
			return nil
		})
	}
	runner.Wait()
	require.Equal(t, int32(4), emptyCount.Load(), "empty-key RunDebounced calls must not collide with each other")
}

// TestEmoteAnimatorCloseMidTickRace ensures closing one UIBus while emote frames are queued
// never wedges emoteAnimator.inFlight or freezes animations on other open UIBuses.
func TestEmoteAnimatorCloseMidTickRace(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()

	cache := NewEmoteCache(t.TempDir(), nil)
	defer cache.Close()

	frame0 := image.NewRGBA(image.Rect(0, 0, 8, 8))
	frame1 := image.NewRGBA(image.Rect(0, 0, 8, 8))
	frame0.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	frame1.SetRGBA(0, 0, color.RGBA{G: 255, A: 255})
	asset := &EmoteAsset{
		Frames:         []*image.RGBA{frame0, frame1},
		Delays:         []time.Duration{50 * time.Millisecond, 50 * time.Millisecond},
		CumulativeEnds: []time.Duration{50 * time.Millisecond, 100 * time.Millisecond},
		TotalDuration:  100 * time.Millisecond,
	}

	// busA uses sync mode so its queued uiPostEvent sits pending until Close() drops it.
	busA := NewUIBus(WithSyncMode(true))
	busB := NewUIBus(WithFlushInterval(0))
	defer busB.Close()

	wA := newScaledEmoteInlineWidget(cache, busA, "animA", "", 1.0, nil)
	wA.asset = asset
	_ = wA.CreateRenderer()
	wA.SetOnScreen(true)

	wB := newScaledEmoteInlineWidget(cache, busB, "animB", "", 1.0, nil)
	wB.asset = asset
	_ = wB.CreateRenderer()
	wB.SetOnScreen(true)

	// Wait until the animator fires a tick and enters inFlight waiting on busA's queued post.
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		cache.animator.mu.Lock()
		inFlight := cache.animator.inFlight
		cache.animator.mu.Unlock()
		if inFlight {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	busA.Close()

	// Animator must recover inFlight=false via PostOrDrop and continue ticking busB.
	deadline := time.Now().Add(2 * time.Second)
	var ticksStart uint64
	cache.animator.mu.Lock()
	ticksStart = cache.animator.tickCount
	cache.animator.mu.Unlock()

	advanced := false
	for time.Now().Before(deadline) {
		cache.animator.mu.Lock()
		curTicks := cache.animator.tickCount
		inFlight := cache.animator.inFlight
		cache.animator.mu.Unlock()
		if curTicks > ticksStart+1 && !inFlight {
			advanced = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	require.True(t, advanced, "closing one UIBus mid-tick must not wedge emoteAnimator.inFlight for other views")
}

// TestViewsCloseConcurrentCallbacksRace hammers background callbacks concurrently with Close()
// across SettingsView, all 4 platform tabs, BotTabView, PluginsTabView, and PluginUIReconciler.
func TestViewsCloseConcurrentCallbacksRace(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("CloseRace")
	defer w.Close()

	cfg := config.DefaultConfig()
	store := config.NewMemoryStore(cfg)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = sess.Close() }()

	settings := NewSettingsView(w, cfg, nil, nil)
	settings.SetSession(sess)
	settings.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "spk1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	settings.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Mock Mic", IsDefault: true}}, nil
	})
	_ = settings.Build()

	tw := NewTwitchTabView(w, sess)
	yt := NewYouTubeTabView(w, sess)
	kk := NewKickTabView(w, sess)
	tk := NewTikTokTabView(w, sess)
	_ = tw.Build()
	_ = yt.Build()
	_ = kk.Build()
	_ = tk.Build()

	botView := NewBotTabView(w, sess, func(string) {})
	_ = botView.Build()

	plugTab := NewPluginsTabView(w, sess, func(string) {})
	_ = plugTab.Build()

	rec := NewPluginUIReconciler(w, "v1", nil, ReconcilerCallbacks{})

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 40 {
			settings.SyncMicLevel(-20+float32(i%10), i%2 == 0)
			tw.UpdateStatus("connected", "ch")
			tw.SyncTTSState(i%2 == 0)
			yt.UpdateStatus("live", "yt")
			yt.SyncTTSState(i%2 == 0)
			kk.UpdateStatus("waiting", "kk")
			kk.SyncTTSState(i%2 == 0)
			tk.UpdateStatus("connecting", "tk")
			tk.SyncTTSState(i%2 == 0)
			botView.scheduleQueuesAndVarsRefresh()
			botView.OnEvent(botOBSStatusEvent{target: botView, status: obs.ClientStatus{}})
			botView.OnEvent(botSBBridgeStatusEvent{target: botView, status: streamerbot.BridgeStatus{}})
			time.Sleep(time.Millisecond)
		}
	})
	wg.Go(func() {
		time.Sleep(10 * time.Millisecond)
		settings.Close()
		tw.Close()
		yt.Close()
		kk.Close()
		tk.Close()
		botView.Close()
		plugTab.Close()
		rec.Close()
	})
	wg.Wait()
}

// TestCuratedPluginsDialogCloseMidFetchNoDeadlockRace verifies closing Browse Plugins
// mid-fetch unblocks <-done immediately, and verifies distinct content-hashed SVG names
// plus stateScroll hiding after a successful catalog load.
func TestCuratedPluginsDialogCloseMidFetchNoDeadlockRace(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("CuratedCloseRace")
	defer w.Close()

	loc := config.TestLocations(t.TempDir())
	store, err := config.NewFileStore(loc)
	require.NoError(t, err)
	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), store)
	defer func() { _ = sess.Close() }()

	tab := NewPluginsTabView(w, sess, func(string) {})
	_ = tab.Build()
	defer tab.Close()

	// 1. Mid-fetch close must not deadlock <-done.
	fetchStarted := make(chan struct{})
	done := tab.browseCuratedWithFetcher(func(ctx context.Context) ([]pluginhost.CuratedRelease, error) {
		close(fetchStarted)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	select {
	case <-fetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for curated fetch to start")
	}
	_, buttons, _, _ := inspectCuratedOverlay(w.Canvas().Overlays().Top())
	closeBtn := buttons["Close"]
	require.NotNil(t, closeBtn, "expected Close button on Browse Plugins dialog")
	test.Tap(closeBtn)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("closing Browse Plugins dialog mid-fetch deadlocked <-done")
	}

	// 2. Distinct SVG icons must produce distinct Fyne resource names (no SVG raster cache collision).
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "image/svg+xml")
		if strings.Contains(r.URL.Path, "one") {
			_, _ = rw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle cx="5" cy="5" r="4"/></svg>`))
		} else {
			_, _ = rw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>`))
		}
	}))
	defer srv.Close()

	ic := newCuratedIconCache(srv.Client())
	u1, _ := url.Parse(srv.URL + "/one.svg")
	u2, _ := url.Parse(srv.URL + "/two.svg")
	r1, err := ic.downloadAndDecode(srv.URL+"/one.svg", u1)
	require.NoError(t, err)
	r2, err := ic.downloadAndDecode(srv.URL+"/two.svg", u2)
	require.NoError(t, err)
	require.NotNil(t, r1.resource)
	require.NotNil(t, r2.resource)
	require.NotEqual(t, r1.resource.Name(), r2.resource.Name(), "distinct SVG icons must have distinct static resource names")

	// 3. After successful catalog load, overlay stateScroll must be hidden so catalogList receives mouse-wheel events.
	done2 := tab.browseCuratedWithFetcher(func(_ context.Context) ([]pluginhost.CuratedRelease, error) {
		return []pluginhost.CuratedRelease{{
			UUID:     "com.example.curated.scroll",
			Name:     "Scrollable Plugin",
			Version:  "1.0.0",
			Platform: pluginhost.CuratedPlatformWASM,
		}}, nil
	})
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for curated catalog load")
	}
	// Walk top overlay looking for Stack containing VirtualList + hidden *container.Scroll.
	foundStack := false
	var walk func(fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		if o == nil {
			return
		}
		if c, ok := o.(*fyne.Container); ok {
			if len(c.Objects) == 2 {
				if vl, ok1 := c.Objects[0].(*VirtualList); ok1 {
					if sc, ok2 := c.Objects[1].(*container.Scroll); ok2 {
						foundStack = true
						require.True(t, vl.Visible(), "catalogList must be visible after load")
						require.False(t, sc.Visible(), "stateScroll overlay must be hidden so mouse-wheel events reach catalogList")
					}
				}
			}
			for _, child := range c.Objects {
				walk(child)
			}
			return
		}
		if pop, ok := o.(*widget.PopUp); ok {
			walk(pop.Content)
			return
		}
		if wid, ok := o.(fyne.Widget); ok {
			for _, child := range test.TempWidgetRenderer(t, wid).Objects() {
				walk(child)
			}
		}
	}
	for _, ov := range w.Canvas().Overlays().List() {
		walk(ov)
		ov.Hide()
	}
	require.True(t, foundStack, "expected Browse Plugins dialog to contain Stack(catalogList, stateScroll)")
}

// TestLogsViewRecycleHeightInvalidationRetentionAndRefreshQuery guards against:
// 1. Recycled plain-text logRowSlot returning stale cached MinSize height.
// 2. LogsView.RefreshQuery() accidentally closing logStyleEd.
// 3. BuildChatDisplayCard() followed by BuildRetentionCard() overwriting live widgets.
// 4. liveLogCardSignature omitting UserQuery/TextQuery.
func TestLogsViewRecycleHeightInvalidationRetentionAndRefreshQuery(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("LogsRegressions")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	_ = lv.Build()

	// 1. BuildChatDisplayCard then BuildRetentionCard must preserve widget pointer identity.
	_ = lv.BuildChatDisplayCard()
	origScaleSel := lv.chatScaleSel
	origCustomBox := lv.chatScaleCustomBox
	require.NotNil(t, origScaleSel)
	require.NotNil(t, origCustomBox)

	_ = lv.BuildRetentionCard()
	require.Same(t, origScaleSel, lv.chatScaleSel, "BuildRetentionCard must not overwrite live chatScaleSel from BuildChatDisplayCard")
	require.Same(t, origCustomBox, lv.chatScaleCustomBox, "BuildRetentionCard must not overwrite live chatScaleCustomBox")

	// 2. RefreshQuery must NOT permanently close logStyleEd.
	_ = lv.BuildLogAppearanceCard()
	require.NotNil(t, lv.logStyleEd)
	require.False(t, lv.logStyleEd.closed)
	lv.RefreshQuery()
	require.False(t, lv.logStyleEd.closed, "RefreshQuery must not close logStyleEd")

	// 3. Recycling a plain-text logRowSlot from 1-line to multi-line must invalidate rowLayout height.
	st := ws.DefaultChatTTSOverlayStyle()
	slot := newEmptyLogRowSlot(lv)
	shortEntry := eventlog.Entry{
		ID:          "e1",
		Platform:    "twitch",
		Kind:        "message",
		DisplayName: "alice",
		UserName:    "alice",
		RawText:     "hi",
		Spoken:      true,
		Outcome:     eventlog.OutcomeSpoken,
		CreatedAt:   time.Now(),
	}
	longEntry := shortEntry
	longEntry.ID = "e2"
	longEntry.RawText = strings.Repeat("this is a long wrapped chat message that spans multiple lines ", 8)

	slot.Bind(logDisplayItem{kind: logItemEntry, entry: shortEntry}, st, 1.0)
	slot.rowLayout.Layout(slot.rowCols.Objects, fyne.NewSize(720, 40))
	hShort := slot.root.MinSize().Height

	slot.Bind(logDisplayItem{kind: logItemEntry, entry: longEntry}, st, 1.0)
	hLong := slot.root.MinSize().Height
	require.Greater(t, hLong, hShort+10, "rebound plain-text multi-line row must invalidate cached layout MinSize (short=%v long=%v)", hShort, hLong)

	// 4. liveLogCardSignature must reflect UserQuery and TextQuery edits.
	p1 := config.LiveLogPreset{ID: "p1", Name: "Test", UserQuery: "alice", TextQuery: "hello"}
	p2 := p1
	p2.UserQuery = "bob"
	p3 := p1
	p3.TextQuery = "world"
	require.NotEqual(t, liveLogCardSignature(p1, true, false), liveLogCardSignature(p2, true, false))
	require.NotEqual(t, liveLogCardSignature(p1, true, false), liveLogCardSignature(p3, true, false))
	require.NotEqual(t, liveLogCardSignature(p1, true, false), liveLogCardSignature(p1, true, true))
}

// TestVirtualListRecycleScrollAndTabDeckActiveReplace verifies VirtualList recovers from
// RecycleAll on user scroll, settles at bottom when rows expand dynamically, and TabDeck
// properly re-mounts when replacing the active slot.
func TestVirtualListRecycleScrollAndTabDeckActiveReplace(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("VLAndDeck")
	defer w.Close()

	// 1. VirtualList RecycleAll -> user scroll recovers rows, and ScrollToBottom settles on expansion.
	vl := NewVirtualList(
		func() int { return 40 },
		func() fyne.CanvasObject {
			lbl := widget.NewLabel("")
			lbl.Wrapping = fyne.TextWrapWord
			return lbl
		},
		func(id int, obj fyne.CanvasObject) {
			lbl := obj.(*widget.Label)
			if id == 39 {
				lbl.SetText("line 1\nline 2\nline 3\nline 4\nline 5")
			} else {
				lbl.SetText(fmt.Sprintf("item-%d", id))
			}
		},
	)
	vl.BottomPad = 0
	vl.ItemMetrics = func(_ int, _ float32) (float32, bool) {
		return 28, false
	}

	w.SetContent(vl)
	w.Resize(fyne.NewSize(400, 200))

	vl.RecycleAll()
	require.Equal(t, 0, vl.VisibleCount())
	vl.handleScrolled(fyne.NewPos(0, 10))
	require.Greater(t, vl.VisibleCount(), 0, "user scroll after RecycleAll must re-mount visible rows")

	vl.ScrollToBottom()
	require.NotNil(t, vl.VisibleObject(39), "last dynamically-expanded item must be visible after ScrollToBottom")
	bottomEdge := vl.ItemY(39) + vl.heights[39]
	require.LessOrEqual(t, bottomEdge, vl.ScrollOffset().Y+vl.ViewportHeight()+1, "ScrollToBottom must settle at true bottom after row expansion")

	// 2. TabDeck.Register replacing the active slot keeps it mounted and visible.
	deck := NewTabDeck()
	var disposed1 bool
	var shown2 bool
	deck.Register(NewLazyTabSlot("a", &FuncTabController{
		BuildFn:   func() fyne.CanvasObject { return widget.NewLabel("old") },
		DisposeFn: func() { disposed1 = true },
	}, nil))
	deck.Select("a")
	require.Equal(t, "a", deck.ActiveID())

	deck.Register(NewLazyTabSlot("a", &FuncTabController{
		BuildFn:  func() fyne.CanvasObject { return widget.NewLabel("new") },
		OnShowFn: func() { shown2 = true },
	}, nil))
	require.True(t, disposed1)
	require.True(t, shown2)
	require.Equal(t, "a", deck.ActiveID())
	require.Len(t, deck.Container().Objects, 1)
}

// TestSettingsDeclarativeSearchMatchesBuiltTabs verifies every declarative search entry
// in settings_search.go resolves to a valid sectionIdx and exact SectionCard title across
// all lazily built Settings tabs (both with TTS enabled and disabled).
func TestSettingsDeclarativeSearchMatchesBuiltTabs(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.Translation.Enabled = true
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceSubtitles.Enabled = true
	for k, p := range cfg.Platforms {
		p.Enabled = true
		cfg.Platforms[k] = p
	}

	view, _, w, cleanup := newSidebarTestSettingsView(t, cfg)
	defer cleanup()

	tw := NewTwitchTabView(w, view.session)
	yt := NewYouTubeTabView(w, view.session)
	tk := NewTikTokTabView(w, view.session)
	kk := NewKickTabView(w, view.session)
	view.SetPlatformTabs(tw, yt, tk, kk)
	_ = view.Build()
	defer view.Close()

	// Collect declarative entries BEFORE mounting lazy sub-tabs.
	declEntries := view.buildSettingsSearchIndex()
	require.NotEmpty(t, declEntries)

	// Now build all lazy sub-tabs and verify every declarative entry's sectionIdx & cardTitle.
	view.EnsureAllTabsBuilt()

	for _, e := range declEntries {
		if e.TabItem == nil {
			continue
		}
		panel := view.panelForSettingsTab(e.TabItem)
		if e.SectionIdx >= 0 {
			require.NotNilf(t, panel, "declarative entry %q (%s) expects a sectionedPanel", e.Setting, e.Section)
			require.Lessf(t, e.SectionIdx, len(panel.sections), "declarative entry %q (%s › %s) has out-of-range sectionIdx=%d (have %d sections)",
				e.Setting, e.Section, e.Subsection, e.SectionIdx, len(panel.sections))
			if e.CardTitle != "" {
				card := findSectionCardByTitle(panel.sections[e.SectionIdx].Target, e.CardTitle)
				require.NotNilf(t, card, "declarative entry %q (%s › %s) cardTitle=%q did not match any SectionCard in section %d",
					e.Setting, e.Section, e.Subsection, e.CardTitle, e.SectionIdx)
				require.Truef(t, strings.EqualFold(strings.TrimSpace(card.Title), strings.TrimSpace(e.CardTitle)),
					"declarative entry %q (%s › %s) cardTitle=%q fell back to mismatched card %q",
					e.Setting, e.Section, e.Subsection, e.CardTitle, card.Title)
			}
		}
	}

	// Verify TTS-only platform search items are omitted when TTS is disabled.
	cfgNoTTS := config.DefaultConfig()
	cfgNoTTS.TTS.Enabled = false
	for k, p := range cfgNoTTS.Platforms {
		p.Enabled = true
		cfgNoTTS.Platforms[k] = p
	}
	view2, _, w2, cleanup2 := newSidebarTestSettingsView(t, cfgNoTTS)
	defer cleanup2()
	view2.SetPlatformTabs(
		NewTwitchTabView(w2, view2.session),
		NewYouTubeTabView(w2, view2.session),
		NewTikTokTabView(w2, view2.session),
		NewKickTabView(w2, view2.session),
	)
	_ = view2.Build()
	defer view2.Close()

	idxNoTTS := view2.buildSettingsSearchIndex()
	for _, e := range idxNoTTS {
		if e.Section == "Twitch" || e.Section == "YouTube" || e.Section == "Kick" || e.Section == "TikTok" {
			require.NotEqual(t, "Read Rules", e.Subsection, "TTS-disabled %s search should not expose Read Rules", e.Section)
			require.NotEqual(t, "Features & Alerts", e.Subsection, "TTS-disabled %s search should not expose Features & Alerts", e.Section)
			require.NotEqual(t, "Notifications", e.Subsection, "TTS-disabled %s search should not expose Notifications", e.Section)
			require.NotEqual(t, "Overrides", e.Subsection, "TTS-disabled %s search should not expose Overrides", e.Section)
		}
	}
}

// TestBotQueueInitialBindingVarDirtyAndReconcilerGuards verifies:
// 1. Newly mounted Execution Queue rows bind accurate non-hardcoded state on first render.
// 2. Expanding a bool/declared variable does not immediately mark it dirty.
// 3. PluginUIReconciler enforces monotonic revisions, ResetRevision, empty-text clear, and SVG hashing.
func TestBotQueueInitialBindingVarDirtyAndReconcilerGuards(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("BotAndReconciler")
	defer w.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Queues = []config.BotQueueDef{
		{ID: "default", Name: "Default Queue", Blocking: true, MaxPending: 50},
		{ID: "custom-conc", Name: "Fast Parallel", Blocking: false, MaxPending: 12},
	}
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "is_hype", Kind: "bool", DefaultValue: "true", Scope: "global_persistent"},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	bv := NewBotTabView(w, sess, func(string) {})
	_ = bv.Build()
	defer bv.Close()

	// 1. Initial queue row creation must bind Concurrent & Cap 12 (not hardcoded Blocking / empty cap).
	require.NotNil(t, bv.queuesBox)
	require.Len(t, bv.queuesBox.Objects, 2)
	var customTexts []string
	var collectTexts func(fyne.CanvasObject)
	collectTexts = func(o fyne.CanvasObject) {
		if o == nil || !o.Visible() {
			return
		}
		switch x := o.(type) {
		case *StatusPill:
			customTexts = append(customTexts, x.Text())
		case *canvas.Text:
			customTexts = append(customTexts, x.Text)
		case *widget.Label:
			customTexts = append(customTexts, x.Text)
		case *fyne.Container:
			for _, ch := range x.Objects {
				collectTexts(ch)
			}
		}
	}
	collectTexts(bv.queuesBox.Objects[1])
	require.Contains(t, customTexts, "Concurrent", "custom concurrent queue must render 'Concurrent' on initial mount")
	require.Contains(t, customTexts, "Cap 12", "custom queue must render 'Cap 12' on initial mount")
	require.NotContains(t, customTexts, "Built-in", "custom queue must hide 'Built-in' pill on initial mount")

	// 2. Building bool/declared variable editor must NOT fire markDirty on initial selection.
	dirty := false
	_, _ = buildBotVarValueEditorWithOpts("bool", "true", false, func() { dirty = true })
	require.False(t, dirty, "initializing bool variable editor must not mark variable dirty")

	// 3. PluginUIReconciler guards.
	rec := NewPluginUIReconciler(w, "v1", nil, ReconcilerCallbacks{})
	defer rec.Close()

	mkSnap := func(rev uint64, text string) *pluginv1.UISnapshot {
		return &pluginv1.UISnapshot{
			ViewId:   "v1",
			Revision: rev,
			Root: &pluginv1.UINode{
				Id: "t1",
				Kind: &pluginv1.UINode_Text{
					Text: &pluginv1.TextNode{Text: text, Wrap: true},
				},
			},
		}
	}
	rec.ApplySnapshot(mkSnap(5, "rev5"))
	require.Equal(t, uint64(5), rec.Revision())
	// Stale snapshot (rev 3 < 5) must be rejected.
	rec.ApplySnapshot(mkSnap(3, "stale"))
	require.Equal(t, uint64(5), rec.Revision())
	// ResetRevision allows a restarted plugin starting back at rev 1.
	rec.ResetRevision()
	rec.ApplySnapshot(mkSnap(1, "restarted"))
	require.Equal(t, uint64(1), rec.Revision())

	// SetProps with Text="" must clear wrapped RichText node.
	empty := ""
	rec.ApplyPatch(&pluginv1.UIPatchBatch{
		BaseRevision: 1,
		Revision:     2,
		Ops: []*pluginv1.UIPatchOp{{
			Op: &pluginv1.UIPatchOp_SetProps{
				SetProps: &pluginv1.SetPropsOp{TargetId: "t1", Text: &empty},
			},
		}},
	})
	rtNode := rec.nodes["t1"]
	require.NotNil(t, rtNode)
	require.NotNil(t, rtNode.richText)
	require.Equal(t, "", rtNode.richText.Segments[0].(*widget.TextSegment).Text)

	// Distinct inline SVGs must get distinct resource names.
	img1, img2 := &canvas.Image{}, &canvas.Image{}
	applyPluginImageData(img1, []byte(`<svg><circle r="1"/></svg>`))
	applyPluginImageData(img2, []byte(`<svg><rect width="2"/></svg>`))
	require.NotNil(t, img1.Resource)
	require.NotNil(t, img2.Resource)
	require.NotEqual(t, img1.Resource.Name(), img2.Resource.Name())
}

// TestCodeRabbitPR248FixesRace covers delivery-time TaskRunner validation & onDrop cleanup,
// PlatformStatusEvent separate badge-refresh coalescing, PluginsTabView dropped completion
// bookkeeping under live-bus eviction, and BotTabView Clear Feed generation barrier.
func TestCodeRabbitPR248FixesRace(t *testing.T) {
	// 1. TaskRunner delivery-time generation guard + onDrop cleanup on CancelKey and superseding RunLatest.
	bus := NewUIBus(WithSyncMode(true))
	defer bus.Close()
	runner := NewTaskRunner(context.Background(), bus)
	defer runner.Close()

	var applied []string
	var dropped atomic.Int32

	// Task 1 finishes and queues its uiPostEvent on sync bus (not flushed yet).
	runner.RunLatest("fetch", func(_ context.Context) UIEvent {
		return uiPostEvent{
			fn:     func() { applied = append(applied, "first") },
			onDrop: func() { dropped.Add(1) },
		}
	})
	runner.Wait()

	// Task 2 supersedes "fetch" BEFORE Task 1's queued UIBus event drains.
	runner.RunLatest("fetch", func(_ context.Context) UIEvent {
		return uiPostEvent{
			fn:     func() { applied = append(applied, "second") },
			onDrop: func() { dropped.Add(1) },
		}
	})
	runner.Wait()
	bus.Flush()
	require.Equal(t, []string{"second"}, applied, "superseded queued RunLatest result must be rejected at UI delivery")
	require.Equal(t, int32(1), dropped.Load(), "superseded uiPostEvent must run its onDrop cleanup")

	// CancelKey after emission (before flush) must also reject delivery and invoke onDrop.
	runner.RunLatest("fetch", func(_ context.Context) UIEvent {
		return uiPostEvent{
			fn:     func() { applied = append(applied, "cancelled") },
			onDrop: func() { dropped.Add(1) },
		}
	})
	runner.Wait()
	runner.CancelKey("fetch")
	bus.Flush()
	require.Equal(t, []string{"second"}, applied, "CancelKey must invalidate already-queued RunLatest event")
	require.Equal(t, int32(2), dropped.Load(), "cancelled queued uiPostEvent must run onDrop")

	// Keyed state must be fully pruned after delivery/drop.
	runner.mu.Lock()
	keyedLen := len(runner.keyed)
	runner.mu.Unlock()
	require.Zero(t, keyedLen, "keyed state must be pruned once guarded deliveries settle")

	// 2. PlatformStatusEvent badge refresh (empty status/detail) must NOT clobber a pending transition.
	var platEvents []PlatformStatusEvent
	Subscribe(bus, func(ev PlatformStatusEvent) {
		platEvents = append(platEvents, ev)
	})
	bus.Emit(PlatformStatusEvent{Platform: "twitch", Status: "connected", Detail: "Joined #chan"})
	bus.Emit(PlatformStatusEvent{Platform: "twitch", Status: "", Detail: ""})
	bus.Flush()
	require.Len(t, platEvents, 2, "badge refresh must use a distinct coalescing key from connection status transitions")
	require.Equal(t, "connected", platEvents[0].Status)
	require.Equal(t, "", platEvents[1].Status)

	// 3. PluginsTabView dropped completion on live-bus maxPending eviction still releases busyPlugins
	//    and recovers button state via coalesced refresh.
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("CodeRabbitPR248Race")

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	smallBus := NewUIBus(WithSyncMode(true), WithMaxPending(1))
	defer smallBus.Close()
	ptab := NewPluginsTabView(w, sess, nil)
	ptab.SetBus(smallBus)
	_ = ptab.Build()
	defer ptab.Close()

	opDone := make(chan struct{})
	ptab.runPluginOp("com.example.evict", "Working...", "Done", "Err: ", func() error {
		close(opDone)
		return nil
	})
	<-opDone
	// Flood discrete queue so the completion uiPostEvent is evicted on the live bus.
	require.Eventually(t, func() bool {
		smallBus.Emit(testDiscreteEvent{Seq: 1})
		smallBus.Emit(testDiscreteEvent{Seq: 2})
		smallBus.Flush()
		return !ptab.isPluginBusy("com.example.evict") && !ptab.reloadBtn.Disabled()
	}, 2*time.Second, 5*time.Millisecond, "evicted plugin op completion must release per-plugin busy state and re-enable reloadBtn")

	// 4. BotTabView Clear Feed generation barrier drops pre-clear queued transcripts but retains post-clear ones.
	botBus := NewUIBus(WithSyncMode(true))
	defer botBus.Close()
	bv := NewBotTabViewWithBus(w, sess, nil, botBus)
	_ = bv.Build()
	defer bv.Close()

	bv.SyncVoiceTranscript(bot.VoiceTranscriptEvent{RawText: "stale before clear"})
	// Simulate Clear Feed incrementing the generation before the queued event drains.
	bv.voiceFeedGen.Add(1)
	bv.voiceTranscriptHistory = nil
	bv.SyncVoiceTranscript(bot.VoiceTranscriptEvent{RawText: "fresh after clear"})
	botBus.Flush()

	require.Len(t, bv.voiceTranscriptHistory, 1, "pre-clear queued transcript must be discarded")
	require.Equal(t, "fresh after clear", bv.voiceTranscriptHistory[0].RawText)
}

// TestCodeRabbitPR248UIFixes covers newly added audio output subtitle rendering, lazy settings
// search keywords for omitted strip rules, overlay reset clearing pendingSave, LogsView duplicate
// live-append guard & heightCache pruning, and VirtualList.ScrollToIndex settling.
func TestCodeRabbitPR248UIFixes(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("CodeRabbitPR248UI")

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "out-1", Name: "Stream Alerts", DeviceName: "Virtual Cable A", Volume: 0.75},
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	sv := NewSettingsView(w, cfg, nil, nil)
	sv.SetSession(sess)
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "dev-a", Name: "Virtual Cable A"}}, nil
	})
	_ = sv.Build()
	defer sv.Close()

	// 1. Lazy declarative search finds "strip zalgo", "strip twitch emote", and "strip braille"
	//    before Rules & Safety mounts.
	searchIdx := sv.buildSettingsSearchIndex()
	for _, query := range []string{"strip zalgo", "strip twitch emote", "strip braille"} {
		matches := rankSettingsSearchEntries(searchIdx, query, settingsSearchMaxResults)
		require.NotEmpty(t, matches, "lazy settings search must find %q before Rules & Safety mounts", query)
	}

	// 2. Newly created Extra Audio Output row immediately renders device & volume subtitle.
	sv.EnsureTabBuilt(sv.audioDevicesTabItem)
	require.NotNil(t, sv.extraOutputsBox)
	require.Len(t, sv.extraOutputsBox.Objects, 1)
	var outLabels []string
	var walk func(obj fyne.CanvasObject)
	walk = func(obj fyne.CanvasObject) {
		switch o := obj.(type) {
		case *widget.Label:
			outLabels = append(outLabels, o.Text)
		case *fyne.Container:
			for _, child := range o.Objects {
				walk(child)
			}
		case *container.ThemeOverride:
			walk(o.Content)
		}
	}
	walk(sv.extraOutputsBox.Objects[0])
	require.Contains(t, outLabels, "Virtual Cable A • Volume: 75%", "new audio output row must populate subtitle on initial create")

	// 3. Overlay canvas reset clears pendingSave so Close() does not overwrite defaults.
	ce := newOverlayCanvasEditor(sv)
	ce.canvasW = 1280
	ce.canvasH = 720
	ce.scheduleSave("edited")
	require.NotNil(t, ce.pendingSave.Load())
	ce.resetToDefaults()
	require.Nil(t, ce.pendingSave.Load(), "resetToDefaults must clear pendingSave so Close does not clobber defaults")
	ce.Close()
	require.Equal(t, 1920, sess.Config().WebSocket.UnifiedOverlayWidth)

	// 4. LogsView skips duplicate live-append IDs and prunes heightCache on PushInMemoryEntry truncation.
	lv := NewLogsView(w, sess)
	lv.SetEmoteCache(NewEmoteCache(t.TempDir(), nil))
	lv.SetAvatarCache(NewAvatarCache(t.TempDir(), nil))
	_ = lv.Build()
	defer lv.Close()
	lv.SetTabActive(true)

	now := time.Now()
	lv.entries = []eventlog.Entry{{ID: "dup-1", CreatedAt: now, Platform: "twitch", Kind: "chat", UserName: "alice", RawText: "hello"}}
	lv.totalCount = 1
	lv.handleLiveUpdateBatch([]logsLiveUpdateEvent{
		{view: lv, ev: eventlog.LiveUpdate{Kind: eventlog.LiveUpdateAppend, Entry: &eventlog.Entry{ID: "dup-1", CreatedAt: now, Platform: "twitch", Kind: "chat", UserName: "alice", RawText: "hello"}}},
		{view: lv, ev: eventlog.LiveUpdate{Kind: eventlog.LiveUpdateAppend, Entry: &eventlog.Entry{ID: "new-2", CreatedAt: now.Add(time.Second), Platform: "twitch", Kind: "chat", UserName: "bob", RawText: "world"}}},
		{view: lv, ev: eventlog.LiveUpdate{Kind: eventlog.LiveUpdateAppend, Entry: &eventlog.Entry{ID: "new-2", CreatedAt: now.Add(time.Second), Platform: "twitch", Kind: "chat", UserName: "bob", RawText: "world"}}},
	})
	require.Equal(t, 2, lv.totalCount, "duplicate live-append IDs must not double-count or duplicate rows")
	require.Len(t, lv.entries, 2)

	for i := range maxLiveTailRows + 5 {
		id := fmt.Sprintf("inmem-prune-%d", i)
		lv.heightCache[id] = 40
		lv.PushInMemoryEntry(eventlog.Entry{ID: id, CreatedAt: now.Add(time.Duration(i) * time.Millisecond), Platform: "twitch", Kind: "chat", UserName: "u", RawText: "msg"})
	}
	require.Len(t, lv.entries, maxLiveTailRows)
	_, stillCached := lv.heightCache["inmem-prune-0"]
	require.False(t, stillCached, "truncated in-memory entries must be pruned from heightCache")

	// 5. VirtualList.ScrollToIndex settles when mounted rows expand beyond estimated height.
	const itemCount = 10
	expanded := make([]bool, itemCount)
	vl := NewVirtualList(
		func() int { return itemCount },
		func() fyne.CanvasObject {
			r := canvas.NewRectangle(color.Transparent)
			r.SetMinSize(fyne.NewSize(200, 100))
			return r
		},
		func(id int, obj fyne.CanvasObject) {
			r := obj.(*canvas.Rectangle)
			if id == 4 {
				expanded[id] = true
				r.SetMinSize(fyne.NewSize(200, 300))
			} else {
				r.SetMinSize(fyne.NewSize(200, 100))
			}
		},
	)
	vl.RowGap = 1
	vl.ItemMetrics = func(id int, _ float32) (float32, bool) {
		if expanded[id] {
			return 300, true
		}
		return 100, true
	}
	vl.Resize(fyne.NewSize(300, 200))
	vl.ScrollToIndex(5)
	top5 := vl.ItemY(5)
	bot5 := top5 + 100
	curY := vl.ScrollOffset().Y
	require.GreaterOrEqual(t, top5, curY-1, "target row top must remain within viewport after row expansion")
	require.LessOrEqual(t, bot5, curY+200+1, "target row bottom must remain within viewport after row expansion")
}

func TestCodeRabbitPR248Round2FixesRace(t *testing.T) {
	// 1. LogsView recovers dropped live appends via coalescing overflow refresh when UIBus overflows.
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("CodeRabbitRound2")

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfgStore, err := config.NewFileStore(config.TestLocations(t.TempDir()))
	require.NoError(t, err)
	require.NoError(t, cfgStore.Save(cfg))

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), cfgStore)
	defer func() { _ = sess.Close() }()

	sqlStore, err := eventlog.NewSQLiteBackend(filepath.Join(t.TempDir(), "events.db"))
	require.NoError(t, err)
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{ChatRetentionDays: 30, EventRetentionDays: 30}, sqlStore)
	logMgr.SetEnabled(true)
	sess.SetEventLogger(logMgr)

	smallBus := NewUIBus(WithSyncMode(true), WithMaxPending(2))
	defer smallBus.Close()

	lv := NewLogsViewWithBus(w, sess, smallBus)
	lv.SetEmoteCache(NewEmoteCache(t.TempDir(), nil))
	lv.SetAvatarCache(NewAvatarCache(t.TempDir(), nil))
	_ = lv.Build()
	defer lv.Close()
	lv.SetTabActive(true)

	// Record 5 chat entries via logMgr.Append while the bounded bus (maxPending=2)
	// has not flushed yet, forcing eviction of the oldest 3 discrete live updates
	// and verifying OnDrop -> coalesced logsOverflowRefreshEvent reconciles all 5 rows.
	now := time.Now().UTC()
	for i := range 5 {
		entry := &eventlog.Entry{
			ID:          fmt.Sprintf("ovf-%d", i),
			CreatedAt:   now.Add(time.Duration(i) * time.Millisecond),
			Platform:    "twitch",
			Channel:     "chan",
			Kind:        "chat",
			UserName:    fmt.Sprintf("user%d", i),
			DisplayName: fmt.Sprintf("User%d", i),
			RawText:     fmt.Sprintf("msg %d", i),
			Outcome:     eventlog.OutcomeSpoken,
			Spoken:      true,
		}
		require.NoError(t, logMgr.Append(context.Background(), entry))
	}
	require.GreaterOrEqual(t, smallBus.Stats().Dropped, uint64(3), "expected discrete queue eviction under maxPending=2")
	smallBus.Flush()
	lv.tasks.Wait()
	smallBus.Flush()
	require.Equal(t, 5, lv.totalCount, "overflow recovery query must reconcile dropped live appends")
	require.Len(t, lv.entries, 5)

	// Also verify hidden tab marks queryDirty on overflow and reconciles when shown.
	lv.SetTabActive(false)
	for i := 5; i < 9; i++ {
		entry := &eventlog.Entry{
			ID:          fmt.Sprintf("ovf-%d", i),
			CreatedAt:   now.Add(time.Duration(i) * time.Millisecond),
			Platform:    "twitch",
			Channel:     "chan",
			Kind:        "chat",
			UserName:    fmt.Sprintf("user%d", i),
			DisplayName: fmt.Sprintf("User%d", i),
			RawText:     fmt.Sprintf("msg %d", i),
			Outcome:     eventlog.OutcomeSpoken,
			Spoken:      true,
		}
		require.NoError(t, logMgr.Append(context.Background(), entry))
	}
	smallBus.Flush()
	require.True(t, lv.queryDirty, "hidden LogsView must defer overflow reconciliation via queryDirty")
	lv.SetTabActive(true)
	lv.tasks.Wait()
	smallBus.Flush()
	require.Equal(t, 9, lv.totalCount, "showing LogsView must reconcile deferred overflow")
	require.Len(t, lv.entries, 9)

	// 2. MainWindow flushes pending debounced volume save on quit before TaskRunner closes.
	volApp := test.NewApp()
	volCfg := config.DefaultConfig()
	volCfg.Audio.Volume = 0.85
	volStore, err := config.NewFileStore(config.TestLocations(t.TempDir()))
	require.NoError(t, err)
	require.NoError(t, volStore.Save(volCfg))

	volSess := app.NewSession(volCfg, secrets.NewMemoryStore(), volStore)
	mw := NewMainWindow(volApp, volSess)
	mw.volumeSlider.SetValue(42)
	require.True(t, mw.volumeSavePending.Load(), "slider edit must mark pending volume save")

	// Quit immediately (well within the 200ms debounce window) without changing geometry.
	mw.performQuit()
	select {
	case <-mw.closeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for MainWindow quit")
	}

	reloaded, loadErr := volStore.Load()
	require.NoError(t, loadErr)
	require.InDelta(t, 0.42, float64(reloaded.Audio.Volume), 0.005, "pending debounced volume must be persisted on quit")
}
