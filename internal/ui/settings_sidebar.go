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
	return fyne.NewSize(settingsSidebarWidth-18, 34)
}

func (r *settingsSidebarRow) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(color.Transparent)
	bg.CornerRadius = 6
	bg.StrokeWidth = 1

	accent := canvas.NewRectangle(color.Transparent)
	accent.CornerRadius = 1.5

	var icon *canvas.Image
	if r.item != nil && r.item.Icon != nil {
		icon = canvas.NewImageFromResource(r.item.Icon)
		icon.FillMode = canvas.ImageFillContain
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
	row    *settingsSidebarRow
	bg     *canvas.Rectangle
	accent *canvas.Rectangle
	icon   *canvas.Image
	label  *canvas.Text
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
		if rend.icon != nil && r.item.Icon != nil && rend.icon.Resource != r.item.Icon {
			rend.icon.Resource = r.item.Icon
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

	mainSplit := container.NewBorder(nil, nil, sidebarFixed, nil, v.settingsContentHost)
	return container.New(&panelWidthClampLayout{minWidth: 520}, container.NewStack(mainSplit, v.settingsSearchOverlay))
}

func (v *SettingsView) classifySettingsSidebarItem(item *container.TabItem) int {
	switch item {
	case v.twitchSettingsItem, v.youtubeSettingsItem, v.tiktokSettingsItem, v.kickSettingsItem:
		return 1
	}
	for _, ps := range v.pluginSubTabs {
		if ps != nil && ps.item == item {
			return 2
		}
	}
	return 0
}

func newSettingsSidebarEyebrow(title string) fyne.CanvasObject {
	lbl := canvas.NewText(strings.ToUpper(title), colorSkySoft)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 10.5
	return newPaddingBox(10, 4, 4, 2, lbl)
}

func newSettingsSidebarDivider() fyne.CanvasObject {
	line := canvas.NewRectangle(colorCardHeaderSep)
	line.SetMinSize(fyne.NewSize(1, 1))
	return newPaddingBox(8, 6, 8, 6, line)
}

func (v *SettingsView) rebuildSettingsSidebar() {
	if v.settingsSidebarBox == nil || v.subTabs == nil {
		return
	}

	var coreItems, platformItems, pluginItems []*container.TabItem
	for _, item := range v.subTabs.Items {
		if item == nil {
			continue
		}
		switch v.classifySettingsSidebarItem(item) {
		case 1:
			platformItems = append(platformItems, item)
		case 2:
			pluginItems = append(pluginItems, item)
		default:
			coreItems = append(coreItems, item)
		}
	}

	selected := v.subTabs.Selected()
	var objs []fyne.CanvasObject
	var rows []*settingsSidebarRow

	appendGroup := func(header string, items []*container.TabItem, withDivider bool) {
		if len(items) == 0 {
			return
		}
		if withDivider {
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

	appendGroup("Settings", coreItems, false)
	appendGroup("Platforms", platformItems, len(coreItems) > 0)
	appendGroup("Plugin Settings", pluginItems, len(coreItems) > 0 || len(platformItems) > 0)

	v.settingsSidebarRows = rows
	v.settingsSidebarBox.Objects = objs
	v.settingsSidebarBox.Refresh()
	v.settingsSearchDirty = true
}

func (v *SettingsView) applySelectedSettingsTab(selected *container.TabItem) {
	v.DismissSearch()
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
}
