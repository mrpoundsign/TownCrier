package ui

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
)

const kickChannelInfoLookupURL = "https://b3ck.com/kick/info/"

// KickTabView provides the Fyne UI controls for Kick Pusher WebSocket integration.
type KickTabView struct {
	window             fyne.Window
	session            *app.Session
	managedStatusByBus bool
	bus                *UIBus
	ownBus             bool
	tasks              *TaskRunner
	closed             atomic.Bool

	channelEntry       *ScrollPassEntry
	channelRow         *fyne.Container
	statusDot          *canvas.Image
	statusBadge        *widget.Label
	hintLabel          *widget.Label
	modHintLabel       *widget.Label
	oauthStatusLabel   *widget.Label
	oauthConnectBtn    *widget.Button
	oauthDisconnectBtn *widget.Button
	botScopeLabel      *widget.Label
	botScopeRow        *fyne.Container
	infoLink           *widget.Hyperlink
	enableCheck        *widget.Check
	allChatCheck       *widget.Check
	ignorePrefixCheck  *widget.Check
	ignorePrefixEntry  *ScrollPassEntry
	prefixCheck        *widget.Check
	prefixEntry        *ScrollPassEntry
	roleGatedCheck     *widget.Check
	roleChecks         map[string]*widget.Check
	paidOnlyCheck      *widget.Check
	overrides          *PlatformOverridesControl
	connCard           *SectionCard
	rulesCard          *SectionCard
	notifsCard         *SectionCard
	overridesCard      *SectionCard
	panel              *sectionedPanel
	notifChecks        []*widget.Check
	notifEntries       []*ScrollPassEntry
	notifHelpMarkers   []*templateHelpMarker
	notifMinEntries    []*ScrollPassEntry
	ttsEnabled         bool
	onStatus           func(msg string)
	initializing       bool
}

// NewKickTabView creates a new Kick tab view bound to the application session.
func NewKickTabView(w fyne.Window, session *app.Session) *KickTabView {
	ttsOn := true
	if session != nil {
		ttsOn = session.Config().TTS.Enabled
	}
	return &KickTabView{
		window:     w,
		session:    session,
		roleChecks: make(map[string]*widget.Check),
		ttsEnabled: ttsOn,
	}
}

