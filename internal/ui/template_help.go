package ui

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

var resHelpQuestion = fyne.NewStaticResource("help_question.svg", []byte(
	`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="20" height="20">`+
		`<circle cx="8" cy="8" r="7.2" fill="#1E293B" stroke="#38BDF8" stroke-width="1.3"/>`+
		`<path d="M5.255 5.786a.237.237 0 0 0 .241.247h.825c.138 0 .248-.113.266-.25.09-.656.54-1.134 1.342-1.134.686 0 1.314.343 1.314 1.168 0 .635-.374.927-.965 1.371-.673.489-1.206 1.06-1.168 1.987l.003.217a.25.25 0 0 0 .25.246h.811a.25.25 0 0 0 .25-.25v-.105c0-.718.273-.927 1.01-1.486.609-.463 1.244-.977 1.244-2.056 0-1.511-1.276-2.241-2.673-2.241-1.267 0-2.655.59-2.75 2.286zm1.557 5.763c0 .533.425.927 1.01.927.609 0 1.028-.394 1.028-.927 0-.552-.42-.94-1.029-.94-.584 0-1.009.388-1.009.94z" fill="#38BDF8"/>`+
		`</svg>`))

// TemplateVar defines a single template placeholder and its human-readable explanation.
type TemplateVar struct {
	Var      string
	Desc     string
	Sample   string
	Category string
}

const botVarCategoryAll = "All Categories"

var botVarCategoryOrder = []string{
	"Global Variables",
	"Session Variables",
	"Per-Action Variables",
	"Per-User Variables",
	"Trigger & Event",
	"Plugin Triggers",
	"Platform Actions",
	"OBS & Media",
	"Loops & HTTP",
	"Helpers",
}

func botTemplateVarCategory(tv TemplateVar) string {
	if c := strings.TrimSpace(tv.Category); c != "" {
		return c
	}
	v := strings.ToLower(strings.TrimSpace(tv.Var))
	switch {
	case strings.HasPrefix(v, "%global."):
		return "Global Variables"
	case strings.HasPrefix(v, "%session."):
		return "Session Variables"
	case strings.HasPrefix(v, "%action.") || strings.HasPrefix(v, "%local."):
		return "Per-Action Variables"
	case v == "%user.streamtitle%" || v == "%user.category%" ||
		v == "%targetuser.streamtitle%" || v == "%targetuser.category%":
		return "Trigger & Event"
	case strings.HasPrefix(v, "%user."):
		return "Per-User Variables"
	case strings.HasPrefix(v, "%obs") || strings.HasPrefix(v, "%cc.") || v == "%ccpaused%" ||
		strings.HasPrefix(v, "%subtitles") || v == "%inputname%" || v == "%inputmuted%" || v == "%mutestate%":
		return "OBS & Media"
	case strings.HasPrefix(v, "%lookup") || strings.HasPrefix(v, "%shoutout") ||
		v == "%clipurl%" || v == "%platformactionerror%":
		return "Platform Actions"
	case v == "%loopindex%" || v == "%loopiteration%" || v == "%loopcount%" || v == "%httpstatus%" || v == "%httpresponse%":
		return "Loops & HTTP"
	case strings.HasPrefix(v, "%random(") || strings.HasPrefix(v, "%pick("):
		return "Helpers"
	default:
		return "Trigger & Event"
	}
}

func botTemplateVarCategories(vars []TemplateVar) []string {
	present := make(map[string]bool)
	var extra []string
	extraSeen := make(map[string]bool)
	for _, tv := range vars {
		cat := botTemplateVarCategory(tv)
		present[cat] = true
		known := slices.Contains(botVarCategoryOrder, cat)
		if !known && !extraSeen[cat] {
			extra = append(extra, cat)
			extraSeen[cat] = true
		}
	}
	out := []string{botVarCategoryAll}
	for _, std := range botVarCategoryOrder {
		if present[std] {
			out = append(out, std)
		}
	}
	return append(out, extra...)
}

func filterBotTemplateVars(vars []TemplateVar, category, query string) []TemplateVar {
	cat := strings.TrimSpace(category)
	q := strings.TrimSpace(query)
	out := make([]TemplateVar, 0, len(vars))
	for _, tv := range vars {
		if cat != "" && cat != botVarCategoryAll && botTemplateVarCategory(tv) != cat {
			continue
		}
		if q != "" && !matchesAllSearchWords(tv.Var+" "+tv.Desc, q) {
			continue
		}
		out = append(out, tv)
	}
	return out
}

type templateHelpMarker struct {
	widget.BaseWidget
	win      fyne.Window
	eventKey string
	title    string
	vars     []TemplateVar
	onStatus func(string)
	target   *widget.Entry
	minSize  fyne.Size
	iconImg  *canvas.Image
	disabled bool
}

var (
	_ fyne.Widget        = (*templateHelpMarker)(nil)
	_ fyne.Disableable   = (*templateHelpMarker)(nil)
	_ desktop.Hoverable  = (*templateHelpMarker)(nil)
	_ desktop.Cursorable = (*templateHelpMarker)(nil)
	_ fyne.Tappable      = (*templateHelpMarker)(nil)
)

// newTemplateHelpMarker creates a compact '?' indicator that opens a centered template variable dialog on click and displays variable summaries on hover.
func newTemplateHelpMarker(win fyne.Window, eventKey, title string, vars []TemplateVar, onStatus func(string), target *widget.Entry) *templateHelpMarker {
	m := &templateHelpMarker{
		win:      win,
		eventKey: eventKey,
		title:    title,
		vars:     vars,
		onStatus: onStatus,
		target:   target,
		minSize:  fyne.NewSize(20, 20),
	}
	m.iconImg = &canvas.Image{FillMode: canvas.ImageFillContain}
	m.iconImg.SetMinSize(m.minSize)
	m.ExtendBaseWidget(m)
	bindCachedSVGImage(m.iconImg, resHelpQuestion, m.minSize, m)
	return m
}

func (m *templateHelpMarker) CreateRenderer() fyne.WidgetRenderer {
	return &templateHelpRenderer{m: m}
}

type templateHelpRenderer struct {
	m         *templateHelpMarker
	lastScale float32
}

func (r *templateHelpRenderer) syncScale() {
	scale := canvasScaleForObject(r.m)
	if r.lastScale == scale {
		return
	}
	r.lastScale = scale
	bindCachedSVGImage(r.m.iconImg, resHelpQuestion, r.m.minSize, r.m)
	r.m.iconImg.Refresh()
}

func (r *templateHelpRenderer) Layout(size fyne.Size) {
	r.syncScale()
	r.m.iconImg.Move(fyne.NewPos(0, 0))
	r.m.iconImg.Resize(size)
}

