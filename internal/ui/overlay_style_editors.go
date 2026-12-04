package ui

import (
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type chatTTSStyleEditor struct {
	settings *SettingsView
	card     *SectionCard

	bgColor            *overlayColorField
	paidBgColor        *overlayColorField
	borderColor        *overlayColorField
	nameColor          *overlayColorField
	textColor          *overlayColorField
	transColor         *overlayColorField
	platformBadgeMode  *widget.Select
	showUserAvatars    *widget.Check
	useUserNameColors  *widget.Check
	platformNameColors *widget.Check
	showStatusIcon     *widget.Check
	showOriginalTrans  *widget.Check
	showVoicePill      *widget.Check
	showCardBorders    *widget.Check
	fontScaleSlider    *widget.Slider
	fontScaleLbl       *widget.Label
	cardRadiusSlider   *widget.Slider
	cardRadiusLbl      *widget.Label

	mu        sync.Mutex
	saveTimer *time.Timer
	closed    bool
	syncing   bool
}

var (
	platformBadgeModeLabels = []string{
		"Text Tag (TWITCH, YOUTUBE...)",
		"Platform Icon",
		"Icon + Text Tag",
		"Hidden",
	}
)

func platformBadgeLabelToMode(label string) string {
	switch label {
	case "Platform Icon":
		return "icon"
	case "Icon + Text Tag":
		return "both"
	case "Hidden":
		return "off"
	default:
		return "tag"
	}
}

func platformBadgeModeToLabel(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "icon":
		return "Platform Icon"
	case "both":
		return "Icon + Text Tag"
	case "off":
		return "Hidden"
	default:
		return "Text Tag (TWITCH, YOUTUBE...)"
	}
}

func newChatTTSStyleEditor(settings *SettingsView) *chatTTSStyleEditor {
	e := &chatTTSStyleEditor{settings: settings, syncing: true}
	var win fyne.Window
	if settings != nil {
		win = settings.window
	}

	previewBtn := widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		if e.settings != nil {
			e.settings.openOverlayPreview()
		}
	})
	previewBtn.Importance = widget.MediumImportance

	resetBtn := widget.NewButtonWithIcon("Reset to Default", theme.ViewRefreshIcon(), func() {
		e.resetToDefault()
	})
	resetBtn.Importance = widget.LowImportance

	onChanged := func() {
		if e.syncing {
			return
		}
		e.scheduleSave("✓ Auto-saved & Live-Updated Chat & Now-Speaking Style.")
	}

	e.bgColor = newOverlayColorField(win, "Message Background", "#0f172a", true, 86, onChanged)
	e.paidBgColor = newOverlayColorField(win, "Paid / Alert Background", "#1e293b", true, 94, onChanged)
	e.borderColor = newOverlayColorField(win, "Card Border Color", "#38bdf8", false, 100, onChanged)
	e.nameColor = newOverlayColorField(win, "Username / Speaker Color", "#38bdf8", false, 100, onChanged)
	e.textColor = newOverlayColorField(win, "Primary Message Text Color", "#f8fafc", false, 100, onChanged)
	e.transColor = newOverlayColorField(win, "Original Foreign Text (🌐) Color", "#bae6fd", false, 100, onChanged)

	makeCheck := func(label string, checked bool) *widget.Check {
		cb := widget.NewCheck(label, func(bool) { onChanged() })
		cb.SetChecked(checked)
		return cb
	}
	e.platformBadgeMode = widget.NewSelect(platformBadgeModeLabels, func(string) { onChanged() })
	e.platformBadgeMode.SetSelected(platformBadgeModeToLabel("tag"))
	e.showUserAvatars = makeCheck("Show User Avatars (Profile Icons)", false)
	e.useUserNameColors = makeCheck("Use Chatter's Platform Name Color (Twitch / Kick)", false)
	e.platformNameColors = makeCheck("Color Usernames by Platform", false)
	e.showStatusIcon = makeCheck("Show TTS Status Icons (🗣️ / ⏳)", true)
	e.showOriginalTrans = makeCheck("Show Original Foreign Text Line (🌐)", true)
	e.showVoicePill = makeCheck("Show Voice Badge on Now-Speaking", true)
	e.showCardBorders = makeCheck("Show Card Borders & Drop Shadow", true)

	e.fontScaleLbl = widget.NewLabel("100%")
	e.fontScaleSlider = widget.NewSlider(70, 200)
	e.fontScaleSlider.Step = 1
	e.fontScaleSlider.Value = 100
	e.fontScaleSlider.OnChanged = func(val float64) {
		pct := max(70, min(200, int(math.Round(val))))
		e.fontScaleLbl.SetText(fmt.Sprintf("%d%%", pct))
		onChanged()
	}

	e.cardRadiusLbl = widget.NewLabel("10px")
	e.cardRadiusSlider = widget.NewSlider(0, 24)
	e.cardRadiusSlider.Step = 1
	e.cardRadiusSlider.Value = 10
	e.cardRadiusSlider.OnChanged = func(val float64) {
		px := max(0, min(24, int(math.Round(val))))
		e.cardRadiusLbl.SetText(fmt.Sprintf("%dpx", px))
		onChanged()
	}

	colorsBox := NewSubgroupBox(container.NewVBox(
		e.bgColor.Row(),
		e.paidBgColor.Row(),
		e.borderColor.Row(),
		e.nameColor.Row(),
		e.textColor.Row(),
		e.transColor.Row(),
	))

	elementsBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(150, "Platform Badge:", wrapSelectMinWidth(e.platformBadgeMode, platformBadgeModeLabels...)),
		container.NewGridWithColumns(2,
			e.showUserAvatars,
			e.useUserNameColors,
			e.platformNameColors,
			e.showStatusIcon,
			e.showOriginalTrans,
			e.showVoicePill,
			e.showCardBorders,
		),
	))

	typoBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(210, "Font Size Scale:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.fontScaleLbl), e.fontScaleSlider)),
		NewFormRow(210, "Corner Radius:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.cardRadiusLbl), e.cardRadiusSlider)),
	))

	bodyItems := make([]fyne.CanvasObject, 0, 8)
	if settings != nil {
		bodyItems = append(bodyItems,
			NewSubsectionHeader("Chat Feed & Now-Speaking Options"),
			settings.buildChatTTSBehaviorSection(),
		)
	}
	bodyItems = append(bodyItems,
		NewSubsectionHeader("Colors & Backgrounds"),
		colorsBox,
		NewSubsectionHeader("Elements & Visibility"),
		elementsBox,
		NewSubsectionHeader("Typography & Shape"),
		typoBox,
	)
	body := container.NewVBox(bodyItems...)

	e.card = NewSectionCard(
		"Chat & Now-Speaking Style",
		"Configure feed behavior, standalone anchor, colors, visibility, and typography for /overlay/chat, /overlay/tts, and Unified Canvas",
		body,
	)
	e.card.SetHeaderRight(container.NewHBox(previewBtn, resetBtn))
	e.syncing = false
	e.RefreshFromConfig()
	return e
}

