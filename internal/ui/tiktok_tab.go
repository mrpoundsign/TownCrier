package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// TikTokTabView provides the Fyne UI controls for zero-config TikTok Live integration.
type TikTokTabView struct {
	window             fyne.Window
	session            *app.Session
	managedStatusByBus bool
	bus                *UIBus
	ownBus             bool
	tasks              *TaskRunner
	closed             atomic.Bool

	usernameEntry     *ScrollPassEntry
	statusDot         *canvas.Image
	statusBadge       *widget.Label
	enableCheck          *widget.Check
	tikfinityEnableCheck *widget.Check
	tikfinityStatusDot   *canvas.Image
	tikfinityStatusLbl   *widget.Label
	tikfinityStartSBBtn  *widget.Button
	tikfinityTestEntry   *ScrollPassEntry
	tikfinityTestBtn     *widget.Button
	allChatCheck         *widget.Check
	ignorePrefixCheck *widget.Check
	ignorePrefixEntry *ScrollPassEntry
	prefixCheck       *widget.Check
	prefixEntry       *ScrollPassEntry
	roleGatedCheck    *widget.Check
	roleChecks        map[string]*widget.Check
	fanClubLevelEntry *ScrollPassEntry
	paidOnlyCheck     *widget.Check
	overrides         *PlatformOverridesControl
	connCard          *SectionCard
	outboundCard      *SectionCard
	rulesCard         *SectionCard
	notifsCard        *SectionCard
	overridesCard     *SectionCard
	panel             *sectionedPanel
	notifChecks       []*widget.Check
	notifEntries      []*ScrollPassEntry
	notifHelpMarkers  []*templateHelpMarker
	notifMinEntries   []*ScrollPassEntry
	ttsEnabled        bool
	onStatus          func(msg string)
	initializing      bool
}

// NewTikTokTabView creates a new TikTok tab view bound to the application session.
func NewTikTokTabView(w fyne.Window, session *app.Session) *TikTokTabView {
	ttsOn := true
	if session != nil {
		ttsOn = session.Config().TTS.Enabled
	}
	return &TikTokTabView{
		window:     w,
		session:    session,
		roleChecks: make(map[string]*widget.Check),
		ttsEnabled: ttsOn,
	}
}

// SetBus attaches a shared UIBus to TikTokTabView.
func (v *TikTokTabView) SetBus(bus *UIBus) {
	if v == nil || bus == nil || v.bus == bus {
		return
	}
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
	}
	v.bus = bus
	if v.tasks != nil {
		v.tasks.Close()
		v.tasks = nil
	}
}

func (v *TikTokTabView) ensureBus() *UIBus {
	if v.bus == nil {
		v.bus = NewUIBus()
		v.ownBus = true
	}
	return v.bus
}

func (v *TikTokTabView) ensureTasks() *TaskRunner {
	if v.tasks == nil {
		v.tasks = NewTaskRunner(context.Background(), v.ensureBus())
	}
	return v.tasks
}

// Close cancels in-flight TikTok outbound tasks and closes any owned bus.
func (v *TikTokTabView) Close() {
	if v == nil {
		return
	}
	v.closed.Store(true)
	if v.tasks != nil {
		v.tasks.Close()
	}
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
	}
}

// Build generates the Fyne CanvasObject for the TikTok tab.
func (v *TikTokTabView) Build() fyne.CanvasObject {
	v.ensureBus()
	v.initializing = true
	defer func() { v.initializing = false }()

	cfg := v.session.Config()
	v.ttsEnabled = cfg.TTS.Enabled
	pCfg, hasTikTok := cfg.Platforms["tiktok"]
	if !hasTikTok {
		pCfg = config.DefaultConfig().Platforms["tiktok"]
	}

	v.connCard = v.buildConnectionCard(pCfg)
	v.outboundCard = v.buildOutboundChatCard(pCfg)
	v.rulesCard = v.buildReadRulesCard(pCfg)
	v.notifsCard = v.buildNotificationsCard(pCfg)
	v.overridesCard = v.buildOverridesCard(pCfg)

	if !v.ttsEnabled {
		v.rulesCard.Hide()
		v.notifsCard.Hide()
		v.overridesCard.Hide()
	}

	v.SyncTTSState(v.ttsEnabled)

	content := container.NewVBox(
		v.connCard,
		v.outboundCard,
		v.rulesCard,
		v.notifsCard,
		v.overridesCard,
	)

	v.panel = newSectionedPanelVScroll(content, []panelSection{
		{Label: "Connection", Target: v.connCard},
		{Label: "Outbound Chat", Target: v.outboundCard},
		{Label: "Read Rules", Target: v.rulesCard},
		{Label: "Notifications", Target: v.notifsCard},
		{Label: "Overrides", Target: v.overridesCard},
	})
	return v.panel.Root()
}

