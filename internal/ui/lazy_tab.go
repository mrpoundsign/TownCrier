package ui

import (
	"slices"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
)

// TabController is the lifecycle contract implemented by every top-level MainWindow tab
// and every lazy Settings sub-section. All methods run exclusively on the Fyne UI thread.
type TabController interface {
	// Build constructs and returns the tab's root CanvasObject. Called at most once on first visit.
	Build() fyne.CanvasObject
	// OnShow is invoked whenever the tab becomes visible (selected while the window is visible).
	OnShow()
	// OnHide is invoked whenever the tab stops being visible (switched away or hidden to tray).
	OnHide()
	// OnEvent delivers a UIBus event to the controller.
	OnEvent(ev UIEvent)
	// Dispose releases resources, subscriptions, and timers owned by the tab.
	Dispose()
}

// FuncTabController adapts lightweight views or callbacks into a TabController.
type FuncTabController struct {
	BuildFn   func() fyne.CanvasObject
	OnShowFn  func()
	OnHideFn  func()
	OnEventFn func(UIEvent)
	DisposeFn func()
}

func (f *FuncTabController) Build() fyne.CanvasObject {
	if f == nil || f.BuildFn == nil {
		return container.NewStack()
	}
	return f.BuildFn()
}

func (f *FuncTabController) OnShow() {
	if f != nil && f.OnShowFn != nil {
		f.OnShowFn()
	}
}

func (f *FuncTabController) OnHide() {
	if f != nil && f.OnHideFn != nil {
		f.OnHideFn()
	}
}

func (f *FuncTabController) OnEvent(ev UIEvent) {
	if f != nil && f.OnEventFn != nil {
		f.OnEventFn(ev)
	}
}

func (f *FuncTabController) Dispose() {
	if f != nil && f.DisposeFn != nil {
		f.DisposeFn()
	}
}

// LazyTabSlot wraps a TabController with lazy first-visit construction and strict
// OnShow / OnHide visibility tracking. All methods must be called on the UI thread.
type LazyTabSlot struct {
	id         string
	ctrl       TabController
	wrap       func(fyne.CanvasObject) fyne.CanvasObject
	built      bool
	visible    bool
	dirty      bool
	disposed   bool
	rootObject fyne.CanvasObject
}

// NewLazyTabSlot creates a LazyTabSlot for id and ctrl with an optional root wrapper
// (such as newWidthClampContainer).
func NewLazyTabSlot(id string, ctrl TabController, wrap func(fyne.CanvasObject) fyne.CanvasObject) *LazyTabSlot {
	return &LazyTabSlot{
		id:   id,
		ctrl: ctrl,
		wrap: wrap,
	}
}

// ID returns the slot's stable identifier.
func (s *LazyTabSlot) ID() string {
	if s == nil {
		return ""
	}
	return s.id
}

// Controller returns the underlying TabController.
func (s *LazyTabSlot) Controller() TabController {
	if s == nil {
		return nil
	}
	return s.ctrl
}

// IsBuilt reports whether Build() has already been executed for this slot.
func (s *LazyTabSlot) IsBuilt() bool {
	return s != nil && s.built
}

// IsVisible reports whether the slot is currently visible (OnShow active).
func (s *LazyTabSlot) IsVisible() bool {
	return s != nil && s.visible
}

// IsDirty reports whether events arrived while the slot was hidden or unbuilt.
func (s *LazyTabSlot) IsDirty() bool {
	return s != nil && s.dirty
}

// Root returns the built CanvasObject, or nil if not built yet.
func (s *LazyTabSlot) Root() fyne.CanvasObject {
	if s == nil {
		return nil
	}
	return s.rootObject
}

// EnsureBuilt constructs the slot's CanvasObject on first call and returns it (plus true if newly built).
func (s *LazyTabSlot) EnsureBuilt() (fyne.CanvasObject, bool) {
	if s == nil || s.disposed {
		return nil, false
	}
	if s.built {
		return s.rootObject, false
	}
	var obj fyne.CanvasObject
	if s.ctrl != nil {
		obj = s.ctrl.Build()
	}
	if obj != nil && s.wrap != nil {
		obj = s.wrap(obj)
	}
	s.rootObject = obj
	s.built = true
	return s.rootObject, true
}

// Show ensures the slot is built, reveals its CanvasObject, and invokes OnShow() on transition.
func (s *LazyTabSlot) Show() (builtNow bool) {
	if s == nil || s.disposed {
		return false
	}
	obj, justBuilt := s.EnsureBuilt()
	if obj != nil {
		obj.Show()
	}
	if !s.visible {
		s.visible = true
		s.dirty = false
		if s.ctrl != nil {
			s.ctrl.OnShow()
		}
	}
	return justBuilt
}

// Hide conceals the slot's CanvasObject and invokes OnHide() if currently visible.
func (s *LazyTabSlot) Hide() {
	if s == nil || s.disposed {
		return
	}
	if s.rootObject != nil {
		s.rootObject.Hide()
	}
	if s.visible {
		s.visible = false
		if s.ctrl != nil {
			s.ctrl.OnHide()
		}
	}
}

// DispatchEvent forwards ev to the controller and marks the slot dirty if not currently visible.
func (s *LazyTabSlot) DispatchEvent(ev UIEvent) {
	if s == nil || s.disposed || ev == nil {
		return
	}
	if !s.visible {
		s.dirty = true
	}
	if s.ctrl != nil {
		s.ctrl.OnEvent(ev)
	}
}

