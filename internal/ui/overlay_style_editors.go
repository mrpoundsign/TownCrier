package ui

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type platformEventColorFields struct {
	positive   *overlayColorField
	actionable *overlayColorField
	mod        *overlayColorField
}

type eventColorPickerGroup struct {
	eventColorsByPlatform *widget.Check
	evColorPositive       *overlayColorField
	evColorActionable     *overlayColorField
	evColorMod            *overlayColorField
	globalEvColorsBox     *fyne.Container
	platEvColorsBox       *fyne.Container
	platEvGroups          map[string]*fyne.Container
	platEvFields          map[string]*platformEventColorFields
	platEvEmptyHint       fyne.CanvasObject
}

var eventColorPlatformOrder = []struct {
	key   string
	label string
}{
	{key: "twitch", label: "Twitch"},
	{key: "youtube", label: "YouTube"},
	{key: "kick", label: "Kick"},
	{key: "tiktok", label: "TikTok"},
}

func newEventColorPickerGroup(win fyne.Window, isSyncing func() bool, getConfig func() *config.Config, relayout func(), onChanged func()) *eventColorPickerGroup {
	g := &eventColorPickerGroup{
		platEvGroups: make(map[string]*fyne.Container, len(eventColorPlatformOrder)),
		platEvFields: make(map[string]*platformEventColorFields, len(eventColorPlatformOrder)),
	}

	g.evColorPositive = newOverlayColorField(win, "Positive", "#34d399", false, 100, onChanged)
	g.evColorActionable = newOverlayColorField(win, "Actionable", "#f59e0b", false, 100, onChanged)
	g.evColorMod = newOverlayColorField(win, "Moderation", "#ef4444", false, 100, onChanged)

	g.globalEvColorsBox = container.NewVBox(
		g.evColorPositive.Row(),
		g.evColorActionable.Row(),
		g.evColorMod.Row(),
	)

	hintLbl := widget.NewLabel("No platforms enabled yet — enable a platform on its tab to customize per-platform event colors (currently using Global defaults).")
	hintLbl.Wrapping = fyne.TextWrapWord
	g.platEvEmptyHint = container.NewThemeOverride(hintLbl, sharedMutedTextTheme)

	platObjs := make([]fyne.CanvasObject, 0, len(eventColorPlatformOrder)+1)
	platObjs = append(platObjs, g.platEvEmptyHint)
	for _, p := range eventColorPlatformOrder {
		fields := &platformEventColorFields{
			positive:   newOverlayColorField(win, "Positive", "#34d399", false, 100, onChanged),
			actionable: newOverlayColorField(win, "Actionable", "#f59e0b", false, 100, onChanged),
			mod:        newOverlayColorField(win, "Moderation", "#ef4444", false, 100, onChanged),
		}
		g.platEvFields[p.key] = fields
		hdr := widget.NewLabelWithStyle(p.label, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		grp := container.NewVBox(
			hdr,
			fields.positive.Row(),
			fields.actionable.Row(),
			fields.mod.Row(),
		)
		g.platEvGroups[p.key] = grp
		platObjs = append(platObjs, grp)
	}
	g.platEvColorsBox = container.NewVBox(platObjs...)
	g.platEvColorsBox.Hide()

	g.eventColorsByPlatform = widget.NewCheck("Per-Platform Event Colors (by Enabled Platform)", func(bool) {
		if isSyncing != nil && isSyncing() {
			return
		}
		var cfg *config.Config
		if getConfig != nil {
			cfg = getConfig()
		}
		g.syncEventColorMode(cfg)
		if relayout != nil {
			relayout()
		}
		if onChanged != nil {
			onChanged()
		}
	})
	return g
}

func (g *eventColorPickerGroup) buildSectionContent() fyne.CanvasObject {
	legendLbl := widget.NewLabel("Positive: follow, sub, cheer, gift, super chat, raid, like, streak · Actionable: redeem, held · Moderation: delete, ban, clear")
	legendLbl.Wrapping = fyne.TextWrapWord
	return NewSubgroupBox(container.NewVBox(
		g.eventColorsByPlatform,
		container.NewThemeOverride(legendLbl, sharedMutedTextTheme),
		g.globalEvColorsBox,
		g.platEvColorsBox,
	))
}

func (g *eventColorPickerGroup) syncEventColorMode(cfg *config.Config) {
	if g == nil || g.eventColorsByPlatform == nil {
		return
	}
	if !g.eventColorsByPlatform.Checked {
		g.globalEvColorsBox.Show()
		g.platEvColorsBox.Hide()
		return
	}
	g.globalEvColorsBox.Hide()
	g.platEvColorsBox.Show()
	enabledCount := 0
	for _, p := range eventColorPlatformOrder {
		grp := g.platEvGroups[p.key]
		if grp == nil {
			continue
		}
		enabled := true
		if cfg != nil {
			pCfg, ok := cfg.Platforms[p.key]
			enabled = ok && pCfg.Enabled
		}
		if enabled {
			grp.Show()
			enabledCount++
		} else {
			grp.Hide()
		}
	}
	if cfg != nil && enabledCount == 0 {
		g.platEvEmptyHint.Show()
	} else {
		g.platEvEmptyHint.Hide()
	}
	g.platEvColorsBox.Refresh()
}

func (g *eventColorPickerGroup) applyState(st ws.ChatTTSOverlayStyle, cfg *config.Config) {
	g.eventColorsByPlatform.SetChecked(st.EventColorsByPlatform)
	g.evColorPositive.SetColorHex(st.EventColorPositive)
	g.evColorActionable.SetColorHex(st.EventColorActionable)
	g.evColorMod.SetColorHex(st.EventColorMod)
	for _, p := range eventColorPlatformOrder {
		fields := g.platEvFields[p.key]
		if fields == nil {
			continue
		}
		cols := st.EffectivePlatformEventColors(p.key)
		fields.positive.SetColorHex(cols.Positive)
		fields.actionable.SetColorHex(cols.Actionable)
		fields.mod.SetColorHex(cols.Mod)
	}
	g.syncEventColorMode(cfg)
}

func (g *eventColorPickerGroup) writeState(st *ws.ChatTTSOverlayStyle) {
	st.EventColorsByPlatform = g.eventColorsByPlatform.Checked
	st.EventColorPositive = g.evColorPositive.ColorHex()
	st.EventColorActionable = g.evColorActionable.ColorHex()
	st.EventColorMod = g.evColorMod.ColorHex()
	platMap := make(map[string]ws.PlatformEventColors, len(eventColorPlatformOrder))
	for _, p := range eventColorPlatformOrder {
		fields := g.platEvFields[p.key]
		if fields == nil {
			continue
		}
		platMap[p.key] = ws.PlatformEventColors{
			Positive:   fields.positive.ColorHex(),
			Actionable: fields.actionable.ColorHex(),
			Mod:        fields.mod.ColorHex(),
		}
	}
	st.PlatformEventColors = platMap
}

func newOverlayFoldingSection(title string, detail fyne.CanvasObject, onRelayout func()) *fyne.Container {
	expanded := false
	detailWrap := container.NewVBox(detail)
	detailWrap.Hide()

	var root *fyne.Container
	var toggleBtn *widget.Button
	toggleBtn = widget.NewButtonWithIcon(title, theme.NavigateNextIcon(), func() {
		expanded = !expanded
		if expanded {
			toggleBtn.SetIcon(theme.MenuDropDownIcon())
			detailWrap.Show()
		} else {
			toggleBtn.SetIcon(theme.NavigateNextIcon())
			detailWrap.Hide()
		}
		toggleBtn.Refresh()
		if root != nil {
			root.Refresh()
		}
		if onRelayout != nil {
			onRelayout()
		}
	})
	toggleBtn.Alignment = widget.ButtonAlignLeading
	toggleBtn.Importance = widget.MediumImportance

	root = container.NewVBox(toggleBtn, detailWrap)
	return root
}

type chatTTSStyleEditor struct {
	settings   *SettingsView
	card       *SectionCard
	globalBody fyne.CanvasObject
	chatBody   fyne.CanvasObject
	ttsBody    fyne.CanvasObject

	// Global Theme controls
	bgColor          *overlayColorField
	paidBgColor      *overlayColorField
	borderColor      *overlayColorField
	nameColor        *overlayColorField
	textColor        *overlayColorField
	transColor       *overlayColorField
	showCardBorders  *widget.Check
	fontScaleSlider  *widget.Slider
	fontScaleLbl     *widget.Label
	cardRadiusSlider *widget.Slider
	cardRadiusLbl    *widget.Label

	// Chat-specific controls + independent color/style override
	platformBadgeMode  *widget.Select
	showUserAvatars    *widget.Check
	useUserNameColors  *widget.Check
	platformNameColors *widget.Check
	platformRowColors  *widget.Check
	platBgTwitch       *overlayColorField
	platBgYouTube      *overlayColorField
	platBgKick         *overlayColorField
	platBgTikTok       *overlayColorField
	eventTypeColors    *widget.Check
	*eventColorPickerGroup
	showStatusIcon    *widget.Check
	showOriginalTrans *widget.Check
	chatOverrideCheck *widget.Check
	chatOverrideBox   *fyne.Container
	chatBgColor       *overlayColorField
	chatPaidBgColor   *overlayColorField
	chatBorderColor   *overlayColorField
	chatNameColor     *overlayColorField
	chatTextColor     *overlayColorField
	chatTransColor    *overlayColorField
	chatShowBorders   *widget.Check
	chatFontScaleSld  *widget.Slider
	chatFontScaleLbl  *widget.Label
	chatCardRadiusSld *widget.Slider
	chatCardRadiusLbl *widget.Label

	// Now-Speaking (TTS) controls + independent color/style override
	ttsPlatformBadgeMode *widget.Select
	showVoicePill        *widget.Check
	ttsOverrideCheck     *widget.Check
	ttsOverrideBox       *fyne.Container
	ttsBgColor           *overlayColorField
	ttsBorderColor       *overlayColorField
	ttsNameColor         *overlayColorField
	ttsTextColor         *overlayColorField
	ttsShowBorders       *widget.Check
	ttsFontScaleSld      *widget.Slider
	ttsFontScaleLbl      *widget.Label
	ttsCardRadiusSld     *widget.Slider
	ttsCardRadiusLbl     *widget.Label

	bus         *UIBus
	ownBus      bool
	tasks       *TaskRunner
	closed      atomic.Bool
	pendingSave atomic.Pointer[stylePendingSave]
	syncing     bool
	syncSave    bool
}

type stylePendingSave struct {
	customCSS string
	styleJSON string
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
	var bus *UIBus
	ownBus := false
	if settings != nil {
		bus = settings.ensureBus()
	} else {
		bus = NewUIBus()
		ownBus = true
	}
	e := &chatTTSStyleEditor{
		settings: settings,
		bus:      bus,
		ownBus:   ownBus,
		tasks:    NewTaskRunner(context.Background(), bus),
		syncing:  true,
	}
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
		e.scheduleSave("Auto-saved & Live-Updated Chat & Now-Speaking Style.")
	}

	makeSliderRow := func(minV, maxV, initV float64, unit string, onChange func()) (*widget.Slider, *widget.Label) {
		lbl := widget.NewLabel(fmt.Sprintf("%d%s", int(math.Round(initV)), unit))
		sld := widget.NewSlider(minV, maxV)
		sld.Step = 1
		sld.Value = initV
		sld.OnChanged = func(val float64) {
			iv := max(int(minV), min(int(maxV), int(math.Round(val))))
			lbl.SetText(fmt.Sprintf("%d%s", iv, unit))
			onChange()
		}
		return sld, lbl
	}

	// 1. Global Overlay Colors & Theme
	e.bgColor = newOverlayColorField(win, "Card / Message Background", "#0f172a", true, 86, onChanged)
	e.paidBgColor = newOverlayColorField(win, "Paid / Alert Background", "#1e293b", true, 94, onChanged)
	e.borderColor = newOverlayColorField(win, "Card Border Color", "#38bdf8", false, 100, onChanged)
	e.nameColor = newOverlayColorField(win, "Accent / Username / Badge Color", "#38bdf8", false, 100, onChanged)
	e.textColor = newOverlayColorField(win, "Primary Text Color", "#f8fafc", false, 100, onChanged)
	e.transColor = newOverlayColorField(win, "Secondary / Foreign Text Color", "#bae6fd", false, 100, onChanged)

	makeCheck := func(label string, checked bool) *widget.Check {
		cb := widget.NewCheck(label, func(bool) { onChanged() })
		cb.SetChecked(checked)
		return cb
	}
	e.showCardBorders = makeCheck("Show Card Borders & Drop Shadow", true)
	e.fontScaleSlider, e.fontScaleLbl = makeSliderRow(70, 200, 100, "%", onChanged)
	e.cardRadiusSlider, e.cardRadiusLbl = makeSliderRow(0, 24, 10, "px", onChanged)

	globalColorsBox := NewSubgroupBox(container.NewVBox(
		e.bgColor.Row(),
		e.paidBgColor.Row(),
		e.borderColor.Row(),
		e.nameColor.Row(),
		e.textColor.Row(),
		e.transColor.Row(),
	))
	globalShapeBox := NewSubgroupBox(container.NewVBox(
		e.showCardBorders,
		NewFormRow(210, "Font Size Scale:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.fontScaleLbl), e.fontScaleSlider)),
		NewFormRow(210, "Corner Radius:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.cardRadiusLbl), e.cardRadiusSlider)),
	))
	globalResetBtn := widget.NewButtonWithIcon("Reset Global Theme to Default", theme.ViewRefreshIcon(), func() {
		e.resetToDefault()
	})
	globalResetBtn.Importance = widget.LowImportance
	globalHelp := widget.NewLabel("Shared default colors, borders, font scale, and corner radius for Live Chat, Now Speaking, Voice Subtitles, and host-themed plugins.")
	globalHelp.Wrapping = fyne.TextWrapWord

	e.globalBody = container.NewVBox(
		container.NewBorder(nil, nil, nil, globalResetBtn, container.NewThemeOverride(globalHelp, sharedMutedTextTheme)),
		NewSubsectionHeader("Shared Colors & Backgrounds"),
		globalColorsBox,
		NewSubsectionHeader("Shared Typography & Shape"),
		globalShapeBox,
	)

	// 2. Live Chat Style & Options (independent tree)
	e.platformBadgeMode = widget.NewSelect(platformBadgeModeLabels, func(sel string) {
		if !e.syncing && e.ttsPlatformBadgeMode != nil && e.ttsPlatformBadgeMode.Selected != sel {
			e.syncing = true
			e.ttsPlatformBadgeMode.SetSelected(sel)
			e.syncing = false
		}
		onChanged()
	})
	e.platformBadgeMode.SetSelected(platformBadgeModeToLabel("tag"))
	e.showUserAvatars = makeCheck("Show User Avatars (Profile Icons)", false)
	e.useUserNameColors = makeCheck("Use Chatter's Platform Name Color (Twitch / Kick)", false)
	e.platformNameColors = makeCheck("Color Usernames by Platform", false)
	e.platformRowColors = makeCheck("Color Message Background by Platform", false)
	e.eventTypeColors = makeCheck("Colorize by Event Type", true)
	e.showStatusIcon = makeCheck("Show TTS Status Icons (Speaking / Queued)", true)
	e.showOriginalTrans = makeCheck("Show Original Foreign Text Line", true)

	e.platBgTwitch = newOverlayColorField(win, "Twitch Background", "#1c1433", false, 100, onChanged)
	e.platBgYouTube = newOverlayColorField(win, "YouTube Background", "#2a1219", false, 100, onChanged)
	e.platBgKick = newOverlayColorField(win, "Kick Background", "#102418", false, 100, onChanged)
	e.platBgTikTok = newOverlayColorField(win, "TikTok Background", "#11222d", false, 100, onChanged)

	relayout := func() {
		if e.chatBody != nil {
			e.chatBody.Refresh()
		}
		if e.settings != nil {
			e.settings.refreshOverlayLayout()
		}
	}
	e.eventColorPickerGroup = newEventColorPickerGroup(
		win,
		func() bool { return e.syncing },
		func() *config.Config {
			if e.settings != nil {
				return e.settings.readConfig()
			}
			return nil
		},
		relayout,
		onChanged,
	)

	e.chatBgColor = newOverlayColorField(win, "Message Background", "#0f172a", true, 86, onChanged)
	e.chatPaidBgColor = newOverlayColorField(win, "Paid / Alert Background", "#1e293b", true, 94, onChanged)
	e.chatBorderColor = newOverlayColorField(win, "Card Border Color", "#38bdf8", false, 100, onChanged)
	e.chatNameColor = newOverlayColorField(win, "Username Color", "#38bdf8", false, 100, onChanged)
	e.chatTextColor = newOverlayColorField(win, "Message Text Color", "#f8fafc", false, 100, onChanged)
	e.chatTransColor = newOverlayColorField(win, "Original Foreign Text Color", "#bae6fd", false, 100, onChanged)
	e.chatShowBorders = makeCheck("Show Card Borders & Drop Shadow", true)
	e.chatFontScaleSld, e.chatFontScaleLbl = makeSliderRow(70, 200, 100, "%", onChanged)
	e.chatCardRadiusSld, e.chatCardRadiusLbl = makeSliderRow(0, 24, 10, "px", onChanged)

	e.chatOverrideBox = container.NewVBox(NewSubgroupBox(container.NewVBox(
		e.chatBgColor.Row(),
		e.chatPaidBgColor.Row(),
		e.chatBorderColor.Row(),
		e.chatNameColor.Row(),
		e.chatTextColor.Row(),
		e.chatTransColor.Row(),
		e.chatShowBorders,
		NewFormRow(210, "Font Size Scale:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.chatFontScaleLbl), e.chatFontScaleSld)),
		NewFormRow(210, "Corner Radius:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.chatCardRadiusLbl), e.chatCardRadiusSld)),
	)))
	e.chatOverrideBox.Hide()

	e.chatOverrideCheck = widget.NewCheck("Override Global Colors & Style", func(checked bool) {
		if checked {
			if !e.syncing {
				e.seedChatOverrideFromGlobal()
			}
			e.chatOverrideBox.Show()
		} else {
			e.chatOverrideBox.Hide()
		}
		if e.chatBody != nil {
			e.chatBody.Refresh()
		}
		if e.settings != nil {
			e.settings.refreshOverlayLayout()
		}
		onChanged()
	})

	chatElementsBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(150, "Platform Badge:", wrapSelectMinWidth(e.platformBadgeMode, platformBadgeModeLabels...)),
		container.NewGridWithColumns(2,
			e.showUserAvatars,
			e.useUserNameColors,
			e.platformNameColors,
			e.platformRowColors,
			e.eventTypeColors,
			e.showStatusIcon,
			e.showOriginalTrans,
		),
	))

	platBgSection := newOverlayFoldingSection("Platform Row Backgrounds", NewSubgroupBox(container.NewVBox(
		e.platBgTwitch.Row(),
		e.platBgYouTube.Row(),
		e.platBgKick.Row(),
		e.platBgTikTok.Row(),
	)), relayout)
	eventColorsSection := newOverlayFoldingSection(
		"Event Type Colors",
		e.buildSectionContent(),
		relayout,
	)

	chatItems := make([]fyne.CanvasObject, 0, 10)
	if settings != nil {
		chatItems = append(chatItems,
			NewSubsectionHeader("Chat Feed Options"),
			settings.buildChatTTSBehaviorSection(),
		)
	}
	chatItems = append(chatItems,
		NewSubsectionHeader("Elements & Visibility"),
		chatElementsBox,
		platBgSection,
		eventColorsSection,
		NewSubsectionHeader("Colors & Shape"),
		e.chatOverrideCheck,
		e.chatOverrideBox,
	)
	e.chatBody = container.NewVBox(chatItems...)

	// 3. Now Speaking (TTS) Style & Options (independent tree)
	e.ttsPlatformBadgeMode = widget.NewSelect(platformBadgeModeLabels, func(sel string) {
		if !e.syncing && e.platformBadgeMode != nil && e.platformBadgeMode.Selected != sel {
			e.syncing = true
			e.platformBadgeMode.SetSelected(sel)
			e.syncing = false
		}
		onChanged()
	})
	e.ttsPlatformBadgeMode.SetSelected(platformBadgeModeToLabel("tag"))
	e.showVoicePill = makeCheck("Show Voice Badge on Now-Speaking", true)

	e.ttsBgColor = newOverlayColorField(win, "Card Background", "#0f172a", true, 86, onChanged)
	e.ttsBorderColor = newOverlayColorField(win, "Card Border Color", "#38bdf8", false, 100, onChanged)
	e.ttsNameColor = newOverlayColorField(win, "Speaker Name Color", "#38bdf8", false, 100, onChanged)
	e.ttsTextColor = newOverlayColorField(win, "Caption Text Color", "#f8fafc", false, 100, onChanged)
	e.ttsShowBorders = makeCheck("Show Card Borders & Drop Shadow", true)
	e.ttsFontScaleSld, e.ttsFontScaleLbl = makeSliderRow(70, 200, 100, "%", onChanged)
	e.ttsCardRadiusSld, e.ttsCardRadiusLbl = makeSliderRow(0, 24, 10, "px", onChanged)

	e.ttsOverrideBox = container.NewVBox(NewSubgroupBox(container.NewVBox(
		e.ttsBgColor.Row(),
		e.ttsBorderColor.Row(),
		e.ttsNameColor.Row(),
		e.ttsTextColor.Row(),
		e.ttsShowBorders,
		NewFormRow(210, "Font Size Scale:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.ttsFontScaleLbl), e.ttsFontScaleSld)),
		NewFormRow(210, "Corner Radius:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.ttsCardRadiusLbl), e.ttsCardRadiusSld)),
	)))
	e.ttsOverrideBox.Hide()

	e.ttsOverrideCheck = widget.NewCheck("Override Global Colors & Style", func(checked bool) {
		if checked {
			if !e.syncing {
				e.seedTTSOverrideFromGlobal()
			}
			e.ttsOverrideBox.Show()
		} else {
			e.ttsOverrideBox.Hide()
		}
		if e.ttsBody != nil {
			e.ttsBody.Refresh()
		}
		if e.settings != nil {
			e.settings.refreshOverlayLayout()
		}
		onChanged()
	})

	ttsElementsBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(150, "Platform Badge:", wrapSelectMinWidth(e.ttsPlatformBadgeMode, platformBadgeModeLabels...)),
		e.showVoicePill,
	))

	e.ttsBody = container.NewVBox(
		NewSubsectionHeader("Elements & Visibility"),
		ttsElementsBox,
		NewSubsectionHeader("Colors & Shape"),
		e.ttsOverrideCheck,
		e.ttsOverrideBox,
	)

	e.card = NewSectionCard(
		"Global Overlay Colors & Theme",
		"Shared defaults for Live Chat, Now Speaking, Voice Subtitles, and host-themed plugins",
		e.globalBody,
	)
	e.card.SetHeaderRight(container.NewHBox(previewBtn, resetBtn))
	e.syncing = false
	e.RefreshFromConfig()
	return e
}

func (e *chatTTSStyleEditor) Card() *SectionCard {
	return e.card
}

func (e *chatTTSStyleEditor) Content() fyne.CanvasObject {
	return e.globalBody
}

func (e *chatTTSStyleEditor) GlobalThemeContent() fyne.CanvasObject {
	return e.globalBody
}

func (e *chatTTSStyleEditor) ChatContent() fyne.CanvasObject {
	return e.chatBody
}

func (e *chatTTSStyleEditor) TTSContent() fyne.CanvasObject {
	return e.ttsBody
}

func (e *chatTTSStyleEditor) seedChatOverrideFromGlobal() {
	e.syncing = true
	defer func() { e.syncing = false }()
	e.chatBgColor.SetColorHex(e.bgColor.ColorHex())
	e.chatBgColor.SetOpacity(e.bgColor.Opacity())
	e.chatPaidBgColor.SetColorHex(e.paidBgColor.ColorHex())
	e.chatPaidBgColor.SetOpacity(e.paidBgColor.Opacity())
	e.chatBorderColor.SetColorHex(e.borderColor.ColorHex())
	e.chatNameColor.SetColorHex(e.nameColor.ColorHex())
	e.chatTextColor.SetColorHex(e.textColor.ColorHex())
	e.chatTransColor.SetColorHex(e.transColor.ColorHex())
	e.chatShowBorders.SetChecked(e.showCardBorders.Checked)
	e.chatFontScaleSld.Value = e.fontScaleSlider.Value
	e.chatFontScaleSld.Refresh()
	e.chatFontScaleLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(e.fontScaleSlider.Value))))
	e.chatCardRadiusSld.Value = e.cardRadiusSlider.Value
	e.chatCardRadiusSld.Refresh()
	e.chatCardRadiusLbl.SetText(fmt.Sprintf("%dpx", int(math.Round(e.cardRadiusSlider.Value))))
}