func (e *chatTTSStyleEditor) Card() *SectionCard {
	return e.card
}

func (e *chatTTSStyleEditor) RefreshFromConfig() {
	if e.settings == nil {
		return
	}
	cfg := e.settings.currentConfig()
	if cfg == nil {
		return
	}
	st := ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON)
	e.applyState(st)
}

func (e *chatTTSStyleEditor) applyState(st ws.ChatTTSOverlayStyle) {
	e.syncing = true
	defer func() { e.syncing = false }()

	e.bgColor.SetColorHex(st.BgColor)
	e.bgColor.SetOpacity(int(math.Round(st.BgOpacity)))
	e.paidBgColor.SetColorHex(st.PaidBgColor)
	e.paidBgColor.SetOpacity(int(math.Round(st.PaidBgOpacity)))
	e.borderColor.SetColorHex(st.BorderColor)
	e.nameColor.SetColorHex(st.NameColor)
	e.textColor.SetColorHex(st.TextColor)
	e.transColor.SetColorHex(st.TransColor)

	e.platformBadgeMode.SetSelected(platformBadgeModeToLabel(st.PlatformBadgeMode))
	e.showUserAvatars.SetChecked(st.ShowUserAvatars)
	e.useUserNameColors.SetChecked(st.UseUserNameColors)
	e.platformNameColors.SetChecked(st.PlatformNameColors)
	e.showStatusIcon.SetChecked(st.ShowStatusIcon)
	e.showOriginalTrans.SetChecked(st.ShowOriginalTrans)
	e.showVoicePill.SetChecked(st.ShowVoicePill)
	e.showCardBorders.SetChecked(st.ShowCardBorders)

	e.fontScaleSlider.Value = st.FontScale
	e.fontScaleSlider.Refresh()
	e.fontScaleLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(st.FontScale))))

	e.cardRadiusSlider.Value = st.CardRadius
	e.cardRadiusSlider.Refresh()
	e.cardRadiusLbl.SetText(fmt.Sprintf("%dpx", int(math.Round(st.CardRadius))))
}

func (e *chatTTSStyleEditor) readState() ws.ChatTTSOverlayStyle {
	badgeMode := platformBadgeLabelToMode(e.platformBadgeMode.Selected)
	return ws.ChatTTSOverlayStyle{
		BgColor:            e.bgColor.ColorHex(),
		BgOpacity:          float64(e.bgColor.Opacity()),
		PaidBgColor:        e.paidBgColor.ColorHex(),
		PaidBgOpacity:      float64(e.paidBgColor.Opacity()),
		BorderColor:        e.borderColor.ColorHex(),
		NameColor:          e.nameColor.ColorHex(),
		TextColor:          e.textColor.ColorHex(),
		TransColor:         e.transColor.ColorHex(),
		ShowPlatformTag:    badgeMode != "off",
		PlatformBadgeMode:  badgeMode,
		ShowUserAvatars:    e.showUserAvatars.Checked,
		UseUserNameColors:  e.useUserNameColors.Checked,
		PlatformNameColors: e.platformNameColors.Checked,
		ShowStatusIcon:     e.showStatusIcon.Checked,
		ShowOriginalTrans:  e.showOriginalTrans.Checked,
		ShowVoicePill:      e.showVoicePill.Checked,
		ShowCardBorders:    e.showCardBorders.Checked,
		FontScale:          math.Round(e.fontScaleSlider.Value),
		CardRadius:         math.Round(e.cardRadiusSlider.Value),
	}
}

func (e *chatTTSStyleEditor) resetToDefault() {
	e.mu.Lock()
	if e.saveTimer != nil {
		e.saveTimer.Stop()
		e.saveTimer = nil
	}
	e.mu.Unlock()

	e.applyState(ws.DefaultChatTTSOverlayStyle())
	e.persist("", "", "✓ Reset Chat & Now-Speaking Style to Default Obsidian Slate.", false)
}

func (e *chatTTSStyleEditor) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.closed = true
	if e.saveTimer != nil {
		e.saveTimer.Stop()
		e.saveTimer = nil
	}
	e.mu.Unlock()
}

func (e *chatTTSStyleEditor) scheduleSave(statusMsg string) {
	st := e.readState()
	customCSS := st.GenerateCSS()
	styleJSON := st.MarshalJSONString()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	if e.saveTimer != nil {
		e.saveTimer.Stop()
	}
	e.saveTimer = time.AfterFunc(150*time.Millisecond, func() {
		e.mu.Lock()
		closed := e.closed
		e.mu.Unlock()
		if closed {
			return
		}
		e.persist(customCSS, styleJSON, statusMsg, true)
	})
	e.mu.Unlock()
}

func (e *chatTTSStyleEditor) persist(customCSS, styleJSON, statusMsg string, asyncUI bool) {
	if e.settings == nil {
		return
	}
	if e.settings.session != nil {
		_ = e.settings.session.SaveOverlayStyle(customCSS, styleJSON)
		if srv := e.settings.session.WSServer(); srv != nil {
			hostTheme := ws.ResolveHostThemeVars(styleJSON)
			for _, pw := range e.settings.session.ListPluginOverlayWidgets() {
				if pw.SupportsHostTheme && pw.Style.UseHostTheme {
					srv.BroadcastPluginStyle(pw.PluginUUID, pw.WidgetID, pw.Style, hostTheme)
				}
			}
			srv.BroadcastOverlayReload()
		}
		if statusMsg != "" {
			if asyncUI {
				if fyne.CurrentApp() != nil {
					fyne.Do(func() { e.settings.setStatus(statusMsg) })
				}
			} else {
				e.settings.setStatus(statusMsg)
			}
		}
		return
	}
	applyAndNotify := func() {
		e.settings.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayCustomCSS = customCSS
			c.WebSocket.OverlayStyleJSON = styleJSON
		})
		if statusMsg != "" {
			e.settings.setStatus(statusMsg)
		}
	}
	if asyncUI {
		if fyne.CurrentApp() != nil {
			fyne.Do(applyAndNotify)
		}
	} else {
		applyAndNotify()
	}
}

