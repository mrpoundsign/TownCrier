package ui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
)

// TwitchTabView provides the full Fyne UI controls for Twitch platform integration.
type TwitchTabView struct {
	window             fyne.Window
	session            *app.Session
	managedStatusByBus bool
	bus                *UIBus
	ownBus             bool
	tasks              *TaskRunner
	closed             atomic.Bool

	channelEntry        *ScrollPassEntry
	channelRow          *fyne.Container
	hintLabel           *widget.Label
	statusDot           *cachedSVGImage
	statusBadge         *widget.Label
	oauthDot            *cachedSVGImage
	oauthStatusLabel    *widget.Label
	oauthBadgeSlot      *fyne.Container
	connectBtn          *widget.Button
	botScopeLabel       *widget.Label
	botScopeRow         *fyne.Container
	botAccountStatusLbl *widget.Label
	botConnectBtn       *widget.Button
	botReauthBtn        *widget.Button
	botAcctScopeLabel   *widget.Label
	botAcctScopeRow     *fyne.Container
	enableCheck         *widget.Check
	allChatCheck        *widget.Check
	allChatHintWrap     fyne.CanvasObject
	ignorePrefixCheck   *widget.Check
	ignorePrefixEntry   *ScrollPassEntry
	prefixCheck         *widget.Check
	prefixEntry         *ScrollPassEntry
	roleGatedCheck      *widget.Check
	roleChecks          map[string]*widget.Check
	roleBoxesWrap       fyne.CanvasObject
	roleHintWrap        fyne.CanvasObject
	paidOnlyCheck       *widget.Check
	rewardEntry         *ScrollPassEntry
	rewardOAuthHint     *widget.Label
	modCmdsCheck        *widget.Check
	followCheck         *widget.Check
	followTmplEntry     *ScrollPassEntry
	redemptionCheck     *widget.Check
	redemptionTmplEntry *ScrollPassEntry
	followOAuthHint     *widget.Label
	overrides           *PlatformOverridesControl
	connCard            *SectionCard
	rulesCard           *SectionCard
	settingsCard        *SectionCard
	notifsCard          *SectionCard
	overridesCard       *SectionCard
	panel               *sectionedPanel
	notifChecks         []*widget.Check
	notifEntries        []*ScrollPassEntry
	notifHelpMarkers    []*templateHelpMarker
	notifMinEntries     []*ScrollPassEntry
	ttsEnabled          bool
	onStatus            func(msg string)
	initializing        bool
}

// NewTwitchTabView creates a new Twitch tab view bound to the application session.
func NewTwitchTabView(w fyne.Window, session *app.Session) *TwitchTabView {
	ttsOn := true
	if session != nil {
		ttsOn = session.Config().TTS.Enabled
	}
	return &TwitchTabView{
		window:     w,
		session:    session,
		roleChecks: make(map[string]*widget.Check),
		ttsEnabled: ttsOn,
	}
}