func (e *chatTTSStyleEditor) seedTTSOverrideFromGlobal() {
	e.syncing = true
	defer func() { e.syncing = false }()
	e.ttsBgColor.SetColorHex(e.bgColor.ColorHex())
	e.ttsBgColor.SetOpacity(e.bgColor.Opacity())
	e.ttsBorderColor.SetColorHex(e.borderColor.ColorHex())
	e.ttsNameColor.SetColorHex(e.nameColor.ColorHex())
	e.ttsTextColor.SetColorHex(e.textColor.ColorHex())
	e.ttsShowBorders.SetChecked(e.showCardBorders.Checked)
	e.ttsFontScaleSld.Value = e.fontScaleSlider.Value
	e.ttsFontScaleSld.Refresh()
	e.ttsFontScaleLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(e.fontScaleSlider.Value))))
	e.ttsCardRadiusSld.Value = e.cardRadiusSlider.Value
	e.ttsCardRadiusSld.Refresh()
	e.ttsCardRadiusLbl.SetText(fmt.Sprintf("%dpx", int(math.Round(e.cardRadiusSlider.Value))))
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
	if e.ttsPlatformBadgeMode != nil {
		e.ttsPlatformBadgeMode.SetSelected(platformBadgeModeToLabel(st.PlatformBadgeMode))
	}
	e.showUserAvatars.SetChecked(st.ShowUserAvatars)
	e.useUserNameColors.SetChecked(st.UseUserNameColors)
	e.platformNameColors.SetChecked(st.PlatformNameColors)
	e.platformRowColors.SetChecked(st.PlatformRowColors)
	e.platBgTwitch.SetColorHex(st.PlatformBgTwitch)
	e.platBgYouTube.SetColorHex(st.PlatformBgYouTube)
	e.platBgKick.SetColorHex(st.PlatformBgKick)
	e.platBgTikTok.SetColorHex(st.PlatformBgTikTok)
	e.eventTypeColors.SetChecked(st.EventTypeColors)
	var cfg *config.Config
	if e.settings != nil {
		cfg = e.settings.currentConfig()
	}
	e.eventColorPickerGroup.applyState(st, cfg)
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

	chatOv := ws.DefaultOverlayColorOverride(st)
	if st.ChatOverride != nil {
		chatOv = *st.ChatOverride
	}
	e.chatOverrideCheck.SetChecked(chatOv.Enabled)
	e.chatBgColor.SetColorHex(chatOv.BgColor)
	e.chatBgColor.SetOpacity(int(math.Round(chatOv.BgOpacity)))
	e.chatPaidBgColor.SetColorHex(chatOv.PaidBgColor)
	e.chatPaidBgColor.SetOpacity(int(math.Round(chatOv.PaidBgOpacity)))
	e.chatBorderColor.SetColorHex(chatOv.BorderColor)
	e.chatNameColor.SetColorHex(chatOv.NameColor)
	e.chatTextColor.SetColorHex(chatOv.TextColor)
	e.chatTransColor.SetColorHex(chatOv.TransColor)
	e.chatShowBorders.SetChecked(chatOv.ShowCardBorders)
	e.chatFontScaleSld.Value = chatOv.FontScale
	e.chatFontScaleSld.Refresh()
	e.chatFontScaleLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(chatOv.FontScale))))
	e.chatCardRadiusSld.Value = chatOv.CardRadius
	e.chatCardRadiusSld.Refresh()
	e.chatCardRadiusLbl.SetText(fmt.Sprintf("%dpx", int(math.Round(chatOv.CardRadius))))
	if chatOv.Enabled {
		e.chatOverrideBox.Show()
	} else {
		e.chatOverrideBox.Hide()
	}

	ttsOv := ws.DefaultOverlayColorOverride(st)
	if st.TTSOverride != nil {
		ttsOv = *st.TTSOverride
	}
	e.ttsOverrideCheck.SetChecked(ttsOv.Enabled)
	e.ttsBgColor.SetColorHex(ttsOv.BgColor)
	e.ttsBgColor.SetOpacity(int(math.Round(ttsOv.BgOpacity)))
	e.ttsBorderColor.SetColorHex(ttsOv.BorderColor)
	e.ttsNameColor.SetColorHex(ttsOv.NameColor)
	e.ttsTextColor.SetColorHex(ttsOv.TextColor)
	e.ttsShowBorders.SetChecked(ttsOv.ShowCardBorders)
	e.ttsFontScaleSld.Value = ttsOv.FontScale
	e.ttsFontScaleSld.Refresh()
	e.ttsFontScaleLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(ttsOv.FontScale))))
	e.ttsCardRadiusSld.Value = ttsOv.CardRadius
	e.ttsCardRadiusSld.Refresh()
	e.ttsCardRadiusLbl.SetText(fmt.Sprintf("%dpx", int(math.Round(ttsOv.CardRadius))))
	if ttsOv.Enabled {
		e.ttsOverrideBox.Show()
	} else {
		e.ttsOverrideBox.Hide()
	}
}

