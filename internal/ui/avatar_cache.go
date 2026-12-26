package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

const (
	avatarRenderSize     = 48
	avatarMaxMemoryItems = 512
	avatarMaxBodyBytes   = 512 * 1024
	avatarFailCooldown   = 5 * time.Minute
)

var (
	defaultAvatarCacheOnce sync.Once
	defaultAvatarCacheInst *AvatarCache

	decodedAvatarMu  sync.Mutex
	decodedAvatarImg = make(map[fyne.Resource]decodedAvatarEntry)
	decodedAvatarSeq uint64

	avatarFallbackPalette = []color.NRGBA{
		{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF},
		{R: 0x91, G: 0x46, B: 0xFF, A: 0xFF},
		{R: 0xF4, G: 0x3F, B: 0x5E, A: 0xFF},
		{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF},
		{R: 0xF5, G: 0x9E, B: 0x0B, A: 0xFF},
		{R: 0xEC, G: 0x48, B: 0x99, A: 0xFF},
		{R: 0x63, G: 0x66, B: 0xF1, A: 0xFF},
		{R: 0x14, G: 0xB8, B: 0xA6, A: 0xFF},
	}

	avatarGlyph5x7 = map[rune][7]uint8{
		'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
		'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
		'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
		'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
		'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
		'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
		'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
		'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
		'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
		'J': {0x07, 0x02, 0x02, 0x02, 0x12, 0x12, 0x0C},
		'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
		'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
		'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
		'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
		'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
		'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
		'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
		'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
		'S': {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E},
		'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
		'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
		'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
		'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x15, 0x0A},
		'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
		'Y': {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
		'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
		'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
		'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
		'2': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F},
		'3': {0x1F, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0E},
		'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
		'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
		'6': {0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E},
		'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
		'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
		'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
		'?': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x00, 0x04},
	}
)

type decodedAvatarEntry struct {
	img *image.RGBA
	seq uint64
}

