package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const botPickerAllCategories = "All Categories"

type botPickerItem struct {
	Key      string
	Label    string
	Group    string
	Detail   string
	Keywords string
	Pinned   bool
}

// fitBotDialogSize clamps desired modal dimensions inside the host window
// canvas so dense Bot dialogs never overflow or clip their action buttons.
func fitBotDialogSize(win fyne.Window, desiredW, desiredH float32) fyne.Size {
	w, h := desiredW, desiredH
	if win != nil && win.Canvas() != nil {
		cs := win.Canvas().Size()
		if cs.Width > 120 {
			w = min(w, max(float32(320), cs.Width-36))
		}
		if cs.Height > 120 {
			h = min(h, max(float32(280), cs.Height-36))
		}
	}
	return fyne.NewSize(w, h)
}

func showCompactBotConfirm(title, confirm, dismiss string, content fyne.CanvasObject, cb func(bool), win fyne.Window, desiredW, desiredH float32) {
	if win == nil {
		return
	}
	wrapped := container.NewThemeOverride(content, sharedCompactActionsTheme)
	dlg := dialog.NewCustomConfirm(title, confirm, dismiss, wrapped, cb, win)
	dlg.Resize(fitBotDialogSize(win, desiredW, desiredH))
	dlg.Show()
}

// matchesAllSearchWords performs case-insensitive multi-word matching so
// queries like "obs mute" match "OBS InputMuteStateChanged".
func matchesAllSearchWords(haystack, query string) bool {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(fields) == 0 {
		return true
	}
	low := strings.ToLower(haystack)
	for _, f := range fields {
		if !strings.Contains(low, f) {
			return false
		}
	}
	return true
}

// filterSelectOptions returns live filtered options for a SelectEntry dropdown.
// Empty queries, already-complete %token% strings, and exact option matches
// restore the full option list so reopening a chosen field stays browseable.
func filterSelectOptions(all []string, query string) []string {
	q := strings.TrimSpace(query)
	if q == "" {
		return append([]string(nil), all...)
	}
	if !strings.Contains(q, " ") && strings.HasPrefix(q, "%") && strings.HasSuffix(q, "%") && len(q) >= 2 {
		return append([]string(nil), all...)
	}
	for _, opt := range all {
		if strings.EqualFold(strings.TrimSpace(opt), q) {
			return append([]string(nil), all...)
		}
	}
	out := make([]string, 0, len(all))
	for _, opt := range all {
		if matchesAllSearchWords(opt, q) {
			out = append(out, opt)
		}
	}
	return out
}

func botPickerItemGroups(items []botPickerItem) []string {
	seen := make(map[string]struct{})
	var groups []string
	for _, it := range items {
		g := strings.TrimSpace(it.Group)
		if g == "" {
			continue
		}
		low := strings.ToLower(g)
		if _, ok := seen[low]; ok {
			continue
		}
		seen[low] = struct{}{}
		groups = append(groups, g)
	}
	sortStringsNaturalFold(groups)
	return groups
}

func filterBotPickerItems(items []botPickerItem, category, query string) []botPickerItem {
	cat := strings.TrimSpace(category)
	out := make([]botPickerItem, 0, len(items))
	for _, it := range items {
		if cat != "" && cat != botPickerAllCategories && !strings.EqualFold(strings.TrimSpace(it.Group), cat) {
			continue
		}
		haystack := strings.Join([]string{it.Label, it.Group, it.Detail, it.Keywords, it.Key}, " ")
		if !matchesAllSearchWords(haystack, query) {
			continue
		}
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b botPickerItem) int {
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		if c := compareNaturalFold(a.Label, b.Label); c != 0 {
			return c
		}
		if c := compareNaturalFold(a.Group, b.Group); c != 0 {
			return c
		}
		return cmp.Compare(a.Key, b.Key)
	})
	return out
}

