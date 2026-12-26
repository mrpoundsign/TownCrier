package app

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func makeTestPNG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestAvatarStore_FullThumbDiskPersistenceAndExpirySurvival(t *testing.T) {
	pngBytes := makeTestPNG(t, 200, 200, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})
	var hits atomic.Int32
	var expired atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if expired.Load() || r.URL.Path == "/expired" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/svg" {
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	store := NewAvatarStore(cacheDir, srv.Client())
	defer store.Close()

	ctx := context.Background()
	store.Remember("tiktok", "@Alice", srv.URL+"/alice.png")

	// Fetch full variant.
	fullData, fullCT, fullETag, ok := store.GetOrFetch(ctx, "tiktok", "alice", "full", "", nil)
	require.True(t, ok)
	require.Equal(t, "image/png", fullCT)
	require.NotEmpty(t, fullETag)
	require.Equal(t, pngBytes, fullData)

	fullCfg, _, err := image.DecodeConfig(bytes.NewReader(fullData))
	require.NoError(t, err)
	require.Equal(t, 200, fullCfg.Width)
	require.Equal(t, 200, fullCfg.Height)

	// Fetch thumb variant (must be <= 96x96 PNG).
	thumbData, thumbCT, thumbETag, ok := store.GetOrFetch(ctx, "tiktok", "alice", "thumb", "", nil)
	require.True(t, ok)
	require.Equal(t, "image/png", thumbCT)
	require.NotEmpty(t, thumbETag)
	require.NotEqual(t, fullETag, thumbETag)

	thumbCfg, _, err := image.DecodeConfig(bytes.NewReader(thumbData))
	require.NoError(t, err)
	require.Equal(t, avatarThumbSize, thumbCfg.Width)
	require.Equal(t, avatarThumbSize, thumbCfg.Height)

	// Simulate expired upstream URL and a brand-new AvatarStore reading from disk.
	expired.Store(true)
	prevHits := hits.Load()

	store2 := NewAvatarStore(cacheDir, srv.Client())
	defer store2.Close()
	require.True(t, store2.Has("tiktok", "alice"))

	diskFull, diskFullCT, diskFullETag, ok := store2.GetOrFetch(ctx, "tiktok", "alice", "full", "", nil)
	require.True(t, ok)
	require.Equal(t, "image/png", diskFullCT)
	require.Equal(t, fullETag, diskFullETag)
	require.Equal(t, pngBytes, diskFull)

	diskThumb, diskThumbCT, _, ok := store2.GetOrFetch(ctx, "tiktok", "alice", "thumb", "", nil)
	require.True(t, ok)
	require.Equal(t, "image/png", diskThumbCT)
	require.Equal(t, thumbData, diskThumb)
	require.Equal(t, prevHits, hits.Load(), "disk hit must not contact upstream")

	// Reject non-raster/SVG payloads.
	_, _, _, ok = store.GetOrFetch(ctx, "youtube", "svguser", "full", srv.URL+"/svg", nil)
	require.False(t, ok)

	// Remember with a fresh valid URL clears prior failure cooldown.
	_, _, _, ok = store.GetOrFetch(ctx, "youtube", "bob", "full", srv.URL+"/expired", nil)
	require.False(t, ok)
	expired.Store(false)
	store.Remember("youtube", "bob", srv.URL+"/bob.png")
	bobData, _, _, ok := store.GetOrFetch(ctx, "youtube", "bob", "full", "", nil)
	require.True(t, ok)
	require.Equal(t, pngBytes, bobData)
}

func TestAvatarStore_SingleFlightAndMemoryOnly(t *testing.T) {
	pngBytes := makeTestPNG(t, 120, 120, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		time.Sleep(40 * time.Millisecond)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	store := NewAvatarStore("", srv.Client())
	defer store.Close()

	var wg sync.WaitGroup
	results := make([]bool, 6)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			data, ct, _, ok := store.GetOrFetch(context.Background(), "kick", "streamer", "full", srv.URL+"/kick.png", nil)
			results[idx] = ok && ct == "image/png" && len(data) > 0
		}(i)
	}
	wg.Wait()
	for i, ok := range results {
		require.True(t, ok, "goroutine %d failed", i)
	}
	require.Equal(t, int32(1), hits.Load(), "expected single-flight to issue exactly 1 upstream fetch")
}