func (r *templateHelpRenderer) MinSize() fyne.Size {
	return r.m.minSize
}

func (r *templateHelpRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.m.iconImg}
}

func (r *templateHelpRenderer) Refresh() {
	r.syncScale()
	r.m.iconImg.Refresh()
}

func (r *templateHelpRenderer) Destroy() {}

func (m *templateHelpMarker) Cursor() desktop.Cursor {
	if m.Disabled() {
		return desktop.DefaultCursor
	}
	return desktop.PointerCursor
}

func (m *templateHelpMarker) Enable() {
	m.disabled = false
	m.Refresh()
}

func (m *templateHelpMarker) Disable() {
	m.disabled = true
	m.Refresh()
}

func (m *templateHelpMarker) Disabled() bool {
	return m.disabled
}

// SetVars updates the template variable list displayed when the marker is clicked or hovered.
func (m *templateHelpMarker) SetVars(vars []TemplateVar) {
	if m == nil {
		return
	}
	m.vars = append([]TemplateVar(nil), vars...)
}

func (m *templateHelpMarker) summaryText() string {
	parts := make([]string, 0, len(m.vars))
	for _, v := range m.vars {
		parts = append(parts, v.Var+" ("+v.Desc+")")
	}
	return strings.Join(parts, ", ")
}

func insertVariable(entry *widget.Entry, variable string) {
	if entry == nil {
		return
	}
	if entry.Text == "" {
		entry.SetText(variable)
		entry.CursorColumn = len([]rune(variable))
		return
	}
	runes := []rune(entry.Text)
	col := entry.CursorColumn
	if col < 0 || col > len(runes) {
		col = len(runes)
	}

	toInsert := variable
	if col > 0 && runes[col-1] != ' ' {
		toInsert = " " + toInsert
	}
	if col < len(runes) && runes[col] != ' ' {
		toInsert += " "
	}

	toInsertRunes := []rune(toInsert)
	newRunes := make([]rune, 0, len(runes)+len(toInsertRunes))
	newRunes = append(newRunes, runes[:col]...)
	newRunes = append(newRunes, toInsertRunes...)
	newRunes = append(newRunes, runes[col:]...)

	entry.SetText(string(newRunes))
	entry.CursorColumn = col + len(toInsertRunes)
}

func templateVarSampleValue(v string) string {
	clean := strings.Trim(strings.TrimSpace(strings.ToLower(v)), "{}%")
	switch clean {
	case "user", "sender":
		return "PixelKnight"
	case "displayname":
		return "PixelKnight"
	case "userid":
		return "98765432"
	case "user.streamtitle", "targetuser.streamtitle":
		return "Cozy Indie Night!"
	case "user.category", "targetuser.category":
		return "Just Chatting"
	case "recipient", "targetuser":
		return "MiraK"
	case "arg0":
		return "@MiraK"
	case "arg1":
		return "cozy"
	case "rawinput":
		return "@MiraK cozy"
	case "command":
		return "!so"
	case "platform":
		return "twitch"
	case "channel":
		return "mrpoundsign"
	case "kind":
		return "cheer"
	case "roles":
		return "mod,subscriber"
	case "transcript", "voicephrase":
		return "zoom in"
	case "months":
		return "6"
	case "tier", "subtier":
		return "Tier 1"
	case "amount":
		return "500 Bits"
	case "unitamount":
		return "100"
	case "currency":
		return "USD"
	case "viewers", "count":
		return "42"
	case "reward":
		return "Hydrate Check"
	case "rewardid":
		return "rw-9f21"
	case "redemptionid":
		return "rd-4a10"
	case "item":
		return "Galaxy Rose"
	case "gift", "gift_count":
		return "5"
	case "message", "text":
		return "Thanks for the hype!"
	case "level":
		return "Level 2"
	case "timername":
		return "Discord Promo"
	case "chatlines":
		return "142"
	case "obs.scene", "obsscene":
		return "Gaming"
	case "obs.previousscene", "obspreviousscene":
		return "Just Chatting"
	case "obs.previewscene", "obspreviewscene":
		return "BRB"
	case "obs.connected", "obsconnected":
		return "true"
	case "obs.streaming", "obsstreaming", "obs.recording", "obsrecording":
		return "false"
	case "obsresponse":
		return `{"ok":true}`
	case "cc.paused", "ccpaused", "subtitles.paused", "subtitlespaused":
		return "false"
	case "overlayobjectvisible":
		return "true"
	case "inputname":
		return "Mic/Aux"
	case "inputmuted":
		return "true"
	case "mutestate":
		return "muted"
	case "loopindex":
		return "0"
	case "loopiteration":
		return "1"
	case "loopcount":
		return "5"
	case "httpstatus":
		return "200"
	case "httpresponse":
		return `{"ok":true}`
	case "lookupexists":
		return "true"
	case "lookupuser":
		return "karenchaudesigns"
	case "lookupdisplayname":
		return "KarenChauDesigns"
	case "lookupuserid":
		return "4242"
	case "clipurl":
		return "clips.twitch.tv/xyz"
	}

	switch {
	case strings.HasPrefix(clean, "obs.muted("):
		return "false"
	case strings.HasPrefix(clean, "overlay.visible("), strings.HasPrefix(clean, "overlay.visible:"):
		return "true"
	case strings.HasPrefix(clean, "random("):
		return "42"
	case strings.HasPrefix(clean, "pick("):
		return "b"
	case strings.HasSuffix(clean, ".count"), strings.HasSuffix(clean, ".length"):
		return "3"
	case strings.HasSuffix(clean, ".join"):
		return "Alice, Bob"
	case strings.HasSuffix(clean, ".<list>"):
		return "Alice, Bob"
	case strings.HasSuffix(clean, ".random"), strings.HasSuffix(clean, "]"):
		return "Alice"
	case strings.HasPrefix(clean, "global."):
		return "saved_val"
	case strings.HasPrefix(clean, "session."):
		return "stream_val"
	case strings.HasPrefix(clean, "action."), strings.HasPrefix(clean, "local."):
		return "temp_val"
	case strings.HasPrefix(clean, "user."):
		return "user_val"
	default:
		return "Sample"
	}
}

func botTemplateDocsURL(title string) string {
	switch strings.ToLower(strings.TrimSpace(title)) {
	case "list source":
		return "https://mrpoundsign.com/TownCrier/actions.html#lists-loops"
	case "left value", "right value":
		return "https://mrpoundsign.com/TownCrier/actions.html#conditions"
	default:
		return "https://mrpoundsign.com/TownCrier/actions.html#tokens"
	}
}

