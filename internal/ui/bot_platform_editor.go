package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// botPlatformActionEditor builds and manages the dynamic Platform Action sub-action form (starting with Twitch).
type botPlatformActionEditor struct {
	win      fyne.Window
	botVars  []TemplateVar
	onStatus func(string)

	platformSelect *widget.Select
	opSelect       *widget.Select
	targetEntry    *widget.Entry
	sendAsSelect   *widget.Select
	saveVarEntry   *widget.Entry
	markerEntry    *widget.Entry
	titleEntry     *widget.Entry
	categoryEntry  *widget.Entry
	tagsEntry      *widget.Entry
	hintLbl        *widget.Label

	fieldsBox *fyne.Container
	root      *fyne.Container
}

func newBotPlatformActionEditor(win fyne.Window, cur config.BotSubActionDef, botVars []TemplateVar, onStatus func(string)) *botPlatformActionEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	ed := &botPlatformActionEditor{
		win:      win,
		botVars:  botVars,
		onStatus: onStatus,
	}
	ed.initWidgets(cur)
	ed.rebuildFields()
	return ed
}

// CanvasObject returns the platform action editor UI container.
func (e *botPlatformActionEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botPlatformActionEditor) initWidgets(cur config.BotSubActionDef) {
	e.platformSelect = widget.NewSelect(botOptionLabels(botPlatformActionPlatformOptions), nil)
	platKey := strings.ToLower(strings.TrimSpace(cur.Platform))
	if platKey == "" {
		platKey = "twitch"
	}
	e.platformSelect.SetSelected(botOptionLabel(botPlatformActionPlatformOptions, platKey))

	e.opSelect = widget.NewSelect(botOptionLabels(botTwitchActionOpOptions), nil)
	opKey := strings.ToLower(strings.TrimSpace(cur.Operation))
	if opKey == "" {
		opKey = "shoutout"
	}
	e.opSelect.SetSelected(botOptionLabel(botTwitchActionOpOptions, opKey))

	e.targetEntry = widget.NewEntry()
	e.targetEntry.SetPlaceHolder("blank = %targetUser% or %arg0% (@ stripped)")
	e.targetEntry.SetText(cur.Target)

	e.sendAsSelect = widget.NewSelect([]string{"Auto (Bot if connected)", "Bot Account", "Broadcaster Account"}, nil)
	switch strings.ToLower(strings.TrimSpace(cur.SendAs)) {
	case "bot":
		e.sendAsSelect.SetSelected("Bot Account")
	case "broadcaster", "main", "primary":
		e.sendAsSelect.SetSelected("Broadcaster Account")
	default:
		e.sendAsSelect.SetSelected("Auto (Bot if connected)")
	}

	e.saveVarEntry = widget.NewEntry()
	e.saveVarEntry.SetPlaceHolder("optional (also sets %clipUrl%)")
	e.saveVarEntry.SetText(cur.SaveVar)

	e.markerEntry = widget.NewEntry()
	e.markerEntry.SetPlaceHolder("Optional marker description (max 140 chars)")
	if strings.EqualFold(cur.Operation, "stream_marker") {
		e.markerEntry.SetText(cur.Text)
	}

	e.titleEntry = widget.NewEntry()
	e.titleEntry.SetPlaceHolder("New stream title (leave blank to keep current)")
	if strings.EqualFold(cur.Operation, "update_channel_info") {
		e.titleEntry.SetText(cur.Text)
	}

	e.categoryEntry = widget.NewEntry()
	e.categoryEntry.SetPlaceHolder("Game / Category name or numeric ID")
	e.categoryEntry.SetText(cur.ChannelCategory)

	e.tagsEntry = widget.NewEntry()
	e.tagsEntry.SetPlaceHolder("Comma-separated tags (e.g. English, Cozy, Painting)")
	e.tagsEntry.SetText(strings.Join(cur.ChannelTags, ", "))

	e.hintLbl = widget.NewLabel("")
	e.hintLbl.TextStyle = fyne.TextStyle{Italic: true}
	e.hintLbl.Wrapping = fyne.TextWrapWord

	e.fieldsBox = container.NewVBox()
	e.root = container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Platform", e.platformSelect),
			widget.NewFormItem("Operation", e.opSelect),
		),
		e.fieldsBox,
	)

	e.platformSelect.OnChanged = func(_ string) {
		e.rebuildFields()
	}
	e.opSelect.OnChanged = func(_ string) {
		e.rebuildFields()
	}
}