func (e *chatTTSStyleEditor) readState() ws.ChatTTSOverlayStyle {
	badgeMode := platformBadgeLabelToMode(e.platformBadgeMode.Selected)
	var chatOv *ws.OverlayColorOverride
	if e.chatOverrideCheck != nil && e.chatOverrideCheck.Checked {
		chatOv = &ws.OverlayColorOverride{
			Enabled:         true,
			BgColor:         e.chatBgColor.ColorHex(),
			BgOpacity:       float64(e.chatBgColor.Opacity()),
			PaidBgColor:     e.chatPaidBgColor.ColorHex(),
			PaidBgOpacity:   float64(e.chatPaidBgColor.Opacity()),
			BorderColor:     e.chatBorderColor.ColorHex(),
			NameColor:       e.chatNameColor.ColorHex(),
			TextColor:       e.chatTextColor.ColorHex(),
			TransColor:      e.chatTransColor.ColorHex(),
			ShowCardBorders: e.chatShowBorders.Checked,
			FontScale:       math.Round(e.chatFontScaleSld.Value),
			CardRadius:      math.Round(e.chatCardRadiusSld.Value),
		}
	}
	var ttsOv *ws.OverlayColorOverride
	if e.ttsOverrideCheck != nil && e.ttsOverrideCheck.Checked {
		ttsOv = &ws.OverlayColorOverride{
			Enabled:         true,
			BgColor:         e.ttsBgColor.ColorHex(),
			BgOpacity:       float64(e.ttsBgColor.Opacity()),
			PaidBgColor:     e.paidBgColor.ColorHex(),
			PaidBgOpacity:   float64(e.paidBgColor.Opacity()),
			BorderColor:     e.ttsBorderColor.ColorHex(),
			NameColor:       e.ttsNameColor.ColorHex(),
			TextColor:       e.ttsTextColor.ColorHex(),
			TransColor:      e.transColor.ColorHex(),
			ShowCardBorders: e.ttsShowBorders.Checked,
			FontScale:       math.Round(e.ttsFontScaleSld.Value),
			CardRadius:      math.Round(e.ttsCardRadiusSld.Value),
		}
	}
	st := ws.ChatTTSOverlayStyle{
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
		PlatformRowColors:  e.platformRowColors.Checked,
		PlatformBgTwitch:   e.platBgTwitch.ColorHex(),
		PlatformBgYouTube:  e.platBgYouTube.ColorHex(),
		PlatformBgKick:     e.platBgKick.ColorHex(),
		PlatformBgTikTok:   e.platBgTikTok.ColorHex(),
		EventTypeColors:    e.eventTypeColors.Checked,
		ShowStatusIcon:     e.showStatusIcon.Checked,
		ShowOriginalTrans:  e.showOriginalTrans.Checked,
		ShowVoicePill:      e.showVoicePill.Checked,
		ShowCardBorders:    e.showCardBorders.Checked,
		FontScale:          math.Round(e.fontScaleSlider.Value),
		CardRadius:         math.Round(e.cardRadiusSlider.Value),
		ChatOverride:       chatOv,
		TTSOverride:        ttsOv,
	}
	e.writeState(&st)
	return st
}