// SetBus attaches a shared UIBus to KickTabView.
func (v *KickTabView) SetBus(bus *UIBus) {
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

func (v *KickTabView) ensureBus() *UIBus {
	if v.bus == nil {
		v.bus = NewUIBus()
		v.ownBus = true
	}
	return v.bus
}

func (v *KickTabView) ensureTasks() *TaskRunner {
	if v.tasks == nil {
		v.tasks = NewTaskRunner(context.Background(), v.ensureBus())
	}
	return v.tasks
}

// Close cancels in-flight Kick OAuth or lookup tasks and closes any owned bus.
func (v *KickTabView) Close() {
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

// Build generates the Fyne CanvasObject for the Kick tab.
func (v *KickTabView) Build() fyne.CanvasObject {
	v.ensureBus()
	v.initializing = true
	defer func() { v.initializing = false }()

	cfg := v.session.Config()
	v.ttsEnabled = cfg.TTS.Enabled
	pCfg, hasKick := cfg.Platforms["kick"]
	if !hasKick {
		pCfg = config.DefaultConfig().Platforms["kick"]
	}

	v.connCard = v.buildConnectionCard(pCfg)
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
		v.rulesCard,
		v.notifsCard,
		v.overridesCard,
	)

	v.panel = newSectionedPanelVScroll(content, []panelSection{
		{Label: "Connection", Target: v.connCard},
		{Label: "Read Rules", Target: v.rulesCard},
		{Label: "Notifications", Target: v.notifsCard},
		{Label: "Overrides", Target: v.overridesCard},
	})
	return v.panel.Root()
}

// SyncFromConfig updates the Kick tab controls to match the active session configuration.
func (v *KickTabView) SyncFromConfig() {
	if v.session == nil {
		return
	}
	pCfg, ok := v.session.Config().Platforms["kick"]
	if !ok {
		return
	}
	v.initializing = true
	if v.enableCheck != nil {
		v.enableCheck.SetChecked(pCfg.Enabled)
	}
	if v.overrides != nil {
		v.overrides.Refresh()
	}
	v.initializing = false
	v.refreshOAuthState()
	v.updateConnectionStatus(pCfg.Enabled, pCfg.AccountName)
	v.SyncTTSState(v.session.Config().TTS.Enabled)
}

// SyncTTSState updates all Kick TTS-dependent controls to reflect whether TTS is enabled or disabled.
func (v *KickTabView) SyncTTSState(enabled bool) {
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

// UpdateStatus updates the connection status badge on the Kick tab.
func (v *KickTabView) UpdateStatus(status string, detail string) {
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
			setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Connected to Chat (Waiting for Stream)...")
		case "connecting":
			setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Connecting ("+detail+")...")
		case "disconnected":
			switch {
			case v.enableCheck != nil && v.enableCheck.Checked && detail != "" && detail != "Stopped":
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotRed, "Disconnected ("+detail+")")
			case v.enableCheck != nil && v.enableCheck.Checked && v.channelEntry != nil && v.channelEntry.Text != "" && detail == "":
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream ("+v.channelEntry.Text+")...")
			default:
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotSlate, "Disconnected")
			}
		default:
			if v.enableCheck != nil && v.enableCheck.Checked && v.channelEntry != nil && v.channelEntry.Text != "" {
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream ("+v.channelEntry.Text+")...")
			} else {
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotSlate, "Disconnected")
			}
		}
	})
}

