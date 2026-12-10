package ui

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const defaultLogToastDuration = 6 * time.Second

type chatTargetOption struct {
	Key       string
	Label     string
	MenuLabel string
	Icon      fyne.Resource
}

func platformTargetIcon(key string) fyne.Resource {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "twitch":
		return resPlatformTwitch
	case "youtube":
		return resPlatformYouTube
	case "kick":
		return resPlatformKick
	case "tiktok":
		return resPlatformTikTok
	default:
		return resPlatformAll
	}
}

func chatTargetDisplayName(key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "twitch":
		return "Twitch"
	case "youtube":
		return "YouTube"
	case "kick":
		return "Kick"
	case "tiktok":
		return "TikTok"
	default:
		return "All"
	}
}

func defaultChatTargetOptions() []chatTargetOption {
	return []chatTargetOption{
		{Key: "all", Label: "All", MenuLabel: "All Connected Platforms", Icon: platformTargetIcon("all")},
		{Key: "twitch", Label: "Twitch", MenuLabel: "Twitch", Icon: platformTargetIcon("twitch")},
		{Key: "youtube", Label: "YouTube", MenuLabel: "YouTube", Icon: platformTargetIcon("youtube")},
		{Key: "kick", Label: "Kick", MenuLabel: "Kick", Icon: platformTargetIcon("kick")},
		{Key: "tiktok", Label: "TikTok", MenuLabel: "TikTok (TikFinity)", Icon: platformTargetIcon("tiktok")},
	}
}

// chatTargetPicker renders a compact pulldown button displaying the selected platform's
// SVG icon and opening a menu with icons for each configured enabled platform or All.
type chatTargetPicker struct {
	optionsFn func() []chatTargetOption
	selected  string
	btn       *widget.Button
	root      fyne.CanvasObject
	window    fyne.Window
	onChange  func(key string)
}

func newChatTargetPicker(win fyne.Window, optionsFn func() []chatTargetOption, onChange func(key string)) *chatTargetPicker {
	p := &chatTargetPicker{
		optionsFn: optionsFn,
		selected:  "all",
		window:    win,
		onChange:  onChange,
	}
	p.btn = widget.NewButtonWithIcon("All v", resPlatformAll, p.showMenu)
	p.btn.Importance = widget.MediumImportance
	p.SyncSelection()
	p.root = newBorderedControl(p.btn)
	return p
}

func (p *chatTargetPicker) Object() fyne.CanvasObject {
	return p.root
}

func (p *chatTargetPicker) Options() []chatTargetOption {
	if p != nil && p.optionsFn != nil {
		if opts := p.optionsFn(); len(opts) > 0 {
			return opts
		}
	}
	return defaultChatTargetOptions()
}

func (p *chatTargetPicker) Selected() string {
	if p == nil || p.selected == "" {
		opts := p.Options()
		if len(opts) > 0 {
			return opts[0].Key
		}
		return "all"
	}
	return p.selected
}

func (p *chatTargetPicker) applyOption(opt chatTargetOption) {
	p.selected = opt.Key
	if p.btn != nil {
		p.btn.SetText(opt.Label + " v")
		p.btn.SetIcon(opt.Icon)
	}
}

func (p *chatTargetPicker) SyncSelection() {
	if p == nil {
		return
	}
	opts := p.Options()
	if len(opts) == 0 {
		return
	}
	norm := strings.ToLower(strings.TrimSpace(p.selected))
	for _, candidate := range opts {
		if candidate.Key == norm {
			p.applyOption(candidate)
			return
		}
	}
	p.applyOption(opts[0])
}

func (p *chatTargetPicker) SetSelected(key string) {
	if p == nil {
		return
	}
	opts := p.Options()
	if len(opts) == 0 {
		return
	}
	norm := strings.ToLower(strings.TrimSpace(key))
	opt := opts[0]
	for _, candidate := range opts {
		if candidate.Key == norm {
			opt = candidate
			break
		}
	}
	p.applyOption(opt)
}

