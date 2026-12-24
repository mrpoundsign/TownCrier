package ui

import (
	"context"
	"fmt"
	"image/color"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

type logDisplayItemKind uint8

const (
	logItemEntry logDisplayItemKind = iota
	logItemDateSep
	logItemEmpty
	logItemLoadMore
)

type logDisplayItem struct {
	kind           logDisplayItemKind
	entry          eventlog.Entry
	dateTime       time.Time
	groupIdx       int
	grouped        bool
	hasGroupedNext bool
	flushWithPrev  bool
	rowBg          color.Color
	bannerText     string
	bannerIsBtn    bool
}

// logRowSlot holds a recyclable 5-column chat log row inside a VirtualList template.
type logRowSlot struct {
	view  *LogsView
	entry eventlog.Entry
	root  fyne.CanvasObject

	rowBg     *canvas.Rectangle
	divider   *canvas.Rectangle
	rowCols   *fyne.Container
	rowLayout *logTableLayout

	timeCell *fyne.Container
	timePad  *paddingLayout
	timeLbl  *hoverCellLabel

	emptySvcCell *fyne.Container
	svcBox       *fyne.Container
	svcPad       *paddingLayout
	svcRow       *fyne.Container
	svcIcon      *hoverIconWidget
	svcTagBg     *canvas.Rectangle
	svcTagText   *canvas.Text
	svcTagPad    *paddingLayout
	svcTagPill   *hoverStatusPillWidget
	svcLastMode  string

	emptyUserCell   *fyne.Container
	userLbl         *hoverCellLabel
	userBadgeLayout *userBadgeCellLayout
	roleIconPool    [maxPooledRoleIcons]*hoverIconWidget
	roleIconBox     *fyne.Container
	userAvatar      *avatarIconWidget
	userComposite   *fyne.Container
	avatarBindGen   uint64

	plainMsgLbl *wrappedCellLabel
	emoteCell   *emoteMessageCell

	ttsMutedText  *canvas.Text
	ttsMutedPill  *hoverStatusPillWidget
	ttsMutedPad   *paddingLayout
	ttsMutedBox   *fyne.Container
	ttsBadgeObj   *StatusPill
	ttsBadgePill  *hoverStatusPillWidget
	ttsBadgePad   *paddingLayout
	ttsBadgeBox   *fyne.Container
	ttsStatusCell *fyne.Container

	grouped          bool
	boundID          string
	boundScale       float32
	boundStyleSeq    uint64
	boundShowOrig    bool
	boundActiveSpeak bool
}

func (r *logRowSlot) setEmotesOnScreen(visible bool) {
	if r != nil && r.emoteCell != nil {
		r.emoteCell.SetOnScreen(visible)
	}
}

func extractEmoteMessageCell(obj fyne.CanvasObject) *emoteMessageCell {
	if obj == nil {
		return nil
	}
	if ec, ok := obj.(*emoteMessageCell); ok {
		return ec
	}
	if c, ok := obj.(*fyne.Container); ok {
		for _, child := range c.Objects {
			if ec, ok := child.(*emoteMessageCell); ok {
				return ec
			}
		}
	}
	return nil
}

// logListItemWidget is the single pooled template widget used by VirtualList.
// It switches cleanly between entry row, date separator, and empty/load-more banners
// via Show/Hide with zero container tear-down.
type logListItemWidget struct {
	widget.BaseWidget
	view *LogsView
	kind logDisplayItemKind

	row *logRowSlot

	dateSepRoot fyne.CanvasObject
	dateSepLbl  *hoverCellLabel

	bannerRoot   *fyne.Container
	bannerText   *canvas.Text
	bannerBtn    *widget.Button
	bannerBox    fyne.CanvasObject
	bannerBtnBox fyne.CanvasObject
}

var _ fyne.Widget = (*logListItemWidget)(nil)

func newLogListItemWidget(v *LogsView) *logListItemWidget {
	item := &logListItemWidget{view: v}

	// [A] Entry row slot (5-column table row)
	item.row = newEmptyLogRowSlot(v)

	// [B] Date separator slot
	sepBg := canvas.NewRectangle(color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0xFF})
	accentLine := canvas.NewRectangle(colorRowBorder)
	accentLine.SetMinSize(fyne.NewSize(1, 1))
	item.dateSepLbl = v.newHoverCellLabel("", "", fyne.TextStyle{Bold: true})
	item.dateSepLbl.fullWidth = true
	item.dateSepRoot = container.NewStack(
		sepBg,
		container.NewBorder(nil, accentLine, nil, nil, item.dateSepLbl),
	)
	item.dateSepRoot.Hide()

	// [C] Empty / Load More banner slot
	item.bannerText = canvas.NewText("", colorLogViewportMutedText)
	item.bannerText.TextSize = 13
	item.bannerBox = newPaddingBox(0, 8, 0, 8, container.NewCenter(item.bannerText))
	item.bannerBtn = widget.NewButton("", func() {
		v.loadMoreOlderEntriesAsync()
	})
	item.bannerBtn.Importance = widget.MediumImportance
	item.bannerBtnBox = newPaddingBox(0, 8, 0, 8, container.NewCenter(item.bannerBtn))
	item.bannerBtnBox.Hide()
	item.bannerRoot = container.NewStack(item.bannerBox, item.bannerBtnBox)
	item.bannerRoot.Hide()

	item.ExtendBaseWidget(item)
	return item
}

func newEmptyLogRowSlot(v *LogsView) *logRowSlot {
	s := float32(1.0)
	if v != nil {
		s = v.chatScaleFactor()
	}
	padS := chatPaddingScale(s)
	icS := chatIconScale(s)
	iconSz := fyne.NewSize(20*icS, 20*icS)
	roleSz := fyne.NewSize(16*icS, 16*icS)

	timeLbl := v.newTimeCellLabel("", "")
	timePad := &paddingLayout{padLeft: 4 * padS, padTop: 4 * padS}
	timeCell := container.New(timePad, timeLbl)

	emptySvcCell := container.NewStack()
	emptySvcCell.Hide()
	svcIcon := v.newHoverIcon(resPlatformTwitch, iconSz, "", nil)
	svcTagLabel, svcTagBgCol, svcTagFgCol := platformTagStyle("twitch")
	svcTagBg := canvas.NewRectangle(svcTagBgCol)
	svcTagBg.CornerRadius = 4 * padS
	svcTagText := canvas.NewText(svcTagLabel, svcTagFgCol)
	svcTagText.TextStyle = fyne.TextStyle{Bold: true}
	svcTagText.TextSize = 10.5 * s
	svcTagPad := &paddingLayout{padLeft: 6 * padS, padTop: 2 * padS, padRight: 6 * padS, padBottom: 2 * padS}
	svcTagPillInner := container.NewCenter(container.NewStack(svcTagBg, container.New(svcTagPad, svcTagText)))
	svcTagPill := v.newHoverPillContainer(svcTagPillInner, "", nil)
	svcTagPill.Hide()
	svcRow := container.NewHBox(svcIcon, svcTagPill)
	svcPad := &paddingLayout{padTop: 4 * s}
	svcBox := container.New(svcPad, container.NewCenter(svcRow))

	emptyUserCell := container.NewStack()
	emptyUserCell.Hide()
	userLbl := v.newClickableWrappedUserLabel("", "", fyne.TextStyle{Bold: true}, nil)
	var roleIconPool [maxPooledRoleIcons]*hoverIconWidget
	roleObjs := make([]fyne.CanvasObject, maxPooledRoleIcons)
	for i := range maxPooledRoleIcons {
		ic := v.newHoverIcon(resRoleSubscriber, roleSz, "", nil)
		ic.Hide()
		roleIconPool[i] = ic
		roleObjs[i] = ic
	}
	roleIconBox := container.NewHBox(roleObjs...)
	roleIconBox.Hide()
	userAvatar := newAvatarIconWidget(nil, iconSz, "", v.showTooltipForObject)
	userAvatar.Hide()
	userBadgeLayout := &userBadgeCellLayout{scale: s, avatarObj: userAvatar}
	userComposite := container.New(userBadgeLayout, userLbl, roleIconBox, userAvatar)

	plainMsg := v.newWrappedCellLabel("", "", fyne.TextStyle{})

	ttsMutedText := canvas.NewText("", color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0xFF})
	ttsMutedText.TextSize = 12.5 * s
	ttsMutedPill := v.newHoverPillContainer(newPaddingBox(6*padS, 2*padS, 6*padS, 2*padS, container.NewCenter(ttsMutedText)), "", nil)
	ttsMutedPad := &paddingLayout{padTop: 3 * padS}
	ttsMutedBox := container.NewVBox(container.New(ttsMutedPad, container.NewCenter(ttsMutedPill)))

	ttsBadgeObj := NewScaledStatusPill("", badgeSky, s)
	ttsBadgePill := v.newHoverPillContainer(ttsBadgeObj, "", nil)
	ttsBadgePad := &paddingLayout{padTop: 3 * padS}
	ttsBadgeBox := container.NewVBox(container.New(ttsBadgePad, container.NewCenter(ttsBadgePill)))
	ttsBadgeBox.Hide()

	rowLayout := &logTableLayout{
		getWidth: v.currentTableWidth,
		getScale: v.chatScaleFactor,
		getOpts:  v.effectiveColumnOpts,
	}
	rowCols := container.New(rowLayout,
		timeCell,
		svcBox,
		userLbl,
		plainMsg,
		ttsMutedBox,
	)

	rowBg := canvas.NewRectangle(colorObsidianSlate)
	divider := canvas.NewRectangle(color.NRGBA{R: 0x1E, G: 0x29, B: 0x3B, A: 0xFF})
	divider.SetMinSize(fyne.NewSize(1, 1))
	root := container.NewStack(
		rowBg,
		container.NewBorder(nil, divider, nil, nil, rowCols),
	)

	return &logRowSlot{
		view:            v,
		root:            root,
		rowBg:           rowBg,
		divider:         divider,
		rowCols:         rowCols,
		rowLayout:       rowLayout,
		timeCell:        timeCell,
		timePad:         timePad,
		timeLbl:         timeLbl,
		emptySvcCell:    emptySvcCell,
		svcBox:          svcBox,
		svcPad:          svcPad,
		svcRow:          svcRow,
		svcIcon:         svcIcon,
		svcTagBg:        svcTagBg,
		svcTagText:      svcTagText,
		svcTagPad:       svcTagPad,
		svcTagPill:      svcTagPill,
		emptyUserCell:   emptyUserCell,
		userLbl:         userLbl,
		userBadgeLayout: userBadgeLayout,
		roleIconPool:    roleIconPool,
		roleIconBox:     roleIconBox,
		userAvatar:      userAvatar,
		userComposite:   userComposite,
		plainMsgLbl:     plainMsg,
		ttsMutedText:    ttsMutedText,
		ttsMutedPill:    ttsMutedPill,
		ttsMutedPad:     ttsMutedPad,
		ttsMutedBox:     ttsMutedBox,
		ttsBadgeObj:     ttsBadgeObj,
		ttsBadgePill:    ttsBadgePill,
		ttsBadgePad:     ttsBadgePad,
		ttsBadgeBox:     ttsBadgeBox,
		ttsStatusCell:   ttsMutedBox,
		boundScale:      s,
	}
}