func (v *KickTabView) buildConnectionCard(pCfg config.PlatformConfig) *SectionCard {
	v.statusDot = newStatusDotIcon(resStatusDotSlate)
	v.statusBadge = widget.NewLabelWithStyle("Disconnected", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	v.channelEntry = NewScrollPassEntry()
	v.channelEntry.SetPlaceHolder("e.g. channelname, channelname#chatroom_id, or channelname#channel_id:chatroom_id")
	v.channelEntry.SetText(pCfg.AccountName)

	v.enableCheck = widget.NewCheck("Enable Kick Integration", nil)
	v.enableCheck.SetChecked(pCfg.Enabled)
	v.enableCheck.OnChanged = func(b bool) {
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["kick"]
			if !ok {
				p = config.DefaultConfig().Platforms["kick"]
			}
			p.Enabled = b
			p.EverEnabled = true
			c.Platforms["kick"] = p
		})
		v.updateConnectionStatus(b, v.channelEntry.Text)
	}

	v.channelEntry.OnChanged = func(val string) {
		trimmed := strings.TrimSpace(val)
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["kick"]
			if !ok {
				p = config.DefaultConfig().Platforms["kick"]
			}
			p.AccountName = trimmed
			c.Platforms["kick"] = p
		})
		v.updateConnectionStatus(v.enableCheck.Checked, trimmed)
	}

	v.updateConnectionStatus(pCfg.Enabled, pCfg.AccountName)

	if !v.managedStatusByBus {
		v.session.SetOnKickStatus(func(status string, detail string) {
			v.UpdateStatus(status, detail)
		})
	}

	v.hintLabel = widget.NewLabel("Unofficial Pusher WebSocket Connector (may break if Kick changes internal schema): Enter your Kick channel name or URL. Chat, subscriptions, gifted subs, and moderation deletions stream with zero OAuth required. Tip: If Cloudflare blocks automatic channel lookup, enter channelname#chatroom_id (or channelname#channel_id:chatroom_id).")
	v.hintLabel.Wrapping = fyne.TextWrapWord

	lookupURL, _ := url.Parse(kickChannelInfoLookupURL)
	v.infoLink = widget.NewHyperlink("Look up Kick Channel & Chatroom ID (b3ck.com/kick/info)", lookupURL)

	v.modHintLabel = widget.NewLabel("Optional OAuth: Sign in with Kick (OAuth 2.1 PKCE) to enable official Public API v1 channel/live detection and Chat Log moderation (Delete, Timeout, Ban).")
	v.modHintLabel.Wrapping = fyne.TextWrapWord

	v.oauthStatusLabel = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.oauthConnectBtn = widget.NewButton("Connect Kick OAuth", func() {
		v.startOAuthFlow()
	})
	v.oauthConnectBtn.Importance = widget.HighImportance

	v.oauthDisconnectBtn = widget.NewButton("Disconnect", func() {
		v.ensureTasks().CancelKey("oauth_pkce")
		if v.session != nil && v.session.KickOAuth() != nil {
			_ = v.session.KickOAuth().Disconnect()
		}
		v.refreshOAuthState()
		if v.onStatus != nil {
			v.onStatus("Disconnected Kick OAuth.")
		}
	})

	v.channelRow = container.NewBorder(nil, nil, widget.NewLabel("Kick Channel or URL:"), nil, v.channelEntry)

	if v.session != nil && v.session.KickOAuth() != nil {
		v.session.KickOAuth().AddOnAuthChange(func() {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Post(func() {
				if !v.closed.Load() {
					v.refreshOAuthState()
				}
			})
		})
	}

	grantKickScopesBtn := widget.NewButtonWithIcon("Re-authorize Kick", theme.ConfirmIcon(), func() {
		v.startOAuthFlow()
	})
	grantKickScopesBtn.Importance = widget.HighImportance
	v.botScopeLabel = widget.NewLabel("Connected Kick account is missing Bot Action permissions.")
	v.botScopeLabel.Wrapping = fyne.TextWrapWord
	v.botScopeRow = container.NewBorder(nil, nil, nil, container.NewCenter(grantKickScopesBtn), v.botScopeLabel)
	v.botScopeRow.Hide()

	v.refreshOAuthState()

	oauthRow := container.NewHBox(v.oauthStatusLabel, v.oauthConnectBtn, v.oauthDisconnectBtn)

	cardContent := container.NewVBox(
		v.enableCheck,
		v.channelRow,
		newStatusIndicatorRow(v.statusDot, v.statusBadge),
		v.hintLabel,
		v.infoLink,
		widget.NewSeparator(),
		oauthRow,
		v.botScopeRow,
		v.modHintLabel,
	)

	return NewSectionCard("Kick Connection", "Connects to Kick live chat & events via Pusher WebSocket + Official API v1", cardContent)
}