func TestBuildLocalAvatarURLAndSessionServeLocalAvatar(t *testing.T) {
	require.Equal(t, "/api/overlay/avatar?platform=tiktok&user=alice", BuildLocalAvatarURL("tiktok", "", "@alice"))
	require.Equal(t, "/api/overlay/avatar?channel=mrpoundsign&platform=twitch&user=bob", BuildLocalAvatarURL("Twitch", "mrpoundsign", "bob"))
	require.Empty(t, BuildLocalAvatarURL("unsupported", "", "alice"))
	require.Empty(t, BuildLocalAvatarURL("youtube", "", "@"))

	pngBytes := makeTestPNG(t, 64, 64, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	sess.AvatarStore().SetHTTPClient(srv.Client())
	sess.AvatarStore().Remember("youtube", "carol", srv.URL+"/carol.png")

	data, ct, etag, ok := sess.ServeLocalAvatar(context.Background(), "youtube", "", "carol", "full")
	require.True(t, ok)
	require.Equal(t, "image/png", ct)
	require.NotEmpty(t, etag)
	require.Equal(t, pngBytes, data)
}

func makeTestJPEG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

func TestNormalizeAvatarSourceURL(t *testing.T) {
	u1 := "https://p16-sign.tiktokcdn.com/tos/av1.webp?lk3s=abc&x-expires=111&x-signature=aaa&nonce=1"
	u2 := "https://p16-sign.tiktokcdn.com/tos/av1.webp?lk3s=xyz&x-expires=222&x-signature=bbb&nonce=9"
	u3 := "https://p16-sign.tiktokcdn.com/tos/av2.webp?x-expires=222&x-signature=bbb"
	require.Equal(t, normalizeAvatarSourceURL(u1), normalizeAvatarSourceURL(u2), "volatile signing params must normalize equal")
	require.NotEqual(t, normalizeAvatarSourceURL(u1), normalizeAvatarSourceURL(u3), "asset path change must differ")
	require.Equal(t, "https://example.com/a.png?keep=1", normalizeAvatarSourceURL("HTTPS://EXAMPLE.COM/a.png?keep=1&X-Amz-Signature=foo&v=123"))
}

func TestAvatarStore_URLChangeAcrossRestartAndFormatCleanup(t *testing.T) {
	pngBytes := makeTestPNG(t, 120, 120, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})
	jpgBytes := makeTestJPEG(t, 120, 120, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/v1/avatar":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/v2/avatar":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpgBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	ctx := context.Background()
	_, _, stem, ok := normalizeAvatarPlatformUser("tiktok", "alice")
	require.True(t, ok)

	store1 := NewAvatarStore(cacheDir, srv.Client())
	defer store1.Close()

	_, ct1, etag1, ok := store1.GetOrFetch(ctx, "tiktok", "alice", "full", srv.URL+"/v1/avatar?x-expires=100&x-signature=aaa", nil)
	require.True(t, ok)
	require.Equal(t, "image/png", ct1)
	_, err := os.Stat(filepath.Join(cacheDir, "full", stem+".png"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(cacheDir, "meta", stem+".url"))
	require.NoError(t, err)

	// New store after restart with only rotated signing params -> zero re-download.
	hitsBefore := hits.Load()
	store2 := NewAvatarStore(cacheDir, srv.Client())
	defer store2.Close()
	store2.Remember("tiktok", "alice", srv.URL+"/v1/avatar?x-expires=999&x-signature=zzz")
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, hitsBefore, hits.Load(), "rotated signed URL must not trigger re-download")

	// New store after restart with changed avatar path AND format (.png -> .jpg).
	store2.Remember("tiktok", "alice", srv.URL+"/v2/avatar?x-expires=999&x-signature=zzz")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(filepath.Join(cacheDir, "full", stem+".jpg")); statErr == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_, err = os.Stat(filepath.Join(cacheDir, "full", stem+".jpg"))
	require.NoError(t, err, "new .jpg file should be written")
	_, err = os.Stat(filepath.Join(cacheDir, "full", stem+".png"))
	require.True(t, os.IsNotExist(err), "stale .png file should be deleted on format change")

	// Restart a third store -> must read the new JPEG, not the old PNG.
	store3 := NewAvatarStore(cacheDir, srv.Client())
	defer store3.Close()
	data3, ct3, etag3, ok := store3.GetOrFetch(ctx, "tiktok", "alice", "full", "", nil)
	require.True(t, ok)
	require.Equal(t, "image/jpeg", ct3)
	require.NotEqual(t, etag1, etag3)
	require.Equal(t, jpgBytes, data3)
}

func TestAvatarStore_StaleWhileRevalidateAndFailureRetention(t *testing.T) {
	v1 := makeTestPNG(t, 100, 100, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	v2 := makeTestPNG(t, 100, 100, color.NRGBA{R: 0xF5, G: 0x9E, B: 0x0B, A: 0xFF})
	var serveV2 atomic.Bool
	var failUpstream atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failUpstream.Load() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		if serveV2.Load() {
			_, _ = w.Write(v2)
			return
		}
		_, _ = w.Write(v1)
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	store := NewAvatarStore(cacheDir, srv.Client())
	defer store.Close()
	store.SetRetentionPolicy(50*time.Millisecond, 24*time.Hour, 10*1024*1024)

	ctx := context.Background()
	_, _, stem, stemOk := normalizeAvatarPlatformUser("twitch", "bob")
	require.True(t, stemOk)

	d1, _, e1, ok := store.GetOrFetch(ctx, "twitch", "bob", "full", "", func(context.Context) string {
		return srv.URL + "/bob.png"
	})
	require.True(t, ok)
	require.Equal(t, v1, d1)

	// Age full file past TTL and fail upstream -> serves v1 and keeps v1 intact.
	oldTime := time.Now().Add(-2 * time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(cacheDir, "full", stem+".png"), oldTime, oldTime))
	failUpstream.Store(true)
	store.mu.Lock()
	entry := store.fullMem[stem]
	entry.fetchedAt = oldTime
	store.fullMem[stem] = entry
	store.mu.Unlock()

	hitsBeforeFail := hits.Load()
	gotFail, _, eFail, ok := store.GetOrFetch(ctx, "twitch", "bob", "full", "", func(context.Context) string {
		return srv.URL + "/bob.png"
	})
	require.True(t, ok)
	require.Equal(t, e1, eFail)
	require.Equal(t, v1, gotFail)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hits.Load() == hitsBeforeFail {
		time.Sleep(15 * time.Millisecond)
	}
	require.Greater(t, hits.Load(), hitsBeforeFail)
	stillV1, _, ok := store.PeekCached("twitch", "bob", "full")
	require.True(t, ok)
	require.Equal(t, v1, stillV1, "failed background refresh must preserve existing avatar")

	// Clear cooldown, recover upstream with v2 -> returns v1 immediately, then swaps to v2.
	failUpstream.Store(false)
	serveV2.Store(true)
	store.mu.Lock()
	delete(store.failedAt, stem)
	store.mu.Unlock()

	imm, _, _, ok := store.GetOrFetch(ctx, "twitch", "bob", "full", "", func(context.Context) string {
		return srv.URL + "/bob.png"
	})
	require.True(t, ok)
	require.Equal(t, v1, imm, "stale-while-revalidate must return cached copy immediately")

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, _, found := store.PeekCached("twitch", "bob", "full")
		if found && bytes.Equal(cur, v2) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	gotV2, _, ok := store.PeekCached("twitch", "bob", "full")
	require.True(t, ok)
	require.Equal(t, v2, gotV2, "background refresh should promote v2")
}

func TestAvatarStore_PruneInvalidateAndClear(t *testing.T) {
	pngBytes := makeTestPNG(t, 128, 128, color.NRGBA{R: 0x91, G: 0x46, B: 0xFF, A: 0xFF})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	store := NewAvatarStore(cacheDir, srv.Client())
	defer store.Close()

	ctx := context.Background()
	for _, u := range []string{"olduser", "miduser", "newuser"} {
		_, _, _, ok := store.GetOrFetch(ctx, "tiktok", u, "full", srv.URL+"/"+u+".png", nil)
		require.True(t, ok)
	}

	// Legacy flat <32-hex>.png and stale tmp file directly in cacheDir.
	legacyFlat := filepath.Join(cacheDir, "abcdef0123456789abcdef0123456789.png")
	require.NoError(t, os.WriteFile(legacyFlat, []byte("old"), 0o644))
	staleTmp := filepath.Join(cacheDir, "orphan.tmp")
	require.NoError(t, os.WriteFile(staleTmp, []byte("tmp"), 0o644))
	twoHoursAgo := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(staleTmp, twoHoursAgo, twoHoursAgo))

	setStemTimes := func(user string, ts time.Time) {
		_, _, stem, _ := normalizeAvatarPlatformUser("tiktok", user)
		for _, p := range []string{
			filepath.Join(cacheDir, "full", stem+".png"),
			filepath.Join(cacheDir, "thumb", stem+".png"),
			filepath.Join(cacheDir, "meta", stem+".url"),
		} {
			require.NoError(t, os.Chtimes(p, ts, ts))
		}
	}

	setStemTimes("olduser", time.Now().Add(-40*24*time.Hour))
	setStemTimes("miduser", time.Now().Add(-10*24*time.Hour))
	setStemTimes("newuser", time.Now().Add(-1*time.Hour))

	// Prune inactive (>30d) + legacy flat PNG + stale tmp.
	store.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 200*1024*1024)
	removed, freed := store.Prune()
	require.Equal(t, 1, removed)
	require.Greater(t, freed, int64(0))
	require.False(t, store.Has("tiktok", "olduser"))
	require.True(t, store.Has("tiktok", "miduser"))
	require.True(t, store.Has("tiktok", "newuser"))
	_, err := os.Stat(legacyFlat)
	require.True(t, os.IsNotExist(err), "legacy flat PNG should be removed")
	_, err = os.Stat(staleTmp)
	require.True(t, os.IsNotExist(err), "stale temp file should be removed")

	// Byte-budget prune should evict miduser (older than newuser).
	store.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 1)
	removedCap, _ := store.Prune()
	require.Equal(t, 2, removedCap)
	require.False(t, store.Has("tiktok", "miduser"))
	require.False(t, store.Has("tiktok", "newuser"))

	// Repopulate two users, test Invalidate (single) and Clear (all).
	_, _, _, ok := store.GetOrFetch(ctx, "youtube", "u1", "full", srv.URL+"/u1.png", nil)
	require.True(t, ok)
	_, _, _, ok = store.GetOrFetch(ctx, "youtube", "u2", "full", srv.URL+"/u2.png", nil)
	require.True(t, ok)

	store.Invalidate("youtube", "u1")
	require.False(t, store.Has("youtube", "u1"))
	require.True(t, store.Has("youtube", "u2"))

	cleared := store.Clear()
	require.GreaterOrEqual(t, cleared, 2)
	require.False(t, store.Has("youtube", "u2"))
}

