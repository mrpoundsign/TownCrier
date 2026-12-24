package ui

import (
	"bytes"
	"container/list"
	"fmt"
	"image"
	"image/color"
	"math"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/fyne-io/oksvg"
	"github.com/srwiley/rasterx"
)

const (
	svgRasterDefaultMaxEntries = 256
	svgRasterMaxPixelDim       = 512
)

var (
	defaultSVGRasterCacheOnce sync.Once
	defaultSVGRasterCacheInst *SVGRasterCache

	svgFillColorRe   = regexp.MustCompile(`fill="(#[0-9a-fA-F]{3,8})"`)
	svgStrokeColorRe = regexp.MustCompile(`stroke="(#[0-9a-fA-F]{3,8})"`)
)

type svgRasterKey struct {
	name      string
	pixW      int
	pixH      int
	colorRGBA uint32
}

type svgRasterEntry struct {
	key svgRasterKey
	img *image.RGBA
}

// SVGRasterCache caches SVG icons pre-rasterized directly to *image.RGBA, keyed by
// (resourceName, pixelWidth, pixelHeight, resolvedThemeColorRGBA).
//
// Using *image.RGBA directly bypasses Fyne's per-instance oksvg XML decoder, avoids
// cache.svgs size thrashing and ThemeOverride ResetThemeCaches wipes, eliminates the
// RGBA->NRGBA->RGBA double copy in Fyne's SVG/GL pipeline, and lets TexImage2D upload
// pixel data with zero CPU conversion when paired with canvas.ImageScaleFastest.
type SVGRasterCache struct {
	mu          sync.Mutex
	maxEntries  int
	items       map[svgRasterKey]*list.Element
	lru         *list.List
	decodeCount atomic.Uint64
	hitCount    atomic.Uint64
}

// DefaultSVGRasterCache returns the process-wide shared pre-rasterized SVG icon cache.
func DefaultSVGRasterCache() *SVGRasterCache {
	defaultSVGRasterCacheOnce.Do(func() {
		defaultSVGRasterCacheInst = NewSVGRasterCache(svgRasterDefaultMaxEntries)
	})
	return defaultSVGRasterCacheInst
}

// NewSVGRasterCache constructs a bounded LRU SVGRasterCache.
func NewSVGRasterCache(maxEntries int) *SVGRasterCache {
	if maxEntries <= 0 {
		maxEntries = svgRasterDefaultMaxEntries
	}
	return &SVGRasterCache{
		maxEntries: maxEntries,
		items:      make(map[svgRasterKey]*list.Element),
		lru:        list.New(),
	}
}

// DecodeCount returns the total number of SVG parses/rasterizations performed.
func (c *SVGRasterCache) DecodeCount() uint64 {
	if c == nil {
		return 0
	}
	return c.decodeCount.Load()
}

// HitCount returns the total number of cache hits served without decoding or rasterizing.
func (c *SVGRasterCache) HitCount() uint64 {
	if c == nil {
		return 0
	}
	return c.hitCount.Load()
}

// Len returns the number of cached *image.RGBA entries currently stored.
func (c *SVGRasterCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// Clear drops all cached SVG rasterizations.
func (c *SVGRasterCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.items)
	c.lru.Init()
	c.mu.Unlock()
}

// svgPixelDims matches Fyne's gl/texture.go textureScale rounding.
func svgPixelDims(logicalSize fyne.Size, scale float32) (int, int) {
	if scale <= 0 {
		scale = 1.0
	}
	pixW := max(1, int(math.Round(float64(logicalSize.Width*scale))))
	pixH := max(1, int(math.Round(float64(logicalSize.Height*scale))))
	if pixW > svgRasterMaxPixelDim {
		pixW = svgRasterMaxPixelDim
	}
	if pixH > svgRasterMaxPixelDim {
		pixH = svgRasterMaxPixelDim
	}
	return pixW, pixH
}

func packColorRGBA(col color.Color) uint32 {
	if col == nil {
		return 0
	}
	r, g, b, a := col.RGBA()
	return ((r >> 8) << 24) | ((g >> 8) << 16) | ((b >> 8) << 8) | (a >> 8)
}