func (v *KickTabView) refreshOAuthState() {
	hasTok := v.session != nil && v.session.KickOAuth() != nil && v.session.KickOAuth().HasToken()
	var slug string
	if hasTok {
		if tok, err := v.session.KickOAuth().LoadToken(); err == nil && tok != nil {
			slug = tok.Slug
			if slug == "" {
				v.ensureTasks().RunLatest("oauth_channel_backfill", func(parentCtx context.Context) UIEvent {
					ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
					defer cancel()
					if _, fetchedSlug, _, fErr := v.session.KickOAuth().FetchAuthenticatedChannel(ctx); fErr == nil && fetchedSlug != "" {
						return uiPostEvent{fn: func() {
							if !v.closed.Load() {
								v.refreshOAuthState()
							}
						}}
					}
					return nil
				})
			} else if v.channelEntry != nil && strings.TrimSpace(v.channelEntry.Text) == "" {
				v.channelEntry.SetText(slug)
			}
		}
	}

	if v.channelRow != nil {
		if hasTok {
			v.channelRow.Hide()
		} else {
			v.channelRow.Show()
		}
	}
	if v.hintLabel != nil {
		if hasTok {
			v.hintLabel.Hide()
		} else {
			v.hintLabel.Show()
		}
	}
	if v.infoLink != nil {
		if hasTok {
			v.infoLink.Hide()
		} else {
			v.infoLink.Show()
		}
	}
	if v.modHintLabel != nil {
		if hasTok {
			v.modHintLabel.SetText("Authenticated Mode: Official Kick Public API v1 channel & live stream detection and Chat Log moderation (Delete, Timeout, Ban) are active.")
		} else {
			v.modHintLabel.SetText("Optional OAuth: Sign in with Kick (OAuth 2.1 PKCE) to enable official Public API v1 channel/live detection and Chat Log moderation (Delete, Timeout, Ban).")
		}
	}
	if v.oauthStatusLabel != nil {
		if hasTok {
			if slug != "" {
				v.oauthStatusLabel.SetText("Kick OAuth: Connected (@" + slug + ")")
			} else {
				v.oauthStatusLabel.SetText("Kick OAuth: Connected")
			}
		} else {
			v.oauthStatusLabel.SetText("Kick OAuth: Not Connected")
		}
	}
	if v.oauthConnectBtn != nil {
		if hasTok {
			v.oauthConnectBtn.SetText("Reconnect Kick OAuth")
			v.oauthConnectBtn.Importance = widget.MediumImportance
		} else {
			v.oauthConnectBtn.SetText("Connect Kick OAuth")
			v.oauthConnectBtn.Importance = widget.HighImportance
		}
		v.oauthConnectBtn.Enable()
		v.oauthConnectBtn.Refresh()
	}
	if v.oauthDisconnectBtn != nil {
		if hasTok {
			v.oauthDisconnectBtn.Show()
		} else {
			v.oauthDisconnectBtn.Hide()
		}
	}
	if v.botScopeRow != nil {
		if hasTok && v.session != nil && v.session.KickOAuth() != nil {
			if missing := v.session.KickOAuth().MissingScopes(kick.BotWriteKickScopes); len(missing) > 0 {
				if v.botScopeLabel != nil {
					v.botScopeLabel.SetText("Connected Kick account is missing Bot Action permission(s): " + strings.Join(missing, ", ") + ". Re-authorize to enable Kick stream updates and reward toggles.")
				}
				v.botScopeRow.Show()
			} else {
				v.botScopeRow.Hide()
			}
		} else {
			v.botScopeRow.Hide()
		}
	}
}

func (v *KickTabView) startOAuthFlow() {
	if v.session == nil || v.session.KickOAuth() == nil {
		return
	}
	if v.oauthConnectBtn != nil {
		v.oauthConnectBtn.SetText("Waiting for Kick Sign-In...")
		v.oauthConnectBtn.Disable()
	}
	if v.oauthStatusLabel != nil {
		v.oauthStatusLabel.SetText("Authorize TownCrier on Kick in browser...")
	}

	v.ensureTasks().RunLatest("oauth_pkce", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 2*time.Minute)
		defer cancel()
		tok, err := v.session.KickOAuth().AuthenticatePKCE(ctx, func(authURL string) error {
			u, err := url.Parse(authURL)
			if err != nil {
				return err
			}
			return openExternalURL(u)
		})
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err == nil && tok != nil && tok.Slug != "" && v.channelEntry != nil {
				cur := strings.TrimSpace(v.channelEntry.Text)
				if cur == "" || (!strings.EqualFold(cur, tok.Slug) && !strings.HasPrefix(strings.ToLower(cur), strings.ToLower(tok.Slug)+"#")) {
					v.channelEntry.SetText(tok.Slug)
				}
			}
			v.refreshOAuthState()
			if err != nil {
				if v.onStatus != nil {
					v.onStatus("Warning: Kick OAuth error: " + err.Error())
				}
				return
			}
			if v.onStatus != nil {
				if tok != nil && tok.Slug != "" {
					v.onStatus("Kick OAuth connected (@" + tok.Slug + ").")
				} else {
					v.onStatus("Kick OAuth connected.")
				}
			}
		}}
	})
}

