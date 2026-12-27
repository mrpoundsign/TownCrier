package ui

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func (v *BotTabView) buildStreamerBotTab() fyne.CanvasObject {
	v.sbServerStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.sbServerStatusLbl = widget.NewLabelWithStyle("Inbound WS Disabled", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.sbServerURLEntry = NewScrollPassEntry()
	v.sbServerURLEntry.Disable()
	v.sbDedicatedURLEntry = NewScrollPassEntry()
	v.sbDedicatedURLEntry.Disable()

	v.sbServerEnabledChk = widget.NewCheck("Enable shared /sb-ws endpoint on TownCrier's WebSocket server", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.StreamerBot.ServerEnabled = checked
		})
	})

	v.sbDedicatedChk = widget.NewCheck("Enable dedicated Streamer.bot WebSocket port (for zero-config @streamerbot/client overlays)", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.StreamerBot.DedicatedListener = checked
		})
	})

	v.sbDebugLoggingChk = widget.NewCheck("Enable Streamer.bot Debug Logging (log WS requests, subscriptions & events)", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.StreamerBot.DebugLogging = checked
		})
	})

	v.sbListenCtrl = NewListenHostControl(ListenHostControlConfig{
		Label:          "Dedicated Host:",
		LabelWidth:     155,
		Placeholder:    config.DefaultStreamerBotHost,
		IsInitializing: func() bool { return v.initializing },
		IsRevealed:     func() bool { return v.sbRevealLANIPs },
		OnToggleReveal: v.toggleSBRevealLANIPs,
		ListInterfaces: v.listSBLANInterfaces,
		OnRefreshInterfaces: func() {
			v.refreshSBListenSelectOptionsPreservingSelection()
			v.refreshSBServerStatusLabel(v.readConfig().Bot)
		},
		OnStatus: v.reportStatus,
	})
	v.sbServerHostEntry = v.sbListenCtrl.HostEntry
	v.sbServerHostSelect = v.sbListenCtrl.Select
	v.sbCustomHostRow = v.sbListenCtrl.CustomRow
	v.sbRevealNetBtn = v.sbListenCtrl.RevealBtn

	v.sbServerPortEntry = NewScrollPassEntry()
	v.sbServerPortEntry.SetPlaceHolder(strconv.Itoa(config.DefaultStreamerBotPort))
	v.sbServerPasswordEntry = widget.NewPasswordEntry()
	v.sbServerPasswordEntry.SetPlaceHolder("Optional SHA-256 auth password (OS Keyring)")

	pwCtrl := NewAuthSecretControl(AuthSecretControlConfig{
		Window:     v.window,
		Label:      "Auth Password:",
		SecretName: "Auth Password",
		LabelWidth: 155,
		Entry:      v.sbServerPasswordEntry,
		GetText:    func() string { return v.sbServerPasswordEntry.Text },
		SetText:    v.sbServerPasswordEntry.SetText,
		CurrentSecret: func() string {
			if v.session == nil {
				return ""
			}
			return v.session.StreamerBotServerPassword()
		},
		SaveSecret: func(tok string) error {
			if v.session == nil {
				return nil
			}
			return v.session.SetStreamerBotServerPassword(tok)
		},
		RotateConfirmTitle:   "Rotate Auth Password?",
		RotateConfirmMessage: "Generate a new Auth Password?\n\nExisting Streamer.bot WebSocket clients using the old password will be disconnected immediately and must update their password.",
		OnSaved: func(_ string) {
			if v.session != nil && v.readConfig().Bot.StreamerBot.DedicatedListener {
				v.session.SyncStreamerBotCompat()
			}
			v.refreshSBServerStatusLabel(v.readConfig().Bot)
		},
		OnStatus: v.reportStatus,
	})
	v.sbGeneratePasswordBtn = pwCtrl.GenerateBtn
	v.sbCopyPasswordBtn = pwCtrl.CopyBtn

	copySharedURLBtn := widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
		if a := fyne.CurrentApp(); a != nil && v.sbServerURLEntry != nil {
			raw := v.sbSharedRawURL
			if raw == "" {
				raw = v.sbServerURLEntry.Text
			}
			a.Clipboard().SetContent(raw)
			v.reportStatus("Copied Streamer.bot /sb-ws URL.")
		}
	})
	copyDedicatedURLBtn := widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
		if a := fyne.CurrentApp(); a != nil && v.sbDedicatedURLEntry != nil {
			raw := v.sbDedicatedRawURL
			if raw == "" {
				raw = v.sbDedicatedURLEntry.Text
			}
			a.Clipboard().SetContent(raw)
			v.reportStatus("Copied dedicated Streamer.bot WS URL.")
		}
	})

	saveServerBtn := widget.NewButtonWithIcon("Save Server Settings", theme.DocumentSaveIcon(), v.saveSBServerSettings)
	saveServerBtn.Importance = widget.HighImportance

	testEventBtn := widget.NewButtonWithIcon("Send Test Event", theme.MailSendIcon(), func() {
		if v.session == nil || v.session.StreamerBotServer() == nil {
			v.reportStatus("Streamer.bot WS server unavailable.")
			return
		}
		srv := v.session.StreamerBotServer()
		if !srv.IsActive() {
			v.reportStatus("Enable /sb-ws or the dedicated Streamer.bot port first.")
			return
		}
		count := srv.BroadcastTestEvent()
		v.reportStatus(fmt.Sprintf("Sent Twitch.ChatMessage + General.Custom test event (%d client(s) connected).", count))
		v.refreshSBServerStatusLabel(v.readConfig().Bot)
	})

	serverCard := NewSectionCard(
		"Inbound Streamer.bot WebSocket Server (@streamerbot/client)",
		"Accepts GetInfo, GetEvents, GetActions, DoAction, Subscribe/UnSubscribe, and streams normalized Twitch/YouTube/Kick/Custom events",
		container.NewVBox(
			NewAccentRowCard(newStatusIndicatorRow(v.sbServerStatusDot, v.sbServerStatusLbl), badgeSky),
			v.sbServerEnabledChk,
			NewFormRow(155, "Shared WS URL:", container.NewBorder(nil, nil, nil, copySharedURLBtn, v.sbServerURLEntry)),
			v.sbDedicatedChk,
			v.sbListenCtrl.ListenRow,
			v.sbCustomHostRow,
			NewFormRow(155, "Dedicated Port:", v.sbServerPortEntry),
			NewFormRow(155, "Dedicated WS URL:", container.NewBorder(nil, nil, nil, copyDedicatedURLBtn, v.sbDedicatedURLEntry)),
			pwCtrl.Row,
			v.sbDebugLoggingChk,
			newPaddingBox(0, 4, 0, 2, container.NewHBox(saveServerBtn, testEventBtn)),
		),
	)

	// Outbound Streamer.bot Bridge card
	v.sbBridgeStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.sbBridgeStatusLbl = widget.NewLabelWithStyle("Outbound Bridge Disconnected", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.sbBridgeActionsLbl = widget.NewLabel("")
	v.sbBridgeActionsLbl.Wrapping = fyne.TextWrapWord

	v.sbBridgeEnabledChk = widget.NewCheck("Enable Outbound Bridge to External Streamer.bot", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.StreamerBot.BridgeEnabled = checked
		})
	})
	v.sbBridgeAutoReconnChk = widget.NewCheck("Auto-Reconnect", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.StreamerBot.BridgeAutoReconnect = checked
		})
	})
	v.sbBridgeForwardChk = widget.NewCheck("Forward remote SB events into TownCrier triggers", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.StreamerBot.BridgeForwardEvents = checked
		})
	})

	v.sbBridgeHostEntry = NewScrollPassEntry()
	v.sbBridgeHostEntry.SetPlaceHolder(config.DefaultStreamerBotHost)
	v.sbBridgePortEntry = NewScrollPassEntry()
	v.sbBridgePortEntry.SetPlaceHolder(strconv.Itoa(config.DefaultStreamerBotPort))
	v.sbBridgeEndpointEntry = NewScrollPassEntry()
	v.sbBridgeEndpointEntry.SetPlaceHolder(config.DefaultStreamerBotEndpoint)
	v.sbBridgePasswordEntry = widget.NewPasswordEntry()
	v.sbBridgePasswordEntry.SetPlaceHolder("Optional SHA-256 auth password (OS Keyring)")

	v.sbBridgeConnectBtn = widget.NewButtonWithIcon("Save & Connect Bridge", theme.LoginIcon(), v.saveAndConnectSBBridge)
	v.sbBridgeConnectBtn.Importance = widget.HighImportance
	v.sbBridgeDisconnBtn = widget.NewButtonWithIcon("Disconnect", theme.LogoutIcon(), func() {
		if v.session != nil {
			_ = v.session.DisconnectStreamerBotBridge()
			v.reportStatus("Disconnected outbound Streamer.bot bridge.")
		}
	})
	v.sbBridgeTestBtn = widget.NewButtonWithIcon("Test Connection", theme.ConfirmIcon(), v.testSBBridgeConnection)

	bridgeCard := NewSectionCard(
		"Outbound Streamer.bot Bridge",
		"Connect to a running Streamer.bot instance to invoke remote actions via 'Streamer.bot Remote Action' sub-actions",
		container.NewVBox(
			NewAccentRowCard(container.NewVBox(
				newStatusIndicatorRow(v.sbBridgeStatusDot, v.sbBridgeStatusLbl),
				container.NewThemeOverride(v.sbBridgeActionsLbl, sharedSubtleTextTheme),
			), badgeEmerald),
			container.NewGridWithColumns(2, v.sbBridgeEnabledChk, v.sbBridgeAutoReconnChk),
			v.sbBridgeForwardChk,
			container.NewGridWithColumns(
				2,
				NewFormRow(155, "Remote Host:", v.sbBridgeHostEntry),
				NewFormRow(110, "Remote Port:", v.sbBridgePortEntry),
			),
			container.NewGridWithColumns(
				2,
				NewFormRow(155, "WS Endpoint Path:", v.sbBridgeEndpointEntry),
				NewFormRow(110, "Auth Password:", v.sbBridgePasswordEntry),
			),
			newPaddingBox(0, 4, 0, 2, container.NewHBox(v.sbBridgeConnectBtn, v.sbBridgeDisconnBtn, v.sbBridgeTestBtn)),
		),
	)

	v.sbCSharpStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.sbCSharpStatusLbl = widget.NewLabelWithStyle("C# Sidecar Not Installed", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.sbCSharpResultLbl = widget.NewLabel("")
	v.sbCSharpResultLbl.Wrapping = fyne.TextWrapWord
	v.sbCSharpScriptsBox = container.NewVBox()

	botDataDir := ""
	if v.session != nil {
		botDataDir = strings.TrimSpace(v.session.BotDataDir())
	}
	v.sbOpenBotDataBtn = widget.NewButtonWithIcon("Open Bot Data Folder", theme.FolderOpenIcon(), func() {
		dir := ""
		if v.session != nil {
			dir = strings.TrimSpace(v.session.BotDataDir())
		}
		if dir == "" {
			v.reportStatus("Bot data folder is unavailable in memory-only mode.")
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			v.reportStatus("Failed to prepare bot data folder: " + err.Error())
			return
		}
		if err := openFolderFunc(dir); err != nil {
			v.reportStatus("Failed to open bot data folder: " + err.Error())
		}
	})
	v.sbOpenBotDataBtn.Importance = widget.MediumImportance

	botDataHint := "Relative C# script & File I/O paths resolve inside your persistent bot-data folder."
	if botDataDir != "" {
		botDataHint = "Relative C# script & File I/O paths (e.g. config\\*.config) resolve in: " + botDataDir
	}
	botDataHintLbl := widget.NewLabel(botDataHint)
	botDataHintLbl.Wrapping = fyne.TextWrapWord

	v.sbAllowOAuthCredsChk = widget.NewCheck("Allow Streamer.bot C# sidecar to read Twitch OAuth token (CPH.TwitchOAuthToken) — high risk", func(checked bool) {
		if v.initializing || v.session == nil {
			return
		}
		if err := v.session.SetAllowCSharpOAuthCredentials(checked); err != nil {
			v.initializing = true
			v.sbAllowOAuthCredsChk.SetChecked(v.readConfig().Bot.StreamerBot.AllowCSharpOAuthCredentials)
			v.initializing = false
			v.reportStatus("Failed to update Twitch OAuth token access setting: " + err.Error())
			return
		}
		v.Refresh()
		if v.onConfigChanged != nil {
			v.onConfigChanged()
		}
	})

	csharpCard := NewSectionCard(
		"C# Script Sidecar (Optional .NET 8 Runtime)",
		"Executes imported Streamer.bot Execute C# Code & Method steps via an optional native .NET 8 Roslyn plugin (compat.streamerbot.v1)",
		container.NewVBox(
			NewAccentRowCard(newStatusIndicatorRow(v.sbCSharpStatusDot, v.sbCSharpStatusLbl), badgeSky),
			container.NewThemeOverride(botDataHintLbl, sharedSubtleTextTheme),
			v.sbAllowOAuthCredsChk,
			container.NewThemeOverride(v.sbCSharpResultLbl, sharedSubtleTextTheme),
			v.sbCSharpScriptsBox,
		),
	)
	csharpCard.SetHeaderRight(v.sbOpenBotDataBtn)

	importBtn := widget.NewButtonWithIcon("Import .sb / SBAE / SBE1…", theme.FolderOpenIcon(), func() {
		v.openSBImportDialog()
	})
	importBtn.Importance = widget.HighImportance
	importCard := NewSectionCard(
		"Import Streamer.bot Exports (.sb / SBAE / SBE1)",
		"Import Streamer.bot actions, commands, triggers, and timers directly into TownCrier with a full compatibility preview",
		container.NewHBox(
			widget.NewLabel("Open the Import Preview modal or use examples/streamerbot/ws_test_client.html to test live WebSocket connections."),
			layout.NewSpacer(),
			importBtn,
		),
	)

	return newPanelVScroll(container.NewVBox(
		serverCard,
		newPaddingBox(0, 4, 0, 0, bridgeCard),
		newPaddingBox(0, 4, 0, 0, csharpCard),
		newPaddingBox(0, 4, 0, 0, importCard),
	))
}