func (w *logListItemWidget) activeObject() fyne.CanvasObject {
	switch w.kind {
	case logItemDateSep:
		return w.dateSepRoot
	case logItemEmpty, logItemLoadMore:
		return w.bannerRoot
	default:
		return w.row.root
	}
}

func (w *logListItemWidget) CreateRenderer() fyne.WidgetRenderer {
	return &logListItemRenderer{w: w}
}

type logListItemRenderer struct {
	w *logListItemWidget
}

func (r *logListItemRenderer) Destroy() {
	r.w.Recycle()
}

func (r *logListItemRenderer) Layout(size fyne.Size) {
	active := r.w.activeObject()
	if active != nil {
		active.Move(fyne.NewPos(0, 0))
		active.Resize(size)
	}
}

func (r *logListItemRenderer) MinSize() fyne.Size {
	active := r.w.activeObject()
	if active == nil {
		return fyne.NewSize(80, rowMinHeight)
	}
	return active.MinSize()
}

func (r *logListItemRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.w.row.root, r.w.dateSepRoot, r.w.bannerRoot}
}

func (r *logListItemRenderer) Refresh() {
	active := r.w.activeObject()
	if active != nil {
		active.Refresh()
	}
}

func (w *logListItemWidget) Recycle() {
	if w == nil {
		return
	}
	if w.row != nil {
		w.row.setEmotesOnScreen(false)
		w.row.emoteCell = nil
		w.row.avatarBindGen++
		w.row.boundID = ""
		if w.row.rowCols != nil && len(w.row.rowCols.Objects) > 3 && w.row.plainMsgLbl != nil {
			w.row.rowCols.Objects[3] = w.row.plainMsgLbl
		}
		if w.row.userLbl != nil {
			w.row.userLbl.hovered = false
			w.row.userLbl.TextStyle = w.row.userLbl.baseStyle
		}
	}
}

func (w *logListItemWidget) SetOnScreen(visible bool) {
	if w == nil || w.kind != logItemEntry || w.row == nil {
		return
	}
	w.row.setEmotesOnScreen(visible)
}

func (w *logListItemWidget) Bind(item logDisplayItem, st ws.ChatTTSOverlayStyle, scale float32) {
	if w.kind != item.kind {
		w.row.setEmotesOnScreen(false)
		w.kind = item.kind
	}
	switch item.kind {
	case logItemDateSep:
		w.row.root.Hide()
		w.bannerRoot.Hide()
		w.dateSepRoot.Show()
		dateStr := item.dateTime.Format("Monday, January 2, 2006")
		w.dateSepLbl.tooltip = item.dateTime.Format("2006-01-02")
		w.dateSepLbl.textSize = chatBaseTextSize() * scale
		w.dateSepLbl.innerPad = chatBaseInnerPadding() * chatPaddingScale(scale)
		w.dateSepLbl.Text = dateStr
		w.dateSepLbl.Refresh()
		w.dateSepRoot.Refresh()

	case logItemEmpty, logItemLoadMore:
		w.row.root.Hide()
		w.dateSepRoot.Hide()
		w.bannerRoot.Show()
		if item.bannerIsBtn {
			w.bannerBox.Hide()
			w.bannerBtn.SetText(item.bannerText)
			w.bannerBtnBox.Show()
		} else {
			w.bannerBtnBox.Hide()
			w.bannerText.Text = item.bannerText
			if item.kind == logItemEmpty {
				w.bannerText.TextStyle = fyne.TextStyle{Italic: true}
				w.bannerText.TextSize = 13 * scale
			} else {
				w.bannerText.TextStyle = fyne.TextStyle{}
				w.bannerText.TextSize = 12.5 * scale
			}
			w.bannerText.Refresh()
			w.bannerBox.Show()
		}
		w.bannerRoot.Refresh()

	default:
		w.dateSepRoot.Hide()
		w.bannerRoot.Hide()
		w.row.root.Show()
		w.row.Bind(item, st, scale)
	}
}