func (v *KickTabView) buildReadRulesCard(pCfg config.PlatformConfig) *SectionCard {
	rr := pCfg.ReadRules

	v.allChatCheck = widget.NewCheck("Read All Chat Messages", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["kick"]
			p.ReadRules.AllChat = b
			c.Platforms["kick"] = p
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
			p := c.Platforms["kick"]
			p.ReadRules.Prefix = strings.TrimSpace(val)
			c.Platforms["kick"] = p
		})
	}

	v.prefixCheck = widget.NewCheck("Prefix / Command Only", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["kick"]
			p.ReadRules.PrefixOnly = b
			c.Platforms["kick"] = p
		})
		if b {
			v.prefixEntry.Enable()
		} else {
			v.prefixEntry.Disable()
		}
	})
	v.prefixCheck.SetChecked(rr.PrefixOnly)
	prefixRow := container.NewBorder(nil, nil, v.prefixCheck, nil, v.prefixEntry)

	v.roleGatedCheck = widget.NewCheck("Role Gated (Only read messages from checked roles):", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["kick"]
			p.ReadRules.RoleGated = b
			c.Platforms["kick"] = p
		})
		for _, chk := range v.roleChecks {
			if b {
				chk.Enable()
			} else {
				chk.Disable()
			}
		}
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
		{"broadcaster", "Broadcaster"},
		{"mod", "Moderator"},
		{"vip", "VIP"},
		{"og", "OG / Founder"},
		{"subscriber", "Subscriber"},
		{"follower", "Follower"},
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
		}
		roleBoxes.Add(chk)
	}

	v.paidOnlyCheck = widget.NewCheck("Paid Only (Only read Subscriptions and Gifted Subs)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["kick"]
			p.ReadRules.PaidOnly = b
			c.Platforms["kick"] = p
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
			p := c.Platforms["kick"]
			p.ReadRules.IgnoredPrefixes = prefixes
			c.Platforms["kick"] = p
		})
	}

	v.ignorePrefixCheck = widget.NewCheck("Ignore Bot Commands / Prefixes:", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["kick"]
			p.ReadRules.IgnorePrefixes = b
			c.Platforms["kick"] = p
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

	return NewSectionCard("Read Rules", "Control which Kick messages are spoken aloud", cardContent)
}