func defaultSampleTemplate(vars []TemplateVar) string {
	var hasMonths, hasUser, hasMsg bool
	tokens := make([]string, 0, len(vars))
	for _, tv := range vars {
		tokens = append(tokens, tv.Var)
		switch strings.ToLower(strings.Trim(strings.TrimSpace(tv.Var), "{}")) {
		case "months":
			hasMonths = true
		case "user":
			hasUser = true
		case "message", "text":
			hasMsg = true
		}
	}
	if hasUser && hasMonths && hasMsg {
		return "{user} just resubscribed for {months} months! {message}"
	}
	return strings.Join(tokens, " • ")
}

func renderSampleTemplate(tpl string, vars []TemplateVar) string {
	out := tpl
	for _, tv := range vars {
		out = strings.ReplaceAll(out, tv.Var, templateVarSampleValue(tv.Var))
	}
	return out
}

func (m *templateHelpMarker) showDialog() {
	if m.win == nil {
		return
	}

	isBotVars := m.eventKey == "bot_vars"
	headerLabel := widget.NewLabel("Click any variable chip below to insert it into your template and copy to clipboard.")
	headerLabel.Wrapping = fyne.TextWrapWord

	statusLabel := canvas.NewText("", colorSuccessGreen)
	statusLabel.TextStyle = fyne.TextStyle{Bold: true}
	statusLabel.TextSize = 12.5
	statusLabel.Hide()

	currentTpl := ""
	if m.target != nil {
		currentTpl = strings.TrimSpace(m.target.Text)
	}
	if !isBotVars && currentTpl == "" {
		currentTpl = defaultSampleTemplate(m.vars)
	}

	var templatePreviewVal, spokenPreviewVal *widget.Label
	if !isBotVars {
		templatePreviewVal = widget.NewLabelWithStyle(currentTpl, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
		templatePreviewVal.Wrapping = fyne.TextWrapWord
		spokenPreviewVal = widget.NewLabelWithStyle(renderSampleTemplate(currentTpl, m.vars), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		spokenPreviewVal.Wrapping = fyne.TextWrapWord
	}

	chipWidth := float32(136)
	if isBotVars {
		chipWidth = 210
	}

	var categories []string
	var hasCatGroups bool
	selectedCategory := botVarCategoryAll
	if isBotVars {
		categories = botTemplateVarCategories(m.vars)
		hasCatGroups = len(categories) > 2
		if hasCatGroups {
			selectedCategory = ""
		}
	}
	searchQuery := ""

	var dlg dialog.Dialog
	applyVar := func(variable string, hideAfter bool) {
		if m.target != nil {
			insertVariable(m.target, variable)
			currentTpl = m.target.Text
		} else {
			currentTpl = strings.TrimSpace(currentTpl + " " + variable)
		}
		if templatePreviewVal != nil && spokenPreviewVal != nil {
			templatePreviewVal.SetText(currentTpl)
			spokenPreviewVal.SetText(renderSampleTemplate(currentTpl, m.vars))
		}
		if a := fyne.CurrentApp(); a != nil && a.Clipboard() != nil {
			a.Clipboard().SetContent(variable)
		}
		if m.onStatus != nil {
			m.onStatus("Copied " + variable + " to clipboard")
		}
		if m.target != nil {
			statusLabel.Text = "Inserted " + variable + " (copied to clipboard)"
		} else {
			statusLabel.Text = "Copied " + variable + " to clipboard"
		}
		statusLabel.Show()
		statusLabel.Refresh()
		if hideAfter && dlg != nil {
			dlg.Hide()
		}
	}

	var currentFiltered []TemplateVar
	varRows := container.NewVBox()
	buildRows := func() {
		if hasCatGroups && strings.TrimSpace(selectedCategory) == "" && strings.TrimSpace(searchQuery) == "" {
			currentFiltered = nil
			prompt := widget.NewLabelWithStyle("Select a group above, or type to search all variables.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})
			varRows.Objects = []fyne.CanvasObject{newPaddingBox(0, 16, 0, 16, prompt)}
			varRows.Refresh()
			return
		}
		filtered := filterBotTemplateVars(m.vars, selectedCategory, searchQuery)
		currentFiltered = filtered
		capRows := len(filtered)
		if isBotVars {
			capRows = len(filtered) * 2
		}
		rows := make([]fyne.CanvasObject, 0, capRows)
		for i, v := range filtered {
			variable := v.Var
			sampleVal := strings.TrimSpace(v.Sample)
			if sampleVal == "" {
				sampleVal = templateVarSampleValue(variable)
			}

			btn := widget.NewButtonWithIcon(variable, theme.ContentAddIcon(), func() {
				applyVar(variable, false)
			})
			btn.Importance = widget.MediumImportance

			descLabel := widget.NewLabel(v.Desc)
			descLabel.Wrapping = fyne.TextWrapWord
			if isBotVars {
				btn.Alignment = widget.ButtonAlignLeading
				chipSlot := container.New(&fixedWidthLayout{width: chipWidth}, container.NewHBox(container.NewThemeOverride(btn, sharedCompactSkyButtonTheme)))
				sampleLbl := widget.NewLabel("e.g. " + sampleVal)
				sampleRight := newPaddingBox(8, 0, 4, 0, container.NewCenter(container.NewThemeOverride(sampleLbl, sharedCompactSubtleTextTheme)))
				rowObj := container.NewBorder(
					nil, nil,
					newPaddingBox(0, 2, 8, 2, chipSlot),
					sampleRight,
					newPaddingBox(0, 2, 0, 2, descLabel),
				)
				rows = append(rows, rowObj)
				if i < len(filtered)-1 {
					sep := canvas.NewRectangle(colorCardHeaderSep)
					sep.SetMinSize(fyne.NewSize(1, 1))
					rows = append(rows, sep)
				}
			} else {
				chipSlot := container.New(&fixedWidthLayout{width: chipWidth}, container.NewHBox(container.NewThemeOverride(btn, sharedSkyButtonTheme)))
				samplePill := NewBadgePill("e.g. "+sampleVal, badgeSlate)
				row := NewRowCard(container.NewBorder(
					nil, nil,
					newPaddingBox(0, 0, 12, 0, chipSlot),
					newPaddingBox(10, 0, 0, 0, container.NewCenter(samplePill)),
					descLabel,
				))
				rows = append(rows, row)
			}
		}
		if len(rows) == 0 {
			noMatch := widget.NewLabelWithStyle("No matching variables found.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})
			rows = append(rows, noMatch)
		}
		varRows.Objects = rows
		varRows.Refresh()
	}
	buildRows()

	closeBtn := widget.NewButtonWithIcon("Close", theme.CancelIcon(), func() {
		if dlg != nil {
			dlg.Hide()
		}
	})
	closeBtn.Importance = widget.MediumImportance

	footerSep := canvas.NewRectangle(colorCardHeaderSep)
	footerSep.SetMinSize(fyne.NewSize(1, 1))

	var footerRight fyne.CanvasObject = closeBtn
	if isBotVars {
		if docsURL, err := url.Parse(botTemplateDocsURL(m.title)); err == nil && docsURL != nil {
			learnMoreLink := widget.NewHyperlink("Learn more in Docs", docsURL)
			footerRight = container.NewHBox(container.NewCenter(learnMoreLink), closeBtn)
		}
	}
	footerBar := newPaddingBox(0, 6, 0, 0, container.NewBorder(nil, nil, container.NewCenter(statusLabel), footerRight))

	if isBotVars {
		headerLabel.SetText("Select a group or type multi-word filters and press Enter for the top match.")
		compactHeaderBox := newPaddingBox(0, 0, 0, 6, container.NewThemeOverride(headerLabel, sharedCompactSubtleTextTheme))
		searchEntry := widget.NewEntry()
		searchEntry.SetPlaceHolder("Filter tokens (e.g. obs stream, goxlr mic, arg0)...")
		searchEntry.OnChanged = func(q string) {
			searchQuery = q
			buildRows()
		}
		searchEntry.OnSubmitted = func(_ string) {
			if len(currentFiltered) > 0 {
				applyVar(currentFiltered[0].Var, true)
			}
		}
		var filterRow fyne.CanvasObject = searchEntry
		if hasCatGroups {
			catOpts := make([]string, 0, len(categories))
			catOpts = append(catOpts, categories[1:]...)
			catOpts = append(catOpts, botVarCategoryAll)
			catSelect := widget.NewSelect(catOpts, func(sel string) {
				selectedCategory = sel
				buildRows()
			})
			catSelect.PlaceHolder = "Select a group..."
			catSlot := container.New(&fixedWidthLayout{width: 175}, catSelect)
			filterRow = container.NewBorder(nil, nil, newPaddingBox(0, 0, 6, 0, catSlot), nil, searchEntry)
		}
		topArea := container.NewVBox(compactHeaderBox, newPaddingBox(0, 0, 0, 6, filterRow))
		scroll := container.NewVScroll(varRows)
		bottomArea := container.NewVBox(newPaddingBox(0, 4, 0, 2, footerSep), footerBar)
		innerBody := container.NewBorder(topArea, bottomArea, nil, nil, scroll)
		body := container.NewThemeOverride(newPaddingBox(8, 6, 8, 6, innerBody), sharedCompactActionsTheme)

		dlg = dialog.NewCustomWithoutButtons(m.title+" Template Variables", body, m.win)
		dlg.Resize(fitBotDialogSize(m.win, 780, 560))
		dlg.Show()
		if m.win.Canvas() != nil {
			m.win.Canvas().Focus(searchEntry)
		}
		return
	}
	headerBox := newPaddingBox(0, 0, 0, 6, container.NewThemeOverride(headerLabel, sharedSubtleTextTheme))

	previewCard := NewSubgroupBox(container.NewVBox(
		NewSubsectionHeader("Sample Rendered Output"),
		NewFormRow(82, "Template:", templatePreviewVal),
		NewFormRow(82, "Spoken As:", spokenPreviewVal),
	))
	previewBox := newPaddingBox(0, 6, 0, 2, previewCard)

	var innerBody fyne.CanvasObject
	if len(m.vars) <= 5 {
		innerBody = container.NewVBox(
			headerBox,
			varRows,
			previewBox,
			newPaddingBox(0, 4, 0, 2, footerSep),
			footerBar,
		)
	} else {
		scroll := container.NewVScroll(varRows)
		innerBody = container.NewBorder(
			headerBox,
			container.NewVBox(previewBox, newPaddingBox(0, 4, 0, 2, footerSep), footerBar),
			nil, nil,
			scroll,
		)
	}
	body := newPaddingBox(12, 10, 12, 10, innerBody)

	dlg = dialog.NewCustomWithoutButtons(m.title+" Template Variables", body, m.win)
	if len(m.vars) <= 5 {
		dlgH := min(float32(620), max(float32(330), body.MinSize().Height+62))
		dlg.Resize(fyne.NewSize(690, dlgH))
	} else {
		dlg.Resize(fyne.NewSize(690, 600))
	}
	dlg.Show()
}

func (m *templateHelpMarker) MouseIn(_ *desktop.MouseEvent) {
	if m.Disabled() {
		return
	}
	if m.onStatus != nil {
		m.onStatus("Template variables for " + m.title + ": " + m.summaryText())
	}
}

func (m *templateHelpMarker) MouseMoved(_ *desktop.MouseEvent) {}

func (m *templateHelpMarker) MouseOut() {}

func (m *templateHelpMarker) Tapped(_ *fyne.PointEvent) {
	if m.Disabled() {
		return
	}
	m.showDialog()
}

// EventTemplateVars returns the list of available template variables for each platform notification event key.
func EventTemplateVars(platform, eventKey string) []TemplateVar {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		switch eventKey {
		case "sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Subscriber username"},
			}
		case "resub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Subscriber username"},
				{Var: "{months}", Desc: "Cumulative months subscribed"},
				{Var: "{message}", Desc: "Resubscription message"},
			}
		case "gift_sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Gifter username"},
				{Var: "{count}", Desc: "Number of subscriptions gifted"},
				{Var: "{recipient}", Desc: "Recipient username (if single gift)"},
			}
		case "sub_upgrade":
			return []TemplateVar{
				{Var: "{user}", Desc: "User who upgraded / paid forward"},
				{Var: "{recipient}", Desc: "Recipient or original gifter"},
				{Var: "{message}", Desc: "Optional user message"},
			}
		case "watch_streak":
			return []TemplateVar{
				{Var: "{user}", Desc: "Chatter username"},
				{Var: "{count}", Desc: "Consecutive stream streak count"},
				{Var: "{amount}", Desc: "Channel points awarded (if any)"},
				{Var: "{message}", Desc: "Viewer's custom streak message"},
			}
		case "cheer":
			return []TemplateVar{
				{Var: "{user}", Desc: "Cheerer username"},
				{Var: "{amount}", Desc: "Number of bits cheered ({bits})"},
				{Var: "{message}", Desc: "Cheer message"},
			}
		case "bits_badge_tier":
			return []TemplateVar{
				{Var: "{user}", Desc: "Chatter username"},
				{Var: "{amount}", Desc: "Bits milestone unlocked (e.g. 1000)"},
				{Var: "{message}", Desc: "Optional message"},
			}
		case "raid":
			return []TemplateVar{
				{Var: "{user}", Desc: "Raiding streamer username"},
				{Var: "{count}", Desc: "Number of viewers in the raid ({viewers})"},
			}
		case "redemption":
			return []TemplateVar{
				{Var: "{user}", Desc: "Redeemer username"},
				{Var: "{reward}", Desc: "Channel point reward title"},
				{Var: "{amount}", Desc: "Channel point cost"},
				{Var: "{message}", Desc: "User message / input"},
			}
		case "charity_donation":
			return []TemplateVar{
				{Var: "{user}", Desc: "Donor username"},
				{Var: "{amount}", Desc: "Donation amount"},
				{Var: "{currency}", Desc: "Currency code (e.g. USD)"},
				{Var: "{reward}", Desc: "Charity name"},
				{Var: "{message}", Desc: "Donor message"},
			}
		case "announcement":
			return []TemplateVar{
				{Var: "{user}", Desc: "Broadcaster or moderator username"},
				{Var: "{message}", Desc: "Announcement text"},
			}
		case "follow":
			return []TemplateVar{
				{Var: "{user}", Desc: "Follower username"},
			}
		}

	case "youtube":
		switch eventKey {
		case "super_chat":
			return []TemplateVar{
				{Var: "{user}", Desc: "Sender username"},
				{Var: "{amount}", Desc: "Super Chat amount"},
				{Var: "{currency}", Desc: "Currency code (e.g. USD)"},
				{Var: "{message}", Desc: "Super Chat message"},
			}
		case "super_sticker":
			return []TemplateVar{
				{Var: "{user}", Desc: "Sender username"},
				{Var: "{amount}", Desc: "Super Sticker amount"},
				{Var: "{currency}", Desc: "Currency code (e.g. USD)"},
			}
		case "gift":
			return []TemplateVar{
				{Var: "{user}", Desc: "Sender username"},
				{Var: "{gift}", Desc: "Gift item name (e.g. 100, Donut)"},
				{Var: "{count}", Desc: "Number of gifts sent"},
				{Var: "{amount}", Desc: "Jewel amount (if provided by YouTube)"},
			}
		case "sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "New member username"},
			}
		case "resub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Member username"},
				{Var: "{months}", Desc: "Months as a member"},
				{Var: "{message}", Desc: "Member milestone message"},
			}
		case "gift_sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Gifter username"},
				{Var: "{count}", Desc: "Number of memberships gifted"},
			}
		case "gift_redemption":
			return []TemplateVar{
				{Var: "{user}", Desc: "Recipient username"},
				{Var: "{recipient}", Desc: "Gifter username"},
			}
		case "raid":
			return []TemplateVar{
				{Var: "{user}", Desc: "Redirecting channel username"},
			}
		case "charity_donation":
			return []TemplateVar{
				{Var: "{user}", Desc: "Donor username"},
				{Var: "{amount}", Desc: "Donation amount"},
				{Var: "{currency}", Desc: "Currency code"},
				{Var: "{message}", Desc: "Donor message"},
			}
		}

	case "tiktok":
		switch eventKey {
		case "gift":
			return []TemplateVar{
				{Var: "{user}", Desc: "Sender username"},
				{Var: "{count}", Desc: "Number of gifts sent"},
				{Var: "{gift}", Desc: "Gift name"},
				{Var: "{amount}", Desc: "Diamond value ({diamonds})"},
				{Var: "{message}", Desc: "Message (if any)"},
			}
		case "sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Super Fan username"},
			}
		case "resub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Super Fan username"},
				{Var: "{months}", Desc: "Months subscribed"},
			}
		case "gift_sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Gifter username"},
				{Var: "{count}", Desc: "Number of Super Fans gifted"},
			}
		case "follow":
			return []TemplateVar{
				{Var: "{user}", Desc: "Follower username"},
			}
		case "share":
			return []TemplateVar{
				{Var: "{user}", Desc: "User who shared the stream"},
			}
		}

	case "kick":
		switch eventKey {
		case "sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Subscriber username"},
			}
		case "resub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Subscriber username"},
				{Var: "{months}", Desc: "Months subscribed"},
			}
		case "gift_sub":
			return []TemplateVar{
				{Var: "{user}", Desc: "Gifter username"},
				{Var: "{count}", Desc: "Number of subscriptions gifted"},
				{Var: "{recipient}", Desc: "Recipient username(s)"},
			}
		case "gift":
			return []TemplateVar{
				{Var: "{user}", Desc: "Sender username"},
				{Var: "{count}", Desc: "Number of Kicks / gifts sent"},
				{Var: "{reward}", Desc: "Gift name ({gift})"},
				{Var: "{message}", Desc: "Sender message"},
			}
		case "redemption":
			return []TemplateVar{
				{Var: "{user}", Desc: "Redeemer username"},
				{Var: "{reward}", Desc: "Channel reward title"},
				{Var: "{amount}", Desc: "Point cost"},
				{Var: "{message}", Desc: "User input / message"},
			}
		case "raid":
			return []TemplateVar{
				{Var: "{user}", Desc: "Host / raid channel username"},
				{Var: "{count}", Desc: "Viewer count ({viewers})"},
			}
		case "follow":
			return []TemplateVar{
				{Var: "{user}", Desc: "Follower username"},
			}
		}
	}

	return []TemplateVar{
		{Var: "{user}", Desc: "Chatter / actor username"},
		{Var: "{message}", Desc: "Chat or event message"},
	}
}

