package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk/ui"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestPluginUIReconcilerSnapshotPatchAndPreservation(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("ReconcilerTest")
	defer w.Close()

	var events []*pluginv1.UIEvent
	var resyncCalls atomic.Int32
	var toasts []string

	rec := NewPluginUIReconciler(w, "main", NewPluginImageCache(nil), ReconcilerCallbacks{
		OnUIEvent: func(ev *pluginv1.UIEvent) {
			events = append(events, ev)
		},
		OnResync: func() {
			resyncCalls.Add(1)
		},
		OnToast: func(msg string, _ pluginv1.SemanticTone) {
			toasts = append(toasts, msg)
		},
	})

	snap := ui.Snapshot("main", 1, ui.VBox("root",
		ui.Text("title", "Initial Title", ui.WithBold()),
		ui.Button("play", "Play", ui.WithIcon("play")),
		ui.TextInput("search", ui.WithPlaceholder("Type...")),
		ui.Slider("seek", 0, 100, 1, 10),
		ui.Progress("prog", 0.1),
		ui.Checkbox("chk", "Approve", false),
		ui.Select("sel", []string{"One", "Two"}, "One"),
		ui.VirtualList("vlist", []*pluginv1.VirtualListRow{
			ui.ListRow("k1", ui.HBox("r1", ui.Text("r1-lbl", "Song A"), ui.Button("r1-btn", "Skip"))),
		}, ui.WithListMinHeight(120)),
	))

	rec.ApplySnapshot(snap)
	w.SetContent(rec.Root())

	// Tap Button -> emits CLICK without crashing
	btn := rec.nodes["play"].btn
	require.NotNil(t, btn)
	test.Tap(btn)
	require.Len(t, events, 1)
	require.Equal(t, "play", events[0].GetNodeId())
	require.Equal(t, pluginv1.UIEventKind_UI_EVENT_KIND_CLICK, events[0].GetKind())

	// Focused TextInput suppresses programmatic SetValue unless force_value=true
	entry := rec.nodes["search"].entry
	require.NotNil(t, entry)
	entry.FocusGained()
	test.Type(entry, "beethoven")
	require.Equal(t, "beethoven", entry.Text)

	ok := rec.ApplyPatch(ui.PatchBatch("main", 1, 2,
		ui.SetText("title", "Patched Title"),
		ui.SetValue("search", "server-echo"),
		ui.SetProgress("prog", 0.5),
		ui.SetChecked("chk", true),
		ui.Toast("Now Playing", pluginv1.SemanticTone_TONE_SUCCESS),
	))
	require.True(t, ok)
	require.Equal(t, "Patched Title", rec.nodes["title"].richText.Segments[0].(*widget.TextSegment).Text)
	require.Equal(t, "beethoven", entry.Text, "focused TextInput must ignore non-forced SetValue")
	require.Equal(t, 0.5, rec.nodes["prog"].progressBar.Value)
	require.True(t, rec.nodes["chk"].check.Checked)
	require.Equal(t, []string{"Now Playing"}, toasts)

	// ForceValue overrides even while focused
	require.True(t, rec.ApplyPatch(ui.PatchBatch("main", 2, 3, ui.SetForceValue("search", ""))))
	require.Equal(t, "", entry.Text)

	// Slider active drag suppresses programmatic 1Hz SetValue updates until OnChangeEnded
	slider := rec.nodes["seek"].slider
	slider.Value = 33
	slider.OnChanged(33)
	require.True(t, rec.nodes["seek"].dragging)
	require.True(t, rec.ApplyPatch(ui.PatchBatch("main", 3, 4, ui.SetSlider("seek", 99))))
	require.Equal(t, float64(33), slider.Value, "active drag must suppress programmatic SetSlider")
	slider.OnChangeEnded(33)
	require.False(t, rec.nodes["seek"].dragging)
	require.True(t, rec.ApplyPatch(ui.PatchBatch("main", 4, 5, ui.SetSlider("seek", 77))))
	require.Equal(t, float64(77), slider.Value)

	// InsertChild, ReplaceSubtree, and RemoveChild
	require.True(t, rec.ApplyPatch(ui.PatchBatch("main", 5, 6,
		ui.InsertChild("root", 1, ui.Text("extra", "Inserted")),
		ui.ReplaceNode("extra", ui.Text("extra", "Replaced")),
	)))
	require.Equal(t, "Replaced", rec.nodes["extra"].richText.Segments[0].(*widget.TextSegment).Text)
	require.True(t, rec.ApplyPatch(ui.PatchBatch("main", 6, 7, ui.RemoveChild("extra"))))
	require.Nil(t, rec.nodes["extra"])

	// Base revision mismatch triggers resync callback
	mismatchOK := rec.ApplyPatch(ui.PatchBatch("main", 999, 1000, ui.SetText("title", "ShouldSkip")))
	require.False(t, mismatchOK)
	require.Equal(t, int32(1), resyncCalls.Load())
}

