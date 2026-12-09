package ui

import (
	"fmt"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// botPlatformActionEditor builds and manages the dynamic multi-platform Platform Action sub-action form
// across Twitch, YouTube, and Kick, including missing OAuth scope callouts.
type botPlatformActionEditor struct {
	win             fyne.Window
	botVars         []TemplateVar
	onStatus        func(string)
	missingScopesFn func(platform, operation string) []string

	platformSelect *widget.Select
	opSelect       *widget.Select
	opTrigger      *searchableSelectTrigger
	targetEntry    *widget.Entry
	rewardEntry    *widget.Entry
	rewardModeSel  *widget.Select
	chatModeSel    *widget.Select
	shieldModeSel  *widget.Select
	raidModeSel    *widget.Select
	commercialSel  *widget.Select
	durEntry       *widget.Entry
	sendAsSelect   *widget.Select
	saveVarEntry   *widget.Entry
	markerEntry    *widget.Entry
	announceEntry  *widget.Entry
	colorSelect    *widget.Select
	titleEntry     *widget.Entry
	descEntry      *widget.Entry
	categoryEntry  *widget.Entry
	tagsEntry      *widget.Entry
	hintLbl        *widget.Label

	updating  bool
	fieldsBox *fyne.Container
	root      *fyne.Container
}

func newBotPlatformActionEditor(
	win fyne.Window,
	cur config.BotSubActionDef,
	botVars []TemplateVar,
	onStatus func(string),
	missingScopesFn func(platform, operation string) []string,
) *botPlatformActionEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	ed := &botPlatformActionEditor{
		win:             win,
		botVars:         botVars,
		onStatus:        onStatus,
		missingScopesFn: missingScopesFn,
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
	if platKey != "youtube" && platKey != "kick" {
		platKey = "twitch"
	}
	e.platformSelect.SetSelected(botOptionLabel(botPlatformActionPlatformOptions, platKey))

	opOpts := botPlatformOpOptionsFor(platKey)
	e.opSelect = widget.NewSelect(botOptionLabels(opOpts), nil)
	opKey := strings.ToLower(strings.TrimSpace(cur.Operation))
	if opKey == "" {
		opKey = opOpts[0].Key
	}
	e.syncOpSelection(platKey, opKey)

	e.targetEntry = widget.NewEntry()
	e.targetEntry.SetPlaceHolder("blank = %targetUser% or %arg0% (@ stripped)")
	e.targetEntry.SetText(cur.Target)

	e.rewardEntry = widget.NewEntry()
	e.rewardEntry.SetPlaceHolder("Exact reward title or ID (supports %vars%)")
	if strings.TrimSpace(cur.RewardID) != "" {
		e.rewardEntry.SetText(cur.RewardID)
	} else if strings.EqualFold(cur.Operation, "toggle_reward") {
		e.rewardEntry.SetText(cur.Target)
	}

	e.rewardModeSel = widget.NewSelect(botOptionLabels(botRewardToggleModeOptions), nil)
	rewardMode := strings.ToLower(strings.TrimSpace(cur.Mode))
	if rewardMode == "" || !strings.EqualFold(cur.Operation, "toggle_reward") {
		rewardMode = "enable"
	}
	e.rewardModeSel.SetSelected(botOptionLabel(botRewardToggleModeOptions, rewardMode))

	e.chatModeSel = widget.NewSelect(botOptionLabels(botTwitchChatModeOptions), nil)
	chatMode := strings.ToLower(strings.TrimSpace(cur.Mode))
	if chatMode == "" || !strings.EqualFold(cur.Operation, "chat_mode") {
		chatMode = "slow_on"
	}
	e.chatModeSel.SetSelected(botOptionLabel(botTwitchChatModeOptions, chatMode))

	e.shieldModeSel = widget.NewSelect(botOptionLabels(botShieldModeOptions), nil)
	shieldMode := strings.ToLower(strings.TrimSpace(cur.Mode))
	if shieldMode != "off" {
		shieldMode = "on"
	}
	e.shieldModeSel.SetSelected(botOptionLabel(botShieldModeOptions, shieldMode))

	e.raidModeSel = widget.NewSelect(botOptionLabels(botRaidModeOptions), nil)
	raidMode := strings.ToLower(strings.TrimSpace(cur.Mode))
	if raidMode != "cancel" {
		raidMode = "start"
	}
	e.raidModeSel.SetSelected(botOptionLabel(botRaidModeOptions, raidMode))

	e.commercialSel = widget.NewSelect(botOptionLabels(botCommercialLengthOptions), nil)
	commKey := "30"
	if strings.EqualFold(cur.Operation, "commercial") && cur.DurationSeconds > 0 {
		commKey = strconv.Itoa(cur.DurationSeconds)
	}
	e.commercialSel.SetSelected(botOptionLabel(botCommercialLengthOptions, commKey))

	e.durEntry = widget.NewEntry()
	e.durEntry.SetPlaceHolder("e.g. 30 (sec for slow / ad, min for follower)")
	if cur.DurationSeconds > 0 {
		e.durEntry.SetText(strconv.Itoa(cur.DurationSeconds))
	}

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

	e.announceEntry = widget.NewMultiLineEntry()
	e.announceEntry.SetMinRowsVisible(2)
	e.announceEntry.SetPlaceHolder("Announcement message (max 500 chars)")
	if strings.EqualFold(cur.Operation, "announcement") {
		e.announceEntry.SetText(cur.Text)
	}

	e.colorSelect = widget.NewSelect(botOptionLabels(botAnnouncementColorOptions), nil)
	e.colorSelect.SetSelected(botOptionLabel(botAnnouncementColorOptions, cur.AnnouncementColor))

	e.titleEntry = widget.NewEntry()
	e.titleEntry.SetPlaceHolder("New stream title (leave blank to keep current)")
	if strings.EqualFold(cur.Operation, "update_channel_info") || strings.EqualFold(cur.Operation, "update_broadcast") {
		e.titleEntry.SetText(cur.Text)
	}

	e.descEntry = widget.NewMultiLineEntry()
	e.descEntry.SetMinRowsVisible(2)
	e.descEntry.SetPlaceHolder("New YouTube broadcast description (leave blank to keep current)")
	if strings.EqualFold(cur.Operation, "update_broadcast") {
		e.descEntry.SetText(cur.Reason)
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

	e.platformSelect.OnChanged = func(_ string) {
		if e.updating {
			return
		}
		e.updating = true
		p := botOptionKey(botPlatformActionPlatformOptions, e.platformSelect.Selected)
		curOp := e.currentOpKey()
		e.syncOpSelection(p, curOp)
		e.updating = false
		e.rebuildFields()
	}
	e.opSelect.OnChanged = func(_ string) {
		if e.updating {
			return
		}
		e.rebuildFields()
	}
	e.opTrigger = newSearchableSelectTrigger(e.opSelect, "Select operation...", func() {
		openSearchablePickerDialog(
			e.win,
			"Pick Platform Operation",
			"Search platform operations...",
			botPlatformOpPickerItems(e.currentPlatformKey()),
			e.currentOpKey(),
			func(it botPickerItem) {
				e.opSelect.SetSelected(it.Label)
			},
		)
	})
	e.root = container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Platform", e.platformSelect),
			widget.NewFormItem("Operation", e.opTrigger),
		),
		e.fieldsBox,
	)
	e.chatModeSel.OnChanged = func(_ string) {
		if e.updating {
			return
		}
		e.rebuildFields()
	}
	e.raidModeSel.OnChanged = func(_ string) {
		if e.updating {
			return
		}
		e.rebuildFields()
	}
}