func (v *BotTabView) syncStreamerBotFieldsFromConfig(b config.BotAutomationConfig) {
	v.initializing = true
	defer func() { v.initializing = false }()

	sb := b.StreamerBot
	if v.sbServerEnabledChk != nil {
		v.sbServerEnabledChk.SetChecked(sb.ServerEnabled)
	}
	if v.sbDedicatedChk != nil {
		v.sbDedicatedChk.SetChecked(sb.DedicatedListener)
	}
	if v.sbDebugLoggingChk != nil {
		v.sbDebugLoggingChk.SetChecked(sb.DebugLogging)
	}
	if v.sbAllowOAuthCredsChk != nil {
		v.sbAllowOAuthCredsChk.SetChecked(sb.AllowCSharpOAuthCredentials)
	}
	if v.sbServerHostEntry != nil {
		v.sbServerHostEntry.SetText(sb.ServerHost)
	}
	v.syncSBRevealButton()
	v.refreshSBListenSelectOptions()
	if v.sbServerPortEntry != nil {
		p := sb.ServerPort
		if p <= 0 {
			p = config.DefaultStreamerBotPort
		}
		v.sbServerPortEntry.SetText(strconv.Itoa(p))
	}
	if v.sbServerPasswordEntry != nil && v.session != nil {
		v.sbServerPasswordEntry.SetText(v.session.StreamerBotServerPassword())
	}

	if v.sbBridgeEnabledChk != nil {
		v.sbBridgeEnabledChk.SetChecked(sb.BridgeEnabled)
	}
	if v.sbBridgeAutoReconnChk != nil {
		v.sbBridgeAutoReconnChk.SetChecked(sb.BridgeAutoReconnect)
	}
	if v.sbBridgeForwardChk != nil {
		v.sbBridgeForwardChk.SetChecked(sb.BridgeForwardEvents)
	}
	if v.sbBridgeHostEntry != nil {
		v.sbBridgeHostEntry.SetText(sb.BridgeHost)
	}
	if v.sbBridgePortEntry != nil {
		p := sb.BridgePort
		if p <= 0 {
			p = config.DefaultStreamerBotPort
		}
		v.sbBridgePortEntry.SetText(strconv.Itoa(p))
	}
	if v.sbBridgeEndpointEntry != nil {
		v.sbBridgeEndpointEntry.SetText(sb.BridgeEndpoint)
	}
	if v.sbBridgePasswordEntry != nil && v.session != nil {
		v.sbBridgePasswordEntry.SetText(v.session.StreamerBotBridgePassword())
	}

	v.refreshSBServerStatusLabel(b)
	v.refreshSBCSharpCard(b)
	if v.session != nil && v.session.StreamerBotBridge() != nil {
		v.updateSBBridgeStatusBadge(v.session.StreamerBotBridge().Status())
	}
}