func TestPluginImageCacheFetchAndAllowlist(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 56, G: 189, B: 248, A: 255})
	require.NoError(t, png.Encode(&buf, img))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	cache := NewPluginImageCache(srv.Client())
	defer cache.Close()
	cache.allowHTTP = true

	// Disallowed host fails fast
	var errGot error
	cache.Fetch(srv.URL+"/thumb.png", []string{"i.ytimg.com"}, true, func(_ image.Image, err error) {
		errGot = err
	})
	require.Error(t, errGot)

	// Allowed host fetches asynchronously and hits LRU on second call
	done := make(chan image.Image, 1)
	cache.Fetch(srv.URL+"/thumb.png", []string{"127.0.0.1:*"}, true, func(res image.Image, err error) {
		require.NoError(t, err)
		done <- res
	})
	select {
	case got := <-done:
		require.NotNil(t, got)
		require.Equal(t, 4, got.Bounds().Dx())
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cached image fetch")
	}

	// Second fetch serves synchronously from LRU
	var syncHit image.Image
	cache.Fetch(srv.URL+"/thumb.png", []string{"127.0.0.1:*"}, true, func(res image.Image, err error) {
		require.NoError(t, err)
		syncHit = res
	})
	require.NotNil(t, syncHit)
	_ = fyne.NewSize(4, 4)

	// Redirect to a disallowed host is blocked without hitting target server.
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(buf.Bytes())
	}))
	defer targetSrv.Close()
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/secret.png", http.StatusFound)
	}))
	defer redirSrv.Close()

	redirCache := NewPluginImageCache(redirSrv.Client())
	defer redirCache.Close()
	redirCache.allowHTTP = true
	redirDone := make(chan error, 1)
	redirCache.Fetch(redirSrv.URL+"/start.png", []string{"127.0.0.1:*"}, true, func(_ image.Image, err error) {
		redirDone <- err
	})
	select {
	case rErr := <-redirDone:
		require.NoError(t, rErr)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for allowed redirect fetch")
	}
	targetHits.Store(0)
	_, _, _, denyErr := redirCache.downloadAndDecode(redirSrv.URL+"/start.png", []string{"example.com"}, true)
	require.Error(t, denyErr)
	require.Zero(t, targetHits.Load(), "redirect to disallowed host must be blocked")

	// Deterministic concurrent cross-plugin redirect allowlist isolation + same-policy fan-out.
	barrierEntered := make(chan struct{}, 2)
	barrierRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseBarrier := func() { releaseOnce.Do(func() { close(barrierRelease) }) }
	barrierRedirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		barrierEntered <- struct{}{}
		<-barrierRelease
		http.Redirect(w, r, targetSrv.URL+"/secret.png", http.StatusFound)
	}))
	defer barrierRedirSrv.Close()
	defer releaseBarrier() // LIFO: runs before barrierRedirSrv.Close() so failures cannot hang.

	redirURL, err := url.Parse(barrierRedirSrv.URL)
	require.NoError(t, err)
	targetURL, err := url.Parse(targetSrv.URL)
	require.NoError(t, err)
	isoCache := NewPluginImageCache(barrierRedirSrv.Client())
	defer isoCache.Close()
	isoCache.allowHTTP = true

	targetHits.Store(0)
	doneA := make(chan error, 1)
	doneA2 := make(chan error, 1)
	doneB := make(chan error, 1)
	isoCache.Fetch(barrierRedirSrv.URL+"/iso.png", []string{redirURL.Host, targetURL.Host}, true, func(_ image.Image, e error) {
		doneA <- e
	})
	select {
	case <-barrierEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for plugin A to enter barrier")
	}
	// Plugin A is actively in-flight; start same-policy waiter A2 and restricted Plugin B.
	isoCache.Fetch(barrierRedirSrv.URL+"/iso.png", []string{targetURL.Host, redirURL.Host}, true, func(_ image.Image, e error) {
		doneA2 <- e
	})
	isoCache.Fetch(barrierRedirSrv.URL+"/iso.png", []string{redirURL.Host}, true, func(_ image.Image, e error) {
		doneB <- e
	})
	select {
	case <-barrierEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for plugin B to enter barrier")
	}
	releaseBarrier()

	require.NoError(t, <-doneA, "plugin A with both hosts allowed should succeed")
	require.NoError(t, <-doneA2, "same-policy plugin A2 should fan out and succeed")
	require.ErrorIs(t, <-doneB, errPluginImageRedirectBlocked, "plugin B without redirect target allowed must fail concurrently")
	require.Equal(t, int32(1), targetHits.Load(), "same-policy fan-out should hit target exactly once")

	// Sequential cache hit must also re-validate cached redirect authorities.
	var seqErr error
	isoCache.Fetch(barrierRedirSrv.URL+"/iso.png", []string{redirURL.Host}, true, func(_ image.Image, e error) {
		seqErr = e
	})
	require.ErrorIs(t, seqErr, errPluginImageRedirectBlocked, "cached redirected image must be rejected for caller without target host")

	// Oversized source image dimensions rejected before full decode.
	var bigBuf bytes.Buffer
	bigImg := image.NewRGBA(image.Rect(0, 0, pluginImageMaxSrcDim+1, 1))
	require.NoError(t, png.Encode(&bigBuf, bigImg))
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(bigBuf.Bytes())
	}))
	defer bigSrv.Close()
	bigCache := NewPluginImageCache(bigSrv.Client())
	defer bigCache.Close()
	bigCache.allowHTTP = true
	_, _, _, bigErr := bigCache.downloadAndDecode(bigSrv.URL+"/big.png", nil, false)
	require.Error(t, bigErr)
	require.Contains(t, bigErr.Error(), "bounds")

	// Empty-host URL rejected synchronously before inflight.
	var emptyHostErr error
	isoCache.Fetch("https:///missing-host", nil, false, func(_ image.Image, e error) {
		emptyHostErr = e
	})
	require.ErrorIs(t, emptyHostErr, netguard.ErrInvalidOutboundURL)

	// Error redaction: malformed/credentialed redirects must not leak credentials or query tokens.
	leakRedirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://secretuser:secretpass@[::1]:bad/?token=supersecret")
		w.WriteHeader(http.StatusFound)
	}))
	defer leakRedirSrv.Close()
	leakCache := NewPluginImageCache(leakRedirSrv.Client())
	defer leakCache.Close()
	leakCache.allowHTTP = true
	_, _, _, leakErr := leakCache.downloadAndDecode(leakRedirSrv.URL+"/start?token=reqsecret", nil, false)
	require.Error(t, leakErr)
	require.NotContains(t, leakErr.Error(), "secretuser")
	require.NotContains(t, leakErr.Error(), "secretpass")
	require.NotContains(t, leakErr.Error(), "supersecret")
	require.NotContains(t, leakErr.Error(), "reqsecret")

	// Queue saturation, per-key waiter cap, and Close() waiter notification.
	satEntered := make(chan struct{}, pluginImageMaxConcurrency+2)
	satRelease := make(chan struct{})
	var satOnce sync.Once
	releaseSat := func() { satOnce.Do(func() { close(satRelease) }) }
	satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		satEntered <- struct{}{}
		<-satRelease
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(buf.Bytes())
	}))
	defer satSrv.Close()
	defer releaseSat() // LIFO: runs before satSrv.Close().
	satCache := NewPluginImageCache(satSrv.Client())
	satCache.allowHTTP = true

	satURL := satSrv.URL + "/item-0.png"
	closedWaiter := make(chan error, 1)
	satCache.Fetch(satURL, nil, false, func(_ image.Image, e error) { closedWaiter <- e })
	for i := 1; i < pluginImageMaxConcurrency; i++ {
		satCache.Fetch(satSrv.URL+"/item-"+string(rune('0'+i))+".png", nil, false, nil)
	}
	for range pluginImageMaxConcurrency {
		select {
		case <-satEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for workers to saturate")
		}
	}
	// Per-key waiter cap on saturated key (item-0 already has 1 waiter).
	for range pluginImageMaxWaiters - 1 {
		satCache.Fetch(satURL, nil, false, func(_ image.Image, _ error) {})
	}
	var waiterCapErr error
	satCache.Fetch(satURL, nil, false, func(_ image.Image, e error) { waiterCapErr = e })
	require.ErrorIs(t, waiterCapErr, errPluginImageWaitersFull)

	// Fill bounded queue and confirm next distinct URL fails fast.
	for i := range pluginImageQueueCap {
		satCache.Fetch(satSrv.URL+"/q/"+string(rune('a'+(i%26)))+string(rune('0'+(i/26)))+".png", nil, false, nil)
	}
	var queueFullErr error
	satCache.Fetch(satSrv.URL+"/overflow.png", nil, false, func(_ image.Image, e error) { queueFullErr = e })
	require.ErrorIs(t, queueFullErr, errPluginImageQueueFull)

	// Close() cancels in-flight/queued fetches and notifies pending waiters.
	satCache.Close()
	releaseSat()
	select {
	case cErr := <-closedWaiter:
		require.Error(t, cErr)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Close() to settle pending waiter")
	}
	var afterCloseErr error
	satCache.Fetch(satSrv.URL+"/after.png", nil, false, func(_ image.Image, e error) { afterCloseErr = e })
	require.ErrorIs(t, afterCloseErr, errPluginImageCacheClosed)

	// Default NewPluginImageCache(nil) blocks loopback via netguard.
	targetHits.Store(0)
	safeCache := NewPluginImageCache(nil)
	defer safeCache.Close()
	safeCache.allowHTTP = true
	_, _, _, ssrfErr := safeCache.downloadAndDecode(targetSrv.URL+"/secret.png", []string{"127.0.0.1:*"}, true)
	require.ErrorIs(t, ssrfErr, netguard.ErrBlockedOutboundIP)
	require.Zero(t, targetHits.Load())

	// Callback synchronously calling Close() must not deadlock.
	cbCloseCache := NewPluginImageCache(srv.Client())
	cbCloseCache.allowHTTP = true
	cbCloseDone := make(chan struct{}, 1)
	cbCloseCache.Fetch(srv.URL+"/close-in-cb.png", nil, false, func(_ image.Image, _ error) {
		cbCloseCache.Close()
		cbCloseDone <- struct{}{}
	})
	select {
	case <-cbCloseDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Close() invoked from Fetch callback deadlocked")
	}

	// Non-2xx HTTP reason phrase must not leak server-controlled text.
	statusClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Status:     "500 secret=leakme",
				Body:       http.NoBody,
				Header:     make(http.Header),
			}, nil
		}),
	}
	statusCache := NewPluginImageCache(statusClient)
	defer statusCache.Close()
	statusCache.allowHTTP = true
	_, _, _, statusErr := statusCache.downloadAndDecode("http://127.0.0.1/status.png", nil, false)
	require.Error(t, statusErr)
	require.Contains(t, statusErr.Error(), "500")
	require.NotContains(t, statusErr.Error(), "leakme")

	// Ambiguous policy delimiters and enforcement mode cannot collide.
	k1 := pluginImagePolicyKey("https://example.com/a.png", []string{"a.com\x00b.com"}, true)
	k2 := pluginImagePolicyKey("https://example.com/a.png", []string{"a.com", "b.com"}, true)
	k3 := pluginImagePolicyKey("https://example.com/a.png", []string{"a|b"}, true)
	k4 := pluginImagePolicyKey("https://example.com/a.png", []string{"a", "b"}, true)
	k5 := pluginImagePolicyKey("https://example.com/a.png", nil, false)
	k6 := pluginImagePolicyKey("https://example.com/a.png", nil, true)
	require.NotEqual(t, k1, k2)
	require.NotEqual(t, k3, k4)
	require.NotEqual(t, k5, k6)

	// Successful fetch completing concurrently with Close() returns errPluginImageCacheClosed exactly once.
	raceEntered := make(chan struct{})
	releaseRace := make(chan struct{})
	raceClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			close(raceEntered)
			<-releaseRace
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       ioNopCloser(bytes.NewReader(buf.Bytes())),
				Header:     http.Header{"Content-Type": []string{"image/png"}},
			}, nil
		}),
	}
	raceCache := NewPluginImageCache(raceClient)
	raceCache.allowHTTP = true
	var raceCalls atomic.Int32
	raceErrCh := make(chan error, 1)
	raceCache.Fetch("http://127.0.0.1/race.png", nil, false, func(_ image.Image, e error) {
		raceCalls.Add(1)
		raceErrCh <- e
	})
	<-raceEntered
	closeDone := make(chan struct{})
	go func() {
		raceCache.Close()
		close(closeDone)
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseRace)
	<-closeDone
	select {
	case rErr := <-raceErrCh:
		require.ErrorIs(t, rErr, errPluginImageCacheClosed)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for closed fetch callback")
	}
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, int32(1), raceCalls.Load(), "callback must fire exactly once")

	// Blocked dispatcher bounds deliverQueue + inflight at pluginImageMaxOutstanding.
	dispEntered := make(chan struct{})
	dispRelease := make(chan struct{})
	dispCache := NewPluginImageCache(srv.Client())
	dispCache.allowHTTP = true
	var dispOnce sync.Once
	releaseDisp := func() { dispOnce.Do(func() { close(dispRelease) }) }
	defer releaseDisp()
	defer dispCache.Close()

	dispCache.Fetch(srv.URL+"/disp-blocker.png", nil, false, func(_ image.Image, _ error) {
		close(dispEntered)
		<-dispRelease
	})
	select {
	case <-dispEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for dispatcher callback to block")
	}
	var gotSatErr atomic.Int32
	for i := range pluginImageMaxOutstanding + 10 {
		dispCache.Fetch(srv.URL+"/disp-"+string(rune('a'+(i%26)))+string(rune('0'+(i/26)))+".png", nil, false, func(_ image.Image, e error) {
			if e == errPluginImageQueueFull {
				gotSatErr.Add(1)
			}
		})
	}
	require.Eventually(t, func() bool {
		dispCache.mu.Lock()
		n := len(dispCache.deliverQueue) + len(dispCache.inflight)
		dispCache.mu.Unlock()
		return n <= pluginImageMaxOutstanding
	}, 2*time.Second, 10*time.Millisecond)
	require.Positive(t, gotSatErr.Load(), "blocked dispatcher must trigger admission saturation")
	releaseDisp()

	// Concurrent Close() callers both wait until teardown completes.
	ccEntered := make(chan struct{})
	ccRelease := make(chan struct{})
	var ccOnce sync.Once
	releaseCC := func() { ccOnce.Do(func() { close(ccRelease) }) }
	ccClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			close(ccEntered)
			<-ccRelease
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		}),
	}
	ccCache := NewPluginImageCache(ccClient)
	ccCache.allowHTTP = true
	defer releaseCC()
	ccCache.Fetch("http://127.0.0.1/cc.png", nil, false, nil)
	select {
	case <-ccEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for concurrent Close() fetch to start")
	}
	ccDone1 := make(chan struct{})
	ccDone2 := make(chan struct{})
	go func() { ccCache.Close(); close(ccDone1) }()
	require.Eventually(t, func() bool {
		ccCache.mu.Lock()
		defer ccCache.mu.Unlock()
		return ccCache.closed
	}, 2*time.Second, 5*time.Millisecond)
	go func() { ccCache.Close(); close(ccDone2) }()
	select {
	case <-ccDone2:
		t.Fatal("second PluginImageCache.Close() returned before teardown finished")
	case <-time.After(30 * time.Millisecond):
	}
	releaseCC()
	for _, ch := range []chan struct{}{ccDone1, ccDone2} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("PluginImageCache.Close() failed to complete")
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func ioNopCloser(r *bytes.Reader) *nopCloserReader { return &nopCloserReader{Reader: r} }