func (r *logRowSlot) Bind(item logDisplayItem, st ws.ChatTTSOverlayStyle, s float32) {
	v := r.view
	e := item.entry
	grouped := item.grouped
	showOrig := v.showOriginalByID[e.ID]
	activeSpeak := e.ID != "" && v.activeSpeakingID != "" && e.ID == v.activeSpeakingID

	// Fast path: same entry already bound in this slot with identical text/group/scale/style.
	if r.boundID != "" && r.boundID == e.ID &&
		r.grouped == grouped &&
		r.boundScale == s &&
		r.boundStyleSeq == v.styleSeq &&
		r.boundShowOrig == showOrig &&
		r.entry.RawText == e.RawText &&
		r.entry.TranslatedText == e.TranslatedText &&
		r.entry.SourceLang == e.SourceLang {
		// In-place update of TTS status if outcome or active speaking state changed.
		if r.boundActiveSpeak != activeSpeak ||
			r.entry.Spoken != e.Spoken ||
			r.entry.Outcome != e.Outcome ||
			r.entry.OutcomeDetail != e.OutcomeDetail ||
			r.entry.Speed != e.Speed {
			r.entry = e
			r.boundActiveSpeak = activeSpeak
			ttsCell := r.bindOrBuildTTSCell(e, s, st, activeSpeak)
			if !st.ShowStatusIcon {
				ttsCell.Hide()
			} else if !ttsCell.Visible() {
				ttsCell.Show()
			}
			r.ttsStatusCell = ttsCell
			r.rowCols.Objects[4] = ttsCell
			r.rowLayout.Invalidate()
			r.rowCols.Refresh()
		}
		if r.rowBg.FillColor != item.rowBg {
			r.rowBg.FillColor = item.rowBg
			r.rowBg.Refresh()
		}
		r.syncDivider(item.hasGroupedNext)
		return
	}

	// Detach any previous animated emotes before re-binding this pooled row.
	r.setEmotesOnScreen(false)
	r.emoteCell = nil

	padS := chatPaddingScale(s)
	icS := chatIconScale(s)
	iconSz := fyne.NewSize(20*icS, 20*icS)

	// [0] Time column (reused in-place)
	localTS := e.CreatedAt.Local().Format("15:04:05")
	timeTip := fmt.Sprintf("Time: %s Local (%s UTC)",
		e.CreatedAt.Local().Format("2006-01-02 15:04:05"),
		e.CreatedAt.UTC().Format("2006-01-02 15:04:05"))
	if r.timePad != nil && r.boundScale != s {
		r.timePad.padLeft = 4 * padS
		r.timePad.padTop = 4 * padS
	}
	r.timeLbl.tooltip = timeTip
	r.timeLbl.textSize = 13 * s
	r.timeLbl.innerPad = 4 * padS
	r.timeLbl.Text = localTS
	r.timeLbl.Refresh()

	prevObjs := [5]fyne.CanvasObject{
		r.rowCols.Objects[0],
		r.rowCols.Objects[1],
		r.rowCols.Objects[2],
		r.rowCols.Objects[3],
		r.rowCols.Objects[4],
	}

	// [1] Service column & [2] User column (pooled across all badge modes, roles, events & avatars)
	if grouped {
		r.avatarBindGen++
		r.rowCols.Objects[1] = r.emptySvcCell
		r.rowCols.Objects[2] = r.emptyUserCell
	} else {
		r.rowCols.Objects[1] = r.bindOrBuildServiceCell(e, s, iconSz, st)
		r.rowCols.Objects[2] = r.bindOrBuildUserCell(e, s, iconSz, st)
	}

	// [3] Message column (reuse plainMsgLbl on fast plain-text path!)
	msgCell, usedPlain := v.buildOrReuseMessageCell(r.plainMsgLbl, e, s, st)
	if usedPlain {
		r.rowCols.Objects[3] = r.plainMsgLbl
	} else {
		r.rowCols.Objects[3] = msgCell
		r.emoteCell = extractEmoteMessageCell(msgCell)
	}

	// [4] TTS Status column (reuse ttsMutedBox on resting Spoken/Filtered/STT path!)
	ttsCell := r.bindOrBuildTTSCell(e, s, st, activeSpeak)
	if !st.ShowStatusIcon {
		ttsCell.Hide()
	} else if !ttsCell.Visible() {
		ttsCell.Show()
	}
	r.ttsStatusCell = ttsCell
	r.rowCols.Objects[4] = ttsCell

	scaleOrStyleChanged := r.boundScale != s || r.boundStyleSeq != v.styleSeq || r.grouped != grouped
	r.entry = e
	r.grouped = grouped
	r.boundID = e.ID
	r.boundScale = s
	r.boundStyleSeq = v.styleSeq
	r.boundShowOrig = showOrig
	r.boundActiveSpeak = activeSpeak

	if r.rowBg.FillColor != item.rowBg {
		r.rowBg.FillColor = item.rowBg
		r.rowBg.Refresh()
	}
	r.syncDivider(item.hasGroupedNext)

	// Always invalidate cached MinSize when a row rebinds (even when reusing the same
	// plain-text child widget pointers) so logTableLayout recomputes height for the new text.
	r.rowLayout.Invalidate()
	structChanged := scaleOrStyleChanged ||
		prevObjs[1] != r.rowCols.Objects[1] ||
		prevObjs[2] != r.rowCols.Objects[2] ||
		prevObjs[3] != r.rowCols.Objects[3] ||
		prevObjs[4] != r.rowCols.Objects[4]
	if structChanged {
		r.rowCols.Refresh()
	}
}

func (r *logRowSlot) bindOrBuildServiceCell(e eventlog.Entry, s float32, iconSz fyne.Size, st ws.ChatTTSOverlayStyle) fyne.CanvasObject {
	if r.svcBox == nil || r.svcIcon == nil || r.svcTagPill == nil || r.svcTagBg == nil || r.svcTagText == nil || r.svcTagPad == nil || r.svcPad == nil {
		return r.view.buildServiceCell(e, s, iconSz, st)
	}
	svcMode := strings.ToLower(strings.TrimSpace(st.PlatformBadgeMode))
	if svcMode == "" {
		svcMode = "icon"
	}
	padS := chatPaddingScale(s)
	scaleChanged := r.boundScale != s
	modeChanged := r.svcLastMode != svcMode
	r.svcLastMode = svcMode

	if scaleChanged {
		r.svcPad.padTop = 4 * s
		r.svcTagBg.CornerRadius = 4 * padS
		r.svcTagText.TextSize = 10.5 * s
		r.svcTagPad.padLeft = 6 * padS
		r.svcTagPad.padTop = 2 * padS
		r.svcTagPad.padRight = 6 * padS
		r.svcTagPad.padBottom = 2 * padS
	}

	if svcMode == "off" {
		if r.svcBox.Visible() {
			r.svcBox.Hide()
		}
		return r.svcBox
	}

	platRes, platTip := entryPlatformIconAndTip(e)
	showIcon := svcMode == "icon" || svcMode == "both"
	showTag := svcMode == "tag" || svcMode == "both"

	if showIcon {
		r.svcIcon.tooltip = platTip
		sizeChanged := r.svcIcon.minSize != iconSz
		r.svcIcon.minSize = iconSz
		if r.svcIcon.res != platRes || sizeChanged || scaleChanged {
			r.svcIcon.res = platRes
			r.svcIcon.Refresh()
		}
		if !r.svcIcon.Visible() {
			r.svcIcon.Show()
		}
	} else if r.svcIcon.Visible() {
		r.svcIcon.Hide()
	}

	if showTag {
		label, bgCol, fgCol := platformTagStyle(e.Platform)
		r.svcTagPill.tooltip = platTip
		tagDirty := scaleChanged || r.svcTagText.Text != label || r.svcTagText.Color != fgCol || r.svcTagBg.FillColor != bgCol
		if tagDirty {
			r.svcTagBg.FillColor = bgCol
			r.svcTagText.Text = label
			r.svcTagText.Color = fgCol
			r.svcTagBg.Refresh()
			r.svcTagText.Refresh()
			r.svcTagPill.Refresh()
		}
		if !r.svcTagPill.Visible() {
			r.svcTagPill.Show()
		}
	} else if r.svcTagPill.Visible() {
		r.svcTagPill.Hide()
	}

	if !r.svcBox.Visible() {
		r.svcBox.Show()
	}
	if modeChanged || scaleChanged {
		r.svcRow.Refresh()
		r.svcBox.Refresh()
	}
	return r.svcBox
}