// SyncFromConfig updates the TikTok tab controls to match the active session configuration.
func (v *TikTokTabView) SyncFromConfig() {
	if v.session == nil {
		return
	}
	pCfg, ok := v.session.Config().Platforms["tiktok"]
	if !ok {
		return
	}
	v.initializing = true
	if v.enableCheck != nil {
		v.enableCheck.SetChecked(pCfg.Enabled)
	}
	if v.tikfinityEnableCheck != nil {
		v.tikfinityEnableCheck.SetChecked(pCfg.TikFinityOutboundEnabled)
	}
	if v.overrides != nil {
		v.overrides.Refresh()
	}
	v.initializing = false
	v.updateConnectionStatus(pCfg.Enabled, pCfg.AccountName)
	v.refreshTikFinityStatus()
	v.SyncTTSState(v.session.Config().TTS.Enabled)
}

// SyncTTSState updates all TikTok TTS-dependent controls to reflect whether TTS is enabled or disabled.
func (v *TikTokTabView) SyncTTSState(enabled bool) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Post(func() {
		if v.closed.Load() {
			return
		}
		v.ttsEnabled = enabled
		if v.rulesCard != nil {
			if enabled {
				v.rulesCard.Show()
			} else {
				v.rulesCard.Hide()
			}
		}
		if v.notifsCard != nil {
			if enabled {
				v.notifsCard.Show()
			} else {
				v.notifsCard.Hide()
			}
		}
		if v.overridesCard != nil {
			if enabled {
				v.overridesCard.Show()
			} else {
				v.overridesCard.Hide()
			}
		}
		if v.panel != nil {
			v.panel.SyncVisibility()
		}
	})
}

// UpdateStatus updates the connection status badge on the TikTok tab.
func (v *TikTokTabView) UpdateStatus(status string, detail string) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Post(func() {
		if v.closed.Load() || v.statusBadge == nil {
			return
		}
		switch status {
		case "connected", "live":
			setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotGreen, "Live ("+detail+")")
		case "waiting":
			setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream to Go Live ("+detail+")...")
		case "connecting":
			setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Connecting ("+detail+")...")
		default:
			if v.enableCheck != nil && v.enableCheck.Checked && v.usernameEntry != nil && v.usernameEntry.Text != "" {
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream ("+v.usernameEntry.Text+")...")
			} else {
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotSlate, "Disconnected")
			}
		}
	})
}

func (v *TikTokTabView) buildConnectionCard(pCfg config.PlatformConfig) *SectionCard {
	v.statusDot = newStatusDotIcon(resStatusDotSlate)
	v.statusBadge = widget.NewLabelWithStyle("Disconnected", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	v.usernameEntry = NewScrollPassEntry()
	v.usernameEntry.SetPlaceHolder("e.g. username or https://www.tiktok.com/@username/live")
	v.usernameEntry.SetText(pCfg.AccountName)

	v.enableCheck = widget.NewCheck("Enable TikTok Live Integration", nil)
	v.enableCheck.SetChecked(pCfg.Enabled)
	v.enableCheck.OnChanged = func(b bool) {
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["tiktok"]
			if !ok {
				p = config.DefaultConfig().Platforms["tiktok"]
			}
			p.Enabled = b
			p.EverEnabled = true
			c.Platforms["tiktok"] = p
		})
		v.updateConnectionStatus(b, v.usernameEntry.Text)
	}

	v.usernameEntry.OnChanged = func(val string) {
		trimmed := strings.TrimSpace(val)
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["tiktok"]
			if !ok {
				p = config.DefaultConfig().Platforms["tiktok"]
			}
			p.AccountName = trimmed
			c.Platforms["tiktok"] = p
		})
		v.updateConnectionStatus(v.enableCheck.Checked, trimmed)
	}

	v.updateConnectionStatus(pCfg.Enabled, pCfg.AccountName)

	if !v.managedStatusByBus {
		v.session.SetOnTikTokStatus(func(status string, detail string) {
			v.UpdateStatus(status, detail)
		})
	}

	hintLabel := widget.NewLabel("Zero-Config Mode: Enter a TikTok username or live URL (no @ required). Public WebCast chat, gifts (with 2-second combo streak debouncing), and follows work automatically with no OAuth or API key needed.")
	hintLabel.Wrapping = fyne.TextWrapWord

	cardContent := container.NewVBox(
		v.enableCheck,
		container.NewBorder(nil, nil, widget.NewLabel("TikTok Username or Live URL:"), nil, v.usernameEntry),
		newStatusIndicatorRow(v.statusDot, v.statusBadge),
		container.NewThemeOverride(hintLabel, sharedMutedTextTheme),
	)

	return NewSectionCard("TikTok Live Connection", "Auto-detects live WebCast streams and reads chat, gifts & follows", cardContent)
}

