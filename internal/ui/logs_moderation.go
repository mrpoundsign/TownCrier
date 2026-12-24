package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image/color"
	"net/url"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
)

type heldQueueRowData struct {
	idx     int
	ev      twitch.AutoModHoldEvent
	pending bool
	scale   float32
}

type heldQueueRowWidget struct {
	widget.BaseWidget
	root    *fyne.Container
	rowBg   *canvas.Rectangle
	btns    []*widget.Button
	pending bool
	scale   float32
	sig     string
}

func heldQueueItemSig(d heldQueueRowData) string {
	return fmt.Sprintf("%.2f|%q|%q|%q|%q", d.scale, d.ev.UserName, d.ev.UserLogin, d.ev.Reason, d.ev.Text)
}

func (w *heldQueueRowWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(w.root)
}

func (v *LogsView) buildHeldQueueBanner() *fyne.Container {
	v.heldQueueHeaderLbl = widget.NewLabelWithStyle(
		"HELD FOR REVIEW (0) — Oldest at Top (FIFO)",
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)

	v.heldQueueItemsBox = container.NewVBox()
	v.heldQueueKeyed = NewKeyedContainer(
		v.heldQueueItemsBox,
		func(_ string, d heldQueueRowData) fyne.CanvasObject {
			return v.buildHeldQueueRowWidget(d)
		},
		func(obj fyne.CanvasObject, _ string, d heldQueueRowData) {
			rw, ok := obj.(*heldQueueRowWidget)
			if !ok {
				return
			}
			itemSig := heldQueueItemSig(d)
			if rw.sig != itemSig {
				rebuilt := v.buildHeldQueueRowWidget(d)
				rw.root.Objects = rebuilt.root.Objects
				rw.rowBg = rebuilt.rowBg
				rw.btns = rebuilt.btns
				rw.pending = rebuilt.pending
				rw.scale = rebuilt.scale
				rw.sig = itemSig
				rw.root.Refresh()
				return
			}
			var rowBgColor color.Color = color.NRGBA{R: 0x29, G: 0x17, B: 0x08, A: 0xFF}
			if d.idx%2 == 1 {
				rowBgColor = color.NRGBA{R: 0x33, G: 0x1B, B: 0x08, A: 0xFF}
			}
			if rw.rowBg.FillColor != rowBgColor {
				rw.rowBg.FillColor = rowBgColor
				rw.rowBg.Refresh()
			}
			if rw.pending != d.pending {
				rw.pending = d.pending
				for _, b := range rw.btns {
					if b == nil {
						continue
					}
					if d.pending {
						b.Disable()
					} else {
						b.Enable()
					}
				}
			}
		},
	)

	v.heldQueueToggleBtn = widget.NewButton("v Collapse", func() {
		v.bus.RunUI(func() {
			v.heldQueueExpanded = !v.heldQueueExpanded
			if v.heldQueueExpanded {
				v.heldQueueToggleBtn.SetText("v Collapse")
				if v.heldQueueItemsBox != nil {
					v.heldQueueItemsBox.Show()
				}
			} else {
				v.heldQueueToggleBtn.SetText("> Expand")
				if v.heldQueueItemsBox != nil {
					v.heldQueueItemsBox.Hide()
				}
			}
			if v.heldQueueContainer != nil {
				v.heldQueueContainer.Refresh()
			}
			if v.chatPanelThemeOverride != nil {
				v.chatPanelThemeOverride.Refresh()
			}
		})
	})

	headerBg := canvas.NewRectangle(color.NRGBA{R: 0x3B, G: 0x1D, B: 0x06, A: 0xFF})
	headerBorder := canvas.NewRectangle(color.NRGBA{R: 0xB4, G: 0x53, B: 0x09, A: 0xFF})
	headerBorder.SetMinSize(fyne.NewSize(1, 1))

	headerRow := container.NewStack(
		headerBg,
		container.NewBorder(
			nil,
			headerBorder,
			nil,
			container.NewPadded(v.heldQueueToggleBtn),
			container.NewPadded(v.heldQueueHeaderLbl),
		),
	)

	outerBg := canvas.NewRectangle(color.NRGBA{R: 0x22, G: 0x13, B: 0x07, A: 0xFF})
	bottomAccent := canvas.NewRectangle(color.NRGBA{R: 0xD9, G: 0x77, B: 0x06, A: 0xFF})
	bottomAccent.SetMinSize(fyne.NewSize(1, 2))

	box := container.NewStack(
		outerBg,
		container.NewBorder(
			headerRow,
			bottomAccent,
			nil,
			nil,
			v.heldQueueItemsBox,
		),
	)
	box.Hide()
	return box
}

func (v *LogsView) renderHeldQueue() {
	if v == nil {
		return
	}
	v.bus.RunUI(func() {
		v.renderHeldQueueUI()
	})
}

func (v *LogsView) setHeldMessagePending(msgID string, pending bool) {
	if v == nil || msgID == "" {
		return
	}
	v.bus.RunUI(func() {
		if pending {
			if v.heldPending == nil {
				v.heldPending = make(map[string]struct{})
			}
			v.heldPending[msgID] = struct{}{}
		} else {
			delete(v.heldPending, msgID)
		}
	})
}

func (v *LogsView) isHeldMessagePending(msgID string) bool {
	if v == nil || msgID == "" {
		return false
	}
	_, ok := v.heldPending[msgID]
	return ok
}