func (r *logRowSlot) bindOrBuildUserCell(e eventlog.Entry, s float32, iconSz fyne.Size, st ws.ChatTTSOverlayStyle) fyne.CanvasObject {
	r.avatarBindGen++
	isEmptySTTUser := (strings.EqualFold(e.Kind, "stt") || e.Outcome == eventlog.OutcomeSTT) &&
		strings.TrimSpace(e.DisplayName) == "" && strings.TrimSpace(e.UserName) == ""
	if isEmptySTTUser {
		return r.emptyUserCell
	}
	if r.userLbl == nil {
		return r.view.buildUserCell(e, s, iconSz, st)
	}

	displayName := e.DisplayName
	if displayName == "" {
		displayName = e.UserName
	}
	if displayName == "" {
		displayName = "—"
	}
	uName := e.UserName
	if uName == "" {
		uName = e.DisplayName
	}
	userTip := formatLogUserTooltip(e, displayName)
	var onUserTap func()
	if uName != "" && e.Kind != "moderation" && e.Kind != "stt" {
		userTip += " • Click for recent chat, profile & moderation"
		entryCopy := e
		v := r.view
		onUserTap = func() {
			v.showUserModerationModal(entryCopy)
		}
	}

	r.userLbl.hovered = false
	r.userLbl.TextStyle = r.userLbl.baseStyle
	r.userLbl.tooltip = userTip
	r.userLbl.onTap = onUserTap
	r.userLbl.textSize = chatBaseTextSize() * s
	r.userLbl.innerPad = chatBaseInnerPadding() * chatPaddingScale(s)
	r.userLbl.textColor = resolveLogUserColor(e, st)
	r.userLbl.Text = displayName
	r.userLbl.Refresh()

	// Populate pooled role/event icons with zero heap allocations.
	var specs [maxPooledRoleIcons]roleIconSpec
	nIcons := collectRoleIconSpecs(e, &specs)
	if nIcons > 0 && r.roleIconBox != nil {
		icS := chatIconScale(s)
		roleSz := fyne.NewSize(16*icS, 16*icS)
		for i := range nIcons {
			ic := r.roleIconPool[i]
			ic.tooltip = specs[i].tip
			szChanged := ic.minSize != roleSz
			ic.minSize = roleSz
			if ic.res != specs[i].res || szChanged || r.boundScale != s {
				ic.res = specs[i].res
				ic.Refresh()
			}
			if !ic.Visible() {
				ic.Show()
			}
		}
		for i := nIcons; i < maxPooledRoleIcons; i++ {
			if r.roleIconPool[i].Visible() {
				r.roleIconPool[i].Hide()
			}
		}
		if !r.roleIconBox.Visible() {
			r.roleIconBox.Show()
		}
		r.roleIconBox.Refresh()
	} else if r.roleIconBox != nil && r.roleIconBox.Visible() {
		r.roleIconBox.Hide()
	}

	// Populate pooled circular avatar widget (guarded against stale async loads by avatarBindGen).
	if st.ShowUserAvatars && r.userAvatar != nil {
		avKey := strings.ToLower(strings.TrimSpace(e.Platform)) + ":" + strings.ToLower(strings.TrimSpace(uName))
		if uName == "" {
			avKey = strings.ToLower(strings.TrimSpace(e.Platform)) + ":" + strings.ToLower(strings.TrimSpace(displayName))
		}
		var resolveFn func(context.Context) string
		if strings.TrimSpace(e.AvatarURL) == "" && r.view.session != nil && uName != "" &&
			(strings.EqualFold(e.Platform, "twitch") || strings.EqualFold(e.Platform, "kick")) {
			sess := r.view.session
			plat := e.Platform
			ch := e.Channel
			usr := uName
			resolveFn = func(ctx context.Context) string {
				return sess.ResolveUserAvatarURL(ctx, plat, ch, usr)
			}
		}
		bindGen := r.avatarBindGen
		r.userAvatar.SetTooltip(userTip)
		r.userAvatar.SetMinSize(iconSz)
		loaded := r.view.effectiveAvatarCache().LoadWithBus(r.view.bus, avKey, e.AvatarURL, resolveFn, displayName, e.Platform, func(res fyne.Resource) {
			if r.avatarBindGen != bindGen {
				return
			}
			r.userAvatar.SetResource(res)
		})
		r.userAvatar.res = loaded
		r.userAvatar.Refresh()
		if !r.userAvatar.Visible() {
			r.userAvatar.Show()
		}
	} else if r.userAvatar != nil && r.userAvatar.Visible() {
		r.userAvatar.Hide()
	}

	if (nIcons > 0 || st.ShowUserAvatars) && r.userComposite != nil {
		if r.userBadgeLayout != nil {
			r.userBadgeLayout.scale = s
			r.userBadgeLayout.cachedNaturalW = 0
		}
		r.userComposite.Refresh()
		return r.userComposite
	}
	return r.userLbl
}

func (r *logRowSlot) bindOrBuildTTSCell(e eventlog.Entry, s float32, _ ws.ChatTTSOverlayStyle, activeSpeak bool) *fyne.Container {
	v := r.view
	padS := chatPaddingScale(s)
	mutedSpoken := color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0xFF}
	mutedFiltered := color.NRGBA{R: 0xD4, G: 0xA3, B: 0x59, A: 0xFF}

	var (
		usePill bool
		label   string
		tone    badgeTone
		col     color.NRGBA
		tip     string
		onTap   func()
	)

	switch {
	case e.Kind == "stt" || e.Outcome == eventlog.OutcomeSTT:
		tip = "Microphone Speech-to-Text"
		if e.OutcomeDetail != "" {
			tip += "  •  " + e.OutcomeDetail
		}
		if strings.Contains(e.OutcomeDetail, "Fired:") {
			usePill = true
			label = "Voice Cmd"
			tone = badgeSky
		} else {
			label = "STT"
			col = mutedSpoken
		}
	default:
		_, filterTip := filterStatusIconAndTip(e)
		_, spokenTip := spokenStatusIconAndTip(e)
		_, voiceTip := voiceStatusIconAndTip(e)
		tip = filterTip + "  •  " + spokenTip + "  •  " + voiceTip
		if e.UserName != "" && e.Kind != "moderation" {
			plat := e.Platform
			uName := e.UserName
			tip += " (Click to assign voice)"
			onTap = func() {
				v.showAssignVoiceDialog(plat, uName)
			}
		}
		switch {
		case activeSpeak:
			usePill = true
			label = "Speaking"
			tone = badgeEmerald
		case e.Outcome == eventlog.OutcomeQueued:
			usePill = true
			label = "Queued"
			tone = badgeSky
		case e.Outcome == eventlog.OutcomeDroppedPanic || e.Outcome == eventlog.OutcomeDroppedModeration:
			usePill = true
			label = "Muted"
			tone = badgeRose
		case e.Outcome == eventlog.OutcomeDroppedStale ||
			e.Outcome == eventlog.OutcomeSkipped ||
			e.Outcome == eventlog.OutcomeErrorTTS ||
			e.Outcome == eventlog.OutcomeTTSDisabled ||
			e.Outcome == eventlog.OutcomeDroppedBot ||
			e.Outcome == eventlog.OutcomeDroppedBotCommand ||
			e.Outcome == eventlog.OutcomeDroppedReadRules ||
			e.Outcome == eventlog.OutcomeDroppedDisabled ||
			e.Outcome == eventlog.OutcomeDroppedThreshold ||
			e.Outcome == eventlog.OutcomeDroppedSanitized:
			label = "Filtered"
			col = mutedFiltered
		case !e.PassedFilters:
			label = "Filtered"
			col = mutedFiltered
		default:
			label = "Spoken"
			col = mutedSpoken
		}
	}

	if usePill && r.ttsBadgeBox != nil && r.ttsBadgeObj != nil && r.ttsBadgePill != nil {
		if r.ttsBadgePad != nil && r.boundScale != s {
			r.ttsBadgePad.padTop = 3 * padS
		}
		r.ttsBadgePill.tooltip = tip
		r.ttsBadgePill.onTap = onTap
		scaleChanged := r.ttsBadgeObj.scale != s
		r.ttsBadgeObj.scale = s
		r.ttsBadgeObj.SetState(label, tone)
		if scaleChanged {
			r.ttsBadgeObj.Refresh()
		}
		return r.ttsBadgeBox
	}
	if r.ttsMutedBox != nil && r.ttsMutedText != nil && r.ttsMutedPill != nil {
		if r.ttsMutedPad != nil && r.boundScale != s {
			r.ttsMutedPad.padTop = 3 * padS
		}
		r.ttsMutedPill.tooltip = tip
		r.ttsMutedPill.onTap = onTap
		if r.ttsMutedText.Text != label || r.ttsMutedText.Color != col || r.ttsMutedText.TextSize != 12.5*s {
			r.ttsMutedText.Text = label
			r.ttsMutedText.Color = col
			r.ttsMutedText.TextSize = 12.5 * s
			r.ttsMutedText.Refresh()
		}
		return r.ttsMutedBox
	}
	return v.ttsStatusIcons(e)
}

func formatLogUserTooltip(e eventlog.Entry, displayName string) string {
	userTip := "User: " + displayName
	if e.UserName != "" && !strings.EqualFold(e.UserName, displayName) {
		userTip += " (@" + e.UserName + ")"
	}
	if e.UserID != "" {
		userTip += " • ID: " + e.UserID
	}
	if len(e.Roles) > 0 {
		userTip += " • Tags: " + strings.Join(e.Roles, ", ")
	}
	if e.Recipient != "" {
		userTip += " • Recipient: @" + e.Recipient
	}
	if e.ItemName != "" {
		userTip += " • Item: " + e.ItemName
		if e.UnitAmount > 0 {
			userTip += fmt.Sprintf(" (%.0f each)", e.UnitAmount)
		}
	}
	if e.SubTier != "" {
		userTip += " • Tier: " + e.SubTier
	}
	return userTip
}

func (r *logRowSlot) syncDivider(hasGroupedNext bool) {
	if r.divider == nil {
		return
	}
	if hasGroupedNext {
		if r.divider.Visible() {
			r.divider.Hide()
			r.root.Refresh()
		}
	} else if !r.divider.Visible() {
		r.divider.Show()
		r.root.Refresh()
	}
}

func (v *LogsView) buildServiceCell(e eventlog.Entry, s float32, iconSz fyne.Size, st ws.ChatTTSOverlayStyle) fyne.CanvasObject {
	platRes, platTip := entryPlatformIconAndTip(e)
	topPad := NewGap(1, 4*s)
	svcMode := strings.ToLower(strings.TrimSpace(st.PlatformBadgeMode))
	var svcInner fyne.CanvasObject
	switch svcMode {
	case "off":
		svcInner = container.NewStack()
	case "tag":
		svcInner = v.newHoverPillContainer(NewScaledPlatformTagPill(e.Platform, s), platTip, nil)
	case "both":
		tagPill := v.newHoverPillContainer(NewScaledPlatformTagPill(e.Platform, s), platTip, nil)
		svcInner = container.NewHBox(v.newHoverIcon(platRes, iconSz, platTip, nil), tagPill)
	default: // "icon"
		svcInner = v.newHoverIcon(platRes, iconSz, platTip, nil)
	}
	svcBox := container.NewVBox(topPad, container.NewCenter(svcInner))
	if svcMode == "off" {
		svcBox.Hide()
	}
	return svcBox
}