type subtitlesStyleEditor struct {
	settings *SettingsView
	card     *SectionCard

	bgColor          *overlayColorField
	borderColor      *overlayColorField
	badgeColor       *overlayColorField
	textColor        *overlayColorField
	origTextColor    *overlayColorField
	dividerColor     *overlayColorField
	pillColor        *overlayColorField
	showMicPill      *widget.Check
	showLangBadges   *widget.Check
	highlightOrig    *widget.Check
	showDividers     *widget.Check
	showCardBg       *widget.Check
	showCardBorders  *widget.Check
	textOutlineCheck *widget.Check
	outlineColor     *overlayColorField
	outlineWidthSld  *widget.Slider
	outlineWidthLbl  *widget.Label
	fontScaleSld     *widget.Slider
	fontScaleLbl     *widget.Label
	cardRadiusSld    *widget.Slider
	cardRadiusLbl    *widget.Label
	partialModeSel   *widget.Select
	textAlignSel     *widget.Select
	overflowModeSel  *widget.Select
	overflowDirSel   *widget.Select
	maxLinesSel      *widget.Select
	edgeFadeCheck    *widget.Check

	mu        sync.Mutex
	saveTimer *time.Timer
	closed    bool
	syncing   bool
}

var (
	subtitlesAlignOptions = []string{"Left", "Center", "Right", "Justify"}
	subtitlesOverOptions  = []string{"Allow Overflow (Expand)", "Strict Box (Contain & Scroll)"}
	subtitlesDirOptions   = []string{"Up (Anchor Bottom)", "Down (Anchor Top)"}
)

