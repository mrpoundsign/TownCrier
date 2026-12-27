package ui

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/test"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
)

func makeSolidTestPNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestAvatarCacheMonogramAndCircularCrop(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cache := NewAvatarCache(t.TempDir(), nil)
	mono1 := cache.Load("twitch:alice", "", nil, "Alice", "twitch", nil)
	mono2 := cache.Load("twitch:alice", "", nil, "Alice", "twitch", nil)
	require.NotNil(t, mono1)
	require.Equal(t, mono1.Content(), mono2.Content(), "monogram must be deterministic")

	decoded, _, err := image.Decode(bytes.NewReader(mono1.Content()))
	require.NoError(t, err)
	require.Equal(t, avatarRenderSize, decoded.Bounds().Dx())
	require.Equal(t, avatarRenderSize, decoded.Bounds().Dy())
	// Corner pixel outside circle must be transparent
	_, _, _, a := decoded.At(0, 0).RGBA()
	require.Zero(t, a)
}

func TestAvatarCacheFetchDiskAndCooldown(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	var hits atomic.Int32
	pngData := makeSolidTestPNG(t, 80, 50, color.NRGBA{R: 0x34, G: 0xD3, B: 0x99, A: 0xFF})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData)
		case "/bad.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("not a png"))
		default:
			if n > 0 {
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cache := NewAvatarCache(dir, srv.Client())

	var wg sync.WaitGroup
	wg.Add(1)
	var loadedRes fyne.Resource
	initRes := cache.Load("kick:bob", "", func(_ context.Context) string {
		return srv.URL + "/ok.png"
	}, "Bob", "kick", func(res fyne.Resource) {
		loadedRes = res
		wg.Done()
	})
	require.NotNil(t, initRes)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async avatar load")
	}

	require.NotNil(t, loadedRes)
	decoded, _, err := image.Decode(bytes.NewReader(loadedRes.Content()))
	require.NoError(t, err)
	require.Equal(t, avatarRenderSize, decoded.Bounds().Dx())
	require.Equal(t, avatarRenderSize, decoded.Bounds().Dy())
	_, _, _, cornerA := decoded.At(0, 0).RGBA()
	require.Zero(t, cornerA, "circular crop corner should be transparent")
	r, g, b, centerA := decoded.At(avatarRenderSize/2, avatarRenderSize/2).RGBA()
	require.NotZero(t, centerA)
	require.InDelta(t, 0x34, int(r>>8), 2)
	require.InDelta(t, 0xD3, int(g>>8), 2)
	require.InDelta(t, 0x99, int(b>>8), 2)

	// Disk file should exist and serve a fresh cache instance without extra HTTP hits
	stem := avatarCacheStem("kick:bob")
	_, statErr := os.Stat(filepath.Join(dir, stem+".png"))
	require.NoError(t, statErr)

	hitsBeforeDisk := hits.Load()
	cache2 := NewAvatarCache(dir, srv.Client())
	diskRes := cache2.Load("kick:bob", srv.URL+"/ok.png", nil, "Bob", "kick", nil)
	require.Equal(t, loadedRes.Content(), diskRes.Content())
	require.Equal(t, hitsBeforeDisk, hits.Load())

	// Invalid image triggers cooldown without crashing
	badCh := make(chan struct{})
	_ = cache.Load("twitch:bad", srv.URL+"/bad.png", nil, "Bad", "twitch", func(_ fyne.Resource) {
		close(badCh)
	})
	// Wait briefly for bad fetch to finish and record failedAt
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cache.mu.Lock()
		_, failed := cache.failedAt[avatarCacheStem("twitch:bad")]
		cache.mu.Unlock()
		if failed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cache.mu.Lock()
	_, failed := cache.failedAt[avatarCacheStem("twitch:bad")]
	cache.mu.Unlock()
	require.True(t, failed, "invalid image should enter cooldown")
}