func (v *LogsView) buildUserCell(e eventlog.Entry, s float32, iconSz fyne.Size, st ws.ChatTTSOverlayStyle) fyne.CanvasObject {
	isEmptySTTUser := (strings.EqualFold(e.Kind, "stt") || e.Outcome == eventlog.OutcomeSTT) &&
		strings.TrimSpace(e.DisplayName) == "" && strings.TrimSpace(e.UserName) == ""
	if isEmptySTTUser {
		return container.NewStack()
	}

	displayName := e.DisplayName
	if displayName == "" {
		displayName = e.UserName
	}
	if displayName == "" {
		displayName = "—"
	}

	userTip := "User: " + displayName
	if e.UserName != "" && !strings.EqualFold(e.UserName, displayName) {
		userTip += " (@" + e.UserName + ")"
	}
	if e.UserID != "" {
		userTip += " • ID: " + e.UserID
	}
	if len(e.Roles) > 0 {
		userTip += " • Tags: " + strings.Join(e.Roles, ", ")
	}
	if e.Recipient != "" {
		userTip += " • Recipient: @" + e.Recipient
	}
	if e.ItemName != "" {
		userTip += " • Item: " + e.ItemName
		if e.UnitAmount > 0 {
			userTip += fmt.Sprintf(" (%.0f each)", e.UnitAmount)
		}
	}
	if e.SubTier != "" {
		userTip += " • Tier: " + e.SubTier
	}

	uName := e.UserName
	if uName == "" {
		uName = e.DisplayName
	}
	var onUserTap func()
	if uName != "" && e.Kind != "moderation" && e.Kind != "stt" {
		userTip += " • Click for recent chat, profile & moderation"
		entryCopy := e
		onUserTap = func() {
			v.showUserModerationModal(entryCopy)
		}
	}

	roleIcons := v.userRoleIcons(e)

	userNameLabel := v.newClickableWrappedUserLabel(displayName, userTip, fyne.TextStyle{Bold: true}, onUserTap)
	userNameLabel.SetTextColor(resolveLogUserColor(e, st))
	userTextObj := fyne.CanvasObject(userNameLabel)

	var avWidget *avatarIconWidget
	if st.ShowUserAvatars {
		avKey := strings.ToLower(strings.TrimSpace(e.Platform)) + ":" + strings.ToLower(strings.TrimSpace(uName))
		if uName == "" {
			avKey = strings.ToLower(strings.TrimSpace(e.Platform)) + ":" + strings.ToLower(strings.TrimSpace(displayName))
		}
		var resolveFn func(context.Context) string
		if strings.TrimSpace(e.AvatarURL) == "" && v.session != nil && uName != "" &&
			(strings.EqualFold(e.Platform, "twitch") || strings.EqualFold(e.Platform, "kick")) {
			sess := v.session
			plat := e.Platform
			ch := e.Channel
			usr := uName
			resolveFn = func(ctx context.Context) string {
				return sess.ResolveUserAvatarURL(ctx, plat, ch, usr)
			}
		}
		avWidget = newAvatarIconWidget(nil, iconSz, userTip, v.showTooltipForObject)
		avWidget.res = v.effectiveAvatarCache().LoadWithBus(v.bus, avKey, e.AvatarURL, resolveFn, displayName, e.Platform, func(loaded fyne.Resource) {
			avWidget.SetResource(loaded)
		})
	}

	switch {
	case len(roleIcons) > 0 && avWidget != nil:
		iconBox := container.NewHBox(roleIcons...)
		return container.New(&userBadgeCellLayout{scale: s, avatarObj: avWidget}, userTextObj, iconBox, avWidget)
	case len(roleIcons) > 0:
		iconBox := container.NewHBox(roleIcons...)
		return container.New(&userBadgeCellLayout{scale: s}, userTextObj, iconBox)
	case avWidget != nil:
		return container.New(&userBadgeCellLayout{scale: s, avatarObj: avWidget}, userTextObj, avWidget)
	default:
		return userTextObj
	}
}

func (v *LogsView) initListWidget() {
	vl := NewVirtualList(
		func() int { return len(v.displayItems) },
		func() fyne.CanvasObject { return newLogListItemWidget(v) },
		func(id int, obj fyne.CanvasObject) {
			if id < 0 || id >= len(v.displayItems) {
				return
			}
			itemWidget, ok := obj.(*logListItemWidget)
			if !ok {
				return
			}
			st := v.effectiveLogStyle()
			scale := v.chatScaleFactor()
			itemWidget.Bind(v.displayItems[id], st, scale)
			// Cache refined height for entry items with rich content (emotes/pills).
			if di := v.displayItems[id]; di.kind == logItemEntry && di.entry.ID != "" {
				if h := itemWidget.MinSize().Height; h > 0 {
					v.heightCache[di.entry.ID] = h
				}
			}
		},
	)
	vl.Overscan = 2
	vl.MaxPoolSize = 16
	vl.OnRecycle = func(obj fyne.CanvasObject) {
		if itemWidget, ok := obj.(*logListItemWidget); ok {
			itemWidget.Recycle()
		}
	}
	vl.ItemMetrics = func(id int, width float32) (float32, bool) {
		if id < 0 || id >= len(v.displayItems) {
			return rowMinHeight, false
		}
		item := v.displayItems[id]
		return v.measureDisplayItemHeight(item, width), item.flushWithPrev
	}
	vl.OnScrolled = func(pos fyne.Position) {
		v.bus.RunUI(func() {
			if v.tooltipBubble != nil && v.tooltipBubble.Visible() {
				v.tooltipBubble.Hide()
			}
			v.scrolledFromTop = v.isScrolledAwayFromLive(pos)
			v.updateVisibleEmotes()
			if v.zeroChrome {
				v.maybeLoadMoreOnScroll(pos)
			}
		})
	}
	vl.OnLayout = func() {
		v.updateVisibleEmotes()
	}
	v.listWidget = vl
	v.listScroll = vl.Scroll()
}

func (v *LogsView) invalidateRowHeights() {
	if v == nil {
		return
	}
	clear(v.heightCache)
	v.heightCacheWidth = 0
	if v.listWidget != nil {
		v.listWidget.InvalidateHeights()
	}
}

func (v *LogsView) measureDisplayItemHeight(item logDisplayItem, width float32) float32 {
	s := v.chatScaleFactor()
	padS := chatPaddingScale(s)
	switch item.kind {
	case logItemEmpty:
		return 28*padS + fyne.MeasureText("Ay", 13*s, fyne.TextStyle{Italic: true}).Height
	case logItemLoadMore:
		if item.bannerIsBtn {
			return 16*padS + 36
		}
		return 16*padS + fyne.MeasureText("Ay", 12.5*s, fyne.TextStyle{}).Height
	case logItemDateSep:
		return fyne.MeasureText("Ay", chatBaseTextSize()*s, fyne.TextStyle{Bold: true}).Height + 2*chatBaseInnerPadding()*padS + 1
	}

	groupEnabled := v.effectiveGroupMessages()
	if math.Abs(float64(width-v.heightCacheWidth)) > 0.5 ||
		v.heightCacheScale != s ||
		v.heightCacheStyle != v.styleSeq ||
		v.heightCacheGroup != groupEnabled {
		clear(v.heightCache)
		v.heightCacheWidth = width
		v.heightCacheScale = s
		v.heightCacheStyle = v.styleSeq
		v.heightCacheGroup = groupEnabled
	}

	if item.entry.ID != "" {
		if cached, ok := v.heightCache[item.entry.ID]; ok && cached > 0 {
			return cached
		}
	}

	_, opts := v.resolveLogStyleAndOpts()
	cols := computeLogTableColumnsWithOpts(width, s, opts)
	innerPad := chatBaseInnerPadding() * padS
	textSz := chatBaseTextSize() * s

	rawText, ctcpAction, _ := chat.StripCTCPAction(item.entry.RawText)
	isAction := item.entry.IsAction || ctcpAction
	hasTranslation := strings.TrimSpace(item.entry.TranslatedText) != ""
	showOrig := v.showOriginalByID[item.entry.ID]

	msgStyle := fyne.TextStyle{Italic: isAction}
	msgText := strings.ReplaceAll(strings.TrimSpace(rawText), "\n", " ")
	if hasTranslation && !showOrig {
		msgText = strings.ReplaceAll(strings.TrimSpace(item.entry.TranslatedText), "\n", " ")
		msgStyle = fyne.TextStyle{Italic: true}
	}
	if msgText == "" {
		msgText = fmt.Sprintf("(%s event)", item.entry.Kind)
	}

	availW := cols.msgW - 2*innerPad - 2
	lineH := fyne.MeasureText("Ay", textSz, msgStyle).Height
	lines := wrapLinesForWidth(msgText, availW, textSz, msgStyle)
	nLines := max(len(lines), 1)
	msgH := float32(nLines)*lineH + float32(nLines-1)*(4*padS) + 2*innerPad

	// Account for stacked leading pills on narrow message columns.
	if logAlertBadgeLabel(item.entry) != "" || hasTranslation {
		if cols.msgW < 240*padS {
			msgH += 24 * s
		}
	}

	h := max(rowMinHeight*s, msgH) + 1
	if item.entry.ID != "" {
		v.heightCache[item.entry.ID] = h
	}
	return h
}