func newSubtitlesStyleEditor(settings *SettingsView) *subtitlesStyleEditor {
	e := &subtitlesStyleEditor{settings: settings, syncing: true}
	var win fyne.Window
	if settings != nil {
		win = settings.window
	}

	previewBtn := widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		if e.settings != nil {
			e.settings.openOverlayPreview()
		}
	})
	previewBtn.Importance = widget.MediumImportance

	resetBtn := widget.NewButtonWithIcon("Reset to Default", theme.ViewRefreshIcon(), func() {
		e.resetToDefault()
	})
	resetBtn.Importance = widget.LowImportance

	onChanged := func() {
		if e.syncing {
			return
		}
		e.scheduleSave("✓ Auto-saved & Live-Updated Voice Subtitles Style.")
	}

	e.bgColor = newOverlayColorField(win, "Card Background", "#0f172a", true, 90, onChanged)
	e.borderColor = newOverlayColorField(win, "Card Border & Accent", "#38bdf8", false, 100, onChanged)
	e.badgeColor = newOverlayColorField(win, "Language Tag ([EN] / [JA]) Color", "#38bdf8", true, 18, onChanged)
	e.textColor = newOverlayColorField(win, "Translated Text Color", "#f8fafc", false, 100, onChanged)
	e.origTextColor = newOverlayColorField(win, "Spoken (Original) Text Color", "#f8fafc", false, 100, onChanged)
	e.dividerColor = newOverlayColorField(win, "Language Row Divider Color", "#334155", false, 100, onChanged)
	e.pillColor = newOverlayColorField(win, `"Listening" Indicator Color`, "#38bdf8", false, 100, onChanged)

	makeCheck := func(label string, checked bool) *widget.Check {
		cb := widget.NewCheck(label, func(bool) { onChanged() })
		cb.SetChecked(checked)
		return cb
	}
	e.showMicPill = makeCheck(`Show "Listening" Mic Indicator Pill`, true)
	e.showLangBadges = makeCheck("Show Language Tags ([EN], [ES], [JA]...)", true)
	e.highlightOrig = makeCheck("Highlight Spoken Language Tag", true)
	e.showDividers = makeCheck("Show Horizontal Dividers Between Languages", true)
	e.showCardBg = makeCheck("Show Card Background & Blur", true)
	e.showCardBorders = makeCheck("Show Card Border & Drop Shadow", true)

	e.textOutlineCheck = makeCheck("Enable Text Outline", false)
	e.outlineColor = newOverlayColorField(win, "Outline Color", "#000000", false, 100, onChanged)

	e.outlineWidthLbl = widget.NewLabel("2px")
	e.outlineWidthSld = widget.NewSlider(1, 5)
	e.outlineWidthSld.Step = 0.5
	e.outlineWidthSld.Value = 2
	e.outlineWidthSld.OnChanged = func(val float64) {
		w := max(1.0, min(5.0, math.Round(val*2)/2))
		e.outlineWidthLbl.SetText(strconv.FormatFloat(w, 'f', -1, 64) + "px")
		onChanged()
	}

	e.fontScaleLbl = widget.NewLabel("100%")
	e.fontScaleSld = widget.NewSlider(60, 220)
	e.fontScaleSld.Step = 1
	e.fontScaleSld.Value = 100
	e.fontScaleSld.OnChanged = func(val float64) {
		pct := max(60, min(220, int(math.Round(val))))
		e.fontScaleLbl.SetText(fmt.Sprintf("%d%%", pct))
		onChanged()
	}

	e.cardRadiusLbl = widget.NewLabel("14px")
	e.cardRadiusSld = widget.NewSlider(0, 28)
	e.cardRadiusSld.Step = 1
	e.cardRadiusSld.Value = 14
	e.cardRadiusSld.OnChanged = func(val float64) {
		px := max(0, min(28, int(math.Round(val))))
		e.cardRadiusLbl.SetText(fmt.Sprintf("%dpx", px))
		onChanged()
	}

	e.partialModeSel = widget.NewSelect(VoiceSubtitlePartialModeOptions, func(string) { onChanged() })
	e.textAlignSel = widget.NewSelect(subtitlesAlignOptions, func(string) { onChanged() })
	e.overflowModeSel = widget.NewSelect(subtitlesOverOptions, func(string) { onChanged() })
	e.overflowDirSel = widget.NewSelect(subtitlesDirOptions, func(string) { onChanged() })
	e.maxLinesSel = widget.NewSelect(VoiceSubtitleMaxLinesOptions, func(selected string) {
		if e.syncing {
			return
		}
		e.persistMaxLines(parseSubtitleMaxLinesOption(selected))
	})
	e.edgeFadeCheck = makeCheck("Soft Scroll Edge Fade", true)

	colorsBox := NewSubgroupBox(container.NewVBox(
		e.bgColor.Row(),
		e.borderColor.Row(),
		e.badgeColor.Row(),
		e.textColor.Row(),
		e.origTextColor.Row(),
		e.dividerColor.Row(),
		e.pillColor.Row(),
	))

	elementsBox := NewSubgroupBox(container.NewGridWithColumns(2,
		e.showMicPill,
		e.showLangBadges,
		e.highlightOrig,
		e.showDividers,
		e.showCardBg,
		e.showCardBorders,
	))

	typoBox := NewSubgroupBox(container.NewVBox(
		e.textOutlineCheck,
		e.outlineColor.Row(),
		NewFormRow(210, "Outline Thickness:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.outlineWidthLbl), e.outlineWidthSld)),
		NewFormRow(210, "Subtitle Font Scale:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.fontScaleLbl), e.fontScaleSld)),
		NewFormRow(210, "Card Corner Radius:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.cardRadiusLbl), e.cardRadiusSld)),
	))

	layoutBox := NewSubgroupBox(container.NewVBox(
		container.NewGridWithColumns(2,
			NewFormRow(150, "Provisional Captions:", wrapSelectMinWidth(e.partialModeSel, VoiceSubtitlePartialModeOptions...)),
			NewFormRow(150, "Text Alignment:", wrapSelectMinWidth(e.textAlignSel, subtitlesAlignOptions...)),
			NewFormRow(150, "Box Overflow:", wrapSelectMinWidth(e.overflowModeSel, subtitlesOverOptions...)),
			NewFormRow(150, "Overflow Direction:", wrapSelectMinWidth(e.overflowDirSel, subtitlesDirOptions...)),
			NewFormRow(150, "Solo Max Lines:", wrapSelectMinWidth(e.maxLinesSel, VoiceSubtitleMaxLinesOptions...)),
			e.edgeFadeCheck,
		),
	))

	body := container.NewVBox(
		NewSubsectionHeader("Subtitle Card & Badge Colors"),
		colorsBox,
		NewSubsectionHeader("Elements & Visibility"),
		elementsBox,
		NewSubsectionHeader("Text Outline & Typography"),
		typoBox,
		NewSubsectionHeader("Alignment & Box Layout"),
		layoutBox,
	)

	e.card = NewSectionCard(
		"Voice Subtitles Style",
		"Customize colors, outline, alignment, and overflow behavior for /overlay/subtitles",
		body,
	)
	e.card.SetHeaderRight(container.NewHBox(previewBtn, resetBtn))
	e.syncing = false
	e.RefreshFromConfig()
	return e
}

func (e *subtitlesStyleEditor) Card() *SectionCard {
	return e.card
}

func (e *subtitlesStyleEditor) RefreshFromConfig() {
	if e.settings == nil {
		return
	}
	cfg := e.settings.currentConfig()
	if cfg == nil {
		return
	}
	st := ws.ParseSubtitlesOverlayStyle(cfg.VoiceSubtitles.OverlayStyleJSON)
	if pm := strings.TrimSpace(cfg.VoiceSubtitles.EffectivePartialMode()); pm != "" {
		st.SubPartialMode = pm
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)
	e.applyState(st, vs.OverlayMaxLines)
}

func (e *subtitlesStyleEditor) applyState(st ws.SubtitlesOverlayStyle, maxLines int) {
	e.syncing = true
	defer func() { e.syncing = false }()

	e.bgColor.SetColorHex(st.SubBgColor)
	e.bgColor.SetOpacity(int(math.Round(st.SubBgOpacity)))
	e.borderColor.SetColorHex(st.SubBorderColor)
	e.badgeColor.SetColorHex(st.SubBadgeColor)
	e.badgeColor.SetOpacity(int(math.Round(st.SubBadgeOpacity)))
	e.textColor.SetColorHex(st.SubTextColor)
	e.origTextColor.SetColorHex(st.SubOrigTextColor)
	e.dividerColor.SetColorHex(st.SubDividerColor)
	e.pillColor.SetColorHex(st.SubPillColor)

	e.showMicPill.SetChecked(st.SubShowMicPill)
	e.showLangBadges.SetChecked(st.SubShowLangBadges)
	e.highlightOrig.SetChecked(st.SubHighlightOriginal)
	e.showDividers.SetChecked(st.SubShowDividers)
	e.showCardBg.SetChecked(st.SubShowCardBg)
	e.showCardBorders.SetChecked(st.SubShowCardBorders)

	e.textOutlineCheck.SetChecked(st.SubTextOutline)
	e.outlineColor.SetColorHex(st.SubOutlineColor)
	e.outlineWidthSld.Value = st.SubOutlineWidth
	e.outlineWidthSld.Refresh()
	e.outlineWidthLbl.SetText(strconv.FormatFloat(st.SubOutlineWidth, 'f', -1, 64) + "px")

	e.fontScaleSld.Value = st.SubFontScale
	e.fontScaleSld.Refresh()
	e.fontScaleLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(st.SubFontScale))))

	e.cardRadiusSld.Value = st.SubCardRadius
	e.cardRadiusSld.Refresh()
	e.cardRadiusLbl.SetText(fmt.Sprintf("%dpx", int(math.Round(st.SubCardRadius))))

	e.partialModeSel.SetSelected(formatSubtitlePartialModeOption(st.SubPartialMode))
	switch st.SubTextAlign {
	case "center":
		e.textAlignSel.SetSelected("Center")
	case "right":
		e.textAlignSel.SetSelected("Right")
	case "justify":
		e.textAlignSel.SetSelected("Justify")
	default:
		e.textAlignSel.SetSelected("Left")
	}
	if st.SubOverflowMode == "strict" {
		e.overflowModeSel.SetSelected("Strict Box (Contain & Scroll)")
	} else {
		e.overflowModeSel.SetSelected("Allow Overflow (Expand)")
	}
	if st.SubOverflowDir == "down" {
		e.overflowDirSel.SetSelected("Down (Anchor Top)")
	} else {
		e.overflowDirSel.SetSelected("Up (Anchor Bottom)")
	}
	e.edgeFadeCheck.SetChecked(st.SubEdgeFade)
	if e.maxLinesSel != nil {
		e.maxLinesSel.SetSelected(formatSubtitleMaxLinesOption(maxLines))
	}
}