func (v *BotTabView) refreshSBCSharpCard(b config.BotAutomationConfig) {
	if v.sbCSharpStatusLbl == nil {
		return
	}
	dotRes := resStatusDotSlate
	statusText := "Not Installed — add TownCrier-SBCompat folder in Settings → Plugins"
	sidecarRunning := false
	if v.session != nil {
		if st, ok := v.session.CSharpSidecarStatus(); ok {
			switch st.State {
			case pluginhost.StatusRunning:
				dotRes = resStatusDotGreen
				statusText = fmt.Sprintf("Running — %s (%s)", st.Name, st.UUID)
				sidecarRunning = true
			case pluginhost.StatusAwaitingTrust:
				dotRes = resStatusDotAmber
				statusText = "Awaiting Trust — approve in Settings → Plugins"
			case pluginhost.StatusDisabled:
				dotRes = resStatusDotSlate
				statusText = "Disabled — enable in Settings → Plugins"
			case pluginhost.StatusError:
				dotRes = resStatusDotRed
				statusText = "Error: " + st.Error
			default:
				dotRes = resStatusDotSlate
				statusText = fmt.Sprintf("State: %s", st.State)
			}
		}
	}
	v.sbCSharpStatusLbl.SetText(statusText)
	if v.sbCSharpStatusDot != nil {
		v.sbCSharpStatusDot.SetResource(dotRes)
	}

	if v.sbCSharpScriptsBox == nil {
		return
	}
	if len(b.CSharpScripts) == 0 {
		emptyLbl := widget.NewLabel("No imported Streamer.bot C# scripts stored yet.")
		v.sbCSharpScriptsBox.Objects = []fyne.CanvasObject{container.NewThemeOverride(emptyLbl, sharedSubtleTextTheme)}
		v.sbCSharpScriptsBox.Refresh()
		return
	}

	rows := make([]fyne.CanvasObject, 0, len(b.CSharpScripts))
	for _, sc := range b.CSharpScripts {
		script := sc
		lines := 0
		if trimmed := strings.TrimSpace(script.Code); trimmed != "" {
			lines = strings.Count(trimmed, "\n") + 1
		}
		title := strings.TrimSpace(script.Name)
		if title == "" {
			title = "Imported C# Script"
		}
		meta := fmt.Sprintf("ID: %s • %d line(s)", script.ID, lines)
		if strings.TrimSpace(script.ActionName) != "" {
			meta = fmt.Sprintf("Action: %s • %s", script.ActionName, meta)
		}

		editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
			v.openCSharpScriptEditorDialog(script.ID, nil)
		})
		compileBtn := widget.NewButtonWithIcon("Verify Compile", theme.ConfirmIcon(), func() {
			v.verifySBCSharpScript(script)
		})
		if !sidecarRunning {
			compileBtn.Disable()
		}
		removeBtn := widget.NewButtonWithIcon("Remove", theme.DeleteIcon(), func() {
			v.removeSBCSharpScript(script.ID)
		})

		info := container.NewVBox(
			widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			container.NewThemeOverride(widget.NewLabel(meta), sharedSubtleTextTheme),
		)
		rows = append(rows, NewCompactRowCard(container.NewBorder(nil, nil, nil, container.NewHBox(editBtn, compileBtn, removeBtn), info)))
	}
	v.sbCSharpScriptsBox.Objects = rows
	v.sbCSharpScriptsBox.Refresh()
}