type nopCloserReader struct{ *bytes.Reader }

func (n *nopCloserReader) Close() error { return nil }

func TestPluginUIReconcilerApplySnapshotPreservesCanvasFocusAndCursor(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("ReconcilerFocusTest")
	defer w.Close()

	var mu sync.Mutex
	var events []*pluginv1.UIEvent
	rec := NewPluginUIReconciler(w, "main", NewPluginImageCache(nil), ReconcilerCallbacks{
		OnUIEvent: func(ev *pluginv1.UIEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})

	snap1 := ui.Snapshot("main", 1, ui.VBox("root",
		ui.TextInput("search", ui.WithValue(""), ui.WithDebounce(50)),
	))
	rec.ApplySnapshot(snap1)
	w.SetContent(rec.Root())

	entry := rec.nodes["search"].entry
	require.NotNil(t, entry)
	w.Canvas().Focus(entry)
	test.Type(entry, "hello")
	entry.CursorColumn = 3
	require.Equal(t, "hello", entry.Text)
	require.True(t, rec.nodes["search"].hasPending)

	// Full snapshot arrives with stale server Value "he" while user has typed "hello"
	snap2 := ui.Snapshot("main", 2, ui.VBox("root",
		ui.TextInput("search", ui.WithValue("he"), ui.WithDebounce(50)),
	))
	rec.ApplySnapshot(snap2)

	newEntry := rec.nodes["search"].entry
	require.NotNil(t, newEntry)
	require.NotSame(t, entry, newEntry)
	require.Equal(t, newEntry, w.Canvas().Focused(), "ApplySnapshot must restore Fyne canvas focus to rebuilt TextInput")
	require.Equal(t, "hello", newEntry.Text)
	require.Equal(t, 3, newEntry.CursorColumn)

	mu.Lock()
	syncCount := len(events)
	mu.Unlock()
	require.Equal(t, 0, syncCount, "discarded entry FocusLost must not emit stale CHANGE synchronously during ApplySnapshot")

	// Wait past the 50ms debounce to verify the re-armed timer delivers "hello"
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) == 1 && events[0].GetStringValue() == "hello"
	}, 2*time.Second, 15*time.Millisecond)
}

