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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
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

	// Reject non-raster/SVG payloads (reset expired so handler actually serves HTTP 200 SVG).
	expired.Store(false)
	hitsBeforeSVG := hits.Load()
	_, _, _, ok = store.GetOrFetch(ctx, "youtube", "svguser", "full", srv.URL+"/svg", nil)
	require.False(t, ok)
	require.Greater(t, hits.Load(), hitsBeforeSVG, "SVG test must actually contact the SVG endpoint")

	// Remember with a fresh valid URL clears prior failure cooldown.
	_, _, _, ok = store.GetOrFetch(ctx, "youtube", "bob", "full", srv.URL+"/expired", nil)
	require.False(t, ok)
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
	waitForAvatarFlights(t, store2)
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

	waitForAvatarFlights(t, store)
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
	waitForAvatarFlights(t, store)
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

	// Legacy flat <32-hex>.png and stale tmp files directly in cacheDir, plus non-token .tmp backups to preserve.
	legacyFlat := filepath.Join(cacheDir, "abcdef0123456789abcdef0123456789.png")
	require.NoError(t, os.WriteFile(legacyFlat, []byte("old"), 0o644))
	staleTmp := filepath.Join(cacheDir, "abcdef0123456789abcdef0123456789.png.tmp")
	require.NoError(t, os.WriteFile(staleTmp, []byte("tmp"), 0o644))
	staleHexTmp := filepath.Join(cacheDir, "full", "abcdef0123456789abcdef0123456789.png.deadbeef1234.tmp")
	require.NoError(t, os.WriteFile(staleHexTmp, []byte("tmp"), 0o644))
	staleDecTmp := filepath.Join(cacheDir, "full", "abcdef0123456789abcdef0123456789.png.123456.tmp")
	require.NoError(t, os.WriteFile(staleDecTmp, []byte("tmp"), 0o644))
	backupTmp := filepath.Join(cacheDir, "full", "abcdef0123456789abcdef0123456789.png.backup.tmp")
	require.NoError(t, os.WriteFile(backupTmp, []byte("keep"), 0o644))
	archiveTmp := filepath.Join(cacheDir, "full", "abcdef0123456789abcdef0123456789.png.archive.tmp")
	require.NoError(t, os.WriteFile(archiveTmp, []byte("keep"), 0o644))
	twoHoursAgo := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{staleTmp, staleHexTmp, staleDecTmp, backupTmp, archiveTmp} {
		require.NoError(t, os.Chtimes(p, twoHoursAgo, twoHoursAgo))
	}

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

	// Prune inactive (>30d) + legacy flat PNG + stale exact-token tmp files; preserve backup/archive tmp files.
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
	_, err = os.Stat(staleHexTmp)
	require.True(t, os.IsNotExist(err), "stale hex temp file should be removed")
	_, err = os.Stat(staleDecTmp)
	require.True(t, os.IsNotExist(err), "stale decimal temp file should be removed")
	_, err = os.Stat(backupTmp)
	require.NoError(t, err, "backup.tmp must be preserved")
	_, err = os.Stat(archiveTmp)
	require.NoError(t, err, "archive.tmp must be preserved")

	// Byte-budget prune should evict miduser (older than newuser).
	store.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 1)
	removedCap, _ := store.Prune()
	require.Equal(t, 2, removedCap)
	require.False(t, store.Has("tiktok", "miduser"))
	require.False(t, store.Has("tiktok", "newuser"))

	// Repopulate two users under normal budget, test Invalidate (single) and Clear (all).
	store.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 200*1024*1024)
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
	_, err = os.Stat(backupTmp)
	require.NoError(t, err, "Clear() must preserve backup.tmp")
	_, err = os.Stat(archiveTmp)
	require.NoError(t, err, "Clear() must preserve archive.tmp")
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

	// 1. SSRF guard: pass newSafeAvatarHTTPClient() explicitly so we exercise the real safe dialer
	// instead of hitting the default-client test shortcut.
	safeStore := NewAvatarStore(t.TempDir(), newSafeAvatarHTTPClient())
	defer safeStore.Close()
	_, _, _, ok := safeStore.GetOrFetch(context.Background(), "tiktok", "ssrf", "full", srv.URL+"/new.png", nil)
	require.False(t, ok, "SSRF-safe client should refuse loopback avatar fetch")
	require.Zero(t, hits.Load(), "SSRF-safe dialer must block loopback before any HTTP request arrives")
	for _, blocked := range []string{"127.0.0.1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "64:ff9b::169.254.169.254", "2002:7f00:0001::1", "2001::1"} {
		require.True(t, netguard.IsBlockedOutboundNetIP(net.ParseIP(blocked)), "expected %s to be disallowed", blocked)
	}
	for _, allowed := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		require.False(t, netguard.IsBlockedOutboundNetIP(net.ParseIP(allowed)), "expected %s to be allowed", allowed)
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

func waitForAvatarFlights(t *testing.T, store *AvatarStore) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		n := len(store.inFlight)
		store.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for AvatarStore flights to finish")
}