func (v *BotTabView) verifySBCSharpScript(script config.BotCSharpScriptDef) {
	if v.session == nil {
		return
	}
	if v.sbCSharpResultLbl != nil {
		v.sbCSharpResultLbl.SetText(fmt.Sprintf("Compiling %q…", script.Name))
	}
	v.ensureTasks().RunLatest("sb_csharp_compile", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 25*time.Second)
		defer cancel()
		err := v.session.CompileCSharpScript(ctx, script.ID)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				msg := fmt.Sprintf("Compile failed (%s): %v", script.ID, err)
				if v.sbCSharpResultLbl != nil {
					v.sbCSharpResultLbl.SetText(msg)
				}
				v.reportStatus(msg)
				return
			}
			msg := fmt.Sprintf("Compiled %q cleanly via C# sidecar.", script.ID)
			if v.sbCSharpResultLbl != nil {
				v.sbCSharpResultLbl.SetText(msg)
			}
			v.reportStatus(msg)
		}}
	})
}

func (v *BotTabView) removeSBCSharpScript(scriptID string) {
	_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
		filtered := make([]config.BotCSharpScriptDef, 0, len(b.CSharpScripts))
		for _, sc := range b.CSharpScripts {
			if sc.ID != scriptID {
				filtered = append(filtered, sc)
			}
		}
		b.CSharpScripts = filtered
	})
	if v.sbCSharpResultLbl != nil {
		v.sbCSharpResultLbl.SetText("")
	}
	v.reportStatus("Removed imported C# script " + scriptID + ".")
}