// imageToRGBA returns src directly if it is already an *image.RGBA, or copies it into a
// tightly packed *image.RGBA so Fyne's GL imgToTexture takes the zero-copy TexImage2D path.
func imageToRGBA(src image.Image) *image.RGBA {
	if src == nil {
		return nil
	}
	if rgba, ok := src.(*image.RGBA); ok && rgba.Rect.Min.Eq(image.Point{}) && rgba.Stride == rgba.Rect.Dx()*4 {
		return rgba
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

// decodedAvatarImage decodes raster bytes from res at most once and caches the resulting
// *image.RGBA (bounded by avatarMaxMemoryItems) so repeated UI refreshes and duplicate chat
// rows share one zero-copy GL pixel buffer instead of re-decoding PNG bytes or converting
// *image.NRGBA on every upload.
func decodedAvatarImage(res fyne.Resource) *image.RGBA {
	if res == nil {
		return nil
	}
	rt := reflect.TypeOf(res)
	comparable := rt != nil && rt.Comparable()
	if comparable {
		decodedAvatarMu.Lock()
		if entry, ok := decodedAvatarImg[res]; ok {
			decodedAvatarSeq++
			entry.seq = decodedAvatarSeq
			decodedAvatarImg[res] = entry
			decodedAvatarMu.Unlock()
			return entry.img
		}
		decodedAvatarMu.Unlock()
	}
	data := res.Content()
	if len(data) == 0 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || img == nil {
		return nil
	}
	rgba := imageToRGBA(img)
	if comparable {
		decodedAvatarMu.Lock()
		decodedAvatarSeq++
		decodedAvatarImg[res] = decodedAvatarEntry{img: rgba, seq: decodedAvatarSeq}
		for len(decodedAvatarImg) > avatarMaxMemoryItems {
			var oldestKey fyne.Resource
			var oldestSeq uint64
			for k, v := range decodedAvatarImg {
				if k == res {
					continue
				}
				if oldestKey == nil || v.seq < oldestSeq {
					oldestKey = k
					oldestSeq = v.seq
				}
			}
			if oldestKey == nil {
				break
			}
			delete(decodedAvatarImg, oldestKey)
		}
		decodedAvatarMu.Unlock()
	}
	return rgba
}

// DefaultAvatarCache returns the process-wide shared circular avatar cache.
func DefaultAvatarCache() *AvatarCache {
	defaultAvatarCacheOnce.Do(func() {
		cacheDir := ""
		if base, err := os.UserCacheDir(); err == nil && base != "" {
			cacheDir = filepath.Join(base, "com.github.mrpoundsign.towncrier", "avatars")
		}
		defaultAvatarCacheInst = NewAvatarCache(cacheDir, nil)
	})
	return defaultAvatarCacheInst
}

type avatarFetchWaiter struct {
	bus *UIBus
	fn  func(fyne.Resource)
}

type cachedCircularAvatar struct {
	res  fyne.Resource
	etag string
}

// AvatarCache caches circular-cropped user avatars in memory (LRU), optionally backed by
// the shared app.AvatarStore (preferred) or a standalone flat disk cache (tests/benchmarks),
// providing instant deterministic circular monogram fallbacks while fetching asynchronously.
type AvatarCache struct {
	mu              sync.Mutex
	store           *app.AvatarStore
	unsubStore      func()
	cacheDir        string
	httpClient      *http.Client
	isDefaultClient bool
	nextGen         uint64
	clearGen        uint64
	stemGen         map[string]uint64
	mem             map[string]cachedCircularAvatar
	lastUsed        map[string]uint64
	accessSeq       uint64
	monograms       map[string]fyne.Resource
	inFlight        map[string][]avatarFetchWaiter
	refreshWaiters  map[string][]avatarFetchWaiter
	failedAt        map[string]time.Time
	lastDirectURL   map[string]string
	diskMissed      map[string]bool
	sem             chan struct{}
}

// NewAvatarCacheWithStore constructs a UI AvatarCache backed by the shared pure-Go app.AvatarStore.
// Circular cropping and monogram fallbacks remain purely in memory in the UI layer; no duplicate
// disk files are written by AvatarCache itself.
func NewAvatarCacheWithStore(store *app.AvatarStore) *AvatarCache {
	c := &AvatarCache{
		store:          store,
		stemGen:        make(map[string]uint64),
		mem:            make(map[string]cachedCircularAvatar),
		lastUsed:       make(map[string]uint64),
		monograms:      make(map[string]fyne.Resource),
		inFlight:       make(map[string][]avatarFetchWaiter),
		refreshWaiters: make(map[string][]avatarFetchWaiter),
		failedAt:       make(map[string]time.Time),
		lastDirectURL:  make(map[string]string),
		sem:            make(chan struct{}, 4),
	}
	if store != nil {
		c.unsubStore = store.SubscribeUpdates(c.handleStoreUpdate)
	}
	return c
}

// Close unsubscribes from the backing AvatarStore update stream.
func (c *AvatarCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	unsub := c.unsubStore
	c.unsubStore = nil
	clear(c.refreshWaiters)
	c.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (c *AvatarCache) currentStemGenLocked(stem string) uint64 {
	return max(c.clearGen, c.stemGen[stem])
}

const maxAvatarRefreshWaiters = 32

func (c *AvatarCache) handleStoreUpdate(stem string, thumbData []byte, etag string, changed bool) {
	if !changed || len(thumbData) == 0 {
		// Flight settled without a new thumbnail (failed or unchanged ETag): drop waiters so closures never leak.
		c.mu.Lock()
		delete(c.refreshWaiters, stem)
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	startGen := c.currentStemGenLocked(stem)
	waiters := c.refreshWaiters[stem]
	_, hasMem := c.mem[stem]
	c.mu.Unlock()

	if !hasMem && len(waiters) == 0 {
		return
	}
	res := circularAvatarResource(stem, etag, thumbData)
	if res == nil {
		c.mu.Lock()
		if c.currentStemGenLocked(stem) == startGen {
			delete(c.refreshWaiters, stem)
		}
		c.mu.Unlock()
		return
	}

	c.mu.Lock()
	if c.currentStemGenLocked(stem) != startGen {
		c.mu.Unlock()
		return
	}
	waiters = c.refreshWaiters[stem]
	delete(c.refreshWaiters, stem)
	delete(c.failedAt, stem)
	c.storeMemLocked(stem, res, etag)
	c.mu.Unlock()

	dispatchAvatarWaiters(waiters, res)
}

func dispatchAvatarWaiters(waiters []avatarFetchWaiter, loaded fyne.Resource) {
	if loaded == nil || len(waiters) == 0 {
		return
	}
	grouped := make(map[*UIBus][]func(fyne.Resource))
	for _, w := range waiters {
		if w.fn != nil {
			grouped[w.bus] = append(grouped[w.bus], w.fn)
		}
	}
	for bus, fns := range grouped {
		list := fns
		invoke := func() {
			for _, fn := range list {
				fn(loaded)
			}
		}
		switch {
		case bus != nil:
			bus.Post(invoke)
		case fyne.CurrentApp() != nil:
			fyne.Do(invoke)
		default:
			invoke()
		}
	}
}

// NewAvatarCache constructs a standalone AvatarCache writing PNG files under cacheDir (if non-empty).
func NewAvatarCache(cacheDir string, client *http.Client) *AvatarCache {
	isDefault := client == nil
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	if cacheDir != "" {
		_ = os.MkdirAll(cacheDir, 0o755)
	}
	return &AvatarCache{
		cacheDir:        cacheDir,
		httpClient:      client,
		isDefaultClient: isDefault,
		stemGen:         make(map[string]uint64),
		mem:             make(map[string]cachedCircularAvatar),
		lastUsed:        make(map[string]uint64),
		monograms:       make(map[string]fyne.Resource),
		inFlight:        make(map[string][]avatarFetchWaiter),
		refreshWaiters:  make(map[string][]avatarFetchWaiter),
		failedAt:        make(map[string]time.Time),
		lastDirectURL:   make(map[string]string),
		diskMissed:      make(map[string]bool),
		sem:             make(chan struct{}, 4),
	}
}

func parseAvatarPlatformUser(key, platform string) (plat, user string, ok bool) {
	plat = strings.ToLower(strings.TrimSpace(platform))
	trimmedKey := strings.TrimSpace(key)
	if kPlat, kUser, found := strings.Cut(trimmedKey, ":"); found {
		kp := strings.ToLower(strings.TrimSpace(kPlat))
		switch kp {
		case "twitch", "youtube", "tiktok", "kick":
			plat = kp
			user = strings.TrimPrefix(strings.TrimSpace(kUser), "@")
		}
	}
	if user == "" {
		user = strings.TrimPrefix(trimmedKey, "@")
	}
	switch plat {
	case "twitch", "youtube", "tiktok", "kick":
	default:
		return "", "", false
	}
	if user == "" {
		return "", "", false
	}
	return plat, user, true
}

func avatarCacheStem(key string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(key))))
	return hex.EncodeToString(sum[:16])
}

func evictDecodedAvatarResource(res fyne.Resource) {
	if res == nil {
		return
	}
	rt := reflect.TypeOf(res)
	if rt == nil || !rt.Comparable() {
		return
	}
	decodedAvatarMu.Lock()
	delete(decodedAvatarImg, res)
	decodedAvatarMu.Unlock()
}

func (c *AvatarCache) storeMemLocked(stem string, res fyne.Resource, etag string) {
	if res == nil {
		return
	}
	if prev, exists := c.mem[stem]; exists && prev.res != nil && prev.res != res {
		evictDecodedAvatarResource(prev.res)
	}
	c.mem[stem] = cachedCircularAvatar{res: res, etag: etag}
	c.accessSeq++
	c.lastUsed[stem] = c.accessSeq
	for len(c.mem) > avatarMaxMemoryItems {
		var oldestStem string
		var oldestSeq uint64
		for k, seq := range c.lastUsed {
			if k == stem {
				continue
			}
			if oldestStem == "" || seq < oldestSeq {
				oldestStem = k
				oldestSeq = seq
			}
		}
		if oldestStem == "" {
			break
		}
		if victim := c.mem[oldestStem]; victim.res != nil {
			evictDecodedAvatarResource(victim.res)
		}
		delete(c.mem, oldestStem)
		delete(c.lastUsed, oldestStem)
		delete(c.lastDirectURL, oldestStem)
	}
}

// Invalidate evicts a single viewer's circular avatar from memory (and standalone disk cache if any).
func (c *AvatarCache) Invalidate(key string) {
	if c == nil {
		return
	}
	stem := avatarCacheStem(key)
	c.mu.Lock()
	if c.store != nil {
		if plat, user, ok := parseAvatarPlatformUser(key, ""); ok {
			stem = avatarCacheStem(plat + ":" + user)
		}
	}
	c.nextGen++
	c.stemGen[stem] = c.nextGen
	prev := c.mem[stem]
	delete(c.mem, stem)
	delete(c.lastUsed, stem)
	delete(c.failedAt, stem)
	delete(c.lastDirectURL, stem)
	delete(c.refreshWaiters, stem)
	if c.diskMissed != nil {
		delete(c.diskMissed, stem)
	}
	cacheDir := c.cacheDir
	standalone := c.store == nil
	c.mu.Unlock()

	if prev.res != nil {
		evictDecodedAvatarResource(prev.res)
	}
	if standalone && cacheDir != "" {
		_ = os.Remove(filepath.Join(cacheDir, stem+".png"))
	}
}

// Clear evicts all cached circular avatars from memory (and standalone disk cache if any).
func (c *AvatarCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.nextGen++
	c.clearGen = c.nextGen
	clear(c.stemGen)
	old := make([]fyne.Resource, 0, len(c.mem))
	for _, entry := range c.mem {
		if entry.res != nil {
			old = append(old, entry.res)
		}
	}
	clear(c.mem)
	clear(c.lastUsed)
	clear(c.failedAt)
	clear(c.lastDirectURL)
	clear(c.refreshWaiters)
	if c.diskMissed != nil {
		clear(c.diskMissed)
	}
	cacheDir := c.cacheDir
	standalone := c.store == nil
	c.mu.Unlock()

	for _, res := range old {
		evictDecodedAvatarResource(res)
	}
	if standalone && cacheDir != "" {
		if entries, err := os.ReadDir(cacheDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(ent.Name()))
				if ext == ".png" || ext == ".tmp" {
					_ = os.Remove(filepath.Join(cacheDir, ent.Name()))
				}
			}
		}
	}
}