func TestAvatarStore_RememberIfMissingAndSSRFAndLegacyFilenameSafety(t *testing.T) {
	vNew := makeTestPNG(t, 64, 64, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})
	vOld := makeTestPNG(t, 64, 64, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Path == "/old.png" {
			_, _ = w.Write(vOld)
			return
		}
		_, _ = w.Write(vNew)
	}))
	defer srv.Close()

	// 1. SSRF guard: default safe client must reject loopback httptest server.
	safeStore := NewAvatarStore(t.TempDir(), nil)
	defer safeStore.Close()
	_, _, _, ok := safeStore.GetOrFetch(context.Background(), "tiktok", "ssrf", "full", srv.URL+"/new.png", nil)
	require.False(t, ok, "default SSRF-safe client should refuse loopback avatar fetch")
	for _, blocked := range []string{"127.0.0.1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fc00::1", "fe80::1"} {
		require.True(t, isDisallowedAvatarIP(net.ParseIP(blocked)), "expected %s to be disallowed", blocked)
	}
	for _, allowed := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		require.False(t, isDisallowedAvatarIP(net.ParseIP(allowed)), "expected %s to be allowed", allowed)
	}

	// 2. RememberIfMissing must never overwrite an existing newer avatar.
	cacheDir := t.TempDir()
	store := NewAvatarStore(cacheDir, srv.Client())
	defer store.Close()

	_, _, _, ok = store.GetOrFetch(context.Background(), "youtube", "alice", "full", srv.URL+"/new.png", nil)
	require.True(t, ok)
	hitsAfterNew := hits.Load()
	store.RememberIfMissing("youtube", "alice", srv.URL+"/old.png")
	time.Sleep(40 * time.Millisecond)
	require.Equal(t, hitsAfterNew, hits.Load(), "RememberIfMissing must not refetch known viewer")
	got, _, ok := store.PeekCached("youtube", "alice", "full")
	require.True(t, ok)
	require.Equal(t, vNew, got)

	// RememberIfMissing DOES seed unknown viewers.
	store.RememberIfMissing("youtube", "charlie", srv.URL+"/old.png")
	require.True(t, store.Has("youtube", "charlie"))

	// 3. Prune must only delete 32-char lowercase hex legacy flat PNGs, preserving unrelated PNGs.
	unrelated := filepath.Join(cacheDir, "custom-icon.png")
	legacyHex := filepath.Join(cacheDir, "0123456789abcdef0123456789abcdef.png")
	require.NoError(t, os.WriteFile(unrelated, []byte("keep"), 0o644))
	require.NoError(t, os.WriteFile(legacyHex, []byte("drop"), 0o644))
	store.Prune()
	_, err := os.Stat(unrelated)
	require.NoError(t, err, "non-hex PNG must be preserved")
	_, err = os.Stat(legacyHex)
	require.True(t, os.IsNotExist(err), "32-char hex legacy flat PNG must be removed")
}