func (v *TikTokTabView) buildOutboundChatCard(pCfg config.PlatformConfig) *SectionCard {
	v.tikfinityStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.tikfinityStatusLbl = widget.NewLabelWithStyle("Disabled", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	v.tikfinityEnableCheck = widget.NewCheck("Enable Outbound TikTok Chat via TikFinity (Streamer.bot WS)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["tiktok"]
			if !ok {
				p = config.DefaultConfig().Platforms["tiktok"]
			}
			p.TikFinityOutboundEnabled = b
			c.Platforms["tiktok"] = p
		})
		v.refreshTikFinityStatus()
	})
	v.tikfinityEnableCheck.SetChecked(pCfg.TikFinityOutboundEnabled)

	v.tikfinityStartSBBtn = widget.NewButton("Start SB WebSocket", func() {
		v.updateConfig(func(c *config.Config) {
			c.Bot.StreamerBot.DedicatedListener = true
			c.Bot.StreamerBot.ServerEnabled = true
		})
		v.refreshTikFinityStatus()
	})

	v.tikfinityTestEntry = NewScrollPassEntry()
	v.tikfinityTestEntry.SetPlaceHolder("Test message to send to TikTok chat via TikFinity...")
	v.tikfinityTestEntry.SetText("Hello from TownCrier!")

	v.tikfinityTestBtn = widget.NewButton("Send Test", func() {
		if v.session == nil {
			return
		}
		msg := strings.TrimSpace(v.tikfinityTestEntry.Text)
		if msg == "" {
			if v.onStatus != nil {
				v.onStatus("Enter a test message first.")
			}
			return
		}
		v.tikfinityTestBtn.Disable()
		v.ensureTasks().RunLatest("tikfinity_test_send", func(ctx context.Context) UIEvent {
			err := v.session.SendPlatformChat(ctx, "tiktok", "", msg, "", false, "")
			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				v.tikfinityTestBtn.Enable()
				v.refreshTikFinityStatus()
				if v.onStatus != nil {
					if err != nil {
						v.onStatus("TikFinity send failed: " + err.Error())
					} else {
						v.onStatus("Sent test message to TikFinity.")
					}
				}
			}}
		})
	})

	_, _, _, dedAddr := v.session.TikFinityBridgeStatus()
	if dedAddr == "" {
		dedAddr = fmt.Sprintf("ws://%s:%d/", config.DefaultStreamerBotHost, config.DefaultStreamerBotPort)
	}
	hintLabel := widget.NewLabel(fmt.Sprintf(
		"Setup: Start TownCrier's Streamer.bot WebSocket (%s), connect TikFinity under Setup → Streamer.bot Connection, and enable 'Allow Streamer.bot to push messages to TikFinity' in TikFinity Chatbot settings. Recommended: log TikFinity's chatbot into a dedicated mod/bot TikTok account rather than your main creator account.",
		dedAddr,
	))
	hintLabel.Wrapping = fyne.TextWrapWord

	statusRow := container.NewBorder(nil, nil, nil, v.tikfinityStartSBBtn, newStatusIndicatorRow(v.tikfinityStatusDot, v.tikfinityStatusLbl))
	testRow := container.NewBorder(nil, nil, widget.NewLabel("Test Message:"), v.tikfinityTestBtn, v.tikfinityTestEntry)

	v.refreshTikFinityStatus()

	cardContent := container.NewVBox(
		v.tikfinityEnableCheck,
		statusRow,
		testRow,
		container.NewThemeOverride(hintLabel, sharedMutedTextTheme),
	)
	return NewSectionCard("Outbound Chat (TikFinity Bridge)", "Sends Bot SendChat messages to TikTok LIVE via TikFinity's Streamer.bot connection", cardContent)
}

