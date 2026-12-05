package ui

import (
	"fmt"
	"math"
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

type logStyleEditor struct {
	view *LogsView
	card *SectionCard

	useChatOverlayCheck *widget.Check
	syncedInfoLabel     fyne.CanvasObject
	customBox           *fyne.Container

	platformBadgeMode  *widget.Select
	showUserAvatars    *widget.Check
	useUserNameColors  *widget.Check
	platformNameColors *widget.Check
	showStatusIcon     *widget.Check
	platformRowColors  *widget.Check
	eventTypeColors    *widget.Check

	bgColor    *overlayColorField
	nameColor  *overlayColorField
	textColor  *overlayColorField
	transColor *overlayColorField

	platBgTwitch  *overlayColorField
	platBgYouTube *overlayColorField
	platBgKick    *overlayColorField
	platBgTikTok  *overlayColorField

	eventTintSlider   *widget.Slider
	eventTintLbl      *widget.Label
	evColorFollow     *overlayColorField
	evColorSub        *overlayColorField
	evColorCheer      *overlayColorField
	evColorSuperChat  *overlayColorField
	evColorRaid       *overlayColorField
	evColorRedemption *overlayColorField
	evColorStreak     *overlayColorField
	evColorLike       *overlayColorField
	evColorMod        *overlayColorField

	mu        sync.Mutex
	saveTimer *time.Timer
	closed    bool
	syncing   bool
	syncSave  bool
}

// BuildLogAppearanceCard constructs the Log Appearance & Colors card for General -> Display & Appearance.
func (v *LogsView) BuildLogAppearanceCard() *SectionCard {
	if v.logStyleEd != nil && v.logStyleEd.card != nil {
		return v.logStyleEd.card
	}

	ed := &logStyleEditor{view: v, syncing: true}
	var win fyne.Window
	if v != nil {
		win = v.window
	}

	onChanged := func() {
		if ed.syncing {
			return
		}
		ed.scheduleSave("✓ Saved desktop log appearance settings.")
	}

	makeCheck := func(label string, checked bool) *widget.Check {
		cb := widget.NewCheck(label, func(bool) { onChanged() })
		cb.SetChecked(checked)
		return cb
	}

	makeSliderRow := func(minV, maxV, initV float64, unit string) (*widget.Slider, *widget.Label) {
		lbl := widget.NewLabel(fmt.Sprintf("%d%s", int(math.Round(initV)), unit))
		sld := widget.NewSlider(minV, maxV)
		sld.Step = 1
		sld.Value = initV
		sld.OnChanged = func(val float64) {
			iv := max(int(minV), min(int(maxV), int(math.Round(val))))
			lbl.SetText(fmt.Sprintf("%d%s", iv, unit))
			onChanged()
		}
		return sld, lbl
	}

	infoTxt := widget.NewLabel("Desktop Event Logs, Dashboard Activity Feed, and Live Log windows automatically mirror your Live Chat Overlay colors, platform badges, and avatars.")
	infoTxt.Wrapping = fyne.TextWrapWord
	ed.syncedInfoLabel = container.NewThemeOverride(infoTxt, &mutedTextTheme{})

	ed.platformBadgeMode = widget.NewSelect(platformBadgeModeLabels, func(string) {
		onChanged()
	})
	ed.platformBadgeMode.SetSelected(platformBadgeModeToLabel("tag"))

	ed.showUserAvatars = makeCheck("Show User Avatars (Profile Icons)", false)
	ed.useUserNameColors = makeCheck("Use Chatter's Platform Name Color (Twitch / Kick)", false)
	ed.platformNameColors = makeCheck("Color Usernames by Platform", false)
	ed.showStatusIcon = makeCheck("Show TTS Status Column", true)
	ed.platformRowColors = makeCheck("Color Message Background by Platform", false)
	ed.eventTypeColors = makeCheck("Colorize by Event Type", true)

	ed.bgColor = newOverlayColorField(win, "Message Row Background", "#0f172a", false, 100, onChanged)
	ed.nameColor = newOverlayColorField(win, "Default Username Color", "#38bdf8", false, 100, onChanged)
	ed.textColor = newOverlayColorField(win, "Message Text Color", "#f8fafc", false, 100, onChanged)
	ed.transColor = newOverlayColorField(win, "Translated Text Color", "#bae6fd", false, 100, onChanged)

	ed.platBgTwitch = newOverlayColorField(win, "Twitch Background", "#1c1433", false, 100, onChanged)
	ed.platBgYouTube = newOverlayColorField(win, "YouTube Background", "#2a1219", false, 100, onChanged)
	ed.platBgKick = newOverlayColorField(win, "Kick Background", "#102418", false, 100, onChanged)
	ed.platBgTikTok = newOverlayColorField(win, "TikTok Background", "#11222d", false, 100, onChanged)

	ed.eventTintSlider, ed.eventTintLbl = makeSliderRow(0, 45, 18, "%")
	ed.evColorFollow = newOverlayColorField(win, "Follow / Share", "#f43f5e", false, 100, onChanged)
	ed.evColorSub = newOverlayColorField(win, "Sub / Gift Sub / Member", "#8b5cf6", false, 100, onChanged)
	ed.evColorCheer = newOverlayColorField(win, "Cheer / Bits / Gift", "#f59e0b", false, 100, onChanged)
	ed.evColorSuperChat = newOverlayColorField(win, "Super Chat / Charity", "#10b981", false, 100, onChanged)
	ed.evColorRaid = newOverlayColorField(win, "Raid / Announcement", "#38bdf8", false, 100, onChanged)
	ed.evColorRedemption = newOverlayColorField(win, "Redemption", "#14b8a6", false, 100, onChanged)
	ed.evColorStreak = newOverlayColorField(win, "Watch Streak", "#f97316", false, 100, onChanged)
	ed.evColorLike = newOverlayColorField(win, "Like", "#fe2c55", false, 100, onChanged)
	ed.evColorMod = newOverlayColorField(win, "Moderation / Held", "#ef4444", false, 100, onChanged)

	resetBtn := widget.NewButtonWithIcon("Reset Log Colors to Default", theme.ViewRefreshIcon(), func() {
		ed.resetToDefault()
	})
	resetBtn.Importance = widget.LowImportance

	relayout := func() {
		if ed.customBox != nil {
			ed.customBox.Refresh()
		}
		if ed.card != nil {
			ed.card.Refresh()
		}
	}

	elementsBox := NewSubgroupBox(container.NewVBox(
		NewFormRow(150, "Platform Badge:", wrapSelectMinWidth(ed.platformBadgeMode, platformBadgeModeLabels...)),
		container.NewGridWithColumns(2,
			ed.showUserAvatars,
			ed.useUserNameColors,
			ed.platformNameColors,
			ed.showStatusIcon,
			ed.platformRowColors,
			ed.eventTypeColors,
		),
	))

	baseColorsBox := NewSubgroupBox(container.NewVBox(
		ed.bgColor.Row(),
		ed.nameColor.Row(),
		ed.textColor.Row(),
		ed.transColor.Row(),
	))

	platBgSection := newOverlayFoldingSection("Platform Row Backgrounds", NewSubgroupBox(container.NewVBox(
		ed.platBgTwitch.Row(),
		ed.platBgYouTube.Row(),
		ed.platBgKick.Row(),
		ed.platBgTikTok.Row(),
	)), relayout)

	eventColorsSection := newOverlayFoldingSection("Event Type Colors", NewSubgroupBox(container.NewVBox(
		NewFormRow(210, "Row Tint Intensity:", container.NewBorder(nil, nil, nil, container.New(&fixedWidthLayout{width: 48}, ed.eventTintLbl), ed.eventTintSlider)),
		ed.evColorFollow.Row(),
		ed.evColorSub.Row(),
		ed.evColorCheer.Row(),
		ed.evColorSuperChat.Row(),
		ed.evColorRaid.Row(),
		ed.evColorRedemption.Row(),
		ed.evColorStreak.Row(),
		ed.evColorLike.Row(),
		ed.evColorMod.Row(),
	)), relayout)

	ed.customBox = container.NewVBox(
		NewSubsectionHeader("Elements & Badges"),
		elementsBox,
		NewSubsectionHeader("Base Colors"),
		baseColorsBox,
		platBgSection,
		eventColorsSection,
		container.NewHBox(resetBtn),
	)
	ed.customBox.Hide()

	ed.useChatOverlayCheck = widget.NewCheck("Use Live Chat Overlay Style (Sync Colors, Badges & Avatars)", func(checked bool) {
		if ed.syncing {
			return
		}
		if checked {
			ed.customBox.Hide()
			if ed.syncedInfoLabel != nil {
				ed.syncedInfoLabel.Show()
			}
			ed.persistSyncMode(true, "", "✓ Desktop logs synced to Live Chat Overlay style.")
		} else {
			var seedJSON string
			if ed.view != nil && ed.view.session != nil && ed.view.session.Config() != nil {
				cfg := ed.view.session.Config()
				if strings.TrimSpace(cfg.Logging.LogStyleJSON) == "" {
					seed := ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON).EffectiveChatStyle()
					ed.applyState(seed)
					seedJSON = seed.MarshalJSONString()
				} else {
					seed := ws.ParseChatTTSOverlayStyle(cfg.Logging.LogStyleJSON)
					ed.applyState(seed)
					seedJSON = seed.MarshalJSONString()
				}
			} else {
				seedJSON = ed.readState().MarshalJSONString()
			}
			if ed.syncedInfoLabel != nil {
				ed.syncedInfoLabel.Hide()
			}
			ed.customBox.Show()
			ed.persistSyncMode(false, seedJSON, "✓ Customized desktop log appearance independently.")
		}
		relayout()
	})

	body := container.NewVBox(
		ed.useChatOverlayCheck,
		ed.syncedInfoLabel,
		ed.customBox,
	)

	ed.card = NewSectionCard(
		"Log Appearance & Colors",
		"Colorize desktop Event Logs, Dashboard Activity Feed, and Live Log pop-outs (synced to Live Chat Overlay by default)",
		body,
	)
	ed.syncing = false
	ed.RefreshFromConfig()
	v.logStyleEd = ed
	return ed.card
}