// BotTemplateVars returns the list of supported %token% template placeholders for Bot Automation actions and conditions.
func BotTemplateVars() []TemplateVar {
	return []TemplateVar{
		{Var: "%obs.scene%", Desc: "Current active OBS program scene"},
		{Var: "%obs.previousScene%", Desc: "Previously active OBS program scene"},
		{Var: "%obs.previewScene%", Desc: "Current OBS Studio Mode preview scene"},
		{Var: "%obs.connected%", Desc: "Whether OBS WebSocket is connected (true / false)"},
		{Var: "%obs.streaming%", Desc: "Whether OBS Studio is currently streaming (true / false)"},
		{Var: "%obs.recording%", Desc: "Whether OBS Studio is currently recording (true / false)"},
		{Var: "%obs.muted(Mic/Aux)%", Desc: "Whether the named OBS audio input is muted (true / false)"},
		{Var: "%obsResponse%", Desc: "JSON response from the last Custom OBS Request"},
		{Var: "%cc.paused%", Desc: "Whether Voice Subtitles (CC) are currently paused (true / false)"},
		{Var: "%overlay.visible(tts)%", Desc: "Whether a Unified Overlay object (tts, chat, subtitles, or plugin key) is visible (true / false)"},
		{Var: "%overlayObjectVisible%", Desc: "Resulting visibility (true / false) from the last Unified Overlay Object step"},
		{Var: "%inputName%", Desc: "OBS audio input name (from InputMuteStateChanged trigger)"},
		{Var: "%inputMuted%", Desc: "OBS audio input muted state (true / false)"},
		{Var: "%muteState%", Desc: "OBS mute transition state (muted / unmuted)"},
		{Var: "%user%", Desc: "Triggering username"},
		{Var: "%displayName%", Desc: "Triggering user's display name"},
		{Var: "%userId%", Desc: "Triggering user's platform ID"},
		{Var: "%user.streamTitle%", Desc: "Triggering user's current or last stream title (lazy Twitch lookup)"},
		{Var: "%user.category%", Desc: "Triggering user's current or last stream category (lazy Twitch lookup)"},
		{Var: "%platform%", Desc: "Triggering platform (twitch, youtube, kick, tiktok)"},
		{Var: "%channel%", Desc: "Channel name or ID"},
		{Var: "%message%", Desc: "Full chat message text"},
		{Var: "%rawInput%", Desc: "Arguments after the !command or voice phrase"},
		{Var: "%arg0%", Desc: "First space-separated argument word (%arg1%, %arg2%...)"},
		{Var: "%targetUser%", Desc: "First command argument (@ stripped), event recipient, or raiding streamer"},
		{Var: "%targetUser.streamTitle%", Desc: "Target user's current or last stream title (lazy Twitch lookup)"},
		{Var: "%targetUser.category%", Desc: "Target user's current or last stream category (lazy Twitch lookup)"},
		{Var: "%command%", Desc: "Matched !command trigger"},
		{Var: "%transcript%", Desc: "Matched Whisper voice transcript"},
		{Var: "%voicePhrase%", Desc: "Configured Whisper voice command phrase"},
		{Var: "%amount%", Desc: "Numeric event amount (bits, gift, donation, raid)"},
		{Var: "%currency%", Desc: "Event currency or unit (bits, points, USD, Diamonds, Jewels, kicks, likes)"},
		{Var: "%item%", Desc: "Gift name, Super Sticker label, or Bits Power-Up name"},
		{Var: "%count%", Desc: "Item, viewer, sub gift, streak, or like count"},
		{Var: "%unitAmount%", Desc: "Per-unit value (or total stream likes for TikTok Likes)"},
		{Var: "%reward%", Desc: "Channel point reward or gift name"},
		{Var: "%rewardId%", Desc: "Channel point reward ID (or automatic reward type)"},
		{Var: "%redemptionId%", Desc: "Channel point redemption ID (for Fulfill / Refund step)"},
		{Var: "%months%", Desc: "Cumulative subscription months"},
		{Var: "%subTier%", Desc: "Subscription tier or membership level"},
		{Var: "%kind%", Desc: "Normalized event kind (follow, cheer, redemption, gift, etc.)"},
		{Var: "%timerName%", Desc: "Name of the timer that fired"},
		{Var: "%chatLines%", Desc: "Session chat line counter"},
		{Var: "%global.<key>%", Desc: "Global variable lookup (persists across restarts)"},
		{Var: "%session.<key>%", Desc: "Session variable lookup (resets on stream session start)"},
		{Var: "%action.<key>%", Desc: "Per-action variable lookup (current run of this action)"},
		{Var: "%user.<key>%", Desc: "Per-user variable lookup (replace <key> with variable name)"},
		{Var: "%global.<list>.count%", Desc: "List item count (also .join, [0], .random on global/session/action/user lists)"},
		{Var: "%loopIndex%", Desc: "Current 0-based iteration index inside a For Each / Repeat loop"},
		{Var: "%loopIteration%", Desc: "Current 1-based iteration number inside a For Each / Repeat loop"},
		{Var: "%loopCount%", Desc: "Total item/run count inside a For Each / Repeat loop"},
		{Var: "%httpStatus%", Desc: "Status code from the last HTTP Request step"},
		{Var: "%httpResponse%", Desc: "Response body from the last HTTP Request step"},
		{Var: "%lookupExists%", Desc: "Whether Lookup User found the account (true / false)"},
		{Var: "%lookupUser%", Desc: "Canonical username resolved by Lookup User"},
		{Var: "%lookupDisplayName%", Desc: "Display name resolved by Lookup User"},
		{Var: "%lookupUserId%", Desc: "Platform user ID resolved by Lookup User"},
		{Var: "%clipUrl%", Desc: "URL returned by the last Create Twitch Clip platform action"},
		{Var: "%random(1,100)%", Desc: "Random integer between min and max inclusive"},
		{Var: "%pick(a,b,c)%", Desc: "Randomly pick one comma-separated option"},
	}
}

