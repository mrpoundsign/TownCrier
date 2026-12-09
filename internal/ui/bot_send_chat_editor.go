package ui

import (
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// botSendChatEditor builds and manages the multi-platform Send Chat Message sub-action form
// with dynamic platform-specific options (such as Twitch Send As).
type botSendChatEditor struct {
	win       fyne.Window
	botVars   []TemplateVar
	onStatus  func(string)
	legacyAnn bool

	autoChk    *widget.Check
	twitchChk  *widget.Check
	youtubeChk *widget.Check
	kickChk    *widget.Check
	tiktokChk  *widget.Check
	hintLbl    *widget.Label
	textEntry  *widget.Entry
	sendAsSel  *widget.Select

	updating   bool
	optionsBox *fyne.Container
	root       *fyne.Container
}

func newBotSendChatEditor(win fyne.Window, cur config.BotSubActionDef, botVars []TemplateVar, onStatus func(string)) *botSendChatEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	ed := &botSendChatEditor{
		win:       win,
		botVars:   botVars,
		onStatus:  onStatus,
		legacyAnn: cur.AsAnnouncement,
	}
	ed.initWidgets(cur)
	ed.rebuildOptions()
	return ed
}

// CanvasObject returns the Send Chat editor UI container.
func (e *botSendChatEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botSendChatEditor) initWidgets(cur config.BotSubActionDef) {
	e.autoChk = widget.NewCheck("Triggering Platform (Auto)", nil)
	e.twitchChk = widget.NewCheck("Twitch", nil)
	e.youtubeChk = widget.NewCheck("YouTube", nil)
	e.kickChk = widget.NewCheck("Kick", nil)
	e.tiktokChk = widget.NewCheck("TikTok (TikFinity)", nil)

	targets := cur.TargetChatPlatforms()
	if len(targets) == 0 || (len(targets) == 1 && targets[0] == "all") {
		e.autoChk.SetChecked(true)
	} else {
		for _, p := range targets {
			switch p {
			case "twitch":
				e.twitchChk.SetChecked(true)
			case "youtube":
				e.youtubeChk.SetChecked(true)
			case "kick":
				e.kickChk.SetChecked(true)
			case "tiktok":
				e.tiktokChk.SetChecked(true)
			}
		}
		if !e.hasExplicitPlatform() {
			e.autoChk.SetChecked(true)
		}
	}

	e.autoChk.OnChanged = func(checked bool) {
		if e.updating {
			return
		}
		e.updating = true
		if checked {
			e.twitchChk.SetChecked(false)
			e.youtubeChk.SetChecked(false)
			e.kickChk.SetChecked(false)
			e.tiktokChk.SetChecked(false)
		} else if !e.hasExplicitPlatform() {
			e.autoChk.SetChecked(true)
		}
		e.updating = false
		e.rebuildOptions()
	}

	onExplicitChanged := func(_ bool) {
		if e.updating {
			return
		}
		e.updating = true
		if e.hasExplicitPlatform() {
			e.autoChk.SetChecked(false)
		} else {
			e.autoChk.SetChecked(true)
		}
		e.updating = false
		e.rebuildOptions()
	}
	e.twitchChk.OnChanged = onExplicitChanged
	e.youtubeChk.OnChanged = onExplicitChanged
	e.kickChk.OnChanged = onExplicitChanged
	e.tiktokChk.OnChanged = onExplicitChanged

	e.hintLbl = widget.NewLabel("")
	e.hintLbl.Wrapping = fyne.TextWrapWord

	e.textEntry = widget.NewMultiLineEntry()
	e.textEntry.SetMinRowsVisible(2)
	e.textEntry.SetText(cur.Text)

	sendAsOptions := []string{"Auto (Bot if connected)", "Bot Account", "Broadcaster Account"}
	e.sendAsSel = widget.NewSelect(sendAsOptions, nil)
	switch strings.ToLower(strings.TrimSpace(cur.SendAs)) {
	case "bot":
		e.sendAsSel.SetSelected("Bot Account")
	case "broadcaster", "main", "primary":
		e.sendAsSel.SetSelected("Broadcaster Account")
	default:
		e.sendAsSel.SetSelected("Auto (Bot if connected)")
	}

	e.optionsBox = container.NewVBox()

	platformRow := container.NewVBox(
		e.autoChk,
		container.NewHBox(e.twitchChk, e.youtubeChk, e.kickChk, e.tiktokChk),
		container.NewThemeOverride(e.hintLbl, sharedSubtleTextTheme),
	)

	e.root = container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Target Platforms", platformRow),
			widget.NewFormItem("Message Text", withBotVarHelpVars(e.win, "Chat Message", e.textEntry, e.botVars, e.onStatus)),
		),
		e.optionsBox,
	)
}