func (e *chatTTSStyleEditor) resetToDefault() {
	if e.tasks != nil {
		e.tasks.CancelKey("save")
	}
	e.pendingSave.Store(nil)

	e.applyState(ws.DefaultChatTTSOverlayStyle())
	e.persist("", "", "Reset Chat & Now-Speaking Style to Default Obsidian Slate.", false)
}

func (e *chatTTSStyleEditor) Close() {
	if e == nil {
		return
	}
	e.closed.Store(true)
	if e.tasks != nil {
		e.tasks.CloseWithTimeout(time.Second)
	}
	if snap := e.pendingSave.Swap(nil); snap != nil && e.settings != nil && e.settings.session != nil {
		e.persist(snap.customCSS, snap.styleJSON, "", false)
	}
	if e.ownBus && e.bus != nil {
		e.bus.Close()
		e.ownBus = false
	}
}

func (e *chatTTSStyleEditor) hasPendingSave() bool {
	return e != nil && e.tasks != nil && e.tasks.PendingKeyCount() > 0
}

func (e *chatTTSStyleEditor) scheduleSave(statusMsg string) {
	if e.closed.Load() {
		return
	}
	st := e.readState()
	customCSS := st.GenerateCSS()
	styleJSON := st.MarshalJSONString()

	if e.syncSave {
		e.pendingSave.Store(nil)
		e.persist(customCSS, styleJSON, statusMsg, false)
		return
	}
	e.pendingSave.Store(&stylePendingSave{customCSS: customCSS, styleJSON: styleJSON})
	e.tasks.RunDebounced("save", 150*time.Millisecond, func(ctx context.Context) UIEvent {
		if e.closed.Load() || ctx.Err() != nil {
			return nil
		}
		e.pendingSave.Store(nil)
		e.persist(customCSS, styleJSON, statusMsg, true)
		return nil
	})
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
		if asyncUI {
			if !e.closed.Load() && e.bus != nil {
				e.bus.Post(func() {
					if e.closed.Load() {
						return
					}
					if statusMsg != "" {
						e.settings.setStatus(statusMsg)
					}
					e.settings.notifyLogStyleChanged()
				})
			}
		} else if !e.closed.Load() {
			if statusMsg != "" {
				e.settings.setStatus(statusMsg)
			}
			e.settings.notifyLogStyleChanged()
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
		e.settings.notifyLogStyleChanged()
	}
	if asyncUI {
		if !e.closed.Load() && e.bus != nil {
			e.bus.Post(func() {
				if !e.closed.Load() {
					applyAndNotify()
				}
			})
		}
	} else {
		applyAndNotify()
	}
}