func entryGroupKey(e eventlog.Entry) string {
	if e.IsPaidOrEvent || e.Outcome == eventlog.OutcomeHeldForReview || e.Outcome == eventlog.OutcomeModerationEvent {
		return ""
	}
	kind := strings.ToLower(strings.TrimSpace(e.Kind))
	if kind != "" && kind != "message" && kind != "chat" {
		return ""
	}
	plat := strings.ToLower(strings.TrimSpace(e.Platform))
	if uid := strings.TrimSpace(e.UserID); uid != "" {
		return plat + ":id:" + uid
	}
	if uname := strings.ToLower(strings.TrimSpace(e.UserName)); uname != "" {
		return plat + ":u:" + uname
	}
	if dname := strings.ToLower(strings.TrimSpace(e.DisplayName)); dname != "" {
		return plat + ":d:" + dname
	}
	return ""
}

func (v *LogsView) renderEntries() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.renderEntriesUI()
	})
}

func (v *LogsView) renderEntriesUI() {
	if v.listWidget == nil || v.closed {
		return
	}

	v.renderDirty = false
	v.renderCount++
	entries := v.entries
	total := v.totalCount
	page := v.currentPage
	zeroChrome := v.zeroChrome
	loadingMore := v.loadingMore
	loadedOlder := v.loadedOlderChunks
	showSum := v.showSummary
	summary := v.summary.Clone()
	snapToLive := v.pendingScrollToLive
	v.pendingScrollToLive = false

	scrollUp := v.isScrollUp()
	pageSize := v.effectivePageSize()

	v.placeSummaryBanner()
	v.renderHeldQueueUI()

	if v.summaryLabel != nil {
		if total == 0 || len(entries) == 0 {
			v.summaryLabel.SetText("0 matching events")
		} else {
			offsetBase := page * pageSize
			if zeroChrome {
				offsetBase = 0
			}
			startIdx := offsetBase + 1
			endIdx := startIdx + len(entries) - 1
			v.summaryLabel.SetText(fmt.Sprintf("Showing %d–%d of %d matching events", startIdx, endIdx, total))
		}
	}

	v.updateSummaryTotalsBanner(showSum, summary)
	v.updatePaginationControls(total, page, pageSize)

	items := v.displayItems[:0]
	clear(v.entryDisplayIdx)

	if len(entries) == 0 {
		items = append(items, logDisplayItem{
			kind:       logItemEmpty,
			bannerText: "No matching log entries found.",
		})
	} else {
		appendLoadMoreBanner := func() {
			if !zeroChrome || len(entries) == 0 {
				return
			}
			switch {
			case len(entries) < total && loadingMore:
				items = append(items, logDisplayItem{
					kind:       logItemLoadMore,
					bannerText: "Loading older events...",
				})
			case len(entries) < total:
				items = append(items, logDisplayItem{
					kind:        logItemLoadMore,
					bannerText:  fmt.Sprintf("Load Older Events (showing %d of %d)", len(entries), total),
					bannerIsBtn: true,
				})
			case loadedOlder:
				items = append(items, logDisplayItem{
					kind:       logItemLoadMore,
					bannerText: fmt.Sprintf("All %d matching events loaded", len(entries)),
				})
			}
		}

		if scrollUp {
			appendLoadMoreBanner()
		}

		lastDateKey := ""
		prevGroupKey := ""
		groupIdx := -1
		groupEnabled := v.effectiveGroupMessages()
		n := len(entries)
		activeStyle := v.effectiveLogStyle()

		for displayIdx := range n {
			srcIdx := displayIdx
			if scrollUp {
				srcIdx = n - 1 - displayIdx
			}
			entry := entries[srcIdx]
			localTime := entry.CreatedAt.Local()
			dateKey := localTime.Format("2006-01-02")
			if dateKey != lastDateKey {
				lastDateKey = dateKey
				prevGroupKey = ""
				items = append(items, logDisplayItem{
					kind:     logItemDateSep,
					dateTime: localTime,
				})
			}

			curGroupKey := ""
			if groupEnabled {
				curGroupKey = entryGroupKey(entry)
			}
			isGrouped := groupEnabled && curGroupKey != "" && curGroupKey == prevGroupKey
			prevGroupKey = curGroupKey

			hasGroupedNext := false
			if groupEnabled && curGroupKey != "" && displayIdx+1 < n {
				nextSrcIdx := displayIdx + 1
				if scrollUp {
					nextSrcIdx = n - 1 - (displayIdx + 1)
				}
				nextEntry := entries[nextSrcIdx]
				nextDateKey := nextEntry.CreatedAt.Local().Format("2006-01-02")
				if nextDateKey == dateKey && entryGroupKey(nextEntry) == curGroupKey {
					hasGroupedNext = true
				}
			}

			if !isGrouped {
				groupIdx++
			}
			targetBg := resolveLogRowColors(groupIdx, entry, activeStyle)

			if entry.ID != "" {
				v.entryDisplayIdx[entry.ID] = len(items)
			}
			items = append(items, logDisplayItem{
				kind:           logItemEntry,
				entry:          entry,
				groupIdx:       groupIdx,
				grouped:        isGrouped,
				hasGroupedNext: hasGroupedNext,
				flushWithPrev:  isGrouped,
				rowBg:          targetBg,
			})
		}

		if !scrollUp {
			appendLoadMoreBanner()
		}
	}

	prevScrollY := v.listWidget.ScrollOffset().Y
	anchorCount := v.pendingPrependAnchor
	v.pendingPrependAnchor = 0

	var anchorEntryID string
	var anchorRelY float32
	if !snapToLive && anchorCount > 0 && !scrollUp && v.scrolledFromTop && len(v.displayItems) > 0 {
		for i, oldIt := range v.displayItems {
			if oldIt.kind != logItemEntry || oldIt.entry.ID == "" {
				continue
			}
			y := v.listWidget.ItemY(i)
			if y >= prevScrollY {
				anchorEntryID = oldIt.entry.ID
				anchorRelY = y - prevScrollY
				break
			}
		}
		if anchorEntryID == "" {
			for i, oldIt := range slices.Backward(v.displayItems) {
				if oldIt.kind == logItemEntry && oldIt.entry.ID != "" {
					anchorEntryID = oldIt.entry.ID
					anchorRelY = v.listWidget.ItemY(i) - prevScrollY
					break
				}
			}
		}
	}

	v.displayItems = items
	v.listWidget.RefreshData()

	if snapToLive {
		if scrollUp {
			v.listWidget.ScrollToBottom()
		} else {
			v.listWidget.ScrollToTop()
		}
	} else if anchorEntryID != "" && !scrollUp && v.scrolledFromTop {
		// Restore the viewport-relative position of the anchored existing entry so reading
		// history in Scroll Down mode stays stable across date separators and grouping changes.
		if newIdx, ok := v.entryDisplayIdx[anchorEntryID]; ok {
			targetY := max(v.listWidget.ItemY(newIdx)-anchorRelY, 0)
			v.listWidget.SetScrollOffset(fyne.NewPos(0, targetY))
		}
	}
	v.updateVisibleEmotes()

	if v.renderDirty && v.tabActive && !v.closed {
		v.scheduleLiveRenderUI()
	}
}

// visibleRowForID returns the currently mounted logRowSlot for entryID, or nil if off-screen.
func (v *LogsView) visibleRowForID(entryID string) *logRowSlot {
	if v == nil || v.listWidget == nil || entryID == "" {
		return nil
	}
	idx, ok := v.entryDisplayIdx[entryID]
	if !ok {
		return nil
	}
	obj := v.listWidget.VisibleObject(idx)
	if itemWidget, ok := obj.(*logListItemWidget); ok && itemWidget.kind == logItemEntry {
		return itemWidget.row
	}
	return nil
}