// SetBus attaches a shared UIBus to TwitchTabView.
func (v *TwitchTabView) SetBus(bus *UIBus) {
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

func (v *TwitchTabView) ensureBus() *UIBus {
	if v.bus == nil {
		v.bus = NewUIBus()
		v.ownBus = true
	}
	return v.bus
}

func (v *TwitchTabView) ensureTasks() *TaskRunner {
	if v.tasks == nil {
		v.tasks = NewTaskRunner(context.Background(), v.ensureBus())
	}
	return v.tasks
}

// Close cancels in-flight Twitch OAuth or lookup tasks and closes any owned bus.
func (v *TwitchTabView) Close() {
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

// Build generates the Fyne CanvasObject for the Twitch tab.
func (v *TwitchTabView) Build() fyne.CanvasObject {
	v.ensureBus()
	v.initializing = true
	defer func() { v.initializing = false }()

	cfg := v.session.Config()
	v.ttsEnabled = cfg.TTS.Enabled
	pCfg, hasTwitch := cfg.Platforms["twitch"]
	if !hasTwitch {
		pCfg = config.DefaultConfig().Platforms["twitch"]
	}

	v.connCard = v.buildConnectionCard(pCfg)
	v.rulesCard = v.buildReadRulesCard(pCfg)
	v.settingsCard = v.buildTwitchSettingsCard(pCfg)
	v.notifsCard = v.buildNotificationsCard(pCfg)
	v.overridesCard = v.buildOverridesCard(pCfg)

	if !v.ttsEnabled {
		v.rulesCard.Hide()
		v.settingsCard.Hide()
		v.notifsCard.Hide()
		v.overridesCard.Hide()
	}

	v.syncOAuthState()
	v.SyncTTSState(v.ttsEnabled)

	page1 := container.NewVBox(v.connCard, newPaddingBox(0, 6, 0, 0, v.rulesCard))
	page2 := container.NewVBox(v.settingsCard, v.notifsCard)
	page3 := container.NewVBox(v.overridesCard)

	v.panel = newPagedSectionPanel([]panelSection{
		{Label: "Connection & Read Rules", Target: page1},
		{Label: "Features & Alerts", Target: page2},
		{Label: "Voice & Filter Overrides", Target: page3},
	})
	return v.panel.Root()
}

// SyncFromConfig updates the Twitch tab controls to match the active session configuration.
func (v *TwitchTabView) SyncFromConfig() {
	if v.session == nil {
		return
	}
	pCfg, ok := v.session.Config().Platforms["twitch"]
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
	if v.allChatHintWrap != nil {
		if v.allChatCheck != nil && v.allChatCheck.Checked {
			v.allChatHintWrap.Show()
		} else {
			v.allChatHintWrap.Hide()
		}
	}
	v.initializing = false
	v.updateConnectionStatus(pCfg.Enabled, pCfg.AccountName)
	v.SyncTTSState(v.session.Config().TTS.Enabled)
}

// SyncTTSState updates all Twitch TTS-dependent controls to reflect whether TTS is enabled or disabled.
func (v *TwitchTabView) SyncTTSState(enabled bool) {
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
		if v.settingsCard != nil {
			if enabled {
				v.settingsCard.Show()
			} else {
				v.settingsCard.Hide()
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

// UpdateStatus updates the connection status badge on the Twitch tab.
func (v *TwitchTabView) UpdateStatus(status string, detail string) {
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
		default:
			if v.enableCheck != nil && v.enableCheck.Checked && v.channelEntry != nil && v.channelEntry.Text != "" {
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream ("+v.channelEntry.Text+")...")
			} else {
				setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotSlate, "Disconnected")
			}
		}
	})
}

func (v *TwitchTabView) hasOAuth() bool {
	if v.session == nil || v.session.TwitchOAuth() == nil {
		return false
	}
	return v.session.TwitchOAuth().HasToken()
}

func (v *TwitchTabView) syncOAuthState() {
	authed := v.hasOAuth()
	var login string
	if authed && v.session != nil && v.session.TwitchOAuth() != nil {
		_, storedLogin, _ := v.session.TwitchOAuth().StoredUser()
		login = storedLogin
		if login == "" {
			v.ensureTasks().RunLatest("oauth_user_backfill", func(parentCtx context.Context) UIEvent {
				ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
				defer cancel()
				if _, fetchedLogin, _, err := v.session.TwitchOAuth().FetchAuthenticatedUser(ctx); err == nil && fetchedLogin != "" {
					return uiPostEvent{fn: func() {
						if !v.closed.Load() {
							v.syncOAuthState()
						}
					}}
				}
				return nil
			})
		} else if v.channelEntry != nil && strings.TrimSpace(v.channelEntry.Text) == "" {
			v.channelEntry.SetText(login)
		}
	}

	if v.channelRow != nil {
		if authed {
			v.channelRow.Hide()
		} else {
			v.channelRow.Show()
		}
	}
	if v.hintLabel != nil {
		if authed {
			v.hintLabel.Hide()
		} else {
			v.hintLabel.Show()
		}
	}

	if v.oauthBadgeSlot != nil {
		if authed {
			v.oauthBadgeSlot.Objects = []fyne.CanvasObject{NewBadgePill("OAuth Connected", badgeEmerald)}
		} else {
			v.oauthBadgeSlot.Objects = []fyne.CanvasObject{NewBadgePill("OAuth Not Connected", badgeAmber)}
		}
		v.oauthBadgeSlot.Refresh()
	}

	if v.oauthStatusLabel != nil {
		if authed {
			if login != "" {
				setStatusIndicator(v.oauthDot, v.oauthStatusLabel, resStatusDotGreen, "Twitch OAuth: Connected (@"+login+") — Full Helix API & EventSub WebSocket Mode active")
			} else {
				setStatusIndicator(v.oauthDot, v.oauthStatusLabel, resStatusDotGreen, "Twitch OAuth: Connected — Full Helix API & EventSub WebSocket Mode active")
			}
		} else {
			setStatusIndicator(v.oauthDot, v.oauthStatusLabel, resStatusDotSlate, "Helix API & EventSub inactive (public IRC chat active)")
		}
	}

	if v.botScopeRow != nil {
		if authed && v.session != nil && v.session.TwitchOAuth() != nil {
			if missing := v.session.TwitchOAuth().MissingScopes(twitch.BotWriteTwitchScopes); len(missing) > 0 {
				if v.botScopeLabel != nil {
					v.botScopeLabel.SetText("Connected Twitch account is missing Bot Action permission(s): " + strings.Join(missing, ", ") + ". Re-authorize to enable all Twitch Bot Actions.")
				}
				v.botScopeRow.Show()
			} else {
				v.botScopeRow.Hide()
			}
		} else {
			v.botScopeRow.Hide()
		}
	}

	if v.botAccountStatusLbl != nil && v.session != nil && v.session.TwitchBotOAuth() != nil {
		botAuthed := v.session.TwitchBotOAuth().HasToken()
		if botAuthed {
			_, botLogin, _ := v.session.TwitchBotOAuth().StoredUser()
			if botLogin != "" {
				v.botAccountStatusLbl.SetText("Secondary Bot Account: Connected (@" + botLogin + ")")
			} else {
				v.botAccountStatusLbl.SetText("Secondary Bot Account: Connected")
			}
		} else {
			v.botAccountStatusLbl.SetText("Secondary Bot Account: Not connected (uses broadcaster account if unset)")
		}
		if v.botConnectBtn != nil {
			if botAuthed {
				v.botConnectBtn.SetText("Disconnect Bot Account")
			} else {
				v.botConnectBtn.SetText("Connect Bot Account")
			}
		}
		if v.botReauthBtn != nil {
			if botAuthed {
				v.botReauthBtn.Show()
			} else {
				v.botReauthBtn.Hide()
			}
		}
		if v.botAcctScopeRow != nil {
			if botAuthed {
				if missing := v.session.TwitchBotOAuth().MissingScopes(twitch.BotAccountTwitchScopes); len(missing) > 0 {
					if v.botAcctScopeLabel != nil {
						v.botAcctScopeLabel.SetText("Secondary Bot Account is missing permission(s): " + strings.Join(missing, ", ") + ". Re-authorize to use it for Twitch Bot Actions.")
					}
					v.botAcctScopeRow.Show()
				} else {
					v.botAcctScopeRow.Hide()
				}
			} else {
				v.botAcctScopeRow.Hide()
			}
		}
	}

	if v.connectBtn != nil {
		if authed {
			v.connectBtn.SetText("Disconnect Twitch OAuth")
			v.connectBtn.SetIcon(theme.LogoutIcon())
			v.connectBtn.Importance = widget.MediumImportance
		} else {
			v.connectBtn.SetText("Connect with Twitch (OAuth)")
			v.connectBtn.SetIcon(theme.LoginIcon())
			v.connectBtn.Importance = widget.HighImportance
		}
		v.connectBtn.Refresh()
	}

	if v.rewardEntry != nil {
		if authed {
			v.rewardEntry.Enable()
		} else {
			v.rewardEntry.Disable()
		}
	}
	if v.rewardOAuthHint != nil {
		if authed {
			v.rewardOAuthHint.Hide()
		} else {
			v.rewardOAuthHint.Show()
		}
	}

	if v.followCheck != nil {
		if authed {
			v.followCheck.SetText("Follow")
			v.followCheck.Enable()
		} else {
			v.followCheck.SetText("Follow (Requires OAuth)")
			v.followCheck.Disable()
		}
	}
	if v.followTmplEntry != nil {
		if authed {
			v.followTmplEntry.Enable()
		} else {
			v.followTmplEntry.Disable()
		}
	}
	if v.redemptionCheck != nil {
		if authed {
			v.redemptionCheck.SetText("Channel Point Redemption")
			v.redemptionCheck.Enable()
		} else {
			v.redemptionCheck.SetText("Channel Point Redemption (Requires OAuth)")
			v.redemptionCheck.Disable()
		}
	}
	if v.redemptionTmplEntry != nil {
		if authed {
			v.redemptionTmplEntry.Enable()
		} else {
			v.redemptionTmplEntry.Disable()
		}
	}
	if v.followOAuthHint != nil {
		if authed {
			v.followOAuthHint.Hide()
		} else {
			v.followOAuthHint.Show()
		}
	}
}

func (v *TwitchTabView) buildConnectionCard(pCfg config.PlatformConfig) *SectionCard {
	v.statusDot = newStatusDotIcon(resStatusDotSlate)
	v.statusBadge = widget.NewLabelWithStyle("Disconnected", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.oauthDot = newStatusDotIcon(resStatusDotSlate)
	v.oauthStatusLabel = widget.NewLabel("")
	v.oauthBadgeSlot = container.NewHBox()

	v.channelEntry = NewScrollPassEntry()
	v.channelEntry.SetPlaceHolder("e.g. mrpoundsign")
	v.channelEntry.SetText(pCfg.AccountName)

	v.enableCheck = widget.NewCheck("Enable Twitch Integration", nil)
	v.enableCheck.SetChecked(pCfg.Enabled)
	v.enableCheck.OnChanged = func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.Enabled = b
			p.EverEnabled = true
			c.Platforms["twitch"] = p
		})
		v.updateConnectionStatus(b, v.channelEntry.Text)
	}

	v.channelEntry.OnChanged = func(val string) {
		trimmed := strings.TrimSpace(val)
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.AccountName = trimmed
			c.Platforms["twitch"] = p
		})
		v.updateConnectionStatus(v.enableCheck.Checked, trimmed)
	}

	v.updateConnectionStatus(pCfg.Enabled, pCfg.AccountName)

	if !v.managedStatusByBus {
		v.session.SetOnTwitchStatus(func(status string, detail string) {
			v.UpdateStatus(status, detail)
		})
	}

	v.connectBtn = widget.NewButtonWithIcon("Connect with Twitch (OAuth)", theme.LoginIcon(), func() {
		if v.hasOAuth() {
			v.disconnectOAuth()
			return
		}
		v.startOAuthFlow()
	})
	v.connectBtn.Importance = widget.HighImportance

	v.channelRow = NewFormRow(125, "Channel Name:", container.NewHBox(container.New(&fixedWidthLayout{width: 340}, v.channelEntry))).(*fyne.Container)
	v.hintLabel = widget.NewLabel("Enter your Twitch channel for zero-config public chat & alerts, or connect OAuth for Helix API & EventSub (Follows, Channel Points, AutoMod).")
	v.hintLabel.Wrapping = fyne.TextWrapWord

	if v.session != nil && v.session.TwitchOAuth() != nil {
		v.session.TwitchOAuth().SetOnAuthChange(func() {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Post(func() {
				if v.closed.Load() {
					return
				}
				if v.session != nil {
					v.session.RefreshTwitchOAuth()
				}
				v.syncOAuthState()
			})
		})
	}

	grantScopesBtn := widget.NewButtonWithIcon("Re-authorize Twitch", theme.ConfirmIcon(), func() {
		v.startOAuthFlow()
	})
	grantScopesBtn.Importance = widget.HighImportance
	v.botScopeLabel = widget.NewLabel("Connected account is missing Twitch Bot write permissions (chat/announcements/clips/redemptions).")
	v.botScopeLabel.Wrapping = fyne.TextWrapWord
	v.botScopeRow = container.NewBorder(nil, nil, nil, container.NewCenter(grantScopesBtn), v.botScopeLabel)
	v.botScopeRow.Hide()

	v.botAccountStatusLbl = widget.NewLabel("Secondary Bot Account: Not connected (uses broadcaster account if unset)")
	v.botAccountStatusLbl.Wrapping = fyne.TextWrapWord
	v.botConnectBtn = widget.NewButtonWithIcon("Connect Bot Account", theme.LoginIcon(), func() {
		if v.session == nil || v.session.TwitchBotOAuth() == nil {
			return
		}
		botOAuth := v.session.TwitchBotOAuth()
		if botOAuth.HasToken() {
			dialog.ShowConfirm("Disconnect Secondary Bot Account", "Remove stored Twitch Bot OAuth credentials?", func(ok bool) {
				if !ok {
					return
				}
				_ = botOAuth.ClearTokens()
				v.syncOAuthState()
				if v.onStatus != nil {
					v.onStatus("Secondary Twitch bot account disconnected.")
				}
			}, v.window)
			return
		}
		v.startOAuthFlowFor(botOAuth, v.botConnectBtn, "Secondary Twitch Bot Account")
	})
	v.botReauthBtn = widget.NewButtonWithIcon("Re-authorize Bot Account", theme.ViewRefreshIcon(), func() {
		if v.session == nil || v.session.TwitchBotOAuth() == nil {
			return
		}
		v.startOAuthFlowFor(v.session.TwitchBotOAuth(), v.botReauthBtn, "Secondary Twitch Bot Account")
	})
	v.botReauthBtn.Hide()
	botScopeReauthBtn := widget.NewButtonWithIcon("Re-authorize Bot", theme.ConfirmIcon(), func() {
		if v.session == nil || v.session.TwitchBotOAuth() == nil {
			return
		}
		v.startOAuthFlowFor(v.session.TwitchBotOAuth(), v.botReauthBtn, "Secondary Twitch Bot Account")
	})
	botScopeReauthBtn.Importance = widget.HighImportance
	v.botAcctScopeLabel = widget.NewLabel("Secondary Bot Account is missing required chat/moderation permissions.")
	v.botAcctScopeLabel.Wrapping = fyne.TextWrapWord
	v.botAcctScopeRow = container.NewBorder(nil, nil, nil, container.NewCenter(botScopeReauthBtn), v.botAcctScopeLabel)
	v.botAcctScopeRow.Hide()
	if v.session != nil && v.session.TwitchBotOAuth() != nil {
		v.session.TwitchBotOAuth().SetOnAuthChange(func() {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Post(func() {
				if !v.closed.Load() {
					v.syncOAuthState()
				}
			})
		})
	}

	connOAuthRow := NewAccentRowCard(container.NewBorder(
		nil, nil, nil, container.NewHBox(v.oauthBadgeSlot, container.NewCenter(v.connectBtn)),
		container.NewVBox(
			newStatusIndicatorRow(v.statusDot, v.statusBadge),
			newStatusIndicatorRow(v.oauthDot, v.oauthStatusLabel),
		),
	), badgeSky)
	botAcctRow := NewSubgroupBox(container.NewVBox(
		container.NewBorder(
			nil, nil, nil, container.NewHBox(NewBadgePill("Optional", badgeSlate), container.NewCenter(v.botReauthBtn), container.NewCenter(v.botConnectBtn)),
			newStatusIndicatorRow(newStatusDotIcon(resStatusDotSlate), v.botAccountStatusLbl),
		),
		v.botAcctScopeRow,
	))
	cardContent := container.NewVBox(
		v.enableCheck,
		v.channelRow,
		connOAuthRow,
		v.botScopeRow,
		botAcctRow,
		container.NewThemeOverride(v.hintLabel, sharedMutedTextTheme),
	)

	return NewSectionCard("Twitch Connection", "Auto-detects live broadcasts and reads chat & stream events", cardContent)
}

