package ui

import (
	"image/color"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

// settingsTabModel manages the ordered list of visible Settings sub-tabs and active selection
// without creating an unmounted Fyne AppTabs widget whose renderer would mutate TabItem.Content geometry.
type settingsTabModel struct {
	Items      []*container.TabItem
	OnSelected func(*container.TabItem)
	current    int
}

func newSettingsTabModel(items ...*container.TabItem) *settingsTabModel {
	cur := -1
	if len(items) > 0 {
		cur = 0
	}
	return &settingsTabModel{
		Items:   append([]*container.TabItem(nil), items...),
		current: cur,
	}
}

func (m *settingsTabModel) Selected() *container.TabItem {
	if m == nil || m.current < 0 || m.current >= len(m.Items) {
		return nil
	}
	return m.Items[m.current]
}

func (m *settingsTabModel) SelectedIndex() int {
	if m == nil || len(m.Items) == 0 {
		return -1
	}
	return m.current
}

func (m *settingsTabModel) Select(item *container.TabItem) {
	if m == nil || item == nil {
		return
	}
	idx := slices.Index(m.Items, item)
	if idx < 0 || idx == m.current {
		return
	}
	m.current = idx
	if m.OnSelected != nil {
		m.OnSelected(m.Items[idx])
	}
}

func (m *settingsTabModel) Append(item *container.TabItem) {
	if m == nil || item == nil {
		return
	}
	m.Items = append(m.Items, item)
	if m.current < 0 {
		m.current = 0
		if m.OnSelected != nil {
			m.OnSelected(m.Items[0])
		}
	}
}

func (m *settingsTabModel) SetItems(items []*container.TabItem) {
	if m == nil {
		return
	}
	prev := m.Selected()
	m.Items = append([]*container.TabItem(nil), items...)
	if len(m.Items) == 0 {
		m.current = -1
		return
	}
	if prev != nil {
		if idx := slices.Index(m.Items, prev); idx >= 0 {
			m.current = idx
			return
		}
	}
	m.current = 0
	if m.OnSelected != nil {
		m.OnSelected(m.Items[0])
	}
}

const settingsSidebarWidth float32 = 212

var (
	colorSidebarSurface   = color.NRGBA{R: 0x11, G: 0x19, B: 0x2A, A: 0xFF} // #11192A
	colorRailActiveBorder = color.NRGBA{R: 0x2A, G: 0x4D, B: 0x7A, A: 0xFF} // #2A4D7A
)

// settingsSidebarRow renders a single horizontal icon + label row inside the Settings navigation rail.
type settingsSidebarRow struct {
	widget.BaseWidget
	item     *container.TabItem
	selected bool
	hovered  bool
	onTap    func()
}

var (
	_ fyne.Tappable     = (*settingsSidebarRow)(nil)
	_ desktop.Hoverable = (*settingsSidebarRow)(nil)
)

func newSettingsSidebarRow(item *container.TabItem, selected bool, onTap func()) *settingsSidebarRow {
	r := &settingsSidebarRow{
		item:     item,
		selected: selected,
		onTap:    onTap,
	}
	r.ExtendBaseWidget(r)
	return r
}

func (r *settingsSidebarRow) SetSelected(selected bool) {
	if r.selected == selected {
		return
	}
	r.selected = selected
	r.Refresh()
}

func (r *settingsSidebarRow) Tapped(_ *fyne.PointEvent) {
	if r.onTap != nil {
		r.onTap()
	}
}

func (r *settingsSidebarRow) MouseIn(_ *desktop.MouseEvent) {
	if !r.hovered {
		r.hovered = true
		r.Refresh()
	}
}

func (r *settingsSidebarRow) MouseMoved(_ *desktop.MouseEvent) {}

func (r *settingsSidebarRow) MouseOut() {
	if r.hovered {
		r.hovered = false
		r.Refresh()
	}
}

func (r *settingsSidebarRow) MinSize() fyne.Size {
	r.ExtendBaseWidget(r)
	return fyne.NewSize(settingsSidebarWidth-18, 30)
}

func (r *settingsSidebarRow) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(color.Transparent)
	bg.CornerRadius = 6
	bg.StrokeWidth = 1

	accent := canvas.NewRectangle(color.Transparent)
	accent.CornerRadius = 1.5

	var icon *canvas.Image
	if r.item != nil && r.item.Icon != nil {
		icon = &canvas.Image{FillMode: canvas.ImageFillContain}
		icon.SetMinSize(fyne.NewSize(16, 16))
	}

	labelTxt := ""
	if r.item != nil {
		labelTxt = r.item.Text
	}
	label := canvas.NewText(labelTxt, colorSlateMuted)
	label.TextSize = 13

	rend := &settingsSidebarRowRenderer{
		row:    r,
		bg:     bg,
		accent: accent,
		icon:   icon,
		label:  label,
	}
	rend.sync()
	return rend
}