func effectiveDeclaredVarKind(dv config.BotVariableDef, store *bot.Store) (kind, liveVal string) {
	kind = strings.ToLower(strings.TrimSpace(dv.Kind))
	if kind == "" {
		kind = "string"
	}
	liveVal = dv.DefaultValue
	name := strings.TrimSpace(dv.Name)
	if store != nil && name != "" && !strings.EqualFold(dv.Scope, "action") {
		isSession := strings.EqualFold(dv.Scope, "session")
		if ve, ok := store.GetGlobalVar(name, isSession); ok {
			liveVal = ve.Value
			if strings.EqualFold(ve.Kind, "list") {
				kind = "list"
			}
		}
	}
	if kind == "string" && (config.IsJSONStringArray(dv.DefaultValue) || config.IsJSONStringArray(liveVal)) {
		kind = "list"
	}
	return kind, liveVal
}

func compactSamplePreview(raw, fallback string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return fallback
	}
	runes := []rune(clean)
	if len(runes) > 28 {
		return string(runes[:27]) + "…"
	}
	return clean
}

func listSamplePreview(items []string) string {
	if len(items) == 0 {
		return "Alice, Bob"
	}
	return compactSamplePreview(strings.Join(items, ", "), "Alice, Bob")
}

// BotTemplateVarsWithDeclared returns declared Global, Session, and Per-Action variables,
// followed by undeclared runtime Global/Session store variables and standard bot tokens.
// List variables expand into their readable accessors (.join, .count, .random) instead of raw JSON array strings.
func BotTemplateVarsWithDeclared(botCfg config.BotAutomationConfig, action *config.BotActionDef, store *bot.Store) []TemplateVar {
	var out []TemplateVar
	appendDeclared := func(scopeLabel, prefix, name, kind, val, defVal string, declared, isPerAction bool) {
		if kind == "list" {
			items := config.ParseBotList(val)
			firstItem := "Alice"
			if len(items) > 0 {
				firstItem = compactSamplePreview(items[0], "Alice")
			}
			out = append(out,
				TemplateVar{
					Var:    fmt.Sprintf("%s%s.join%%", prefix, name),
					Desc:   fmt.Sprintf("%s list joined as text • %d item(s)", scopeLabel, len(items)),
					Sample: listSamplePreview(items),
				},
				TemplateVar{
					Var:    fmt.Sprintf("%s%s.count%%", prefix, name),
					Desc:   fmt.Sprintf("%s list item count • %d item(s)", scopeLabel, len(items)),
					Sample: strconv.Itoa(len(items)),
				},
				TemplateVar{
					Var:    fmt.Sprintf("%s%s.random%%", prefix, name),
					Desc:   fmt.Sprintf("Random item from %s list • %d item(s)", scopeLabel, len(items)),
					Sample: firstItem,
				},
			)
			return
		}
		var desc string
		switch {
		case isPerAction:
			desc = fmt.Sprintf("%s (%s) • default=%q", scopeLabel, kind, defVal)
		case declared:
			desc = fmt.Sprintf("%s (%s) • current=%q (default=%q)", scopeLabel, kind, val, defVal)
		default:
			desc = fmt.Sprintf("%s (%s) • current=%q", scopeLabel, kind, val)
		}
		out = append(out, TemplateVar{
			Var:    fmt.Sprintf("%s%s%%", prefix, name),
			Desc:   desc,
			Sample: compactSamplePreview(val, ""),
		})
	}

	seenGlobal := make(map[string]struct{})
	seenSession := make(map[string]struct{})
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		kind, val := effectiveDeclaredVarKind(dv, store)
		if strings.EqualFold(dv.Scope, "session") {
			seenSession[strings.ToLower(name)] = struct{}{}
			appendDeclared("Session", "%session.", name, kind, val, dv.DefaultValue, true, false)
		} else {
			seenGlobal[strings.ToLower(name)] = struct{}{}
			appendDeclared("Global", "%global.", name, kind, val, dv.DefaultValue, true, false)
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			avCopy := av
			avCopy.Scope = "action"
			kind, val := effectiveDeclaredVarKind(avCopy, nil)
			appendDeclared("Per-Action", "%action.", name, kind, val, av.DefaultValue, true, true)
		}
	}
	if store != nil {
		runtimeKind := func(rawKind, rawVal string) string {
			if config.IsJSONStringArray(rawVal) {
				return "list"
			}
			if k := strings.ToLower(strings.TrimSpace(rawKind)); k != "" {
				return k
			}
			return "string"
		}
		for _, ve := range store.ListGlobalVars(false) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, dup := seenGlobal[strings.ToLower(name)]; dup {
				continue
			}
			appendDeclared("Global", "%global.", name, runtimeKind(ve.Kind, ve.Value), ve.Value, "", false, false)
		}
		for _, ve := range store.ListGlobalVars(true) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, dup := seenSession[strings.ToLower(name)]; dup {
				continue
			}
			appendDeclared("Session", "%session.", name, runtimeKind(ve.Kind, ve.Value), ve.Value, "", false, false)
		}
	}
	return append(out, BotTemplateVars()...)
}