func (v *TwitchTabView) disconnectOAuth() {
	dialog.ShowConfirm("Disconnect Twitch OAuth", "Remove stored Twitch OAuth credentials? Public chat reading will continue to work.", func(ok bool) {
		if !ok {
			return
		}
		if v.session != nil && v.session.TwitchOAuth() != nil {
			_ = v.session.TwitchOAuth().ClearTokens()
		}
		if v.session != nil {
			v.session.RefreshTwitchOAuth()
		}
		v.syncOAuthState()
		if v.onStatus != nil {
			v.onStatus("Twitch OAuth disconnected.")
		}
	}, v.window)
}

func (v *TwitchTabView) startOAuthFlow() {
	if v.session == nil || v.session.TwitchOAuth() == nil {
		return
	}
	v.startOAuthFlowFor(v.session.TwitchOAuth(), v.connectBtn, "TownCrier on Twitch")
}

func (v *TwitchTabView) startOAuthFlowFor(oauthMgr *twitch.OAuthManager, btn *widget.Button, modalSuffix string) {
	if oauthMgr == nil {
		return
	}
	if btn != nil {
		btn.Disable()
	}
	if v.onStatus != nil {
		v.onStatus("Requesting Twitch Device Code for " + modalSuffix + "...")
	}
	log.Printf("[Twitch UI] Starting OAuth Device Code flow for %s", modalSuffix)

	isBotFlow := v.session != nil && oauthMgr == v.session.TwitchBotOAuth()
	deviceKey := "oauth_device_primary"
	pollKey := "oauth_poll_primary"
	if isBotFlow {
		deviceKey = "oauth_device_bot"
		pollKey = "oauth_poll_bot"
	}

	v.ensureTasks().RunLatest(deviceKey, func(parentCtx context.Context) UIEvent {
		reqCtx, reqCancel := context.WithTimeout(parentCtx, 15*time.Second)
		dResp, err := oauthMgr.RequestDeviceCode(reqCtx, nil)
		reqCancel()

		if err != nil {
			log.Printf("[Twitch UI] RequestDeviceCode failed for %s: %v", modalSuffix, err)
			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				if btn != nil {
					btn.Enable()
				}
				if v.onStatus != nil {
					v.onStatus(fmt.Sprintf("Twitch OAuth error: %v", err))
				}
				if v.window != nil {
					dialog.ShowError(fmt.Errorf("failed to start Twitch OAuth: %w", err), v.window)
				}
			}}
		}

		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if btn != nil {
				btn.Enable()
			}
			if v.window == nil {
				return
			}

			codeLabel := widget.NewLabelWithStyle(dResp.UserCode, fyne.TextAlignCenter, fyne.TextStyle{Bold: true, Monospace: true})
			waitLabel := widget.NewLabelWithStyle("Waiting for authorization in browser...", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})

			verifyURL := dResp.VerificationURI
			if verifyURL == "" {
				verifyURL = "https://www.twitch.tv/activate"
			}

			openBtn := widget.NewButtonWithIcon("Copy Code & Open Twitch Activation Page", theme.ContentCopyIcon(), func() {
				if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
					app.Clipboard().SetContent(dResp.UserCode)
				}
				if parsed, parseErr := url.Parse(verifyURL); parseErr == nil {
					_ = openExternalURL(parsed)
				}
				waitLabel.SetText("Code copied! Paste it on twitch.tv/activate and click Authorize.")
			})
			openBtn.Importance = widget.HighImportance

			copyLinkBtn := widget.NewButtonWithIcon("Copy Activation Link Only (For Incognito / Bot Browser)", theme.ContentCopyIcon(), func() {
				if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
					app.Clipboard().SetContent(verifyURL)
				}
				waitLabel.SetText("Activation link copied! Open it in a browser signed into your Bot account and enter code " + dResp.UserCode + ".")
			})

			content := container.NewVBox(
				widget.NewLabel("1. Click below to copy your activation code and open Twitch:"),
				codeLabel,
				openBtn,
				copyLinkBtn,
				widget.NewSeparator(),
				waitLabel,
			)

			var modal dialog.Dialog
			cancelBtn := widget.NewButton("Cancel", func() {
				v.ensureTasks().CancelKey(pollKey)
				if modal != nil {
					modal.Hide()
				}
				if v.onStatus != nil {
					v.onStatus("Twitch OAuth cancelled.")
				}
			})

			modal = dialog.NewCustomWithoutButtons("Authorize "+modalSuffix, container.NewVBox(content, cancelBtn), v.window)
			modal.Show()

			v.ensureTasks().RunLatest(pollKey, func(pollParent context.Context) UIEvent {
				pollCtx, pollCancel := context.WithTimeout(pollParent, time.Duration(dResp.ExpiresIn)*time.Second)
				defer pollCancel()
				_, pollErr := oauthMgr.PollToken(pollCtx, dResp.DeviceCode, dResp.Interval)

				return uiPostEvent{fn: func() {
					if v.closed.Load() {
						return
					}
					if modal != nil {
						modal.Hide()
					}
					if pollErr != nil {
						if errors.Is(pollErr, context.Canceled) {
							log.Printf("[Twitch UI] OAuth cancelled for %s", modalSuffix)
							return
						}
						log.Printf("[Twitch UI] PollToken failed for %s: %v", modalSuffix, pollErr)
						if v.onStatus != nil {
							v.onStatus(fmt.Sprintf("Twitch OAuth failed: %v", pollErr))
						}
						if v.window != nil {
							dialog.ShowError(fmt.Errorf("twitch authorization failed: %w", pollErr), v.window)
						}
						return
					}

					isBot := v.session != nil && oauthMgr == v.session.TwitchBotOAuth()
					if v.session != nil && oauthMgr == v.session.TwitchOAuth() {
						if _, login, _ := oauthMgr.StoredUser(); login != "" && v.channelEntry != nil {
							v.channelEntry.SetText(login)
						}
						v.session.RefreshTwitchOAuth()
					}
					v.syncOAuthState()
					log.Printf("[Twitch UI] OAuth completed cleanly for %s", modalSuffix)
					if v.onStatus != nil {
						if isBot {
							v.onStatus("Secondary Twitch Bot Account authorized and saved!")
						} else {
							v.onStatus("Twitch OAuth authorized and saved!")
						}
					}
				}}
			})
		}}
	})
}