func heldQueueSignature(held []twitch.AutoModHoldEvent, scale float32, isPending func(string) bool) string {
	if len(held) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%.2f|%d", scale, len(held))
	for _, ev := range held {
		b.WriteByte('|')
		b.WriteString(ev.MessageID)
		b.WriteByte(':')
		b.WriteString(ev.Status)
		b.WriteByte(':')
		if isPending != nil && isPending(ev.MessageID) {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
		b.WriteByte(':')
		b.WriteString(ev.UserName)
		b.WriteByte(':')
		b.WriteString(ev.Reason)
		b.WriteByte(':')
		b.WriteString(ev.Text)
	}
	return b.String()
}

func (v *LogsView) renderHeldQueueUI() {
	if v.closed || v.heldQueueContainer == nil || v.heldQueueItemsBox == nil || v.heldQueueHeaderLbl == nil {
		return
	}

	var held []twitch.AutoModHoldEvent
	if v.session != nil {
		held = v.session.HeldMessages()
	}

	scale := v.chatScaleFactor()
	sig := heldQueueSignature(held, scale, v.isHeldMessagePending)
	wantVisible := len(held) > 0
	if sig == v.heldQueueSig && v.heldQueueContainer.Visible() == wantVisible && (!wantVisible || v.heldQueueItemsBox.Visible() == v.heldQueueExpanded) {
		return
	}
	v.heldQueueSig = sig

	if !wantVisible {
		if v.heldQueueKeyed != nil {
			v.heldQueueKeyed.Reconcile(nil)
		} else {
			v.heldQueueItemsBox.Objects = nil
		}
		v.heldQueueContainer.Hide()
		v.heldQueueContainer.Refresh()
		if v.chatPanelThemeOverride != nil {
			v.chatPanelThemeOverride.Refresh()
		}
		return
	}

	v.heldQueueHeaderLbl.SetText(fmt.Sprintf("HELD FOR REVIEW (%d) — Oldest at Top (FIFO)", len(held)))

	rows := make([]KeyedItem[string, heldQueueRowData], len(held))
	for i, ev := range held {
		rows[i] = KeyedItem[string, heldQueueRowData]{
			Key: ev.MessageID,
			Data: heldQueueRowData{
				idx:     i,
				ev:      ev,
				pending: v.isHeldMessagePending(ev.MessageID),
				scale:   scale,
			},
		}
	}
	if v.heldQueueKeyed != nil {
		v.heldQueueKeyed.Reconcile(rows)
	}

	if v.heldQueueExpanded {
		v.heldQueueItemsBox.Show()
	} else {
		v.heldQueueItemsBox.Hide()
	}

	v.heldQueueContainer.Show()
	v.heldQueueContainer.Refresh()
	if v.chatPanelThemeOverride != nil {
		v.chatPanelThemeOverride.Refresh()
	}
}

func (v *LogsView) buildHeldQueueRowWidget(d heldQueueRowData) *heldQueueRowWidget {
	ev := d.ev
	s := d.scale
	icS := chatIconScale(s)
	iconSz := fyne.NewSize(18*icS, 18*icS)

	ts := ev.HeldAt
	if ts.IsZero() {
		ts = time.Now()
	}
	timeLbl := v.newTimeCellLabel(ts.Local().Format("15:04:05"), "Held at "+ts.Local().Format("2006-01-02 15:04:05"))

	platIcon := v.newHoverIcon(resPlatformTwitch, iconSz, "Service: Twitch AutoMod", nil)
	shieldIcon := v.newHoverIcon(resFilterHeld, iconSz, "Held for Review: "+ev.Reason, nil)

	displayName := ev.UserName
	if displayName == "" {
		displayName = ev.UserLogin
	}
	if displayName == "" {
		displayName = "unknown"
	}
	reasonText := ev.Reason
	if reasonText == "" {
		reasonText = "AutoMod"
	}

	userSummary := fmt.Sprintf("@%s [%s]", displayName, reasonText)
	userLbl := v.newHoverCellLabel(userSummary, "Held message from @"+displayName+" ("+reasonText+")", fyne.TextStyle{Bold: true})

	metaIcons := container.NewHBox(timeLbl, container.NewCenter(platIcon), container.NewCenter(shieldIcon))

	msgLine := strings.ReplaceAll(strings.TrimSpace(ev.Text), "\n", " ")
	msgLbl := v.newWrappedCellLabel(msgLine, "Held Text: "+msgLine, fyne.TextStyle{})

	actionsBox, btns := v.heldQueueActionButtons(ev, d.pending)

	var rowBgColor color.Color = color.NRGBA{R: 0x29, G: 0x17, B: 0x08, A: 0xFF}
	if d.idx%2 == 1 {
		rowBgColor = color.NRGBA{R: 0x33, G: 0x1B, B: 0x08, A: 0xFF}
	}
	rowBg := canvas.NewRectangle(rowBgColor)
	divider := canvas.NewRectangle(color.NRGBA{R: 0x78, G: 0x35, B: 0x0F, A: 0x88})
	divider.SetMinSize(fyne.NewSize(1, 1))

	headerLine := container.NewBorder(nil, nil, metaIcons, actionsBox, userLbl)
	rowContent := container.NewVBox(headerLine, msgLbl)
	root := container.NewStack(
		rowBg,
		container.NewBorder(nil, divider, nil, nil, container.NewPadded(rowContent)),
	)
	rw := &heldQueueRowWidget{
		root:    root,
		rowBg:   rowBg,
		btns:    btns,
		pending: d.pending,
		scale:   s,
		sig:     heldQueueItemSig(d),
	}
	rw.ExtendBaseWidget(rw)
	return rw
}

// heldQueueActionButtons builds the 4 action buttons for a Held-for-Review queue item:
// [0] Allow | [1] Deny | [2] Deny & Timeout | [3] Deny & Ban
func (v *LogsView) heldQueueActionButtons(ev twitch.AutoModHoldEvent, pending bool) (*fyne.Container, []*widget.Button) {
	evCopy := ev
	var allowBtn, denyBtn, toBtn, banBtn *widget.Button
	allBtns := func() []*widget.Button {
		return []*widget.Button{allowBtn, denyBtn, toBtn, banBtn}
	}

	allowBtn = widget.NewButton("Allow", func() {
		v.resolveHeldMessage(evCopy, "ALLOW", allBtns()...)
	})
	allowBtn.Importance = widget.SuccessImportance

	denyBtn = widget.NewButton("Deny", func() {
		v.resolveHeldMessage(evCopy, "DENY", allBtns()...)
	})
	denyBtn.Importance = widget.DangerImportance

	toBtn = widget.NewButtonWithIcon("", resIconClock, func() {
		v.confirmHeldTimeoutUser(evCopy)
	})
	toBtn.Importance = widget.MediumImportance

	banBtn = widget.NewButtonWithIcon("", resIconBan, func() {
		v.confirmHeldBanUser(evCopy)
	})
	banBtn.Importance = widget.DangerImportance

	btns := allBtns()
	if pending {
		for _, b := range btns {
			if b != nil {
				b.Disable()
			}
		}
	}

	return container.NewCenter(container.NewHBox(allowBtn, denyBtn, toBtn, banBtn)), btns
}

func (v *LogsView) handleModActionDoneUI(e logsModActionDoneEvent) {
	if v.isClosed() {
		return
	}
	if e.msgID != "" {
		delete(v.heldPending, e.msgID)
	}
	for _, b := range e.reenableBtns {
		if b != nil {
			b.Enable()
		}
	}
	if e.statusMsg != "" && v.onStatus != nil {
		v.onStatus(e.statusMsg)
	}
	if e.hideToast {
		v.hideErrorToastUI()
	}
	if e.refreshHeld {
		v.renderHeldQueueUI()
	}
	if e.refreshQuery {
		v.refreshQueryUI()
	}
	if e.toastTitle != "" && e.toastReason != "" {
		v.showErrorToastWithTitle(e.toastTitle, e.toastReason)
	}
}

func (v *LogsView) resolveHeldMessage(ev twitch.AutoModHoldEvent, action string, btns ...*widget.Button) {
	if v.session == nil {
		return
	}
	v.bus.RunUI(func() {
		if v.heldPending == nil {
			v.heldPending = make(map[string]struct{})
		}
		v.heldPending[ev.MessageID] = struct{}{}
		v.renderHeldQueueUI()
		for _, b := range btns {
			if b != nil {
				b.Disable()
			}
		}
		uName := ev.UserName
		if uName == "" {
			uName = ev.UserLogin
		}
		sess := v.session
		btnsCopy := slices.Clone(btns)
		run := func(ctx context.Context) UIEvent {
			err := sess.ResolveHeldMessage(ctx, ev.MessageID, action)
			if err != nil {
				if errors.Is(err, twitch.ErrAutoModMessageNotFound) {
					msg := fmt.Sprintf("Held message from @%s already expired or was resolved on Twitch.", uName)
					return logsModActionDoneEvent{
						view:         v,
						msgID:        ev.MessageID,
						statusMsg:    msg,
						toastTitle:   "Held message expired",
						toastReason:  msg,
						refreshHeld:  true,
						refreshQuery: true,
					}
				}
				msg := fmt.Sprintf("AutoMod %s failed for @%s: %v", action, uName, err)
				return logsModActionDoneEvent{
					view:         v,
					msgID:        ev.MessageID,
					statusMsg:    "Warning: " + msg,
					toastTitle:   "AutoMod action failed",
					toastReason:  msg,
					refreshHeld:  true,
					reenableBtns: btnsCopy,
				}
			}
			status := fmt.Sprintf("Denied held message from @%s.", uName)
			if strings.EqualFold(action, "ALLOW") {
				status = fmt.Sprintf("Approved held message from @%s.", uName)
			}
			return logsModActionDoneEvent{
				view:         v,
				msgID:        ev.MessageID,
				statusMsg:    status,
				hideToast:    true,
				refreshHeld:  true,
				refreshQuery: true,
			}
		}
		if v.tasks != nil {
			v.tasks.Run(run)
		} else {
			v.handleModActionDoneUI(run(context.Background()).(logsModActionDoneEvent))
		}
	})
}

func (v *LogsView) toggleMuteUserTTS(e eventlog.Entry) {
	if v.session == nil {
		return
	}
	v.bus.RunUI(func() {
		uName := e.UserName
		if uName == "" {
			uName = e.DisplayName
		}
		muted, err := v.session.ToggleLocalMuteUserTTS(e.Platform, e.UserID, uName)
		if err != nil {
			v.setStatus("Warning: Failed to update local TTS mute: " + err.Error())
			return
		}
		if muted {
			v.setStatus(fmt.Sprintf("Muted @%s in local TTS only (queued speech purged).", uName))
		} else {
			v.setStatus(fmt.Sprintf("Unmuted @%s in local TTS.", uName))
		}
		v.renderEntriesUI()
	})
}

func modPlatformDisplayName(platform string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "youtube":
		return "YouTube"
	case "kick":
		return "Kick"
	case "tiktok":
		return "TikTok"
	default:
		return "Twitch"
	}
}