func avatarPaletteColor(name string) color.NRGBA {
	str := strings.TrimSpace(name)
	if str == "" {
		str = "C"
	}
	var h int32
	for _, r := range str {
		h = (h<<5 - h) + r
	}
	if h < 0 {
		h = -h
	}
	return avatarFallbackPalette[int(h)%len(avatarFallbackPalette)]
}

func extractAvatarInitial(name string) rune {
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToUpper(r)
		}
	}
	return '?'
}

func avatarPlatformBorder(platform string) color.NRGBA {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		return color.NRGBA{R: 0x91, G: 0x46, B: 0xFF, A: 0xFF}
	case "youtube":
		return color.NRGBA{R: 0xFF, G: 0x20, B: 0x20, A: 0xFF}
	case "kick":
		return color.NRGBA{R: 0x53, G: 0xFC, B: 0x18, A: 0xFF}
	case "tiktok":
		return color.NRGBA{R: 0x25, G: 0xF4, B: 0xEE, A: 0xFF}
	default:
		return color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}
	}
}

func generateMonogramAvatarResource(name, platform string) fyne.Resource {
	const size = avatarRenderSize
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	fillCol := avatarPaletteColor(name)
	borderCol := avatarPlatformBorder(platform)

	cx := float64(size-1) / 2.0
	cy := float64(size-1) / 2.0
	outerR := float64(size)/2.0 - 0.5
	innerR := outerR - 2.2

	for y := range size {
		for x := range size {
			dx := float64(x) - cx
			dy := float64(y) - cy
			dist := math.Hypot(dx, dy)
			if dist > outerR {
				continue
			}
			alpha := uint8(255)
			if outerR-dist < 1.0 {
				alpha = uint8(max(0.0, min(255.0, (outerR-dist)*255.0)))
			}
			if dist >= innerR {
				c := borderCol
				c.A = alpha
				dst.SetNRGBA(x, y, c)
			} else {
				c := fillCol
				c.A = alpha
				dst.SetNRGBA(x, y, c)
			}
		}
	}

	// Contrast-aware initial glyph (dark slate on bright backgrounds like Kick/Cyan, crisp white on deep colors)
	lum := 0.2126*float64(fillCol.R)/255.0 + 0.7152*float64(fillCol.G)/255.0 + 0.0722*float64(fillCol.B)/255.0
	fgCol := color.NRGBA{R: 0xF8, G: 0xFA, B: 0xFC, A: 0xFF}
	if lum > 0.45 {
		fgCol = color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0xFF}
	}

	initial := extractAvatarInitial(name)
	rows, ok := avatarGlyph5x7[initial]
	if !ok {
		rows = avatarGlyph5x7['?']
	}
	const glyphScale = 3
	startX := (size - 5*glyphScale) / 2
	startY := (size - 7*glyphScale) / 2
	for rowIdx, mask := range rows {
		for colIdx := range 5 {
			if (mask & (1 << (4 - colIdx))) == 0 {
				continue
			}
			for dy := range glyphScale {
				for dx := range glyphScale {
					dst.SetNRGBA(startX+colIdx*glyphScale+dx, startY+rowIdx*glyphScale+dy, fgCol)
				}
			}
		}
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, dst)
	return fyne.NewStaticResource("avatar-mono-"+strings.ToLower(strings.TrimSpace(platform))+"-"+string(initial)+".png", buf.Bytes())
}