func (v *TwitchTabView) buildReadRulesCard(pCfg config.PlatformConfig) *SectionCard {
	rr := pCfg.ReadRules

	v.allChatCheck = widget.NewCheck("Read All Chat Messages", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.ReadRules.AllChat = b
			c.Platforms["twitch"] = p
		})
		if v.allChatHintWrap != nil {
			if b {
				v.allChatHintWrap.Show()
			} else {
				v.allChatHintWrap.Hide()
			}
		}
	})
	v.allChatCheck.SetChecked(rr.AllChat)

	allChatHintLbl := widget.NewLabel("Reading all chat messages — uncheck above to restrict to prefix or paid events.")
	allChatHintLbl.Wrapping = fyne.TextWrapWord
	v.allChatHintWrap = indentLeft(22, container.NewThemeOverride(allChatHintLbl, sharedMutedTextTheme))
	if rr.AllChat {
		v.allChatHintWrap.Show()
	} else {
		v.allChatHintWrap.Hide()
	}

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
			p := c.Platforms["twitch"]
			p.ReadRules.Prefix = strings.TrimSpace(val)
			c.Platforms["twitch"] = p
		})
	}

	v.prefixCheck = widget.NewCheck("Prefix / Command Only", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.ReadRules.PrefixOnly = b
			c.Platforms["twitch"] = p
		})
		if b {
			v.prefixEntry.Enable()
		} else {
			v.prefixEntry.Disable()
		}
	})
	v.prefixCheck.SetChecked(rr.PrefixOnly)
	prefixRow := container.NewHBox(
		v.prefixCheck,
		newPaddingBox(8, 0, 0, 0, container.New(&fixedWidthLayout{width: 120}, v.prefixEntry)),
	)

	syncRoleBoxesVisibility := func(gated bool) {
		for _, chk := range v.roleChecks {
			if gated {
				chk.Enable()
			} else {
				chk.Disable()
			}
		}
		if v.roleBoxesWrap != nil {
			if gated {
				v.roleBoxesWrap.Show()
			} else {
				v.roleBoxesWrap.Hide()
			}
		}
		if v.roleHintWrap != nil {
			if gated {
				v.roleHintWrap.Hide()
			} else {
				v.roleHintWrap.Show()
			}
		}
	}

	v.roleGatedCheck = widget.NewCheck("Role Gated (Only read messages from checked roles):", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.ReadRules.RoleGated = b
			c.Platforms["twitch"] = p
		})
		syncRoleBoxesVisibility(b)
	})
	v.roleGatedCheck.SetChecked(rr.RoleGated)

	activeRoles := make(map[string]bool)
	for _, r := range rr.Roles {
		activeRoles[strings.ToLower(r)] = true
	}

	roles := []string{"broadcaster", "mod", "vip", "subscriber", "follower"}
	roleBoxes := container.NewHBox()
	for _, role := range roles {
		rName := role
		chk := widget.NewCheck(capitalizeRole(rName), nil)
		v.roleChecks[rName] = chk
		chk.SetChecked(activeRoles[rName])
		if !rr.RoleGated {
			chk.Disable()
		}
		chk.OnChanged = func(b bool) {
			v.saveRoles()
		}
		roleBoxes.Add(chk)
	}
	v.roleBoxesWrap = indentLeft(22, roleBoxes)
	roleHintLbl := widget.NewLabel("Check Role Gated above to restrict TTS to selected chatter roles.")
	roleHintLbl.Wrapping = fyne.TextWrapWord
	v.roleHintWrap = indentLeft(22, container.NewThemeOverride(roleHintLbl, sharedMutedTextTheme))
	syncRoleBoxesVisibility(rr.RoleGated)

	v.paidOnlyCheck = widget.NewCheck("Paid Only (Cheers, Subs & Redemptions)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.ReadRules.PaidOnly = b
			c.Platforms["twitch"] = p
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
			p := c.Platforms["twitch"]
			p.ReadRules.IgnoredPrefixes = prefixes
			c.Platforms["twitch"] = p
		})
	}

	v.ignorePrefixCheck = widget.NewCheck("Ignore Bot Commands / Prefixes:", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.ReadRules.IgnorePrefixes = b
			c.Platforms["twitch"] = p
		})
		if b {
			v.ignorePrefixEntry.Enable()
		} else {
			v.ignorePrefixEntry.Disable()
		}
	})
	v.ignorePrefixCheck.SetChecked(rr.IgnorePrefixes)
	ignorePrefixRow := container.NewHBox(
		v.ignorePrefixCheck,
		newPaddingBox(8, 0, 0, 0, container.New(&fixedWidthLayout{width: 100}, v.ignorePrefixEntry)),
	)

	tightGroup := func(title string, body fyne.CanvasObject) fyne.CanvasObject {
		hdr := canvas.NewText(strings.ToUpper(title), colorSkySoft)
		hdr.TextStyle = fyne.TextStyle{Bold: true}
		hdr.TextSize = 11.5
		return NewSubgroupBox(container.NewVBox(hdr, body))
	}

	speakModesBox := tightGroup("Speak Modes", container.NewVBox(
		v.allChatCheck,
		prefixRow,
		v.paidOnlyCheck,
		v.allChatHintWrap,
	))
	filtersBox := tightGroup("Filters & Role Gating", container.NewVBox(
		ignorePrefixRow,
		v.roleGatedCheck,
		v.roleBoxesWrap,
		v.roleHintWrap,
	))

	cardContent := container.NewGridWithColumns(
		2,
		newPaddingBox(0, 0, 5, 0, speakModesBox),
		newPaddingBox(5, 0, 0, 0, filtersBox),
	)

	return NewSectionCard("Read Rules", "Control which messages are spoken aloud", cardContent)
}