func (e *botPlatformActionEditor) rebuildFields() {
	opKey := botOptionKey(botTwitchActionOpOptions, e.opSelect.Selected)
	var items []*widget.FormItem

	switch opKey {
	case "create_clip":
		e.hintLbl.SetText("Creates a Twitch clip of the live broadcast and saves the edit URL to %clipUrl% (plus Save Clip URL Var if set). Stops the action if clip creation fails.")
		items = []*widget.FormItem{
			widget.NewFormItem("Save Clip URL Var", e.saveVarEntry),
			widget.NewFormItem("", e.hintLbl),
		}
	case "stream_marker":
		e.hintLbl.SetText("Adds a marker at the current Twitch broadcast timestamp (requires live stream and description ≤ 140 chars). Stops the action on error.")
		items = []*widget.FormItem{
			widget.NewFormItem("Description", withBotVarHelpVars(e.win, "Marker Description", e.markerEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("", e.hintLbl),
		}
	case "update_channel_info":
		e.hintLbl.SetText("Updates Twitch stream title, category/game (validated via Helix), and tags. Stops the action if validation or update fails.")
		items = []*widget.FormItem{
			widget.NewFormItem("Stream Title", withBotVarHelpVars(e.win, "Stream Title", e.titleEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("Category / Game", withBotVarHelpVars(e.win, "Category / Game", e.categoryEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("Tags", e.tagsEntry),
			widget.NewFormItem("", e.hintLbl),
		}
	case "lookup_user":
		e.hintLbl.SetText("Checks whether the Twitch user exists via Helix GET /users (with in-memory TTL cache). Sets %lookupExists% (true/false), %lookupUser%, %lookupDisplayName%, and %lookupUserId%. Does not stop the action if missing — use If / Else on %lookupExists%.")
		items = []*widget.FormItem{
			widget.NewFormItem("Target User", withBotVarHelpVars(e.win, "Lookup Target User", e.targetEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("", e.hintLbl),
		}
	default: // "shoutout"
		e.hintLbl.SetText("Validates that the Twitch user exists before sending a native /shoutout. Stops the action immediately (skipping later steps) if validation or /shoutout fails.")
		items = []*widget.FormItem{
			widget.NewFormItem("Target User", withBotVarHelpVars(e.win, "Shoutout Target User", e.targetEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("Send As (Twitch)", e.sendAsSelect),
			widget.NewFormItem("", e.hintLbl),
		}
	}

	e.fieldsBox.Objects = []fyne.CanvasObject{widget.NewForm(items...)}
	e.fieldsBox.Refresh()
}

// ApplyTo writes the Platform Action configuration onto dst.
func (e *botPlatformActionEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.Platform = botOptionKey(botPlatformActionPlatformOptions, e.platformSelect.Selected)
	dst.Operation = botOptionKey(botTwitchActionOpOptions, e.opSelect.Selected)
	dst.Target = ""
	dst.SendAs = ""
	dst.SaveVar = ""
	dst.Text = ""
	dst.ChannelCategory = ""
	dst.ChannelTags = nil

	switch dst.Operation {
	case "create_clip":
		dst.SaveVar = strings.TrimSpace(e.saveVarEntry.Text)
	case "stream_marker":
		dst.Text = strings.TrimSpace(e.markerEntry.Text)
	case "update_channel_info":
		dst.Text = strings.TrimSpace(e.titleEntry.Text)
		dst.ChannelCategory = strings.TrimSpace(e.categoryEntry.Text)
		dst.ChannelTags = splitCommaTrim(e.tagsEntry.Text)
	case "lookup_user":
		dst.Target = strings.TrimSpace(e.targetEntry.Text)
	default: // "shoutout"
		dst.Target = strings.TrimSpace(e.targetEntry.Text)
		switch e.sendAsSelect.Selected {
		case "Bot Account":
			dst.SendAs = "bot"
		case "Broadcaster Account":
			dst.SendAs = "broadcaster"
		default:
			dst.SendAs = ""
		}
	}
}