func (e *subtitlesStyleEditor) readState() ws.SubtitlesOverlayStyle {
	align := "left"
	switch e.textAlignSel.Selected {
	case "Center":
		align = "center"
	case "Right":
		align = "right"
	case "Justify":
		align = "justify"
	}
	overMode := "overflow"
	if e.overflowModeSel.Selected == "Strict Box (Contain & Scroll)" {
		overMode = "strict"
	}
	overDir := "up"
	if e.overflowDirSel.Selected == "Down (Anchor Top)" {
		overDir = "down"
	}
	return ws.SubtitlesOverlayStyle{
		SubBgColor:           e.bgColor.ColorHex(),
		SubBgOpacity:         float64(e.bgColor.Opacity()),
		SubBorderColor:       e.borderColor.ColorHex(),
		SubBadgeColor:        e.badgeColor.ColorHex(),
		SubBadgeOpacity:      float64(e.badgeColor.Opacity()),
		SubTextColor:         e.textColor.ColorHex(),
		SubOrigTextColor:     e.origTextColor.ColorHex(),
		SubDividerColor:      e.dividerColor.ColorHex(),
		SubPillColor:         e.pillColor.ColorHex(),
		SubShowMicPill:       e.showMicPill.Checked,
		SubShowLangBadges:    e.showLangBadges.Checked,
		SubHighlightOriginal: e.highlightOrig.Checked,
		SubShowDividers:      e.showDividers.Checked,
		SubShowCardBg:        e.showCardBg.Checked,
		SubShowCardBorders:   e.showCardBorders.Checked,
		SubTextOutline:       e.textOutlineCheck.Checked,
		SubOutlineColor:      e.outlineColor.ColorHex(),
		SubOutlineWidth:      max(1.0, min(5.0, math.Round(e.outlineWidthSld.Value*2)/2)),
		SubFontScale:         math.Round(e.fontScaleSld.Value),
		SubCardRadius:        math.Round(e.cardRadiusSld.Value),
		SubPartialMode:       parseSubtitlePartialModeOption(e.partialModeSel.Selected),
		SubTextAlign:         align,
		SubOverflowMode:      overMode,
		SubOverflowDir:       overDir,
		SubEdgeFade:          e.edgeFadeCheck.Checked,
	}
}

func (e *subtitlesStyleEditor) resetToDefault() {
	e.mu.Lock()
	if e.saveTimer != nil {
		e.saveTimer.Stop()
		e.saveTimer = nil
	}
	e.mu.Unlock()

	e.applyState(ws.DefaultSubtitlesOverlayStyle(), config.DefaultVoiceSubtitleMaxLines)
	if e.settings != nil {
		if e.settings.session != nil {
			_ = e.settings.session.UpdateConfig(func(c *config.Config) {
				c.VoiceSubtitles.OverlayMaxLines = config.DefaultVoiceSubtitleMaxLines
			})
		} else {
			e.settings.updateConfig(func(c *config.Config) {
				c.VoiceSubtitles.OverlayMaxLines = config.DefaultVoiceSubtitleMaxLines
			})
		}
		e.settings.syncVoiceSubtitlesMaxLinesSelect()
	}
	e.persist("", "", "✓ Reset Voice Subtitles Style to Default Obsidian Slate.", false)
}

func (e *subtitlesStyleEditor) persistMaxLines(lines int) {
	if e.settings == nil {
		return
	}
	msg := fmt.Sprintf("✓ Solo CC overlay max lines set to %d.", lines)
	if lines < 0 {
		msg = "✓ Solo CC overlay line limit set to Unlimited."
	}
	if e.settings.session != nil {
		_ = e.settings.session.UpdateConfig(func(c *config.Config) {
			c.VoiceSubtitles.OverlayMaxLines = lines
		})
		if srv := e.settings.session.WSServer(); srv != nil {
			srv.BroadcastOverlayReload()
		}
		e.settings.syncVoiceSubtitlesMaxLinesSelect()
		e.settings.setStatus(msg)
		return
	}
	e.settings.updateConfig(func(c *config.Config) {
		c.VoiceSubtitles.OverlayMaxLines = lines
	})
	e.settings.syncVoiceSubtitlesMaxLinesSelect()
	e.settings.setStatus(msg)
}

func (e *subtitlesStyleEditor) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.closed = true
	if e.saveTimer != nil {
		e.saveTimer.Stop()
		e.saveTimer = nil
	}
	e.mu.Unlock()
}

func (e *subtitlesStyleEditor) scheduleSave(statusMsg string) {
	st := e.readState()
	customCSS := st.GenerateCSS()
	styleJSON := st.MarshalJSONString()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	if e.saveTimer != nil {
		e.saveTimer.Stop()
	}
	e.saveTimer = time.AfterFunc(150*time.Millisecond, func() {
		e.mu.Lock()
		closed := e.closed
		e.mu.Unlock()
		if closed {
			return
		}
		e.persist(customCSS, styleJSON, statusMsg, true)
	})
	e.mu.Unlock()
}