func resolveThemedResourceColor(res fyne.ThemedResource, owner fyne.CanvasObject) (color.Color, uint32, fyne.ThemeVariant) {
	variant := theme.VariantDark
	if a := fyne.CurrentApp(); a != nil && a.Settings() != nil {
		variant = a.Settings().ThemeVariant()
	}
	var th fyne.Theme
	if owner != nil {
		if w, ok := owner.(fyne.Widget); ok {
			th = theme.CurrentForWidget(w)
		}
	}
	if th == nil {
		th = theme.Current()
	}
	col := th.Color(res.ThemeColorName(), variant)
	return col, packColorRGBA(col), variant
}

func isSVGResourceByNameOrContent(res fyne.Resource) (isSVG bool, knownNonSVG bool) {
	name := strings.ToLower(strings.TrimSpace(res.Name()))
	switch {
	case strings.HasSuffix(name, ".svg"):
		return true, false
	case strings.HasSuffix(name, ".png"),
		strings.HasSuffix(name, ".jpg"),
		strings.HasSuffix(name, ".jpeg"),
		strings.HasSuffix(name, ".webp"),
		strings.HasSuffix(name, ".gif"),
		strings.HasSuffix(name, ".bmp"),
		strings.HasSuffix(name, ".ico"):
		return false, true
	}
	return false, false
}

func isSVGBytes(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) < 5 {
		return false
	}
	prefix := strings.ToLower(string(trimmed[:min(len(trimmed), 64)]))
	return strings.HasPrefix(prefix, "<svg") ||
		strings.HasPrefix(prefix, "<?xml") ||
		strings.HasPrefix(prefix, "<!doc")
}

// Get returns a shared *image.RGBA rasterized for res at logicalSize * scale (rounded to match
// Fyne's GL textureScale). Returns nil if res is nil, empty, not an SVG, or fails to parse.
func (c *SVGRasterCache) Get(res fyne.Resource, logicalSize fyne.Size, scale float32, owner fyne.CanvasObject) *image.RGBA {
	if c == nil || res == nil || logicalSize.Width <= 0 || logicalSize.Height <= 0 {
		return nil
	}
	pixW, pixH := svgPixelDims(logicalSize, scale)
	return c.GetPixels(res, pixW, pixH, owner)
}

// GetPixels returns a shared *image.RGBA rasterized for res at exact target pixel dimensions.
// Returns nil if res is nil, empty, not an SVG, or fails to parse.
func (c *SVGRasterCache) GetPixels(res fyne.Resource, pixW, pixH int, owner fyne.CanvasObject) *image.RGBA {
	if c == nil || res == nil || pixW <= 0 || pixH <= 0 {
		return nil
	}
	if pixW > svgRasterMaxPixelDim {
		pixW = svgRasterMaxPixelDim
	}
	if pixH > svgRasterMaxPixelDim {
		pixH = svgRasterMaxPixelDim
	}

	name := res.Name()
	isSVG, knownNonSVG := isSVGResourceByNameOrContent(res)
	if knownNonSVG {
		return nil
	}

	var (
		colorKey    uint32
		themedCol   color.Color
		themedVar   fyne.ThemeVariant
		themedRes   fyne.ThemedResource
		isThemedRes bool
	)
	if tr, ok := res.(fyne.ThemedResource); ok {
		isThemedRes = true
		themedRes = tr
		themedCol, colorKey, themedVar = resolveThemedResourceColor(tr, owner)
	}

	// Only use the fast pre-Content cache lookup when the resource name uniquely identifies the SVG.
	key := svgRasterKey{
		name:      name,
		pixW:      pixW,
		pixH:      pixH,
		colorRGBA: colorKey,
	}
	if name != "" && isSVG {
		c.mu.Lock()
		if el, ok := c.items[key]; ok {
			c.lru.MoveToFront(el)
			img := el.Value.(*svgRasterEntry).img
			c.mu.Unlock()
			c.hitCount.Add(1)
			return img
		}
		c.mu.Unlock()
	}

	data := res.Content()
	if len(data) == 0 {
		return nil
	}
	if !isSVG && !isSVGBytes(data) {
		return nil
	}
	if name != "" && !isSVG {
		c.mu.Lock()
		if el, ok := c.items[key]; ok {
			c.lru.MoveToFront(el)
			img := el.Value.(*svgRasterEntry).img
			c.mu.Unlock()
			c.hitCount.Add(1)
			return img
		}
		c.mu.Unlock()
	}

	// For themed resources whose widget-local theme overrides the global color,
	// rewrite fill/stroke hex colors so widget overrides (e.g. muted/danger themes) stay accurate.
	if isThemedRes && owner != nil && themedCol != nil {
		globalCol := theme.Current().Color(themedRes.ThemeColorName(), themedVar)
		if packColorRGBA(globalCol) != colorKey {
			data = recolorSVGBytes(data, themedCol)
		}
	}

	img, err := rasterizeSVGToRGBA(data, pixW, pixH)
	if err != nil || img == nil {
		return nil
	}
	c.decodeCount.Add(1)

	if name == "" {
		return img
	}

	c.mu.Lock()
	if el, ok := c.items[key]; ok {
		c.lru.MoveToFront(el)
		existing := el.Value.(*svgRasterEntry).img
		c.mu.Unlock()
		return existing
	}
	el := c.lru.PushFront(&svgRasterEntry{key: key, img: img})
	c.items[key] = el
	for len(c.items) > c.maxEntries {
		back := c.lru.Back()
		if back == nil {
			break
		}
		ev := c.lru.Remove(back).(*svgRasterEntry)
		delete(c.items, ev.key)
	}
	c.mu.Unlock()
	return img
}