func (e *botPlatformActionEditor) syncOpSelection(platKey, wantOpKey string) {
	opts := botPlatformOpOptionsFor(platKey)
	e.opSelect.Options = botOptionLabels(opts)
	matched := false
	for _, o := range opts {
		if strings.EqualFold(o.Key, wantOpKey) {
			e.opSelect.SetSelected(o.Label)
			matched = true
			break
		}
	}
	if !matched && len(opts) > 0 {
		e.opSelect.SetSelected(opts[0].Label)
	}
	e.opSelect.Refresh()
	if e.opTrigger != nil {
		e.opTrigger.Refresh()
	}
}

func (e *botPlatformActionEditor) currentPlatformKey() string {
	k := botOptionKey(botPlatformActionPlatformOptions, e.platformSelect.Selected)
	if k == "" {
		return "twitch"
	}
	return k
}

func (e *botPlatformActionEditor) currentOpKey() string {
	opts := botPlatformOpOptionsFor(e.currentPlatformKey())
	return botOptionKey(opts, e.opSelect.Selected)
}

func (e *botPlatformActionEditor) rebuildFields() {
	platKey := e.currentPlatformKey()
	opKey := e.currentOpKey()
	var objs []fyne.CanvasObject

	if e.missingScopesFn != nil {
		if missing := e.missingScopesFn(platKey, opKey); len(missing) > 0 {
			disp := modPlatformDisplayName(platKey)
			objs = append(objs, NewCalloutBanner(
				fmt.Sprintf("%s OAuth is missing permission(s): %s. Open Settings → Platforms → %s and click Re-authorize before running this action.",
					disp, strings.Join(missing, ", "), disp),
				badgeAmber,
			))
		}
	}

	var items []*widget.FormItem
	switch platKey {
	case "youtube":
		switch opKey {
		case "ad_break":
			e.hintLbl.SetText("Inserts an immediate YouTube Live ad break cuepoint (default 30s) across active authenticated broadcasts.")
			e.durEntry.SetPlaceHolder("Duration seconds (default 30)")
			items = []*widget.FormItem{
				widget.NewFormItem("Duration (sec)", e.durEntry),
				widget.NewFormItem("", e.hintLbl),
			}
		default: // "update_broadcast"
			e.hintLbl.SetText("Updates the title and/or description on active authenticated YouTube Live broadcast(s).")
			items = []*widget.FormItem{
				widget.NewFormItem("Broadcast Title", withBotVarHelpVars(e.win, "YouTube Broadcast Title", e.titleEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("Description", withBotVarHelpVars(e.win, "YouTube Broadcast Description", e.descEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("", e.hintLbl),
			}
		}

	case "kick":
		switch opKey {
		case "update_channel_info":
			e.hintLbl.SetText("Updates Kick livestream title, category (resolves category name via Kick API or numeric ID), and custom tags.")
			items = []*widget.FormItem{
				widget.NewFormItem("Stream Title", withBotVarHelpVars(e.win, "Kick Stream Title", e.titleEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("Category / Game", withBotVarHelpVars(e.win, "Kick Category", e.categoryEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("Tags", e.tagsEntry),
				widget.NewFormItem("", e.hintLbl),
			}
		case "toggle_reward":
			e.hintLbl.SetText("Enables, disables, pauses, or unpauses a Kick channel reward matched by exact title or ID.")
			items = []*widget.FormItem{
				widget.NewFormItem("Action", e.rewardModeSel),
				widget.NewFormItem("Reward Title or ID", withBotVarHelpVars(e.win, "Kick Reward Title/ID", e.rewardEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("", e.hintLbl),
			}
		case "ad_break":
			e.hintLbl.SetText("Starts an immediate ad break on the live Kick channel (default 60s; requires ads:write permission).")
			e.durEntry.SetPlaceHolder("Duration seconds (default 60)")
			items = []*widget.FormItem{
				widget.NewFormItem("Duration (sec)", e.durEntry),
				widget.NewFormItem("", e.hintLbl),
			}
		default: // "lookup_user"
			e.hintLbl.SetText("Checks whether the Kick channel exists via Public API v1. Sets %lookupExists%, %lookupUser%, %lookupUserId%, %lookupStreamTitle%, and %lookupCategory%.")
			items = []*widget.FormItem{
				widget.NewFormItem("Target Channel", withBotVarHelpVars(e.win, "Kick Lookup Channel", e.targetEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("", e.hintLbl),
			}
		}

	default: // "twitch"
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
		case "announcement":
			e.hintLbl.SetText("Posts a colored Twitch chat /announce banner (max 500 chars). Stops the action immediately on error.")
			items = []*widget.FormItem{
				widget.NewFormItem("Announcement Message", withBotVarHelpVars(e.win, "Announcement Message", e.announceEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("Announcement Color", e.colorSelect),
				widget.NewFormItem("Send As (Twitch)", e.sendAsSelect),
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
		case "toggle_reward":
			e.hintLbl.SetText("Enables, disables, pauses, or unpauses a Twitch Channel Points custom reward matched by exact title or ID.")
			items = []*widget.FormItem{
				widget.NewFormItem("Action", e.rewardModeSel),
				widget.NewFormItem("Reward Title or ID", withBotVarHelpVars(e.win, "Twitch Reward Title/ID", e.rewardEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("", e.hintLbl),
			}
		case "clear_chat":
			e.hintLbl.SetText("Clears all messages in the Twitch chat room immediately via Helix DELETE /moderation/chat.")
			items = []*widget.FormItem{
				widget.NewFormItem("Send As (Twitch)", e.sendAsSelect),
				widget.NewFormItem("", e.hintLbl),
			}
		case "chat_mode":
			cm := botOptionKey(botTwitchChatModeOptions, e.chatModeSel.Selected)
			e.hintLbl.SetText("Updates Twitch chat room settings (Slow, Emote-Only, Follower-Only, Subscriber-Only, or Unique-Chat).")
			items = []*widget.FormItem{
				widget.NewFormItem("Chat Setting", e.chatModeSel),
			}
			switch cm {
			case "slow_on":
				e.durEntry.SetPlaceHolder("Slow mode wait seconds (3–120, default 30)")
				items = append(items, widget.NewFormItem("Wait Time (sec)", e.durEntry))
			case "follower_on":
				e.durEntry.SetPlaceHolder("Minimum follow age in minutes (0–129600)")
				items = append(items, widget.NewFormItem("Follow Age (min)", e.durEntry))
			}
			items = append(items,
				widget.NewFormItem("Send As (Twitch)", e.sendAsSelect),
				widget.NewFormItem("", e.hintLbl),
			)
		case "shield_mode":
			e.hintLbl.SetText("Turns Twitch Shield Mode on or off immediately.")
			items = []*widget.FormItem{
				widget.NewFormItem("Shield Mode", e.shieldModeSel),
				widget.NewFormItem("Send As (Twitch)", e.sendAsSelect),
				widget.NewFormItem("", e.hintLbl),
			}
		case "commercial":
			e.hintLbl.SetText("Starts a Twitch commercial break on the live broadcaster channel (affiliate/partner broadcasters only).")
			items = []*widget.FormItem{
				widget.NewFormItem("Length", e.commercialSel),
				widget.NewFormItem("", e.hintLbl),
			}
		case "raid":
			rm := botOptionKey(botRaidModeOptions, e.raidModeSel.Selected)
			e.hintLbl.SetText("Starts an outgoing Twitch raid to the target channel or cancels a pending raid (uses broadcaster OAuth).")
			items = []*widget.FormItem{
				widget.NewFormItem("Raid Action", e.raidModeSel),
			}
			if rm != "cancel" {
				items = append(items, widget.NewFormItem("Target Channel", withBotVarHelpVars(e.win, "Raid Target Channel", e.targetEntry, e.botVars, e.onStatus)))
			}
			items = append(items, widget.NewFormItem("", e.hintLbl))
		case "lookup_user":
			e.hintLbl.SetText("Checks whether the Twitch user exists via Helix GET /users (with in-memory TTL cache). Sets %lookupExists% (true/false), %lookupUser%, %lookupDisplayName%, %lookupUserId%, and %targetUser%/%targetUserId% when found. Does not stop the action if missing — use If / Else on %lookupExists%.")
			items = []*widget.FormItem{
				widget.NewFormItem("Target User", withBotVarHelpVars(e.win, "Lookup Target User", e.targetEntry, e.botVars, e.onStatus)),
				widget.NewFormItem("", e.hintLbl),
			}
		case "broadcaster_info":
			e.hintLbl.SetText("Loads connected Twitch broadcaster details via Helix. Sets %broadcastUser%, %broadcastUserName%, %broadcastUserId%, %broadcastTitle%, and %broadcastGame%.")
			items = []*widget.FormItem{
				widget.NewFormItem("", e.hintLbl),
			}
		case "follow_age":
			e.hintLbl.SetText("Queries Twitch Helix /channels/followers (requires moderator:read:followers). Sets %isFollowing% (true/false), and when following sets %followAgeLong%, %followAgeShort%, %followAge%, %followDate%, and %followDateUtc%.")
			items = []*widget.FormItem{
				widget.NewFormItem("Target User", withBotVarHelpVars(e.win, "Follow Age Target User", e.targetEntry, e.botVars, e.onStatus)),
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
	}

	objs = append(objs, widget.NewForm(items...))
	e.fieldsBox.Objects = objs
	e.fieldsBox.Refresh()
}

// ApplyTo writes the Platform Action configuration onto dst.
func (e *botPlatformActionEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.Platform = e.currentPlatformKey()
	dst.Operation = e.currentOpKey()
	dst.Mode = ""
	dst.Target = ""
	dst.RewardID = ""
	dst.SendAs = ""
	dst.SaveVar = ""
	dst.Text = ""
	dst.Reason = ""
	dst.AnnouncementColor = ""
	dst.ChannelCategory = ""
	dst.ChannelTags = nil
	dst.DurationSeconds = 0

	selectedSendAs := func() string {
		switch e.sendAsSelect.Selected {
		case "Bot Account":
			return "bot"
		case "Broadcaster Account":
			return "broadcaster"
		default:
			return ""
		}
	}

	switch dst.Platform {
	case "youtube":
		switch dst.Operation {
		case "ad_break":
			dur, _ := strconv.Atoi(strings.TrimSpace(e.durEntry.Text))
			dst.DurationSeconds = max(0, dur)
		default: // "update_broadcast"
			dst.Text = strings.TrimSpace(e.titleEntry.Text)
			dst.Reason = strings.TrimSpace(e.descEntry.Text)
		}

	case "kick":
		switch dst.Operation {
		case "update_channel_info":
			dst.Text = strings.TrimSpace(e.titleEntry.Text)
			dst.ChannelCategory = strings.TrimSpace(e.categoryEntry.Text)
			dst.ChannelTags = splitCommaTrim(e.tagsEntry.Text)
		case "toggle_reward":
			dst.Mode = botOptionKey(botRewardToggleModeOptions, e.rewardModeSel.Selected)
			dst.RewardID = strings.TrimSpace(e.rewardEntry.Text)
		case "ad_break":
			dur, _ := strconv.Atoi(strings.TrimSpace(e.durEntry.Text))
			dst.DurationSeconds = max(0, dur)
		default: // "lookup_user"
			dst.Target = strings.TrimSpace(e.targetEntry.Text)
		}

	default: // "twitch"
		switch dst.Operation {
		case "create_clip":
			dst.SaveVar = strings.TrimSpace(e.saveVarEntry.Text)
		case "stream_marker":
			dst.Text = strings.TrimSpace(e.markerEntry.Text)
		case "announcement":
			dst.Text = strings.TrimSpace(e.announceEntry.Text)
			dst.AnnouncementColor = botOptionKey(botAnnouncementColorOptions, e.colorSelect.Selected)
			dst.SendAs = selectedSendAs()
		case "update_channel_info":
			dst.Text = strings.TrimSpace(e.titleEntry.Text)
			dst.ChannelCategory = strings.TrimSpace(e.categoryEntry.Text)
			dst.ChannelTags = splitCommaTrim(e.tagsEntry.Text)
		case "toggle_reward":
			dst.Mode = botOptionKey(botRewardToggleModeOptions, e.rewardModeSel.Selected)
			dst.RewardID = strings.TrimSpace(e.rewardEntry.Text)
		case "clear_chat":
			dst.SendAs = selectedSendAs()
		case "chat_mode":
			dst.Mode = botOptionKey(botTwitchChatModeOptions, e.chatModeSel.Selected)
			if dst.Mode == "slow_on" || dst.Mode == "follower_on" {
				dur, _ := strconv.Atoi(strings.TrimSpace(e.durEntry.Text))
				dst.DurationSeconds = max(0, dur)
			}
			dst.SendAs = selectedSendAs()
		case "shield_mode":
			dst.Mode = botOptionKey(botShieldModeOptions, e.shieldModeSel.Selected)
			dst.SendAs = selectedSendAs()
		case "commercial":
			dur, _ := strconv.Atoi(botOptionKey(botCommercialLengthOptions, e.commercialSel.Selected))
			if dur <= 0 {
				dur = 30
			}
			dst.DurationSeconds = dur
		case "raid":
			dst.Mode = botOptionKey(botRaidModeOptions, e.raidModeSel.Selected)
			if dst.Mode != "cancel" {
				dst.Target = strings.TrimSpace(e.targetEntry.Text)
			}
		case "lookup_user", "follow_age":
			dst.Target = strings.TrimSpace(e.targetEntry.Text)
		case "broadcaster_info":
			// No input fields required.
		default: // "shoutout"
			dst.Target = strings.TrimSpace(e.targetEntry.Text)
			dst.SendAs = selectedSendAs()
		}
	}
}