type settingsSidebarRowRenderer struct {
	row       *settingsSidebarRow
	bg        *canvas.Rectangle
	accent    *canvas.Rectangle
	icon      *canvas.Image
	iconRes   fyne.Resource
	iconScale float32
	label     *canvas.Text
}

func (rend *settingsSidebarRowRenderer) sync() {
	r := rend.row
	switch {
	case r.selected:
		rend.bg.FillColor = colorRailActiveBg
		rend.bg.StrokeColor = colorRailActiveBorder
		rend.accent.FillColor = colorSkyBlue
		rend.label.Color = colorChromeWhite
		rend.label.TextStyle = fyne.TextStyle{Bold: true}
	case r.hovered:
		rend.bg.FillColor = colorSlateSurface
		rend.bg.StrokeColor = color.Transparent
		rend.accent.FillColor = color.Transparent
		rend.label.Color = colorChromeWhite
		rend.label.TextStyle = fyne.TextStyle{}
	default:
		rend.bg.FillColor = color.Transparent
		rend.bg.StrokeColor = color.Transparent
		rend.accent.FillColor = color.Transparent
		rend.label.Color = colorSlateMuted
		rend.label.TextStyle = fyne.TextStyle{}
	}
	if r.item != nil {
		rend.label.Text = r.item.Text
		if rend.icon != nil && r.item.Icon != nil {
			sc := canvasScaleForObject(r)
			if rend.iconRes != r.item.Icon || rend.iconScale != sc {
				rend.iconRes = r.item.Icon
				rend.iconScale = sc
				bindCachedSVGImage(rend.icon, r.item.Icon, fyne.NewSize(16, 16), r)
			}
		}
	}
}

func (rend *settingsSidebarRowRenderer) Layout(size fyne.Size) {
	rend.bg.Move(fyne.NewPos(0, 1))
	rend.bg.Resize(fyne.NewSize(size.Width, max(float32(0), size.Height-2)))

	accentH := min(float32(18), max(float32(0), size.Height-10))
	rend.accent.Move(fyne.NewPos(4, (size.Height-accentH)/2))
	rend.accent.Resize(fyne.NewSize(3, accentH))

	textX := float32(13)
	if rend.icon != nil {
		iconSize := float32(16)
		rend.icon.Move(fyne.NewPos(12, (size.Height-iconSize)/2))
		rend.icon.Resize(fyne.NewSize(iconSize, iconSize))
		textX = 36
	}

	lblMin := rend.label.MinSize()
	rend.label.Move(fyne.NewPos(textX, (size.Height-lblMin.Height)/2))
	rend.label.Resize(fyne.NewSize(max(float32(0), size.Width-textX-8), lblMin.Height))
}

func (rend *settingsSidebarRowRenderer) MinSize() fyne.Size {
	return rend.row.MinSize()
}

func (rend *settingsSidebarRowRenderer) Refresh() {
	rend.sync()
	rend.bg.Refresh()
	rend.accent.Refresh()
	if rend.icon != nil {
		rend.icon.Refresh()
	}
	rend.label.Refresh()
}

func (rend *settingsSidebarRowRenderer) Objects() []fyne.CanvasObject {
	if rend.icon != nil {
		return []fyne.CanvasObject{rend.bg, rend.accent, rend.icon, rend.label}
	}
	return []fyne.CanvasObject{rend.bg, rend.accent, rend.label}
}

func (rend *settingsSidebarRowRenderer) Destroy() {}

type sidebarWidthLayout struct {
	width float32
}

func (l *sidebarWidthLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		obj.Move(fyne.NewPos(0, 0))
		obj.Resize(fyne.NewSize(min(l.width, size.Width), size.Height))
	}
}

func (l *sidebarWidthLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var maxH float32
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		maxH = max(maxH, obj.MinSize().Height)
	}
	return fyne.NewSize(l.width, maxH)
}