func (v *TikTokTabView) refreshTikFinityStatus() {
	if v.tikfinityStatusLbl == nil || v.session == nil {
		return
	}
	enabled, sbActive, clients, dedAddr := v.session.TikFinityBridgeStatus()
	switch {
	case !enabled:
		setStatusIndicator(v.tikfinityStatusDot, v.tikfinityStatusLbl, resStatusDotSlate, "Disabled")
		if v.tikfinityStartSBBtn != nil {
			v.tikfinityStartSBBtn.Hide()
		}
		if v.tikfinityTestBtn != nil {
			v.tikfinityTestBtn.Disable()
		}
	case !sbActive:
		setStatusIndicator(v.tikfinityStatusDot, v.tikfinityStatusLbl, resStatusDotAmber, "Streamer.bot WS server is off")
		if v.tikfinityStartSBBtn != nil {
			v.tikfinityStartSBBtn.Show()
		}
		if v.tikfinityTestBtn != nil {
			v.tikfinityTestBtn.Disable()
		}
	case clients == 0:
		setStatusIndicator(v.tikfinityStatusDot, v.tikfinityStatusLbl, resStatusDotAmber, "Waiting for TikFinity on "+dedAddr)
		if v.tikfinityStartSBBtn != nil {
			v.tikfinityStartSBBtn.Hide()
		}
		if v.tikfinityTestBtn != nil {
			v.tikfinityTestBtn.Enable()
		}
	default:
		setStatusIndicator(v.tikfinityStatusDot, v.tikfinityStatusLbl, resStatusDotGreen, fmt.Sprintf("Ready (%d SB WS client(s) connected)", clients))
		if v.tikfinityStartSBBtn != nil {
			v.tikfinityStartSBBtn.Hide()
		}
		if v.tikfinityTestBtn != nil {
			v.tikfinityTestBtn.Enable()
		}
	}
}