type subtitlesStyleEditor struct {
	settings *SettingsView
	card     *SectionCard
	body     fyne.CanvasObject

	overrideGlobalCheck *widget.Check
	customStyleBox      *fyne.Container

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
	overflowModeRow  fyne.CanvasObject
	overflowDirRow   fyne.CanvasObject
	maxLinesSel      *widget.Select
	soloMaxLinesRow  fyne.CanvasObject
	edgeFadeCheck    *widget.Check

	bus         *UIBus
	ownBus      bool
	tasks       *TaskRunner
	closed      atomic.Bool
	pendingSave atomic.Pointer[stylePendingSave]
	syncing     bool
	syncSave    bool
}

var (
	subtitlesAlignOptions = []string{"Left", "Center", "Right", "Justify"}
	subtitlesOverOptions  = []string{"Allow Overflow (Expand)", "Strict Box (Contain & Scroll)"}
	subtitlesDirOptions   = []string{"Up (Anchor Bottom)", "Down (Anchor Top)"}
)

func newSubtitlesStyleEditor(settings *SettingsView) *subtitlesStyleEditor {
	var bus *UIBus
	ownBus := false
	if settings != nil {
		bus = settings.ensureBus()
	} else {
		bus = NewUIBus()
		ownBus = true
	}
	e := &subtitlesStyleEditor{
		settings: settings,
		bus:      bus,
		ownBus:   ownBus,
		tasks:    NewTaskRunner(context.Background(), bus),
		syncing:  true,
	}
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
		e.scheduleSave("Auto-saved & Live-Updated Voice Subtitles Style.")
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

	e.soloMaxLinesRow = NewFormRow(150, "Max Lines:", wrapSelectMinWidth(e.maxLinesSel, VoiceSubtitleMaxLinesOptions...))
	e.overflowModeRow = NewFormRow(150, "Box Overflow:", wrapSelectMinWidth(e.overflowModeSel, subtitlesOverOptions...))
	e.overflowDirRow = NewFormRow(150, "Overflow Direction:", wrapSelectMinWidth(e.overflowDirSel, subtitlesDirOptions...))

	e.customStyleBox = container.NewVBox(
		NewSubgroupBox(container.NewVBox(
			e.bgColor.Row(),
			e.borderColor.Row(),
			e.badgeColor.Row(),
			e.textColor.Row(),
			e.origTextColor.Row(),
			e.dividerColor.Row(),
			e.pillColor.Row(),
		)),
		NewSubgroupBox(container.NewVBox(
			e.showCardBorders,
			NewFormRow(210, "Subtitle Font Scale:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.fontScaleLbl), e.fontScaleSld)),
			NewFormRow(210, "Card Corner Radius:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.cardRadiusLbl), e.cardRadiusSld)),
		)),
	)
	e.customStyleBox.Hide()

	e.overrideGlobalCheck = widget.NewCheck("Override Global Colors & Style", func(checked bool) {
		if checked {
			if !e.syncing {
				e.seedCustomStyleFromGlobal()
			}
			e.customStyleBox.Show()
		} else {
			e.customStyleBox.Hide()
		}
		if e.body != nil {
			e.body.Refresh()
		}
		if e.settings != nil {
			e.settings.refreshOverlayLayout()
		}
		onChanged()
	})

	elementsBox := NewSubgroupBox(container.NewGridWithColumns(2,
		e.showMicPill,
		e.showLangBadges,
		e.highlightOrig,
		e.showDividers,
		e.showCardBg,
	))

	typoBox := NewSubgroupBox(container.NewVBox(
		e.textOutlineCheck,
		e.outlineColor.Row(),
		NewFormRow(210, "Outline Thickness:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, e.outlineWidthLbl), e.outlineWidthSld)),
	))

	layoutBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(150, "Provisional Captions:", wrapSelectMinWidth(e.partialModeSel, VoiceSubtitlePartialModeOptions...)),
		NewFormRow(150, "Text Alignment:", wrapSelectMinWidth(e.textAlignSel, subtitlesAlignOptions...)),
		e.overflowModeRow,
		e.overflowDirRow,
		e.soloMaxLinesRow,
		e.edgeFadeCheck,
	))

	inlineResetBtn := widget.NewButtonWithIcon("Reset Subtitles Style to Default", theme.ViewRefreshIcon(), func() {
		e.resetToDefault()
	})
	inlineResetBtn.Importance = widget.LowImportance

	body := container.NewVBox(
		NewSubsectionHeader("Elements & Visibility"),
		elementsBox,
		NewSubsectionHeader("Alignment & Mode Layout"),
		layoutBox,
		NewSubsectionHeader("Text Outline"),
		typoBox,
		NewSubsectionHeader("Colors & Shape"),
		e.overrideGlobalCheck,
		e.customStyleBox,
		container.NewBorder(nil, nil, nil, inlineResetBtn),
	)

	e.body = body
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

func (e *subtitlesStyleEditor) seedCustomStyleFromGlobal() {
	if e.settings == nil {
		return
	}
	cfg := e.settings.currentConfig()
	if cfg == nil {
		return
	}
	g := ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON)
	e.syncing = true
	defer func() { e.syncing = false }()
	e.bgColor.SetColorHex(g.BgColor)
	e.bgColor.SetOpacity(int(math.Round(g.BgOpacity)))
	e.borderColor.SetColorHex(g.BorderColor)
	e.badgeColor.SetColorHex(g.NameColor)
	e.pillColor.SetColorHex(g.NameColor)
	e.textColor.SetColorHex(g.TextColor)
	e.origTextColor.SetColorHex(g.TextColor)
	e.showCardBorders.SetChecked(g.ShowCardBorders)
	e.fontScaleSld.Value = g.FontScale
	e.fontScaleSld.Refresh()
	e.fontScaleLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(g.FontScale))))
	e.cardRadiusSld.Value = g.CardRadius
	e.cardRadiusSld.Refresh()
	e.cardRadiusLbl.SetText(fmt.Sprintf("%dpx", int(math.Round(g.CardRadius))))
}