func (v *BotTabView) listSBLANInterfaces(refresh bool) []ws.NetworkInterface {
	if !refresh && v.sbLANIfaces != nil {
		return v.sbLANIfaces
	}
	var ifaces []ws.NetworkInterface
	if v.sbIfaceEnumerator != nil {
		ifaces = append([]ws.NetworkInterface(nil), v.sbIfaceEnumerator()...)
	} else {
		ifaces = ws.ListLANInterfaces()
	}
	ws.SortNetworkInterfaces(ifaces)
	v.sbLANIfaces = ifaces
	return ifaces
}

func (v *BotTabView) syncSBRevealButton() {
	if v.sbListenCtrl != nil {
		v.sbListenCtrl.SyncRevealButton()
	}
}

func (v *BotTabView) toggleSBRevealLANIPs() {
	v.sbRevealLANIPs = !v.sbRevealLANIPs
	v.syncSBRevealButton()
	v.refreshSBListenSelectOptionsPreservingSelection()
	v.refreshSBServerStatusLabel(v.readConfig().Bot)
}

func (v *BotTabView) refreshSBListenSelectOptions() {
	if v.sbListenCtrl == nil {
		return
	}
	curHost := ws.NormalizeHost(v.readConfig().Bot.StreamerBot.ServerHost)
	if curHost == "" {
		curHost = config.DefaultStreamerBotHost
	}
	prevInit := v.initializing
	v.initializing = true
	v.sbListenCtrl.RefreshOptions(curHost)
	v.initializing = prevInit
}