func (v *SettingsView) buildSettingsSidebarRoot() fyne.CanvasObject {
	v.settingsSidebarBox = container.NewVBox()
	v.settingsContentHost = container.NewStack()
	v.initSettingsSearch()

	v.settingsBreadcrumbPrefix = canvas.NewText("Settings › General › ", color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF})
	v.settingsBreadcrumbPrefix.TextSize = 12.5
	v.settingsBreadcrumbCurrent = canvas.NewText("Features & Services", colorChromeWhite)
	v.settingsBreadcrumbCurrent.TextSize = 12.5
	v.settingsBreadcrumbCurrent.TextStyle = fyne.TextStyle{Bold: true}
	crumbRow := container.NewHBox(
		container.NewCenter(v.settingsBreadcrumbPrefix),
		container.NewCenter(v.settingsBreadcrumbCurrent),
	)

	saveDot := canvas.NewRectangle(colorSuccessGreen)
	saveDot.CornerRadius = 3
	saveDot.SetMinSize(fyne.NewSize(6, 6))
	saveLbl := canvas.NewText("Changes save automatically", color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF})
	saveLbl.TextSize = 12
	autoSaveRow := container.NewHBox(container.NewCenter(saveDot), container.NewCenter(saveLbl))

	hdrSep := canvas.NewRectangle(colorCardHeaderSep)
	hdrSep.SetMinSize(fyne.NewSize(1, 1))
	hdrBg := canvas.NewRectangle(colorFooterSurface)
	hdrBody := container.NewStack(
		hdrBg,
		newPaddingBox(14, 7, 14, 7, container.NewBorder(nil, nil, crumbRow, autoSaveRow)),
	)
	v.settingsHeaderBar = container.NewBorder(nil, hdrSep, nil, nil, hdrBody)
	v.settingsHeaderBar.Hide()

	sidebarBg := canvas.NewRectangle(colorSidebarSurface)
	sidebarSep := canvas.NewRectangle(colorCardHeaderSep)
	sidebarSep.SetMinSize(fyne.NewSize(1, 1))

	sidebarScroll := container.NewVScroll(newPaddingBox(8, 6, 8, 10, v.settingsSidebarBox))
	sidebarBody := container.NewBorder(v.settingsSearchTopBox, nil, nil, nil, sidebarScroll)
	sidebarPanel := container.NewBorder(nil, nil, nil, sidebarSep, container.NewStack(sidebarBg, sidebarBody))
	sidebarFixed := container.New(&sidebarWidthLayout{width: settingsSidebarWidth}, sidebarPanel)

	if v.subTabs != nil {
		v.subTabs.OnSelected = func(item *container.TabItem) {
			v.applySelectedSettingsTab(item)
		}
	}

	contentPane := container.NewBorder(v.settingsHeaderBar, nil, nil, nil, v.settingsContentHost)
	mainSplit := container.NewBorder(nil, nil, sidebarFixed, nil, contentPane)
	return container.New(&panelWidthClampLayout{minWidth: 520}, container.NewStack(mainSplit, v.settingsSearchOverlay))
}

const (
	sidebarGroupGeneral = iota
	sidebarGroupAudioSpeech
	sidebarGroupChatRules
	sidebarGroupPlatforms
	sidebarGroupIntegrations
	sidebarGroupPlugins
)

func (v *SettingsView) classifySettingsSidebarItem(item *container.TabItem) int {
	switch item {
	case v.audioDevicesTabItem, v.ttsTabItem, v.speechRecTabItem, v.voiceSubtitlesTabItem:
		return sidebarGroupAudioSpeech
	case v.rulesTabItem, v.translationTabItem:
		return sidebarGroupChatRules
	case v.twitchSettingsItem, v.youtubeSettingsItem, v.tiktokSettingsItem, v.kickSettingsItem:
		return sidebarGroupPlatforms
	case v.obsTabItem, v.pluginsTabItem:
		return sidebarGroupIntegrations
	}
	for _, ps := range v.pluginSubTabs {
		if ps != nil && ps.item == item {
			return sidebarGroupPlugins
		}
	}
	return sidebarGroupGeneral
}

func (v *SettingsView) sidebarGroupName(item *container.TabItem) string {
	switch v.classifySettingsSidebarItem(item) {
	case sidebarGroupAudioSpeech:
		return "Audio & Speech"
	case sidebarGroupChatRules:
		return "Chat & Rules"
	case sidebarGroupPlatforms:
		return "Platforms"
	case sidebarGroupIntegrations:
		return "Integrations"
	case sidebarGroupPlugins:
		return "Plugin Settings"
	default:
		return "General"
	}
}

func newSettingsSidebarEyebrow(title string) fyne.CanvasObject {
	lbl := canvas.NewText(strings.ToUpper(title), colorSkySoft)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 10.5
	return newPaddingBox(8, 2, 4, 1, lbl)
}

func newSettingsSidebarDivider() fyne.CanvasObject {
	line := canvas.NewRectangle(colorCardHeaderSep)
	line.SetMinSize(fyne.NewSize(1, 1))
	return newPaddingBox(8, 3, 8, 3, line)
}