func TestAvatarStore_HardeningEdgeCases(t *testing.T) {
	v1 := makeTestPNG(t, 64, 64, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	v2 := makeTestPNG(t, 64, 64, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})
	blockV1 := make(chan struct{})
	v1Started := make(chan struct{}, 1)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/slow-v1.png":
			select {
			case v1Started <- struct{}{}:
			default:
			}
			<-blockV1
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(v1)
		case "/v2.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(v2)
		case "/v1.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(v1)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Mid-flight URL change chains a follow-up fetch so latest URL wins.
	cacheDir := t.TempDir()
	store := NewAvatarStore(cacheDir, srv.Client())
	defer store.Close()
	store.Remember("tiktok", "chain", srv.URL+"/slow-v1.png")
	<-v1Started
	store.Remember("tiktok", "chain", srv.URL+"/v2.png")
	close(blockV1)
	waitForAvatarFlights(t, store)
	gotChain, _, ok := store.PeekCached("tiktok", "chain", "full")
	require.True(t, ok)
	require.Equal(t, v2, gotChain, "mid-flight URL change should chain and promote v2")

	// 2. Per-URL failure cooldown: repeated Remember(badURL) must NOT bypass cooldown.
	store.SetRetentionPolicy(50*time.Millisecond, 24*time.Hour, 10*1024*1024)
	_, _, _, ok = store.GetOrFetch(context.Background(), "youtube", "cool", "full", srv.URL+"/v1.png", nil)
	require.True(t, ok)
	store.Remember("youtube", "cool", srv.URL+"/bad-url.png")
	waitForAvatarFlights(t, store)
	hitsAfterFirstBad := hits.Load()
	store.Remember("youtube", "cool", srv.URL+"/bad-url.png")
	waitForAvatarFlights(t, store)
	require.Equal(t, hitsAfterFirstBad, hits.Load(), "repeated failure of same new URL must respect cooldown")

	// 3. Stale refresh prefers resolveFn over old remembered URL.
	_, _, twitchStem, _ := normalizeAvatarPlatformUser("twitch", "res")
	_, _, _, ok = store.GetOrFetch(context.Background(), "twitch", "res", "full", "", func(context.Context) string {
		return srv.URL + "/v1.png"
	})
	require.True(t, ok)
	oldTime := time.Now().Add(-2 * time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(cacheDir, "full", twitchStem+".png"), oldTime, oldTime))
	store.mu.Lock()
	ent := store.fullMem[twitchStem]
	ent.fetchedAt = oldTime
	store.fullMem[twitchStem] = ent
	store.mu.Unlock()
	imm, _, _, ok := store.GetOrFetch(context.Background(), "twitch", "res", "full", "", func(context.Context) string {
		return srv.URL + "/v2.png"
	})
	require.True(t, ok)
	require.Equal(t, v1, imm)
	waitForAvatarFlights(t, store)
	gotRes, _, ok := store.PeekCached("twitch", "res", "full")
	require.True(t, ok)
	require.Equal(t, v2, gotRes, "stale refresh must re-resolve via resolveFn")

	// 4. Caller context cancellation must not fail the shared flight or record cooldown.
	blockCancel := make(chan struct{})
	cancelStarted := make(chan struct{}, 1)
	cancelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case cancelStarted <- struct{}{}:
		default:
		}
		<-blockCancel
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(v2)
	}))
	defer cancelSrv.Close()
	cStore := NewAvatarStore(t.TempDir(), cancelSrv.Client())
	defer cStore.Close()
	shortCtx, cancel := context.WithCancel(context.Background())
	res1 := make(chan bool, 1)
	res2 := make(chan bool, 1)
	go func() {
		_, _, _, got := cStore.GetOrFetch(shortCtx, "kick", "shared", "full", cancelSrv.URL+"/a.png", nil)
		res1 <- got
	}()
	<-cancelStarted
	go func() {
		_, _, _, got := cStore.GetOrFetch(context.Background(), "kick", "shared", "full", cancelSrv.URL+"/a.png", nil)
		res2 <- got
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	require.False(t, <-res1)
	close(blockCancel)
	require.True(t, <-res2, "cancelling first caller must not fail second waiter")

	// 5. Invalidate generation prevents an in-flight download from restoring evicted entry.
	blockInv := make(chan struct{})
	invStarted := make(chan struct{}, 1)
	invSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case invStarted <- struct{}{}:
		default:
		}
		<-blockInv
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(v1)
	}))
	defer invSrv.Close()
	iStore := NewAvatarStore(t.TempDir(), invSrv.Client())
	defer iStore.Close()
	iStore.Remember("tiktok", "evict", invSrv.URL+"/evict.png")
	<-invStarted
	_, _, evictStem, _ := normalizeAvatarPlatformUser("tiktok", "evict")
	iStore.mu.Lock()
	evictFlight := iStore.inFlight[evictStem]
	iStore.mu.Unlock()
	require.NotNil(t, evictFlight)
	iStore.Invalidate("tiktok", "evict")
	close(blockInv)
	<-evictFlight.done
	waitForAvatarFlights(t, iStore)
	require.False(t, iStore.Has("tiktok", "evict"), "invalidated flight must not restore evicted avatar")

	// 6. RememberIfMissing after restart retains matching refresh URL without overwriting.
	restarted := NewAvatarStore(cacheDir, srv.Client())
	defer restarted.Close()
	restarted.RememberIfMissing("tiktok", "chain", srv.URL+"/v2.png?x-expires=123")
	_, _, chainStem, _ := normalizeAvatarPlatformUser("tiktok", "chain")
	restarted.mu.Lock()
	retained := restarted.liveURLs[chainStem].url
	restarted.mu.Unlock()
	require.Equal(t, srv.URL+"/v2.png?x-expires=123", retained, "matching historical URL should be retained for stale refresh")
}