// isEntryFlush reports whether the display row for entryID is laid out flush with the preceding row.
func (v *LogsView) isEntryFlush(entryID string) bool {
	if v == nil || v.listWidget == nil || entryID == "" {
		return false
	}
	idx, ok := v.entryDisplayIdx[entryID]
	if !ok {
		return false
	}
	return v.listWidget.ItemFlush(idx)
}

func effectiveEventKindForColor(e eventlog.Entry) string {
	if e.Outcome == eventlog.OutcomeHeldForReview {
		return "held_for_review"
	}
	if e.Outcome == eventlog.OutcomeModerationEvent {
		return "moderation"
	}
	return e.Kind
}

func resolveLogRowColors(rowIdx int, e eventlog.Entry, st ws.ChatTTSOverlayStyle) color.Color {
	// Event colors are solid row backgrounds, never tints: an event row always
	// renders its configured color exactly, ahead of platform and zebra styling.
	if st.EventTypeColors {
		effKind := effectiveEventKindForColor(e)
		if accentHex, hasEv := st.EventAccentForPlatform(e.Platform, effKind); hasEv {
			if ac, aOK := parseHexColor(accentHex); aOK {
				return ac
			}
		}
	}
	baseCol, ok := parseHexColor(st.BgColor)
	if !ok {
		baseCol = colorObsidianSlate
	}
	if st.PlatformRowColors {
		if platHex, hasPlat := st.PlatformBgHex(e.Platform); hasPlat {
			if pc, pOK := parseHexColor(platHex); pOK {
				baseCol = pc
			}
		}
	}
	if rowIdx >= 0 && rowIdx%2 == 1 {
		baseCol = color.NRGBA{
			R: uint8(min(255, int(baseCol.R)+6)),
			G: uint8(min(255, int(baseCol.G)+9)),
			B: uint8(min(255, int(baseCol.B)+12)),
			A: baseCol.A,
		}
	}
	return baseCol
}

func resolveLogUserColor(e eventlog.Entry, st ws.ChatTTSOverlayStyle) color.NRGBA {
	hexStr := st.NameColor
	if st.PlatformNameColors {
		if pHex, ok := ws.PlatformNameHex(e.Platform); ok {
			hexStr = pHex
		}
	}
	if st.UseUserNameColors && strings.TrimSpace(e.UserColor) != "" {
		hexStr = e.UserColor
	}
	col, ok := parseHexColor(hexStr)
	if !ok {
		col = color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF}
	}
	return ensureReadableOnDark(col)
}

func logAlertBadgeLabel(e eventlog.Entry) string {
	if e.Outcome == eventlog.OutcomeHeldForReview {
		return "HELD"
	}
	if e.Outcome == eventlog.OutcomeModerationEvent {
		return "MOD"
	}
	if e.Outcome == eventlog.OutcomeSTT {
		return "STT"
	}
	switch strings.ToLower(strings.TrimSpace(e.Kind)) {
	case "gift":
		return "GIFT"
	case "cheer", "bits_powerup", "bits_badge_tier":
		return "CHEER"
	case "superchat", "super_chat", "supersticker", "super_sticker", "charity_donation":
		return "SUPER CHAT"
	case "sub", "resub", "sub_upgrade", "membership":
		return "SUB"
	case "gift_sub", "giftsub", "gift_redemption", "gift_membership":
		return "GIFT SUB"
	case "raid":
		return "RAID"
	case "announcement":
		return "ANNOUNCE"
	case "follow":
		return "FOLLOW"
	case "share":
		return "SHARE"
	case "redemption":
		return "REDEEM"
	case "watch_streak":
		return "STREAK"
	case "like":
		return "LIKE"
	case "moderation":
		return "MOD"
	case "stt":
		return "STT"
	default:
		return ""
	}
}

func logAlertBadge(kind string) (string, badgeTone) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "gift":
		return "GIFT", badgeAmber
	case "cheer", "bits_powerup", "bits_badge_tier":
		return "CHEER", badgeAmber
	case "superchat", "super_chat", "supersticker", "super_sticker", "charity_donation":
		return "SUPER CHAT", badgeEmerald
	case "sub", "resub", "sub_upgrade", "membership":
		return "SUB", badgeSky
	case "gift_sub", "giftsub", "gift_redemption", "gift_membership":
		return "GIFT SUB", badgeSky
	case "raid", "announcement":
		return "RAID", badgeSky
	case "redemption", "held_for_review":
		if strings.EqualFold(strings.TrimSpace(kind), "held_for_review") {
			return "HELD", badgeAmber
		}
		return "REDEEM", badgeEmerald
	case "watch_streak":
		return "STREAK", badgeAmber
	case "follow", "share":
		return "FOLLOW", badgeSlate
	case "like":
		return "LIKE", badgeRose
	case "moderation":
		return "MOD", badgeRose
	case "stt":
		return "STT", badgeSky
	default:
		return "", badgeSlate
	}
}

// SetActiveSpeakingID highlights the currently speaking entry row with an active Speaking status pill
// and restores any previous active row's resting TTS status in place (O(1) targeted RefreshItem).
func (v *LogsView) SetActiveSpeakingID(entryID string) {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		prevID := v.activeSpeakingID
		if prevID == entryID {
			return
		}
		v.activeSpeakingID = entryID
		if v.listWidget == nil {
			return
		}
		if prevID != "" {
			if idx, ok := v.entryDisplayIdx[prevID]; ok {
				v.listWidget.RefreshItem(idx)
			}
		}
		if entryID != "" {
			if idx, ok := v.entryDisplayIdx[entryID]; ok {
				v.listWidget.RefreshItem(idx)
			}
		}
	})
}

func (v *LogsView) newHoverPillContainer(pill fyne.CanvasObject, tooltip string, onTap func()) *hoverStatusPillWidget {
	w := &hoverStatusPillWidget{
		pill:    pill,
		tooltip: tooltip,
		onHover: v.showTooltipForObject,
		onTap:   onTap,
	}
	w.ExtendBaseWidget(w)
	return w
}

// buildLogRowWithRefAndStyle constructs a standalone bound logRowSlot (used in unit tests).
func (v *LogsView) buildLogRowWithRefAndStyle(rowIdx int, e eventlog.Entry, st ws.ChatTTSOverlayStyle, grouped bool) (fyne.CanvasObject, *logRowSlot) {
	slot := newEmptyLogRowSlot(v)
	item := logDisplayItem{
		kind:     logItemEntry,
		entry:    e,
		groupIdx: rowIdx,
		grouped:  grouped,
		rowBg:    resolveLogRowColors(rowIdx, e, st),
	}
	slot.Bind(item, st, v.chatScaleFactor())
	return slot.root, slot
}

func (v *LogsView) isLogTableVisible() bool {
	if v == nil || !v.tabActive || v.closed {
		return false
	}
	return v.subTabs == nil || v.subTabs.SelectedIndex() == 1
}

func (v *LogsView) updateVisibleEmotes() {
	if v == nil || v.listWidget == nil {
		return
	}
	vpH := v.listWidget.ViewportHeight()
	tableVisible := v.isLogTableVisible() && vpH > 0
	var viewTop, viewBottom float32
	if tableVisible {
		viewTop = v.listWidget.ScrollOffset().Y
		viewBottom = viewTop + vpH
	}

	v.listWidget.ForEachVisible(func(_ int, obj fyne.CanvasObject) {
		itemWidget, ok := obj.(*logListItemWidget)
		if !ok {
			return
		}
		if !tableVisible {
			itemWidget.SetOnScreen(false)
			return
		}
		pos := itemWidget.Position()
		sz := itemWidget.Size()
		onScreen := sz.Height > 0 && (pos.Y+sz.Height) > viewTop && pos.Y < viewBottom
		itemWidget.SetOnScreen(onScreen)
	})
}

func (v *LogsView) buildMessageCell(e eventlog.Entry, s float32) fyne.CanvasObject {
	return v.buildMessageCellWithStyle(e, s, v.effectiveLogStyle())
}