func (v *BotTabView) refreshSBListenSelectOptionsPreservingSelection() {
	if v.sbListenCtrl == nil {
		return
	}
	prevInit := v.initializing
	v.initializing = true
	v.sbListenCtrl.RefreshOptionsPreservingSelection(config.DefaultStreamerBotHost)
	v.initializing = prevInit
}

func (v *BotTabView) refreshSBServerStatusLabel(b config.BotAutomationConfig) {
	ifaces := v.listSBLANInterfaces(false)
	cfg := v.currentConfig()
	host := config.DefaultWebSocketHost
	port := config.DefaultWebSocketPort
	if cfg != nil {
		if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
			host = h
		}
		if cfg.WebSocket.Port > 0 {
			port = cfg.WebSocket.Port
		}
	}
	loopbackBound := ws.IsLoopbackHost(host)
	if v.session != nil && v.session.WSServer() != nil && v.session.WSServer().IsRunning() {
		srv := v.session.WSServer()
		if bh := ws.NormalizeHost(srv.BindHost()); bh != "" {
			host = bh
		}
		if p := srv.Port(); p > 0 {
			port = p
		}
		loopbackBound = srv.IsLoopbackBound()
	}
	sharedOpt := ws.ResolveOverlayHost(host, "", loopbackBound, ifaces)
	v.sbSharedRawURL = fmt.Sprintf("ws://%s/sb-ws", ws.JoinHostPort(sharedOpt.Host, port))
	displaySharedURL := ws.FormatMaskedURL(v.sbSharedRawURL, sharedOpt.Label, v.sbRevealLANIPs)
	if v.sbServerURLEntry != nil {
		v.sbServerURLEntry.SetText(displaySharedURL)
	}

	dedHost := ws.NormalizeHost(b.StreamerBot.ServerHost)
	if dedHost == "" {
		dedHost = config.DefaultStreamerBotHost
	}
	dedPort := b.StreamerBot.ServerPort
	if dedPort <= 0 {
		dedPort = config.DefaultStreamerBotPort
	}
	if v.session != nil && v.session.StreamerBotServer() != nil && v.session.StreamerBotServer().IsDedicatedRunning() {
		srv := v.session.StreamerBotServer()
		if h := ws.NormalizeHost(srv.DedicatedHost()); h != "" {
			dedHost = h
		}
		if p := srv.DedicatedPort(); p > 0 {
			dedPort = p
		}
	}
	dedOpt := ws.ResolveOverlayHost(dedHost, "", ws.IsLoopbackHost(dedHost), ifaces)
	v.sbDedicatedRawURL = fmt.Sprintf("ws://%s/", ws.JoinHostPort(dedOpt.Host, dedPort))
	displayDedURL := ws.FormatMaskedURL(v.sbDedicatedRawURL, dedOpt.Label, v.sbRevealLANIPs)
	if v.sbDedicatedURLEntry != nil {
		v.sbDedicatedURLEntry.SetText(displayDedURL)
	}

	if v.sbServerStatusLbl == nil {
		return
	}
	sharedOn := b.StreamerBot.ServerEnabled
	dedOn := b.StreamerBot.DedicatedListener
	if !sharedOn && !dedOn {
		v.sbServerStatusLbl.SetText("Inbound WS Disabled")
		if v.sbServerStatusDot != nil {
			v.sbServerStatusDot.SetResource(resStatusDotSlate)
		}
		return
	}
	clients := 0
	var dedErr string
	dedRunning := false
	if v.session != nil && v.session.StreamerBotServer() != nil {
		srv := v.session.StreamerBotServer()
		clients = srv.ClientCount()
		dedRunning = srv.IsDedicatedRunning()
		dedErr = srv.DedicatedError()
	}
	if dedOn && dedErr != "" {
		displayDedErr := dedErr
		if !v.sbRevealLANIPs {
			displayDedErr = maskLANIPsInText(displayDedErr, dedHost, ifaces)
		}
		if sharedOn {
			v.sbServerStatusLbl.SetText(fmt.Sprintf("Shared /sb-ws Active (%d client(s)) • Dedicated Error: %s", clients, displayDedErr))
			if v.sbServerStatusDot != nil {
				v.sbServerStatusDot.SetResource(resStatusDotAmber)
			}
		} else {
			v.sbServerStatusLbl.SetText("Dedicated Listener Error: " + displayDedErr)
			if v.sbServerStatusDot != nil {
				v.sbServerStatusDot.SetResource(resStatusDotRed)
			}
		}
		return
	}
	var endpoints []string
	if sharedOn {
		endpoints = append(endpoints, "/sb-ws")
	}
	if dedRunning {
		endpoints = append(endpoints, displayDedURL)
	} else if dedOn {
		endpoints = append(endpoints, displayDedURL+" (pending)")
	}
	v.sbServerStatusLbl.SetText(fmt.Sprintf("Listening on %s (%d client(s))", strings.Join(endpoints, " & "), clients))
	if v.sbServerStatusDot != nil {
		v.sbServerStatusDot.SetResource(resStatusDotGreen)
	}
}