func TestAvatarIconWidgetSharedDecodedImageAndNoOpRefresh(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	res1 := fyne.NewStaticResource("avatar1.png", makeSolidTestPNG(t, 32, 32, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}))
	res2 := fyne.NewStaticResource("avatar2.png", makeSolidTestPNG(t, 32, 32, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF}))

	w1 := newAvatarIconWidget(res1, fyne.NewSize(32, 32), "alice", nil)
	w2 := newAvatarIconWidget(res1, fyne.NewSize(32, 32), "alice", nil)

	r1 := test.WidgetRenderer(w1).(*avatarIconRenderer)
	r2 := test.WidgetRenderer(w2).(*avatarIconRenderer)
	require.NotNil(t, r1.img.Image, "CreateRenderer should bind pre-decoded image.Image")
	_, isRGBA := r1.img.Image.(*image.RGBA)
	require.True(t, isRGBA, "decodedAvatarImage must cache *image.RGBA for zero-copy GL upload")
	require.Equal(t, canvas.ImageScaleFastest, r1.img.ScaleMode, "avatarIconWidget must use ImageScaleFastest to skip CPU CatmullRom.Scale")
	require.Same(t, r1.img.Image, r2.img.Image, "identical cached resource should share decoded pixel buffer")

	initialImg := r1.img.Image
	r1.Refresh()
	require.Same(t, initialImg, r1.img.Image, "no-op Refresh with unchanged resource must keep shared image")

	w1.SetResource(res2)
	require.NotNil(t, r1.img.Image)
	_, isRGBA2 := r1.img.Image.(*image.RGBA)
	require.True(t, isRGBA2, "updated avatar image must remain *image.RGBA")
	require.Equal(t, canvas.ImageScaleFastest, r1.img.ScaleMode)
	require.NotSame(t, initialImg, r1.img.Image, "SetResource with new resource must update decoded image")
}

func TestImageToRGBACopiesSubImageAndPaddedStride(t *testing.T) {
	parent := image.NewRGBA(image.Rect(0, 0, 16, 16))
	parent.SetRGBA(5, 6, color.RGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})
	sub := parent.SubImage(image.Rect(4, 4, 12, 12)).(*image.RGBA)
	require.False(t, sub.Rect.Min.Eq(image.Point{}))

	packed := imageToRGBA(sub)
	require.NotSame(t, sub, packed)
	require.True(t, packed.Rect.Min.Eq(image.Point{}))
	require.Equal(t, 8, packed.Rect.Dx())
	require.Equal(t, 8, packed.Rect.Dy())
	require.Equal(t, 8*4, packed.Stride)
	require.Equal(t, color.RGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}, packed.RGBAAt(1, 2))
}