func (v *SettingsView) rebuildSettingsSidebar() {
	if v.settingsSidebarBox == nil || v.subTabs == nil {
		return
	}

	var generalItems, audioSpeechItems, chatRulesItems, platformItems, integrationItems, pluginItems []*container.TabItem
	for _, item := range v.subTabs.Items {
		if item == nil {
			continue
		}
		switch v.classifySettingsSidebarItem(item) {
		case sidebarGroupAudioSpeech:
			audioSpeechItems = append(audioSpeechItems, item)
		case sidebarGroupChatRules:
			chatRulesItems = append(chatRulesItems, item)
		case sidebarGroupPlatforms:
			platformItems = append(platformItems, item)
		case sidebarGroupIntegrations:
			integrationItems = append(integrationItems, item)
		case sidebarGroupPlugins:
			pluginItems = append(pluginItems, item)
		default:
			generalItems = append(generalItems, item)
		}
	}

	selected := v.subTabs.Selected()
	var objs []fyne.CanvasObject
	var rows []*settingsSidebarRow

	appendGroup := func(header string, items []*container.TabItem) {
		if len(items) == 0 {
			return
		}
		if len(objs) > 0 {
			objs = append(objs, newSettingsSidebarDivider())
		}
		objs = append(objs, newSettingsSidebarEyebrow(header))
		for _, item := range items {
			tabItem := item
			row := newSettingsSidebarRow(tabItem, tabItem == selected, func() {
				if v.subTabs != nil {
					v.subTabs.Select(tabItem)
				}
				v.applySelectedSettingsTab(tabItem)
			})
			rows = append(rows, row)
			objs = append(objs, row)
		}
	}

	appendGroup("General", generalItems)
	appendGroup("Audio & Speech", audioSpeechItems)
	appendGroup("Chat & Rules", chatRulesItems)
	appendGroup("Platforms", platformItems)
	appendGroup("Integrations", integrationItems)
	appendGroup("Plugin Settings", pluginItems)

	v.settingsSidebarRows = rows
	v.settingsSidebarBox.Objects = objs
	v.settingsSidebarBox.Refresh()
	v.settingsSearchDirty = true
}

func (v *SettingsView) updateSettingsBreadcrumb(selected *container.TabItem) {
	panel := v.panelForSettingsTab(selected)
	if v.settingsHeaderBar != nil {
		if panel != nil && panel.HasVisibleRail() {
			v.settingsHeaderBar.Hide()
		} else {
			v.settingsHeaderBar.Show()
		}
	}
	if v.settingsBreadcrumbPrefix == nil || v.settingsBreadcrumbCurrent == nil {
		return
	}
	if selected == nil {
		v.settingsBreadcrumbPrefix.Text = "Settings"
		v.settingsBreadcrumbCurrent.Text = ""
		v.settingsBreadcrumbPrefix.Refresh()
		v.settingsBreadcrumbCurrent.Refresh()
		return
	}
	group := v.sidebarGroupName(selected)
	tabTitle := strings.TrimSpace(selected.Text)
	subTitle := ""
	if panel := v.panelForSettingsTab(selected); panel != nil {
		subTitle = strings.TrimSpace(panel.ActiveSectionLabel())
	}
	var prefixParts []string
	prefixParts = append(prefixParts, "Settings")
	if group != "" && !strings.EqualFold(group, tabTitle) {
		prefixParts = append(prefixParts, group)
	}
	if subTitle != "" && !strings.EqualFold(subTitle, tabTitle) {
		prefixParts = append(prefixParts, tabTitle)
		v.settingsBreadcrumbPrefix.Text = strings.Join(prefixParts, " › ") + " › "
		v.settingsBreadcrumbCurrent.Text = subTitle
	} else {
		v.settingsBreadcrumbPrefix.Text = strings.Join(prefixParts, " › ") + " › "
		v.settingsBreadcrumbCurrent.Text = tabTitle
	}
	v.settingsBreadcrumbPrefix.Refresh()
	v.settingsBreadcrumbCurrent.Refresh()
}

func (v *SettingsView) applySelectedSettingsTab(selected *container.TabItem) {
	v.DismissSearch()
	if selected != nil {
		v.EnsureTabBuilt(selected)
	}
	if v.settingsContentHost != nil {
		if selected != nil && selected.Content != nil {
			selected.Content.Show()
			if len(v.settingsContentHost.Objects) != 1 || v.settingsContentHost.Objects[0] != selected.Content {
				v.settingsContentHost.Objects = []fyne.CanvasObject{selected.Content}
				v.settingsContentHost.Refresh()
			}
		} else if len(v.settingsContentHost.Objects) > 0 {
			v.settingsContentHost.Objects = nil
			v.settingsContentHost.Refresh()
		}
	}
	for _, row := range v.settingsSidebarRows {
		if row != nil {
			row.SetSelected(row.item == selected)
		}
	}
	v.updateSettingsBreadcrumb(selected)
}