func filterBotPickerItemsPreserveOrder(items []botPickerItem, category, query string) []botPickerItem {
	cat := strings.TrimSpace(category)
	out := make([]botPickerItem, 0, len(items))
	for _, it := range items {
		if cat != "" && cat != botPickerAllCategories && !strings.EqualFold(strings.TrimSpace(it.Group), cat) {
			continue
		}
		haystack := strings.Join([]string{it.Label, it.Group, it.Detail, it.Keywords, it.Key}, " ")
		if !matchesAllSearchWords(haystack, query) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// searchableSelectTrigger renders a native-looking Select pulldown button backed by a
// hidden *widget.Select, opening the grouped searchable picker dialog directly on click
// instead of expanding a huge ungrouped native popup menu.
type searchableSelectTrigger struct {
	widget.BaseWidget
	sel            *widget.Select
	placeholder    string
	allowWhenEmpty bool
	onOpen         func()
	hovered        bool
}

var (
	_ fyne.Widget       = (*searchableSelectTrigger)(nil)
	_ fyne.Tappable     = (*searchableSelectTrigger)(nil)
	_ desktop.Hoverable = (*searchableSelectTrigger)(nil)
)

func newSearchableSelectTrigger(sel *widget.Select, placeholder string, onOpen func()) *searchableSelectTrigger {
	w := &searchableSelectTrigger{
		sel:         sel,
		placeholder: placeholder,
		onOpen:      onOpen,
	}
	w.ExtendBaseWidget(w)
	if sel != nil {
		origChanged := sel.OnChanged
		sel.OnChanged = func(s string) {
			if origChanged != nil {
				origChanged(s)
			}
			w.Refresh()
		}
	}
	return w
}

func (w *searchableSelectTrigger) SetAllowWhenEmpty(allow bool) *searchableSelectTrigger {
	w.allowWhenEmpty = allow
	w.Refresh()
	return w
}

func (w *searchableSelectTrigger) isDisabled() bool {
	return w.sel != nil && w.sel.Disabled() && !w.allowWhenEmpty
}

func (w *searchableSelectTrigger) displayText() (text string, isPlaceholder bool) {
	if w.sel != nil && strings.TrimSpace(w.sel.Selected) != "" {
		return w.sel.Selected, false
	}
	if w.sel != nil && strings.TrimSpace(w.sel.PlaceHolder) != "" {
		return w.sel.PlaceHolder, true
	}
	if strings.TrimSpace(w.placeholder) != "" {
		return w.placeholder, true
	}
	return "Select...", true
}

func (w *searchableSelectTrigger) Tapped(*fyne.PointEvent) {
	if w.isDisabled() || w.onOpen == nil {
		return
	}
	w.onOpen()
}

func (w *searchableSelectTrigger) MouseIn(*desktop.MouseEvent) {
	w.hovered = true
	w.Refresh()
}

func (w *searchableSelectTrigger) MouseMoved(*desktop.MouseEvent) {}

func (w *searchableSelectTrigger) MouseOut() {
	w.hovered = false
	w.Refresh()
}

func (w *searchableSelectTrigger) Cursor() desktop.Cursor {
	if w.isDisabled() {
		return desktop.DefaultCursor
	}
	return desktop.PointerCursor
}

func (w *searchableSelectTrigger) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(nil)
	lbl := widget.NewLabel("")
	lbl.Truncation = fyne.TextTruncateEllipsis
	ico := widget.NewIcon(theme.MenuDropDownIcon())
	r := &searchableSelectRenderer{
		trigger: w,
		bg:      bg,
		label:   lbl,
		icon:    ico,
	}
	r.Refresh()
	return r
}

type searchableSelectRenderer struct {
	trigger *searchableSelectTrigger
	bg      *canvas.Rectangle
	label   *widget.Label
	icon    *widget.Icon
}

func (r *searchableSelectRenderer) Layout(size fyne.Size) {
	t := r.trigger.Theme()
	pad := t.Size(theme.SizeNameInnerPadding)
	iconSz := t.Size(theme.SizeNameInlineIcon)

	r.bg.Move(fyne.NewPos(0, 0))
	r.bg.Resize(size)

	r.icon.Resize(fyne.NewSize(iconSz, iconSz))
	r.icon.Move(fyne.NewPos(size.Width-pad-iconSz, (size.Height-iconSz)/2))

	labelW := max(float32(0), size.Width-pad-iconSz-pad*0.5)
	labelMinH := r.label.MinSize().Height
	r.label.Resize(fyne.NewSize(labelW, labelMinH))
	r.label.Move(fyne.NewPos(0, (size.Height-labelMinH)/2))
}

func (r *searchableSelectRenderer) MinSize() fyne.Size {
	t := r.trigger.Theme()
	pad := t.Size(theme.SizeNameInnerPadding)
	iconSz := t.Size(theme.SizeNameInlineIcon)
	lblMin := r.label.MinSize()
	return fyne.NewSize(
		max(float32(140), lblMin.Width+iconSz+pad*1.5),
		max(lblMin.Height, iconSz+pad),
	)
}

func (r *searchableSelectRenderer) Refresh() {
	t := r.trigger.Theme()
	variant := theme.VariantDark
	if app := fyne.CurrentApp(); app != nil {
		variant = app.Settings().ThemeVariant()
	}

	text, isPlaceholder := r.trigger.displayText()
	disabled := r.trigger.isDisabled()
	r.label.Text = text
	if isPlaceholder || disabled {
		r.label.Importance = widget.LowImportance
	} else {
		r.label.Importance = widget.MediumImportance
	}
	r.label.Refresh()

	r.bg.FillColor = t.Color(theme.ColorNameInputBackground, variant)
	r.bg.CornerRadius = t.Size(theme.SizeNameInputRadius)
	r.bg.StrokeWidth = max(float32(1), t.Size(theme.SizeNameInputBorder))
	switch {
	case disabled:
		r.bg.StrokeColor = t.Color(theme.ColorNameDisabled, variant)
	case r.trigger.hovered:
		r.bg.StrokeColor = t.Color(theme.ColorNamePrimary, variant)
	default:
		r.bg.StrokeColor = t.Color(theme.ColorNameInputBorder, variant)
	}
	r.bg.Refresh()
	r.icon.Refresh()
}

func (r *searchableSelectRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.label, r.icon}
}