func TestPluginImageCacheDownscalesOversizedThumbnails(t *testing.T) {
	large := image.NewRGBA(image.Rect(0, 0, 1024, 512))
	scaled := downscalePluginImage(large, pluginImageMaxDim)
	require.Equal(t, 256, scaled.Bounds().Dx())
	require.Equal(t, 128, scaled.Bounds().Dy())

	small := image.NewRGBA(image.Rect(0, 0, 128, 128))
	kept := downscalePluginImage(small, pluginImageMaxDim)
	require.Equal(t, 128, kept.Bounds().Dx())
	require.Equal(t, 128, kept.Bounds().Dy())
}

func TestPluginUIReconciler_ImageNodeSVG(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("test")
	defer w.Close()

	rec := NewPluginUIReconciler(w, "main", NewPluginImageCache(nil), ReconcilerCallbacks{})
	svgData := []byte(`  <svg xmlns="http://www.w3.org/2000/svg" width="120" height="60"><rect width="120" height="60" fill="#0F172A"/></svg>`)
	snap := ui.Snapshot("main", 1, ui.VBox("root",
		&pluginv1.UINode{
			Id: "svg_img",
			Kind: &pluginv1.UINode_Image{
				Image: &pluginv1.ImageNode{
					Data:     svgData,
					Width:    120,
					Height:   60,
					FillMode: pluginv1.ImageFillMode_IMAGE_FILL_CONTAIN,
				},
			},
		},
	))
	rec.ApplySnapshot(snap)
	w.SetContent(rec.Root())

	node := rec.nodes["svg_img"]
	require.NotNil(t, node)
	require.NotNil(t, node.imgCanvas)
	require.NotNil(t, node.imgCanvas.Resource)
	require.Equal(t, svgData, node.imgCanvas.Resource.Content())
}

func TestSanitizePluginExportFilename(t *testing.T) {
	require.Equal(t, "export.bin", sanitizePluginExportFilename(""))
	require.Equal(t, "export.bin", sanitizePluginExportFilename(".."))
	require.Equal(t, "export.bin", sanitizePluginExportFilename("."))
	require.Equal(t, "cloud.svg", sanitizePluginExportFilename("../../evil/cloud.svg"))
	require.Equal(t, "cloud.svg", sanitizePluginExportFilename(`..\..\evil\cloud.svg`))
	require.Equal(t, "my_cloud.svg", sanitizePluginExportFilename("my_cloud.svg"))
}

func TestPluginUIReconciler_SaveFileOp(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("test")
	defer w.Close()

	rec := NewPluginUIReconciler(w, "main", NewPluginImageCache(nil), ReconcilerCallbacks{})
	rec.ApplySnapshot(ui.Snapshot("main", 1, ui.VBox("root", ui.Text("lbl", "hi"))))

	ok := rec.ApplyPatch(ui.PatchBatch("main", 1, 2,
		ui.SaveFile("wordcloud.svg", []byte("<svg/>"), "image/svg+xml"),
	))
	require.True(t, ok)
	require.Equal(t, uint64(2), rec.revision)
}