func (e *subtitlesStyleEditor) persist(customCSS, styleJSON, statusMsg string, asyncUI bool) {
	if e.settings == nil {
		return
	}
	if e.settings.session != nil {
		_ = e.settings.session.SaveSubtitlesOverlayStyle(customCSS, styleJSON)
		if srv := e.settings.session.WSServer(); srv != nil {
			srv.BroadcastOverlayReload()
		}
		notify := func() {
			e.settings.syncVoiceSubtitlesPartialSelect()
			if statusMsg != "" {
				e.settings.setStatus(statusMsg)
			}
		}
		if asyncUI {
			if fyne.CurrentApp() != nil {
				fyne.Do(notify)
			}
		} else {
			notify()
		}
		return
	}
	var pm string
	if strings.TrimSpace(styleJSON) != "" {
		pm = ws.ParseSubtitlesOverlayStyle(styleJSON).SubPartialMode
	} else {
		pm = config.SubtitlePartialModeItalic
	}
	applyAndNotify := func() {
		e.settings.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.OverlayCustomCSS = customCSS
			c.VoiceSubtitles.OverlayStyleJSON = styleJSON
			c.VoiceSubtitles.SetPartialMode(pm)
		})
		e.settings.syncVoiceSubtitlesPartialSelect()
		if statusMsg != "" {
			e.settings.setStatus(statusMsg)
		}
	}
	if asyncUI {
		if fyne.CurrentApp() != nil {
			fyne.Do(applyAndNotify)
		}
	} else {
		applyAndNotify()
	}
}

type pluginOverlayStyleEditor struct {
	settings *SettingsView
	card     *SectionCard

	widgetSelect *widget.Select
	selectorRow  fyne.CanvasObject
	formBox      *fyne.Container

	mu          sync.Mutex
	saveTimer   *time.Timer
	closed      bool
	syncing     bool
	widgets     []ws.PluginOverlayWidget
	labelToKey  map[string]string
	keyToLabel  map[string]string
	selectedKey string
	activeState config.PluginOverlayStyle
}

func newPluginOverlayStyleEditor(settings *SettingsView) *pluginOverlayStyleEditor {
	e := &pluginOverlayStyleEditor{
		settings:   settings,
		labelToKey: make(map[string]string),
		keyToLabel: make(map[string]string),
	}

	previewBtn := widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		if e.settings != nil {
			e.settings.openOverlayPreview()
		}
	})
	previewBtn.Importance = widget.MediumImportance

	resetBtn := widget.NewButtonWithIcon("Reset to Default", theme.ViewRefreshIcon(), func() {
		e.resetSelectedToDefault()
	})
	resetBtn.Importance = widget.LowImportance

	e.widgetSelect = widget.NewSelect(nil, func(selected string) {
		if e.syncing {
			return
		}
		if key, ok := e.labelToKey[selected]; ok && key != e.selectedKey {
			e.selectedKey = key
			e.rebuildSelectedForm()
		}
	})
	e.selectorRow = NewSubgroupBox(NewFormRow(130, "Overlay Widget:", e.widgetSelect))
	e.formBox = container.NewVBox()

	body := container.NewVBox(
		e.selectorRow,
		e.formBox,
	)

	e.card = NewSectionCard(
		"Plugin Overlay Styles",
		"Configure visual options, host theme integration, and custom CSS for plugin OBS widgets",
		body,
	)
	e.card.SetHeaderRight(container.NewHBox(previewBtn, resetBtn))
	e.RefreshWidgets()
	return e
}

func (e *pluginOverlayStyleEditor) Card() *SectionCard {
	return e.card
}

func (e *pluginOverlayStyleEditor) SelectWidget(key string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	e.selectedKey = key
	if lbl, ok := e.keyToLabel[key]; ok && e.widgetSelect != nil {
		e.syncing = true
		e.widgetSelect.SetSelected(lbl)
		e.syncing = false
	}
	e.rebuildSelectedForm()
}

func (e *pluginOverlayStyleEditor) RefreshWidgets() {
	if e.settings == nil || e.settings.session == nil {
		e.widgets = nil
		e.card.Hide()
		return
	}
	widgets := e.settings.session.ListPluginOverlayWidgets()
	e.widgets = widgets
	if len(widgets) == 0 {
		e.selectedKey = ""
		e.formBox.Objects = nil
		e.formBox.Refresh()
		e.card.Hide()
		return
	}
	e.card.Show()

	clear(e.labelToKey)
	clear(e.keyToLabel)
	labels := make([]string, 0, len(widgets))
	foundSelected := false
	for _, w := range widgets {
		lbl := strings.TrimSpace(w.Name)
		if lbl == "" {
			lbl = w.WidgetID
		}
		if strings.TrimSpace(w.PluginName) != "" {
			lbl = fmt.Sprintf("%s (%s)", lbl, w.PluginName)
		}
		if _, dup := e.labelToKey[lbl]; dup {
			lbl = fmt.Sprintf("%s [%s]", lbl, w.WidgetID)
		}
		labels = append(labels, lbl)
		e.labelToKey[lbl] = w.Key
		e.keyToLabel[w.Key] = lbl
		if w.Key == e.selectedKey {
			foundSelected = true
		}
	}
	if !foundSelected {
		e.selectedKey = widgets[0].Key
	}

	e.syncing = true
	e.widgetSelect.Options = labels
	if lbl, ok := e.keyToLabel[e.selectedKey]; ok {
		e.widgetSelect.SetSelected(lbl)
	}
	e.widgetSelect.Refresh()
	e.syncing = false

	if len(widgets) > 1 {
		e.selectorRow.Show()
	} else {
		e.selectorRow.Hide()
	}
	e.rebuildSelectedForm()
}

func (e *pluginOverlayStyleEditor) currentWidget() (ws.PluginOverlayWidget, bool) {
	for _, w := range e.widgets {
		if w.Key == e.selectedKey {
			return w, true
		}
	}
	return ws.PluginOverlayWidget{}, false
}

func pluginSchemaDefaults(w ws.PluginOverlayWidget) map[string]any {
	vals := make(map[string]any, len(w.StyleSchema))
	for _, f := range w.StyleSchema {
		if strings.TrimSpace(f.Key) != "" && f.Default != nil {
			vals[f.Key] = f.Default
		}
	}
	return vals
}

func normalizedPluginStyle(w ws.PluginOverlayWidget) config.PluginOverlayStyle {
	vals := pluginSchemaDefaults(w)
	maps.Copy(vals, w.Style.Values)
	return config.PluginOverlayStyle{
		Values:          vals,
		CustomCSS:       w.Style.CustomCSS,
		UseHostTheme:    w.SupportsHostTheme && w.Style.UseHostTheme,
		HideCardBorders: w.Style.HideCardBorders,
	}
}

