package ui

import (
	"math"
	"sort"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const (
	defaultVirtualListFallbackViewportH float32 = 500
	defaultVirtualListFallbackWidth     float32 = 860
	defaultVirtualListRowHeight         float32 = 34
)

type virtualListMounted struct {
	id   int
	item fyne.CanvasObject
}

// VirtualList is a zero-mutex, UI-thread-owned virtualized vertical list supporting
// variable item heights, zero-gap grouped rows (flushWithPrev), scroll observation,
// exact offset anchoring for top-edge prepend, and explicit recycle hooks (OnRecycle)
// for pausing off-screen animated widgets.
type VirtualList struct {
	widget.BaseWidget

	Length      func() int
	CreateItem  func() fyne.CanvasObject
	UpdateItem  func(id int, item fyne.CanvasObject)
	OnRecycle   func(item fyne.CanvasObject)
	ItemMetrics func(id int, width float32) (height float32, flushWithPrev bool)
	OnScrolled  func(pos fyne.Position)
	OnLayout    func()

	FallbackViewportH float32
	MinWidth          float32
	BottomPad         float32
	RowGap            float32
	Overscan          int
	MaxPoolSize       int

	scroller    *container.Scroll
	content     *fyne.Container
	layout      *virtualListLayout
	templateMin fyne.Size

	yTops        []float32
	heights      []float32
	flushes      []bool
	totalHeight  float32
	metricsWidth float32
	metricsCount int
	metricsValid bool

	visible    []virtualListMounted
	wasVisible []virtualListMounted
	pool       []fyne.CanvasObject
	syncing    bool
	recycled   bool
}

var (
	_ fyne.Widget     = (*VirtualList)(nil)
	_ fyne.Scrollable = (*VirtualList)(nil)
)

// NewVirtualList constructs a VirtualList with the given length, item template factory,
// and item binding callback.
func NewVirtualList(
	length func() int,
	createItem func() fyne.CanvasObject,
	updateItem func(id int, item fyne.CanvasObject),
) *VirtualList {
	vl := &VirtualList{
		Length:            length,
		CreateItem:        createItem,
		UpdateItem:        updateItem,
		FallbackViewportH: defaultVirtualListFallbackViewportH,
		MinWidth:          defaultPanelMinWidth,
		BottomPad:         20,
	}
	vl.layout = &virtualListLayout{list: vl}
	vl.content = container.New(vl.layout)
	vl.scroller = container.NewVScroll(vl.content)
	vl.scroller.OnScrolled = vl.handleScrolled
	vl.ExtendBaseWidget(vl)
	return vl
}

// Scroll returns the underlying scroll container.
func (vl *VirtualList) Scroll() *container.Scroll {
	if vl == nil {
		return nil
	}
	return vl.scroller
}

// Scrolled forwards mouse-wheel scroll events to the inner vertical scroller.
func (vl *VirtualList) Scrolled(ev *fyne.ScrollEvent) {
	if vl == nil || vl.scroller == nil {
		return
	}
	vl.scroller.Scrolled(ev)
}

// ScrollOffset returns the current scroll offset.
func (vl *VirtualList) ScrollOffset() fyne.Position {
	if vl == nil || vl.scroller == nil {
		return fyne.Position{}
	}
	return vl.scroller.Offset
}

// SetScrollOffset jumps the viewport to pos (clamped to valid content bounds) and
// synchronizes visible items immediately.
func (vl *VirtualList) SetScrollOffset(pos fyne.Position) {
	if vl == nil || vl.scroller == nil {
		return
	}
	vl.recycled = false
	vl.ensureMetrics(vl.effectiveWidth())
	vpH := vl.effectiveViewportHeight()
	maxY := max(vl.totalHeight-vpH, 0)
	y := min(max(pos.Y, 0), maxY)
	vl.scroller.Offset = fyne.NewPos(0, y)
	vl.syncVisible(false)
	vl.scroller.Refresh()
}

// ScrollToTop scrolls to the top of the list and updates visible items.
func (vl *VirtualList) ScrollToTop() {
	if vl == nil || vl.scroller == nil {
		return
	}
	vl.recycled = false
	vl.ensureMetrics(vl.effectiveWidth())
	vl.scroller.ScrollToTop()
	vl.syncVisible(false)
}

// ScrollToBottom scrolls to the bottom of the list and updates visible items.
// Loops up to 3 passes so dynamically expanding bottom rows settle flush with the viewport bottom.
func (vl *VirtualList) ScrollToBottom() {
	if vl == nil || vl.scroller == nil {
		return
	}
	vl.recycled = false
	w := vl.effectiveWidth()
	vl.ensureMetrics(w)
	realVPH := vl.scroller.Size().Height
	vpH := realVPH
	if vpH <= 0 {
		vpH = vl.effectiveViewportHeight()
	}

	for range 3 {
		prevH := vl.totalHeight
		targetY := max(vl.totalHeight-vpH, 0)
		if realVPH > 0 {
			targetH := max(vl.totalHeight, realVPH)
			if vl.content.Size().Height != targetH || vl.content.Size().Width != w {
				prevSync := vl.syncing
				vl.syncing = true
				vl.content.Resize(fyne.NewSize(w, targetH))
				vl.syncing = prevSync
			}
		}
		vl.scroller.Offset = fyne.NewPos(0, targetY)
		vl.syncVisible(false)
		if math.Abs(float64(vl.totalHeight-prevH)) <= 0.5 && math.Abs(float64(vl.scroller.Offset.Y-max(vl.totalHeight-vpH, 0))) <= 0.5 {
			break
		}
	}
	vl.scroller.Refresh()
}

// ScrollToIndex scrolls the list so item id is within the viewport.
func (vl *VirtualList) ScrollToIndex(id int) {
	if vl == nil || vl.scroller == nil {
		return
	}
	wasRecycled := vl.recycled
	vl.recycled = false
	vl.ensureMetrics(vl.effectiveWidth())
	if id < 0 || id >= len(vl.yTops) {
		return
	}
	top := vl.yTops[id]
	pad := vl.rowGap()
	if vl.scroller.Size().Height <= 0 {
		vl.scroller.Offset = fyne.NewPos(0, max(top-pad, 0))
		vl.syncVisible(false)
		vl.scroller.Refresh()
		return
	}
	vpH := vl.effectiveViewportHeight()
	for pass := range 4 {
		vl.ensureMetrics(vl.effectiveWidth())
		if id >= len(vl.yTops) {
			break
		}
		top = vl.yTops[id]
		bottom := top + vl.heights[id]
		curY := vl.scroller.Offset.Y
		var targetY float32
		needMove := false
		switch {
		case top < curY:
			targetY = max(top-pad, 0)
			needMove = true
		case bottom > curY+vpH:
			targetY = max(bottom-vpH+pad, 0)
			needMove = true
		}
		if !needMove {
			if pass == 0 && wasRecycled {
				vl.syncVisible(false)
				vl.scroller.Refresh()
			}
			break
		}
		prevY := vl.scroller.Offset.Y
		vl.SetScrollOffset(fyne.NewPos(0, targetY))
		if vl.scroller.Offset.Y == prevY && pass > 0 {
			break
		}
	}
}

// ContentHeight returns the total virtual height of all items (including padding and BottomPad).
func (vl *VirtualList) ContentHeight() float32 {
	if vl == nil {
		return 0
	}
	vl.ensureMetrics(vl.effectiveWidth())
	return vl.totalHeight
}

// ViewportHeight returns the current visible height of the scroll viewport.
func (vl *VirtualList) ViewportHeight() float32 {
	if vl == nil || vl.scroller == nil {
		return 0
	}
	return vl.scroller.Size().Height
}

// ItemFlush reports whether item id is rendered flush with item id-1 (no inter-row padding gap).
func (vl *VirtualList) ItemFlush(id int) bool {
	if vl == nil {
		return false
	}
	vl.ensureMetrics(vl.effectiveWidth())
	if id < 0 || id >= len(vl.flushes) {
		return false
	}
	return vl.flushes[id]
}

// ItemY reports the top Y coordinate of item id within the virtual content space.
func (vl *VirtualList) ItemY(id int) float32 {
	if vl == nil {
		return 0
	}
	vl.ensureMetrics(vl.effectiveWidth())
	if id < 0 || id >= len(vl.yTops) {
		return 0
	}
	return vl.yTops[id]
}

// VisibleObject returns the currently mounted CanvasObject for item id, or nil if off-screen.
func (vl *VirtualList) VisibleObject(id int) fyne.CanvasObject {
	if vl == nil {
		return nil
	}
	idx := sort.Search(len(vl.visible), func(i int) bool {
		return vl.visible[i].id >= id
	})
	if idx < len(vl.visible) && vl.visible[idx].id == id {
		return vl.visible[idx].item
	}
	return nil
}

// VisibleCount returns the number of currently mounted rows.
func (vl *VirtualList) VisibleCount() int {
	if vl == nil {
		return 0
	}
	return len(vl.visible)
}

// ForEachVisible calls fn for each currently mounted visible item in ascending ID order.
func (vl *VirtualList) ForEachVisible(fn func(id int, item fyne.CanvasObject)) {
	if vl == nil || fn == nil {
		return
	}
	for _, m := range vl.visible {
		fn(m.id, m.item)
	}
}

// InvalidateHeights marks cached item heights and prefix sums stale so the next Refresh/Layout
// recomputes them.
func (vl *VirtualList) InvalidateHeights() {
	if vl == nil {
		return
	}
	vl.metricsValid = false
}

// RefreshItem re-binds a single currently visible item in place without rebuilding siblings.
func (vl *VirtualList) RefreshItem(id int) {
	if vl == nil || vl.UpdateItem == nil {
		return
	}
	item := vl.VisibleObject(id)
	if item == nil {
		return
	}
	vl.UpdateItem(id, item)
	w := vl.effectiveWidth()
	if id >= 0 && id < len(vl.heights) {
		item.Resize(fyne.NewSize(w, vl.heights[id]))
		actualH := item.MinSize().Height
		if actualH > 0 && math.Abs(float64(actualH-vl.heights[id])) > 0.5 {
			vl.adjustItemHeight(id, actualH, w)
			if vl.scroller != nil {
				vl.scroller.Refresh()
			}
		}
	}
}

// RefreshData recomputes item metrics and updates all visible rows in place.
func (vl *VirtualList) RefreshData() {
	if vl == nil {
		return
	}
	vl.recycled = false
	vl.metricsValid = false
	vl.syncVisible(true)
	if vl.scroller != nil {
		vl.scroller.Refresh()
	}
}

func (vl *VirtualList) releaseToPool(item fyne.CanvasObject) {
	if item == nil {
		return
	}
	if vl.OnRecycle != nil {
		vl.OnRecycle(item)
	}
	if vl.MaxPoolSize > 0 && len(vl.pool) >= vl.MaxPoolSize {
		return
	}
	vl.pool = append(vl.pool, item)
}

// RecycleAll recycles every currently mounted item back to the pool (invoking OnRecycle
// on each) and clears the visible child list until the next RefreshData or scroll.
func (vl *VirtualList) RecycleAll() {
	if vl == nil {
		return
	}
	vl.recycled = true
	for _, m := range vl.visible {
		vl.releaseToPool(m.item)
	}
	clear(vl.visible)
	vl.visible = vl.visible[:0]
	if vl.content != nil && len(vl.content.Objects) > 0 {
		prevSync := vl.syncing
		vl.syncing = true
		vl.content.Objects = nil
		vl.content.Refresh()
		vl.syncing = prevSync
	}
}

// DrainPool releases all recycled widgets (for example after Close or scale reset).
func (vl *VirtualList) DrainPool() {
	if vl == nil {
		return
	}
	vl.RecycleAll()
	clear(vl.pool)
	vl.pool = vl.pool[:0]
	vl.templateMin = fyne.Size{}
	vl.metricsValid = false
}

func (vl *VirtualList) effectiveViewportHeight() float32 {
	if vl.scroller != nil && vl.scroller.Size().Height > 0 {
		return vl.scroller.Size().Height
	}
	if vl.FallbackViewportH > 0 {
		return vl.FallbackViewportH
	}
	return defaultVirtualListFallbackViewportH
}

func (vl *VirtualList) handleScrolled(pos fyne.Position) {
	vl.recycled = false
	vl.syncVisible(false)
	if vl.OnScrolled != nil {
		vl.OnScrolled(pos)
	}
}

func (vl *VirtualList) minWidth() float32 {
	if vl != nil && vl.MinWidth > 0 {
		return vl.MinWidth
	}
	return defaultPanelMinWidth
}

func (vl *VirtualList) effectiveWidth() float32 {
	minW := vl.minWidth()
	if vl.scroller != nil && vl.scroller.Size().Width > 0 {
		return max(vl.scroller.Size().Width, minW)
	}
	if vl.Size().Width > 0 {
		return max(vl.Size().Width, minW)
	}
	return max(defaultVirtualListFallbackWidth, minW)
}

func (vl *VirtualList) itemCount() int {
	if vl == nil || vl.Length == nil {
		return 0
	}
	n := vl.Length()
	if n < 0 {
		return 0
	}
	return n
}

func (vl *VirtualList) defaultItemHeight() float32 {
	if vl.templateMin.Height > 0 {
		return vl.templateMin.Height
	}
	return defaultVirtualListRowHeight
}

func (vl *VirtualList) rowGap() float32 {
	if vl != nil && vl.RowGap > 0 {
		return vl.RowGap
	}
	return theme.Padding()
}

func (vl *VirtualList) ensureMetrics(width float32) {
	count := vl.itemCount()
	if vl.metricsValid && vl.metricsCount == count && math.Abs(float64(width-vl.metricsWidth)) <= 0.5 {
		return
	}

	if cap(vl.yTops) < count {
		vl.yTops = make([]float32, count)
		vl.heights = make([]float32, count)
		vl.flushes = make([]bool, count)
	} else {
		vl.yTops = vl.yTops[:count]
		vl.heights = vl.heights[:count]
		vl.flushes = vl.flushes[:count]
	}

	pad := vl.rowGap()
	fallbackH := vl.defaultItemHeight()
	var y float32
	for i := range count {
		h := fallbackH
		flush := false
		if vl.ItemMetrics != nil {
			mh, mf := vl.ItemMetrics(i, width)
			if mh > 0 {
				h = mh
			}
			flush = mf
		}
		if i > 0 && !flush {
			y += pad
		}
		vl.yTops[i] = y
		vl.heights[i] = h
		vl.flushes[i] = flush
		y += h
	}
	if count > 0 {
		y += vl.BottomPad
	}
	vl.totalHeight = y
	vl.metricsWidth = width
	vl.metricsCount = count
	vl.metricsValid = true
}

func (vl *VirtualList) adjustItemHeight(id int, actualH, width float32) {
	if id < 0 || id >= len(vl.heights) {
		return
	}
	delta := actualH - vl.heights[id]
	if math.Abs(float64(delta)) <= 0.5 {
		return
	}
	vl.heights[id] = actualH
	for j := id + 1; j < len(vl.yTops); j++ {
		vl.yTops[j] += delta
	}
	vl.totalHeight += delta
	for _, m := range vl.visible {
		if m.id == id {
			m.item.Resize(fyne.NewSize(width, actualH))
		} else if m.id > id {
			m.item.Move(fyne.NewPos(0, vl.yTops[m.id]))
		}
	}
	var vpH float32
	if vl.scroller != nil {
		vpH = vl.scroller.Size().Height
	}
	targetH := max(vl.totalHeight, vpH)
	if vl.content != nil && vl.content.Size().Height != targetH {
		prevSync := vl.syncing
		vl.syncing = true
		vl.content.Resize(fyne.NewSize(width, targetH))
		vl.syncing = prevSync
	}
	if delta < 0 {
		vl.syncVisible(false)
	}
}

func (vl *VirtualList) acquireItem() fyne.CanvasObject {
	if n := len(vl.pool); n > 0 {
		item := vl.pool[n-1]
		vl.pool[n-1] = nil
		vl.pool = vl.pool[:n-1]
		return item
	}
	if vl.CreateItem == nil {
		return nil
	}
	item := vl.CreateItem()
	if item != nil && vl.templateMin.IsZero() {
		vl.templateMin = item.MinSize()
	}
	return item
}

func findMounted(slice []virtualListMounted, id int) (fyne.CanvasObject, bool) {
	idx := sort.Search(len(slice), func(i int) bool {
		return slice[i].id >= id
	})
	if idx < len(slice) && slice[idx].id == id {
		return slice[idx].item, true
	}
	return nil, false
}

func (vl *VirtualList) syncVisible(forceUpdate bool) {
	if vl == nil || vl.content == nil || vl.scroller == nil || vl.syncing || vl.recycled {
		return
	}
	vl.syncing = true
	defer func() { vl.syncing = false }()

	width := vl.effectiveWidth()
	vl.ensureMetrics(width)
	count := vl.metricsCount

	// Clamp scroll offset if content shrank below current offset.
	realVPH := vl.scroller.Size().Height
	vpH := realVPH
	if vpH <= 0 {
		vpH = vl.effectiveViewportHeight()
	}
	switch {
	case realVPH > 0:
		maxOff := max(vl.totalHeight-realVPH, 0)
		if vl.scroller.Offset.Y > maxOff {
			vl.scroller.Offset.Y = maxOff
		}
	case vl.totalHeight <= 0:
		vl.scroller.Offset.Y = 0
	case vl.scroller.Offset.Y >= vl.totalHeight:
		vl.scroller.Offset.Y = max(vl.totalHeight-vpH, 0)
	}

	viewTop := vl.scroller.Offset.Y
	viewBottom := viewTop + vpH

	firstID := count
	lastID := -1
	if count > 0 {
		firstID = sort.Search(count, func(i int) bool {
			return vl.yTops[i]+vl.heights[i] > viewTop
		})
		if firstID < count {
			lastID = firstID
			for lastID+1 < count && vl.yTops[lastID+1] < viewBottom {
				lastID++
			}
			if vl.Overscan > 0 {
				firstID = max(0, firstID-vl.Overscan)
				lastID = min(count-1, lastID+vl.Overscan)
			}
		}
	}

	// Swap previous visible set into wasVisible.
	vl.wasVisible = append(vl.wasVisible[:0], vl.visible...)
	vl.visible = vl.visible[:0]

	// Recycle items no longer in [firstID, lastID].
	for _, prev := range vl.wasVisible {
		if prev.id < firstID || prev.id > lastID {
			vl.releaseToPool(prev.item)
		}
	}

	// Mount / update items in [firstID, lastID].
	if firstID <= lastID && lastID < count {
		for id := firstID; id <= lastID; id++ {
			item, existed := findMounted(vl.wasVisible, id)
			if !existed {
				item = vl.acquireItem()
				if item == nil {
					continue
				}
			}
			if !existed || forceUpdate {
				if vl.UpdateItem != nil {
					vl.UpdateItem(id, item)
				}
			}
			pos := fyne.NewPos(0, vl.yTops[id])
			sz := fyne.NewSize(width, vl.heights[id])
			if item.Position() != pos {
				item.Move(pos)
			}
			if item.Size() != sz {
				item.Resize(sz)
			}
			// Expand height dynamically if a rich mounted widget (e.g. emotes/stacked pills) needs more vertical space.
			if actualH := item.MinSize().Height; actualH > vl.heights[id]+0.5 {
				delta := actualH - vl.heights[id]
				vl.heights[id] = actualH
				for j := id + 1; j < count; j++ {
					vl.yTops[j] += delta
				}
				vl.totalHeight += delta
				item.Resize(fyne.NewSize(width, actualH))
			}
			vl.visible = append(vl.visible, virtualListMounted{id: id, item: item})
		}
	}
	clear(vl.wasVisible)
	vl.wasVisible = vl.wasVisible[:0]

	// Update content.Objects only when the mounted object slice changed.
	objsChanged := len(vl.content.Objects) != len(vl.visible)
	if !objsChanged {
		for i, m := range vl.visible {
			if vl.content.Objects[i] != m.item {
				objsChanged = true
				break
			}
		}
	}
	if objsChanged {
		objs := make([]fyne.CanvasObject, len(vl.visible))
		for i, m := range vl.visible {
			objs[i] = m.item
		}
		vl.content.Objects = objs
	}

	targetH := max(vl.totalHeight, realVPH)
	if vl.content.Size().Width != width || vl.content.Size().Height != targetH {
		vl.content.Resize(fyne.NewSize(width, targetH))
	}
	if objsChanged {
		vl.content.Refresh()
	}

	if vl.OnLayout != nil {
		vl.OnLayout()
	}
}

// CreateRenderer implements fyne.Widget.
func (vl *VirtualList) CreateRenderer() fyne.WidgetRenderer {
	vl.ExtendBaseWidget(vl)
	return &virtualListRenderer{list: vl}
}

// Resize updates the inner scroller size and re-syncs visible items for the new width/height.
func (vl *VirtualList) Resize(s fyne.Size) {
	vl.BaseWidget.Resize(s)
	if vl.scroller != nil && vl.scroller.Size() != s {
		vl.scroller.Resize(s)
		vl.syncVisible(false)
	}
}

// Refresh refreshes metrics and visible items in place.
func (vl *VirtualList) Refresh() {
	if vl == nil {
		return
	}
	vl.recycled = false
	vl.metricsValid = false
	vl.BaseWidget.Refresh()
}

type virtualListRenderer struct {
	list *VirtualList
}

func (r *virtualListRenderer) Destroy() {
	r.list.RecycleAll()
}

func (r *virtualListRenderer) Layout(size fyne.Size) {
	r.list.scroller.Move(fyne.NewPos(0, 0))
	r.list.scroller.Resize(size)
	r.list.syncVisible(false)
}

func (r *virtualListRenderer) MinSize() fyne.Size {
	minW := r.list.MinWidth
	if minW <= 0 {
		minW = defaultPanelMinWidth
	}
	return fyne.NewSize(minW, r.list.defaultItemHeight())
}

func (r *virtualListRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.list.scroller}
}

func (r *virtualListRenderer) Refresh() {
	r.list.recycled = false
	r.list.syncVisible(true)
	r.list.scroller.Refresh()
}

type virtualListLayout struct {
	list *VirtualList
}

func (l *virtualListLayout) Layout(_ []fyne.CanvasObject, size fyne.Size) {
	if l.list == nil || l.list.syncing {
		return
	}
	if size.Width > 0 && math.Abs(float64(size.Width-l.list.metricsWidth)) > 0.5 {
		l.list.metricsValid = false
	}
	l.list.syncVisible(false)
}

func (l *virtualListLayout) MinSize(_ []fyne.CanvasObject) fyne.Size {
	if l.list == nil {
		return fyne.Size{}
	}
	w := l.list.effectiveWidth()
	l.list.ensureMetrics(w)
	minW := l.list.MinWidth
	if minW <= 0 {
		minW = defaultPanelMinWidth
	}
	return fyne.NewSize(minW, l.list.totalHeight)
}