func TestAvatarStore_CodexAndMuseHardening(t *testing.T) {
	smallV1 := makeTestPNG(t, 64, 64, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	smallV2 := makeTestPNG(t, 64, 64, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})
	oversized := makeTestPNG(t, 1200, 1200, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})

	blockA := make(chan struct{})
	aStarted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oversized.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(oversized)
		case "/slow-a.png":
			select {
			case aStarted <- struct{}{}:
			default:
			}
			<-blockA
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(smallV1)
		case "/fast-b.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(smallV2)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	store := NewAvatarStore(cacheDir, srv.Client())
	defer store.Close()

	// 1. Decompression-bomb cap: reject images > 1080x1080 before full decode.
	_, _, _, ok := store.GetOrFetch(context.Background(), "tiktok", "huge", "full", srv.URL+"/oversized.png", nil)
	require.False(t, ok, "avatars larger than 1080x1080 must be rejected")

	// 2. Post-invalidation race: Flight A (gen 1) settling after Invalidate + Flight B (gen 2)
	// must NOT delete Flight B's freshly written disk files.
	store.Remember("tiktok", "racegen", srv.URL+"/slow-a.png")
	<-aStarted
	_, _, raceStem, _ := normalizeAvatarPlatformUser("tiktok", "racegen")
	store.mu.Lock()
	flightA := store.inFlight[raceStem]
	store.mu.Unlock()
	require.NotNil(t, flightA)
	store.Invalidate("tiktok", "racegen")
	gotB, _, _, ok := store.GetOrFetch(context.Background(), "tiktok", "racegen", "full", srv.URL+"/fast-b.png", nil)
	require.True(t, ok)
	require.Equal(t, smallV2, gotB)
	close(blockA)
	<-flightA.done
	waitForAvatarFlights(t, store)

	_, err := os.Stat(filepath.Join(cacheDir, "full", raceStem+".png"))
	require.NoError(t, err, "stale flight A must not delete flight B's disk file")
	reloaded := NewAvatarStore(cacheDir, srv.Client())
	defer reloaded.Close()
	gotDisk, _, ok := reloaded.PeekCached("tiktok", "racegen", "full")
	require.True(t, ok)
	require.Equal(t, smallV2, gotDisk)

	// 3. Pre-cancelled context before runFlight must NOT poison failedAt cooldown.
	starveStore := NewAvatarStore(t.TempDir(), srv.Client())
	defer starveStore.Close()
	expiredCtx, cancelExpired := context.WithCancel(context.Background())
	cancelExpired()
	_, _, starveStem, _ := normalizeAvatarPlatformUser("kick", "starved")
	flight := &avatarInFlight{done: make(chan struct{}), normURL: normalizeAvatarSourceURL(srv.URL + "/fast-b.png")}
	starveStore.inFlight[starveStem] = flight
	starveStore.runFlight(expiredCtx, starveStem, flight, srv.URL+"/fast-b.png", nil, false, time.Time{})
	starveStore.mu.Lock()
	_, poisoned := starveStore.failedAt[starveStem]
	starveStore.mu.Unlock()
	require.False(t, poisoned, "pre-cancelled flight must not record failure cooldown")

	// 4. GetOrFetch joining an existing flight with a newer fallbackLiveURL chains follow-up refresh.
	blockJoin := make(chan struct{})
	joinStarted := make(chan struct{}, 1)
	joinSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old.png" {
			select {
			case joinStarted <- struct{}{}:
			default:
			}
			<-blockJoin
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(smallV1)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(smallV2)
	}))
	defer joinSrv.Close()
	jStore := NewAvatarStore(t.TempDir(), joinSrv.Client())
	defer jStore.Close()
	jStore.Remember("youtube", "joiner", joinSrv.URL+"/old.png")
	<-joinStarted
	_, _, joinStem, _ := normalizeAvatarPlatformUser("youtube", "joiner")
	joined := make(chan struct{})
	go func() {
		_, _, _, _ = jStore.GetOrFetch(context.Background(), "youtube", "joiner", "full", joinSrv.URL+"/new.png", nil)
		close(joined)
	}()
	require.Eventually(t, func() bool {
		jStore.mu.Lock()
		defer jStore.mu.Unlock()
		f := jStore.inFlight[joinStem]
		return f != nil && f.hasPending
	}, 2*time.Second, 2*time.Millisecond, "joining GetOrFetch must queue pending refresh before releasing initial flight")
	close(blockJoin)
	<-joined
	waitForAvatarFlights(t, jStore)
	gotJoin, _, ok := jStore.PeekCached("youtube", "joiner", "full")
	require.True(t, ok)
	require.Equal(t, smallV2, gotJoin, "joining GetOrFetch with newer URL should chain follow-up fetch")
}

func sumValidAvatarDiskBytes(cacheDir string) (int64, error) {
	var total int64
	for _, sub := range []string{"full", "thumb", "meta"} {
		dir := filepath.Join(cacheDir, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, err
		}
		for _, ent := range entries {
			if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			_, isTmp, ok := isValidAvatarSubdirFile(sub, ent.Name())
			if !ok || isTmp {
				continue
			}
			info, err := ent.Info()
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return 0, err
			}
			total += info.Size()
		}
	}
	return total, nil
}