func recolorSVGBytes(src []byte, col color.Color) []byte {
	r, g, b, _ := col.RGBA()
	hexFill := fmt.Sprintf(`fill="#%02X%02X%02X"`, uint8(r>>8), uint8(g>>8), uint8(b>>8))
	hexStroke := fmt.Sprintf(`stroke="#%02X%02X%02X"`, uint8(r>>8), uint8(g>>8), uint8(b>>8))
	out := svgFillColorRe.ReplaceAll(src, []byte(hexFill))
	out = svgStrokeColorRe.ReplaceAll(out, []byte(hexStroke))
	return out
}

func rasterizeSVGToRGBA(data []byte, pixW, pixH int) (dst *image.RGBA, err error) {
	defer func() {
		if r := recover(); r != nil {
			dst = nil
			err = fmt.Errorf("svg raster panic: %v", r)
		}
	}()

	icon, err := oksvg.ReadReplacingCurrentColor(bytes.NewReader(data), "#000000")
	if err != nil || icon == nil {
		return nil, err
	}

	vbW, vbH := icon.ViewBox.W, icon.ViewBox.H
	if vbW <= 0 {
		vbW = float64(pixW)
	}
	if vbH <= 0 {
		vbH = float64(pixH)
	}
	aspect := float32(vbW / vbH)
	viewAspect := float32(pixW) / float32(pixH)

	imgW, imgH := pixW, pixH
	if viewAspect > aspect {
		imgW = max(1, int(float32(pixH)*aspect))
	} else if viewAspect < aspect {
		imgH = max(1, int(float32(pixW)/aspect))
	}

	var ox, oy float64
	if icon.ViewBox.Y < 0 {
		oy = icon.ViewBox.Y + (-icon.ViewBox.Y/vbH)*float64(imgH)
	}
	icon.SetTarget(ox, oy, float64(imgW), float64(imgH))

	dst = image.NewRGBA(image.Rect(0, 0, imgW, imgH))
	scanner := rasterx.NewScannerGV(int(vbW), int(vbH), dst, dst.Bounds())
	raster := rasterx.NewDasher(pixW, pixH, scanner)
	icon.Draw(raster, 1.0)
	return dst, nil
}

// canvasScaleForObject returns the active canvas scale for obj, falling back to the
// first open window's canvas scale or 1.0 when running headlessly without a canvas.
func canvasScaleForObject(obj fyne.CanvasObject) float32 {
	a := fyne.CurrentApp()
	if a == nil || a.Driver() == nil {
		return 1.0
	}
	if obj != nil {
		if c := a.Driver().CanvasForObject(obj); c != nil && c.Scale() > 0 {
			return c.Scale()
		}
	}
	for _, w := range a.Driver().AllWindows() {
		if w != nil && w.Canvas() != nil && w.Canvas().Scale() > 0 {
			return w.Canvas().Scale()
		}
	}
	return 1.0
}

