package ui

import (
	"slices"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func TestObsidianKitWidgetsRenderAndMutate(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	appObj.Settings().SetTheme(NewObsidianTheme())

	w := appObj.NewWindow("KitTest")
	defer w.Close()

	gap := NewGap(12, 8)
	if got := gap.MinSize(); got.Width != 12 || got.Height != 8 {
		t.Fatalf("Gap MinSize = %v, want 12x8", got)
	}

	hDiv := NewDivider(4)
	if got := hDiv.MinSize(); got.Height != 9 {
		t.Fatalf("horizontal Divider MinSize.Height = %v, want 9", got.Height)
	}
	vDiv := NewVerticalDivider(3)
	if got := vDiv.MinSize(); got.Width != 7 {
		t.Fatalf("vertical Divider MinSize.Width = %v, want 7", got.Width)
	}

	pill := NewStatusPill("Idle", badgeSlate)
	pill.SetShowDot(true)
	pill.SetState("Speaking", badgeEmerald)
	if pill.Text() != "Speaking" || pill.Tone() != badgeEmerald {
		t.Fatalf("unexpected StatusPill state: %q %v", pill.Text(), pill.Tone())
	}

	hdr := NewSectionHeader("Audio Routing")
	hdr.SetTitle("Audio Output")
	if hdr.Title() != "Audio Output" {
		t.Fatalf("SectionHeader title = %q, want Audio Output", hdr.Title())
	}

	kv := NewKeyValueRow(140, "Device", "Default")
	kv.SetValue("VB-Cable Input")
	kv.SetTrailing(NewStatusPill("Ready", badgeEmerald))

	var tapped bool
	row := NewActionRow("ViewerOne", "Bella • 1.05x", widget.NewButton("Edit", func() {}))
	row.SetAccent(true, badgeSky)
	row.SetLeadingIcon(resPlatformTwitch)
	row.SetBadge("Allowed", badgeEmerald)
	row.SetOnTapped(func() { tapped = true })
	row.Tapped(&fyne.PointEvent{})
	if !tapped {
		t.Fatal("expected ActionRow tap callback to fire")
	}

	var emptyActionFired bool
	empty := NewEmptyState(theme.InfoIcon(), "No Overrides", "Add a viewer override to customize voices.")
	empty.SetAction("Add Override", func() { emptyActionFired = true })

	body := widget.NewLabel("Collapsible body")
	var expandedState bool
	coll := NewCollapsibleSection("Advanced Options", "2 items", body, false)
	coll.SetOnChanged(func(exp bool) { expandedState = exp })
	if coll.Expanded() {
		t.Fatal("expected CollapsibleSection initially collapsed")
	}
	coll.SetExpanded(true)
	if !coll.Expanded() || !expandedState {
		t.Fatal("expected CollapsibleSection to expand and notify callback")
	}

	var query string
	search := NewSearchBar("Filter...", func(s string) { query = s })
	search.SetCountText("Showing 5 of 10")
	search.SetText("bella")
	if query != "bella" || search.Text() != "bella" {
		t.Fatalf("SearchBar query = %q/%q, want bella", query, search.Text())
	}

	entry := widget.NewEntry()
	field := NewValidatedField("Channel Name", entry, "Lowercase Twitch login")
	field.SetError("Channel name is required")
	if !field.HasError() {
		t.Fatal("expected ValidatedField.HasError() == true")
	}
	field.ClearError()
	if field.HasError() {
		t.Fatal("expected ValidatedField.HasError() == false after ClearError")
	}

	// Mount all kit primitives in a real headless window canvas and capture a frame to
	// exercise every CreateRenderer / MinSize / Layout / Refresh code path cleanly.
	content := container.NewVBox(
		hdr,
		hDiv,
		container.NewHBox(pill, gap, vDiv, NewPaddedDivider(4, 2)),
		kv,
		row,
		empty,
		coll,
		search,
		field,
	)
	w.SetContent(content)
	w.Resize(fyne.NewSize(720, 640))
	if img := w.Canvas().Capture(); img == nil {
		t.Fatal("expected non-nil canvas capture for kit widgets")
	}
	_ = emptyActionFired
}

func TestKeyedContainerReusesWidgetsInPlace(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	box := container.NewVBox()
	created := 0
	updated := 0
	disposed := 0

	kc := NewKeyedContainer[string, string](
		box,
		func(_ string, text string) fyne.CanvasObject {
			created++
			return widget.NewLabel(text)
		},
		func(obj fyne.CanvasObject, _ string, text string) {
			updated++
			obj.(*widget.Label).SetText(text)
		},
	)
	kc.SetDisposeFunc(func(_ fyne.CanvasObject, _ string) {
		disposed++
	})

	changed := kc.Reconcile([]KeyedItem[string, string]{
		{Key: "a", Data: "Alpha"},
		{Key: "b", Data: "Beta"},
	})
	if !changed || created != 2 || updated != 0 || kc.Len() != 2 {
		t.Fatalf("initial reconcile unexpected: changed=%v created=%d updated=%d len=%d", changed, created, updated, kc.Len())
	}
	origA := box.Objects[0]
	origB := box.Objects[1]

	// In-place data update with identical key order must NOT change container structure or recreate widgets.
	changed = kc.Reconcile([]KeyedItem[string, string]{
		{Key: "a", Data: "Alpha 2"},
		{Key: "b", Data: "Beta 2"},
	})
	if changed || created != 2 || updated != 2 {
		t.Fatalf("in-place reconcile unexpected: changed=%v created=%d updated=%d", changed, created, updated)
	}
	if box.Objects[0] != origA || box.Objects[1] != origB {
		t.Fatal("expected widget identity to be preserved across in-place reconcile")
	}
	if origA.(*widget.Label).Text != "Alpha 2" {
		t.Fatalf("expected updated label text 'Alpha 2', got %q", origA.(*widget.Label).Text)
	}

	// Reordering + removing "b" + adding "c" reuses "a" and disposes "b".
	changed = kc.Reconcile([]KeyedItem[string, string]{
		{Key: "c", Data: "Gamma"},
		{Key: "a", Data: "Alpha 3"},
	})
	if !changed || created != 3 || disposed != 1 || kc.Len() != 2 {
		t.Fatalf("reorder reconcile unexpected: changed=%v created=%d disposed=%d len=%d", changed, created, disposed, kc.Len())
	}
	if box.Objects[1] != origA {
		t.Fatal("expected key 'a' widget instance to survive reorder")
	}

	kc.Dispose()
	if disposed != 3 || kc.Len() != 0 || len(box.Objects) != 0 {
		t.Fatalf("expected clean Dispose, got disposed=%d len=%d objs=%d", disposed, kc.Len(), len(box.Objects))
	}
}

func TestKeyedContainerReordersAndDisposesInDisplayOrder(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()

	box := container.NewVBox()
	kc := NewKeyedContainer(box, func(_ string, text string) fyne.CanvasObject {
		return widget.NewLabel(text)
	}, nil)
	var disposed []string
	kc.SetDisposeFunc(func(_ fyne.CanvasObject, key string) {
		disposed = append(disposed, key)
	})

	first := KeyedItem[string, string]{Key: "first", Data: "First"}
	second := KeyedItem[string, string]{Key: "second", Data: "Second"}
	last := KeyedItem[string, string]{Key: "last", Data: "Last"}
	if !kc.Reconcile([]KeyedItem[string, string]{first, second, last}) || len(box.Objects) != 3 {
		t.Fatal("expected three objects after the initial reconcile")
	}
	firstObj, secondObj, lastObj := box.Objects[0], box.Objects[1], box.Objects[2]

	if !kc.Reconcile([]KeyedItem[string, string]{last, first, second}) {
		t.Fatal("a reorder with the same keys should report a structural change")
	}
	if len(box.Objects) != 3 || box.Objects[0] != lastObj || box.Objects[1] != firstObj || box.Objects[2] != secondObj {
		t.Fatal("existing widgets should appear in the new order")
	}
	if len(disposed) != 0 {
		t.Fatalf("reordering disposed live widgets: %v", disposed)
	}

	kc.Dispose()
	kc.Dispose()
	if want := []string{"last", "first", "second"}; !slices.Equal(disposed, want) {
		t.Errorf("disposed widgets = %v, want %v", disposed, want)
	}
	if kc.Len() != 0 || len(box.Objects) != 0 {
		t.Error("disposing the keyed container should clear its children")
	}
}