func (p *chatTargetPicker) BuildMenu() *fyne.Menu {
	p.SyncSelection()
	opts := p.Options()
	items := make([]*fyne.MenuItem, 0, len(opts))
	for _, opt := range opts {
		cur := opt
		item := fyne.NewMenuItem(cur.MenuLabel, func() {
			p.SetSelected(cur.Key)
			if p.onChange != nil {
				p.onChange(cur.Key)
			}
		})
		item.Icon = cur.Icon
		if cur.Key == p.Selected() {
			item.Checked = true
		}
		items = append(items, item)
	}
	return fyne.NewMenu("", items...)
}

func (p *chatTargetPicker) showMenu() {
	if p == nil || p.window == nil || p.window.Canvas() == nil {
		return
	}
	c := p.window.Canvas()
	pop := widget.NewPopUpMenu(p.BuildMenu(), c)
	pos := fyne.NewPos(8, 8)
	if appInst := fyne.CurrentApp(); appInst != nil && appInst.Driver() != nil && p.btn != nil {
		btnPos := appInst.Driver().AbsolutePositionForObject(p.btn)
		btnSize := p.btn.Size()
		popSize := pop.MinSize()
		canvasSize := c.Size()
		x := btnPos.X
		if canvasSize.Width > 0 && x+popSize.Width > canvasSize.Width-4 {
			x = max(4, canvasSize.Width-popSize.Width-4)
		}
		y := btnPos.Y + btnSize.Height + 2
		if canvasSize.Height > 0 && y+popSize.Height > canvasSize.Height-4 {
			y = max(4, btnPos.Y-popSize.Height-2)
		}
		pos = fyne.NewPos(x, y)
	}
	pop.ShowAtPosition(pos)
}

func (v *LogsView) isClosed() bool {
	if v == nil {
		return true
	}
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	return closed
}

func (v *LogsView) effectiveShowChatInput() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	presetOn := v.presetShowChatInput
	v.mu.Unlock()
	if presetOn {
		return true
	}
	if v.session != nil && v.session.Config() != nil {
		return v.session.Config().Logging.ShowChatInput
	}
	return false
}

func (v *LogsView) enabledChatTargetOptions() []chatTargetOption {
	if v == nil || v.session == nil || v.session.Config() == nil {
		return defaultChatTargetOptions()
	}
	cfg := v.session.Config()
	candidates := []chatTargetOption{
		{Key: "twitch", Label: "Twitch", MenuLabel: "Twitch", Icon: platformTargetIcon("twitch")},
		{Key: "youtube", Label: "YouTube", MenuLabel: "YouTube", Icon: platformTargetIcon("youtube")},
		{Key: "kick", Label: "Kick", MenuLabel: "Kick", Icon: platformTargetIcon("kick")},
		{Key: "tiktok", Label: "TikTok", MenuLabel: "TikTok (TikFinity)", Icon: platformTargetIcon("tiktok")},
	}
	var enabled []chatTargetOption
	for _, opt := range candidates {
		pCfg, ok := cfg.Platforms[opt.Key]
		if !ok {
			continue
		}
		if opt.Key == "tiktok" {
			if pCfg.Enabled || pCfg.TikFinityOutboundEnabled {
				enabled = append(enabled, opt)
			}
		} else if pCfg.Enabled {
			enabled = append(enabled, opt)
		}
	}
	switch len(enabled) {
	case 0:
		return []chatTargetOption{
			{Key: "all", Label: "All", MenuLabel: "No Platforms Enabled", Icon: platformTargetIcon("all")},
		}
	case 1:
		return enabled
	default:
		out := make([]chatTargetOption, 0, len(enabled)+1)
		out = append(out, chatTargetOption{
			Key:       "all",
			Label:     "All",
			MenuLabel: "All Enabled Platforms",
			Icon:      platformTargetIcon("all"),
		})
		out = append(out, enabled...)
		return out
	}
}

func (v *LogsView) syncChatTargetPicker() {
	if v == nil || v.chatTargetPicker == nil {
		return
	}
	uiRenderMu.Lock()
	v.chatTargetPicker.SyncSelection()
	uiRenderMu.Unlock()
}

func (v *LogsView) syncChatInputVisibility() {
	if v == nil || v.chatInputBar == nil {
		return
	}
	uiRenderMu.Lock()
	if v.effectiveShowChatInput() {
		v.chatInputBar.Show()
	} else {
		v.chatInputBar.Hide()
	}
	v.chatInputBar.Refresh()
	uiRenderMu.Unlock()
}