func (r *searchableSelectRenderer) Destroy() {}

func openSearchablePickerDialog(
	win fyne.Window,
	title string,
	placeholder string,
	items []botPickerItem,
	selectedKey string,
	onSelect func(botPickerItem),
) {
	openSearchablePickerDialogWithOrder(win, title, placeholder, items, selectedKey, false, onSelect)
}

func openOrderedSearchablePickerDialog(
	win fyne.Window,
	title string,
	placeholder string,
	items []botPickerItem,
	selectedKey string,
	onSelect func(botPickerItem),
) {
	openSearchablePickerDialogWithOrder(win, title, placeholder, items, selectedKey, true, onSelect)
}

type pickerRowWidget struct {
	widget.BaseWidget
	root        *fyne.Container
	btn         *widget.Button
	detailLbl   *widget.Label
	detailRight fyne.CanvasObject
	sep         *canvas.Rectangle
	onTap       func()
}

func newPickerRowWidget() *pickerRowWidget {
	row := &pickerRowWidget{}
	row.btn = widget.NewButton("", func() {
		if row.onTap != nil {
			row.onTap()
		}
	})
	row.btn.Alignment = widget.ButtonAlignLeading
	row.detailLbl = widget.NewLabel("")
	row.detailRight = newPaddingBox(8, 0, 6, 0, container.NewCenter(container.NewThemeOverride(row.detailLbl, sharedCompactSubtleTextTheme)))
	row.detailRight.Hide()
	row.sep = canvas.NewRectangle(colorCardHeaderSep)
	row.sep.SetMinSize(fyne.NewSize(1, 1))
	row.root = container.NewVBox(
		container.NewBorder(nil, nil, nil, row.detailRight, row.btn),
		row.sep,
	)
	row.ExtendBaseWidget(row)
	return row
}

func (r *pickerRowWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(r.root)
}