// PluginTriggerTemplateVars collects deduplicated %token% variables documented by running plugins' TriggerDescriptors.
func PluginTriggerTemplateVars(plugins []pluginhost.PluginStatus) []TemplateVar {
	var out []TemplateVar
	seen := make(map[string]struct{})
	for _, p := range plugins {
		pName := strings.TrimSpace(p.Name)
		if pName == "" {
			pName = p.UUID
		}
		for _, td := range p.Triggers {
			trigLabel := strings.TrimSpace(td.GetName())
			if trigLabel == "" {
				trigLabel = strings.TrimSpace(td.GetId())
			}
			for _, arg := range td.GetArgs() {
				key := strings.TrimSpace(arg.GetKey())
				if key == "" {
					continue
				}
				norm := strings.ToLower(key)
				if _, exists := seen[norm]; exists {
					continue
				}
				seen[norm] = struct{}{}
				desc := strings.TrimSpace(arg.GetDescription())
				if desc == "" {
					desc = "Plugin trigger argument"
				}
				if pName != "" && trigLabel != "" {
					desc = fmt.Sprintf("%s (%s — %s)", desc, pName, trigLabel)
				} else if pName != "" {
					desc = fmt.Sprintf("%s (%s)", desc, pName)
				}
				out = append(out, TemplateVar{
					Var:      "%" + key + "%",
					Desc:     desc,
					Sample:   arg.GetSample(),
					Category: "Plugin Triggers",
				})
			}
		}
	}
	return out
}