func encodeCircularAvatarPNG(src image.Image) []byte {
	if src == nil {
		return nil
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return nil
	}
	// Center-square crop
	side := min(sw, sh)
	cropX := sb.Min.X + (sw-side)/2
	cropY := sb.Min.Y + (sh-side)/2
	cropRect := image.Rect(cropX, cropY, cropX+side, cropY+side)

	const size = avatarRenderSize
	scaled := image.NewNRGBA(image.Rect(0, 0, size, size))
	xdraw.BiLinear.Scale(scaled, scaled.Bounds(), src, cropRect, xdraw.Src, nil)

	cx := float64(size-1) / 2.0
	cy := float64(size-1) / 2.0
	outerR := float64(size)/2.0 - 0.5
	for y := range size {
		for x := range size {
			dist := math.Hypot(float64(x)-cx, float64(y)-cy)
			if dist > outerR {
				scaled.SetNRGBA(x, y, color.NRGBA{})
				continue
			}
			if outerR-dist < 1.0 {
				c := scaled.NRGBAAt(x, y)
				c.A = uint8(float64(c.A) * max(0.0, outerR-dist))
				scaled.SetNRGBA(x, y, c)
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, scaled); err != nil {
		return nil
	}
	return buf.Bytes()
}

func (c *AvatarCache) monogramResource(name, platform string) fyne.Resource {
	initial := extractAvatarInitial(name)
	fill := avatarPaletteColor(name)
	key := fmtKey(platform, initial, fill)
	c.mu.Lock()
	if res, ok := c.monograms[key]; ok && res != nil {
		c.mu.Unlock()
		return res
	}
	c.mu.Unlock()

	res := generateMonogramAvatarResource(name, platform)
	c.mu.Lock()
	if existing, ok := c.monograms[key]; ok && existing != nil {
		c.mu.Unlock()
		return existing
	}
	c.monograms[key] = res
	c.mu.Unlock()
	return res
}

func fmtKey(platform string, initial rune, fill color.NRGBA) string {
	return strings.ToLower(strings.TrimSpace(platform)) + ":" + string(initial) + ":" + string([]byte{fill.R, fill.G, fill.B})
}

// Load returns the cached circular avatar PNG resource immediately if available in memory or on disk.
// Otherwise it returns a deterministic circular monogram fallback immediately and (when not skipped by test isolation)
// resolves and downloads the remote avatar asynchronously, invoking onLoaded on the Fyne UI thread.
func (c *AvatarCache) Load(key, directURL string, resolveURL func(context.Context) string, fallbackName, platform string, onLoaded func(fyne.Resource)) fyne.Resource {
	return c.LoadWithBus(nil, key, directURL, resolveURL, fallbackName, platform, onLoaded)
}

// LoadWithBus behaves like Load, delivering onLoaded through bus (or fyne.Do when bus is nil).
func (c *AvatarCache) LoadWithBus(bus *UIBus, key, directURL string, resolveURL func(context.Context) string, fallbackName, platform string, onLoaded func(fyne.Resource)) fyne.Resource {
	if c == nil {
		return generateMonogramAvatarResource(fallbackName, platform)
	}
	cleanDirect := strings.TrimSpace(directURL)
	cacheKey := strings.TrimSpace(key)
	if cacheKey == "" {
		cacheKey = cleanDirect
	}
	if cacheKey == "" {
		return c.monogramResource(fallbackName, platform)
	}
	stem := avatarCacheStem(cacheKey)

	if c.store != nil {
		return c.loadFromStore(bus, cacheKey, cleanDirect, resolveURL, fallbackName, platform, onLoaded)
	}

	c.mu.Lock()
	if entry, ok := c.mem[stem]; ok && entry.res != nil {
		c.accessSeq++
		c.lastUsed[stem] = c.accessSeq
		c.mu.Unlock()
		return entry.res
	}
	cacheDir := c.cacheDir
	diskMissed := c.diskMissed[stem]
	c.mu.Unlock()

	if cacheDir != "" && !diskMissed {
		diskPath := filepath.Join(cacheDir, stem+".png")
		if data, err := os.ReadFile(diskPath); err == nil && len(data) > 0 {
			if _, _, decErr := image.DecodeConfig(bytes.NewReader(data)); decErr == nil {
				res := fyne.NewStaticResource("avatar-"+stem+".png", data)
				c.mu.Lock()
				if existing, ok := c.mem[stem]; ok && existing.res != nil {
					c.accessSeq++
					c.lastUsed[stem] = c.accessSeq
					c.mu.Unlock()
					return existing.res
				}
				delete(c.diskMissed, stem)
				c.storeMemLocked(stem, res, "")
				c.mu.Unlock()
				return res
			}
		}
		c.mu.Lock()
		c.diskMissed[stem] = true
		c.mu.Unlock()
	}

	mono := c.monogramResource(fallbackName, platform)
	if (cleanDirect == "" && resolveURL == nil) || (c.isDefaultClient && testguard.Active()) {
		return mono
	}

	c.mu.Lock()
	if entry, ok := c.mem[stem]; ok && entry.res != nil {
		c.accessSeq++
		c.lastUsed[stem] = c.accessSeq
		c.mu.Unlock()
		return entry.res
	}
	if failTime, failed := c.failedAt[stem]; failed && time.Since(failTime) < avatarFailCooldown {
		c.mu.Unlock()
		return mono
	}
	if waiters, pending := c.inFlight[stem]; pending {
		if onLoaded != nil {
			c.inFlight[stem] = append(waiters, avatarFetchWaiter{bus: bus, fn: onLoaded})
		}
		c.mu.Unlock()
		return mono
	}
	if onLoaded != nil {
		c.inFlight[stem] = []avatarFetchWaiter{{bus: bus, fn: onLoaded}}
	} else {
		c.inFlight[stem] = nil
	}
	startGen := c.currentStemGenLocked(stem)
	c.mu.Unlock()

	go c.fetchAndStore(stem, startGen, cleanDirect, resolveURL)
	return mono
}

func circularAvatarResource(stem, etag string, raw []byte) fyne.Resource {
	if len(raw) == 0 {
		return nil
	}
	srcImg, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	pngBytes := encodeCircularAvatarPNG(srcImg)
	if len(pngBytes) == 0 {
		return nil
	}
	cleanTag := strings.Trim(etag, `"`)
	name := "avatar-" + stem + ".png"
	if cleanTag != "" {
		name = "avatar-" + stem + "-" + cleanTag + ".png"
	}
	return fyne.NewStaticResource(name, pngBytes)
}

func (c *AvatarCache) loadFromStore(bus *UIBus, cacheKey, cleanDirect string, resolveURL func(context.Context) string, fallbackName, platform string, onLoaded func(fyne.Resource)) fyne.Resource {
	mono := c.monogramResource(fallbackName, platform)
	plat, user, ok := parseAvatarPlatformUser(cacheKey, platform)
	if !ok {
		return mono
	}
	// Canonicalize to the exact same stem key AvatarStore hashes (plat + ":" + lower(user))
	// so handleStoreUpdate and refreshWaiters match even when callers pass a bare username.
	stem := avatarCacheStem(plat + ":" + user)
	if cleanDirect != "" {
		c.mu.Lock()
		if prev := c.lastDirectURL[stem]; prev != cleanDirect {
			if c.lastDirectURL == nil {
				c.lastDirectURL = make(map[string]string)
			}
			c.lastDirectURL[stem] = cleanDirect
			delete(c.failedAt, stem)
		}
		c.mu.Unlock()
		// Seed-only for UI/historical row loads so older log entries never downgrade a newer live avatar.
		c.store.RememberIfMissing(plat, user, cleanDirect)
	}
	c.mu.Lock()
	startGen := c.currentStemGenLocked(stem)
	c.mu.Unlock()
	if thumbData, etag, hit := c.store.PeekCached(plat, user, "thumb"); hit && len(thumbData) > 0 {
		refreshing := onLoaded != nil && c.store.IsRefreshing(plat, user)
		c.mu.Lock()
		if refreshing && len(c.refreshWaiters[stem]) < maxAvatarRefreshWaiters {
			c.refreshWaiters[stem] = append(c.refreshWaiters[stem], avatarFetchWaiter{bus: bus, fn: onLoaded})
		}
		if entry, exists := c.mem[stem]; exists && entry.res != nil && entry.etag == etag {
			c.accessSeq++
			c.lastUsed[stem] = c.accessSeq
			c.mu.Unlock()
			return entry.res
		}
		c.mu.Unlock()

		if res := circularAvatarResource(stem, etag, thumbData); res != nil {
			c.mu.Lock()
			if c.currentStemGenLocked(stem) != startGen {
				c.mu.Unlock()
				return mono
			}
			if entry, exists := c.mem[stem]; exists && entry.res != nil && entry.etag == etag {
				c.accessSeq++
				c.lastUsed[stem] = c.accessSeq
				c.mu.Unlock()
				return entry.res
			}
			delete(c.failedAt, stem)
			c.storeMemLocked(stem, res, etag)
			c.mu.Unlock()
			return res
		}
	}

	if cleanDirect == "" && resolveURL == nil && !c.store.Has(plat, user) {
		return mono
	}

	c.mu.Lock()
	if failTime, failed := c.failedAt[stem]; failed && time.Since(failTime) < avatarFailCooldown {
		c.mu.Unlock()
		return mono
	}
	if waiters, pending := c.inFlight[stem]; pending {
		if onLoaded != nil {
			c.inFlight[stem] = append(waiters, avatarFetchWaiter{bus: bus, fn: onLoaded})
		}
		c.mu.Unlock()
		return mono
	}
	if onLoaded != nil {
		c.inFlight[stem] = []avatarFetchWaiter{{bus: bus, fn: onLoaded}}
	} else {
		c.inFlight[stem] = nil
	}
	fetchGen := c.currentStemGenLocked(stem)
	c.mu.Unlock()

	go c.fetchFromStore(stem, fetchGen, plat, user, cleanDirect, resolveURL)
	return mono
}

func (c *AvatarCache) finishFetch(stem string, startGen uint64, res fyne.Resource, etag string) {
	c.mu.Lock()
	waiters := c.inFlight[stem]
	delete(c.inFlight, stem)
	if c.currentStemGenLocked(stem) != startGen {
		c.mu.Unlock()
		return
	}
	if res != nil {
		delete(c.failedAt, stem)
		c.storeMemLocked(stem, res, etag)
	} else {
		c.failedAt[stem] = time.Now()
	}
	c.mu.Unlock()

	if res != nil {
		dispatchAvatarWaiters(waiters, res)
	}
}

func (c *AvatarCache) fetchFromStore(stem string, startGen uint64, plat, user, directURL string, resolveURL func(context.Context) string) {
	c.sem <- struct{}{}
	defer func() { <-c.sem }()

	var res fyne.Resource
	var etag string
	defer func() {
		c.finishFetch(stem, startGen, res, etag)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	thumbData, _, gotETag, ok := c.store.GetOrFetch(ctx, plat, user, "thumb", directURL, resolveURL)
	if !ok || len(thumbData) == 0 {
		return
	}
	res = circularAvatarResource(stem, gotETag, thumbData)
	etag = gotETag
}

func (c *AvatarCache) fetchAndStore(stem string, startGen uint64, directURL string, resolveURL func(context.Context) string) {
	c.sem <- struct{}{}
	defer func() { <-c.sem }()

	var res fyne.Resource
	defer func() {
		c.finishFetch(stem, startGen, res, "")
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	targetURL := directURL
	if targetURL == "" && resolveURL != nil {
		targetURL = strings.TrimSpace(resolveURL(ctx))
	}
	if !strings.HasPrefix(targetURL, "https://") && !strings.HasPrefix(targetURL, "http://") {
		return
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", "TownCrier/1.0")
	req.Header.Set("Accept", "image/png,image/webp,image/jpeg,image/gif,*/*;q=0.8")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, avatarMaxBodyBytes))
	if err != nil || len(body) == 0 {
		return
	}
	srcImg, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return
	}
	pngBytes := encodeCircularAvatarPNG(srcImg)
	if len(pngBytes) == 0 {
		return
	}
	if c.cacheDir != "" {
		finalPath := filepath.Join(c.cacheDir, stem+".png")
		tmpPath := finalPath + ".tmp"
		if writeErr := os.WriteFile(tmpPath, pngBytes, 0o644); writeErr == nil {
			if renameErr := os.Rename(tmpPath, finalPath); renameErr == nil {
				c.mu.Lock()
				delete(c.diskMissed, stem)
				c.mu.Unlock()
			} else {
				_ = os.Remove(tmpPath)
			}
		}
	}
	res = fyne.NewStaticResource("avatar-"+stem+".png", pngBytes)
}

// avatarIconWidget displays a circular user avatar with hover tooltip support and live resource replacement.
// Owned exclusively by the UI thread.
type avatarIconWidget struct {
	widget.BaseWidget
	res     fyne.Resource
	minSize fyne.Size
	tooltip string
	onHover func(obj fyne.CanvasObject, tip string, hovered bool)
}

var (
	_ fyne.Widget       = (*avatarIconWidget)(nil)
	_ desktop.Hoverable = (*avatarIconWidget)(nil)
)

func newAvatarIconWidget(res fyne.Resource, size fyne.Size, tooltip string, onHover func(obj fyne.CanvasObject, tip string, hovered bool)) *avatarIconWidget {
	w := &avatarIconWidget{
		res:     res,
		minSize: size,
		tooltip: tooltip,
		onHover: onHover,
	}
	w.ExtendBaseWidget(w)
	return w
}

func (w *avatarIconWidget) SetResource(res fyne.Resource) {
	if w == nil || res == nil {
		return
	}
	w.res = res
	w.Refresh()
}

func (w *avatarIconWidget) SetTooltip(tip string) {
	if w == nil {
		return
	}
	w.tooltip = tip
}

func (w *avatarIconWidget) SetMinSize(sz fyne.Size) {
	if w == nil {
		return
	}
	w.minSize = sz
}

func (w *avatarIconWidget) CreateRenderer() fyne.WidgetRenderer {
	res := w.res
	var img *canvas.Image
	if dec := decodedAvatarImage(res); dec != nil {
		img = canvas.NewImageFromImage(dec)
		img.ScaleMode = canvas.ImageScaleFastest
	} else {
		img = canvas.NewImageFromResource(res)
	}
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(w.minSize)
	return &avatarIconRenderer{w: w, img: img, lastRes: res}
}

func (w *avatarIconWidget) MouseIn(*desktop.MouseEvent) {
	if w.onHover != nil && w.tooltip != "" {
		w.onHover(w, w.tooltip, true)
	}
}

func (w *avatarIconWidget) MouseMoved(*desktop.MouseEvent) {}

func (w *avatarIconWidget) MouseOut() {
	if w.onHover != nil {
		w.onHover(w, "", false)
	}
}

type avatarIconRenderer struct {
	w       *avatarIconWidget
	img     *canvas.Image
	lastRes fyne.Resource
}

func (r *avatarIconRenderer) Destroy() {}

func (r *avatarIconRenderer) Layout(size fyne.Size) {
	sz := r.w.minSize
	x := max((size.Width-sz.Width)/2, 0)
	y := max((size.Height-sz.Height)/2, 0)
	r.img.Move(fyne.NewPos(x, y))
	r.img.Resize(sz)
}

func (r *avatarIconRenderer) MinSize() fyne.Size {
	return r.w.minSize
}

func (r *avatarIconRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.img}
}

func (r *avatarIconRenderer) Refresh() {
	res := r.w.res
	r.img.SetMinSize(r.w.minSize)
	if res == r.lastRes {
		return
	}
	r.lastRes = res
	if dec := decodedAvatarImage(res); dec != nil {
		r.img.Resource = nil
		r.img.Image = dec
		r.img.ScaleMode = canvas.ImageScaleFastest
	} else {
		r.img.Image = nil
		r.img.Resource = res
		r.img.ScaleMode = canvas.ImageScaleSmooth
	}
	r.img.Refresh()
}