func TestAvatarStore_WriteTimeBudgetClearContainmentAndBoundedQueue(t *testing.T) {
	pngA := makeTestPNG(t, 64, 64, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	pngB := makeTestPNG(t, 64, 64, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})
	pngC := makeTestPNG(t, 64, 64, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		switch r.URL.Path {
		case "/a.png":
			_, _ = w.Write(pngA)
		case "/b.png":
			_, _ = w.Write(pngB)
		default:
			_, _ = w.Write(pngC)
		}
	}))
	defer srv.Close()

	// 1. Async write-time disk budget prunes and matches actual filesystem byte sum.
	budgetDir := t.TempDir()
	budgetStore := NewAvatarStore(budgetDir, srv.Client())
	defer budgetStore.Close()
	_, _, _, ok := budgetStore.GetOrFetch(context.Background(), "twitch", "a", "full", srv.URL+"/a.png", nil)
	require.True(t, ok)
	_, _, stemA, _ := normalizeAvatarPlatformUser("twitch", "a")
	rootA, rErr := os.OpenRoot(budgetDir)
	require.NoError(t, rErr)
	oneSize, okSize := stemDiskBytesInRoot(rootA, stemA)
	require.True(t, okSize)
	_ = rootA.Close()
	require.Positive(t, oneSize)
	budgetStore.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, oneSize+64)
	_, _, _, ok = budgetStore.GetOrFetch(context.Background(), "twitch", "b", "full", srv.URL+"/b.png", nil)
	require.True(t, ok)
	_, _, _, ok = budgetStore.GetOrFetch(context.Background(), "twitch", "c", "full", srv.URL+"/c.png", nil)
	require.True(t, ok)
	require.Eventually(t, func() bool {
		budgetStore.mu.Lock()
		settled := !budgetStore.pruneScheduled && budgetStore.diskBytesKnown
		budgetStore.mu.Unlock()
		if !settled {
			return false
		}
		total, sErr := sumValidAvatarDiskBytes(budgetDir)
		return sErr == nil && total <= oneSize+64
	}, 3*time.Second, 15*time.Millisecond, "async write-time budget check must prune actual disk files")
	budgetStore.mu.Lock()
	reportedDisk := budgetStore.diskBytes
	reportedKnown := budgetStore.diskBytesKnown
	budgetStore.mu.Unlock()
	require.True(t, reportedKnown)
	actualDisk, sumErr := sumValidAvatarDiskBytes(budgetDir)
	require.NoError(t, sumErr)
	require.Equal(t, actualDisk, reportedDisk, "internal diskBytes must match filesystem sum")

	// 1b. Cold-store Prune() evicting stems must leave diskBytesKnown == true and accurate diskBytes.
	coldDir := t.TempDir()
	seedStore := NewAvatarStore(coldDir, srv.Client())
	_, _, _, ok = seedStore.GetOrFetch(context.Background(), "twitch", "cold1", "full", srv.URL+"/a.png", nil)
	require.True(t, ok)
	_, _, _, ok = seedStore.GetOrFetch(context.Background(), "twitch", "cold2", "full", srv.URL+"/b.png", nil)
	require.True(t, ok)
	seedStore.Close()
	coldStore := NewAvatarStore(coldDir, srv.Client())
	defer coldStore.Close()
	coldStore.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, oneSize+64)
	removedCold, _ := coldStore.Prune()
	require.GreaterOrEqual(t, removedCold, 1)
	coldStore.mu.Lock()
	coldKnown := coldStore.diskBytesKnown
	coldBytes := coldStore.diskBytes
	coldStore.mu.Unlock()
	require.True(t, coldKnown, "Prune() evicting stems must converge diskBytesKnown = true")
	coldActual, coldErr := sumValidAvatarDiskBytes(coldDir)
	require.NoError(t, coldErr)
	require.Equal(t, coldActual, coldBytes, "cold Prune() diskBytes must equal remaining files")

	// 1c. Concurrent cold-store burst exceeding maxDiskBytes converges and prunes promptly.
	burstDir := t.TempDir()
	burstStore := NewAvatarStore(burstDir, srv.Client())
	defer burstStore.Close()
	burstStore.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, oneSize+64)
	var burstOK atomic.Int32
	var burstWG sync.WaitGroup
	for i := range 6 {
		user := "burst" + string(rune('a'+i))
		burstWG.Go(func() {
			if _, _, _, gotOK := burstStore.GetOrFetch(context.Background(), "twitch", user, "full", srv.URL+"/a.png", nil); gotOK {
				burstOK.Add(1)
			}
		})
	}
	burstWG.Wait()
	require.GreaterOrEqual(t, burstOK.Load(), int32(2), "burst must successfully persist enough avatars to exceed budget")
	require.Eventually(t, func() bool {
		burstStore.mu.Lock()
		settled := !burstStore.pruneScheduled && burstStore.diskBytesKnown
		burstStore.mu.Unlock()
		if !settled {
			return false
		}
		total, sErr := sumValidAvatarDiskBytes(burstDir)
		return sErr == nil && total <= oneSize+64
	}, 3*time.Second, 15*time.Millisecond, "concurrent cold-store writes must converge and enforce budget")
	burstStore.mu.Lock()
	burstReported := burstStore.diskBytes
	burstStore.mu.Unlock()
	burstActual, burstErr := sumValidAvatarDiskBytes(burstDir)
	require.NoError(t, burstErr)
	require.Equal(t, burstActual, burstReported)

	// 1d. Single oversized avatar (budget < one avatar) with no subsequent writes is evicted post-flight.
	singleDir := t.TempDir()
	singleStore := NewAvatarStore(singleDir, srv.Client())
	defer singleStore.Close()
	singleStore.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 1)
	_, _, _, ok = singleStore.GetOrFetch(context.Background(), "twitch", "oversized", "full", srv.URL+"/a.png", nil)
	require.True(t, ok)
	require.Eventually(t, func() bool {
		singleStore.mu.Lock()
		settled := !singleStore.pruneScheduled && singleStore.diskBytesKnown
		singleStore.mu.Unlock()
		if !settled {
			return false
		}
		total, sErr := sumValidAvatarDiskBytes(singleDir)
		return sErr == nil && total == 0
	}, 3*time.Second, 15*time.Millisecond, "single oversized avatar must be evicted post-flight without follow-up writes")

	// 2. Clear() and Prune() preserve unrelated files, multi-suffix temp files, and symlinks.
	setupContainmentFixture := func(t *testing.T) (cacheDir, outside, linkPath string, keepFiles []string, store *AvatarStore) {
		t.Helper()
		cacheDir = t.TempDir()
		store = NewAvatarStore(cacheDir, srv.Client())
		_, _, _, ok := store.GetOrFetch(context.Background(), "twitch", "validuser", "full", srv.URL+"/a.png", nil)
		require.True(t, ok)

		outside = filepath.Join(t.TempDir(), "outside.png")
		require.NoError(t, os.WriteFile(outside, []byte("keep-outside"), 0o644))

		oldTime := time.Now().Add(-2 * time.Hour)
		keepFiles = []string{
			filepath.Join(cacheDir, "full", "not-a-hex-stem.png"),
			filepath.Join(cacheDir, "full", "0123456789abcdef0123456789abcdef.exe"),
			filepath.Join(cacheDir, "full", "0123456789abcdef0123456789abcdef.png.backup.notes.tmp"),
			filepath.Join(cacheDir, "thumb", "README.txt"),
			filepath.Join(cacheDir, "meta", "notes.url"),
			filepath.Join(cacheDir, "keep-root.tmp"),
			filepath.Join(cacheDir, "0123456789abcdef0123456789abcdef.png.backup.notes.tmp"),
		}
		for _, kf := range keepFiles {
			require.NoError(t, os.WriteFile(kf, []byte("keep"), 0o644))
			require.NoError(t, os.Chtimes(kf, oldTime, oldTime))
		}
		linkPath = filepath.Join(cacheDir, "full", "0123456789abcdef0123456789abcdef.png")
		if err := os.Symlink(outside, linkPath); err != nil {
			linkPath = ""
		}
		return cacheDir, outside, linkPath, keepFiles, store
	}

	// 2a. Clear()
	_, outsideC, linkC, keepC, clearStore := setupContainmentFixture(t)
	defer clearStore.Close()
	removed := clearStore.Clear()
	require.GreaterOrEqual(t, removed, 1)
	for _, kf := range keepC {
		_, err := os.Stat(kf)
		require.NoError(t, err, "Clear() must preserve unrelated file %s", kf)
	}
	if linkC != "" {
		_, lerr := os.Lstat(linkC)
		require.NoError(t, lerr, "Clear() must preserve symlink entry itself")
	}
	_, outsideErr := os.Stat(outsideC)
	require.NoError(t, outsideErr, "Clear() must never follow symlinks outside cache root")

	// 2b. Prune()
	_, outsideP, linkP, keepP, pruneStore := setupContainmentFixture(t)
	defer pruneStore.Close()
	pruneStore.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 1)
	pruneStore.Prune()
	for _, kf := range keepP {
		_, err := os.Stat(kf)
		require.NoError(t, err, "Prune() must preserve unrelated file %s", kf)
	}
	if linkP != "" {
		_, lerr := os.Lstat(linkP)
		require.NoError(t, lerr, "Prune() must preserve symlink entry itself")
	}
	_, outsideErr = os.Stat(outsideP)
	require.NoError(t, outsideErr, "Prune() must never follow symlinks outside cache root")

	// 2c. Symlinked subdirectory must be refused by Clear(), Prune(), Invalidate(), and downloadAndCache().
	symRoot := t.TempDir()
	outsideDir := t.TempDir()
	_, _, symStem, _ := normalizeAvatarPlatformUser("twitch", "symuser")
	outsideAvatar := filepath.Join(outsideDir, symStem+".png")
	require.NoError(t, os.WriteFile(outsideAvatar, pngA, 0o644))
	symStore := NewAvatarStore(symRoot, srv.Client())
	defer symStore.Close()
	require.NoError(t, os.RemoveAll(filepath.Join(symRoot, "full")))
	if err := os.Symlink(outsideDir, filepath.Join(symRoot, "full")); err == nil {
		symStore.Clear()
		symStore.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 1)
		symStore.Prune()
		symStore.Invalidate("twitch", "symuser")
		_, err = os.Stat(outsideAvatar)
		require.NoError(t, err, "Clear()/Prune()/Invalidate() must refuse symlinked full/ subdirectory")

		// downloadAndCache must not write through symlinked full/ directory either.
		_, _, newStem, _ := normalizeAvatarPlatformUser("twitch", "symwrite")
		_, _, _, _ = symStore.GetOrFetch(context.Background(), "twitch", "symwrite", "full", srv.URL+"/a.png", nil)
		_, wErr := os.Stat(filepath.Join(outsideDir, newStem+".png"))
		require.True(t, os.IsNotExist(wErr), "downloadAndCache must refuse symlinked full/ subdirectory")
	}

	// 3. Bounded worker pool drops excess queued async fetches without poisoning failedAt.
	release := make(chan struct{})
	blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusNotFound)
	}))
	defer blockSrv.Close()
	qStore := NewAvatarStore(t.TempDir(), blockSrv.Client())
	defer func() {
		close(release)
		qStore.Close()
	}()
	for i := range avatarWarmConcurrency + avatarFetchQueueCap + 32 {
		user := "burst" + string(rune('a'+(i%26))) + string(rune('a'+((i/26)%26))) + string(rune('a'+((i/676)%26)))
		qStore.Remember("twitch", user, blockSrv.URL+"/"+user+".png")
	}
	qStore.mu.Lock()
	inFlightCount := len(qStore.inFlight)
	poisonedCount := len(qStore.failedAt)
	qStore.mu.Unlock()
	require.LessOrEqual(t, inFlightCount, avatarWarmConcurrency+avatarFetchQueueCap)
	require.Zero(t, poisonedCount, "dropped fetches on full queue must not poison failedAt")
}