func (v *BotTabView) updateSBBridgeStatusBadge(st streamerbot.BridgeStatus) {
	if v.sbBridgeStatusLbl == nil {
		return
	}
	dotRes := resStatusDotSlate
	text := "Outbound Bridge Disconnected"
	actionsText := ""
	switch st.State {
	case streamerbot.BridgeConnected:
		dotRes = resStatusDotGreen
		srv := strings.TrimSpace(st.ServerName)
		if srv == "" {
			srv = "Streamer.bot"
		}
		if st.ServerVersion != "" {
			srv += " v" + st.ServerVersion
		}
		text = fmt.Sprintf("Connected — %s (%s)", srv, st.Address)
		actionsText = fmt.Sprintf("Cached %d remote Streamer.bot action(s).", st.ActionCount)
	case streamerbot.BridgeConnecting:
		dotRes = resStatusDotAmber
		text = "Connecting to " + st.Address + "…"
	case streamerbot.BridgeError:
		dotRes = resStatusDotRed
		text = "Bridge Error: " + st.LastError
	}
	v.sbBridgeStatusLbl.SetText(text)
	if v.sbBridgeStatusDot != nil {
		v.sbBridgeStatusDot.SetResource(dotRes)
	}
	if v.sbBridgeActionsLbl != nil {
		v.sbBridgeActionsLbl.SetText(actionsText)
	}
}