func (v *LogsView) buildChatInputBar() *fyne.Container {
	v.chatTargetPicker = newChatTargetPicker(v.window, v.enabledChatTargetOptions, nil)
	if v.zeroChrome {
		v.mu.Lock()
		plat := v.selectedPlatform
		v.mu.Unlock()
		if plat != "" {
			v.chatTargetPicker.SetSelected(plat)
		}
	}
	v.syncChatTargetPicker()

	v.chatInputEntry = widget.NewEntry()
	v.chatInputEntry.SetPlaceHolder("Send a chat message...")
	v.chatInputEntry.OnSubmitted = func(_ string) {
		v.sendChatMessage()
	}

	v.chatSendBtn = widget.NewButtonWithIcon("Send", theme.MailSendIcon(), func() {
		v.sendChatMessage()
	})
	v.chatSendBtn.Importance = widget.HighImportance

	row := container.NewBorder(
		nil,
		nil,
		v.chatTargetPicker.Object(),
		v.chatSendBtn,
		v.chatInputEntry,
	)

	bg := canvas.NewRectangle(colorObsidianSlate)
	bar := container.NewStack(
		bg,
		container.NewVBox(
			widget.NewSeparator(),
			newPaddingBox(8, 6, 8, 6, row),
		),
	)
	if !v.effectiveShowChatInput() {
		bar.Hide()
	}
	return bar
}

func (v *LogsView) buildToastLayer() *fyne.Container {
	toastBg := canvas.NewRectangle(color.NRGBA{R: 0x45, G: 0x0A, B: 0x0A, A: 0xF5})
	toastBg.StrokeColor = color.NRGBA{R: 0xEF, G: 0x44, B: 0x44, A: 0xFF}
	toastBg.StrokeWidth = 1.5
	toastBg.CornerRadius = 8

	icon := widget.NewIcon(theme.ErrorIcon())
	v.toastTitleLbl = widget.NewLabelWithStyle("Couldn't send message", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.toastReasonLbl = widget.NewLabel("")
	v.toastReasonLbl.Wrapping = fyne.TextWrapWord

	closeBtn := widget.NewButtonWithIcon("", theme.CancelIcon(), func() {
		v.hideErrorToast()
	})
	closeBtn.Importance = widget.LowImportance

	textCol := container.NewVBox(v.toastTitleLbl, v.toastReasonLbl)
	inner := container.NewBorder(nil, nil, container.NewCenter(icon), container.NewCenter(closeBtn), textCol)

	v.toastBox = container.NewStack(
		toastBg,
		newPaddingBox(12, 8, 10, 8, inner),
	)
	v.toastBox.Hide()

	// Anchor toast near the bottom edge so it floats just above the chat input bar without blocking scroll.
	anchored := container.NewBorder(
		nil,
		newPaddingBox(16, 0, 16, 56, v.toastBox),
		nil,
		nil,
		container.NewWithoutLayout(),
	)
	return anchored
}

func (v *LogsView) showErrorToast(reason string) {
	v.showErrorToastWithTitle("Couldn't send message", reason)
}

func (v *LogsView) showErrorToastWithTitle(title, reason string) {
	if v == nil || v.toastBox == nil || v.isClosed() {
		return
	}
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = "Couldn't send message"
	}
	clean := strings.TrimSpace(reason)
	if clean == "" {
		clean = "Unknown error."
	}

	uiRenderMu.Lock()
	if v.toastTitleLbl != nil {
		v.toastTitleLbl.SetText(cleanTitle)
	}
	if v.toastReasonLbl != nil {
		v.toastReasonLbl.SetText(clean)
	}
	v.toastBox.Show()
	v.toastBox.Refresh()
	uiRenderMu.Unlock()

	dur := v.toastDuration
	if dur <= 0 {
		dur = defaultLogToastDuration
	}

	v.mu.Lock()
	if v.toastTimer != nil {
		v.toastTimer.Stop()
	}
	v.toastSeq++
	seq := v.toastSeq
	v.toastTimer = time.AfterFunc(dur, func() {
		v.mu.Lock()
		match := !v.closed && v.toastSeq == seq
		v.mu.Unlock()
		if !match {
			return
		}
		if fyne.CurrentApp() != nil {
			fyne.Do(func() {
				if !v.isClosed() {
					v.hideErrorToast()
				}
			})
		}
	})
	v.mu.Unlock()
}