func (e *logStyleEditor) RefreshFromConfig() {
	if e == nil || e.view == nil || e.view.session == nil || e.view.session.Config() == nil {
		return
	}
	cfg := e.view.session.Config()
	synced := cfg.Logging.EffectiveUseChatOverlayStyle()

	e.syncing = true
	e.useChatOverlayCheck.SetChecked(synced)
	if synced {
		e.customBox.Hide()
		if e.syncedInfoLabel != nil {
			e.syncedInfoLabel.Show()
		}
		e.syncing = false
		e.applyState(ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON).EffectiveChatStyle())
		return
	}
	if e.syncedInfoLabel != nil {
		e.syncedInfoLabel.Hide()
	}
	e.customBox.Show()
	e.syncing = false
	e.applyState(ws.ParseChatTTSOverlayStyle(cfg.Logging.LogStyleJSON))
}

func (e *logStyleEditor) applyState(st ws.ChatTTSOverlayStyle) {
	if e == nil {
		return
	}
	e.syncing = true
	defer func() { e.syncing = false }()

	e.platformBadgeMode.SetSelected(platformBadgeModeToLabel(st.PlatformBadgeMode))
	e.showUserAvatars.SetChecked(st.ShowUserAvatars)
	e.useUserNameColors.SetChecked(st.UseUserNameColors)
	e.platformNameColors.SetChecked(st.PlatformNameColors)
	e.showStatusIcon.SetChecked(st.ShowStatusIcon)
	e.platformRowColors.SetChecked(st.PlatformRowColors)
	e.eventTypeColors.SetChecked(st.EventTypeColors)

	e.bgColor.SetColorHex(st.BgColor)
	e.nameColor.SetColorHex(st.NameColor)
	e.textColor.SetColorHex(st.TextColor)
	e.transColor.SetColorHex(st.TransColor)

	e.platBgTwitch.SetColorHex(st.PlatformBgTwitch)
	e.platBgYouTube.SetColorHex(st.PlatformBgYouTube)
	e.platBgKick.SetColorHex(st.PlatformBgKick)
	e.platBgTikTok.SetColorHex(st.PlatformBgTikTok)

	e.eventTintSlider.Value = st.EventTintOpacity
	e.eventTintSlider.Refresh()
	e.eventTintLbl.SetText(fmt.Sprintf("%d%%", int(math.Round(st.EventTintOpacity))))

	e.evColorFollow.SetColorHex(st.EventColorFollow)
	e.evColorSub.SetColorHex(st.EventColorSub)
	e.evColorCheer.SetColorHex(st.EventColorCheer)
	e.evColorSuperChat.SetColorHex(st.EventColorSuperChat)
	e.evColorRaid.SetColorHex(st.EventColorRaid)
	e.evColorRedemption.SetColorHex(st.EventColorRedemption)
	e.evColorStreak.SetColorHex(st.EventColorStreak)
	e.evColorLike.SetColorHex(st.EventColorLike)
	e.evColorMod.SetColorHex(st.EventColorMod)
}