func openSearchablePickerDialogWithOrder(
	win fyne.Window,
	title string,
	placeholder string,
	items []botPickerItem,
	selectedKey string,
	preserveOrder bool,
	onSelect func(botPickerItem),
) {
	if win == nil {
		return
	}
	if strings.TrimSpace(placeholder) == "" {
		placeholder = "Type to filter (multiple words supported)..."
	}

	var dlg dialog.Dialog
	groups := botPickerItemGroups(items)
	hasGroups := len(groups) > 1
	selectedGroup := ""
	if !hasGroups {
		selectedGroup = botPickerAllCategories
	}
	searchQuery := ""
	var currentMatches []botPickerItem

	countLabel := widget.NewLabel("")
	countSlot := container.NewThemeOverride(countLabel, sharedCompactSubtleTextTheme)

	pickItem := func(it botPickerItem) {
		if dlg != nil {
			dlg.Hide()
		}
		if onSelect != nil {
			onSelect(it)
		}
	}

	rowsList := NewVirtualList(
		func() int { return len(currentMatches) },
		func() fyne.CanvasObject {
			return newPickerRowWidget()
		},
		func(id int, obj fyne.CanvasObject) {
			if id < 0 || id >= len(currentMatches) {
				return
			}
			row, ok := obj.(*pickerRowWidget)
			if !ok {
				return
			}
			item := currentMatches[id]
			isSelected := selectedKey != "" && (strings.EqualFold(item.Key, selectedKey) || strings.EqualFold(item.Label, selectedKey))
			row.onTap = func() {
				pickItem(item)
			}
			row.btn.Text = item.Label
			if isSelected {
				row.btn.Icon = theme.ConfirmIcon()
				row.btn.Importance = widget.HighImportance
			} else {
				row.btn.Icon = nil
				row.btn.Importance = widget.LowImportance
			}
			row.btn.Refresh()

			detailText := strings.TrimSpace(item.Detail)
			if detailText == "" && hasGroups && (selectedGroup == "" || selectedGroup == botPickerAllCategories) && strings.TrimSpace(item.Group) != "" {
				detailText = strings.TrimSpace(item.Group)
			}
			if detailText != "" {
				row.detailLbl.SetText(detailText)
				row.detailRight.Show()
			} else {
				row.detailLbl.SetText("")
				row.detailRight.Hide()
			}
			if id < len(currentMatches)-1 {
				row.sep.Show()
			} else {
				row.sep.Hide()
			}
			row.root.Refresh()
		},
	)
	rowsList.FallbackViewportH = 440
	rowsList.BottomPad = 4
	rowsList.RowGap = 1
	rowsList.ItemMetrics = func(_ int, _ float32) (float32, bool) {
		return 34, true
	}

	emptyStateLbl := widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})
	emptyStateBox := newPaddingBox(0, 16, 0, 16, emptyStateLbl)
	emptyStateBox.Hide()

	buildRows := func() {
		if hasGroups && strings.TrimSpace(selectedGroup) == "" && strings.TrimSpace(searchQuery) == "" {
			currentMatches = nil
			rowsList.RecycleAll()
			rowsList.Hide()
			emptyStateLbl.SetText("Select a group above, or type to search across all groups.")
			emptyStateBox.Show()
			countLabel.SetText(fmt.Sprintf("%d groups (%d items) — select a group or type to search", len(groups), len(items)))
			return
		}
		if preserveOrder {
			currentMatches = filterBotPickerItemsPreserveOrder(items, selectedGroup, searchQuery)
		} else {
			currentMatches = filterBotPickerItems(items, selectedGroup, searchQuery)
		}
		if len(currentMatches) == 0 {
			rowsList.RecycleAll()
			rowsList.Hide()
			emptyStateLbl.SetText("No matching items found.")
			emptyStateBox.Show()
		} else {
			emptyStateBox.Hide()
			rowsList.Show()
			rowsList.ScrollToTop()
			rowsList.RefreshData()
		}
		if len(currentMatches) == len(items) {
			countLabel.SetText(fmt.Sprintf("%d items — press Enter to select top match", len(currentMatches)))
		} else {
			countLabel.SetText(fmt.Sprintf("%d of %d matching — press Enter for top match", len(currentMatches), len(items)))
		}
	}
	buildRows()

	searchEntry := widget.NewEntry()
	searchEntry.SetPlaceHolder(placeholder)
	searchEntry.OnChanged = func(q string) {
		searchQuery = q
		buildRows()
	}
	searchEntry.OnSubmitted = func(_ string) {
		if len(currentMatches) > 0 {
			pickItem(currentMatches[0])
		}
	}

	var filterRow fyne.CanvasObject = searchEntry
	if hasGroups {
		catOptions := make([]string, 0, len(groups)+1)
		catOptions = append(catOptions, groups...)
		catOptions = append(catOptions, botPickerAllCategories)
		catSelect := widget.NewSelect(catOptions, func(sel string) {
			selectedGroup = sel
			buildRows()
		})
		catSelect.PlaceHolder = "Select a group..."
		catSlot := container.New(&fixedWidthLayout{width: 170}, catSelect)
		filterRow = container.NewBorder(nil, nil, newPaddingBox(0, 0, 6, 0, catSlot), nil, searchEntry)
	}

	closeBtn := widget.NewButtonWithIcon("Close", theme.CancelIcon(), func() {
		if dlg != nil {
			dlg.Hide()
		}
	})
	closeBtn.Importance = widget.MediumImportance

	footerSep := canvas.NewRectangle(colorCardHeaderSep)
	footerSep.SetMinSize(fyne.NewSize(1, 1))

	listStack := container.NewStack(rowsList, emptyStateBox)
	topArea := newPaddingBox(0, 0, 0, 6, filterRow)
	bottomArea := container.NewVBox(
		newPaddingBox(0, 4, 0, 4, footerSep),
		container.NewBorder(nil, nil, container.NewCenter(countSlot), closeBtn),
	)
	body := container.NewThemeOverride(
		newPaddingBox(8, 6, 8, 6, container.NewBorder(topArea, bottomArea, nil, nil, listStack)),
		sharedCompactActionsTheme,
	)

	dlg = dialog.NewCustomWithoutButtons(title, body, win)
	dlg.Resize(fitBotDialogSize(win, 580, 500))
	dlg.Show()
	if win.Canvas() != nil {
		win.Canvas().Focus(searchEntry)
	}
}
