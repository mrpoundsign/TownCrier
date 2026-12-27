package ui

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func findButtonByLabel(obj fyne.CanvasObject, label string) *widget.Button {
	if obj == nil {
		return nil
	}
	switch v := obj.(type) {
	case *widget.Button:
		if v.Text == label {
			return v
		}
		return nil
	case *fyne.Container:
		for _, child := range v.Objects {
			if found := findButtonByLabel(child, label); found != nil {
				return found
			}
		}
	case *container.Scroll:
		return findButtonByLabel(v.Content, label)
	case *container.ThemeOverride:
		return findButtonByLabel(v.Content, label)
	case *container.AppTabs:
		for _, item := range v.Items {
			if found := findButtonByLabel(item.Content, label); found != nil {
				return found
			}
		}
	case *SectionCard:
		if found := findButtonByLabel(v.HeaderRight, label); found != nil {
			return found
		}
		return findButtonByLabel(v.Content, label)
	}
	return nil
}

func TestBotTabIncludesImportSBButton(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Bot Import Button Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	built := view.Build()
	btn := findButtonByLabel(built, "Import .sb…")
	require.NotNil(t, btn, "expected 'Import .sb…' button in Bot → Actions & Sub-Actions header")
}

func TestSBImportDialogPreviewSelectionAndApply(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = false
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Import Dialog Test")
	defer win.Close()

	var importedSummary streamerbot.ApplySummary
	var statusMsg string
	dlg := NewSBImportDialog(win, sess, func(sum streamerbot.ApplySummary) {
		importedSummary = sum
	}, func(msg string) {
		statusMsg = msg
	})

	samplePath := filepath.Join("..", "..", "examples", "streamerbot", "towncrier_sample.sb")
	rawBytes, err := os.ReadFile(samplePath)
	require.NoError(t, err)

	// Invalid payload must return error and leave Session untouched.
	require.Error(t, dlg.LoadPayload("not-valid-export"))
	require.Nil(t, dlg.Result())
	require.True(t, dlg.errorBox.Visible())
	require.Empty(t, sess.Config().Bot.Actions)

	// Valid payload must populate preview without mutating Session.Config() yet.
	require.NoError(t, dlg.LoadPayload(string(rawBytes)))
	require.False(t, dlg.errorBox.Visible())
	res := dlg.Result()
	require.NotNil(t, res)
	require.Equal(t, 4, res.Summary.TotalActions)
	require.Equal(t, 2, res.Summary.SupportedActions)
	require.Equal(t, 2, res.Summary.PartialActions)
	require.Equal(t, 1, res.Summary.TotalCSharpScripts)
	require.Empty(t, sess.Config().Bot.Actions)

	// By default, Supported and Partial actions (all 4 here, since action 4 has both C# and unsupported? Wait: action 4 is Partial with HasCSharp) are checked.
	// Uncheck action 1 ("Twitch Follow Alert + OBS") and action 3 ("Custom C# Counter & Discord Webhook"), keeping 0 and 2.
	require.Contains(t, dlg.actionChecks, 1)
	require.Contains(t, dlg.actionChecks, 3)
	dlg.actionChecks[1].SetChecked(false)
	dlg.actionChecks[3].SetChecked(false)

	sum, err := dlg.Apply()
	require.NoError(t, err)
	require.Equal(t, 2, sum.ActionsAdded)
	require.Equal(t, 1, sum.CommandsAdded)
	require.Equal(t, 0, sum.TriggersAdded)
	require.Equal(t, 1, sum.TimersAdded)
	require.Equal(t, importedSummary.ActionsAdded, sum.ActionsAdded)
	require.Contains(t, statusMsg, "Imported 2 Streamer.bot action(s)")

	updated := sess.Config().Bot
	require.True(t, updated.Enabled)
	require.Len(t, updated.Actions, 2)
	require.Equal(t, "Shoutout Command", updated.Actions[0].Name)
	require.Equal(t, "Stream Reminder Timer", updated.Actions[1].Name)
	require.Len(t, updated.Commands, 1)
	require.True(t, updated.Commands[0].Enabled)
	require.Equal(t, "!so", updated.Commands[0].Trigger)
	require.Equal(t, updated.Actions[0].ID, updated.Commands[0].ActionID)
	require.Len(t, updated.Timers, 1)
	require.Equal(t, updated.Actions[1].ID, updated.Timers[0].ActionID)

	// Enable imported commands checkbox must default to unchecked so disabled SB commands stay disabled.
	require.False(t, dlg.enableCommandsChk.Checked)
	disabledJSON := `{
		"data": {
			"commands": [{"id": "cmd-dis", "name": "Disabled Cmd", "enabled": false, "command": "!disabled"}],
			"actions": [{
				"id": "act-dis",
				"name": "Disabled Test",
				"subActions": [{"id": "s1", "type": 124}],
				"triggers": [{"id": "t1", "type": 401, "commandId": "cmd-dis"}]
			}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(disabledJSON))
	_, err = dlg.Apply()
	require.NoError(t, err)
	cmdsAfter := sess.Config().Bot.Commands
	require.Len(t, cmdsAfter, 2)
	require.False(t, cmdsAfter[1].Enabled)
}

func TestBotTabStreamerBotCompatSettingsAndSecrets(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Compat Tab Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()

	view.sbServerEnabledChk.SetChecked(true)
	view.sbDedicatedChk.SetChecked(false)
	view.sbServerHostEntry.SetText("127.0.0.1")
	view.sbServerPortEntry.SetText("8085")
	view.sbServerPasswordEntry.SetText("srv-pw")
	view.saveSBServerSettings()

	got := sess.Config().Bot.StreamerBot
	require.True(t, got.ServerEnabled)
	require.Equal(t, 8085, got.ServerPort)
	pw, err := secStore.Get(config.SecretStreamerBotServerPassword)
	require.NoError(t, err)
	require.Equal(t, "srv-pw", pw)
	require.True(t, sess.StreamerBotServer().IsEnabled())
	require.True(t, sess.StreamerBotServer().HasPassword())

	// Dedicated port and shared /sb-ws can also be toggled independently (dedicated only).
	view.sbServerEnabledChk.SetChecked(false)
	view.sbDedicatedChk.SetChecked(true)
	view.sbServerPortEntry.SetText("0")
	view.saveSBServerSettings()

	got = sess.Config().Bot.StreamerBot
	require.False(t, got.ServerEnabled)
	require.True(t, got.DedicatedListener)
	require.False(t, sess.StreamerBotServer().IsSharedEnabled())
	require.True(t, sess.StreamerBotServer().IsDedicatedRunning())
	require.True(t, sess.StreamerBotServer().IsActive())

	// Persisted C# scripts render in the C# Sidecar card and can be removed cleanly.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Bot.CSharpScripts = []config.BotCSharpScriptDef{
			{
				ID:         "cs-1",
				Name:       "Unit Conv",
				ActionID:   "act-1",
				ActionName: "Convert",
				Code:       "public class CPHInline { public bool Execute() { return true; } }",
			},
		}
	}))
	view.Refresh()
	require.Contains(t, view.sbCSharpStatusLbl.Text, "Not Installed")
	require.Len(t, view.sbCSharpScriptsBox.Objects, 1)

	view.removeSBCSharpScript("cs-1")
	require.Empty(t, sess.Config().Bot.CSharpScripts)
}

func TestBotTabStreamerBotDedicatedHostPulldown(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Dedicated Host Pulldown Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	view.sbIfaceEnumerator = func() []ws.NetworkInterface {
		return []ws.NetworkInterface{
			{Name: "Ethernet", IP: "192.168.1.42", IsPrimary: true},
			{Name: "Wi-Fi", IP: "192.168.1.88"},
		}
	}
	_ = view.Build()

	// 1. Default state selects localhost, hides custom row, and masks LAN IPs in dropdown options.
	require.Equal(t, "Localhost only (127.0.0.1)", view.sbServerHostSelect.Selected)
	require.False(t, view.sbCustomHostRow.Visible())
	for _, opt := range view.sbServerHostSelect.Options {
		require.NotContains(t, opt, "192.168.1.42")
		require.NotContains(t, opt, "192.168.1.88")
	}

	// 2. Selecting All interfaces (0.0.0.0) with a password saves 0.0.0.0, keeps custom row hidden,
	//    and masks the displayed Dedicated WS URL while preserving the raw connectable URL for Copy.
	view.sbDedicatedChk.SetChecked(true)
	view.sbServerPasswordEntry.SetText("lan-pw")
	view.sbServerPortEntry.SetText("0")
	view.sbServerHostSelect.SetSelected("All interfaces (0.0.0.0)")
	view.saveSBServerSettings()

	require.Equal(t, "0.0.0.0", sess.Config().Bot.StreamerBot.ServerHost)
	require.False(t, view.sbCustomHostRow.Visible())
	require.Contains(t, view.sbDedicatedRawURL, "192.168.1.42")
	require.NotContains(t, view.sbDedicatedURLEntry.Text, "192.168.1.42")
	require.Contains(t, view.sbDedicatedURLEntry.Text, "LAN")

	// 3. Toggling Show LAN IPs reveals raw IPs in both dropdown options and displayed URL.
	view.toggleSBRevealLANIPs()
	require.Contains(t, view.sbServerHostSelect.Options, "Ethernet (192.168.1.42)")
	require.Contains(t, view.sbDedicatedURLEntry.Text, "192.168.1.42")

	// 4. Selecting a specific LAN interface saves that IP.
	view.sbDedicatedChk.SetChecked(false)
	view.sbServerHostSelect.SetSelected("Ethernet (192.168.1.42)")
	view.saveSBServerSettings()
	require.Equal(t, "192.168.1.42", sess.Config().Bot.StreamerBot.ServerHost)
	require.Equal(t, "Ethernet (192.168.1.42)", view.sbServerHostSelect.Selected)
	require.False(t, view.sbCustomHostRow.Visible())

	// 5. Selecting Custom... reveals the custom host row and persists custom values.
	view.sbServerHostSelect.SetSelected("Custom...")
	require.True(t, view.sbCustomHostRow.Visible())
	view.sbServerHostEntry.SetText("127.0.0.2")
	view.saveSBServerSettings()
	require.Equal(t, "127.0.0.2", sess.Config().Bot.StreamerBot.ServerHost)
	require.Equal(t, "Custom...", view.sbServerHostSelect.Selected)
	require.True(t, view.sbCustomHostRow.Visible())
}

type failingSecretStore struct {
	*secrets.MemoryStore
	setErr error
}

func (f failingSecretStore) Set(key, secret string) error {
	if f.setErr != nil {
		return f.setErr
	}
	return f.MemoryStore.Set(key, secret)
}

func TestServerNetControlsMaskingCustomPreserveAndSaveError(t *testing.T) {
	// 1. maskLANIPsInText replaces longer prefix-overlapping IPs before shorter ones,
	//    and masks custom non-loopback hosts without touching loopback or wildcard addresses.
	ifaces := []ws.NetworkInterface{
		{Name: "Ethernet", IP: "192.168.1.4"},
		{Name: "Wi-Fi", IP: "192.168.1.42"},
	}
	masked := maskLANIPsInText(
		"bind 192.168.1.42 and 192.168.1.4 and 10.20.30.40 (skip 127.0.0.1 and 0.0.0.0)",
		"[10.20.30.40]",
		ifaces,
	)
	require.NotContains(t, masked, "192.168.1.42")
	require.NotContains(t, masked, "192.168.1.4")
	require.NotContains(t, masked, "10.20.30.40")
	require.Contains(t, masked, "Wi-Fi (LAN)")
	require.Contains(t, masked, "Ethernet (LAN)")
	require.Contains(t, masked, "LAN interface")
	require.Contains(t, masked, "127.0.0.1")
	require.Contains(t, masked, "0.0.0.0")

	// Boundary-aware masking replaces exact IPv4:port and case-insensitive IPv6 literals
	// without corrupting longer IPv4 addresses that share a prefix or diverging on UTF-8 case folding.
	boundaryMasked := maskLANIPsInText(
		"İ err 192.168.1.4:8080 vs 192.168.1.49 and [FE80::1]:8080",
		"",
		[]ws.NetworkInterface{
			{Name: "Ethernet", IP: "192.168.1.4"},
			{Name: "IPv6", IP: "fe80::1"},
		},
	)
	require.Equal(t, "İ err Ethernet (LAN):8080 vs 192.168.1.49 and [IPv6 (LAN)]:8080", boundaryMasked)

	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	tmpLn, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	freePort := tmpLn.Addr().(*net.TCPAddr).Port
	require.NoError(t, tmpLn.Close())

	// 2. DedicatedError() raw LAN IP is masked while sbRevealLANIPs is false and revealed when toggled on.
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.StreamerBot.ServerHost = "192.168.1.42"
	cfg.Bot.StreamerBot.ServerPort = freePort
	cfg.Bot.StreamerBot.DedicatedListener = true
	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Server Controls Regression Test")
	defer win.Close()

	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) { lastStatus = msg })
	view.sbIfaceEnumerator = func() []ws.NetworkInterface { return ifaces }
	_ = view.Build()

	require.Contains(t, view.sbServerStatusLbl.Text, "Dedicated Listener Error:")
	require.NotContains(t, view.sbServerStatusLbl.Text, "192.168.1.42")
	require.Contains(t, view.sbServerStatusLbl.Text, "Wi-Fi (LAN)")

	view.toggleSBRevealLANIPs()
	require.Contains(t, view.sbServerStatusLbl.Text, "192.168.1.42")
	view.toggleSBRevealLANIPs()
	require.NotContains(t, view.sbServerStatusLbl.Text, "192.168.1.42")

	// 3. Toggling Show LAN IPs while "Custom..." is selected preserves "Custom..." and keeps custom row visible.
	view.sbServerHostSelect.SetSelected("Custom...")
	view.sbServerHostEntry.SetText("[::1]")
	view.sbServerPortEntry.SetText("9999")
	require.True(t, view.sbCustomHostRow.Visible())
	view.toggleSBRevealLANIPs()
	require.Equal(t, "Custom...", view.sbServerHostSelect.Selected)
	require.True(t, view.sbCustomHostRow.Visible())
	require.Equal(t, "[::1]", view.sbServerHostEntry.Text)
	require.Equal(t, "9999", view.sbServerPortEntry.Text)

	// 4. Generate preserves unsaved host/port/custom edits while reconciling the saved listener.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Bot.StreamerBot.ServerHost = "0.0.0.0"
	}))
	view.sbServerHostSelect.SetSelected("Custom...")
	view.sbServerHostEntry.SetText("[::1]")
	view.sbServerPortEntry.SetText("9999")
	view.sbGeneratePasswordBtn.Tapped(nil)
	require.Equal(t, "Custom...", view.sbServerHostSelect.Selected)
	require.True(t, view.sbCustomHostRow.Visible())
	require.Equal(t, "[::1]", view.sbServerHostEntry.Text)
	require.Equal(t, "9999", view.sbServerPortEntry.Text)
	require.True(t, sess.StreamerBotServer().IsDedicatedRunning())

	// 5. Bracketed IPv6 custom host normalizes cleanly in sbDedicatedRawURL.
	_ = sess.StreamerBotServer().StopDedicated()
	view.refreshSBServerStatusLabel(config.BotAutomationConfig{
		StreamerBot: config.BotStreamerBotConfig{
			ServerHost:        "[::1]",
			ServerPort:        freePort,
			DedicatedListener: false,
		},
	})
	require.Equal(t, fmt.Sprintf("ws://[::1]:%d/", freePort), view.sbDedicatedRawURL)

	// 6. Failing keyring Set in saveSBServerSettings aborts config save and reports a warning.
	failCfg := config.DefaultConfig()
	failCfg.Bot.Enabled = true
	failCfg.Bot.StreamerBot.ServerHost = "127.0.0.1"
	failCfg.Bot.StreamerBot.ServerPort = 8080
	failSess := app.NewSession(failCfg, failingSecretStore{
		MemoryStore: secrets.NewMemoryStore(),
		setErr:      errors.New("keyring locked"),
	}, config.NewMemoryStore(failCfg))
	t.Cleanup(func() { _ = failSess.Close() })
	require.NoError(t, failSess.Start())

	failView := NewBotTabView(win, failSess, func(msg string) { lastStatus = msg })
	_ = failView.Build()
	failView.sbServerPortEntry.SetText("8123")
	failView.sbServerPasswordEntry.SetText("secret-pw")
	lastStatus = ""
	failView.saveSBServerSettings()
	require.Contains(t, lastStatus, "Warning: Failed to save Auth Password to OS Keyring")
	require.Equal(t, 8080, failSess.Config().Bot.StreamerBot.ServerPort)

	// 7. Failing config store Save in saveSBServerSettings reports a warning instead of false success.
	saveFailCfg := config.DefaultConfig()
	saveFailCfg.Bot.Enabled = true
	saveFailCfg.Bot.StreamerBot.ServerHost = "127.0.0.1"
	saveFailCfg.Bot.StreamerBot.ServerPort = 8080
	saveFailSess := app.NewSession(saveFailCfg, secrets.NewMemoryStore(), failingSaveStore{
		Store:   config.NewMemoryStore(saveFailCfg),
		saveErr: errors.New("disk full"),
	})
	t.Cleanup(func() { _ = saveFailSess.Close() })
	require.NoError(t, saveFailSess.Start())

	saveFailView := NewBotTabView(win, saveFailSess, func(msg string) { lastStatus = msg })
	_ = saveFailView.Build()
	saveFailView.sbServerPortEntry.SetText("8124")
	lastStatus = ""
	saveFailView.saveSBServerSettings()
	require.Contains(t, lastStatus, "Warning: Failed to save Streamer.bot WebSocket Server settings")
}

func TestBotTabStreamerBotAuthPasswordGenerateCopyAndRotate(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	tmpLn, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	freePort := tmpLn.Addr().(*net.TCPAddr).Port
	require.NoError(t, tmpLn.Close())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.StreamerBot.ServerHost = "0.0.0.0"
	cfg.Bot.StreamerBot.ServerPort = freePort
	cfg.Bot.StreamerBot.DedicatedListener = true
	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	// Initially blocked because 0.0.0.0 has no auth password.
	require.False(t, sess.StreamerBotServer().IsDedicatedRunning())

	win := fyneApp.NewWindow("SB Auth Password Test")
	defer win.Close()

	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) {
		lastStatus = msg
	})
	_ = view.Build()
	require.NotNil(t, view.sbGeneratePasswordBtn)
	require.NotNil(t, view.sbCopyPasswordBtn)

	// 1. Copy while empty warns without crashing.
	view.sbCopyPasswordBtn.Tapped(nil)
	require.Contains(t, lastStatus, "No Auth Password is set yet")

	// 2. First Generate creates a 32-char password, saves to keyring, updates entry/clipboard,
	//    and brings the previously blocked non-loopback dedicated listener online.
	view.sbGeneratePasswordBtn.Tapped(nil)
	pw1, err := secStore.Get(config.SecretStreamerBotServerPassword)
	require.NoError(t, err)
	require.Len(t, pw1, 32)
	require.Equal(t, pw1, view.sbServerPasswordEntry.Text)
	require.Equal(t, pw1, fyneApp.Clipboard().Content())
	require.True(t, sess.StreamerBotServer().HasPassword())
	require.True(t, sess.StreamerBotServer().IsDedicatedRunning())

	// 3. Copy places the current password onto the clipboard.
	fyneApp.Clipboard().SetContent("")
	view.sbCopyPasswordBtn.Tapped(nil)
	require.Equal(t, pw1, fyneApp.Clipboard().Content())

	// 4. Second Generate while a password exists prompts for confirmation instead of rotating immediately.
	view.sbGeneratePasswordBtn.Tapped(nil)
	pwAfterPrompt, err := secStore.Get(config.SecretStreamerBotServerPassword)
	require.NoError(t, err)
	require.Equal(t, pw1, pwAfterPrompt)
	require.NotEmpty(t, win.Canvas().Overlays().List())
}

func TestNestedIfElseSliceHelpersAndCSharpViewerGuard(t *testing.T) {
	require.True(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "plugin_action", PluginActionID: "run_csharp_script"}))
	require.True(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "plugin_action", PluginActionID: "run_csharp_method"}))
	require.False(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "plugin_action", PluginActionID: "custom_action"}))
	require.False(t, isCSharpSidecarStep(config.BotSubActionDef{Kind: "send_chat"}))

	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-nested",
			Name:    "Unit Conversion",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:       "sa-if-cm",
					Kind:     "if_else",
					Enabled:  true,
					LHS:      "%rawInput%",
					Operator: "regex",
					RHS:      "(?i)cm",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "sa-send", Kind: "plugin_action", Enabled: true, PluginUUID: "com.mrpoundsign.towncrier.sbcompat", PluginActionID: "run_csharp_method", Params: map[string]string{"method": "SendMessageToPlatform"}},
						{ID: "sa-msg", Kind: "set_var", Enabled: true, Scope: "arg", Key: "message", Value: "%numValue% cm"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{
							ID: "sa-nested-if", Kind: "if_else", Enabled: true,
							ElseSubActions: []config.BotSubActionDef{
								{ID: "sa-deep", Kind: "break", Enabled: true},
							},
						},
					},
				},
			},
		},
	}

	act := cfg.Bot.Actions[0]
	top, ok := resolveSubActionSlice(&act, nil)
	require.True(t, ok)
	require.Len(t, *top, 1)

	thenSl, ok := resolveSubActionSlice(&act, []subActionBranchRef{{stepIdx: 0, branch: "then"}})
	require.True(t, ok)
	require.Len(t, *thenSl, 2)
	(*thenSl)[0], (*thenSl)[1] = (*thenSl)[1], (*thenSl)[0]
	require.Equal(t, "sa-msg", act.SubActions[0].ThenSubActions[0].ID)

	deepSl, ok := resolveSubActionSlice(&act, []subActionBranchRef{{stepIdx: 0, branch: "else"}, {stepIdx: 0, branch: "else"}})
	require.True(t, ok)
	require.Len(t, *deepSl, 1)
	require.Equal(t, "sa-deep", (*deepSl)[0].ID)

	_, ok = resolveSubActionSlice(&act, []subActionBranchRef{{stepIdx: 9, branch: "then"}})
	require.False(t, ok)

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Nested Steps Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()
	view.expandedActions["act-nested"] = true
	key := view.ifStepExpandKey("act-nested", nil, cfg.Bot.Actions[0].SubActions[0], 0)
	view.expandedIfSteps[key] = true
	view.Refresh()

	require.NotEmpty(t, view.actionsBox.Objects)
}

func collectCanvasTexts(obj fyne.CanvasObject) []string {
	if obj == nil {
		return nil
	}
	var out []string
	switch v := obj.(type) {
	case *canvas.Text:
		out = append(out, v.Text)
	case *fyne.Container:
		for _, child := range v.Objects {
			out = append(out, collectCanvasTexts(child)...)
		}
	case *container.Scroll:
		out = append(out, collectCanvasTexts(v.Content)...)
	case *container.ThemeOverride:
		out = append(out, collectCanvasTexts(v.Content)...)
	}
	return out
}

func TestSBImportDialogUnsupportedStepsPill(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Import Unsupported Steps Pill Test")
	defer win.Close()

	dlg := NewSBImportDialog(win, sess, nil, nil)

	twoUnsupportedJSON := `{
		"data": {
			"commands": [{"id": "c1", "name": "Cmd", "enabled": true, "command": "!c"}],
			"actions": [{
				"id": "a1",
				"name": "Partial Two",
				"subActions": [
					{"id": "s1", "type": 123, "variableName": "v", "value": "1"},
					{"id": "u1", "type": 88888},
					{"id": "u2", "type": 88889}
				],
				"triggers": [{"id": "t1", "type": 401, "commandId": "c1"}]
			}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(twoUnsupportedJSON))
	require.Equal(t, 0, dlg.Result().Summary.UnsupportedActions)
	require.Equal(t, 2, dlg.Result().Summary.UnsupportedSteps)
	require.Contains(t, collectCanvasTexts(dlg.summaryBox), "2 Unsupported Steps")

	oneUnsupportedJSON := `{
		"data": {
			"commands": [{"id": "c1", "name": "Cmd", "enabled": true, "command": "!c"}],
			"actions": [{
				"id": "a1",
				"name": "Partial One",
				"subActions": [
					{"id": "s1", "type": 123, "variableName": "v", "value": "1"},
					{"id": "u1", "type": 88888}
				],
				"triggers": [{"id": "t1", "type": 401, "commandId": "c1"}]
			}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(oneUnsupportedJSON))
	require.Equal(t, 0, dlg.Result().Summary.UnsupportedActions)
	require.Equal(t, 1, dlg.Result().Summary.UnsupportedSteps)
	require.Contains(t, collectCanvasTexts(dlg.summaryBox), "1 Unsupported Step")
}

type failingSaveStore struct {
	config.Store
	saveErr error
}

func (f failingSaveStore) Save(_ *config.Config) error { return f.saveErr }

func TestSBCompatOAuthCheckboxRollbackOnSaveError(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	baseStore := config.NewMemoryStore(cfg)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), failingSaveStore{
		Store:   baseStore,
		saveErr: errors.New("disk full"),
	})
	t.Cleanup(func() { _ = sess.Close() })

	win := fyneApp.NewWindow("SB OAuth Rollback Test")
	defer win.Close()

	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) {
		lastStatus = msg
	})
	_ = view.Build()
	require.NotNil(t, view.sbAllowOAuthCredsChk)
	require.False(t, view.sbAllowOAuthCredsChk.Checked)

	view.sbAllowOAuthCredsChk.SetChecked(true)
	require.False(t, view.sbAllowOAuthCredsChk.Checked, "checkbox must remain false when enable save fails")
	require.False(t, sess.Config().Bot.StreamerBot.AllowCSharpOAuthCredentials, "effective config must remain false when enable save fails")
	require.Contains(t, lastStatus, "Failed to update Twitch OAuth token access setting")

	// Also verify failed revocation (true -> false) leaves both checkbox and effective config enabled.
	require.NoError(t, sess.ReloadConfig(func() *config.Config {
		c := sess.Config().Clone()
		c.Bot.StreamerBot.AllowCSharpOAuthCredentials = true
		return c
	}()))
	view.Refresh()
	require.True(t, view.sbAllowOAuthCredsChk.Checked)
	lastStatus = ""
	view.sbAllowOAuthCredsChk.SetChecked(false)
	require.True(t, view.sbAllowOAuthCredsChk.Checked, "checkbox must remain true when revoke save fails")
	require.True(t, sess.Config().Bot.StreamerBot.AllowCSharpOAuthCredentials, "effective config must remain true when revoke save fails")
	require.Contains(t, lastStatus, "Failed to update Twitch OAuth token access setting")
}

func TestSBImportDialogQuarantinedStepsOptInCheckbox(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("SB Import Quarantine Test")
	defer win.Close()

	var statusMsg string
	dlg := NewSBImportDialog(win, sess, nil, func(msg string) {
		statusMsg = msg
	})

	riskyJSON := `{
		"data": {
			"actions": [{
				"id": "act-q",
				"name": "Quarantine Test",
				"subActions": [
					{"id": "h1", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/api"},
					{"id": "f1", "type": 1006, "enabled": true, "file": "notes.txt"}
				]
			}]
		}
	}`
	safeJSON := `{
		"data": {
			"actions": [{
				"id": "act-s",
				"name": "Safe Test",
				"subActions": [
					{"id": "c1", "type": 124, "enabled": true}
				]
			}]
		}
	}`

	require.NoError(t, dlg.LoadPayload(riskyJSON))
	require.Equal(t, 2, dlg.Result().Summary.QuarantinedSteps)
	require.True(t, dlg.enableRiskyStepsChk.Visible())
	require.False(t, dlg.enableRiskyStepsChk.Checked)
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "2 imported HTTP & File I/O step(s)")

	// Default Apply keeps steps disabled and reports quarantine in status.
	sumDefault, err := dlg.Apply()
	require.NoError(t, err)
	require.Equal(t, 2, sumDefault.QuarantinedSteps)
	require.Contains(t, statusMsg, "2 HTTP/File I/O step(s) imported disabled for review")
	gotDef := sess.Config().Bot.Actions[0].SubActions
	require.False(t, gotDef[0].Enabled)
	require.False(t, gotDef[1].Enabled)

	// Opt-in checkbox enables them on Apply.
	dlg.enableRiskyStepsChk.SetChecked(true)
	sumOptIn, err := dlg.Apply()
	require.NoError(t, err)
	require.Equal(t, 0, sumOptIn.QuarantinedSteps)
	gotOptIn := sess.Config().Bot.Actions[1].SubActions
	require.True(t, gotOptIn[0].Enabled)
	require.True(t, gotOptIn[1].Enabled)

	// Reloading a payload resets the checkbox back to unchecked.
	require.NoError(t, dlg.LoadPayload(riskyJSON))
	require.False(t, dlg.enableRiskyStepsChk.Checked)
	require.True(t, dlg.enableRiskyStepsChk.Visible())

	// Mixed export: unchecking the risky action hides and unchecks the opt-in checkbox dynamically.
	mixedJSON := `{
		"data": {
			"actions": [
				{
					"id": "act-q",
					"name": "Risky Action",
					"subActions": [
						{"id": "h1", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/api"},
						{"id": "f1", "type": 1006, "enabled": true, "file": "notes.txt"}
					]
				},
				{
					"id": "act-s",
					"name": "Safe Action",
					"subActions": [
						{"id": "c1", "type": 124, "enabled": true}
					]
				}
			]
		}
	}`
	require.NoError(t, dlg.LoadPayload(mixedJSON))
	require.True(t, dlg.enableRiskyStepsChk.Visible())
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "2 imported HTTP & File I/O step(s)")
	dlg.enableRiskyStepsChk.SetChecked(true)
	dlg.actionChecks[0].SetChecked(false)
	require.False(t, dlg.enableRiskyStepsChk.Visible())
	require.False(t, dlg.enableRiskyStepsChk.Checked)
	dlg.actionChecks[0].SetChecked(true)
	require.True(t, dlg.enableRiskyStepsChk.Visible())
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "2 imported HTTP & File I/O step(s)")

	// Adding a second risky action after opting in revokes prior opt-in so new steps aren't silently enabled.
	twoRiskyJSON := `{
		"data": {
			"actions": [
				{
					"id": "act-r1",
					"name": "Risky 1",
					"subActions": [{"id": "h1", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/1"}]
				},
				{
					"id": "act-r2",
					"name": "Risky 2",
					"subActions": [{"id": "h2", "type": 1007, "enabled": true, "method": "GET", "url": "https://example.com/2"}]
				}
			]
		}
	}`
	require.NoError(t, dlg.LoadPayload(twoRiskyJSON))
	dlg.actionChecks[1].SetChecked(false)
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "1 imported HTTP & File I/O step(s)")
	dlg.enableRiskyStepsChk.SetChecked(true)
	dlg.actionChecks[1].SetChecked(true)
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "2 imported HTTP & File I/O step(s)")
	require.False(t, dlg.enableRiskyStepsChk.Checked)

	// Unchecking one of two risky actions also revokes opt-in consent so remaining count matches fresh consent.
	dlg.enableRiskyStepsChk.SetChecked(true)
	dlg.actionChecks[1].SetChecked(false)
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "1 imported HTTP & File I/O step(s)")
	require.False(t, dlg.enableRiskyStepsChk.Checked)

	// Equal-count replacement of risky actions revokes prior opt-in consent.
	dlg.enableRiskyStepsChk.SetChecked(true)
	dlg.actionChecks[0].SetChecked(false)
	dlg.actionChecks[1].SetChecked(true)
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "1 imported HTTP & File I/O step(s)")
	require.False(t, dlg.enableRiskyStepsChk.Checked)

	// Bulk selection always revokes prior opt-in consent.
	dlg.enableRiskyStepsChk.SetChecked(true)
	dlg.selectByMode("all")
	require.False(t, dlg.enableRiskyStepsChk.Checked)

	// Loading an invalid payload after opting in clears the preview, unchecks, and hides the checkbox.
	dlg.enableRiskyStepsChk.SetChecked(true)
	require.Error(t, dlg.LoadPayload("not-valid-sb-payload"))
	require.False(t, dlg.enableRiskyStepsChk.Checked)
	require.False(t, dlg.enableRiskyStepsChk.Visible())

	// Loading a safe export hides the checkbox.
	require.NoError(t, dlg.LoadPayload(safeJSON))
	require.False(t, dlg.enableRiskyStepsChk.Checked)
	require.False(t, dlg.enableRiskyStepsChk.Visible())

	// Quarantined step inside an If/Else Else branch (99902) is counted, opt-in enabled, and resets on toggle.
	elseJSON := `{
		"data": {
			"actions": [{
				"id": "act-else",
				"name": "Else Quarantine",
				"subActions": [{
					"id": "if-e",
					"type": 120,
					"enabled": true,
					"input": "x",
					"operation": 0,
					"value": "1",
					"subActions": [
						{"id": "else-b", "type": 99902, "enabled": true, "subActions": [
							{"id": "eh", "type": 1007, "enabled": true, "method": "POST", "url": "https://example.com/else"}
						]}
					]
				}]
			}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(elseJSON))
	require.Equal(t, 1, dlg.Result().Summary.QuarantinedSteps)
	require.True(t, dlg.enableRiskyStepsChk.Visible())
	require.Contains(t, dlg.enableRiskyStepsChk.Text, "1 imported HTTP & File I/O step(s)")
	dlg.enableRiskyStepsChk.SetChecked(true)
	sumElse, err := dlg.Apply()
	require.NoError(t, err)
	require.Equal(t, 0, sumElse.QuarantinedSteps)
	lastAct := sess.Config().Bot.Actions[len(sess.Config().Bot.Actions)-1]
	require.True(t, lastAct.SubActions[0].ElseSubActions[0].Enabled)

	// Standalone commands & timers stay visually synchronized across none / supported / all modes.
	standaloneJSON := `{
		"data": {
			"actions": [{
				"id": "act-sa",
				"name": "Action SA",
				"subActions": [{"id": "b1", "type": 124, "enabled": true}]
			}],
			"commands": [{"id": "cmd-sa", "name": "Standalone Cmd", "commands": ["!hi"], "enabled": true}],
			"timers": [{"id": "tmr-sa", "name": "Standalone Tmr", "interval": 60, "enabled": true}]
		}
	}`
	require.NoError(t, dlg.LoadPayload(standaloneJSON))
	require.NotNil(t, dlg.standaloneCmdChk)
	require.NotNil(t, dlg.standaloneTimerChk)
	require.True(t, dlg.standaloneCmdChk.Checked)
	require.True(t, dlg.standaloneTimerChk.Checked)
	dlg.standaloneCmdChk.SetChecked(false)
	dlg.standaloneTimerChk.SetChecked(false)
	require.Equal(t, 1, dlg.selectedCount())

	dlg.selectByMode("supported")
	require.True(t, dlg.standaloneCmdChk.Checked)
	require.True(t, dlg.standaloneTimerChk.Checked)
	require.Equal(t, 3, dlg.selectedCount())

	dlg.selectByMode("none")
	require.False(t, dlg.standaloneCmdChk.Checked)
	require.False(t, dlg.standaloneTimerChk.Checked)
	require.Equal(t, 0, dlg.selectedCount())

	dlg.selectByMode("all")
	require.True(t, dlg.standaloneCmdChk.Checked)
	require.True(t, dlg.standaloneTimerChk.Checked)
	require.Equal(t, 3, dlg.selectedCount())
}