func (v *LogsView) buildOrReuseMessageCell(plain *wrappedCellLabel, e eventlog.Entry, s float32, st ws.ChatTTSOverlayStyle) (fyne.CanvasObject, bool) {
	hasAlert := logAlertBadgeLabel(e) != ""
	hasTranslation := strings.TrimSpace(e.TranslatedText) != ""
	rawText, ctcpAction, actionPrefixRunes := chat.StripCTCPAction(e.RawText)
	isAction := e.IsAction || ctcpAction
	emotes := e.Emotes
	if actionPrefixRunes > 0 && len(emotes) > 0 {
		emotes = chat.ShiftEmoteSpans(emotes, -actionPrefixRunes, utf8.RuneCountInString(rawText))
	}

	// Fast zero-allocation reuse path for plain chat messages (no alert pill, no translation, no emotes).
	if plain != nil && !hasAlert && !hasTranslation && len(emotes) == 0 {
		textCol, ok := parseHexColor(st.TextColor)
		if !ok {
			textCol = colorChromeWhite
		}
		msgTip := ""
		if e.SpokenText != "" && !strings.EqualFold(e.SpokenText, rawText) {
			msgTip = "Spoken as: " + e.SpokenText
		}
		msgLine := strings.ReplaceAll(strings.TrimSpace(rawText), "\n", " ")
		if msgLine == "" {
			msgLine = fmt.Sprintf("(%s event)", e.Kind)
		}
		plain.tooltip = msgTip
		plain.scale = s
		plain.textColor = textCol
		plain.TextStyle = fyne.TextStyle{Italic: isAction}
		plain.rawText = msgLine
		plain.Text = msgLine
		plain.cachedLines = nil
		if plain.lastWrapW > 0 {
			plain.applyWrappedText(plain.lastWrapW)
		}
		plain.Refresh()
		return plain, true
	}

	return v.buildMessageCellWithStyle(e, s, st), false
}

func (v *LogsView) buildMessageCellWithStyle(e eventlog.Entry, s float32, st ws.ChatTTSOverlayStyle) fyne.CanvasObject {
	var leadingPills []fyne.CanvasObject
	if alertLabel := logAlertBadgeLabel(e); alertLabel != "" {
		var pill fyne.CanvasObject
		if st.EventTypeColors {
			if accentHex, ok := st.EventAccentForPlatform(e.Platform, effectiveEventKindForColor(e)); ok {
				if ac, aOK := parseHexColor(accentHex); aOK {
					pill = NewScaledCustomBadgePill(alertLabel, ac, s)
				}
			}
		}
		if pill == nil {
			_, alertTone := logAlertBadge(effectiveEventKindForColor(e))
			pill = NewScaledBadgePill(alertLabel, alertTone, s)
		}
		leadingPills = append(leadingPills, pill)
	}

	textCol, ok := parseHexColor(st.TextColor)
	if !ok {
		textCol = colorChromeWhite
	}
	transCol, ok := parseHexColor(st.TransColor)
	if !ok {
		transCol = color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF}
	}

	rawText, ctcpAction, actionPrefixRunes := chat.StripCTCPAction(e.RawText)
	isAction := e.IsAction || ctcpAction
	emotes := e.Emotes
	if actionPrefixRunes > 0 && len(emotes) > 0 {
		emotes = chat.ShiftEmoteSpans(emotes, -actionPrefixRunes, utf8.RuneCountInString(rawText))
	}
	msgStyle := fyne.TextStyle{Italic: isAction}

	hasTranslation := strings.TrimSpace(e.TranslatedText) != ""
	var textBody fyne.CanvasObject

	if !hasTranslation {
		msgTip := ""
		if e.SpokenText != "" && !strings.EqualFold(e.SpokenText, rawText) {
			msgTip = "Spoken as: " + e.SpokenText
		}
		if len(emotes) > 0 {
			ec := newScaledEmoteMessageCellWithBus(v.effectiveEmoteCache(), v.bus, s, v.showTooltipForObject)
			ec.SetTextColor(textCol)
			ec.SetTextStyle(msgStyle)
			ec.SetContent(e.Platform, rawText, emotes, msgTip, "")
			textBody = ec
		} else {
			msgLine := strings.ReplaceAll(strings.TrimSpace(rawText), "\n", " ")
			if msgLine == "" {
				msgLine = fmt.Sprintf("(%s event)", e.Kind)
			}
			msgLbl := v.newWrappedCellLabel(msgLine, msgTip, msgStyle)
			msgLbl.SetTextColor(textCol)
			textBody = msgLbl
		}
	} else {
		if v.showOriginalByID == nil {
			v.showOriginalByID = make(map[string]bool)
		}
		showOrig := v.showOriginalByID[e.ID]

		srcLang := e.SourceLang
		if srcLang == "" {
			srcLang = "auto"
		}
		langName := translate.LanguageName(srcLang)
		targetLang := "en"
		if v.session != nil {
			if cfg := v.session.ConfigSnapshot(); cfg != nil {
				targetLang = config.NormalizeTranslationTargetLang(cfg.Translation.TargetLang)
			}
		}

		entryID := e.ID
		entryCopy := e
		toggleTap := func() {
			v.ToggleEntryTranslationView(entryID, entryCopy)
		}

		if showOrig {
			tip := fmt.Sprintf("Showing original %s (%s) • Click to show translation: %s", langName, srcLang, e.TranslatedText)
			if strings.EqualFold(e.Kind, "stt") {
				tip = fmt.Sprintf("Showing original voice transcript (%s) • Click to show translation: %s", langName, e.TranslatedText)
			}
			leadingPills = append(leadingPills, v.newHoverStatusPill("Original", badgeSlate, tip, toggleTap))
			if len(emotes) > 0 {
				ec := newScaledEmoteMessageCellWithBus(v.effectiveEmoteCache(), v.bus, s, v.showTooltipForObject)
				ec.SetTextColor(textCol)
				ec.SetTextStyle(msgStyle)
				ec.SetContent(e.Platform, rawText, emotes, tip, "")
				textBody = ec
			} else {
				origLine := strings.ReplaceAll(strings.TrimSpace(rawText), "\n", " ")
				origLbl := v.newWrappedCellLabel(origLine, tip, msgStyle)
				origLbl.SetTextColor(textCol)
				textBody = origLbl
			}
		} else {
			tip := fmt.Sprintf("Translated from %s (%s → %s) • Click to show original: %s", langName, srcLang, targetLang, rawText)
			transTag := "Translated"
			if strings.EqualFold(e.Kind, "stt") {
				tip = fmt.Sprintf("Voice subtitle translation (%s) • Click to show original: %s", langName, rawText)
			} else if srcLang != "" && !strings.EqualFold(srcLang, "auto") {
				transTag = fmt.Sprintf("%s→%s", strings.ToUpper(srcLang), strings.ToUpper(targetLang))
			}
			leadingPills = append(leadingPills, v.newHoverStatusPill(transTag, badgeSlate, tip, toggleTap))
			transLine := strings.ReplaceAll(strings.TrimSpace(e.TranslatedText), "\n", " ")
			transLbl := v.newWrappedCellLabel(transLine, tip, fyne.TextStyle{Italic: true})
			transLbl.SetTextColor(transCol)
			textBody = transLbl
		}
	}

	if len(leadingPills) > 0 {
		padS := chatPaddingScale(s)
		padL := chatBaseInnerPadding() * padS
		pillSlot := newPaddingBox(padL, 3*padS, 2*padS, 0, container.NewVBox(container.NewHBox(leadingPills...)))
		return container.New(&msgPillBodyLayout{scale: s}, pillSlot, textBody)
	}
	return textBody
}

// ToggleEntryTranslationView flips a translated log row between italicized translated text and original text.
func (v *LogsView) ToggleEntryTranslationView(entryID string, _ eventlog.Entry) {
	if entryID == "" {
		return
	}
	v.bus.RunUI(func() {
		if v.showOriginalByID == nil {
			v.showOriginalByID = make(map[string]bool)
		}
		v.showOriginalByID[entryID] = !v.showOriginalByID[entryID]
		delete(v.heightCache, entryID)
		if idx, ok := v.entryDisplayIdx[entryID]; ok && v.listWidget != nil {
			v.listWidget.RefreshItem(idx)
			v.updateVisibleEmotes()
			return
		}
		v.renderEntriesUI()
	})
}

// IsShowingOriginalText reports whether the given log entry ID is currently toggled to display original text.
func (v *LogsView) IsShowingOriginalText(entryID string) bool {
	if v == nil {
		return false
	}
	var result bool
	v.bus.RunUI(func() {
		result = v.showOriginalByID[entryID]
	})
	return result
}

func (v *LogsView) showAssignVoiceDialog(platform, username string) {
	if v.session == nil {
		return
	}
	showQuickAssignDialog(v.window, v.session, platform, username, func(p, u string) {
		if v.onAssignVoice != nil {
			v.onAssignVoice(p, u)
		}
		if v.session.EventLogger() != nil && v.session.EventLogger().IsEnabled() {
			v.RefreshQuery()
		} else {
			v.renderEntries()
		}
	}, v.onStatus)
}