func (e *pluginOverlayStyleEditor) rebuildSelectedForm() {
	w, ok := e.currentWidget()
	if !ok {
		e.formBox.Objects = nil
		e.formBox.Refresh()
		return
	}

	var win fyne.Window
	if e.settings != nil {
		win = e.settings.window
	}

	st := normalizedPluginStyle(w)
	e.activeState = st

	objs := make([]fyne.CanvasObject, 0, len(w.StyleSchema)+6)
	title := strings.TrimSpace(w.Name)
	if title == "" {
		title = w.WidgetID
	}
	if strings.TrimSpace(w.PluginName) != "" {
		title = fmt.Sprintf("%s (%s)", title, w.PluginName)
	}
	objs = append(objs, NewSubsectionHeader(title))
	if desc := strings.TrimSpace(w.Description); desc != "" {
		descLbl := widget.NewLabel(desc)
		descLbl.Wrapping = fyne.TextWrapWord
		objs = append(objs, container.NewThemeOverride(descLbl, &mutedTextTheme{}))
	}

	onChanged := func() {
		if e.syncing {
			return
		}
		e.scheduleSave(w.PluginUUID, w.WidgetID, title)
	}

	currentSection := ""
	var sectionRows []fyne.CanvasObject
	flushSection := func() {
		if len(sectionRows) > 0 {
			objs = append(objs, NewSubgroupBox(container.NewVBox(sectionRows...)))
			sectionRows = nil
		}
	}

	for _, f := range w.StyleSchema {
		if strings.TrimSpace(f.Key) == "" {
			continue
		}
		field := f
		if sec := strings.TrimSpace(field.Section); sec != "" && sec != currentSection {
			flushSection()
			currentSection = sec
			objs = append(objs, NewSubsectionHeader(sec))
		}
		if field.Type == "section" {
			flushSection()
			lbl := strings.TrimSpace(field.Label)
			if lbl == "" {
				lbl = field.Key
			}
			objs = append(objs, NewSubsectionHeader(lbl))
			continue
		}

		label := strings.TrimSpace(field.Label)
		if label == "" {
			label = field.Key
		}
		val := e.activeState.Values[field.Key]

		switch field.Type {
		case "bool":
			cb := widget.NewCheck(label, func(checked bool) {
				e.activeState.Values[field.Key] = checked
				onChanged()
			})
			bVal, _ := val.(bool)
			cb.SetChecked(bVal)
			sectionRows = append(sectionRows, cb)

		case "color":
			hexStr, _ := val.(string)
			if strings.TrimSpace(hexStr) == "" {
				hexStr = "#38bdf8"
			}
			var cf *overlayColorField
			cf = newOverlayColorField(win, label, hexStr, false, 100, func() {
				e.activeState.Values[field.Key] = cf.ColorHex()
				onChanged()
			})
			sectionRows = append(sectionRows, cf.Row())

		case "number":
			numVal := toFloat64(val)
			if field.Min != nil && field.Max != nil && *field.Max > *field.Min {
				sld := widget.NewSlider(*field.Min, *field.Max)
				if field.Step != nil && *field.Step > 0 {
					sld.Step = *field.Step
				} else {
					sld.Step = 1
				}
				sld.Value = max(*field.Min, min(*field.Max, numVal))
				readout := widget.NewLabel(strconv.FormatFloat(sld.Value, 'f', -1, 64))
				sld.OnChanged = func(v float64) {
					readout.SetText(strconv.FormatFloat(v, 'f', -1, 64))
					e.activeState.Values[field.Key] = v
					onChanged()
				}
				sectionRows = append(sectionRows, NewFormRow(210, label+":", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 52}, readout), sld)))
			} else {
				ent := NewScrollPassEntry()
				ent.SetText(strconv.FormatFloat(numVal, 'f', -1, 64))
				ent.OnChanged = func(txt string) {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(txt), 64); err == nil {
						e.activeState.Values[field.Key] = parsed
						onChanged()
					}
				}
				sectionRows = append(sectionRows, NewFormRow(210, label+":", ent))
			}

		case "select":
			optLabels := make([]string, 0, len(field.Options))
			lblToVal := make(map[string]string, len(field.Options))
			valToLbl := make(map[string]string, len(field.Options))
			for _, o := range field.Options {
				ol := strings.TrimSpace(o.Label)
				if ol == "" {
					ol = o.Value
				}
				optLabels = append(optLabels, ol)
				lblToVal[ol] = o.Value
				valToLbl[o.Value] = ol
			}
			sel := widget.NewSelect(optLabels, func(picked string) {
				if v, ok := lblToVal[picked]; ok {
					e.activeState.Values[field.Key] = v
				} else {
					e.activeState.Values[field.Key] = picked
				}
				onChanged()
			})
			curStr := fmt.Sprint(val)
			if val == nil {
				curStr = ""
			}
			if ol, ok := valToLbl[curStr]; ok {
				sel.SetSelected(ol)
			} else if len(optLabels) > 0 {
				sel.SetSelected(optLabels[0])
			}
			sectionRows = append(sectionRows, NewFormRow(210, label+":", wrapSelectMinWidth(sel, optLabels...)))

		case "multiline":
			ent := NewScrollPassEntry()
			ent.MultiLine = true
			ent.Wrapping = fyne.TextWrapWord
			ent.SetMinRowsVisible(3)
			if field.Placeholder != "" {
				ent.SetPlaceHolder(field.Placeholder)
			}
			if val != nil {
				ent.SetText(fmt.Sprint(val))
			}
			ent.OnChanged = func(txt string) {
				e.activeState.Values[field.Key] = txt
				onChanged()
			}
			sectionRows = append(sectionRows, widget.NewLabelWithStyle(label, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), ent)

		case "info":
			infoStr := ""
			if val != nil {
				infoStr = fmt.Sprint(val)
			}
			infoLbl := widget.NewLabel(infoStr)
			infoLbl.Wrapping = fyne.TextWrapWord
			sectionRows = append(sectionRows, NewFormRow(210, label+":", container.NewThemeOverride(infoLbl, &mutedTextTheme{})))

		default:
			ent := NewScrollPassEntry()
			if field.Placeholder != "" {
				ent.SetPlaceHolder(field.Placeholder)
			}
			if val != nil {
				ent.SetText(fmt.Sprint(val))
			}
			ent.OnChanged = func(txt string) {
				e.activeState.Values[field.Key] = txt
				onChanged()
			}
			sectionRows = append(sectionRows, NewFormRow(210, label+":", ent))
		}

		if help := strings.TrimSpace(field.Help); help != "" {
			hLbl := widget.NewLabel(help)
			hLbl.Wrapping = fyne.TextWrapWord
			sectionRows = append(sectionRows, container.NewThemeOverride(hLbl, &mutedTextTheme{}))
		}
	}
	flushSection()

	var themeRows []fyne.CanvasObject
	bordersCheck := widget.NewCheck("Show Card Borders & Drop Shadow", func(checked bool) {
		e.activeState.HideCardBorders = !checked
		onChanged()
	})
	bordersCheck.SetChecked(!e.activeState.HideCardBorders)
	themeRows = append(themeRows, bordersCheck)

	if w.SupportsHostTheme {
		hostThemeCheck := widget.NewCheck("Match TownCrier Overlay Theme", func(checked bool) {
			e.activeState.UseHostTheme = checked
			onChanged()
		})
		hostThemeCheck.SetChecked(e.activeState.UseHostTheme)
		themeRows = append(themeRows, hostThemeCheck)
	}

	if w.AllowCustomCSS {
		cssEnt := NewScrollPassEntry()
		cssEnt.MultiLine = true
		cssEnt.Wrapping = fyne.TextWrapWord
		cssEnt.SetMinRowsVisible(4)
		cssEnt.SetPlaceHolder(".card { border-radius: 16px; }")
		cssEnt.SetText(e.activeState.CustomCSS)
		cssEnt.OnChanged = func(txt string) {
			e.activeState.CustomCSS = txt
			onChanged()
		}
		themeRows = append(themeRows,
			widget.NewLabelWithStyle("Custom CSS", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			cssEnt,
		)
	}

	objs = append(objs,
		NewSubsectionHeader("Theme & Custom CSS"),
		NewSubgroupBox(container.NewVBox(themeRows...)),
	)

	e.formBox.Objects = objs
	e.formBox.Refresh()
}