func (e *logStyleEditor) readState() ws.ChatTTSOverlayStyle {
	st := ws.DefaultChatTTSOverlayStyle()
	if e.view != nil && e.view.session != nil && e.view.session.Config() != nil && strings.TrimSpace(e.view.session.Config().Logging.LogStyleJSON) != "" {
		st = ws.ParseChatTTSOverlayStyle(e.view.session.Config().Logging.LogStyleJSON)
	}
	badgeMode := platformBadgeLabelToMode(e.platformBadgeMode.Selected)
	st.ShowPlatformTag = badgeMode != "off"
	st.PlatformBadgeMode = badgeMode
	st.ShowUserAvatars = e.showUserAvatars.Checked
	st.UseUserNameColors = e.useUserNameColors.Checked
	st.PlatformNameColors = e.platformNameColors.Checked
	st.ShowStatusIcon = e.showStatusIcon.Checked
	st.PlatformRowColors = e.platformRowColors.Checked
	st.EventTypeColors = e.eventTypeColors.Checked

	st.BgColor = e.bgColor.ColorHex()
	st.NameColor = e.nameColor.ColorHex()
	st.TextColor = e.textColor.ColorHex()
	st.TransColor = e.transColor.ColorHex()

	st.PlatformBgTwitch = e.platBgTwitch.ColorHex()
	st.PlatformBgYouTube = e.platBgYouTube.ColorHex()
	st.PlatformBgKick = e.platBgKick.ColorHex()
	st.PlatformBgTikTok = e.platBgTikTok.ColorHex()

	st.EventTintOpacity = math.Round(e.eventTintSlider.Value)
	st.EventColorFollow = e.evColorFollow.ColorHex()
	st.EventColorSub = e.evColorSub.ColorHex()
	st.EventColorCheer = e.evColorCheer.ColorHex()
	st.EventColorSuperChat = e.evColorSuperChat.ColorHex()
	st.EventColorRaid = e.evColorRaid.ColorHex()
	st.EventColorRedemption = e.evColorRedemption.ColorHex()
	st.EventColorStreak = e.evColorStreak.ColorHex()
	st.EventColorLike = e.evColorLike.ColorHex()
	st.EventColorMod = e.evColorMod.ColorHex()
	return st
}

