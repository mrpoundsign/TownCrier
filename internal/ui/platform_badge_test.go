package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
)

func TestPlatformConnectionBadgeInit(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	badge := newPlatformConnectionBadge("Twitch", resPlatformTwitch, "gray", "Twitch: Inactive", nil, nil)
	if badge == nil {
		t.Fatal("expected non-nil platformConnectionBadge")
	}

	if badge.StatusDot() != "gray" {
		t.Errorf("expected initial status dot 'gray', got %q", badge.StatusDot())
	}
	if badge.Tooltip() != "Twitch: Inactive" {
		t.Errorf("expected initial tooltip 'Twitch: Inactive', got %q", badge.Tooltip())
	}
	if badge.Cursor() != desktop.DefaultCursor {
		t.Errorf("expected default cursor without onTap, got %v", badge.Cursor())
	}
}

func TestPlatformConnectionBadgeSetStatus(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	badge := newPlatformConnectionBadge("YouTube", resPlatformYouTube, "gray", "YouTube: Inactive", nil, nil)
	badge.SetStatus("green", "YouTube: Connected (#stream)")

	if badge.StatusDot() != "green" {
		t.Errorf("expected status dot 'green', got %q", badge.StatusDot())
	}
	if badge.Tooltip() != "YouTube: Connected (#stream)" {
		t.Errorf("expected tooltip 'YouTube: Connected (#stream)', got %q", badge.Tooltip())
	}
}

func TestPlatformConnectionBadgeHover(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	var hoveredTip string
	var isHovered bool
	onHover := func(obj fyne.CanvasObject, tip string, h bool) {
		hoveredTip = tip
		isHovered = h
	}

	badge := newPlatformConnectionBadge("TikTok", resPlatformTikTok, "yellow", "TikTok: Waiting...", onHover, nil)

	// Simulate MouseIn
	badge.MouseIn(&desktop.MouseEvent{})
	if !isHovered || hoveredTip != "TikTok: Waiting..." {
		t.Errorf("expected hover true with tip 'TikTok: Waiting...', got hovered=%v tip=%q", isHovered, hoveredTip)
	}

	// MouseMoved does nothing
	badge.MouseMoved(&desktop.MouseEvent{})

	// Simulate MouseOut
	badge.MouseOut()
	if isHovered || hoveredTip != "" {
		t.Errorf("expected hover false with empty tip, got hovered=%v tip=%q", isHovered, hoveredTip)
	}
}

func TestPlatformConnectionBadgeTap(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	tapped := false
	badge := newPlatformConnectionBadge("Kick", resPlatformKick, "green", "Kick: Connected", nil, func() {
		tapped = true
	})

	if badge.Cursor() != desktop.PointerCursor {
		t.Errorf("expected pointer cursor with onTap assigned, got %v", badge.Cursor())
	}

	badge.Tapped(&fyne.PointEvent{})
	if !tapped {
		t.Error("expected onTap callback to be invoked on tap")
	}
}

func TestPlatformConnectionBadgeStreamCount(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()

	badge := newPlatformConnectionBadge("YouTube", resPlatformYouTube, "gray", "YouTube: Inactive", nil, nil)

	badge.SetStatusWithCount("green", "YouTube: Live (@dual)", 2)
	if badge.StreamCount() != 2 {
		t.Errorf("expected stream count 2, got %d", badge.StreamCount())
	}
	if !badge.countBadge.Visible() || badge.dotImage.Visible() {
		t.Errorf("expected numbered green circle visible and plain dot hidden for count=2")
	}
	if badge.countText.Text != "2" {
		t.Errorf("expected count text '2', got %q", badge.countText.Text)
	}

	badge.SetStatusWithCount("green", "YouTube: Live (@dual)", 1)
	if badge.StreamCount() != 1 {
		t.Errorf("expected stream count 1, got %d", badge.StreamCount())
	}
	if badge.countBadge.Visible() || !badge.dotImage.Visible() {
		t.Errorf("expected plain green dot visible and numbered circle hidden for count=1")
	}
}

func TestFormatYouTubeStreamsTooltipAndEntryIconTip(t *testing.T) {
	tip := formatYouTubeStreamsTooltip("YouTube: Live (@dual)", []youtube.StreamInfo{
		{VideoID: "VID_H", Title: "Main 16:9", Orientation: youtube.OrientationHorizontal},
		{VideoID: "VID_V", Title: "Vertical Shorts", Orientation: youtube.OrientationVertical},
	})
	if !strings.Contains(tip, "Horizontal: Main 16:9") || !strings.Contains(tip, "Vertical: Vertical Shorts") {
		t.Errorf("unexpected multi-stream tooltip: %q", tip)
	}

	_, entryTip := entryPlatformIconAndTip(eventlog.Entry{
		Platform:          "youtube",
		StreamID:          "VID_V",
		StreamTitle:       "Vertical Shorts",
		StreamOrientation: "vertical",
	})
	if entryTip != "Service: YouTube (Vertical)\nStream: Vertical Shorts (VID_V)" {
		t.Errorf("unexpected entry platform tooltip: %q", entryTip)
	}
}