func (e *botSendChatEditor) hasExplicitPlatform() bool {
	return e.twitchChk.Checked || e.youtubeChk.Checked || e.kickChk.Checked || e.tiktokChk.Checked
}

func (e *botSendChatEditor) twitchApplicable() bool {
	return e.autoChk.Checked || e.twitchChk.Checked
}

func (e *botSendChatEditor) rebuildOptions() {
	if e.autoChk.Checked {
		e.hintLbl.SetText("Replies on the triggering platform for chat commands & events, or sends to all connected chat platforms for timers, voice commands, and deck actions.")
	} else {
		var selected []string
		if e.twitchChk.Checked {
			selected = append(selected, "Twitch")
		}
		if e.youtubeChk.Checked {
			selected = append(selected, "YouTube")
		}
		if e.kickChk.Checked {
			selected = append(selected, "Kick")
		}
		if e.tiktokChk.Checked {
			selected = append(selected, "TikTok")
		}
		e.hintLbl.SetText("Always sends to: " + strings.Join(selected, ", ") + ".")
	}

	var optionObjs []fyne.CanvasObject
	if e.twitchApplicable() {
		optionObjs = append(optionObjs, widget.NewForm(
			widget.NewFormItem("Twitch Send As", e.sendAsSel),
		))
	}
	if e.youtubeChk.Checked || e.kickChk.Checked {
		note := widget.NewLabel("YouTube & Kick send as standard chat messages using their connected OAuth accounts.")
		note.Wrapping = fyne.TextWrapWord
		optionObjs = append(optionObjs, container.NewThemeOverride(note, sharedSubtleTextTheme))
	}
	if e.tiktokChk.Checked {
		ttNote := widget.NewLabel("TikTok sends via the TikFinity Bridge (Streamer.bot WebSocket) configured on the TikTok tab.")
		ttNote.Wrapping = fyne.TextWrapWord
		optionObjs = append(optionObjs, container.NewThemeOverride(ttNote, sharedSubtleTextTheme))
	}
	if e.legacyAnn {
		legacyNote := widget.NewLabel("Note: Legacy Twitch Announcement flag will be cleared on Save. Use Platform Action (Twitch) → Send Announcement (/announce) for colored announcements.")
		legacyNote.Wrapping = fyne.TextWrapWord
		optionObjs = append(optionObjs, container.NewThemeOverride(legacyNote, sharedSubtleTextTheme))
	}
	e.optionsBox.Objects = optionObjs
	e.optionsBox.Refresh()
}

// ApplyTo writes the multi-platform Send Chat configuration onto dst.
func (e *botSendChatEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.Text = e.textEntry.Text
	if e.autoChk.Checked || !e.hasExplicitPlatform() {
		dst.Platforms = nil
		dst.Platform = ""
	} else {
		var plats []string
		if e.twitchChk.Checked {
			plats = append(plats, "twitch")
		}
		if e.youtubeChk.Checked {
			plats = append(plats, "youtube")
		}
		if e.kickChk.Checked {
			plats = append(plats, "kick")
		}
		if e.tiktokChk.Checked {
			plats = append(plats, "tiktok")
		}
		dst.Platforms = plats
		if len(plats) == 1 {
			dst.Platform = plats[0]
		} else {
			dst.Platform = ""
		}
	}

	dst.AsAnnouncement = false
	dst.AnnouncementColor = ""
	if e.twitchApplicable() {
		switch e.sendAsSel.Selected {
		case "Bot Account":
			dst.SendAs = "bot"
		case "Broadcaster Account":
			dst.SendAs = "broadcaster"
		default:
			dst.SendAs = ""
		}
	} else {
		dst.SendAs = ""
	}
}