// bindCachedSVGImage binds a pre-rasterized shared *image.RGBA to img (using ImageScaleFastest
// so Fyne uploads directly via TexImage2D with GPU gl.LINEAR and skips CPU CatmullRom.Scale).
// Falls back to img.Resource = res for non-SVG resources. Returns true when bound to a cached *image.RGBA.
func bindCachedSVGImage(img *canvas.Image, res fyne.Resource, logicalSize fyne.Size, owner fyne.CanvasObject) bool {
	if img == nil {
		return false
	}
	img.FillMode = canvas.ImageFillContain
	if res == nil {
		img.Image = nil
		img.Resource = nil
		return false
	}
	scale := canvasScaleForObject(owner)
	if rgba := DefaultSVGRasterCache().Get(res, logicalSize, scale, owner); rgba != nil {
		img.Resource = nil
		img.Image = rgba
		img.ScaleMode = canvas.ImageScaleFastest
		return true
	}
	img.Image = nil
	img.Resource = res
	return false
}

// cachedSVGImage renders an SVG resource via DefaultSVGRasterCache and automatically rebinds
// when its resource, resolved theme color, or owning canvas scale changes (e.g. ApplyUIScale
// or moving between HiDPI monitors).
type cachedSVGImage struct {
	widget.BaseWidget
	res     fyne.Resource
	minSize fyne.Size
	img     *canvas.Image
}

func newCachedSVGImage(res fyne.Resource, minSize fyne.Size) *cachedSVGImage {
	img := &canvas.Image{FillMode: canvas.ImageFillContain}
	img.SetMinSize(minSize)
	w := &cachedSVGImage{
		res:     res,
		minSize: minSize,
		img:     img,
	}
	w.ExtendBaseWidget(w)
	bindCachedSVGImage(w.img, res, minSize, w)
	return w
}

func (w *cachedSVGImage) SetResource(res fyne.Resource) {
	if w == nil || w.res == res {
		return
	}
	w.res = res
	w.Refresh()
}

func (w *cachedSVGImage) Resource() fyne.Resource {
	if w == nil {
		return nil
	}
	return w.res
}

func (w *cachedSVGImage) BoundImage() image.Image {
	if w == nil || w.img == nil {
		return nil
	}
	return w.img.Image
}

func (w *cachedSVGImage) CreateRenderer() fyne.WidgetRenderer {
	r := &cachedSVGImageRenderer{w: w}
	r.syncImage()
	return r
}

type cachedSVGImageRenderer struct {
	w         *cachedSVGImage
	lastRes   fyne.Resource
	lastScale float32
	lastColor uint32
}

func (r *cachedSVGImageRenderer) syncImage() bool {
	res := r.w.res
	scale := canvasScaleForObject(r.w)
	var colorKey uint32
	if tr, ok := res.(fyne.ThemedResource); ok {
		_, colorKey, _ = resolveThemedResourceColor(tr, r.w)
	}
	if r.lastRes == res && r.lastScale == scale && r.lastColor == colorKey && (res == nil || r.w.img.Image != nil || r.w.img.Resource != nil) {
		return false
	}
	r.lastRes = res
	r.lastScale = scale
	r.lastColor = colorKey
	bindCachedSVGImage(r.w.img, res, r.w.minSize, r.w)
	return true
}

func (r *cachedSVGImageRenderer) Layout(size fyne.Size) {
	if r.syncImage() {
		r.w.img.Refresh()
	}
	r.w.img.Move(fyne.NewPos(0, 0))
	r.w.img.Resize(size)
}

func (r *cachedSVGImageRenderer) MinSize() fyne.Size {
	return r.w.minSize
}

func (r *cachedSVGImageRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.w.img}
}

func (r *cachedSVGImageRenderer) Refresh() {
	r.syncImage()
	r.w.img.Refresh()
}

func (r *cachedSVGImageRenderer) Destroy() {}
