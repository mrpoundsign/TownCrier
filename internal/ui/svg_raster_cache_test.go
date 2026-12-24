package ui

import (
	"image"
	"image/color"
	"math"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

type fixedColorTestTheme struct {
	fyne.Theme
	fg color.Color
}

func (t fixedColorTestTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground {
		return t.fg
	}
	return t.Theme.Color(name, variant)
}

func TestSVGRasterCacheSizeAndHiDPIKeys(t *testing.T) {
	c := NewSVGRasterCache(16)

	img16a := c.Get(resPlatformTwitch, fyne.NewSize(16, 16), 1.0, nil)
	img16b := c.Get(resPlatformTwitch, fyne.NewSize(16, 16), 1.0, nil)
	img20 := c.Get(resPlatformTwitch, fyne.NewSize(20, 20), 1.0, nil)
	img24 := c.Get(resPlatformTwitch, fyne.NewSize(24, 24), 1.0, nil)

	require.NotNil(t, img16a)
	require.NotNil(t, img20)
	require.NotNil(t, img24)
	require.Same(t, img16a, img16b, "identical (name, size, scale) must return the exact same *image.RGBA pointer")
	require.NotSame(t, img16a, img20, "distinct sizes must not share cache entry")
	require.NotSame(t, img20, img24, "distinct sizes must not share cache entry")

	require.Equal(t, image.Pt(16, 16), img16a.Bounds().Size())
	require.Equal(t, image.Pt(20, 20), img20.Bounds().Size())
	require.Equal(t, image.Pt(24, 24), img24.Bounds().Size())

	// Alternating back and forth across sizes must hit cache with zero extra decodes.
	decodesBefore := c.DecodeCount()
	require.Equal(t, uint64(3), decodesBefore)
	hitsBefore := c.HitCount()
	for range 5 {
		require.Same(t, img16a, c.Get(resPlatformTwitch, fyne.NewSize(16, 16), 1.0, nil))
		require.Same(t, img20, c.Get(resPlatformTwitch, fyne.NewSize(20, 20), 1.0, nil))
		require.Same(t, img24, c.Get(resPlatformTwitch, fyne.NewSize(24, 24), 1.0, nil))
	}
	require.Equal(t, decodesBefore, c.DecodeCount(), "alternating sizes must not re-decode")
	require.Equal(t, hitsBefore+15, c.HitCount())

	// HiDPI scales must match math.Round(dim * scale).
	for _, sc := range []float32{1.0, 1.25, 1.5, 2.0} {
		img := c.Get(resPlatformYouTube, fyne.NewSize(20, 20), sc, nil)
		require.NotNil(t, img)
		want := int(math.Round(float64(20 * sc)))
		require.Equal(t, image.Pt(want, want), img.Bounds().Size(), "scale=%v", sc)
	}
}

func TestSVGRasterCacheThemedResourceColorKeying(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()

	c := NewSVGRasterCache(16)
	a.Settings().SetTheme(fixedColorTestTheme{Theme: NewObsidianTheme(), fg: color.NRGBA{R: 0xFF, G: 0x00, B: 0x00, A: 0xFF}})
	imgRed1 := c.Get(resIconClock, fyne.NewSize(20, 20), 1.0, nil)
	imgRed2 := c.Get(resIconClock, fyne.NewSize(20, 20), 1.0, nil)
	require.NotNil(t, imgRed1)
	require.Same(t, imgRed1, imgRed2)

	a.Settings().SetTheme(fixedColorTestTheme{Theme: NewObsidianTheme(), fg: color.NRGBA{R: 0x00, G: 0xFF, B: 0x00, A: 0xFF}})
	imgGreen := c.Get(resIconClock, fyne.NewSize(20, 20), 1.0, nil)
	require.NotNil(t, imgGreen)
	require.NotSame(t, imgRed1, imgGreen, "distinct theme color must produce distinct cache entry")
	require.Equal(t, uint64(2), c.DecodeCount())

	// Switching back hits the red entry without re-decoding.
	a.Settings().SetTheme(fixedColorTestTheme{Theme: NewObsidianTheme(), fg: color.NRGBA{R: 0xFF, G: 0x00, B: 0x00, A: 0xFF}})
	require.Same(t, imgRed1, c.Get(resIconClock, fyne.NewSize(20, 20), 1.0, nil))
	require.Equal(t, uint64(2), c.DecodeCount())
}

func TestSVGRasterCacheLRUEvictionAndNonSVGFallback(t *testing.T) {
	c := NewSVGRasterCache(2)

	// Non-SVG PNG resource returns nil so callers fall back cleanly.
	pngRes := fyne.NewStaticResource("avatar.png", []byte("fake"))
	require.Nil(t, c.Get(pngRes, fyne.NewSize(16, 16), 1.0, nil))

	_ = c.Get(resPlatformTwitch, fyne.NewSize(16, 16), 1.0, nil)
	_ = c.Get(resPlatformYouTube, fyne.NewSize(16, 16), 1.0, nil)
	require.Equal(t, 2, c.Len())

	// Touch Twitch so YouTube becomes LRU.
	_ = c.Get(resPlatformTwitch, fyne.NewSize(16, 16), 1.0, nil)
	_ = c.Get(resPlatformKick, fyne.NewSize(16, 16), 1.0, nil)
	require.Equal(t, 2, c.Len())

	decodesBefore := c.DecodeCount()
	_ = c.Get(resPlatformTwitch, fyne.NewSize(16, 16), 1.0, nil)
	require.Equal(t, decodesBefore, c.DecodeCount(), "MRU Twitch entry should still be cached")

	// YouTube should have been evicted.
	_ = c.Get(resPlatformYouTube, fyne.NewSize(16, 16), 1.0, nil)
	require.Equal(t, decodesBefore+1, c.DecodeCount(), "LRU YouTube entry should have been evicted")
}

func TestHoverIconWidgetSharesRGBAImage(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	DefaultSVGRasterCache().Clear()

	w1 := newHoverIconWithShower(resPlatformTwitch, fyne.NewSize(20, 20), "Twitch", nil, nil)
	w2 := newHoverIconWithShower(resPlatformTwitch, fyne.NewSize(20, 20), "Twitch", nil, nil)

	r1 := test.WidgetRenderer(w1).(*hoverIconRenderer)
	r2 := test.WidgetRenderer(w2).(*hoverIconRenderer)

	require.Nil(t, r1.img.Resource, "SVG hover icon must clear Resource after binding *image.RGBA")
	require.NotNil(t, r1.img.Image)
	_, ok := r1.img.Image.(*image.RGBA)
	require.True(t, ok, "hover icon image must be *image.RGBA")
	require.Equal(t, canvas.ImageScaleFastest, r1.img.ScaleMode, "hover icon must use ImageScaleFastest for GPU bilinear upload")
	require.Same(t, r1.img.Image, r2.img.Image, "multiple hover icons at identical size/scale must share *image.RGBA")
}

func TestLogRowSlotPoolingAllModesAndStaleAvatarGuard(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("PoolTest")
	defer w.Close()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	tmpDir := t.TempDir()
	avCache := NewAvatarCache(tmpDir, nil)
	emCache := NewEmoteCache(tmpDir, nil)
	defer emCache.Close()

	lv := NewLogsView(w, sess)
	defer lv.Close()
	lv.SetAvatarCache(avCache)
	lv.SetEmoteCache(emCache)

	slot := newEmptyLogRowSlot(lv)
	origSvcBox := slot.svcBox
	origSvcIcon := slot.svcIcon
	origSvcTagPill := slot.svcTagPill
	origRolePool := slot.roleIconPool
	origAvatar := slot.userAvatar
	origTTSBadge := slot.ttsBadgePill
	origTTSMuted := slot.ttsMutedPill
	origEmptySvc := slot.emptySvcCell
	origEmptyUser := slot.emptyUserCell

	refTime := time.Now()
	st := ws.DefaultChatTTSOverlayStyle()
	st.ShowUserAvatars = true
	st.ShowStatusIcon = true

	// Rebind across all 4 platform badge modes, roles, paid events, avatars, TTS states, and grouped rows.
	cases := []struct {
		mode    string
		entry   eventlog.Entry
		grouped bool
	}{
		{"tag", eventlog.Entry{ID: "1", CreatedAt: refTime, Platform: "twitch", Kind: "chat", UserName: "alice", Roles: []string{"subscriber", "moderator"}, RawText: "hi", Outcome: eventlog.OutcomeQueued}, false},
		{"icon", eventlog.Entry{ID: "2", CreatedAt: refTime, Platform: "youtube", Kind: "cheer", IsPaidOrEvent: true, Amount: 500, UserName: "bob", Roles: []string{"broadcaster", "vip", "follower"}, RawText: "pog", Outcome: eventlog.OutcomeSpoken, Spoken: true}, false},
		{"both", eventlog.Entry{ID: "3", CreatedAt: refTime, Platform: "kick", Kind: "chat", UserName: "carol", RawText: "hey", Outcome: eventlog.OutcomeDroppedPanic}, false},
		{"off", eventlog.Entry{ID: "4", CreatedAt: refTime, Platform: "tiktok", Kind: "stt", Outcome: eventlog.OutcomeSTT, OutcomeDetail: "Fired: Clip", RawText: "clip that"}, false},
		{"tag", eventlog.Entry{ID: "5", CreatedAt: refTime, Platform: "twitch", Kind: "chat", UserName: "alice", RawText: "grouped!", Outcome: eventlog.OutcomeDroppedBot}, true},
	}

	for _, tc := range cases {
		st.PlatformBadgeMode = tc.mode
		slot.Bind(logDisplayItem{
			kind:    logItemEntry,
			entry:   tc.entry,
			grouped: tc.grouped,
			rowBg:   colorObsidianSlate,
		}, st, 1.0)

		require.Same(t, origSvcBox, slot.svcBox)
		require.Same(t, origSvcIcon, slot.svcIcon)
		require.Same(t, origSvcTagPill, slot.svcTagPill)
		require.Same(t, origAvatar, slot.userAvatar)
		require.Same(t, origTTSBadge, slot.ttsBadgePill)
		require.Same(t, origTTSMuted, slot.ttsMutedPill)
		require.Same(t, origEmptySvc, slot.emptySvcCell)
		require.Same(t, origEmptyUser, slot.emptyUserCell)
		for i := range maxPooledRoleIcons {
			require.Same(t, origRolePool[i], slot.roleIconPool[i])
		}
	}

	// Verify Recycle bumps avatarBindGen and restores plainMsgLbl placeholder.
	prevGen := slot.avatarBindGen
	item := &logListItemWidget{view: lv, kind: logItemEntry, row: slot}
	item.Recycle()
	require.Greater(t, slot.avatarBindGen, prevGen)
	require.Same(t, slot.plainMsgLbl, slot.rowCols.Objects[3])
}

func TestVirtualListMaxPoolSizeCapsIdlePool(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("PoolCap")
	defer w.Close()

	rows := make([]string, 100)
	vl := NewVirtualList(
		func() int { return len(rows) },
		func() fyne.CanvasObject { return canvas.NewRectangle(colorObsidianSlate) },
		func(int, fyne.CanvasObject) {},
	)
	vl.MaxPoolSize = 4
	w.SetContent(vl)
	w.Resize(fyne.NewSize(400, 400))

	require.Greater(t, vl.VisibleCount(), 4)
	vl.RecycleAll()
	require.Equal(t, 0, vl.VisibleCount())
	require.LessOrEqual(t, len(vl.pool), 4)
}

func TestSVGRasterCacheNamedWithoutExtensionHitsCache(t *testing.T) {
	c := NewSVGRasterCache(16)
	res := fyne.NewStaticResource("custom-badge-icon", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect width="24" height="24" fill="#38bdf8"/></svg>`))

	img1 := c.GetPixels(res, 24, 24, nil)
	require.NotNil(t, img1)
	require.Equal(t, uint64(1), c.DecodeCount())
	require.Equal(t, uint64(0), c.HitCount())

	img2 := c.GetPixels(res, 24, 24, nil)
	require.Same(t, img1, img2)
	require.Equal(t, uint64(1), c.DecodeCount())
	require.Equal(t, uint64(1), c.HitCount())
}

func TestCachedSVGImageRebindsOnResourceChange(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()

	w := newCachedSVGImage(resStatusDotAmber, fyne.NewSize(12, 12))
	wantAmber := DefaultSVGRasterCache().Get(resStatusDotAmber, fyne.NewSize(12, 12), canvasScaleForObject(w), w)
	wantGreen := DefaultSVGRasterCache().Get(resStatusDotGreen, fyne.NewSize(12, 12), canvasScaleForObject(w), w)

	require.Equal(t, resStatusDotAmber, w.Resource())
	require.Same(t, wantAmber, w.BoundImage())

	rend := test.WidgetRenderer(w).(*cachedSVGImageRenderer)
	w.SetResource(resStatusDotGreen)
	rend.Refresh()
	require.Equal(t, resStatusDotGreen, w.Resource())
	require.Same(t, wantGreen, w.BoundImage())
	require.NotSame(t, wantAmber, w.BoundImage())
}