func (v *TikTokTabView) buildReadRulesCard(pCfg config.PlatformConfig) *SectionCard {
	rr := pCfg.ReadRules

	v.allChatCheck = widget.NewCheck("Read All Chat Messages", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.AllChat = b
			c.Platforms["tiktok"] = p
		})
	})
	v.allChatCheck.SetChecked(rr.AllChat)

	v.prefixEntry = NewScrollPassEntry()
	v.prefixEntry.SetPlaceHolder("!tts")
	pref := rr.Prefix
	if pref == "" {
		pref = "!tts"
	}
	v.prefixEntry.SetText(pref)
	if !rr.PrefixOnly {
		v.prefixEntry.Disable()
	}
	v.prefixEntry.OnChanged = func(val string) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.Prefix = strings.TrimSpace(val)
			c.Platforms["tiktok"] = p
		})
	}

	v.prefixCheck = widget.NewCheck("Prefix / Command Only", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.PrefixOnly = b
			c.Platforms["tiktok"] = p
		})
		if b {
			v.prefixEntry.Enable()
		} else {
			v.prefixEntry.Disable()
		}
	})
	v.prefixCheck.SetChecked(rr.PrefixOnly)
	prefixRow := container.NewBorder(nil, nil, v.prefixCheck, nil, v.prefixEntry)

	updateFanClubLevelEntryState := func() {
		if v.fanClubLevelEntry == nil {
			return
		}
		fcChk := v.roleChecks["fan_club"]
		if v.roleGatedCheck != nil && v.roleGatedCheck.Checked && fcChk != nil && fcChk.Checked {
			v.fanClubLevelEntry.Enable()
		} else {
			v.fanClubLevelEntry.Disable()
		}
	}

	v.roleGatedCheck = widget.NewCheck("Role Gated (Only read messages from checked roles):", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.RoleGated = b
			c.Platforms["tiktok"] = p
		})
		for _, chk := range v.roleChecks {
			if b {
				chk.Enable()
			} else {
				chk.Disable()
			}
		}
		updateFanClubLevelEntryState()
	})
	v.roleGatedCheck.SetChecked(rr.RoleGated)

	activeRoles := make(map[string]bool)
	for _, r := range rr.Roles {
		activeRoles[strings.ToLower(r)] = true
	}

	roleDefs := []struct {
		key   string
		label string
	}{
		{"broadcaster", "Host / Broadcaster"},
		{"mod", "Moderator"},
		{"vip", "Top Gifter / VIP"},
		{"subscriber", "Super Fan / Subscriber"},
		{"fan_club", "Fan Club"},
	}
	roleBoxes := container.NewHBox()
	for _, rd := range roleDefs {
		rKey := rd.key
		chk := widget.NewCheck(rd.label, nil)
		v.roleChecks[rKey] = chk
		chk.SetChecked(activeRoles[rKey])
		if !rr.RoleGated {
			chk.Disable()
		}
		chk.OnChanged = func(b bool) {
			v.saveRoles()
			updateFanClubLevelEntryState()
		}
		roleBoxes.Add(chk)
	}

	minLvl := max(rr.MinFanClubLevel, 1)
	v.fanClubLevelEntry = NewScrollPassEntry()
	v.fanClubLevelEntry.SetPlaceHolder("1")
	v.fanClubLevelEntry.SetText(strconv.Itoa(minLvl))
	v.fanClubLevelEntry.OnChanged = func(val string) {
		lvl, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || lvl < 1 {
			lvl = 1
		}
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.MinFanClubLevel = lvl
			c.Platforms["tiktok"] = p
		})
	}
	updateFanClubLevelEntryState()

	roleBoxes.Add(widget.NewLabel("Min Lv:"))
	roleBoxes.Add(container.NewGridWrap(fyne.NewSize(55, v.fanClubLevelEntry.MinSize().Height), v.fanClubLevelEntry))

	v.paidOnlyCheck = widget.NewCheck("Paid Only (Only read TikTok Gifts)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.PaidOnly = b
			c.Platforms["tiktok"] = p
		})
	})
	v.paidOnlyCheck.SetChecked(rr.PaidOnly)

	v.ignorePrefixEntry = NewScrollPassEntry()
	v.ignorePrefixEntry.SetPlaceHolder("!, ?")
	ignPrefStr := strings.Join(rr.IgnoredPrefixes, ", ")
	if ignPrefStr == "" && rr.IgnorePrefixes {
		ignPrefStr = "!"
	}
	v.ignorePrefixEntry.SetText(ignPrefStr)
	if !rr.IgnorePrefixes {
		v.ignorePrefixEntry.Disable()
	}
	v.ignorePrefixEntry.OnChanged = func(val string) {
		var prefixes []string
		for part := range strings.SplitSeq(val, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				prefixes = append(prefixes, p)
			}
		}
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.IgnoredPrefixes = prefixes
			c.Platforms["tiktok"] = p
		})
	}

	v.ignorePrefixCheck = widget.NewCheck("Ignore Bot Commands / Prefixes:", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			p.ReadRules.IgnorePrefixes = b
			c.Platforms["tiktok"] = p
		})
		if b {
			v.ignorePrefixEntry.Enable()
		} else {
			v.ignorePrefixEntry.Disable()
		}
	})
	v.ignorePrefixCheck.SetChecked(rr.IgnorePrefixes)
	ignorePrefixRow := container.NewBorder(nil, nil, v.ignorePrefixCheck, nil, v.ignorePrefixEntry)

	cardContent := container.NewVBox(
		v.allChatCheck,
		ignorePrefixRow,
		prefixRow,
		v.roleGatedCheck,
		indentLeft(28, roleBoxes),
		v.paidOnlyCheck,
	)

	return NewSectionCard("Read Rules", "Control which TikTok messages are spoken aloud", cardContent)
}

