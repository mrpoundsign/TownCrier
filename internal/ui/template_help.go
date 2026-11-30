package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

var resHelpQuestion = fyne.NewStaticResource("help_question.svg", []byte(
	`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="20" height="20">`+
		`<circle cx="8" cy="8" r="7.2" fill="#1E293B" stroke="#38BDF8" stroke-width="1.3"/>`+
		`<path d="M5.255 5.786a.237.237 0 0 0 .241.247h.825c.138 0 .248-.113.266-.25.09-.656.54-1.134 1.342-1.134.686 0 1.314.343 1.314 1.168 0 .635-.374.927-.965 1.371-.673.489-1.206 1.06-1.168 1.987l.003.217a.25.25 0 0 0 .25.246h.811a.25.25 0 0 0 .25-.25v-.105c0-.718.273-.927 1.01-1.486.609-.463 1.244-.977 1.244-2.056 0-1.511-1.276-2.241-2.673-2.241-1.267 0-2.655.59-2.75 2.286zm1.557 5.763c0 .533.425.927 1.01.927.609 0 1.028-.394 1.028-.927 0-.552-.42-.94-1.029-.94-.584 0-1.009.388-1.009.94z" fill="#38BDF8"/>`+
		`</svg>`))

// TemplateVar defines a single template placeholder and its human-readable explanation.
type TemplateVar struct {
	Var  string
	Desc string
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
	m.iconImg = canvas.NewImageFromResource(resHelpQuestion)
	m.iconImg.FillMode = canvas.ImageFillContain
	m.iconImg.SetMinSize(m.minSize)
	m.ExtendBaseWidget(m)
	return m
}

