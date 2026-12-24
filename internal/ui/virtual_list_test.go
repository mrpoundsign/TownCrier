package ui

import (
	"fmt"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func TestVirtualListPoolingVariableHeightsFlushAndRecycle(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("VirtualList")
	defer w.Close()

	type rowData struct {
		label string
		h     float32
		flush bool
	}
	rows := make([]rowData, 200)
	for i := range rows {
		h := float32(36)
		if i%5 == 0 {
			h = 72
		}
		rows[i] = rowData{
			label: fmt.Sprintf("row-%03d", i),
			h:     h,
			flush: i%4 == 2,
		}
	}

	created := 0
	recycled := 0
	vl := NewVirtualList(
		func() int { return len(rows) },
		func() fyne.CanvasObject {
			created++
			return widget.NewLabel("")
		},
		func(id int, obj fyne.CanvasObject) {
			obj.(*widget.Label).SetText(rows[id].label)
		},
	)
	vl.BottomPad = 0
	vl.ItemMetrics = func(id int, _ float32) (float32, bool) {
		return rows[id].h, rows[id].flush
	}
	vl.OnRecycle = func(fyne.CanvasObject) {
		recycled++
	}

	w.SetContent(vl)
	w.Resize(fyne.NewSize(600, 300))

	if vl.VisibleCount() == 0 || vl.VisibleCount() >= 25 {
		t.Fatalf("expected virtualized subset mounted for 300px viewport, got visible=%d", vl.VisibleCount())
	}
	if created > 25 {
		t.Fatalf("expected pooled creation <= 25 for 200 rows, got created=%d", created)
	}

	// Verify flushWithPrev omits theme.Padding() while non-flush includes it.
	pad := theme.Padding()
	if got := vl.ItemY(1) - (vl.ItemY(0) + rows[0].h); got != pad {
		t.Fatalf("expected non-flush gap=%v between row 0 and 1, got %v", pad, got)
	}
	if got := vl.ItemY(2) - (vl.ItemY(1) + rows[1].h); got != 0 {
		t.Fatalf("expected flush gap=0 between row 1 and 2, got %v", got)
	}

	// Scroll to bottom -> old rows recycle and pool is reused without creating 200 widgets.
	vl.ScrollToBottom()
	if recycled == 0 {
		t.Fatal("expected OnRecycle to fire when scrolling past initial rows")
	}
	if created > 30 {
		t.Fatalf("expected pool reuse to cap created widgets <= 30, got %d", created)
	}
	if vl.VisibleObject(0) != nil {
		t.Fatal("expected row 0 to be off-screen after ScrollToBottom")
	}
	lastObj := vl.VisibleObject(len(rows) - 1)
	if lastObj == nil {
		t.Fatal("expected last row to be visible after ScrollToBottom")
	}
	if got := lastObj.(*widget.Label).Text; got != "row-199" {
		t.Fatalf("expected last row text 'row-199', got %q", got)
	}

	// Targeted RefreshItem updates visible item in place.
	rows[len(rows)-1].label = "row-199-updated"
	vl.RefreshItem(len(rows) - 1)
	if got := lastObj.(*widget.Label).Text; got != "row-199-updated" {
		t.Fatalf("expected RefreshItem to update label in place, got %q", got)
	}

	// RecycleAll recycles all mounted widgets cleanly.
	prevRecycled := recycled
	vl.RecycleAll()
	if vl.VisibleCount() != 0 || recycled <= prevRecycled {
		t.Fatalf("expected RecycleAll to clear visible rows and invoke OnRecycle (vis=%d, recycled=%d->%d)",
			vl.VisibleCount(), prevRecycled, recycled)
	}
}

func TestVirtualListRefreshDataAfterFiltering(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("Filtered list")
	defer w.Close()

	rows := make([]string, 80)
	for i := range rows {
		rows[i] = fmt.Sprintf("row-%d", i)
	}
	vl := NewVirtualList(
		func() int { return len(rows) },
		func() fyne.CanvasObject { return widget.NewLabel("") },
		func(id int, obj fyne.CanvasObject) { obj.(*widget.Label).SetText(rows[id]) },
	)
	w.SetContent(vl)
	w.Resize(fyne.NewSize(400, 200))
	vl.ScrollToBottom()
	if vl.ScrollOffset().Y <= 0 || vl.VisibleObject(len(rows)-1) == nil {
		t.Fatal("expected the initial list to be scrolled to its last row")
	}

	rows = []string{"filtered result"}
	vl.RefreshData()
	if offset := vl.ScrollOffset().Y; offset != 0 {
		t.Errorf("scroll offset after content shrank = %v, want 0", offset)
	}
	if n := vl.VisibleCount(); n != 1 {
		t.Fatalf("mounted rows after filtering = %d, want 1", n)
	}
	row, ok := vl.VisibleObject(0).(*widget.Label)
	if !ok || row.Text != rows[0] {
		t.Fatalf("first row after filtering = %v, want label %q", row, rows[0])
	}

	rows = nil
	vl.RefreshData()
	if vl.VisibleCount() != 0 || vl.VisibleObject(0) != nil {
		t.Fatal("clearing the results should unmount all rows")
	}

	rows = []string{"new result"}
	vl.RefreshData()
	row, ok = vl.VisibleObject(0).(*widget.Label)
	if !ok || row.Text != rows[0] {
		t.Fatalf("first row after repopulating = %v, want label %q", row, rows[0])
	}
}