func (v *TikTokTabView) buildNotificationsCard(pCfg config.PlatformConfig) *SectionCard {
	v.notifChecks = nil
	v.notifEntries = nil
	v.notifHelpMarkers = nil
	v.notifMinEntries = nil

	notifsList := container.NewVBox()

	giftNotif, ok := pCfg.Notifications["gift"]
	if !ok {
		giftNotif = config.NotificationEventConfig{
			Enabled:   true,
			Template:  "{user} sent {count} {gift}!",
			Threshold: 0,
		}
	}

	giftCheck := widget.NewCheck("TikTok Gifts (2s Combo Debounced)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			if p.Notifications == nil {
				p.Notifications = make(map[string]config.NotificationEventConfig)
			}
			n := p.Notifications["gift"]
			n.Enabled = b
			p.Notifications["gift"] = n
			c.Platforms["tiktok"] = p
		})
	})
	giftCheck.SetChecked(giftNotif.Enabled)

	giftTmplEntry := NewScrollPassEntry()
	giftTmplEntry.SetPlaceHolder("{user} sent {count} {gift}!")
	giftTmplEntry.SetText(giftNotif.Template)
	giftTmplEntry.OnChanged = func(val string) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			if p.Notifications == nil {
				p.Notifications = make(map[string]config.NotificationEventConfig)
			}
			n := p.Notifications["gift"]
			n.Template = val
			p.Notifications["gift"] = n
			c.Platforms["tiktok"] = p
		})
	}

	minDiamondsEntry := NewScrollPassEntry()
	minDiamondsEntry.SetPlaceHolder("0")
	minDiamondsEntry.SetText(strconv.FormatInt(int64(giftNotif.Threshold), 10))
	minDiamondsEntry.OnChanged = func(val string) {
		parsed, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err != nil || parsed < 0 {
			parsed = 0
		}
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			if p.Notifications == nil {
				p.Notifications = make(map[string]config.NotificationEventConfig)
			}
			n := p.Notifications["gift"]
			n.Threshold = parsed
			p.Notifications["gift"] = n
			c.Platforms["tiktok"] = p
		})
	}

	giftVars := EventTemplateVars("tiktok", "gift")
	giftHelp := newTemplateHelpMarker(v.window, "gift", "TikTok Gifts", giftVars, v.onStatus, &giftTmplEntry.Entry)
	minBox := container.NewHBox(container.NewCenter(giftHelp), widget.NewLabel("Min Diamonds:"), minDiamondsEntry)
	giftRow := container.NewBorder(nil, nil, giftCheck, minBox, giftTmplEntry)
	notifsList.Add(giftRow)

	v.notifChecks = append(v.notifChecks, giftCheck)
	v.notifEntries = append(v.notifEntries, giftTmplEntry)
	v.notifHelpMarkers = append(v.notifHelpMarkers, giftHelp)
	v.notifMinEntries = append(v.notifMinEntries, minDiamondsEntry)

	followNotif, ok := pCfg.Notifications["follow"]
	if !ok {
		followNotif = config.NotificationEventConfig{
			Enabled:  false,
			Template: "{user} followed on TikTok!",
		}
	}

	followCheck := widget.NewCheck("New Followers", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			if p.Notifications == nil {
				p.Notifications = make(map[string]config.NotificationEventConfig)
			}
			n := p.Notifications["follow"]
			n.Enabled = b
			p.Notifications["follow"] = n
			c.Platforms["tiktok"] = p
		})
	})
	followCheck.SetChecked(followNotif.Enabled)

	followTmplEntry := NewScrollPassEntry()
	followTmplEntry.SetPlaceHolder("{user} followed on TikTok!")
	followTmplEntry.SetText(followNotif.Template)
	followTmplEntry.OnChanged = func(val string) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["tiktok"]
			if p.Notifications == nil {
				p.Notifications = make(map[string]config.NotificationEventConfig)
			}
			n := p.Notifications["follow"]
			n.Template = val
			p.Notifications["follow"] = n
			c.Platforms["tiktok"] = p
		})
	}

	followVars := EventTemplateVars("tiktok", "follow")
	followHelp := newTemplateHelpMarker(v.window, "follow", "Followers", followVars, v.onStatus, &followTmplEntry.Entry)
	followRight := container.NewHBox(container.NewCenter(followHelp), container.NewGridWrap(fyne.NewSize(155, 36), widget.NewLabel("")))
	followRow := container.NewBorder(nil, nil, followCheck, followRight, followTmplEntry)
	notifsList.Add(followRow)

	v.notifChecks = append(v.notifChecks, followCheck)
	v.notifEntries = append(v.notifEntries, followTmplEntry)
	v.notifHelpMarkers = append(v.notifHelpMarkers, followHelp)

	extraEvents := []struct {
		key       string
		label     string
		fallback  string
		defaultOn bool
	}{
		{"sub", "New Super Fan (Sub)", "{user} became a Super Fan!", true},
		{"resub", "Super Fan Renewal", "{user} has been a Super Fan for {months} months!", true},
		{"gift_sub", "Gifted Super Fans", "{user} gifted {count} Super Fan memberships!", true},
		{"share", "Stream Shares", "{user} shared the stream!", false},
	}

	for _, ev := range extraEvents {
		eventKey := ev.key
		label := ev.label
		fallback := ev.fallback

		notif, ok := pCfg.Notifications[eventKey]
		if !ok {
			notif = config.NotificationEventConfig{
				Enabled:  ev.defaultOn,
				Template: fallback,
			}
		}

		chk := widget.NewCheck(label, func(b bool) {
			v.updateConfig(func(c *config.Config) {
				p := c.Platforms["tiktok"]
				if p.Notifications == nil {
					p.Notifications = make(map[string]config.NotificationEventConfig)
				}
				n := p.Notifications[eventKey]
				n.Enabled = b
				p.Notifications[eventKey] = n
				c.Platforms["tiktok"] = p
			})
		})
		chk.SetChecked(notif.Enabled)

		tmplEntry := NewScrollPassEntry()
		tmplEntry.SetPlaceHolder(fallback)
		tmplEntry.SetText(notif.Template)
		tmplEntry.OnChanged = func(val string) {
			v.updateConfig(func(c *config.Config) {
				p := c.Platforms["tiktok"]
				if p.Notifications == nil {
					p.Notifications = make(map[string]config.NotificationEventConfig)
				}
				n := p.Notifications[eventKey]
				n.Template = val
				p.Notifications[eventKey] = n
				c.Platforms["tiktok"] = p
			})
		}

		vars := EventTemplateVars("tiktok", eventKey)
		helpMarker := newTemplateHelpMarker(v.window, eventKey, label, vars, v.onStatus, &tmplEntry.Entry)
		rightWidget := container.NewHBox(container.NewCenter(helpMarker), container.NewGridWrap(fyne.NewSize(155, 36), widget.NewLabel("")))

		v.notifChecks = append(v.notifChecks, chk)
		v.notifEntries = append(v.notifEntries, tmplEntry)
		v.notifHelpMarkers = append(v.notifHelpMarkers, helpMarker)

		notifsList.Add(container.NewBorder(nil, nil, chk, rightWidget, tmplEntry))
	}

	return NewSectionCard("Notification Events", "Spoken alert templates for TikTok Gifts, Super Fans, Follows & Shares", notifsList)
}