func toFloat64(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return parsed
		}
	}
	return 0
}

func clonePluginOverlayStyle(st config.PluginOverlayStyle) config.PluginOverlayStyle {
	out := config.PluginOverlayStyle{
		CustomCSS:       st.CustomCSS,
		UseHostTheme:    st.UseHostTheme,
		HideCardBorders: st.HideCardBorders,
	}
	if st.Values != nil {
		out.Values = maps.Clone(st.Values)
	}
	return out
}

func (e *pluginOverlayStyleEditor) resetSelectedToDefault() {
	w, ok := e.currentWidget()
	if !ok {
		return
	}
	e.mu.Lock()
	if e.saveTimer != nil {
		e.saveTimer.Stop()
		e.saveTimer = nil
	}
	e.mu.Unlock()

	def := config.PluginOverlayStyle{
		Values:          pluginSchemaDefaults(w),
		CustomCSS:       "",
		UseHostTheme:    false,
		HideCardBorders: false,
	}
	for i := range e.widgets {
		if e.widgets[i].Key == w.Key {
			e.widgets[i].Style = clonePluginOverlayStyle(def)
			break
		}
	}
	e.syncing = true
	e.rebuildSelectedForm()
	e.syncing = false

	title := strings.TrimSpace(w.Name)
	if title == "" {
		title = w.WidgetID
	}
	e.persist(w.PluginUUID, w.WidgetID, def, "✓ Reset "+title+" to Default.", false)
}

func (e *pluginOverlayStyleEditor) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.closed = true
	if e.saveTimer != nil {
		e.saveTimer.Stop()
		e.saveTimer = nil
	}
	e.mu.Unlock()
}

func (e *pluginOverlayStyleEditor) scheduleSave(pluginUUID, widgetID, title string) {
	snapshot := clonePluginOverlayStyle(e.activeState)
	key := ws.PluginWidgetLayoutKey(pluginUUID, widgetID)
	for i := range e.widgets {
		if e.widgets[i].Key == key {
			e.widgets[i].Style = clonePluginOverlayStyle(snapshot)
			break
		}
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	if e.saveTimer != nil {
		e.saveTimer.Stop()
	}
	e.saveTimer = time.AfterFunc(150*time.Millisecond, func() {
		e.mu.Lock()
		closed := e.closed
		e.mu.Unlock()
		if closed {
			return
		}
		e.persist(pluginUUID, widgetID, snapshot, "✓ Auto-saved & Live-Updated "+title+".", true)
	})
	e.mu.Unlock()
}

func (e *pluginOverlayStyleEditor) persist(pluginUUID, widgetID string, st config.PluginOverlayStyle, statusMsg string, asyncUI bool) {
	if e.settings == nil {
		return
	}
	if e.settings.session != nil {
		_ = e.settings.session.SavePluginOverlayStyle(pluginUUID, widgetID, st)
		if srv := e.settings.session.WSServer(); srv != nil {
			var styleJSON string
			if cfg := e.settings.currentConfig(); cfg != nil {
				styleJSON = cfg.WebSocket.OverlayStyleJSON
			}
			srv.BroadcastPluginStyle(pluginUUID, widgetID, st, ws.ResolveHostThemeVars(styleJSON))
			srv.BroadcastOverlayReload()
		}
		if statusMsg != "" {
			if asyncUI {
				if fyne.CurrentApp() != nil {
					fyne.Do(func() { e.settings.setStatus(statusMsg) })
				}
			} else {
				e.settings.setStatus(statusMsg)
			}
		}
		return
	}
	key := ws.PluginOverlayStyleStorageKey(pluginUUID, widgetID)
	applyAndNotify := func() {
		e.settings.updateConfig(func(c *config.Config) {
			if c.WebSocket.PluginOverlayStyles == nil {
				c.WebSocket.PluginOverlayStyles = make(map[string]config.PluginOverlayStyle)
			}
			c.WebSocket.PluginOverlayStyles[key] = clonePluginOverlayStyle(st)
		})
		if statusMsg != "" {
			e.settings.setStatus(statusMsg)
		}
	}
	if asyncUI {
		if fyne.CurrentApp() != nil {
			fyne.Do(applyAndNotify)
		}
	} else {
		applyAndNotify()
	}
}