func (v *TwitchTabView) buildTwitchSettingsCard(pCfg config.PlatformConfig) *SectionCard {
	v.rewardOAuthHint = widget.NewLabel("Channel Point redemptions require Twitch OAuth. Connect with Twitch OAuth above to enable this field.")
	v.rewardOAuthHint.Wrapping = fyne.TextWrapWord

	v.rewardEntry = NewScrollPassEntry()
	v.rewardEntry.SetPlaceHolder("Leave blank to speak all redemptions, or enter a Reward Title / ID")
	v.rewardEntry.SetText(pCfg.CustomRewardID)
	v.rewardEntry.OnChanged = func(val string) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.CustomRewardID = strings.TrimSpace(val)
			c.Platforms["twitch"] = p
		})
	}
	rewardRow := container.NewBorder(nil, nil, widget.NewLabel("Designated TTS Reward (Title or ID):"), nil, v.rewardEntry)

	v.modCmdsCheck = widget.NewCheck("Allow Moderators to control TTS via chat (!tts skip, !tts pause, !tts clear)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			p := c.Platforms["twitch"]
			p.ModCommandsEnabled = b
			c.Platforms["twitch"] = p
		})
	})
	v.modCmdsCheck.SetChecked(pCfg.ModCommandsEnabled)

	cardContent := container.NewVBox(
		container.NewThemeOverride(v.rewardOAuthHint, sharedMutedTextTheme),
		rewardRow,
		v.modCmdsCheck,
	)

	return NewSectionCard("Platform Features", "Twitch channel points and moderator commands", cardContent)
}