// Dispose hides the slot if visible and calls Controller.Dispose() at most once.
func (s *LazyTabSlot) Dispose() {
	if s == nil || s.disposed {
		return
	}
	s.Hide()
	s.disposed = true
	if s.ctrl != nil {
		s.ctrl.Dispose()
	}
}

// TabDeck manages a set of LazyTabSlots inside a single Stack container without tearing down
// container.Objects on tab switches. Only visited tabs are built, and window hide/show
// transitions (such as minimizing to the system tray) automatically pause/resume the active tab.
// All methods must be called on the UI thread.
type TabDeck struct {
	stack         *fyne.Container
	slots         map[string]*LazyTabSlot
	order         []string
	activeID      string
	windowVisible bool
	disposed      bool
}

// NewTabDeck creates an empty TabDeck initialized with windowVisible=true.
func NewTabDeck() *TabDeck {
	return &TabDeck{
		stack:         container.NewStack(),
		slots:         make(map[string]*LazyTabSlot),
		windowVisible: true,
	}
}

// Container returns the Fyne Stack container hosting mounted tab CanvasObjects.
func (d *TabDeck) Container() *fyne.Container {
	if d == nil {
		return nil
	}
	return d.stack
}

// Register adds a LazyTabSlot to the deck without building its UI yet.
// If a slot with the same ID already exists, it is replaced (disposing the prior slot).
func (d *TabDeck) Register(slot *LazyTabSlot) {
	if d == nil || slot == nil || slot.id == "" || d.disposed {
		return
	}
	wasActive := d.activeID == slot.id
	if prev, exists := d.slots[slot.id]; exists && prev != nil {
		if prev.rootObject != nil {
			d.stack.Remove(prev.rootObject)
		}
		prev.Dispose()
	} else {
		d.order = append(d.order, slot.id)
	}
	d.slots[slot.id] = slot
	if wasActive {
		d.activeID = ""
		d.Select(slot.id)
	}
}

// Unregister removes and disposes a slot by ID (for dynamic plugin tabs).
// If the removed slot was active, activeID is cleared.
func (d *TabDeck) Unregister(id string) {
	if d == nil || id == "" {
		return
	}
	slot, ok := d.slots[id]
	if !ok {
		return
	}
	if d.activeID == id {
		d.activeID = ""
	}
	if slot.rootObject != nil {
		d.stack.Remove(slot.rootObject)
		d.stack.Refresh()
	}
	slot.Dispose()
	delete(d.slots, id)
	for i, k := range d.order {
		if k == id {
			d.order = append(d.order[:i], d.order[i+1:]...)
			break
		}
	}
}

// Slot returns the registered LazyTabSlot for id, or nil if absent.
func (d *TabDeck) Slot(id string) *LazyTabSlot {
	if d == nil {
		return nil
	}
	return d.slots[id]
}

// ActiveID returns the currently selected tab ID (empty if none).
func (d *TabDeck) ActiveID() string {
	if d == nil {
		return ""
	}
	return d.activeID
}

// Select activates the slot with id, lazily building and adding it to the stack on first visit,
// hiding the previously active slot, and firing OnHide/OnShow lifecycle hooks.
// Returns true if the target slot was built for the first time during this call.
func (d *TabDeck) Select(id string) bool {
	if d == nil || d.disposed {
		return false
	}
	target, ok := d.slots[id]
	if !ok || target == nil {
		return false
	}

	if d.activeID != "" && d.activeID != id {
		if prev := d.slots[d.activeID]; prev != nil {
			prev.Hide()
		}
	}
	d.activeID = id

	obj, builtNow := target.EnsureBuilt()
	if builtNow && obj != nil {
		d.stack.Add(obj)
	}

	if d.windowVisible {
		target.Show()
	} else if obj != nil {
		obj.Hide()
	}

	d.stack.Refresh()
	return builtNow
}

// SetWindowVisible notifies the deck when the enclosing window is hidden to the system tray
// (visible=false) or restored (visible=true), automatically invoking OnHide / OnShow on the
// active tab so animated emotes, meters, and visual refresh loops pause while minimized.
func (d *TabDeck) SetWindowVisible(visible bool) {
	if d == nil || d.disposed || d.windowVisible == visible {
		return
	}
	d.windowVisible = visible
	active := d.slots[d.activeID]
	if active == nil {
		return
	}
	if visible {
		obj, builtNow := active.EnsureBuilt()
		if builtNow && obj != nil {
			d.stack.Add(obj)
		}
		active.Show()
		d.stack.Refresh()
	} else {
		active.Hide()
	}
}

// BroadcastEvent delivers a UIEvent to all registered slots in deterministic registration order.
func (d *TabDeck) BroadcastEvent(ev UIEvent) {
	if d == nil || d.disposed || ev == nil {
		return
	}
	for _, id := range d.order {
		if slot := d.slots[id]; slot != nil {
			slot.DispatchEvent(ev)
		}
	}
}

// Dispose hides and disposes all registered slots in reverse registration order.
func (d *TabDeck) Dispose() {
	if d == nil || d.disposed {
		return
	}
	d.disposed = true
	for _, id := range slices.Backward(d.order) {
		if slot := d.slots[id]; slot != nil {
			slot.Dispose()
		}
	}
	clear(d.slots)
	d.order = nil
	d.activeID = ""
}