func (m *templateHelpMarker) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(m.iconImg)
}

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
	clean := strings.Trim(strings.TrimSpace(strings.ToLower(v)), "{}")
	switch clean {
	case "user", "sender":
		return "PixelKnight"
	case "recipient":
		return "MiraK"
	case "months":
		return "6"
	case "tier":
		return "Tier 1"
	case "amount":
		return "500 Bits"
	case "currency":
		return "USD"
	case "viewers", "count":
		return "42"
	case "reward":
		return "Hydrate Check"
	case "item":
		return "Galaxy Rose"
	case "gift", "gift_count":
		return "5"
	case "message", "text":
		return "Thanks for the hype!"
	case "level":
		return "Level 2"
	default:
		return "Sample"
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
	if currentTpl == "" {
		currentTpl = defaultSampleTemplate(m.vars)
	}

	templatePreviewVal := widget.NewLabelWithStyle(currentTpl, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
	templatePreviewVal.Wrapping = fyne.TextWrapWord
	spokenPreviewVal := widget.NewLabelWithStyle(renderSampleTemplate(currentTpl, m.vars), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	spokenPreviewVal.Wrapping = fyne.TextWrapWord

	varRows := container.NewVBox()

	for _, v := range m.vars {
		variable := v.Var
		sampleVal := templateVarSampleValue(variable)

		btn := widget.NewButtonWithIcon(variable, theme.ContentAddIcon(), func() {
			if m.target != nil {
				insertVariable(m.target, variable)
				currentTpl = m.target.Text
			} else {
				currentTpl = strings.TrimSpace(currentTpl + " " + variable)
			}
			templatePreviewVal.SetText(currentTpl)
			spokenPreviewVal.SetText(renderSampleTemplate(currentTpl, m.vars))
			if a := fyne.CurrentApp(); a != nil && a.Clipboard() != nil {
				a.Clipboard().SetContent(variable)
			}
			if m.onStatus != nil {
				m.onStatus("✓ Copied " + variable + " to clipboard")
			}
			if m.target != nil {
				statusLabel.Text = "✓ Inserted " + variable + " (copied to clipboard)"
			} else {
				statusLabel.Text = "✓ Copied " + variable + " to clipboard"
			}
			statusLabel.Show()
			statusLabel.Refresh()
		})
		btn.Importance = widget.MediumImportance

		descLabel := widget.NewLabel(v.Desc)
		descLabel.Wrapping = fyne.TextWrapWord
		samplePill := NewBadgePill("e.g. "+sampleVal, badgeSlate)
		chipSlot := container.New(&fixedWidthLayout{width: 136}, container.NewHBox(container.NewThemeOverride(btn, &skyButtonTheme{})))
		row := NewRowCard(container.NewBorder(
			nil, nil,
			newPaddingBox(0, 0, 12, 0, chipSlot),
			newPaddingBox(10, 0, 0, 0, container.NewCenter(samplePill)),
			descLabel,
		))
		varRows.Add(row)
	}

	previewCard := NewSubgroupBox(container.NewVBox(
		NewSubsectionHeader("Sample Rendered Output"),
		NewFormRow(82, "Template:", templatePreviewVal),
		NewFormRow(82, "Spoken As:", spokenPreviewVal),
	))

	var dlg dialog.Dialog
	closeBtn := widget.NewButtonWithIcon("Close", theme.CancelIcon(), func() {
		if dlg != nil {
			dlg.Hide()
		}
	})
	closeBtn.Importance = widget.MediumImportance

	footerSep := canvas.NewRectangle(colorCardHeaderSep)
	footerSep.SetMinSize(fyne.NewSize(1, 1))
	footerBar := newPaddingBox(0, 6, 0, 0, container.NewBorder(nil, nil, container.NewCenter(statusLabel), closeBtn))

	headerBox := newPaddingBox(0, 0, 0, 6, container.NewThemeOverride(headerLabel, &subtleTextTheme{}))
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
		{Var: "%obsResponse%", Desc: "JSON response from the last Custom OBS Request"},
		{Var: "%cc.paused%", Desc: "Whether Voice Subtitles (CC) are currently paused (true / false)"},
		{Var: "%inputName%", Desc: "OBS audio input name (from InputMuteStateChanged trigger)"},
		{Var: "%inputMuted%", Desc: "OBS audio input muted state (true / false)"},
		{Var: "%muteState%", Desc: "OBS mute transition state (muted / unmuted)"},
		{Var: "%user%", Desc: "Triggering username"},
		{Var: "%displayName%", Desc: "Triggering user's display name"},
		{Var: "%userId%", Desc: "Triggering user's platform ID"},
		{Var: "%platform%", Desc: "Triggering platform (twitch, youtube, kick, tiktok)"},
		{Var: "%channel%", Desc: "Channel name or ID"},
		{Var: "%message%", Desc: "Full chat message text"},
		{Var: "%rawInput%", Desc: "Arguments after the !command or voice phrase"},
		{Var: "%arg0%", Desc: "First space-separated argument word (%arg1%, %arg2%...)"},
		{Var: "%targetUser%", Desc: "First command argument with leading @ stripped, or event recipient"},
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
		{Var: "%loopIndex%", Desc: "Current 0-based iteration index inside a For Each loop"},
		{Var: "%loopCount%", Desc: "Total item count inside a For Each loop"},
		{Var: "%httpStatus%", Desc: "Status code from the last HTTP Request step"},
		{Var: "%httpResponse%", Desc: "Response body from the last HTTP Request step"},
		{Var: "%clipUrl%", Desc: "URL returned by the last Create Twitch Clip platform action"},
		{Var: "%random(1,100)%", Desc: "Random integer between min and max inclusive"},
		{Var: "%pick(a,b,c)%", Desc: "Randomly pick one comma-separated option"},
	}
}

// BotTemplateVarsWithDeclared returns declared Global, Session, and Per-Action variables followed by standard bot tokens.
func BotTemplateVarsWithDeclared(botCfg config.BotAutomationConfig, action *config.BotActionDef, store *bot.Store) []TemplateVar {
	var out []TemplateVar
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		if strings.EqualFold(dv.Scope, "session") {
			val := dv.DefaultValue
			if store != nil {
				if ve, ok := store.GetGlobalVar(name, true); ok {
					val = ve.Value
				}
			}
			desc := fmt.Sprintf("Session (%s) • current=%q (default=%q)", dv.Kind, val, dv.DefaultValue)
			if strings.EqualFold(dv.Kind, "list") {
				desc = fmt.Sprintf("Session (list) • %d item(s) • supports .count, .join, [0], .random", len(config.ParseBotList(val)))
			}
			out = append(out, TemplateVar{
				Var:  fmt.Sprintf("%%session.%s%%", name),
				Desc: desc,
			})
		} else {
			val := dv.DefaultValue
			if store != nil {
				if ve, ok := store.GetGlobalVar(name, false); ok {
					val = ve.Value
				}
			}
			desc := fmt.Sprintf("Global (%s) • current=%q (default=%q)", dv.Kind, val, dv.DefaultValue)
			if strings.EqualFold(dv.Kind, "list") {
				desc = fmt.Sprintf("Global (list) • %d item(s) • supports .count, .join, [0], .random", len(config.ParseBotList(val)))
			}
			out = append(out, TemplateVar{
				Var:  fmt.Sprintf("%%global.%s%%", name),
				Desc: desc,
			})
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			out = append(out, TemplateVar{
				Var:  fmt.Sprintf("%%action.%s%%", name),
				Desc: fmt.Sprintf("Per-Action (%s) • default=%q", av.Kind, av.DefaultValue),
			})
		}
	}
	return append(out, BotTemplateVars()...)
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