func TestAvatarStore_CloseUnblocksQueuedGetOrFetch(t *testing.T) {
	started := make(chan struct{}, avatarWarmConcurrency+2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	store := NewAvatarStore(t.TempDir(), srv.Client())
	var relOnce sync.Once
	releaseAll := func() { relOnce.Do(func() { close(release) }) }
	defer store.Close()
	defer releaseAll()

	// Saturate all workers first.
	for i := range avatarWarmConcurrency {
		store.Remember("twitch", "worker"+string(rune('a'+i)), srv.URL+"/w")
	}
	for range avatarWarmConcurrency {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for workers to start")
		}
	}

	// Queue synchronous GetOrFetch callers using context.Background().
	const queuedCount = 6
	doneCh := make(chan struct{}, queuedCount)
	for i := range queuedCount {
		user := "queued" + string(rune('a'+i))
		go func() {
			defer func() { doneCh <- struct{}{} }()
			_, _, _, _ = store.GetOrFetch(context.Background(), "twitch", user, "full", srv.URL+"/"+user, nil)
		}()
	}
	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.inFlight) >= avatarWarmConcurrency+queuedCount
	}, 2*time.Second, 10*time.Millisecond)

	closeDone := make(chan struct{})
	go func() {
		store.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Close() hung waiting for workers/shutdown")
	}
	releaseAll()

	for range queuedCount {
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatal("Close() failed to unblock queued GetOrFetch(context.Background()) caller")
		}
	}
	store.mu.Lock()
	remaining := len(store.inFlight)
	store.mu.Unlock()
	require.Zero(t, remaining)
}