func (v *TwitchTabView) buildNotificationsCard(pCfg config.PlatformConfig) *SectionCard {
	v.notifChecks = nil
	v.notifEntries = nil
	v.notifHelpMarkers = nil
	v.notifMinEntries = nil

	notifsList := container.NewVBox()

	v.followOAuthHint = widget.NewLabel("Subscriptions, Resubs, Gift Subs, Cheers, and Raids work via public IRC. Follow and Channel Point alerts require Twitch OAuth.")
	v.followOAuthHint.Wrapping = fyne.TextWrapWord
	notifsList.Add(container.NewThemeOverride(v.followOAuthHint, sharedMutedTextTheme))

	events := []struct {
		key          string
		label        string
		fallback     string
		hasThreshold bool
		defaultOn    bool
	}{
		{"sub", "Subscription", "{user} subscribed!", false, true},
		{"resub", "Resubscription", "{user} resubscribed for {months} months! {message}", false, true},
		{"gift_sub", "Gift Sub", "{user} gifted {count} subscriptions!", true, true},
		{"sub_upgrade", "Sub Upgrade / Pay-It-Forward", "{user} upgraded their subscription! {message}", false, true},
		{"watch_streak", "Watch Streak", "{user} is on a {count} stream watch streak! {message}", true, true},
		{"cheer", "Cheer (Bits)", "{user} cheered {amount} bits: {message}", true, true},
		{"bits_badge_tier", "Bits Badge Tier", "{user} unlocked the {amount} bits badge! {message}", true, true},
		{"raid", "Raid", "{user} raided with {count} viewers!", true, true},
		{"outgoing_raid", "Outgoing Raid", "Raiding {user} with {viewers} viewers!", true, true},
		{"redemption", "Channel Point Redemption", "{user} redeemed {reward}: {message}", false, true},
		{"charity_donation", "Charity Donation", "{user} donated {amount} {currency} to {reward}! {message}", true, true},
		{"announcement", "Chat Announcement (/announce)", "Announcement from {user}: {message}", false, false},
		{"follow", "Follow", "{user} followed the stream!", false, false},
	}

	for _, ev := range events {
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

		enabledCheck := widget.NewCheck(label, func(b bool) {
			v.updateConfig(func(c *config.Config) {
				p := c.Platforms["twitch"]
				if p.Notifications == nil {
					p.Notifications = make(map[string]config.NotificationEventConfig)
				}
				n := p.Notifications[eventKey]
				n.Enabled = b
				p.Notifications[eventKey] = n
				c.Platforms["twitch"] = p
			})
		})
		enabledCheck.SetChecked(notif.Enabled)

		tmplEntry := NewScrollPassEntry()
		tmplEntry.SetText(notif.Template)
		tmplEntry.OnChanged = func(val string) {
			v.updateConfig(func(c *config.Config) {
				p := c.Platforms["twitch"]
				if p.Notifications == nil {
					p.Notifications = make(map[string]config.NotificationEventConfig)
				}
				n := p.Notifications[eventKey]
				n.Template = val
				p.Notifications[eventKey] = n
				c.Platforms["twitch"] = p
			})
		}

		switch eventKey {
		case "follow":
			v.followCheck = enabledCheck
			v.followTmplEntry = tmplEntry
		case "redemption":
			v.redemptionCheck = enabledCheck
			v.redemptionTmplEntry = tmplEntry
		}

		var rightWidget fyne.CanvasObject
		vars := EventTemplateVars("twitch", eventKey)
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
					p := c.Platforms["twitch"]
					if p.Notifications == nil {
						p.Notifications = make(map[string]config.NotificationEventConfig)
					}
					n := p.Notifications[eventKey]
					n.Threshold = parsed
					p.Notifications[eventKey] = n
					c.Platforms["twitch"] = p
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

	return NewSectionCard("Notification Events", "Spoken alert templates and minimum thresholds for stream events", notifsList)
}

func (v *TwitchTabView) buildOverridesCard(_ config.PlatformConfig) *SectionCard {
	v.overrides = NewPlatformOverridesControl(
		v.window,
		v.session,
		"twitch",
		"Twitch",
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
func (v *TwitchTabView) RefreshVoices() {
	v.ensureBus().Post(func() {
		if !v.closed.Load() && v.overrides != nil {
			v.overrides.Refresh()
		}
	})
}

func (v *TwitchTabView) saveRoles() {
	var roles []string
	for role, chk := range v.roleChecks {
		if chk.Checked {
			roles = append(roles, role)
		}
	}
	v.updateConfig(func(c *config.Config) {
		p := c.Platforms["twitch"]
		p.ReadRules.Roles = roles
		c.Platforms["twitch"] = p
	})
}

func (v *TwitchTabView) updateConnectionStatus(enabled bool, channel string) {
	if v.statusBadge == nil {
		return
	}
	switch {
	case !enabled:
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotSlate, "Disabled")
	case channel == "":
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Needs Channel Name")
	default:
		setStatusIndicator(v.statusDot, v.statusBadge, resStatusDotAmber, "Waiting for Stream ("+channel+")...")
	}
}

func capitalizeRole(r string) string {
	if r == "" {
		return ""
	}
	if strings.EqualFold(r, "vip") {
		return "VIP"
	}
	return strings.ToUpper(r[:1]) + r[1:]
}

// SetStatusHandler registers a callback invoked when configuration is updated.
func (v *TwitchTabView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
}

func (v *TwitchTabView) updateConfig(fn func(c *config.Config)) {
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
