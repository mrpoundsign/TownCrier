package ui

import (
	"image/color"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestHoverCellLabelClickable(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	tapped := false
	tooltip := "User tooltip • Click to open profile in browser: https://www.twitch.tv/coolstreamer"

	label := &hoverCellLabel{
		tooltip: tooltip,
		onTap: func() {
			tapped = true
		},
		baseStyle: fyne.TextStyle{Bold: true},
	}
	label.Text = "coolstreamer"
	label.TextStyle = label.baseStyle
	label.Truncation = fyne.TextTruncateEllipsis
	label.ExtendBaseWidget(label)

	// Verify Cursor returns PointerCursor when onTap is set
	if cur := label.Cursor(); cur != desktop.PointerCursor {
		t.Fatalf("expected desktop.PointerCursor, got %v", cur)
	}

	// Verify Tapped invokes onTap
	label.Tapped(&fyne.PointEvent{})
	if !tapped {
		t.Fatalf("expected tapped callback to be invoked")
	}

	// Verify MouseIn and MouseOut trigger hover and native text underline
	label.MouseIn(&desktop.MouseEvent{})
	if !label.hovered {
		t.Fatalf("expected hovered=true after MouseIn")
	}
	if !label.TextStyle.Underline {
		t.Fatalf("expected TextStyle.Underline=true when hovered with onTap")
	}
	if !label.TextStyle.Bold {
		t.Fatalf("expected TextStyle.Bold=true (preserved from baseStyle)")
	}

	label.MouseOut()
	if label.hovered {
		t.Fatalf("expected hovered=false after MouseOut")
	}
	if label.TextStyle.Underline {
		t.Fatalf("expected TextStyle.Underline=false after MouseOut")
	}
	if !label.TextStyle.Bold {
		t.Fatalf("expected TextStyle.Bold=true after MouseOut (restored to baseStyle)")
	}

	// Verify unbold label does not get stuck bold after hover
	unboldLabel := &hoverCellLabel{
		tooltip:   "Unbold tip",
		onTap:     func() {},
		baseStyle: fyne.TextStyle{},
	}
	unboldLabel.Text = "normaluser"
	unboldLabel.TextStyle = unboldLabel.baseStyle
	unboldLabel.Truncation = fyne.TextTruncateEllipsis
	unboldLabel.ExtendBaseWidget(unboldLabel)

	unboldLabel.MouseIn(&desktop.MouseEvent{})
	if !unboldLabel.TextStyle.Underline {
		t.Fatalf("expected unboldLabel.TextStyle.Underline=true on hover")
	}
	if unboldLabel.TextStyle.Bold {
		t.Fatalf("expected unboldLabel.TextStyle.Bold=false on hover (not forced bold)")
	}
	unboldLabel.MouseOut()
	if unboldLabel.TextStyle.Underline {
		t.Fatalf("expected unboldLabel.TextStyle.Underline=false after MouseOut")
	}
	if unboldLabel.TextStyle.Bold {
		t.Fatalf("expected unboldLabel.TextStyle.Bold=false after MouseOut (not stuck bold)")
	}

	// Non-clickable label should return DefaultCursor
	nonClickable := &hoverCellLabel{tooltip: "Plain tooltip"}
	nonClickable.Text = "plain"
	nonClickable.ExtendBaseWidget(nonClickable)
	if cur := nonClickable.Cursor(); cur != desktop.DefaultCursor {
		t.Fatalf("expected desktop.DefaultCursor for non-clickable label, got %v", cur)
	}
}

func unwrapHoverCellLabel(obj fyne.CanvasObject) *hoverCellLabel {
	for obj != nil {
		switch x := obj.(type) {
		case *hoverCellLabel:
			return x
		case *container.ThemeOverride:
			obj = x.Content
		case *fyne.Container:
			if len(x.Objects) == 0 {
				return nil
			}
			obj = x.Objects[0]
		default:
			return nil
		}
	}
	return nil
}

func TestLogsViewUserCellClickableProfile(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Test")
	defer w.Close()

	v := NewLogsView(w, nil)
	e := eventlog.Entry{
		ID:        "evt-click-1",
		CreatedAt: time.Now(),
		Platform:  "twitch",
		UserName:  "streamer_alice",
		UserID:    "12345",
		RawText:   "Hello world!",
	}

	root, cached := v.buildLogRowWithRefAndStyle(0, e, v.effectiveLogStyle(), false)
	if root == nil || cached == nil {
		t.Fatalf("buildLogRowWithRef returned nil")
	}

	// Column [2] is userCell
	userLbl := unwrapHoverCellLabel(cached.rowCols.Objects[2])
	if userLbl == nil {
		t.Fatalf("could not find hoverCellLabel in userCell (%T)", cached.rowCols.Objects[2])
	}

	if userLbl.onTap == nil {
		t.Fatalf("expected userLbl.onTap to be non-nil for twitch user")
	}
	if userLbl.Cursor() != desktop.PointerCursor {
		t.Fatalf("expected PointerCursor on twitch user cell")
	}
	if userLbl.Text != "streamer_alice" {
		t.Fatalf("expected Text='streamer_alice', got %q", userLbl.Text)
	}
	if !userLbl.TextStyle.Bold {
		t.Fatalf("expected initial userLbl.TextStyle.Bold=true")
	}

	userLbl.MouseIn(&desktop.MouseEvent{})
	if !userLbl.TextStyle.Underline {
		t.Fatalf("expected userLbl.TextStyle.Underline=true on hover")
	}
	userLbl.MouseOut()
	if userLbl.TextStyle.Underline {
		t.Fatalf("expected userLbl.TextStyle.Underline=false after MouseOut")
	}
	if !userLbl.TextStyle.Bold {
		t.Fatalf("expected userLbl.TextStyle.Bold=true restored after MouseOut")
	}
}

func TestDashboardActivityClickableProfile(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Test Dashboard")
	defer w.Close()

	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	dash := NewDashboardView(w, session)
	defer dash.Close()
	w.SetContent(dash.Build())
	dash.AddActivity(ActivityEntry{
		ID:        "act-1",
		Timestamp: time.Now(),
		Platform:  "kick",
		UserName:  "kick_streamer",
		UserID:    "k-99",
		Text:      "Hey on Kick!",
	})

	var cached *logRowSlot
	dash.logView.bus.RunUI(func() {
		cached = dash.logView.visibleRowForID("act-1")
	})
	if cached == nil || cached.rowCols == nil || len(cached.rowCols.Objects) < 3 {
		t.Fatalf("expected visible log row with at least 3 columns, got %+v", cached)
	}

	userLbl := unwrapHoverCellLabel(cached.rowCols.Objects[2])
	if userLbl == nil {
		t.Fatalf("expected user cell to unwrap to *hoverCellLabel, got %T", cached.rowCols.Objects[2])
	}
	if userLbl.onTap == nil {
		t.Fatalf("expected userLbl.onTap to be non-nil")
	}
	if userLbl.Cursor() != desktop.PointerCursor {
		t.Fatalf("expected PointerCursor for kick activity row")
	}
}

func TestLogTableLayoutSwappedChildAndScaleChange(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	scale := float32(1.0)
	const rowWidth float32 = 1000
	const rowHeight float32 = 36

	layout := &logTableLayout{
		getWidth: func() float32 { return rowWidth },
		getScale: func() float32 { return scale },
	}

	ttsOrig := container.NewCenter(container.NewHBox(widget.NewLabel("A")))
	rowCols := container.New(layout,
		widget.NewLabel("time"),
		widget.NewLabel("svc"),
		widget.NewLabel("user"),
		widget.NewLabel("msg"),
		ttsOrig,
	)
	rowCols.Resize(fyne.NewSize(rowWidth, rowHeight))

	expectedTTSPos := func(s float32) (float32, float32) {
		cols := computeLogTableColumnsWithOpts(rowWidth, s, logTableColumnOpts{serviceMode: "icon"})
		return cols.timeW + cols.serviceW + cols.userW + cols.msgW + 4*cols.gap, cols.ttsW
	}

	wantX, wantW := expectedTTSPos(1.0)
	if got := rowCols.Objects[4].Position(); got.X != wantX || got.Y != 0 {
		t.Fatalf("initial TTS column pos = %v, want (%v, 0)", got, wantX)
	}
	if got := rowCols.Objects[4].Size(); got.Width != wantW || got.Height != rowHeight {
		t.Fatalf("initial TTS column size = %v, want (%v, %v)", got, wantW, rowHeight)
	}

	// Swap Objects[4] without calling layout.Invalidate(), then Refresh().
	ttsSwapped := container.NewCenter(container.NewHBox(widget.NewLabel("B")))
	rowCols.Objects[4] = ttsSwapped
	rowCols.Refresh()

	if got := rowCols.Objects[4].Position(); got.X != wantX || got.Y != 0 {
		t.Fatalf("after swap without Invalidate, TTS column pos = %v, want (%v, 0)", got, wantX)
	}
	if got := rowCols.Objects[4].Size(); got.Width != wantW || got.Height != rowHeight {
		t.Fatalf("after swap without Invalidate, TTS column size = %v, want (%v, %v)", got, wantW, rowHeight)
	}

	// Change scale, call MinSize() first, then Layout() with the exact same outer size.
	scale = 1.25
	_ = layout.MinSize(rowCols.Objects)
	layout.Layout(rowCols.Objects, fyne.NewSize(rowWidth, rowHeight))

	wantScaledX, wantScaledW := expectedTTSPos(1.25)
	if got := rowCols.Objects[4].Position(); got.X != wantScaledX || got.Y != 0 {
		t.Fatalf("after scale change + MinSize, TTS column pos = %v, want (%v, 0)", got, wantScaledX)
	}
	if got := rowCols.Objects[4].Size(); got.Width != wantScaledW || got.Height != rowHeight {
		t.Fatalf("after scale change + MinSize, TTS column size = %v, want (%v, %v)", got, wantScaledW, rowHeight)
	}
}

func TestLogTableColumnsFitViewportAtAllScales(t *testing.T) {
	for _, totalW := range []float32{860, 1280} {
		for _, scale := range []float32{1.0, 2.0, 3.0} {
			cols := computeLogTableColumnsWithOpts(totalW, scale, logTableColumnOpts{serviceMode: "icon"})
			ttsEnd := cols.timeW + cols.serviceW + cols.userW + cols.msgW + cols.ttsW + 4*cols.gap
			if ttsEnd+cols.rightPad > totalW+0.05 {
				t.Errorf("totalW=%v scale=%v: horizontal overflow ttsEnd+pad=%v > %v (cols=%+v)", totalW, scale, ttsEnd+cols.rightPad, totalW, cols)
			}
			if cols.msgW < 160 {
				t.Errorf("totalW=%v scale=%v: msgW=%v < 160", totalW, scale, cols.msgW)
			}
			if cols.userW > totalW*0.32 {
				t.Errorf("totalW=%v scale=%v: userW=%v exceeds 32%% of viewport", totalW, scale, cols.userW)
			}
			if cols.ttsW <= 0 || ttsEnd > totalW {
				t.Errorf("totalW=%v scale=%v: TTS column off-screen (ttsW=%v, ttsEnd=%v)", totalW, scale, cols.ttsW, ttsEnd)
			}
		}
	}
}

func TestUserBadgeCellLayoutScaling(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	for _, scale := range []float32{1.0, 2.0, 3.0} {
		lbl := &hoverCellLabel{baseStyle: fyne.TextStyle{Bold: true}}
		lbl.Text = "VeryLongStreamerHandleName"
		lbl.TextStyle = lbl.baseStyle
		lbl.Truncation = fyne.TextTruncateEllipsis
		lbl.ExtendBaseWidget(lbl)

		badge := canvasNewTestBadge(16 * scale)
		cellLayout := &userBadgeCellLayout{scale: scale}
		box := container.New(cellLayout, container.NewThemeOverride(lbl, NewScaledChatTheme(scale)), badge)

		minSz := box.MinSize()
		if minSz.Width > 120*scale+0.5 {
			t.Errorf("scale=%v: MinSize.Width=%v exceeds 120*scale", scale, minSz.Width)
		}

		cellW := float32(180)
		if scale == 1.0 {
			cellW = 240
		}
		box.Resize(fyne.NewSize(cellW, 60*scale))

		badgePos := badge.Position()
		badgeSz := badge.Size()
		if badgePos.X < 0 || badgePos.X+badgeSz.Width > cellW+0.5 {
			t.Errorf("scale=%v: badge overflows cell width %v (pos.X=%v, w=%v)", scale, cellW, badgePos.X, badgeSz.Width)
		}
		if badgePos.Y < 0 {
			t.Errorf("scale=%v: negative badgePos.Y=%v", scale, badgePos.Y)
		}
	}
}

func canvasNewTestBadge(sz float32) fyne.CanvasObject {
	r := newTestMinRect(sz, sz)
	return container.NewHBox(r)
}

func newTestMinRect(w, h float32) fyne.CanvasObject {
	rect := canvas.NewRectangle(color.White)
	rect.SetMinSize(fyne.NewSize(w, h))
	return rect
}

func TestLogsViewInPlaceTTSStatusUpdateMaintainsColumnPosition(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	w := testApp.NewWindow("Test Logs")
	defer w.Close()

	v := NewLogsView(w, nil)
	defer v.Close()
	w.SetContent(v.listWidget)
	w.Resize(fyne.NewSize(1000, 600))

	v.bus.RunUI(func() {
		v.entries = []eventlog.Entry{
			{
				ID:        "evt-tts-1",
				CreatedAt: time.Now(),
				Platform:  "twitch",
				UserName:  "alice",
				RawText:   "hello",
				Spoken:    false,
			},
		}
		v.totalCount = 1
	})

	v.renderEntries()

	var cached *logRowSlot
	v.bus.RunUI(func() {
		cached = v.visibleRowForID("evt-tts-1")
	})
	if cached == nil || cached.rowCols == nil || len(cached.rowCols.Objects) <= 4 {
		t.Fatalf("expected visible row with >= 5 columns, got %+v", cached)
	}

	origObj := cached.rowCols.Objects[4]
	origPos := origObj.Position()
	origSize := origObj.Size()
	if origPos.X <= 0 || origSize.Width <= 0 {
		t.Fatalf("expected initial TTS column positioned and sized > 0, got pos=%v size=%v", origPos, origSize)
	}

	// Simulate LiveUpdateOutcome changing PassedFilters/Spoken/Outcome and triggering renderEntries without window resize.
	v.bus.RunUI(func() {
		v.entries[0].PassedFilters = true
		v.entries[0].Spoken = true
		v.entries[0].Outcome = "spoken"
	})

	v.renderEntries()

	updatedObj := cached.rowCols.Objects[4]
	if updatedObj != origObj {
		t.Fatalf("expected pooled muted TTS column Objects[4] to be reused in place on Filtered->Spoken update")
	}
	if cached.ttsMutedText == nil || cached.ttsMutedText.Text != "Spoken" {
		t.Fatalf("expected pooled TTS muted text updated to 'Spoken', got %v", cached.ttsMutedText)
	}
	if cached.ttsStatusCell != updatedObj {
		t.Fatalf("expected cached.ttsStatusCell to match Objects[4]")
	}
	if got := updatedObj.Position(); got != origPos {
		t.Fatalf("updated TTS column pos = %v, want %v", got, origPos)
	}
	if got := updatedObj.Size(); got != origSize {
		t.Fatalf("updated TTS column size = %v, want %v", got, origSize)
	}
}

func TestWakePhraseHoverTip(t *testing.T) {
	if got := wakePhraseHoverTip(""); got != "No wake phrase set - voice commands listen directly." {
		t.Fatalf("wakePhraseHoverTip empty = %q", got)
	}
	got := wakePhraseHoverTip("octo, (hey, ok) buddy")
	want := `Listens for 3 wake phrases: "octo", "hey buddy", "ok buddy"`
	if got != want {
		t.Fatalf("wakePhraseHoverTip expanded = %q, want %q", got, want)
	}
	gotLong := wakePhraseHoverTip("a, b, c, d, e, f, g, h, i")
	wantLong := `Listens for 9 wake phrases: "a", "b", "c", "d", "e", "f", ...plus 3 more`
	if gotLong != wantLong {
		t.Fatalf("wakePhraseHoverTip capped = %q, want %q", gotLong, wantLong)
	}
	for _, r := range gotLong {
		if r == '\n' || r == '•' || r == '…' {
			t.Fatalf("wakePhraseHoverTip must stay single-line ASCII, got %q", gotLong)
		}
	}
}

func TestWrapLongTokensForWidth(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	// Normal prose with short words should remain untouched
	prose := "Hello chat this is a normal sentence with short words"
	if got := wrapLongTokensForWidth(prose, 160, 14, fyne.TextStyle{}); got != prose {
		t.Errorf("expected prose unchanged, got %q", got)
	}

	// Long unbroken URL should be split so every resulting token fits within maxW
	longURL := "Check out https://example.com/very/long/unbroken/path/with/many/segments/for/testing/wrapping/behavior now"
	for _, tc := range []struct {
		maxW     float32
		fontSize float32
	}{
		{180, 14},
		{180, 28},
		{140, 42},
	} {
		wrapped := wrapLongTokensForWidth(longURL, tc.maxW, tc.fontSize, fyne.TextStyle{})
		if !strings.Contains(wrapped, " ") {
			t.Fatalf("expected wrapped URL to contain spaces, got %q", wrapped)
		}
		for tok := range strings.SplitSeq(wrapped, " ") {
			if tok == "" {
				continue
			}
			w := fyne.MeasureText(tok, tc.fontSize, fyne.TextStyle{}).Width
			if w > tc.maxW+0.5 {
				t.Errorf("maxW=%v fontSize=%v: token %q width=%v exceeds maxW", tc.maxW, tc.fontSize, tok, w)
			}
		}
	}

	// Tiny/invalid maxW is safely ignored without panicking or infinite looping
	if got := wrapLongTokensForWidth("abcdef", 10, 14, fyne.TextStyle{}); got != "abcdef" {
		t.Errorf("expected tiny maxW noop, got %q", got)
	}
}

func TestHoverCellLabelTopAlignedInTallCell(t *testing.T) {
	testApp := test.NewApp()
	defer testApp.Quit()

	leading := &hoverCellLabel{
		textSize:  15,
		innerPad:  4,
		baseStyle: fyne.TextStyle{Bold: true},
	}
	leading.Text = "alice"
	leading.TextStyle = fyne.TextStyle{Bold: true}
	leading.ExtendBaseWidget(leading)
	leading.Resize(fyne.NewSize(240, 120))

	rLead := test.WidgetRenderer(leading).(*hoverCellLabelRenderer)
	leadLineH := fyne.MeasureText("Ay", 15, fyne.TextStyle{Bold: true}).Height
	if gotH := rLead.txt.Size().Height; gotH < leadLineH-0.5 || gotH > leadLineH+0.5 {
		t.Fatalf("leading canvas.Text height = %v, want single-line height %v", gotH, leadLineH)
	}
	if gotY := rLead.txt.Position().Y; gotY < 3.5 || gotY > 4.5 {
		t.Fatalf("leading canvas.Text Y = %v, want top padding 4", gotY)
	}

	// Verify syncText updates lastLineH when textSize/style change.
	leading.textSize = 24
	leading.TextStyle = fyne.TextStyle{}
	leading.Refresh()
	bigLineH := fyne.MeasureText("Ay", 24, fyne.TextStyle{}).Height
	if gotH := rLead.txt.Size().Height; gotH < bigLineH-0.5 || gotH > bigLineH+0.5 {
		t.Fatalf("resized canvas.Text height = %v, want updated single-line height %v", gotH, bigLineH)
	}

	centered := &hoverCellLabel{
		textSize: 15,
		innerPad: 4,
	}
	centered.Text = "CENTER"
	centered.Alignment = fyne.TextAlignCenter
	centered.ExtendBaseWidget(centered)
	centered.Resize(fyne.NewSize(240, 120))

	rCtr := test.WidgetRenderer(centered).(*hoverCellLabelRenderer)
	ctrLineH := fyne.MeasureText("Ay", 15, fyne.TextStyle{}).Height
	wantCtrY := (120 - ctrLineH) / 2
	if gotY := rCtr.txt.Position().Y; gotY < wantCtrY-0.5 || gotY > wantCtrY+0.5 {
		t.Fatalf("centered canvas.Text Y = %v, want %v", gotY, wantCtrY)
	}
	if gotH := rCtr.txt.Size().Height; gotH < ctrLineH-0.5 || gotH > ctrLineH+0.5 {
		t.Fatalf("centered canvas.Text height = %v, want %v", gotH, ctrLineH)
	}

	makeUserLabel := func() *hoverCellLabel {
		lbl := &hoverCellLabel{
			textSize:  chatBaseTextSize(),
			innerPad:  chatBaseInnerPadding(),
			baseStyle: fyne.TextStyle{Bold: true},
		}
		lbl.Text = "StreamChatter"
		lbl.TextStyle = fyne.TextStyle{Bold: true}
		lbl.Truncation = fyne.TextTruncateEllipsis
		lbl.ExtendBaseWidget(lbl)
		return lbl
	}

	// Non-badge branch in userBadgeCellLayout must top-align userLbl at single-line height.
	uNoBadge := makeUserLabel()
	lNoBadge := &userBadgeCellLayout{scale: 1.0}
	cNoBadge := container.New(lNoBadge, uNoBadge)
	cNoBadge.Resize(fyne.NewSize(240, 120))
	wantLineH := lNoBadge.measureLineH(1.0, chatBaseInnerPadding())
	if uNoBadge.Position().Y != 0 {
		t.Fatalf("no-badge userLbl Y = %v, want 0", uNoBadge.Position().Y)
	}
	if gotH := uNoBadge.Size().Height; gotH < wantLineH-0.5 || gotH > wantLineH+0.5 {
		t.Fatalf("no-badge userLbl height = %v, want %v", gotH, wantLineH)
	}

	// Inline badge + avatar branch in userBadgeCellLayout must also top-align userLbl.
	uInline := makeUserLabel()
	avRect := canvas.NewRectangle(color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF})
	avRect.SetMinSize(fyne.NewSize(20, 20))
	badgeRect := canvas.NewRectangle(color.NRGBA{R: 0x22, G: 0xC5, B: 0x5E, A: 0xFF})
	badgeRect.SetMinSize(fyne.NewSize(18, 18))
	lInline := &userBadgeCellLayout{scale: 1.0, avatarObj: avRect}
	cInline := container.New(lInline, uInline, avRect, badgeRect)
	cInline.Resize(fyne.NewSize(240, 120))
	if uInline.Position().Y != 0 {
		t.Fatalf("inline userLbl Y = %v, want 0", uInline.Position().Y)
	}
	if gotH := uInline.Size().Height; gotH < wantLineH-0.5 || gotH > wantLineH+0.5 {
		t.Fatalf("inline userLbl height = %v, want %v", gotH, wantLineH)
	}
	rInline := test.WidgetRenderer(uInline).(*hoverCellLabelRenderer)
	if rInline.txt.Size().Height >= 60 {
		t.Fatalf("inline inner canvas.Text height = %v, expected single-line height < 60", rInline.txt.Size().Height)
	}
}