// BotListTemplateVars returns declared and runtime List / Array variables plus list-capable runtime tokens
// (for For Each List Source and If/Else list membership checks).
func BotListTemplateVars(botCfg config.BotAutomationConfig, action *config.BotActionDef, store *bot.Store) []TemplateVar {
	var out []TemplateVar
	seenGlobal := make(map[string]struct{})
	seenSession := make(map[string]struct{})

	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		isSession := strings.EqualFold(dv.Scope, "session")
		if isSession {
			seenSession[strings.ToLower(name)] = struct{}{}
		} else {
			seenGlobal[strings.ToLower(name)] = struct{}{}
		}
		kind, val := effectiveDeclaredVarKind(dv, store)
		if kind != "list" {
			continue
		}
		items := config.ParseBotList(val)
		if isSession {
			out = append(out, TemplateVar{
				Var:    fmt.Sprintf("%%session.%s%%", name),
				Desc:   fmt.Sprintf("Session (list) • %d item(s)", len(items)),
				Sample: listSamplePreview(items),
			})
		} else {
			out = append(out, TemplateVar{
				Var:    fmt.Sprintf("%%global.%s%%", name),
				Desc:   fmt.Sprintf("Global (list) • %d item(s)", len(items)),
				Sample: listSamplePreview(items),
			})
		}
	}
	if store != nil {
		for _, ve := range store.ListGlobalVars(false) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenGlobal[strings.ToLower(name)]; ok {
				continue
			}
			if !strings.EqualFold(ve.Kind, "list") && !config.IsJSONStringArray(ve.Value) {
				continue
			}
			items := config.ParseBotList(ve.Value)
			out = append(out, TemplateVar{
				Var:    fmt.Sprintf("%%global.%s%%", name),
				Desc:   fmt.Sprintf("Global (list) • %d item(s)", len(items)),
				Sample: listSamplePreview(items),
			})
		}
		for _, ve := range store.ListGlobalVars(true) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenSession[strings.ToLower(name)]; ok {
				continue
			}
			if !strings.EqualFold(ve.Kind, "list") && !config.IsJSONStringArray(ve.Value) {
				continue
			}
			items := config.ParseBotList(ve.Value)
			out = append(out, TemplateVar{
				Var:    fmt.Sprintf("%%session.%s%%", name),
				Desc:   fmt.Sprintf("Session (list) • %d item(s)", len(items)),
				Sample: listSamplePreview(items),
			})
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			avCopy := av
			avCopy.Scope = "action"
			kind, val := effectiveDeclaredVarKind(avCopy, nil)
			if kind != "list" {
				continue
			}
			items := config.ParseBotList(val)
			out = append(out, TemplateVar{
				Var:    fmt.Sprintf("%%action.%s%%", name),
				Desc:   fmt.Sprintf("Per-Action (list) • %d default item(s)", len(items)),
				Sample: listSamplePreview(items),
			})
		}
	}
	return append(out,
		TemplateVar{Var: "%rawInput%", Desc: "Comma-separated arguments typed after a !command"},
		TemplateVar{Var: "%httpResponse%", Desc: "JSON array or comma/newline-separated HTTP response body"},
	)
}