func TestAvatarStore_DownloadRejectsEmbeddedCredentialsAndSupersededFlight(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := NewAvatarStore(t.TempDir(), srv.Client())
	defer store.Close()

	badURL := "http://user:pass@" + strings.TrimPrefix(srv.URL, "http://") + "/a.png"
	_, _, _, ok := store.GetOrFetch(context.Background(), "twitch", "creds", "full", badURL, nil)
	require.False(t, ok)
	require.Zero(t, hits.Load(), "downloadAndCache must reject embedded userinfo before sending request")

	// Superseded stale flight (!genValid) must NOT notify subscribers when a newer flight is active.
	_, _, stem, _ := normalizeAvatarPlatformUser("twitch", "superseded")
	_, _, sentinelStem, _ := normalizeAvatarPlatformUser("twitch", "sentinel")
	var notified atomic.Int32
	sentinelSeen := make(chan struct{}, 1)
	unsub := store.SubscribeUpdates(func(gotStem string, _ []byte, _ string, _ bool) {
		if gotStem == stem {
			notified.Add(1)
		}
		if gotStem == sentinelStem {
			select {
			case sentinelSeen <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()

	staleFlight := &avatarInFlight{done: make(chan struct{}), startGen: 0}
	liveFlight := &avatarInFlight{done: make(chan struct{}), startGen: 1}
	store.mu.Lock()
	store.stemGen[stem] = 1
	store.inFlight[stem] = liveFlight
	store.mu.Unlock()

	store.finishFlight(stem, staleFlight, cachedAvatarBytes{}, cachedAvatarBytes{}, "", false, false, 0)
	// Also emit a notice for stem at gen 0, then bump stemGen before notifyLoop drains,
	// followed by a sentinel notice to prove notifyLoop processed everything queued.
	store.mu.Lock()
	store.emitUpdateLocked(avatarUpdateNotice{stem: stem, gen: 1, changed: true, thumbData: []byte("old"), etag: `"old"`})
	store.stemGen[stem] = 2
	store.emitUpdateLocked(avatarUpdateNotice{stem: sentinelStem, gen: 0})
	store.mu.Unlock()
	select {
	case <-sentinelSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for notifyLoop to drain sentinel notice")
	}
	require.Zero(t, notified.Load(), "superseded stale flight and obsolete queued notice must not notify subscribers")
	liveFlight.closeDone()

	// Concurrent StartMaintenance + Close must never race on pruneWG.
	for range 20 {
		mStore := NewAvatarStore(t.TempDir(), srv.Client())
		var wg sync.WaitGroup
		wg.Go(func() { mStore.StartMaintenance() })
		wg.Go(func() { mStore.Close() })
		wg.Wait()
	}

	// Close() must wait for an in-flight subscriber callback to finish and never invoke callbacks after Close.
	blockStore := NewAvatarStore(t.TempDir(), srv.Client())
	subEntered := make(chan struct{})
	releaseSub := make(chan struct{})
	var subExited atomic.Bool
	blockStore.SubscribeUpdates(func(_ string, _ []byte, _ string, _ bool) {
		close(subEntered)
		<-releaseSub
		subExited.Store(true)
	})
	blockStore.mu.Lock()
	blockStore.emitUpdateLocked(avatarUpdateNotice{stem: stem})
	blockStore.mu.Unlock()
	select {
	case <-subEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subscriber callback to start")
	}
	closeDone := make(chan struct{})
	go func() {
		blockStore.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("Close() returned while subscriber callback was still running")
	case <-time.After(30 * time.Millisecond):
	}
	close(releaseSub)
	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Close() after subscriber exited")
	}
	require.True(t, subExited.Load())

	// Async go Close() triggered from a subscriber callback must not deadlock.
	reentStore := NewAvatarStore(t.TempDir(), srv.Client())
	closedFromSub := make(chan struct{}, 1)
	reentStore.SubscribeUpdates(func(_ string, _ []byte, _ string, _ bool) {
		go func() {
			reentStore.Close()
			select {
			case closedFromSub <- struct{}{}:
			default:
			}
		}()
	})
	reentStore.mu.Lock()
	reentStore.emitUpdateLocked(avatarUpdateNotice{stem: stem})
	reentStore.mu.Unlock()
	select {
	case <-closedFromSub:
	case <-time.After(3 * time.Second):
		t.Fatal("async Close() from subscriber callback deadlocked")
	}

	// Over-budget triggerBudgetPrune must terminate promptly on persistent removal failure (no busy loop).
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		pngBytes := makeTestPNG(t, 64, 64, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})
		imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		}))
		defer imgSrv.Close()
		roDir := t.TempDir()
		roStore := NewAvatarStore(roDir, imgSrv.Client())
		defer roStore.Close()
		_, _, _, ok = roStore.GetOrFetch(context.Background(), "twitch", "readonly", "full", imgSrv.URL+"/ro.png", nil)
		require.True(t, ok)
		_, _, roStem, _ := normalizeAvatarPlatformUser("twitch", "readonly")
		fullDir := filepath.Join(roDir, "full")
		roFile := filepath.Join(fullDir, roStem+".png")
		require.NoError(t, os.Chmod(fullDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(fullDir, 0o755) })
		roStore.SetRetentionPolicy(24*time.Hour, 30*24*time.Hour, 1)
		roStore.triggerBudgetPrune()
		require.Eventually(t, func() bool {
			roStore.mu.Lock()
			defer roStore.mu.Unlock()
			return !roStore.pruneScheduled
		}, 2*time.Second, 10*time.Millisecond, "triggerBudgetPrune must exit instead of spinning on persistent removal error")
		_, statErr := os.Stat(roFile)
		require.NoError(t, statErr, "protected file must still exist after failed removal")
		roStore.mu.Lock()
		roKnown := roStore.diskBytesKnown
		roStore.mu.Unlock()
		require.False(t, roKnown, "failed removal must mark diskBytesKnown = false")
	}

	// Bounded notification queue under a blocked subscriber caps pendingNotices and delivers overflow signal.
	ovStore := NewAvatarStore(t.TempDir(), srv.Client())
	defer ovStore.Close()
	ovEntered := make(chan struct{})
	ovRelease := make(chan struct{})
	var ovRelOnce sync.Once
	releaseOv := func() { ovRelOnce.Do(func() { close(ovRelease) }) }
	defer releaseOv() // LIFO: runs before ovStore.Close() so assertion failures never hang.
	var ovSawOverflow atomic.Bool
	ovStore.SubscribeUpdates(func(gotStem string, _ []byte, _ string, _ bool) {
		if gotStem == "" {
			ovSawOverflow.Store(true)
			return
		}
		select {
		case <-ovEntered:
		default:
			close(ovEntered)
			<-ovRelease
		}
	})
	ovStore.mu.Lock()
	ovStore.emitUpdateLocked(avatarUpdateNotice{stem: "blocker", gen: 0})
	ovStore.mu.Unlock()
	select {
	case <-ovEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for overflow blocker subscriber")
	}
	ovStore.mu.Lock()
	for i := range avatarNotifyMaxPending + 50 {
		ovStore.emitUpdateLocked(avatarUpdateNotice{stem: "s" + string(rune('a'+(i%26))) + string(rune('0'+(i/26))), gen: 0, changed: true, thumbData: []byte("x")})
	}
	pendingCount := len(ovStore.pendingNotices)
	ovStore.mu.Unlock()
	require.LessOrEqual(t, pendingCount, avatarNotifyMaxPending)
	releaseOv()
	require.Eventually(t, ovSawOverflow.Load, 2*time.Second, 10*time.Millisecond, "overflow sentinel must fire once subscriber unblocks")

	// Saturated queue must still run an already-accepted flight.hasPending refresh inline instead of dropping it.
	png1 := makeTestPNG(t, 16, 16, color.NRGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF})
	png2 := makeTestPNG(t, 16, 16, color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF})
	satInlineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Path == "/v2.png" {
			_, _ = w.Write(png2)
			return
		}
		_, _ = w.Write(png1)
	}))
	defer satInlineSrv.Close()
	satStore := NewAvatarStore(t.TempDir(), satInlineSrv.Client())
	defer satStore.Close()
	_, _, inlineStem, _ := normalizeAvatarPlatformUser("twitch", "inline")
	inlineFlight := &avatarInFlight{
		done:                 make(chan struct{}),
		normURL:              normalizeAvatarSourceURL(satInlineSrv.URL + "/v1.png"),
		pendingURL:           satInlineSrv.URL + "/v2.png",
		pendingPreferResolve: false,
		hasPending:           true,
	}
	satStore.mu.Lock()
	satStore.workersStarted = true
	satStore.inFlight[inlineStem] = inlineFlight
	for range cap(satStore.jobs) {
		satStore.jobs <- avatarFetchJob{stem: "filler", flight: &avatarInFlight{done: make(chan struct{})}}
	}
	satStore.mu.Unlock()
	nextF, nextURL, nextRes, nextPref, _ := satStore.finishFlight(inlineStem, inlineFlight, cachedAvatarBytes{data: png1, contentType: "image/png"}, cachedAvatarBytes{}, inlineFlight.normURL, true, false, 0)
	require.NotNil(t, nextF, "saturated queue must hand off pending refresh inline")
	require.Equal(t, satInlineSrv.URL+"/v2.png", nextURL)
	satStore.runFlight(context.Background(), inlineStem, nextF, nextURL, nextRes, nextPref, time.Now().Add(5*time.Second))
	gotV2, _, okV2 := satStore.PeekCached("twitch", "inline", "full")
	require.True(t, okV2)
	require.Equal(t, png2, gotV2)

	// Invalidate removing a legacy flat root PNG must not undercount remaining accounted files.
	legDir := t.TempDir()
	legStore := NewAvatarStore(legDir, satInlineSrv.Client())
	defer legStore.Close()
	_, _, _, ok = legStore.GetOrFetch(context.Background(), "twitch", "keepme", "full", satInlineSrv.URL+"/v1.png", nil)
	require.True(t, ok)
	_, _, _, ok = legStore.GetOrFetch(context.Background(), "twitch", "leguser", "full", satInlineSrv.URL+"/v1.png", nil)
	require.True(t, ok)
	_, _, legStem, _ := normalizeAvatarPlatformUser("twitch", "leguser")
	require.NoError(t, os.WriteFile(filepath.Join(legDir, legStem+".png"), make([]byte, 50000), 0o644))
	legStore.Invalidate("twitch", "leguser")
	legActual, legErr := sumValidAvatarDiskBytes(legDir)
	require.NoError(t, legErr)
	legStore.mu.Lock()
	legReported := legStore.diskBytes
	legKnown := legStore.diskBytesKnown
	legStore.mu.Unlock()
	require.True(t, legKnown)
	require.Equal(t, legActual, legReported, "legacy root file removal must not undercount remaining accounted files")

	// Expired queued job deadline skips upstream HTTP and does not record failure cooldown.
	var expHits atomic.Int32
	expSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		expHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer expSrv.Close()
	expStore := NewAvatarStore(t.TempDir(), expSrv.Client())
	defer expStore.Close()
	_, _, expStem, _ := normalizeAvatarPlatformUser("twitch", "expired")
	expFlight := &avatarInFlight{done: make(chan struct{}), normURL: normalizeAvatarSourceURL(expSrv.URL + "/e.png")}
	expStore.mu.Lock()
	expStore.inFlight[expStem] = expFlight
	expStore.mu.Unlock()
	expStore.runFlight(context.Background(), expStem, expFlight, expSrv.URL+"/e.png", nil, false, time.Now().Add(-time.Second))
	require.Zero(t, expHits.Load())
	expStore.mu.Lock()
	_, cooled := expStore.failedAt[expStem]
	expStore.mu.Unlock()
	require.False(t, cooled, "expired queued job must not poison failure cooldown")

	// Over-budget finishFlight during an active prune sets prunePending instead of dropping the request.
	ppStore := NewAvatarStore(t.TempDir(), satInlineSrv.Client())
	defer ppStore.Close()
	_, _, _, ok = ppStore.GetOrFetch(context.Background(), "twitch", "pp", "full", satInlineSrv.URL+"/v1.png", nil)
	require.True(t, ok)
	_, _, ppStem, _ := normalizeAvatarPlatformUser("twitch", "pp")
	ppFlight := &avatarInFlight{done: make(chan struct{})}
	ppStore.mu.Lock()
	ppStore.maxDiskBytes = 1
	ppStore.pruneScheduled = true
	ppStore.prunePending = false
	ppStore.inFlight[ppStem] = ppFlight
	ppStore.mu.Unlock()
	_, _, _, _, needPrunePP := ppStore.finishFlight(ppStem, ppFlight, cachedAvatarBytes{}, cachedAvatarBytes{}, "", false, false, 0)
	require.False(t, needPrunePP)
	ppStore.mu.Lock()
	ppPending := ppStore.prunePending
	ppStore.mu.Unlock()
	require.True(t, ppPending, "over-budget flight settling during active prune must set prunePending")

	// Missing managed subdirectories (full/thumb/meta) are recreated safely on write.
	rmSubDir := t.TempDir()
	rmSubStore := NewAvatarStore(rmSubDir, satInlineSrv.Client())
	defer rmSubStore.Close()
	for _, sub := range []string{"full", "thumb", "meta"} {
		require.NoError(t, os.RemoveAll(filepath.Join(rmSubDir, sub)))
	}
	_, _, _, ok = rmSubStore.GetOrFetch(context.Background(), "twitch", "recreated", "thumb", satInlineSrv.URL+"/v1.png", nil)
	require.True(t, ok)
	for _, sub := range []string{"full", "thumb", "meta"} {
		info, sErr := os.Stat(filepath.Join(rmSubDir, sub))
		require.NoError(t, sErr, "missing subdir %s should be recreated", sub)
		require.True(t, info.IsDir())
	}

	// Concurrent Close() callers both wait until teardown completes.
	ccStore := NewAvatarStore(t.TempDir(), satInlineSrv.Client())
	ccEntered := make(chan struct{})
	ccRelease := make(chan struct{})
	var ccRelOnce sync.Once
	releaseCC := func() { ccRelOnce.Do(func() { close(ccRelease) }) }
	defer releaseCC()
	ccStore.SubscribeUpdates(func(_ string, _ []byte, _ string, _ bool) {
		close(ccEntered)
		<-ccRelease
	})
	ccStore.mu.Lock()
	ccStore.emitUpdateLocked(avatarUpdateNotice{stem: "cc", gen: 0})
	ccStore.mu.Unlock()
	select {
	case <-ccEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cc subscriber")
	}
	ccDone1 := make(chan struct{})
	ccDone2 := make(chan struct{})
	go func() { ccStore.Close(); close(ccDone1) }()
	require.Eventually(t, func() bool {
		ccStore.mu.Lock()
		defer ccStore.mu.Unlock()
		return ccStore.closed
	}, 2*time.Second, 5*time.Millisecond)
	go func() { ccStore.Close(); close(ccDone2) }()
	select {
	case <-ccDone2:
		t.Fatal("second Close() returned before teardown finished")
	case <-time.After(30 * time.Millisecond):
	}
	releaseCC()
	for _, ch := range []chan struct{}{ccDone1, ccDone2} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("Close() failed to finish after subscriber released")
		}
	}

	// Coalesced changed + !changed notice delivers trailing terminal completion.
	coalStore := NewAvatarStore(t.TempDir(), satInlineSrv.Client())
	defer coalStore.Close()
	coalBlock := make(chan struct{})
	coalEntered := make(chan struct{})
	var coalOnce sync.Once
	releaseCoal := func() { coalOnce.Do(func() { close(coalBlock) }) }
	defer releaseCoal()
	var coalEvents []bool
	var coalMu sync.Mutex
	coalStore.SubscribeUpdates(func(gotStem string, _ []byte, _ string, changed bool) {
		if gotStem == "coalblock" {
			close(coalEntered)
			<-coalBlock
			return
		}
		if gotStem == "coalstem" {
			coalMu.Lock()
			coalEvents = append(coalEvents, changed)
			coalMu.Unlock()
		}
	})
	coalStore.mu.Lock()
	coalStore.emitUpdateLocked(avatarUpdateNotice{stem: "coalblock", gen: 0})
	coalStore.mu.Unlock()
	select {
	case <-coalEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalescing blocker")
	}
	coalStore.mu.Lock()
	coalStore.emitUpdateLocked(avatarUpdateNotice{stem: "coalstem", gen: 0, changed: true, thumbData: png1, etag: `"e1"`})
	coalStore.emitUpdateLocked(avatarUpdateNotice{stem: "coalstem", gen: 0, changed: false})
	coalStore.mu.Unlock()
	releaseCoal()
	require.Eventually(t, func() bool {
		coalMu.Lock()
		defer coalMu.Unlock()
		return len(coalEvents) == 2 && coalEvents[0] && !coalEvents[1]
	}, 2*time.Second, 10*time.Millisecond, "coalesced changed + !changed must deliver trailing terminal completion")

	// Clear() racing with an in-flight download holding diskMu prevents disk resurrection.
	clrDir := t.TempDir()
	clrEntered := make(chan struct{})
	clrRelease := make(chan struct{})
	var clrOnce sync.Once
	releaseClr := func() { clrOnce.Do(func() { close(clrRelease) }) }
	clrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(clrEntered)
		<-clrRelease
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png1)
	}))
	defer clrSrv.Close()
	defer releaseClr()
	clrStore := NewAvatarStore(clrDir, clrSrv.Client())
	defer clrStore.Close()
	clrFetchDone := make(chan struct{})
	go func() {
		defer close(clrFetchDone)
		_, _, _, _ = clrStore.GetOrFetch(context.Background(), "twitch", "clruser", "full", clrSrv.URL+"/c.png", nil)
	}()
	select {
	case <-clrEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for download handler")
	}
	clrStore.Clear()
	releaseClr()
	select {
	case <-clrFetchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cleared download")
	}
	waitForAvatarFlights(t, clrStore)
	_, _, resurrected := clrStore.PeekCached("twitch", "clruser", "full")
	require.False(t, resurrected, "Clear() must prevent in-flight download from resurrecting cleared avatar on disk")

	// Symlinked subdirectory must not allow PeekCached/Has/touchLastSeen to read or touch external files.
	symCacheDir := t.TempDir()
	extDir := t.TempDir()
	_, _, symStem, _ := normalizeAvatarPlatformUser("twitch", "symvictim")
	extFile := filepath.Join(extDir, symStem+".png")
	require.NoError(t, os.WriteFile(extFile, png1, 0o644))
	oldMtime := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(extFile, oldMtime, oldMtime))
	require.NoError(t, os.RemoveAll(filepath.Join(symCacheDir, "thumb")))
	if err := os.Symlink(extDir, filepath.Join(symCacheDir, "thumb")); err == nil {
		symStore := NewAvatarStore(symCacheDir, satInlineSrv.Client())
		defer symStore.Close()
		require.False(t, symStore.Has("twitch", "symvictim"))
		_, _, symHit := symStore.PeekCached("twitch", "symvictim", "thumb")
		require.False(t, symHit, "PeekCached must not read through symlinked subdir")
		symStore.touchLastSeen(symStem)
		info, sErr := os.Stat(extFile)
		require.NoError(t, sErr)
		require.True(t, info.ModTime().Equal(oldMtime), "touchLastSeen must not Chtimes external file through symlinked subdir")
	}

	// removePendingNoticeLocked removes tombstones from pendingOrder so re-queued stems are not duplicated.
	tombStore := NewAvatarStore(t.TempDir(), satInlineSrv.Client())
	defer tombStore.Close()
	tombStore.mu.Lock()
	tombStore.updateSubs[1] = func(string, []byte, string, bool) {}
	tombStore.pendingNotices["a"] = avatarUpdateNotice{stem: "a", gen: 1}
	tombStore.pendingNotices["b"] = avatarUpdateNotice{stem: "b", gen: 1}
	tombStore.pendingOrder = []string{"a", "b"}
	tombStore.removePendingNoticeLocked("a")
	tombOrder := append([]string(nil), tombStore.pendingOrder...)
	tombStore.mu.Unlock()
	require.Equal(t, []string{"b"}, tombOrder)
}