func TestAvatarCacheWithStore_ExpirySurvivalETagAndClear(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	greenPNG := makeSolidTestPNG(t, 120, 120, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	rosePNG := makeSolidTestPNG(t, 120, 120, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})

	var expired atomic.Bool
	var serveRose atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if expired.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		if serveRose.Load() {
			_, _ = w.Write(rosePNG)
			return
		}
		_, _ = w.Write(greenPNG)
	}))
	defer srv.Close()

	storeDir := t.TempDir()
	store := app.NewAvatarStore(storeDir, srv.Client())
	defer store.Close()

	// Pre-populate AvatarStore, then mark upstream URL expired.
	_, _, _, ok := store.GetOrFetch(context.Background(), "tiktok", "alice", "thumb", srv.URL+"/alice-v1.png", nil)
	require.True(t, ok)
	expired.Store(true)
	hitsBefore := hits.Load()

	cache := NewAvatarCacheWithStore(store)
	res1 := cache.Load("tiktok:alice", srv.URL+"/alice-v1.png", nil, "Alice", "tiktok", nil)
	require.NotNil(t, res1)
	require.Equal(t, hitsBefore, hits.Load(), "UI cache must serve from AvatarStore without extra HTTP request")

	// No duplicate flat PNG file should be written directly under storeDir.
	flatEntries, err := os.ReadDir(storeDir)
	require.NoError(t, err)
	for _, ent := range flatEntries {
		require.True(t, ent.IsDir(), "expected no flat UI files directly in %s, got %s", storeDir, ent.Name())
	}

	decoded1, _, err := image.Decode(bytes.NewReader(res1.Content()))
	require.NoError(t, err)
	require.Equal(t, avatarRenderSize, decoded1.Bounds().Dx())
	r1, g1, b1, a1 := decoded1.At(avatarRenderSize/2, avatarRenderSize/2).RGBA()
	require.NotZero(t, a1)
	require.InDelta(t, 0x10, int(r1>>8), 2)
	require.InDelta(t, 0xB9, int(g1>>8), 2)
	require.InDelta(t, 0x81, int(b1>>8), 2)

	// Refresh AvatarStore to a new image (new ETag) -> UI AvatarCache must re-crop automatically.
	_, oldTag, _ := store.PeekCached("tiktok", "alice", "thumb")
	expired.Store(false)
	serveRose.Store(true)
	store.Remember("tiktok", "alice", srv.URL+"/alice-v2.png")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, curTag, hit := store.PeekCached("tiktok", "alice", "thumb")
		if hit && curTag != oldTag {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	res2 := cache.Load("tiktok:alice", srv.URL+"/alice-v2.png", nil, "Alice", "tiktok", nil)
	require.NotNil(t, res2)
	require.NotEqual(t, res1.Content(), res2.Content(), "ETag change must trigger circular re-crop")
	decoded2, _, err := image.Decode(bytes.NewReader(res2.Content()))
	require.NoError(t, err)
	r2, g2, b2, _ := decoded2.At(avatarRenderSize/2, avatarRenderSize/2).RGBA()
	require.InDelta(t, 0xF4, int(r2>>8), 2)
	require.InDelta(t, 0x3F, int(g2>>8), 2)
	require.InDelta(t, 0x5E, int(b2>>8), 2)

	// Invalidate & Clear evict in-memory circular crops cleanly.
	cache.Invalidate("tiktok:alice")
	cache.mu.Lock()
	_, existsAfterInv := cache.mem[avatarCacheStem("tiktok:alice")]
	cache.mu.Unlock()
	require.False(t, existsAfterInv)

	_ = cache.Load("tiktok:alice", "", nil, "Alice", "tiktok", nil)
	cache.Clear()
	cache.mu.Lock()
	memLen := len(cache.mem)
	cache.mu.Unlock()
	require.Zero(t, memLen)

	// New cleanDirect URL must clear UI failure cooldown immediately.
	expired.Store(true)
	doneBad := make(chan struct{})
	_ = cache.Load("tiktok:bob", srv.URL+"/expired.png", nil, "Bob", "tiktok", func(fyne.Resource) { close(doneBad) })
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cache.mu.Lock()
		_, failed := cache.failedAt[avatarCacheStem("tiktok:bob")]
		cache.mu.Unlock()
		if failed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cache.mu.Lock()
	_, bobFailed := cache.failedAt[avatarCacheStem("tiktok:bob")]
	cache.mu.Unlock()
	require.True(t, bobFailed)

	expired.Store(false)
	serveRose.Store(true)
	loadedCh := make(chan fyne.Resource, 1)
	syncRes := cache.Load("tiktok:bob", srv.URL+"/fresh.png", nil, "Bob", "tiktok", func(r fyne.Resource) {
		loadedCh <- r
	})
	isRose := func(res fyne.Resource) bool {
		if res == nil {
			return false
		}
		img, _, decErr := image.Decode(bytes.NewReader(res.Content()))
		if decErr != nil {
			return false
		}
		r, g, b, a := img.At(avatarRenderSize/2, avatarRenderSize/2).RGBA()
		return a > 0 && int(r>>8) >= 0xF0 && int(g>>8) <= 0x45 && int(b>>8) <= 0x65
	}
	if !isRose(syncRes) {
		select {
		case got := <-loadedCh:
			require.True(t, isRose(got), "expected rose avatar crop after cooldown reset")
		case <-time.After(2 * time.Second):
			t.Fatal("expected new direct URL to clear failure cooldown and fetch immediately")
		}
	}

	// Historical Load with older V1 URL must NOT downgrade V2 already in AvatarStore.
	store.Remember("tiktok", "alice", srv.URL+"/alice-v2.png")
	hitsBeforeHist := hits.Load()
	_ = cache.Load("tiktok:alice", srv.URL+"/alice-v1.png", nil, "Alice", "tiktok", nil)
	time.Sleep(40 * time.Millisecond)
	require.Equal(t, hitsBeforeHist, hits.Load(), "historical UI load must not trigger downgrade refresh to V1")

	// Clear() invalidation generation rejects in-flight fetch completions.
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-block
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(greenPNG)
	}))
	defer slowSrv.Close()
	uiSlow := NewAvatarCache(t.TempDir(), slowSrv.Client())
	_ = uiSlow.Load("twitch:slow", slowSrv.URL+"/slow.png", nil, "Slow", "twitch", nil)
	<-started
	uiSlow.Clear()
	close(block)
	time.Sleep(50 * time.Millisecond)
	uiSlow.mu.Lock()
	remaining := len(uiSlow.mem)
	uiSlow.mu.Unlock()
	require.Zero(t, remaining, "Clear must reject in-flight completion")

	// Bare username key canonicalizes to platform:user stem and receives live store updates.
	bareStem := avatarCacheStem("twitch:alice")
	_, _, _, ok = store.GetOrFetch(context.Background(), "twitch", "alice", "thumb", srv.URL+"/alice-v1.png", nil)
	require.True(t, ok)
	bareRes := cache.Load("Alice", "", nil, "Alice", "twitch", nil)
	require.NotNil(t, bareRes)
	cache.mu.Lock()
	_, foundCanonical := cache.mem[bareStem]
	cache.mu.Unlock()
	require.True(t, foundCanonical, "bare key must use canonical platform:user stem")

	// refreshWaiters are drained even when a background refresh settles unchanged/failed.
	cache.mu.Lock()
	cache.refreshWaiters[bareStem] = []avatarFetchWaiter{{fn: func(fyne.Resource) {}}}
	cache.mu.Unlock()
	cache.handleStoreUpdate(bareStem, nil, "", false)
	cache.mu.Lock()
	waiterCount := len(cache.refreshWaiters[bareStem])
	cache.mu.Unlock()
	require.Zero(t, waiterCount, "unchanged/failed refresh settlement must clear refreshWaiters")

	cache.Close()
}

