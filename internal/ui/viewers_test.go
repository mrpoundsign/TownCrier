package ui

import (
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestViewersTabViewBuild(t *testing.T) {
	appObj := test.NewApp()
	t.Cleanup(appObj.Quit)
	win := appObj.NewWindow("Test")
	t.Cleanup(win.Close)
	cfg := config.DefaultConfig()
	cfg.Viewers["twitch:chatter1"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "chatter1",
		Voice:    "af_sarah",
		Speed:    1.2,
		Nickname: "SarahFan",
	}

	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = session.Close() })

	view := NewViewersTabView(win, session)
	content := view.Build()
	if content == nil {
		t.Fatal("expected non-nil content from ViewersTabView.Build")
	}

	if view.VisibleCount() != 1 || view.viewerList == nil || view.viewerList.Length() != 1 {
		t.Errorf("expected 1 row in virtualized viewerList, got visible=%d listLen=%d", view.VisibleCount(), view.viewerList.Length())
	}
	if view.statTotalVal == nil || view.statTotalVal.Text != "1" {
		t.Errorf("expected statTotalVal=1, got %v", view.statTotalVal)
	}

	// Search filtering updates virtualized list count without destroying widgets
	view.searchEntry.SetText("nonexistent")
	if view.VisibleCount() != 0 || !view.emptyState.Visible() {
		t.Errorf("expected 0 visible rows and emptyState visible for unmatched query, got %d", view.VisibleCount())
	}
	view.searchEntry.SetText("chatter1")
	if view.VisibleCount() != 1 || view.emptyState.Visible() {
		t.Errorf("expected 1 visible row for matched query, got %d", view.VisibleCount())
	}

	// Delete updates config, list, and live KPI stat tile
	view.deleteViewer("twitch:chatter1")
	if len(session.Config().Viewers) != 0 {
		t.Errorf("expected 0 viewers after delete, got %d", len(session.Config().Viewers))
	}
	if view.VisibleCount() != 0 || view.statTotalVal.Text != "0" {
		t.Errorf("expected 0 visible rows and statTotalVal=0 after delete, got visible=%d stat=%q", view.VisibleCount(), view.statTotalVal.Text)
	}
}

func TestViewersMultiPlatformFormattingAndSearch(t *testing.T) {
	vc := config.ViewerConfig{
		Platform: "twitch",
		UserID:   "mrpoundsign",
		Accounts: []config.ViewerAccount{
			{Platform: "twitch", UserID: "mrpoundsign"},
			{Platform: "youtube", UserID: "@MrPoundSignYT"},
		},
		Voice:    "am_adam",
		Speed:    1.1,
		Nickname: "Pound",
	}

	title := formatViewerAccountsTitle(vc)
	expected := `[TWITCH] mrpoundsign  •  [YOUTUBE] @MrPoundSignYT (Spoken as: "Pound")`
	if title != expected {
		t.Errorf("formatViewerAccountsTitle = %q, want %q", title, expected)
	}

	if !viewerMatchesQuery("twitch:mrpoundsign", vc, "mrpoundsignyt") {
		t.Error("expected viewerMatchesQuery to match linked YouTube handle")
	}
	if !viewerMatchesQuery("twitch:mrpoundsign", vc, "youtube") {
		t.Error("expected viewerMatchesQuery to match linked YouTube platform")
	}
}