func (v *LogsView) confirmDeleteMessage(e eventlog.Entry) {
	if v.window == nil || v.session == nil {
		return
	}
	uName := e.DisplayName
	if uName == "" {
		uName = e.UserName
	}
	platName := modPlatformDisplayName(e.Platform)
	preview := strings.TrimSpace(e.RawText)
	if len(preview) > 140 {
		preview = preview[:140] + "…"
	}

	infoLbl := widget.NewLabel(fmt.Sprintf("Delete message from @%s on %s and immediately abort/purge it from the TTS speech queue?", uName, platName))
	infoLbl.Wrapping = fyne.TextWrapWord

	quoteLbl := widget.NewLabelWithStyle(fmt.Sprintf("“%s”", preview), fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	quoteLbl.Wrapping = fyne.TextWrapWord

	body := container.NewVBox(infoLbl, widget.NewSeparator(), quoteLbl)
	d := dialog.NewCustomConfirm("Delete Chat Message", "Delete Message", "Cancel", container.NewPadded(body), func(ok bool) {
		if !ok {
			return
		}
		sess := v.session
		run := func(ctx context.Context) UIEvent {
			if err := sess.ModerateDeleteMessage(ctx, e); err != nil {
				return logsModActionDoneEvent{
					view:      v,
					statusMsg: fmt.Sprintf("Warning: Failed to delete message from @%s: %v", uName, err),
				}
			}
			return logsModActionDoneEvent{
				view:         v,
				statusMsg:    fmt.Sprintf("Deleted message from @%s and purged from TTS.", uName),
				refreshQuery: true,
			}
		}
		if v.tasks != nil {
			v.tasks.Run(run)
		} else {
			v.handleModActionDoneUI(run(context.Background()).(logsModActionDoneEvent))
		}
	}, v.window)
	d.Resize(fyne.NewSize(460, 220))
	d.Show()
}

func (v *LogsView) confirmTimeoutUser(e eventlog.Entry) {
	v.showTimeoutDialog(e, nil)
}

func (v *LogsView) confirmHeldTimeoutUser(ev twitch.AutoModHoldEvent) {
	entry := eventlog.Entry{
		ID:          "held-" + ev.MessageID,
		Platform:    "twitch",
		Channel:     ev.Channel,
		UserID:      ev.UserID,
		UserName:    ev.UserLogin,
		DisplayName: ev.UserName,
		RawText:     ev.Text,
	}
	v.showTimeoutDialog(entry, &ev)
}

func (v *LogsView) showTimeoutDialog(e eventlog.Entry, heldEv *twitch.AutoModHoldEvent) {
	if v.window == nil || v.session == nil {
		return
	}
	uName := e.DisplayName
	if uName == "" {
		uName = e.UserName
	}

	selectedSec := 600 // default 10m
	type durPreset struct {
		label string
		sec   int
	}
	presets := []durPreset{
		{"1m", 60},
		{"5m", 300},
		{"10m", 600},
		{"1h", 3600},
		{"24h", 86400},
	}

	var presetBtns []*widget.Button
	updateBtnStyles := func() {
		for i, p := range presets {
			if p.sec == selectedSec {
				presetBtns[i].Importance = widget.HighImportance
			} else {
				presetBtns[i].Importance = widget.MediumImportance
			}
			presetBtns[i].Refresh()
		}
	}

	btnObjs := make([]fyne.CanvasObject, 0, len(presets))
	for _, p := range presets {
		pr := p
		btn := widget.NewButton(pr.label, func() {
			selectedSec = pr.sec
			updateBtnStyles()
		})
		presetBtns = append(presetBtns, btn)
		btnObjs = append(btnObjs, btn)
	}
	updateBtnStyles()

	reasonEntry := widget.NewEntry()
	reasonEntry.SetPlaceHolder("Optional timeout reason...")

	platName := modPlatformDisplayName(e.Platform)
	desc := fmt.Sprintf("Timeout @%s on %s and purge all queued TTS messages from this user:", uName, platName)
	if heldEv != nil {
		desc = fmt.Sprintf("Deny held message and timeout @%s on %s:", uName, platName)
	}
	descLbl := widget.NewLabel(desc)
	descLbl.Wrapping = fyne.TextWrapWord

	preview := strings.TrimSpace(e.RawText)
	if len(preview) > 140 {
		preview = preview[:140] + "…"
	}
	quoteLbl := widget.NewLabelWithStyle(fmt.Sprintf("Offending message: “%s”", preview), fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	quoteLbl.Wrapping = fyne.TextWrapWord

	durRow := container.NewBorder(nil, nil, widget.NewLabelWithStyle("Duration:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), nil, container.NewGridWithColumns(len(presets), btnObjs...))
	reasonRow := container.NewBorder(nil, nil, widget.NewLabelWithStyle("Reason:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), nil, reasonEntry)

	body := container.NewVBox(
		descLbl,
		quoteLbl,
		widget.NewSeparator(),
		durRow,
		reasonRow,
	)

	d := dialog.NewCustomConfirm("Timeout User — @"+uName, "Timeout User", "Cancel", container.NewPadded(body), func(ok bool) {
		if !ok {
			return
		}
		dur := selectedSec
		reason := strings.TrimSpace(reasonEntry.Text)
		sess := v.session
		run := func(ctx context.Context) UIEvent {
			if heldEv != nil {
				_ = sess.ResolveHeldMessage(ctx, heldEv.MessageID, "DENY")
			}
			if err := sess.ModerateTimeoutUser(ctx, e, dur, reason); err != nil {
				msg := fmt.Sprintf("Failed to timeout @%s: %v", uName, err)
				return logsModActionDoneEvent{
					view:        v,
					statusMsg:   "Warning: " + msg,
					toastTitle:  "Timeout failed",
					toastReason: msg,
					refreshHeld: true,
				}
			}
			return logsModActionDoneEvent{
				view:         v,
				statusMsg:    fmt.Sprintf("Timed out @%s for %ds and purged queued TTS.", uName, dur),
				refreshHeld:  true,
				refreshQuery: true,
			}
		}
		if v.tasks != nil {
			v.tasks.Run(run)
		} else {
			v.handleModActionDoneUI(run(context.Background()).(logsModActionDoneEvent))
		}
	}, v.window)
	d.Resize(fyne.NewSize(500, 290))
	d.Show()
}

func (v *LogsView) confirmBanUser(e eventlog.Entry) {
	v.showBanDialog(e, nil)
}

func (v *LogsView) confirmHeldBanUser(ev twitch.AutoModHoldEvent) {
	entry := eventlog.Entry{
		ID:          "held-" + ev.MessageID,
		Platform:    "twitch",
		Channel:     ev.Channel,
		UserID:      ev.UserID,
		UserName:    ev.UserLogin,
		DisplayName: ev.UserName,
		RawText:     ev.Text,
	}
	v.showBanDialog(entry, &ev)
}

func (v *LogsView) showBanDialog(e eventlog.Entry, heldEv *twitch.AutoModHoldEvent) {
	if v.window == nil || v.session == nil {
		return
	}
	uName := e.DisplayName
	if uName == "" {
		uName = e.UserName
	}

	reasonEntry := widget.NewEntry()
	reasonEntry.SetPlaceHolder("Optional ban reason...")

	platName := modPlatformDisplayName(e.Platform)
	desc := fmt.Sprintf("Permanently ban @%s from %s chat, purge their queued TTS speech, and mark them Ignored in TownCrier?", uName, platName)
	if heldEv != nil {
		desc = fmt.Sprintf("Deny held message, permanently ban @%s from %s chat, and mark them Ignored in TownCrier?", uName, platName)
	}
	descLbl := widget.NewLabel(desc)
	descLbl.Wrapping = fyne.TextWrapWord

	preview := strings.TrimSpace(e.RawText)
	if len(preview) > 140 {
		preview = preview[:140] + "…"
	}
	quoteLbl := widget.NewLabelWithStyle(fmt.Sprintf("Offending message: “%s”", preview), fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	quoteLbl.Wrapping = fyne.TextWrapWord

	reasonRow := container.NewBorder(nil, nil, widget.NewLabelWithStyle("Reason:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), nil, reasonEntry)

	body := container.NewVBox(
		descLbl,
		quoteLbl,
		widget.NewSeparator(),
		reasonRow,
	)

	d := dialog.NewCustomConfirm("Permanently Ban User — @"+uName, "Ban User", "Cancel", container.NewPadded(body), func(ok bool) {
		if !ok {
			return
		}
		reason := strings.TrimSpace(reasonEntry.Text)
		sess := v.session
		run := func(ctx context.Context) UIEvent {
			if heldEv != nil {
				_ = sess.ResolveHeldMessage(ctx, heldEv.MessageID, "DENY")
			}
			if err := sess.ModerateBanUser(ctx, e, reason); err != nil {
				msg := fmt.Sprintf("Failed to ban @%s: %v", uName, err)
				return logsModActionDoneEvent{
					view:        v,
					statusMsg:   "Warning: " + msg,
					toastTitle:  "Ban failed",
					toastReason: msg,
					refreshHeld: true,
				}
			}
			return logsModActionDoneEvent{
				view:         v,
				statusMsg:    fmt.Sprintf("Permanently banned @%s and muted in TTS.", uName),
				refreshHeld:  true,
				refreshQuery: true,
			}
		}
		if v.tasks != nil {
			v.tasks.Run(run)
		} else {
			v.handleModActionDoneUI(run(context.Background()).(logsModActionDoneEvent))
		}
	}, v.window)
	d.Resize(fyne.NewSize(500, 260))
	d.Show()
}

// canModeratePlatform reports whether platform moderation (Delete, Timeout, Ban) is currently active
// for the given service, along with a human-readable explanation when unavailable.
func (v *LogsView) canModeratePlatform(plat string) (bool, string) {
	switch strings.ToLower(strings.TrimSpace(plat)) {
	case "twitch":
		if v.session != nil && v.session.TwitchOAuth() != nil && v.session.TwitchOAuth().HasToken() {
			return true, ""
		}
		return false, "Connect Twitch OAuth in Settings to enable Delete, Timeout, and Ban."
	case "youtube":
		if v.session != nil && v.session.YouTubeOAuth() != nil && v.session.YouTubeOAuth().HasToken() {
			return true, ""
		}
		return false, "Connect YouTube OAuth in Settings to enable Delete, Timeout, and Ban."
	case "kick":
		if v.session != nil && v.session.KickOAuth() != nil && v.session.KickOAuth().HasToken() {
			return true, ""
		}
		return false, "Connect Kick OAuth in Settings to enable Delete, Timeout, and Ban."
	case "tiktok":
		return false, "Platform moderation (Delete / Timeout / Ban) is unavailable on TikTok. Local TTS Mute & Voice Overrides stay active."
	default:
		return false, "Platform moderation is unavailable for this service."
	}
}

func entryMatchesChatter(cand, target eventlog.Entry) bool {
	if !strings.EqualFold(strings.TrimSpace(cand.Platform), strings.TrimSpace(target.Platform)) {
		return false
	}
	if cand.Kind == "moderation" || cand.Kind == "stt" {
		return false
	}
	if target.UserID != "" && cand.UserID != "" {
		return cand.UserID == target.UserID
	}
	tUser := strings.TrimSpace(target.UserName)
	if tUser != "" && cand.UserName != "" && strings.EqualFold(cand.UserName, tUser) {
		return true
	}
	tDisp := strings.TrimSpace(target.DisplayName)
	return tDisp != "" && cand.DisplayName != "" && strings.EqualFold(cand.DisplayName, tDisp)
}

// loadRecentUserEntries returns up to limit recent messages/events from the chatter,
// newest first, merging persistent event logs with in-memory feed entries.
func (v *LogsView) loadRecentUserEntries(e eventlog.Entry, limit int) []eventlog.Entry {
	if limit <= 0 {
		limit = 15
	}
	seen := make(map[string]struct{})
	out := make([]eventlog.Entry, 0, limit)
	addIfNew := func(cand eventlog.Entry) {
		if !entryMatchesChatter(cand, e) {
			return
		}
		key := cand.ID
		if key == "" {
			key = fmt.Sprintf("%s|%d|%s", cand.Platform, cand.CreatedAt.UnixNano(), cand.RawText)
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, cand)
	}

	if v.session != nil && v.session.EventLogger() != nil && v.session.EventLogger().IsEnabled() {
		queryKey := strings.TrimSpace(e.UserName)
		if queryKey == "" {
			queryKey = strings.TrimSpace(e.DisplayName)
		}
		if queryKey != "" {
			res, err := v.session.EventLogger().Query(context.Background(), eventlog.QueryFilter{
				Platform:    e.Platform,
				UserQuery:   queryKey,
				Limit:       limit * 3,
				SkipSummary: true,
			})
			if err == nil && res != nil {
				for _, item := range res.Entries {
					addIfNew(item)
				}
			}
		}
	}

	for _, item := range v.entries {
		addIfNew(item)
	}
	addIfNew(e)

	slices.SortStableFunc(out, func(a, b eventlog.Entry) int {
		if a.CreatedAt.Equal(b.CreatedAt) {
			return cmp.Compare(b.ID, a.ID)
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		return 1
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (v *LogsView) showUserModerationModal(e eventlog.Entry) {
	_ = v.openUserModerationModal(e)
}

func (v *LogsView) userHistoryStatusBadge(rowEntry eventlog.Entry, activeID string) fyne.CanvasObject {
	if rowEntry.ID != "" && activeID != "" && rowEntry.ID == activeID {
		return NewBadgePill("Speaking", badgeEmerald)
	}
	switch rowEntry.Outcome {
	case eventlog.OutcomeQueued:
		return NewBadgePill("Queued", badgeSky)
	case eventlog.OutcomeDroppedPanic, eventlog.OutcomeDroppedModeration:
		return NewBadgePill("Muted", badgeRose)
	case eventlog.OutcomeDroppedStale,
		eventlog.OutcomeSkipped,
		eventlog.OutcomeErrorTTS,
		eventlog.OutcomeTTSDisabled,
		eventlog.OutcomeDroppedBot,
		eventlog.OutcomeDroppedBotCommand,
		eventlog.OutcomeDroppedReadRules,
		eventlog.OutcomeDroppedDisabled,
		eventlog.OutcomeDroppedThreshold,
		eventlog.OutcomeDroppedSanitized:
		lbl := canvas.NewText("Filtered", colorDisabledSlate)
		lbl.TextSize = 12
		return container.NewCenter(lbl)
	default:
		if !rowEntry.PassedFilters {
			lbl := canvas.NewText("Filtered", colorDisabledSlate)
			lbl.TextSize = 12
			return container.NewCenter(lbl)
		}
		lbl := canvas.NewText("Spoken", colorDisabledSlate)
		lbl.TextSize = 12
		return container.NewCenter(lbl)
	}
}

type modalPopUpDialog struct {
	popup    *widget.PopUp
	closeBtn *widget.Button
	onClosed func()
}

var _ dialog.Dialog = (*modalPopUpDialog)(nil)

func (d *modalPopUpDialog) Show() {
	d.popup.Show()
}

func (d *modalPopUpDialog) Hide() {
	d.popup.Hide()
	if d.onClosed != nil {
		d.onClosed()
	}
}

func (d *modalPopUpDialog) SetDismissText(label string) {
	if d.closeBtn != nil {
		d.closeBtn.SetText(label)
	}
}

func (d *modalPopUpDialog) SetOnClosed(closed func()) {
	d.onClosed = closed
}

func (d *modalPopUpDialog) Refresh() {
	d.popup.Refresh()
}

func (d *modalPopUpDialog) Resize(size fyne.Size) {
	d.popup.Resize(size)
}

func (d *modalPopUpDialog) MinSize() fyne.Size {
	return d.popup.MinSize()
}

func (d *modalPopUpDialog) Dismiss() {
	d.Hide()
}

func (v *LogsView) openUserModerationModal(e eventlog.Entry) dialog.Dialog {
	if v.window == nil {
		return nil
	}

	var dlg dialog.Dialog
	hideModal := func() {
		if dlg != nil {
			dlg.Hide()
		}
	}

	displayName := e.DisplayName
	if displayName == "" {
		displayName = e.UserName
	}
	if displayName == "" {
		displayName = "Viewer"
	}
	uName := e.UserName
	if uName == "" {
		uName = e.DisplayName
	}

	// Identity Header
	platRes, _ := entryPlatformIconAndTip(e)
	platImg := &canvas.Image{FillMode: canvas.ImageFillContain}
	platImg.SetMinSize(fyne.NewSize(24, 24))
	bindCachedSVGImage(platImg, platRes, fyne.NewSize(24, 24), platImg)

	nameTxt := canvas.NewText(displayName, colorChromeWhite)
	nameTxt.TextStyle = fyne.TextStyle{Bold: true}
	nameTxt.TextSize = 17

	nameRowObjs := []fyne.CanvasObject{container.NewCenter(platImg), nameTxt}
	for _, ri := range v.userRoleIconsAtScale(e, 1.0) {
		nameRowObjs = append(nameRowObjs, container.NewCenter(ri))
	}

	metaParts := make([]string, 0, 2)
	if uName != "" {
		metaParts = append(metaParts, "@"+uName)
	}
	metaParts = append(metaParts, modPlatformDisplayName(e.Platform))
	metaTxt := canvas.NewText(strings.Join(metaParts, "  •  "), color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0xFF})
	metaTxt.TextSize = 12.5

	identityLeft := container.NewVBox(
		container.NewHBox(nameRowObjs...),
		metaTxt,
	)

	profURL := platform.ProfileURL(e.Platform, uName, e.UserID)
	profileBtn := widget.NewButtonWithIcon("Open Profile", resIconExternalLink, func() {
		if u, err := url.Parse(profURL); err == nil {
			_ = openExternalURL(u)
		}
	})
	profileBtn.Importance = widget.MediumImportance
	if profURL == "" {
		profileBtn.Disable()
	}

	topCloseBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), hideModal)
	topCloseBtn.Importance = widget.LowImportance
	headerRight := container.NewCenter(container.NewHBox(profileBtn, topCloseBtn))
	headerRow := NewRowCard(container.NewBorder(nil, nil, identityLeft, headerRight, nil))

	// Moderation & TTS Action Bar
	canMod, disabledReason := v.canModeratePlatform(e.Platform)
	entryCopy := e

	timeoutBtn := widget.NewButtonWithIcon("Timeout...", resIconClock, func() {
		v.confirmTimeoutUser(entryCopy)
	})
	timeoutBtn.Importance = widget.MediumImportance
	if !canMod {
		timeoutBtn.Disable()
	}

	ttsStatusSlot := container.NewHBox()
	var muteBtn *widget.Button
	refreshTTSFooter := func() {
		muted := v.session != nil && v.session.IsUserLocallyMutedTTS(e.Platform, e.UserID, uName)
		if muteBtn != nil {
			if muted {
				muteBtn.SetText("Unmute TTS")
				muteBtn.SetIcon(theme.VolumeUpIcon())
			} else {
				muteBtn.SetText("Mute TTS")
				muteBtn.SetIcon(resIconVolumeSlash)
			}
		}
		var pill fyne.CanvasObject
		if muted {
			pill = NewBadgePill("Local TTS: Muted", badgeRose)
		} else {
			pill = NewBadgePill("● Local TTS: Allowed", badgeEmerald)
		}
		footerObjs := []fyne.CanvasObject{pill}
		if v.session != nil {
			if cfg := v.session.ConfigSnapshot(); cfg != nil {
				if vc, ok := config.LookupViewer(cfg.Viewers, e.Platform, e.UserID, uName); ok && vc.Voice != "" {
					vLbl := canvas.NewText("Voice:", color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0xFF})
					vLbl.TextSize = 12.5
					vVal := canvas.NewText(cleanVoiceDisplayName(vc.Voice), colorChromeWhite)
					vVal.TextStyle = fyne.TextStyle{Bold: true}
					vVal.TextSize = 12.5
					footerObjs = append(footerObjs, newPaddingBox(10, 0, 0, 0, container.NewHBox(container.NewCenter(vLbl), container.NewCenter(vVal))))
				}
			}
		}
		ttsStatusSlot.Objects = footerObjs
		ttsStatusSlot.Refresh()
	}

	muteBtn = widget.NewButtonWithIcon("Mute TTS", resIconVolumeSlash, func() {
		v.toggleMuteUserTTS(entryCopy)
		refreshTTSFooter()
	})
	muteBtn.Importance = widget.MediumImportance

	voiceBtn := widget.NewButtonWithIcon("Assign Voice", resIconMic, func() {
		if uName != "" {
			v.showAssignVoiceDialog(e.Platform, uName)
		}
	})
	voiceBtn.Importance = widget.MediumImportance
	if uName == "" {
		voiceBtn.Disable()
	}

	banBtn := widget.NewButtonWithIcon("Ban User...", resIconBan, func() {
		v.confirmBanUser(entryCopy)
	})
	banBtn.Importance = widget.MediumImportance
	if !canMod {
		banBtn.Disable()
	}
	var banCtrl fyne.CanvasObject = banBtn
	if canMod {
		banCtrl = container.NewThemeOverride(banBtn, sharedDangerButtonTheme)
	}

	refreshTTSFooter()

	leftActions := container.NewHBox(
		muteBtn,
		newPaddingBox(6, 0, 0, 0, voiceBtn),
		newPaddingBox(6, 0, 6, 0, widget.NewSeparator()),
		timeoutBtn,
	)
	actionBoxObjs := []fyne.CanvasObject{
		NewSubgroupBox(container.NewBorder(nil, nil, leftActions, banCtrl, layout.NewSpacer())),
	}
	if !canMod && disabledReason != "" {
		actionBoxObjs = append(actionBoxObjs, newPaddingBox(0, 4, 0, 0, NewCalloutBanner(disabledReason, badgeSlate)))
	}
	actionsSection := container.NewVBox(actionBoxObjs...)

	// Recent Chat History
	history := v.loadRecentUserEntries(e, 15)
	activeID := v.activeSpeakingID

	historyBox := container.NewVBox()
	for _, rowEntry := range history {
		re := rowEntry
		tsText := canvas.NewText(re.CreatedAt.Local().Format("15:04:05"), color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF})
		tsText.TextSize = 12.5

		var msgObjs []fyne.CanvasObject
		if alertLbl, alertTone := logAlertBadge(re.Kind); alertLbl != "" {
			msgObjs = append(msgObjs, container.NewCenter(NewBadgePill(alertLbl, alertTone)))
		}
		msgLine := strings.ReplaceAll(strings.TrimSpace(re.RawText), "\n", " ")
		msgStyle := fyne.TextStyle{}
		if strings.TrimSpace(re.TranslatedText) != "" {
			msgLine = strings.ReplaceAll(strings.TrimSpace(re.TranslatedText), "\n", " ")
			msgStyle = fyne.TextStyle{Italic: true}
			msgObjs = append(msgObjs, container.NewCenter(NewBadgePill("Translated", badgeSky)))
		}
		if msgLine == "" {
			msgLine = fmt.Sprintf("(%s event)", re.Kind)
		}
		msgLbl := newClampedWrapLabel(msgLine, msgStyle)
		msgBody := fyne.CanvasObject(msgLbl)
		if len(msgObjs) > 0 {
			msgBody = container.NewBorder(nil, nil, newPaddingBox(0, 0, 6, 0, container.NewCenter(container.NewHBox(msgObjs...))), nil, msgLbl)
		}

		statusObj := v.userHistoryStatusBadge(re, activeID)
		rightItems := []fyne.CanvasObject{container.NewCenter(statusObj)}
		if canMod && re.ID != "" && !strings.HasPrefix(re.ID, "held-") {
			delRowBtn := widget.NewButtonWithIcon("", resIconTrashMuted, func() {
				v.confirmDeleteMessage(re)
			})
			delRowBtn.Importance = widget.LowImportance
			rightItems = append(rightItems, newPaddingBox(6, 0, 0, 0, delRowBtn))
		}

		rowLine := container.NewBorder(
			nil, nil,
			newPaddingBox(0, 0, 10, 0, container.NewCenter(tsText)),
			container.NewHBox(rightItems...),
			msgBody,
		)
		selected := e.ID != "" && re.ID == e.ID
		var fillCol, borderCol, accentCol color.NRGBA
		if selected {
			fillCol, borderCol, accentCol = badgeToneColors(badgeSky)
		} else {
			fillCol = colorRowSurface
			borderCol = colorRowBorder
			accentCol = color.NRGBA{R: 0, G: 0, B: 0, A: 0}
		}
		rowBg := canvas.NewRectangle(fillCol)
		rowBg.CornerRadius = 8
		rowBg.StrokeColor = borderCol
		rowBg.StrokeWidth = 1
		accentBar := canvas.NewRectangle(accentCol)
		accentBar.CornerRadius = 2
		accentBar.SetMinSize(fyne.NewSize(3, 18))
		paddedRow := container.NewBorder(nil, nil, newPaddingBox(0, 0, 8, 0, accentBar), nil, rowLine)
		historyBox.Add(newPaddingBox(0, 2, 0, 2, container.NewStack(rowBg, newPaddingBox(10, 6, 10, 6, paddedRow))))
	}

	historyScroll := container.NewVScroll(historyBox)
	historyScroll.SetMinSize(fyne.NewSize(0, 100))

	closeBtn := widget.NewButtonWithIcon("Close", theme.CancelIcon(), hideModal)
	closeBtn.Importance = widget.MediumImportance

	footerSep := canvas.NewRectangle(colorCardHeaderSep)
	footerSep.SetMinSize(fyne.NewSize(1, 1))
	footerBar := newPaddingBox(0, 4, 0, 0, container.NewBorder(nil, nil, container.NewCenter(ttsStatusSlot), closeBtn))

	topSection := container.NewVBox(
		headerRow,
		newPaddingBox(0, 4, 0, 4, actionsSection),
		NewSubsectionHeader(fmt.Sprintf("Recent Messages (%d)", len(history))),
	)
	bottomSection := container.NewVBox(
		newPaddingBox(0, 6, 0, 2, footerSep),
		footerBar,
	)
	innerBody := container.NewBorder(topSection, bottomSection, nil, nil, historyScroll)
	body := newPaddingBox(10, 8, 10, 8, innerBody)

	pop := widget.NewModalPopUp(body, v.window.Canvas())
	dlg = &modalPopUpDialog{
		popup:    pop,
		closeBtn: closeBtn,
	}

	targetW := float32(700)
	targetH := float32(500)
	if len(history) <= 4 {
		estH := topSection.MinSize().Height + historyBox.MinSize().Height + bottomSection.MinSize().Height + 36
		targetH = min(float32(500), max(float32(280), estH))
	}
	if canvas := v.window.Canvas(); canvas != nil {
		cSz := canvas.Size()
		if cSz.Width > 0 {
			targetW = min(targetW, max(cSz.Width-36, 360))
		}
		if cSz.Height > 0 {
			targetH = min(targetH, max(cSz.Height-36, 260))
		}
	}
	dlg.Resize(fyne.NewSize(targetW, targetH))
	dlg.Show()
	return dlg
}