func (v *TikTokTabView) buildOverridesCard(_ config.PlatformConfig) *SectionCard {
	v.overrides = NewPlatformOverridesControl(
		v.window,
		v.session,
		"tiktok",
		"TikTok",
		v.updateConfig,
		func(msg string) {
			if v.onStatus != nil {
				v.onStatus(msg)
			}
		},
	)
	return v.overrides.Card
}

// RefreshVoices updates the platform override voice field when enabled model packs change in Settings.
func (v *TikTokTabView) RefreshVoices() {
	v.ensureBus().Post(func() {
		if !v.closed.Load() && v.overrides != nil {
			v.overrides.Refresh()
		}
	})
}

func (v *TikTokTabView) saveRoles() {
	var roles []string
	for role, chk := range v.roleChecks {
		if chk.Checked {
			roles = append(roles, role)
		}
	}
	v.updateConfig(func(c *config.Config) {
		p := c.Platforms["tiktok"]
		p.ReadRules.Roles = roles
		c.Platforms["tiktok"] = p
	})
}

func (v *TikTokTabView) updateConnectionStatus(enabled bool, username string) {
	if v.statusBadge == nil {
		return
	}
	switch {
	case !enabled:
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotSlate, "Disabled")
	case username == "":
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Needs Username or Live URL")
	default:
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream ("+username+")...")
	}
}

// SetStatusHandler registers a callback invoked when configuration is updated.
func (v *TikTokTabView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
}

func (v *TikTokTabView) updateConfig(fn func(c *config.Config)) {
	if v.initializing {
		return
	}
	if v.session != nil {
		_ = v.session.UpdateConfig(fn)
	}
	if v.onStatus != nil {
		v.onStatus("Settings saved.")
	}
}