func (e *subtitlesStyleEditor) Card() *SectionCard {
	return e.card
}

func (e *subtitlesStyleEditor) Content() fyne.CanvasObject {
	return e.body
}

func (e *subtitlesStyleEditor) SetMode(mode string) {
	isIndividual := mode == "individual"
	if e.soloMaxLinesRow != nil {
		e.soloMaxLinesRow.Show()
	}
	if e.overflowModeRow != nil {
		if isIndividual {
			e.overflowModeRow.Hide()
		} else {
			e.overflowModeRow.Show()
		}
	}
	if e.overflowDirRow != nil {
		if isIndividual {
			e.overflowDirRow.Hide()
		} else {
			e.overflowDirRow.Show()
		}
	}
	if e.edgeFadeCheck != nil {
		if isIndividual {
			e.edgeFadeCheck.Hide()
		} else {
			e.edgeFadeCheck.Show()
		}
	}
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
	if e.overrideGlobalCheck != nil {
		e.overrideGlobalCheck.SetChecked(!st.UseGlobalTheme)
		if e.customStyleBox != nil {
			if st.UseGlobalTheme {
				e.customStyleBox.Hide()
			} else {
				e.customStyleBox.Show()
			}
		}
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
	useGlobal := true
	if e.overrideGlobalCheck != nil {
		useGlobal = !e.overrideGlobalCheck.Checked
	}
	return ws.SubtitlesOverlayStyle{
		UseGlobalTheme:       useGlobal,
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
	if e.tasks != nil {
		e.tasks.CancelKey("save")
	}
	e.pendingSave.Store(nil)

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
	e.persist("", "", "Reset Voice Subtitles Style to Default Obsidian Slate.", false)
}

func (e *subtitlesStyleEditor) persistMaxLines(lines int) {
	if e.settings == nil {
		return
	}
	msg := fmt.Sprintf("Solo CC overlay max lines set to %d.", lines)
	if lines < 0 {
		msg = "Solo CC overlay line limit set to Unlimited."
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
	e.closed.Store(true)
	if e.tasks != nil {
		e.tasks.CloseWithTimeout(time.Second)
	}
	if snap := e.pendingSave.Swap(nil); snap != nil && e.settings != nil && e.settings.session != nil {
		e.persist(snap.customCSS, snap.styleJSON, "", false)
	}
	if e.ownBus && e.bus != nil {
		e.bus.Close()
		e.ownBus = false
	}
}

func (e *subtitlesStyleEditor) hasPendingSave() bool {
	return e != nil && e.tasks != nil && e.tasks.PendingKeyCount() > 0
}

func (e *subtitlesStyleEditor) scheduleSave(statusMsg string) {
	if e.closed.Load() {
		return
	}
	st := e.readState()
	globalTheme := ws.DefaultChatTTSOverlayStyle()
	if e.settings != nil {
		if cfg := e.settings.currentConfig(); cfg != nil {
			globalTheme = ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON)
		}
	}
	customCSS := st.GenerateCSSWithTheme(globalTheme)
	styleJSON := st.MarshalJSONString()

	if e.syncSave {
		e.pendingSave.Store(nil)
		e.persist(customCSS, styleJSON, statusMsg, false)
		return
	}
	e.pendingSave.Store(&stylePendingSave{customCSS: customCSS, styleJSON: styleJSON})
	e.tasks.RunDebounced("save", 150*time.Millisecond, func(ctx context.Context) UIEvent {
		if e.closed.Load() || ctx.Err() != nil {
			return nil
		}
		e.pendingSave.Store(nil)
		e.persist(customCSS, styleJSON, statusMsg, true)
		return nil
	})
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
			if !e.closed.Load() && e.bus != nil {
				e.bus.Post(func() {
					if !e.closed.Load() {
						notify()
					}
				})
			}
		} else if !e.closed.Load() {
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
		if !e.closed.Load() && e.bus != nil {
			e.bus.Post(func() {
				if !e.closed.Load() {
					applyAndNotify()
				}
			})
		}
	} else {
		applyAndNotify()
	}
}

type pluginOverlayStyleEditor struct {
	settings *SettingsView
	card     *SectionCard
	body     fyne.CanvasObject

	widgetSelect *widget.Select
	selectorRow  fyne.CanvasObject
	formBox      *fyne.Container

	bus         *UIBus
	ownBus      bool
	tasks       *TaskRunner
	closed      atomic.Bool
	syncing     bool
	widgets     []ws.PluginOverlayWidget
	labelToKey  map[string]string
	keyToLabel  map[string]string
	selectedKey string
	activeState config.PluginOverlayStyle
}

func newPluginOverlayStyleEditor(settings *SettingsView) *pluginOverlayStyleEditor {
	var bus *UIBus
	ownBus := false
	if settings != nil {
		bus = settings.ensureBus()
	} else {
		bus = NewUIBus()
		ownBus = true
	}
	e := &pluginOverlayStyleEditor{
		settings:   settings,
		bus:        bus,
		ownBus:     ownBus,
		tasks:      NewTaskRunner(context.Background(), bus),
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

	e.body = body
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

func (e *pluginOverlayStyleEditor) Content() fyne.CanvasObject {
	return e.body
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
	st := normalizedPluginStyle(w)
	e.activeState = st
	title := widgetDisplayTitle(w)
	prevSync := e.syncing
	e.syncing = true
	objs := e.buildWidgetFormObjects(w, &e.activeState, true, func() {
		if e.syncing {
			return
		}
		e.scheduleSave(w.PluginUUID, w.WidgetID, title)
	})
	e.syncing = prevSync
	e.formBox.Objects = objs
	e.formBox.Refresh()
}

// BuildWidgetContent builds an independent, self-contained style form for a single plugin widget.
func (e *pluginOverlayStyleEditor) BuildWidgetContent(w ws.PluginOverlayWidget) fyne.CanvasObject {
	box := container.NewVBox()
	var populate func(st config.PluginOverlayStyle)
	populate = func(st config.PluginOverlayStyle) {
		state := clonePluginOverlayStyle(st)
		title := widgetDisplayTitle(w)
		localSyncing := true
		objs := e.buildWidgetFormObjects(w, &state, false, func() {
			if localSyncing || e.syncing {
				return
			}
			e.scheduleSaveWidget(w.PluginUUID, w.WidgetID, title, state)
		})
		localSyncing = false
		resetBtn := widget.NewButtonWithIcon("Reset to Default", theme.ViewRefreshIcon(), func() {
			if e.tasks != nil {
				e.tasks.CancelKey(w.Key)
			}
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
			localSyncing = true
			populate(def)
			localSyncing = false
			e.persist(w.PluginUUID, w.WidgetID, def, "Reset "+title+" to Default.", false)
		})
		resetBtn.Importance = widget.LowImportance
		objs = append(objs, container.NewBorder(nil, nil, nil, resetBtn))
		box.Objects = objs
		box.Refresh()
	}
	populate(normalizedPluginStyle(w))
	return box
}

func widgetDisplayTitle(w ws.PluginOverlayWidget) string {
	title := strings.TrimSpace(w.Name)
	if title == "" {
		title = w.WidgetID
	}
	if strings.TrimSpace(w.PluginName) != "" {
		title = fmt.Sprintf("%s (%s)", title, w.PluginName)
	}
	return title
}

func (e *pluginOverlayStyleEditor) buildWidgetFormObjects(w ws.PluginOverlayWidget, state *config.PluginOverlayStyle, includeTitle bool, onChanged func()) []fyne.CanvasObject {
	var win fyne.Window
	if e.settings != nil {
		win = e.settings.window
	}
	if state.Values == nil {
		state.Values = make(map[string]any)
	}

	objs := make([]fyne.CanvasObject, 0, len(w.StyleSchema)+6)
	if includeTitle {
		objs = append(objs, NewSubsectionHeader(widgetDisplayTitle(w)))
	}
	if desc := strings.TrimSpace(w.Description); desc != "" {
		descLbl := widget.NewLabel(desc)
		descLbl.Wrapping = fyne.TextWrapWord
		objs = append(objs, container.NewThemeOverride(descLbl, sharedMutedTextTheme))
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
		val := state.Values[field.Key]

		switch field.Type {
		case "bool":
			bVal, _ := val.(bool)
			cb := widget.NewCheck(label, nil)
			cb.Checked = bVal
			cb.OnChanged = func(checked bool) {
				state.Values[field.Key] = checked
				onChanged()
			}
			sectionRows = append(sectionRows, cb)

		case "color":
			hexStr, _ := val.(string)
			if strings.TrimSpace(hexStr) == "" {
				hexStr = "#38bdf8"
			}
			var cf *overlayColorField
			cf = newOverlayColorField(win, label, hexStr, false, 100, func() {
				state.Values[field.Key] = cf.ColorHex()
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
				initVal := max(*field.Min, min(*field.Max, roundToStep(numVal, sld.Step)))
				sld.Value = initVal
				state.Values[field.Key] = initVal
				readout := widget.NewLabel(formatSliderValue(initVal, sld.Step, field.Unit))
				sld.OnChanged = func(v float64) {
					rv := roundToStep(v, sld.Step)
					readout.SetText(formatSliderValue(rv, sld.Step, field.Unit))
					state.Values[field.Key] = rv
					onChanged()
				}
				readoutW := float32(52)
				if strings.TrimSpace(field.Unit) != "" {
					readoutW = 68
				}
				sectionRows = append(sectionRows, NewFormRow(210, label+":", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: readoutW}, readout), sld)))
			} else {
				ent := NewScrollPassEntry()
				ent.SetText(strconv.FormatFloat(numVal, 'f', -1, 64))
				ent.OnChanged = func(txt string) {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(txt), 64); err == nil {
						state.Values[field.Key] = parsed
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
					state.Values[field.Key] = v
				} else {
					state.Values[field.Key] = picked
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
				state.Values[field.Key] = txt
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
			if field.Copyable && strings.TrimSpace(infoStr) != "" {
				copyBtn := widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
					if a := fyne.CurrentApp(); a != nil && a.Clipboard() != nil {
						a.Clipboard().SetContent(infoStr)
						if e.settings != nil {
							e.settings.setStatus("Copied to clipboard.")
						}
					}
				})
				sectionRows = append(sectionRows, NewFormRow(210, label+":", container.NewBorder(nil, nil, nil, copyBtn, container.NewThemeOverride(infoLbl, sharedMutedTextTheme))))
			} else {
				sectionRows = append(sectionRows, NewFormRow(210, label+":", container.NewThemeOverride(infoLbl, sharedMutedTextTheme)))
			}

		case "link":
			rawURL := ""
			if val != nil {
				rawURL = strings.TrimSpace(fmt.Sprint(val))
			}
			linkText := strings.TrimSpace(field.LinkLabel)
			if linkText == "" {
				linkText = strings.TrimSpace(field.Placeholder)
			}
			if linkText == "" {
				linkText = rawURL
			}
			parsed, err := url.Parse(rawURL)
			if err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
				hl := widget.NewHyperlink(linkText, parsed)
				sectionRows = append(sectionRows, NewFormRow(210, label+":", hl))
			} else {
				lblW := widget.NewLabel(linkText)
				lblW.Wrapping = fyne.TextWrapWord
				sectionRows = append(sectionRows, NewFormRow(210, label+":", container.NewThemeOverride(lblW, sharedMutedTextTheme)))
			}

		case "button":
			btnText := label
			if defStr, ok := field.Default.(string); ok && strings.TrimSpace(defStr) != "" {
				btnText = strings.TrimSpace(defStr)
			}
			var btn *widget.Button
			btn = widget.NewButton(btnText, func() {
				if e.closed.Load() || e.settings == nil || e.settings.session == nil {
					return
				}
				snapshot := maps.Clone(state.Values)
				btn.Disable()
				e.settings.setStatus("Running " + btnText + "...")
				e.tasks.RunLatest("overlay_action:"+w.PluginUUID+":"+w.WidgetID+":"+field.Key, func(parentCtx context.Context) UIEvent {
					ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
					defer cancel()
					err := e.settings.session.InvokePluginOverlayAction(ctx, w.PluginUUID, w.WidgetID, field.Key, snapshot)
					return uiPostEvent{fn: func() {
						if e.closed.Load() {
							return
						}
						if !field.Disabled {
							btn.Enable()
						}
						if err != nil {
							e.settings.setStatus("Action failed: " + err.Error())
							if win != nil {
								dialog.ShowError(err, win)
							}
							return
						}
						e.settings.setStatus(btnText + " completed.")
					}}
				})
			})
			if field.Disabled || e.settings == nil || e.settings.session == nil {
				btn.Disable()
			}
			sectionRows = append(sectionRows, btn)

		case "file":
			ent := NewScrollPassEntry()
			if field.Placeholder != "" {
				ent.SetPlaceHolder(field.Placeholder)
			}
			if val != nil {
				ent.SetText(fmt.Sprint(val))
			}
			ent.OnChanged = func(txt string) {
				state.Values[field.Key] = txt
				onChanged()
			}
			browseBtn := widget.NewButtonWithIcon("Browse…", theme.FolderOpenIcon(), func() {
				if win == nil || e.settings == nil || e.settings.session == nil {
					return
				}
				openDlg := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
					if err != nil || reader == nil {
						return
					}
					defer func() { _ = reader.Close() }()
					data, readErr := io.ReadAll(io.LimitReader(reader, 5<<20))
					if readErr != nil {
						dialog.ShowError(readErr, win)
						return
					}
					filename := filepath.Base(reader.URI().Path())
					mediaURL, saveErr := e.settings.session.SavePluginOverlayMedia(w.PluginUUID, w.WidgetID, field.Key, filename, data)
					if saveErr != nil {
						dialog.ShowError(saveErr, win)
						return
					}
					ent.SetText(mediaURL)
					state.Values[field.Key] = mediaURL
					onChanged()
				}, win)
				if len(field.FileExtensions) > 0 {
					openDlg.SetFilter(storage.NewExtensionFileFilter(field.FileExtensions))
				}
				openDlg.Show()
			})
			if win == nil || e.settings == nil || e.settings.session == nil {
				browseBtn.Disable()
			}
			clearBtn := widget.NewButton("Clear", func() {
				if e.settings != nil && e.settings.session != nil {
					if delErr := e.settings.session.DeletePluginOverlayMedia(w.PluginUUID, w.WidgetID, field.Key); delErr != nil {
						if win != nil {
							dialog.ShowError(delErr, win)
						}
						return
					}
				}
				state.Values[field.Key] = ""
				if ent.Text != "" {
					ent.SetText("")
				} else {
					onChanged()
				}
			})
			btns := container.NewHBox(browseBtn, clearBtn)
			sectionRows = append(sectionRows, NewFormRow(210, label+":", container.NewBorder(nil, nil, nil, btns, ent)))

		default:
			ent := NewScrollPassEntry()
			if field.Placeholder != "" {
				ent.SetPlaceHolder(field.Placeholder)
			}
			if val != nil {
				ent.SetText(fmt.Sprint(val))
			}
			ent.OnChanged = func(txt string) {
				state.Values[field.Key] = txt
				onChanged()
			}
			sectionRows = append(sectionRows, NewFormRow(210, label+":", ent))
		}

		if help := strings.TrimSpace(field.Help); help != "" {
			hLbl := widget.NewLabel(help)
			hLbl.Wrapping = fyne.TextWrapWord
			sectionRows = append(sectionRows, container.NewThemeOverride(hLbl, sharedMutedTextTheme))
		}
	}
	flushSection()

	var themeRows []fyne.CanvasObject
	bordersCheck := widget.NewCheck("Show Card Borders & Drop Shadow", nil)
	bordersCheck.Checked = !state.HideCardBorders
	bordersCheck.OnChanged = func(checked bool) {
		state.HideCardBorders = !checked
		onChanged()
	}
	themeRows = append(themeRows, bordersCheck)

	if w.SupportsHostTheme {
		hostThemeCheck := widget.NewCheck("Match TownCrier Overlay Theme", nil)
		hostThemeCheck.Checked = state.UseHostTheme
		hostThemeCheck.OnChanged = func(checked bool) {
			state.UseHostTheme = checked
			onChanged()
		}
		themeRows = append(themeRows, hostThemeCheck)
	}

	if w.AllowCustomCSS {
		cssEnt := NewScrollPassEntry()
		cssEnt.MultiLine = true
		cssEnt.Wrapping = fyne.TextWrapWord
		cssEnt.SetMinRowsVisible(4)
		cssEnt.SetPlaceHolder(".card { border-radius: 16px; }")
		cssEnt.SetText(state.CustomCSS)
		cssEnt.OnChanged = func(txt string) {
			state.CustomCSS = txt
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
	return objs
}

func stepDecimalPlaces(step float64) int {
	if step <= 0 || math.IsNaN(step) || math.IsInf(step, 0) {
		return 0
	}
	s := strconv.FormatFloat(step, 'f', -1, 64)
	if idx := strings.IndexByte(s, '.'); idx >= 0 {
		return min(6, len(s)-idx-1)
	}
	return 0
}

func roundToStep(v, step float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	prec := stepDecimalPlaces(step)
	if step > 0 {
		v = math.Round(v/step) * step
	}
	pow := math.Pow(10, float64(prec))
	rounded := math.Round(v*pow) / pow
	if rounded == 0 {
		return 0
	}
	return rounded
}

func formatSliderValue(v, step float64, unit string) string {
	rounded := roundToStep(v, step)
	prec := stepDecimalPlaces(step)
	txt := strconv.FormatFloat(rounded, 'f', prec, 64)
	if prec > 0 {
		txt = strings.TrimRight(strings.TrimRight(txt, "0"), ".")
	}
	if u := strings.TrimSpace(unit); u != "" {
		return txt + u
	}
	return txt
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
	if e.tasks != nil {
		e.tasks.CancelKey(w.Key)
	}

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
	e.persist(w.PluginUUID, w.WidgetID, def, "Reset "+title+" to Default.", false)
}

func (e *pluginOverlayStyleEditor) Close() {
	if e == nil {
		return
	}
	e.closed.Store(true)
	if e.tasks != nil {
		e.tasks.CloseWithTimeout(time.Second)
	}
	if e.ownBus && e.bus != nil {
		e.bus.Close()
		e.ownBus = false
	}
}

func (e *pluginOverlayStyleEditor) hasPendingSave() bool {
	return e != nil && e.tasks != nil && e.tasks.PendingKeyCount() > 0
}

func (e *pluginOverlayStyleEditor) scheduleSave(pluginUUID, widgetID, title string) {
	e.scheduleSaveWidget(pluginUUID, widgetID, title, e.activeState)
}

func (e *pluginOverlayStyleEditor) scheduleSaveWidget(pluginUUID, widgetID, title string, st config.PluginOverlayStyle) {
	if e.closed.Load() {
		return
	}
	snapshot := clonePluginOverlayStyle(st)
	key := ws.PluginWidgetLayoutKey(pluginUUID, widgetID)
	for i := range e.widgets {
		if e.widgets[i].Key == key {
			e.widgets[i].Style = clonePluginOverlayStyle(snapshot)
			break
		}
	}

	e.tasks.RunDebounced(key, 150*time.Millisecond, func(ctx context.Context) UIEvent {
		if e.closed.Load() || ctx.Err() != nil {
			return nil
		}
		e.persist(pluginUUID, widgetID, snapshot, "Auto-saved & Live-Updated "+title+".", true)
		return nil
	})
}

func (e *pluginOverlayStyleEditor) persist(pluginUUID, widgetID string, st config.PluginOverlayStyle, statusMsg string, asyncUI bool) {
	if e.settings == nil {
		return
	}
	if e.settings.session != nil {
		_ = e.settings.session.SavePluginOverlayStyle(pluginUUID, widgetID, st)
		if srv := e.settings.session.WSServer(); srv != nil {
			var styleJSON string
			if cfg := e.settings.readConfig(); cfg != nil {
				styleJSON = cfg.WebSocket.OverlayStyleJSON
			}
			srv.BroadcastPluginStyle(pluginUUID, widgetID, st, ws.ResolveHostThemeVars(styleJSON))
		}
		if statusMsg != "" {
			if asyncUI {
				if !e.closed.Load() && e.bus != nil {
					e.bus.Post(func() {
						if !e.closed.Load() {
							e.settings.setStatus(statusMsg)
						}
					})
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
		if !e.closed.Load() && e.bus != nil {
			e.bus.Post(func() {
				if !e.closed.Load() {
					applyAndNotify()
				}
			})
		}
	} else {
		applyAndNotify()
	}
}
