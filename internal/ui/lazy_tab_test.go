package ui

import (
	"slices"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

type recordingTabController struct {
	name      string
	log       *[]string
	buildCnt  int
	showCnt   int
	hideCnt   int
	eventCnt  int
	disposeCt int
	root      fyne.CanvasObject
}

func (c *recordingTabController) Build() fyne.CanvasObject {
	c.buildCnt++
	*c.log = append(*c.log, c.name+":build")
	c.root = widget.NewLabel(c.name)
	return c.root
}

func (c *recordingTabController) OnShow() {
	c.showCnt++
	*c.log = append(*c.log, c.name+":show")
}

func (c *recordingTabController) OnHide() {
	c.hideCnt++
	*c.log = append(*c.log, c.name+":hide")
}

func (c *recordingTabController) OnEvent(_ UIEvent) {
	c.eventCnt++
	*c.log = append(*c.log, c.name+":event")
}

func (c *recordingTabController) Dispose() {
	c.disposeCt++
	*c.log = append(*c.log, c.name+":dispose")
}

func TestTabDeckLazyMountingAndLifecycle(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	var log []string
	dash := &recordingTabController{name: "dash", log: &log}
	viewers := &recordingTabController{name: "viewers", log: &log}
	settings := &recordingTabController{name: "settings", log: &log}

	deck := NewTabDeck()
	deck.Register(NewLazyTabSlot("dash", dash, nil))
	deck.Register(NewLazyTabSlot("viewers", viewers, nil))
	deck.Register(NewLazyTabSlot("settings", settings, nil))

	// Nothing built on registration.
	if dash.buildCnt != 0 || viewers.buildCnt != 0 || settings.buildCnt != 0 {
		t.Fatalf("expected 0 eager builds, got dash=%d viewers=%d settings=%d", dash.buildCnt, viewers.buildCnt, settings.buildCnt)
	}
	if len(deck.Container().Objects) != 0 {
		t.Fatalf("expected empty stack container before first Select, got %d", len(deck.Container().Objects))
	}

	// Selecting dashboard builds ONLY dashboard.
	if !deck.Select("dash") {
		t.Fatal("expected first Select(dash) to report builtNow=true")
	}
	if dash.buildCnt != 1 || dash.showCnt != 1 {
		t.Fatalf("expected dash built=1 show=1, got %d/%d", dash.buildCnt, dash.showCnt)
	}
	if viewers.buildCnt != 0 || settings.buildCnt != 0 {
		t.Fatalf("expected unvisited tabs to stay unbuilt")
	}

	// Event broadcast marks hidden tabs dirty without building them.
	deck.BroadcastEvent(StatusTextEvent{Text: "hello"})
	if !deck.Slot("viewers").IsDirty() {
		t.Fatal("expected hidden viewers slot to be marked dirty")
	}
	if deck.Slot("dash").IsDirty() {
		t.Fatal("expected visible dash slot not to be dirty")
	}
	if viewers.buildCnt != 0 {
		t.Fatal("expected BroadcastEvent not to trigger lazy build")
	}

	// Switching to viewers hides dash, builds & shows viewers, clears dirty.
	if !deck.Select("viewers") {
		t.Fatal("expected first Select(viewers) to build viewers")
	}
	if dash.hideCnt != 1 || dash.root.Visible() {
		t.Fatalf("expected dash hidden after switching away")
	}
	if viewers.buildCnt != 1 || viewers.showCnt != 1 || !viewers.root.Visible() {
		t.Fatalf("expected viewers built & shown")
	}
	if deck.Slot("viewers").IsDirty() {
		t.Fatal("expected viewers dirty flag cleared on Show")
	}

	// Re-selecting dash does NOT rebuild it.
	if deck.Select("dash") {
		t.Fatal("expected second Select(dash) to report builtNow=false")
	}
	if dash.buildCnt != 1 || dash.showCnt != 2 || viewers.hideCnt != 1 {
		t.Fatalf("unexpected counts after re-select: dash=%d/%d viewers.hide=%d", dash.buildCnt, dash.showCnt, viewers.hideCnt)
	}

	// Tray minimize pauses active tab via OnHide; restore resumes via OnShow.
	deck.SetWindowVisible(false)
	if dash.hideCnt != 2 {
		t.Fatalf("expected tray hide to invoke OnHide, got %d", dash.hideCnt)
	}
	deck.SetWindowVisible(true)
	if dash.showCnt != 3 {
		t.Fatalf("expected tray restore to invoke OnShow, got %d", dash.showCnt)
	}

	// Dynamic unregister disposes cleanly.
	deck.Unregister("settings")
	if settings.disposeCt != 1 {
		t.Fatalf("expected Unregister to dispose settings once, got %d", settings.disposeCt)
	}

	// Dispose disposes remaining slots once and is idempotent.
	deck.Dispose()
	deck.Dispose()
	if dash.disposeCt != 1 || viewers.disposeCt != 1 {
		t.Fatalf("expected Dispose once per slot, got dash=%d viewers=%d", dash.disposeCt, viewers.disposeCt)
	}

	wantPrefix := []string{"dash:build", "dash:show", "dash:event", "viewers:event", "settings:event", "dash:hide", "viewers:build", "viewers:show"}
	if len(log) < len(wantPrefix) || !slices.Equal(log[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("unexpected lifecycle order:\ngot:  %v\nwant prefix: %v", log, wantPrefix)
	}
}

func TestTabDeckUnregisterActiveTabWhileWindowHidden(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	var log []string
	plugin := &recordingTabController{name: "plugin", log: &log}
	next := &recordingTabController{name: "next", log: &log}
	deck := NewTabDeck()
	defer deck.Dispose()
	deck.Register(NewLazyTabSlot("plugin", plugin, nil))
	deck.Register(NewLazyTabSlot("next", next, nil))

	deck.SetWindowVisible(false)
	if !deck.Select("plugin") || deck.ActiveID() != "plugin" {
		t.Fatal("selecting a tab while hidden should build and activate it")
	}
	if plugin.root == nil || plugin.root.Visible() || plugin.showCnt != 0 {
		t.Fatal("selecting a tab while hidden must not show it")
	}

	deck.Unregister("plugin")
	deck.Unregister("plugin")
	if deck.ActiveID() != "" || deck.Slot("plugin") != nil || len(deck.Container().Objects) != 0 {
		t.Fatal("unregistering the active tab should clear selection and remove its content")
	}
	deck.BroadcastEvent(StatusTextEvent{Text: "after removal"})
	deck.SetWindowVisible(true)
	if want := []string{"plugin:build", "plugin:dispose", "next:event"}; !slices.Equal(log, want) {
		t.Fatalf("lifecycle before selecting the next tab: got %v, want %v", log, want)
	}

	if !deck.Select("next") || next.showCnt != 1 || next.root == nil || !next.root.Visible() {
		t.Fatal("the remaining lazy tab should build and show after the window is restored")
	}
}