func (v *KickTabView) buildNotificationsCard(pCfg config.PlatformConfig) *SectionCard {
	v.notifChecks = nil
	v.notifEntries = nil
	v.notifHelpMarkers = nil
	v.notifMinEntries = nil

	notifsList := container.NewVBox()

	events := []struct {
		key          string
		label        string
		fallback     string
		hasThreshold bool
	}{
		{"sub", "New Subscriber", "{user} just subscribed on Kick!", false},
		{"resub", "Resubscription", "{user} resubscribed for {months} months!", false},
		{"gift_sub", "Gifted Subscriptions", "{user} gifted {count} subscriptions!", true},
		{"gift", "Gifts / Kicks", "{user} sent {count} {reward}: {message}", true},
		{"redemption", "Channel Reward Redemption", "{user} redeemed {reward}: {message}", false},
		{"raid", "Host / Raid", "{user} hosted with {viewers} viewers!", true},
		{"follow", "New Followers", "{user} followed on Kick!", false},
	}

	for _, ev := range events {
		eventKey := ev.key
		label := ev.label
		fallback := ev.fallback

		notif, ok := pCfg.Notifications[eventKey]
		if !ok {
			notif = config.NotificationEventConfig{
				Enabled:  eventKey != "follow",
				Template: fallback,
			}
		}

		enabledCheck := widget.NewCheck(label, func(b bool) {
			v.updateConfig(func(c *config.Config) {
				p := c.Platforms["kick"]
				if p.Notifications == nil {
					p.Notifications = make(map[string]config.NotificationEventConfig)
				}
				n := p.Notifications[eventKey]
				n.Enabled = b
				p.Notifications[eventKey] = n
				c.Platforms["kick"] = p
			})
		})
		enabledCheck.SetChecked(notif.Enabled)

		tmplEntry := NewScrollPassEntry()
		tmplEntry.SetText(notif.Template)
		tmplEntry.OnChanged = func(val string) {
			v.updateConfig(func(c *config.Config) {
				p := c.Platforms["kick"]
				if p.Notifications == nil {
					p.Notifications = make(map[string]config.NotificationEventConfig)
				}
				n := p.Notifications[eventKey]
				n.Template = val
				p.Notifications[eventKey] = n
				c.Platforms["kick"] = p
			})
		}

		var rightWidget fyne.CanvasObject
		vars := EventTemplateVars("kick", eventKey)
		helpMarker := newTemplateHelpMarker(v.window, eventKey, label, vars, v.onStatus, &tmplEntry.Entry)

		v.notifChecks = append(v.notifChecks, enabledCheck)
		v.notifEntries = append(v.notifEntries, tmplEntry)
		v.notifHelpMarkers = append(v.notifHelpMarkers, helpMarker)

		if ev.hasThreshold {
			minEntry := NewScrollPassEntry()
			minEntry.SetPlaceHolder("0")
			if notif.Threshold > 0 {
				minEntry.SetText(strconv.FormatFloat(notif.Threshold, 'f', -1, 64))
			}
			minEntry.OnChanged = func(val string) {
				parsed, _ := strconv.ParseFloat(strings.TrimSpace(val), 64)
				if parsed < 0 {
					parsed = 0
				}
				v.updateConfig(func(c *config.Config) {
					p := c.Platforms["kick"]
					if p.Notifications == nil {
						p.Notifications = make(map[string]config.NotificationEventConfig)
					}
					n := p.Notifications[eventKey]
					n.Threshold = parsed
					p.Notifications[eventKey] = n
					c.Platforms["kick"] = p
				})
			}
			v.notifMinEntries = append(v.notifMinEntries, minEntry)
			rightWidget = container.NewHBox(
				container.NewCenter(helpMarker),
				widget.NewLabel("Min:"),
				container.NewGridWrap(fyne.NewSize(70, 36), minEntry),
			)
		} else {
			rightWidget = container.NewHBox(
				container.NewCenter(helpMarker),
				container.NewGridWrap(fyne.NewSize(108, 36), widget.NewLabel("")),
			)
		}

		row := container.NewBorder(nil, nil, enabledCheck, rightWidget, tmplEntry)
		notifsList.Add(row)
	}

	return NewSectionCard("Notification Events", "Spoken alert templates and minimum thresholds for Kick Subscriptions, Gifted Subs, Gifts, Hosts & Follows", notifsList)
}

func (v *KickTabView) buildOverridesCard(_ config.PlatformConfig) *SectionCard {
	v.overrides = NewPlatformOverridesControl(
		v.window,
		v.session,
		"kick",
		"Kick",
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
func (v *KickTabView) RefreshVoices() {
	v.ensureBus().Post(func() {
		if !v.closed.Load() && v.overrides != nil {
			v.overrides.Refresh()
		}
	})
}

func (v *KickTabView) saveRoles() {
	var roles []string
	for role, chk := range v.roleChecks {
		if chk.Checked {
			roles = append(roles, role)
		}
	}
	v.updateConfig(func(c *config.Config) {
		p := c.Platforms["kick"]
		p.ReadRules.Roles = roles
		c.Platforms["kick"] = p
	})
}

func (v *KickTabView) updateConnectionStatus(enabled bool, channel string) {
	if v.statusBadge == nil {
		return
	}
	switch {
	case !enabled:
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotSlate, "Disabled")
	case channel == "":
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Needs Kick Channel or URL")
	default:
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream ("+channel+")...")
	}
}

// SetStatusHandler registers a callback invoked when configuration is updated.
func (v *KickTabView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
}

func (v *KickTabView) updateConfig(fn func(c *config.Config)) {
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
