package app

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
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