func (e *logStyleEditor) resetToDefault() {
	e.mu.Lock()
	if e.saveTimer != nil {
		e.saveTimer.Stop()
		e.saveTimer = nil
	}
	e.mu.Unlock()

	def := ws.DefaultChatTTSOverlayStyle()
	e.applyState(def)
	if e.view != nil && e.view.session != nil {
		_ = e.view.session.UpdateConfig(func(c *config.Config) {
			c.Logging.SetUseChatOverlayStyle(false)
			c.Logging.LogStyleJSON = ""
		})
	}
	e.notifyUpdated("✓ Reset desktop log appearance to Obsidian Slate defaults.", false)
}

func (e *logStyleEditor) Close() {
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

func (e *logStyleEditor) persistSyncMode(synced bool, styleJSON, statusMsg string) {
	if e.view != nil && e.view.session != nil {
		_ = e.view.session.UpdateConfig(func(c *config.Config) {
			c.Logging.SetUseChatOverlayStyle(synced)
			if !synced && styleJSON != "" {
				c.Logging.LogStyleJSON = styleJSON
			}
		})
	}
	e.notifyUpdated(statusMsg, false)
}

func (e *logStyleEditor) scheduleSave(statusMsg string) {
	styleJSON := e.readState().MarshalJSONString()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	if e.syncSave {
		e.mu.Unlock()
		e.persistStyle(styleJSON, statusMsg, false)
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
		e.persistStyle(styleJSON, statusMsg, true)
	})
	e.mu.Unlock()
}

func (e *logStyleEditor) persistStyle(styleJSON, statusMsg string, asyncUI bool) {
	if e.view != nil && e.view.session != nil {
		_ = e.view.session.UpdateConfig(func(c *config.Config) {
			c.Logging.SetUseChatOverlayStyle(false)
			c.Logging.LogStyleJSON = styleJSON
		})
	}
	e.notifyUpdated(statusMsg, asyncUI)
}

func (e *logStyleEditor) notifyUpdated(statusMsg string, asyncUI bool) {
	if e.view == nil {
		return
	}
	fire := func() {
		e.view.ApplyLogStyle()
		if e.view.onLogStyleChanged != nil {
			e.view.onLogStyleChanged()
		}
		if statusMsg != "" {
			e.view.setStatus(statusMsg)
		}
	}
	if asyncUI && fyne.CurrentApp() != nil {
		fyne.Do(fire)
	} else {
		fire()
	}
}