func TestAvatarCacheStoreRefreshRaceAndStandaloneSSRF(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	v1 := makeSolidTestPNG(t, 48, 48, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	v2 := makeSolidTestPNG(t, 48, 48, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Path == "/v2.png" {
			_, _ = w.Write(v2)
			return
		}
		_, _ = w.Write(v1)
	}))
	defer srv.Close()

	// 1. Standalone default client blocks loopback SSRF fetches before hitting server.
	standalone := NewAvatarCache(t.TempDir(), nil)
	defer standalone.Close()
	standalone.fetchAndStore(avatarCacheStem("twitch:ssrf"), 0, srv.URL+"/v1.png", nil, nil)
	require.Zero(t, hits.Load(), "standalone default AvatarCache client must block loopback")

	// 2. Deterministic cold-cache loadFromStore vs handleStoreUpdate (!hasMem && len(waiters) == 0).
	store := app.NewAvatarStore(t.TempDir(), srv.Client())
	defer store.Close()
	_, _, v1ETag, ok := store.GetOrFetch(context.Background(), "twitch", "racer", "thumb", srv.URL+"/v1.png", nil)
	require.True(t, ok)

	cache := NewAvatarCacheWithStore(store)
	defer cache.Close()
	stem := avatarCacheStem("twitch:racer")

	peeked := make(chan struct{})
	resume := make(chan struct{})
	storeUpdated := make(chan struct{}, 4)
	unsubObs := store.SubscribeUpdates(func(gotStem string, _ []byte, _ string, changed bool) {
		if gotStem == stem && changed {
			select {
			case storeUpdated <- struct{}{}:
			default:
			}
		}
	})
	defer unsubObs()

	cache.onAfterPeekForTest = func(attempt int) {
		if attempt == 0 {
			close(peeked)
			<-resume
		}
	}

	gotCh := make(chan fyne.Resource, 1)
	go func() {
		gotCh <- cache.Load("twitch:racer", "", nil, "Racer", "twitch", nil)
	}()

	<-peeked
	// Unrelated stem updates during a paused loadFromStore must NOT bump this stem's version.
	for i := range 5 {
		cache.handleStoreUpdate(avatarCacheStem("twitch:other"+string(rune('0'+i))), v2, `"other"`, true)
	}
	// While loadFromStore is paused with cold c.mem and stale v1 bytes, refresh store to v2
	// so handleStoreUpdate runs through the !hasMem && len(waiters) == 0 branch.
	store.Remember("twitch", "racer", srv.URL+"/v2.png")
	var v2ETag string
	select {
	case <-storeUpdated:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for store update to v2")
	}
	_, v2ETag, ok = store.PeekCached("twitch", "racer", "thumb")
	require.True(t, ok)
	require.NotEqual(t, v1ETag, v2ETag)
	// Give async notifyLoop a moment to invoke cache.handleStoreUpdate before resuming loadFromStore.
	require.Eventually(t, func() bool {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if al := cache.activeLoads[stem]; al != nil {
			return al.version > 0
		}
		return false
	}, 2*time.Second, 5*time.Millisecond)
	close(resume)

	gotRes := <-gotCh
	require.NotNil(t, gotRes)
	cache.mu.Lock()
	memEntry := cache.mem[stem]
	waitersAfter := len(cache.refreshWaiters[stem])
	activeAfter := len(cache.activeLoads)
	cache.mu.Unlock()
	require.Equal(t, v2ETag, memEntry.etag, "cold-cache loadFromStore must NOT overwrite newer v2 with stale v1")
	require.Zero(t, waitersAfter)
	require.Zero(t, activeAfter, "activeLoads must be cleaned up when readers exit")

	// 3. Dropped fetch on full UI queue dispatches fallback monogram to waiters instead of hanging.
	qCache := NewAvatarCache(t.TempDir(), srv.Client())
	defer qCache.Close()
	qCache.mu.Lock()
	qCache.workersStarted = true // keep queue deterministically full without draining filler jobs
	for range cap(qCache.jobs) {
		qCache.jobs <- avatarUIFetchJob{stem: "filler"}
	}
	qCache.mu.Unlock()
	dropDone := make(chan fyne.Resource, 1)
	qCache.Load("twitch:dropped", srv.URL+"/v1.png", nil, "Drop", "twitch", func(r fyne.Resource) {
		dropDone <- r
	})
	select {
	case fallback := <-dropDone:
		require.NotNil(t, fallback)
	case <-time.After(2 * time.Second):
		t.Fatal("full UI queue must dispatch fallback resource instead of dropping callback")
	}

	// 4. Close() prevents late handleStoreUpdate from mutating cache state and Load after Close returns monogram.
	cache.Close()
	cache.handleStoreUpdate(stem, v1, `"late"`, true)
	cache.mu.Lock()
	closed := cache.closed
	memAfterClose := cache.mem[stem]
	cache.mu.Unlock()
	require.True(t, closed)
	require.Equal(t, v2ETag, memAfterClose.etag)
	afterCloseRes := cache.Load("twitch:afterclose", srv.URL+"/v1.png", nil, "After", "twitch", nil)
	require.NotNil(t, afterCloseRes)

	// 5. Standalone AvatarCache rejects oversized source dimensions before full decode.
	var bigBuf bytes.Buffer
	bigImg := image.NewRGBA(image.Rect(0, 0, avatarStandaloneMaxSrcDim+1, 1))
	require.NoError(t, png.Encode(&bigBuf, bigImg))
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(bigBuf.Bytes())
	}))
	defer bigSrv.Close()
	bigCache := NewAvatarCache(t.TempDir(), bigSrv.Client())
	defer bigCache.Close()
	bigDone := make(chan struct{}, 1)
	bigCache.Load("twitch:bigimg", bigSrv.URL+"/big.png", nil, "Big", "twitch", func(_ fyne.Resource) {
		bigDone <- struct{}{}
	})
	bigStem := avatarCacheStem("twitch:bigimg")
	require.Eventually(t, func() bool {
		bigCache.mu.Lock()
		defer bigCache.mu.Unlock()
		_, failed := bigCache.failedAt[bigStem]
		return failed
	}, 2*time.Second, 10*time.Millisecond, "oversized standalone avatar must fail cleanly")
	select {
	case <-bigDone:
		t.Fatal("oversized standalone avatar must not deliver a decoded image")
	default:
	}

	// 6. Store overflow sentinel clears refreshWaiters and bumps activeLoads versions.
	ovCache := NewAvatarCacheWithStore(store)
	defer ovCache.Close()
	ovStem := avatarCacheStem("twitch:overflow")
	ovCache.mu.Lock()
	ovCache.beginActiveLoadLocked(ovStem)
	ovCache.refreshWaiters[ovStem] = []avatarFetchWaiter{{fn: func(_ fyne.Resource) {}}}
	verBefore := ovCache.activeLoadVersionLocked(ovStem)
	ovCache.mu.Unlock()
	ovCache.handleStoreUpdate("", nil, "", false)
	ovCache.mu.Lock()
	verAfter := ovCache.activeLoadVersionLocked(ovStem)
	waitersAfterOv := len(ovCache.refreshWaiters[ovStem])
	ovCache.mu.Unlock()
	ovCache.endActiveLoad(ovStem)
	require.Greater(t, verAfter, verBefore)
	require.Zero(t, waitersAfterOv)

	// 7. Double retry-exhaustion during loadFromStore never returns nil or superseded snapshot.
	retryStore := app.NewAvatarStore(t.TempDir(), srv.Client())
	defer retryStore.Close()
	_, _, _, ok = retryStore.GetOrFetch(context.Background(), "twitch", "retryuser", "thumb", srv.URL+"/v1.png", nil)
	require.True(t, ok)
	retryCache := NewAvatarCacheWithStore(retryStore)
	defer retryCache.Close()
	retryStem := avatarCacheStem("twitch:retryuser")
	var peekHits atomic.Int32
	retryCache.onAfterPeekForTest = func(_ int) {
		peekHits.Add(1)
		retryCache.handleStoreUpdate(retryStem, v1, `"stale-bump"`, false)
	}
	res := retryCache.Load("twitch:retryuser", "", nil, "RetryUser", "twitch", nil)
	require.Equal(t, int32(2), peekHits.Load(), "both attempts must execute to reach retry exhaustion")
	require.NotNil(t, res, "retry exhaustion must return monogram or validated mem, never nil")

	// 8. Delayed thumbnail notice B must not consume a waiter registered observing B while newer
	// refresh C is active, and does not strand the waiter when no follow-up flight is running.
	dwEntered := make(chan struct{})
	dwRelease := make(chan struct{})
	var dwOnce sync.Once
	releaseDW := func() { dwOnce.Do(func() { close(dwRelease) }) }
	dwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(dwEntered)
		<-dwRelease
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(v2)
	}))
	defer dwSrv.Close()
	defer releaseDW()
	dwStore := app.NewAvatarStore(t.TempDir(), dwSrv.Client())
	defer dwStore.Close()
	waitCache := NewAvatarCacheWithStore(dwStore)
	defer waitCache.Close()
	waitStem := avatarCacheStem("twitch:delayedwaiter")
	dwStore.Remember("twitch", "delayedwaiter", dwSrv.URL+"/c.png")
	select {
	case <-dwEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for active refresh C to start")
	}
	gotWaiterCh := make(chan fyne.Resource, 2)
	waitCache.mu.Lock()
	waitCache.refreshWaiters[waitStem] = []avatarFetchWaiter{{
		fn:           func(r fyne.Resource) { gotWaiterCh <- r },
		observedETag: `"etagB"`,
	}}
	waitCache.mu.Unlock()
	waitCache.handleStoreUpdate(waitStem, v1, `"etagB"`, true)
	select {
	case <-gotWaiterCh:
		t.Fatal("delayed notice matching observedETag must NOT consume waiter while newer refresh is active")
	default:
	}
	waitCache.handleStoreUpdate(waitStem, v2, `"etagC"`, true)
	select {
	case r := <-gotWaiterCh:
		require.NotNil(t, r)
		require.Contains(t, r.Name(), "etagC")
	case <-time.After(time.Second):
		t.Fatal("newer refresh ETag must deliver to preserved waiter")
	}
	releaseDW()
	require.Eventually(t, func() bool { return !dwStore.HasActiveFlight(waitStem) }, 2*time.Second, 10*time.Millisecond)
	_, realETag, okReal := dwStore.PeekCached("twitch", "delayedwaiter", "thumb")
	require.True(t, okReal)
	orphanCh := make(chan fyne.Resource, 1)
	waitCache.mu.Lock()
	waitCache.refreshWaiters[waitStem] = []avatarFetchWaiter{{
		fn:           func(r fyne.Resource) { orphanCh <- r },
		observedETag: realETag,
	}}
	waitCache.mu.Unlock()
	waitCache.handleStoreUpdate(waitStem, v2, realETag, true)
	select {
	case r := <-orphanCh:
		require.NotNil(t, r)
	case <-time.After(time.Second):
		t.Fatal("settled same-ETag notice with no active flight must release waiter instead of stranding it")
	}

	// 9. finishFetch with superseded startGen must still dispatch current mem or fallback to inFlight waiters.
	mmCache := NewAvatarCacheWithStore(store)
	defer mmCache.Close()
	mmStem := avatarCacheStem("twitch:mismatch")
	mmFallback := generateMonogramAvatarResource("Mismatch", "twitch")
	mmGot := make(chan fyne.Resource, 1)
	mmCache.mu.Lock()
	mmCache.stemGen[mmStem] = 2
	mmCache.inFlight[mmStem] = []avatarFetchWaiter{{fn: func(r fyne.Resource) { mmGot <- r }}}
	mmCache.mu.Unlock()
	mmCache.finishFetch(mmStem, 1, nil, "", mmFallback)
	select {
	case r := <-mmGot:
		require.Equal(t, mmFallback, r)
	case <-time.After(time.Second):
		t.Fatal("gen-mismatched finishFetch must dispatch current mem or fallback instead of dropping waiters")
	}

	// 10. Delayed store notification with a superseded ETag must not regress c.mem[stem].
	staleStore := app.NewAvatarStore(t.TempDir(), srv.Client())
	defer staleStore.Close()
	_, _, _, ok = staleStore.GetOrFetch(context.Background(), "twitch", "staleetag", "thumb", srv.URL+"/v2.png", nil)
	require.True(t, ok)
	staleCache := NewAvatarCacheWithStore(staleStore)
	defer staleCache.Close()
	staleStem := avatarCacheStem("twitch:staleetag")
	curRes := staleCache.Load("twitch:staleetag", "", nil, "StaleETag", "twitch", nil)
	require.NotNil(t, curRes)
	staleCache.mu.Lock()
	curETag := staleCache.mem[staleStem].etag
	staleCache.mu.Unlock()
	staleCache.handleStoreUpdate(staleStem, v1, `"obsolete-etag"`, true)
	staleCache.mu.Lock()
	afterETag := staleCache.mem[staleStem].etag
	staleCache.mu.Unlock()
	require.Equal(t, curETag, afterETag, "delayed superseded notification must not regress c.mem")
}