func (v *LogsView) hideErrorToast() {
	if v == nil {
		return
	}
	v.mu.Lock()
	if v.toastTimer != nil {
		v.toastTimer.Stop()
		v.toastTimer = nil
	}
	v.toastSeq++
	v.mu.Unlock()

	if v.toastBox != nil {
		uiRenderMu.Lock()
		v.toastBox.Hide()
		v.toastBox.Refresh()
		uiRenderMu.Unlock()
	}
}

func (v *LogsView) resolveOutboundSendFn() func(ctx context.Context, platform, channel, text, replyToMsgID string, asAnnouncement bool, sendAs string) error {
	if v != nil && v.sendChatFn != nil {
		return v.sendChatFn
	}
	if v != nil && v.session != nil {
		return v.session.SendPlatformChat
	}
	return nil
}

func (v *LogsView) enabledChatPlatformKeys() []string {
	opts := v.enabledChatTargetOptions()
	var keys []string
	for _, opt := range opts {
		if opt.Key != "" && opt.Key != "all" {
			keys = append(keys, opt.Key)
		}
	}
	return keys
}

func (v *LogsView) sendChatMessage() {
	if v == nil || v.chatInputEntry == nil || v.isClosed() {
		return
	}
	text := strings.TrimSpace(v.chatInputEntry.Text)
	if text == "" {
		return
	}

	target := "all"
	if v.chatTargetPicker != nil {
		target = v.chatTargetPicker.Selected()
	}

	sendFn := v.resolveOutboundSendFn()
	if sendFn == nil {
		v.showErrorToast("Chat sender is unavailable.")
		return
	}

	var targets []string
	if target == "all" {
		if v.connectedChatPlatformsFn != nil {
			targets = v.connectedChatPlatformsFn()
		} else {
			targets = v.enabledChatPlatformKeys()
		}
		if len(targets) == 0 {
			v.showErrorToast("No platforms are enabled. Enable a platform in its tab first.")
			return
		}
	} else {
		targets = []string{target}
	}

	v.setChatInputBusy(true)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		errs := make([]error, len(targets))
		var wg sync.WaitGroup
		for i, plat := range targets {
			wg.Add(1)
			go func(idx int, p string) {
				defer wg.Done()
				errs[idx] = sendFn(ctx, p, "", text, "", false, "")
			}(i, plat)
		}
		wg.Wait()

		var sentNames []string
		var errParts []string
		for i, plat := range targets {
			if errs[i] != nil {
				errParts = append(errParts, fmt.Sprintf("%s: %v", chatTargetDisplayName(plat), errs[i]))
			} else {
				sentNames = append(sentNames, chatTargetDisplayName(plat))
			}
		}

		finish := func() {
			if v.isClosed() {
				return
			}
			v.setChatInputBusy(false)
			if target == "all" {
				if len(sentNames) > 0 {
					uiRenderMu.Lock()
					v.chatInputEntry.SetText("")
					uiRenderMu.Unlock()
					v.hideErrorToast()
					v.setStatus("Sent chat message to " + strings.Join(sentNames, ", ") + ".")
					return
				}
				v.showErrorToast(strings.Join(errParts, "; "))
				return
			}
			if len(errParts) == 0 {
				uiRenderMu.Lock()
				v.chatInputEntry.SetText("")
				uiRenderMu.Unlock()
				v.hideErrorToast()
				v.setStatus("Sent chat message to " + strings.Join(sentNames, ", ") + ".")
				return
			}
			v.showErrorToast(strings.Join(errParts, "; "))
		}
		if fyne.CurrentApp() != nil {
			fyne.Do(finish)
		} else {
			finish()
		}
	}()
}

func (v *LogsView) setChatInputBusy(busy bool) {
	uiRenderMu.Lock()
	if v.chatInputEntry != nil {
		if busy {
			v.chatInputEntry.Disable()
		} else {
			v.chatInputEntry.Enable()
		}
	}
	if v.chatSendBtn != nil {
		if busy {
			v.chatSendBtn.Disable()
		} else {
			v.chatSendBtn.Enable()
		}
	}
	uiRenderMu.Unlock()
}