func (v *BotTabView) saveSBServerSettings() {
	host := config.DefaultStreamerBotHost
	if v.sbListenCtrl != nil {
		host = v.sbListenCtrl.SelectedHost(config.DefaultStreamerBotHost)
	} else if v.sbServerHostEntry != nil {
		if h := ws.NormalizeHost(v.sbServerHostEntry.Text); h != "" {
			host = h
		}
	}
	if v.sbServerHostEntry != nil {
		v.sbServerHostEntry.SetText(host)
	}
	port, err := strconv.Atoi(strings.TrimSpace(v.sbServerPortEntry.Text))
	if err != nil || port <= 0 || port > 65535 {
		port = config.DefaultStreamerBotPort
	}
	pw := ""
	if v.sbServerPasswordEntry != nil {
		pw = v.sbServerPasswordEntry.Text
	}
	if v.session != nil {
		if pwErr := v.session.SetStreamerBotServerPassword(pw); pwErr != nil {
			v.reportStatus(fmt.Sprintf("Warning: Failed to save Auth Password to OS Keyring: %v", pwErr))
			return
		}
	}
	v.listSBLANInterfaces(true)
	if cfgErr := v.updateBotConfig(func(b *config.BotAutomationConfig) {
		b.StreamerBot.ServerHost = host
		b.StreamerBot.ServerPort = port
		if v.sbServerEnabledChk != nil {
			b.StreamerBot.ServerEnabled = v.sbServerEnabledChk.Checked
		}
		if v.sbDedicatedChk != nil {
			b.StreamerBot.DedicatedListener = v.sbDedicatedChk.Checked
		}
		if v.sbDebugLoggingChk != nil {
			b.StreamerBot.DebugLogging = v.sbDebugLoggingChk.Checked
		}
	}); cfgErr != nil {
		v.reportStatus(fmt.Sprintf("Warning: Failed to save Streamer.bot WebSocket Server settings: %v", cfgErr))
		return
	}
	if v.session == nil {
		v.syncSBRevealButton()
		v.refreshSBListenSelectOptions()
		v.refreshSBServerStatusLabel(v.readConfig().Bot)
	}
	v.reportStatus("Saved Streamer.bot WebSocket Server settings.")
}

func (v *BotTabView) saveAndConnectSBBridge() {
	host, port, ep, pw := v.readSBBridgeFields()
	if v.session != nil {
		_ = v.session.SetStreamerBotBridgePassword(pw)
	}
	_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
		b.StreamerBot.BridgeEnabled = true
		if v.sbBridgeAutoReconnChk != nil {
			b.StreamerBot.BridgeAutoReconnect = v.sbBridgeAutoReconnChk.Checked
		}
		if v.sbBridgeForwardChk != nil {
			b.StreamerBot.BridgeForwardEvents = v.sbBridgeForwardChk.Checked
		}
		b.StreamerBot.BridgeHost = host
		b.StreamerBot.BridgePort = port
		b.StreamerBot.BridgeEndpoint = ep
	})
	if v.session != nil {
		v.ensureTasks().RunLatest("sb_bridge_connect", func(parentCtx context.Context) UIEvent {
			ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
			defer cancel()
			err := v.session.ConnectStreamerBotBridge(ctx)
			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				if err != nil {
					v.reportStatus("Streamer.bot bridge error: " + err.Error())
				} else {
					v.reportStatus("Connected to external Streamer.bot WebSocket.")
				}
				v.Refresh()
			}}
		})
	}
}

func (v *BotTabView) testSBBridgeConnection() {
	if v.session == nil {
		return
	}
	host, port, ep, pw := v.readSBBridgeFields()
	v.reportStatus(fmt.Sprintf("Testing Streamer.bot bridge at %s:%d%s…", host, port, ep))
	v.ensureTasks().RunLatest("sb_bridge_test", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
		defer cancel()
		st, err := v.session.TestStreamerBotBridge(ctx, host, port, ep, pw)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.reportStatus("Streamer.bot bridge test failed: " + err.Error())
				return
			}
			v.reportStatus(fmt.Sprintf("Streamer.bot reachable (%s v%s — %d action(s))", st.ServerName, st.ServerVersion, st.ActionCount))
		}}
	})
}

func (v *BotTabView) readSBBridgeFields() (host string, port int, endpoint, password string) {
	host = strings.TrimSpace(v.sbBridgeHostEntry.Text)
	if host == "" {
		host = config.DefaultStreamerBotHost
	}
	var err error
	port, err = strconv.Atoi(strings.TrimSpace(v.sbBridgePortEntry.Text))
	if err != nil || port <= 0 || port > 65535 {
		port = config.DefaultStreamerBotPort
	}
	endpoint = strings.TrimSpace(v.sbBridgeEndpointEntry.Text)
	if endpoint == "" {
		endpoint = config.DefaultStreamerBotEndpoint
	} else if !strings.HasPrefix(endpoint, "/") {
		endpoint = "/" + endpoint
	}
	if v.sbBridgePasswordEntry != nil {
		password = v.sbBridgePasswordEntry.Text
	}
	return host, port, endpoint, password
}

func parseKeyValueLines(raw string) map[string]string {
	var out map[string]string
	for line := range strings.SplitSeq(raw, "\n") {
		clean := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if clean == "" {
			continue
		}
		k, v, ok := strings.Cut(clean, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[key] = strings.TrimSpace(v)
	}
	return out
}
