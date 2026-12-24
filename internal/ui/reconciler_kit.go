package ui

import (
	"slices"

	"fyne.io/fyne/v2"
)

// KeyedItem binds a stable key to an arbitrary model payload for incremental container reconciliation.
type KeyedItem[K comparable, T any] struct {
	Key  K
	Data T
}

// KeyedContainer reconciles a slice of keyed items against an existing *fyne.Container,
// reusing mounted CanvasObjects by key and mutating them in-place via updateFn instead of
// tearing down and re-allocating widgets on every refresh. Container.Objects is only
// replaced and refreshed when the ordered key set actually changes.
//
// Intended for small heterogeneous dynamic sections (e.g. badge strips, linked accounts,
// dynamic plugin extra paths). For homogeneous/unbounded lists, prefer widget.List or widget.Table.
type KeyedContainer[K comparable, T any] struct {
	container *fyne.Container
	createFn  func(key K, data T) fyne.CanvasObject
	updateFn  func(obj fyne.CanvasObject, key K, data T)
	disposeFn func(obj fyne.CanvasObject, key K)

	mounted map[K]fyne.CanvasObject
	order   []K
}

// NewKeyedContainer constructs a KeyedContainer over target.
func NewKeyedContainer[K comparable, T any](
	target *fyne.Container,
	createFn func(key K, data T) fyne.CanvasObject,
	updateFn func(obj fyne.CanvasObject, key K, data T),
) *KeyedContainer[K, T] {
	return &KeyedContainer[K, T]{
		container: target,
		createFn:  createFn,
		updateFn:  updateFn,
		mounted:   make(map[K]fyne.CanvasObject),
	}
}

// SetDisposeFunc registers an optional cleanup hook invoked when a keyed child is removed.
func (kc *KeyedContainer[K, T]) SetDisposeFunc(fn func(obj fyne.CanvasObject, key K)) {
	if kc == nil {
		return
	}
	kc.disposeFn = fn
}

// Container returns the underlying Fyne container.
func (kc *KeyedContainer[K, T]) Container() *fyne.Container {
	if kc == nil {
		return nil
	}
	return kc.container
}

// Reconcile synchronizes the container to match items in order, reusing existing objects by Key.
// Returns true if the structural object slice changed (additions, removals, or reorders).
func (kc *KeyedContainer[K, T]) Reconcile(items []KeyedItem[K, T]) bool {
	if kc == nil || kc.container == nil {
		return false
	}

	nextKeys := make([]K, 0, len(items))
	seen := make(map[K]struct{}, len(items))
	nextObjs := make([]fyne.CanvasObject, 0, len(items))

	for _, item := range items {
		if _, dup := seen[item.Key]; dup {
			continue
		}
		seen[item.Key] = struct{}{}

		obj, exists := kc.mounted[item.Key]
		if !exists {
			if kc.createFn != nil {
				obj = kc.createFn(item.Key, item.Data)
			}
			if obj != nil {
				kc.mounted[item.Key] = obj
			}
		} else if kc.updateFn != nil && obj != nil {
			kc.updateFn(obj, item.Key, item.Data)
		}
		if obj != nil {
			nextKeys = append(nextKeys, item.Key)
			nextObjs = append(nextObjs, obj)
		}
	}

	// Prune keys no longer present in deterministic previous-order sequence.
	for _, k := range kc.order {
		if _, keep := seen[k]; !keep {
			if obj, ok := kc.mounted[k]; ok {
				if kc.disposeFn != nil && obj != nil {
					kc.disposeFn(obj, k)
				}
				delete(kc.mounted, k)
			}
		}
	}
	for k, obj := range kc.mounted {
		if _, keep := seen[k]; !keep {
			if kc.disposeFn != nil && obj != nil {
				kc.disposeFn(obj, k)
			}
			delete(kc.mounted, k)
		}
	}

	structuralChange := !slices.Equal(kc.order, nextKeys) || len(kc.container.Objects) != len(nextObjs)
	kc.order = nextKeys
	if structuralChange {
		kc.container.Objects = nextObjs
		kc.container.Refresh()
	}
	return structuralChange
}

// Len returns the number of currently mounted keyed children.
func (kc *KeyedContainer[K, T]) Len() int {
	if kc == nil {
		return 0
	}
	return len(kc.order)
}

// Dispose clears all mounted children and invokes disposeFn for each.
func (kc *KeyedContainer[K, T]) Dispose() {
	if kc == nil {
		return
	}
	if kc.disposeFn != nil {
		for _, k := range kc.order {
			if obj := kc.mounted[k]; obj != nil {
				kc.disposeFn(obj, k)
			}
		}
	}
	clear(kc.mounted)
	kc.order = nil
	if kc.container != nil && len(kc.container.Objects) > 0 {
		kc.container.Objects = nil
		kc.container.Refresh()
	}
}
