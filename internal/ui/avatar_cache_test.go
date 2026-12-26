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