// BotNumericTemplateVars returns declared/runtime numeric (Int / Float) variables, .count tokens for lists,
// and numeric built-in runtime tokens (for numeric If/Else comparisons).
func BotNumericTemplateVars(botCfg config.BotAutomationConfig, action *config.BotActionDef, store *bot.Store) []TemplateVar {
	var out []TemplateVar
	seenGlobal := make(map[string]struct{})
	seenSession := make(map[string]struct{})

	addDeclared := func(scopeLabel, tokenPrefix, name, kind, val, defVal string) {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "int", "float":
			out = append(out, TemplateVar{
				Var:    fmt.Sprintf("%s%s%%", tokenPrefix, name),
				Desc:   fmt.Sprintf("%s (%s) • current=%q (default=%q)", scopeLabel, kind, val, defVal),
				Sample: compactSamplePreview(val, ""),
			})
		case "list":
			count := len(config.ParseBotList(val))
			out = append(out, TemplateVar{
				Var:    fmt.Sprintf("%s%s.count%%", tokenPrefix, name),
				Desc:   fmt.Sprintf("%s list item count (%d item(s))", scopeLabel, count),
				Sample: strconv.Itoa(count),
			})
		}
	}
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		kind, val := effectiveDeclaredVarKind(dv, store)
		if strings.EqualFold(dv.Scope, "session") {
			seenSession[strings.ToLower(name)] = struct{}{}
			addDeclared("Session", "%session.", name, kind, val, dv.DefaultValue)
		} else {
			seenGlobal[strings.ToLower(name)] = struct{}{}
			addDeclared("Global", "%global.", name, kind, val, dv.DefaultValue)
		}
	}
	if store != nil {
		for _, ve := range store.ListGlobalVars(false) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenGlobal[strings.ToLower(name)]; ok {
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(ve.Kind))
			if kind == "" && config.IsJSONStringArray(ve.Value) {
				kind = "list"
			}
			addDeclared("Global", "%global.", name, kind, ve.Value, "")
		}
		for _, ve := range store.ListGlobalVars(true) {
			name := strings.TrimSpace(ve.Key)
			if name == "" {
				continue
			}
			if _, ok := seenSession[strings.ToLower(name)]; ok {
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(ve.Kind))
			if kind == "" && config.IsJSONStringArray(ve.Value) {
				kind = "list"
			}
			addDeclared("Session", "%session.", name, kind, ve.Value, "")
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			avCopy := av
			avCopy.Scope = "action"
			kind, val := effectiveDeclaredVarKind(avCopy, nil)
			addDeclared("Per-Action", "%action.", name, kind, val, av.DefaultValue)
		}
	}
	return append(out,
		TemplateVar{Var: "%amount%", Desc: "Numeric event amount (bits, gift, donation, raid)"},
		TemplateVar{Var: "%count%", Desc: "Item, viewer, sub gift, streak, or like count"},
		TemplateVar{Var: "%unitAmount%", Desc: "Per-unit value (or total stream likes for TikTok Likes)"},
		TemplateVar{Var: "%months%", Desc: "Cumulative subscription months"},
		TemplateVar{Var: "%chatLines%", Desc: "Session chat line counter"},
		TemplateVar{Var: "%loopIndex%", Desc: "Current 0-based iteration index inside a For Each / Repeat loop"},
		TemplateVar{Var: "%loopIteration%", Desc: "Current 1-based iteration number inside a For Each / Repeat loop"},
		TemplateVar{Var: "%loopCount%", Desc: "Total item/run count inside a For Each / Repeat loop"},
		TemplateVar{Var: "%httpStatus%", Desc: "Status code from the last HTTP Request step"},
		TemplateVar{Var: "%random(1,100)%", Desc: "Random integer between min and max inclusive"},
	)
}

func withBotVarHelpVars(win fyne.Window, fieldTitle string, entry *widget.Entry, vars []TemplateVar, onStatus func(string)) fyne.CanvasObject {
	if entry == nil {
		return widget.NewLabel("")
	}
	if len(vars) == 0 {
		vars = BotTemplateVars()
	}
	marker := newTemplateHelpMarker(win, "bot_vars", fieldTitle, vars, onStatus, entry)
	return container.NewBorder(nil, nil, nil, container.NewCenter(marker), entry)
}

func withBotVarHelpSelectVars(win fyne.Window, fieldTitle string, se *widget.SelectEntry, vars []TemplateVar, onStatus func(string)) fyne.CanvasObject {
	if se == nil {
		return widget.NewLabel("")
	}
	if len(vars) == 0 {
		vars = BotTemplateVars()
	}
	marker := newTemplateHelpMarker(win, "bot_vars", fieldTitle, vars, onStatus, &se.Entry)
	return container.NewBorder(nil, nil, nil, container.NewCenter(marker), se)
}

func withBotVarHelpScrollPassVars(win fyne.Window, fieldTitle string, ent *ScrollPassEntry, vars []TemplateVar, onStatus func(string)) fyne.CanvasObject {
	if ent == nil {
		return widget.NewLabel("")
	}
	if len(vars) == 0 {
		vars = BotTemplateVars()
	}
	marker := newTemplateHelpMarker(win, "bot_vars", fieldTitle, vars, onStatus, &ent.Entry)
	return container.NewBorder(nil, nil, nil, container.NewCenter(marker), ent)
}
